package plugins

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/telegram"
)

const tgMonitorID = "tg_channel_monitor"
const tgDeferredReplayLimit = 3

// SetTGGapProcessor connects channel scans to the library's episode reservations.
func (s *Service) SetTGGapProcessor(fn func(context.Context, resources.TGRelease, bool) (resources.TGGapStatus, error)) {
	s.tgGapProcessor = fn
}

func (s *Service) StartTGMonitor(ctx context.Context) func() {
	s.tgWorkerMu.Lock()
	defer s.tgWorkerMu.Unlock()
	if s.tgMonitorRunningLocked() {
		return s.tgWorkerStop
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.tgWorkerDone = done
	s.tgWorkerStop = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		s.runTGMonitor(ctx, 5*time.Second, time.Minute)
	}()
	return s.tgWorkerStop
}

func (s *Service) tgMonitorRunning() bool {
	s.tgWorkerMu.Lock()
	defer s.tgWorkerMu.Unlock()
	return s.tgMonitorRunningLocked()
}

func (s *Service) tgMonitorRunningLocked() bool {
	if s.tgWorkerDone == nil {
		return false
	}
	select {
	case <-s.tgWorkerDone:
		return false
	default:
		return true
	}
}

func (s *Service) runTGMonitor(ctx context.Context, poll, intervalUnit time.Duration) {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	last := s.lastTGScan(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			last = s.tgMonitorTick(ctx, last, intervalUnit)
		}
	}
}

func (s *Service) lastTGScan(ctx context.Context) time.Time {
	channels, _, _ := s.activeTGChannels(ctx)
	var last time.Time
	for _, ch := range channels {
		if at, err := time.Parse(time.RFC3339, ch.LastScanAt); err == nil && at.After(last) {
			last = at
		}
	}
	if now := s.nowFn(); last.After(now) {
		return now
	}
	return last
}

func (s *Service) tgMonitorTick(ctx context.Context, last time.Time, intervalUnit time.Duration) (next time.Time) {
	defer func() {
		if recover() != nil {
			next = s.nowFn()
			if s.logger != nil {
				s.logger.Error("TG scheduled scan panicked")
			}
		}
	}()
	def, err := s.GetPlugin(ctx, tgMonitorID)
	if err != nil {
		return last
	}
	if !def.Enabled {
		return time.Time{}
	}
	if now := s.nowFn(); !last.IsZero() && now.Sub(last) < time.Duration(s.tgIntervalMinutes(ctx))*intervalUnit {
		return last
	}
	scanCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err = s.ScanTGChannels(scanCtx, TGScanRequest{scheduled: true})
	if errors.Is(err, errTGScanBusy) {
		return last
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrPluginDisabled) && s.logger != nil {
		s.logger.Warn("TG scheduled scan did not complete")
	}
	return s.nowFn()
}

func (s *Service) tgIntervalMinutes(ctx context.Context) int {
	minutes := s.configInt(ctx, tgMonitorID, "interval_minutes", 0)
	if minutes <= 0 {
		minutes = s.configInt(ctx, tgMonitorID, "scan_interval_min", 30)
	}
	return min(max(minutes, 1), 1440)
}

func configuredTGChannelNames(raw any) map[string]bool {
	names := make(map[string]bool)
	for _, entry := range parseConfiguredTGChannels(raw) {
		if name := telegram.NormalizeChannelName(entry); name != "" {
			names[name] = true
		}
	}
	if entries, ok := raw.([]any); ok {
		for _, entry := range entries {
			ch, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			enabled, exists := ch["enabled"].(bool)
			if !exists || enabled {
				continue
			}
			name, _ := ch["url"].(string)
			if name == "" {
				name, _ = ch["name"].(string)
			}
			delete(names, telegram.NormalizeChannelName(name))
		}
	}
	return names
}

func (s *Service) activeTGChannels(ctx context.Context) ([]TGChannelState, string, error) {
	row, err := s.store.getRawConfig(ctx, tgMonitorID)
	if err != nil {
		return nil, "", err
	}
	names := configuredTGChannelNames(row.Config["channels"])
	proxy, _ := row.Config["proxy"].(string)
	channels, err := s.ListTGChannels(ctx)
	if err != nil {
		return nil, "", err
	}
	sort.Slice(channels, func(i, j int) bool {
		// Prefer durable cursor state when a configured URL differs in case.
		if channels[i].LastScanAt != channels[j].LastScanAt {
			return channels[i].LastScanAt > channels[j].LastScanAt
		}
		return channels[i].Name < channels[j].Name
	})
	active := make([]TGChannelState, 0, len(names))
	for _, ch := range channels {
		name := telegram.NormalizeChannelName(ch.Name)
		if ch.URL != "" && telegram.NormalizeChannelName(ch.URL) != name {
			continue
		}
		if names[name] {
			delete(names, name)
			if ch.Enabled {
				active = append(active, ch)
			}
		}
	}
	return active, strings.TrimSpace(proxy), nil
}

