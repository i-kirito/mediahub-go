package subscription

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RecordManualPause locks a subscription under pause_reason='external' so automated
// wakeups (pre_air, airing_gap, paused_probe, postcheck) never override user intent.
func (a *AssistantService) RecordManualPause(ctx context.Context, subIDs []int64, reason string) error {
	if a == nil || a.sub == nil || a.sub.store == nil || len(subIDs) == 0 {
		return nil
	}
	nowText := a.now().UTC().Format(time.RFC3339Nano)
	for _, id := range subIDs {
		if id <= 0 {
			continue
		}
		ls, err := a.sub.store.GetLifecycleState(ctx, id)
		if err != nil {
			return err
		}
		if ls == nil {
			ls = &SubscriptionLifecycleState{SubscriptionID: id}
		}
		ls.PauseReason = PauseReasonExternal
		ls.ManagedPaused = false
		ls.PausedSinceAt = nowText
		ls.WakeAt = ""
		ls.NextProbeAt = ""
		ls.LastReason = firstNonEmpty(reason, "手动暂停")
		if err := a.sub.store.UpsertLifecycleState(ctx, *ls); err != nil {
			return err
		}
	}
	return nil
}

// RecordManualResume clears any external or managed pause lock and refreshes
// last_download_activity_at so no_download does not immediately re-pause the item.
func (a *AssistantService) RecordManualResume(ctx context.Context, subIDs []int64) error {
	if a == nil || a.sub == nil || a.sub.store == nil || len(subIDs) == 0 {
		return nil
	}
	nowText := a.now().UTC().Format(time.RFC3339Nano)
	for _, id := range subIDs {
		if id <= 0 {
			continue
		}
		ls, err := a.sub.store.GetLifecycleState(ctx, id)
		if err != nil {
			return err
		}
		if ls == nil {
			ls = &SubscriptionLifecycleState{SubscriptionID: id}
		}
		ls.PauseReason = PauseReasonNone
		ls.ManagedPaused = false
		ls.PausedSinceAt = ""
		ls.WakeAt = ""
		ls.NextProbeAt = ""
		ls.Archived = false
		ls.LastDownloadActivityAt = nowText
		ls.LastReason = "手动恢复追踪"
		if err := a.sub.store.UpsertLifecycleState(ctx, *ls); err != nil {
			return err
		}
	}
	return nil
}

