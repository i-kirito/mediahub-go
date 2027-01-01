package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Store persists Gaps, Dedupe, and Refiner state using Reader/Writer SQLite separation
// with an in-memory fallback when no DB handles are wired.
type Store struct {
	reader *sql.DB
	writer *sql.DB
	nowFn  func() time.Time

	schemaMu    sync.Mutex
	schemaReady bool

	memMu            sync.RWMutex
	memGapRecords    map[string]GapRecord // key: series_id|season|episode
	memGapNextID     int64
	memGapMeta       GapScanMeta
	memTransferMarks map[string]GapTransferMark
	memDedupeItems   []DedupeItem
	memDedupeNextID  int64
	memWhitelist     map[string]string
	memWhitelistAt   map[string]string
	memDedupePlans   map[string]DedupePlan
	memRefinerConfig *RefinerConfig
	memRefinerItems  map[string]RefinerItem
	memRefinerPlans  map[string]RefinerPlan
	memRefinerHist   []RefinerHistoryEntry
	memProbeCache    map[string]RefinerProbeCacheEntry
	memIgnores       map[string]RefinerIgnoreItem
	memHistNextID    int64

	refinerCacheMu      sync.RWMutex
	refinerCacheGen     uint64
	refinerSummaryCache map[string]refinerSummaryCacheEntry
	refinerCountCache   map[string]refinerCountCacheEntry
}

const refinerCacheTTL = 5 * time.Minute

type refinerSummaryCacheEntry struct {
	summary RefinerScanSummary
	at      time.Time
}

type refinerCountCacheEntry struct {
	count int
	at    time.Time
}

// NewStore creates a Store backed by SQLite reader/writer handles (or in-memory if writer is nil).
func NewStore(reader, writer *sql.DB, nowFn func() time.Time) *Store {
	if reader == nil && writer != nil {
		reader = writer
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		reader:              reader,
		writer:              writer,
		nowFn:               nowFn,
		memGapRecords:       make(map[string]GapRecord),
		memTransferMarks:    make(map[string]GapTransferMark),
		memWhitelist:        make(map[string]string),
		memWhitelistAt:      make(map[string]string),
		memDedupePlans:      make(map[string]DedupePlan),
		memRefinerItems:     make(map[string]RefinerItem),
		memRefinerPlans:     make(map[string]RefinerPlan),
		memProbeCache:       make(map[string]RefinerProbeCacheEntry),
		memIgnores:          make(map[string]RefinerIgnoreItem),
		refinerSummaryCache: make(map[string]refinerSummaryCacheEntry),
		refinerCountCache:   make(map[string]refinerCountCacheEntry),
	}
}

// InvalidateRefinerCache clears cached summary and count entries and advances the generation counter.
func (s *Store) InvalidateRefinerCache() {
	s.invalidateRefinerCache()
}

func (s *Store) invalidateRefinerCache() {
	if s == nil {
		return
	}
	s.refinerCacheMu.Lock()
	s.refinerCacheGen++
	s.refinerSummaryCache = make(map[string]refinerSummaryCacheEntry)
	s.refinerCountCache = make(map[string]refinerCountCacheEntry)
	s.refinerCacheMu.Unlock()
}

func cloneRefinerSummary(in RefinerScanSummary) RefinerScanSummary {
	out := RefinerScanSummary{
		Total:          in.Total,
		TotalCount:     in.TotalCount,
		Res4K:          in.Res4K,
		Res1080P:       in.Res1080P,
		Res720P:        in.Res720P,
		ResOther:       in.ResOther,
		HdrDV:          in.HdrDV,
		HdrHDR10:       in.HdrHDR10,
		HdrSDR:         in.HdrSDR,
		CodecHEVC:      in.CodecHEVC,
		CodecH264:      in.CodecH264,
		CodecAV1:       in.CodecAV1,
		CodecOther:     in.CodecOther,
		ResolutionDist: make(map[string]int, len(in.ResolutionDist)),
		CodecDist:      make(map[string]int, len(in.CodecDist)),
		HdrDist:        make(map[string]int, len(in.HdrDist)),
		AnomalyCount:   in.AnomalyCount,
		IgnoredCount:   in.IgnoredCount,
	}
	for k, v := range in.ResolutionDist {
		out.ResolutionDist[k] = v
	}
	for k, v := range in.CodecDist {
		out.CodecDist[k] = v
	}
	for k, v := range in.HdrDist {
		out.HdrDist[k] = v
	}
	return out
}

func refinerTokensCacheKey(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	cp := append([]string(nil), tokens...)
	sort.Strings(cp)
	return strings.Join(cp, "\x00")
}

func (s *Store) hasSQL() bool {
	return s != nil && s.writer != nil && s.reader != nil
}

// Ping verifies reader/writer SQLite connectivity when configured.
func (s *Store) Ping(ctx context.Context) bool {
	if !s.hasSQL() {
		return true
	}
	if err := s.reader.PingContext(ctx); err != nil {
		return false
	}
	return s.writer.PingContext(ctx) == nil
}

// EnsureSchema idempotently creates all library domain tables, columns, and indexes.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if !s.hasSQL() {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaReady {
		return nil
	}

	stmts := append([]string{
		`CREATE TABLE IF NOT EXISTS gap_config (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS gap_records (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			series_id TEXT NOT NULL,
			series_name TEXT NOT NULL DEFAULT '',
			series_status TEXT NOT NULL DEFAULT '',
			series_state TEXT NOT NULL DEFAULT '',
			tmdb_id TEXT NOT NULL DEFAULT '',
			library_id TEXT NOT NULL DEFAULT '',
			library_name TEXT NOT NULL DEFAULT '',
			season_number INTEGER NOT NULL,
			episode_number INTEGER NOT NULL,
			episode_name TEXT NOT NULL DEFAULT '',
			air_date TEXT NOT NULL DEFAULT '',
			status INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL DEFAULT '',
			UNIQUE(series_id, season_number, episode_number)
		)`,
		`CREATE TABLE IF NOT EXISTS gap_scan_meta (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			scan_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'idle',
			total_series INTEGER NOT NULL DEFAULT 0,
			scanned_series INTEGER NOT NULL DEFAULT 0,
			gap_series INTEGER NOT NULL DEFAULT 0,
			total_missing INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS gap_transfer_marks (
			resource_key TEXT PRIMARY KEY,
			resource_title TEXT NOT NULL DEFAULT '',
			series_id TEXT NOT NULL DEFAULT '',
			series_name TEXT NOT NULL DEFAULT '',
			season_number INTEGER NOT NULL DEFAULT 0,
			episode_numbers_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			response_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS dedupe_config (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS dedupe_results (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scan_id TEXT NOT NULL DEFAULT '',
			group_key TEXT NOT NULL,
			tmdb_id TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			season_num INTEGER NOT NULL DEFAULT 0,
			episode_num INTEGER NOT NULL DEFAULT 0,
			item_id TEXT NOT NULL DEFAULT '',
			file_name TEXT NOT NULL DEFAULT '',
			file_path TEXT NOT NULL DEFAULT '',
			dir_path TEXT NOT NULL DEFAULT '',
			is_strm INTEGER NOT NULL DEFAULT 0,
			storage_type TEXT NOT NULL DEFAULT '',
			cloud115_file_id TEXT NOT NULL DEFAULT '',
			cloud115_cid TEXT NOT NULL DEFAULT '',
			resolution TEXT NOT NULL DEFAULT '',
			bitrate INTEGER NOT NULL DEFAULT 0,
			size_bytes REAL NOT NULL DEFAULT 0,
			video_codec TEXT NOT NULL DEFAULT '',
			audio_codec TEXT NOT NULL DEFAULT '',
			has_hdr INTEGER NOT NULL DEFAULT 0,
			has_dovi INTEGER NOT NULL DEFAULT 0,
			has_chi_sub INTEGER NOT NULL DEFAULT 0,
			has_ass_sub INTEGER NOT NULL DEFAULT 0,
			score INTEGER NOT NULL DEFAULT 0,
			classification TEXT NOT NULL DEFAULT '',
			action_hint TEXT NOT NULL DEFAULT '',
			is_recommended_del INTEGER NOT NULL DEFAULT 0,
			is_exempt INTEGER NOT NULL DEFAULT 0,
			library_name TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS dedupe_whitelist (
			group_key TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS dedupe_plans (
			id TEXT PRIMARY KEY,
			scan_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'planned',
			dry_run INTEGER NOT NULL DEFAULT 1,
			summary_json TEXT NOT NULL DEFAULT '{}',
			actions_json TEXT NOT NULL DEFAULT '[]',
			execution_json TEXT NOT NULL DEFAULT '{}',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			executed_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_config (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT 'Movie',
			library_id TEXT NOT NULL DEFAULT '',
			library_name TEXT NOT NULL DEFAULT '',
			series_id TEXT NOT NULL DEFAULT '',
			season_number INTEGER NOT NULL DEFAULT 0,
			episode_count INTEGER NOT NULL DEFAULT 0,
			tmdb_id TEXT NOT NULL DEFAULT '',
			file_path TEXT NOT NULL DEFAULT '',
			dir_path TEXT NOT NULL DEFAULT '',
			is_strm INTEGER NOT NULL DEFAULT 0,
			storage_type TEXT NOT NULL DEFAULT '',
			cloud115_file_id TEXT NOT NULL DEFAULT '',
			cloud115_cid TEXT NOT NULL DEFAULT '',
			resolution TEXT NOT NULL DEFAULT '',
			video_codec TEXT NOT NULL DEFAULT '',
			audio_codec TEXT NOT NULL DEFAULT '',
			bitrate INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			has_hdr INTEGER NOT NULL DEFAULT 0,
			has_dovi INTEGER NOT NULL DEFAULT 0,
			current_quality TEXT NOT NULL DEFAULT '',
			target_quality TEXT NOT NULL DEFAULT '',
			score INTEGER NOT NULL DEFAULT 0,
			upgrade_candidate INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'indexed',
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_plans (
			id TEXT PRIMARY KEY,
			item_id TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			current_quality TEXT NOT NULL DEFAULT '',
			target_quality TEXT NOT NULL DEFAULT '',
			source_path TEXT NOT NULL DEFAULT '',
			target_path TEXT NOT NULL DEFAULT '',
			is_strm INTEGER NOT NULL DEFAULT 0,
			storage_type TEXT NOT NULL DEFAULT '',
			cloud115_file_id TEXT NOT NULL DEFAULT '',
			cloud115_cid TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			candidate_json TEXT NOT NULL DEFAULT '{}',
			steps_json TEXT NOT NULL DEFAULT '[]',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			executed_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			plan_id TEXT NOT NULL DEFAULT '',
			item_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			status TEXT NOT NULL,
			dry_run INTEGER NOT NULL DEFAULT 1,
			message TEXT NOT NULL DEFAULT '',
			details_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_probe_cache (
			cache_key TEXT PRIMARY KEY,
			item_id TEXT NOT NULL DEFAULT '',
			file_path TEXT NOT NULL DEFAULT '',
			path_key TEXT NOT NULL DEFAULT '',
			cloud115_file_id TEXT NOT NULL DEFAULT '',
			cloud115_cid TEXT NOT NULL DEFAULT '',
			pick_code TEXT NOT NULL DEFAULT '',
			resolution TEXT NOT NULL DEFAULT '',
			video_codec TEXT NOT NULL DEFAULT '',
			audio_codec TEXT NOT NULL DEFAULT '',
			bitrate INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			has_hdr INTEGER NOT NULL DEFAULT 0,
			has_dovi INTEGER NOT NULL DEFAULT 0,
			score INTEGER NOT NULL DEFAULT 0,
			probe_source TEXT NOT NULL DEFAULT '',
			probed_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_probe_cache_item_id ON refiner_probe_cache(item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_probe_cache_path_key ON refiner_probe_cache(path_key)`,
		`CREATE TABLE IF NOT EXISTS insight_ignores (
			item_id TEXT PRIMARY KEY,
			item_name TEXT NOT NULL DEFAULT '',
			ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
	}, gapAutoFillSchema...)

	for _, stmt := range stmts {
		if _, err := s.writer.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("library ensure schema: %w", err)
		}
	}

	// Safely migrate legacy tables that may have existed without newer v2 columns.
	colMigrations := []struct {
		table string
		col   string
		def   string
	}{
		{"gap_records", "series_status", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "series_state", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "tmdb_id", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "library_id", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "library_name", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "episode_name", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "air_date", "TEXT NOT NULL DEFAULT ''"},
		{"gap_records", "updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"gap_transfer_marks", "series_id", "TEXT NOT NULL DEFAULT ''"},
		{"gap_transfer_marks", "created_at", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "scan_id", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "dir_path", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "is_strm", "INTEGER NOT NULL DEFAULT 0"},
		{"dedupe_results", "storage_type", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "cloud115_file_id", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "cloud115_cid", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "classification", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "action_hint", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "library_name", "TEXT NOT NULL DEFAULT ''"},
		{"dedupe_results", "updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"refiner_items", "series_id", "TEXT NOT NULL DEFAULT ''"},
		{"refiner_items", "season_number", "INTEGER NOT NULL DEFAULT 0"},
		{"refiner_items", "episode_count", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range colMigrations {
		if err := s.ensureColumn(ctx, m.table, m.col, m.def); err != nil {
			return err
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_gap_records_series_status ON gap_records(series_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_gap_transfer_marks_updated ON gap_transfer_marks(updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_dedupe_results_group ON dedupe_results(group_key)`,
		`CREATE INDEX IF NOT EXISTS idx_dedupe_results_class ON dedupe_results(classification)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_items_candidate ON refiner_items(upgrade_candidate, score)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_items_score_id ON refiner_items(score, item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_plans_status ON refiner_plans(status, updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_history_plan ON refiner_history(plan_id, id DESC)`,
	}
	for _, idx := range indexes {
		if _, err := s.writer.ExecContext(ctx, idx); err != nil {
			return fmt.Errorf("library ensure index: %w", err)
		}
	}

	s.schemaReady = true
	return nil
}

