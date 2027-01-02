package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "no such table")
}

// ensureAssistantSchema idempotently creates all 9 Subscription Assistant tables and indexes.
// Matches migrations/mediahub/0012_subscription_assistant.sql verbatim.
func (st *Store) ensureAssistantSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS subscription_assistant_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER NOT NULL DEFAULT 0,
			dry_run INTEGER NOT NULL DEFAULT 1,
			interval_minutes INTEGER NOT NULL DEFAULT 30,
			config_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT OR IGNORE INTO subscription_assistant_config (id) VALUES (1)`,
		`CREATE TABLE IF NOT EXISTS subscription_lifecycle_states (
			subscription_id INTEGER PRIMARY KEY REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			pending_sources_json TEXT NOT NULL DEFAULT '[]',
			pause_reason TEXT NOT NULL DEFAULT '' CHECK(pause_reason IN ('', 'external', 'auto_source', 'pre_air', 'airing_gap', 'no_download')),
			managed_paused INTEGER NOT NULL DEFAULT 0,
			paused_since_at TEXT NOT NULL DEFAULT '',
			wake_at TEXT NOT NULL DEFAULT '',
			last_probe_at TEXT NOT NULL DEFAULT '',
			next_probe_at TEXT NOT NULL DEFAULT '',
			wash_entered_at TEXT NOT NULL DEFAULT '',
			guard_started_at TEXT NOT NULL DEFAULT '',
			guard_deadline_at TEXT NOT NULL DEFAULT '',
			last_download_activity_at TEXT NOT NULL DEFAULT '',
			last_reason TEXT NOT NULL DEFAULT '',
			archived INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_lifecycle_pause
			ON subscription_lifecycle_states (managed_paused, pause_reason, next_probe_at)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_lifecycle_wash
			ON subscription_lifecycle_states (wash_entered_at)`,
		`CREATE TABLE IF NOT EXISTS subscription_completion_snapshots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL DEFAULT 'tv' CHECK(media_type IN ('movie', 'tv')),
			season INTEGER NOT NULL DEFAULT 0,
			snapshot_total_episodes INTEGER NOT NULL DEFAULT 0,
			snapshot_aired_episodes INTEGER NOT NULL DEFAULT 0,
			snapshot_downloaded_json TEXT NOT NULL DEFAULT '[]',
			tmdb_status TEXT NOT NULL DEFAULT '',
			reopened_count INTEGER NOT NULL DEFAULT 0,
			last_rechecked_at TEXT NOT NULL DEFAULT '',
			next_recheck_at TEXT NOT NULL DEFAULT '',
			completed_at TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_sub_completion_snap_sub
			ON subscription_completion_snapshots (subscription_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_completion_snap_recheck
			ON subscription_completion_snapshots (expires_at, next_recheck_at)`,
		`CREATE TABLE IF NOT EXISTS subscription_episode_volatility (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			total_episodes INTEGER NOT NULL DEFAULT 0,
			aired_episodes INTEGER NOT NULL DEFAULT 0,
			undated_episodes INTEGER NOT NULL DEFAULT 0,
			observed_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_ep_volatility_lookup
			ON subscription_episode_volatility (subscription_id, observed_at DESC)`,
		`CREATE TABLE IF NOT EXISTS subscription_deleted_fingerprints (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			info_hash TEXT NOT NULL DEFAULT '',
			torrent_guid TEXT NOT NULL DEFAULT '',
			title_fingerprint TEXT NOT NULL DEFAULT '',
			provider TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			retry_count INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_deleted_fp_lookup
			ON subscription_deleted_fingerprints (subscription_id, expires_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_deleted_fp_hash
			ON subscription_deleted_fingerprints (info_hash, expires_at DESC)`,
		`CREATE TABLE IF NOT EXISTS subscription_management_policies (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			priority INTEGER NOT NULL DEFAULT 100,
			match_tmdb_id INTEGER NOT NULL DEFAULT 0,
			match_media_type TEXT NOT NULL DEFAULT 'all' CHECK(match_media_type IN ('all', 'movie', 'tv')),
			match_season INTEGER NOT NULL DEFAULT -1,
			match_source_tag TEXT NOT NULL DEFAULT '',
			match_requester_name TEXT NOT NULL DEFAULT '',
			match_title_pattern TEXT NOT NULL DEFAULT '',
			exclude_all INTEGER NOT NULL DEFAULT 1,
			excluded_domains_json TEXT NOT NULL DEFAULT '[]',
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_mgmt_policies_order
			ON subscription_management_policies (enabled DESC, priority ASC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS subscription_recognition_audits (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER DEFAULT NULL REFERENCES content_subscriptions(id) ON DELETE SET NULL,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL DEFAULT '',
			season INTEGER NOT NULL DEFAULT 0,
			provider TEXT NOT NULL DEFAULT '',
			channel TEXT NOT NULL DEFAULT 'cloud' CHECK(channel IN ('cloud', 'pt')),
			mode TEXT NOT NULL DEFAULT 'audit',
			decision TEXT NOT NULL DEFAULT 'audit' CHECK(decision IN ('allow', 'audit', 'block', 'hard_block')),
			reason_code TEXT NOT NULL DEFAULT '',
			reason_detail TEXT NOT NULL DEFAULT '',
			candidate_title TEXT NOT NULL DEFAULT '',
			candidate_year TEXT NOT NULL DEFAULT '',
			matched_rule TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_recog_audits_recent
			ON subscription_recognition_audits (created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_recog_audits_sub
			ON subscription_recognition_audits (subscription_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS subscription_assistant_runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			trigger_mode TEXT NOT NULL DEFAULT 'scheduled',
			domain_scope TEXT NOT NULL DEFAULT 'all',
			dry_run INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'running',
			scanned_count INTEGER NOT NULL DEFAULT 0,
			pending_count INTEGER NOT NULL DEFAULT 0,
			paused_count INTEGER NOT NULL DEFAULT 0,
			resumed_count INTEGER NOT NULL DEFAULT 0,
			guard_vetoed_count INTEGER NOT NULL DEFAULT 0,
			reopened_count INTEGER NOT NULL DEFAULT 0,
			wash_expired_count INTEGER NOT NULL DEFAULT 0,
			torrents_cleaned_count INTEGER NOT NULL DEFAULT 0,
			summary_json TEXT NOT NULL DEFAULT '{}',
			error_message TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sub_assistant_runs_started
			ON subscription_assistant_runs (started_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS tmdb_media_metadata_cache (
			media_type TEXT NOT NULL CHECK(media_type IN ('movie', 'tv')),
			tmdb_id INTEGER NOT NULL,
			season INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			release_date TEXT NOT NULL DEFAULT '',
			genres_json TEXT NOT NULL DEFAULT '[]',
			season_air_date TEXT NOT NULL DEFAULT '',
			episodes_json TEXT NOT NULL DEFAULT '[]',
			fetched_at TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (media_type, tmdb_id, season)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tmdb_meta_cache_exp
			ON tmdb_media_metadata_cache (expires_at)`,
	}
	for _, stmt := range stmts {
		if _, err := st.writer.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("subscription assistant schema exec: %w", err)
		}
	}
	return nil
}

// ---------------- Config ----------------

func (st *Store) GetAssistantConfig(ctx context.Context) (AssistantConfig, error) {
	def := DefaultAssistantConfig()
	if st == nil || st.reader == nil {
		return def, nil
	}
	var enabledInt, dryRunInt, intervalMin int
	var rawJSON, updatedAt string
	err := st.reader.QueryRowContext(ctx, `
		SELECT enabled, dry_run, interval_minutes, config_json, updated_at
		FROM subscription_assistant_config
		WHERE id = 1
	`).Scan(&enabledInt, &dryRunInt, &intervalMin, &rawJSON, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) || isMissingTableErr(err) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	cfg := def
	if trimmed := strings.TrimSpace(rawJSON); trimmed != "" && trimmed != "{}" {
		if uErr := json.Unmarshal([]byte(trimmed), &cfg); uErr != nil {
			cfg = def
		}
	}
	cfg.Enabled = enabledInt != 0
	cfg.DryRun = dryRunInt != 0
	if intervalMin > 0 {
		cfg.IntervalMinutes = intervalMin
	}
	cfg.UpdatedAt = updatedAt
	return NormalizeAssistantConfig(cfg), nil
}

func (st *Store) UpdateAssistantConfig(ctx context.Context, cfg AssistantConfig) (AssistantConfig, error) {
	clean, err := ValidateAssistantConfig(cfg)
	if err != nil {
		return cfg, err
	}
	now := st.nowText()
	clean.UpdatedAt = now
	rawJSON, err := json.Marshal(clean)
	if err != nil {
		return clean, err
	}
	_, err = st.writer.ExecContext(ctx, `
		INSERT INTO subscription_assistant_config (id, enabled, dry_run, interval_minutes, config_json, updated_at)
		VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			dry_run = excluded.dry_run,
			interval_minutes = excluded.interval_minutes,
			config_json = excluded.config_json,
			updated_at = excluded.updated_at
	`, boolToInt(clean.Enabled), boolToInt(clean.DryRun), clean.IntervalMinutes, string(rawJSON), now)
	if err != nil {
		return clean, err
	}
	return clean, nil
}

// ---------------- Lifecycle States ----------------

func (st *Store) GetLifecycleState(ctx context.Context, subID int64) (*SubscriptionLifecycleState, error) {
	if st == nil || st.reader == nil || subID <= 0 {
		return nil, nil
	}
	row := st.reader.QueryRowContext(ctx, `
		SELECT subscription_id, pending_sources_json, pause_reason, managed_paused,
		       paused_since_at, wake_at, last_probe_at, next_probe_at,
		       wash_entered_at, guard_started_at, guard_deadline_at,
		       last_download_activity_at, last_reason, archived, updated_at
		FROM subscription_lifecycle_states
		WHERE subscription_id = ?
	`, subID)
	ls, err := scanLifecycleState(row)
	if errors.Is(err, sql.ErrNoRows) || isMissingTableErr(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ls, nil
}

// HasAnyActiveCloudTransfer reports whether subscription subID has any unexpired 115 cloud
// transfer reservation (movie, full-season, or single-episode).
func (st *Store) HasAnyActiveCloudTransfer(ctx context.Context, subID int64, now time.Time) (bool, string, error) {
	if st == nil || st.reader == nil || subID <= 0 {
		return false, "", nil
	}
	if now.IsZero() {
		now = st.nowFn().UTC()
	}
	var provider string
	err := st.reader.QueryRowContext(ctx, `
		SELECT provider
		FROM subscription_cloud_transfers
		WHERE subscription_id = ?
		  AND expires_at != '' AND julianday(expires_at) > julianday(?)
		ORDER BY id DESC
		LIMIT 1
	`, subID, now.UTC().Format(time.RFC3339Nano)).Scan(&provider)
	if errors.Is(err, sql.ErrNoRows) || isMissingTableErr(err) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, formatCloudReservationReason(provider, "网盘已转存等待入库"), nil
}

func (st *Store) BatchGetLifecycleStates(ctx context.Context, subIDs []int64) (map[int64]*SubscriptionLifecycleState, error) {
	out := make(map[int64]*SubscriptionLifecycleState)
	if st == nil || st.reader == nil || len(subIDs) == 0 {
		return out, nil
	}
	placeholders, args := int64InClause(subIDs)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT subscription_id, pending_sources_json, pause_reason, managed_paused,
		       paused_since_at, wake_at, last_probe_at, next_probe_at,
		       wash_entered_at, guard_started_at, guard_deadline_at,
		       last_download_activity_at, last_reason, archived, updated_at
		FROM subscription_lifecycle_states
		WHERE subscription_id IN `+placeholders, args...)
	if err != nil {
		if isMissingTableErr(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		ls, sErr := scanLifecycleState(rows)
		if sErr != nil {
			return nil, sErr
		}
		cp := ls
		out[ls.SubscriptionID] = &cp
	}
	return out, rows.Err()
}

func (st *Store) UpsertLifecycleState(ctx context.Context, ls SubscriptionLifecycleState) error {
	if st == nil || st.writer == nil || ls.SubscriptionID <= 0 {
		return nil
	}
	now := st.nowText()
	ls.PendingSources = cleanLowerTokens(ls.PendingSources)
	ls.PauseReason = strings.ToLower(strings.TrimSpace(ls.PauseReason))
	ls.UpdatedAt = now
	pendingJSON := encodeJSONOr(ls.PendingSources, "[]")
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_lifecycle_states (
			subscription_id, pending_sources_json, pause_reason, managed_paused,
			paused_since_at, wake_at, last_probe_at, next_probe_at,
			wash_entered_at, guard_started_at, guard_deadline_at,
			last_download_activity_at, last_reason, archived, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(subscription_id) DO UPDATE SET
			pending_sources_json = excluded.pending_sources_json,
			pause_reason = excluded.pause_reason,
			managed_paused = excluded.managed_paused,
			paused_since_at = excluded.paused_since_at,
			wake_at = excluded.wake_at,
			last_probe_at = excluded.last_probe_at,
			next_probe_at = excluded.next_probe_at,
			wash_entered_at = excluded.wash_entered_at,
			guard_started_at = excluded.guard_started_at,
			guard_deadline_at = excluded.guard_deadline_at,
			last_download_activity_at = excluded.last_download_activity_at,
			last_reason = excluded.last_reason,
			archived = excluded.archived,
			updated_at = excluded.updated_at
	`,
		ls.SubscriptionID, pendingJSON, ls.PauseReason, boolToInt(ls.ManagedPaused),
		ls.PausedSinceAt, ls.WakeAt, ls.LastProbeAt, ls.NextProbeAt,
		ls.WashEnteredAt, ls.GuardStartedAt, ls.GuardDeadlineAt,
		ls.LastDownloadActivityAt, ls.LastReason, boolToInt(ls.Archived), ls.UpdatedAt,
	)
	return err
}

func scanLifecycleState(row rowScanner) (SubscriptionLifecycleState, error) {
	var ls SubscriptionLifecycleState
	var pendingJSON string
	var managedInt, archivedInt int
	err := row.Scan(
		&ls.SubscriptionID, &pendingJSON, &ls.PauseReason, &managedInt,
		&ls.PausedSinceAt, &ls.WakeAt, &ls.LastProbeAt, &ls.NextProbeAt,
		&ls.WashEnteredAt, &ls.GuardStartedAt, &ls.GuardDeadlineAt,
		&ls.LastDownloadActivityAt, &ls.LastReason, &archivedInt, &ls.UpdatedAt,
	)
	if err != nil {
		return ls, err
	}
	ls.PendingSources = decodeStringSliceJSON(pendingJSON)
	ls.ManagedPaused = managedInt != 0
	ls.Archived = archivedInt != 0
	return ls, nil
}

// HasBlockingPendingSource reports whether a subscription has active guard_veto or download_pending.
func (st *Store) HasBlockingPendingSource(ctx context.Context, subID int64) (bool, []string, error) {
	ls, err := st.GetLifecycleState(ctx, subID)
	if err != nil || ls == nil {
		return false, nil, err
	}
	var blockers []string
	for _, src := range ls.PendingSources {
		if src == PendingSourceGuard || src == PendingSourceDownload {
			blockers = append(blockers, src)
		}
	}
	return len(blockers) > 0, blockers, nil
}

func (st *Store) BuildLifecycleView(sub ContentSubscription, ls *SubscriptionLifecycleState, cfg AssistantConfig, policies []ManagementPolicy) *SubscriptionLifecycleView {
	view := &SubscriptionLifecycleView{}
	if ls != nil {
		if len(ls.PendingSources) > 0 {
			view.PendingSources = append([]string(nil), ls.PendingSources...)
		}
		view.PauseReason = ls.PauseReason
		view.ManagedPaused = ls.ManagedPaused
		view.PausedSinceAt = ls.PausedSinceAt
		view.WakeAt = ls.WakeAt
		view.NextProbeAt = ls.NextProbeAt
		view.WashEnteredAt = ls.WashEnteredAt
		view.GuardDeadlineAt = ls.GuardDeadlineAt
		view.LastReason = ls.LastReason
		view.Archived = ls.Archived
	}
	if sub.Status == StatusWashPending {
		anchorRaw := ""
		if ls != nil && strings.TrimSpace(ls.WashEnteredAt) != "" {
			anchorRaw = ls.WashEnteredAt
		} else {
			anchorRaw = sub.UpdatedAt
		}
		if anchor, ok := parseTimestampUTC(anchorRaw); ok {
			days := cfg.WashExpireMovieDays
			if sub.MediaType == "tv" {
				days = cfg.WashExpireTVDays
			}
			if days > 0 {
				view.WashExpireAt = anchor.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339Nano)
			}
		}
	}
	view.BadgeKey, view.BadgeLabel = LifecycleBadgeForState(sub, ls)
	if matched := MatchTopDownManagementPolicy(sub, policies); matched != nil {
		view.PolicyExempt = matched.ExcludeAll || len(matched.ExcludedDomains) > 0
		view.PolicyName = matched.Name
		if !matched.ExcludeAll && len(matched.ExcludedDomains) > 0 {
			view.ExcludedDomains = append([]string(nil), matched.ExcludedDomains...)
		}
	}
	if view.BadgeKey == "" && len(view.PendingSources) == 0 && view.PauseReason == "" &&
		!view.PolicyExempt && view.WashExpireAt == "" && !view.Archived && view.LastReason == "" {
		return nil
	}
	return view
}

func (st *Store) attachLifecycleViews(ctx context.Context, items []ContentSubscription) {
	if st == nil || st.reader == nil || len(items) == 0 {
		return
	}
	ids := make([]int64, 0, len(items))
	for i := range items {
		ids = append(ids, items[i].ID)
	}
	states, err := st.BatchGetLifecycleStates(ctx, ids)
	if err != nil {
		return
	}
	cfg, _ := st.GetAssistantConfig(ctx)
	policies, _ := st.ListManagementPolicies(ctx, true)
	for i := range items {
		if view := st.BuildLifecycleView(items[i], states[items[i].ID], cfg, policies); view != nil {
			items[i].Lifecycle = view
		}
	}
}

func (st *Store) BuildLifecycleSummary(ctx context.Context) (*LifecycleSummary, error) {
	if st == nil || st.reader == nil {
		return &LifecycleSummary{}, nil
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT c.status, c.enabled,
		       COALESCE(ls.pending_sources_json, '[]'),
		       COALESCE(ls.pause_reason, ''),
		       COALESCE(ls.managed_paused, 0),
		       COALESCE(ls.archived, 0)
		FROM content_subscriptions c
		LEFT JOIN subscription_lifecycle_states ls ON ls.subscription_id = c.id
	`)
	if err != nil {
		if isMissingTableErr(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var sum LifecycleSummary
	for rows.Next() {
		var status, pendingJSON, pauseReason string
		var enabledInt, managedInt, archivedInt int
		if sErr := rows.Scan(&status, &enabledInt, &pendingJSON, &pauseReason, &managedInt, &archivedInt); sErr != nil {
			return nil, sErr
		}
		if archivedInt != 0 {
			sum.Archived++
		}
		if status == StatusPaused || (status == StatusActive && enabledInt == 0) {
			if managedInt != 0 {
				sum.ManagedPaused++
			}
			switch pauseReason {
			case PauseReasonPreAir:
				sum.PreAir++
			case PauseReasonAiringGap:
				sum.AiringGap++
			case PauseReasonNoDownload:
				sum.NoDownload++
			case PauseReasonAutoSource:
				sum.AutoSource++
			default:
				sum.ExternalPaused++
			}
			continue
		}
		if status == StatusActive && enabledInt != 0 {
			sources := decodeStringSliceJSON(pendingJSON)
			if slices.Contains(sources, PendingSourceJudge) {
				sum.PendingJudge++
			}
			if slices.Contains(sources, PendingSourceDownload) {
				sum.DownloadPending++
			}
			if slices.Contains(sources, PendingSourceGuard) {
				sum.GuardVeto++
			}
		}
	}
	return &sum, rows.Err()
}

// ---------------- Completion Snapshots ----------------

func (st *Store) UpsertCompletionSnapshot(ctx context.Context, snap CompletionSnapshot) error {
	if st == nil || st.writer == nil || snap.SubscriptionID <= 0 {
		return nil
	}
	mt := normalizeMediaType(snap.MediaType)
	dlJSON := encodeJSONOr(nonNilIntSlice(snap.SnapshotDownloaded), "[]")
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_completion_snapshots (
			subscription_id, tmdb_id, media_type, season,
			snapshot_total_episodes, snapshot_aired_episodes, snapshot_downloaded_json,
			tmdb_status, reopened_count, last_rechecked_at, next_recheck_at, completed_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(subscription_id) DO UPDATE SET
			tmdb_id = excluded.tmdb_id,
			media_type = excluded.media_type,
			season = excluded.season,
			snapshot_total_episodes = excluded.snapshot_total_episodes,
			snapshot_aired_episodes = excluded.snapshot_aired_episodes,
			snapshot_downloaded_json = excluded.snapshot_downloaded_json,
			tmdb_status = excluded.tmdb_status,
			reopened_count = excluded.reopened_count,
			last_rechecked_at = excluded.last_rechecked_at,
			next_recheck_at = excluded.next_recheck_at,
			completed_at = excluded.completed_at,
			expires_at = excluded.expires_at
	`,
		snap.SubscriptionID, snap.TMDBID, mt, snap.Season,
		snap.SnapshotTotalEpisodes, snap.SnapshotAiredEpisodes, dlJSON,
		snap.TMDBStatus, snap.ReopenedCount, snap.LastRecheckedAt, snap.NextRecheckAt,
		snap.CompletedAt, snap.ExpiresAt,
	)
	return err
}

func (st *Store) ListCompletionSnapshots(ctx context.Context, subID int64, activeOnly bool) ([]CompletionSnapshot, error) {
	if st == nil || st.reader == nil {
		return []CompletionSnapshot{}, nil
	}
	var where []string
	var args []any
	if subID > 0 {
		where = append(where, "subscription_id = ?")
		args = append(args, subID)
	}
	if activeOnly {
		where = append(where, "(expires_at = '' OR julianday(expires_at) > julianday(?))")
		args = append(args, st.nowText())
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, subscription_id, tmdb_id, media_type, season,
		       snapshot_total_episodes, snapshot_aired_episodes, snapshot_downloaded_json,
		       tmdb_status, reopened_count, last_rechecked_at, next_recheck_at, completed_at, expires_at
		FROM subscription_completion_snapshots`+clause+` ORDER BY completed_at DESC, id DESC`, args...)
	if err != nil {
		if isMissingTableErr(err) {
			return []CompletionSnapshot{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]CompletionSnapshot, 0)
	for rows.Next() {
		var s CompletionSnapshot
		var dlJSON string
		if err := rows.Scan(
			&s.ID, &s.SubscriptionID, &s.TMDBID, &s.MediaType, &s.Season,
			&s.SnapshotTotalEpisodes, &s.SnapshotAiredEpisodes, &dlJSON,
			&s.TMDBStatus, &s.ReopenedCount, &s.LastRecheckedAt, &s.NextRecheckAt,
			&s.CompletedAt, &s.ExpiresAt,
		); err != nil {
			return nil, err
		}
		s.SnapshotDownloaded = []int{}
		if strings.TrimSpace(dlJSON) != "" {
			_ = json.Unmarshal([]byte(dlJSON), &s.SnapshotDownloaded)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (st *Store) DeleteCompletionSnapshot(ctx context.Context, subID int64) error {
	if st == nil || st.writer == nil || subID <= 0 {
		return nil
	}
	_, err := st.writer.ExecContext(ctx, `DELETE FROM subscription_completion_snapshots WHERE subscription_id = ?`, subID)
	return err
}

func (st *Store) PurgeExpiredCompletionSnapshots(ctx context.Context, now time.Time) (int64, error) {
	res, err := st.writer.ExecContext(ctx, `
		DELETE FROM subscription_completion_snapshots
		WHERE expires_at != '' AND julianday(expires_at) <= julianday(?)
	`, now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------------- Episode Volatility ----------------

func (st *Store) RecordEpisodeVolatility(ctx context.Context, rec EpisodeVolatilityRecord) error {
	if st == nil || st.writer == nil || rec.SubscriptionID <= 0 {
		return nil
	}
	if rec.ObservedAt == "" {
		rec.ObservedAt = st.nowText()
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_episode_volatility
			(subscription_id, tmdb_id, season, total_episodes, aired_episodes, undated_episodes, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, rec.SubscriptionID, rec.TMDBID, rec.Season, rec.TotalEpisodes, rec.AiredEpisodes, rec.UndatedEpisodes, rec.ObservedAt)
	return err
}

func (st *Store) ListEpisodeVolatilitySince(ctx context.Context, subID int64, since time.Time) ([]EpisodeVolatilityRecord, error) {
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, subscription_id, tmdb_id, season, total_episodes, aired_episodes, undated_episodes, observed_at
		FROM subscription_episode_volatility
		WHERE subscription_id = ? AND julianday(observed_at) >= julianday(?)
		ORDER BY observed_at ASC, id ASC
	`, subID, since.UTC().Format(time.RFC3339Nano))
	if err != nil {
		if isMissingTableErr(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []EpisodeVolatilityRecord
	for rows.Next() {
		var r EpisodeVolatilityRecord
		if err := rows.Scan(&r.ID, &r.SubscriptionID, &r.TMDBID, &r.Season, &r.TotalEpisodes, &r.AiredEpisodes, &r.UndatedEpisodes, &r.ObservedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------- Deleted Fingerprints ----------------

func (st *Store) RecordDeletedFingerprint(ctx context.Context, fp DeletedFingerprint) error {
	if st == nil || st.writer == nil || fp.SubscriptionID <= 0 {
		return nil
	}
	now := st.nowFn().UTC()
	if fp.CreatedAt == "" {
		fp.CreatedAt = now.Format(time.RFC3339Nano)
	}
	if fp.ExpiresAt == "" {
		fp.ExpiresAt = now.Add(24 * time.Hour).Format(time.RFC3339Nano)
	}
	if fp.RetryCount <= 0 {
		fp.RetryCount = 1
	}
	fp.InfoHash = strings.ToLower(strings.TrimSpace(fp.InfoHash))
	fp.TorrentGUID = strings.TrimSpace(fp.TorrentGUID)
	fp.TitleFingerprint = NormalizeTitleKey(fp.TitleFingerprint)
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_deleted_fingerprints
			(subscription_id, info_hash, torrent_guid, title_fingerprint, provider, reason, retry_count, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, fp.SubscriptionID, fp.InfoHash, fp.TorrentGUID, fp.TitleFingerprint, fp.Provider, fp.Reason, fp.RetryCount, fp.CreatedAt, fp.ExpiresAt)
	return err
}

func (st *Store) ListDeletedFingerprints(ctx context.Context, subID int64, activeOnly bool) ([]DeletedFingerprint, error) {
	if st == nil || st.reader == nil {
		return []DeletedFingerprint{}, nil
	}
	var where []string
	var args []any
	if subID > 0 {
		where = append(where, "subscription_id = ?")
		args = append(args, subID)
	}
	if activeOnly {
		where = append(where, "julianday(expires_at) > julianday(?)")
		args = append(args, st.nowText())
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, subscription_id, info_hash, torrent_guid, title_fingerprint, provider, reason, retry_count, created_at, expires_at
		FROM subscription_deleted_fingerprints`+clause+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		if isMissingTableErr(err) {
			return []DeletedFingerprint{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]DeletedFingerprint, 0)
	for rows.Next() {
		var fp DeletedFingerprint
		if err := rows.Scan(&fp.ID, &fp.SubscriptionID, &fp.InfoHash, &fp.TorrentGUID, &fp.TitleFingerprint, &fp.Provider, &fp.Reason, &fp.RetryCount, &fp.CreatedAt, &fp.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, fp)
	}
	return out, rows.Err()
}

func (st *Store) CountRecentRetriesForSubscription(ctx context.Context, subID int64, now time.Time) (int, error) {
	if st == nil || st.reader == nil || subID <= 0 {
		return 0, nil
	}
	var count int
	err := st.reader.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM subscription_deleted_fingerprints
		WHERE subscription_id = ? AND julianday(expires_at) > julianday(?)
	`, subID, now.UTC().Format(time.RFC3339Nano)).Scan(&count)
	if isMissingTableErr(err) {
		return 0, nil
	}
	return count, err
}

func (st *Store) IsCandidateFingerprinted(ctx context.Context, subID int64, infoHash, guid, title string, now time.Time) (bool, string, error) {
	if st == nil || st.reader == nil {
		return false, "", nil
	}
	if now.IsZero() {
		now = st.nowFn().UTC()
	}
	ih := strings.ToLower(strings.TrimSpace(infoHash))
	g := strings.TrimSpace(guid)
	tf := NormalizeTitleKey(title)
	if ih == "" && g == "" && tf == "" {
		return false, "", nil
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT info_hash, torrent_guid, title_fingerprint, reason
		FROM subscription_deleted_fingerprints
		WHERE (subscription_id = ? OR (? != '' AND info_hash = ?))
		  AND julianday(expires_at) > julianday(?)
	`, subID, ih, ih, now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		if isMissingTableErr(err) {
			return false, "", nil
		}
		return false, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var rHash, rGUID, rTitle, rReason string
		if sErr := rows.Scan(&rHash, &rGUID, &rTitle, &rReason); sErr != nil {
			return false, "", sErr
		}
		if ih != "" && rHash != "" && ih == rHash {
			return true, firstNonEmpty(rReason, "近期已清理坏种 hash"), nil
		}
		if g != "" && rGUID != "" && g == rGUID {
			return true, firstNonEmpty(rReason, "近期已清理坏种 guid"), nil
		}
		if tf != "" && rTitle != "" && tf == rTitle {
			return true, firstNonEmpty(rReason, "近期已清理相同标题坏种"), nil
		}
	}
	return false, "", rows.Err()
}

func (st *Store) DeleteFingerprintByID(ctx context.Context, id int64) error {
	res, err := st.writer.ExecContext(ctx, `DELETE FROM subscription_deleted_fingerprints WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (st *Store) DeleteFingerprintsForSubscription(ctx context.Context, subID int64) error {
	_, err := st.writer.ExecContext(ctx, `DELETE FROM subscription_deleted_fingerprints WHERE subscription_id = ?`, subID)
	return err
}

func (st *Store) PurgeExpiredFingerprints(ctx context.Context, now time.Time) (int64, error) {
	res, err := st.writer.ExecContext(ctx, `
		DELETE FROM subscription_deleted_fingerprints
		WHERE expires_at != '' AND julianday(expires_at) <= julianday(?)
	`, now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------------- Management Policies ----------------

func (st *Store) ListManagementPolicies(ctx context.Context, enabledOnly bool) ([]ManagementPolicy, error) {
	if st == nil || st.reader == nil {
		return []ManagementPolicy{}, nil
	}
	query := `
		SELECT id, name, enabled, priority, match_tmdb_id, match_media_type, match_season,
		       match_source_tag, match_requester_name, match_title_pattern,
		       exclude_all, excluded_domains_json, note, created_at, updated_at
		FROM subscription_management_policies`
	if enabledOnly {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY priority ASC, id ASC`
	rows, err := st.reader.QueryContext(ctx, query)
	if err != nil {
		if isMissingTableErr(err) {
			return []ManagementPolicy{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]ManagementPolicy, 0)
	for rows.Next() {
		p, sErr := scanManagementPolicy(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (st *Store) GetManagementPolicy(ctx context.Context, id int64) (*ManagementPolicy, error) {
	row := st.reader.QueryRowContext(ctx, `
		SELECT id, name, enabled, priority, match_tmdb_id, match_media_type, match_season,
		       match_source_tag, match_requester_name, match_title_pattern,
		       exclude_all, excluded_domains_json, note, created_at, updated_at
		FROM subscription_management_policies
		WHERE id = ?
	`, id)
	p, err := scanManagementPolicy(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (st *Store) CreateManagementPolicy(ctx context.Context, p ManagementPolicy) (*ManagementPolicy, error) {
	now := st.nowText()
	domJSON := encodeJSONOr(cleanLowerTokens(p.ExcludedDomains), "[]")
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_management_policies (
			name, enabled, priority, match_tmdb_id, match_media_type, match_season,
			match_source_tag, match_requester_name, match_title_pattern,
			exclude_all, excluded_domains_json, note, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		p.Name, boolToInt(p.Enabled), p.Priority, p.MatchTMDBID, p.MatchMediaType, p.MatchSeason,
		p.MatchSourceTag, p.MatchRequesterName, p.MatchTitlePattern,
		boolToInt(p.ExcludeAll), domJSON, p.Note, now, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return st.GetManagementPolicy(ctx, id)
}

func (st *Store) UpdateManagementPolicy(ctx context.Context, id int64, p ManagementPolicy) (*ManagementPolicy, error) {
	now := st.nowText()
	domJSON := encodeJSONOr(cleanLowerTokens(p.ExcludedDomains), "[]")
	res, err := st.writer.ExecContext(ctx, `
		UPDATE subscription_management_policies
		SET name = ?, enabled = ?, priority = ?, match_tmdb_id = ?, match_media_type = ?, match_season = ?,
		    match_source_tag = ?, match_requester_name = ?, match_title_pattern = ?,
		    exclude_all = ?, excluded_domains_json = ?, note = ?, updated_at = ?
		WHERE id = ?
	`,
		p.Name, boolToInt(p.Enabled), p.Priority, p.MatchTMDBID, p.MatchMediaType, p.MatchSeason,
		p.MatchSourceTag, p.MatchRequesterName, p.MatchTitlePattern,
		boolToInt(p.ExcludeAll), domJSON, p.Note, now, id,
	)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return nil, ErrNotFound
	}
	return st.GetManagementPolicy(ctx, id)
}

func (st *Store) DeleteManagementPolicy(ctx context.Context, id int64) error {
	res, err := st.writer.ExecContext(ctx, `DELETE FROM subscription_management_policies WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func scanManagementPolicy(row rowScanner) (ManagementPolicy, error) {
	var p ManagementPolicy
	var enabledInt, excludeAllInt int
	var domJSON string
	err := row.Scan(
		&p.ID, &p.Name, &enabledInt, &p.Priority, &p.MatchTMDBID, &p.MatchMediaType, &p.MatchSeason,
		&p.MatchSourceTag, &p.MatchRequesterName, &p.MatchTitlePattern,
		&excludeAllInt, &domJSON, &p.Note, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return p, err
	}
	p.Enabled = enabledInt != 0
	p.ExcludeAll = excludeAllInt != 0
	p.ExcludedDomains = decodeStringSliceJSON(domJSON)
	return p, nil
}

// ---------------- Recognition Audits ----------------

func (st *Store) RecordRecognitionAudit(ctx context.Context, a RecognitionAudit) error {
	if st == nil || st.writer == nil {
		return nil
	}
	if a.CreatedAt == "" {
		a.CreatedAt = st.nowText()
	}
	var subID any
	if a.SubscriptionID != nil && *a.SubscriptionID > 0 {
		subID = *a.SubscriptionID
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_recognition_audits (
			subscription_id, tmdb_id, media_type, season, provider, channel, mode,
			decision, reason_code, reason_detail, candidate_title, candidate_year, matched_rule, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		subID, a.TMDBID, a.MediaType, a.Season, a.Provider, a.Channel, a.Mode,
		a.Decision, a.ReasonCode, a.ReasonDetail, a.CandidateTitle, a.CandidateYear, a.MatchedRule, a.CreatedAt,
	)
	if isMissingTableErr(err) {
		return nil
	}
	return err
}

func (st *Store) ListRecognitionAudits(ctx context.Context, f RecognitionAuditFilter) ([]RecognitionAudit, int, error) {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 30
	}
	if f.PageSize > 200 {
		f.PageSize = 200
	}
	var where []string
	var args []any
	if d := strings.ToLower(strings.TrimSpace(f.Decision)); d != "" {
		where = append(where, "decision = ?")
		args = append(args, d)
	}
	if ch := strings.ToLower(strings.TrimSpace(f.Channel)); ch != "" {
		where = append(where, "channel = ?")
		args = append(args, ch)
	}
	if p := strings.TrimSpace(f.Provider); p != "" {
		where = append(where, "provider = ?")
		args = append(args, p)
	}
	if f.SubscriptionID > 0 {
		where = append(where, "subscription_id = ?")
		args = append(args, f.SubscriptionID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(candidate_title LIKE ? OR reason_detail LIKE ? OR reason_code LIKE ?)")
		args = append(args, like, like, like)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	var total int
	err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_recognition_audits`+clause, args...).Scan(&total)
	if isMissingTableErr(err) {
		return []RecognitionAudit{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	offset := (f.Page - 1) * f.PageSize
	qArgs := append(append([]any(nil), args...), f.PageSize, offset)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, subscription_id, tmdb_id, media_type, season, provider, channel, mode,
		       decision, reason_code, reason_detail, candidate_title, candidate_year, matched_rule, created_at
		FROM subscription_recognition_audits`+clause+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]RecognitionAudit, 0)
	for rows.Next() {
		var a RecognitionAudit
		var subID sql.NullInt64
		if err := rows.Scan(
			&a.ID, &subID, &a.TMDBID, &a.MediaType, &a.Season, &a.Provider, &a.Channel, &a.Mode,
			&a.Decision, &a.ReasonCode, &a.ReasonDetail, &a.CandidateTitle, &a.CandidateYear, &a.MatchedRule, &a.CreatedAt,
		); err != nil {
			return nil, 0, err
		}
		if subID.Valid && subID.Int64 > 0 {
			v := subID.Int64
			a.SubscriptionID = &v
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

func (st *Store) CountRecognitionAudits24h(ctx context.Context, now time.Time) (map[string]int, error) {
	out := map[string]int{
		RecognitionDecisionAllow:     0,
		RecognitionDecisionAudit:     0,
		RecognitionDecisionBlock:     0,
		RecognitionDecisionHardBlock: 0,
	}
	cutoff := now.UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT decision, COUNT(1)
		FROM subscription_recognition_audits
		WHERE julianday(created_at) >= julianday(?)
		GROUP BY decision
	`, cutoff)
	if err != nil {
		if isMissingTableErr(err) {
			return out, nil
		}
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var dec string
		var cnt int
		if err := rows.Scan(&dec, &cnt); err == nil {
			out[dec] = cnt
		}
	}
	return out, rows.Err()
}

func (st *Store) PurgeExpiredRecognitionAudits(ctx context.Context, retentionDays int, now time.Time) (int64, error) {
	if retentionDays <= 0 {
		retentionDays = 30
	}
	cutoff := now.UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour).Format(time.RFC3339Nano)
	res, err := st.writer.ExecContext(ctx, `
		DELETE FROM subscription_recognition_audits
		WHERE julianday(created_at) <= julianday(?)
	`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------------- Assistant Runs ----------------

func (st *Store) CreateAssistantRun(ctx context.Context, run AssistantRun) (int64, error) {
	if run.StartedAt == "" {
		run.StartedAt = st.nowText()
	}
	sumJSON := encodeJSONOr(run.Summary, "{}")
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO subscription_assistant_runs (
			trigger_mode, domain_scope, dry_run, status,
			scanned_count, pending_count, paused_count, resumed_count,
			guard_vetoed_count, reopened_count, wash_expired_count, torrents_cleaned_count,
			summary_json, error_message, started_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		run.TriggerMode, run.DomainScope, boolToInt(run.DryRun), run.Status,
		run.ScannedCount, run.PendingCount, run.PausedCount, run.ResumedCount,
		run.GuardVetoedCount, run.ReopenedCount, run.WashExpiredCount, run.TorrentsCleanedCount,
		sumJSON, run.ErrorMessage, run.StartedAt, run.FinishedAt,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (st *Store) UpdateAssistantRun(ctx context.Context, run AssistantRun) error {
	sumJSON := encodeJSONOr(run.Summary, "{}")
	_, err := st.writer.ExecContext(ctx, `
		UPDATE subscription_assistant_runs
		SET status = ?, scanned_count = ?, pending_count = ?, paused_count = ?, resumed_count = ?,
		    guard_vetoed_count = ?, reopened_count = ?, wash_expired_count = ?, torrents_cleaned_count = ?,
		    summary_json = ?, error_message = ?, finished_at = ?
		WHERE id = ?
	`,
		run.Status, run.ScannedCount, run.PendingCount, run.PausedCount, run.ResumedCount,
		run.GuardVetoedCount, run.ReopenedCount, run.WashExpiredCount, run.TorrentsCleanedCount,
		sumJSON, run.ErrorMessage, run.FinishedAt, run.ID,
	)
	return err
}

func (st *Store) ListAssistantRuns(ctx context.Context, scope string, page, pageSize int) ([]AssistantRun, int, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	where := ""
	var args []any
	if s := strings.TrimSpace(scope); s != "" {
		where = " WHERE domain_scope = ?"
		args = append(args, s)
	}
	var total int
	err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_assistant_runs`+where, args...).Scan(&total)
	if isMissingTableErr(err) {
		return []AssistantRun{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	qArgs := append(append([]any(nil), args...), pageSize, offset)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, trigger_mode, domain_scope, dry_run, status,
		       scanned_count, pending_count, paused_count, resumed_count,
		       guard_vetoed_count, reopened_count, wash_expired_count, torrents_cleaned_count,
		       summary_json, error_message, started_at, finished_at
		FROM subscription_assistant_runs`+where+` ORDER BY started_at DESC, id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]AssistantRun, 0)
	for rows.Next() {
		var r AssistantRun
		var dryInt int
		var sumJSON string
		if err := rows.Scan(
			&r.ID, &r.TriggerMode, &r.DomainScope, &dryInt, &r.Status,
			&r.ScannedCount, &r.PendingCount, &r.PausedCount, &r.ResumedCount,
			&r.GuardVetoedCount, &r.ReopenedCount, &r.WashExpiredCount, &r.TorrentsCleanedCount,
			&sumJSON, &r.ErrorMessage, &r.StartedAt, &r.FinishedAt,
		); err != nil {
			return nil, 0, err
		}
		r.DryRun = dryInt != 0
		if strings.TrimSpace(sumJSON) != "" {
			_ = json.Unmarshal([]byte(sumJSON), &r.Summary)
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func (st *Store) GetLatestAssistantRun(ctx context.Context) (*AssistantRun, error) {
	items, _, err := st.ListAssistantRuns(ctx, "", 1, 1)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	cp := items[0]
	return &cp, nil
}
