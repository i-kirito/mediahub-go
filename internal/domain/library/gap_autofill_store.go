package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type gapSubscriptionKey struct{ tmdbID, season int }

func isGapSeasonOwned(owned map[gapSubscriptionKey]bool, tmdbID, season int) bool {
	if len(owned) == 0 || tmdbID <= 0 {
		return false
	}
	return owned[gapSubscriptionKey{tmdbID, season}] || owned[gapSubscriptionKey{tmdbID, 0}]
}

// GapSeriesMetadata holds server-authoritative metadata resolved for a gap series.
type GapSeriesMetadata struct {
	SeriesID       string `json:"series_id"`
	Title          string `json:"title"`
	OriginalTitle  string `json:"original_title"`
	TMDBID         int64  `json:"tmdb_id"`
	Year           int    `json:"year"`
	Season         int    `json:"season"`
	MissingSeasons []int  `json:"missing_seasons,omitempty"`
	TotalEpisodes  int    `json:"total_episodes"`
}

// ResolveGapSeriesMetadata resolves authoritative metadata for a series strictly
// from the active gap mode (fbz_native vs self_scan) using the same filtered
// active gap set as /api/gaps (excluding gap_records status IN (1,2) and
// gap_perfect_series).
func (s *Service) ResolveGapSeriesMetadata(ctx context.Context, seriesID string, requestedSeason int) (*GapSeriesMetadata, error) {
	seriesID = strings.TrimSpace(seriesID)
	if !safeGapIDRe.MatchString(seriesID) {
		return nil, ErrInvalidArgument
	}
	meta := &GapSeriesMetadata{SeriesID: seriesID}
	var activeRows []GapRecord

	if s.nativeGaps(ctx) {
		fbzRows, _, _, err := s.fbzGaps(ctx, false)
		if err != nil {
			return nil, err
		}
		for _, rec := range fbzRows {
			if rec.SeriesID == seriesID && rec.Status == 0 && rec.SeasonNumber >= 0 && rec.EpisodeNumber > 0 {
				activeRows = append(activeRows, rec)
			}
		}
	} else {
		var raw []GapRecord
		if s.dbReader != nil {
			rows, err := s.dbReader.QueryContext(ctx, `SELECT COALESCE(series_id, ''), COALESCE(series_name, ''), COALESCE(tmdb_id, ''), season_number, episode_number, status
				FROM gap_records WHERE series_id = ? AND status = 0 AND season_number >= 0 AND episode_number > 0
				ORDER BY season_number ASC, episode_number ASC`, seriesID)
			if err == nil {
				defer rows.Close()
				for rows.Next() {
					var rec GapRecord
					if scanErr := rows.Scan(&rec.SeriesID, &rec.SeriesName, &rec.TMDBID, &rec.SeasonNumber, &rec.EpisodeNumber, &rec.Status); scanErr == nil {
						raw = append(raw, rec)
					}
				}
			}
		}
		if len(raw) == 0 {
			for _, item := range s.loadLegacyGapCacheResults(ctx) {
				sid, _ := item["series_id"].(string)
				if strings.TrimSpace(sid) != seriesID {
					continue
				}
				sname, _ := item["series_name"].(string)
				tmdbStr, _ := item["tmdb_id"].(string)
				gaps, _ := item["gaps"].([]any)
				for _, gRaw := range gaps {
					gm, _ := gRaw.(map[string]any)
					if gm == nil {
						continue
					}
					st, _ := gm["status"].(float64)
					sn, _ := gm["season"].(float64)
					ep, _ := gm["episode"].(float64)
					if int(st) != 0 || int(sn) < 0 || int(ep) <= 0 {
						continue
					}
					raw = append(raw, GapRecord{
						SeriesID:      seriesID,
						SeriesName:    strings.TrimSpace(sname),
						TMDBID:        strings.TrimSpace(tmdbStr),
						SeasonNumber:  int(sn),
						EpisodeNumber: int(ep),
						Status:        0,
					})
				}
			}
		}
		filtered := s.filterFBZIgnored(ctx, raw)
		if s.dbReader != nil && len(filtered) > 0 {
			states, stErr := s.gapAutoFillStates(ctx)
			if stErr != nil {
				return nil, stErr
			}
			filtered = slices.DeleteFunc(filtered, func(r GapRecord) bool { return states[episodeKey(r)].status == gapCompleted })
		}
		activeRows = filtered
	}

	if len(activeRows) == 0 {
		return nil, ErrNotFound
	}

	seenSeasons := make(map[int]struct{})
	for _, rec := range activeRows {
		if meta.Title == "" && strings.TrimSpace(rec.SeriesName) != "" {
			meta.Title = strings.TrimSpace(rec.SeriesName)
		}
		if meta.TMDBID == 0 {
			if id, _ := strconv.ParseInt(strings.TrimSpace(rec.TMDBID), 10, 64); id > 0 {
				meta.TMDBID = id
			}
		}
		if rec.Status == 0 && rec.SeasonNumber > 0 && rec.EpisodeNumber > 0 {
			if _, ok := seenSeasons[rec.SeasonNumber]; !ok {
				seenSeasons[rec.SeasonNumber] = struct{}{}
				meta.MissingSeasons = append(meta.MissingSeasons, rec.SeasonNumber)
			}
		}
	}
	slices.Sort(meta.MissingSeasons)
	if requestedSeason > 0 && slices.Contains(meta.MissingSeasons, requestedSeason) {
		meta.Season = requestedSeason
	} else if len(meta.MissingSeasons) > 0 {
		meta.Season = meta.MissingSeasons[0]
	}

	if s.emby != nil {
		detailCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		item, err := s.emby.GetItemDetail(detailCtx, seriesID)
		cancel()
		if err == nil && item != nil {
			if strings.TrimSpace(item.Name) != "" {
				meta.Title = strings.TrimSpace(item.Name)
			}
			if item.ProductionYear > 0 {
				meta.Year = item.ProductionYear
			}
			if tmdbID := extractTMDBID(item.ProviderIDs); tmdbID > 0 {
				meta.TMDBID = int64(tmdbID)
			}
			if strings.TrimSpace(item.OriginalTitle) != "" {
				meta.OriginalTitle = strings.TrimSpace(item.OriginalTitle)
			}
		}
	}

	if meta.TMDBID == 0 && s.nativeGaps(ctx) {
		if id := s.fbzSeriesTMDBID(ctx, seriesID); id > 0 {
			meta.TMDBID = int64(id)
		}
	}

	return meta, nil
}

