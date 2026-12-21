package plugins

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

var (
	reQuarkShareCode   = regexp.MustCompile(`/s/([A-Za-z0-9_-]+)`)
	reShareURLInText   = regexp.MustCompile(`https?://(?:115\.com|115cdn\.com|anxia\.com|pan\.quark\.cn)/s/[^\s<>"']+`)
	reTGPasscodeInText = regexp.MustCompile(`(?i)(?:提取码|访问码|密码|pwd|password)\s*[:：=]?\s*([A-Za-z0-9]{4})\b`)
)

// ---------------- tg_channel_monitor ----------------

func parseConfiguredTGChannels(raw any) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	add := func(val string) {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	switch v := raw.(type) {
	case string:
		for _, line := range strings.Split(v, "\n") {
			for _, part := range strings.Split(line, ",") {
				add(part)
			}
		}
	case []any:
		for _, item := range v {
			switch it := item.(type) {
			case string:
				add(it)
			case map[string]any:
				if u, ok := it["url"].(string); ok && strings.TrimSpace(u) != "" {
					add(u)
				} else if n, ok := it["name"].(string); ok && strings.TrimSpace(n) != "" {
					add(n)
				}
			}
		}
	case []string:
		for _, item := range v {
			add(item)
		}
	}
	return out
}

func normalizeTGChannelName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://t.me/s/")
	s = strings.TrimPrefix(s, "http://t.me/s/")
	s = strings.TrimPrefix(s, "https://t.me/")
	s = strings.TrimPrefix(s, "http://t.me/")
	s = strings.TrimPrefix(s, "https://telegram.me/")
	s = strings.TrimPrefix(s, "http://telegram.me/")
	s = strings.TrimLeft(s, "@")
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

// GetTGMonitorStatus returns runtime status for tg_channel_monitor.
// tgMonitorDryRun resolves effective dry-run mode for tg_channel_monitor:
// service-wide DryRun always wins; an explicit per-request flag is honored next;
// otherwise live transfers run whenever auto_ingest ("总开关：自动执行转存入库") is enabled.
func (s *Service) tgMonitorDryRun(ctx context.Context, reqDryRun *bool) bool {
	if s.dryRun {
		return true
	}
	if reqDryRun != nil {
		return *reqDryRun
	}
	return !s.configBool(ctx, "tg_channel_monitor", "auto_ingest", false)
}

func (s *Service) tgMonitorTargetCID(ctx context.Context) string {
	cid := strings.TrimSpace(s.configString(ctx, "tg_channel_monitor", "target_cid", ""))
	if cid == "" || cid == "0" {
		cid = strings.TrimSpace(s.configString(ctx, "cloud115", "target_cid", "0"))
	}
	if cid == "" {
		return "0"
	}
	return cid
}

func (s *Service) GetTGMonitorStatus(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "tg_channel_monitor")
	if err != nil {
		return nil, err
	}
	channels, err := s.ListTGChannels(ctx)
	if err != nil {
		return nil, err
	}
	matches, err := s.store.listTGMatches(ctx, "", "", 100)
	if err != nil {
		return nil, err
	}
	cfgRow, _ := s.store.getRawConfig(ctx, "tg_channel_monitor")
	cfgChans := parseConfiguredTGChannels(cfgRow.Config["channels"])

	enabledCount := 0
	var lastError string
	for _, ch := range channels {
		if ch.Enabled {
			enabledCount++
		}
		if lastError == "" && strings.TrimSpace(ch.LastError) != "" {
			lastError = ch.LastError
		}
	}
	byStatus := map[string]int{
		"matched":  0,
		"dry_run":  0,
		"queued":   0,
		"done":     0,
		"failed":   0,
		"skip":     0,
		"observed": 0,
	}
	for _, m := range matches {
		switch m.Status {
		case "dry_run", "dry_run_matched":
			byStatus["dry_run"]++
		case "matched":
			byStatus["matched"]++
		case "queued":
			byStatus["queued"]++
		case "done", "transferred":
			byStatus["done"]++
		case "failed", "transfer_failed":
			byStatus["failed"]++
		case "observed":
			byStatus["observed"]++
		default:
			byStatus["skip"]++
		}
	}

	autoIngest := s.configBool(ctx, "tg_channel_monitor", "auto_ingest", false)
	dryRun := s.tgMonitorDryRun(ctx, nil)
	return map[string]any{
		"status":              "success",
		"plugin_id":           def.ID,
		"enabled":             def.Enabled,
		"worker_alive":        def.Enabled && s.tgMonitorWorkerAlive(),
		"dry_run":             dryRun,
		"telegram_configured": s.telegram != nil && s.telegram.Configured(),
		"cloud115_configured": s.cloud115 != nil && s.cloud115.Configured(),
		"channel_count":       len(channels),
		"match_count":         len(matches),
		"scan_interval_min":   s.configInt(ctx, "tg_channel_monitor", "scan_interval_min", 30),
		"last_error":          lastError,
		"settings": map[string]any{
			"channels":         cfgChans,
			"auto_ingest":      autoIngest,
			"interval_minutes": s.configInt(ctx, "tg_channel_monitor", "interval_minutes", 10),
			"enable_115":       s.configBool(ctx, "tg_channel_monitor", "enable_115", true),
			"enable_quark":     s.configBool(ctx, "tg_channel_monitor", "enable_quark", true),
			"prefer_115":       s.configBool(ctx, "tg_channel_monitor", "prefer_115", true),
			"auto_new_enabled": s.configBool(ctx, "tg_channel_monitor", "auto_new_enabled", true),
			"enable_wash":      s.configBool(ctx, "tg_channel_monitor", "enable_wash", true),
			"initial_limit":    s.configInt(ctx, "tg_channel_monitor", "initial_limit", 20),
		},
		"summary": map[string]any{
			"channels":         len(channels),
			"channels_enabled": enabledCount,
			"messages":         len(matches),
			"by_status":        byStatus,
		},
		"last_scan": buildTGLastScan(channels, dryRun),
	}, nil
}

