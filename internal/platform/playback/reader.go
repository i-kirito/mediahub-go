package playback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

var (
	// ErrSnapshotUnavailable indicates the snapshot SQLite file does not exist yet or is unreadable.
	ErrSnapshotUnavailable = errors.New("playback: snapshot database unavailable")
)

// ReaderConfig configures the read-only PlaybackReporting snapshot reader.
type ReaderConfig struct {
	SnapshotPath  string
	MaxOpenConns  int
	BusyTimeoutMS int
	NowFunc       func() time.Time
}

// PlaybackSummary holds aggregated playback metrics over a day window.
type PlaybackSummary struct {
	Days                 int   `json:"days"`
	TotalPlays           int64 `json:"total_plays"`
	TotalDurationSeconds int64 `json:"total_duration_seconds"`
	UniqueUsers          int64 `json:"unique_users"`
	UniqueItems          int64 `json:"unique_items"`
}

// TopUserStat holds per-user aggregated playback stats.
type TopUserStat struct {
	UserID               string `json:"user_id"`
	UserName             string `json:"user_name"`
	PlayCount            int64  `json:"play_count"`
	TotalDurationSeconds int64  `json:"total_duration_seconds"`
	LastPlayedAt         string `json:"last_played_at"`
}

// TopItemStat holds per-item aggregated playback stats.
type TopItemStat struct {
	ItemID               string `json:"item_id"`
	ItemName             string `json:"item_name"`
	ItemType             string `json:"item_type"`
	PlayCount            int64  `json:"play_count"`
	TotalDurationSeconds int64  `json:"total_duration_seconds"`
	UniqueUsers          int64  `json:"unique_users"`
	LastPlayedAt         string `json:"last_played_at"`
}

// DailyTrendPoint holds playback aggregates for a single YYYY-MM-DD date.
type DailyTrendPoint struct {
	Date                 string `json:"date"`
	PlayCount            int64  `json:"play_count"`
	TotalDurationSeconds int64  `json:"total_duration_seconds"`
	UniqueUsers          int64  `json:"unique_users"`
}

// HourlyTrendPoint holds playback aggregates for an hour of day (0..23).
type HourlyTrendPoint struct {
	Hour                 int   `json:"hour"`
	PlayCount            int64 `json:"play_count"`
	TotalDurationSeconds int64 `json:"total_duration_seconds"`
}

// ClientStat holds playback distribution per Emby client application.
type ClientStat struct {
	ClientName           string `json:"client_name"`
	PlayCount            int64  `json:"play_count"`
	TotalDurationSeconds int64  `json:"total_duration_seconds"`
	UniqueUsers          int64  `json:"unique_users"`
}

// ActivityRecord represents one recent playback activity row.
type ActivityRecord struct {
	DateCreated    string `json:"date_created"`
	UserID         string `json:"user_id"`
	UserName       string `json:"user_name"`
	ItemID         string `json:"item_id"`
	ItemName       string `json:"item_name"`
	ItemType       string `json:"item_type"`
	ClientName     string `json:"client_name"`
	DeviceName     string `json:"device_name"`
	PlaybackMethod string `json:"playback_method"`
	PlayDuration   int64  `json:"play_duration"`
	RemoteAddress  string `json:"remote_address"`
}

type schemaProfile struct {
	hasUserName       bool
	hasClientName     bool
	hasClient         bool
	hasPlaybackMethod bool
	hasRemoteAddress  bool
	hasRemoteEndPoint bool
	hasUserListTable  bool
}

func (p schemaProfile) userJoinSQL() string {
	if !p.hasUserListTable {
		return ""
	}
	return ` LEFT JOIN (SELECT UserId, MAX(UserName) AS UserName FROM UserList GROUP BY UserId) ul ON ul.UserId = pa.UserId `
}

func (p schemaProfile) userNameExpr() string {
	switch {
	case p.hasUserName && p.hasUserListTable:
		return `COALESCE(NULLIF(pa.UserName, ''), NULLIF(ul.UserName, ''), NULLIF(pa.UserId, ''), 'Unknown')`
	case p.hasUserListTable:
		return `COALESCE(NULLIF(ul.UserName, ''), NULLIF(pa.UserId, ''), 'Unknown')`
	case p.hasUserName:
		return `COALESCE(NULLIF(pa.UserName, ''), NULLIF(pa.UserId, ''), 'Unknown')`
	default:
		return `COALESCE(NULLIF(pa.UserId, ''), 'Unknown')`
	}
}

