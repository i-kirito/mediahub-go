package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// legacyEmbyUserDirectoryTTL bounds how long a parsed Emby users.db snapshot is
// reused. User renames are rare; a short TTL keeps the dashboard responsive.
const legacyEmbyUserDirectoryTTL = 10 * time.Minute

// LegacyEmbyUserDirectory resolves legacy (pre-FBZ) Emby user IDs to display
// names by reading the local Emby server's users.db (LocalUsersv2.data JSON →
// IdString → Name).
//
// Why this exists: MediaHub switched its media-server data source from Emby to
// FBZ, but the playback-reporting snapshot still contains rows written during
// the Emby era — their UserId values are Emby's 32-hex user IDs, which never
// match FBZ's UUID user IDs. Without a bridge those rows render as 「未知用户」.
// The Emby data directory is already mounted read-only into the MediaHub
// container (same mount as EP_PLAYBACK_DB_SOURCE), so reading users.db is
// file-local, needs no credentials, and degrades to an empty directory when the
// file is missing or unreadable (e.g. after the legacy server is decommissioned).
type LegacyEmbyUserDirectory struct {
	path string

	mu         sync.Mutex
	mediahubDB *sql.DB
	loaded     bool
	names      map[string]string
	loadedAt   time.Time
	nowFn      func() time.Time
}

// NewLegacyEmbyUserDirectory constructs a directory reader for the given
// users.db path. An empty path disables file lookup unless SetMediaHubDB is
// also configured.
func NewLegacyEmbyUserDirectory(dbPath string) *LegacyEmbyUserDirectory {
	return &LegacyEmbyUserDirectory{
		path:  strings.TrimSpace(dbPath),
		nowFn: time.Now,
	}
}

// SetMediaHubDB attaches a read-only handle to mediahub.db used as a fallback
// source for legacy 32-hex Emby user ID → username mappings when Emby users.db
// is absent or missing an entry. Thread-safe and safe on nil receiver.
func (d *LegacyEmbyUserDirectory) SetMediaHubDB(db *sql.DB) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mediahubDB = db
	d.loaded = false
	d.names = nil
	d.loadedAt = time.Time{}
}

// ResolveLegacyEmbyUsersDBPath picks the Emby users.db location:
//  1. the explicit override (EP_LEGACY_EMBY_USERS_DB);
//  2. otherwise users.db next to the playback-reporting source DB
//     (EP_PLAYBACK_DB_SOURCE's directory — the legacy Emby data mount);
//  3. otherwise "" (disabled).
//
// The returned path is not required to exist; existence is checked at load time
// so a directory that appears later is picked up after the TTL expires.
func ResolveLegacyEmbyUsersDBPath(explicit, playbackSource string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	src := strings.TrimSpace(playbackSource)
	if src == "" {
		return ""
	}
	dir := filepath.Dir(src)
	if dir == "" || dir == "." {
		return ""
	}
	candidate := path.Join(dir, "users.db")
	if _, err := os.Stat(candidate); err != nil {
		return ""
	}
	return candidate
}

// Path returns the configured users.db path ("" when disabled).
func (d *LegacyEmbyUserDirectory) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}

// Directory returns the cached legacy user ID → name map. It never fails: any
// problem (missing file, unreadable DB, malformed rows) yields an empty map so
// callers can always fall back to their neutral label.
func (d *LegacyEmbyUserDirectory) Directory(ctx context.Context) map[string]string {
	if d == nil {
		return map[string]string{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.path == "" && d.mediahubDB == nil {
		return map[string]string{}
	}
	now := d.nowFn()
	if d.loaded && now.Sub(d.loadedAt) < legacyEmbyUserDirectoryTTL {
		return d.names
	}
	if ctx == nil {
		ctx = context.Background()
	}
	names := map[string]string{}
	if d.path != "" {
		for id, name := range loadLegacyEmbyUserNames(d.path) {
			storeLegacyUserName(names, id, name)
		}
	}
	if d.mediahubDB != nil {
		fillLegacyUserNamesFromMediaHubDB(ctx, d.mediahubDB, names)
	}
	d.loaded = true
	d.names = names
	d.loadedAt = now
	return names
}

// isLegacy32HexID reports whether s is a legacy Emby 32-character ASCII hex user ID.
func isLegacy32HexID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func storeLegacyUserName(dst map[string]string, rawID, rawName string) {
	id := strings.TrimSpace(rawID)
	name := strings.TrimSpace(rawName)
	if !isLegacy32HexID(id) || name == "" || strings.EqualFold(name, id) {
		return
	}
	key := strings.ToLower(id)
	if _, exists := dst[key]; !exists {
		dst[key] = name
	}
}

var legacyMediaHubUserQueries = []string{
	`SELECT emby_user_id, emby_username FROM tg_user_bindings WHERE emby_user_id IS NOT NULL AND emby_username IS NOT NULL ORDER BY bound_at DESC`,
	`SELECT user_id, username FROM request_users WHERE user_id IS NOT NULL AND username IS NOT NULL ORDER BY requested_at DESC`,
	`SELECT user_id, username FROM msg_conversations WHERE user_id IS NOT NULL AND username IS NOT NULL ORDER BY last_time DESC`,
	`SELECT user_id, username FROM point_logs WHERE user_id IS NOT NULL AND username IS NOT NULL ORDER BY id DESC`,
	`SELECT target_user_id, target_user_name FROM user_audit_logs WHERE target_user_id IS NOT NULL AND target_user_name IS NOT NULL ORDER BY id DESC`,
	`SELECT emby_user_id, emby_username FROM tg_reg_logs WHERE emby_user_id IS NOT NULL AND emby_username IS NOT NULL ORDER BY id DESC`,
}

func fillLegacyUserNamesFromMediaHubDB(ctx context.Context, db *sql.DB, dst map[string]string) {
	if db == nil {
		return
	}
	for _, query := range legacyMediaHubUserQueries {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			continue
		}
		for rows.Next() {
			var rawID, rawName sql.NullString
			if err := rows.Scan(&rawID, &rawName); err != nil {
				continue
			}
			storeLegacyUserName(dst, rawID.String, rawName.String)
		}
		_ = rows.Close()
	}
}

// loadLegacyEmbyUserNames parses LocalUsersv2 rows from an Emby users.db.
// The data column is a JSON object with at least IdString (the 32-hex API user
// ID) and Name. Rows without a usable IdString are skipped.
func loadLegacyEmbyUserNames(dbPath string) map[string]string {
	out := map[string]string{}
	if _, err := os.Stat(dbPath); err != nil {
		return out
	}
	// immutable=1 skips journal/lock lookups: the legacy Emby data directory is
	// mounted read-only with restrictive (000) directory permissions, and a
	// normal mode=ro open fails with SQLITE_CANTOPEN there even as root.
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&immutable=1&_pragma=busy_timeout(2000)")
	if err != nil {
		return out
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	rows, err := db.Query(`SELECT data FROM LocalUsersv2`)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var payload struct {
			IdString string `json:"IdString"`
			Name     string `json:"Name"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			continue
		}
		storeLegacyUserName(out, payload.IdString, payload.Name)
	}
	return out
}
