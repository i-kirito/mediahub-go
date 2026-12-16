package playback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultSourceDBPath   = "/emby-data/playback_reporting.db"
	DefaultSnapshotDBPath = "/app/data/playback-reporting.snapshot.db"
	DefaultSyncInterval   = 30 * time.Second
	defaultMaxRetries     = 5
)

// SyncerConfig configures the 30-second atomic PlaybackReporting snapshot syncer.
type SyncerConfig struct {
	SourcePath   string
	SnapshotPath string
	Interval     time.Duration
	MaxRetries   int
	Logger       *logx.Logger
	NowFunc      func() time.Time
}

// SyncResult describes the outcome of a single SyncOnce call.
type SyncResult struct {
	Synced        bool   `json:"synced"`
	Skipped       bool   `json:"skipped"`
	Reason        string `json:"reason,omitempty"`
	Signature     string `json:"signature,omitempty"`
	SnapshotBytes int64  `json:"snapshot_bytes,omitempty"`
	Attempts      int    `json:"attempts"`
}

// SyncStatus exposes runtime observability for SnapshotSyncer.
type SyncStatus struct {
	SourcePath    string    `json:"source_path"`
	SnapshotPath  string    `json:"snapshot_path"`
	Interval      string    `json:"interval"`
	LastSyncAt    time.Time `json:"last_sync_at,omitempty"`
	LastSignature string    `json:"last_signature,omitempty"`
	SyncCount     int64     `json:"sync_count"`
	SkipCount     int64     `json:"skip_count"`
	ErrorCount    int64     `json:"error_count"`
	LastError     string    `json:"last_error,omitempty"`
}

// SnapshotSyncer periodically copies a read-only Emby playback_reporting.db (plus -wal/-shm)
// into an atomic local single-file SQLite snapshot without ever locking the upstream DB.
type SnapshotSyncer struct {
	sourcePath   string
	snapshotPath string
	interval     time.Duration
	maxRetries   int
	logger       *logx.Logger
	nowFn        func() time.Time

	syncMu sync.Mutex

	stateMu       sync.RWMutex
	lastSyncAt    time.Time
	lastSignature string
	syncCount     int64
	skipCount     int64
	errorCount    int64
	lastError     string

	runMu   sync.Mutex
	started bool
	wg      sync.WaitGroup
}

// NewSnapshotSyncer creates a SnapshotSyncer with safe defaults.
func NewSnapshotSyncer(cfg SyncerConfig) *SnapshotSyncer {
	src := strings.TrimSpace(cfg.SourcePath)
	if src == "" {
		src = DefaultSourceDBPath
	}
	dst := strings.TrimSpace(cfg.SnapshotPath)
	if dst == "" {
		dst = DefaultSnapshotDBPath
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultSyncInterval
	}
	retries := cfg.MaxRetries
	if retries <= 0 {
		retries = defaultMaxRetries
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}

	s := &SnapshotSyncer{
		sourcePath:   src,
		snapshotPath: dst,
		interval:     interval,
		maxRetries:   retries,
		logger:       cfg.Logger,
		nowFn:        nowFn,
	}
	// Preload cached signature from disk if present.
	if raw, err := os.ReadFile(s.signaturePath()); err == nil {
		s.lastSignature = strings.TrimSpace(string(raw))
	}
	return s
}

// SourcePath returns the configured read-only Emby source DB path.
func (s *SnapshotSyncer) SourcePath() string { return s.sourcePath }

// SnapshotPath returns the configured local atomic snapshot path.
func (s *SnapshotSyncer) SnapshotPath() string { return s.snapshotPath }

// Start launches the periodic background snapshot goroutine until ctx is cancelled.
// Calling Start more than once is a no-op.
func (s *SnapshotSyncer) Start(ctx context.Context) {
	s.runMu.Lock()
	if s.started {
		s.runMu.Unlock()
		return
	}
	s.started = true
	s.wg.Add(1)
	s.runMu.Unlock()

	go func() {
		defer s.wg.Done()
		// Run an initial sync immediately on startup.
		_, _ = s.SyncOnce(ctx)

		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.SyncOnce(ctx)
			}
		}
	}()
}

// Wait blocks until the background sync goroutine exits after context cancellation.
func (s *SnapshotSyncer) Wait() {
	s.wg.Wait()
}

