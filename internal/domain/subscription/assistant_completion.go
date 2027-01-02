package subscription

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"
)

// CadenceEstimate captures the inferred episode release cadence for a TV season.
type CadenceEstimate struct {
	SampledEpisodes int
	MedianGapDays   float64
	WindowDays      float64
	LastAiredAt     time.Time
	ExpectedNextAt  time.Time
	Expired         bool
}

// ObserveVolatility persists the latest TMDB season observation for 3-day change detection.
func (a *AssistantService) ObserveVolatility(ctx context.Context, sub ContentSubscription, meta *TMDBMediaMetadata) error {
	if a == nil || a.sub == nil || a.sub.store == nil || sub.MediaType != "tv" || meta == nil {
		return nil
	}
	now := a.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	aired, _, undated := countEpisodeStats(meta, today)
	total := len(meta.Episodes)
	if total == 0 {
		total = sub.TotalEpisodes
	}
	return a.sub.store.RecordEpisodeVolatility(ctx, EpisodeVolatilityRecord{
		SubscriptionID:  sub.ID,
		TMDBID:          sub.TMDBID,
		Season:          sub.Season,
		TotalEpisodes:   total,
		AiredEpisodes:   aired,
		UndatedEpisodes: undated,
		ObservedAt:      now.Format(time.RFC3339Nano),
	})
}

func (a *AssistantService) hasRecentVolatility(ctx context.Context, subID int64, windowDays int, now time.Time) (bool, string) {
	if windowDays <= 0 {
		windowDays = 3
	}
	records, err := a.sub.store.ListEpisodeVolatilitySince(ctx, subID, now.Add(-time.Duration(windowDays)*24*time.Hour))
	if err != nil || len(records) < 2 {
		return false, ""
	}
	minTotal, maxTotal := records[0].TotalEpisodes, records[0].TotalEpisodes
	for _, r := range records[1:] {
		if r.TotalEpisodes < minTotal {
			minTotal = r.TotalEpisodes
		}
		if r.TotalEpisodes > maxTotal {
			maxTotal = r.TotalEpisodes
		}
	}
	if maxTotal > minTotal {
		return true, fmt.Sprintf("近 %d 天总集数波动 (%d -> %d)", windowDays, minTotal, maxTotal)
	}
	return false, ""
}

// EstimateCadence estimates the inter-episode release gap and checks whether the
// expected next episode window max(minWindowDays, medianGap*multiplier) has expired.
func EstimateCadence(meta *TMDBMediaMetadata, cfg AssistantConfig, now time.Time) CadenceEstimate {
	var est CadenceEstimate
	if meta == nil || len(meta.Episodes) == 0 {
		return est
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var dates []time.Time
	for _, ep := range meta.Episodes {
		if ep.EpisodeNumber <= 0 {
			continue
		}
		if d, ok := parseDateOnlyUTC(ep.AirDate); ok && !d.After(today) {
			dates = append(dates, d)
		}
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].Before(dates[j]) })
	dates = slices.CompactFunc(dates, func(a, b time.Time) bool { return a.Equal(b) })
	est.SampledEpisodes = len(dates)
	if len(dates) == 0 {
		return est
	}
	est.LastAiredAt = dates[len(dates)-1]
	minEps := max(2, cfg.CadenceMinEpisodes)
	if len(dates) < minEps {
		return est
	}
	gaps := make([]float64, 0, len(dates)-1)
	for i := 1; i < len(dates); i++ {
		g := dates[i].Sub(dates[i-1]).Hours() / 24.0
		if g > 0 {
			gaps = append(gaps, g)
		}
	}
	if len(gaps) == 0 {
		return est
	}
	sort.Float64s(gaps)
	mid := len(gaps) / 2
	if len(gaps)%2 == 0 {
		est.MedianGapDays = (gaps[mid-1] + gaps[mid]) / 2.0
	} else {
		est.MedianGapDays = gaps[mid]
	}
	mult := cfg.CadenceMultiplier
	if mult <= 0 {
		mult = 2.5
	}
	minWin := float64(max(1, cfg.CadenceMinWindowDays))
	est.WindowDays = math.Max(minWin, est.MedianGapDays*mult)
	est.ExpectedNextAt = est.LastAiredAt.Add(time.Duration(est.WindowDays * float64(24*time.Hour)))
	est.Expired = now.After(est.ExpectedNextAt)
	return est
}

