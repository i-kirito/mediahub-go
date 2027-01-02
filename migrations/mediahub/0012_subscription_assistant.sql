-- MediaHub core database: Native Subscription Assistant Enhanced (SAE v0.6.14 parity)
-- All timestamp columns use UTC RFC3339Nano text format.
-- NOTE: Does NOT alter content_subscriptions CHECK constraints.

CREATE TABLE IF NOT EXISTS subscription_assistant_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0,
    dry_run INTEGER NOT NULL DEFAULT 1,
    interval_minutes INTEGER NOT NULL DEFAULT 30,
    config_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL DEFAULT ''
);

INSERT OR IGNORE INTO subscription_assistant_config (id) VALUES (1);

CREATE TABLE IF NOT EXISTS subscription_lifecycle_states (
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
);

CREATE INDEX IF NOT EXISTS idx_sub_lifecycle_pause
    ON subscription_lifecycle_states (managed_paused, pause_reason, next_probe_at);

CREATE INDEX IF NOT EXISTS idx_sub_lifecycle_wash
    ON subscription_lifecycle_states (wash_entered_at);

CREATE TABLE IF NOT EXISTS subscription_completion_snapshots (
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
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_sub_completion_snap_sub
    ON subscription_completion_snapshots (subscription_id);

CREATE INDEX IF NOT EXISTS idx_sub_completion_snap_recheck
    ON subscription_completion_snapshots (expires_at, next_recheck_at);

CREATE TABLE IF NOT EXISTS subscription_episode_volatility (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
    tmdb_id INTEGER NOT NULL DEFAULT 0,
    season INTEGER NOT NULL DEFAULT 0,
    total_episodes INTEGER NOT NULL DEFAULT 0,
    aired_episodes INTEGER NOT NULL DEFAULT 0,
    undated_episodes INTEGER NOT NULL DEFAULT 0,
    observed_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_sub_ep_volatility_lookup
    ON subscription_episode_volatility (subscription_id, observed_at DESC);

CREATE TABLE IF NOT EXISTS subscription_deleted_fingerprints (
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
);

CREATE INDEX IF NOT EXISTS idx_sub_deleted_fp_lookup
    ON subscription_deleted_fingerprints (subscription_id, expires_at DESC);

CREATE INDEX IF NOT EXISTS idx_sub_deleted_fp_hash
    ON subscription_deleted_fingerprints (info_hash, expires_at DESC);

CREATE TABLE IF NOT EXISTS subscription_management_policies (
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
);

CREATE INDEX IF NOT EXISTS idx_sub_mgmt_policies_order
    ON subscription_management_policies (enabled DESC, priority ASC, id ASC);

CREATE TABLE IF NOT EXISTS subscription_recognition_audits (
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
);

CREATE INDEX IF NOT EXISTS idx_sub_recog_audits_recent
    ON subscription_recognition_audits (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_sub_recog_audits_sub
    ON subscription_recognition_audits (subscription_id, created_at DESC);

CREATE TABLE IF NOT EXISTS subscription_assistant_runs (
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
);

CREATE INDEX IF NOT EXISTS idx_sub_assistant_runs_started
    ON subscription_assistant_runs (started_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS tmdb_media_metadata_cache (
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
);

CREATE INDEX IF NOT EXISTS idx_tmdb_meta_cache_exp
    ON tmdb_media_metadata_cache (expires_at);
