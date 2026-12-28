package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type store struct {
	reader *sql.DB
	writer *sql.DB
	cipher secretCipher
	nowFn  func() time.Time
}

func newStore(reader, writer *sql.DB, secretKey []byte, nowFn func() time.Time) *store {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &store{
		reader: reader,
		writer: writer,
		cipher: newSecretCipher(secretKey),
		nowFn:  nowFn,
	}
}

func (st *store) readDB() *sql.DB {
	if st == nil {
		return nil
	}
	if st.reader != nil {
		return st.reader
	}
	return st.writer
}

// EnsureSchema ensures all Phase 2 automation tables and disabled-by-default singleton rows exist.
func (st *store) EnsureSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	ddls := []string{
		`CREATE TABLE IF NOT EXISTS telegram_account_leases (
			name TEXT PRIMARY KEY,
			owner TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS telegram_automation_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			tasks_enabled INTEGER NOT NULL DEFAULT 0,
			tasks_stop_state TEXT NOT NULL DEFAULT '',
			tasks_stop_message TEXT NOT NULL DEFAULT '',
			keywords_enabled INTEGER NOT NULL DEFAULT 0,
			keywords_stop_state TEXT NOT NULL DEFAULT '',
			keywords_stop_message TEXT NOT NULL DEFAULT '',
			api_id_enc TEXT NOT NULL DEFAULT '',
			api_hash_enc TEXT NOT NULL DEFAULT '',
			session_string_enc TEXT NOT NULL DEFAULT '',
			proxy_url_enc TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT OR IGNORE INTO telegram_automation_config (id, tasks_enabled, keywords_enabled) VALUES (1, 0, 0)`,
		`CREATE TABLE IF NOT EXISTS telegram_scheduled_tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			target_peer_id INTEGER NOT NULL,
			target_access_hash INTEGER NOT NULL DEFAULT 0,
			target_username TEXT NOT NULL DEFAULT '',
			target_name TEXT NOT NULL DEFAULT '',
			target_type TEXT NOT NULL DEFAULT 'bot',
			message TEXT NOT NULL,
			schedule_type TEXT NOT NULL DEFAULT 'daily',
			daily_time TEXT NOT NULL DEFAULT '',
			interval_value INTEGER NOT NULL DEFAULT 60,
			interval_unit TEXT NOT NULL DEFAULT 'minutes',
			next_run_at TEXT NOT NULL DEFAULT '',
			last_daily_date TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 0,
			last_status TEXT NOT NULL DEFAULT '',
			last_message TEXT NOT NULL DEFAULT '',
			last_run_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_scheduled_tasks_enabled ON telegram_scheduled_tasks (enabled DESC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS telegram_scheduled_task_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id INTEGER NOT NULL DEFAULT 0,
			task_name TEXT NOT NULL DEFAULT '',
			target_name TEXT NOT NULL DEFAULT '',
			target_username TEXT NOT NULL DEFAULT '',
			trigger_mode TEXT NOT NULL DEFAULT 'cron',
			status TEXT NOT NULL DEFAULT 'success',
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_scheduled_task_history_task_id ON telegram_scheduled_task_history (task_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_scheduled_task_history_created ON telegram_scheduled_task_history (created_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS telegram_keyword_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			target_peer_id INTEGER NOT NULL,
			target_access_hash INTEGER NOT NULL DEFAULT 0,
			target_username TEXT NOT NULL DEFAULT '',
			target_name TEXT NOT NULL DEFAULT '',
			target_type TEXT NOT NULL DEFAULT 'group',
			keyword TEXT NOT NULL,
			match_type TEXT NOT NULL DEFAULT 'contains',
			response_text TEXT NOT NULL,
			cooldown_seconds INTEGER NOT NULL DEFAULT 30,
			numeric_threshold INTEGER NOT NULL DEFAULT 0,
			numeric_repeat INTEGER NOT NULL DEFAULT 0,
			threshold_armed INTEGER NOT NULL DEFAULT 1,
			last_observed_value INTEGER,
			priority INTEGER NOT NULL DEFAULT 100,
			enabled INTEGER NOT NULL DEFAULT 0,
			last_status TEXT NOT NULL DEFAULT '',
			last_message TEXT NOT NULL DEFAULT '',
			last_triggered_at TEXT NOT NULL DEFAULT '',
			last_run_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_keyword_rules_peer_priority ON telegram_keyword_rules (target_peer_id, enabled DESC, priority ASC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS telegram_keyword_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_id INTEGER NOT NULL DEFAULT 0,
			rule_name TEXT NOT NULL DEFAULT '',
			target_peer_id INTEGER NOT NULL,
			target_name TEXT NOT NULL DEFAULT '',
			target_username TEXT NOT NULL DEFAULT '',
			source_message_id INTEGER NOT NULL,
			match_type TEXT NOT NULL DEFAULT '',
			keyword TEXT NOT NULL DEFAULT '',
			matched_value TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'queued',
			message TEXT NOT NULL DEFAULT '',
			received_at TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '',
			completed_at TEXT NOT NULL DEFAULT '',
			UNIQUE(target_peer_id, source_message_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_keyword_history_rule_id ON telegram_keyword_history (rule_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_keyword_history_status_id ON telegram_keyword_history (status, id DESC)`,
		`CREATE TABLE IF NOT EXISTS wecom_ip_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER NOT NULL DEFAULT 0,
			cron_expr TEXT NOT NULL DEFAULT '*/10 * * * *',
			mode TEXT NOT NULL DEFAULT 'rotate',
			last_detected_ip TEXT NOT NULL DEFAULT '',
			previous_ip TEXT NOT NULL DEFAULT '',
			planned_ips_json TEXT NOT NULL DEFAULT '[]',
			cookiecloud_url TEXT NOT NULL DEFAULT '',
			cookiecloud_uuid_enc TEXT NOT NULL DEFAULT '',
			cookiecloud_password_enc TEXT NOT NULL DEFAULT '',
			webhook_url_enc TEXT NOT NULL DEFAULT '',
			alert_on_change INTEGER NOT NULL DEFAULT 1,
			last_checked_at TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT OR IGNORE INTO wecom_ip_config (id, enabled, cron_expr, mode, alert_on_change) VALUES (1, 0, '*/10 * * * *', 'rotate', 1)`,
		`CREATE TABLE IF NOT EXISTS wecom_ip_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			detected_ip TEXT NOT NULL DEFAULT '',
			previous_ip TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT 'rotate',
			planned_ips_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			votes_json TEXT NOT NULL DEFAULT '{}',
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_wecom_ip_history_created ON wecom_ip_history (created_at DESC, id DESC)`,
	}
	for _, ddl := range ddls {
		if _, err := st.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("automation ensure schema: %w", err)
		}
	}
	return nil
}

