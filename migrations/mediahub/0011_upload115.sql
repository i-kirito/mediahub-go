-- MediaHub core database Native 115 Local Upload Engine additive migration (idempotent)
-- All timestamp columns use UTC RFC3339Nano text format.

CREATE TABLE IF NOT EXISTS upload115_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0,
    watch_dir TEXT NOT NULL DEFAULT '/media/待上传/',
    movie_target_cid TEXT NOT NULL DEFAULT '3557633629712549451',
    tv_target_cid TEXT NOT NULL DEFAULT '3557633689993086216',
    max_concurrency INTEGER NOT NULL DEFAULT 1,
    upload_delay_seconds INTEGER NOT NULL DEFAULT 3,
    speed_limit_kbps INTEGER NOT NULL DEFAULT 0,
    scan_standalone_files INTEGER NOT NULL DEFAULT 1,
    settle_seconds INTEGER NOT NULL DEFAULT 60,
    delete_torrent_after_upload INTEGER NOT NULL DEFAULT 1,
    delete_local_after_upload INTEGER NOT NULL DEFAULT 1,
    max_retries INTEGER NOT NULL DEFAULT 3,
    poll_interval_seconds INTEGER NOT NULL DEFAULT 30,
    updated_at TEXT NOT NULL DEFAULT ''
);

INSERT OR IGNORE INTO upload115_config (
    id, enabled, watch_dir, movie_target_cid, tv_target_cid,
    max_concurrency, upload_delay_seconds, speed_limit_kbps,
    scan_standalone_files, settle_seconds,
    delete_torrent_after_upload, delete_local_after_upload,
    max_retries, poll_interval_seconds, updated_at
) VALUES (
    1, 0, '/media/待上传/', '3557633629712549451', '3557633689993086216',
    1, 3, 0,
    1, 60,
    1, 1,
    3, 30, ''
);

CREATE TABLE IF NOT EXISTS upload115_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_type TEXT NOT NULL DEFAULT 'qb' CHECK(source_type IN ('qb', 'standalone', 'manual')),
    source_key TEXT NOT NULL DEFAULT '',
    info_hash TEXT NOT NULL DEFAULT '',
    qb_client_id INTEGER DEFAULT NULL,
    title TEXT NOT NULL DEFAULT '',
    local_path TEXT NOT NULL DEFAULT '',
    media_type TEXT NOT NULL DEFAULT 'movie' CHECK(media_type IN ('movie', 'tv')),
    target_cid TEXT NOT NULL DEFAULT '',
    target_path TEXT NOT NULL DEFAULT '',
    file_count INTEGER NOT NULL DEFAULT 0,
    completed_files INTEGER NOT NULL DEFAULT 0,
    total_bytes INTEGER NOT NULL DEFAULT 0,
    uploaded_bytes INTEGER NOT NULL DEFAULT 0,
    speed_bps INTEGER NOT NULL DEFAULT 0,
    current_file TEXT NOT NULL DEFAULT '',
    upload_mode TEXT NOT NULL DEFAULT '' CHECK(upload_mode IN ('', 'rapid', 'multipart', 'mixed')),
    status TEXT NOT NULL DEFAULT 'queued' CHECK(status IN ('queued', 'hashing', 'uploading', 'completed', 'failed', 'skipped')),
    retry_count INTEGER NOT NULL DEFAULT 0,
    next_retry_at TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    duration_ms INTEGER NOT NULL DEFAULT 0,
    torrent_deleted INTEGER NOT NULL DEFAULT 0,
    local_deleted INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_upload115_jobs_status_created
    ON upload115_jobs (status, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_upload115_jobs_info_hash
    ON upload115_jobs (LOWER(info_hash), id DESC);

CREATE INDEX IF NOT EXISTS idx_upload115_jobs_source_key
    ON upload115_jobs (source_key, id DESC);

CREATE TABLE IF NOT EXISTS upload115_job_files (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id INTEGER NOT NULL,
    rel_path TEXT NOT NULL,
    local_path TEXT NOT NULL,
    file_name TEXT NOT NULL,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    pre_sha1 TEXT NOT NULL DEFAULT '',
    full_sha1 TEXT NOT NULL DEFAULT '',
    target_cid TEXT NOT NULL DEFAULT '',
    upload_mode TEXT NOT NULL DEFAULT '' CHECK(upload_mode IN ('', 'rapid', 'single', 'multipart')),
    oss_bucket TEXT NOT NULL DEFAULT '',
    oss_object TEXT NOT NULL DEFAULT '',
    oss_upload_id TEXT NOT NULL DEFAULT '',
    oss_callback TEXT NOT NULL DEFAULT '',
    oss_callback_var TEXT NOT NULL DEFAULT '',
    part_size INTEGER NOT NULL DEFAULT 0,
    uploaded_bytes INTEGER NOT NULL DEFAULT 0,
    remote_file_id TEXT NOT NULL DEFAULT '',
    remote_pick_code TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'queued' CHECK(status IN ('queued', 'hashing', 'uploading', 'completed', 'failed', 'skipped')),
    error_message TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT '',
    UNIQUE(job_id, rel_path),
    FOREIGN KEY (job_id) REFERENCES upload115_jobs(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_upload115_job_files_job
    ON upload115_job_files (job_id, id ASC);

CREATE TABLE IF NOT EXISTS upload115_file_parts (
    file_id INTEGER NOT NULL,
    part_number INTEGER NOT NULL,
    etag TEXT NOT NULL,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (file_id, part_number),
    FOREIGN KEY (file_id) REFERENCES upload115_job_files(id) ON DELETE CASCADE
);
