package ingestion

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/legacycrypto"
)

const (
	transferSettingsKey      = "transfer_settings"
	transferSettingsCategory = "transfer"
	encPrefix                = "enc:v1:"
)

// Store manages SQLite persistence for download clients, cleanup runs/history,
// fake-seed observations, and unified transfer settings.
// When reader/writer are nil, it degrades gracefully to thread-safe in-memory storage.
type Store struct {
	coreReader      *sql.DB
	coreWriter      *sql.DB
	telReader       *sql.DB
	telWriter       *sql.DB
	secretKey       [32]byte
	hasKey          bool
	legacyKeyMu     sync.RWMutex
	legacySecretKey string

	schemaMu      sync.Mutex
	schemaEnsured bool

	memMu           sync.RWMutex
	memClients      []DownloadClientConfig
	memTransfer     *TransferSettings
	memRuns         []CleanupRun
	memHistory      []CleanupHistoryItem
	memObservations map[string]taskObservation
	memNextHistID   int64
}

// NewStore creates an ingestion persistence store.
// If telReader/telWriter are nil, cleanup runs/history/observations share coreReader/coreWriter.
func NewStore(coreReader, coreWriter, telReader, telWriter *sql.DB, secretKey []byte) *Store {
	if coreReader == nil && coreWriter != nil {
		coreReader = coreWriter
	}
	if telReader == nil && telWriter != nil {
		telReader = telWriter
	}
	if telReader == nil {
		telReader = coreReader
	}
	if telWriter == nil {
		telWriter = coreWriter
	}
	s := &Store{
		coreReader:      coreReader,
		coreWriter:      coreWriter,
		telReader:       telReader,
		telWriter:       telWriter,
		memObservations: make(map[string]taskObservation),
	}
	if len(secretKey) > 0 {
		s.secretKey = sha256.Sum256(secretKey)
		s.hasKey = true
	}
	return s
}

// SetLegacySecretKey configures the legacy Python SECRET_KEY used to decrypt migrated ENC2: secrets.
func (s *Store) SetLegacySecretKey(key string) {
	if s == nil {
		return
	}
	s.legacyKeyMu.Lock()
	s.legacySecretKey = strings.TrimSpace(key)
	s.legacyKeyMu.Unlock()
}

func (s *Store) getLegacySecretKey() string {
	if s == nil {
		return ""
	}
	s.legacyKeyMu.RLock()
	k := s.legacySecretKey
	s.legacyKeyMu.RUnlock()
	return k
}

// EnsureSchema idempotently initializes all ingestion tables and indexes.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()

	if s.coreWriter != nil {
		coreDDLs := []string{
			`CREATE TABLE IF NOT EXISTS system_settings (
				key TEXT PRIMARY KEY,
				value_json TEXT NOT NULL DEFAULT '{}',
				category TEXT NOT NULL DEFAULT 'general',
				description TEXT NOT NULL DEFAULT '',
				updated_by TEXT NOT NULL DEFAULT '',
				updated_at TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_system_settings_category ON system_settings (category)`,
			`CREATE TABLE IF NOT EXISTS download_clients (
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
			)`,
			`CREATE TABLE IF NOT EXISTS download_task_links (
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
				UNIQUE(client_id, task_id)
			)`,
		}
		for _, ddl := range coreDDLs {
			if _, err := s.coreWriter.ExecContext(ctx, ddl); err != nil {
				return fmt.Errorf("ingestion ensure core schema: %w", err)
			}
		}
	}

	if s.telWriter != nil {
		telDDLs := []string{
			`CREATE TABLE IF NOT EXISTS download_cleanup_runs (
				run_id TEXT PRIMARY KEY,
				trigger TEXT NOT NULL DEFAULT 'manual',
				dry_run INTEGER NOT NULL DEFAULT 1,
				delete_files INTEGER NOT NULL DEFAULT 0,
				status TEXT NOT NULL DEFAULT 'ok',
				matched_count INTEGER NOT NULL DEFAULT 0,
				deleted_count INTEGER NOT NULL DEFAULT 0,
				failed_count INTEGER NOT NULL DEFAULT 0,
				started_at TEXT NOT NULL,
				finished_at TEXT NOT NULL,
				message TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_download_cleanup_runs_started_at ON download_cleanup_runs (started_at DESC)`,
			`CREATE TABLE IF NOT EXISTS download_cleanup_history (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				run_id TEXT NOT NULL,
				client_id INTEGER NOT NULL DEFAULT 0,
				client_name TEXT NOT NULL DEFAULT '',
				hash TEXT NOT NULL,
				name TEXT NOT NULL DEFAULT '',
				reason TEXT NOT NULL DEFAULT '',
				progress REAL NOT NULL DEFAULT 0,
				save_path TEXT NOT NULL DEFAULT '',
				action TEXT NOT NULL DEFAULT '',
				dry_run INTEGER NOT NULL DEFAULT 1,
				error TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_download_cleanup_history_run_id ON download_cleanup_history (run_id, id DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_download_cleanup_history_created_at ON download_cleanup_history (created_at DESC)`,
			`CREATE TABLE IF NOT EXISTS download_cleanup_observations (
				obs_key TEXT PRIMARY KEY,
				hash TEXT NOT NULL,
				added_at TEXT NOT NULL DEFAULT '',
				completed_at TEXT NOT NULL DEFAULT '',
				downloaded_bytes INTEGER NOT NULL DEFAULT 0,
				last_progress REAL NOT NULL DEFAULT 0,
				stalled_since_at TEXT NOT NULL DEFAULT '',
				last_seen_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_download_cleanup_obs_last_seen ON download_cleanup_observations (last_seen_at)`,
		}
		for _, ddl := range telDDLs {
			if _, err := s.telWriter.ExecContext(ctx, ddl); err != nil {
				return fmt.Errorf("ingestion ensure telemetry schema: %w", err)
			}
		}
	}

	s.schemaEnsured = true
	return nil
}