func (st *store) resolveSecretEnc(incoming string, clearFlag bool, existingPlain, existingRawEnc string) (string, error) {
	if clearFlag {
		return "", nil
	}
	if isPlaceholderSecret(incoming, existingPlain) {
		// Preserve raw ciphertext verbatim even when decryption failed!
		return existingRawEnc, nil
	}
	return st.cipher.encrypt(strings.TrimSpace(incoming))
}

func (st *store) resolveProxyEnc(incoming string, clearFlag bool, existingPlain, existingRawEnc string) (string, error) {
	if clearFlag {
		return "", nil
	}
	if isPlaceholderProxyURL(incoming, existingPlain) {
		return existingRawEnc, nil
	}
	return st.cipher.encrypt(strings.TrimSpace(incoming))
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ==================== Telegram Automation Config ====================

func (st *store) GetTelegramConfig(ctx context.Context) (*TelegramAutomationConfig, error) {
	db := st.readDB()
	if db == nil {
		return &TelegramAutomationConfig{}, nil
	}
	var (
		cfg        TelegramAutomationConfig
		tasksEn    int
		keywordsEn int
	)
	err := db.QueryRowContext(ctx, `
		SELECT tasks_enabled, tasks_stop_state, tasks_stop_message,
		       keywords_enabled, keywords_stop_state, keywords_stop_message,
		       api_id_enc, api_hash_enc, session_string_enc, proxy_url_enc, updated_at
		FROM telegram_automation_config WHERE id = 1
	`).Scan(
		&tasksEn, &cfg.TasksStopState, &cfg.TasksStopMessage,
		&keywordsEn, &cfg.KeywordsStopState, &cfg.KeywordsStopMessage,
		&cfg.rawAPIIDEnc, &cfg.rawAPIHashEnc, &cfg.rawSessionStringEnc,
		&cfg.rawProxyURLEnc, &cfg.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &TelegramAutomationConfig{}, nil
		}
		return nil, err
	}
	cfg.TasksEnabled = tasksEn != 0
	cfg.KeywordsEnabled = keywordsEn != 0
	if plain, ok := st.cipher.decrypt(cfg.rawAPIIDEnc); ok {
		cfg.APIID = plain
	} else {
		cfg.apiIDDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawAPIHashEnc); ok {
		cfg.APIHash = plain
	} else {
		cfg.apiHashDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawSessionStringEnc); ok {
		cfg.SessionString = plain
	} else {
		cfg.sessionDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawProxyURLEnc); ok {
		cfg.ProxyURL = plain
	} else {
		cfg.proxyURLDecErr = true
	}
	return &cfg, nil
}

func toTelegramConfigView(cfg TelegramAutomationConfig) TelegramConfigView {
	hasAPIID, maskAPIID := maskedViewSecret(cfg.APIID, cfg.rawAPIIDEnc, cfg.apiIDDecErr)
	hasAPIHash, maskAPIHash := maskedViewSecret(cfg.APIHash, cfg.rawAPIHashEnc, cfg.apiHashDecErr)
	hasSession, maskSession := maskedViewSecret(cfg.SessionString, cfg.rawSessionStringEnc, cfg.sessionDecErr)
	hasProxy, maskProxy := maskedViewProxyURL(cfg.ProxyURL, cfg.rawProxyURLEnc, cfg.proxyURLDecErr)
	return TelegramConfigView{
		TasksEnabled:        cfg.TasksEnabled,
		TasksStopState:      cfg.TasksStopState,
		TasksStopMessage:    cfg.TasksStopMessage,
		KeywordsEnabled:     cfg.KeywordsEnabled,
		KeywordsStopState:   cfg.KeywordsStopState,
		KeywordsStopMessage: cfg.KeywordsStopMessage,
		HasAPIID:            hasAPIID,
		APIIDMasked:         maskAPIID,
		HasAPIHash:          hasAPIHash,
		APIHashMasked:       maskAPIHash,
		HasSessionString:    hasSession,
		SessionStringMasked: maskSession,
		HasProxyURL:         hasProxy,
		ProxyURLMasked:      maskProxy,
		UpdatedAt:           cfg.UpdatedAt,
	}
}

