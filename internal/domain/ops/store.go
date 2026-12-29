package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	bindingConfigKey      = "115_binding_config"
	bindingConfigCategory = "115_binding"
)

// Store manages SQLite persistence for 115 binding gate configuration, per-user binding/exemption state,
// weekly TV calendar snapshots, and operational task execution states.
// When reader/writer are nil, it degrades gracefully to thread-safe in-memory storage.
type Store struct {
	reader *sql.DB
	writer *sql.DB

	schemaMu      sync.Mutex
	schemaEnsured bool

	memMu           sync.RWMutex
	memGateConfig   *BindingGateConfig
	memUserBindings map[string]User115Binding
	memCalendar     map[string]CalendarEntry
	memTaskStates   map[string]taskStateRecord
}

// NewStore creates an ops persistence store.
func NewStore(reader, writer *sql.DB) *Store {
	if reader == nil && writer != nil {
		reader = writer
	}
	return &Store{
		reader:          reader,
		writer:          writer,
		memUserBindings: make(map[string]User115Binding),
		memCalendar:     make(map[string]CalendarEntry),
		memTaskStates:   make(map[string]taskStateRecord),
	}
}

// EnsureSchema idempotently initializes all ops tables and indexes.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s == nil || s.writer == nil {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS system_settings (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL DEFAULT '{}',
			category TEXT NOT NULL DEFAULT 'general',
			description TEXT NOT NULL DEFAULT '',
			updated_by TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_system_settings_category ON system_settings (category)`,
		`CREATE TABLE IF NOT EXISTS cloud115_user_bindings (
			user_id TEXT PRIMARY KEY,
			username TEXT NOT NULL DEFAULT '',
			bound INTEGER NOT NULL DEFAULT 0,
			uid_115 TEXT NOT NULL DEFAULT '',
			cid TEXT NOT NULL DEFAULT '',
			exempt INTEGER NOT NULL DEFAULT 0,
			exempt_reason TEXT NOT NULL DEFAULT '',
			exempt_by TEXT NOT NULL DEFAULT '',
			exempt_at TEXT NOT NULL DEFAULT '',
			bound_at TEXT NOT NULL DEFAULT '',
			first_seen_at TEXT NOT NULL DEFAULT '',
			last_verified_at TEXT NOT NULL DEFAULT '',
			gate_state TEXT NOT NULL DEFAULT 'pending_bind',
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_cloud115_bindings_bound_exempt ON cloud115_user_bindings (bound, exempt)`,
		`CREATE TABLE IF NOT EXISTS tv_calendar_cache (
			id TEXT PRIMARY KEY,
			series_id TEXT NOT NULL DEFAULT '',
			season INTEGER NOT NULL DEFAULT 0,
			episode INTEGER NOT NULL DEFAULT 0,
			air_date TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			data_json TEXT NOT NULL DEFAULT '{}'
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tv_calendar_air_date ON tv_calendar_cache (air_date)`,
		`CREATE INDEX IF NOT EXISTS idx_tv_calendar_series_id ON tv_calendar_cache (series_id)`,
		`CREATE TABLE IF NOT EXISTS ops_task_states (
			task_id TEXT PRIMARY KEY,
			status TEXT NOT NULL DEFAULT 'idle',
			last_run_at TEXT NOT NULL DEFAULT '',
			last_finished_at TEXT NOT NULL DEFAULT '',
			last_duration_ms INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			last_summary TEXT NOT NULL DEFAULT '',
			run_count INTEGER NOT NULL DEFAULT 0,
			fail_count INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
	}

	for _, ddl := range ddls {
		if _, err := s.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("ops ensure schema: %w", err)
		}
	}
	s.schemaEnsured = true
	return nil
}

func (s *Store) ensureSchemaIfNeeded(ctx context.Context) error {
	s.schemaMu.Lock()
	ensured := s.schemaEnsured
	s.schemaMu.Unlock()
	if ensured {
		return nil
	}
	return s.EnsureSchema(ctx)
}