func (s *Store) ensureColumn(ctx context.Context, table, col, def string) error {
	rows, err := s.writer.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return fmt.Errorf("pragma table_info(%s): %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		if strings.EqualFold(name, col) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.writer.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, col, def))
	if err != nil {
		return fmt.Errorf("alter table %s add %s: %w", table, col, err)
	}
	return nil
}

// ---------------- Gaps Persistence ----------------

func gapRecordKey(seriesID string, season, episode int) string {
	return fmt.Sprintf("%s|%d|%d", seriesID, season, episode)
}

func (s *Store) ReplaceGapRecords(ctx context.Context, records []GapRecord) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		next := make(map[string]GapRecord, len(records))
		for _, r := range records {
			k := gapRecordKey(r.SeriesID, r.SeasonNumber, r.EpisodeNumber)
			if existing, ok := s.memGapRecords[k]; ok {
				r.ID = existing.ID
				r.CreatedAt = existing.CreatedAt
				if r.Status == 0 {
					r.Status = existing.Status
				}
			} else {
				s.memGapNextID++
				r.ID = s.memGapNextID
				r.CreatedAt = nowStr
			}
			r.SeriesStatus = strings.TrimSpace(r.SeriesStatus)
			r.SeriesState = effectiveGapSeriesState(r.SeriesState, r.SeriesStatus)
			r.UpdatedAt = nowStr
			next[k] = r
		}
		s.memGapRecords = next
		return nil
	}

	// Preserve existing non-zero status (marked / ignored) for episodes that are still missing.
	existingStatus := make(map[string]int)
	rows, err := s.reader.QueryContext(ctx, `SELECT series_id, season_number, episode_number, status FROM gap_records`)
	if err == nil {
		for rows.Next() {
			var sid string
			var sn, en, st int
			if scanErr := rows.Scan(&sid, &sn, &en, &st); scanErr == nil && st != 0 {
				existingStatus[gapRecordKey(sid, sn, en)] = st
			}
		}
		_ = rows.Close()
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace gap records: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM gap_records`); err != nil {
		return fmt.Errorf("clear gap_records: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO gap_records (
			series_id, series_name, series_status, series_state, tmdb_id, library_id, library_name,
			season_number, episode_number, episode_name, air_date, status,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare insert gap_records: %w", err)
	}
	defer stmt.Close()

	for _, r := range records {
		st := r.Status
		if prev, ok := existingStatus[gapRecordKey(r.SeriesID, r.SeasonNumber, r.EpisodeNumber)]; ok && st == 0 {
			st = prev
		}
		created := r.CreatedAt
		if created == "" {
			created = nowStr
		}
		seriesStatus := strings.TrimSpace(r.SeriesStatus)
		seriesState := effectiveGapSeriesState(r.SeriesState, seriesStatus)
		if _, err := stmt.ExecContext(ctx,
			r.SeriesID, r.SeriesName, seriesStatus, seriesState, r.TMDBID, r.LibraryID, r.LibraryName,
			r.SeasonNumber, r.EpisodeNumber, r.EpisodeName, r.AirDate, st,
			created, nowStr,
		); err != nil {
			return fmt.Errorf("insert gap_record %s S%dE%d: %w", r.SeriesID, r.SeasonNumber, r.EpisodeNumber, err)
		}
	}
	return tx.Commit()
}

func (s *Store) ListGapRecords(ctx context.Context, f GapListFilter) ([]GapRecord, int, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, 0, err
	}
	limit := clampLimit(f.Limit, defaultPageLimit, maxPageLimit)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		var filtered []GapRecord
		searchLower := strings.ToLower(strings.TrimSpace(f.Search))
		seriesState, _ := parseGapSeriesStateFilter(f.SeriesState)
		for _, r := range s.memGapRecords {
			if f.SeriesID != "" && r.SeriesID != f.SeriesID {
				continue
			}
			if f.LibraryID != "" && r.LibraryID != f.LibraryID {
				continue
			}
			if f.LibraryName != "" && !strings.EqualFold(r.LibraryName, f.LibraryName) {
				continue
			}
			if seriesState != "" && effectiveGapSeriesState(r.SeriesState, r.SeriesStatus) != seriesState {
				continue
			}
			if f.Season != nil && r.SeasonNumber != *f.Season {
				continue
			}
			if f.Status != nil && r.Status != *f.Status {
				continue
			}
			if searchLower != "" && !strings.Contains(strings.ToLower(r.SeriesName), searchLower) && !strings.Contains(strings.ToLower(r.EpisodeName), searchLower) {
				continue
			}
			if r.SeriesState == "" && r.SeriesStatus != "" {
				r.SeriesState = NormalizeSeriesState(r.SeriesStatus)
			}
			filtered = append(filtered, r)
		}
		sort.Slice(filtered, func(i, j int) bool {
			if filtered[i].SeriesName != filtered[j].SeriesName {
				return filtered[i].SeriesName < filtered[j].SeriesName
			}
			if filtered[i].SeasonNumber != filtered[j].SeasonNumber {
				return filtered[i].SeasonNumber < filtered[j].SeasonNumber
			}
			return filtered[i].EpisodeNumber < filtered[j].EpisodeNumber
		})
		total := len(filtered)
		if offset >= total {
			return []GapRecord{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return filtered[offset:end], total, nil
	}

	where := []string{`(status = 2 OR NOT EXISTS (
  SELECT 1 FROM gap_autofill_state AS af WHERE af.series_id=gap_records.series_id
   AND af.season_number=gap_records.season_number AND af.episode_number=gap_records.episode_number AND af.status='completed'
 ))`}
	var args []any
	if v := strings.TrimSpace(f.SeriesID); v != "" {
		where = append(where, `series_id = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.LibraryID); v != "" {
		where = append(where, `library_id = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.LibraryName); v != "" {
		where = append(where, `library_name = ?`)
		args = append(args, v)
	}
	if seriesState, _ := parseGapSeriesStateFilter(f.SeriesState); seriesState != "" {
		where = append(where, `series_state = ?`)
		args = append(args, seriesState)
	}
	if f.Season != nil {
		where = append(where, `season_number = ?`)
		args = append(args, *f.Season)
	}
	if f.Status != nil {
		where = append(where, `status = ?`)
		args = append(args, *f.Status)
	}
	if q := strings.TrimSpace(f.Search); q != "" {
		where = append(where, `(series_name LIKE ? OR episode_name LIKE ?)`)
		pat := "%" + q + "%"
		args = append(args, pat, pat)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM gap_records`+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count gap_records: %w", err)
	}
	if total == 0 {
		return []GapRecord{}, 0, nil
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, COALESCE(series_id,''), COALESCE(series_name,''),
		       COALESCE(series_status,''), COALESCE(series_state,''), COALESCE(tmdb_id,''),
		       COALESCE(library_id,''), COALESCE(library_name,''), season_number, episode_number,
		       COALESCE(episode_name,''), COALESCE(air_date,''), status,
		       COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM gap_records`+clause+`
		ORDER BY series_name ASC, season_number ASC, episode_number ASC
		LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query gap_records: %w", err)
	}
	defer rows.Close()

	out := make([]GapRecord, 0, limit)
	for rows.Next() {
		var r GapRecord
		if err := rows.Scan(
			&r.ID, &r.SeriesID, &r.SeriesName,
			&r.SeriesStatus, &r.SeriesState, &r.TMDBID,
			&r.LibraryID, &r.LibraryName, &r.SeasonNumber, &r.EpisodeNumber,
			&r.EpisodeName, &r.AirDate, &r.Status,
			&r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan gap_record: %w", err)
		}
		if r.SeriesState == "" && r.SeriesStatus != "" {
			r.SeriesState = NormalizeSeriesState(r.SeriesStatus)
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func (s *Store) GetGapScanMeta(ctx context.Context) (GapScanMeta, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return GapScanMeta{}, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		m := s.memGapMeta
		if m.Status == "" {
			m.Status = "idle"
		}
		return m, nil
	}
	var m GapScanMeta
	err := s.reader.QueryRowContext(ctx, `
		SELECT scan_id, status, total_series, scanned_series, gap_series, total_missing,
		       last_error, started_at, finished_at, updated_at
		FROM gap_scan_meta WHERE id = 1
	`).Scan(
		&m.ScanID, &m.Status, &m.TotalSeries, &m.ScannedSeries, &m.GapSeries, &m.TotalMissing,
		&m.LastError, &m.StartedAt, &m.FinishedAt, &m.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return GapScanMeta{Status: "idle"}, nil
	}
	if err != nil {
		return GapScanMeta{}, fmt.Errorf("query gap_scan_meta: %w", err)
	}
	return m, nil
}

func (s *Store) SaveGapScanMeta(ctx context.Context, meta GapScanMeta) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	meta.UpdatedAt = formatSQLiteTime(s.nowFn())
	if !s.hasSQL() {
		s.memMu.Lock()
		s.memGapMeta = meta
		s.memMu.Unlock()
		return nil
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO gap_scan_meta (
			id, scan_id, status, total_series, scanned_series, gap_series, total_missing,
			last_error, started_at, finished_at, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			scan_id = excluded.scan_id,
			status = excluded.status,
			total_series = excluded.total_series,
			scanned_series = excluded.scanned_series,
			gap_series = excluded.gap_series,
			total_missing = excluded.total_missing,
			last_error = excluded.last_error,
			started_at = excluded.started_at,
			finished_at = excluded.finished_at,
			updated_at = excluded.updated_at
	`, meta.ScanID, meta.Status, meta.TotalSeries, meta.ScannedSeries, meta.GapSeries, meta.TotalMissing,
		meta.LastError, meta.StartedAt, meta.FinishedAt, meta.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert gap_scan_meta: %w", err)
	}
	return nil
}

func (s *Store) ListTransferMarks(ctx context.Context) ([]GapTransferMark, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]GapTransferMark, 0, len(s.memTransferMarks))
		for _, m := range s.memTransferMarks {
			out = append(out, m)
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].UpdatedAt > out[j].UpdatedAt
		})
		return out, nil
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT resource_key, COALESCE(resource_title,''), COALESCE(series_id,''),
		       COALESCE(series_name,''), season_number, COALESCE(episode_numbers_json,'[]'),
		       COALESCE(status,''), COALESCE(response_json,'{}'),
		       COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM gap_transfer_marks
		ORDER BY updated_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("query gap_transfer_marks: %w", err)
	}
	defer rows.Close()

	out := make([]GapTransferMark, 0)
	for rows.Next() {
		var m GapTransferMark
		var epsJSON string
		if err := rows.Scan(
			&m.ResourceKey, &m.ResourceTitle, &m.SeriesID,
			&m.SeriesName, &m.SeasonNumber, &epsJSON,
			&m.Status, &m.ResponseJSON, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan gap_transfer_mark: %w", err)
		}
		m.ID = m.ResourceKey
		_ = json.Unmarshal([]byte(epsJSON), &m.EpisodeNumbers)
		if m.EpisodeNumbers == nil {
			m.EpisodeNumbers = []int{}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) UpsertTransferMark(ctx context.Context, m GapTransferMark) (GapTransferMark, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return GapTransferMark{}, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if m.ID == "" {
		m.ID = m.ResourceKey
	}
	if m.CreatedAt == "" {
		m.CreatedAt = nowStr
	}
	m.UpdatedAt = nowStr
	if m.EpisodeNumbers == nil {
		m.EpisodeNumbers = []int{}
	}
	if m.ResponseJSON == "" {
		m.ResponseJSON = "{}"
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		if prev, ok := s.memTransferMarks[m.ResourceKey]; ok && prev.CreatedAt != "" {
			m.CreatedAt = prev.CreatedAt
		}
		s.memTransferMarks[m.ResourceKey] = m
		s.memMu.Unlock()
		return m, nil
	}

	return m, writeGapTransferMark(ctx, s.writer, m)
}

func writeGapTransferMark(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, m GapTransferMark) error {
	epsBytes, _ := json.Marshal(m.EpisodeNumbers)
	_, err := writer.ExecContext(ctx, `
		INSERT INTO gap_transfer_marks (
			resource_key, resource_title, series_id, series_name, season_number,
			episode_numbers_json, status, response_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(resource_key) DO UPDATE SET
			resource_title = excluded.resource_title,
			series_id = excluded.series_id,
			series_name = excluded.series_name,
			season_number = excluded.season_number,
			episode_numbers_json = excluded.episode_numbers_json,
			status = excluded.status,
			response_json = excluded.response_json,
			updated_at = excluded.updated_at
	`, m.ResourceKey, m.ResourceTitle, m.SeriesID, m.SeriesName, m.SeasonNumber,
		string(epsBytes), m.Status, m.ResponseJSON, m.CreatedAt, m.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert gap_transfer_mark: %w", err)
	}
	return nil
}

func (s *Store) DeleteTransferMark(ctx context.Context, id string) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	key := strings.TrimSpace(id)
	if key == "" {
		return fmt.Errorf("%w: id is required", ErrInvalidArgument)
	}
	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if _, ok := s.memTransferMarks[key]; !ok {
			return ErrNotFound
		}
		delete(s.memTransferMarks, key)
		return nil
	}
	res, err := s.writer.ExecContext(ctx, `DELETE FROM gap_transfer_marks WHERE resource_key = ? OR CAST(rowid AS TEXT) = ?`, key, key)
	if err != nil {
		return fmt.Errorf("delete gap_transfer_mark: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Dedupe Persistence ----------------

func (s *Store) ListDedupeWhitelist(ctx context.Context) (map[string]string, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make(map[string]string, len(s.memWhitelist))
		for k, v := range s.memWhitelist {
			out[k] = v
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT group_key, COALESCE(title,'') FROM dedupe_whitelist`)
	if err != nil {
		return nil, fmt.Errorf("query dedupe_whitelist: %w", err)
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var gk, title string
		if err := rows.Scan(&gk, &title); err != nil {
			return nil, err
		}
		out[gk] = title
	}
	return out, rows.Err()
}

func (s *Store) ListDedupeWhitelistEntries(ctx context.Context) ([]DedupeWhitelistEntry, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]DedupeWhitelistEntry, 0, len(s.memWhitelist))
		for k, title := range s.memWhitelist {
			out = append(out, DedupeWhitelistEntry{
				GroupKey:  k,
				Title:     title,
				CreatedAt: s.memWhitelistAt[k],
			})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].CreatedAt != out[j].CreatedAt {
				return out[i].CreatedAt > out[j].CreatedAt
			}
			return out[i].GroupKey < out[j].GroupKey
		})
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT group_key, COALESCE(title, ''), COALESCE(created_at, '') FROM dedupe_whitelist ORDER BY created_at DESC, group_key ASC`)
	if err != nil {
		return nil, fmt.Errorf("query dedupe_whitelist entries: %w", err)
	}
	defer rows.Close()
	out := make([]DedupeWhitelistEntry, 0)
	for rows.Next() {
		var e DedupeWhitelistEntry
		if err := rows.Scan(&e.GroupKey, &e.Title, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AddDedupeWhitelist(ctx context.Context, entries []DedupeWhitelistEntry) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	cleaned := make([]DedupeWhitelistEntry, 0, len(entries))
	seen := make(map[string]int, len(entries))
	for _, e := range entries {
		gk := strings.TrimSpace(e.GroupKey)
		if gk == "" {
			continue
		}
		title := strings.TrimSpace(e.Title)
		createdAt := strings.TrimSpace(e.CreatedAt)
		if createdAt == "" {
			createdAt = nowStr
		}
		if idx, ok := seen[gk]; ok {
			if title != "" {
				cleaned[idx].Title = title
			}
			continue
		}
		seen[gk] = len(cleaned)
		cleaned = append(cleaned, DedupeWhitelistEntry{
			GroupKey:  gk,
			Title:     title,
			CreatedAt: createdAt,
		})
	}
	if len(cleaned) == 0 {
		return nil
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		exemptSet := make(map[string]struct{}, len(cleaned))
		for _, e := range cleaned {
			if existingTitle, exists := s.memWhitelist[e.GroupKey]; exists {
				if e.Title != "" {
					s.memWhitelist[e.GroupKey] = e.Title
				} else {
					s.memWhitelist[e.GroupKey] = existingTitle
				}
				if s.memWhitelistAt[e.GroupKey] == "" {
					s.memWhitelistAt[e.GroupKey] = e.CreatedAt
				}
			} else {
				s.memWhitelist[e.GroupKey] = e.Title
				s.memWhitelistAt[e.GroupKey] = e.CreatedAt
			}
			exemptSet[e.GroupKey] = struct{}{}
		}
		for i := range s.memDedupeItems {
			if _, ok := exemptSet[s.memDedupeItems[i].GroupKey]; ok {
				s.memDedupeItems[i].IsExempt = true
				s.memDedupeItems[i].IsRecommendedDel = false
			}
		}
		return nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin add dedupe_whitelist: %w", err)
	}
	defer tx.Rollback()

	for _, e := range cleaned {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO dedupe_whitelist (group_key, title, created_at) VALUES (?, ?, ?)
			 ON CONFLICT(group_key) DO UPDATE SET title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE dedupe_whitelist.title END`,
			e.GroupKey, e.Title, e.CreatedAt,
		); err != nil {
			return fmt.Errorf("upsert dedupe_whitelist %s: %w", e.GroupKey, err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE dedupe_results SET is_exempt = 1, is_recommended_del = 0 WHERE group_key = ?`,
			e.GroupKey,
		); err != nil {
			return fmt.Errorf("mark dedupe_results exempt %s: %w", e.GroupKey, err)
		}
	}
	return tx.Commit()
}

func isRecommendedDelActionHint(hint string) bool {
	switch strings.TrimSpace(hint) {
	case DedupeHintCleanableLocal,
		DedupeHintDelete115RebuildSTRM,
		DedupeHintMergeSameDir,
		DedupeHintMove115ThenMerge:
		return true
	default:
		return false
	}
}

func (s *Store) RemoveDedupeWhitelist(ctx context.Context, groupKeys []string) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	cleaned := make([]string, 0, len(groupKeys))
	seen := make(map[string]struct{}, len(groupKeys))
	for _, raw := range groupKeys {
		gk := strings.TrimSpace(raw)
		if gk == "" {
			continue
		}
		if _, dup := seen[gk]; dup {
			continue
		}
		seen[gk] = struct{}{}
		cleaned = append(cleaned, gk)
	}
	if len(cleaned) == 0 {
		return nil
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		unexemptSet := make(map[string]struct{}, len(cleaned))
		for _, gk := range cleaned {
			delete(s.memWhitelist, gk)
			delete(s.memWhitelistAt, gk)
			unexemptSet[gk] = struct{}{}
		}
		for i := range s.memDedupeItems {
			if _, ok := unexemptSet[s.memDedupeItems[i].GroupKey]; ok {
				s.memDedupeItems[i].IsExempt = false
				if isRecommendedDelActionHint(s.memDedupeItems[i].ActionHint) {
					s.memDedupeItems[i].IsRecommendedDel = true
				}
			}
		}
		return nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin remove dedupe_whitelist: %w", err)
	}
	defer tx.Rollback()

	for _, gk := range cleaned {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dedupe_whitelist WHERE group_key = ?`, gk); err != nil {
			return fmt.Errorf("delete dedupe_whitelist %s: %w", gk, err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE dedupe_results
			SET is_exempt = 0,
			    is_recommended_del = CASE
			        WHEN action_hint IN ('cleanable_local', 'delete_115_and_rebuild_strm', 'merge_same_dir', 'move_115_source_then_merge') THEN 1
			        ELSE is_recommended_del
			    END
			WHERE group_key = ?`, gk); err != nil {
			return fmt.Errorf("restore dedupe_results exempt=0 %s: %w", gk, err)
		}
	}
	return tx.Commit()
}

func (s *Store) ReplaceDedupeResults(ctx context.Context, items []DedupeItem) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		copied := make([]DedupeItem, len(items))
		for i, it := range items {
			s.memDedupeNextID++
			it.ID = s.memDedupeNextID
			if _, exempt := s.memWhitelist[it.GroupKey]; exempt {
				it.IsExempt = true
				it.IsRecommendedDel = false
			} else {
				it.IsExempt = false
				if isRecommendedDelActionHint(it.ActionHint) {
					it.IsRecommendedDel = true
				}
			}
			if it.CreatedAt == "" {
				it.CreatedAt = nowStr
			}
			it.UpdatedAt = nowStr
			copied[i] = it
		}
		s.memDedupeItems = copied
		return nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace dedupe_results: %w", err)
	}
	defer tx.Rollback()

	wlRows, err := tx.QueryContext(ctx, `SELECT group_key FROM dedupe_whitelist`)
	if err != nil {
		return fmt.Errorf("query dedupe_whitelist in replace tx: %w", err)
	}
	wlSet := make(map[string]struct{})
	for wlRows.Next() {
		var gk string
		if err := wlRows.Scan(&gk); err != nil {
			wlRows.Close()
			return fmt.Errorf("scan dedupe_whitelist in replace tx: %w", err)
		}
		wlSet[gk] = struct{}{}
	}
	if err := wlRows.Err(); err != nil {
		wlRows.Close()
		return fmt.Errorf("iterate dedupe_whitelist in replace tx: %w", err)
	}
	wlRows.Close()

	if _, err := tx.ExecContext(ctx, `DELETE FROM dedupe_results`); err != nil {
		return fmt.Errorf("clear dedupe_results: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO dedupe_results (
			scan_id, group_key, tmdb_id, media_type, title, season_num, episode_num,
			item_id, file_name, file_path, dir_path, is_strm, storage_type,
			cloud115_file_id, cloud115_cid, resolution, bitrate, size_bytes,
			video_codec, audio_codec, has_hdr, has_dovi, has_chi_sub, has_ass_sub,
			score, classification, action_hint, is_recommended_del, is_exempt,
			library_name, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare insert dedupe_results: %w", err)
	}
	defer stmt.Close()

	for _, it := range items {
		if _, exempt := wlSet[it.GroupKey]; exempt {
			it.IsExempt = true
			it.IsRecommendedDel = false
		} else {
			it.IsExempt = false
			if isRecommendedDelActionHint(it.ActionHint) {
				it.IsRecommendedDel = true
			}
		}
		created := it.CreatedAt
		if created == "" {
			created = nowStr
		}
		if _, err := stmt.ExecContext(ctx,
			it.ScanID, it.GroupKey, it.TMDBID, it.MediaType, it.Title, it.SeasonNum, it.EpisodeNum,
			it.ItemID, it.FileName, it.FilePath, it.DirPath, boolToInt(it.IsSTRM), it.StorageType,
			it.Cloud115FileID, it.Cloud115CID, it.Resolution, it.Bitrate, it.SizeBytes,
			it.VideoCodec, it.AudioCodec, boolToInt(it.HasHDR), boolToInt(it.HasDoVi), boolToInt(it.HasChiSub), boolToInt(it.HasASSSub),
			it.Score, it.Classification, it.ActionHint, boolToInt(it.IsRecommendedDel), boolToInt(it.IsExempt),
			it.LibraryName, created, nowStr,
		); err != nil {
			return fmt.Errorf("insert dedupe_result %s: %w", it.ItemID, err)
		}
	}
	return tx.Commit()
}

func (s *Store) ListDedupeResults(ctx context.Context, f DedupeFilter) ([]DedupeItem, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		searchLower := strings.ToLower(strings.TrimSpace(f.Search))
		var out []DedupeItem
		for _, it := range s.memDedupeItems {
			if !f.IncludeExempt && it.IsExempt {
				continue
			}
			if f.MediaType != "" && !strings.EqualFold(it.MediaType, f.MediaType) {
				continue
			}
			if f.Classification != "" && it.Classification != f.Classification {
				continue
			}
			if f.LibraryName != "" && !strings.EqualFold(it.LibraryName, f.LibraryName) {
				continue
			}
			if searchLower != "" &&
				!strings.Contains(strings.ToLower(it.Title), searchLower) &&
				!strings.Contains(strings.ToLower(it.FileName), searchLower) &&
				!strings.Contains(strings.ToLower(it.FilePath), searchLower) {
				continue
			}
			out = append(out, it)
		}
		return out, nil
	}

	var where []string
	var args []any
	if !f.IncludeExempt {
		where = append(where, `is_exempt = 0`)
	}
	if v := strings.TrimSpace(f.MediaType); v != "" {
		where = append(where, `LOWER(media_type) = LOWER(?)`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Classification); v != "" {
		where = append(where, `classification = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.LibraryName); v != "" {
		where = append(where, `library_name = ?`)
		args = append(args, v)
	}
	if q := strings.TrimSpace(f.Search); q != "" {
		where = append(where, `(title LIKE ? OR file_name LIKE ? OR file_path LIKE ?)`)
		pat := "%" + q + "%"
		args = append(args, pat, pat, pat)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, COALESCE(scan_id,''), group_key, COALESCE(tmdb_id,''), COALESCE(media_type,''),
		       COALESCE(title,''), season_num, episode_num, COALESCE(item_id,''), COALESCE(file_name,''),
		       COALESCE(file_path,''), COALESCE(dir_path,''), is_strm, COALESCE(storage_type,''),
		       COALESCE(cloud115_file_id,''), COALESCE(cloud115_cid,''), COALESCE(resolution,''),
		       bitrate, size_bytes, COALESCE(video_codec,''), COALESCE(audio_codec,''),
		       has_hdr, has_dovi, has_chi_sub, has_ass_sub, score,
		       COALESCE(classification,''), COALESCE(action_hint,''), is_recommended_del, is_exempt,
		       COALESCE(library_name,''), COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM dedupe_results`+clause+`
		ORDER BY group_key ASC, score DESC, id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("query dedupe_results: %w", err)
	}
	defer rows.Close()

	out := make([]DedupeItem, 0)
	for rows.Next() {
		var it DedupeItem
		var isSTRM, hdr, dovi, chi, ass, recDel, exempt int
		if err := rows.Scan(
			&it.ID, &it.ScanID, &it.GroupKey, &it.TMDBID, &it.MediaType,
			&it.Title, &it.SeasonNum, &it.EpisodeNum, &it.ItemID, &it.FileName,
			&it.FilePath, &it.DirPath, &isSTRM, &it.StorageType,
			&it.Cloud115FileID, &it.Cloud115CID, &it.Resolution,
			&it.Bitrate, &it.SizeBytes, &it.VideoCodec, &it.AudioCodec,
			&hdr, &dovi, &chi, &ass, &it.Score,
			&it.Classification, &it.ActionHint, &recDel, &exempt,
			&it.LibraryName, &it.CreatedAt, &it.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan dedupe_result: %w", err)
		}
		it.IsSTRM = isSTRM == 1
		it.HasHDR = hdr == 1
		it.HasDoVi = dovi == 1
		it.HasChiSub = chi == 1
		it.HasASSSub = ass == 1
		it.IsRecommendedDel = recDel == 1
		it.IsExempt = exempt == 1
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) SaveDedupePlan(ctx context.Context, p DedupePlan) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if p.CreatedAt == "" {
		p.CreatedAt = nowStr
	}
	p.UpdatedAt = nowStr
	if !s.hasSQL() {
		s.memMu.Lock()
		s.memDedupePlans[p.ID] = p
		s.memMu.Unlock()
		return nil
	}
	summaryBytes, _ := json.Marshal(p.Summary)
	actionsBytes, _ := json.Marshal(p.Actions)
	if p.ExecutionJSON == "" {
		p.ExecutionJSON = "{}"
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO dedupe_plans (
			id, scan_id, status, dry_run, summary_json, actions_json,
			execution_json, last_error, created_at, updated_at, executed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = excluded.status,
			dry_run = excluded.dry_run,
			summary_json = excluded.summary_json,
			actions_json = excluded.actions_json,
			execution_json = excluded.execution_json,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at,
			executed_at = excluded.executed_at
	`, p.ID, p.ScanID, p.Status, boolToInt(p.DryRun), string(summaryBytes), string(actionsBytes),
		p.ExecutionJSON, p.LastError, p.CreatedAt, p.UpdatedAt, p.ExecutedAt)
	if err != nil {
		return fmt.Errorf("upsert dedupe_plan: %w", err)
	}
	return nil
}

func (s *Store) GetDedupePlan(ctx context.Context, id string) (DedupePlan, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return DedupePlan{}, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		p, ok := s.memDedupePlans[id]
		if !ok {
			return DedupePlan{}, ErrNotFound
		}
		return p, nil
	}
	var p DedupePlan
	var dryRunInt int
	var sumJSON, actJSON string
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, scan_id, status, dry_run, summary_json, actions_json,
		       execution_json, last_error, created_at, updated_at, executed_at
		FROM dedupe_plans WHERE id = ?
	`, id).Scan(
		&p.ID, &p.ScanID, &p.Status, &dryRunInt, &sumJSON, &actJSON,
		&p.ExecutionJSON, &p.LastError, &p.CreatedAt, &p.UpdatedAt, &p.ExecutedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return DedupePlan{}, ErrNotFound
	}
	if err != nil {
		return DedupePlan{}, fmt.Errorf("query dedupe_plan: %w", err)
	}
	p.DryRun = dryRunInt == 1
	_ = json.Unmarshal([]byte(sumJSON), &p.Summary)
	_ = json.Unmarshal([]byte(actJSON), &p.Actions)
	return p, nil
}

// ---------------- Refiner Persistence ----------------

func (s *Store) GetRefinerConfig(ctx context.Context) (RefinerConfig, bool, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return RefinerConfig{}, false, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if s.memRefinerConfig == nil {
			return RefinerConfig{}, false, nil
		}
		return *s.memRefinerConfig, true, nil
	}
	var raw, updatedAt string
	err := s.reader.QueryRowContext(ctx, `SELECT value_json, updated_at FROM refiner_config WHERE key = 'default'`).Scan(&raw, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RefinerConfig{}, false, nil
	}
	if err != nil {
		return RefinerConfig{}, false, fmt.Errorf("query refiner_config: %w", err)
	}
	var cfg RefinerConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return RefinerConfig{}, false, fmt.Errorf("decode refiner_config: %w", err)
	}
	if cfg.UpdatedAt == "" {
		cfg.UpdatedAt = updatedAt
	}
	return cfg, true, nil
}