// buildTGLastScan turns the persisted per-channel cursors into the "最近一次巡检"
// payload the panel renders (per-channel scanned/matched + newest scan time).
func buildTGLastScan(channels []TGChannelState, dryRun bool) map[string]any {
	rows := make([]any, 0, len(channels))
	var newest int64
	for _, ch := range channels {
		if strings.TrimSpace(ch.LastScanAt) == "" && ch.ScannedTotal == 0 {
			continue
		}
		ts := int64(0)
		if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(ch.LastScanAt)); err == nil {
			ts = parsed.Unix()
			if ts > newest {
				newest = ts
			}
		}
		rows = append(rows, map[string]any{
			"channel": ch.Name,
			"cursor":  ch.LastMessageID,
			"scanned": ch.ScannedTotal,
			"parsed":  ch.ScannedTotal,
			"matched": ch.MatchedTotal,
			"ok":      strings.TrimSpace(ch.LastStatus) != "error",
			"error":   ch.LastError,
			"at":      ts,
		})
	}
	out := map[string]any{
		"dry_run":  dryRun,
		"channels": rows,
	}
	if newest > 0 {
		out["finished_at"] = newest
	}
	return out
}

// ListTGChannels returns monitored Telegram channels merged from config and persisted channel state.
func (s *Service) ListTGChannels(ctx context.Context) ([]TGChannelState, error) {
	states, err := s.store.listTGChannels(ctx)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]TGChannelState, len(states))
	for _, st := range states {
		byName[st.Name] = st
	}

	row, err := s.store.getRawConfig(ctx, "tg_channel_monitor")
	if err == nil {
		switch rawChans := row.Config["channels"].(type) {
		case []any:
			for _, item := range rawChans {
				switch it := item.(type) {
				case map[string]any:
					name, _ := it["name"].(string)
					urlStr, _ := it["url"].(string)
					name = strings.TrimSpace(name)
					if name == "" {
						name = normalizeTGChannelName(urlStr)
					}
					if name == "" {
						continue
					}
					en := true
					if b, exists := it["enabled"].(bool); exists {
						en = b
					}
					if _, exists := byName[name]; !exists {
						byName[name] = TGChannelState{
							Name:    name,
							URL:     strings.TrimSpace(urlStr),
							Enabled: en,
						}
					}
				case string:
					name := normalizeTGChannelName(it)
					if name == "" {
						continue
					}
					if _, exists := byName[name]; !exists {
						byName[name] = TGChannelState{
							Name:    name,
							URL:     "https://t.me/" + name,
							Enabled: true,
						}
					}
				}
			}
		case string:
			for _, entry := range parseConfiguredTGChannels(rawChans) {
				name := normalizeTGChannelName(entry)
				if name == "" {
					continue
				}
				if _, exists := byName[name]; !exists {
					byName[name] = TGChannelState{
						Name:    name,
						URL:     "https://t.me/" + name,
						Enabled: true,
					}
				}
			}
		}
	}

	out := make([]TGChannelState, 0, len(byName))
	for _, st := range byName {
		out = append(out, st)
	}
	return out, nil
}

// SaveTGChannels registers or updates monitored Telegram channels.
func (s *Service) SaveTGChannels(ctx context.Context, channels []TGChannelConfig) ([]TGChannelState, error) {
	nowStr := formatSQLiteTime(s.nowFn())
	for _, ch := range channels {
		name := strings.TrimSpace(ch.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: channel name is required", ErrInvalidArgument)
		}
		if strings.TrimSpace(ch.URL) == "" {
			return nil, fmt.Errorf("%w: channel url is required for %s", ErrInvalidArgument, name)
		}
		existingList, _ := s.store.listTGChannels(ctx)
		var state TGChannelState
		for _, ex := range existingList {
			if ex.Name == name {
				state = ex
				break
			}
		}
		state.Name = name
		state.URL = strings.TrimSpace(ch.URL)
		state.Enabled = ch.Enabled
		state.UpdatedAt = nowStr
		if err := s.store.upsertTGChannel(ctx, state); err != nil {
			return nil, err
		}
	}
	s.store.appendLog(ctx, "tg_channel_monitor", "info", fmt.Sprintf("saved %d monitored channels", len(channels)))
	return s.ListTGChannels(ctx)
}

