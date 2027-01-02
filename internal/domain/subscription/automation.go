package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

type AutoRunnerConfig struct {
	Enabled         bool `json:"enabled"`
	IntervalMinutes int  `json:"interval_minutes"`
	MaxPerRun       int  `json:"max_per_run"`
	CooldownMinutes int  `json:"cooldown_minutes"`
}

type SeasonInventory struct {
	Present          []int
	Heights          map[int]int
	EpisodeQualities map[int]LibraryQuality
	Aired            []int
	Total            int
	Ended            bool
	Ongoing          bool
}

type AutoRunnerHandlers struct {
	WithRunSlot     func(context.Context, func(context.Context)) error
	MovieInLibrary  func(context.Context, int64) (bool, error)
	MovieQuality    func(context.Context, int64) (LibraryQuality, error)
	SeasonInventory func(context.Context, int64, int) (SeasonInventory, error)
	WashPTSearch    func(context.Context, ContentSubscription, int, int, *SeasonInventory, string, bool) (WashChannelOutcome, error)
	SyncRequests    func(context.Context) error
	RequestComplete func(context.Context, string) error
	RequestTransfer func(context.Context, ContentSubscription, TransferOutcome) error
}

type libraryInspection struct {
	episodes []int
	heights  map[int]int
	missing  []int
	ended    bool
	complete bool
}

func (s *Service) GetAutoRunnerConfig(ctx context.Context) (AutoRunnerConfig, error) {
	var cfg AutoRunnerConfig
	err := s.store.reader.QueryRowContext(ctx, `SELECT enabled, interval_minutes, max_per_run, cooldown_minutes
		FROM subscription_auto_config WHERE id = 1`).Scan(&cfg.Enabled, &cfg.IntervalMinutes, &cfg.MaxPerRun, &cfg.CooldownMinutes)
	return cfg, err
}

func (s *Service) UpdateAutoRunnerConfig(ctx context.Context, cfg AutoRunnerConfig) (AutoRunnerConfig, error) {
	if cfg.IntervalMinutes < 1 || cfg.IntervalMinutes > 1440 || cfg.MaxPerRun < 1 || cfg.MaxPerRun > 100 ||
		cfg.CooldownMinutes < 1 || cfg.CooldownMinutes > 10080 {
		return cfg, fmt.Errorf("%w: 巡检间隔、单轮上限或冷却时间超出范围", ErrInvalidArgument)
	}
	_, err := s.store.writer.ExecContext(ctx, `UPDATE subscription_auto_config
		SET enabled = ?, interval_minutes = ?, max_per_run = ?, cooldown_minutes = ? WHERE id = 1`,
		cfg.Enabled, cfg.IntervalMinutes, cfg.MaxPerRun, cfg.CooldownMinutes)
	return cfg, err
}

// StartContentAutoScheduler owns the bounded polling and webhook wake lifecycle.
func (s *Service) StartContentAutoScheduler(ctx context.Context, handlers AutoRunnerHandlers) {
	s.autoMu.Lock()
	if s.autoCancel != nil {
		s.autoMu.Unlock()
		return
	}
	s.autoHandlers = handlers
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.autoCancel = cancel
	s.autoDone = done
	s.autoMu.Unlock()
	go func() {
		var fbzWG sync.WaitGroup
		defer func() {
			fbzWG.Wait()
			close(done)
		}()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		startupFBZTimer := time.NewTimer(5 * time.Second)
		defer startupFBZTimer.Stop()
		var last time.Time
		var lastWash time.Time
		var lastFBZSync time.Time
		triggerFBZSync := func() {
			if s.fbzBgSyncing.Load() {
				return
			}
			fbzWG.Add(1)
			go func() {
				defer fbzWG.Done()
				s.syncFBZSubscriptionsBestEffort(runCtx)
			}()
		}
		for {
			select {
			case <-runCtx.Done():
				return
			case <-startupFBZTimer.C:
				lastFBZSync = s.nowFn()
				triggerFBZSync()
			case <-ticker.C:
				now := s.nowFn()
				if s.fbzSubscriptions != nil && s.fbzSubscriptions.Configured() && now.Sub(lastFBZSync) >= 5*time.Minute {
					lastFBZSync = now
					triggerFBZSync()
				}
				cfg, err := s.GetAutoRunnerConfig(runCtx)
				if err == nil && now.Sub(last) >= time.Duration(cfg.IntervalMinutes)*time.Minute {
					last = now
					s.withAutoRunSlot(runCtx, func(slotCtx context.Context) { s.runScheduledContentCheck(slotCtx, cfg) })
				}
				washCfg, wErr := s.GetWashConfig(runCtx)
				if wErr == nil && washCfg.Enabled && now.Sub(lastWash) >= time.Duration(washCfg.IntervalMinutes)*time.Minute {
					lastWash = now
					s.withAutoRunSlot(runCtx, func(slotCtx context.Context) {
						if _, runErr := s.RunWash(slotCtx, WashRunRequest{automatic: true}); runErr != nil && slotCtx.Err() == nil && s.logger != nil {
							s.logger.Warn("自动洗版巡检失败", "error", runErr)
						}
					})
				}
				s.Assistant().Tick(runCtx)
			case <-s.libraryWake:
				s.withAutoRunSlot(runCtx, func(slotCtx context.Context) { s.reconcileOnWake(slotCtx, false) })
			case <-s.requestWake:
				s.withAutoRunSlot(runCtx, func(slotCtx context.Context) { s.runOnWake(slotCtx, true) })
			case <-s.autoManualWake:
				s.withAutoRunSlot(runCtx, func(slotCtx context.Context) { s.runOnWake(slotCtx, false) })
			}
		}
	}()
}