func (p schemaProfile) clientExpr() string {
	switch {
	case p.hasClientName && p.hasClient:
		return `COALESCE(NULLIF(pa.ClientName, ''), NULLIF(pa.Client, ''), 'Unknown')`
	case p.hasClientName:
		return `COALESCE(NULLIF(pa.ClientName, ''), 'Unknown')`
	case p.hasClient:
		return `COALESCE(NULLIF(pa.Client, ''), 'Unknown')`
	default:
		return `'Unknown'`
	}
}

func (p schemaProfile) playbackMethodExpr() string {
	if p.hasPlaybackMethod {
		return `COALESCE(pa.PlaybackMethod, '')`
	}
	return `''`
}

func (p schemaProfile) remoteAddrExpr() string {
	switch {
	case p.hasRemoteAddress && p.hasRemoteEndPoint:
		return `COALESCE(NULLIF(pa.RemoteAddress, ''), NULLIF(pa.RemoteEndPoint, ''), '')`
	case p.hasRemoteAddress:
		return `COALESCE(pa.RemoteAddress, '')`
	case p.hasRemoteEndPoint:
		return `COALESCE(pa.RemoteEndPoint, '')`
	default:
		return `''`
	}
}

// snapshotHandle pairs a read-only *sql.DB with reference counting so atomic os.Rename swaps
// never close a database while concurrent queries are still executing on the previous inode.
type snapshotHandle struct {
	db      *sql.DB
	fi      os.FileInfo
	schema  schemaProfile
	refs    atomic.Int64
	retired atomic.Bool
	closed  atomic.Bool
}

func (h *snapshotHandle) retain() {
	h.refs.Add(1)
}

func (h *snapshotHandle) release() {
	if h.refs.Add(-1) == 0 && h.retired.Load() {
		h.closeOnce()
	}
}

func (h *snapshotHandle) retire() {
	h.retired.Store(true)
	if h.refs.Load() == 0 {
		h.closeOnce()
	}
}

func (h *snapshotHandle) closeOnce() {
	if h.closed.CompareAndSwap(false, true) && h.db != nil {
		_ = h.db.Close()
	}
}

// PlaybackReader provides concurrent-safe, strictly read-only analytics queries over
// the local atomic playback-reporting.snapshot.db file.
type PlaybackReader struct {
	snapshotPath  string
	maxOpenConns  int
	busyTimeoutMS int
	nowFn         func() time.Time

	mu     sync.RWMutex
	handle *snapshotHandle
}

// NewPlaybackReader creates a read-only PlaybackReader pointing at cfg.SnapshotPath.
func NewPlaybackReader(cfg ReaderConfig) *PlaybackReader {
	path := strings.TrimSpace(cfg.SnapshotPath)
	if path == "" {
		path = DefaultSnapshotDBPath
	}
	maxConns := cfg.MaxOpenConns
	if maxConns <= 0 {
		maxConns = 4
	}
	busyMS := cfg.BusyTimeoutMS
	if busyMS <= 0 {
		busyMS = 3000
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	return &PlaybackReader{
		snapshotPath:  path,
		maxOpenConns:  maxConns,
		busyTimeoutMS: busyMS,
		nowFn:         nowFn,
	}
}

// Close retires and closes the current read-only snapshot connection pool.
func (r *PlaybackReader) Close() error {
	r.mu.Lock()
	h := r.handle
	r.handle = nil
	r.mu.Unlock()
	if h != nil {
		h.retire()
	}
	return nil
}

// acquire returns an active, retained read-only snapshot handle matching the latest file on disk.
// Callers must always call handle.release() when finished.
func (r *PlaybackReader) acquire(ctx context.Context) (*snapshotHandle, error) {
	fi, err := os.Stat(r.snapshotPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrSnapshotUnavailable
		}
		return nil, fmt.Errorf("playback: stat snapshot: %w", err)
	}
	if fi.IsDir() || fi.Size() == 0 {
		return nil, ErrSnapshotUnavailable
	}

	// Fast path under read lock.
	r.mu.RLock()
	if h := r.handle; h != nil && sameSnapshotFile(h.fi, fi) {
		h.retain()
		r.mu.RUnlock()
		return h, nil
	}
	r.mu.RUnlock()

	// Slow path: open a fresh read-only pool for the new snapshot inode/mtime.
	r.mu.Lock()
	defer r.mu.Unlock()

	// Re-check under write lock in case another goroutine already swapped it.
	if h := r.handle; h != nil && sameSnapshotFile(h.fi, fi) {
		h.retain()
		return h, nil
	}

	newHandle, err := r.openHandle(ctx, fi)
	if err != nil {
		return nil, err
	}
	old := r.handle
	r.handle = newHandle
	newHandle.retain()
	if old != nil {
		old.retire()
	}
	return newHandle, nil
}