// ListTGMatches returns deduplicated Telegram channel match records.
func (s *Service) ListTGMatches(ctx context.Context, channel, status string, limit int) ([]TGMatchRecord, error) {
	return s.store.listTGMatches(ctx, strings.TrimSpace(channel), strings.TrimSpace(status), limit)
}

// ScanTGChannels scans enabled Telegram channels, matches against gaps/requests, deduplicates,
// and performs throttled 115 transfers only when DryRun is explicitly disabled.
func (s *Service) ScanTGChannels(ctx context.Context, req TGScanRequest) (TGScanResult, error) {
	def, err := s.GetPlugin(ctx, "tg_channel_monitor")
	if err != nil {
		return TGScanResult{}, err
	}
	if !def.Enabled {
		return TGScanResult{}, ErrPluginDisabled
	}

	s.tgMonitorScanMu.Lock()
	defer s.tgMonitorScanMu.Unlock()

	dryRun := s.tgMonitorDryRun(ctx, req.DryRun)

	channels, err := s.ListTGChannels(ctx)
	if err != nil {
		return TGScanResult{}, err
	}
	limit := req.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	nowStr := formatSQLiteTime(s.nowFn())
	res := TGScanResult{
		Status:     "success",
		DryRun:     dryRun,
		Matches:    make([]TGMatchRecord, 0),
		ExecutedAt: nowStr,
	}

	if s.telegram == nil || !s.telegram.Configured() {
		res.Message = "巡检已完成"
		s.store.appendLog(ctx, "tg_channel_monitor", "info", fmt.Sprintf("scan completed (dry_run=%v, telegram client unconfigured)", dryRun))
		return res, nil
	}

	targetCID := s.tgMonitorTargetCID(ctx)

	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		if req.Channel != "" && ch.Name != strings.TrimSpace(req.Channel) {
			continue
		}
		chCtx, chCancel := context.WithTimeout(ctx, 3*time.Minute)
		msgs, fetchErr := s.telegram.FetchChannelMessages(chCtx, TGChannelConfig{
			Name:    ch.Name,
			URL:     ch.URL,
			Enabled: ch.Enabled,
		}, ch.LastMessageID, limit)
		if fetchErr != nil {
			chCancel()
			ch.LastStatus = "error"
			ch.LastError = logx.RedactInlineSecrets(fetchErr.Error())
			ch.LastScanAt = nowStr
			ch.UpdatedAt = nowStr
			writeCtx, wCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = s.store.upsertTGChannel(writeCtx, ch)
			wCancel()
			continue
		}

		maxID := ch.LastMessageID
		for _, msg := range msgs {
			res.ScannedMsgs++
			ch.ScannedTotal++
			if msg.MessageID > maxID {
				maxID = msg.MessageID
			}

			dedupeKey := fmt.Sprintf("%s:%d", ch.Name, msg.MessageID)
			exists, _ := s.store.hasTGMatch(ctx, dedupeKey)
			if exists {
				res.SkippedDupes++
				continue
			}

			shareURL := firstShareURL(msg)
			if shareURL == "" {
				continue
			}
			var target *GapMatchTarget
			if s.gapMatcher != nil {
				target, _ = s.gapMatcher.FindMatchingTarget(chCtx, msg)
			}

			title := msg.Title
			year := msg.Year
			mediaType := msg.MediaType
			tmdbID := msg.TMDBID
			season := msg.Season
			episode := msg.Episode
			matchKind := "channel_share"
			skipMatch := false
			reasonCode := ""
			reasonText := ""
			if target != nil {
				if target.MatchKind != "" {
					matchKind = target.MatchKind
				}
				if title == "" {
					title = target.Title
				}
				if year == "" {
					year = target.Year
				}
				if mediaType == "" {
					mediaType = target.MediaType
				}
				if tmdbID == "" {
					tmdbID = target.TMDBID
				}
				if season == 0 {
					season = target.Season
				}
				if episode == 0 {
					episode = target.Episode
				}
				skipMatch = target.Skip
				reasonCode = target.ReasonCode
				reasonText = target.Reason
			} else if s.gapMatcher != nil {
				skipMatch = true
				matchKind = "skip"
				reasonCode = "no_match"
				reasonText = "未命中求片/缺口/入库条件"
			}

			passcode := extractTGSharePasscode(shareURL, msg.Passcode, msg.Text)
			initialStatus := "dry_run_matched"
			if skipMatch {
				initialStatus = "skip"
			} else if !dryRun {
				initialStatus = "matched"
			}
			detail := map[string]any{"raw_excerpt": truncateString(msg.Text, 240)}
			if mediaType != "" {
				detail["media_type"] = mediaType
			}
			if year != "" {
				detail["year"] = year
			}
			if passcode != "" {
				detail["passcode"] = passcode
			}
			if reasonCode != "" {
				detail["reason_code"] = reasonCode
			}
			if reasonText != "" {
				detail["reason"] = reasonText
			}
			rec := TGMatchRecord{
				DedupeKey: dedupeKey,
				Channel:   ch.Name,
				MessageID: msg.MessageID,
				Title:     title,
				TMDBID:    tmdbID,
				Season:    season,
				Episode:   episode,
				ShareURL:  shareURL,
				MatchKind: matchKind,
				Status:    initialStatus,
				DryRun:    dryRun,
				Detail:    detail,
				CreatedAt: nowStr,
				UpdatedAt: nowStr,
			}

			if !dryRun && !skipMatch && shareURL != "" {
				if transferred := s.transferTGShareRecord(chCtx, &rec, targetCID, mediaType, title, year, tmdbID, passcode, dedupeKey); transferred {
					res.Transferred++
				}
			}

			saveCtx, sCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			saveErr := s.store.saveTGMatch(saveCtx, rec)
			sCancel()
			if saveErr == nil {
				if !skipMatch {
					res.MatchedCount++
					ch.MatchedTotal++
				}
				res.Matches = append(res.Matches, rec)
			}
		}
		chCancel()

		ch.LastMessageID = maxID
		ch.LastScanAt = nowStr
		ch.LastStatus = "ok"
		ch.LastError = ""
		ch.UpdatedAt = nowStr
		writeCtx, wCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = s.store.upsertTGChannel(writeCtx, ch)
		wCancel()
	}

	res.Message = fmt.Sprintf("巡检完成：扫描 %d 条，命中 %d 条，转存 %d 条", res.ScannedMsgs, res.MatchedCount, res.Transferred)
	logCtx, lCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	s.store.appendLog(logCtx, "tg_channel_monitor", "info",
		fmt.Sprintf("scan finished: dry_run=%v scanned=%d matched=%d skipped_dupes=%d transferred=%d",
			dryRun, res.ScannedMsgs, res.MatchedCount, res.SkippedDupes, res.Transferred))
	lCancel()
	return res, nil
}

