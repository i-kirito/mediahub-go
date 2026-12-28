-- MediaHub core database SubX Phase 2 Automation additive migration (idempotent, zero breaking changes)
-- All timestamp columns use UTC RFC3339Nano text format.
-- Safe defaults: ALL automation toggles start disabled (0) with ZERO embedded credentials.

CREATE TABLE IF NOT EXISTS telegram_account_leases (
    name TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS telegram_automation_config (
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
);

INSERT OR IGNORE INTO telegram_automation_config (
    id, tasks_enabled, keywords_enabled
) VALUES (1, 0, 0);

CREATE TABLE IF NOT EXISTS telegram_scheduled_tasks (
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
);

CREATE INDEX IF NOT EXISTS idx_telegram_scheduled_tasks_enabled
    ON telegram_scheduled_tasks (enabled DESC, id ASC);

CREATE TABLE IF NOT EXISTS telegram_scheduled_task_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id INTEGER NOT NULL DEFAULT 0,
    task_name TEXT NOT NULL DEFAULT '',
    target_name TEXT NOT NULL DEFAULT '',
    target_username TEXT NOT NULL DEFAULT '',
    trigger_mode TEXT NOT NULL DEFAULT 'cron',
    status TEXT NOT NULL DEFAULT 'success',
    message TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_telegram_scheduled_task_history_task_id
    ON telegram_scheduled_task_history (task_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_telegram_scheduled_task_history_created
    ON telegram_scheduled_task_history (created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS telegram_keyword_rules (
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
);

CREATE INDEX IF NOT EXISTS idx_telegram_keyword_rules_peer_priority
    ON telegram_keyword_rules (target_peer_id, enabled DESC, priority ASC, id ASC);

CREATE TABLE IF NOT EXISTS telegram_keyword_history (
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
);

CREATE INDEX IF NOT EXISTS idx_telegram_keyword_history_rule_id
    ON telegram_keyword_history (rule_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_telegram_keyword_history_status_id
    ON telegram_keyword_history (status, id DESC);

CREATE TABLE IF NOT EXISTS wecom_ip_config (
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
);

INSERT OR IGNORE INTO wecom_ip_config (
    id, enabled, cron_expr, mode, alert_on_change
) VALUES (1, 0, '*/10 * * * *', 'rotate', 1);

CREATE TABLE IF NOT EXISTS wecom_ip_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    detected_ip TEXT NOT NULL DEFAULT '',
    previous_ip TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT 'rotate',
    planned_ips_json TEXT NOT NULL DEFAULT '[]',
    status TEXT NOT NULL DEFAULT '',
    votes_json TEXT NOT NULL DEFAULT '{}',
    message TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_wecom_ip_history_created
    ON wecom_ip_history (created_at DESC, id DESC);
