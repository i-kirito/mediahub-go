package subscription

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type pauseDecision struct {
	Reason  string
	WakeAt  string
	Detail  string
	Action  string
	Archive bool
}

// EvaluatePauseForSubscription evaluates Domain 3 pause rules in strict priority order:
// auto_source (400) > pre_air (300) > airing_gap (200) > no_download (100).
func (a *AssistantService) EvaluatePauseForSubscription(
	ctx context.Context,
	sub ContentSubscription,
	ls *SubscriptionLifecycleState,
	cfg AssistantConfig,
	meta *TMDBMediaMetadata,
) pauseDecision {
	now := a.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	// 1. auto_source (source_tag / requester_name).
	if slices.Contains(cfg.AutoPauseSourceTags, strings.ToLower(strings.TrimSpace(sub.SourceTag))) {
		return pauseDecision{
			Reason: PauseReasonAutoSource,
			Detail: fmt.Sprintf("来源 %s 命中自动休眠策略", sub.SourceTag),
			Action: NoDownloadActionPause,
		}
	}
	reqName := strings.TrimSpace(sub.RequesterName)
	if reqName != "" {
		for _, want := range cfg.AutoPauseRequesters {
			if strings.EqualFold(reqName, want) || strings.Contains(strings.ToLower(reqName), strings.ToLower(want)) {
				return pauseDecision{
					Reason: PauseReasonAutoSource,
					Detail: fmt.Sprintf("求片人 %s 命中自动休眠策略", reqName),
					Action: NoDownloadActionPause,
				}
			}
		}
	}

	// 2. pre_air (movie 7d / tv 14d before release or premiere).
	if meta != nil {
		if sub.MediaType == "movie" && cfg.PreAirMovieDays > 0 {
			if rel, ok := parseDateOnlyUTC(meta.ReleaseDate); ok {
				wake := rel.Add(-time.Duration(cfg.PreAirMovieDays) * 24 * time.Hour)
				if today.Before(wake) {
					return pauseDecision{
						Reason: PauseReasonPreAir,
						WakeAt: wake.Format(time.RFC3339Nano),
						Detail: fmt.Sprintf("电影上映日 %s，提前 %d 天自动唤醒", rel.Format("2006-01-02"), cfg.PreAirMovieDays),
						Action: NoDownloadActionPause,
					}
				}
			}
		}
		if sub.MediaType == "tv" && cfg.PreAirTVDays > 0 {
			if premiere := firstEpisodeAirDate(meta); !premiere.IsZero() {
				wake := premiere.Add(-time.Duration(cfg.PreAirTVDays) * 24 * time.Hour)
				if today.Before(wake) {
					return pauseDecision{
						Reason: PauseReasonPreAir,
						WakeAt: wake.Format(time.RFC3339Nano),
						Detail: fmt.Sprintf("剧集首播日 %s，提前 %d 天自动唤醒", premiere.Format("2006-01-02"), cfg.PreAirTVDays),
						Action: NoDownloadActionPause,
					}
				}
			}
		}

		// 3. airing_gap (TV only: next unaired episode is more than airing_gap_days away).
		if sub.MediaType == "tv" && cfg.AiringGapDays > 0 {
			if nextEp := nextFutureEpisodeAirDate(meta, today); !nextEp.IsZero() {
				hasAiredPending := false
				for _, ep := range meta.Episodes {
					if d, ok := parseDateOnlyUTC(ep.AirDate); ok && !d.After(today) {
						if ep.EpisodeNumber >= max(1, sub.StartEpisode) && !slices.Contains(sub.DownloadedEpisodes, ep.EpisodeNumber) {
							hasAiredPending = true
							break
						}
					}
				}
				if !hasAiredPending && nextEp.Sub(today) > time.Duration(cfg.AiringGapDays)*24*time.Hour {
					lead := max(1, cfg.PreAirTVDays)
					wake := nextEp.Add(-time.Duration(lead) * 24 * time.Hour)
					return pauseDecision{
						Reason: PauseReasonAiringGap,
						WakeAt: wake.Format(time.RFC3339Nano),
						Detail: fmt.Sprintf("下一集播出日 %s（间隔超过 %d 天），停播休眠", nextEp.Format("2006-01-02"), cfg.AiringGapDays),
						Action: NoDownloadActionPause,
					}
				}
			}
		}
	}

	// 4. no_download (TV 180d / Movie 365d without any match or download activity).
	anchor := latestActivityTime(sub, ls)
	if !anchor.IsZero() {
		limitDays := cfg.NoDownloadMovieDays
		if sub.MediaType == "tv" {
			limitDays = cfg.NoDownloadTVDays
		}
		if limitDays > 0 && now.Sub(anchor) >= time.Duration(limitDays)*24*time.Hour {
			action := cfg.NoDownloadAction
			if action == "" {
				action = NoDownloadActionPause
			}
			return pauseDecision{
				Reason:  PauseReasonNoDownload,
				Detail:  fmt.Sprintf("超过 %d 天无下载/命中活动（动作：%s）", limitDays, action),
				Action:  action,
				Archive: action == NoDownloadActionArchive,
			}
		}
	}

	return pauseDecision{}
}

