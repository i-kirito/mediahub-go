package sysops

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var reSafeBackupFilename = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,120}\.db$`)

type dbTarget struct {
	name   string
	path   string
	reader *sql.DB
	writer *sql.DB
}

func (s *Service) dbTargets(selector string) ([]dbTarget, error) {
	all := []dbTarget{
		{name: "mediahub", path: s.store.mhPath, reader: s.store.mhReader, writer: s.store.mhWriter},
		{name: "telemetry", path: s.store.telPath, reader: s.store.telReader, writer: s.store.telWriter},
	}
	sel := strings.ToLower(strings.TrimSpace(selector))
	switch sel {
	case "", "all":
		return all, nil
	case "mediahub":
		return all[:1], nil
	case "telemetry":
		return all[1:], nil
	default:
		return nil, fmt.Errorf("%w: unsupported db target %q (expected mediahub, telemetry, or all)", ErrInvalidArgument, selector)
	}
}

func buildDBHealthCompatSummary(d DBHealthDetail) *DBHealthCompatSummary {
	return &DBHealthCompatSummary{
		Exists:        d.Configured,
		Healthy:       d.Healthy,
		QuickCheck:    d.QuickCheck,
		JournalMode:   d.JournalMode,
		SizeBytes:     d.FileSizeBytes,
		SizeMB:        bytesToMB(d.FileSizeBytes),
		WALSizeMB:     bytesToMB(d.WALSizeBytes),
		TableCount:    d.TableCount,
		SchemaVersion: d.SchemaVersion,
		Error:         d.Error,
	}
}

// GetDBHealth inspects PRAGMA quick_check, journal_mode, page metrics, and file/WAL sizes
// for both mediahub.db and telemetry.db.
func (s *Service) GetDBHealth(ctx context.Context) (DBHealthResponse, error) {
	mh := inspectSingleDBHealth(ctx, dbTarget{
		name: "mediahub", path: s.store.mhPath, reader: s.store.mhReader, writer: s.store.mhWriter,
	})
	tel := inspectSingleDBHealth(ctx, dbTarget{
		name: "telemetry", path: s.store.telPath, reader: s.store.telReader, writer: s.store.telWriter,
	})
	healthy := (!mh.Configured || mh.Healthy) && (!tel.Configured || tel.Healthy) && (mh.Configured || tel.Configured)
	return DBHealthResponse{
		Status:      "success",
		Healthy:     healthy,
		MediaHub:    mh,
		Telemetry:   tel,
		SystemDB:    buildDBHealthCompatSummary(mh),
		TelemetryDB: buildDBHealthCompatSummary(tel),
		TableCheck: &DBTableCheckSummary{
			Healthy:         healthy,
			TotalTables:     mh.TableCount + tel.TableCount,
			MediaHubTables:  mh.TableCount,
			TelemetryTables: tel.TableCount,
			MissingTables:   []string{},
		},
	}, nil
}

func inspectSingleDBHealth(ctx context.Context, t dbTarget) DBHealthDetail {
	d := DBHealthDetail{
		Name:       t.name,
		Path:       t.path,
		Configured: t.reader != nil,
	}
	if t.reader == nil {
		d.Error = "database reader not configured"
		return d
	}
	if err := t.reader.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&d.QuickCheck); err != nil {
		d.Error = fmt.Sprintf("quick_check failed: %v", err)
		return d
	}
	_ = t.reader.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&d.JournalMode)
	_ = t.reader.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&d.PageSize)
	_ = t.reader.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&d.PageCount)
	_ = t.reader.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&d.FreelistCount)
	_ = t.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&d.TableCount)
	_ = t.reader.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), '') FROM schema_migrations`).Scan(&d.SchemaVersion)

	if t.path != "" {
		if fi, err := os.Stat(t.path); err == nil {
			d.FileSizeBytes = fi.Size()
		}
		if fi, err := os.Stat(t.path + "-wal"); err == nil {
			d.WALSizeBytes = fi.Size()
		}
		if fi, err := os.Stat(t.path + "-shm"); err == nil {
			d.SHMSizeBytes = fi.Size()
		}
	}
	d.Healthy = strings.EqualFold(strings.TrimSpace(d.QuickCheck), "ok")
	if !d.Healthy && d.Error == "" {
		d.Error = "quick_check returned: " + d.QuickCheck
	}
	return d
}

