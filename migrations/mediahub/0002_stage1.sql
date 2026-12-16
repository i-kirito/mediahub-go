-- MediaHub core database Stage 1 appended migration (append-only, compatible with legacy mediahub.db)

CREATE TABLE IF NOT EXISTS sessions (
    session_id TEXT PRIMARY KEY,
    data TEXT NOT NULL DEFAULT '{}',
    created_at REAL NOT NULL,
    expires_at REAL NOT NULL,
    signature TEXT NOT NULL DEFAULT '',
    user_id TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires
    ON sessions (expires_at);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id
    ON sessions (user_id);

CREATE TABLE IF NOT EXISTS api_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL,
    token TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    expires_at TEXT,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at TEXT,
    token_hash TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_api_tokens_hash
    ON api_tokens (token_hash);

CREATE INDEX IF NOT EXISTS idx_api_tokens_token
    ON api_tokens (token);

CREATE INDEX IF NOT EXISTS idx_api_tokens_user
    ON api_tokens (user_id);

CREATE TABLE IF NOT EXISTS auth_totp_secrets (
    user_id TEXT PRIMARY KEY,
    username TEXT NOT NULL DEFAULT '',
    secret TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_auth_totp_secrets_username
    ON auth_totp_secrets (username);

CREATE TABLE IF NOT EXISTS notify_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    notify_type TEXT NOT NULL UNIQUE,
    notify_name TEXT NOT NULL,
    channels TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1,
    config TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_notify_rules_enabled
    ON notify_rules (enabled);

CREATE TABLE IF NOT EXISTS notify_delete_queue (
    chat_id TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    due_at REAL NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'library_notify',
    bot_token_key TEXT NOT NULL DEFAULT 'tg_bot_token',
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (chat_id, message_id)
);

CREATE INDEX IF NOT EXISTS idx_notify_delete_queue_due_at
    ON notify_delete_queue (due_at);

CREATE TABLE IF NOT EXISTS dashboard_layout (
    user_id TEXT PRIMARY KEY,
    layout_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS system_settings (
    key TEXT PRIMARY KEY,
    value_json TEXT NOT NULL DEFAULT '{}',
    category TEXT NOT NULL DEFAULT 'general',
    description TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_system_settings_category
    ON system_settings (category);