// GapOverviewSummary is a lightweight, zero-network summary of open library gaps.
type GapOverviewSummary struct {
	SeriesCount     int
	MissingEpisodes int
}

// CachedGapSummary computes open gap series & episode counts purely from memory/SQLite
// without issuing remote HTTP calls, supporting both fbz_native and self_scan modes.
func (s *Service) CachedGapSummary(ctx context.Context) (GapOverviewSummary, error) {
	if s == nil || s.dbReader == nil {
		return GapOverviewSummary{}, nil
	}
	type gapSeasonKey struct {
		series string
		season int
	}
	blockedSeries := make(map[string]bool)
	blockedSeasons := make(map[gapSeasonKey]bool)
	blockedEpisodes := make(map[gapEpisodeKey]bool)
	if rows, err := s.dbReader.QueryContext(ctx, `SELECT series_id, season_number, episode_number FROM gap_records WHERE status IN (1, 2) AND series_id IS NOT NULL`); err == nil {
		for rows.Next() {
			var sid string
			var sn, ep int
			if rows.Scan(&sid, &sn, &ep) == nil && sid != "" {
				if sn < 0 || ep < 0 {
					blockedSeries[sid] = true
				} else if ep == 0 {
					blockedSeasons[gapSeasonKey{sid, sn}] = true
				} else {
					blockedEpisodes[gapEpisodeKey{sid, sn, ep}] = true
				}
			}
		}
		_ = rows.Close()
	}
	if rows, err := s.dbReader.QueryContext(ctx, `SELECT series_id FROM gap_perfect_series WHERE series_id IS NOT NULL`); err == nil {
		for rows.Next() {
			var sid string
			if rows.Scan(&sid) == nil && sid != "" {
				blockedSeries[sid] = true
			}
		}
		_ = rows.Close()
	}
	if rows, err := s.dbReader.QueryContext(ctx, `SELECT series_id, season_number, episode_number FROM gap_autofill_state WHERE status = 'completed' AND series_id IS NOT NULL`); err == nil {
		for rows.Next() {
			var sid string
			var sn, ep int
			if rows.Scan(&sid, &sn, &ep) == nil && sid != "" {
				blockedEpisodes[gapEpisodeKey{sid, sn, ep}] = true
			}
		}
		_ = rows.Close()
	}

	if s.nativeGaps(ctx) {
		s.fbzCache.mu.Lock()
		cached := slices.Clone(s.fbzCache.rows)
		s.fbzCache.mu.Unlock()
		cached = s.filterFBZExcludedLibraries(ctx, cached)
		seriesSet := make(map[string]struct{})
		episodes := 0
		for _, rec := range cached {
			if rec.Status != 0 || rec.SeasonNumber < 0 || rec.EpisodeNumber <= 0 || rec.SeriesID == "" {
				continue
			}
			if blockedSeries[rec.SeriesID] || blockedSeasons[gapSeasonKey{rec.SeriesID, rec.SeasonNumber}] || blockedEpisodes[episodeKey(rec)] {
				continue
			}
			seriesSet[rec.SeriesID] = struct{}{}
			episodes++
		}
		return GapOverviewSummary{SeriesCount: len(seriesSet), MissingEpisodes: episodes}, nil
	}

	var seriesCount, missingEpisodes int
	err := s.dbReader.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT g.series_id), COUNT(*)
		FROM gap_records g
		WHERE g.status = 0 AND g.season_number >= 0 AND g.episode_number > 0
		  AND NOT EXISTS (
			SELECT 1 FROM gap_records b
			WHERE b.series_id = g.series_id AND b.status IN (1, 2)
			  AND (b.season_number < 0 OR b.episode_number < 0 OR (b.season_number = g.season_number AND b.episode_number = 0))
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM gap_perfect_series p
			WHERE p.series_id = g.series_id
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM gap_autofill_state s
			WHERE s.series_id = g.series_id AND s.season_number = g.season_number
			  AND s.episode_number = g.episode_number AND s.status = 'completed'
		  )
	`).Scan(&seriesCount, &missingEpisodes)
	if err != nil {
		err = s.dbReader.QueryRowContext(ctx, `
			SELECT COUNT(DISTINCT g.series_id), COUNT(*)
			FROM gap_records g
			WHERE g.status = 0 AND g.season_number >= 0 AND g.episode_number > 0
			  AND NOT EXISTS (
				SELECT 1 FROM gap_records b
				WHERE b.series_id = g.series_id AND b.status IN (1, 2)
				  AND (b.season_number < 0 OR b.episode_number < 0 OR (b.season_number = g.season_number AND b.episode_number = 0))
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM gap_perfect_series p
				WHERE p.series_id = g.series_id
			  )
		`).Scan(&seriesCount, &missingEpisodes)
	}
	if err == nil && (seriesCount > 0 || missingEpisodes > 0) {
		return GapOverviewSummary{SeriesCount: seriesCount, MissingEpisodes: missingEpisodes}, nil
	}

	if legacy := s.loadLegacyGapCacheResults(ctx); len(legacy) > 0 {
		seriesSet := make(map[string]struct{})
		episodes := 0
		for _, item := range legacy {
			sid, _ := item["series_id"].(string)
			if sid == "" || blockedSeries[sid] {
				continue
			}
			gaps, _ := item["gaps"].([]any)
			count := 0
			for _, raw := range gaps {
				gm, _ := raw.(map[string]any)
				if gm == nil {
					continue
				}
				st, _ := gm["status"].(float64)
				sn, _ := gm["season"].(float64)
				ep, _ := gm["episode"].(float64)
				if int(st) != 0 || int(sn) < 0 || int(ep) <= 0 {
					continue
				}
				if blockedSeasons[gapSeasonKey{sid, int(sn)}] || blockedEpisodes[gapEpisodeKey{sid, int(sn), int(ep)}] {
					continue
				}
				count++
			}
			if count > 0 {
				seriesSet[sid] = struct{}{}
				episodes += count
			}
		}
		return GapOverviewSummary{SeriesCount: len(seriesSet), MissingEpisodes: episodes}, nil
	}
	return GapOverviewSummary{}, nil
}

func gapRowsTMDBID(rows []GapRecord) int {
	for _, row := range rows {
		if id, _ := strconv.Atoi(strings.TrimSpace(row.TMDBID)); id > 0 {
			return id
		}
	}
	return 0
}

func (s *Service) activeGapSubscriptions(ctx context.Context) (map[gapSubscriptionKey]bool, error) {
	if s.gapPipeline() == nil {
		return nil, nil
	}
	var hasLifecycle int
	_ = s.dbReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_schema WHERE type = 'table' AND name = 'subscription_lifecycle_states'`).Scan(&hasLifecycle)
	query := `SELECT tmdb_id, season FROM content_subscriptions
		WHERE enabled = 1 AND status = 'active' AND media_type = 'tv' AND tmdb_id > 0`
	if hasLifecycle > 0 {
		query = `SELECT c.tmdb_id, c.season FROM content_subscriptions c
			LEFT JOIN subscription_lifecycle_states ls ON ls.subscription_id = c.id
			WHERE c.media_type = 'tv' AND c.tmdb_id > 0
			  AND (
				(c.enabled = 1 AND c.status = 'active')
				OR (c.status = 'paused' AND (COALESCE(ls.managed_paused, 0) = 1 OR COALESCE(ls.pause_reason, '') = 'external'))
			  )`
	}
	rows, err := s.dbReader.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owned := make(map[gapSubscriptionKey]bool)
	for rows.Next() {
		var key gapSubscriptionKey
		if err := rows.Scan(&key.tmdbID, &key.season); err != nil {
			return nil, err
		}
		owned[key] = true
	}
	return owned, rows.Err()
}