func (s *Service) fetchTGChannel(ctx context.Context, ch TGChannelState, proxy string, since int64, limit int) ([]TGChannelMessage, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return s.telegram.FetchChannelMessages(fetchCtx, TGChannelConfig{Name: ch.Name, URL: ch.URL, Enabled: true, Proxy: proxy}, since, limit)
}

func tgCanReplay(rec TGMatchRecord) bool {
	return rec.Status != "transferred" && rec.Status != "transfer_pending" && rec.Status != "transfer_failed" &&
		(rec.DryRun || rec.Status == "dry_run_matched" || rec.Status == "dry_run" || rec.Status == string(resources.TGGapDeferred))
}

func tgReplayMessage(rec TGMatchRecord) TGChannelMessage {
	text, _ := rec.Detail["raw_excerpt"].(string)
	if rec.Title != "" && rec.Episode > 0 {
		text = fmt.Sprintf("%s S%02dE%02d", rec.Title, rec.Season, rec.Episode)
	}
	return TGChannelMessage{Channel: rec.Channel, MessageID: rec.MessageID, Text: text, ShareURLs: []string{rec.ShareURL}}
}

func tgDryRunReplay(records []TGMatchRecord, fetched []TGChannelMessage) []TGChannelMessage {
	seen := make(map[int64]bool, len(fetched))
	for _, post := range fetched {
		seen[post.MessageID] = true
	}
	var replay []TGChannelMessage
	for _, record := range records {
		if tgCanReplay(record) && !seen[record.MessageID] {
			replay = append(replay, tgReplayMessage(record))
		}
	}
	return replay
}

