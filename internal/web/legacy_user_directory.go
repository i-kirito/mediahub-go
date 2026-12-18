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

	mu       sync.Mutex
	loaded   bool
	names    map[string]string
	loadedAt time.Time
	nowFn    func() time.Time
}

// NewLegacyEmbyUserDirectory constructs a directory reader for the given
// users.db path. An empty path disables the directory (all lookups miss).
func NewLegacyEmbyUserDirectory(dbPath string) *LegacyEmbyUserDirectory {
	return &LegacyEmbyUserDirectory{
		path:  strings.TrimSpace(dbPath),
		nowFn: time.Now,
	}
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
func (d *LegacyEmbyUserDirectory) Directory(_ context.Context) map[string]string {
	if d == nil || d.path == "" {
		return map[string]string{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.nowFn()
	if d.loaded && now.Sub(d.loadedAt) < legacyEmbyUserDirectoryTTL {
		return d.names
	}
	names := loadLegacyEmbyUserNames(d.path)
	d.loaded = true
	d.names = names
	d.loadedAt = now
	return names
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
		id := strings.TrimSpace(payload.IdString)
		name := strings.TrimSpace(payload.Name)
		if id != "" && name != "" {
			out[strings.ToLower(id)] = name
		}
	}
	return out
}
