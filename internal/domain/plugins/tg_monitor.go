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
	"mediahub-go/internal/platform/logx"
)

const tgMonitorID = "tg_channel_monitor"
const tgDeferredReplayLimit = 3

// SetTGGapProcessor connects channel scans to the library's episode reservations.
func (s *Service) SetTGGapProcessor(fn func(context.Context, resources.TGRelease, bool) (resources.TGGapStatus, error)) {
	s.tgGapProcessor = fn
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
	if plain, ok := s.cipher.decrypt(proxy); ok {
		proxy = plain
	} else {
		proxy = ""
	}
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
	if text == "" && rec.Title != "" && rec.Episode > 0 {
		text = fmt.Sprintf("%s S%02dE%02d", rec.Title, rec.Season, rec.Episode)
	}
	passcode, _ := rec.Detail["passcode"].(string)
	year, _ := rec.Detail["year"].(string)
	mediaType, _ := rec.Detail["media_type"].(string)
	msg := TGChannelMessage{Channel: rec.Channel, MessageID: rec.MessageID, Text: text, ShareURLs: []string{rec.ShareURL},
		Passcode: passcode, TMDBID: rec.TMDBID, Year: year, MediaType: mediaType, Season: rec.Season, Episode: rec.Episode}
	if text == "" {
		msg.Title = rec.Title
	}
	return msg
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
	msg.ShareURLs = tgShareLinks(msg)
	release, strict := resources.ParseTGRelease(msg.Text, msg.ShareURLs)
	share := firstShareURL(msg)
	if share == "" {
		return TGMatchRecord{}, nil
	}
	now := formatSQLiteTime(s.nowFn())
	rec := TGMatchRecord{DedupeKey: fmt.Sprintf("%s:%d", channel, msg.MessageID), Channel: channel, MessageID: msg.MessageID,
		ShareURL: share, MatchKind: "channel_share", Status: "matched", DryRun: dry, CreatedAt: now, UpdatedAt: now, Detail: map[string]any{}}
	if dry {
		rec.Status = "dry_run_matched"
	}
	if prior.CreatedAt != "" {
		rec.CreatedAt = prior.CreatedAt
	}
	var outcome resources.TGGapStatus
	if strict {
		rec.ShareURL, rec.Title, rec.Season, rec.Episode = release.ShareURL, release.Title, release.Season, release.Episode
	}
	ctx = cloud115.WithTransferSource(ctx, tgMonitorID)
	if strict && s.tgGapProcessor != nil && s.configBool(ctx, tgMonitorID, "enable_115", true) {
		var err error
		outcome, err = s.tgGapProcessor(ctx, release, dry)
		if err != nil {
			return TGMatchRecord{}, err
		}
		if outcome != "" {
			rec.MatchKind = "gap"
		}
	}
	if outcome == "" && s.gapMatcher != nil {
		rec.Detail["raw_excerpt"] = boundedTGExcerpt(logx.RedactInlineSecrets(reTGPasscodeInText.ReplaceAllString(msg.Text, "${1}[REDACTED]${3}")))
		var err error
		outcome, err = s.processTGIngestTarget(ctx, &rec, msg, release, strict)
		if err != nil {
			return TGMatchRecord{}, err
		}
	}
	if !dry && outcome != "" {
		rec.Status = string(outcome)
	}
	if !dry && outcome == resources.TGGapDeferred {
		if retry {
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := s.store.saveTGMatch(writeCtx, prior); err != nil {
				return prior, err
			}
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
		rec.Detail["defer_attempts"] = attempts
		if attempts >= tgDeferredReplayLimit {
			rec.Status = string(resources.TGGapFailed)
		}
	}
	if dry && retry {
		return rec, nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.saveTGMatch(writeCtx, rec); err != nil {
		return rec, err
	}
	if cid, _ := rec.Detail["target_cid"].(string); rec.Status == "transferred" && cid != "" && s.cms != nil && s.cms.Configured() {
		_, _ = s.cms.RebuildSTRM(writeCtx, STRMRebuildRequest{CID: cid, Reason: tgMonitorID + ":" + rec.DedupeKey})
	}
	return rec, nil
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
				if release, ok := resources.ParseTGRelease(post.Text, tgShareLinks(post)); ok {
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
		TransferVerifiedTGShare(context.Context, resources.TGRelease, TGTransferTarget) (string, error)
	})
	if !ok {
		return nil, resources.ErrTransferNotStarted
	}
	cid := strings.TrimSpace(s.configString(ctx, tgMonitorID, "target_cid", ""))
	useCategory := cid == "" || cid == "0"
	if useCategory {
		var err error
		cid, _, err = s.cloud115Target(ctx, false)
		if err != nil || cid == "" || cid == "0" {
			return nil, resources.ErrTransferNotStarted
		}
	}
	_, err = verified.TransferVerifiedTGShare(ctx, release, func(ctx context.Context) string {
		if useCategory {
			categoryCID, _ := s.ResolveCloud115CategoryCID(ctx, cid, "tv")
			return categoryCID
		}
		return cid
	})
	if err != nil {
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
