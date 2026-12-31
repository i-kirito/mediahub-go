package plugins

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

var reQuarkShareCode = regexp.MustCompile(`/s/([A-Za-z0-9_-]+)`)
var reTGQuarkPath = regexp.MustCompile(`^/s/[A-Za-z0-9_-]+/?$`)
var errTGScanBusy = errors.New("TG scan already running")
var errTGTransferDeferred = errors.New("TG transfer is temporarily unavailable")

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
	if telegram.NormalizeChannelName(raw) == "" {
		return ""
	}
	// Preserve the casing of legacy cursor keys.
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Host != "" {
		return strings.Trim(strings.TrimPrefix(u.Path, "/s/"), "/")
	}
	return strings.TrimPrefix(strings.TrimSpace(raw), "@")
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
	return s.configBool(ctx, tgMonitorID, "dry_run", false) || !s.configBool(ctx, tgMonitorID, "auto_ingest", false)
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
		case "queued", "transfer_deferred":
			byStatus["queued"]++
		case "done", "transferred":
			byStatus["done"]++
		case "failed", "transfer_failed", "transfer_pending":
			byStatus["failed"]++
		case "observed":
			byStatus["observed"]++
		default:
			byStatus["skip"]++
		}
	}

	autoIngest := s.configBool(ctx, "tg_channel_monitor", "auto_ingest", false)
	dryRun := s.tgMonitorDryRun(ctx, nil) || s.IsCloud115DryRun(ctx)
	workerRunning := def.Enabled && s.tgMonitorRunning()
	return map[string]any{
		"status":              "success",
		"plugin_id":           def.ID,
		"enabled":             def.Enabled,
		"worker_alive":        workerRunning,
		"worker_running":      workerRunning,
		"dry_run":             dryRun,
		"telegram_configured": s.telegram != nil && s.telegram.Configured(),
		"cloud115_configured": s.cloud115 != nil && s.cloud115.Configured(),
		"channel_count":       len(channels),
		"match_count":         len(matches),
		"scan_interval_min":   s.tgIntervalMinutes(ctx),
		"last_error":          lastError,
		"settings": map[string]any{
			"channels":         cfgChans,
			"auto_ingest":      autoIngest,
			"interval_minutes": s.tgIntervalMinutes(ctx),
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
	cfg, err := s.store.getRawConfig(ctx, tgMonitorID)
	if err != nil {
		return nil, err
	}
	entries, ok := cfg.Config["channels"].([]any)
	if !ok {
		for _, entry := range parseConfiguredTGChannels(cfg.Config["channels"]) {
			entries = append(entries, entry)
		}
	} else {
		entries = slices.Clone(entries)
	}
	names := make(map[string]bool, len(channels))
	for _, ch := range channels {
		name := telegram.NormalizeChannelName(ch.Name)
		if name == "" || telegram.NormalizeChannelName(ch.URL) != name {
			return nil, fmt.Errorf("%w: invalid public TG channel", ErrInvalidArgument)
		}
		names[name] = true
	}
	entries = slices.DeleteFunc(entries, func(entry any) bool {
		list := parseConfiguredTGChannels([]any{entry})
		return len(list) != 0 && names[telegram.NormalizeChannelName(list[0])]
	})
	existing, err := s.store.listTGChannels(ctx)
	if err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	for _, ch := range channels {
		name := strings.TrimSpace(ch.Name)
		var state TGChannelState
		for _, ex := range existing {
			if strings.EqualFold(ex.Name, name) {
				state = ex
				name = ex.Name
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
		entries = append(entries, ch.URL)
	}
	if _, err := s.SavePluginConfig(ctx, tgMonitorID, map[string]any{"channels": entries}, ""); err != nil {
		return nil, err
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
	if !s.tgScanMu.TryLock() {
		return TGScanResult{}, errTGScanBusy
	}
	defer s.tgScanMu.Unlock()
	def, err := s.GetPlugin(ctx, "tg_channel_monitor")
	if err != nil {
		return TGScanResult{}, err
	}
	if !def.Enabled {
		return TGScanResult{}, ErrPluginDisabled
	}

	dryRun := s.tgMonitorDryRun(ctx, req.DryRun) || s.IsCloud115DryRun(ctx)

	channels, proxy, err := s.activeTGChannels(ctx)
	if err != nil {
		return TGScanResult{}, err
	}
	limit := req.Limit
	if limit <= 0 || limit > 200 {
		limit = min(max(s.configInt(ctx, tgMonitorID, "initial_limit", 20), 1), 200)
	}
	nowStr := formatSQLiteTime(s.nowFn())
	res := TGScanResult{
		Status:     "success",
		DryRun:     dryRun,
		Matches:    make([]TGMatchRecord, 0),
		ExecutedAt: nowStr,
	}
	if req.scheduled && len(channels) == 0 {
		return res, nil
	}

	if s.telegram == nil || !s.telegram.Configured() {
		res.Message = "巡检已完成"
		s.store.appendLog(ctx, "tg_channel_monitor", "info", fmt.Sprintf("scan completed (dry_run=%v, telegram client unconfigured)", dryRun))
		return res, nil
	}

	for _, ch := range channels {
		if req.Channel != "" && !strings.EqualFold(ch.Name, strings.TrimSpace(req.Channel)) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := s.scanTGChannel(ctx, ch, proxy, limit, &res); err != nil {
			return res, err
		}
	}

	res.Message = fmt.Sprintf("巡检完成：扫描 %d 条，命中 %d 条，转存 %d 条", res.ScannedMsgs, res.MatchedCount, res.Transferred)
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	s.store.appendLog(logCtx, tgMonitorID, "info",
		fmt.Sprintf("scan finished: dry_run=%v scanned=%d matched=%d skipped_dupes=%d transferred=%d failed_channels=%d",
			res.DryRun, res.ScannedMsgs, res.MatchedCount, res.SkippedDupes, res.Transferred, res.FailedChannels))
	if req.scheduled && s.logger != nil && (res.ScannedMsgs > 0 || res.Transferred > 0 || res.FailedChannels > 0) {
		s.logger.Info("TG scheduled scan completed", "dry_run", res.DryRun, "scanned", res.ScannedMsgs,
			"matched", res.MatchedCount, "transferred", res.Transferred, "failed_channels", res.FailedChannels)
	}
	return res, nil
}

func (s *Service) scanTGChannel(ctx context.Context, ch TGChannelState, proxy string, limit int, res *TGScanResult) (err error) {
	chCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) || (err != nil && chCtx.Err() == context.DeadlineExceeded) {
			res.FailedChannels++
			ch.LastStatus, ch.LastError = "error", "频道巡检超时"
			err = ctx.Err()
		}
		ch.LastScanAt = formatSQLiteTime(s.nowFn())
		ch.UpdatedAt = ch.LastScanAt
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, s.store.upsertTGChannel(writeCtx, ch))
	}()

	msgs, fetchErr := s.fetchTGChannel(chCtx, ch, proxy, ch.LastMessageID, limit)
	ch.LastStatus, ch.LastError = "ok", ""
	if fetchErr != nil {
		res.FailedChannels++
		ch.LastStatus, ch.LastError = "error", "公开频道抓取失败"
	}
	fetchedCount := len(msgs)
	if !res.DryRun {
		replay, err := s.store.listTGMatchesFiltered(chCtx, ch.Name, "", limit, true)
		if err != nil {
			return err
		}
		msgs = append(msgs, tgDryRunReplay(replay, msgs)...)
	}
	for i, msg := range msgs {
		if err := chCtx.Err(); err != nil {
			return err
		}
		newPost := i < fetchedCount && msg.MessageID > ch.LastMessageID
		dedupeKey := fmt.Sprintf("%s:%d", ch.Name, msg.MessageID)
		prior, exists, err := s.store.getTGMatch(chCtx, dedupeKey)
		if err != nil {
			return err
		}
		if exists && (res.DryRun || !tgCanReplay(prior)) {
			res.SkippedDupes++
		} else {
			rec, err := s.processTGScanPost(chCtx, ch.Name, msg, prior, res.DryRun, false)
			if err != nil {
				return err
			}
			if rec.Status != "" {
				res.Matches = append(res.Matches, rec)
				if newPost && !exists && rec.Status != "skip" {
					res.MatchedCount++
					ch.MatchedTotal++
				}
				if rec.Status == "transferred" {
					res.Transferred++
				}
			}
		}
		if newPost {
			res.ScannedMsgs++
			ch.ScannedTotal++
			ch.LastMessageID = msg.MessageID
		}
	}
	return nil
}

// RetryTGMatch retries transferring a recorded TG match (still enforcing DryRun protection).
func (s *Service) RetryTGMatch(ctx context.Context, dedupeKey string, reqDryRun *bool) (TGMatchRecord, error) {
	if !s.tgScanMu.TryLock() {
		return TGMatchRecord{}, errTGScanBusy
	}
	defer s.tgScanMu.Unlock()
	rec, ok, err := s.store.getTGMatch(ctx, strings.TrimSpace(dedupeKey))
	if err != nil {
		return TGMatchRecord{}, err
	}
	if !ok {
		return TGMatchRecord{}, fmt.Errorf("%w: match %q", ErrNotFound, dedupeKey)
	}
	if rec.Status == "transferred" || rec.Status == "transfer_pending" {
		return rec, nil
	}
	if def, err := s.GetPlugin(ctx, tgMonitorID); err != nil || !def.Enabled {
		if err != nil {
			return rec, err
		}
		return rec, ErrPluginDisabled
	}
	dryRun := s.tgMonitorDryRun(ctx, reqDryRun) || s.IsCloud115DryRun(ctx)
	updated, err := s.processTGScanPost(ctx, rec.Channel, tgReplayMessage(rec), rec, dryRun, true)
	if updated.Status == "" {
		return rec, err
	}
	return updated, err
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
	usedDefaultTarget := req.ResolveTarget == nil && (targetCID == "" || targetCID == "0")
	usedDirectCategoryCID := false
	if usedDefaultTarget {
		if directCID := s.resolveCloud115DirectCategoryCID(ctx, req.MediaType, false); directCID != "" {
			targetCID = directCID
			usedDirectCategoryCID = true
		} else if resolved, _, tErr := s.cloud115Target(ctx, false); tErr == nil && strings.TrimSpace(resolved) != "" {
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
	}
	fileIDs := cleanShareFileIDs(req.FileIDs)
	var matchedEpisodes []int
	var needsSeasonFolder bool
	selector, hasSelector := s.cloud115.(Cloud115ShareSelector)
	if len(fileIDs) == 0 && hasSelector && req.TargetSeason > 0 && len(req.TargetEpisodes) > 0 && !strings.EqualFold(strings.TrimSpace(req.MediaType), "movie") {
		sel, selErr := SelectShareEpisodeFileIDs(ctx, selector, shareURL, strings.TrimSpace(req.Passcode), req.TargetSeason, req.TargetEpisodes)
		if selErr != nil {
			return nil, selErr
		}
		if sel != nil {
			if sel.EmptyMatch {
				return nil, ErrShareMissingTargetEpisodes
			}
			if len(sel.FileIDs) > 0 {
				fileIDs = sel.FileIDs
				matchedEpisodes = sel.MatchedEpisodes
				needsSeasonFolder = sel.NeedsSeasonFolder
			}
		}
	}
	if req.RequireTargetEpisodes && (!hasSelector || len(fileIDs) == 0 || len(matchedEpisodes) != len(req.TargetEpisodes)) {
		return nil, ErrShareMissingTargetEpisodes
	}
	if err := s.throttle.Acquire(ctx); err != nil {
		return nil, err
	}
	if usedDefaultTarget && !usedDirectCategoryCID && req.MediaType != "" {
		targetCID, _ = s.ResolveCloud115CategoryCID(ctx, targetCID, req.MediaType)
	}
	var createdAnchorParent, createdAnchorCID string
	if req.TMDBID > 0 && targetCID != "" && targetCID != "0" {
		parentCID := targetCID
		nextCID, folderName, created := s.ResolveCloud115TMDBFolderCIDWithCreated(ctx, parentCID, req.Title, req.Year, req.TMDBID)
		if folderName != "" && nextCID != "" {
			targetCID = nextCID
			if created {
				createdAnchorParent, createdAnchorCID = parentCID, nextCID
			}
		}
	}
	if req.ResolveTarget != nil {
		targetCID, err = req.ResolveTarget(ctx)
		if err != nil {
			if createdAnchorCID != "" {
				s.CleanupEmptyCloud115Folder(ctx, createdAnchorParent, createdAnchorCID)
			}
			return nil, err
		}
	}
	var createdSeasonParent, createdSeasonCID string
	if needsSeasonFolder && targetCID != "" && targetCID != "0" {
		parentCID := targetCID
		if seasonCID, seasonName, created := s.lookupOrCreateCategoryFolderDetailed(ctx, parentCID, fmt.Sprintf("Season %d", req.TargetSeason)); seasonName != "" && seasonCID != "" {
			targetCID = seasonCID
			if created {
				createdSeasonParent, createdSeasonCID = parentCID, seasonCID
			}
		}
	}
	cleanupCreatedFolders := func() {
		if createdSeasonCID != "" {
			s.CleanupEmptyCloud115Folder(ctx, createdSeasonParent, createdSeasonCID)
		}
		if createdAnchorCID != "" {
			s.CleanupEmptyCloud115Folder(ctx, createdAnchorParent, createdAnchorCID)
		}
	}
	if req.DryRun != nil && !*req.DryRun && s.IsCloud115DryRun(ctx) {
		ctx = cloud115.WithoutTransferNotification(ctx)
	}
	var res *Cloud115TransferResult
	if len(fileIDs) > 0 && hasSelector {
		res, err = selector.TransferShareFiles(ctx, shareURL, strings.TrimSpace(req.Passcode), targetCID, fileIDs)
	} else {
		res, err = s.cloud115.TransferShare(ctx, shareURL, strings.TrimSpace(req.Passcode), targetCID)
	}
	if err != nil {
		if isRateLimitErr(err) {
			s.throttle.RecordRateLimit(0, err.Error())
		}
		if IsDefinitePreSubmitTransferError(err) {
			cleanupCreatedFolders()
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
	out := map[string]any{
		"status":       "success",
		"dry_run":      false,
		"transferred":  true,
		"target_cid":   targetCID,
		"result":       res,
		"strm_rebuilt": strmRebuilt,
		"executed_at":  nowStr,
	}
	if len(fileIDs) > 0 {
		out["selected_file_ids"] = fileIDs
	}
	if len(matchedEpisodes) > 0 {
		out["matched_episodes"] = matchedEpisodes
	}
	return out, nil
}

func cleanShareFileIDs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, id := range in {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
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
	var quark string
	for _, u := range msg.ShareURLs {
		u = strings.TrimSpace(u)
		if clean, code, _ := cloud115.ParsePublicShareURL(u); code != "" {
			return clean
		}
		if quark != "" {
			continue
		}
		parsed, err := url.Parse(u)
		if err == nil && parsed.User == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") &&
			strings.EqualFold(parsed.Host, "pan.quark.cn") && reTGQuarkPath.MatchString(parsed.EscapedPath()) {
			quark = u
		}
	}
	return quark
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
