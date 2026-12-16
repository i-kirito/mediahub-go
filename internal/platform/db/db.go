package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	DefaultBusyTimeoutMS = 5000
	DefaultReadMaxConns  = 4
)

// Options configures the dual SQLite WAL database manager.
type Options struct {
	DataDir             string
	MediaHubDBPath      string
	TelemetryDBPath     string
	MediaHubMigrations  fs.FS
	TelemetryMigrations fs.FS
	ReadMaxConns        int
	BusyTimeoutMS       int
}

// SQLiteDB wraps a single SQLite database with strict read/write connection pool separation.
// Writer is pinned to MaxOpenConns(1) to avoid SQLITE_BUSY write-lock contention.
type SQLiteDB struct {
	Name   string
	Path   string
	Reader *sql.DB
	Writer *sql.DB
}

// DBStats summarizes health and storage metadata for one SQLite database.
type DBStats struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Healthy       bool   `json:"healthy"`
	JournalMode   string `json:"journal_mode"`
	ForeignKeys   bool   `json:"foreign_keys"`
	BusyTimeoutMS int    `json:"busy_timeout_ms"`
	AutoVacuum    int    `json:"auto_vacuum"`
	SchemaVersion string `json:"schema_version"`
	PageCount     int64  `json:"page_count"`
	FreelistCount int64  `json:"freelist_count"`
	FileSizeBytes int64  `json:"file_size_bytes"`
	Error         string `json:"error,omitempty"`
}

// DualStatus reports status for both mediahub.db and telemetry.db.
type DualStatus struct {
	MediaHub  DBStats `json:"mediahub"`
	Telemetry DBStats `json:"telemetry"`
}

// TelemetryCleanupResult describes rows removed and vacuum work performed during TTL cleanup.
type TelemetryCleanupResult struct {
	CutoffUTC      string           `json:"cutoff_utc"`
	DeletedByTable map[string]int64 `json:"deleted_by_table"`
	TotalDeleted   int64            `json:"total_deleted"`
	VacuumPages    int              `json:"vacuum_pages"`
}

// Manager owns the dual SQLite WAL databases (mediahub.db + telemetry.db).
type Manager struct {
	MediaHub        *SQLiteDB
	Telemetry       *SQLiteDB
	telemetryTables []string
}

// Open initializes both SQLite databases in WAL mode, sets up read/write pools, and runs embedded migrations.
func Open(ctx context.Context, opts Options) (*Manager, error) {
	if opts.BusyTimeoutMS <= 0 {
		opts.BusyTimeoutMS = DefaultBusyTimeoutMS
	}
	if opts.ReadMaxConns <= 0 {
		opts.ReadMaxConns = DefaultReadMaxConns
	}
	if opts.MediaHubDBPath == "" {
		if opts.DataDir == "" {
			return nil, errors.New("db.Open: DataDir or MediaHubDBPath is required")
		}
		opts.MediaHubDBPath = filepath.Join(opts.DataDir, "mediahub.db")
	}
	if opts.TelemetryDBPath == "" {
		if opts.DataDir == "" {
			return nil, errors.New("db.Open: DataDir or TelemetryDBPath is required")
		}
		opts.TelemetryDBPath = filepath.Join(opts.DataDir, "telemetry.db")
	}

	mh, err := openSingle(ctx, "mediahub", opts.MediaHubDBPath, opts.BusyTimeoutMS, opts.ReadMaxConns, false)
	if err != nil {
		return nil, fmt.Errorf("open mediahub.db: %w", err)
	}
	tel, err := openSingle(ctx, "telemetry", opts.TelemetryDBPath, opts.BusyTimeoutMS, opts.ReadMaxConns, true)
	if err != nil {
		_ = mh.Close()
		return nil, fmt.Errorf("open telemetry.db: %w", err)
	}

	if opts.MediaHubMigrations != nil {
		if _, err := RunMigrations(ctx, mh.Writer, opts.MediaHubMigrations); err != nil {
			_ = tel.Close()
			_ = mh.Close()
			return nil, fmt.Errorf("migrate mediahub.db: %w", err)
		}
	}
	if opts.TelemetryMigrations != nil {
		if _, err := RunMigrations(ctx, tel.Writer, opts.TelemetryMigrations); err != nil {
			_ = tel.Close()
			_ = mh.Close()
			return nil, fmt.Errorf("migrate telemetry.db: %w", err)
		}
	}

	return &Manager{
		MediaHub:  mh,
		Telemetry: tel,
		telemetryTables: []string{
			"telemetry_events",
			"webhook_delivery_logs",
			"audit_logs",
			"notification_deliveries",
			"webhook_events",
			"playback_stats_cache",
			"emby_scrape_events",
			"download_cleanup_history",
		},
	}, nil
}

