-- MediaHub core database Phase 1A Subscription Center additive migration (idempotent, zero breaking changes)
-- All timestamp columns use UTC RFC3339Nano text format.

CREATE TABLE IF NOT EXISTS subscription_rule_templates (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    is_default INTEGER NOT NULL DEFAULT 0,
    media_type TEXT NOT NULL DEFAULT 'all' CHECK(media_type IN ('all', 'movie', 'tv')),
    rule_config_json TEXT NOT NULL DEFAULT '{}',
    include_regex TEXT NOT NULL DEFAULT '',
    exclude_regex TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_subscription_rule_templates_default
    ON subscription_rule_templates (is_default DESC, id ASC);

CREATE TABLE IF NOT EXISTS content_subscriptions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title TEXT NOT NULL,
    original_title TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT 'movie' CHECK(media_type IN ('movie', 'tv')),
    tmdb_id INTEGER NOT NULL DEFAULT 0,
    imdb_id TEXT NOT NULL DEFAULT '',
    year INTEGER NOT NULL DEFAULT 0,
    poster_path TEXT NOT NULL DEFAULT '',
    overview TEXT NOT NULL DEFAULT '',
    season INTEGER NOT NULL DEFAULT 0,
    start_episode INTEGER NOT NULL DEFAULT 0,
    total_episodes INTEGER NOT NULL DEFAULT 0,
    downloaded_episodes_json TEXT NOT NULL DEFAULT '[]',
    rule_template_id INTEGER DEFAULT NULL,
    include_regex TEXT NOT NULL DEFAULT '',
    exclude_regex TEXT NOT NULL DEFAULT '',
    rule_config_json TEXT NOT NULL DEFAULT '{}',
    save_dir_override TEXT NOT NULL DEFAULT '',
    source_tag TEXT NOT NULL DEFAULT 'manual' CHECK(source_tag IN ('manual', 'popular', 'mp_import')),
    enabled INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active', 'paused', 'completed')),
    last_checked_at TEXT NOT NULL DEFAULT '',
    last_matched_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    match_count INTEGER NOT NULL DEFAULT 0,
    fail_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_content_subscriptions_tmdb_unique
    ON content_subscriptions (media_type, tmdb_id, season)
    WHERE tmdb_id > 0;

CREATE INDEX IF NOT EXISTS idx_content_subscriptions_filter
    ON content_subscriptions (media_type, status, enabled, updated_at DESC);

CREATE INDEX IF NOT EXISTS idx_content_subscriptions_source
    ON content_subscriptions (source_tag, updated_at DESC);

CREATE TABLE IF NOT EXISTS popular_subscription_configs (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0,
    cron_expr TEXT NOT NULL DEFAULT '0 */6 * * *',
    interval_minutes INTEGER NOT NULL DEFAULT 360,
    dry_run_default INTEGER NOT NULL DEFAULT 1,
    max_add_per_run INTEGER NOT NULL DEFAULT 10,
    default_movie_template_id INTEGER DEFAULT NULL,
    default_tv_template_id INTEGER DEFAULT NULL,
    skip_in_library INTEGER NOT NULL DEFAULT 1,
    skip_existing_subscription INTEGER NOT NULL DEFAULT 1,
    sources_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS popular_subscription_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    trigger_mode TEXT NOT NULL DEFAULT 'manual',
    dry_run INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'running',
    fetched_count INTEGER NOT NULL DEFAULT 0,
    added_count INTEGER NOT NULL DEFAULT 0,
    would_add_count INTEGER NOT NULL DEFAULT 0,
    skipped_library_count INTEGER NOT NULL DEFAULT 0,
    skipped_existing_count INTEGER NOT NULL DEFAULT 0,
    filtered_count INTEGER NOT NULL DEFAULT 0,
    failed_count INTEGER NOT NULL DEFAULT 0,
    error_message TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_popular_subscription_runs_started
    ON popular_subscription_runs (started_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS popular_subscription_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id INTEGER NOT NULL,
    source TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT 'movie',
    tmdb_id INTEGER NOT NULL DEFAULT 0,
    title TEXT NOT NULL DEFAULT '',
    year INTEGER NOT NULL DEFAULT 0,
    rating REAL NOT NULL DEFAULT 0,
    season INTEGER NOT NULL DEFAULT 0,
    decision TEXT NOT NULL DEFAULT 'filtered',
    reason TEXT NOT NULL DEFAULT '',
    subscription_id INTEGER DEFAULT NULL,
    created_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (run_id) REFERENCES popular_subscription_runs(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_popular_subscription_items_run
    ON popular_subscription_items (run_id, id ASC);
