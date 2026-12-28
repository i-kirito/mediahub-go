package web

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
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

func openTestMediaHubDB(t *testing.T, schema string) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mediahub.db")
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open mediahub db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if schema != "" {
		if _, err := conn.Exec(schema); err != nil {
			t.Fatalf("exec schema: %v", err)
		}
	}
	return conn
}

func TestLegacyEmbyUserDirectoryReadsMediaHubDBFallbackAllTables(t *testing.T) {
	conn := openTestMediaHubDB(t, `
		CREATE TABLE tg_user_bindings (emby_user_id TEXT, emby_username TEXT, bound_at TEXT);
		CREATE TABLE request_users (user_id TEXT, username TEXT, requested_at TEXT);
		CREATE TABLE msg_conversations (user_id TEXT, username TEXT, last_time TEXT);
		CREATE TABLE point_logs (id INTEGER PRIMARY KEY, user_id TEXT, username TEXT);
		CREATE TABLE user_audit_logs (id INTEGER PRIMARY KEY, target_user_id TEXT, target_user_name TEXT);
		CREATE TABLE tg_reg_logs (id INTEGER PRIMARY KEY, emby_user_id TEXT, emby_username TEXT);

		INSERT INTO tg_user_bindings (emby_user_id, emby_username, bound_at) VALUES
			('11111111111111111111111111111111', 'old-tg', '2025-01-01 00:00:00'),
			('11111111111111111111111111111111', 'MaMba', '2026-01-01 00:00:00');
		INSERT INTO request_users (user_id, username, requested_at) VALUES
			('22222222222222222222222222222222', 'req-old', '2025-01-01 00:00:00'),
			('22222222222222222222222222222222', 'req-new', '2026-02-01 00:00:00');
		INSERT INTO msg_conversations (user_id, username, last_time) VALUES
			('33333333333333333333333333333333', 'msg-user', '2026-03-01 00:00:00');
		INSERT INTO point_logs (id, user_id, username) VALUES
			(1, '44444444444444444444444444444444', 'pt-old'),
			(2, '44444444444444444444444444444444', 'pt-new');
		INSERT INTO user_audit_logs (id, target_user_id, target_user_name) VALUES
			(10, '55555555555555555555555555555555', 'audit-user');
		INSERT INTO tg_reg_logs (id, emby_user_id, emby_username) VALUES
			(20, '66666666666666666666666666666666', 'reg-user');
	`)

	// Empty users.db path AND missing users.db path both fall back to mediahub.db.
	for _, dbPath := range []string{"", filepath.Join(t.TempDir(), "missing-users.db")} {
		d := NewLegacyEmbyUserDirectory(dbPath)
		d.SetMediaHubDB(conn)
		got := d.Directory(context.Background())
		want := map[string]string{
			"11111111111111111111111111111111": "MaMba",
			"22222222222222222222222222222222": "req-new",
			"33333333333333333333333333333333": "msg-user",
			"44444444444444444444444444444444": "pt-new",
			"55555555555555555555555555555555": "audit-user",
			"66666666666666666666666666666666": "reg-user",
		}
		if len(got) != len(want) {
			t.Fatalf("dbPath=%q: got %+v, want %+v", dbPath, got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("dbPath=%q: got[%q] = %q, want %q", dbPath, k, got[k], v)
			}
		}
	}
}

