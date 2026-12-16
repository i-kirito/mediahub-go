-- MediaHub core database Stage 2 appended migration (append-only, compatible with legacy 133MB mediahub.db)
-- All schemas align 1:1 with internal/domain/{library,ingestion,ops}/store.go.
-- Note: Legacy tables that already exist with fewer columns (gap_records, dedupe_results) are
-- safely column-migrated at runtime via PRAGMA table_info + ALTER TABLE in library.Store.EnsureSchema.

-- ---------------- Library: Gaps ----------------

CREATE TABLE IF NOT EXISTS gap_config (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS gap_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    series_id TEXT NOT NULL,
    series_name TEXT NOT NULL DEFAULT '',
    tmdb_id TEXT NOT NULL DEFAULT '',
    library_id TEXT NOT NULL DEFAULT '',
    library_name TEXT NOT NULL DEFAULT '',
    season_number INTEGER NOT NULL,
    episode_number INTEGER NOT NULL,
    episode_name TEXT NOT NULL DEFAULT '',
    air_date TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT '',
    UNIQUE (series_id, season_number, episode_number)
);

CREATE INDEX IF NOT EXISTS idx_gap_records_series_status
    ON gap_records (series_id, status);

CREATE TABLE IF NOT EXISTS gap_scan_meta (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    scan_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'idle',
    total_series INTEGER NOT NULL DEFAULT 0,
    scanned_series INTEGER NOT NULL DEFAULT 0,
    gap_series INTEGER NOT NULL DEFAULT 0,
    total_missing INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS gap_transfer_marks (
    resource_key TEXT PRIMARY KEY,
    resource_title TEXT NOT NULL DEFAULT '',
    series_id TEXT NOT NULL DEFAULT '',
    series_name TEXT NOT NULL DEFAULT '',
    season_number INTEGER NOT NULL DEFAULT 0,
    episode_numbers_json TEXT NOT NULL DEFAULT '[]',
    status TEXT NOT NULL DEFAULT '',
    response_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_gap_transfer_marks_updated
    ON gap_transfer_marks (updated_at);

-- ---------------- Library: Dedupe ----------------

CREATE TABLE IF NOT EXISTS dedupe_config (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS dedupe_results (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scan_id TEXT NOT NULL DEFAULT '',
    group_key TEXT NOT NULL,
    tmdb_id TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    season_num INTEGER NOT NULL DEFAULT 0,
    episode_num INTEGER NOT NULL DEFAULT 0,
    item_id TEXT NOT NULL DEFAULT '',
    file_name TEXT NOT NULL DEFAULT '',
    file_path TEXT NOT NULL DEFAULT '',
    dir_path TEXT NOT NULL DEFAULT '',
    is_strm INTEGER NOT NULL DEFAULT 0,
    storage_type TEXT NOT NULL DEFAULT '',
    cloud115_file_id TEXT NOT NULL DEFAULT '',
    cloud115_cid TEXT NOT NULL DEFAULT '',
    resolution TEXT NOT NULL DEFAULT '',
    bitrate INTEGER NOT NULL DEFAULT 0,
    size_bytes REAL NOT NULL DEFAULT 0,
    video_codec TEXT NOT NULL DEFAULT '',
    audio_codec TEXT NOT NULL DEFAULT '',
    has_hdr INTEGER NOT NULL DEFAULT 0,
    has_dovi INTEGER NOT NULL DEFAULT 0,
    has_chi_sub INTEGER NOT NULL DEFAULT 0,
    has_ass_sub INTEGER NOT NULL DEFAULT 0,
    score INTEGER NOT NULL DEFAULT 0,
    classification TEXT NOT NULL DEFAULT '',
    action_hint TEXT NOT NULL DEFAULT '',
    is_recommended_del INTEGER NOT NULL DEFAULT 0,
    is_exempt INTEGER NOT NULL DEFAULT 0,
    library_name TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_dedupe_results_group
    ON dedupe_results (group_key);

CREATE TABLE IF NOT EXISTS dedupe_whitelist (
    group_key TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS dedupe_plans (
    id TEXT PRIMARY KEY,
    scan_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'planned',
    dry_run INTEGER NOT NULL DEFAULT 1,
    summary_json TEXT NOT NULL DEFAULT '{}',
    actions_json TEXT NOT NULL DEFAULT '[]',
    execution_json TEXT NOT NULL DEFAULT '{}',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    executed_at TEXT NOT NULL DEFAULT ''
);

-- ---------------- Library: Refiner ----------------

CREATE TABLE IF NOT EXISTS refiner_config (
    key TEXT PRIMARY KEY,
    value_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS refiner_items (
    item_id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT 'Movie',
    library_id TEXT NOT NULL DEFAULT '',
    library_name TEXT NOT NULL DEFAULT '',
    tmdb_id TEXT NOT NULL DEFAULT '',
    file_path TEXT NOT NULL DEFAULT '',
    dir_path TEXT NOT NULL DEFAULT '',
    is_strm INTEGER NOT NULL DEFAULT 0,
    storage_type TEXT NOT NULL DEFAULT '',
    cloud115_file_id TEXT NOT NULL DEFAULT '',
    cloud115_cid TEXT NOT NULL DEFAULT '',
    resolution TEXT NOT NULL DEFAULT '',
    video_codec TEXT NOT NULL DEFAULT '',
    audio_codec TEXT NOT NULL DEFAULT '',
    bitrate INTEGER NOT NULL DEFAULT 0,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    has_hdr INTEGER NOT NULL DEFAULT 0,
    has_dovi INTEGER NOT NULL DEFAULT 0,
    current_quality TEXT NOT NULL DEFAULT '',
    target_quality TEXT NOT NULL DEFAULT '',
    score INTEGER NOT NULL DEFAULT 0,
    upgrade_candidate INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'indexed',
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_refiner_items_candidate
    ON refiner_items (upgrade_candidate, score);

CREATE TABLE IF NOT EXISTS refiner_plans (
    id TEXT PRIMARY KEY,
    item_id TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    current_quality TEXT NOT NULL DEFAULT '',
    target_quality TEXT NOT NULL DEFAULT '',
    source_path TEXT NOT NULL DEFAULT '',
    target_path TEXT NOT NULL DEFAULT '',
    is_strm INTEGER NOT NULL DEFAULT 0,
    storage_type TEXT NOT NULL DEFAULT '',
    cloud115_file_id TEXT NOT NULL DEFAULT '',
    cloud115_cid TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    candidate_json TEXT NOT NULL DEFAULT '{}',
    steps_json TEXT NOT NULL DEFAULT '[]',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    executed_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_refiner_plans_status
    ON refiner_plans (status, updated_at);

CREATE TABLE IF NOT EXISTS refiner_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    plan_id TEXT NOT NULL DEFAULT '',
    item_id TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    status TEXT NOT NULL,
    dry_run INTEGER NOT NULL DEFAULT 1,
    message TEXT NOT NULL DEFAULT '',
    details_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_refiner_history_plan
    ON refiner_history (plan_id, id DESC);

-- ---------------- Ingestion: Download Clients & Links ----------------

CREATE TABLE IF NOT EXISTS download_clients (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    client_type TEXT NOT NULL,
    base_url TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    password_enc TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    is_default INTEGER NOT NULL DEFAULT 0,
    verify_tls INTEGER NOT NULL DEFAULT 1,
    default_category TEXT NOT NULL DEFAULT 'embypulse',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS download_task_links (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    client_id INTEGER NOT NULL,
    task_id TEXT NOT NULL,
    request_id TEXT NOT NULL DEFAULT '',
    tmdb_id TEXT NOT NULL DEFAULT '',
    season INTEGER NOT NULL DEFAULT 0,
    title TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    progress REAL NOT NULL DEFAULT 0,
    download_speed INTEGER NOT NULL DEFAULT 0,
    eta INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (client_id, task_id)
);

-- ---------------- Ops: 115 Bindings, TV Calendar & Tasks ----------------

CREATE TABLE IF NOT EXISTS cloud115_user_bindings (
    user_id TEXT PRIMARY KEY,
    username TEXT NOT NULL DEFAULT '',
    bound INTEGER NOT NULL DEFAULT 0,
    uid_115 TEXT NOT NULL DEFAULT '',
    cid TEXT NOT NULL DEFAULT '',
    exempt INTEGER NOT NULL DEFAULT 0,
    exempt_reason TEXT NOT NULL DEFAULT '',
    exempt_by TEXT NOT NULL DEFAULT '',
    exempt_at TEXT NOT NULL DEFAULT '',
    bound_at TEXT NOT NULL DEFAULT '',
    first_seen_at TEXT NOT NULL DEFAULT '',
    last_verified_at TEXT NOT NULL DEFAULT '',
    gate_state TEXT NOT NULL DEFAULT 'pending_bind',
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cloud115_bindings_bound_exempt
    ON cloud115_user_bindings (bound, exempt);

CREATE TABLE IF NOT EXISTS tv_calendar_cache (
    id TEXT PRIMARY KEY,
    series_id TEXT NOT NULL DEFAULT '',
    season INTEGER NOT NULL DEFAULT 0,
    episode INTEGER NOT NULL DEFAULT 0,
    air_date TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    data_json TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_tv_calendar_air_date
    ON tv_calendar_cache (air_date);

CREATE INDEX IF NOT EXISTS idx_tv_calendar_series_id
    ON tv_calendar_cache (series_id);

CREATE TABLE IF NOT EXISTS ops_task_states (
    task_id TEXT PRIMARY KEY,
    status TEXT NOT NULL DEFAULT 'idle',
    last_run_at TEXT NOT NULL DEFAULT '',
    last_finished_at TEXT NOT NULL DEFAULT '',
    last_duration_ms INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    last_summary TEXT NOT NULL DEFAULT '',
    run_count INTEGER NOT NULL DEFAULT 0,
    fail_count INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);