// Status returns a snapshot of the syncer's runtime metrics.
func (s *SnapshotSyncer) Status() SyncStatus {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return SyncStatus{
		SourcePath:    s.sourcePath,
		SnapshotPath:  s.snapshotPath,
		Interval:      s.interval.String(),
		LastSyncAt:    s.lastSyncAt,
		LastSignature: s.lastSignature,
		SyncCount:     s.syncCount,
		SkipCount:     s.skipCount,
		ErrorCount:    s.errorCount,
		LastError:     s.lastError,
	}
}

// SyncOnce performs a single atomic snapshot refresh.
// If the source DB does not exist, it degrades gracefully (Skipped=true, err=nil) without crashing.
func (s *SnapshotSyncer) SyncOnce(ctx context.Context) (SyncResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SyncResult{}, err
	}

	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	// Graceful degradation when source file is absent (e.g., Emby mount not attached).
	srcInfo, err := os.Stat(s.sourcePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.recordSkip()
			if s.logger != nil {
				s.logger.WarnRateLimited(ctx, "playback:sync:source_missing",
					"playback reporting source db missing, degrading gracefully",
					"source_path", s.sourcePath,
				)
			}
			return SyncResult{
				Skipped: true,
				Reason:  "source_missing",
			}, nil
		}
		s.recordError(err)
		return SyncResult{}, fmt.Errorf("playback: stat source db: %w", err)
	}
	if srcInfo.IsDir() {
		err := fmt.Errorf("playback: source path %q is a directory", s.sourcePath)
		s.recordError(err)
		return SyncResult{}, err
	}

	beforeSig, err := computeSourceSignature(s.sourcePath)
	if err != nil {
		s.recordError(err)
		return SyncResult{}, err
	}

	// Skip when signature matches and target snapshot already exists and is non-empty.
	if s.isUpToDate(beforeSig) {
		s.recordSkip()
		var snapSize int64
		if fi, statErr := os.Stat(s.snapshotPath); statErr == nil {
			snapSize = fi.Size()
		}
		return SyncResult{
			Skipped:       true,
			Reason:        "unchanged",
			Signature:     beforeSig,
			SnapshotBytes: snapSize,
		}, nil
	}

	targetDir := filepath.Dir(s.snapshotPath)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		s.recordError(err)
		return SyncResult{}, fmt.Errorf("playback: create snapshot dir: %w", err)
	}

	var lastErr error
	for attempt := 1; attempt <= s.maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return SyncResult{Attempts: attempt - 1}, err
		}

		sigBefore, err := computeSourceSignature(s.sourcePath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				s.recordSkip()
				return SyncResult{Skipped: true, Reason: "source_missing", Attempts: attempt}, nil
			}
			lastErr = err
			continue
		}

		snapSize, err := s.copyCheckpointAndRename(ctx, targetDir, sigBefore)
		if err != nil {
			lastErr = err
			continue
		}

		s.recordSuccess(sigBefore)
		return SyncResult{
			Synced:        true,
			Signature:     sigBefore,
			SnapshotBytes: snapSize,
			Attempts:      attempt,
		}, nil
	}

	s.recordError(lastErr)
	if s.logger != nil && lastErr != nil {
		s.logger.ErrorRateLimited(ctx, "playback:sync:failed",
			"playback reporting snapshot sync failed",
			"source_path", s.sourcePath,
			"snapshot_path", s.snapshotPath,
			"error", lastErr.Error(),
		)
	}
	return SyncResult{Attempts: s.maxRetries}, fmt.Errorf("playback: snapshot sync failed after %d attempts: %w", s.maxRetries, lastErr)
}