// RetryTGMatch retries transferring a recorded TG match (still enforcing DryRun protection).
func (s *Service) RetryTGMatch(ctx context.Context, dedupeKey string, reqDryRun *bool) (TGMatchRecord, error) {
	rec, ok, err := s.store.getTGMatch(ctx, strings.TrimSpace(dedupeKey))
	if err != nil {
		return TGMatchRecord{}, err
	}
	if !ok {
		return TGMatchRecord{}, fmt.Errorf("%w: match %q", ErrNotFound, dedupeKey)
	}
	dryRun := s.tgMonitorDryRun(ctx, reqDryRun)
	nowStr := formatSQLiteTime(s.nowFn())
	rec.DryRun = dryRun
	rec.UpdatedAt = nowStr
	if rec.Detail == nil {
		rec.Detail = map[string]any{}
	}
	if dryRun {
		rec.Status = "dry_run_matched"
		_ = s.store.saveTGMatch(ctx, rec)
		return rec, nil
	}
	if rec.ShareURL == "" {
		rec.Status = "matched"
		rec.Detail["error"] = "消息不含可转存分享链接"
		_ = s.store.saveTGMatch(ctx, rec)
		return rec, nil
	}
	mediaType, _ := rec.Detail["media_type"].(string)
	year, _ := rec.Detail["year"].(string)
	rawExcerpt, _ := rec.Detail["raw_excerpt"].(string)
	if (rec.Title == "" || rec.TMDBID == "") && s.gapMatcher != nil && rawExcerpt != "" {
		if target, tErr := s.gapMatcher.FindMatchingTarget(ctx, TGChannelMessage{
			Channel:   rec.Channel,
			MessageID: rec.MessageID,
			Text:      rawExcerpt,
			ShareURLs: []string{rec.ShareURL},
		}); tErr == nil && target != nil {
			if rec.Title == "" && target.Title != "" {
				rec.Title = target.Title
			}
			if rec.TMDBID == "" && target.TMDBID != "" {
				rec.TMDBID = target.TMDBID
			}
			if mediaType == "" && target.MediaType != "" {
				mediaType = target.MediaType
				rec.Detail["media_type"] = mediaType
			}
			if year == "" && target.Year != "" {
				year = target.Year
				rec.Detail["year"] = year
			}
		}
	}
	passcode, _ := rec.Detail["passcode"].(string)
	passcode = extractTGSharePasscode(rec.ShareURL, passcode, rawExcerpt)
	targetCID := s.tgMonitorTargetCID(ctx)
	s.transferTGShareRecord(ctx, &rec, targetCID, mediaType, rec.Title, year, rec.TMDBID, passcode, rec.DedupeKey)
	_ = s.store.saveTGMatch(ctx, rec)
	return rec, nil
}

