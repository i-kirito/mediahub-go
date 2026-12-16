-- MediaHub core database initial schema (Stage 0)

CREATE TABLE IF NOT EXISTS jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL,
    plan_hash TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    priority INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 3,
    last_error TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '',
    run_after TEXT NOT NULL,
    next_run_at TEXT,
    worker_id TEXT NOT NULL DEFAULT '',
    locked_at TEXT NOT NULL DEFAULT '',
    lease_expires_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_jobs_status_next_run
    ON jobs (status, priority DESC, next_run_at ASC, id ASC);

CREATE INDEX IF NOT EXISTS idx_jobs_running_lease
    ON jobs (status, lease_expires_at);

CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_plan_hash_unique_active_or_done
    ON jobs (plan_hash)
    WHERE plan_hash <> '' AND status IN ('queued', 'running', 'succeeded');

CREATE TABLE IF NOT EXISTS kv_state (
    key TEXT PRIMARY KEY,
    value_json TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