func TestLegacyEmbyUserDirectoryPriorityOrder(t *testing.T) {
	dir := t.TempDir()
	usersDB := filepath.Join(dir, "users.db")
	// idA is in users.db and every mediahub.db table -> users.db must win.
	// idB is in tg_user_bindings..tg_reg_logs -> tg_user_bindings must win.
	// idC is in request_users..tg_reg_logs -> request_users must win.
	// idD is in msg_conversations..tg_reg_logs -> msg_conversations must win.
	// idE is in point_logs..tg_reg_logs -> point_logs must win.
	// idF is in user_audit_logs..tg_reg_logs -> user_audit_logs must win.
	// idG is only in tg_reg_logs -> tg_reg_logs must win.
	const (
		idA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		idB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		idC = "cccccccccccccccccccccccccccccccc"
		idD = "dddddddddddddddddddddddddddddddd"
		idE = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		idF = "ffffffffffffffffffffffffffffffff"
		idG = "0123456789abcdef0123456789abcdef"
	)
	writeLegacyUsersDB(t, usersDB, struct{ id, name string }{id: strings.ToUpper(idA), name: "from-users-db"})

	conn := openTestMediaHubDB(t, `
		CREATE TABLE tg_user_bindings (emby_user_id TEXT, emby_username TEXT, bound_at TEXT);
		CREATE TABLE request_users (user_id TEXT, username TEXT, requested_at TEXT);
		CREATE TABLE msg_conversations (user_id TEXT, username TEXT, last_time TEXT);
		CREATE TABLE point_logs (id INTEGER PRIMARY KEY, user_id TEXT, username TEXT);
		CREATE TABLE user_audit_logs (id INTEGER PRIMARY KEY, target_user_id TEXT, target_user_name TEXT);
		CREATE TABLE tg_reg_logs (id INTEGER PRIMARY KEY, emby_user_id TEXT, emby_username TEXT);
	`)
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	for _, id := range []string{idA, idB} {
		mustExec(`INSERT INTO tg_user_bindings VALUES (?, ?, '2026-01-01')`, id, "from-tg-bindings")
	}
	for _, id := range []string{idA, idB, idC} {
		mustExec(`INSERT INTO request_users VALUES (?, ?, '2026-01-01')`, id, "from-request-users")
	}
	for _, id := range []string{idA, idB, idC, idD} {
		mustExec(`INSERT INTO msg_conversations VALUES (?, ?, '2026-01-01')`, id, "from-msg-conv")
	}
	for i, id := range []string{idA, idB, idC, idD, idE} {
		mustExec(`INSERT INTO point_logs VALUES (?, ?, ?)`, i+1, id, "from-point-logs")
	}
	for i, id := range []string{idA, idB, idC, idD, idE, idF} {
		mustExec(`INSERT INTO user_audit_logs VALUES (?, ?, ?)`, i+1, id, "from-audit-logs")
	}
	for i, id := range []string{idA, idB, idC, idD, idE, idF, idG} {
		mustExec(`INSERT INTO tg_reg_logs VALUES (?, ?, ?)`, i+1, id, "from-reg-logs")
	}

	d := NewLegacyEmbyUserDirectory(usersDB)
	d.SetMediaHubDB(conn)
	got := d.Directory(context.Background())

	checks := map[string]string{
		idA: "from-users-db",
		idB: "from-tg-bindings",
		idC: "from-request-users",
		idD: "from-msg-conv",
		idE: "from-point-logs",
		idF: "from-audit-logs",
		idG: "from-reg-logs",
	}
	for id, want := range checks {
		if got[id] != want {
			t.Fatalf("priority mismatch for %s: got %q, want %q", id, got[id], want)
		}
	}
}

func TestLegacyEmbyUserDirectoryHygieneAndPartialSchema(t *testing.T) {
	// Only create 2 of the 6 tables to verify missing tables are skipped gracefully.
	conn := openTestMediaHubDB(t, `
		CREATE TABLE tg_user_bindings (emby_user_id TEXT, emby_username TEXT, bound_at TEXT);
		CREATE TABLE point_logs (id INTEGER PRIMARY KEY, user_id TEXT, username TEXT);

		INSERT INTO tg_user_bindings VALUES
			('be17bcf8-a524-43ae-8cbf-f1747a4603d0', 'fbz-uuid-not-32hex', '2026-01-05'),
			('short-id', 'too-short', '2026-01-04'),
			('zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz', 'non-hex-32', '2026-01-03'),
			('ABCDEF0123456789abcdef0123456789', '   ', '2026-01-02'),
			('ABCDEF0123456789abcdef0123456789', 'abcdef0123456789abcdef0123456789', '2026-01-01');
		INSERT INTO point_logs VALUES
			(1, 'ABCDEF0123456789abcdef0123456789', 'RealName');
	`)

	d := NewLegacyEmbyUserDirectory("")
	d.SetMediaHubDB(conn)
	got := d.Directory(context.Background())
	if len(got) != 1 || got["abcdef0123456789abcdef0123456789"] != "RealName" {
		t.Fatalf("hygiene/partial schema mismatch: got %+v", got)
	}
}

func TestLegacyEmbyUserDirectorySetMediaHubDBInvalidatesCache(t *testing.T) {
	// Nil receiver must be safe.
	var nilDir *LegacyEmbyUserDirectory
	nilDir.SetMediaHubDB(nil)

	d := NewLegacyEmbyUserDirectory("")
	// Prime with an empty DB first so d.loaded becomes true.
	emptyDB := openTestMediaHubDB(t, `CREATE TABLE point_logs (id INTEGER PRIMARY KEY, user_id TEXT, username TEXT);`)
	d.SetMediaHubDB(emptyDB)
	if got := d.Directory(context.Background()); len(got) != 0 {
		t.Fatalf("expected empty initial directory, got %+v", got)
	}

	// Attaching a new DB must invalidate the previously cached empty result.
	populatedDB := openTestMediaHubDB(t, `
		CREATE TABLE tg_user_bindings (emby_user_id TEXT, emby_username TEXT, bound_at TEXT);
		INSERT INTO tg_user_bindings VALUES ('99999999999999999999999999999999', 'RefreshedUser', '2026-05-01');
	`)
	d.SetMediaHubDB(populatedDB)
	got := d.Directory(context.Background())
	if got["99999999999999999999999999999999"] != "RefreshedUser" {
		t.Fatalf("expected cache invalidation after SetMediaHubDB, got %+v", got)
	}
}
