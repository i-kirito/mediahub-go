package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	fbzSubExternalRefPrefix = "fbz_sub:"
	fbzRecentDeleteTTL      = 10 * time.Minute
)

// FBZTargetEpisode mirrors a targeted season/episode entry on an FBZ resource subscription.
type FBZTargetEpisode struct {
	Season  int `json:"season_number,omitempty"`
	Episode int `json:"episode_number,omitempty"`
}

// FBZSubscriptionItem is the domain representation of an FBZ resource-source subscription.
type FBZSubscriptionItem struct {
	ID                   string             `json:"id"`
	PluginID             string             `json:"plugin_id,omitempty"`
	MediaType            string             `json:"media_type"`
	TMDBID               int64              `json:"tmdb_id"`
	SeriesID             string             `json:"series_id,omitempty"`
	RequestID            string             `json:"request_id,omitempty"`
	Title                string             `json:"title"`
	Enabled              bool               `json:"enabled"`
	AutoUnlock           bool               `json:"auto_unlock"`
	DeliveryMode         string             `json:"delivery_mode,omitempty"`
	LandingMode          string             `json:"landing_mode,omitempty"`
	TargetDirID          string             `json:"target_dir_id,omitempty"`
	TargetDirName        string             `json:"target_dir_name,omitempty"`
	TargetLibraryID      string             `json:"target_library_id,omitempty"`
	TargetSeasons        []int              `json:"target_seasons,omitempty"`
	TargetEpisodes       []FBZTargetEpisode `json:"target_episodes,omitempty"`
	PreferredPanTypes    []string           `json:"preferred_pan_types,omitempty"`
	CheckIntervalMinutes int                `json:"check_interval_minutes,omitempty"`
	LastStatus           string             `json:"last_status,omitempty"`
	LastMessage          string             `json:"last_message,omitempty"`
	LastCheckedAt        string             `json:"last_checked_at,omitempty"`
	NextCheckAt          string             `json:"next_check_at,omitempty"`
	CreatedAt            string             `json:"created_at,omitempty"`
}

// FBZSubscriptionPatch updates mutable state of an FBZ resource subscription.
type FBZSubscriptionPatch struct {
	Enabled    *bool `json:"enabled,omitempty"`
	AutoUnlock *bool `json:"auto_unlock,omitempty"`
}

// FBZSyncResult summarizes one FBZ resource-source subscription synchronization run.
type FBZSyncResult struct {
	Unsupported bool `json:"unsupported,omitempty"`
	Fetched     int  `json:"fetched"`
	Created     int  `json:"created"`
	Linked      int  `json:"linked"`
	Updated     int  `json:"updated"`
	Paused      int  `json:"paused"`
	Resumed     int  `json:"resumed"`
	Unlinked    int  `json:"unlinked"`
	Skipped     int  `json:"skipped"`
	Reconciled  int  `json:"reconciled"`
}

// FBZSubscriptionsClient abstracts FBZ /api/resource-sources/subscriptions operations.
type FBZSubscriptionsClient interface {
	Configured() bool
	ListSubscriptions(ctx context.Context) ([]FBZSubscriptionItem, error)
	PatchSubscription(ctx context.Context, subID string, patch FBZSubscriptionPatch) (*FBZSubscriptionItem, error)
	DeleteSubscription(ctx context.Context, subID string) error
}

type fbzLinkSnapshot struct {
	FBZSubID       string
	SubscriptionID int64
	PluginID       string
	FBZEnabled     bool
	FBZLastStatus  string
	FBZLastMessage string
	FBZFulfilledAt string
	PendingAction  string
	Season         int
	SourceTag      string
	Status         string
	Enabled        bool
}

func isFBZStatusFulfilledOrInFlight(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "fulfilled", "transferred", "completed", "in_progress", "processing", "saving":
		return true
	default:
		return false
	}
}

func resolveNextFBZFulfilledAt(prevStatus, prevMessage, prevFulfilledAt, nextStatus, nextMessage, now string) string {
	if !isFBZStatusFulfilledOrInFlight(nextStatus) {
		return ""
	}
	if !isFBZStatusFulfilledOrInFlight(prevStatus) {
		return now
	}
	if strings.TrimSpace(prevMessage) != strings.TrimSpace(nextMessage) {
		return now
	}
	if strings.TrimSpace(prevFulfilledAt) == "" {
		return now
	}
	return strings.TrimSpace(prevFulfilledAt)
}

func (s *Service) markFBZDeleted(fbzSubID string, at time.Time) {
	fbzSubID = strings.TrimSpace(fbzSubID)
	if s == nil || fbzSubID == "" {
		return
	}
	if at.IsZero() {
		if s.nowFn != nil {
			at = s.nowFn()
		} else {
			at = time.Now().UTC()
		}
	}
	s.fbzDelMu.Lock()
	defer s.fbzDelMu.Unlock()
	if s.fbzRecentDeletes == nil {
		s.fbzRecentDeletes = make(map[string]time.Time)
	}
	for id, ts := range s.fbzRecentDeletes {
		if at.Sub(ts) > fbzRecentDeleteTTL {
			delete(s.fbzRecentDeletes, id)
		}
	}
	s.fbzRecentDeletes[fbzSubID] = at
}