func (s *SnapshotSyncer) copyCheckpointAndRename(ctx context.Context, targetDir, sigBefore string) (int64, error) {
	// Keep temporary directory inside targetDir so os.Rename stays atomic on the same filesystem.
	tmpDir, err := os.MkdirTemp(targetDir, ".playback-snap-*")
	if err != nil {
		return 0, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	tmpDB := filepath.Join(tmpDir, "snapshot.db")
	if err := copyFileRegular(s.sourcePath, tmpDB, 0o600); err != nil {
		return 0, fmt.Errorf("copy source db: %w", err)
	}

	// Copy companion -wal / -shm files if present so uncommitted WAL pages are preserved.
	for _, suffix := range []string{"-wal", "-shm"} {
		srcSidecar := s.sourcePath + suffix
		if fi, statErr := os.Stat(srcSidecar); statErr == nil && !fi.IsDir() && fi.Size() > 0 {
			if err := copyFileRegular(srcSidecar, tmpDB+suffix, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
				return 0, fmt.Errorf("copy source%s: %w", suffix, err)
			}
		}
	}

	// Verify source signature did not mutate mid-copy to avoid torn WAL snapshots.
	sigAfter, err := computeSourceSignature(s.sourcePath)
	if err != nil {
		return 0, fmt.Errorf("re-stat source db: %w", err)
	}
	if sigAfter != sigBefore {
		return 0, errors.New("source db changed during copy, retrying")
	}

	// Consolidate WAL into a self-contained DELETE-mode snapshot and verify SQLite integrity.
	if err := consolidateAndVerifySnapshot(ctx, tmpDB); err != nil {
		return 0, err
	}

	// Fsync the consolidated snapshot before atomic rename.
	if err := syncFile(tmpDB); err != nil {
		return 0, fmt.Errorf("fsync temp snapshot: %w", err)
	}
	_ = os.Chmod(tmpDB, 0o600)

	fi, err := os.Stat(tmpDB)
	if err != nil || fi.Size() == 0 {
		return 0, errors.New("consolidated snapshot is empty or missing")
	}

	// Atomic replace target snapshot.
	if err := os.Rename(tmpDB, s.snapshotPath); err != nil {
		return 0, fmt.Errorf("atomic rename snapshot: %w", err)
	}

	// Clean any stale sidecar files next to the target snapshot.
	_ = os.Remove(s.snapshotPath + "-wal")
	_ = os.Remove(s.snapshotPath + "-shm")

	// Best-effort persist signature file atomically.
	_ = writeFileAtomic(s.signaturePath(), []byte(sigBefore+"\n"), 0o600)

	return fi.Size(), nil
}

func consolidateAndVerifySnapshot(ctx context.Context, dbPath string) error {
	dsn := fmt.Sprintf("file:%s?_pragma=%s",
		filepath.ToSlash(dbPath),
		url.QueryEscape("busy_timeout(5000)"),
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("open temp snapshot: %w", err)
	}
	conn.SetMaxOpenConns(1)
	defer conn.Close()

	if err := runQuickCheck(ctx, conn); err != nil {
		return fmt.Errorf("initial quick_check: %w", err)
	}
	// Checkpoint WAL into main database file and switch to DELETE journal mode.
	if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("wal_checkpoint: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA journal_mode = DELETE`); err != nil {
		return fmt.Errorf("set journal_mode=DELETE: %w", err)
	}
	if err := runQuickCheck(ctx, conn); err != nil {
		return fmt.Errorf("post-checkpoint quick_check: %w", err)
	}
	return conn.Close()
}

func runQuickCheck(ctx context.Context, conn *sql.DB) error {
	rows, err := conn.QueryContext(ctx, `PRAGMA quick_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var res string
		if err := rows.Scan(&res); err != nil {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(res), "ok") {
			return fmt.Errorf("sqlite quick_check failed: %s", res)
		}
	}
	return rows.Err()
}

func computeSourceSignature(sourcePath string) (string, error) {
	mainInfo, err := os.Stat(sourcePath)
	if err != nil {
		return "", err
	}
	walSig := "missing"
	if walInfo, walErr := os.Stat(sourcePath + "-wal"); walErr == nil && !walInfo.IsDir() {
		walSig = fmt.Sprintf("%d:%d", walInfo.Size(), walInfo.ModTime().UnixNano())
	}
	return fmt.Sprintf("db=%d:%d|wal=%s", mainInfo.Size(), mainInfo.ModTime().UnixNano(), walSig), nil
}

func (s *SnapshotSyncer) signaturePath() string {
	return s.snapshotPath + ".signature"
}

func (s *SnapshotSyncer) isUpToDate(sig string) bool {
	s.stateMu.RLock()
	lastSig := s.lastSignature
	s.stateMu.RUnlock()
	if lastSig == "" || lastSig != sig {
		return false
	}
	fi, err := os.Stat(s.snapshotPath)
	return err == nil && !fi.IsDir() && fi.Size() > 0
}

func (s *SnapshotSyncer) recordSuccess(sig string) {
	s.stateMu.Lock()
	s.lastSyncAt = s.nowFn().UTC()
	s.lastSignature = sig
	s.syncCount++
	s.lastError = ""
	s.stateMu.Unlock()
}

func (s *SnapshotSyncer) recordSkip() {
	s.stateMu.Lock()
	s.skipCount++
	s.stateMu.Unlock()
}

func (s *SnapshotSyncer) recordError(err error) {
	s.stateMu.Lock()
	s.errorCount++
	if err != nil {
		s.lastError = err.Error()
	}
	s.stateMu.Unlock()
}

func copyFileRegular(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