const (
	gapAutoFillConfigKey      = "gaps_auto_fill_worker_config"
	gapAutoFillLimitNoticeKey = "gaps_auto_fill_limit_notice"
)

type gapAutoFillLimitNotice struct {
	Reason        string    `json:"limit_reason"`
	SuppressUntil time.Time `json:"suppress_until"`
}

func (s *Service) clearGapAutoFillLimitNotice(ctx context.Context) error {
	if s.dbWriter == nil {
		return ErrDependencyNotConfigured
	}
	_, err := s.dbWriter.ExecContext(ctx, "DELETE FROM kv_state WHERE key = ?", gapAutoFillLimitNoticeKey)
	return err
}

var gapAutoFillSchema = []string{
	`CREATE TABLE IF NOT EXISTS kv_state (
		key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS gap_perfect_series (
		series_id TEXT PRIMARY KEY, tmdb_id TEXT DEFAULT '', series_name TEXT DEFAULT '',
		marked_at TEXT DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS gap_autofill_state (
		series_id TEXT NOT NULL, season_number INTEGER NOT NULL, episode_number INTEGER NOT NULL,
		status TEXT NOT NULL, provider TEXT NOT NULL DEFAULT '', attempts INTEGER NOT NULL DEFAULT 0,
		cooldown_until INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL, PRIMARY KEY (series_id, season_number, episode_number)
	)`,
	`CREATE TABLE IF NOT EXISTS gap_hhkan_submissions (
		resource_key TEXT PRIMARY KEY, series_id TEXT NOT NULL, season_number INTEGER NOT NULL,
		is_pack INTEGER NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS gap_hhkan_one_pack
		ON gap_hhkan_submissions (series_id, season_number) WHERE is_pack = 1`,
	`CREATE TABLE IF NOT EXISTS gap_autofill_runs (
		id INTEGER PRIMARY KEY AUTOINCREMENT, record_json TEXT NOT NULL
	)`,
}

