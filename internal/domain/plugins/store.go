package plugins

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

// Store manages SQLite persistence for the 14 plugins, configs, logs, jobs, monitor state, and rules.
// When reader/writer are nil, it degrades gracefully to thread-safe in-memory storage.
type Store struct {
	reader *sql.DB
	writer *sql.DB
	nowFn  func() time.Time

	schemaMu      sync.Mutex
	schemaEnsured bool

	memMu         sync.RWMutex
	memStates     map[string]pluginStateRow
	memConfigs    map[string]pluginConfigRow
	memLogs       []PluginLogEntry
	memNextLogID  int64
	memQuarkJobs  map[string]Quark115Job
	memTGMatches  map[string]TGMatchRecord
	memTGChannels map[string]TGChannelState
	memRules      map[int64]SmartCollectionRule
	memNextRuleID int64
	memUnlocks    []HDHiveUnlockRecord
	memCheckins   []HDHiveCheckinRecord
	memRestarts   []EmbyRestartRecord
	memGapLedger  map[string]struct{}
	memNextHistID int64
}

type pluginStateRow struct {
	PluginID  string
	Enabled   bool
	Retired   bool
	UpdatedAt string
}

type pluginConfigRow struct {
	PluginID   string
	Config     map[string]any
	UpdatedBy  string
	UpdatedAt  string
	incomplete bool // A persisted config could not be read or decoded.
}