func (s *Service) transferTGShareRecord(
	ctx context.Context,
	rec *TGMatchRecord,
	baseTargetCID, mediaType, title, year, tmdbIDStr, passcode, dedupeKey string,
) bool {
	if rec == nil || strings.TrimSpace(rec.ShareURL) == "" {
		return false
	}
	if rec.Detail == nil {
		rec.Detail = map[string]any{}
	}
	lowerURL := strings.ToLower(strings.TrimSpace(rec.ShareURL))
	if strings.Contains(lowerURL, "pan.quark.cn") || strings.Contains(lowerURL, "quark.cn") {
		if !s.configBool(ctx, "tg_channel_monitor", "enable_quark", true) {
			rec.Status = "skip"
			rec.Detail["reason_code"] = "quark_disabled"
			rec.Detail["reason"] = "未启用夸克来源"
			return false
		}
		dryFalse := false
		job, err := s.SubmitQuark115Job(ctx, QuarkSubmitRequest{
			ShareURL:   rec.ShareURL,
			Passcode:   passcode,
			TargetCID:  baseTargetCID,
			SeriesName: title,
			DryRun:     &dryFalse,
		})
		if err != nil {
			rec.Status = "transfer_failed"
			rec.Detail["error"] = logx.RedactInlineSecrets(err.Error())
			return false
		}
		rec.Status = "transferred"
		rec.Detail["quark_job_id"] = job.ID
		return true
	}

	if !s.configBool(ctx, "tg_channel_monitor", "enable_115", true) {
		rec.Status = "skip"
		rec.Detail["reason_code"] = "cloud115_disabled"
		rec.Detail["reason"] = "未启用 115 来源"
		return false
	}
	if s.cloud115 == nil || !s.cloud115.Configured() {
		rec.Status = "transfer_failed"
		rec.Detail["error"] = "115 云盘未配置"
		return false
	}
	finalCID := strings.TrimSpace(baseTargetCID)
	if finalCID == "" || finalCID == "0" {
		if resolved, _, err := s.cloud115Target(ctx, false); err == nil && strings.TrimSpace(resolved) != "" {
			finalCID = strings.TrimSpace(resolved)
		}
	}
	if mediaType != "" && finalCID != "" && finalCID != "0" {
		finalCID, _ = s.ResolveCloud115CategoryCID(ctx, finalCID, mediaType)
	}
	if tmdbID, err := strconv.ParseInt(strings.TrimSpace(tmdbIDStr), 10, 64); err == nil && tmdbID > 0 && finalCID != "" && finalCID != "0" {
		finalCID, _ = s.ResolveCloud115TMDBFolderCID(ctx, finalCID, title, year, tmdbID)
	}
	if err := s.throttle.Acquire(ctx); err != nil {
		rec.Status = "throttled"
		rec.Detail["error"] = err.Error()
		return false
	}
	tr, trErr := s.cloud115.TransferShare(ctx, rec.ShareURL, passcode, finalCID)
	if trErr != nil {
		if isRateLimitErr(trErr) {
			s.throttle.RecordRateLimit(0, trErr.Error())
		}
		rec.Status = "transfer_failed"
		rec.Detail["error"] = logx.RedactInlineSecrets(trErr.Error())
		return false
	}
	s.throttle.RecordSuccess()
	rec.Status = "transferred"
	rec.Detail["transfer_file_id"] = tr.FileID
	rec.Detail["target_cid"] = finalCID
	delete(rec.Detail, "error")
	if s.cms != nil && s.cms.Configured() {
		_, _ = s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
			CID:    finalCID,
			Reason: "tg_channel_monitor:" + dedupeKey,
		})
	}
	return true
}

func extractTGSharePasscode(shareURL, explicitPass, text string) string {
	if p := strings.TrimSpace(explicitPass); p != "" {
		return p
	}
	if u, err := url.Parse(strings.TrimSpace(shareURL)); err == nil {
		for _, key := range []string{"password", "pwd"} {
			if v := strings.TrimSpace(u.Query().Get(key)); v != "" {
				return v
			}
		}
	}
	if m := reTGPasscodeInText.FindStringSubmatch(text); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// ---------------- quark115 ----------------

// GetQuark115Status returns runtime status and anti-risk throttle stats for quark115.
func (s *Service) GetQuark115Status(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "quark115")
	if err != nil {
		return nil, err
	}
	jobs, err := s.store.listQuarkJobs(ctx, "", 200)
	if err != nil {
		return nil, err
	}
	active := 0
	for _, j := range jobs {
		if j.Status == "pending" || j.Status == "running" {
			active++
		}
	}
	cfgRow, _ := s.store.getRawConfig(ctx, "quark115")
	rawCookie, _ := cfgRow.Config["quark_cookie"].(string)
	quarkConfigured := s.quark != nil && s.quark.Configured()
	cookieConfigured := strings.TrimSpace(rawCookie) != "" || quarkConfigured
	cloudOK := s.cloud115 != nil && s.cloud115.Configured()
	return map[string]any{
		"status":            "success",
		"plugin_id":         def.ID,
		"enabled":           def.Enabled,
		"dry_run":           s.resolveDryRun(nil),
		"quark_configured":  quarkConfigured,
		"cookie_configured": cookieConfigured,
		"quark": map[string]any{
			"ok":       quarkConfigured || cookieConfigured,
			"nickname": "",
		},
		"cloud_ok":       cloudOK,
		"worker_alive":   def.Enabled,
		"115_configured": cloudOK,
		"cms_configured": s.cms != nil && s.cms.Configured(),
		"total_jobs":     len(jobs),
		"active_jobs":    active,
		"throttle_115":   s.throttle.Snapshot(),
	}, nil
}