func (r *PlaybackReader) openHandle(ctx context.Context, fi os.FileInfo) (*snapshotHandle, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=%s&_pragma=%s",
		filepath.ToSlash(r.snapshotPath),
		url.QueryEscape("query_only(ON)"),
		url.QueryEscape(fmt.Sprintf("busy_timeout(%d)", r.busyTimeoutMS)),
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("playback: open readonly snapshot: %w", err)
	}
	conn.SetMaxOpenConns(r.maxOpenConns)
	conn.SetMaxIdleConns(r.maxOpenConns)
	conn.SetConnMaxLifetime(15 * time.Minute)

	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("playback: ping snapshot: %w", err)
	}

	profile, err := detectSchemaProfile(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	return &snapshotHandle{
		db:     conn,
		fi:     fi,
		schema: profile,
	}, nil
}

func detectSchemaProfile(ctx context.Context, conn *sql.DB) (schemaProfile, error) {
	var p schemaProfile
	rows, err := conn.QueryContext(ctx, `PRAGMA table_info(PlaybackActivity)`)
	if err != nil {
		return p, fmt.Errorf("playback: inspect PlaybackActivity schema: %w", err)
	}
	defer rows.Close()

	colCount := 0
	for rows.Next() {
		var (
			cid     int
			name    string
			colType string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
			return p, fmt.Errorf("playback: scan table_info: %w", err)
		}
		colCount++
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "username":
			p.hasUserName = true
		case "clientname":
			p.hasClientName = true
		case "client":
			p.hasClient = true
		case "playbackmethod":
			p.hasPlaybackMethod = true
		case "remoteaddress":
			p.hasRemoteAddress = true
		case "remoteendpoint":
			p.hasRemoteEndPoint = true
		}
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	if colCount == 0 {
		return p, errors.New("playback: PlaybackActivity table not found in snapshot")
	}

	var ulName string
	if err := conn.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'UserList' LIMIT 1`).Scan(&ulName); err == nil && ulName != "" {
		p.hasUserListTable = true
	}
	return p, nil
}

func sameSnapshotFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().UnixNano() == b.ModTime().UnixNano()
}

func (r *PlaybackReader) dateFilter(days int) (whereClause string, args []any) {
	if days <= 0 {
		return "", nil
	}
	// PlaybackActivity.DateCreated stores naive server-local wall-clock
	// strings (the legacy Emby webhook writes its own local "Date" field), so
	// window boundaries must render in the clock's own location too — forcing
	// UTC here would shift every window by the server offset (round-3 review:
	// production runs Asia/Shanghai, the source data is +8 wall clock).
	cutoff := r.nowFn().AddDate(0, 0, -days).Format("2006-01-02 15:04:05")
	return ` WHERE datetime(pa.DateCreated) >= datetime(?) `, []any{cutoff}
}

// GetSummary aggregates total play count, total play duration (seconds), unique users, and unique items over days.
// Passing days <= 0 aggregates across all available history.
func (r *PlaybackReader) GetSummary(ctx context.Context, days int) (*PlaybackSummary, error) {
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	where, args := r.dateFilter(days)
	query := `
		SELECT
			COUNT(*) AS total_plays,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration,
			COUNT(DISTINCT NULLIF(pa.UserId, '')) AS unique_users,
			COUNT(DISTINCT NULLIF(pa.ItemId, '')) AS unique_items
		FROM PlaybackActivity pa` + where

	out := &PlaybackSummary{Days: days}
	if err := h.db.QueryRowContext(ctx, query, args...).Scan(
		&out.TotalPlays,
		&out.TotalDurationSeconds,
		&out.UniqueUsers,
		&out.UniqueItems,
	); err != nil {
		return nil, fmt.Errorf("playback: query summary: %w", err)
	}
	return out, nil
}

// GetTopUsers returns the top users ordered by total play duration (descending) then play count.
func (r *PlaybackReader) GetTopUsers(ctx context.Context, days, limit int) ([]TopUserStat, error) {
	if limit <= 0 {
		limit = 10
	}
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	where, args := r.dateFilter(days)
	args = append(args, limit)
	query := fmt.Sprintf(`
		SELECT
			COALESCE(pa.UserId, '') AS user_id,
			MAX(%s) AS user_name,
			COUNT(*) AS play_count,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration,
			COALESCE(MAX(pa.DateCreated), '') AS last_played_at
		FROM PlaybackActivity pa
		%s
		%s
		GROUP BY COALESCE(pa.UserId, '')
		ORDER BY total_duration DESC, play_count DESC, user_name ASC
		LIMIT ?`,
		h.schema.userNameExpr(),
		h.schema.userJoinSQL(),
		where,
	)

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query top users: %w", err)
	}
	defer rows.Close()

	out := make([]TopUserStat, 0)
	for rows.Next() {
		var s TopUserStat
		if err := rows.Scan(&s.UserID, &s.UserName, &s.PlayCount, &s.TotalDurationSeconds, &s.LastPlayedAt); err != nil {
			return nil, fmt.Errorf("playback: scan top user: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetTopItems returns the most played media items ordered by play count then total play duration.
func (r *PlaybackReader) GetTopItems(ctx context.Context, days, limit int) ([]TopItemStat, error) {
	if limit <= 0 {
		limit = 10
	}
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	where, args := r.dateFilter(days)
	args = append(args, limit)
	query := `
		SELECT
			COALESCE(pa.ItemId, '') AS item_id,
			COALESCE(NULLIF(pa.ItemName, ''), COALESCE(pa.ItemId, 'Unknown')) AS item_name,
			COALESCE(pa.ItemType, '') AS item_type,
			COUNT(*) AS play_count,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration,
			COUNT(DISTINCT NULLIF(pa.UserId, '')) AS unique_users,
			COALESCE(MAX(pa.DateCreated), '') AS last_played_at
		FROM PlaybackActivity pa` + where + `
		GROUP BY COALESCE(pa.ItemId, ''), COALESCE(NULLIF(pa.ItemName, ''), COALESCE(pa.ItemId, 'Unknown')), COALESCE(pa.ItemType, '')
		ORDER BY play_count DESC, total_duration DESC, item_name ASC
		LIMIT ?`

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query top items: %w", err)
	}
	defer rows.Close()

	out := make([]TopItemStat, 0)
	for rows.Next() {
		var s TopItemStat
		if err := rows.Scan(&s.ItemID, &s.ItemName, &s.ItemType, &s.PlayCount, &s.TotalDurationSeconds, &s.UniqueUsers, &s.LastPlayedAt); err != nil {
			return nil, fmt.Errorf("playback: scan top item: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// TopItemsQuery describes a filtered top-items aggregation used by the content
// ranking page (GET /api/stats/top_movies). Zero Start/End mean unbounded; the
// window is half-open [Start, End) and compared against pa.DateCreated the same
// way dateFilter does (SQLite datetime() on both sides).
type TopItemsQuery struct {
	Start        time.Time
	End          time.Time
	UserID       string   // exact match when non-empty
	ItemTypes    []string // case-insensitive allowlist when non-empty
	ExcludeTypes []string // case-insensitive denylist
	SortByTime   bool     // order by total duration instead of play count
	Limit        int
}

// GetTopItemsFiltered returns the most played media items under the given
// filters. It powers the legacy content-ranking contract where the frontend
// filters by period window, single user, media category and excluded item
// types — none of which the days-based GetTopItems can express.
func (r *PlaybackReader) GetTopItemsFiltered(ctx context.Context, q TopItemsQuery) ([]TopItemStat, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	var clauses []string
	var args []any
	if !q.Start.IsZero() {
		// See the cutoff comment above: boundaries render in their own
		// location to stay in the same naive frame as DateCreated.
		clauses = append(clauses, "datetime(pa.DateCreated) >= datetime(?)")
		args = append(args, q.Start.Format("2006-01-02 15:04:05"))
	}
	if !q.End.IsZero() {
		clauses = append(clauses, "datetime(pa.DateCreated) < datetime(?)")
		args = append(args, q.End.Format("2006-01-02 15:04:05"))
	}
	if uid := strings.TrimSpace(q.UserID); uid != "" {
		clauses = append(clauses, "COALESCE(pa.UserId, '') = ?")
		args = append(args, uid)
	}
	if len(q.ItemTypes) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(q.ItemTypes)), ",")
		clauses = append(clauses, "LOWER(COALESCE(pa.ItemType, '')) IN ("+ph+")")
		for _, t := range q.ItemTypes {
			args = append(args, strings.ToLower(strings.TrimSpace(t)))
		}
	}
	if len(q.ExcludeTypes) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(q.ExcludeTypes)), ",")
		clauses = append(clauses, "LOWER(COALESCE(pa.ItemType, '')) NOT IN ("+ph+")")
		for _, t := range q.ExcludeTypes {
			args = append(args, strings.ToLower(strings.TrimSpace(t)))
		}
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	order := "play_count DESC, total_duration DESC, item_name ASC"
	if q.SortByTime {
		order = "total_duration DESC, play_count DESC, item_name ASC"
	}
	args = append(args, q.Limit)
	query := `
		SELECT
			COALESCE(pa.ItemId, '') AS item_id,
			COALESCE(NULLIF(pa.ItemName, ''), COALESCE(pa.ItemId, 'Unknown')) AS item_name,
			COALESCE(pa.ItemType, '') AS item_type,
			COUNT(*) AS play_count,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration,
			COUNT(DISTINCT NULLIF(pa.UserId, '')) AS unique_users,
			COALESCE(MAX(pa.DateCreated), '') AS last_played_at
		FROM PlaybackActivity pa` + where + `
		GROUP BY COALESCE(pa.ItemId, ''), COALESCE(NULLIF(pa.ItemName, ''), COALESCE(pa.ItemId, 'Unknown')), COALESCE(pa.ItemType, '')
		ORDER BY ` + order + `
		LIMIT ?`

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query filtered top items: %w", err)
	}
	defer rows.Close()

	out := make([]TopItemStat, 0)
	for rows.Next() {
		var s TopItemStat
		if err := rows.Scan(&s.ItemID, &s.ItemName, &s.ItemType, &s.PlayCount, &s.TotalDurationSeconds, &s.UniqueUsers, &s.LastPlayedAt); err != nil {
			return nil, fmt.Errorf("playback: scan filtered top item: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetDailyTrend returns daily playback trends ordered chronologically (YYYY-MM-DD ascending).
func (r *PlaybackReader) GetDailyTrend(ctx context.Context, days int) ([]DailyTrendPoint, error) {
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	where, args := r.dateFilter(days)
	query := `
		SELECT
			strftime('%Y-%m-%d', datetime(pa.DateCreated)) AS day,
			COUNT(*) AS play_count,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration,
			COUNT(DISTINCT NULLIF(pa.UserId, '')) AS unique_users
		FROM PlaybackActivity pa` + where + `
		GROUP BY day
		HAVING day IS NOT NULL
		ORDER BY day ASC`

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query daily trend: %w", err)
	}
	defer rows.Close()

	out := make([]DailyTrendPoint, 0)
	for rows.Next() {
		var pt DailyTrendPoint
		if err := rows.Scan(&pt.Date, &pt.PlayCount, &pt.TotalDurationSeconds, &pt.UniqueUsers); err != nil {
			return nil, fmt.Errorf("playback: scan daily trend: %w", err)
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}

// GetHourlyTrend returns a complete 24-hour (0..23) playback activity distribution.
func (r *PlaybackReader) GetHourlyTrend(ctx context.Context, days int) ([]HourlyTrendPoint, error) {
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	where, args := r.dateFilter(days)
	query := `
		SELECT
			CAST(strftime('%H', datetime(pa.DateCreated)) AS INTEGER) AS hr,
			COUNT(*) AS play_count,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration
		FROM PlaybackActivity pa` + where + `
		GROUP BY hr
		HAVING hr IS NOT NULL
		ORDER BY hr ASC`

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query hourly trend: %w", err)
	}
	defer rows.Close()

	out := make([]HourlyTrendPoint, 24)
	for i := 0; i < 24; i++ {
		out[i].Hour = i
	}
	for rows.Next() {
		var hr int
		var plays, dur int64
		if err := rows.Scan(&hr, &plays, &dur); err != nil {
			return nil, fmt.Errorf("playback: scan hourly trend: %w", err)
		}
		if hr >= 0 && hr < 24 {
			out[hr].PlayCount = plays
			out[hr].TotalDurationSeconds = dur
		}
	}
	return out, rows.Err()
}

// GetClientDistribution returns playback share grouped by Emby client name.
func (r *PlaybackReader) GetClientDistribution(ctx context.Context, days, limit int) ([]ClientStat, error) {
	if limit <= 0 {
		limit = 20
	}
	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	where, args := r.dateFilter(days)
	args = append(args, limit)
	clientExpr := h.schema.clientExpr()
	query := fmt.Sprintf(`
		SELECT
			%s AS client_name,
			COUNT(*) AS play_count,
			COALESCE(SUM(COALESCE(pa.PlayDuration, 0)), 0) AS total_duration,
			COUNT(DISTINCT NULLIF(pa.UserId, '')) AS unique_users
		FROM PlaybackActivity pa
		%s
		GROUP BY %s
		ORDER BY play_count DESC, total_duration DESC, client_name ASC
		LIMIT ?`,
		clientExpr, where, clientExpr,
	)

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query client distribution: %w", err)
	}
	defer rows.Close()

	out := make([]ClientStat, 0)
	for rows.Next() {
		var c ClientStat
		if err := rows.Scan(&c.ClientName, &c.PlayCount, &c.TotalDurationSeconds, &c.UniqueUsers); err != nil {
			return nil, fmt.Errorf("playback: scan client distribution: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetRecentActivity returns paginated recent playback rows ordered by DateCreated descending.
// When userID is non-empty, results are filtered to that user.
func (r *PlaybackReader) GetRecentActivity(ctx context.Context, limit, offset int, userID string) ([]ActivityRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}

	h, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer h.release()

	var where string
	var args []any
	if uid := strings.TrimSpace(userID); uid != "" {
		where = ` WHERE pa.UserId = ? `
		args = append(args, uid)
	}
	args = append(args, limit, offset)

	query := fmt.Sprintf(`
		SELECT
			COALESCE(pa.DateCreated, '') AS date_created,
			COALESCE(pa.UserId, '') AS user_id,
			%s AS user_name,
			COALESCE(pa.ItemId, '') AS item_id,
			COALESCE(pa.ItemName, '') AS item_name,
			COALESCE(pa.ItemType, '') AS item_type,
			%s AS client_name,
			COALESCE(pa.DeviceName, '') AS device_name,
			%s AS playback_method,
			COALESCE(pa.PlayDuration, 0) AS play_duration,
			%s AS remote_address
		FROM PlaybackActivity pa
		%s
		%s
		ORDER BY datetime(pa.DateCreated) DESC
		LIMIT ? OFFSET ?`,
		h.schema.userNameExpr(),
		h.schema.clientExpr(),
		h.schema.playbackMethodExpr(),
		h.schema.remoteAddrExpr(),
		h.schema.userJoinSQL(),
		where,
	)

	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("playback: query recent activity: %w", err)
	}
	defer rows.Close()

	out := make([]ActivityRecord, 0)
	for rows.Next() {
		var rec ActivityRecord
		if err := rows.Scan(
			&rec.DateCreated,
			&rec.UserID,
			&rec.UserName,
			&rec.ItemID,
			&rec.ItemName,
			&rec.ItemType,
			&rec.ClientName,
			&rec.DeviceName,
			&rec.PlaybackMethod,
			&rec.PlayDuration,
			&rec.RemoteAddress,
		); err != nil {
			return nil, fmt.Errorf("playback: scan recent activity: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
