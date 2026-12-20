package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	gapAutoFillConfigKey      = "gaps_auto_fill_worker_config"
	gapAutoFillLimitNoticeKey = "gaps_auto_fill_limit_notice"
)

type gapAutoFillLimitNotice struct {
	Reason        string    `json:"limit_reason"`
	SuppressUntil time.Time `json:"suppress_until"`
}

func (s *Service) claimGapAutoFillLimitNotice(ctx context.Context, reason string, until time.Time) (bool, error) {
	raw, err := json.Marshal(gapAutoFillLimitNotice{Reason: reason, SuppressUntil: until.UTC()})
	if err != nil {
		return false, err
	}
	result, err := s.dbWriter.ExecContext(ctx, `INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
		WHERE kv_state.value_json <> excluded.value_json`,
		gapAutoFillLimitNoticeKey, string(raw), s.nowFn().UTC().Format(time.RFC3339))
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s *Service) clearGapAutoFillLimitNotice(ctx context.Context) error {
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
	gapWaiting    = "waiting_library"
	gapNoResource = "no_resource"
	gapManual     = "manual_required"
	gapCompleted  = "completed"
	gapSubmitting = "提交结果待核验"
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
	err := s.readGapAutoFillKV(ctx, gapAutoFillConfigKey, &cfg)
	if err == nil {
		err = cfg.validate()
	}
	return cfg, err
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
	affected := 0
	for k, state := range states {
		if reserve {
			var blocked bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
    SELECT 1 FROM gap_records WHERE series_id=? AND status IN (1,2)
     AND ((season_number=? AND episode_number=?) OR season_number<0 OR episode_number<0)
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
			if _, err := tx.ExecContext(ctx, "DELETE FROM gap_autofill_state WHERE series_id=? AND season_number=? AND episode_number=? AND status='manual_required'", k.args()...); err != nil {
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
    AND (NOT ? OR (gap_autofill_state.status <> 'manual_required' AND gap_autofill_state.cooldown_until <= excluded.updated_at))`,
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
	if err := tx.Commit(); err != nil {
		return 0, err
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