// GetDBTables returns read-only row count statistics for tables in mediahub.db and/or telemetry.db.
func (s *Service) GetDBTables(ctx context.Context, dbSelector string) (DBTablesResponse, error) {
	targets, err := s.dbTargets(dbSelector)
	if err != nil {
		return DBTablesResponse{}, err
	}
	tables := make([]DBTableCount, 0)
	for _, t := range targets {
		if t.reader == nil {
			continue
		}
		rows, err := t.reader.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC`)
		if err != nil {
			return DBTablesResponse{}, fmt.Errorf("list %s tables: %w", t.name, err)
		}
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return DBTablesResponse{}, err
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return DBTablesResponse{}, err
		}
		_ = rows.Close()

		for _, tbl := range names {
			var cnt int64
			if err := t.reader.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(1) FROM %s`, quoteIdent(tbl))).Scan(&cnt); err != nil {
				return DBTablesResponse{}, fmt.Errorf("count %s.%s: %w", t.name, tbl, err)
			}
			tables = append(tables, DBTableCount{
				Database: t.name,
				Table:    tbl,
				RowCount: cnt,
			})
		}
	}
	return DBTablesResponse{
		Status: "success",
		Tables: tables,
	}, nil
}

// CheckpointDB executes PRAGMA wal_checkpoint(PASSIVE) on the selected database(s).
func (s *Service) CheckpointDB(ctx context.Context, dbSelector string) ([]DBCheckpointResult, error) {
	targets, err := s.dbTargets(dbSelector)
	if err != nil {
		return nil, err
	}
	results := make([]DBCheckpointResult, 0, len(targets))
	configured := 0
	for _, t := range targets {
		if t.writer == nil {
			continue
		}
		configured++
		res := DBCheckpointResult{Database: t.name}
		if err := t.writer.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&res.Busy, &res.LogFrames, &res.CheckpointedFrame); err != nil {
			res.Error = err.Error()
		}
		results = append(results, res)
	}
	if configured == 0 {
		return nil, fmt.Errorf("%w: no database writer configured", ErrDependencyNotConfigured)
	}
	return results, nil
}

func (s *Service) resolveBackupRoot(createIfMissing bool) (string, error) {
	dir := strings.TrimSpace(s.backupDir)
	if dir == "" {
		return "", fmt.Errorf("%w: backup directory is not configured", ErrDependencyNotConfigured)
	}
	if strings.ContainsRune(dir, '\x00') {
		return "", fmt.Errorf("%w: invalid backup directory", ErrPathTraversal)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	if fi, err := os.Lstat(absDir); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: backup directory cannot be a symlink", ErrPathTraversal)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("%w: backup path is not a directory", ErrPathTraversal)
		}
	} else if os.IsNotExist(err) {
		if !createIfMissing {
			return "", fmt.Errorf("%w: backup directory does not exist", ErrNotFound)
		}
		if mkErr := os.MkdirAll(absDir, 0o750); mkErr != nil {
			return "", fmt.Errorf("create backup directory: %w", mkErr)
		}
	} else {
		return "", err
	}

	resolved, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", fmt.Errorf("resolve backup directory: %w", err)
	}
	return resolved, nil
}

func validateBackupFilename(raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: null byte in filename", ErrPathTraversal)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: filename is required", ErrInvalidArgument)
	}
	if strings.ContainsAny(trimmed, "/\\") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%w: path traversal or directory separator is forbidden", ErrPathTraversal)
	}
	if filepath.Base(trimmed) != trimmed {
		return "", fmt.Errorf("%w: filename must be a plain basename", ErrPathTraversal)
	}
	if !reSafeBackupFilename.MatchString(trimmed) {
		return "", fmt.Errorf("%w: invalid backup filename %q (must match [a-zA-Z0-9._-]+.db)", ErrInvalidArgument, trimmed)
	}
	return trimmed, nil
}

func resolveBackupFile(resolvedDir, filename string, mustExist bool) (string, error) {
	safeName, err := validateBackupFilename(filename)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(resolvedDir, safeName)

	fi, lstatErr := os.Lstat(candidate)
	if mustExist {
		if lstatErr != nil {
			if os.IsNotExist(lstatErr) {
				return "", fmt.Errorf("%w: backup %q not found", ErrNotFound, safeName)
			}
			return "", lstatErr
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: symlink backup files are forbidden", ErrPathTraversal)
		}
		if !fi.Mode().IsRegular() {
			return "", fmt.Errorf("%w: backup target is not a regular file", ErrPathTraversal)
		}
		resolvedFile, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
		}
		rel, err := filepath.Rel(resolvedDir, resolvedFile)
		if err != nil || rel != safeName || strings.HasPrefix(rel, "..") {
			return "", fmt.Errorf("%w: backup escaped backupDir", ErrPathTraversal)
		}
		return resolvedFile, nil
	}

	if lstatErr == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: symlink target forbidden", ErrPathTraversal)
		}
		return "", fmt.Errorf("%w: backup file %q already exists", ErrInvalidArgument, safeName)
	} else if !os.IsNotExist(lstatErr) {
		return "", lstatErr
	}
	return candidate, nil
}