func (s *Service) withAutoRunSlot(ctx context.Context, run func(context.Context)) {
	if s.autoHandlers.WithRunSlot == nil {
		run(ctx)
		return
	}
	if err := s.autoHandlers.WithRunSlot(ctx, run); err != nil && ctx.Err() == nil && s.logger != nil {
		s.logger.Warn("订阅巡检通道不可用", "error", err)
	}
}

func (s *Service) StopContentAutoScheduler() {
	s.autoMu.Lock()
	cancel := s.autoCancel
	done := s.autoDone
	s.autoCancel = nil
	s.autoDone = nil
	s.autoMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Service) NotifyLibraryAdded() {
	select {
	case s.libraryWake <- struct{}{}:
	default:
	}
}

func (s *Service) WakeRequestSubscriptions() {
	select {
	case s.requestWake <- struct{}{}:
	default:
	}
}

func (s *Service) WakeAutoContentCheck() {
	if s == nil {
		return
	}
	select {
	case s.autoManualWake <- struct{}{}:
	default:
	}
}

func (s *Service) runScheduledContentCheck(ctx context.Context, cfg AutoRunnerConfig) {
	if s.autoHandlers.SyncRequests != nil {
		if err := s.autoHandlers.SyncRequests(ctx); err != nil && s.logger != nil {
			s.logger.Warn("求片订阅同步失败", "error", err)
		}
	}
	s.syncFBZSubscriptionsBestEffort(ctx)
	s.reconcileOnWake(ctx, false)
	s.runOnWake(ctx, !cfg.Enabled)
}

func (s *Service) reconcileOnWake(ctx context.Context, requestsOnly bool) {
	if err := s.reconcileSubscriptionsWithLibrary(ctx, requestsOnly); err != nil && ctx.Err() == nil && s.logger != nil {
		s.logger.Warn("订阅入库核销失败", "error", err)
	}
	if !requestsOnly && ctx.Err() == nil {
		s.reconcileWashPendingCompletion(ctx)
	}
}

func (s *Service) runOnWake(ctx context.Context, requestsOnly bool) {
	if _, err := s.runContentAuto(ctx, requestsOnly); err != nil && ctx.Err() == nil && s.logger != nil {
		s.logger.Warn("115 订阅巡检失败", "error", err)
	}
}

