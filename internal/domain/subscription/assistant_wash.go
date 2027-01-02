package subscription

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

type washPreferFullSeasonCtxKey struct{}

// WithWashPreferFullSeason attaches an episode-to-full-season wash preference hint to ctx.
func WithWashPreferFullSeason(ctx context.Context, prefer bool) context.Context {
	return context.WithValue(ctx, washPreferFullSeasonCtxKey{}, prefer)
}

// WashPreferFullSeasonFromContext reports whether full-season wash packs should be prioritized.
func WashPreferFullSeasonFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(washPreferFullSeasonCtxKey{}).(bool)
	return v
}

// RecordWashEntered persists wash_entered_at for a subscription currently in wash_pending.
func (a *AssistantService) RecordWashEntered(ctx context.Context, sub ContentSubscription) error {
	if a == nil || a.sub == nil || a.sub.store == nil || sub.ID <= 0 {
		return nil
	}
	ls, err := a.sub.store.GetLifecycleState(ctx, sub.ID)
	if err != nil {
		return err
	}
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
	}
	if strings.TrimSpace(ls.WashEnteredAt) != "" {
		return nil
	}
	if strings.TrimSpace(sub.UpdatedAt) != "" {
		ls.WashEnteredAt = sub.UpdatedAt
	} else {
		ls.WashEnteredAt = a.now().UTC().Format(time.RFC3339Nano)
	}
	return a.sub.store.UpsertLifecycleState(ctx, *ls)
}

// CheckAndExpireWash enforces independent movie (14d) / TV (7d) wash_pending expiry windows.
// Expired items auto-complete ONLY when no download_pending task is active and wash_lifecycle
// is not excluded by policy. Keeps probeMediaInfo=false (currentHeight==0) fail-closed from
// turning wash_pending into a permanent zombie.
func (a *AssistantService) CheckAndExpireWash(ctx context.Context, sub ContentSubscription, dryRun bool) (expired bool, message string, err error) {
	if a == nil || a.sub == nil || a.sub.store == nil || sub.Status != StatusWashPending {
		return false, "", nil
	}
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.Enabled {
		return false, "", err
	}
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	if IsDomainExcluded(sub, DomainWashLifecycle, policies) {
		return false, "", nil
	}
	if dlPending, dlReason := a.hasDownloadPending(ctx, sub); dlPending {
		return false, "洗版在途下载未结束，暂缓超时完结: " + dlReason, nil
	}
	ls, _ := a.sub.store.GetLifecycleState(ctx, sub.ID)
	anchorRaw := sub.UpdatedAt
	if ls != nil && strings.TrimSpace(ls.WashEnteredAt) != "" {
		anchorRaw = ls.WashEnteredAt
	} else if !dryRun {
		_ = a.RecordWashEntered(ctx, sub)
	}
	anchor, ok := parseTimestampUTC(anchorRaw)
	if !ok {
		return false, "", nil
	}
	limitDays := cfg.WashExpireMovieDays
	if sub.MediaType == "tv" {
		limitDays = cfg.WashExpireTVDays
	}
	if limitDays <= 0 {
		return false, "", nil
	}
	now := a.now().UTC()
	if now.Sub(anchor) < time.Duration(limitDays)*24*time.Hour {
		return false, "", nil
	}
	msg := fmt.Sprintf("洗版已超过 %d 天时限，已自动收口为已完成", limitDays)
	if dryRun {
		return true, msg + "（预演未修改状态）", nil
	}
	nowText := now.Format(time.RFC3339Nano)
	if _, uErr := a.sub.store.writer.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET status = ?, enabled = 0, next_check_at = '', last_checked_at = ?, last_error = '', updated_at = ?
		WHERE id = ? AND status = ?
	`, StatusCompleted, nowText, nowText, sub.ID, StatusWashPending); uErr != nil {
		return false, "", uErr
	}
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
	}
	ls.LastReason = msg
	ls.PendingSources = []string{}
	_ = a.sub.store.UpsertLifecycleState(ctx, *ls)
	_ = a.RecordCompletionSnapshot(ctx, sub, cfg)
	a.sub.reconcileFBZSubscriptionStates(ctx)
	a.notify(ctx, fmt.Sprintf("wash_expired:%d", sub.ID),
		fmt.Sprintf("[订阅助手] %s: %s", sub.Title, msg))
	return true, msg, nil
}

// BackfillTVEpisodes persists present library episodes into content_subscriptions.downloaded_episodes_json
// before wash evaluation (works even when probeMediaInfo=false yields height=0).
func (a *AssistantService) BackfillTVEpisodes(ctx context.Context, sub *ContentSubscription, tvInv *SeasonInventory) error {
	if a == nil || a.sub == nil || a.sub.store == nil || sub == nil || sub.MediaType != "tv" || tvInv == nil {
		return nil
	}
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.Enabled || !cfg.WashBackfillEpisodes {
		return nil
	}
	merged := make([]int, 0, len(sub.DownloadedEpisodes)+len(tvInv.Present))
	merged = append(merged, sub.DownloadedEpisodes...)
	merged = append(merged, tvInv.Present...)
	merged = uniquePositiveInts(merged)
	if len(merged) == 0 {
		merged = []int{}
	}
	if slices.Equal(sub.DownloadedEpisodes, merged) {
		return nil
	}
	raw, _ := json.Marshal(merged)
	nowText := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.sub.store.writer.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET downloaded_episodes_json = ?, updated_at = ?
		WHERE id = ? AND media_type = 'tv'
	`, string(raw), nowText, sub.ID); err != nil {
		return err
	}
	sub.DownloadedEpisodes = merged
	return nil
}

// ShouldPreferFullSeasonWash reports whether a TV wash should prefer full-season packs
// (all episodes present in library while target quality is not yet met).
func (a *AssistantService) ShouldPreferFullSeasonWash(ctx context.Context, sub ContentSubscription, tvInv *SeasonInventory, currentHeight int) bool {
	if a == nil || a.sub == nil || a.sub.store == nil || sub.MediaType != "tv" || tvInv == nil || currentHeight <= 0 {
		return false
	}
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.Enabled || !cfg.WashEpisodeToSeason {
		return false
	}
	seasonTotal := tvInv.Total
	if seasonTotal <= 0 {
		seasonTotal = sub.TotalEpisodes
	}
	if seasonTotal <= 0 {
		return false
	}
	return isTVEpisodesComplete(sub.StartEpisode, seasonTotal, tvInv.Present)
}