func (s *Store) ensureSchemaIfNeeded(ctx context.Context) error {
	s.schemaMu.Lock()
	ensured := s.schemaEnsured
	s.schemaMu.Unlock()
	if ensured {
		return nil
	}
	return s.EnsureSchema(ctx)
}

// ListDownloadClients returns configured download clients (enabled only when enabledOnly is true).
func (s *Store) ListDownloadClients(ctx context.Context, enabledOnly bool) ([]DownloadClientConfig, error) {
	if s.coreReader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]DownloadClientConfig, 0, len(s.memClients))
		for _, c := range s.memClients {
			if enabledOnly && !c.Enabled {
				continue
			}
			out = append(out, c)
		}
		return out, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}

	query := `SELECT id, name, client_type, base_url, COALESCE(username, ''), COALESCE(password_enc, ''),
	                 enabled, is_default, verify_tls, COALESCE(default_category, '')
	          FROM download_clients`
	if enabledOnly {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY is_default DESC, id ASC`

	rows, err := s.coreReader.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("ingestion list download_clients: %w", err)
	}
	defer rows.Close()

	var out []DownloadClientConfig
	for rows.Next() {
		var c DownloadClientConfig
		var passEnc string
		var enabled, isDefault, verifyTLS int
		if err := rows.Scan(
			&c.ID, &c.Name, &c.ClientType, &c.BaseURL, &c.Username, &passEnc,
			&enabled, &isDefault, &verifyTLS, &c.DefaultCategory,
		); err != nil {
			return nil, fmt.Errorf("ingestion scan download_client: %w", err)
		}
		c.Enabled = enabled != 0
		c.IsDefault = isDefault != 0
		c.VerifyTLS = verifyTLS != 0
		c.Password = s.decryptString(passEnc)
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpsertDownloadClient inserts or updates a download client record.
func (s *Store) UpsertDownloadClient(ctx context.Context, cfg DownloadClientConfig, now time.Time) (DownloadClientConfig, error) {
	ts := now.UTC().Format(SQLiteTimeLayout)
	if s.coreWriter == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if cfg.ID <= 0 {
			cfg.ID = int64(len(s.memClients) + 1)
			s.memClients = append(s.memClients, cfg)
			return cfg, nil
		}
		for i := range s.memClients {
			if s.memClients[i].ID == cfg.ID {
				if cfg.Password == "" {
					cfg.Password = s.memClients[i].Password
				}
				s.memClients[i] = cfg
				return cfg, nil
			}
		}
		s.memClients = append(s.memClients, cfg)
		return cfg, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return cfg, err
	}

	var passEnc string
	if cfg.Password != "" {
		var encErr error
		passEnc, encErr = s.encryptString(cfg.Password)
		if encErr != nil {
			return cfg, encErr
		}
	}
	if cfg.ID <= 0 {
		res, err := s.coreWriter.ExecContext(ctx,
			`INSERT INTO download_clients (name, client_type, base_url, username, password_enc, enabled, is_default, verify_tls, default_category, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			cfg.Name, cfg.ClientType, cfg.BaseURL, cfg.Username, passEnc,
			boolToInt(cfg.Enabled), boolToInt(cfg.IsDefault), boolToInt(cfg.VerifyTLS),
			cfg.DefaultCategory, ts, ts,
		)
		if err != nil {
			return cfg, fmt.Errorf("ingestion insert download_client: %w", err)
		}
		id, _ := res.LastInsertId()
		cfg.ID = id
		return cfg, nil
	}

	if cfg.Password == "" {
		var existingEnc string
		if err := s.coreReader.QueryRowContext(ctx, `SELECT COALESCE(password_enc, '') FROM download_clients WHERE id = ?`, cfg.ID).Scan(&existingEnc); err == nil {
			passEnc = existingEnc
			cfg.Password = s.decryptString(existingEnc)
			if legacycrypto.IsEncrypted(existingEnc) && cfg.Password != "" && s.hasKey {
				if reEnc, encErr := s.encryptString(cfg.Password); encErr == nil && reEnc != "" {
					passEnc = reEnc
				}
			}
		}
	}
	_, err := s.coreWriter.ExecContext(ctx,
		`UPDATE download_clients
		 SET name = ?, client_type = ?, base_url = ?, username = ?, password_enc = ?,
		     enabled = ?, is_default = ?, verify_tls = ?, default_category = ?, updated_at = ?
		 WHERE id = ?`,
		cfg.Name, cfg.ClientType, cfg.BaseURL, cfg.Username, passEnc,
		boolToInt(cfg.Enabled), boolToInt(cfg.IsDefault), boolToInt(cfg.VerifyTLS),
		cfg.DefaultCategory, ts, cfg.ID,
	)
	if err != nil {
		return cfg, fmt.Errorf("ingestion update download_client: %w", err)
	}
	return cfg, nil
}