// GetBindingGateConfig loads the 115 binding gate configuration or returns defaults.
func (s *Store) GetBindingGateConfig(ctx context.Context) (BindingGateConfig, bool, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if s.memGateConfig == nil {
			return DefaultBindingGateConfig(), false, nil
		}
		return *s.memGateConfig, true, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return BindingGateConfig{}, false, err
	}

	var raw, updatedAt string
	err := s.reader.QueryRowContext(
		ctx,
		`SELECT value_json, COALESCE(updated_at, '') FROM system_settings WHERE key = ?`,
		bindingConfigKey,
	).Scan(&raw, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultBindingGateConfig(), false, nil
	}
	if err != nil {
		return BindingGateConfig{}, false, fmt.Errorf("ops query binding config: %w", err)
	}

	cfg := DefaultBindingGateConfig()
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return BindingGateConfig{}, false, fmt.Errorf("ops decode binding config: %w", err)
	}
	if cfg.UpdatedAt == "" {
		cfg.UpdatedAt = updatedAt
	}
	if cfg.EnforcementMode == "" {
		cfg.EnforcementMode = "block"
	}
	return cfg, true, nil
}

// SaveBindingGateConfig persists the 115 binding gate configuration into system_settings.
func (s *Store) SaveBindingGateConfig(ctx context.Context, cfg BindingGateConfig, updatedBy string, now time.Time) (BindingGateConfig, error) {
	ts := now.UTC().Format(SQLiteTimeLayout)
	cfg.UpdatedAt = ts

	if s.writer == nil {
		s.memMu.Lock()
		cp := cfg
		s.memGateConfig = &cp
		s.memMu.Unlock()
		return cfg, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return BindingGateConfig{}, err
	}

	payload, err := json.Marshal(cfg)
	if err != nil {
		return BindingGateConfig{}, fmt.Errorf("ops encode binding config: %w", err)
	}
	_, err = s.writer.ExecContext(
		ctx,
		`INSERT INTO system_settings (key, value_json, category, description, updated_by, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET
		   value_json = excluded.value_json,
		   category = excluded.category,
		   updated_by = excluded.updated_by,
		   updated_at = excluded.updated_at`,
		bindingConfigKey,
		string(payload),
		bindingConfigCategory,
		"115 playback binding enforcement configuration",
		strings.TrimSpace(updatedBy),
		ts,
	)
	if err != nil {
		return BindingGateConfig{}, fmt.Errorf("ops upsert binding config: %w", err)
	}
	return cfg, nil
}

// GetUserBinding loads a single user's 115 binding record.
func (s *Store) GetUserBinding(ctx context.Context, userID string) (User115Binding, bool, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return User115Binding{}, false, nil
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		b, ok := s.memUserBindings[uid]
		return b, ok, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return User115Binding{}, false, err
	}

	var b User115Binding
	var boundInt, exemptInt int
	err := s.reader.QueryRowContext(
		ctx,
		`SELECT user_id, username, bound, uid_115, cid, exempt, exempt_reason, exempt_by,
		        exempt_at, bound_at, first_seen_at, last_verified_at, gate_state, updated_at
		 FROM cloud115_user_bindings WHERE user_id = ?`,
		uid,
	).Scan(
		&b.UserID, &b.Username, &boundInt, &b.UID115, &b.CID, &exemptInt,
		&b.ExemptReason, &b.ExemptBy, &b.ExemptAt, &b.BoundAt, &b.FirstSeenAt,
		&b.LastVerifiedAt, &b.GateState, &b.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return User115Binding{}, false, nil
	}
	if err != nil {
		return User115Binding{}, false, fmt.Errorf("ops query user binding: %w", err)
	}
	b.Bound = boundInt != 0
	b.Exempt = exemptInt != 0
	return b, true, nil
}