// RunPausedProbe executes low-frequency probing on managed-paused subscriptions that
// match paused_probe_reasons (never external), have been paused >= paused_probe_after_days,
// and are due by paused_probe_interval_hours. Acquires WithRunSlot only for actual search/transfer.
func (a *AssistantService) RunPausedProbe(ctx context.Context, cfg AssistantConfig, dryRun bool, filterSubID int64) (probed, resumed int, notes []string, err error) {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return 0, 0, nil, nil
	}
	if len(cfg.PausedProbeReasons) == 0 {
		return 0, 0, nil, nil
	}
	subs, err := a.sub.store.ListAllContents(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	now := a.now().UTC()
	afterDur := time.Duration(cfg.PausedProbeAfterDays) * 24 * time.Hour
	intervalDur := time.Duration(cfg.PausedProbeIntervalHours) * time.Hour

	for _, sub := range subs {
		if ctx.Err() != nil {
			break
		}
		if filterSubID > 0 && sub.ID != filterSubID {
			continue
		}
		if sub.Status != StatusPaused {
			continue
		}
		if IsDomainExcluded(sub, DomainPausedProbe, policies) {
			continue
		}
		ls, lErr := a.sub.store.GetLifecycleState(ctx, sub.ID)
		if lErr != nil || ls == nil || !ls.ManagedPaused {
			continue
		}
		// Never probe external manual pauses.
		if ls.PauseReason == PauseReasonExternal || !slices.Contains(cfg.PausedProbeReasons, ls.PauseReason) {
			continue
		}
		pausedSince, ok := parseTimestampUTC(ls.PausedSinceAt)
		if !ok || now.Sub(pausedSince) < afterDur {
			continue
		}
		if lastProbe, ok := parseTimestampUTC(ls.LastProbeAt); ok && now.Sub(lastProbe) < intervalDur {
			continue
		}
		probed++

		hit := false
		probeErr := error(nil)
		execProbe := func(slotCtx context.Context) {
			res, sErr := a.sub.SearchContent(slotCtx, sub.ID, SearchContentRequest{
				AutoTransfer:      !dryRun,
				DryRun:            dryRun,
				skipRecordOutcome: true,
			})
			if sErr != nil {
				probeErr = sErr
				return
			}
			if res != nil && ((res.Transfer != nil && res.Transfer.Success) || (dryRun && res.MatchedCount > 0)) {
				hit = true
			}
		}
		if a.deps.WithRunSlot != nil {
			if slotErr := a.deps.WithRunSlot(ctx, execProbe); slotErr != nil {
				notes = append(notes, fmt.Sprintf("订阅 #%d 探活跳过: %v", sub.ID, slotErr))
				continue
			}
		} else {
			execProbe(ctx)
		}
		if probeErr != nil {
			notes = append(notes, fmt.Sprintf("订阅 #%d 探活失败: %v", sub.ID, probeErr))
			continue
		}

		nowText := now.Format(time.RFC3339Nano)
		ls.LastProbeAt = nowText
		ls.NextProbeAt = now.Add(intervalDur).Format(time.RFC3339Nano)
		if hit {
			resumed++
			if dryRun {
				notes = append(notes, fmt.Sprintf("订阅 #%d 探活命中资源（预演未恢复）", sub.ID))
				continue
			}
			if _, uErr := a.sub.store.writer.ExecContext(ctx, `
				UPDATE content_subscriptions
				SET status = ?, enabled = 1, last_matched_at = ?, last_error = '', updated_at = ?
				WHERE id = ? AND status = ?
			`, StatusActive, nowText, nowText, sub.ID, StatusPaused); uErr == nil {
				ls.PauseReason = PauseReasonNone
				ls.ManagedPaused = false
				ls.PausedSinceAt = ""
				ls.WakeAt = ""
				ls.LastDownloadActivityAt = nowText
				if !slices.Contains(ls.PendingSources, PendingSourceDownload) {
					ls.PendingSources = append(ls.PendingSources, PendingSourceDownload)
				}
				ls.LastReason = "低频探活命中资源，已自动恢复追踪"
				_ = a.sub.store.UpsertLifecycleState(ctx, *ls)
				a.sub.syncFBZResumeForSubscriptionIDs(ctx, []int64{sub.ID})
				a.notify(ctx, fmt.Sprintf("probe_resume:%d", sub.ID),
					fmt.Sprintf("[订阅助手] 低频探活命中并自动恢复: %s", sub.Title))
				continue
			}
		}
		if !dryRun {
			_ = a.sub.store.UpsertLifecycleState(ctx, *ls)
		}
	}
	return probed, resumed, notes, nil
}

func (a *AssistantService) completeByNoDownload(ctx context.Context, sub ContentSubscription, detail string, dryRun bool) error {
	if dryRun {
		return nil
	}
	nowText := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.sub.store.writer.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET status = ?, enabled = 0, next_check_at = '', last_error = ?, updated_at = ?
		WHERE id = ? AND status = ?
	`, StatusCompleted, detail, nowText, sub.ID, StatusActive); err != nil {
		return err
	}
	ls, _ := a.sub.store.GetLifecycleState(ctx, sub.ID)
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
	}
	ls.PauseReason = PauseReasonNone
	ls.ManagedPaused = false
	ls.PendingSources = []string{}
	ls.LastReason = detail
	_ = a.sub.store.UpsertLifecycleState(ctx, *ls)
	a.sub.syncFBZPauseForSubscriptionIDs(ctx, []int64{sub.ID})
	return nil
}

func nextFutureEpisodeAirDate(meta *TMDBMediaMetadata, today time.Time) time.Time {
	var next time.Time
	for _, ep := range meta.Episodes {
		d, ok := parseDateOnlyUTC(ep.AirDate)
		if !ok || !d.After(today) {
			continue
		}
		if next.IsZero() || d.Before(next) {
			next = d
		}
	}
	return next
}

func latestActivityTime(sub ContentSubscription, ls *SubscriptionLifecycleState) time.Time {
	var latest time.Time
	candidates := []string{sub.CreatedAt, sub.LastMatchedAt}
	if ls != nil {
		candidates = append(candidates, ls.LastDownloadActivityAt)
	}
	for _, raw := range candidates {
		if t, ok := parseTimestampUTC(raw); ok && (latest.IsZero() || t.After(latest)) {
			latest = t
		}
	}
	return latest
}