func (s *Service) activeContentIDs(ctx context.Context, due, requestsOnly bool, limit int) ([]int64, error) {
	query := `SELECT id FROM content_subscriptions WHERE enabled = 1 AND status = 'active'`
	var args []any
	if requestsOnly {
		query += " AND source_tag = 'request'"
	}
	if due {
		query += " AND (next_check_at = '' OR julianday(next_check_at) <= julianday(?))"
		args = append(args, s.store.nowText())
	}
	query += " ORDER BY (source_tag = 'request') DESC, (source_tag = 'fbz_subscription' AND last_checked_at = '') DESC, next_check_at, id"
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := s.store.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) inspectSubscription(ctx context.Context, sub ContentSubscription) (libraryInspection, error) {
	var result libraryInspection
	if sub.TMDBID <= 0 {
		return result, errors.New("缺少 TMDB ID，无法核对媒体库")
	}
	if sub.MediaType == "movie" {
		if s.autoHandlers.MovieInLibrary == nil {
			return result, fmt.Errorf("未配置 FBZ/Emby 媒体库")
		}
		var err error
		result.complete, err = s.autoHandlers.MovieInLibrary(ctx, sub.TMDBID)
		return result, err
	}
	if s.autoHandlers.SeasonInventory == nil || sub.Season <= 0 {
		return result, fmt.Errorf("未配置剧集入库查询或缺少季号")
	}
	inv, err := s.autoHandlers.SeasonInventory(ctx, sub.TMDBID, sub.Season)
	if err != nil {
		return result, err
	}
	result.episodes = slices.Clone(inv.Present)
	slices.Sort(result.episodes)
	result.episodes = slices.Compact(result.episodes)
	result.heights = inv.Heights
	result.ended = inv.Ended
	targets, err := s.requestEpisodeTargets(ctx, sub)
	if err != nil {
		return result, err
	}
	start := max(1, sub.StartEpisode)
	for _, ep := range inv.Aired {
		if ep >= start && (len(targets) == 0 || slices.Contains(targets, ep)) && !slices.Contains(result.episodes, ep) {
			result.missing = append(result.missing, ep)
		}
	}
	if len(targets) > 0 {
		result.complete = !slices.ContainsFunc(targets, func(ep int) bool {
			return !slices.Contains(result.episodes, ep)
		})
	} else {
		seasonTotal := inv.Total
		if seasonTotal <= 0 {
			seasonTotal = sub.TotalEpisodes
		}
		result.complete = !inv.Ongoing && isTVEpisodesComplete(sub.StartEpisode, seasonTotal, result.episodes)
	}
	if len(result.episodes) == 0 {
		result.episodes = []int{}
	}
	episodes, _ := json.Marshal(result.episodes)
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE content_subscriptions
		SET downloaded_episodes_json = ?,
			total_episodes = CASE WHEN ? > 0 THEN ? ELSE total_episodes END,
			updated_at = CASE
				WHEN downloaded_episodes_json != ? OR (? > 0 AND total_episodes != ?) THEN ?
				ELSE updated_at
			END
		WHERE id = ? AND media_type = 'tv' AND tmdb_id = ? AND season = ?`,
		string(episodes), inv.Total, inv.Total,
		string(episodes), inv.Total, inv.Total, s.store.nowText(),
		sub.ID, sub.TMDBID, sub.Season)
	if err != nil {
		return result, err
	}
	if sub.SourceTag == "request" {
		_, err = tx.ExecContext(ctx, `UPDATE subscription_request_links SET ready = (
			json_array_length(episodes_json) > 0 AND NOT EXISTS (
				SELECT 1 FROM json_each(episodes_json) AS target
				WHERE target.value NOT IN (SELECT value FROM json_each(?))
			)
		) WHERE subscription_id = ? AND fulfilled = 0`, string(episodes), sub.ID)
		if err != nil {
			return result, err
		}
	}
	return result, tx.Commit()
}

func (s *Service) completeSubscription(ctx context.Context, id int64) error {
	sub, err := s.store.GetContent(ctx, id)
	if err != nil {
		return err
	}
	if sub != nil && sub.Status == StatusActive {
		if allow, vetoReason := s.Assistant().EvaluateCompletionGate(ctx, *sub); !allow {
			if vetoReason != "" {
				_, _ = s.store.writer.ExecContext(ctx, `UPDATE content_subscriptions SET last_error = ? WHERE id = ? AND status = ?`,
					vetoReason, id, StatusActive)
			}
			return nil
		}
	}
	res, err := s.store.writer.ExecContext(ctx, `UPDATE content_subscriptions SET status = ?, enabled = 0,
		last_error = '', next_check_at = '', updated_at = ? WHERE id = ? AND status = ?`,
		StatusWashPending, s.store.nowText(), id, StatusActive)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		_ = s.Assistant().OnEnteredWashPending(ctx, id)
	}
	if clearErr := s.store.ClearCloudTransfersForSubscription(ctx, id); clearErr != nil && s.logger != nil {
		s.logger.Warn("清理已完成订阅的 115 在途预留失败", "subscription_id", id, "error", clearErr)
	}
	s.reconcileFBZSubscriptionStates(ctx)
	return nil
}

// ReconcileSubscriptionsWithLibrary updates actual inventory and completes
// series only when their requested endpoints are present.
func (s *Service) ReconcileSubscriptionsWithLibrary(ctx context.Context) error {
	return s.reconcileSubscriptionsWithLibrary(ctx, false)
}

func (s *Service) reconcileSubscriptionsWithLibrary(ctx context.Context, requestsOnly bool) error {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	ids, err := s.activeContentIDs(ctx, false, requestsOnly, 0)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		sub, err := s.store.GetContent(ctx, id)
		if err == nil {
			var inv libraryInspection
			inv, err = s.inspectSubscription(ctx, *sub)
			if err == nil && inv.complete {
				err = s.completeSubscription(ctx, id)
			}
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, fmt.Errorf("订阅 %d: %w", id, err))
		}
	}
	s.reconcileFBZSubscriptionStates(ctx)
	return errors.Join(errors.Join(errs...), s.reportCompletedRequests(ctx))
}

func (s *Service) runContentAuto(ctx context.Context, requestsOnly bool) (int, error) {
	if !s.autoRunning.CompareAndSwap(false, true) {
		// Keep an approval wake pending if another HTTP or scheduled run owns the dispatcher.
		if requestsOnly {
			s.autoRetryRequests.Store(true)
			if !s.autoRunning.Load() && s.autoRetryRequests.Swap(false) {
				s.WakeRequestSubscriptions()
			}
		}
		return 0, ErrAutoRunInProgress
	}
	defer func() {
		s.autoRunning.Store(false)
		if s.autoRetryRequests.Swap(false) {
			s.WakeRequestSubscriptions()
		}
	}()
	cfg, err := s.GetAutoRunnerConfig(ctx)
	if err != nil {
		return 0, err
	}
	ids, err := s.activeContentIDs(ctx, true, requestsOnly, cfg.MaxPerRun)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if err := s.runContentOnce(ctx, id, cfg); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, fmt.Errorf("订阅 %d: %w", id, err))
		}
	}
	if requestsOnly && len(ids) == cfg.MaxPerRun && len(errs) == 0 {
		s.WakeRequestSubscriptions()
	}
	s.reconcileFBZSubscriptionStates(ctx)
	return len(ids), errors.Join(errors.Join(errs...), s.reportCompletedRequests(ctx))
}

func (s *Service) runContentOnce(ctx context.Context, id int64, cfg AutoRunnerConfig) error {
	sub, err := s.store.GetContent(ctx, id)
	if err != nil || !sub.Enabled || sub.Status != StatusActive {
		return err
	}
	inv, err := s.inspectSubscription(ctx, *sub)
	if err == nil && inv.complete {
		return s.completeSubscription(ctx, id)
	}
	var provider, detail string
	matched := false
	switch {
	case err != nil:
		detail = "入库核对失败：" + err.Error()
	case sub.MediaType == "movie" && sub.Year > s.nowFn().Year():
		detail = fmt.Sprintf("未上映电影 (%d)，暂缓自动搜索", sub.Year)
	case sub.MediaType == "tv" && len(inv.missing) == 0:
		detail = "暂无已开播的缺失集数"
	default:
		if dlPending, dlReason := s.Assistant().HasDownloadPending(ctx, *sub); dlPending {
			detail = dlReason
			break
		}
		if blocked, reason := s.CheckCloudFulfilledOrInFlight(ctx, *sub, sub.Season, 0, 0); blocked {
			detail = reason
			break
		}
		res, searchErr := s.SearchContent(ctx, id, SearchContentRequest{AutoTransfer: true, inspection: &inv})
		if searchErr != nil {
			err = searchErr
			detail = "巡检搜索失败"
		} else {
			detail = searchAttemptSummary(res)
			if hit := res.Transfer; hit != nil {
				if hit.Success && !hit.DryRun {
					provider, matched, detail = hit.Provider, true, ""
					if sub.SourceTag == "request" && s.autoHandlers.RequestTransfer != nil {
						err = s.autoHandlers.RequestTransfer(ctx, *sub, *hit)
					}
				} else if hit.Error != "" {
					detail = strings.TrimSpace(detail + " / " + hit.Error)
				}
			}
		}
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now := s.nowFn().UTC()
	next := now.Add(time.Duration(cfg.CooldownMinutes) * time.Minute)
	_, recordErr := s.store.writer.ExecContext(writeCtx, `UPDATE content_subscriptions SET
		last_checked_at = ?, next_check_at = ?, last_error = ?,
		updated_at = CASE WHEN ? THEN ? ELSE updated_at END,
		match_count = match_count + ?,
		last_matched_at = CASE WHEN ? THEN ? ELSE last_matched_at END,
		last_provider = CASE WHEN ? THEN ? ELSE last_provider END
		WHERE id = ? AND status = 'active'`, now.Format(time.RFC3339Nano), next.Format(time.RFC3339Nano), detail,
		matched, now.Format(time.RFC3339Nano),
		boolAsInt(matched), matched, now.Format(time.RFC3339Nano), matched, provider, id)
	return errors.Join(err, recordErr)
}

func boolAsInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func searchAttemptSummary(res *SearchContentResponse) string {
	if len(res.AttemptedProviders) == 0 {
		return "没有启用的可用资源源"
	}
	var parts []string
	names := map[string]string{"aiying": "爱影", "hdhive": "影巢", "tg_monitor": "TG", "hhkan": "好好看"}
	reasons := map[string]string{"no_match": "无匹配", "disabled": "未启用", "timeout": "超时", "unauthorized": "未授权", "search_failed": "搜索失败", "points_exceeded": "超过积分上限"}
	for _, key := range res.AttemptedProviders {
		display, reason := names[key], res.ProviderReasons[key]
		if display == "" {
			display = key
		}
		if label := reasons[reason]; label != "" {
			reason = label
		}
		if reason == "" || reason == "ok" {
			reason = "未选中可转存资源"
		}
		parts = append(parts, display+"："+reason)
	}
	return strings.Join(parts, " / ")
}

func (s *Service) requestEpisodeTargets(ctx context.Context, sub ContentSubscription) ([]int, error) {
	if sub.SourceTag != "request" {
		return nil, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT episodes_json FROM subscription_request_links WHERE subscription_id = ?`, sub.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []int
	for rows.Next() {
		var raw string
		var episodes []int
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &episodes); err != nil {
			return nil, err
		}
		if len(episodes) == 0 {
			return nil, nil
		}
		targets = append(targets, episodes...)
	}
	return targets, rows.Err()
}