// ParseQuarkShare parses a Quark share URL into its share code and item list.
func (s *Service) ParseQuarkShare(ctx context.Context, req QuarkParseRequest) (*QuarkShareInfo, error) {
	shareURL := firstNonEmpty(req.ShareURL, req.Share)
	if shareURL == "" {
		return nil, fmt.Errorf("%w: share_url is required", ErrInvalidArgument)
	}
	code, err := extractQuarkShareCode(shareURL)
	if err != nil {
		return nil, err
	}
	if s.quark != nil && s.quark.Configured() {
		info, pErr := s.quark.ParseShare(ctx, shareURL, strings.TrimSpace(req.Passcode))
		if pErr != nil {
			return nil, pErr
		}
		if info.ShareCode == "" {
			info.ShareCode = code
		}
		return info, nil
	}
	return &QuarkShareInfo{
		ShareCode: code,
		Title:     "quark-" + code,
		Items:     []QuarkJobItem{},
	}, nil
}

// SubmitQuark115Job parses a Quark share link, creates a persisted job in quark115_jobs,
// and in live mode executes throttled transfers to 115 followed by a CMS .strm rebuild callback.
func (s *Service) SubmitQuark115Job(ctx context.Context, req QuarkSubmitRequest) (Quark115Job, error) {
	def, err := s.GetPlugin(ctx, "quark115")
	if err != nil {
		return Quark115Job{}, err
	}
	if !def.Enabled {
		return Quark115Job{}, ErrPluginDisabled
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" {
		return Quark115Job{}, fmt.Errorf("%w: share_url is required", ErrInvalidArgument)
	}
	code, err := extractQuarkShareCode(shareURL)
	if err != nil {
		return Quark115Job{}, err
	}

	passEnc := ""
	if strings.TrimSpace(req.Passcode) != "" {
		passEnc, err = s.cipher.encrypt(strings.TrimSpace(req.Passcode))
		if err != nil {
			return Quark115Job{}, err
		}
	}

	dryRun := s.resolveDryRun(req.DryRun)
	info, err := s.ParseQuarkShare(ctx, QuarkParseRequest{
		ShareURL: shareURL,
		Passcode: req.Passcode,
	})
	if err != nil {
		return Quark115Job{}, err
	}

	targetCID := strings.TrimSpace(req.TargetCID)
	if targetCID == "" {
		targetCID = s.configString(ctx, "quark115", "target_cid", "0")
	}
	targetPath := strings.TrimSpace(req.TargetPath)
	if targetPath == "" {
		targetPath = s.configString(ctx, "quark115", "target_path", "")
	}

	now := s.nowFn().UTC()
	nowStr := formatSQLiteTime(now)
	items := make([]QuarkJobItem, len(info.Items))
	copy(items, info.Items)
	if len(items) == 0 && len(req.Items) > 0 {
		for idx, raw := range req.Items {
			fid, _ := raw["fid"].(string)
			name, _ := raw["name"].(string)
			sz, _ := asInt(raw["size"])
			season, _ := asInt(raw["season"])
			episode, _ := asInt(raw["episode"])
			items = append(items, QuarkJobItem{
				Index:    idx,
				FileID:   strings.TrimSpace(fid),
				FileName: strings.TrimSpace(name),
				Size:     int64(sz),
				Season:   season,
				Episode:  episode,
			})
		}
	}
	for i := range items {
		items[i].Index = i
		if items[i].Status == "" {
			if dryRun {
				items[i].Status = "dry_run_preview"
			} else {
				items[i].Status = "pending"
			}
		}
	}

	job := Quark115Job{
		ID:          fmt.Sprintf("qk-%d", now.UnixNano()),
		ShareURL:    shareURL,
		ShareCode:   code,
		HasPasscode: passEnc != "",
		TargetCID:   targetCID,
		TargetPath:  targetPath,
		SeriesID:    strings.TrimSpace(req.SeriesID),
		SeriesName:  strings.TrimSpace(req.SeriesName),
		Status:      "dry_run_preview",
		DryRun:      dryRun,
		TotalItems:  len(items),
		Items:       items,
		CreatedAt:   nowStr,
		UpdatedAt:   nowStr,
	}

	if dryRun {
		job.FinishedAt = nowStr
		if err := s.store.upsertQuarkJob(ctx, job, passEnc); err != nil {
			return Quark115Job{}, err
		}
		s.store.appendLog(ctx, "quark115", "info", fmt.Sprintf("job %s created in dry_run mode (%d items, zero 115 writes)", job.ID, job.TotalItems))
		return job, nil
	}

	// Live execution: require configured Quark client or 115 client and non-empty parsed items
	// so missing Quark cookie or empty share never silently reports "completed" with 0 transfers.
	if (s.quark == nil || !s.quark.Configured()) && (s.cloud115 == nil || !s.cloud115.Configured()) {
		job.Status = "failed"
		job.LastError = "未配置夸克 Cookie 或 115 客户端，无法执行转存"
		job.UpdatedAt = nowStr
		job.FinishedAt = nowStr
		_ = s.store.upsertQuarkJob(ctx, job, passEnc)
		return job, ErrDependencyNotConfigured
	}
	if len(job.Items) == 0 {
		job.Status = "failed"
		if s.quark == nil || !s.quark.Configured() {
			job.LastError = "未配置夸克 Cookie，无法解析夸克分享文件清单"
		} else {
			job.LastError = "夸克分享中未解析到可转存文件，请检查链接或提取码"
		}
		job.UpdatedAt = nowStr
		job.FinishedAt = nowStr
		_ = s.store.upsertQuarkJob(ctx, job, passEnc)
		return job, errors.New(job.LastError)
	}

	job.Status = "running"
	if err := s.store.upsertQuarkJob(ctx, job, passEnc); err != nil {
		return Quark115Job{}, err
	}

	for i := range job.Items {
		if err := s.throttle.Acquire(ctx); err != nil {
			job.Status = "failed"
			job.LastError = err.Error()
			job.UpdatedAt = formatSQLiteTime(s.nowFn())
			_ = s.store.upsertQuarkJob(ctx, job, passEnc)
			return job, err
		}

		var res *Cloud115TransferResult
		var trErr error
		if s.quark != nil && s.quark.Configured() {
			res, trErr = s.quark.TransferItem(ctx, code, job.Items[i], targetCID)
		} else if s.cloud115 != nil && s.cloud115.Configured() {
			res, trErr = s.cloud115.UploadFile(ctx, targetCID, job.Items[i].FileName, job.Items[i].Size)
		} else {
			trErr = ErrDependencyNotConfigured
		}

		if trErr != nil {
			if isRateLimitErr(trErr) {
				s.throttle.RecordRateLimit(0, trErr.Error())
			}
			job.Items[i].Status = "failed"
			job.Items[i].Error = logx.RedactInlineSecrets(trErr.Error())
			job.Status = "failed"
			job.LastError = job.Items[i].Error
			job.UpdatedAt = formatSQLiteTime(s.nowFn())
			_ = s.store.upsertQuarkJob(ctx, job, passEnc)
			return job, nil
		}

		s.throttle.RecordSuccess()
		job.Items[i].Status = "completed"
		if res != nil {
			job.Items[i].FileID115 = res.FileID
		}
		job.ProcessedItems++
	}

	rebuildSTRM := boolPtrVal(req.RebuildSTRM, s.configBool(ctx, "quark115", "rebuild_strm", true))
	if rebuildSTRM && s.cms != nil && s.cms.Configured() {
		if _, cmsErr := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
			TargetPath: targetPath,
			CID:        targetCID,
			Reason:     "quark115:" + job.ID,
		}); cmsErr == nil {
			job.STRMRebuilt = true
		}
	}

	finStr := formatSQLiteTime(s.nowFn())
	job.Status = "completed"
	job.UpdatedAt = finStr
	job.FinishedAt = finStr
	if err := s.store.upsertQuarkJob(ctx, job, passEnc); err != nil {
		return Quark115Job{}, err
	}
	s.store.appendLog(ctx, "quark115", "info", fmt.Sprintf("job %s completed (%d/%d items, strm_rebuilt=%v)", job.ID, job.ProcessedItems, job.TotalItems, job.STRMRebuilt))
	return job, nil
}