func (s *Store) SaveRefinerConfig(ctx context.Context, cfg RefinerConfig) (RefinerConfig, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return RefinerConfig{}, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	cfg.UpdatedAt = nowStr
	if !s.hasSQL() {
		s.memMu.Lock()
		cp := cfg
		s.memRefinerConfig = &cp
		s.memMu.Unlock()
		return cfg, nil
	}
	payload, err := json.Marshal(cfg)
	if err != nil {
		return RefinerConfig{}, fmt.Errorf("encode refiner_config: %w", err)
	}
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO refiner_config (key, value_json, updated_at)
		VALUES ('default', ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value_json = excluded.value_json,
			updated_at = excluded.updated_at
	`, string(payload), nowStr)
	if err != nil {
		return RefinerConfig{}, fmt.Errorf("upsert refiner_config: %w", err)
	}
	return cfg, nil
}

func (s *Store) UpsertRefinerItems(ctx context.Context, items []RefinerItem) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.hasSQL() {
		s.memMu.Lock()
		for _, it := range items {
			it.UpdatedAt = nowStr
			s.memRefinerItems[it.ItemID] = it
		}
		s.memMu.Unlock()
		s.invalidateRefinerCache()
		return nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin upsert refiner_items: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO refiner_items (
			item_id, title, media_type, library_id, library_name, series_id, season_number, episode_count, tmdb_id,
			file_path, dir_path, is_strm, storage_type, cloud115_file_id, cloud115_cid,
			resolution, video_codec, audio_codec, bitrate, size_bytes,
			has_hdr, has_dovi, current_quality, target_quality, score,
			upgrade_candidate, status, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET
			title = excluded.title,
			media_type = excluded.media_type,
			library_id = excluded.library_id,
			library_name = excluded.library_name,
			series_id = excluded.series_id,
			season_number = excluded.season_number,
			episode_count = excluded.episode_count,
			tmdb_id = excluded.tmdb_id,
			file_path = excluded.file_path,
			dir_path = excluded.dir_path,
			is_strm = excluded.is_strm,
			storage_type = excluded.storage_type,
			cloud115_file_id = CASE WHEN excluded.cloud115_file_id <> '' THEN excluded.cloud115_file_id ELSE refiner_items.cloud115_file_id END,
			cloud115_cid = CASE WHEN excluded.cloud115_cid <> '' THEN excluded.cloud115_cid ELSE refiner_items.cloud115_cid END,
			resolution = excluded.resolution,
			video_codec = excluded.video_codec,
			audio_codec = excluded.audio_codec,
			bitrate = excluded.bitrate,
			size_bytes = excluded.size_bytes,
			has_hdr = excluded.has_hdr,
			has_dovi = excluded.has_dovi,
			current_quality = excluded.current_quality,
			target_quality = excluded.target_quality,
			score = excluded.score,
			upgrade_candidate = excluded.upgrade_candidate,
			status = excluded.status,
			updated_at = excluded.updated_at
	`)
	if err != nil {
		return fmt.Errorf("prepare upsert refiner_items: %w", err)
	}
	defer stmt.Close()

	for _, it := range items {
		if _, err := stmt.ExecContext(ctx,
			it.ItemID, it.Title, it.MediaType, it.LibraryID, it.LibraryName, it.SeriesID, it.SeasonNumber, it.EpisodeCount, it.TMDBID,
			it.FilePath, it.DirPath, boolToInt(it.IsSTRM), it.StorageType, it.Cloud115FileID, it.Cloud115CID,
			it.Resolution, it.VideoCodec, it.AudioCodec, it.Bitrate, it.SizeBytes,
			boolToInt(it.HasHDR), boolToInt(it.HasDoVi), it.CurrentQuality, it.TargetQuality, it.Score,
			boolToInt(it.UpgradeCandidate), it.Status, nowStr,
		); err != nil {
			return fmt.Errorf("upsert refiner_item %s: %w", it.ItemID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateRefinerCache()
	return nil
}

// ReplaceRefinerItems replaces the full refiner index in one transaction while
// preserving existing cloud115_file_id / cloud115_cid bindings AND persisted
// probe cache records (refiner_probe_cache) for unchanged items.
// Stale items (deleted from Emby or belonging to newly excluded libraries) are pruned.
func (s *Store) ReplaceRefinerItems(ctx context.Context, items []RefinerItem) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	cacheByID, cacheByPath, _ := s.LoadRefinerProbeCacheMap(ctx)
	if len(cacheByID) > 0 || len(cacheByPath) > 0 {
		cfg, found, _ := s.GetRefinerConfig(ctx)
		if !found {
			cfg = DefaultRefinerConfig()
		}
		targetTier := resolutionTier(cfg.TargetQuality)
		for i := range items {
			if cached, ok := cacheByID[strings.TrimSpace(items[i].ItemID)]; ok {
				mergeProbeCacheIntoItem(&items[i], cached, targetTier, cfg.MinScoreThreshold)
			} else if pk := normalizeProbePathKey(items[i].FilePath); pk != "" {
				if cached, ok := cacheByPath[pk]; ok {
					mergeProbeCacheIntoItem(&items[i], cached, targetTier, cfg.MinScoreThreshold)
				}
			}
		}
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.hasSQL() {
		s.memMu.Lock()
		next := make(map[string]RefinerItem, len(items))
		for _, it := range items {
			if prev, ok := s.memRefinerItems[it.ItemID]; ok {
				if it.Cloud115FileID == "" {
					it.Cloud115FileID = prev.Cloud115FileID
				}
				if it.Cloud115CID == "" {
					it.Cloud115CID = prev.Cloud115CID
				}
			}
			it.UpdatedAt = nowStr
			next[it.ItemID] = it
		}
		s.memRefinerItems = next
		s.memMu.Unlock()
		s.invalidateRefinerCache()
		return nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace refiner_items: %w", err)
	}
	defer tx.Rollback()

	if len(items) == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM refiner_items`); err != nil {
			return fmt.Errorf("clear refiner_items: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		s.invalidateRefinerCache()
		return nil
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO refiner_items (
			item_id, title, media_type, library_id, library_name, series_id, season_number, episode_count, tmdb_id,
			file_path, dir_path, is_strm, storage_type, cloud115_file_id, cloud115_cid,
			resolution, video_codec, audio_codec, bitrate, size_bytes,
			has_hdr, has_dovi, current_quality, target_quality, score,
			upgrade_candidate, status, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET
			title = excluded.title,
			media_type = excluded.media_type,
			library_id = excluded.library_id,
			library_name = excluded.library_name,
			series_id = excluded.series_id,
			season_number = excluded.season_number,
			episode_count = excluded.episode_count,
			tmdb_id = excluded.tmdb_id,
			file_path = excluded.file_path,
			dir_path = excluded.dir_path,
			is_strm = excluded.is_strm,
			storage_type = excluded.storage_type,
			cloud115_file_id = CASE WHEN excluded.cloud115_file_id <> '' THEN excluded.cloud115_file_id ELSE refiner_items.cloud115_file_id END,
			cloud115_cid = CASE WHEN excluded.cloud115_cid <> '' THEN excluded.cloud115_cid ELSE refiner_items.cloud115_cid END,
			resolution = excluded.resolution,
			video_codec = excluded.video_codec,
			audio_codec = excluded.audio_codec,
			bitrate = excluded.bitrate,
			size_bytes = excluded.size_bytes,
			has_hdr = excluded.has_hdr,
			has_dovi = excluded.has_dovi,
			current_quality = excluded.current_quality,
			target_quality = excluded.target_quality,
			score = excluded.score,
			upgrade_candidate = excluded.upgrade_candidate,
			status = excluded.status,
			updated_at = excluded.updated_at
	`)
	if err != nil {
		return fmt.Errorf("prepare replace refiner_items: %w", err)
	}
	defer stmt.Close()

	for _, it := range items {
		if _, err := stmt.ExecContext(ctx,
			it.ItemID, it.Title, it.MediaType, it.LibraryID, it.LibraryName, it.SeriesID, it.SeasonNumber, it.EpisodeCount, it.TMDBID,
			it.FilePath, it.DirPath, boolToInt(it.IsSTRM), it.StorageType, it.Cloud115FileID, it.Cloud115CID,
			it.Resolution, it.VideoCodec, it.AudioCodec, it.Bitrate, it.SizeBytes,
			boolToInt(it.HasHDR), boolToInt(it.HasDoVi), it.CurrentQuality, it.TargetQuality, it.Score,
			boolToInt(it.UpgradeCandidate), it.Status, nowStr,
		); err != nil {
			return fmt.Errorf("replace refiner_item %s: %w", it.ItemID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM refiner_items WHERE updated_at <> ?`, nowStr); err != nil {
		return fmt.Errorf("prune stale refiner_items: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateRefinerCache()
	return nil
}

func (s *Store) GetRefinerItem(ctx context.Context, itemID string) (RefinerItem, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return RefinerItem{}, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		it, ok := s.memRefinerItems[itemID]
		if !ok {
			return RefinerItem{}, ErrNotFound
		}
		return it, nil
	}
	var it RefinerItem
	var isSTRM, hdr, dovi, cand int
	err := s.reader.QueryRowContext(ctx, `
		SELECT item_id, title, media_type, library_id, library_name, series_id, season_number, episode_count, tmdb_id,
		       file_path, dir_path, is_strm, storage_type, cloud115_file_id, cloud115_cid,
		       resolution, video_codec, audio_codec, bitrate, size_bytes,
		       has_hdr, has_dovi, current_quality, target_quality, score,
		       upgrade_candidate, status, updated_at
		FROM refiner_items WHERE item_id = ?
	`, itemID).Scan(
		&it.ItemID, &it.Title, &it.MediaType, &it.LibraryID, &it.LibraryName, &it.SeriesID, &it.SeasonNumber, &it.EpisodeCount, &it.TMDBID,
		&it.FilePath, &it.DirPath, &isSTRM, &it.StorageType, &it.Cloud115FileID, &it.Cloud115CID,
		&it.Resolution, &it.VideoCodec, &it.AudioCodec, &it.Bitrate, &it.SizeBytes,
		&hdr, &dovi, &it.CurrentQuality, &it.TargetQuality, &it.Score,
		&cand, &it.Status, &it.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RefinerItem{}, ErrNotFound
	}
	if err != nil {
		return RefinerItem{}, fmt.Errorf("query refiner_item: %w", err)
	}
	it.IsSTRM = isSTRM == 1
	it.HasHDR = hdr == 1
	it.HasDoVi = dovi == 1
	it.UpgradeCandidate = cand == 1
	return it, nil
}

// RefinerScanQuery filters the quality-wash page (GET /api/refiner/scan/items).
// It mirrors the legacy Media Refiner "scan result" contract rather than the
// generic /api/refiner/items listing.
type RefinerScanQuery struct {
	MinScore          int
	MaxScore          int
	Resolution        string
	VideoCodec        string
	VideoRange        string
	Anomaly           string
	Search            string
	SortDesc          bool
	Limit             int
	Offset            int
	ExcludedLibraries []string
}

func normalizeExcludedTokens(excluded []string) []string {
	if len(excluded) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(excluded))
	out := make([]string, 0, len(excluded))
	for _, raw := range excluded {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func refinerItemExcluded(it RefinerItem, tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	libID := strings.ToLower(strings.TrimSpace(it.LibraryID))
	libName := strings.ToLower(strings.TrimSpace(it.LibraryName))
	fp := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(it.FilePath), "\\", "/"))
	for _, t := range tokens {
		if libID != "" && libID == t {
			return true
		}
		if libName != "" && libName == t {
			return true
		}
		if fp != "" && (strings.HasPrefix(fp, t+"/") || strings.Contains(fp, "/"+t+"/")) {
			return true
		}
	}
	return false
}

func appendRefinerExclusionSQL(tokens []string, where *[]string, args *[]any) {
	if len(tokens) == 0 {
		return
	}
	placeholders := strings.Repeat("?,", len(tokens))
	placeholders = placeholders[:len(placeholders)-1]
	*where = append(*where,
		"LOWER(COALESCE(library_id,'')) NOT IN ("+placeholders+")",
		"LOWER(COALESCE(library_name,'')) NOT IN ("+placeholders+")",
	)
	for _, t := range tokens {
		*args = append(*args, t)
	}
	for _, t := range tokens {
		*args = append(*args, t)
	}
	// Prepending '/' collapses both leading-segment ("lib/...") and mid-segment
	// (".../lib/...") path matches into a single ASCII case-insensitive LIKE,
	// while avoiding REPLACE allocations on standard Unix paths.
	const normPathExpr = "'/' || CASE WHEN INSTR(COALESCE(file_path,''), '\\') > 0 THEN REPLACE(file_path, '\\', '/') ELSE COALESCE(file_path,'') END"
	for _, t := range tokens {
		*where = append(*where, "("+normPathExpr+") NOT LIKE ?")
		*args = append(*args, "%/"+t+"/%")
	}
}

// RefinerIgnoreItem represents a muted/ignored media entry in insight_ignores
// enriched with optional refiner_items metadata for the unified recycle bin UI.
type RefinerIgnoreItem struct {
	ItemID       string `json:"item_id"`
	ItemName     string `json:"item_name"`
	IgnoredAt    string `json:"ignored_at"`
	MediaType    string `json:"media_type,omitempty"`
	Resolution   string `json:"resolution,omitempty"`
	VideoCodec   string `json:"video_codec,omitempty"`
	LibraryName  string `json:"library_name,omitempty"`
	SeasonNumber int    `json:"season_number,omitempty"`
	Score        int    `json:"score,omitempty"`
}

// RefinerScanSummary feeds both the quality-wash KPI cards and the unified quality matrix.
type RefinerScanSummary struct {
	Total          int            `json:"total"`
	TotalCount     int            `json:"total_count"`
	Res4K          int            `json:"res_4k"`
	Res1080P       int            `json:"res_1080p"`
	Res720P        int            `json:"res_720p"`
	ResOther       int            `json:"res_other"`
	HdrDV          int            `json:"hdr_dv"`
	HdrHDR10       int            `json:"hdr_hdr10"`
	HdrSDR         int            `json:"hdr_sdr"`
	CodecHEVC      int            `json:"codec_hevc"`
	CodecH264      int            `json:"codec_h264"`
	CodecAV1       int            `json:"codec_av1"`
	CodecOther     int            `json:"codec_other"`
	ResolutionDist map[string]int `json:"resolution_dist"`
	CodecDist      map[string]int `json:"codec_dist"`
	HdrDist        map[string]int `json:"hdr_dist"`
	AnomalyCount   int            `json:"anomaly_count"`
	IgnoredCount   int            `json:"ignored_count"`
}

// refinerAnomalySQL marks rows whose resolution is genuinely unknown/unprobed.
// Once resolution is probed (including 115 vdi/width/height or 蓝光目录 .iso),
// missing video_codec alone no longer keeps the item stuck as "待探测".
const refinerAnomalySQL = "(LOWER(TRIM(COALESCE(resolution, ''))) IN ('', 'unknown', '0x0'))"

const refinerNotIgnoredSQL = "NOT EXISTS (SELECT 1 FROM insight_ignores ig WHERE ig.item_id = refiner_items.item_id)"

func normalizeRefinerResolutionFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "4k", "2160", "2160p", "uhd":
		return "4k"
	case "1080", "1080p":
		return "1080p"
	case "720", "720p":
		return "720p"
	case "sd", "other":
		return "other"
	default:
		return ""
	}
}

func normalizeRefinerCodecFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "hevc", "h265", "x265", "265":
		return "hevc"
	case "h264", "avc", "x264", "264":
		return "h264"
	case "av1":
		return "av1"
	case "other":
		return "other"
	default:
		return ""
	}
}

func normalizeRefinerHdrFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "dv", "dovi", "dolby_vision", "dolby":
		return "dolby_vision"
	case "hdr10":
		return "hdr10"
	case "hdr":
		return "hdr"
	case "sdr":
		return "sdr"
	default:
		return ""
	}
}

func refinerResolutionGroup(res string) string {
	v := strings.ToLower(strings.TrimSpace(res))
	switch {
	case v == "", v == "unknown", v == "0x0":
		return "unknown"
	case strings.Contains(v, "2160"), strings.Contains(v, "4k"), strings.Contains(v, "uhd"):
		return "4k"
	case strings.Contains(v, "1080"):
		return "1080p"
	case strings.Contains(v, "720"):
		return "720p"
	default:
		return "other"
	}
}

func refinerCodecGroup(codec string) string {
	v := strings.ToLower(strings.TrimSpace(codec))
	switch {
	case v == "", v == "unknown":
		return ""
	case strings.Contains(v, "hevc"), strings.Contains(v, "265"):
		return "hevc"
	case strings.Contains(v, "264"), strings.Contains(v, "avc"):
		return "h264"
	case strings.Contains(v, "av1"):
		return "av1"
	default:
		return "other"
	}
}

func refinerHdrGroup(hasHDR, hasDoVi bool) string {
	if hasDoVi {
		return "dolby_vision"
	}
	if hasHDR {
		return "hdr10"
	}
	return "sdr"
}

func refinerItemIsAnomaly(it RefinerItem) bool {
	res := strings.ToLower(strings.TrimSpace(it.Resolution))
	return res == "" || res == "unknown" || res == "0x0"
}

// ListRefinerScanItems returns the filtered/paginated rows for the quality-wash page.
func (s *Store) ListRefinerScanItems(ctx context.Context, q RefinerScanQuery) ([]RefinerItem, int, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, 0, err
	}
	limit := clampLimit(q.Limit, 30, maxPageLimit)
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	minScore := q.MinScore
	if minScore < 0 {
		minScore = 0
	}
	maxScore := q.MaxScore
	if maxScore <= 0 {
		maxScore = 100
	}

	q.Resolution = normalizeRefinerResolutionFilter(q.Resolution)
	q.VideoCodec = normalizeRefinerCodecFilter(q.VideoCodec)
	q.VideoRange = normalizeRefinerHdrFilter(q.VideoRange)

	excludedTokens := normalizeExcludedTokens(q.ExcludedLibraries)

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		searchLower := strings.ToLower(strings.TrimSpace(q.Search))
		matched := make([]RefinerItem, 0)
		for _, it := range s.memRefinerItems {
			if _, ignored := s.memIgnores[it.ItemID]; ignored {
				continue
			}
			if refinerItemExcluded(it, excludedTokens) {
				continue
			}
			if it.Score < minScore || it.Score > maxScore {
				continue
			}
			if q.Resolution != "" && refinerResolutionGroup(it.Resolution) != q.Resolution {
				continue
			}
			if q.VideoCodec != "" && refinerCodecGroup(it.VideoCodec) != q.VideoCodec {
				continue
			}
			if q.VideoRange != "" {
				group := refinerHdrGroup(it.HasHDR, it.HasDoVi)
				if q.VideoRange == "hdr" {
					if group != "hdr10" && group != "dolby_vision" {
						continue
					}
				} else if group != q.VideoRange {
					continue
				}
			}
			if q.Anomaly == "yes" && !refinerItemIsAnomaly(it) {
				continue
			}
			if q.Anomaly == "no" && refinerItemIsAnomaly(it) {
				continue
			}
			if searchLower != "" && !strings.Contains(strings.ToLower(it.Title), searchLower) && !strings.Contains(strings.ToLower(it.FilePath), searchLower) {
				continue
			}
			matched = append(matched, it)
		}
		sort.Slice(matched, func(i, j int) bool {
			ai := refinerItemIsAnomaly(matched[i])
			aj := refinerItemIsAnomaly(matched[j])
			if ai != aj {
				return !ai
			}
			if matched[i].Score != matched[j].Score {
				if q.SortDesc {
					return matched[i].Score > matched[j].Score
				}
				return matched[i].Score < matched[j].Score
			}
			if q.SortDesc {
				return matched[i].ItemID > matched[j].ItemID
			}
			return matched[i].ItemID < matched[j].ItemID
		})
		total := len(matched)
		if offset >= total {
			return []RefinerItem{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return matched[offset:end], total, nil
	}

	var where []string
	var args []any
	where = append(where, refinerNotIgnoredSQL)
	if minScore > 0 {
		where = append(where, "score >= ?")
		args = append(args, minScore)
	}
	if maxScore < (1 << 29) {
		where = append(where, "score <= ?")
		args = append(args, maxScore)
	}
	switch q.Resolution {
	case "4k":
		where = append(where, "(LOWER(COALESCE(resolution,'')) LIKE '%2160%' OR LOWER(COALESCE(resolution,'')) LIKE '%4k%' OR LOWER(COALESCE(resolution,'')) LIKE '%uhd%')")
	case "1080p":
		where = append(where, "(LOWER(COALESCE(resolution,'')) NOT LIKE '%2160%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%4k%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%uhd%' AND LOWER(COALESCE(resolution,'')) LIKE '%1080%')")
	case "720p":
		where = append(where, "(LOWER(COALESCE(resolution,'')) NOT LIKE '%2160%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%4k%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%uhd%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%1080%' AND LOWER(COALESCE(resolution,'')) LIKE '%720%')")
	case "other":
		where = append(where, "(LOWER(COALESCE(resolution,'')) NOT LIKE '%2160%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%4k%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%uhd%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%1080%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%720%' AND NOT "+refinerAnomalySQL+")")
	}
	switch q.VideoCodec {
	case "hevc":
		where = append(where, "(LOWER(COALESCE(video_codec,'')) LIKE '%hevc%' OR LOWER(COALESCE(video_codec,'')) LIKE '%265%')")
	case "h264":
		where = append(where, "(LOWER(COALESCE(video_codec,'')) NOT LIKE '%hevc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%265%' AND (LOWER(COALESCE(video_codec,'')) LIKE '%264%' OR LOWER(COALESCE(video_codec,'')) LIKE '%avc%'))")
	case "av1":
		where = append(where, "(LOWER(COALESCE(video_codec,'')) NOT LIKE '%hevc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%265%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%264%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%avc%' AND LOWER(COALESCE(video_codec,'')) LIKE '%av1%')")
	case "other":
		where = append(where, "(TRIM(COALESCE(video_codec,'')) <> '' AND LOWER(TRIM(COALESCE(video_codec,''))) <> 'unknown' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%hevc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%265%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%264%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%avc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%av1%')")
	}
	switch q.VideoRange {
	case "sdr":
		where = append(where, "has_hdr = 0 AND has_dovi = 0")
	case "hdr":
		where = append(where, "(has_hdr = 1 OR has_dovi = 1)")
	case "hdr10":
		where = append(where, "has_hdr = 1 AND has_dovi = 0")
	case "dolby_vision":
		where = append(where, "has_dovi = 1")
	}
	switch q.Anomaly {
	case "yes":
		where = append(where, refinerAnomalySQL)
	case "no":
		where = append(where, "NOT "+refinerAnomalySQL)
	}
	searchTrimmed := strings.TrimSpace(q.Search)
	if searchTrimmed != "" {
		where = append(where, "(title LIKE ? OR file_path LIKE ?)")
		pat := "%" + searchTrimmed + "%"
		args = append(args, pat, pat)
	}
	appendRefinerExclusionSQL(excludedTokens, &where, &args)
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	unfiltered := minScore == 0 && maxScore >= (1<<29) && q.Resolution == "" && q.VideoCodec == "" && q.VideoRange == "" && q.Anomaly == "" && searchTrimmed == ""
	var total int
	if unfiltered {
		summary, err := s.RefinerScanSummaryFiltered(ctx, excludedTokens)
		if err != nil {
			return nil, 0, fmt.Errorf("count refiner_scan_items: %w", err)
		}
		total = summary.TotalCount
	} else {
		countKey := fmt.Sprintf("%d|%d|%s|%s|%s|%s|%s|%s",
			minScore, maxScore, q.Resolution, q.VideoCodec, q.VideoRange, q.Anomaly, searchTrimmed, refinerTokensCacheKey(excludedTokens))
		now := s.nowFn()
		s.refinerCacheMu.RLock()
		gen := s.refinerCacheGen
		cachedEntry, ok := s.refinerCountCache[countKey]
		s.refinerCacheMu.RUnlock()
		if ok && now.Sub(cachedEntry.at) < refinerCacheTTL {
			total = cachedEntry.count
		} else {
			if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM refiner_items`+clause, args...).Scan(&total); err != nil {
				return nil, 0, fmt.Errorf("count refiner_scan_items: %w", err)
			}
			s.refinerCacheMu.Lock()
			if s.refinerCacheGen == gen {
				if s.refinerCountCache == nil || len(s.refinerCountCache) >= 64 {
					s.refinerCountCache = make(map[string]refinerCountCacheEntry)
				}
				s.refinerCountCache[countKey] = refinerCountCacheEntry{count: total, at: s.nowFn()}
			}
			s.refinerCacheMu.Unlock()
		}
	}
	if total == 0 {
		return []RefinerItem{}, 0, nil
	}

	order := "ASC"
	if q.SortDesc {
		order = "DESC"
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT item_id, title, media_type, library_id, library_name, series_id, season_number, episode_count, tmdb_id,
		       file_path, dir_path, is_strm, storage_type, cloud115_file_id, cloud115_cid,
		       resolution, video_codec, audio_codec, bitrate, size_bytes,
		       has_hdr, has_dovi, current_quality, target_quality, score,
		       upgrade_candidate, status, updated_at
		FROM refiner_items`+clause+`
		ORDER BY CASE WHEN `+refinerAnomalySQL+` THEN 1 ELSE 0 END ASC, score `+order+`, item_id `+order+`
		LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query refiner_scan_items: %w", err)
	}
	defer rows.Close()

	out := make([]RefinerItem, 0, limit)
	for rows.Next() {
		var it RefinerItem
		var isSTRM, hdr, dovi, cand int
		if err := rows.Scan(
			&it.ItemID, &it.Title, &it.MediaType, &it.LibraryID, &it.LibraryName, &it.SeriesID, &it.SeasonNumber, &it.EpisodeCount, &it.TMDBID,
			&it.FilePath, &it.DirPath, &isSTRM, &it.StorageType, &it.Cloud115FileID, &it.Cloud115CID,
			&it.Resolution, &it.VideoCodec, &it.AudioCodec, &it.Bitrate, &it.SizeBytes,
			&hdr, &dovi, &it.CurrentQuality, &it.TargetQuality, &it.Score,
			&cand, &it.Status, &it.UpdatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan refiner_scan_item: %w", err)
		}
		it.IsSTRM = isSTRM == 1
		it.HasHDR = hdr == 1
		it.HasDoVi = dovi == 1
		it.UpgradeCandidate = cand == 1
		out = append(out, it)
	}
	return out, total, rows.Err()
}

// RefinerScanSummary aggregates the quality-wash stat cards over the whole index.
func (s *Store) RefinerScanSummary(ctx context.Context) (RefinerScanSummary, error) {
	return s.RefinerScanSummaryFiltered(ctx, nil)
}

// RefinerScanSummaryFiltered aggregates stat cards and the unified quality matrix
// while excluding configured libraries and ignored items.
func (s *Store) RefinerScanSummaryFiltered(ctx context.Context, excluded []string) (RefinerScanSummary, error) {
	out := RefinerScanSummary{
		ResolutionDist: map[string]int{},
		CodecDist:      map[string]int{},
		HdrDist:        map[string]int{},
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return out, err
	}
	excludedTokens := normalizeExcludedTokens(excluded)
	cacheKey := refinerTokensCacheKey(excludedTokens)
	now := s.nowFn()
	s.refinerCacheMu.RLock()
	gen := s.refinerCacheGen
	cachedEntry, ok := s.refinerSummaryCache[cacheKey]
	s.refinerCacheMu.RUnlock()
	if ok && now.Sub(cachedEntry.at) < refinerCacheTTL {
		return cloneRefinerSummary(cachedEntry.summary), nil
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		out.IgnoredCount = len(s.memIgnores)
		for _, it := range s.memRefinerItems {
			if _, ignored := s.memIgnores[it.ItemID]; ignored {
				continue
			}
			if refinerItemExcluded(it, excludedTokens) {
				continue
			}
			out.TotalCount++
			switch refinerResolutionGroup(it.Resolution) {
			case "4k":
				out.Res4K++
			case "1080p":
				out.Res1080P++
			case "720p":
				out.Res720P++
			case "other":
				out.ResOther++
			case "unknown":
				out.AnomalyCount++
			}
			switch refinerCodecGroup(it.VideoCodec) {
			case "hevc":
				out.CodecHEVC++
			case "h264":
				out.CodecH264++
			case "av1":
				out.CodecAV1++
			case "other":
				out.CodecOther++
			}
			switch refinerHdrGroup(it.HasHDR, it.HasDoVi) {
			case "dolby_vision":
				out.HdrDV++
			case "hdr10":
				out.HdrHDR10++
			default:
				out.HdrSDR++
			}
		}
		s.memMu.RUnlock()
		out.Total = out.TotalCount
		out.ResolutionDist["4k"] = out.Res4K
		out.ResolutionDist["1080p"] = out.Res1080P
		out.ResolutionDist["720p"] = out.Res720P
		out.ResolutionDist["other"] = out.ResOther
		out.CodecDist["hevc"] = out.CodecHEVC
		out.CodecDist["h264"] = out.CodecH264
		out.CodecDist["avc"] = out.CodecH264
		out.CodecDist["av1"] = out.CodecAV1
		out.CodecDist["other"] = out.CodecOther
		out.HdrDist["dolby_vision"] = out.HdrDV
		out.HdrDist["hdr10"] = out.HdrHDR10
		out.HdrDist["hdr"] = out.HdrDV + out.HdrHDR10
		out.HdrDist["sdr"] = out.HdrSDR
		s.refinerCacheMu.Lock()
		if s.refinerCacheGen == gen {
			if s.refinerSummaryCache == nil || len(s.refinerSummaryCache) >= 32 {
				s.refinerSummaryCache = make(map[string]refinerSummaryCacheEntry)
			}
			s.refinerSummaryCache[cacheKey] = refinerSummaryCacheEntry{summary: cloneRefinerSummary(out), at: s.nowFn()}
		}
		s.refinerCacheMu.Unlock()
		return out, nil
	}

	var where []string
	var args []any
	where = append(where, refinerNotIgnoredSQL)
	appendRefinerExclusionSQL(excludedTokens, &where, &args)
	clause := " WHERE " + strings.Join(where, " AND ")

	var total, c4k, c1080, c720, chevc, ch264, cav1, ccodecOther, csdr, chdr10, cdv, canomaly int
	err := s.reader.QueryRowContext(ctx, `
		SELECT COUNT(1),
		       COALESCE(SUM(CASE WHEN LOWER(COALESCE(resolution,'')) LIKE '%2160%' OR LOWER(COALESCE(resolution,'')) LIKE '%4k%' OR LOWER(COALESCE(resolution,'')) LIKE '%uhd%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN LOWER(COALESCE(resolution,'')) NOT LIKE '%2160%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%4k%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%uhd%' AND LOWER(COALESCE(resolution,'')) LIKE '%1080%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN LOWER(COALESCE(resolution,'')) NOT LIKE '%2160%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%4k%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%uhd%' AND LOWER(COALESCE(resolution,'')) NOT LIKE '%1080%' AND LOWER(COALESCE(resolution,'')) LIKE '%720%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN LOWER(COALESCE(video_codec,'')) LIKE '%hevc%' OR LOWER(COALESCE(video_codec,'')) LIKE '%265%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN LOWER(COALESCE(video_codec,'')) NOT LIKE '%hevc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%265%' AND (LOWER(COALESCE(video_codec,'')) LIKE '%264%' OR LOWER(COALESCE(video_codec,'')) LIKE '%avc%') THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN LOWER(COALESCE(video_codec,'')) NOT LIKE '%hevc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%265%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%264%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%avc%' AND LOWER(COALESCE(video_codec,'')) LIKE '%av1%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN TRIM(COALESCE(video_codec,'')) <> '' AND LOWER(TRIM(COALESCE(video_codec,''))) <> 'unknown' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%hevc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%265%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%264%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%avc%' AND LOWER(COALESCE(video_codec,'')) NOT LIKE '%av1%' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN has_hdr = 0 AND has_dovi = 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN has_hdr = 1 AND has_dovi = 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN has_dovi = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN `+refinerAnomalySQL+` THEN 1 ELSE 0 END), 0)
		FROM refiner_items`+clause, args...).Scan(
		&total, &c4k, &c1080, &c720,
		&chevc, &ch264, &cav1, &ccodecOther,
		&csdr, &chdr10, &cdv, &canomaly,
	)
	if err != nil {
		return out, fmt.Errorf("summarise refiner_items: %w", err)
	}
	var ignoredCount int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM insight_ignores`).Scan(&ignoredCount); err != nil {
		return out, fmt.Errorf("count insight_ignores: %w", err)
	}
	cother := total - c4k - c1080 - c720 - canomaly
	if cother < 0 {
		cother = 0
	}

	out.Total = total
	out.TotalCount = total
	out.Res4K = c4k
	out.Res1080P = c1080
	out.Res720P = c720
	out.ResOther = cother
	out.HdrDV = cdv
	out.HdrHDR10 = chdr10
	out.HdrSDR = csdr
	out.CodecHEVC = chevc
	out.CodecH264 = ch264
	out.CodecAV1 = cav1
	out.CodecOther = ccodecOther
	out.AnomalyCount = canomaly
	out.IgnoredCount = ignoredCount

	out.ResolutionDist["4k"] = c4k
	out.ResolutionDist["1080p"] = c1080
	out.ResolutionDist["720p"] = c720
	out.ResolutionDist["other"] = cother
	out.CodecDist["hevc"] = chevc
	out.CodecDist["h264"] = ch264
	out.CodecDist["avc"] = ch264
	out.CodecDist["av1"] = cav1
	out.CodecDist["other"] = ccodecOther
	out.HdrDist["dolby_vision"] = cdv
	out.HdrDist["hdr10"] = chdr10
	out.HdrDist["hdr"] = cdv + chdr10
	out.HdrDist["sdr"] = csdr

	s.refinerCacheMu.Lock()
	if s.refinerCacheGen == gen {
		if s.refinerSummaryCache == nil || len(s.refinerSummaryCache) >= 32 {
			s.refinerSummaryCache = make(map[string]refinerSummaryCacheEntry)
		}
		s.refinerSummaryCache[cacheKey] = refinerSummaryCacheEntry{summary: cloneRefinerSummary(out), at: s.nowFn()}
	}
	s.refinerCacheMu.Unlock()
	return out, nil
}

// ListRefinerIgnores returns all muted/ignored entries from insight_ignores enriched with refiner_items metadata.
func (s *Store) ListRefinerIgnores(ctx context.Context) ([]RefinerIgnoreItem, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]RefinerIgnoreItem, 0, len(s.memIgnores))
		for _, ig := range s.memIgnores {
			if it, ok := s.memRefinerItems[ig.ItemID]; ok {
				if ig.ItemName == "" {
					ig.ItemName = it.Title
				}
				ig.MediaType = it.MediaType
				ig.Resolution = it.Resolution
				ig.VideoCodec = it.VideoCodec
				ig.LibraryName = it.LibraryName
				ig.SeasonNumber = it.SeasonNumber
				ig.Score = it.Score
			}
			out = append(out, ig)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].IgnoredAt != out[j].IgnoredAt {
				return out[i].IgnoredAt > out[j].IgnoredAt
			}
			return out[i].ItemID < out[j].ItemID
		})
		return out, nil
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT ig.item_id,
		       CASE WHEN TRIM(COALESCE(ig.item_name,'')) <> '' THEN ig.item_name ELSE COALESCE(ri.title,'') END,
		       COALESCE(ig.ignored_at,''),
		       COALESCE(ri.media_type,''),
		       COALESCE(ri.resolution,''),
		       COALESCE(ri.video_codec,''),
		       COALESCE(ri.library_name,''),
		       COALESCE(ri.season_number,0),
		       COALESCE(ri.score,0)
		FROM insight_ignores ig
		LEFT JOIN refiner_items ri ON ri.item_id = ig.item_id
		ORDER BY ig.ignored_at DESC, ig.item_id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query insight_ignores: %w", err)
	}
	defer rows.Close()

	out := make([]RefinerIgnoreItem, 0)
	for rows.Next() {
		var it RefinerIgnoreItem
		if err := rows.Scan(
			&it.ItemID, &it.ItemName, &it.IgnoredAt,
			&it.MediaType, &it.Resolution, &it.VideoCodec,
			&it.LibraryName, &it.SeasonNumber, &it.Score,
		); err != nil {
			return nil, fmt.Errorf("scan insight_ignore: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// IgnoreRefinerItems inserts or replaces entries in insight_ignores and immediately invalidates the refiner cache.
func (s *Store) IgnoreRefinerItems(ctx context.Context, items []RefinerIgnoreItem) (int, int, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, 0, err
	}
	ts := s.nowFn().UTC().Format(time.RFC3339)
	valid := make([]RefinerIgnoreItem, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		id := strings.TrimSpace(it.ItemID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		valid = append(valid, RefinerIgnoreItem{
			ItemID:    id,
			ItemName:  strings.TrimSpace(it.ItemName),
			IgnoredAt: ts,
		})
	}
	if len(valid) == 0 {
		cnt, err := s.CountRefinerIgnores(ctx)
		return 0, cnt, err
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		for _, it := range valid {
			if it.ItemName == "" {
				if existing, ok := s.memRefinerItems[it.ItemID]; ok {
					it.ItemName = existing.Title
				}
			}
			s.memIgnores[it.ItemID] = it
		}
		total := len(s.memIgnores)
		s.memMu.Unlock()
		s.invalidateRefinerCache()
		return len(valid), total, nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("begin ignore refiner items: %w", err)
	}
	defer tx.Rollback()

	for _, it := range valid {
		name := it.ItemName
		if name == "" {
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(title,'') FROM refiner_items WHERE item_id = ?`, it.ItemID).Scan(&name)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO insight_ignores (item_id, item_name, ignored_at) VALUES (?, ?, ?)`, it.ItemID, name, it.IgnoredAt); err != nil {
			return 0, 0, fmt.Errorf("upsert insight_ignore %s: %w", it.ItemID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	s.invalidateRefinerCache()
	total, _ := s.CountRefinerIgnores(ctx)
	return len(valid), total, nil
}

// UnignoreRefinerItems removes entries from insight_ignores and immediately invalidates the refiner cache.
func (s *Store) UnignoreRefinerItems(ctx context.Context, itemIDs []string) (int, int, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, 0, err
	}
	clean := make([]string, 0, len(itemIDs))
	seen := make(map[string]struct{}, len(itemIDs))
	for _, id := range itemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		cnt, err := s.CountRefinerIgnores(ctx)
		return 0, cnt, err
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		deleted := 0
		for _, id := range clean {
			if _, ok := s.memIgnores[id]; ok {
				delete(s.memIgnores, id)
				deleted++
			}
		}
		total := len(s.memIgnores)
		s.memMu.Unlock()
		s.invalidateRefinerCache()
		return deleted, total, nil
	}

	const maxSQLiteBatch = 500
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("begin delete insight_ignores: %w", err)
	}
	defer tx.Rollback()

	var totalDeleted int64
	for start := 0; start < len(clean); start += maxSQLiteBatch {
		end := start + maxSQLiteBatch
		if end > len(clean) {
			end = len(clean)
		}
		chunk := clean[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM insight_ignores WHERE item_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return 0, 0, fmt.Errorf("delete insight_ignores: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			totalDeleted += n
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit delete insight_ignores: %w", err)
	}
	s.invalidateRefinerCache()
	total, _ := s.CountRefinerIgnores(ctx)
	return int(totalDeleted), total, nil
}

// CountRefinerIgnores returns the number of ignored entries in insight_ignores.
func (s *Store) CountRefinerIgnores(ctx context.Context) (int, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		return len(s.memIgnores), nil
	}
	var count int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM insight_ignores`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count insight_ignores: %w", err)
	}
	return count, nil
}