func (s *Service) wasFBZDeletedSince(fbzSubID string, since time.Time) bool {
	fbzSubID = strings.TrimSpace(fbzSubID)
	if s == nil || fbzSubID == "" {
		return false
	}
	var now time.Time
	if s.nowFn != nil {
		now = s.nowFn()
	} else {
		now = time.Now().UTC()
	}
	s.fbzDelMu.Lock()
	defer s.fbzDelMu.Unlock()
	if len(s.fbzRecentDeletes) == 0 {
		return false
	}
	for id, ts := range s.fbzRecentDeletes {
		if now.Sub(ts) > fbzRecentDeleteTTL {
			delete(s.fbzRecentDeletes, id)
		}
	}
	deletedAt, ok := s.fbzRecentDeletes[fbzSubID]
	if !ok {
		return false
	}
	return !deletedAt.Before(since)
}

func (s *Service) reconcilePendingFBZDeletes(ctx context.Context) map[string]struct{} {
	if s == nil || s.store == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() {
		return nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT fbz_sub_id FROM subscription_fbz_pending_deletes`)
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("查询待补偿删除的 FBZ 订阅失败", "error", err)
		}
		return nil
	}
	var ids []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr == nil && strings.TrimSpace(id) != "" {
			ids = append(ids, strings.TrimSpace(id))
		}
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}

	stillPending := make(map[string]struct{})
	for _, fbzSubID := range ids {
		if ctx.Err() != nil {
			stillPending[fbzSubID] = struct{}{}
			continue
		}
		delErr := s.fbzSubscriptions.DeleteSubscription(ctx, fbzSubID)
		if delErr == nil || errors.Is(delErr, ErrFBZSubscriptionNotFound) {
			s.markFBZDeleted(fbzSubID, s.nowFn())
			if _, dbErr := s.store.writer.ExecContext(ctx, `
				DELETE FROM subscription_fbz_pending_deletes WHERE fbz_sub_id = ?
			`, fbzSubID); dbErr != nil && s.logger != nil {
				s.logger.Warn("清理已完成补偿删除的 FBZ 记录失败", "fbz_sub_id", fbzSubID, "error", dbErr)
			}
			continue
		}
		stillPending[fbzSubID] = struct{}{}
		if s.logger != nil {
			s.logger.Warn("补偿删除 FBZ 订阅失败，将在下轮重试", "fbz_sub_id", fbzSubID, "error", delErr)
		}
	}
	return stillPending
}

// SyncFBZSubscriptions synchronizes FBZ native resource-source subscriptions into
// MediaHub's content_subscriptions without mutating FBZ state during import, then
// reconciles any completed/wash_pending reverse pauses.
func (s *Service) SyncFBZSubscriptions(ctx context.Context) (*FBZSyncResult, error) {
	s.fbzSyncMu.Lock()
	defer s.fbzSyncMu.Unlock()

	if s == nil || s.store == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() {
		return nil, ErrFBZNotConfigured
	}

	syncStartedAt := s.nowFn()
	pendingDeletes := s.reconcilePendingFBZDeletes(ctx)

	remoteItems, err := s.fbzSubscriptions.ListSubscriptions(ctx)
	if err != nil {
		if errors.Is(err, ErrFBZSubscriptionsUnsupported) {
			return &FBZSyncResult{Unsupported: true}, nil
		}
		return nil, err
	}

	result := &FBZSyncResult{
		Fetched: len(remoteItems),
	}

	existingByFBZID, err := s.loadFBZLinkSnapshots(ctx)
	if err != nil {
		return nil, err
	}

	type tmdbCacheKey struct {
		mediaType string
		tmdbID    int64
	}
	tmdbCache := make(map[tmdbCacheKey]*TMDBMetadataMatch)
	fetchTMDBMeta := func(mediaType string, tmdbID int64, title string) *TMDBMetadataMatch {
		key := tmdbCacheKey{mediaType: mediaType, tmdbID: tmdbID}
		if cached, ok := tmdbCache[key]; ok {
			return cached
		}
		var meta *TMDBMetadataMatch
		if s.tmdbResolver != nil {
			if dr, ok := s.tmdbResolver.(TMDBDetailResolver); ok && tmdbID > 0 {
				if m, mErr := dr.ResolveByTMDBID(ctx, mediaType, tmdbID); mErr == nil && m != nil {
					meta = m
				}
			}
			if meta == nil && strings.TrimSpace(title) != "" {
				if m, mErr := s.tmdbResolver.ResolveByTitle(ctx, title, mediaType, 0); mErr == nil && m != nil {
					meta = m
				}
			}
		}
		tmdbCache[key] = meta
		return meta
	}

	now := s.store.nowText()
	seenRemoteIDs := make(map[string]struct{}, len(remoteItems))
	hasNewOrLinked := false
	hasNewOrLinkedForAutoCheck := false

	for _, item := range remoteItems {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		subID := strings.TrimSpace(item.ID)
		title := strings.TrimSpace(item.Title)
		if subID == "" || item.TMDBID <= 0 || title == "" {
			result.Skipped++
			continue
		}
		if _, pendingDel := pendingDeletes[subID]; pendingDel || s.wasFBZDeletedSince(subID, syncStartedAt) {
			result.Skipped++
			continue
		}
		seenRemoteIDs[subID] = struct{}{}

		existingLinks := existingByFBZID[subID]
		existingBySubID := make(map[int64]fbzLinkSnapshot, len(existingLinks))
		for _, lk := range existingLinks {
			existingBySubID[lk.SubscriptionID] = lk
		}

		if len(existingLinks) == 0 && !item.Enabled {
			result.Skipped++
			continue
		}

		mediaType := normalizeMediaType(item.MediaType)
		var seasons []int
		if mediaType == "movie" {
			seasons = []int{0}
		} else {
			seasons = resolveFBZTargetSeasons(item, existingLinks)
			if len(seasons) == 0 {
				meta := fetchTMDBMeta("tv", item.TMDBID, title)
				if meta != nil && meta.LatestSeason > 0 {
					seasons = []int{meta.LatestSeason}
				} else {
					seasons = []int{1}
				}
			}
		}

		pluginID := strings.TrimSpace(item.PluginID)
		lastStatus := strings.TrimSpace(item.LastStatus)
		lastMessage := strings.TrimSpace(item.LastMessage)

		for _, season := range seasons {
			localSub, err := s.store.FindDuplicateContent(ctx, mediaType, item.TMDBID, season, title, 0, 0)
			if err != nil {
				return nil, err
			}

			if localSub == nil {
				if !item.Enabled {
					result.Skipped++
					continue
				}
				meta := fetchTMDBMeta(mediaType, item.TMDBID, title)
				var origTitle, posterPath, overview string
				var year, totalEpisodes int
				if meta != nil {
					origTitle = strings.TrimSpace(meta.OriginalTitle)
					posterPath = strings.TrimSpace(meta.PosterPath)
					overview = strings.TrimSpace(meta.Overview)
					year = meta.Year
					if mediaType == "tv" && meta.SeasonEpisodes != nil {
						totalEpisodes = meta.SeasonEpisodes[season]
					}
				}
				var defaultTplID *int64
				if tpl, tErr := s.store.GetDefaultRuleTemplate(ctx, mediaType); tErr == nil && tpl != nil && tpl.ID > 0 {
					idCopy := tpl.ID
					defaultTplID = &idCopy
				}
				if err := s.createFBZLinkedSubscription(ctx, ContentSubscription{
					Title:              title,
					OriginalTitle:      origTitle,
					MediaType:          mediaType,
					TMDBID:             item.TMDBID,
					Year:               year,
					PosterPath:         posterPath,
					Overview:           overview,
					Season:             season,
					TotalEpisodes:      totalEpisodes,
					DownloadedEpisodes: []int{},
					RuleTemplateID:     defaultTplID,
					RuleConfig:         RuleConfig{},
					SourceTag:          "fbz_subscription",
					ExternalRef:        fbzSubExternalRefPrefix + subID,
					Enabled:            true,
					Status:             StatusActive,
				}, subID, pluginID, true, lastStatus, lastMessage, now); err != nil {
					return nil, err
				}
				result.Created++
				hasNewOrLinked = true
				if !isFBZStatusFulfilledOrInFlight(lastStatus) {
					hasNewOrLinkedForAutoCheck = true
				}
				continue
			}

			prevLink, wasLinked := existingBySubID[localSub.ID]
			if !wasLinked {
				resumed, err := s.linkExistingToFBZSubscription(ctx, *localSub, subID, pluginID, item.Enabled, lastStatus, lastMessage, now)
				if err != nil {
					return nil, err
				}
				result.Linked++
				if resumed {
					result.Resumed++
				}
				hasNewOrLinked = true
				if item.Enabled && ((localSub.Enabled && localSub.Status == StatusActive) || resumed) && !isFBZStatusFulfilledOrInFlight(lastStatus) {
					hasNewOrLinkedForAutoCheck = true
				}
				continue
			}

			paused, resumed, err := s.updateExistingFBZLink(ctx, *localSub, prevLink, subID, pluginID, item.Enabled, lastStatus, lastMessage, now)
			if err != nil {
				return nil, err
			}
			switch {
			case paused:
				result.Paused++
			case resumed:
				result.Resumed++
			default:
				result.Updated++
			}
		}
	}

	// Clean up historical links whose fbz_sub_id disappeared from a successful remote listing.
	for oldFBZSubID := range existingByFBZID {
		if _, stillExists := seenRemoteIDs[oldFBZSubID]; stillExists {
			continue
		}
		if _, pendingDel := pendingDeletes[oldFBZSubID]; pendingDel || s.wasFBZDeletedSince(oldFBZSubID, syncStartedAt) {
			continue
		}
		pausedCount, err := s.unlinkVanishedFBZSubscription(ctx, oldFBZSubID, now)
		if err != nil {
			return nil, err
		}
		result.Unlinked++
		result.Paused += pausedCount
	}

	if hasNewOrLinked {
		s.NotifyLibraryAdded()
	}
	if hasNewOrLinkedForAutoCheck {
		if autoCfg, cfgErr := s.GetAutoRunnerConfig(ctx); cfgErr == nil && autoCfg.Enabled {
			s.WakeAutoContentCheck()
		}
	}

	result.Reconciled = s.reconcileFBZSubscriptionStates(ctx)
	return result, nil
}

func resolveFBZTargetSeasons(item FBZSubscriptionItem, existingLinks []fbzLinkSnapshot) []int {
	if seasons := uniquePositiveInts(item.TargetSeasons); len(seasons) > 0 {
		return seasons
	}
	epSeasons := make([]int, 0, len(item.TargetEpisodes))
	for _, ep := range item.TargetEpisodes {
		if ep.Season > 0 {
			epSeasons = append(epSeasons, ep.Season)
		}
	}
	if seasons := uniquePositiveInts(epSeasons); len(seasons) > 0 {
		return seasons
	}
	linkSeasons := make([]int, 0, len(existingLinks))
	for _, lk := range existingLinks {
		if lk.Season > 0 {
			linkSeasons = append(linkSeasons, lk.Season)
		}
	}
	return uniquePositiveInts(linkSeasons)
}

func uniquePositiveInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := make([]int, 0, len(in))
	for _, v := range in {
		if v > 0 {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Service) loadFBZLinkSnapshots(ctx context.Context) (map[string][]fbzLinkSnapshot, error) {
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT l.fbz_sub_id, l.subscription_id, l.plugin_id, l.fbz_enabled,
			l.fbz_last_status, l.fbz_last_message, l.fbz_fulfilled_at, l.pending_action,
			c.season, c.source_tag, c.status, c.enabled
		FROM subscription_fbz_links l
		JOIN content_subscriptions c ON c.id = l.subscription_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string][]fbzLinkSnapshot)
	for rows.Next() {
		var lk fbzLinkSnapshot
		var fbzEn, localEn int
		if err := rows.Scan(
			&lk.FBZSubID, &lk.SubscriptionID, &lk.PluginID, &fbzEn,
			&lk.FBZLastStatus, &lk.FBZLastMessage, &lk.FBZFulfilledAt, &lk.PendingAction,
			&lk.Season, &lk.SourceTag, &lk.Status, &localEn,
		); err != nil {
			return nil, err
		}
		lk.FBZEnabled = fbzEn != 0
		lk.FBZLastStatus = strings.TrimSpace(lk.FBZLastStatus)
		lk.FBZLastMessage = strings.TrimSpace(lk.FBZLastMessage)
		lk.FBZFulfilledAt = strings.TrimSpace(lk.FBZFulfilledAt)
		lk.PendingAction = strings.TrimSpace(lk.PendingAction)
		lk.Enabled = localEn != 0
		out[lk.FBZSubID] = append(out[lk.FBZSubID], lk)
	}
	return out, rows.Err()
}

func (s *Service) createFBZLinkedSubscription(
	ctx context.Context,
	sub ContentSubscription,
	fbzSubID, pluginID string,
	fbzEnabled bool,
	lastStatus, lastMessage, now string,
) error {
	dlJSON, _ := json.Marshal(nonNilIntSlice(sub.DownloadedEpisodes))
	rcJSON, _ := json.Marshal(sub.RuleConfig)
	var tplID any
	if sub.RuleTemplateID != nil && *sub.RuleTemplateID > 0 {
		tplID = *sub.RuleTemplateID
	}

	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO content_subscriptions (
			title, original_title, media_type, tmdb_id, imdb_id, year, poster_path, overview,
			season, start_episode, total_episodes, downloaded_episodes_json,
			rule_template_id, include_regex, exclude_regex, rule_config_json,
			save_dir_override, source_tag, external_ref, next_check_at, enabled, status,
			last_checked_at, last_matched_at, last_error, match_count, fail_count, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'fbz_subscription', ?, '', 1, 'active', '', '', '', 0, 0, ?, ?)
	`,
		sub.Title, sub.OriginalTitle, sub.MediaType, sub.TMDBID, sub.IMDBID, sub.Year, sub.PosterPath, sub.Overview,
		sub.Season, sub.StartEpisode, sub.TotalEpisodes, string(dlJSON),
		tplID, sub.IncludeRegex, sub.ExcludeRegex, string(rcJSON),
		sub.SaveDirOverride, sub.ExternalRef, now, now,
	)
	if err != nil {
		return err
	}
	subID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	fulfilledAt := ""
	if isFBZStatusFulfilledOrInFlight(lastStatus) {
		fulfilledAt = now
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO subscription_fbz_links
			(fbz_sub_id, subscription_id, plugin_id, fbz_enabled, fbz_last_status, fbz_last_message, fbz_fulfilled_at, synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fbz_sub_id, subscription_id) DO UPDATE SET
			plugin_id = excluded.plugin_id,
			fbz_enabled = excluded.fbz_enabled,
			fbz_last_status = excluded.fbz_last_status,
			fbz_last_message = excluded.fbz_last_message,
			fbz_fulfilled_at = excluded.fbz_fulfilled_at,
			synced_at = excluded.synced_at
	`, fbzSubID, subID, pluginID, boolToInt(fbzEnabled), lastStatus, lastMessage, fulfilledAt, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) linkExistingToFBZSubscription(
	ctx context.Context,
	localSub ContentSubscription,
	fbzSubID, pluginID string,
	fbzEnabled bool,
	lastStatus, lastMessage, now string,
) (resumed bool, err error) {
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var hadAnyFBZLink int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_fbz_links WHERE subscription_id = ?`, localSub.ID).Scan(&hadAnyFBZLink); err != nil {
		return false, err
	}

	fulfilledAt := ""
	if isFBZStatusFulfilledOrInFlight(lastStatus) {
		fulfilledAt = now
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO subscription_fbz_links
			(fbz_sub_id, subscription_id, plugin_id, fbz_enabled, fbz_last_status, fbz_last_message, fbz_fulfilled_at, synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fbz_sub_id, subscription_id) DO UPDATE SET
			plugin_id = excluded.plugin_id,
			fbz_enabled = excluded.fbz_enabled,
			fbz_last_status = excluded.fbz_last_status,
			fbz_last_message = excluded.fbz_last_message,
			fbz_fulfilled_at = excluded.fbz_fulfilled_at,
			synced_at = excluded.synced_at
	`, fbzSubID, localSub.ID, pluginID, boolToInt(fbzEnabled), lastStatus, lastMessage, fulfilledAt, now); err != nil {
		return false, err
	}

	if localSub.SourceTag == "fbz_subscription" && localSub.ExternalRef == "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE content_subscriptions SET external_ref = ? WHERE id = ? AND external_ref = ''
		`, fbzSubExternalRefPrefix+fbzSubID, localSub.ID); err != nil {
			return false, err
		}
	}

	if localSub.SourceTag == "fbz_subscription" && localSub.Status == StatusPaused && hadAnyFBZLink == 0 && fbzEnabled {
		res, err := tx.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET enabled = 1, status = 'active', last_error = '', updated_at = ?
			WHERE id = ? AND source_tag = 'fbz_subscription' AND status = 'paused'
		`, now, localSub.ID)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			resumed = true
		}
	}

	return resumed, tx.Commit()
}

func (s *Service) updateExistingFBZLink(
	ctx context.Context,
	localSub ContentSubscription,
	prevLink fbzLinkSnapshot,
	fbzSubID, pluginID string,
	fbzEnabled bool,
	lastStatus, lastMessage, now string,
) (paused bool, resumed bool, err error) {
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback() }()

	nextFulfilledAt := resolveNextFBZFulfilledAt(
		prevLink.FBZLastStatus,
		prevLink.FBZLastMessage,
		prevLink.FBZFulfilledAt,
		lastStatus,
		lastMessage,
		now,
	)
	if _, err := tx.ExecContext(ctx, `
		UPDATE subscription_fbz_links
		SET plugin_id = ?, fbz_enabled = ?, fbz_last_status = ?, fbz_last_message = ?, fbz_fulfilled_at = ?, synced_at = ?
		WHERE fbz_sub_id = ? AND subscription_id = ?
	`, pluginID, boolToInt(fbzEnabled), lastStatus, lastMessage, nextFulfilledAt, now, fbzSubID, localSub.ID); err != nil {
		return false, false, err
	}

	if prevLink.PendingAction != "" {
		return false, false, tx.Commit()
	}

	if prevLink.FBZEnabled && !fbzEnabled {
		if localSub.SourceTag == "fbz_subscription" && localSub.Status == StatusActive {
			var managedPaused int
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(managed_paused, 0) FROM subscription_lifecycle_states WHERE subscription_id = ?`, localSub.ID).Scan(&managedPaused)
			res, err := tx.ExecContext(ctx, `
				UPDATE content_subscriptions
				SET enabled = 0, status = 'paused', next_check_at = '', updated_at = ?
				WHERE id = ? AND source_tag = 'fbz_subscription' AND status = 'active'
				  AND NOT EXISTS (
					SELECT 1 FROM subscription_fbz_links
					WHERE subscription_id = content_subscriptions.id AND fbz_enabled = 1
				  )
				  AND NOT EXISTS (
					SELECT 1 FROM subscription_request_links
					WHERE subscription_id = content_subscriptions.id
				  )
			`, now, localSub.ID)
			if err != nil {
				return false, false, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				paused = true
				if managedPaused == 0 {
					_, _ = tx.ExecContext(ctx, `
						INSERT INTO subscription_lifecycle_states (subscription_id, pause_reason, managed_paused, paused_since_at, last_reason, updated_at)
						VALUES (?, 'external', 0, ?, 'FBZ 侧手动暂停', ?)
						ON CONFLICT(subscription_id) DO UPDATE SET
							pause_reason = CASE WHEN managed_paused = 1 THEN pause_reason ELSE 'external' END,
							managed_paused = CASE WHEN managed_paused = 1 THEN managed_paused ELSE 0 END,
							paused_since_at = CASE WHEN managed_paused = 1 THEN paused_since_at ELSE excluded.paused_since_at END,
							last_reason = CASE WHEN managed_paused = 1 THEN last_reason ELSE excluded.last_reason END,
							updated_at = excluded.updated_at
					`, localSub.ID, now, now)
				}
			}
		} else if localSub.SourceTag == "fbz_subscription" && localSub.Status == StatusPaused {
			// Preserve managed_paused=1 when FBZ echoes back our own automated pause.
			// Do not reclassify it as an external manual pause.
		}
	} else if !prevLink.FBZEnabled && fbzEnabled {
		if localSub.SourceTag == "fbz_subscription" && localSub.Status == StatusPaused {
			var managedPaused int
			var pauseReason string
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(managed_paused, 0), COALESCE(pause_reason, '') FROM subscription_lifecycle_states WHERE subscription_id = ?`, localSub.ID).Scan(&managedPaused, &pauseReason)
			if managedPaused == 1 && pauseReason != PauseReasonExternal {
				return false, false, tx.Commit()
			}
			res, err := tx.ExecContext(ctx, `
				UPDATE content_subscriptions
				SET enabled = 1, status = 'active', last_error = '', updated_at = ?
				WHERE id = ? AND source_tag = 'fbz_subscription' AND status = 'paused'
			`, now, localSub.ID)
			if err != nil {
				return false, false, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				resumed = true
				_, _ = tx.ExecContext(ctx, `
					UPDATE subscription_lifecycle_states
					SET pause_reason = '', managed_paused = 0, paused_since_at = '', wake_at = '', next_probe_at = '',
					    last_download_activity_at = ?, last_reason = 'FBZ 侧恢复追踪', updated_at = ?
					WHERE subscription_id = ?
				`, now, now, localSub.ID)
			}
		}
	}

	return paused, resumed, tx.Commit()
}

func (s *Service) unlinkVanishedFBZSubscription(ctx context.Context, fbzSubID, now string) (int, error) {
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT subscription_id FROM subscription_fbz_links WHERE fbz_sub_id = ?`, fbzSubID)
	if err != nil {
		return 0, err
	}
	var subIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		subIDs = append(subIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM subscription_fbz_links WHERE fbz_sub_id = ?`, fbzSubID); err != nil {
		return 0, err
	}

	oldRef := fbzSubExternalRefPrefix + fbzSubID
	pausedCount := 0
	for _, subID := range subIDs {
		if _, err := tx.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET external_ref = COALESCE((
				SELECT 'fbz_sub:' || MIN(fbz_sub_id)
				FROM subscription_fbz_links
				WHERE subscription_id = content_subscriptions.id
			), '')
			WHERE id = ? AND external_ref = ?
		`, subID, oldRef); err != nil {
			return 0, err
		}

		res, err := tx.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET enabled = 0, status = 'paused', next_check_at = '', last_error = 'FBZ 侧订阅已移除', updated_at = ?
			WHERE id = ? AND source_tag = 'fbz_subscription' AND status = 'active'
			  AND NOT EXISTS (
				SELECT 1 FROM subscription_fbz_links
				WHERE subscription_id = content_subscriptions.id
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM subscription_request_links
				WHERE subscription_id = content_subscriptions.id
			  )
		`, now, subID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			pausedCount++
		}
	}

	return pausedCount, tx.Commit()
}

// reconcileFBZSubscriptionStates retries pending pause/resume actions and pauses any
// FBZ subscription whose linked MediaHub subscriptions are all completed or wash_pending.
// Runs HTTP outside SQLite transactions.
func (s *Service) reconcileFBZSubscriptionStates(ctx context.Context) int {
	if s == nil || s.store == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() {
		return 0
	}
	s.fbzReconcileMu.Lock()
	defer s.fbzReconcileMu.Unlock()

	type pendingStateRow struct {
		fbzSubID  string
		hasActive bool
	}

	reconciled := 0
	failedPauseIDs := make(map[string]struct{})

	// (a) Reconcile pending_action = 'pause'
	pauseRows, err := s.store.reader.QueryContext(ctx, `
		SELECT l.fbz_sub_id,
			MAX(CASE WHEN c.enabled = 1 AND c.status = 'active' THEN 1 ELSE 0 END) AS has_active
		FROM subscription_fbz_links l
		JOIN content_subscriptions c ON c.id = l.subscription_id
		WHERE l.fbz_sub_id IN (
			SELECT DISTINCT fbz_sub_id FROM subscription_fbz_links WHERE pending_action = 'pause'
		)
		GROUP BY l.fbz_sub_id
	`)
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("查询待补偿暂停的 FBZ 订阅失败", "error", err)
		}
	} else {
		var pendingPauses []pendingStateRow
		for pauseRows.Next() {
			var id string
			var hasActive int
			if scanErr := pauseRows.Scan(&id, &hasActive); scanErr == nil && strings.TrimSpace(id) != "" {
				pendingPauses = append(pendingPauses, pendingStateRow{
					fbzSubID:  strings.TrimSpace(id),
					hasActive: hasActive != 0,
				})
			}
		}
		pauseRows.Close()

		for _, item := range pendingPauses {
			if ctx.Err() != nil {
				break
			}
			if item.hasActive {
				_, _ = s.store.writer.ExecContext(ctx, `
					UPDATE subscription_fbz_links SET pending_action = '' WHERE fbz_sub_id = ? AND pending_action = 'pause'
				`, item.fbzSubID)
				continue
			}
			_, patchErr := s.fbzSubscriptions.PatchSubscription(ctx, item.fbzSubID, FBZSubscriptionPatch{Enabled: boolPtr(false)})
			if patchErr == nil || errors.Is(patchErr, ErrFBZSubscriptionNotFound) {
				if _, dbErr := s.store.writer.ExecContext(ctx, `
					UPDATE subscription_fbz_links SET fbz_enabled = 0, pending_action = '', synced_at = ? WHERE fbz_sub_id = ?
				`, s.store.nowText(), item.fbzSubID); dbErr != nil && s.logger != nil {
					s.logger.Warn("更新本地 FBZ 链接暂停补偿状态失败", "fbz_sub_id", item.fbzSubID, "error", dbErr)
				} else {
					reconciled++
				}
				continue
			}
			failedPauseIDs[item.fbzSubID] = struct{}{}
			if s.logger != nil {
				s.logger.Warn("补偿暂停 FBZ 订阅失败，将在下轮自动重试", "fbz_sub_id", item.fbzSubID, "error", patchErr)
			}
		}
	}

	// (b) Reconcile pending_action = 'resume'
	resumeRows, err := s.store.reader.QueryContext(ctx, `
		SELECT l.fbz_sub_id,
			MAX(CASE WHEN c.enabled = 1 AND c.status = 'active' THEN 1 ELSE 0 END) AS has_active
		FROM subscription_fbz_links l
		JOIN content_subscriptions c ON c.id = l.subscription_id
		WHERE l.fbz_sub_id IN (
			SELECT DISTINCT fbz_sub_id FROM subscription_fbz_links WHERE pending_action = 'resume'
		)
		GROUP BY l.fbz_sub_id
	`)
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("查询待补偿恢复的 FBZ 订阅失败", "error", err)
		}
	} else {
		var pendingResumes []pendingStateRow
		for resumeRows.Next() {
			var id string
			var hasActive int
			if scanErr := resumeRows.Scan(&id, &hasActive); scanErr == nil && strings.TrimSpace(id) != "" {
				pendingResumes = append(pendingResumes, pendingStateRow{
					fbzSubID:  strings.TrimSpace(id),
					hasActive: hasActive != 0,
				})
			}
		}
		resumeRows.Close()

		for _, item := range pendingResumes {
			if ctx.Err() != nil {
				break
			}
			if !item.hasActive {
				_, _ = s.store.writer.ExecContext(ctx, `
					UPDATE subscription_fbz_links SET pending_action = '' WHERE fbz_sub_id = ? AND pending_action = 'resume'
				`, item.fbzSubID)
				continue
			}
			_, patchErr := s.fbzSubscriptions.PatchSubscription(ctx, item.fbzSubID, FBZSubscriptionPatch{Enabled: boolPtr(true)})
			if patchErr == nil {
				if _, dbErr := s.store.writer.ExecContext(ctx, `
					UPDATE subscription_fbz_links SET fbz_enabled = 1, pending_action = '', synced_at = ? WHERE fbz_sub_id = ?
				`, s.store.nowText(), item.fbzSubID); dbErr != nil && s.logger != nil {
					s.logger.Warn("更新本地 FBZ 链接恢复补偿状态失败", "fbz_sub_id", item.fbzSubID, "error", dbErr)
				} else {
					reconciled++
				}
				continue
			}
			if errors.Is(patchErr, ErrFBZSubscriptionNotFound) {
				_, _ = s.store.writer.ExecContext(ctx, `
					UPDATE subscription_fbz_links SET pending_action = '' WHERE fbz_sub_id = ? AND pending_action = 'resume'
				`, item.fbzSubID)
				continue
			}
			if s.logger != nil {
				s.logger.Warn("补偿恢复 FBZ 订阅失败，将在下轮自动重试", "fbz_sub_id", item.fbzSubID, "error", patchErr)
			}
		}
	}

	// (c) Reconcile completed / wash_pending reverse pauses
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT l.fbz_sub_id
		FROM subscription_fbz_links l
		JOIN content_subscriptions c ON c.id = l.subscription_id
		GROUP BY l.fbz_sub_id
		HAVING MAX(l.fbz_enabled) = 1
		   AND MIN(c.status IN ('completed', 'wash_pending')) = 1
	`)
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("查询待反向暂停的 FBZ 订阅失败", "error", err)
		}
		return reconciled
	}
	var fbzSubIDs []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr == nil && strings.TrimSpace(id) != "" {
			fbzSubIDs = append(fbzSubIDs, strings.TrimSpace(id))
		}
	}
	rows.Close()

	for _, fbzSubID := range fbzSubIDs {
		if ctx.Err() != nil {
			break
		}
		if _, alreadyFailed := failedPauseIDs[fbzSubID]; alreadyFailed {
			continue
		}
		_, patchErr := s.fbzSubscriptions.PatchSubscription(ctx, fbzSubID, FBZSubscriptionPatch{Enabled: boolPtr(false)})
		if patchErr == nil || errors.Is(patchErr, ErrFBZSubscriptionNotFound) {
			if _, dbErr := s.store.writer.ExecContext(ctx, `
				UPDATE subscription_fbz_links SET fbz_enabled = 0, pending_action = '', synced_at = ? WHERE fbz_sub_id = ?
			`, s.store.nowText(), fbzSubID); dbErr != nil && s.logger != nil {
				s.logger.Warn("更新本地 FBZ 链接暂停状态失败", "fbz_sub_id", fbzSubID, "error", dbErr)
			} else {
				reconciled++
			}
			continue
		}
		if s.logger != nil {
			s.logger.Warn("入库后反向暂停 FBZ 订阅失败，将在下轮自动重试", "fbz_sub_id", fbzSubID, "error", patchErr)
		}
	}
	return reconciled
}

