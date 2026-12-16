-- MediaHub core database Stage 3 appended migration (append-only, compatible with legacy 133MB mediahub.db)
-- All timestamp columns use fixed-width UTC ISO TEXT (2006-01-02T15:04:05.000000000Z).
-- Legacy tables that already exist in mediahub.db (media_requests, announcements, plugin_state)
-- use CREATE TABLE IF NOT EXISTS with indexes strictly on legacy-compatible columns;
-- additive columns on legacy tables are safely migrated via PRAGMA table_info + ALTER TABLE at runtime.

-- ---------------- Community: Media Requests & Votes ----------------

CREATE TABLE IF NOT EXISTS media_requests (
    tmdb_id INTEGER NOT NULL,
    media_type TEXT NOT NULL DEFAULT 'movie',
    title TEXT NOT NULL DEFAULT '',
    year TEXT NOT NULL DEFAULT '',
    poster_path TEXT NOT NULL DEFAULT '',
    overview TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    season INTEGER NOT NULL DEFAULT 0,
    episodes TEXT NOT NULL DEFAULT '',
    request_type TEXT NOT NULL DEFAULT 'new',
    series_id TEXT NOT NULL DEFAULT '',
    reject_reason TEXT NOT NULL DEFAULT '',
    vote_count INTEGER NOT NULL DEFAULT 0,
    requested_by TEXT NOT NULL DEFAULT '',
    requested_by_name TEXT NOT NULL DEFAULT '',
    assignee_id TEXT NOT NULL DEFAULT '',
    assignee_name TEXT NOT NULL DEFAULT '',
    accepted_at TEXT NOT NULL DEFAULT '',
    sla_due_at TEXT NOT NULL DEFAULT '',
    sla_reminded_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (tmdb_id, season)
);

CREATE INDEX IF NOT EXISTS idx_media_requests_status
    ON media_requests (status);

CREATE INDEX IF NOT EXISTS idx_media_requests_status_created
    ON media_requests (status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_media_requests_type_created
    ON media_requests (request_type, created_at DESC);

CREATE TABLE IF NOT EXISTS media_request_votes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tmdb_id INTEGER NOT NULL,
    season INTEGER NOT NULL DEFAULT 0,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    UNIQUE (tmdb_id, season, user_id)
);

CREATE INDEX IF NOT EXISTS idx_media_request_votes_target
    ON media_request_votes (tmdb_id, season);

