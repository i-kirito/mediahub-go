package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// runBackupDBCommand implements `mediahub backup-db --src <src> --dst <dst> [--copy <backup>]`.
// It safely handles read-only (:ro) mounted WAL-mode source directories by staging a read-only
// copy of the DB + -wal/-shm siblings into a temporary workspace under dst's directory, running
// SQLite VACUUM INTO to produce a clean, WAL-merged standalone snapshot, verifying PRAGMA
// quick_check=ok, and atomically moving it into dst.
func runBackupDBCommand(args []string) error {
	fs := flag.NewFlagSet("backup-db", flag.ContinueOnError)
	srcPath := fs.String("src", "", "path to source SQLite database")
	dstPath := fs.String("dst", "", "path to destination SQLite database")
	copyPath := fs.String("copy", "", "optional archive copy path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	src := strings.TrimSpace(*srcPath)
	dst := strings.TrimSpace(*dstPath)
	if src == "" || dst == "" {
		return errors.New("backup-db: --src and --dst are required")
	}
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("backup-db: stat source %q: %w", src, err)
	}
	dstDir := filepath.Dir(dst)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("backup-db: mkdir dst dir: %w", err)
	}

	stageDir, err := os.MkdirTemp(dstDir, ".backup-stage-*")
	if err != nil {
		return fmt.Errorf("backup-db: create stage dir: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(stageDir)
	}()

	// Copy DB + optional -wal/-shm siblings into writable stageDir so :ro WAL mounts open cleanly.
	stagedSrc := filepath.Join(stageDir, "source.db")
	if err := copyFilePlain(src, stagedSrc); err != nil {
		return fmt.Errorf("backup-db: stage source db: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, sErr := os.Stat(src + suffix); sErr == nil {
			if cErr := copyFilePlain(src+suffix, stagedSrc+suffix); cErr != nil {
				return fmt.Errorf("backup-db: stage source%s: %w", suffix, cErr)
			}
		}
	}

	tmpDst := filepath.Join(stageDir, "snapshot.db")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Open staged WAL-aware copy and execute VACUUM INTO to fold any WAL frames cleanly into tmpDst.
	srcDSN := fmt.Sprintf("file:%s?_pragma=%s", filepath.ToSlash(stagedSrc), url.QueryEscape("busy_timeout(5000)"))
	srcDB, err := sql.Open("sqlite", srcDSN)
	if err != nil {
		return fmt.Errorf("backup-db: open staged source: %w", err)
	}
	_, vacErr := srcDB.ExecContext(ctx, `VACUUM INTO ?`, tmpDst)
	_ = srcDB.Close()
	if vacErr != nil {
		return fmt.Errorf("backup-db: VACUUM INTO failed: %w", vacErr)
	}

	// Independently verify PRAGMA quick_check=ok on the generated standalone snapshot.
	verifyDSN := fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(tmpDst))
	vDB, err := sql.Open("sqlite", verifyDSN)
	if err != nil {
		return fmt.Errorf("backup-db: open backup for verify: %w", err)
	}
	var qc string
	qErr := vDB.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&qc)
	_ = vDB.Close()
	if qErr != nil || !strings.EqualFold(strings.TrimSpace(qc), "ok") {
		return fmt.Errorf("backup-db: quick_check failed (result=%q, err=%v)", qc, qErr)
	}

	if err := os.Chmod(tmpDst, 0o600); err != nil {
		return fmt.Errorf("backup-db: chmod backup: %w", err)
	}

	if cp := strings.TrimSpace(*copyPath); cp != "" {
		if err := os.MkdirAll(filepath.Dir(cp), 0o755); err != nil {
			return fmt.Errorf("backup-db: mkdir copy dir: %w", err)
		}
		if err := copyFileAtomic(tmpDst, cp); err != nil {
			return fmt.Errorf("backup-db: copy archive: %w", err)
		}
	}

	// Atomically move verified snapshot into dst (remove any stale WAL/SHM siblings first).
	_ = os.Remove(dst + "-wal")
	_ = os.Remove(dst + "-shm")
	if err := os.Rename(tmpDst, dst); err != nil {
		return fmt.Errorf("backup-db: rename into %q: %w", dst, err)
	}

	fi, _ := os.Stat(dst)
	var size int64
	if fi != nil {
		size = fi.Size()
	}
	fmt.Printf("backup-db ok: dst=%s bytes=%d quick_check=ok\n", dst, size)
	return nil
}

func copyFilePlain(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + fmt.Sprintf(".tmp.%d", time.Now().UTC().UnixNano())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