// ListUserBindings returns all stored user 115 binding records.
func (s *Store) ListUserBindings(ctx context.Context) ([]User115Binding, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]User115Binding, 0, len(s.memUserBindings))
		for _, b := range s.memUserBindings {
			out = append(out, b)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
		return out, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}

	rows, err := s.reader.QueryContext(
		ctx,
		`SELECT user_id, username, bound, uid_115, cid, exempt, exempt_reason, exempt_by,
		        exempt_at, bound_at, first_seen_at, last_verified_at, gate_state, updated_at
		 FROM cloud115_user_bindings ORDER BY user_id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("ops list user bindings: %w", err)
	}
	defer rows.Close()

	var out []User115Binding
	for rows.Next() {
		var b User115Binding
		var boundInt, exemptInt int
		if err := rows.Scan(
			&b.UserID, &b.Username, &boundInt, &b.UID115, &b.CID, &exemptInt,
			&b.ExemptReason, &b.ExemptBy, &b.ExemptAt, &b.BoundAt, &b.FirstSeenAt,
			&b.LastVerifiedAt, &b.GateState, &b.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("ops scan user binding: %w", err)
		}
		b.Bound = boundInt != 0
		b.Exempt = exemptInt != 0
		out = append(out, b)
	}
	return out, rows.Err()
}

// UpsertUserBinding saves or updates a user's 115 binding/exemption record.
func (s *Store) UpsertUserBinding(ctx context.Context, b User115Binding, now time.Time) (User115Binding, error) {
	ts := now.UTC().Format(SQLiteTimeLayout)
	b.UserID = strings.TrimSpace(b.UserID)
	if b.FirstSeenAt == "" {
		b.FirstSeenAt = ts
	}
	b.UpdatedAt = ts

	if s.writer == nil {
		s.memMu.Lock()
		s.memUserBindings[b.UserID] = b
		s.memMu.Unlock()
		return b, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return User115Binding{}, err
	}

	_, err := s.writer.ExecContext(
		ctx,
		`INSERT INTO cloud115_user_bindings (
			user_id, username, bound, uid_115, cid, exempt, exempt_reason, exempt_by,
			exempt_at, bound_at, first_seen_at, last_verified_at, gate_state, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			username = CASE WHEN excluded.username <> '' THEN excluded.username ELSE cloud115_user_bindings.username END,
			bound = excluded.bound,
			uid_115 = excluded.uid_115,
			cid = excluded.cid,
			exempt = excluded.exempt,
			exempt_reason = excluded.exempt_reason,
			exempt_by = excluded.exempt_by,
			exempt_at = excluded.exempt_at,
			bound_at = excluded.bound_at,
			first_seen_at = CASE WHEN cloud115_user_bindings.first_seen_at <> '' THEN cloud115_user_bindings.first_seen_at ELSE excluded.first_seen_at END,
			last_verified_at = excluded.last_verified_at,
			gate_state = excluded.gate_state,
			updated_at = excluded.updated_at`,
		b.UserID, b.Username, boolToInt(b.Bound), b.UID115, b.CID, boolToInt(b.Exempt),
		b.ExemptReason, b.ExemptBy, b.ExemptAt, b.BoundAt, b.FirstSeenAt,
		b.LastVerifiedAt, b.GateState, b.UpdatedAt,
	)
	if err != nil {
		return User115Binding{}, fmt.Errorf("ops upsert user binding: %w", err)
	}
	return b, nil
}

// SaveCalendarEntries caches weekly calendar entries into tv_calendar_cache.
func (s *Store) SaveCalendarEntries(ctx context.Context, entries []CalendarEntry) error {
	if len(entries) == 0 {
		return nil
	}
	if s.writer == nil {
		s.memMu.Lock()
		for _, e := range entries {
			s.memCalendar[e.ID] = e
		}
		s.memMu.Unlock()
		return nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ops begin calendar save tx: %w", err)
	}
	defer tx.Rollback()

	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			continue
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO tv_calendar_cache (id, series_id, season, episode, air_date, status, data_json)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
			   series_id = excluded.series_id,
			   season = excluded.season,
			   episode = excluded.episode,
			   air_date = excluded.air_date,
			   status = excluded.status,
			   data_json = excluded.data_json`,
			e.ID, e.SeriesID, e.Season, e.Episode, e.AirDate, e.Status, string(raw),
		); err != nil {
			return fmt.Errorf("ops upsert calendar cache: %w", err)
		}
	}
	return tx.Commit()
}