// EvaluateCompletionGate decides whether an active subscription may transition to wash_pending/completed.
// Returns allow=false when download_pending is active or CompletionGuard vetoes completion.
func (a *AssistantService) EvaluateCompletionGate(ctx context.Context, sub ContentSubscription) (allow bool, reason string) {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return true, ""
	}
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.Enabled {
		return true, ""
	}

	// Always block premature completion when downloads/115 transfers are still in flight (when assistant is enabled).
	if dlPending, dlReason := a.hasDownloadPending(ctx, sub); dlPending {
		_ = a.setPendingSource(ctx, sub.ID, PendingSourceDownload, true, "", "", dlReason)
		return false, dlReason
	}
	_ = a.setPendingSource(ctx, sub.ID, PendingSourceDownload, false, "", "", "")

	if cfg.CompletionGuardMode == GuardModeOff || sub.MediaType != "tv" {
		_ = a.setPendingSource(ctx, sub.ID, PendingSourceGuard, false, "", "", "")
		return true, ""
	}

	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	if IsDomainExcluded(sub, DomainCompletionGuard, policies) {
		_ = a.setPendingSource(ctx, sub.ID, PendingSourceGuard, false, "", "", "")
		return true, ""
	}

	var meta *TMDBMediaMetadata
	if a.deps.TMDB != nil && sub.TMDBID > 0 {
		if m, mErr := a.deps.TMDB.GetMediaMetadata(ctx, "tv", sub.TMDBID, sub.Season); mErr == nil && m != nil {
			meta = m
			_ = a.ObserveVolatility(ctx, sub, meta)
		}
	}

	now := a.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	ls, _ := a.sub.store.GetLifecycleState(ctx, sub.ID)
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
	}

	cadence := EstimateCadence(meta, cfg, now)
	volatile, vReason := a.hasRecentVolatility(ctx, sub.ID, cfg.VolatilityWindowDays, now)
	_, futureCount, undatedCount := countEpisodeStats(meta, today)
	statusOngoing := meta != nil && !isTMDBStatusEnded(meta.Status) && meta.Status != ""

	inCooldown := false
	if cfg.SeasonCooldownDays > 0 && !cadence.LastAiredAt.IsZero() {
		if now.Before(cadence.LastAiredAt.Add(time.Duration(cfg.SeasonCooldownDays) * 24 * time.Hour)) {
			inCooldown = true
		}
	}

	shouldVeto := false
	vetoReason := ""
	switch cfg.CompletionGuardMode {
	case GuardModeLoose:
		if volatile {
			shouldVeto = true
			vetoReason = "完结守卫(宽松)：" + vReason
		} else if futureCount > 0 {
			shouldVeto = true
			vetoReason = fmt.Sprintf("完结守卫(宽松)：仍有 %d 集未播出", futureCount)
		}
	case GuardModeStrict:
		if volatile {
			shouldVeto = true
			vetoReason = "完结守卫(严格)：" + vReason
		} else if futureCount > 0 || undatedCount > 0 {
			shouldVeto = true
			vetoReason = fmt.Sprintf("完结守卫(严格)：存在未播 %d 集/未定档 %d 集", futureCount, undatedCount)
		} else if inCooldown {
			shouldVeto = true
			vetoReason = fmt.Sprintf("完结守卫(严格)：季末冷却期 %d 天未满", cfg.SeasonCooldownDays)
		} else if statusOngoing {
			shouldVeto = true
			vetoReason = fmt.Sprintf("完结守卫(严格)：TMDB 状态仍为 %s", meta.Status)
		}
	default: // balanced
		if volatile {
			shouldVeto = true
			vetoReason = "完结守卫(均衡)：" + vReason
		} else if futureCount > 0 {
			shouldVeto = true
			vetoReason = fmt.Sprintf("完结守卫(均衡)：仍有 %d 集未播出", futureCount)
		} else if inCooldown && (statusOngoing || undatedCount > 0) {
			shouldVeto = true
			vetoReason = fmt.Sprintf("完结守卫(均衡)：季末冷却 %d 天未满且状态未完结", cfg.SeasonCooldownDays)
		} else if statusOngoing && !cadence.Expired && cadence.SampledEpisodes >= cfg.CadenceMinEpisodes {
			shouldVeto = true
			vetoReason = "完结守卫(均衡)：播出节奏窗口未到期且剧集仍在连载"
		}
	}

	if !shouldVeto {
		_ = a.setPendingSource(ctx, sub.ID, PendingSourceGuard, false, "", "", "")
		return true, ""
	}

	// Calculate guard observation timeout (halved when cadence expired).
	timeoutHours := float64(max(1, cfg.GuardTimeoutDays)) * 24.0
	if cadence.Expired {
		timeoutHours = timeoutHours / 2.0
	}
	timeoutDur := time.Duration(timeoutHours * float64(time.Hour))

	startedAt := now
	if existingStart, ok := parseTimestampUTC(ls.GuardStartedAt); ok && slices.Contains(ls.PendingSources, PendingSourceGuard) {
		startedAt = existingStart
	}
	deadline := startedAt.Add(timeoutDur)

	// Observation window expired without new future episodes -> allow completion.
	if !volatile && futureCount == 0 && !now.Before(deadline) {
		_ = a.setPendingSource(ctx, sub.ID, PendingSourceGuard, false, "", "", "完结观察期已满，放行完结")
		return true, ""
	}

	if !cfg.DryRun {
		_ = a.setPendingSource(
			ctx,
			sub.ID,
			PendingSourceGuard,
			true,
			startedAt.Format(time.RFC3339Nano),
			deadline.Format(time.RFC3339Nano),
			vetoReason,
		)
	}
	return false, vetoReason
}