CREATE INDEX IF NOT EXISTS idx_media_request_votes_user
    ON media_request_votes (user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS hdhive_request_links (
    tmdb_id INTEGER NOT NULL,
    season INTEGER NOT NULL DEFAULT 0,
    media_type TEXT NOT NULL CHECK(media_type IN ('movie', 'tv')),
    media_url TEXT NOT NULL DEFAULT '',
    media_slug TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (tmdb_id, season)
);

-- ---------------- Community: Announcements, Messages & Feedback ----------------

CREATE TABLE IF NOT EXISTS announcements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title TEXT NOT NULL,
    content TEXT NOT NULL,
    is_active INTEGER NOT NULL DEFAULT 1,
    priority INTEGER NOT NULL DEFAULT 0,
    view_count INTEGER NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT '',
    created_by_name TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_announcements_active_priority
    ON announcements (is_active, priority DESC, id DESC);

CREATE TABLE IF NOT EXISTS user_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    sender_id TEXT NOT NULL DEFAULT 'system',
    sender_name TEXT NOT NULL DEFAULT '系统通知',
    category TEXT NOT NULL DEFAULT 'system',
    title TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL DEFAULT '',
    is_read INTEGER NOT NULL DEFAULT 0,
    read_at TEXT NOT NULL DEFAULT '',
    ref_type TEXT NOT NULL DEFAULT '',
    ref_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_user_messages_user_read
    ON user_messages (user_id, is_read, id DESC);

CREATE TABLE IF NOT EXISTS user_feedback (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    item_name TEXT NOT NULL DEFAULT '',
    issue_type TEXT NOT NULL DEFAULT 'other',
    description TEXT NOT NULL DEFAULT '',
    tmdb_id INTEGER NOT NULL DEFAULT 0,
    season INTEGER NOT NULL DEFAULT 0,
    poster_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'open',
    admin_reply TEXT NOT NULL DEFAULT '',
    replied_by TEXT NOT NULL DEFAULT '',
    replied_by_name TEXT NOT NULL DEFAULT '',
    replied_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_user_feedback_user
    ON user_feedback (user_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_user_feedback_status
    ON user_feedback (status, id DESC);

-- ---------------- Community: Points & MOMO Code Unlocks ----------------

CREATE TABLE IF NOT EXISTS user_points (
    user_id TEXT PRIMARY KEY,
    username TEXT NOT NULL DEFAULT '',
    balance INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0),
    total_earned INTEGER NOT NULL DEFAULT 0,
    total_spent INTEGER NOT NULL DEFAULT 0,
    streak_count INTEGER NOT NULL DEFAULT 0,
    last_checkin_date TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS point_transactions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    amount INTEGER NOT NULL,
    balance_after INTEGER NOT NULL,
    ref_type TEXT NOT NULL DEFAULT '',
    ref_id TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_point_transactions_user
    ON point_transactions (user_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_point_transactions_action
    ON point_transactions (action, created_at DESC);

CREATE TABLE IF NOT EXISTS momo_code_unlocks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    code TEXT NOT NULL,
    movie_id TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    points_cost INTEGER NOT NULL DEFAULT 0,
    pushed_count INTEGER NOT NULL DEFAULT 0,
    last_pushed_at TEXT NOT NULL DEFAULT '',
    last_push_path TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    UNIQUE (user_id, code)
);

CREATE INDEX IF NOT EXISTS idx_momo_code_unlocks_user
    ON momo_code_unlocks (user_id, created_at DESC);

-- ---------------- Plugins & SysOps Standard Tables ----------------

CREATE TABLE IF NOT EXISTS plugin_state (
    plugin_id TEXT PRIMARY KEY,
    enabled INTEGER NOT NULL DEFAULT 0,
    config TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS plugin_configs (
    plugin_id TEXT PRIMARY KEY,
    config_json TEXT NOT NULL DEFAULT '{}',
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS risk_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_key TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    max_concurrent INTEGER NOT NULL DEFAULT 3,
    action TEXT NOT NULL DEFAULT 'warn',
    enabled INTEGER NOT NULL DEFAULT 1,
    config_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_risk_rules_enabled
    ON risk_rules (enabled);

CREATE TABLE IF NOT EXISTS risk_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_key TEXT NOT NULL DEFAULT '',
    user_id TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL DEFAULT '',
    severity TEXT NOT NULL DEFAULT 'warn',
    reason TEXT NOT NULL DEFAULT '',
    details_json TEXT NOT NULL DEFAULT '{}',
    resolved INTEGER NOT NULL DEFAULT 0,
    resolved_by TEXT NOT NULL DEFAULT '',
    resolved_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_risk_events_user
    ON risk_events (user_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_risk_events_created
    ON risk_events (created_at DESC);

CREATE TABLE IF NOT EXISTS invite_codes (
    code TEXT PRIMARY KEY,
    days INTEGER NOT NULL DEFAULT 0,
    used_count INTEGER NOT NULL DEFAULT 0,
    max_uses INTEGER NOT NULL DEFAULT 1,
    status INTEGER NOT NULL DEFAULT 0,
    template_user_id TEXT NOT NULL DEFAULT '',
    invite_type TEXT NOT NULL DEFAULT 'register',
    routes TEXT NOT NULL DEFAULT '',
    route_mode TEXT NOT NULL DEFAULT 'block',
    req_free INTEGER NOT NULL DEFAULT 0,
    req_free_count INTEGER NOT NULL DEFAULT -1,
    used_by TEXT NOT NULL DEFAULT '',
    used_at TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_invite_codes_status
    ON invite_codes (status, created_at DESC);

CREATE TABLE IF NOT EXISTS user_expiries (
    user_id TEXT PRIMARY KEY,
    username TEXT NOT NULL DEFAULT '',
    expire_at TEXT NOT NULL DEFAULT '',
    is_vip INTEGER NOT NULL DEFAULT 0,
    admin_disabled INTEGER NOT NULL DEFAULT 0,
    grace_days INTEGER NOT NULL DEFAULT 0,
    last_notified_at TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    updated_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_user_expiries_expire_at
    ON user_expiries (expire_at);

CREATE TABLE IF NOT EXISTS users_meta (
    user_id TEXT PRIMARY KEY,
    expire_date TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    max_concurrent INTEGER NOT NULL DEFAULT 0,
    risk_level TEXT NOT NULL DEFAULT 'safe',
    is_vip INTEGER NOT NULL DEFAULT 0,
    points INTEGER NOT NULL DEFAULT 0,
    block_routes TEXT NOT NULL DEFAULT '',
    allow_routes TEXT NOT NULL DEFAULT '',
    remark TEXT NOT NULL DEFAULT '',
    admin_disabled INTEGER NOT NULL DEFAULT 0,
    req_free INTEGER NOT NULL DEFAULT 0,
    req_free_count INTEGER NOT NULL DEFAULT -1,
    tags TEXT NOT NULL DEFAULT '',
    admin_enabled_folders TEXT NOT NULL DEFAULT '',
    hidden_libraries TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);
