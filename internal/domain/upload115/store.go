package upload115

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Store manages persistence for upload115_config, upload115_jobs, upload115_job_files, and upload115_file_parts.
type Store struct {
	reader *sql.DB
	writer *sql.DB
	nowFn  func() time.Time

	schemaMu    sync.Mutex
	schemaReady bool
}

func NewStore(reader, writer *sql.DB, nowFn func() time.Time) *Store {
	if reader == nil {
		reader = writer
	}
	if writer == nil {
		writer = reader
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		reader: reader,
		writer: writer,
		nowFn:  nowFn,
	}
}

func (st *Store) nowText() string {
	return st.nowFn().UTC().Format(SQLiteTimeLayout)
}

// EnsureSchema idempotently creates all upload115 tables and seeds singleton config defaults.
func (st *Store) EnsureSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	st.schemaMu.Lock()
	defer st.schemaMu.Unlock()
	if st.schemaReady {
		return nil
	}

	const ddl = `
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
`
	if _, err := st.writer.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("ensure upload115 schema: %w", err)
	}
	for _, col := range []struct {
		name string
		def  string
	}{
		{"custom_target_override", "INTEGER NOT NULL DEFAULT 0"},
		{"last_unified_movie_cid", "TEXT NOT NULL DEFAULT ''"},
		{"last_unified_tv_cid", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := st.ensureColumn(ctx, "upload115_config", col.name, col.def); err != nil {
			return fmt.Errorf("ensure upload115 column %s: %w", col.name, err)
		}
	}
	st.schemaReady = true
	return nil
}

func (st *Store) ensureColumn(ctx context.Context, table, col, def string) error {
	rows, err := st.writer.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, col) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = st.writer.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, col, def))
	return err
}

func (st *Store) ensureSchemaIfNeeded(ctx context.Context) error {
	st.schemaMu.Lock()
	ready := st.schemaReady
	st.schemaMu.Unlock()
	if ready {
		return nil
	}
	return st.EnsureSchema(ctx)
}

// ---------------- Config ----------------

func (st *Store) GetConfig(ctx context.Context) (*Config, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	def := DefaultConfig()
	var (
		enabled, scanStandalone, delTorrent, delLocal, customOverride int
		cfg                                                           Config
	)
	err := st.reader.QueryRowContext(ctx, `
		SELECT enabled, watch_dir, movie_target_cid, tv_target_cid,
		       max_concurrency, upload_delay_seconds, speed_limit_kbps,
		       scan_standalone_files, settle_seconds,
		       delete_torrent_after_upload, delete_local_after_upload,
		       max_retries, poll_interval_seconds, updated_at,
		       custom_target_override, last_unified_movie_cid, last_unified_tv_cid
		FROM upload115_config
		WHERE id = 1
	`).Scan(
		&enabled, &cfg.WatchDir, &cfg.MovieTargetCID, &cfg.TVTargetCID,
		&cfg.MaxConcurrency, &cfg.UploadDelaySeconds, &cfg.SpeedLimitKBPS,
		&scanStandalone, &cfg.SettleSeconds,
		&delTorrent, &delLocal,
		&cfg.MaxRetries, &cfg.PollIntervalSeconds, &cfg.UpdatedAt,
		&customOverride, &cfg.LastUnifiedMovieCID, &cfg.LastUnifiedTVCID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &def, nil
	}
	if err != nil {
		return nil, err
	}
	cfg.Enabled = enabled != 0
	cfg.ScanStandaloneFiles = scanStandalone != 0
	cfg.DeleteTorrentAfterUpload = delTorrent != 0
	cfg.DeleteLocalAfterUpload = delLocal != 0
	cfg.CustomTargetOverride = customOverride != 0
	normalizeConfig(&cfg)
	return &cfg, nil
}