// OnEnteredWashPending records wash_entered_at and creates a 180-day completion snapshot.
func (a *AssistantService) OnEnteredWashPending(ctx context.Context, subID int64) error {
	if a == nil || a.sub == nil || a.sub.store == nil || subID <= 0 {
		return nil
	}
	sub, err := a.sub.store.GetContent(ctx, subID)
	if err != nil || sub == nil {
		return err
	}
	cfg, _ := a.sub.store.GetAssistantConfig(ctx)
	now := a.now().UTC()
	nowText := now.Format(time.RFC3339Nano)

	ls, _ := a.sub.store.GetLifecycleState(ctx, subID)
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: subID}
	}
	ls.PendingSources = []string{}
	ls.GuardStartedAt = ""
	ls.GuardDeadlineAt = ""
	ls.WashEnteredAt = nowText
	ls.PauseReason = PauseReasonNone
	ls.ManagedPaused = false
	ls.LastReason = "已进入洗版观察阶段"
	_ = a.sub.store.UpsertLifecycleState(ctx, *ls)

	return a.RecordCompletionSnapshot(ctx, *sub, cfg)
}

// RecordCompletionSnapshot persists a snapshot retained for snapshot_retention_days (default 180d).
func (a *AssistantService) RecordCompletionSnapshot(ctx context.Context, sub ContentSubscription, cfg AssistantConfig) error {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return nil
	}
	now := a.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	retDays := cfg.SnapshotRetentionDays
	if retDays <= 0 {
		retDays = 180
	}
	recheckHours := cfg.PostcheckIntervalHours
	if recheckHours <= 0 {
		recheckHours = 12
	}
	totalEps := sub.TotalEpisodes
	airedEps := len(sub.DownloadedEpisodes)
	tmdbStatus := ""
	if a.deps.TMDB != nil && sub.MediaType == "tv" && sub.TMDBID > 0 {
		if meta, err := a.deps.TMDB.GetMediaMetadata(ctx, "tv", sub.TMDBID, sub.Season); err == nil && meta != nil {
			tmdbStatus = meta.Status
			if len(meta.Episodes) > totalEps {
				totalEps = len(meta.Episodes)
			}
			aCount, _, _ := countEpisodeStats(meta, today)
			if aCount > 0 {
				airedEps = aCount
			}
		}
	}
	return a.sub.store.UpsertCompletionSnapshot(ctx, CompletionSnapshot{
		SubscriptionID:        sub.ID,
		TMDBID:                sub.TMDBID,
		MediaType:             sub.MediaType,
		Season:                sub.Season,
		SnapshotTotalEpisodes: totalEps,
		SnapshotAiredEpisodes: airedEps,
		SnapshotDownloaded:    append([]int(nil), sub.DownloadedEpisodes...),
		TMDBStatus:            tmdbStatus,
		ReopenedCount:         0,
		LastRecheckedAt:       "",
		NextRecheckAt:         now.Add(time.Duration(recheckHours) * time.Hour).Format(time.RFC3339Nano),
		CompletedAt:           now.Format(time.RFC3339Nano),
		ExpiresAt:             now.Add(time.Duration(retDays) * 24 * time.Hour).Format(time.RFC3339Nano),
	})
}