// ListQuark115Jobs lists persisted quark115 jobs.
func (s *Service) ListQuark115Jobs(ctx context.Context, status string, limit int) ([]Quark115Job, error) {
	return s.store.listQuarkJobs(ctx, strings.TrimSpace(status), limit)
}

// GetQuark115Job retrieves a single quark115 job.
func (s *Service) GetQuark115Job(ctx context.Context, id string) (Quark115Job, error) {
	job, ok, err := s.store.getQuarkJob(ctx, strings.TrimSpace(id))
	if err != nil {
		return Quark115Job{}, err
	}
	if !ok {
		return Quark115Job{}, fmt.Errorf("%w: quark115 job %q", ErrNotFound, id)
	}
	return job, nil
}

// CancelQuark115Job cancels a pending/running/preview quark115 job.
func (s *Service) CancelQuark115Job(ctx context.Context, id string) (Quark115Job, error) {
	job, err := s.GetQuark115Job(ctx, id)
	if err != nil {
		return Quark115Job{}, err
	}
	if job.Status == "completed" {
		return Quark115Job{}, fmt.Errorf("%w: cannot cancel completed job %s", ErrInvalidStateTransition, job.ID)
	}
	if job.Status == "cancelled" {
		return job, nil
	}
	nowStr := formatSQLiteTime(s.nowFn())
	job.Status = "cancelled"
	job.UpdatedAt = nowStr
	job.FinishedAt = nowStr
	if err := s.store.upsertQuarkJob(ctx, job, ""); err != nil {
		return Quark115Job{}, err
	}
	s.store.appendLog(ctx, "quark115", "info", fmt.Sprintf("job %s cancelled", job.ID))
	return job, nil
}

