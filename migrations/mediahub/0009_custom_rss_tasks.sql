-- MediaHub core database Custom RSS & Quality Wash Tasks additive migration (idempotent)
-- Migrates MoviePilot RssQualitySubscribe v1.2.0 and RssSubscribe v2.1 natively into ptsub.
-- All timestamp columns use UTC RFC3339Nano text format.

CREATE TABLE IF NOT EXISTS pt_custom_rss_tasks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    mode TEXT NOT NULL DEFAULT 'quality_wash' CHECK(mode IN ('quality_wash', 'custom_subscribe')),
    enabled INTEGER NOT NULL DEFAULT 0,
    cron_expr TEXT NOT NULL DEFAULT '*/30 * * * *',
    rss_urls_enc TEXT NOT NULL DEFAULT '',
    rss_url_count INTEGER NOT NULL DEFAULT 0,
    rss_urls_masked TEXT NOT NULL DEFAULT '',
    site_id INTEGER DEFAULT NULL,
    include_regex TEXT NOT NULL DEFAULT '',
    exclude_regex TEXT NOT NULL DEFAULT '',
    size_range TEXT NOT NULL DEFAULT '',
    use_proxy INTEGER NOT NULL DEFAULT 0,
    notify_enabled INTEGER NOT NULL DEFAULT 1,
    use_filter INTEGER NOT NULL DEFAULT 1,
    action TEXT NOT NULL DEFAULT 'download' CHECK(action IN ('download', 'subscribe')),
    client_id INTEGER DEFAULT NULL,
    save_path TEXT NOT NULL DEFAULT '',
    category TEXT NOT NULL DEFAULT '',
    policy_json TEXT NOT NULL DEFAULT '{}',
    last_run_at TEXT NOT NULL DEFAULT '',
    last_status TEXT NOT NULL DEFAULT '',
    last_message TEXT NOT NULL DEFAULT '',
    last_downloaded_count INTEGER NOT NULL DEFAULT 0,
    last_skipped_count INTEGER NOT NULL DEFAULT 0,
    last_media_groups INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_tasks_enabled
    ON pt_custom_rss_tasks (enabled DESC, id ASC);

CREATE TABLE IF NOT EXISTS pt_custom_rss_records (
    task_id INTEGER NOT NULL,
    media_key TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    tmdb_id INTEGER NOT NULL DEFAULT 0,
    media_type TEXT NOT NULL DEFAULT '',
    season INTEGER NOT NULL DEFAULT 0,
    slot TEXT NOT NULL DEFAULT '',
    quality_score_version INTEGER NOT NULL DEFAULT 2,
    best_priority INTEGER NOT NULL DEFAULT -1,
    best_upgrade_priority INTEGER NOT NULL DEFAULT -1,
    best_torrent_title TEXT NOT NULL DEFAULT '',
    best_size_bytes INTEGER NOT NULL DEFAULT 0,
    last_action TEXT NOT NULL DEFAULT '',
    pending_json TEXT NOT NULL DEFAULT '',
    record_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (task_id, media_key),
    FOREIGN KEY (task_id) REFERENCES pt_custom_rss_tasks(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_records_task_updated
    ON pt_custom_rss_records (task_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS pt_custom_rss_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id INTEGER NOT NULL,
    item_key TEXT NOT NULL,
    media_key TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    torrent_title TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT '',
    year INTEGER NOT NULL DEFAULT 0,
    season INTEGER NOT NULL DEFAULT 0,
    tmdb_id INTEGER NOT NULL DEFAULT 0,
    action TEXT NOT NULL DEFAULT '',
    priority INTEGER NOT NULL DEFAULT 0,
    message TEXT NOT NULL DEFAULT '',
    dry_run INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (task_id) REFERENCES pt_custom_rss_tasks(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_history_item
    ON pt_custom_rss_history (task_id, item_key);

CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_history_task_time
    ON pt_custom_rss_history (task_id, created_at DESC, id DESC);