type gapEpisodeKey struct {
	series          string
	season, episode int
}

func (k gapEpisodeKey) args() []any { return []any{k.series, k.season, k.episode} }

func episodeKey(row GapRecord) gapEpisodeKey {
	return gapEpisodeKey{row.SeriesID, row.SeasonNumber, row.EpisodeNumber}
}

type gapAutoFillState struct {
	status, provider, detail string
	attempts                 int
	until                    int64
}

const (
	gapWaiting      = "waiting_library"
	gapNoResource   = "no_resource"
	gapManual       = "manual_required"
	gapCompleted    = "completed"
	gapHHKanPending = "submission_pending"
	gapSubmitting   = "提交结果待核验"
)

func (s *Service) readGapAutoFillKV(ctx context.Context, key string, dst any) error {
	if s.dbReader == nil {
		return ErrDependencyNotConfigured
	}
	var raw string
	err := s.dbReader.QueryRowContext(ctx, "SELECT value_json FROM kv_state WHERE key = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), dst)
}

func (s *Service) loadGapAutoFillConfig(ctx context.Context) (gapAutoFillConfig, error) {
	cfg := defaultGapAutoFillConfig()
	if s.dbReader == nil {
		return cfg, ErrDependencyNotConfigured
	}
	var raw string
	err := s.dbReader.QueryRowContext(ctx, "SELECT value_json FROM kv_state WHERE key = ?", gapAutoFillConfigKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return cfg, err
	}
	if err == nil && strings.TrimSpace(raw) != "" {
		cfg, err = applyGapAutoFillConfigJSON(cfg, []byte(raw))
		if err != nil {
			return cfg, err
		}
	}
	return cfg, cfg.validate()
}

func (s *Service) gapAutoFillStates(ctx context.Context) (map[gapEpisodeKey]gapAutoFillState, error) {
	rows, err := s.dbReader.QueryContext(ctx, `SELECT series_id, season_number, episode_number, status, provider,
		attempts, cooldown_until, last_error FROM gap_autofill_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[gapEpisodeKey]gapAutoFillState)
	for rows.Next() {
		var k gapEpisodeKey
		var state gapAutoFillState
		if err := rows.Scan(&k.series, &k.season, &k.episode, &state.status, &state.provider, &state.attempts, &state.until, &state.detail); err != nil {
			return nil, err
		}
		out[k] = state
	}
	return out, rows.Err()
}

func (s *Service) setGapAutoFillStates(ctx context.Context, states map[gapEpisodeKey]gapAutoFillState, reserve bool) (int, error) {
	if len(states) == 0 {
		return 0, nil
	}
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	affected, err := s.writeGapAutoFillStates(ctx, tx, states, reserve)
	if err != nil {
		return 0, err
	}
	return affected, tx.Commit()
}

func (s *Service) writeGapAutoFillStates(ctx context.Context, tx *sql.Tx, states map[gapEpisodeKey]gapAutoFillState, reserve bool) (int, error) {
	affected := 0
	for k, state := range states {
		if reserve {
			var blocked bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
    SELECT 1 FROM gap_records WHERE series_id=? AND status IN (1,2)
     AND ((season_number=? AND (episode_number=? OR episode_number=0)) OR season_number<0 OR episode_number<0)
    UNION ALL SELECT 1 FROM gap_perfect_series WHERE series_id=?
   )`, k.series, k.season, k.episode, k.series).Scan(&blocked)
			if err != nil {
				return 0, err
			}
			if blocked {
				return 0, errGapReservationBlocked
			}
		}
		if state.status == "" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM gap_autofill_state WHERE series_id=? AND season_number=? AND episode_number=? AND status IN ('manual_required','submission_pending')", k.args()...); err != nil {
				return 0, err
			}
			continue
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO gap_autofill_state
			(series_id, season_number, episode_number, status, provider, attempts, cooldown_until, last_error, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(series_id, season_number, episode_number) DO UPDATE SET status=excluded.status,
			provider=excluded.provider, attempts=excluded.attempts, cooldown_until=excluded.cooldown_until,
			last_error=excluded.last_error, updated_at=excluded.updated_at
			WHERE (gap_autofill_state.status <> 'completed' OR excluded.status = 'completed')
    AND (NOT ? OR (gap_autofill_state.status NOT IN ('manual_required','submission_pending') AND gap_autofill_state.cooldown_until <= excluded.updated_at))`,
			k.series, k.season, k.episode, state.status, state.provider, state.attempts, state.until, state.detail, s.nowFn().Unix(), reserve)
		if err != nil {
			return 0, err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		affected += int(changed)
		if reserve && changed != 1 {
			return 0, errGapReservationBlocked
		}
	}
	return affected, nil
}

var errGapReservationBlocked = errors.New("剧集已入库、忽略或进入冷却")

// GapEpisodeAdded synchronizes confirmed episode arrivals with both gap sources.
func (s *Service) GapEpisodeAdded(ctx context.Context, series string, season, episode int) error {
	if s.dbWriter == nil || !safeGapIDRe.MatchString(series) || season < 0 || episode <= 0 {
		return nil
	}
	k := gapEpisodeKey{series, season, episode}
	s.fbzCache.mu.Lock()
	defer s.fbzCache.mu.Unlock()
	cached := slices.ContainsFunc(s.fbzCache.rows, func(row GapRecord) bool { return episodeKey(row) == k })
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := k.args()
	_, err = tx.ExecContext(ctx, `INSERT INTO gap_autofill_state
   (series_id, season_number, episode_number, status, updated_at)
   SELECT ?, ?, ?, 'completed', ? WHERE ? OR EXISTS (
    SELECT 1 FROM gap_records WHERE series_id=? AND season_number=? AND episode_number=? AND status<>2
   ) ON CONFLICT(series_id, season_number, episode_number) DO NOTHING`,
		append([]any{series, season, episode, s.nowFn().Unix(), cached}, args...)...)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE gap_autofill_state SET status='completed', cooldown_until=0,
    last_error='', updated_at=? WHERE series_id=? AND season_number=? AND episode_number=?`, append([]any{s.nowFn().Unix()}, args...)...); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM gap_records WHERE series_id=? AND season_number=? AND episode_number=? AND status<>2`, args...); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if cached {
		s.fbzCache.rows = slices.DeleteFunc(s.fbzCache.rows, func(row GapRecord) bool { return episodeKey(row) == k })
	}
	return nil
}

func (s *Service) recordGapAutoFillRun(ctx context.Context, run gapAutoFillRun) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO gap_autofill_runs (record_json) VALUES (?)", string(raw)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM gap_autofill_runs WHERE id <=
		(SELECT id FROM gap_autofill_runs ORDER BY id DESC LIMIT 1 OFFSET 100)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) gapAutoFillHistory(ctx context.Context) ([]gapAutoFillRun, error) {
	rows, err := s.dbReader.QueryContext(ctx, "SELECT record_json FROM gap_autofill_runs ORDER BY id DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := []gapAutoFillRun{}
	for rows.Next() {
		var raw string
		var item gapAutoFillRun
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, fmt.Errorf("decode gap autofill history: %w", err)
		}
		history = append(history, item)
	}
	return history, rows.Err()
}

func gapDBContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}