func (s *Store) ListRefinerItems(ctx context.Context, f RefinerItemFilter) ([]RefinerItem, int, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, 0, err
	}
	limit := clampLimit(f.Limit, defaultPageLimit, maxPageLimit)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		searchLower := strings.ToLower(strings.TrimSpace(f.Search))
		var out []RefinerItem
		for _, it := range s.memRefinerItems {
			if _, ignored := s.memIgnores[it.ItemID]; ignored {
				continue
			}
			if f.UpgradeOnly && !it.UpgradeCandidate {
				continue
			}
			if f.MediaType != "" && !strings.EqualFold(it.MediaType, f.MediaType) {
				continue
			}
			if f.LibraryName != "" && !strings.EqualFold(it.LibraryName, f.LibraryName) {
				continue
			}
			if f.StorageType != "" && it.StorageType != f.StorageType {
				continue
			}
			if searchLower != "" && !strings.Contains(strings.ToLower(it.Title), searchLower) && !strings.Contains(strings.ToLower(it.FilePath), searchLower) {
				continue
			}
			out = append(out, it)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Score != out[j].Score {
				return out[i].Score < out[j].Score
			}
			return out[i].ItemID < out[j].ItemID
		})
		total := len(out)
		if offset >= total {
			return []RefinerItem{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return out[offset:end], total, nil
	}

	where := []string{refinerNotIgnoredSQL}
	var args []any
	if f.UpgradeOnly {
		where = append(where, `upgrade_candidate = 1`)
	}
	if v := strings.TrimSpace(f.MediaType); v != "" {
		where = append(where, `LOWER(media_type) = LOWER(?)`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.LibraryName); v != "" {
		where = append(where, `library_name = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.StorageType); v != "" {
		where = append(where, `storage_type = ?`)
		args = append(args, v)
	}
	if q := strings.TrimSpace(f.Search); q != "" {
		where = append(where, `(title LIKE ? OR file_path LIKE ?)`)
		pat := "%" + q + "%"
		args = append(args, pat, pat)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM refiner_items`+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count refiner_items: %w", err)
	}
	if total == 0 {
		return []RefinerItem{}, 0, nil
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT item_id, title, media_type, library_id, library_name, series_id, season_number, episode_count, tmdb_id,
		       file_path, dir_path, is_strm, storage_type, cloud115_file_id, cloud115_cid,
		       resolution, video_codec, audio_codec, bitrate, size_bytes,
		       has_hdr, has_dovi, current_quality, target_quality, score,
		       upgrade_candidate, status, updated_at
		FROM refiner_items`+clause+`
		ORDER BY score ASC, item_id ASC
		LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query refiner_items: %w", err)
	}
	defer rows.Close()

	out := make([]RefinerItem, 0, limit)
	for rows.Next() {
		var it RefinerItem
		var isSTRM, hdr, dovi, cand int
		if err := rows.Scan(
			&it.ItemID, &it.Title, &it.MediaType, &it.LibraryID, &it.LibraryName, &it.SeriesID, &it.SeasonNumber, &it.EpisodeCount, &it.TMDBID,
			&it.FilePath, &it.DirPath, &isSTRM, &it.StorageType, &it.Cloud115FileID, &it.Cloud115CID,
			&it.Resolution, &it.VideoCodec, &it.AudioCodec, &it.Bitrate, &it.SizeBytes,
			&hdr, &dovi, &it.CurrentQuality, &it.TargetQuality, &it.Score,
			&cand, &it.Status, &it.UpdatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan refiner_item: %w", err)
		}
		it.IsSTRM = isSTRM == 1
		it.HasHDR = hdr == 1
		it.HasDoVi = dovi == 1
		it.UpgradeCandidate = cand == 1
		out = append(out, it)
	}
	return out, total, rows.Err()
}

func (s *Store) SaveRefinerPlan(ctx context.Context, p RefinerPlan) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if p.CreatedAt == "" {
		p.CreatedAt = nowStr
	}
	p.UpdatedAt = nowStr

	if !s.hasSQL() {
		s.memMu.Lock()
		s.memRefinerPlans[p.ID] = p
		s.memMu.Unlock()
		return nil
	}

	candBytes := []byte("{}")
	if p.Candidate != nil {
		candBytes, _ = json.Marshal(p.Candidate)
	}
	stepsBytes, _ := json.Marshal(p.Steps)
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO refiner_plans (
			id, item_id, title, current_quality, target_quality,
			source_path, target_path, is_strm, storage_type,
			cloud115_file_id, cloud115_cid, status, candidate_json,
			steps_json, last_error, created_at, updated_at, executed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			current_quality = excluded.current_quality,
			target_quality = excluded.target_quality,
			source_path = excluded.source_path,
			target_path = excluded.target_path,
			is_strm = excluded.is_strm,
			storage_type = excluded.storage_type,
			cloud115_file_id = excluded.cloud115_file_id,
			cloud115_cid = excluded.cloud115_cid,
			status = excluded.status,
			candidate_json = excluded.candidate_json,
			steps_json = excluded.steps_json,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at,
			executed_at = excluded.executed_at
	`, p.ID, p.ItemID, p.Title, p.CurrentQuality, p.TargetQuality,
		p.SourcePath, p.TargetPath, boolToInt(p.IsSTRM), p.StorageType,
		p.Cloud115FileID, p.Cloud115CID, string(p.Status), string(candBytes),
		string(stepsBytes), p.LastError, p.CreatedAt, p.UpdatedAt, p.ExecutedAt)
	if err != nil {
		return fmt.Errorf("upsert refiner_plan: %w", err)
	}
	return nil
}

func (s *Store) GetRefinerPlan(ctx context.Context, id string) (RefinerPlan, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return RefinerPlan{}, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		p, ok := s.memRefinerPlans[id]
		if !ok {
			return RefinerPlan{}, ErrNotFound
		}
		return p, nil
	}

	var p RefinerPlan
	var isSTRM int
	var statusStr, candJSON, stepsJSON string
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, item_id, title, current_quality, target_quality,
		       source_path, target_path, is_strm, storage_type,
		       cloud115_file_id, cloud115_cid, status, candidate_json,
		       steps_json, last_error, created_at, updated_at, executed_at
		FROM refiner_plans WHERE id = ?
	`, id).Scan(
		&p.ID, &p.ItemID, &p.Title, &p.CurrentQuality, &p.TargetQuality,
		&p.SourcePath, &p.TargetPath, &isSTRM, &p.StorageType,
		&p.Cloud115FileID, &p.Cloud115CID, &statusStr, &candJSON,
		&stepsJSON, &p.LastError, &p.CreatedAt, &p.UpdatedAt, &p.ExecutedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RefinerPlan{}, ErrNotFound
	}
	if err != nil {
		return RefinerPlan{}, fmt.Errorf("query refiner_plan: %w", err)
	}
	p.IsSTRM = isSTRM == 1
	p.Status = RefinerPlanStatus(statusStr)
	if candJSON != "" && candJSON != "{}" && candJSON != "null" {
		var c RefinerCandidate
		if json.Unmarshal([]byte(candJSON), &c) == nil && (c.Title != "" || c.Source != "" || c.FilePath != "" || c.Cloud115FileID != "") {
			p.Candidate = &c
		}
	}
	_ = json.Unmarshal([]byte(stepsJSON), &p.Steps)
	if p.Steps == nil {
		p.Steps = []string{}
	}
	return p, nil
}

func (s *Store) ListRefinerPlans(ctx context.Context, f RefinerPlanFilter) ([]RefinerPlan, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	limit := clampLimit(f.Limit, defaultPageLimit, maxPageLimit)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		var out []RefinerPlan
		for _, p := range s.memRefinerPlans {
			if f.ItemID != "" && p.ItemID != f.ItemID {
				continue
			}
			if f.Status != "" && p.Status != f.Status {
				continue
			}
			out = append(out, p)
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].UpdatedAt > out[j].UpdatedAt
		})
		if offset >= len(out) {
			return []RefinerPlan{}, nil
		}
		end := offset + limit
		if end > len(out) {
			end = len(out)
		}
		return out[offset:end], nil
	}

	var where []string
	var args []any
	if v := strings.TrimSpace(f.ItemID); v != "" {
		where = append(where, `item_id = ?`)
		args = append(args, v)
	}
	if f.Status != "" {
		where = append(where, `status = ?`)
		args = append(args, string(f.Status))
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit, offset)

	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, item_id, title, current_quality, target_quality,
		       source_path, target_path, is_strm, storage_type,
		       cloud115_file_id, cloud115_cid, status, candidate_json,
		       steps_json, last_error, created_at, updated_at, executed_at
		FROM refiner_plans`+clause+`
		ORDER BY updated_at DESC
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("query refiner_plans: %w", err)
	}
	defer rows.Close()

	out := make([]RefinerPlan, 0)
	for rows.Next() {
		var p RefinerPlan
		var isSTRM int
		var statusStr, candJSON, stepsJSON string
		if err := rows.Scan(
			&p.ID, &p.ItemID, &p.Title, &p.CurrentQuality, &p.TargetQuality,
			&p.SourcePath, &p.TargetPath, &isSTRM, &p.StorageType,
			&p.Cloud115FileID, &p.Cloud115CID, &statusStr, &candJSON,
			&stepsJSON, &p.LastError, &p.CreatedAt, &p.UpdatedAt, &p.ExecutedAt,
		); err != nil {
			return nil, fmt.Errorf("scan refiner_plan: %w", err)
		}
		p.IsSTRM = isSTRM == 1
		p.Status = RefinerPlanStatus(statusStr)
		if candJSON != "" && candJSON != "{}" && candJSON != "null" {
			var c RefinerCandidate
			if json.Unmarshal([]byte(candJSON), &c) == nil && (c.Title != "" || c.Source != "" || c.FilePath != "" || c.Cloud115FileID != "") {
				p.Candidate = &c
			}
		}
		_ = json.Unmarshal([]byte(stepsJSON), &p.Steps)
		if p.Steps == nil {
			p.Steps = []string{}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) AppendRefinerHistory(ctx context.Context, entry RefinerHistoryEntry) (int64, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if entry.CreatedAt == "" {
		entry.CreatedAt = nowStr
	}
	if entry.DetailsJSON == "" {
		entry.DetailsJSON = "{}"
	}
	if !s.hasSQL() {
		s.memMu.Lock()
		s.memHistNextID++
		entry.ID = s.memHistNextID
		s.memRefinerHist = append(s.memRefinerHist, entry)
		s.memMu.Unlock()
		return entry.ID, nil
	}

	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO refiner_history (
			plan_id, item_id, title, action, status, dry_run, message, details_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, entry.PlanID, entry.ItemID, entry.Title, entry.Action, entry.Status,
		boolToInt(entry.DryRun), entry.Message, entry.DetailsJSON, entry.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("insert refiner_history: %w", err)
	}
	id, _ := res.LastInsertId()
	return id, nil
}

func (s *Store) ListRefinerHistory(ctx context.Context, f RefinerHistoryFilter) ([]RefinerHistoryEntry, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	limit := clampLimit(f.Limit, defaultPageLimit, maxPageLimit)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		var filtered []RefinerHistoryEntry
		for i := len(s.memRefinerHist) - 1; i >= 0; i-- {
			h := s.memRefinerHist[i]
			if f.PlanID != "" && h.PlanID != f.PlanID {
				continue
			}
			if f.ItemID != "" && h.ItemID != f.ItemID {
				continue
			}
			filtered = append(filtered, h)
		}
		if offset >= len(filtered) {
			return []RefinerHistoryEntry{}, nil
		}
		end := offset + limit
		if end > len(filtered) {
			end = len(filtered)
		}
		return filtered[offset:end], nil
	}

	var where []string
	var args []any
	if v := strings.TrimSpace(f.PlanID); v != "" {
		where = append(where, `plan_id = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.ItemID); v != "" {
		where = append(where, `item_id = ?`)
		args = append(args, v)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit, offset)

	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, plan_id, item_id, title, action, status, dry_run, message, details_json, created_at
		FROM refiner_history`+clause+`
		ORDER BY id DESC
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("query refiner_history: %w", err)
	}
	defer rows.Close()

	out := make([]RefinerHistoryEntry, 0)
	for rows.Next() {
		var h RefinerHistoryEntry
		var dryRunInt int
		if err := rows.Scan(
			&h.ID, &h.PlanID, &h.ItemID, &h.Title, &h.Action, &h.Status,
			&dryRunInt, &h.Message, &h.DetailsJSON, &h.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan refiner_history: %w", err)
		}
		h.DryRun = dryRunInt == 1
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) RefinerStats(ctx context.Context) (itemsIndexed, upgradeCandidates int, plansByStatus map[string]int, historyCount int, err error) {
	plansByStatus = map[string]int{}
	if err = s.EnsureSchema(ctx); err != nil {
		return
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		itemsIndexed = len(s.memRefinerItems)
		for _, it := range s.memRefinerItems {
			if it.UpgradeCandidate {
				upgradeCandidates++
			}
		}
		for _, p := range s.memRefinerPlans {
			plansByStatus[string(p.Status)]++
		}
		historyCount = len(s.memRefinerHist)
		return
	}

	_ = s.reader.QueryRowContext(ctx, `SELECT COUNT(1), COALESCE(SUM(CASE WHEN upgrade_candidate = 1 THEN 1 ELSE 0 END), 0) FROM refiner_items`).Scan(&itemsIndexed, &upgradeCandidates)
	rows, qErr := s.reader.QueryContext(ctx, `SELECT status, COUNT(1) FROM refiner_plans GROUP BY status`)
	if qErr == nil {
		for rows.Next() {
			var st string
			var cnt int
			if rows.Scan(&st, &cnt) == nil {
				plansByStatus[st] = cnt
			}
		}
		_ = rows.Close()
	}
	_ = s.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM refiner_history`).Scan(&historyCount)
	return
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func parsePositiveInt(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