func (st *Store) SaveConfig(ctx context.Context, cfg Config) (*Config, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	normalizeConfig(&cfg)
	cfg.UpdatedAt = st.nowText()
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO upload115_config (
			id, enabled, watch_dir, movie_target_cid, tv_target_cid,
			max_concurrency, upload_delay_seconds, speed_limit_kbps,
			scan_standalone_files, settle_seconds,
			delete_torrent_after_upload, delete_local_after_upload,
			max_retries, poll_interval_seconds, updated_at,
			custom_target_override, last_unified_movie_cid, last_unified_tv_cid
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			watch_dir = excluded.watch_dir,
			movie_target_cid = excluded.movie_target_cid,
			tv_target_cid = excluded.tv_target_cid,
			max_concurrency = excluded.max_concurrency,
			upload_delay_seconds = excluded.upload_delay_seconds,
			speed_limit_kbps = excluded.speed_limit_kbps,
			scan_standalone_files = excluded.scan_standalone_files,
			settle_seconds = excluded.settle_seconds,
			delete_torrent_after_upload = excluded.delete_torrent_after_upload,
			delete_local_after_upload = excluded.delete_local_after_upload,
			max_retries = excluded.max_retries,
			poll_interval_seconds = excluded.poll_interval_seconds,
			updated_at = excluded.updated_at,
			custom_target_override = excluded.custom_target_override,
			last_unified_movie_cid = excluded.last_unified_movie_cid,
			last_unified_tv_cid = excluded.last_unified_tv_cid
	`,
		boolToInt(cfg.Enabled), cfg.WatchDir, cfg.MovieTargetCID, cfg.TVTargetCID,
		cfg.MaxConcurrency, cfg.UploadDelaySeconds, cfg.SpeedLimitKBPS,
		boolToInt(cfg.ScanStandaloneFiles), cfg.SettleSeconds,
		boolToInt(cfg.DeleteTorrentAfterUpload), boolToInt(cfg.DeleteLocalAfterUpload),
		cfg.MaxRetries, cfg.PollIntervalSeconds, cfg.UpdatedAt,
		boolToInt(cfg.CustomTargetOverride), strings.TrimSpace(cfg.LastUnifiedMovieCID), strings.TrimSpace(cfg.LastUnifiedTVCID),
	)
	if err != nil {
		return nil, err
	}
	return &cfg, nil
}

func normalizeConfig(cfg *Config) {
	if strings.TrimSpace(cfg.WatchDir) == "" {
		cfg.WatchDir = DefaultWatchDir
	}
	if strings.TrimSpace(cfg.MovieTargetCID) == "" {
		cfg.MovieTargetCID = DefaultMovieTargetCID
	}
	if strings.TrimSpace(cfg.TVTargetCID) == "" {
		cfg.TVTargetCID = DefaultTVTargetCID
	}
	if cfg.MaxConcurrency < 1 {
		cfg.MaxConcurrency = 1
	}
	if cfg.MaxConcurrency > 3 {
		cfg.MaxConcurrency = 3
	}
	if cfg.UploadDelaySeconds < 0 {
		cfg.UploadDelaySeconds = 0
	}
	if cfg.SpeedLimitKBPS < 0 {
		cfg.SpeedLimitKBPS = 0
	}
	if cfg.SettleSeconds < 0 {
		cfg.SettleSeconds = 0
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	if cfg.MaxRetries > 10 {
		cfg.MaxRetries = 10
	}
	if cfg.PollIntervalSeconds < 5 {
		cfg.PollIntervalSeconds = DefaultPollIntervalSeconds
	}
}

// ---------------- Jobs ----------------

const jobSelectCols = `
	id, source_type, source_key, info_hash, qb_client_id,
	title, local_path, media_type, target_cid, target_path,
	file_count, completed_files, total_bytes, uploaded_bytes,
	speed_bps, current_file, upload_mode, status,
	retry_count, next_retry_at, error_message, duration_ms,
	torrent_deleted, local_deleted,
	created_at, started_at, updated_at, finished_at
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(row rowScanner) (Job, error) {
	var j Job
	var qbClientID sql.NullInt64
	var torrentDel, localDel int
	err := row.Scan(
		&j.ID, &j.SourceType, &j.SourceKey, &j.InfoHash, &qbClientID,
		&j.Title, &j.LocalPath, &j.MediaType, &j.TargetCID, &j.TargetPath,
		&j.FileCount, &j.CompletedFiles, &j.TotalBytes, &j.UploadedBytes,
		&j.SpeedBPS, &j.CurrentFile, &j.UploadMode, &j.Status,
		&j.RetryCount, &j.NextRetryAt, &j.ErrorMessage, &j.DurationMS,
		&torrentDel, &localDel,
		&j.CreatedAt, &j.StartedAt, &j.UpdatedAt, &j.FinishedAt,
	)
	if err != nil {
		return j, err
	}
	if qbClientID.Valid && qbClientID.Int64 > 0 {
		v := qbClientID.Int64
		j.QBClientID = &v
	}
	j.TorrentDeleted = torrentDel != 0
	j.LocalDeleted = localDel != 0
	j.ProgressPercent = ComputeProgressPercent(j.Status, j.UploadedBytes, j.TotalBytes, j.CompletedFiles, j.FileCount)
	j.ETASeconds = ComputeETASeconds(j.Status, j.UploadedBytes, j.TotalBytes, j.SpeedBPS)
	return j, nil
}

func (st *Store) CreateJob(ctx context.Context, j Job) (*Job, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	now := st.nowText()
	if j.CreatedAt == "" {
		j.CreatedAt = now
	}
	j.UpdatedAt = now
	if j.Status == "" {
		j.Status = StatusQueued
	}
	if j.MediaType != "tv" {
		j.MediaType = "movie"
	}
	var qbID any
	if j.QBClientID != nil && *j.QBClientID > 0 {
		qbID = *j.QBClientID
	}
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO upload115_jobs (
			source_type, source_key, info_hash, qb_client_id,
			title, local_path, media_type, target_cid, target_path,
			file_count, completed_files, total_bytes, uploaded_bytes,
			speed_bps, current_file, upload_mode, status,
			retry_count, next_retry_at, error_message, duration_ms,
			torrent_deleted, local_deleted,
			created_at, started_at, updated_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		j.SourceType, j.SourceKey, strings.ToLower(strings.TrimSpace(j.InfoHash)), qbID,
		j.Title, j.LocalPath, j.MediaType, j.TargetCID, j.TargetPath,
		j.FileCount, j.CompletedFiles, j.TotalBytes, j.UploadedBytes,
		j.SpeedBPS, j.CurrentFile, j.UploadMode, j.Status,
		j.RetryCount, j.NextRetryAt, j.ErrorMessage, j.DurationMS,
		boolToInt(j.TorrentDeleted), boolToInt(j.LocalDeleted),
		j.CreatedAt, j.StartedAt, j.UpdatedAt, j.FinishedAt,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	j.ID = id
	j.ProgressPercent = ComputeProgressPercent(j.Status, j.UploadedBytes, j.TotalBytes, j.CompletedFiles, j.FileCount)
	return &j, nil
}

func (st *Store) GetJob(ctx context.Context, id int64) (*Job, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	row := st.reader.QueryRowContext(ctx, `SELECT `+jobSelectCols+` FROM upload115_jobs WHERE id = ?`, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// FindExistingActiveOrCompletedBySourceKey checks if a source_key already has an active, queued, or completed job.
func (st *Store) FindExistingBySourceKey(ctx context.Context, sourceKey string) (*Job, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(sourceKey)
	if key == "" {
		return nil, nil
	}
	row := st.reader.QueryRowContext(ctx, `
		SELECT `+jobSelectCols+`
		FROM upload115_jobs
		WHERE source_key = ?
		ORDER BY id DESC
		LIMIT 1
	`, key)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// RecoverInterruptedJobs resets jobs stuck in hashing/uploading from a previous crash back to queued
// so their persisted upload115_job_files / upload115_file_parts checkpoints resume cleanly.
func (st *Store) RecoverInterruptedJobs(ctx context.Context) (int64, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return 0, err
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		UPDATE upload115_jobs
		SET status = ?, speed_bps = 0, updated_at = ?
		WHERE status IN (?, ?)
	`, StatusQueued, now, StatusHashing, StatusUploading)
	if err != nil {
		return 0, err
	}
	_, _ = st.writer.ExecContext(ctx, `
		UPDATE upload115_job_files
		SET status = ?, updated_at = ?
		WHERE status IN (?, ?)
	`, StatusQueued, now, StatusHashing, StatusUploading)
	return res.RowsAffected()
}

// ClaimNextQueuedJob picks the oldest queued job whose next_retry_at is empty or <= now.
func (st *Store) ClaimNextQueuedJob(ctx context.Context) (*Job, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 5; attempt++ {
		now := st.nowText()
		row := st.reader.QueryRowContext(ctx, `
			SELECT `+jobSelectCols+`
			FROM upload115_jobs
			WHERE status = ? AND (next_retry_at = '' OR next_retry_at <= ?)
			ORDER BY id ASC
			LIMIT 1
		`, StatusQueued, now)
		j, err := scanJob(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if j.StartedAt == "" {
			j.StartedAt = now
		}
		j.Status = StatusHashing
		j.UpdatedAt = now
		res, err := st.writer.ExecContext(ctx, `
			UPDATE upload115_jobs
			SET status = ?, started_at = ?, updated_at = ?, error_message = ''
			WHERE id = ? AND status = ?
		`, StatusHashing, j.StartedAt, now, j.ID, StatusQueued)
		if err != nil {
			return nil, err
		}
		affected, _ := res.RowsAffected()
		if affected > 0 {
			return &j, nil
		}
	}
	return nil, nil
}

func (st *Store) UpdateJob(ctx context.Context, j *Job) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	j.UpdatedAt = st.nowText()
	_, err := st.writer.ExecContext(ctx, `
		UPDATE upload115_jobs
		SET title = ?, local_path = ?, media_type = ?, target_cid = ?, target_path = ?,
		    file_count = ?, completed_files = ?, total_bytes = ?, uploaded_bytes = ?,
		    speed_bps = ?, current_file = ?, upload_mode = ?, status = ?,
		    retry_count = ?, next_retry_at = ?, error_message = ?, duration_ms = ?,
		    torrent_deleted = ?, local_deleted = ?,
		    started_at = ?, updated_at = ?, finished_at = ?
		WHERE id = ? AND status != ?
	`,
		j.Title, j.LocalPath, j.MediaType, j.TargetCID, j.TargetPath,
		j.FileCount, j.CompletedFiles, j.TotalBytes, j.UploadedBytes,
		j.SpeedBPS, j.CurrentFile, j.UploadMode, j.Status,
		j.RetryCount, j.NextRetryAt, j.ErrorMessage, j.DurationMS,
		boolToInt(j.TorrentDeleted), boolToInt(j.LocalDeleted),
		j.StartedAt, j.UpdatedAt, j.FinishedAt,
		j.ID, StatusSkipped,
	)
	return err
}

func (st *Store) ResetJobForRetry(ctx context.Context, id int64) (*Job, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		UPDATE upload115_jobs
		SET status = ?, retry_count = 0, next_retry_at = '', error_message = '',
		    speed_bps = 0, finished_at = '', updated_at = ?
		WHERE id = ? AND status IN (?, ?)
	`, StatusQueued, now, id, StatusFailed, StatusSkipped)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		existing, gErr := st.GetJob(ctx, id)
		if gErr != nil {
			return nil, gErr
		}
		return nil, fmt.Errorf("%w: job #%d is currently %s", ErrConflict, existing.ID, existing.Status)
	}
	// Reset failed/skipped job files back to queued while preserving completed files & OSS multipart checkpoints!
	_, _ = st.writer.ExecContext(ctx, `
		UPDATE upload115_job_files
		SET status = ?, error_message = '', updated_at = ?
		WHERE job_id = ? AND status IN (?, ?)
	`, StatusQueued, now, id, StatusFailed, StatusSkipped)

	return st.GetJob(ctx, id)
}

func (st *Store) MarkJobCancelled(ctx context.Context, id int64, reason string) (*Job, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		UPDATE upload115_jobs
		SET status = ?, speed_bps = 0, error_message = ?, finished_at = ?, updated_at = ?
		WHERE id = ? AND status IN (?, ?, ?)
	`, StatusSkipped, reason, now, now, id, StatusQueued, StatusHashing, StatusUploading)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		existing, gErr := st.GetJob(ctx, id)
		if gErr != nil {
			return nil, gErr
		}
		return nil, fmt.Errorf("%w: job #%d cannot be cancelled in state %s", ErrConflict, existing.ID, existing.Status)
	}
	_, _ = st.writer.ExecContext(ctx, `
		UPDATE upload115_job_files
		SET status = ?, updated_at = ?
		WHERE job_id = ? AND status IN (?, ?, ?)
	`, StatusSkipped, now, id, StatusQueued, StatusHashing, StatusUploading)
	return st.GetJob(ctx, id)
}

// ---------------- Job Files & Parts (Breakpoint Resume) ----------------

func (st *Store) UpsertJobFiles(ctx context.Context, jobID int64, files []ScannedFile) ([]JobFile, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	now := st.nowText()
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	for _, f := range files {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO upload115_job_files (
				job_id, rel_path, local_path, file_name, size_bytes, status, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(job_id, rel_path) DO UPDATE SET
				local_path = excluded.local_path,
				file_name = excluded.file_name,
				size_bytes = excluded.size_bytes,
				updated_at = excluded.updated_at
		`, jobID, f.RelPath, f.LocalPath, f.FileName, f.SizeBytes, StatusQueued, now)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.ListJobFiles(ctx, jobID)
}

func (st *Store) ListJobFiles(ctx context.Context, jobID int64) ([]JobFile, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, job_id, rel_path, local_path, file_name, size_bytes,
		       pre_sha1, full_sha1, target_cid, upload_mode,
		       oss_bucket, oss_object, oss_upload_id, oss_callback, oss_callback_var,
		       part_size, uploaded_bytes, remote_file_id, remote_pick_code,
		       status, error_message, updated_at
		FROM upload115_job_files
		WHERE job_id = ?
		ORDER BY id ASC
	`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []JobFile
	for rows.Next() {
		var f JobFile
		if err := rows.Scan(
			&f.ID, &f.JobID, &f.RelPath, &f.LocalPath, &f.FileName, &f.SizeBytes,
			&f.PreSHA1, &f.FullSHA1, &f.TargetCID, &f.UploadMode,
			&f.OSSBucket, &f.OSSObject, &f.OSSUploadID, &f.OSSCallback, &f.OSSCallbackVar,
			&f.PartSize, &f.UploadedBytes, &f.RemoteFileID, &f.RemotePickCode,
			&f.Status, &f.ErrorMessage, &f.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (st *Store) UpdateJobFile(ctx context.Context, f *JobFile) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	f.UpdatedAt = st.nowText()
	_, err := st.writer.ExecContext(ctx, `
		UPDATE upload115_job_files
		SET pre_sha1 = ?, full_sha1 = ?, target_cid = ?, upload_mode = ?,
		    oss_bucket = ?, oss_object = ?, oss_upload_id = ?, oss_callback = ?, oss_callback_var = ?,
		    part_size = ?, uploaded_bytes = ?, remote_file_id = ?, remote_pick_code = ?,
		    status = ?, error_message = ?, updated_at = ?
		WHERE id = ?
	`,
		f.PreSHA1, f.FullSHA1, f.TargetCID, f.UploadMode,
		f.OSSBucket, f.OSSObject, f.OSSUploadID, f.OSSCallback, f.OSSCallbackVar,
		f.PartSize, f.UploadedBytes, f.RemoteFileID, f.RemotePickCode,
		f.Status, f.ErrorMessage, f.UpdatedAt,
		f.ID,
	)
	return err
}

func (st *Store) SaveFilePart(ctx context.Context, fileID int64, partNumber int, etag string, sizeBytes int64) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO upload115_file_parts (file_id, part_number, etag, size_bytes, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(file_id, part_number) DO UPDATE SET
			etag = excluded.etag,
			size_bytes = excluded.size_bytes,
			created_at = excluded.created_at
	`, fileID, partNumber, strings.Trim(strings.TrimSpace(etag), `"`), sizeBytes, st.nowText())
	return err
}

func (st *Store) ListFileParts(ctx context.Context, fileID int64) ([]FilePart, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT file_id, part_number, etag, size_bytes, created_at
		FROM upload115_file_parts
		WHERE file_id = ?
		ORDER BY part_number ASC
	`, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var parts []FilePart
	for rows.Next() {
		var p FilePart
		if err := rows.Scan(&p.FileID, &p.PartNumber, &p.ETag, &p.SizeBytes, &p.CreatedAt); err != nil {
			return nil, err
		}
		parts = append(parts, p)
	}
	return parts, rows.Err()
}

func (st *Store) ClearFileParts(ctx context.Context, fileID int64) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	_, err := st.writer.ExecContext(ctx, `DELETE FROM upload115_file_parts WHERE file_id = ?`, fileID)
	return err
}

// ---------------- Queries: History, Active Summary, Batch Lookup ----------------

func (st *Store) ListHistory(ctx context.Context, f HistoryFilter) ([]Job, int, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 200 {
		limit = 200
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	where := ""
	args := make([]any, 0, 3)
	if s := strings.TrimSpace(f.Status); s != "" {
		where = " WHERE status = ?"
		args = append(args, s)
	}

	var total int
	if err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM upload115_jobs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT `+jobSelectCols+`
		FROM upload115_jobs`+where+`
		ORDER BY id DESC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items := make([]Job, 0)
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, j)
	}
	return items, total, rows.Err()
}

func (st *Store) ListActiveJobs(ctx context.Context) (active []Job, queuedCount int, err error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, err
	}
	if err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM upload115_jobs WHERE status = ?`, StatusQueued).Scan(&queuedCount); err != nil {
		return nil, 0, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT `+jobSelectCols+`
		FROM upload115_jobs
		WHERE status IN (?, ?)
		ORDER BY id ASC
	`, StatusHashing, StatusUploading)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	active = make([]Job, 0)
	for rows.Next() {
		j, scanErr := scanJob(rows)
		if scanErr != nil {
			return nil, 0, scanErr
		}
		active = append(active, j)
	}
	return active, queuedCount, rows.Err()
}

func (st *Store) JobCounts(ctx context.Context) (total, completed, failed, recent24h int, err error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return 0, 0, 0, 0, err
	}
	cutoff := st.nowFn().UTC().Add(-24 * time.Hour).Format(SQLiteTimeLayout)
	err = st.reader.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END), 0)
		FROM upload115_jobs
	`, cutoff).Scan(&total, &completed, &failed, &recent24h)
	return
}

// BatchLatestByInfoHashes returns a map of lowercase info_hash -> latest Job in ONE single SQL query (zero N+1).
func (st *Store) BatchLatestByInfoHashes(ctx context.Context, hashes []string) (map[string]Job, error) {
	result := make(map[string]Job)
	if len(hashes) == 0 {
		return result, nil
	}
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(hashes))
	args := make([]any, 0, len(hashes))
	placeholders := make([]string, 0, len(hashes))
	for _, h := range hashes {
		norm := strings.ToLower(strings.TrimSpace(h))
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		args = append(args, norm)
		placeholders = append(placeholders, "?")
	}
	if len(args) == 0 {
		return result, nil
	}

	// Single query selecting the highest-ID row per LOWER(info_hash).
	query := `
		SELECT ` + jobSelectCols + `
		FROM upload115_jobs
		WHERE id IN (
			SELECT MAX(id)
			FROM upload115_jobs
			WHERE LOWER(info_hash) IN (` + strings.Join(placeholders, ",") + `)
			GROUP BY LOWER(info_hash)
		)
	`
	rows, err := st.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(strings.TrimSpace(j.InfoHash))
		if key != "" {
			result[key] = j
		}
	}
	return result, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