func (st *store) UpdateTelegramConfig(ctx context.Context, req TelegramConfigUpdateRequest) (*TelegramAutomationConfig, error) {
	if st == nil || st.writer == nil {
		return nil, fmt.Errorf("%w: 存储未初始化", ErrInvalidArgument)
	}
	existing, err := st.GetTelegramConfig(ctx)
	if err != nil {
		return nil, err
	}
	next := *existing
	if req.TasksEnabled != nil {
		next.TasksEnabled = *req.TasksEnabled
		if *req.TasksEnabled && req.ClearTasksStop {
			next.TasksStopState = ""
			next.TasksStopMessage = ""
		}
	}
	if req.ClearTasksStop {
		next.TasksStopState = ""
		next.TasksStopMessage = ""
	}
	if req.KeywordsEnabled != nil {
		next.KeywordsEnabled = *req.KeywordsEnabled
		if *req.KeywordsEnabled && req.ClearKeywordsStop {
			next.KeywordsStopState = ""
			next.KeywordsStopMessage = ""
		}
	}
	if req.ClearKeywordsStop {
		next.KeywordsStopState = ""
		next.KeywordsStopMessage = ""
	}

	apiIDEnc, err := st.resolveSecretEnc(req.APIID, req.ClearAPIID, existing.APIID, existing.rawAPIIDEnc)
	if err != nil {
		return nil, err
	}
	apiHashEnc, err := st.resolveSecretEnc(req.APIHash, req.ClearAPIHash, existing.APIHash, existing.rawAPIHashEnc)
	if err != nil {
		return nil, err
	}
	sessionEnc, err := st.resolveSecretEnc(req.SessionString, req.ClearSessionString, existing.SessionString, existing.rawSessionStringEnc)
	if err != nil {
		return nil, err
	}
	proxyEnc, err := st.resolveProxyEnc(req.ProxyURL, req.ClearProxyURL, existing.ProxyURL, existing.rawProxyURLEnc)
	if err != nil {
		return nil, err
	}

	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err = st.writer.ExecContext(ctx, `
		INSERT INTO telegram_automation_config (
			id, tasks_enabled, tasks_stop_state, tasks_stop_message,
			keywords_enabled, keywords_stop_state, keywords_stop_message,
			api_id_enc, api_hash_enc, session_string_enc, proxy_url_enc, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			tasks_enabled = excluded.tasks_enabled,
			tasks_stop_state = excluded.tasks_stop_state,
			tasks_stop_message = excluded.tasks_stop_message,
			keywords_enabled = excluded.keywords_enabled,
			keywords_stop_state = excluded.keywords_stop_state,
			keywords_stop_message = excluded.keywords_stop_message,
			api_id_enc = excluded.api_id_enc,
			api_hash_enc = excluded.api_hash_enc,
			session_string_enc = excluded.session_string_enc,
			proxy_url_enc = excluded.proxy_url_enc,
			updated_at = excluded.updated_at
	`,
		boolToInt(next.TasksEnabled), next.TasksStopState, next.TasksStopMessage,
		boolToInt(next.KeywordsEnabled), next.KeywordsStopState, next.KeywordsStopMessage,
		apiIDEnc, apiHashEnc, sessionEnc, proxyEnc, now,
	)
	if err != nil {
		return nil, err
	}
	return st.GetTelegramConfig(ctx)
}

func (st *store) SetTasksSafetyStop(ctx context.Context, stopState, stopMessage string) error {
	if st == nil || st.writer == nil {
		return nil
	}
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_automation_config
		SET tasks_enabled = 0, tasks_stop_state = ?, tasks_stop_message = ?, updated_at = ?
		WHERE id = 1
	`, stopState, truncateRunes(stopMessage, 300), now)
	return err
}

func (st *store) SetKeywordsSafetyStop(ctx context.Context, stopState, stopMessage string) error {
	if st == nil || st.writer == nil {
		return nil
	}
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_automation_config
		SET keywords_enabled = 0, keywords_stop_state = ?, keywords_stop_message = ?, updated_at = ?
		WHERE id = 1
	`, stopState, truncateRunes(stopMessage, 300), now)
	return err
}

// ==================== Scheduled Tasks ====================

type rowScanner interface {
	Scan(dest ...any) error
}

func scanScheduledTask(sc rowScanner) (ScheduledTask, error) {
	var (
		t          ScheduledTask
		peerID     int64
		accessHash int64
		enabledInt int
	)
	err := sc.Scan(
		&t.ID, &t.Name, &peerID, &accessHash, &t.TargetUsername, &t.TargetName, &t.TargetType,
		&t.Message, &t.ScheduleType, &t.DailyTime, &t.IntervalValue, &t.IntervalUnit,
		&t.NextRunAt, &t.LastDailyDate, &enabledInt, &t.LastStatus, &t.LastMessage, &t.LastRunAt,
		&t.CreatedAt, &t.UpdatedAt,
	)
	t.TargetPeerID = Int64String(peerID)
	t.TargetAccessHash = Int64String(accessHash)
	t.Enabled = enabledInt != 0
	return t, err
}