func openSingle(ctx context.Context, name, path string, busyTimeoutMS, readMaxConns int, incrementalVacuum bool) (*SQLiteDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %q: %w", filepath.Dir(path), err)
	}

	writerDSN := buildDSN(path, busyTimeoutMS, false, incrementalVacuum)
	writer, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		return nil, fmt.Errorf("sql.Open writer: %w", err)
	}
	// Strictly 1 open writer connection to prevent SQLITE_BUSY write contention.
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)

	if err := initWriterPragmas(ctx, writer, busyTimeoutMS, incrementalVacuum); err != nil {
		_ = writer.Close()
		return nil, err
	}

	readerDSN := buildDSN(path, busyTimeoutMS, true, false)
	reader, err := sql.Open("sqlite", readerDSN)
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("sql.Open reader: %w", err)
	}
	reader.SetMaxOpenConns(readMaxConns)
	reader.SetMaxIdleConns(readMaxConns)
	reader.SetConnMaxLifetime(30 * time.Minute)

	if err := reader.PingContext(ctx); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, fmt.Errorf("ping reader: %w", err)
	}

	return &SQLiteDB{
		Name:   name,
		Path:   path,
		Reader: reader,
		Writer: writer,
	}, nil
}

func buildDSN(path string, busyTimeoutMS int, readOnly bool, incrementalVacuum bool) string {
	absPath := filepath.ToSlash(path)
	// Preserve exact pragma ordering: auto_vacuum must run before journal_mode(WAL) creates page 1.
	pragmas := make([]string, 0, 5)
	if !readOnly && incrementalVacuum {
		pragmas = append(pragmas, "auto_vacuum(INCREMENTAL)")
	}
	pragmas = append(pragmas,
		fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS),
		"foreign_keys(ON)",
		"synchronous(NORMAL)",
	)
	if readOnly {
		pragmas = append(pragmas, "query_only(ON)")
	} else {
		pragmas = append(pragmas, "journal_mode(WAL)")
	}
	parts := make([]string, 0, len(pragmas))
	for _, p := range pragmas {
		parts = append(parts, "_pragma="+url.QueryEscape(p))
	}
	return fmt.Sprintf("file:%s?%s", absPath, strings.Join(parts, "&"))
}

func initWriterPragmas(ctx context.Context, writer *sql.DB, busyTimeoutMS int, incrementalVacuum bool) error {
	if err := writer.PingContext(ctx); err != nil {
		return fmt.Errorf("ping writer: %w", err)
	}
	if incrementalVacuum {
		var mode int
		if err := writer.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&mode); err == nil && mode != 2 {
			if _, err := writer.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
				return fmt.Errorf("set auto_vacuum=INCREMENTAL: %w", err)
			}
			// A one-time VACUUM activates INCREMENTAL auto_vacuum on an already-initialized DB.
			if _, err := writer.ExecContext(ctx, `VACUUM`); err != nil {
				return fmt.Errorf("vacuum to enable incremental auto_vacuum: %w", err)
			}
		}
	}
	pragmas := []string{
		`PRAGMA journal_mode = WAL`,
		fmt.Sprintf(`PRAGMA busy_timeout = %d`, busyTimeoutMS),
		`PRAGMA foreign_keys = ON`,
		`PRAGMA synchronous = NORMAL`,
	}
	for _, stmt := range pragmas {
		if _, err := writer.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec %q: %w", stmt, err)
		}
	}
	return nil
}