// LoadCalendarRange loads cached calendar entries within [weekStart, weekEnd].
func (s *Store) LoadCalendarRange(ctx context.Context, weekStart, weekEnd string) ([]CalendarEntry, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		var out []CalendarEntry
		for _, e := range s.memCalendar {
			if e.AirDate >= weekStart && e.AirDate <= weekEnd {
				out = append(out, e)
			}
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].AirDate != out[j].AirDate {
				return out[i].AirDate < out[j].AirDate
			}
			return out[i].ID < out[j].ID
		})
		return out, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}

	rows, err := s.reader.QueryContext(
		ctx,
		`SELECT COALESCE(status,''), COALESCE(data_json,'') FROM tv_calendar_cache WHERE air_date >= ? AND air_date <= ? ORDER BY air_date ASC, id ASC`,
		weekStart, weekEnd,
	)
	if err != nil {
		return nil, fmt.Errorf("ops query calendar cache: %w", err)
	}
	defer rows.Close()

	var out []CalendarEntry
	for rows.Next() {
		var status, raw string
		if err := rows.Scan(&status, &raw); err != nil {
			return nil, fmt.Errorf("ops scan calendar cache: %w", err)
		}
		var e CalendarEntry
		if err := json.Unmarshal([]byte(raw), &e); err == nil {
			// The legacy Python schema keeps the authoritative status in the status column.
			if strings.TrimSpace(status) != "" {
				e.Status = strings.TrimSpace(status)
			}
			if strings.TrimSpace(e.SeriesID) == "" {
				e.SeriesID = ""
			}
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// CalendarPosterMeta holds lightweight metadata used to backfill missing calendar posters
// without N+1 queries.
type CalendarPosterMeta struct {
	SeriesID       string
	TMDBID         string
	PosterPath     string
	SeriesOverview string
}

// CalendarPosterBackfill indexes historical calendar rows, subscriptions, and media requests
// for O(1) in-memory lookup during weekly calendar aggregation.
type CalendarPosterBackfill struct {
	BySeriesID map[string]CalendarPosterMeta
	ByTMDBID   map[string]CalendarPosterMeta
	ByName     map[string]CalendarPosterMeta
}

func (b *CalendarPosterBackfill) record(seriesID, tmdbID, name, origName, posterPath, overview string) {
	posterPath = sanitizeCalendarPosterPath(posterPath)
	overview = strings.TrimSpace(overview)
	tmdbID = strings.TrimSpace(tmdbID)
	if tmdbID == "0" {
		tmdbID = ""
	}
	seriesID = strings.TrimSpace(seriesID)
	if posterPath == "" && overview == "" && tmdbID == "" {
		return
	}
	meta := CalendarPosterMeta{
		SeriesID:       seriesID,
		TMDBID:         tmdbID,
		PosterPath:     posterPath,
		SeriesOverview: overview,
	}
	mergeMeta := func(m map[string]CalendarPosterMeta, key string) {
		if key == "" {
			return
		}
		prev, ok := m[key]
		if !ok {
			m[key] = meta
			return
		}
		if prev.PosterPath == "" && meta.PosterPath != "" {
			prev.PosterPath = meta.PosterPath
		}
		if prev.TMDBID == "" && meta.TMDBID != "" {
			prev.TMDBID = meta.TMDBID
		}
		if prev.SeriesOverview == "" && meta.SeriesOverview != "" {
			prev.SeriesOverview = meta.SeriesOverview
		}
		if prev.SeriesID == "" && meta.SeriesID != "" {
			prev.SeriesID = meta.SeriesID
		}
		m[key] = prev
	}
	mergeMeta(b.BySeriesID, seriesID)
	mergeMeta(b.ByTMDBID, tmdbID)
	mergeMeta(b.ByName, normalizeCalendarSeriesNameKey(name))
	mergeMeta(b.ByName, normalizeCalendarSeriesNameKey(origName))
}

// LoadCalendarPosterBackfill performs bounded batched reads from local SQLite tables
// (tv_calendar_cache, content_subscriptions, media_requests) to backfill missing calendar posters
// without issuing N+1 queries or external network calls.
func (s *Store) LoadCalendarPosterBackfill(ctx context.Context) CalendarPosterBackfill {
	out := CalendarPosterBackfill{
		BySeriesID: make(map[string]CalendarPosterMeta),
		ByTMDBID:   make(map[string]CalendarPosterMeta),
		ByName:     make(map[string]CalendarPosterMeta),
	}
	if s == nil {
		return out
	}
	if s.reader == nil {
		s.memMu.RLock()
		for _, e := range s.memCalendar {
			out.record(e.SeriesID, e.TMDBID, e.SeriesName, "", e.PosterPath, e.SeriesOverview)
		}
		s.memMu.RUnlock()
		return out
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return out
	}

	// 1. Historical tv_calendar_cache rows across other weeks.
	if rows, err := s.reader.QueryContext(
		ctx,
		`SELECT COALESCE(series_id,''), COALESCE(data_json,'')
		 FROM tv_calendar_cache
		 WHERE data_json LIKE '%"poster_path":"/%' OR data_json LIKE '%"poster_path":"http%'
		 ORDER BY air_date DESC
		 LIMIT 1000`,
	); err == nil {
		for rows.Next() {
			var seriesID, raw string
			if err := rows.Scan(&seriesID, &raw); err != nil {
				continue
			}
			var e CalendarEntry
			if json.Unmarshal([]byte(raw), &e) == nil {
				sid := firstNonEmptyCalendar(e.SeriesID, seriesID)
				out.record(sid, e.TMDBID, e.SeriesName, "", e.PosterPath, e.SeriesOverview)
			}
		}
		_ = rows.Close()
	}

	// 2. Active/historical TV subscriptions (table may not exist in lightweight unit tests).
	if rows, err := s.reader.QueryContext(
		ctx,
		`SELECT COALESCE(CAST(tmdb_id AS TEXT), ''), COALESCE(title, ''), COALESCE(original_title, ''),
		        COALESCE(poster_path, ''), COALESCE(overview, '')
		 FROM content_subscriptions
		 WHERE media_type = 'tv' AND poster_path <> ''
		 ORDER BY updated_at DESC
		 LIMIT 1000`,
	); err == nil {
		for rows.Next() {
			var tmdbID, title, origTitle, posterPath, overview string
			if err := rows.Scan(&tmdbID, &title, &origTitle, &posterPath, &overview); err != nil {
				continue
			}
			out.record("", tmdbID, title, origTitle, posterPath, overview)
		}
		_ = rows.Close()
	}

	// 3. TV media requests (table may not exist in lightweight unit tests).
	if rows, err := s.reader.QueryContext(
		ctx,
		`SELECT COALESCE(CAST(tmdb_id AS TEXT), ''), COALESCE(series_id, ''), COALESCE(title, ''), COALESCE(poster_path, '')
		 FROM media_requests
		 WHERE media_type = 'tv' AND poster_path <> ''
		 ORDER BY updated_at DESC
		 LIMIT 1000`,
	); err == nil {
		for rows.Next() {
			var tmdbID, seriesID, title, posterPath string
			if err := rows.Scan(&tmdbID, &seriesID, &title, &posterPath); err != nil {
				continue
			}
			out.record(seriesID, tmdbID, title, "", posterPath, "")
		}
		_ = rows.Close()
	}

	return out
}

// LoadTaskStates returns all persisted task state records keyed by task_id.
func (s *Store) LoadTaskStates(ctx context.Context) (map[string]taskStateRecord, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make(map[string]taskStateRecord, len(s.memTaskStates))
		for k, v := range s.memTaskStates {
			out[k] = v
		}
		return out, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}

	rows, err := s.reader.QueryContext(
		ctx,
		`SELECT task_id, status, last_run_at, last_finished_at, last_duration_ms, last_error, last_summary, run_count, fail_count, updated_at
		 FROM ops_task_states`,
	)
	if err != nil {
		return nil, fmt.Errorf("ops query task states: %w", err)
	}
	defer rows.Close()

	out := make(map[string]taskStateRecord)
	for rows.Next() {
		var r taskStateRecord
		if err := rows.Scan(
			&r.TaskID, &r.Status, &r.LastRunAt, &r.LastFinishedAt,
			&r.LastDurationMS, &r.LastError, &r.LastSummary,
			&r.RunCount, &r.FailCount, &r.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("ops scan task state: %w", err)
		}
		out[r.TaskID] = r
	}
	return out, rows.Err()
}

// SaveTaskState upserts the execution state of a task into ops_task_states.
func (s *Store) SaveTaskState(ctx context.Context, rec taskStateRecord, now time.Time) error {
	rec.UpdatedAt = now.UTC().Format(SQLiteTimeLayout)
	if s.writer == nil {
		s.memMu.Lock()
		s.memTaskStates[rec.TaskID] = rec
		s.memMu.Unlock()
		return nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}

	_, err := s.writer.ExecContext(
		ctx,
		`INSERT INTO ops_task_states (
			task_id, status, last_run_at, last_finished_at, last_duration_ms,
			last_error, last_summary, run_count, fail_count, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(task_id) DO UPDATE SET
			status = excluded.status,
			last_run_at = excluded.last_run_at,
			last_finished_at = excluded.last_finished_at,
			last_duration_ms = excluded.last_duration_ms,
			last_error = excluded.last_error,
			last_summary = excluded.last_summary,
			run_count = excluded.run_count,
			fail_count = excluded.fail_count,
			updated_at = excluded.updated_at`,
		rec.TaskID, rec.Status, rec.LastRunAt, rec.LastFinishedAt, rec.LastDurationMS,
		rec.LastError, rec.LastSummary, rec.RunCount, rec.FailCount, rec.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("ops upsert task state: %w", err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
