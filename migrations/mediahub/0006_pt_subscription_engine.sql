-- MediaHub core database PT Subscription Engine additive migration (idempotent, zero breaking changes)
-- All timestamp columns use UTC RFC3339Nano text format.

CREATE TABLE IF NOT EXISTS pt_sites (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    domain TEXT NOT NULL UNIQUE,
    site_url TEXT NOT NULL DEFAULT '',
    adapter_type TEXT NOT NULL DEFAULT 'nexusphp' CHECK(adapter_type IN ('rss_generic', 'nexusphp', 'mteam_v2', 'torznab')),
    rss_url_enc TEXT NOT NULL DEFAULT '',
    cookie_enc TEXT NOT NULL DEFAULT '',
    api_key_enc TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    proxy_enabled INTEGER NOT NULL DEFAULT 0,
    rss_enabled INTEGER NOT NULL DEFAULT 1,
    search_enabled INTEGER NOT NULL DEFAULT 1,
    priority INTEGER NOT NULL DEFAULT 100,
    enabled INTEGER NOT NULL DEFAULT 1,
    mp_site_id INTEGER DEFAULT NULL,
    last_rss_at TEXT NOT NULL DEFAULT '',
    last_rss_status TEXT NOT NULL DEFAULT '',
    last_rss_error TEXT NOT NULL DEFAULT '',
    last_rss_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_pt_sites_enabled_priority
    ON pt_sites (enabled DESC, priority ASC, id ASC);

CREATE TABLE IF NOT EXISTS pt_site_snapshots (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    mp_site_id INTEGER NOT NULL UNIQUE,
    name TEXT NOT NULL DEFAULT '',
    domain TEXT NOT NULL DEFAULT '',
    site_url TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    username TEXT NOT NULL DEFAULT '',
    user_level TEXT NOT NULL DEFAULT '',
    upload_bytes INTEGER NOT NULL DEFAULT 0,
    download_bytes INTEGER NOT NULL DEFAULT 0,
    ratio REAL NOT NULL DEFAULT 0,
    ratio_infinite INTEGER NOT NULL DEFAULT 0,
    bonus REAL NOT NULL DEFAULT 0,
    seeding INTEGER NOT NULL DEFAULT 0,
    seeding_size_bytes INTEGER NOT NULL DEFAULT 0,
    leeching INTEGER NOT NULL DEFAULT 0,
    message_unread INTEGER NOT NULL DEFAULT 0,
    join_at TEXT NOT NULL DEFAULT '',
    updated_at_remote TEXT NOT NULL DEFAULT '',
    has_data INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    synced_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_pt_site_snapshots_domain
    ON pt_site_snapshots (domain);

CREATE TABLE IF NOT EXISTS pt_rss_seen (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    site_id INTEGER NOT NULL,
    item_key TEXT NOT NULL,
    first_seen_at TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    UNIQUE(site_id, item_key),
    FOREIGN KEY (site_id) REFERENCES pt_sites(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_pt_rss_seen_site_time
    ON pt_rss_seen (site_id, first_seen_at DESC);

CREATE TABLE IF NOT EXISTS pt_dispatch_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    subscription_id INTEGER DEFAULT NULL,
    site_id INTEGER DEFAULT NULL,
    site_name TEXT NOT NULL DEFAULT '',
    torrent_title TEXT NOT NULL DEFAULT '',
    torrent_guid TEXT NOT NULL DEFAULT '',
    info_hash TEXT NOT NULL DEFAULT '',
    size_bytes INTEGER NOT NULL DEFAULT 0,
    season INTEGER NOT NULL DEFAULT 0,
    episode INTEGER NOT NULL DEFAULT 0,
    rule_score INTEGER NOT NULL DEFAULT 0,
    target_client_id INTEGER DEFAULT NULL,
    target_save_path TEXT NOT NULL DEFAULT '',
    dry_run INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'would_push' CHECK(status IN ('would_push', 'pushed', 'skipped_duplicate', 'skipped_in_library', 'failed')),
    message TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_pt_dispatch_history_created
    ON pt_dispatch_history (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_pt_dispatch_history_sub
    ON pt_dispatch_history (subscription_id, status, dry_run);

CREATE UNIQUE INDEX IF NOT EXISTS idx_pt_dispatch_pushed_hash
    ON pt_dispatch_history (info_hash)
    WHERE dry_run = 0 AND status = 'pushed' AND info_hash <> '';

CREATE UNIQUE INDEX IF NOT EXISTS idx_pt_dispatch_pushed_guid
    ON pt_dispatch_history (torrent_guid)
    WHERE dry_run = 0 AND status = 'pushed' AND torrent_guid <> '';

CREATE UNIQUE INDEX IF NOT EXISTS idx_pt_dispatch_pushed_sub_ep
    ON pt_dispatch_history (subscription_id, season, episode)
    WHERE dry_run = 0 AND status = 'pushed' AND subscription_id IS NOT NULL AND season > 0 AND episode > 0;

CREATE TABLE IF NOT EXISTS pt_engine_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    rss_enabled INTEGER NOT NULL DEFAULT 0,
    rss_interval_minutes INTEGER NOT NULL DEFAULT 15,
    dry_run_default INTEGER NOT NULL DEFAULT 1,
    default_client_id INTEGER DEFAULT NULL,
    default_save_path TEXT NOT NULL DEFAULT '/media/待上传/',
    default_category TEXT NOT NULL DEFAULT '115',
    prefer_free_only INTEGER NOT NULL DEFAULT 0,
    max_push_per_tick INTEGER NOT NULL DEFAULT 10,
    skip_in_library INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL DEFAULT ''
);

INSERT OR IGNORE INTO pt_engine_config (
    id, rss_enabled, rss_interval_minutes, dry_run_default,
    default_client_id, default_save_path, default_category,
    prefer_free_only, max_push_per_tick, skip_in_library, updated_at
) VALUES (1, 0, 15, 1, NULL, '/media/待上传/', '115', 0, 10, 1, '');