// RunPostcheck re-checks unexpired TV completion snapshots every 12h against TMDB.
// When TMDB reports new episodes beyond the snapshot, it automatically reopens the subscription.
func (a *AssistantService) RunPostcheck(ctx context.Context, cfg AssistantConfig, dryRun bool, filterSubID int64) (checked, reopened int, notes []string, err error) {
	if a == nil || a.sub == nil || a.sub.store == nil || a.deps.TMDB == nil {
		return 0, 0, nil, nil
	}
	now := a.now().UTC()
	if !dryRun {
		_, _ = a.sub.store.PurgeExpiredCompletionSnapshots(ctx, now)
	}
	snaps, err := a.sub.store.ListCompletionSnapshots(ctx, filterSubID, true)
	if err != nil {
		return 0, 0, nil, err
	}
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	recheckDur := time.Duration(max(1, cfg.PostcheckIntervalHours)) * time.Hour

	for _, snap := range snaps {
		if ctx.Err() != nil {
			break
		}
		if snap.MediaType != "tv" || snap.TMDBID <= 0 {
			continue
		}
		if nextAt, ok := parseTimestampUTC(snap.NextRecheckAt); ok && now.Before(nextAt) {
			continue
		}
		sub, sErr := a.sub.store.GetContent(ctx, snap.SubscriptionID)
		if sErr != nil || sub == nil {
			continue
		}
		if sub.Status != StatusCompleted && sub.Status != StatusWashPending {
			continue
		}
		if IsDomainExcluded(*sub, DomainPostcheck, policies) {
			continue
		}
		// Respect external manual pause lock if present.
		if ls, _ := a.sub.store.GetLifecycleState(ctx, sub.ID); ls != nil && ls.PauseReason == PauseReasonExternal && !ls.ManagedPaused {
			continue
		}

		checked++
		meta, mErr := a.deps.TMDB.GetMediaMetadata(ctx, "tv", snap.TMDBID, snap.Season)
		if mErr != nil || meta == nil {
			continue
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		tmdbTotal := len(meta.Episodes)
		tmdbAired, _, _ := countEpisodeStats(meta, today)

		hasNewEpisodes := (tmdbTotal > snap.SnapshotTotalEpisodes && tmdbTotal > sub.TotalEpisodes) ||
			(tmdbAired > snap.SnapshotAiredEpisodes && tmdbAired > len(sub.DownloadedEpisodes))

		nowText := now.Format(time.RFC3339Nano)
		snap.LastRecheckedAt = nowText
		snap.NextRecheckAt = now.Add(recheckDur).Format(time.RFC3339Nano)
		snap.TMDBStatus = meta.Status

		if hasNewEpisodes {
			reopened++
			newTotal := max(sub.TotalEpisodes, tmdbTotal)
			msg := fmt.Sprintf("完结复核发现新集数 (快照 %d -> TMDB %d)，已自动重开追更", snap.SnapshotTotalEpisodes, newTotal)
			if dryRun {
				notes = append(notes, fmt.Sprintf("订阅 #%d %s（预演未变更）", sub.ID, msg))
				continue
			}
			snap.ReopenedCount++
			snap.SnapshotTotalEpisodes = newTotal
			snap.SnapshotAiredEpisodes = max(snap.SnapshotAiredEpisodes, tmdbAired)
			_, uErr := a.sub.store.writer.ExecContext(ctx, `
				UPDATE content_subscriptions
				SET status = ?, enabled = 1, total_episodes = ?, next_check_at = '', last_error = '', updated_at = ?
				WHERE id = ? AND status IN (?, ?)
			`, StatusActive, newTotal, nowText, sub.ID, StatusCompleted, StatusWashPending)
			if uErr == nil {
				ls, _ := a.sub.store.GetLifecycleState(ctx, sub.ID)
				if ls == nil {
					ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
				}
				ls.PauseReason = PauseReasonNone
				ls.ManagedPaused = false
				ls.WashEnteredAt = ""
				ls.PendingSources = []string{}
				ls.LastDownloadActivityAt = nowText
				ls.LastReason = msg
				_ = a.sub.store.UpsertLifecycleState(ctx, *ls)
				_ = a.sub.store.UpsertCompletionSnapshot(ctx, snap)
				a.sub.syncFBZResumeForSubscriptionIDs(ctx, []int64{sub.ID})
				a.notify(ctx, fmt.Sprintf("postcheck_reopen:%d:%d", sub.ID, newTotal),
					fmt.Sprintf("[订阅助手] %s 第 %d 季 %s", sub.Title, sub.Season, msg))
				continue
			}
		}
		if !dryRun {
			_ = a.sub.store.UpsertCompletionSnapshot(ctx, snap)
		}
	}
	return checked, reopened, notes, nil
}