func (s *Service) syncFBZPauseForSubscriptionIDs(ctx context.Context, subIDs []int64) {
	if s == nil || s.store == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() || len(subIDs) == 0 {
		return
	}
	placeholders, args := int64InClause(subIDs)
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT l.fbz_sub_id
		FROM subscription_fbz_links l
		JOIN content_subscriptions c ON c.id = l.subscription_id
		WHERE l.fbz_sub_id IN (
			SELECT DISTINCT fbz_sub_id FROM subscription_fbz_links
			WHERE subscription_id IN `+placeholders+` AND fbz_enabled = 1
		)
		GROUP BY l.fbz_sub_id
		HAVING MAX(l.fbz_enabled) = 1
		   AND MIN(c.enabled = 0 OR c.status != 'active') = 1
	`, args...)
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("查询暂停联动 FBZ 订阅失败", "error", err)
		}
		return
	}
	var fbzSubIDs []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr == nil && strings.TrimSpace(id) != "" {
			fbzSubIDs = append(fbzSubIDs, strings.TrimSpace(id))
		}
	}
	rows.Close()

	for _, fbzSubID := range fbzSubIDs {
		_, patchErr := s.fbzSubscriptions.PatchSubscription(ctx, fbzSubID, FBZSubscriptionPatch{Enabled: boolPtr(false)})
		if patchErr == nil || errors.Is(patchErr, ErrFBZSubscriptionNotFound) {
			_, _ = s.store.writer.ExecContext(ctx, `
				UPDATE subscription_fbz_links SET fbz_enabled = 0, pending_action = '', synced_at = ? WHERE fbz_sub_id = ?
			`, s.store.nowText(), fbzSubID)
			continue
		}
		_, _ = s.store.writer.ExecContext(ctx, `
			UPDATE subscription_fbz_links SET pending_action = 'pause' WHERE fbz_sub_id = ?
		`, fbzSubID)
		if s.logger != nil {
			s.logger.Warn("反向暂停 FBZ 订阅失败，将在下轮同步补偿", "fbz_sub_id", fbzSubID, "error", patchErr)
		}
	}
}

func (s *Service) syncFBZResumeForSubscriptionIDs(ctx context.Context, subIDs []int64) {
	if s == nil || s.store == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() || len(subIDs) == 0 {
		return
	}
	placeholders, args := int64InClause(subIDs)
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE subscription_fbz_links
		SET pending_action = ''
		WHERE fbz_sub_id IN (
			SELECT DISTINCT fbz_sub_id FROM subscription_fbz_links
			WHERE subscription_id IN `+placeholders+` AND fbz_enabled = 1 AND pending_action = 'pause'
		)
	`, args...)
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT DISTINCT fbz_sub_id
		FROM subscription_fbz_links
		WHERE subscription_id IN `+placeholders+` AND fbz_enabled = 0
	`, args...)
	if err != nil {
		if s.logger != nil && ctx.Err() == nil {
			s.logger.Warn("查询恢复联动 FBZ 订阅失败", "error", err)
		}
		return
	}
	var fbzSubIDs []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr == nil && strings.TrimSpace(id) != "" {
			fbzSubIDs = append(fbzSubIDs, strings.TrimSpace(id))
		}
	}
	rows.Close()

	for _, fbzSubID := range fbzSubIDs {
		_, patchErr := s.fbzSubscriptions.PatchSubscription(ctx, fbzSubID, FBZSubscriptionPatch{Enabled: boolPtr(true)})
		if patchErr == nil {
			_, _ = s.store.writer.ExecContext(ctx, `
				UPDATE subscription_fbz_links SET fbz_enabled = 1, pending_action = '', synced_at = ? WHERE fbz_sub_id = ?
			`, s.store.nowText(), fbzSubID)
			continue
		}
		if errors.Is(patchErr, ErrFBZSubscriptionNotFound) {
			_, _ = s.store.writer.ExecContext(ctx, `
				UPDATE subscription_fbz_links SET pending_action = '' WHERE fbz_sub_id = ?
			`, fbzSubID)
			continue
		}
		_, _ = s.store.writer.ExecContext(ctx, `
			UPDATE subscription_fbz_links SET pending_action = 'resume' WHERE fbz_sub_id = ?
		`, fbzSubID)
		if s.logger != nil {
			s.logger.Warn("反向恢复 FBZ 订阅失败，将在下轮同步补偿", "fbz_sub_id", fbzSubID, "error", patchErr)
		}
	}
}

func (s *Service) listLinkedFBZSubIDs(ctx context.Context, subIDs []int64) []string {
	if s == nil || s.store == nil || len(subIDs) == 0 {
		return nil
	}
	placeholders, args := int64InClause(subIDs)
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT DISTINCT fbz_sub_id FROM subscription_fbz_links WHERE subscription_id IN `+placeholders,
		args...,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && strings.TrimSpace(id) != "" {
			out = append(out, strings.TrimSpace(id))
		}
	}
	return out
}

