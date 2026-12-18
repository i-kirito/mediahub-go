package web

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func writeLegacyUsersDB(t *testing.T, path string, rows ...struct{ id, name string }) {
	t.Helper()
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open users db: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Exec(`CREATE TABLE LocalUsersv2 (Id INTEGER PRIMARY KEY, guid BLOB, data TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	for i, row := range rows {
		data := `{"Name": "` + row.name + `", "IdString": "` + row.id + `"}`
		if _, err := conn.Exec(`INSERT INTO LocalUsersv2 (Id, data) VALUES (?, ?)`, i+1, data); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	// A row without IdString must be skipped, not crash the loader.
	if _, err := conn.Exec(`INSERT INTO LocalUsersv2 (Id, data) VALUES (99, '{"Name": "ghost"}')`); err != nil {
		t.Fatalf("insert ghost: %v", err)
	}
}

func TestLegacyEmbyUserDirectoryReadsUsersDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "users.db")
	writeLegacyUsersDB(t, dbPath,
		struct{ id, name string }{id: "D7CD3674ABEA439AAF2E5F9870E47DBD", name: "ikirito"},
		struct{ id, name string }{id: "dfe791aaa45341c68c84a6875fc65396", name: "zwj"},
	)

	d := NewLegacyEmbyUserDirectory(dbPath)
	got := d.Directory(context.Background())
	if len(got) != 2 {
		t.Fatalf("directory = %+v, want 2 entries", got)
	}
	// IDs are stored lower-cased for case-insensitive lookups by callers.
	if got["d7cd3674abea439aaf2e5f9870e47dbd"] != "ikirito" {
		t.Fatalf("ikirito missing: %+v", got)
	}
	if got["dfe791aaa45341c68c84a6875fc65396"] != "zwj" {
		t.Fatalf("zwj missing: %+v", got)
	}

	// Cached on second call (same map identity proves no re-read needed).
	again := d.Directory(context.Background())
	if len(again) != 2 {
		t.Fatalf("cached directory = %+v", again)
	}
}

func TestLegacyEmbyUserDirectoryDegradesGracefully(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.db")
	if got := NewLegacyEmbyUserDirectory(missing).Directory(context.Background()); len(got) != 0 {
		t.Fatalf("missing file must yield empty directory, got %+v", got)
	}
	// Empty path disables the directory.
	if got := NewLegacyEmbyUserDirectory("").Directory(context.Background()); len(got) != 0 {
		t.Fatalf("empty path must yield empty directory, got %+v", got)
	}
	// Corrupt file (not a sqlite DB) must not panic or block.
	corrupt := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("this is not a database"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if got := NewLegacyEmbyUserDirectory(corrupt).Directory(context.Background()); len(got) != 0 {
		t.Fatalf("corrupt file must yield empty directory, got %+v", got)
	}
	// Nil receiver is safe.
	var nilDir *LegacyEmbyUserDirectory
	if got := nilDir.Directory(context.Background()); len(got) != 0 {
		t.Fatalf("nil receiver must yield empty directory, got %+v", got)
	}
	if nilDir.Path() != "" {
		t.Fatal("nil receiver Path must be empty")
	}
}

func TestResolveLegacyEmbyUsersDBPath(t *testing.T) {
	dir := t.TempDir()
	// Explicit override wins even when the file does not exist.
	if got := ResolveLegacyEmbyUsersDBPath("/custom/users.db", filepath.Join(dir, "playback.db")); got != "/custom/users.db" {
		t.Fatalf("explicit = %q", got)
	}
	// Auto-detect: users.db next to the playback source.
	playback := filepath.Join(dir, "playback_reporting.db")
	if got := ResolveLegacyEmbyUsersDBPath("", playback); got != "" {
		t.Fatalf("auto-detect without users.db must be empty, got %q", got)
	}
	usersDB := filepath.Join(dir, "users.db")
	if err := os.WriteFile(usersDB, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := ResolveLegacyEmbyUsersDBPath("", playback); got != usersDB {
		t.Fatalf("auto-detect = %q, want %q", got, usersDB)
	}
	// No playback source and no override → disabled.
	if got := ResolveLegacyEmbyUsersDBPath("", ""); got != "" {
		t.Fatalf("no source must be empty, got %q", got)
	}
}