// Close closes both reader and writer pools for a single SQLiteDB.
func (s *SQLiteDB) Close() error {
	if s == nil {
		return nil
	}
	var errs []error
	if s.Reader != nil {
		if err := s.Reader.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.Writer != nil {
		if err := s.Writer.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close closes both mediahub.db and telemetry.db.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	return errors.Join(m.MediaHub.Close(), m.Telemetry.Close())
}

// Ping verifies both databases are reachable.
func (m *Manager) Ping(ctx context.Context) error {
	if err := m.MediaHub.Reader.PingContext(ctx); err != nil {
		return fmt.Errorf("mediahub reader ping: %w", err)
	}
	if err := m.MediaHub.Writer.PingContext(ctx); err != nil {
		return fmt.Errorf("mediahub writer ping: %w", err)
	}
	if err := m.Telemetry.Reader.PingContext(ctx); err != nil {
		return fmt.Errorf("telemetry reader ping: %w", err)
	}
	if err := m.Telemetry.Writer.PingContext(ctx); err != nil {
		return fmt.Errorf("telemetry writer ping: %w", err)
	}
	return nil
}

// Status collects runtime PRAGMA, schema version, and file size info for both databases.
func (m *Manager) Status(ctx context.Context) DualStatus {
	return DualStatus{
		MediaHub:  inspectDB(ctx, m.MediaHub),
		Telemetry: inspectDB(ctx, m.Telemetry),
	}
}

func inspectDB(ctx context.Context, s *SQLiteDB) DBStats {
	st := DBStats{
		Name: s.Name,
		Path: s.Path,
	}
	if err := s.Reader.PingContext(ctx); err != nil {
		st.Error = err.Error()
		return st
	}
	// Read all PRAGMAs exclusively through Reader so /api/go/status never contends for the single Writer lock.
	_ = s.Reader.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&st.JournalMode)
	var fk int
	_ = s.Reader.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk)
	st.ForeignKeys = fk == 1
	_ = s.Reader.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&st.BusyTimeoutMS)
	_ = s.Reader.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&st.AutoVacuum)
	_ = s.Reader.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&st.PageCount)
	_ = s.Reader.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&st.FreelistCount)
	_ = s.Reader.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), '') FROM schema_migrations`).Scan(&st.SchemaVersion)

	if fi, err := os.Stat(s.Path); err == nil {
		st.FileSizeBytes = fi.Size()
	}
	st.Healthy = true
	return st
}

// RunMigrations applies embedded *.sql migration files in lexical order using the schema_migrations table.
// Returns the number of newly applied migrations.
func RunMigrations(ctx context.Context, writer *sql.DB, fsys fs.FS) (int, error) {
	if _, err := writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at TEXT NOT NULL
		)
	`); err != nil {
		return 0, fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return 0, fmt.Errorf("read migrations dir: %w", err)
	}

	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		files = append(files, entry.Name())
	}
	sort.Strings(files)

	applied := 0
	for _, filename := range files {
		version := migrationVersion(filename)
		var exists int
		err := writer.QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, version).Scan(&exists)
		if err != nil {
			return applied, fmt.Errorf("check migration %s: %w", version, err)
		}
		if exists > 0 {
			continue
		}

		sqlBytes, err := fs.ReadFile(fsys, filename)
		if err != nil {
			return applied, fmt.Errorf("read migration %s: %w", filename, err)
		}

		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			return applied, fmt.Errorf("begin migration %s: %w", filename, err)
		}
		if _, err := tx.ExecContext(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			return applied, fmt.Errorf("exec migration %s: %w", filename, err)
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			version,
			filename,
			time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"),
		); err != nil {
			_ = tx.Rollback()
			return applied, fmt.Errorf("record migration %s: %w", filename, err)
		}
		if err := tx.Commit(); err != nil {
			return applied, fmt.Errorf("commit migration %s: %w", filename, err)
		}
		applied++
	}
	return applied, nil
}

func migrationVersion(filename string) string {
	base := strings.TrimSuffix(filename, ".sql")
	if idx := strings.IndexByte(base, '_'); idx > 0 {
		return base[:idx]
	}
	return base
}

// CleanupTelemetry deletes rows older than retentionDays from telemetry.db tables
// and runs PRAGMA incremental_vacuum to reclaim pages without locking the database.
func (m *Manager) CleanupTelemetry(ctx context.Context, now time.Time, retentionDays int, vacuumPages int) (TelemetryCleanupResult, error) {
	if retentionDays <= 0 {
		retentionDays = 30
	}
	if vacuumPages <= 0 {
		vacuumPages = 256
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	cutoff := now.UTC().AddDate(0, 0, -retentionDays).Format("2006-01-02T15:04:05.000000000Z")
	res := TelemetryCleanupResult{
		CutoffUTC:      cutoff,
		DeletedByTable: make(map[string]int64, len(m.telemetryTables)),
		VacuumPages:    vacuumPages,
	}

	tx, err := m.Telemetry.Writer.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("begin telemetry cleanup tx: %w", err)
	}
	defer tx.Rollback()

	for _, table := range m.telemetryTables {
		// Table names come exclusively from internal whitelist m.telemetryTables.
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&exists); err != nil {
			return res, fmt.Errorf("check table %s: %w", table, err)
		}
		if exists == 0 {
			continue
		}
		query := fmt.Sprintf(`DELETE FROM %s WHERE created_at < ?`, table)
		execRes, err := tx.ExecContext(ctx, query, cutoff)
		if err != nil {
			return res, fmt.Errorf("cleanup table %s: %w", table, err)
		}
		affected, err := execRes.RowsAffected()
		if err != nil {
			return res, fmt.Errorf("rows affected %s: %w", table, err)
		}
		res.DeletedByTable[table] = affected
		res.TotalDeleted += affected
	}

	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("commit telemetry cleanup tx: %w", err)
	}

	if _, err := m.Telemetry.Writer.ExecContext(ctx, fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, vacuumPages)); err != nil {
		return res, fmt.Errorf("incremental_vacuum: %w", err)
	}
	return res, nil
}
