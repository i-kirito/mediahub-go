package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRunBackupDBCommandReadOnlyWALDirectory(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "ro-src")
	dstDir := filepath.Join(tmp, "dst")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srcDBPath := filepath.Join(srcDir, "mediahub.db")
	db, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items (name) VALUES ('wal-row');`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	// Keep WAL file present while setting directory read-only to simulate Docker :ro mount.
	if err := os.Chmod(srcDir, 0o555); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = os.Chmod(srcDir, 0o755)
		_ = db.Close()
	}()

	dstDBPath := filepath.Join(dstDir, "mediahub.db")
	archivePath := filepath.Join(dstDir, "backups", "mediahub.pre.db")
	if err := runBackupDBCommand([]string{"--src", srcDBPath, "--dst", dstDBPath, "--copy", archivePath}); err != nil {
		t.Fatalf("runBackupDBCommand on read-only WAL dir failed: %v", err)
	}

	for _, p := range []string{dstDBPath, archivePath} {
		vdb, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatalf("open %s: %v", p, err)
		}
		var name string
		err = vdb.QueryRow(`SELECT name FROM items WHERE id = 1`).Scan(&name)
		_ = vdb.Close()
		if err != nil || name != "wal-row" {
			t.Fatalf("expected wal-row in %s, got %q (err=%v)", p, name, err)
		}
	}
}