// ApplyPauseDecision applies strict priority arbitration:
// external (500) > auto_source (400) > pre_air (300) > airing_gap (200) > no_download (100).
// External/manual pauses are NEVER overridden or auto-resumed.
func (a *AssistantService) ApplyPauseDecision(
	ctx context.Context,
	sub ContentSubscription,
	desiredReason string,
	wakeAt string,
	detail string,
	archive bool,
	dryRun bool,
) (changed string, err error) {
	ls, err := a.sub.store.GetLifecycleState(ctx, sub.ID)
	if err != nil {
		return "", err
	}
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
	}

	// Absolute redline: never override manual/external pauses.
	if ls.PauseReason == PauseReasonExternal && !ls.ManagedPaused {
		return "", nil
	}
	if sub.Status == StatusPaused && !ls.ManagedPaused && ls.PauseReason == "" {
		// Pre-existing paused row before assistant tracking counts as external manual pause.
		ls.PauseReason = PauseReasonExternal
		if !dryRun {
			_ = a.sub.store.UpsertLifecycleState(ctx, *ls)
		}
		return "", nil
	}

	desiredReason = strings.ToLower(strings.TrimSpace(desiredReason))
	if desiredReason == PauseReasonNone {
		// No managed pause requested: wake up if currently managed-paused.
		if sub.Status == StatusPaused && ls.ManagedPaused {
			if dryRun {
				return "would_resume", nil
			}
			nowText := a.now().UTC().Format(time.RFC3339Nano)
			if _, uErr := a.sub.store.writer.ExecContext(ctx, `
				UPDATE content_subscriptions
				SET status = ?, enabled = 1, last_error = '', updated_at = ?
				WHERE id = ? AND status = ?
			`, StatusActive, nowText, sub.ID, StatusPaused); uErr != nil {
				return "", uErr
			}
			ls.PauseReason = PauseReasonNone
			ls.ManagedPaused = false
			ls.PausedSinceAt = ""
			ls.WakeAt = ""
			ls.NextProbeAt = ""
			ls.LastReason = firstNonEmpty(detail, "休眠条件解除，已自动唤醒")
			if err := a.sub.store.UpsertLifecycleState(ctx, *ls); err != nil {
				return "", err
			}
			a.sub.syncFBZResumeForSubscriptionIDs(ctx, []int64{sub.ID})
			return "resumed", nil
		}
		return "", nil
	}

	if PauseReasonPriority(desiredReason) == 0 || desiredReason == PauseReasonExternal {
		return "", nil
	}

	nowText := a.now().UTC().Format(time.RFC3339Nano)
	if sub.Status == StatusPaused && ls.ManagedPaused && ls.PauseReason == desiredReason && ls.WakeAt == wakeAt && ls.Archived == archive {
		return "", nil
	}
	if dryRun {
		return "would_pause", nil
	}
	if sub.Status == StatusActive {
		if _, uErr := a.sub.store.writer.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET status = ?, enabled = 0, next_check_at = '', last_error = ?, updated_at = ?
			WHERE id = ? AND status = ?
		`, StatusPaused, firstNonEmpty(detail, desiredReason), nowText, sub.ID, StatusActive); uErr != nil {
			return "", uErr
		}
	}
	if ls.PausedSinceAt == "" || !ls.ManagedPaused {
		ls.PausedSinceAt = nowText
	}
	ls.PauseReason = desiredReason
	ls.ManagedPaused = true
	ls.WakeAt = wakeAt
	ls.Archived = archive
	ls.LastReason = firstNonEmpty(detail, desiredReason)
	if err := a.sub.store.UpsertLifecycleState(ctx, *ls); err != nil {
		return "", err
	}
	a.sub.syncFBZPauseForSubscriptionIDs(ctx, []int64{sub.ID})
	return "paused", nil
}

// ReconcilePendingSources evaluates pending_judge and download_pending while preserving
// guard_veto until CompletionGuard releases it. Pending subscriptions remain
// content_subscriptions.status='active', enabled=1 so ContentStats and ImportBackup stay consistent.
func (a *AssistantService) ReconcilePendingSources(
	ctx context.Context,
	sub ContentSubscription,
	cfg AssistantConfig,
	meta *TMDBMediaMetadata,
	preAirActive bool,
	policies []ManagementPolicy,
	dryRun bool,
) ([]string, error) {
	ls, err := a.sub.store.GetLifecycleState(ctx, sub.ID)
	if err != nil {
		return nil, err
	}
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
	}
	next := make([]string, 0, 3)

	// 1. pending_judge (TV only, skipped when excluded or covered by pre_air).
	if !IsDomainExcluded(sub, DomainPending, policies) && !preAirActive {
		if pending, reason := a.judgeEpisodePending(ctx, sub, cfg, meta); pending {
			next = append(next, PendingSourceJudge)
			if reason != "" {
				ls.LastReason = reason
			}
		}
	}

	// 2. download_pending (all media types: qB/TR active tasks, 115 cloud transfers, FBZ in-flight).
	dlPending, dlReason := a.hasDownloadPending(ctx, sub)
	if dlPending {
		next = append(next, PendingSourceDownload)
		if dlReason != "" {
			ls.LastReason = dlReason
		}
	}

	// 3. Preserve active guard_veto until CompletionGuard explicitly clears it.
	if slices.Contains(ls.PendingSources, PendingSourceGuard) {
		next = append(next, PendingSourceGuard)
	}

	next = cleanLowerTokens(next)
	if slices.Equal(ls.PendingSources, next) {
		return next, nil
	}
	if dryRun {
		return next, nil
	}
	ls.PendingSources = next
	if len(next) == 0 && strings.HasPrefix(ls.LastReason, "待定") {
		ls.LastReason = "待定来源已全部清空，恢复活跃追踪"
	}
	if err := a.sub.store.UpsertLifecycleState(ctx, *ls); err != nil {
		return nil, err
	}
	return next, nil
}

// judgeEpisodePending implements PendingJudge for TV subscriptions.
func (a *AssistantService) judgeEpisodePending(ctx context.Context, sub ContentSubscription, cfg AssistantConfig, meta *TMDBMediaMetadata) (bool, string) {
	if sub.MediaType != "tv" || meta == nil {
		return false, ""
	}
	if isTMDBStatusEnded(meta.Status) {
		return false, ""
	}
	now := a.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	// 1. Season premiere + auto_tv_pending_days window.
	premiere := firstEpisodeAirDate(meta)
	if !premiere.IsZero() && cfg.AutoTVPendingDays > 0 {
		if !today.Before(premiere) && today.Before(premiere.Add(time.Duration(cfg.AutoTVPendingDays)*24*time.Hour)) {
			return true, fmt.Sprintf("待定：开播后 %d 天观察期内", cfg.AutoTVPendingDays)
		}
	}

	airedCount, _, undatedCount := countEpisodeStats(meta, today)

	// 2. Low episode count threshold.
	if cfg.AutoTVPendingEpisodes > 0 && airedCount > 0 && airedCount < cfg.AutoTVPendingEpisodes {
		return true, fmt.Sprintf("待定：已播集数 %d 低于阈值 %d", airedCount, cfg.AutoTVPendingEpisodes)
	}

	// 3. Season has episode entries without air_date (when not covered by pre_air).
	if cfg.PendingUndatedSeason && undatedCount > 0 {
		return true, fmt.Sprintf("待定：本季存在 %d 集未定档（无播出日期）", undatedCount)
	}

	// 4. Optional volatility consumption from Domain 4.
	if cfg.PendingConsumeVolatility {
		if volatile, vReason := a.hasRecentVolatility(ctx, sub.ID, cfg.VolatilityWindowDays, now); volatile {
			return true, "待定：" + vReason
		}
	}

	return false, ""
}

// hasDownloadPending aggregates in-flight signals from active qB/TR tasks,
// unexpired 115 cloud transfers, and FBZ fulfilled/in-flight links.
func (a *AssistantService) hasDownloadPending(ctx context.Context, sub ContentSubscription) (bool, string) {
	now := a.now().UTC()

	// 1. 115 cloud transfer reservation (covers movies, full-season, and single-episode transfers without torrent hash).
	if blocked, reason, err := a.sub.store.HasAnyActiveCloudTransfer(ctx, sub.ID, now); err == nil && blocked {
		return true, reason
	}

	// 2. FBZ fulfilled/in-flight link (48h movie / 4h tv).
	if blocked, reason, err := a.sub.store.CheckFBZFulfilledInFlight(ctx, sub, now); err == nil && blocked {
		return true, reason
	}

	// 3. Active PT torrent dispatch / downloader task.
	if a.deps.PTBridge != nil {
		dispatches, err := a.deps.PTBridge.ListActivePushedDispatches(ctx)
		if err == nil {
			for _, d := range dispatches {
				if d.SubscriptionID != sub.ID {
					continue
				}
				if a.deps.Downloader == nil {
					return true, fmt.Sprintf("PT 任务在途 (%s)", d.TorrentTitle)
				}
				tasks, reachable, tErr := a.deps.Downloader.ListAllTasks(ctx)
				if tErr != nil {
					return true, fmt.Sprintf("PT 任务在途待核验 (%s)", d.TorrentTitle)
				}
				if d.ClientID > 0 && !reachable[d.ClientID] {
					return true, fmt.Sprintf("下载器离线，保留在途 (%s)", d.TorrentTitle)
				}
				wantHash := strings.ToLower(strings.TrimSpace(d.InfoHash))
				for _, task := range tasks {
					if wantHash != "" && strings.EqualFold(strings.TrimSpace(task.Hash), wantHash) {
						if task.Progress < 100 && !strings.EqualFold(task.State, "seeding") && !strings.EqualFold(task.State, "completed") {
							return true, fmt.Sprintf("下载器任务在途 %.1f%% (%s)", task.Progress, task.Name)
						}
					}
				}
			}
		}
	}

	return false, ""
}

func (a *AssistantService) setPendingSource(ctx context.Context, subID int64, source string, active bool, guardStarted, guardDeadline, reason string) error {
	ls, err := a.sub.store.GetLifecycleState(ctx, subID)
	if err != nil {
		return err
	}
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: subID}
	}
	has := slices.Contains(ls.PendingSources, source)
	if active && !has {
		ls.PendingSources = append(ls.PendingSources, source)
	} else if !active && has {
		ls.PendingSources = slices.DeleteFunc(ls.PendingSources, func(s string) bool { return s == source })
	}
	if source == PendingSourceGuard {
		ls.GuardStartedAt = guardStarted
		ls.GuardDeadlineAt = guardDeadline
	}
	if reason != "" {
		ls.LastReason = reason
	}
	return a.sub.store.UpsertLifecycleState(ctx, *ls)
}

func (a *AssistantService) HasDownloadPending(ctx context.Context, sub ContentSubscription) (bool, string) {
	return a.hasDownloadPending(ctx, sub)
}

func firstEpisodeAirDate(meta *TMDBMediaMetadata) time.Time {
	if meta == nil {
		return time.Time{}
	}
	var earliest time.Time
	for _, ep := range meta.Episodes {
		if d, ok := parseDateOnlyUTC(ep.AirDate); ok {
			if earliest.IsZero() || d.Before(earliest) {
				earliest = d
			}
		}
	}
	if earliest.IsZero() {
		if d, ok := parseDateOnlyUTC(meta.SeasonAirDate); ok {
			earliest = d
		}
	}
	return earliest
}

func countEpisodeStats(meta *TMDBMediaMetadata, today time.Time) (aired, future, undated int) {
	if meta == nil {
		return 0, 0, 0
	}
	for _, ep := range meta.Episodes {
		if ep.EpisodeNumber <= 0 {
			continue
		}
		d, ok := parseDateOnlyUTC(ep.AirDate)
		if !ok {
			undated++
			continue
		}
		if d.After(today) {
			future++
		} else {
			aired++
		}
	}
	return aired, future, undated
}

func parseDateOnlyUTC(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if len(s) >= 10 {
		s = s[:10]
	}
	if len(s) != 10 {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func isTMDBStatusEnded(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ended", "canceled", "cancelled":
		return true
	default:
		return false
	}
}