func (s *Service) reportCompletedRequests(ctx context.Context) error {
	if s.autoHandlers.RequestComplete == nil {
		return nil
	}
	s.requestReportMu.Lock()
	defer s.requestReportMu.Unlock()
	rows, err := s.store.reader.QueryContext(ctx, `SELECT l.external_ref FROM subscription_request_links l
		JOIN content_subscriptions c ON c.id = l.subscription_id
		GROUP BY l.external_ref HAVING MIN(c.status IN ('completed', 'wash_pending') OR l.ready = 1) = 1 AND MIN(l.fulfilled) = 0`)
	if err != nil {
		return err
	}
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, ref)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, ref := range refs {
		err := s.autoHandlers.RequestComplete(ctx, ref)
		if err == nil {
			_, err = s.store.writer.ExecContext(ctx, `UPDATE subscription_request_links SET fulfilled = 1 WHERE external_ref = ?`, ref)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// RequestSubscription links a portal or FBZ approval to one media/season card.
type RequestSubscription struct {
	ExternalRef   string
	RequesterName string
	Title         string
	OriginalTitle string
	PosterPath    string
	Overview      string
	MediaType     string
	TMDBID        int64
	Season        int
	Year          int
	Episodes      []int
	Waiting       bool
}

func (s *Service) BridgeRequestSubscriptions(ctx context.Context, entries []RequestSubscription) error {
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var wake bool
	for _, entry := range entries {
		added, err := s.bridgeRequestSubscription(ctx, tx, entry)
		if err != nil {
			return err
		}
		wake = wake || added
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if wake {
		s.WakeRequestSubscriptions()
		s.NotifyLibraryAdded()
	}
	return nil
}

func (s *Service) OwnsRequest(ctx context.Context, tmdbID int64, mediaType string, season int) (bool, error) {
	var owned bool
	mediaType, season = NormalizeRequestMediaType(mediaType, season)
	err := s.store.reader.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM content_subscriptions c
		JOIN subscription_request_links l ON l.subscription_id = c.id
		WHERE c.tmdb_id = ? AND c.media_type = ? AND c.season = ? AND c.source_tag = 'request')`,
		tmdbID, mediaType, season).Scan(&owned)
	return owned, err
}

// NormalizeRequestMediaType maps hall request types and seasons to a subscription identity.
func NormalizeRequestMediaType(mediaType string, season int) (string, int) {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "tv", "series", "show", "episode":
		return "tv", max(1, season)
	case "":
		if season > 0 {
			return "tv", season
		}
	}
	return "movie", 0
}

func (s *Service) CancelRequestSubscription(ctx context.Context, ref string) error {
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 0, status = 'paused', next_check_at = '', updated_at = ?
		WHERE source_tag = 'request' AND status = 'active' AND id IN (
			SELECT subscription_id FROM subscription_request_links WHERE external_ref = ?
		) AND id NOT IN (SELECT subscription_id FROM subscription_request_links WHERE external_ref != ?)`,
		s.store.nowText(), ref, ref); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE content_subscriptions SET external_ref = COALESCE((
		SELECT MIN(external_ref) FROM subscription_request_links WHERE subscription_id = content_subscriptions.id AND external_ref != ?
	), '') WHERE external_ref = ? AND id IN (SELECT subscription_id FROM subscription_request_links WHERE external_ref = ?)`,
		ref, ref, ref); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM subscription_request_links WHERE external_ref = ?", ref); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) bridgeRequestSubscription(ctx context.Context, tx *sql.Tx, entry RequestSubscription) (bool, error) {
	if entry.ExternalRef == "" || entry.TMDBID < 1 || entry.Title == "" {
		return false, ErrInvalidArgument
	}
	entry.MediaType, entry.Season = NormalizeRequestMediaType(entry.MediaType, entry.Season)
	now := s.store.nowText()
	next := ""
	if entry.Waiting {
		next = s.nowFn().UTC().Add(2 * time.Hour).Format(time.RFC3339Nano)
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO content_subscriptions
		(title, original_title, poster_path, overview, media_type, tmdb_id, season, year, source_tag, external_ref, requester_name, rule_template_id, next_check_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'request', ?, ?, (SELECT id FROM subscription_rule_templates WHERE is_default = 1
			AND media_type IN (?, 'all') ORDER BY (media_type = ?) DESC, id LIMIT 1), ?, ?, ?)
		ON CONFLICT(media_type, tmdb_id, season) WHERE tmdb_id > 0 DO UPDATE SET
			source_tag = 'request',
			requester_name = CASE WHEN requester_name = '' THEN excluded.requester_name ELSE requester_name END
		RETURNING id`, entry.Title, entry.OriginalTitle, entry.PosterPath, entry.Overview, entry.MediaType, entry.TMDBID, entry.Season, entry.Year,
		entry.ExternalRef, entry.RequesterName, entry.MediaType, entry.MediaType, next, now, now).Scan(&id)
	if err != nil {
		return false, err
	}
	episodes, _ := json.Marshal(entry.Episodes)
	result, err := tx.ExecContext(ctx, `INSERT INTO subscription_request_links (external_ref, subscription_id, episodes_json)
		VALUES (?, ?, ?) ON CONFLICT(external_ref, subscription_id) DO UPDATE SET episodes_json = excluded.episodes_json, ready = 0
		WHERE fulfilled = 0 AND episodes_json != excluded.episodes_json`, entry.ExternalRef, id, string(episodes))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 1, status = 'active',
		external_ref = CASE WHEN external_ref = '' THEN ? ELSE external_ref END, next_check_at = ?, updated_at = ? WHERE id = ?`,
		entry.ExternalRef, next, now, id)
	return err == nil, err
}