func (st *store) ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	db := st.readDB()
	if db == nil {
		return []ScheduledTask{}, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, name, target_peer_id, target_access_hash, target_username, target_name, target_type,
		       message, schedule_type, daily_time, interval_value, interval_unit,
		       next_run_at, last_daily_date, enabled, last_status, last_message, last_run_at,
		       created_at, updated_at
		FROM telegram_scheduled_tasks
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ScheduledTask, 0)
	for rows.Next() {
		t, err := scanScheduledTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (st *store) GetScheduledTask(ctx context.Context, id int64) (*ScheduledTask, error) {
	db := st.readDB()
	if db == nil {
		return nil, ErrNotFound
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, name, target_peer_id, target_access_hash, target_username, target_name, target_type,
		       message, schedule_type, daily_time, interval_value, interval_unit,
		       next_run_at, last_daily_date, enabled, last_status, last_message, last_run_at,
		       created_at, updated_at
		FROM telegram_scheduled_tasks WHERE id = ?
	`, id)
	t, err := scanScheduledTask(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: 定时任务 %d 不存在", ErrNotFound, id)
		}
		return nil, err
	}
	return &t, nil
}

func (st *store) CreateScheduledTask(ctx context.Context, task ScheduledTask) (*ScheduledTask, error) {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO telegram_scheduled_tasks (
			name, target_peer_id, target_access_hash, target_username, target_name, target_type,
			message, schedule_type, daily_time, interval_value, interval_unit,
			next_run_at, last_daily_date, enabled, last_status, last_message, last_run_at,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', ?, ?)
	`,
		task.Name, int64(task.TargetPeerID), int64(task.TargetAccessHash), task.TargetUsername, task.TargetName, task.TargetType,
		task.Message, task.ScheduleType, task.DailyTime, task.IntervalValue, task.IntervalUnit,
		task.NextRunAt, task.LastDailyDate, boolToInt(task.Enabled), now, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return st.GetScheduledTask(ctx, id)
}

func (st *store) UpdateScheduledTask(ctx context.Context, id int64, task ScheduledTask) (*ScheduledTask, error) {
	if _, err := st.GetScheduledTask(ctx, id); err != nil {
		return nil, err
	}
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_scheduled_tasks
		SET name = ?, target_peer_id = ?, target_access_hash = ?, target_username = ?, target_name = ?, target_type = ?,
		    message = ?, schedule_type = ?, daily_time = ?, interval_value = ?, interval_unit = ?,
		    next_run_at = ?, last_daily_date = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`,
		task.Name, int64(task.TargetPeerID), int64(task.TargetAccessHash), task.TargetUsername, task.TargetName, task.TargetType,
		task.Message, task.ScheduleType, task.DailyTime, task.IntervalValue, task.IntervalUnit,
		task.NextRunAt, task.LastDailyDate, boolToInt(task.Enabled), now, id,
	)
	if err != nil {
		return nil, err
	}
	return st.GetScheduledTask(ctx, id)
}

func (st *store) DeleteScheduledTask(ctx context.Context, id int64) error {
	res, err := st.writer.ExecContext(ctx, `DELETE FROM telegram_scheduled_tasks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: 定时任务 %d 不存在", ErrNotFound, id)
	}
	return nil
}

func (st *store) UpdateScheduledTaskRunState(ctx context.Context, id int64, status, message, lastRunAt, nextRunAt, lastDailyDate string) error {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_scheduled_tasks
		SET last_status = ?, last_message = ?, last_run_at = ?, next_run_at = ?, last_daily_date = ?, updated_at = ?
		WHERE id = ?
	`, status, truncateRunes(message, 300), lastRunAt, nextRunAt, lastDailyDate, now, id)
	return err
}

func (st *store) InsertScheduledTaskHistory(ctx context.Context, h ScheduledTaskHistory) error {
	if h.CreatedAt == "" {
		h.CreatedAt = st.nowFn().UTC().Format(time.RFC3339Nano)
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO telegram_scheduled_task_history (
			task_id, task_name, target_name, target_username, trigger_mode, status, message, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, h.TaskID, h.TaskName, h.TargetName, h.TargetUsername, h.TriggerMode, h.Status, truncateRunes(h.Message, 300), h.CreatedAt)
	return err
}

func (st *store) ListScheduledTaskHistory(ctx context.Context, taskID int64, limit int) ([]ScheduledTaskHistory, error) {
	db := st.readDB()
	if db == nil {
		return []ScheduledTaskHistory{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if taskID > 0 {
		rows, err = db.QueryContext(ctx, `
			SELECT id, task_id, task_name, target_name, target_username, trigger_mode, status, message, created_at
			FROM telegram_scheduled_task_history
			WHERE task_id = ?
			ORDER BY id DESC LIMIT ?
		`, taskID, limit)
	} else {
		rows, err = db.QueryContext(ctx, `
			SELECT id, task_id, task_name, target_name, target_username, trigger_mode, status, message, created_at
			FROM telegram_scheduled_task_history
			ORDER BY id DESC LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ScheduledTaskHistory, 0)
	for rows.Next() {
		var h ScheduledTaskHistory
		if err := rows.Scan(&h.ID, &h.TaskID, &h.TaskName, &h.TargetName, &h.TargetUsername, &h.TriggerMode, &h.Status, &h.Message, &h.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ==================== Keyword Rules & History ====================

func scanKeywordRule(sc rowScanner) (KeywordRule, error) {
	var (
		r          KeywordRule
		peerID     int64
		accessHash int64
		repeatInt  int
		armedInt   int
		enabledInt int
		lastObs    sql.NullInt64
	)
	err := sc.Scan(
		&r.ID, &r.Name, &peerID, &accessHash, &r.TargetUsername, &r.TargetName, &r.TargetType,
		&r.Keyword, &r.MatchType, &r.ResponseText, &r.CooldownSeconds,
		&r.NumericThreshold, &repeatInt, &armedInt, &lastObs,
		&r.Priority, &enabledInt, &r.LastStatus, &r.LastMessage, &r.LastTriggeredAt, &r.LastRunAt,
		&r.CreatedAt, &r.UpdatedAt,
	)
	r.TargetPeerID = Int64String(peerID)
	r.TargetAccessHash = Int64String(accessHash)
	r.NumericRepeat = repeatInt != 0
	r.ThresholdArmed = armedInt != 0
	r.Enabled = enabledInt != 0
	if lastObs.Valid {
		v := lastObs.Int64
		r.LastObservedValue = &v
	}
	return r, err
}

// ListEnabledKeywordRulesByPeer returns ONLY enabled rules scoped to a non-zero target_peer_id.
// It explicitly refuses peerID == 0 to prevent any cross-chat rule leakage.
func (st *store) ListEnabledKeywordRulesByPeer(ctx context.Context, peerID int64) ([]KeywordRule, error) {
	db := st.readDB()
	if db == nil || peerID == 0 {
		return []KeywordRule{}, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, name, target_peer_id, target_access_hash, target_username, target_name, target_type,
		       keyword, match_type, response_text, cooldown_seconds,
		       numeric_threshold, numeric_repeat, threshold_armed, last_observed_value,
		       priority, enabled, last_status, last_message, last_triggered_at, last_run_at,
		       created_at, updated_at
		FROM telegram_keyword_rules
		WHERE target_peer_id = ? AND enabled = 1
		ORDER BY priority ASC, id ASC
	`, peerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]KeywordRule, 0)
	for rows.Next() {
		r, err := scanKeywordRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (st *store) ListKeywordRules(ctx context.Context, peerID int64, onlyEnabled bool) ([]KeywordRule, error) {
	db := st.readDB()
	if db == nil {
		return []KeywordRule{}, nil
	}
	query := `
		SELECT id, name, target_peer_id, target_access_hash, target_username, target_name, target_type,
		       keyword, match_type, response_text, cooldown_seconds,
		       numeric_threshold, numeric_repeat, threshold_armed, last_observed_value,
		       priority, enabled, last_status, last_message, last_triggered_at, last_run_at,
		       created_at, updated_at
		FROM telegram_keyword_rules
	`
	var args []any
	var conds []string
	if peerID != 0 {
		conds = append(conds, "target_peer_id = ?")
		args = append(args, peerID)
	}
	if onlyEnabled {
		conds = append(conds, "enabled = 1")
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY priority ASC, id ASC"

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]KeywordRule, 0)
	for rows.Next() {
		r, err := scanKeywordRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (st *store) GetKeywordRule(ctx context.Context, id int64) (*KeywordRule, error) {
	db := st.readDB()
	if db == nil {
		return nil, ErrNotFound
	}
	row := db.QueryRowContext(ctx, `
		SELECT id, name, target_peer_id, target_access_hash, target_username, target_name, target_type,
		       keyword, match_type, response_text, cooldown_seconds,
		       numeric_threshold, numeric_repeat, threshold_armed, last_observed_value,
		       priority, enabled, last_status, last_message, last_triggered_at, last_run_at,
		       created_at, updated_at
		FROM telegram_keyword_rules WHERE id = ?
	`, id)
	r, err := scanKeywordRule(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: 关键词规则 %d 不存在", ErrNotFound, id)
		}
		return nil, err
	}
	return &r, nil
}

func (st *store) CreateKeywordRule(ctx context.Context, rule KeywordRule) (*KeywordRule, error) {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO telegram_keyword_rules (
			name, target_peer_id, target_access_hash, target_username, target_name, target_type,
			keyword, match_type, response_text, cooldown_seconds,
			numeric_threshold, numeric_repeat, threshold_armed, last_observed_value,
			priority, enabled, last_status, last_message, last_triggered_at, last_run_at,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, NULL, ?, ?, '', '', '', '', ?, ?)
	`,
		rule.Name, int64(rule.TargetPeerID), int64(rule.TargetAccessHash), rule.TargetUsername, rule.TargetName, rule.TargetType,
		rule.Keyword, rule.MatchType, rule.ResponseText, rule.CooldownSeconds,
		rule.NumericThreshold, boolToInt(rule.NumericRepeat),
		rule.Priority, boolToInt(rule.Enabled), now, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return st.GetKeywordRule(ctx, id)
}

func (st *store) UpdateKeywordRule(ctx context.Context, id int64, rule KeywordRule) (*KeywordRule, error) {
	existing, err := st.GetKeywordRule(ctx, id)
	if err != nil {
		return nil, err
	}
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	// Preserve armed state unless match type, threshold, keyword, or target peer changed for a numeric_gte rule.
	armed := existing.ThresholdArmed
	if rule.MatchType == "numeric_gte" && (existing.MatchType != rule.MatchType ||
		existing.NumericThreshold != rule.NumericThreshold ||
		existing.Keyword != rule.Keyword ||
		existing.TargetPeerID != rule.TargetPeerID) {
		armed = true
	}
	_, err = st.writer.ExecContext(ctx, `
		UPDATE telegram_keyword_rules
		SET name = ?, target_peer_id = ?, target_access_hash = ?, target_username = ?, target_name = ?, target_type = ?,
		    keyword = ?, match_type = ?, response_text = ?, cooldown_seconds = ?,
		    numeric_threshold = ?, numeric_repeat = ?, threshold_armed = ?,
		    priority = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`,
		rule.Name, int64(rule.TargetPeerID), int64(rule.TargetAccessHash), rule.TargetUsername, rule.TargetName, rule.TargetType,
		rule.Keyword, rule.MatchType, rule.ResponseText, rule.CooldownSeconds,
		rule.NumericThreshold, boolToInt(rule.NumericRepeat), boolToInt(armed),
		rule.Priority, boolToInt(rule.Enabled), now, id,
	)
	if err != nil {
		return nil, err
	}
	return st.GetKeywordRule(ctx, id)
}

func (st *store) DeleteKeywordRule(ctx context.Context, id int64) error {
	res, err := st.writer.ExecContext(ctx, `DELETE FROM telegram_keyword_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: 关键词规则 %d 不存在", ErrNotFound, id)
	}
	return nil
}

func (st *store) ReorderKeywordRules(ctx context.Context, orderedIDs []int64) error {
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	for i, id := range orderedIDs {
		if _, err := tx.ExecContext(ctx,
			`UPDATE telegram_keyword_rules SET priority = ?, updated_at = ? WHERE id = ?`,
			(i+1)*10, now, id,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (st *store) UpdateKeywordRuleThresholdState(ctx context.Context, id int64, armed bool, observed *int64, status, message, lastRunAt string) error {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	var obsVal any
	if observed != nil {
		obsVal = *observed
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_keyword_rules
		SET threshold_armed = ?, last_observed_value = COALESCE(?, last_observed_value),
		    last_status = ?, last_message = ?, last_run_at = ?, updated_at = ?
		WHERE id = ?
	`, boolToInt(armed), obsVal, status, truncateRunes(message, 300), lastRunAt, now, id)
	return err
}

func (st *store) UpdateKeywordRuleDispatchResult(ctx context.Context, id int64, status, message, triggeredAt, runAt string) error {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	if triggeredAt != "" {
		_, err := st.writer.ExecContext(ctx, `
			UPDATE telegram_keyword_rules
			SET last_status = ?, last_message = ?, last_triggered_at = ?, last_run_at = ?, updated_at = ?
			WHERE id = ?
		`, status, truncateRunes(message, 300), triggeredAt, runAt, now, id)
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_keyword_rules
		SET last_status = ?, last_message = ?, last_run_at = ?, updated_at = ?
		WHERE id = ?
	`, status, truncateRunes(message, 300), runAt, now, id)
	return err
}

// ReserveKeywordDispatch atomically reserves cooldown (last_triggered_at) and optional one-shot
// disarm state before queuing so burst messages cannot bypass cooldown or double-trigger.
func (st *store) ReserveKeywordDispatch(ctx context.Context, id int64, disarm bool, reservedTriggeredAt string) error {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	if disarm {
		_, err := st.writer.ExecContext(ctx, `
			UPDATE telegram_keyword_rules
			SET threshold_armed = 0, last_triggered_at = ?, last_run_at = ?, updated_at = ?
			WHERE id = ?
		`, reservedTriggeredAt, reservedTriggeredAt, now, id)
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_keyword_rules
		SET last_triggered_at = ?, last_run_at = ?, updated_at = ?
		WHERE id = ?
	`, reservedTriggeredAt, reservedTriggeredAt, now, id)
	return err
}

// RollbackKeywordReservation restores threshold_armed and previous last_triggered_at when
// a queued dispatch fails, is dropped on queue-full, or is aborted on safety stop.
func (st *store) RollbackKeywordReservation(ctx context.Context, id int64, restoreArmed bool, reservedTriggeredAt, prevTriggeredAt, status, message string) error {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	if restoreArmed {
		_, err := st.writer.ExecContext(ctx, `
			UPDATE telegram_keyword_rules
			SET threshold_armed = CASE WHEN last_triggered_at = ? THEN 1 ELSE threshold_armed END,
			    last_triggered_at = CASE WHEN last_triggered_at = ? THEN ? ELSE last_triggered_at END,
			    last_status = ?, last_message = ?, updated_at = ?
			WHERE id = ?
		`, reservedTriggeredAt, reservedTriggeredAt, prevTriggeredAt, status, truncateRunes(message, 300), now, id)
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_keyword_rules
		SET last_triggered_at = CASE WHEN last_triggered_at = ? THEN ? ELSE last_triggered_at END,
		    last_status = ?, last_message = ?, updated_at = ?
		WHERE id = ?
	`, reservedTriggeredAt, prevTriggeredAt, status, truncateRunes(message, 300), now, id)
	return err
}

func (st *store) InsertKeywordHistory(ctx context.Context, h KeywordHistory) (int64, bool, error) {
	if h.ReceivedAt == "" {
		h.ReceivedAt = st.nowFn().UTC().Format(time.RFC3339Nano)
	}
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO telegram_keyword_history (
			rule_id, rule_name, target_peer_id, target_name, target_username, source_message_id,
			match_type, keyword, matched_value, status, message, received_at, started_at, completed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		h.RuleID, h.RuleName, int64(h.TargetPeerID), h.TargetName, h.TargetUsername, h.SourceMessageID,
		h.MatchType, h.Keyword, truncateRunes(h.MatchedValue, 200), h.Status, truncateRunes(h.Message, 300),
		h.ReceivedAt, h.StartedAt, h.CompletedAt,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return 0, true, nil
		}
		return 0, false, err
	}
	id, err := res.LastInsertId()
	return id, false, err
}

func (st *store) UpdateKeywordHistoryStatus(ctx context.Context, id int64, status, message, startedAt, completedAt string) error {
	_, err := st.writer.ExecContext(ctx, `
		UPDATE telegram_keyword_history
		SET status = ?, message = ?,
		    started_at = CASE WHEN ? != '' THEN ? ELSE started_at END,
		    completed_at = CASE WHEN ? != '' THEN ? ELSE completed_at END
		WHERE id = ?
	`, status, truncateRunes(message, 300), startedAt, startedAt, completedAt, completedAt, id)
	return err
}

func (st *store) ListKeywordHistory(ctx context.Context, ruleID, peerID int64, status string, limit int) ([]KeywordHistory, error) {
	db := st.readDB()
	if db == nil {
		return []KeywordHistory{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `
		SELECT id, rule_id, rule_name, target_peer_id, target_name, target_username, source_message_id,
		       match_type, keyword, matched_value, status, message, received_at, started_at, completed_at
		FROM telegram_keyword_history
	`
	var conds []string
	var args []any
	if ruleID > 0 {
		conds = append(conds, "rule_id = ?")
		args = append(args, ruleID)
	}
	if peerID != 0 {
		conds = append(conds, "target_peer_id = ?")
		args = append(args, peerID)
	}
	if s := strings.TrimSpace(status); s != "" {
		conds = append(conds, "status = ?")
		args = append(args, s)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]KeywordHistory, 0)
	for rows.Next() {
		var (
			h      KeywordHistory
			peerID int64
		)
		if err := rows.Scan(
			&h.ID, &h.RuleID, &h.RuleName, &peerID, &h.TargetName, &h.TargetUsername, &h.SourceMessageID,
			&h.MatchType, &h.Keyword, &h.MatchedValue, &h.Status, &h.Message, &h.ReceivedAt, &h.StartedAt, &h.CompletedAt,
		); err != nil {
			return nil, err
		}
		h.TargetPeerID = Int64String(peerID)
		out = append(out, h)
	}
	return out, rows.Err()
}

// ==================== WeCom IP Config & History ====================

func (st *store) GetWeComIPConfig(ctx context.Context) (*WeComIPConfig, error) {
	db := st.readDB()
	if db == nil {
		return &WeComIPConfig{
			CronExpr:      DefaultWeComCron,
			Mode:          DefaultWeComMode,
			PlannedIPs:    []string{},
			AlertOnChange: true,
		}, nil
	}
	var (
		cfg          WeComIPConfig
		enabledInt   int
		alertInt     int
		plannedJSON  string
	)
	err := db.QueryRowContext(ctx, `
		SELECT enabled, cron_expr, mode, last_detected_ip, previous_ip, planned_ips_json,
		       cookiecloud_url, cookiecloud_uuid_enc, cookiecloud_password_enc, webhook_url_enc,
		       alert_on_change, last_checked_at, last_status, last_error, updated_at
		FROM wecom_ip_config WHERE id = 1
	`).Scan(
		&enabledInt, &cfg.CronExpr, &cfg.Mode, &cfg.LastDetectedIP, &cfg.PreviousIP, &plannedJSON,
		&cfg.CookieCloudURL, &cfg.rawCookieCloudUUIDEnc, &cfg.rawCookieCloudPasswordEnc, &cfg.rawWebhookURLEnc,
		&alertInt, &cfg.LastCheckedAt, &cfg.LastStatus, &cfg.LastError, &cfg.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &WeComIPConfig{
				CronExpr:      DefaultWeComCron,
				Mode:          DefaultWeComMode,
				PlannedIPs:    []string{},
				AlertOnChange: true,
			}, nil
		}
		return nil, err
	}
	cfg.Enabled = enabledInt != 0
	cfg.AlertOnChange = alertInt != 0
	if cfg.CronExpr == "" {
		cfg.CronExpr = DefaultWeComCron
	}
	if cfg.Mode == "" {
		cfg.Mode = DefaultWeComMode
	}
	cfg.PlannedIPs = []string{}
	if strings.TrimSpace(plannedJSON) != "" {
		_ = json.Unmarshal([]byte(plannedJSON), &cfg.PlannedIPs)
	}
	if plain, ok := st.cipher.decrypt(cfg.rawCookieCloudUUIDEnc); ok {
		cfg.CookieCloudUUID = plain
	} else {
		cfg.cookieCloudUUIDDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawCookieCloudPasswordEnc); ok {
		cfg.CookieCloudPassword = plain
	} else {
		cfg.cookieCloudPasswordDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawWebhookURLEnc); ok {
		cfg.WebhookURL = plain
	} else {
		cfg.webhookURLDecErr = true
	}
	return &cfg, nil
}

func toWeComIPConfigView(cfg WeComIPConfig) WeComIPConfigView {
	hasUUID, maskUUID := maskedViewSecret(cfg.CookieCloudUUID, cfg.rawCookieCloudUUIDEnc, cfg.cookieCloudUUIDDecErr)
	hasPass, maskPass := maskedViewSecret(cfg.CookieCloudPassword, cfg.rawCookieCloudPasswordEnc, cfg.cookieCloudPasswordDecErr)
	hasWebhook, maskWebhook := maskedViewSecret(cfg.WebhookURL, cfg.rawWebhookURLEnc, cfg.webhookURLDecErr)
	planned := cfg.PlannedIPs
	if planned == nil {
		planned = []string{}
	}
	return WeComIPConfigView{
		Enabled:                   cfg.Enabled,
		CronExpr:                  cfg.CronExpr,
		Mode:                      cfg.Mode,
		LastDetectedIP:            cfg.LastDetectedIP,
		PreviousIP:                cfg.PreviousIP,
		PlannedIPs:                planned,
		CookieCloudURL:            cfg.CookieCloudURL,
		HasCookieCloudUUID:        hasUUID,
		CookieCloudUUIDMasked:     maskUUID,
		HasCookieCloudPassword:    hasPass,
		CookieCloudPasswordMasked: maskPass,
		HasWebhookURL:             hasWebhook,
		WebhookURLMasked:          maskWebhook,
		AlertOnChange:             cfg.AlertOnChange,
		LastCheckedAt:             cfg.LastCheckedAt,
		LastStatus:                cfg.LastStatus,
		LastError:                 cfg.LastError,
		UpdatedAt:                 cfg.UpdatedAt,
	}
}

func (st *store) UpdateWeComIPConfig(ctx context.Context, req WeComIPConfigUpdateRequest) (*WeComIPConfig, error) {
	if st == nil || st.writer == nil {
		return nil, fmt.Errorf("%w: 存储未初始化", ErrInvalidArgument)
	}
	existing, err := st.GetWeComIPConfig(ctx)
	if err != nil {
		return nil, err
	}
	next := *existing
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.CronExpr != nil {
		next.CronExpr = strings.TrimSpace(*req.CronExpr)
	}
	if req.Mode != nil {
		next.Mode = strings.ToLower(strings.TrimSpace(*req.Mode))
	}
	if req.HasPlannedIPs || req.PlannedIPs != nil {
		next.PlannedIPs = ParseIPList(strings.Join(req.PlannedIPs, ";"))
	}
	if req.CookieCloudURL != nil {
		next.CookieCloudURL = strings.TrimSpace(*req.CookieCloudURL)
	}
	if req.AlertOnChange != nil {
		next.AlertOnChange = *req.AlertOnChange
	}

	uuidEnc, err := st.resolveSecretEnc(req.CookieCloudUUID, req.ClearCookieCloudUUID, existing.CookieCloudUUID, existing.rawCookieCloudUUIDEnc)
	if err != nil {
		return nil, err
	}
	passEnc, err := st.resolveSecretEnc(req.CookieCloudPassword, req.ClearCookieCloudPassword, existing.CookieCloudPassword, existing.rawCookieCloudPasswordEnc)
	if err != nil {
		return nil, err
	}
	webhookEnc, err := st.resolveSecretEnc(req.WebhookURL, req.ClearWebhookURL, existing.WebhookURL, existing.rawWebhookURLEnc)
	if err != nil {
		return nil, err
	}

	plannedJSON, _ := json.Marshal(next.PlannedIPs)
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err = st.writer.ExecContext(ctx, `
		INSERT INTO wecom_ip_config (
			id, enabled, cron_expr, mode, last_detected_ip, previous_ip, planned_ips_json,
			cookiecloud_url, cookiecloud_uuid_enc, cookiecloud_password_enc, webhook_url_enc,
			alert_on_change, last_checked_at, last_status, last_error, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			cron_expr = excluded.cron_expr,
			mode = excluded.mode,
			planned_ips_json = excluded.planned_ips_json,
			cookiecloud_url = excluded.cookiecloud_url,
			cookiecloud_uuid_enc = excluded.cookiecloud_uuid_enc,
			cookiecloud_password_enc = excluded.cookiecloud_password_enc,
			webhook_url_enc = excluded.webhook_url_enc,
			alert_on_change = excluded.alert_on_change,
			updated_at = excluded.updated_at
	`,
		boolToInt(next.Enabled), next.CronExpr, next.Mode, next.LastDetectedIP, next.PreviousIP, string(plannedJSON),
		next.CookieCloudURL, uuidEnc, passEnc, webhookEnc,
		boolToInt(next.AlertOnChange), next.LastCheckedAt, next.LastStatus, next.LastError, now,
	)
	if err != nil {
		return nil, err
	}
	return st.GetWeComIPConfig(ctx)
}

func (st *store) UpdateWeComIPCheckSuccess(ctx context.Context, detectedIP, previousIP string, planned []string, checkedAt, status string) error {
	plannedJSON, _ := json.Marshal(planned)
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE wecom_ip_config
		SET last_detected_ip = ?, previous_ip = ?, planned_ips_json = ?,
		    last_checked_at = ?, last_status = ?, last_error = '', updated_at = ?
		WHERE id = 1
	`, detectedIP, previousIP, string(plannedJSON), checkedAt, status, now)
	return err
}

func (st *store) UpdateWeComIPCheckFailure(ctx context.Context, checkedAt, errMsg string) error {
	now := st.nowFn().UTC().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE wecom_ip_config
		SET last_checked_at = ?, last_status = 'failed', last_error = ?, updated_at = ?
		WHERE id = 1
	`, checkedAt, truncateRunes(errMsg, 300), now)
	return err
}

func (st *store) InsertWeComIPHistory(ctx context.Context, h WeComIPHistory) error {
	if h.CreatedAt == "" {
		h.CreatedAt = st.nowFn().UTC().Format(time.RFC3339Nano)
	}
	planned := h.PlannedIPs
	if planned == nil {
		planned = []string{}
	}
	votes := h.Votes
	if votes == nil {
		votes = map[string]int{}
	}
	plannedJSON, _ := json.Marshal(planned)
	votesJSON, _ := json.Marshal(votes)
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO wecom_ip_history (
			detected_ip, previous_ip, mode, planned_ips_json, status, votes_json, message, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, h.DetectedIP, h.PreviousIP, h.Mode, string(plannedJSON), h.Status, string(votesJSON), truncateRunes(h.Message, 300), h.CreatedAt)
	return err
}

func (st *store) ListWeComIPHistory(ctx context.Context, limit int) ([]WeComIPHistory, error) {
	db := st.readDB()
	if db == nil {
		return []WeComIPHistory{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, detected_ip, previous_ip, mode, planned_ips_json, status, votes_json, message, created_at
		FROM wecom_ip_history
		ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WeComIPHistory, 0)
	for rows.Next() {
		var (
			h           WeComIPHistory
			plannedJSON string
			votesJSON   string
		)
		if err := rows.Scan(&h.ID, &h.DetectedIP, &h.PreviousIP, &h.Mode, &plannedJSON, &h.Status, &votesJSON, &h.Message, &h.CreatedAt); err != nil {
			return nil, err
		}
		h.PlannedIPs = []string{}
		_ = json.Unmarshal([]byte(plannedJSON), &h.PlannedIPs)
		h.Votes = map[string]int{}
		_ = json.Unmarshal([]byte(votesJSON), &h.Votes)
		out = append(out, h)
	}
	return out, rows.Err()
}