// RetryQuark115Job retries a failed or cancelled quark115 job (defaulting to DryRun).
func (s *Service) RetryQuark115Job(ctx context.Context, id string, reqDryRun *bool) (Quark115Job, error) {
	job, err := s.GetQuark115Job(ctx, id)
	if err != nil {
		return Quark115Job{}, err
	}
	return s.SubmitQuark115Job(ctx, QuarkSubmitRequest{
		ShareURL:   job.ShareURL,
		TargetCID:  job.TargetCID,
		TargetPath: job.TargetPath,
		SeriesID:   job.SeriesID,
		SeriesName: job.SeriesName,
		DryRun:     reqDryRun,
	})
}

// ---------------- cloud115 ----------------

// ListCloud115Folders lists folders in 115 Cloud Drive.
func (s *Service) ListCloud115Folders(ctx context.Context, parentCID string) ([]Cloud115Folder, error) {
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return []Cloud115Folder{}, nil
	}
	if strings.TrimSpace(parentCID) == "" {
		parentCID = "0"
	}
	return s.cloud115.ListFolders(ctx, strings.TrimSpace(parentCID))
}

// TransferCloud115Link transfers a 115 share link under DryRun and BatchThrottle protections.
func (s *Service) TransferCloud115Link(ctx context.Context, req Cloud115TransferRequest) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "cloud115")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" {
		return nil, fmt.Errorf("%w: share_url is required", ErrInvalidArgument)
	}
	targetCID := strings.TrimSpace(req.TargetCID)
	usedDefaultTarget := targetCID == "" || targetCID == "0"
	if usedDefaultTarget {
		if resolved, _, tErr := s.cloud115Target(ctx, false); tErr == nil && strings.TrimSpace(resolved) != "" {
			targetCID = strings.TrimSpace(resolved)
		} else if targetCID == "" {
			targetCID = s.configString(ctx, "cloud115", "target_cid", "0")
		}
	}
	dryRun := s.dryRun
	if req.DryRun != nil {
		dryRun = s.dryRun || *req.DryRun
	} else {
		dryRun = s.dryRun || s.configBool(ctx, "cloud115", "dry_run", true)
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if dryRun {
		s.store.appendLog(ctx, "cloud115", "info", fmt.Sprintf("dry_run transfer preview to cid=%s", targetCID))
		return map[string]any{
			"status":      "success",
			"dry_run":     true,
			"transferred": false,
			"target_cid":  targetCID,
			"executed_at": nowStr,
		}, nil
	}
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return nil, ErrDependencyNotConfigured
	}
	if usedDefaultTarget && req.MediaType != "" {
		if targetCID == "" || targetCID == "0" {
			return nil, fmt.Errorf("%w: 未配置有效的 115 默认转存目录（target_cid）", ErrInvalidArgument)
		}
		targetCID, _ = s.ResolveCloud115CategoryCID(ctx, targetCID, req.MediaType)
	}
	if req.TMDBID > 0 && targetCID != "" && targetCID != "0" {
		targetCID, _ = s.ResolveCloud115TMDBFolderCID(ctx, targetCID, req.Title, req.Year, req.TMDBID)
	}
	if err := s.throttle.Acquire(ctx); err != nil {
		return nil, err
	}
	if req.DryRun != nil && !*req.DryRun && s.IsCloud115DryRun(ctx) {
		ctx = cloud115.WithoutTransferNotification(ctx)
	}
	res, err := s.cloud115.TransferShare(ctx, shareURL, strings.TrimSpace(req.Passcode), targetCID)
	if err != nil {
		if isRateLimitErr(err) {
			s.throttle.RecordRateLimit(0, err.Error())
		}
		return nil, err
	}
	if res == nil || !res.Success {
		return nil, errors.New("115 未确认转存")
	}
	s.throttle.RecordSuccess()
	strmRebuilt := false
	if boolPtrVal(req.RebuildSTRM, true) && s.cms != nil && s.cms.Configured() {
		if _, cmsErr := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{CID: targetCID, Reason: "cloud115_transfer"}); cmsErr == nil {
			strmRebuilt = true
		}
	}
	return map[string]any{
		"status":       "success",
		"dry_run":      false,
		"transferred":  true,
		"target_cid":   targetCID,
		"result":       res,
		"strm_rebuilt": strmRebuilt,
		"executed_at":  nowStr,
	}, nil
}

// ---------------- helpers ----------------

func extractQuarkShareCode(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%w: invalid quark share_url", ErrInvalidArgument)
	}
	host := strings.ToLower(u.Hostname())
	if !strings.Contains(host, "quark.cn") {
		return "", fmt.Errorf("%w: share_url host must be quark.cn", ErrInvalidArgument)
	}
	m := reQuarkShareCode.FindStringSubmatch(u.Path)
	if len(m) < 2 || strings.TrimSpace(m[1]) == "" {
		return "", fmt.Errorf("%w: missing share code in quark url", ErrInvalidArgument)
	}
	return m[1], nil
}

func firstShareURL(msg TGChannelMessage) string {
	for _, u := range msg.ShareURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			return trimmed
		}
	}
	if m := reShareURLInText.FindString(msg.Text); m != "" {
		return m
	}
	return ""
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, throttle.ErrRateLimited) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many") ||
		strings.Contains(msg, "429") ||
		strings.Contains(msg, "风控") ||
		strings.Contains(msg, "频繁")
}

func truncateString(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "..."
}