func (s *Service) syncFBZDeleteOrphanedSubIDs(ctx context.Context, candidateFBZSubIDs []string) {
	if s == nil || s.store == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() || len(candidateFBZSubIDs) == 0 {
		return
	}
	for _, fbzSubID := range candidateFBZSubIDs {
		fbzSubID = strings.TrimSpace(fbzSubID)
		if fbzSubID == "" {
			continue
		}
		var remaining int
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT COUNT(1)
			FROM subscription_fbz_links l
			JOIN content_subscriptions c ON c.id = l.subscription_id
			WHERE l.fbz_sub_id = ?
		`, fbzSubID).Scan(&remaining)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if remaining > 0 {
			continue
		}
		s.markFBZDeleted(fbzSubID, s.nowFn())
		if _, dbErr := s.store.writer.ExecContext(ctx, `
			INSERT OR REPLACE INTO subscription_fbz_pending_deletes (fbz_sub_id, created_at) VALUES (?, ?)
		`, fbzSubID, s.store.nowText()); dbErr != nil && s.logger != nil {
			s.logger.Warn("记录待补偿删除的 FBZ 订阅失败", "fbz_sub_id", fbzSubID, "error", dbErr)
		}
		delErr := s.fbzSubscriptions.DeleteSubscription(ctx, fbzSubID)
		if delErr == nil || errors.Is(delErr, ErrFBZSubscriptionNotFound) {
			if _, dbErr := s.store.writer.ExecContext(ctx, `
				DELETE FROM subscription_fbz_pending_deletes WHERE fbz_sub_id = ?
			`, fbzSubID); dbErr != nil && s.logger != nil {
				s.logger.Warn("清理已完成删除的 FBZ 补偿记录失败", "fbz_sub_id", fbzSubID, "error", dbErr)
			}
			continue
		}
		if s.logger != nil {
			s.logger.Warn("反向删除 FBZ 订阅失败，将在下轮同步补偿", "fbz_sub_id", fbzSubID, "error", delErr)
		}
	}
}

func (s *Service) syncFBZSubscriptionsBestEffort(ctx context.Context) {
	if s == nil || s.fbzSubscriptions == nil || !s.fbzSubscriptions.Configured() {
		return
	}
	if !s.fbzBgSyncing.CompareAndSwap(false, true) {
		return
	}
	defer s.fbzBgSyncing.Store(false)
	if _, err := s.SyncFBZSubscriptions(ctx); err != nil && !errors.Is(err, ErrFBZNotConfigured) && ctx.Err() == nil && s.logger != nil {
		s.logger.Warn("定时同步 FBZ 订阅失败", "error", err)
	}
}

func int64InClause(ids []int64) (string, []any) {
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	return "(" + strings.Join(placeholders, ",") + ")", args
}