func checkSQLiteQuickCheck(ctx context.Context, dbPath string) (string, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=%s&_pragma=%s",
		filepath.ToSlash(dbPath),
		url.QueryEscape("query_only(ON)"),
		url.QueryEscape("busy_timeout(3000)"),
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", fmt.Errorf("%w: open backup: %v", ErrCorruptBackup, err)
	}
	defer conn.Close()

	var result string
	if err := conn.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&result); err != nil {
		return "", fmt.Errorf("%w: quick_check error: %v", ErrCorruptBackup, err)
	}
	if !strings.EqualFold(strings.TrimSpace(result), "ok") {
		return result, fmt.Errorf("%w: quick_check=%q", ErrCorruptBackup, result)
	}
	return result, nil
}

// ListBackups lists regular .db backup files inside the configured backupDir.
func (s *Service) ListBackups(_ context.Context) ([]DBBackupInfo, error) {
	resolvedDir, err := s.resolveBackupRoot(false)
	if err != nil {
		if errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "does not exist") {
			return []DBBackupInfo{}, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(resolvedDir)
	if err != nil {
		return nil, err
	}
	out := make([]DBBackupInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if !reSafeBackupFilename.MatchString(name) {
			continue
		}
		full := filepath.Join(resolvedDir, name)
		fi, err := os.Lstat(full)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		dbName := ""
		if strings.HasPrefix(name, "mediahub") {
			dbName = "mediahub"
		} else if strings.HasPrefix(name, "telemetry") {
			dbName = "telemetry"
		}
		modAt := formatTimeUTC(fi.ModTime().UTC())
		out = append(out, DBBackupInfo{
			Filename:   name,
			Database:   dbName,
			SizeBytes:  fi.Size(),
			SizeMB:     bytesToMB(fi.Size()),
			ModifiedAt: modAt,
			CreatedAt:  modAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModifiedAt != out[j].ModifiedAt {
			return out[i].ModifiedAt > out[j].ModifiedAt
		}
		return out[i].Filename < out[j].Filename
	})
	return out, nil
}

// CreateBackup creates an online consistent SQLite hot backup (VACUUM INTO) inside backupDir
// and verifies PRAGMA quick_check=ok on the resulting file.
func (s *Service) CreateBackup(ctx context.Context, req DBBackupRequest) ([]DBBackupInfo, error) {
	resolvedDir, err := s.resolveBackupRoot(true)
	if err != nil {
		return nil, err
	}
	dbSel := strings.TrimSpace(req.DB)
	if dbSel == "" {
		dbSel = "mediahub"
	}
	targets, err := s.dbTargets(dbSel)
	if err != nil {
		return nil, err
	}
	if len(targets) > 1 && strings.TrimSpace(req.Filename) != "" {
		return nil, fmt.Errorf("%w: custom filename is only valid for single-db backup", ErrInvalidArgument)
	}

	var created []DBBackupInfo
	for _, t := range targets {
		if t.writer == nil {
			continue
		}
		filename := strings.TrimSpace(req.Filename)
		if filename == "" {
			var rnd [3]byte
			_, _ = rand.Read(rnd[:])
			ts := s.nowFn().UTC().Format("20060102T150405Z")
			filename = fmt.Sprintf("%s_%s_%s.db", t.name, ts, hex.EncodeToString(rnd[:]))
		}
		destPath, err := resolveBackupFile(resolvedDir, filename, false)
		if err != nil {
			return nil, err
		}

		// Serialize with store write mutex for the selected DB.
		if t.name == "mediahub" {
			s.store.mhWriteMu.Lock()
			_, err = t.writer.ExecContext(ctx, `VACUUM INTO ?`, destPath)
			s.store.mhWriteMu.Unlock()
		} else {
			s.store.telWriteMu.Lock()
			_, err = t.writer.ExecContext(ctx, `VACUUM INTO ?`, destPath)
			s.store.telWriteMu.Unlock()
		}
		if err != nil {
			_ = os.Remove(destPath)
			return nil, fmt.Errorf("backup %s via VACUUM INTO: %w", t.name, err)
		}

		if _, err := checkSQLiteQuickCheck(ctx, destPath); err != nil {
			_ = os.Remove(destPath)
			return nil, err
		}
		fi, err := os.Stat(destPath)
		if err != nil {
			return nil, err
		}
		modAt := formatTimeUTC(fi.ModTime().UTC())
		created = append(created, DBBackupInfo{
			Filename:   filepath.Base(destPath),
			Database:   t.name,
			SizeBytes:  fi.Size(),
			SizeMB:     bytesToMB(fi.Size()),
			ModifiedAt: modAt,
			CreatedAt:  modAt,
		})
	}
	if len(created) == 0 {
		return nil, fmt.Errorf("%w: target database writer not configured", ErrDependencyNotConfigured)
	}
	return created, nil
}

// RestoreBackup restores a validated backup inside backupDir onto the target DB.
// Enforces: strict backupDir confinement (no traversal/symlink), PRAGMA quick_check=ok,
// DryRun interception, and confirm=true gate.
func (s *Service) RestoreBackup(ctx context.Context, req DBRestoreRequest) (DBRestoreResponse, error) {
	resolvedDir, err := s.resolveBackupRoot(false)
	if err != nil {
		return DBRestoreResponse{}, err
	}
	dbSel := strings.ToLower(strings.TrimSpace(req.DB))
	if dbSel == "" {
		dbSel = "mediahub"
	}
	if dbSel != "mediahub" && dbSel != "telemetry" {
		return DBRestoreResponse{}, fmt.Errorf("%w: restore db must be 'mediahub' or 'telemetry'", ErrInvalidArgument)
	}

	resolvedBackup, err := resolveBackupFile(resolvedDir, req.Filename, true)
	if err != nil {
		return DBRestoreResponse{}, err
	}

	qc, err := checkSQLiteQuickCheck(ctx, resolvedBackup)
	if err != nil {
		return DBRestoreResponse{}, err
	}

	effectiveDryRun := s.dryRun || (req.DryRun != nil && *req.DryRun)
	if effectiveDryRun {
		return DBRestoreResponse{
			Status:     "dry_run",
			Success:    false,
			Database:   dbSel,
			Filename:   filepath.Base(resolvedBackup),
			QuickCheck: qc,
			DryRun:     true,
			Restored:   false,
			Message:    "dry-run active: backup verified (quick_check=ok), target database untouched",
		}, nil
	}

	if !req.Confirm {
		return DBRestoreResponse{}, ErrConfirmationRequired
	}

	var targetPath string
	if dbSel == "mediahub" {
		targetPath = s.store.mhPath
	} else {
		targetPath = s.store.telPath
	}

	if s.dbRestoreHook != nil {
		if err := s.dbRestoreHook(ctx, dbSel, resolvedBackup, targetPath); err != nil {
			return DBRestoreResponse{}, fmt.Errorf("restore hook failed: %w", err)
		}
	} else {
		if targetPath == "" {
			return DBRestoreResponse{}, fmt.Errorf("%w: target database path is not configured", ErrDependencyNotConfigured)
		}
		if err := atomicCopySQLiteFile(resolvedBackup, targetPath); err != nil {
			return DBRestoreResponse{}, err
		}
		if _, err := checkSQLiteQuickCheck(ctx, targetPath); err != nil {
			return DBRestoreResponse{}, err
		}
	}

	return DBRestoreResponse{
		Status:     "success",
		Success:    true,
		Database:   dbSel,
		Filename:   filepath.Base(resolvedBackup),
		QuickCheck: qc,
		DryRun:     false,
		Restored:   true,
		Message:    "database restored from verified backup",
	}, nil
}

func atomicCopySQLiteFile(srcPath, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o750); err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmpPath := dstPath + ".restore.tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Remove(dstPath + "-wal")
	_ = os.Remove(dstPath + "-shm")
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (s *Service) handleDBHealth(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetDBHealth(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleDBTables(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetDBTables(r.Context(), r.URL.Query().Get("db"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleDBCheckpoint(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DB string `json:"db"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	dbSel := firstNonEmpty(body.DB, r.URL.Query().Get("db"), "all")
	results, err := s.CheckpointDB(r.Context(), dbSel)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "db.checkpoint", "database", dbSel, "success", map[string]any{
		"results": results,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"results": results,
	})
}

func (s *Service) handleDBBackups(w http.ResponseWriter, r *http.Request) {
	backups, err := s.ListBackups(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if backups == nil {
		backups = []DBBackupInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"items":      backups,
		"backups":    backups,
		"total":      len(backups),
		"backup_dir": s.backupDir,
	})
}

func (s *Service) handleDBBackup(w http.ResponseWriter, r *http.Request) {
	var req DBBackupRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	created, err := s.CreateBackup(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if created == nil {
		created = []DBBackupInfo{}
	}
	s.recordAuditFromRequest(r.Context(), r, "db.backup", "database", firstNonEmpty(req.DB, "mediahub"), "success", map[string]any{
		"created": created,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"items":      created,
		"backups":    created,
		"backup_dir": s.backupDir,
	})
}

func (s *Service) handleDBRestore(w http.ResponseWriter, r *http.Request) {
	var req DBRestoreRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.RestoreBackup(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if res.Restored {
		s.recordAuditFromRequest(r.Context(), r, "db.restore", "database", res.Database, "success", map[string]any{
			"filename":    res.Filename,
			"quick_check": res.QuickCheck,
		})
	}
	writeJSON(w, http.StatusOK, res)
}