// NewStore creates a plugins persistence Store.
func NewStore(reader, writer *sql.DB, nowFn func() time.Time) *Store {
	if reader == nil && writer != nil {
		reader = writer
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	s := &Store{
		reader:        reader,
		writer:        writer,
		nowFn:         nowFn,
		memStates:     make(map[string]pluginStateRow),
		memConfigs:    make(map[string]pluginConfigRow),
		memQuarkJobs:  make(map[string]Quark115Job),
		memTGMatches:  make(map[string]TGMatchRecord),
		memTGChannels: make(map[string]TGChannelState),
		memRules:      make(map[int64]SmartCollectionRule),
		memGapLedger:  make(map[string]struct{}),
	}
	nowStr := formatSQLiteTime(nowFn())
	for _, def := range builtinRegistry() {
		s.memStates[def.ID] = pluginStateRow{
			PluginID:  def.ID,
			Enabled:   def.Enabled && !def.Retired,
			Retired:   def.Retired,
			UpdatedAt: nowStr,
		}
		s.memConfigs[def.ID] = pluginConfigRow{
			PluginID:  def.ID,
			Config:    defaultPluginConfig(def.ID),
			UpdatedAt: nowStr,
		}
	}
	return s
}

// EnsureSchema idempotently initializes all plugin tables, upgrades legacy columns, and seeds the 14 plugins.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s == nil || s.writer == nil {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS plugin_aiying_quota (
			id INTEGER PRIMARY KEY CHECK (id=1),
			snapshot TEXT NOT NULL,
			last_query_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS plugin_state (
			plugin_id TEXT PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 0,
			config TEXT NOT NULL DEFAULT '{}',
			retired INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS plugin_configs (
			plugin_id TEXT PRIMARY KEY,
			config_json TEXT NOT NULL DEFAULT '{}',
			updated_by TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS plugin_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			plugin_id TEXT NOT NULL,
			level TEXT NOT NULL DEFAULT 'info',
			message TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_plugin_logs_plugin_id ON plugin_logs (plugin_id, id DESC)`,
		`CREATE TABLE IF NOT EXISTS quark115_jobs (
			id TEXT PRIMARY KEY,
			share_url TEXT NOT NULL DEFAULT '',
			share_code TEXT NOT NULL DEFAULT '',
			passcode TEXT NOT NULL DEFAULT '',
			target_cid TEXT NOT NULL DEFAULT '',
			target_path TEXT NOT NULL DEFAULT '',
			series_id TEXT NOT NULL DEFAULT '',
			series_name TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			dry_run INTEGER NOT NULL DEFAULT 1,
			total_items INTEGER NOT NULL DEFAULT 0,
			processed_items INTEGER NOT NULL DEFAULT 0,
			items_json TEXT NOT NULL DEFAULT '[]',
			strm_rebuilt INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			finished_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_quark115_jobs_status ON quark115_jobs (status, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS tg_channel_monitor_state (
			dedupe_key TEXT PRIMARY KEY,
			channel TEXT NOT NULL DEFAULT '',
			message_id INTEGER NOT NULL DEFAULT 0,
			title TEXT NOT NULL DEFAULT '',
			tmdb_id TEXT NOT NULL DEFAULT '',
			season INTEGER NOT NULL DEFAULT 0,
			episode INTEGER NOT NULL DEFAULT 0,
			share_url TEXT NOT NULL DEFAULT '',
			match_kind TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'matched',
			dry_run INTEGER NOT NULL DEFAULT 1,
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tg_monitor_channel_msg ON tg_channel_monitor_state (channel, message_id DESC)`,
		`CREATE TABLE IF NOT EXISTS tg_channel_monitor_channels (
			name TEXT PRIMARY KEY,
			url TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			last_message_id INTEGER NOT NULL DEFAULT 0,
			last_scan_at TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			scanned_total INTEGER NOT NULL DEFAULT 0,
			matched_total INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS smart_collection_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			source_type TEXT NOT NULL DEFAULT 'tmdb_trending',
			source_config_json TEXT NOT NULL DEFAULT '{}',
			min_rating REAL NOT NULL DEFAULT 7.0,
			update_mode TEXT NOT NULL DEFAULT 'incremental',
			enabled INTEGER NOT NULL DEFAULT 1,
			last_sync_at TEXT NOT NULL DEFAULT '',
			last_count INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS hdhive_unlock_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			resource_id TEXT NOT NULL DEFAULT '',
			share_url TEXT NOT NULL DEFAULT '',
			points_cost INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'unlocked',
			dry_run INTEGER NOT NULL DEFAULT 1,
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS hdhive_checkin_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id TEXT NOT NULL DEFAULT 'primary',
			checkin_date TEXT NOT NULL DEFAULT '',
			trigger_type TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT 'normal',
			points_earned INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'success',
			dry_run INTEGER NOT NULL DEFAULT 1,
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS emby_restart_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			time TEXT NOT NULL DEFAULT '',
			server_id TEXT NOT NULL DEFAULT 'default',
			mode TEXT NOT NULL DEFAULT 'manual',
			success INTEGER NOT NULL DEFAULT 0,
			dry_run INTEGER NOT NULL DEFAULT 1,
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS hdhive_gap_episode_ledger (
			slug TEXT NOT NULL,
			season INTEGER NOT NULL,
			episode INTEGER NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (slug, season, episode)
		)`,
	}

	for _, ddl := range ddls {
		if _, err := s.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("plugins EnsureSchema: %w", err)
		}
	}

	// Safely migrate legacy plugin_state, hdhive_checkin_history, and emby_restart_history columns.
	if err := s.ensureColumn(ctx, "plugin_state", "retired", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "plugin_state", "updated_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "hdhive_checkin_history", "checkin_date", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "hdhive_checkin_history", "trigger_type", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "hdhive_checkin_history", "points_earned", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "hdhive_checkin_history", "dry_run", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "emby_restart_history", "time", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "emby_restart_history", "server_id", "TEXT NOT NULL DEFAULT 'default'"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "emby_restart_history", "dry_run", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "emby_restart_history", "created_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}

	// Seed the 14 built-in plugins idempotently.
	nowStr := formatSQLiteTime(s.nowFn())
	for _, def := range builtinRegistry() {
		enabledInt := 0
		if def.Enabled && !def.Retired {
			enabledInt = 1
		}
		retiredInt := 0
		if def.Retired {
			retiredInt = 1
		}
		defCfgBytes, _ := json.Marshal(defaultPluginConfig(def.ID))
		if _, err := s.writer.ExecContext(ctx, `
			INSERT OR IGNORE INTO plugin_state (plugin_id, enabled, config, retired, updated_at)
			VALUES (?, ?, ?, ?, ?)
		`, def.ID, enabledInt, string(defCfgBytes), retiredInt, nowStr); err != nil {
			return fmt.Errorf("plugins seed plugin_state %s: %w", def.ID, err)
		}
		if def.Retired {
			if _, err := s.writer.ExecContext(ctx, `
				UPDATE plugin_state
				SET enabled = 0, retired = 1,
					updated_at = CASE WHEN updated_at = '' THEN ? ELSE updated_at END
				WHERE plugin_id = ?
			`, nowStr, def.ID); err != nil {
				return fmt.Errorf("plugins enforce retired %s: %w", def.ID, err)
			}
		}
		if _, err := s.writer.ExecContext(ctx, `
			INSERT OR IGNORE INTO plugin_configs (plugin_id, config_json, updated_by, updated_at)
			VALUES (?, ?, 'system', ?)
		`, def.ID, string(defCfgBytes), nowStr); err != nil {
			return fmt.Errorf("plugins seed plugin_configs %s: %w", def.ID, err)
		}
	}

	s.schemaEnsured = true
	return nil
}

func (s *Store) ensureColumn(ctx context.Context, table, column, decl string) error {
	rows, err := s.writer.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return fmt.Errorf("plugins pragma %s: %w", table, err)
	}
	defer rows.Close()

	var exists bool
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("plugins scan pragma %s: %w", table, err)
		}
		if strings.EqualFold(name, column) {
			exists = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !exists {
		if _, err := s.writer.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, decl)); err != nil {
			return fmt.Errorf("plugins alter %s.%s: %w", table, column, err)
		}
	}
	return nil
}

func (s *Store) ensureReady(ctx context.Context) error {
	if s.writer == nil {
		return nil
	}
	s.schemaMu.Lock()
	ready := s.schemaEnsured
	s.schemaMu.Unlock()
	if ready {
		return nil
	}
	return s.EnsureSchema(ctx)
}

// ---------------- Plugin State & Configs ----------------

func (s *Store) getAllStates(ctx context.Context) (map[string]pluginStateRow, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make(map[string]pluginStateRow, len(s.memStates))
		for k, v := range s.memStates {
			out[k] = v
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT plugin_id, enabled, retired, updated_at FROM plugin_state`)
	if err != nil {
		return nil, fmt.Errorf("plugins query plugin_state: %w", err)
	}
	defer rows.Close()

	out := make(map[string]pluginStateRow)
	for rows.Next() {
		var r pluginStateRow
		var en, ret int
		if err := rows.Scan(&r.PluginID, &en, &ret, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("plugins scan plugin_state: %w", err)
		}
		r.Enabled = en != 0 && ret == 0
		r.Retired = ret != 0
		out[r.PluginID] = r
	}
	return out, rows.Err()
}

func (s *Store) setPluginEnabled(ctx context.Context, pluginID string, enabled bool) (pluginStateRow, error) {
	if err := s.ensureReady(ctx); err != nil {
		return pluginStateRow{}, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		cur := s.memStates[pluginID]
		if cur.Retired {
			return pluginStateRow{}, ErrPluginRetired
		}
		cur.PluginID = pluginID
		cur.Enabled = enabled
		cur.UpdatedAt = nowStr
		s.memStates[pluginID] = cur
		return cur, nil
	}
	enInt := 0
	if enabled {
		enInt = 1
	}
	if _, err := s.writer.ExecContext(ctx, `
		UPDATE plugin_state SET enabled = ?, updated_at = ? WHERE plugin_id = ? AND retired = 0
	`, enInt, nowStr, pluginID); err != nil {
		return pluginStateRow{}, fmt.Errorf("plugins update plugin_state: %w", err)
	}
	return pluginStateRow{PluginID: pluginID, Enabled: enabled, UpdatedAt: nowStr}, nil
}

func (s *Store) getRawConfig(ctx context.Context, pluginID string) (pluginConfigRow, error) {
	if err := s.ensureReady(ctx); err != nil {
		return pluginConfigRow{}, err
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if row, ok := s.memConfigs[pluginID]; ok {
			cfg := defaultPluginConfig(pluginID)
			for k, v := range cloneMap(row.Config) {
				cfg[k] = v
			}
			return pluginConfigRow{
				PluginID:  row.PluginID,
				Config:    cfg,
				UpdatedBy: row.UpdatedBy,
				UpdatedAt: row.UpdatedAt,
			}, nil
		}
		return pluginConfigRow{PluginID: pluginID, Config: defaultPluginConfig(pluginID)}, nil
	}

	cfg := defaultPluginConfig(pluginID)

	// Load legacy/existing keys stored in plugin_state.config first so keys not in
	// defaultPluginConfig or migrated from Python are never lost.
	var stateCfgJSON string
	hasStateCfg, incomplete := false, false
	stateErr := s.reader.QueryRowContext(ctx, `
		SELECT COALESCE(config, '') FROM plugin_state WHERE plugin_id = ?
	`, pluginID).Scan(&stateCfgJSON)
	if stateErr == nil && strings.TrimSpace(stateCfgJSON) != "" {
		var stateMap map[string]any
		if err := json.Unmarshal([]byte(stateCfgJSON), &stateMap); err == nil {
			hasStateCfg = len(stateMap) > 0
			for k, v := range stateMap {
				cfg[k] = v
			}
		} else {
			incomplete = true
		}
	} else if stateErr != nil && !errors.Is(stateErr, sql.ErrNoRows) {
		incomplete = true
	}

	var rawJSON, updatedBy, updatedAt string
	err := s.reader.QueryRowContext(ctx, `
		SELECT config_json, updated_by, updated_at FROM plugin_configs WHERE plugin_id = ?
	`, pluginID).Scan(&rawJSON, &updatedBy, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return pluginConfigRow{PluginID: pluginID, Config: cfg, incomplete: incomplete}, nil
	}
	if err != nil {
		return pluginConfigRow{}, fmt.Errorf("plugins query plugin_configs: %w", err)
	}
	if strings.TrimSpace(rawJSON) != "" {
		var stored map[string]any
		if uErr := json.Unmarshal([]byte(rawJSON), &stored); uErr == nil && stored != nil {
			// If plugin_configs is still the untouched initial 'system' seed while plugin_state
			// already holds legacy saved keys, only fill missing keys instead of overwriting
			// legacy values with empty defaults.
			if strings.EqualFold(strings.TrimSpace(updatedBy), "system") && hasStateCfg {
				for k, v := range stored {
					if _, exists := cfg[k]; !exists {
						cfg[k] = v
					}
				}
			} else {
				for k, v := range stored {
					cfg[k] = v
				}
			}
		} else {
			incomplete = true
		}
	}
	return pluginConfigRow{
		PluginID:   pluginID,
		Config:     cfg,
		UpdatedBy:  updatedBy,
		UpdatedAt:  updatedAt,
		incomplete: incomplete,
	}, nil
}

func (s *Store) saveRawConfig(ctx context.Context, pluginID string, cfg map[string]any, updatedBy string) (pluginConfigRow, error) {
	return s.saveRawConfigWithState(ctx, pluginID, cfg, updatedBy, nil)
}

func (s *Store) saveRawConfigWithState(ctx context.Context, pluginID string, cfg map[string]any, updatedBy string, enabled *bool) (pluginConfigRow, error) {
	if err := s.ensureReady(ctx); err != nil {
		return pluginConfigRow{}, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	row := pluginConfigRow{
		PluginID:  pluginID,
		Config:    cloneMap(cfg),
		UpdatedBy: updatedBy,
		UpdatedAt: nowStr,
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if enabled != nil {
			state := s.memStates[pluginID]
			if state.Retired {
				return pluginConfigRow{}, ErrPluginRetired
			}
			state.Enabled, state.UpdatedAt = *enabled, nowStr
			s.memStates[pluginID] = state
		}
		s.memConfigs[pluginID] = row
		return row, nil
	}
	payload, err := json.Marshal(cfg)
	if err != nil {
		return pluginConfigRow{}, fmt.Errorf("plugins marshal config: %w", err)
	}
	if enabled != nil {
		return s.saveConfigAndState(ctx, pluginID, string(payload), row, *enabled)
	}
	if err := upsertPluginConfig(ctx, s.writer, pluginID, string(payload), row); err != nil {
		return pluginConfigRow{}, err
	}
	// Mirror encrypted configuration for legacy readers.
	_, _ = s.writer.ExecContext(ctx, "UPDATE plugin_state SET config=?,updated_at=? WHERE plugin_id=?", string(payload), nowStr, pluginID)
	return row, nil
}

func upsertPluginConfig(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, pluginID, payload string, row pluginConfigRow) error {
	if _, err := writer.ExecContext(ctx, `
		INSERT INTO plugin_configs (plugin_id, config_json, updated_by, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET
			config_json = excluded.config_json,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at
	`, pluginID, payload, row.UpdatedBy, row.UpdatedAt); err != nil {
		return fmt.Errorf("plugins save plugin_configs: %w", err)
	}
	return nil
}

func (s *Store) saveConfigAndState(ctx context.Context, pluginID, payload string, row pluginConfigRow, enabled bool) (pluginConfigRow, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return pluginConfigRow{}, err
	}
	defer tx.Rollback()
	if err = upsertPluginConfig(ctx, tx, pluginID, payload, row); err != nil {
		return pluginConfigRow{}, err
	}
	result, err := tx.ExecContext(ctx, "UPDATE plugin_state SET config=?,enabled=?,updated_at=? WHERE plugin_id=? AND retired=0", payload, enabled, row.UpdatedAt, pluginID)
	if err != nil {
		return pluginConfigRow{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return pluginConfigRow{}, err
	}
	if changed != 1 {
		return pluginConfigRow{}, ErrNotFound
	}
	if err = tx.Commit(); err != nil {
		return pluginConfigRow{}, err
	}
	return row, nil
}

// ---------------- Logs ----------------

func (s *Store) appendLog(ctx context.Context, pluginID, level, message string) {
	if err := s.ensureReady(ctx); err != nil {
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if level == "" {
		level = "info"
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memNextLogID++
		s.memLogs = append([]PluginLogEntry{{
			ID:        s.memNextLogID,
			PluginID:  pluginID,
			Level:     level,
			Message:   message,
			CreatedAt: nowStr,
		}}, s.memLogs...)
		if len(s.memLogs) > 500 {
			s.memLogs = s.memLogs[:500]
		}
		return
	}
	_, _ = s.writer.ExecContext(ctx, `
		INSERT INTO plugin_logs (plugin_id, level, message, created_at)
		VALUES (?, ?, ?, ?)
	`, pluginID, level, message, nowStr)
}

func (s *Store) listLogs(ctx context.Context, pluginID, level string, limit int) ([]PluginLogEntry, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]PluginLogEntry, 0)
		for _, entry := range s.memLogs {
			if entry.PluginID != pluginID {
				continue
			}
			if level != "" && !strings.EqualFold(entry.Level, level) {
				continue
			}
			out = append(out, entry)
			if len(out) >= limit {
				break
			}
		}
		return out, nil
	}
	query := `SELECT id, plugin_id, level, message, created_at FROM plugin_logs WHERE plugin_id = ?`
	args := []any{pluginID}
	if level != "" {
		query += ` AND LOWER(level) = LOWER(?)`
		args = append(args, level)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("plugins query plugin_logs: %w", err)
	}
	defer rows.Close()
	out := make([]PluginLogEntry, 0)
	for rows.Next() {
		var e PluginLogEntry
		if err := rows.Scan(&e.ID, &e.PluginID, &e.Level, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) clearLogs(ctx context.Context, pluginID string) error {
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		kept := s.memLogs[:0]
		for _, entry := range s.memLogs {
			if entry.PluginID != pluginID {
				kept = append(kept, entry)
			}
		}
		s.memLogs = kept
		return nil
	}
	_, err := s.writer.ExecContext(ctx, `DELETE FROM plugin_logs WHERE plugin_id = ?`, pluginID)
	return err
}

// ---------------- quark115_jobs ----------------

func (s *Store) upsertQuarkJob(ctx context.Context, job Quark115Job, encryptedPasscode string) error {
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		cp := job
		cp.Items = append([]QuarkJobItem(nil), job.Items...)
		s.memQuarkJobs[job.ID] = cp
		return nil
	}
	itemsJSON, _ := json.Marshal(job.Items)
	dryInt := 0
	if job.DryRun {
		dryInt = 1
	}
	strmInt := 0
	if job.STRMRebuilt {
		strmInt = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO quark115_jobs (
			id, share_url, share_code, passcode, target_cid, target_path,
			series_id, series_name, status, dry_run, total_items, processed_items,
			items_json, strm_rebuilt, last_error, created_at, updated_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = excluded.status,
			dry_run = excluded.dry_run,
			total_items = excluded.total_items,
			processed_items = excluded.processed_items,
			items_json = excluded.items_json,
			strm_rebuilt = excluded.strm_rebuilt,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at,
			finished_at = excluded.finished_at
	`, job.ID, job.ShareURL, job.ShareCode, encryptedPasscode, job.TargetCID, job.TargetPath,
		job.SeriesID, job.SeriesName, job.Status, dryInt, job.TotalItems, job.ProcessedItems,
		string(itemsJSON), strmInt, job.LastError, job.CreatedAt, job.UpdatedAt, job.FinishedAt)
	return err
}

func (s *Store) getQuarkJob(ctx context.Context, id string) (Quark115Job, bool, error) {
	if err := s.ensureReady(ctx); err != nil {
		return Quark115Job{}, false, err
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		j, ok := s.memQuarkJobs[id]
		return j, ok, nil
	}
	var j Quark115Job
	var passEnc, itemsJSON string
	var dryInt, strmInt int
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, share_url, share_code, passcode, target_cid, target_path,
			series_id, series_name, status, dry_run, total_items, processed_items,
			items_json, strm_rebuilt, last_error, created_at, updated_at, finished_at
		FROM quark115_jobs WHERE id = ?
	`, id).Scan(
		&j.ID, &j.ShareURL, &j.ShareCode, &passEnc, &j.TargetCID, &j.TargetPath,
		&j.SeriesID, &j.SeriesName, &j.Status, &dryInt, &j.TotalItems, &j.ProcessedItems,
		&itemsJSON, &strmInt, &j.LastError, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Quark115Job{}, false, nil
	}
	if err != nil {
		return Quark115Job{}, false, err
	}
	j.HasPasscode = strings.TrimSpace(passEnc) != ""
	j.DryRun = dryInt != 0
	j.STRMRebuilt = strmInt != 0
	if itemsJSON != "" {
		_ = json.Unmarshal([]byte(itemsJSON), &j.Items)
	}
	if j.Items == nil {
		j.Items = []QuarkJobItem{}
	}
	return j, true, nil
}

func (s *Store) listQuarkJobs(ctx context.Context, status string, limit int) ([]Quark115Job, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Quark115Job, 0, len(s.memQuarkJobs))
		for _, j := range s.memQuarkJobs {
			if status != "" && j.Status != status {
				continue
			}
			out = append(out, j)
		}
		sort.Slice(out, func(i, k int) bool { return out[i].CreatedAt > out[k].CreatedAt })
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}
	q := `SELECT id, share_url, share_code, passcode, target_cid, target_path,
		series_id, series_name, status, dry_run, total_items, processed_items,
		items_json, strm_rebuilt, last_error, created_at, updated_at, finished_at
		FROM quark115_jobs`
	var args []any
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Quark115Job, 0)
	for rows.Next() {
		var j Quark115Job
		var passEnc, itemsJSON string
		var dryInt, strmInt int
		if err := rows.Scan(
			&j.ID, &j.ShareURL, &j.ShareCode, &passEnc, &j.TargetCID, &j.TargetPath,
			&j.SeriesID, &j.SeriesName, &j.Status, &dryInt, &j.TotalItems, &j.ProcessedItems,
			&itemsJSON, &strmInt, &j.LastError, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt,
		); err != nil {
			return nil, err
		}
		j.HasPasscode = strings.TrimSpace(passEnc) != ""
		j.DryRun = dryInt != 0
		j.STRMRebuilt = strmInt != 0
		if itemsJSON != "" {
			_ = json.Unmarshal([]byte(itemsJSON), &j.Items)
		}
		if j.Items == nil {
			j.Items = []QuarkJobItem{}
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ---------------- tg_channel_monitor ----------------

func (s *Store) upsertTGChannel(ctx context.Context, ch TGChannelState) error {
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memTGChannels[ch.Name] = ch
		return nil
	}
	en := 0
	if ch.Enabled {
		en = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO tg_channel_monitor_channels (
			name, url, enabled, last_message_id, last_scan_at, last_status, last_error,
			scanned_total, matched_total, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			url = excluded.url,
			enabled = excluded.enabled,
			last_message_id = excluded.last_message_id,
			last_scan_at = excluded.last_scan_at,
			last_status = excluded.last_status,
			last_error = excluded.last_error,
			scanned_total = excluded.scanned_total,
			matched_total = excluded.matched_total,
			updated_at = excluded.updated_at
	`, ch.Name, ch.URL, en, ch.LastMessageID, ch.LastScanAt, ch.LastStatus, ch.LastError,
		ch.ScannedTotal, ch.MatchedTotal, ch.UpdatedAt)
	return err
}

func (s *Store) listTGChannels(ctx context.Context) ([]TGChannelState, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]TGChannelState, 0, len(s.memTGChannels))
		for _, ch := range s.memTGChannels {
			out = append(out, ch)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT name, url, enabled, last_message_id, last_scan_at, last_status, last_error,
			scanned_total, matched_total, updated_at
		FROM tg_channel_monitor_channels ORDER BY name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TGChannelState, 0)
	for rows.Next() {
		var ch TGChannelState
		var en int
		if err := rows.Scan(
			&ch.Name, &ch.URL, &en, &ch.LastMessageID, &ch.LastScanAt, &ch.LastStatus, &ch.LastError,
			&ch.ScannedTotal, &ch.MatchedTotal, &ch.UpdatedAt,
		); err != nil {
			return nil, err
		}
		ch.Enabled = en != 0
		out = append(out, ch)
	}
	return out, rows.Err()
}

func (s *Store) saveTGMatch(ctx context.Context, rec TGMatchRecord) error {
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memTGMatches[rec.DedupeKey] = rec
		return nil
	}
	detailJSON, _ := json.Marshal(rec.Detail)
	dryInt := 0
	if rec.DryRun {
		dryInt = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO tg_channel_monitor_state (
			dedupe_key, channel, message_id, title, tmdb_id, season, episode,
			share_url, match_kind, status, dry_run, detail_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(dedupe_key) DO UPDATE SET
			title = excluded.title,
			tmdb_id = excluded.tmdb_id,
			season = excluded.season,
			episode = excluded.episode,
			share_url = excluded.share_url,
			match_kind = excluded.match_kind,
			status = excluded.status,
			dry_run = excluded.dry_run,
			detail_json = excluded.detail_json,
			updated_at = excluded.updated_at
	`, rec.DedupeKey, rec.Channel, rec.MessageID, rec.Title, rec.TMDBID, rec.Season, rec.Episode,
		rec.ShareURL, rec.MatchKind, rec.Status, dryInt, string(detailJSON), rec.CreatedAt, rec.UpdatedAt)
	return err
}

func (s *Store) getTGMatch(ctx context.Context, dedupeKey string) (TGMatchRecord, bool, error) {
	if err := s.ensureReady(ctx); err != nil {
		return TGMatchRecord{}, false, err
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		rec, ok := s.memTGMatches[dedupeKey]
		return rec, ok, nil
	}
	var r TGMatchRecord
	var detailJSON string
	var dryInt int
	err := s.reader.QueryRowContext(ctx, `
		SELECT dedupe_key, channel, message_id, title, tmdb_id, season, episode,
			share_url, match_kind, status, dry_run, detail_json, created_at, updated_at
		FROM tg_channel_monitor_state WHERE dedupe_key = ?
	`, dedupeKey).Scan(
		&r.DedupeKey, &r.Channel, &r.MessageID, &r.Title, &r.TMDBID, &r.Season, &r.Episode,
		&r.ShareURL, &r.MatchKind, &r.Status, &dryInt, &detailJSON, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return TGMatchRecord{}, false, nil
	}
	if err != nil {
		return TGMatchRecord{}, false, err
	}
	r.DryRun = dryInt != 0
	if detailJSON != "" {
		_ = json.Unmarshal([]byte(detailJSON), &r.Detail)
	}
	return r, true, nil
}

func (s *Store) listTGMatches(ctx context.Context, channel, status string, limit int) ([]TGMatchRecord, error) {
	return s.listTGMatchesFiltered(ctx, channel, status, limit, false)
}

func (s *Store) listTGMatchesFiltered(ctx context.Context, channel, status string, limit int, replayOnly bool) ([]TGMatchRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]TGMatchRecord, 0, len(s.memTGMatches))
		for _, r := range s.memTGMatches {
			if replayOnly && !tgCanReplay(r) {
				continue
			}
			if channel != "" && r.Channel != channel {
				continue
			}
			if status != "" && r.Status != status {
				continue
			}
			out = append(out, r)
		}
		sort.Slice(out, func(i, j int) bool {
			if replayOnly && out[i].UpdatedAt != out[j].UpdatedAt {
				return out[i].UpdatedAt < out[j].UpdatedAt
			}
			return out[i].CreatedAt > out[j].CreatedAt
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}
	q := `SELECT dedupe_key, channel, message_id, title, tmdb_id, season, episode,
		share_url, match_kind, status, dry_run, detail_json, created_at, updated_at
		FROM tg_channel_monitor_state WHERE 1=1`
	var args []any
	if channel != "" {
		q += ` AND channel = ?`
		args = append(args, channel)
	}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	if replayOnly {
		q += ` AND status NOT IN ('transferred', 'transfer_pending', 'transfer_failed')
			AND (dry_run = 1 OR status IN ('dry_run', 'dry_run_matched', 'transfer_deferred'))`
	}
	if replayOnly {
		q += ` ORDER BY updated_at ASC, message_id DESC LIMIT ?`
	} else {
		q += ` ORDER BY created_at DESC LIMIT ?`
	}
	args = append(args, limit)
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TGMatchRecord, 0)
	for rows.Next() {
		var r TGMatchRecord
		var detailJSON string
		var dryInt int
		if err := rows.Scan(
			&r.DedupeKey, &r.Channel, &r.MessageID, &r.Title, &r.TMDBID, &r.Season, &r.Episode,
			&r.ShareURL, &r.MatchKind, &r.Status, &dryInt, &detailJSON, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		r.DryRun = dryInt != 0
		if detailJSON != "" {
			_ = json.Unmarshal([]byte(detailJSON), &r.Detail)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------- smart_collection_rules ----------------

func (s *Store) upsertSmartRule(ctx context.Context, rule SmartCollectionRule) (SmartCollectionRule, error) {
	if err := s.ensureReady(ctx); err != nil {
		return SmartCollectionRule{}, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if rule.SourceType == "" {
		rule.SourceType = "tmdb_trending"
	}
	if rule.UpdateMode == "" {
		rule.UpdateMode = "incremental"
	}
	if rule.SourceConfig == nil {
		rule.SourceConfig = map[string]any{}
	}
	if rule.CreatedAt == "" {
		rule.CreatedAt = nowStr
	}
	rule.UpdatedAt = nowStr

	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if rule.ID <= 0 {
			s.memNextRuleID++
			rule.ID = s.memNextRuleID
		}
		s.memRules[rule.ID] = rule
		return rule, nil
	}

	cfgJSON, _ := json.Marshal(rule.SourceConfig)
	enInt := 0
	if rule.Enabled {
		enInt = 1
	}
	if rule.ID > 0 {
		_, err := s.writer.ExecContext(ctx, `
			UPDATE smart_collection_rules
			SET name = ?, source_type = ?, source_config_json = ?, min_rating = ?, update_mode = ?,
				enabled = ?, last_sync_at = ?, last_count = ?, updated_at = ?
			WHERE id = ?
		`, rule.Name, rule.SourceType, string(cfgJSON), rule.MinRating, rule.UpdateMode,
			enInt, rule.LastSyncAt, rule.LastCount, rule.UpdatedAt, rule.ID)
		return rule, err
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO smart_collection_rules (
			name, source_type, source_config_json, min_rating, update_mode,
			enabled, last_sync_at, last_count, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rule.Name, rule.SourceType, string(cfgJSON), rule.MinRating, rule.UpdateMode,
		enInt, rule.LastSyncAt, rule.LastCount, rule.CreatedAt, rule.UpdatedAt)
	if err != nil {
		return SmartCollectionRule{}, err
	}
	rule.ID, _ = res.LastInsertId()
	return rule, nil
}

func (s *Store) listSmartRules(ctx context.Context) ([]SmartCollectionRule, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]SmartCollectionRule, 0, len(s.memRules))
		for _, r := range s.memRules {
			out = append(out, r)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, name, source_type, source_config_json, min_rating, update_mode,
			enabled, last_sync_at, last_count, created_at, updated_at
		FROM smart_collection_rules ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SmartCollectionRule, 0)
	for rows.Next() {
		var r SmartCollectionRule
		var cfgJSON string
		var enInt int
		if err := rows.Scan(
			&r.ID, &r.Name, &r.SourceType, &cfgJSON, &r.MinRating, &r.UpdateMode,
			&enInt, &r.LastSyncAt, &r.LastCount, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		r.Enabled = enInt != 0
		r.SourceConfig = map[string]any{}
		if cfgJSON != "" {
			_ = json.Unmarshal([]byte(cfgJSON), &r.SourceConfig)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) deleteSmartRule(ctx context.Context, id int64) error {
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if _, ok := s.memRules[id]; !ok {
			return ErrNotFound
		}
		delete(s.memRules, id)
		return nil
	}
	res, err := s.writer.ExecContext(ctx, `DELETE FROM smart_collection_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- HDHive / EmbyRestart Histories ----------------

func (s *Store) addHDHiveUnlock(ctx context.Context, rec HDHiveUnlockRecord) (HDHiveUnlockRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return HDHiveUnlockRecord{}, err
	}
	rec.CreatedAt = formatSQLiteTime(s.nowFn())
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memNextHistID++
		rec.ID = s.memNextHistID
		s.memUnlocks = append([]HDHiveUnlockRecord{rec}, s.memUnlocks...)
		return rec, nil
	}
	detailJSON, _ := json.Marshal(rec.Detail)
	dryInt := 0
	if rec.DryRun {
		dryInt = 1
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO hdhive_unlock_history (slug, title, resource_id, share_url, points_cost, status, dry_run, detail_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.Slug, rec.Title, rec.ResourceID, rec.ShareURL, rec.PointsCost, rec.Status, dryInt, string(detailJSON), rec.CreatedAt)
	if err != nil {
		return HDHiveUnlockRecord{}, err
	}
	rec.ID, _ = res.LastInsertId()
	return rec, nil
}

func (s *Store) listHDHiveUnlocks(ctx context.Context, limit int) ([]HDHiveUnlockRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		n := len(s.memUnlocks)
		if n > limit {
			n = limit
		}
		out := make([]HDHiveUnlockRecord, n)
		copy(out, s.memUnlocks[:n])
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, slug, title, resource_id, share_url, points_cost, status, dry_run, detail_json, created_at
		FROM hdhive_unlock_history ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HDHiveUnlockRecord, 0)
	for rows.Next() {
		var r HDHiveUnlockRecord
		var dryInt int
		var detailJSON string
		if err := rows.Scan(&r.ID, &r.Slug, &r.Title, &r.ResourceID, &r.ShareURL, &r.PointsCost, &r.Status, &dryInt, &detailJSON, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.DryRun = dryInt != 0
		if detailJSON != "" {
			_ = json.Unmarshal([]byte(detailJSON), &r.Detail)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) addHDHiveCheckin(ctx context.Context, rec HDHiveCheckinRecord) (HDHiveCheckinRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return HDHiveCheckinRecord{}, err
	}
	rec.CreatedAt = strings.TrimSpace(rec.CreatedAt)
	if rec.CreatedAt == "" {
		rec.CreatedAt = formatSQLiteTime(s.nowFn())
	}
	rec.CheckinDate = strings.TrimSpace(rec.CheckinDate)
	rec.TriggerType = strings.TrimSpace(rec.TriggerType)
	rec.PointsDelta = rec.PointsEarned
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memNextHistID++
		rec.ID = s.memNextHistID
		if rec.CheckinDate == "" && len(rec.CreatedAt) >= 10 {
			rec.CheckinDate = rec.CreatedAt[:10]
		}
		s.memCheckins = append([]HDHiveCheckinRecord{rec}, s.memCheckins...)
		return rec, nil
	}
	dryInt := 0
	if rec.DryRun {
		dryInt = 1
	}
	accountIDArg := any(rec.AccountID)
	checkinDate := rec.CheckinDate
	if checkinDate == "" {
		checkinDate = rec.CreatedAt
	}
	// Legacy 133MB mediahub.db has FOREIGN KEY(account_id) REFERENCES hdhive_accounts(id) and NOT NULL checkin_date.
	var fkCount int
	if fkRows, fkErr := s.reader.QueryContext(ctx, `PRAGMA foreign_key_list(hdhive_checkin_history)`); fkErr == nil {
		for fkRows.Next() {
			fkCount++
		}
		_ = fkRows.Close()
	}
	if fkCount > 0 {
		var resolvedID int64
		qErr := s.reader.QueryRowContext(ctx, `SELECT id FROM hdhive_accounts WHERE CAST(id AS TEXT) = ? LIMIT 1`, rec.AccountID).Scan(&resolvedID)
		if qErr != nil {
			qErr = s.reader.QueryRowContext(ctx, `SELECT id FROM hdhive_accounts ORDER BY is_primary DESC, id ASC LIMIT 1`).Scan(&resolvedID)
		}
		if qErr != nil {
			// No parent row exists in hdhive_accounts; avoid FK violation while returning recorded result.
			return rec, nil
		}
		accountIDArg = resolvedID
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO hdhive_checkin_history (account_id, checkin_date, trigger_type, mode, points_earned, status, dry_run, message, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, accountIDArg, checkinDate, rec.TriggerType, rec.Mode, rec.PointsEarned, rec.Status, dryInt, rec.Message, rec.CreatedAt)
	if err != nil {
		return HDHiveCheckinRecord{}, err
	}
	rec.ID, _ = res.LastInsertId()
	if rec.CheckinDate == "" && len(checkinDate) >= 10 {
		rec.CheckinDate = checkinDate[:10]
	}
	return rec, nil
}

func (s *Store) hasHDHiveCheckinForDate(ctx context.Context, accountIDs []string, checkinDate string) (bool, error) {
	if err := s.ensureReady(ctx); err != nil {
		return false, err
	}
	checkinDate = strings.TrimSpace(checkinDate)
	if len(checkinDate) > 10 {
		checkinDate = checkinDate[:10]
	}
	if checkinDate == "" || len(accountIDs) == 0 {
		return false, nil
	}
	cleanIDs := make([]string, 0, len(accountIDs))
	seen := make(map[string]struct{}, len(accountIDs))
	for _, raw := range accountIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) == 0 {
		return false, nil
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		for _, r := range s.memCheckins {
			if r.DryRun || r.Status == "dry_run" {
				continue
			}
			if _, ok := seen[strings.TrimSpace(r.AccountID)]; !ok {
				continue
			}
			if hdhiveRecordMatchesDate(r.CheckinDate, r.CreatedAt, checkinDate) {
				return true, nil
			}
		}
		return false, nil
	}
	placeholders := strings.Repeat("?,", len(cleanIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(cleanIDs)+3)
	for _, id := range cleanIDs {
		args = append(args, id)
	}
	args = append(args, checkinDate, checkinDate, checkinDate)
	query := fmt.Sprintf(`
		SELECT 1 FROM hdhive_checkin_history
		WHERE CAST(account_id AS TEXT) IN (%s)
		  AND COALESCE(dry_run, 0) = 0
		  AND COALESCE(status, '') != 'dry_run'
		  AND (
			checkin_date = ?
			OR substr(COALESCE(checkin_date, ''), 1, 10) = ?
			OR (COALESCE(checkin_date, '') = '' AND substr(COALESCE(created_at, ''), 1, 10) = ?)
		  )
		LIMIT 1
	`, placeholders)
	var exists int
	err := s.reader.QueryRowContext(ctx, query, args...).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return exists == 1, nil
}

func hdhiveRecordMatchesDate(checkinDate, createdAt, targetDate string) bool {
	cd := strings.TrimSpace(checkinDate)
	if len(cd) >= 10 {
		return cd[:10] == targetDate
	}
	ca := strings.TrimSpace(createdAt)
	if len(ca) >= 10 && ca[:10] == targetDate {
		return true
	}
	return false
}

func (s *Store) listHDHiveCheckins(ctx context.Context, limit int) ([]HDHiveCheckinRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		cp := make([]HDHiveCheckinRecord, len(s.memCheckins))
		copy(cp, s.memCheckins)
		sort.SliceStable(cp, func(i, j int) bool {
			if cp[i].CreatedAt != cp[j].CreatedAt {
				return cp[i].CreatedAt > cp[j].CreatedAt
			}
			return cp[i].ID > cp[j].ID
		})
		if len(cp) > limit {
			cp = cp[:limit]
		}
		return cp, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, COALESCE(CAST(account_id AS TEXT),'primary'), COALESCE(checkin_date,''),
		       COALESCE(trigger_type,''), COALESCE(mode,'normal'),
		       COALESCE(points_earned,0), COALESCE(status,''), COALESCE(dry_run,1),
		       COALESCE(message,''), COALESCE(created_at,'')
		FROM hdhive_checkin_history ORDER BY created_at DESC, id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HDHiveCheckinRecord, 0)
	for rows.Next() {
		var r HDHiveCheckinRecord
		var dryInt int
		if err := rows.Scan(&r.ID, &r.AccountID, &r.CheckinDate, &r.TriggerType, &r.Mode, &r.PointsEarned, &r.Status, &dryInt, &r.Message, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.DryRun = dryInt != 0
		r.PointsDelta = r.PointsEarned
		if len(r.CheckinDate) > 10 {
			r.CheckinDate = r.CheckinDate[:10]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) addEmbyRestart(ctx context.Context, rec EmbyRestartRecord) (EmbyRestartRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return EmbyRestartRecord{}, err
	}
	rec.CreatedAt = formatSQLiteTime(s.nowFn())
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memNextHistID++
		rec.ID = s.memNextHistID
		s.memRestarts = append([]EmbyRestartRecord{rec}, s.memRestarts...)
		return rec, nil
	}
	sucInt, dryInt := 0, 0
	if rec.Success {
		sucInt = 1
	}
	if rec.DryRun {
		dryInt = 1
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO emby_restart_history (time, server_id, mode, success, dry_run, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, rec.CreatedAt, rec.ServerID, rec.Mode, sucInt, dryInt, rec.Detail, rec.CreatedAt)
	if err != nil {
		return EmbyRestartRecord{}, err
	}
	rec.ID, _ = res.LastInsertId()
	return rec, nil
}

func (s *Store) listEmbyRestarts(ctx context.Context, limit int) ([]EmbyRestartRecord, error) {
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		n := len(s.memRestarts)
		if n > limit {
			n = limit
		}
		out := make([]EmbyRestartRecord, n)
		copy(out, s.memRestarts[:n])
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, COALESCE(server_id,'default'), COALESCE(mode,'manual'), COALESCE(success,0),
		       COALESCE(dry_run,1), COALESCE(detail,''), COALESCE(NULLIF(created_at,''), COALESCE(time,''))
		FROM emby_restart_history ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmbyRestartRecord, 0)
	for rows.Next() {
		var r EmbyRestartRecord
		var sucInt, dryInt int
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Mode, &sucInt, &dryInt, &r.Detail, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Success = sucInt != 0
		r.DryRun = dryInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func gapLedgerMemKey(slug string, season, episode int) string {
	return fmt.Sprintf("%s\x00%d\x00%d", strings.TrimSpace(slug), season, episode)
}

// filterUntransferredHDHiveGapEpisodes returns the subset of episodes that have
// not yet been unlocked/transferred for (slug, season), preventing repeat-unlock
// loops on ongoing cumulative shares while still allowing newly-aired episodes.
func (s *Store) filterUntransferredHDHiveGapEpisodes(ctx context.Context, slug string, season int, episodes []int) ([]int, error) {
	slug = strings.TrimSpace(slug)
	if s == nil || slug == "" || season <= 0 || len(episodes) == 0 {
		return episodes, nil
	}
	if err := s.ensureReady(ctx); err != nil {
		return nil, err
	}
	cleanEps := compactSortedInts(episodes)
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		var remaining []int
		for _, ep := range cleanEps {
			if ep <= 0 {
				continue
			}
			if _, done := s.memGapLedger[gapLedgerMemKey(slug, season, ep)]; !done {
				remaining = append(remaining, ep)
			}
		}
		return remaining, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT episode FROM hdhive_gap_episode_ledger
		WHERE slug = ? AND season = ?
	`, slug, season)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	done := make(map[int]struct{})
	for rows.Next() {
		var ep int
		if err := rows.Scan(&ep); err != nil {
			return nil, err
		}
		done[ep] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var remaining []int
	for _, ep := range cleanEps {
		if ep <= 0 {
			continue
		}
		if _, ok := done[ep]; !ok {
			remaining = append(remaining, ep)
		}
	}
	return remaining, nil
}

func (s *Store) recordHDHiveGapEpisodes(ctx context.Context, slug string, season int, episodes []int) error {
	slug = strings.TrimSpace(slug)
	if s == nil || slug == "" || season <= 0 || len(episodes) == 0 {
		return nil
	}
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	cleanEps := compactSortedInts(episodes)
	if s.writer == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if s.memGapLedger == nil {
			s.memGapLedger = make(map[string]struct{})
		}
		for _, ep := range cleanEps {
			if ep > 0 {
				s.memGapLedger[gapLedgerMemKey(slug, season, ep)] = struct{}{}
			}
		}
		return nil
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, ep := range cleanEps {
		if ep <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO hdhive_gap_episode_ledger (slug, season, episode, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(slug, season, episode) DO UPDATE SET updated_at = excluded.updated_at
		`, slug, season, ep, nowStr); err != nil {
			return err
		}
	}
	return tx.Commit()
}