// DeleteDownloadClient deletes a download client row by ID (returns false if not found).
func (s *Store) DeleteDownloadClient(ctx context.Context, id int64) (bool, error) {
	if s == nil {
		return false, nil
	}
	if s.coreWriter == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		for i, c := range s.memClients {
			if c.ID == id {
				s.memClients = append(s.memClients[:i], s.memClients[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return false, err
	}
	res, err := s.coreWriter.ExecContext(ctx, `DELETE FROM download_clients WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GetTransferSettings loads the persisted transfer settings (with secrets decrypted for internal use).
func (s *Store) GetTransferSettings(ctx context.Context) (TransferSettings, bool, error) {
	if s.coreReader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if s.memTransfer == nil {
			return TransferSettings{DefaultBackend: "115"}, false, nil
		}
		return *s.memTransfer, true, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return TransferSettings{}, false, err
	}

	var raw string
	var updatedAt string
	err := s.coreReader.QueryRowContext(
		ctx,
		`SELECT value_json, COALESCE(updated_at, '') FROM system_settings WHERE key = ?`,
		transferSettingsKey,
	).Scan(&raw, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TransferSettings{DefaultBackend: "115"}, false, nil
	}
	if err != nil {
		return TransferSettings{}, false, fmt.Errorf("ingestion query transfer_settings: %w", err)
	}

	var out TransferSettings
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return TransferSettings{}, false, fmt.Errorf("ingestion decode transfer_settings: %w", err)
	}
	out.Cloud115Cookie = s.decryptString(out.Cloud115Cookie)
	out.CD2Password = s.decryptString(out.CD2Password)
	out.CD2APIToken = s.decryptString(out.CD2APIToken)
	out.CMSAPIToken = s.decryptString(out.CMSAPIToken)
	out.MoviePilotToken = s.decryptString(out.MoviePilotToken)
	out.QuarkCookie = s.decryptString(out.QuarkCookie)
	if out.UpdatedAt == "" {
		out.UpdatedAt = updatedAt
	}
	if out.DefaultBackend == "" {
		out.DefaultBackend = "115"
	}
	return out, true, nil
}

// SaveTransferSettings persists unified transfer settings into system_settings.
func (s *Store) SaveTransferSettings(ctx context.Context, cfg TransferSettings, updatedBy string, now time.Time) (TransferSettings, error) {
	ts := now.UTC().Format(SQLiteTimeLayout)
	cfg.UpdatedAt = ts
	if strings.TrimSpace(cfg.DefaultBackend) == "" {
		cfg.DefaultBackend = "115"
	}

	if s.coreWriter == nil {
		s.memMu.Lock()
		copyCfg := cfg
		s.memTransfer = &copyCfg
		s.memMu.Unlock()
		return cfg, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return TransferSettings{}, err
	}

	stored := cfg
	var encErr error
	if stored.Cloud115Cookie, encErr = s.encryptString(cfg.Cloud115Cookie); encErr != nil {
		return TransferSettings{}, encErr
	}
	if stored.CD2Password, encErr = s.encryptString(cfg.CD2Password); encErr != nil {
		return TransferSettings{}, encErr
	}
	if stored.CD2APIToken, encErr = s.encryptString(cfg.CD2APIToken); encErr != nil {
		return TransferSettings{}, encErr
	}
	if stored.CMSAPIToken, encErr = s.encryptString(cfg.CMSAPIToken); encErr != nil {
		return TransferSettings{}, encErr
	}
	if stored.MoviePilotToken, encErr = s.encryptString(cfg.MoviePilotToken); encErr != nil {
		return TransferSettings{}, encErr
	}
	if stored.QuarkCookie, encErr = s.encryptString(cfg.QuarkCookie); encErr != nil {
		return TransferSettings{}, encErr
	}

	payload, err := json.Marshal(stored)
	if err != nil {
		return TransferSettings{}, fmt.Errorf("ingestion encode transfer_settings: %w", err)
	}

	_, err = s.coreWriter.ExecContext(
		ctx,
		`INSERT INTO system_settings (key, value_json, category, description, updated_by, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET
		   value_json = excluded.value_json,
		   category = excluded.category,
		   updated_by = excluded.updated_by,
		   updated_at = excluded.updated_at`,
		transferSettingsKey,
		string(payload),
		transferSettingsCategory,
		"Unified transfer configuration (115/CD2/CMS/MoviePilot/Quark)",
		strings.TrimSpace(updatedBy),
		ts,
	)
	if err != nil {
		return TransferSettings{}, fmt.Errorf("ingestion upsert transfer_settings: %w", err)
	}
	return cfg, nil
}

// UpsertObservation updates observation metadata for a torrent hash and returns the stored observation.
func (s *Store) UpsertObservation(ctx context.Context, clientID int64, task DownloadTask, now time.Time) (taskObservation, error) {
	obsKey := fmt.Sprintf("%d:%s", clientID, task.Hash)
	nowUTC := now.UTC()
	nowStr := nowUTC.Format(SQLiteTimeLayout)
	addedAt := parseFlexibleTime(task.AddedAt)
	completedAt := parseFlexibleTime(task.CompletedAt)

	if s.telWriter == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		existing, ok := s.memObservations[obsKey]
		if !ok {
			stalledSince := time.Time{}
			if isStalledCandidate(task) {
				if !addedAt.IsZero() {
					stalledSince = addedAt
				} else {
					stalledSince = nowUTC
				}
			}
			obs := taskObservation{
				Hash:         task.Hash,
				AddedAt:      addedAt,
				CompletedAt:  completedAt,
				Downloaded:   task.DownloadedBytes,
				LastProgress: task.Progress,
				StalledSince: stalledSince,
				LastSeenAt:   nowUTC,
			}
			s.memObservations[obsKey] = obs
			return obs, nil
		}
		if task.Progress > existing.LastProgress+0.01 || task.DownloadSpeed > 0 {
			existing.StalledSince = time.Time{}
		} else if isStalledCandidate(task) && existing.StalledSince.IsZero() {
			existing.StalledSince = nowUTC
		}
		existing.Downloaded = task.DownloadedBytes
		existing.LastProgress = task.Progress
		existing.LastSeenAt = nowUTC
		if existing.AddedAt.IsZero() && !addedAt.IsZero() {
			existing.AddedAt = addedAt
		}
		if existing.CompletedAt.IsZero() && !completedAt.IsZero() {
			existing.CompletedAt = completedAt
		}
		s.memObservations[obsKey] = existing
		return existing, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return taskObservation{}, err
	}

	var prevAdded, prevCompleted, prevStalled, prevLastSeen string
	var prevDownloaded int64
	var prevProgress float64
	err := s.telReader.QueryRowContext(
		ctx,
		`SELECT added_at, completed_at, downloaded_bytes, last_progress, stalled_since_at, last_seen_at
		 FROM download_cleanup_observations WHERE obs_key = ?`,
		obsKey,
	).Scan(&prevAdded, &prevCompleted, &prevDownloaded, &prevProgress, &prevStalled, &prevLastSeen)

	var obs taskObservation
	obs.Hash = task.Hash
	obs.Downloaded = task.DownloadedBytes
	obs.LastProgress = task.Progress
	obs.LastSeenAt = nowUTC
	obs.AddedAt = addedAt
	obs.CompletedAt = completedAt

	if errors.Is(err, sql.ErrNoRows) {
		if isStalledCandidate(task) {
			if !addedAt.IsZero() {
				obs.StalledSince = addedAt
			} else {
				obs.StalledSince = nowUTC
			}
		}
	} else if err != nil {
		return taskObservation{}, fmt.Errorf("ingestion query observation: %w", err)
	} else {
		if obs.AddedAt.IsZero() {
			obs.AddedAt = parseFlexibleTime(prevAdded)
		}
		if obs.CompletedAt.IsZero() {
			obs.CompletedAt = parseFlexibleTime(prevCompleted)
		}
		obs.StalledSince = parseFlexibleTime(prevStalled)
		if task.Progress > prevProgress+0.01 || task.DownloadSpeed > 0 {
			obs.StalledSince = time.Time{}
		} else if isStalledCandidate(task) && obs.StalledSince.IsZero() {
			obs.StalledSince = nowUTC
		}
	}

	addedStr := ""
	if !obs.AddedAt.IsZero() {
		addedStr = obs.AddedAt.UTC().Format(SQLiteTimeLayout)
	}
	completedStr := ""
	if !obs.CompletedAt.IsZero() {
		completedStr = obs.CompletedAt.UTC().Format(SQLiteTimeLayout)
	}
	stalledStr := ""
	if !obs.StalledSince.IsZero() {
		stalledStr = obs.StalledSince.UTC().Format(SQLiteTimeLayout)
	}

	_, err = s.telWriter.ExecContext(
		ctx,
		`INSERT INTO download_cleanup_observations (obs_key, hash, added_at, completed_at, downloaded_bytes, last_progress, stalled_since_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(obs_key) DO UPDATE SET
		   added_at = CASE WHEN excluded.added_at <> '' THEN excluded.added_at ELSE download_cleanup_observations.added_at END,
		   completed_at = CASE WHEN excluded.completed_at <> '' THEN excluded.completed_at ELSE download_cleanup_observations.completed_at END,
		   downloaded_bytes = excluded.downloaded_bytes,
		   last_progress = excluded.last_progress,
		   stalled_since_at = excluded.stalled_since_at,
		   last_seen_at = excluded.last_seen_at`,
		obsKey, task.Hash, addedStr, completedStr, obs.Downloaded, obs.LastProgress, stalledStr, nowStr,
	)
	if err != nil {
		return taskObservation{}, fmt.Errorf("ingestion upsert observation: %w", err)
	}
	return obs, nil
}

// SaveCleanupRun persists a cleanup run summary and all associated task history items.
func (s *Store) SaveCleanupRun(ctx context.Context, run CleanupRun, items []CleanupHistoryItem) ([]CleanupHistoryItem, error) {
	if s.telWriter == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memRuns = append([]CleanupRun{run}, s.memRuns...)
		saved := make([]CleanupHistoryItem, 0, len(items))
		for _, it := range items {
			s.memNextHistID++
			it.ID = s.memNextHistID
			saved = append(saved, it)
			s.memHistory = append([]CleanupHistoryItem{it}, s.memHistory...)
		}
		return saved, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}

	tx, err := s.telWriter.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("ingestion begin cleanup_run tx: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(
		ctx,
		`INSERT INTO download_cleanup_runs (run_id, trigger, dry_run, delete_files, status, matched_count, deleted_count, failed_count, started_at, finished_at, message)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.RunID, run.Trigger, boolToInt(run.DryRun), boolToInt(run.DeleteFiles), run.Status,
		run.MatchedCount, run.DeletedCount, run.FailedCount, run.StartedAt, run.FinishedAt, run.Message,
	)
	if err != nil {
		return nil, fmt.Errorf("ingestion insert cleanup_run: %w", err)
	}

	saved := make([]CleanupHistoryItem, 0, len(items))
	for _, it := range items {
		res, err := tx.ExecContext(
			ctx,
			`INSERT INTO download_cleanup_history (run_id, client_id, client_name, hash, name, reason, progress, save_path, action, dry_run, error, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			run.RunID, it.ClientID, it.ClientName, it.Hash, it.Name, it.Reason,
			it.Progress, it.SavePath, it.Action, boolToInt(it.DryRun), it.Error, it.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("ingestion insert cleanup_history: %w", err)
		}
		it.ID, _ = res.LastInsertId()
		saved = append(saved, it)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ingestion commit cleanup_run tx: %w", err)
	}
	return saved, nil
}

// GetCleanupStats returns aggregate cleanup run stats and the most recent run.
func (s *Store) GetCleanupStats(ctx context.Context) (lastRun *CleanupRun, totalRuns int64, totalDeleted int64, observedTasks int64, err error) {
	if s.telReader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		totalRuns = int64(len(s.memRuns))
		for _, r := range s.memRuns {
			totalDeleted += int64(r.DeletedCount)
		}
		if len(s.memRuns) > 0 {
			cp := s.memRuns[0]
			lastRun = &cp
		}
		observedTasks = int64(len(s.memObservations))
		return lastRun, totalRuns, totalDeleted, observedTasks, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, 0, 0, err
	}

	_ = s.telReader.QueryRowContext(
		ctx,
		`SELECT COUNT(1), COALESCE(SUM(deleted_count), 0) FROM download_cleanup_runs`,
	).Scan(&totalRuns, &totalDeleted)

	_ = s.telReader.QueryRowContext(
		ctx,
		`SELECT COUNT(1) FROM download_cleanup_observations`,
	).Scan(&observedTasks)

	var r CleanupRun
	var dryRun, delFiles int
	err = s.telReader.QueryRowContext(
		ctx,
		`SELECT run_id, trigger, dry_run, delete_files, status, matched_count, deleted_count, failed_count, started_at, finished_at, message
		 FROM download_cleanup_runs
		 ORDER BY started_at DESC
		 LIMIT 1`,
	).Scan(
		&r.RunID, &r.Trigger, &dryRun, &delFiles, &r.Status,
		&r.MatchedCount, &r.DeletedCount, &r.FailedCount, &r.StartedAt, &r.FinishedAt, &r.Message,
	)
	if err == nil {
		r.DryRun = dryRun != 0
		r.DeleteFiles = delFiles != 0
		lastRun = &r
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, 0, 0, fmt.Errorf("ingestion query last cleanup_run: %w", err)
	}
	return lastRun, totalRuns, totalDeleted, observedTasks, nil
}

// ListCleanupHistory returns paginated cleanup runs and history items.
func (s *Store) ListCleanupHistory(ctx context.Context, runID string, dryRunFilter *bool, limit, offset int) ([]CleanupRun, []CleanupHistoryItem, int, int, error) {
	if s.telReader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		runs := make([]CleanupRun, 0)
		for _, r := range s.memRuns {
			if runID != "" && r.RunID != runID {
				continue
			}
			if dryRunFilter != nil && r.DryRun != *dryRunFilter {
				continue
			}
			runs = append(runs, r)
		}
		items := make([]CleanupHistoryItem, 0)
		for _, it := range s.memHistory {
			if runID != "" && it.RunID != runID {
				continue
			}
			if dryRunFilter != nil && it.DryRun != *dryRunFilter {
				continue
			}
			items = append(items, it)
		}
		totalRuns := len(runs)
		totalItems := len(items)
		runs = slicePage(runs, limit, offset)
		items = slicePage(items, limit, offset)
		return runs, items, totalRuns, totalItems, nil
	}
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, nil, 0, 0, err
	}

	var where []string
	var args []any
	if strings.TrimSpace(runID) != "" {
		where = append(where, `run_id = ?`)
		args = append(args, strings.TrimSpace(runID))
	}
	if dryRunFilter != nil {
		where = append(where, `dry_run = ?`)
		args = append(args, boolToInt(*dryRunFilter))
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var totalRuns int
	if err := s.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM download_cleanup_runs`+clause, args...).Scan(&totalRuns); err != nil {
		return nil, nil, 0, 0, fmt.Errorf("ingestion count cleanup_runs: %w", err)
	}

	runArgs := append(append([]any{}, args...), limit, offset)
	runRows, err := s.telReader.QueryContext(
		ctx,
		`SELECT run_id, trigger, dry_run, delete_files, status, matched_count, deleted_count, failed_count, started_at, finished_at, message
		 FROM download_cleanup_runs`+clause+`
		 ORDER BY started_at DESC
		 LIMIT ? OFFSET ?`,
		runArgs...,
	)
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("ingestion query cleanup_runs: %w", err)
	}
	defer runRows.Close()

	runs := make([]CleanupRun, 0)
	for runRows.Next() {
		var r CleanupRun
		var dr, df int
		if err := runRows.Scan(
			&r.RunID, &r.Trigger, &dr, &df, &r.Status,
			&r.MatchedCount, &r.DeletedCount, &r.FailedCount, &r.StartedAt, &r.FinishedAt, &r.Message,
		); err != nil {
			return nil, nil, 0, 0, fmt.Errorf("ingestion scan cleanup_run: %w", err)
		}
		r.DryRun = dr != 0
		r.DeleteFiles = df != 0
		runs = append(runs, r)
	}
	if err := runRows.Err(); err != nil {
		return nil, nil, 0, 0, err
	}

	var totalItems int
	if err := s.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM download_cleanup_history`+clause, args...).Scan(&totalItems); err != nil {
		return nil, nil, 0, 0, fmt.Errorf("ingestion count cleanup_history: %w", err)
	}

	itemArgs := append(append([]any{}, args...), limit, offset)
	itemRows, err := s.telReader.QueryContext(
		ctx,
		`SELECT id, run_id, client_id, client_name, hash, name, reason, progress, save_path, action, dry_run, error, created_at
		 FROM download_cleanup_history`+clause+`
		 ORDER BY created_at DESC, id DESC
		 LIMIT ? OFFSET ?`,
		itemArgs...,
	)
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("ingestion query cleanup_history: %w", err)
	}
	defer itemRows.Close()

	items := make([]CleanupHistoryItem, 0)
	for itemRows.Next() {
		var it CleanupHistoryItem
		var dr int
		if err := itemRows.Scan(
			&it.ID, &it.RunID, &it.ClientID, &it.ClientName, &it.Hash, &it.Name,
			&it.Reason, &it.Progress, &it.SavePath, &it.Action, &dr, &it.Error, &it.CreatedAt,
		); err != nil {
			return nil, nil, 0, 0, fmt.Errorf("ingestion scan cleanup_history: %w", err)
		}
		it.DryRun = dr != 0
		it.Forced = strings.HasPrefix(it.Reason, "forced:")
		items = append(items, it)
	}
	if err := itemRows.Err(); err != nil {
		return nil, nil, 0, 0, err
	}

	return runs, items, totalRuns, totalItems, nil
}

func (s *Store) encryptString(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if !s.hasKey {
		return "", ErrEncryptionKeyRequired
	}
	block, err := aes.NewCipher(s.secretKey[:])
	if err != nil {
		return "", fmt.Errorf("ingestion encrypt cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("ingestion encrypt gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("ingestion encrypt nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *Store) decryptString(stored string) string {
	if stored == "" {
		return ""
	}
	trimmed := strings.TrimSpace(stored)
	if strings.HasPrefix(trimmed, encPrefix) {
		if !s.hasKey {
			return ""
		}
		raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(trimmed, encPrefix))
		if err != nil {
			return ""
		}
		block, err := aes.NewCipher(s.secretKey[:])
		if err != nil {
			return ""
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil || len(raw) < gcm.NonceSize() {
			return ""
		}
		nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
		pt, err := gcm.Open(nil, nonce, ciphertext, nil)
		if err != nil {
			return ""
		}
		return string(pt)
	}
	if legacycrypto.IsEncrypted(trimmed) {
		legacyKey := s.getLegacySecretKey()
		if legacyKey == "" {
			return ""
		}
		pt, err := legacycrypto.Decrypt(trimmed, legacyKey)
		if err != nil {
			return ""
		}
		return pt
	}
	return stored
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func slicePage[T any](in []T, limit, offset int) []T {
	if offset >= len(in) {
		return []T{}
	}
	end := offset + limit
	if end > len(in) {
		end = len(in)
	}
	out := make([]T, end-offset)
	copy(out, in[offset:end])
	return out
}