func (s *Service) processTGScanPost(ctx context.Context, channel string, msg TGChannelMessage, prior TGMatchRecord, dry, retry bool) (TGMatchRecord, error) {
	release, strict := resources.ParseTGRelease(msg.Text, msg.ShareURLs)
	share := firstShareURL(msg)
	if share == "" {
		return TGMatchRecord{}, nil
	}
	now := formatSQLiteTime(s.nowFn())
	rec := TGMatchRecord{DedupeKey: fmt.Sprintf("%s:%d", channel, msg.MessageID), Channel: channel, MessageID: msg.MessageID,
		ShareURL: share, MatchKind: "channel_share", Status: "matched", DryRun: dry, CreatedAt: now, UpdatedAt: now}
	if dry {
		rec.Status = "dry_run_matched"
	}
	if prior.CreatedAt != "" {
		rec.CreatedAt = prior.CreatedAt
	}
	if strict {
		rec.ShareURL, rec.Title, rec.Season, rec.Episode = release.ShareURL, release.Title, release.Season, release.Episode
		outcome, err := s.tgGapProcessor(cloud115.WithTransferSource(ctx, tgMonitorID), release, dry)
		if err != nil {
			return TGMatchRecord{}, err
		}
		if outcome != "" {
			rec.MatchKind = "gap"
			if !dry {
				rec.Status = string(outcome)
			}
		}
		if !dry && outcome == resources.TGGapDeferred {
			if retry {
				return prior, errTGTransferDeferred
			}
			attempts := 0
			if prior.Status == string(resources.TGGapDeferred) {
				switch n := prior.Detail["defer_attempts"].(type) {
				case int:
					attempts = n
				case float64:
					attempts = int(n)
				}
				attempts++
			}
			rec.Detail = map[string]any{"defer_attempts": attempts}
			if attempts >= tgDeferredReplayLimit {
				rec.Status = string(resources.TGGapFailed)
			}
		}
	}
	if dry && retry {
		return rec, nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return rec, s.store.saveTGMatch(writeCtx, rec)
}

// TGGapSource snapshots the enabled channel list and lazily fetches it once
// for the whole gap run. Its cursor is independent of the monitoring cursor.
func (s *Service) TGGapSource(ctx context.Context) (resources.Searcher, error) {
	def, err := s.GetPlugin(ctx, tgMonitorID)
	if err != nil {
		return nil, err
	}
	if !def.Enabled || s.telegram == nil || !s.telegram.Configured() ||
		!s.configBool(ctx, tgMonitorID, "enable_115", true) || s.configBool(ctx, tgMonitorID, "dry_run", false) {
		return nil, nil
	}
	channels, proxy, err := s.activeTGChannels(ctx)
	if err != nil || len(channels) == 0 {
		return nil, err
	}
	limit := min(max(s.configInt(ctx, tgMonitorID, "initial_limit", 20), 1), 200)
	var loaded bool
	var releases []resources.TGRelease
	var fetchFailed bool
	return func(ctx context.Context, q resources.Query) ([]map[string]any, error) {
		if !loaded {
			loaded = true
			type episodeShare struct {
				code            string
				season, episode int
			}
			keyOf := func(release resources.TGRelease) episodeShare {
				return episodeShare{resources.TG115ShareCode(release.ShareURL), release.Season, release.Episode}
			}
			seen := make(map[episodeShare]bool)
			failed := make(map[episodeShare]bool)
			add := func(post TGChannelMessage, terminal bool) {
				if release, ok := resources.ParseTGRelease(post.Text, post.ShareURLs); ok {
					key := keyOf(release)
					if terminal {
						failed[key] = true
					} else if !seen[key] {
						seen[key] = true
						releases = append(releases, release)
					}
				}
			}
			fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			for _, ch := range channels {
				if fetchCtx.Err() != nil {
					fetchFailed = true
					break
				}
				posts, err := s.fetchTGChannel(fetchCtx, ch, proxy, 0, limit)
				if err != nil {
					fetchFailed = true
				}
				for i := len(posts) - 1; i >= 0; i-- {
					add(posts[i], false)
				}
				// Reuse older observations for these same configured channels.
				records, err := s.store.listTGMatches(fetchCtx, ch.Name, "", 200)
				if err != nil {
					fetchFailed = true
				}
				for _, rec := range records {
					add(tgReplayMessage(rec), rec.Status == string(resources.TGGapFailed))
				}
			}
			releases = slices.DeleteFunc(releases, func(release resources.TGRelease) bool { return failed[keyOf(release)] })
		}
		var items []map[string]any
		for _, release := range releases {
			if slices.Contains(q.Episodes, release.Episode) && release.Matches(q.Title, q.Season, release.Episode) {
				items = append(items, map[string]any{"tg_release": release})
			}
		}
		if len(items) == 0 && fetchFailed {
			return nil, resources.Failed
		}
		return items, nil
	}, nil
}

// TransferTGGap uses the same 115 destination and receipt observer for both
// automated callers. Preflight failures are safe to release for a later run.
func (s *Service) TransferTGGap(ctx context.Context, release resources.TGRelease) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, tgMonitorID)
	drive, driveErr := s.GetPlugin(ctx, "cloud115")
	if err != nil || driveErr != nil || !def.Enabled || !drive.Enabled || s.IsCloud115DryRun(ctx) ||
		!s.configBool(ctx, tgMonitorID, "enable_115", true) || s.cloud115 == nil || !s.cloud115.Configured() || ctx.Err() != nil {
		return nil, resources.ErrTransferNotStarted
	}
	if resources.TG115ShareCode(release.ShareURL) == "" {
		return nil, errors.Join(resources.ErrTransferNotStarted, resources.TGShareInvalid)
	}
	verified, ok := s.cloud115.(interface {
		TransferVerifiedTGShare(context.Context, resources.TGRelease, string) error
	})
	if !ok {
		return nil, resources.ErrTransferNotStarted
	}
	cid := strings.TrimSpace(s.configString(ctx, tgMonitorID, "target_cid", ""))
	if cid == "" || cid == "0" {
		var err error
		cid, _, err = s.cloud115Target(ctx, false)
		if err != nil || cid == "" || cid == "0" {
			return nil, resources.ErrTransferNotStarted
		}
		cid, _ = s.ResolveCloud115CategoryCID(ctx, cid, "tv")
	}
	if err := verified.TransferVerifiedTGShare(ctx, release, cid); err != nil {
		if errors.Is(err, resources.ErrTransferNotStarted) {
			switch reason := resources.Reason(err); reason {
			case resources.NoMatch, resources.TGShareInvalid, resources.RateLimited:
				return nil, errors.Join(resources.ErrTransferNotStarted, reason)
			}
			return nil, resources.ErrTransferNotStarted
		}
		return nil, errors.New("TG 115 transfer outcome unconfirmed")
	}
	return map[string]any{"transferred": true}, nil
}
