package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// SQLiteLayoutStore persists DashboardLayout JSON in the mediahub.db dashboard_layout table.
// If reader/writer are nil, it degrades gracefully to an in-memory map.
type SQLiteLayoutStore struct {
	reader *sql.DB
	writer *sql.DB

	memMu  sync.RWMutex
	mem    map[string]DashboardLayout
	rawMem map[string]map[string]any
}

// NewSQLiteLayoutStore creates a LayoutStore backed by SQLite reader/writer handles.
// If writer is nil, reader is not used for writes and an in-memory fallback is used.
func NewSQLiteLayoutStore(reader, writer *sql.DB) *SQLiteLayoutStore {
	if reader == nil && writer != nil {
		reader = writer
	}
	return &SQLiteLayoutStore{
		reader: reader,
		writer: writer,
		mem:    make(map[string]DashboardLayout),
		rawMem: make(map[string]map[string]any),
	}
}

// GetLayout loads the saved DashboardLayout for userID.
func (s *SQLiteLayoutStore) GetLayout(ctx context.Context, userID string) (DashboardLayout, bool, error) {
	if userID == "" {
		userID = "default"
	}
	if s.reader == nil {
		s.memMu.RLock()
		layout, ok := s.mem[userID]
		s.memMu.RUnlock()
		return cloneLayout(layout), ok, nil
	}

	var raw string
	var updatedAt sql.NullString
	err := s.reader.QueryRowContext(
		ctx,
		`SELECT layout_json, COALESCE(updated_at, '') FROM dashboard_layout WHERE user_id = ?`,
		userID,
	).Scan(&raw, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DashboardLayout{}, false, nil
	}
	if err != nil {
		return DashboardLayout{}, false, fmt.Errorf("analytics: query dashboard_layout: %w", err)
	}

	var layout DashboardLayout
	if err := json.Unmarshal([]byte(raw), &layout); err != nil {
		return DashboardLayout{}, false, fmt.Errorf("analytics: decode dashboard_layout: %w", err)
	}
	layout.UserID = userID
	if layout.UpdatedAt == "" && updatedAt.Valid {
		layout.UpdatedAt = updatedAt.String
	}
	return layout, true, nil
}

// SaveLayout upserts the DashboardLayout for userID.
func (s *SQLiteLayoutStore) SaveLayout(ctx context.Context, userID string, layout DashboardLayout) error {
	if userID == "" {
		userID = "default"
	}
	layout.UserID = userID
	if layout.UpdatedAt == "" {
		layout.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	if s.writer == nil {
		s.memMu.Lock()
		s.mem[userID] = cloneLayout(layout)
		s.memMu.Unlock()
		return nil
	}

	payload, err := json.Marshal(layout)
	if err != nil {
		return fmt.Errorf("analytics: encode dashboard_layout: %w", err)
	}
	_, err = s.writer.ExecContext(
		ctx,
		`INSERT INTO dashboard_layout (user_id, layout_json, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   layout_json = excluded.layout_json,
		   updated_at = excluded.updated_at`,
		userID,
		string(payload),
		layout.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("analytics: upsert dashboard_layout: %w", err)
	}
	return nil
}

// GetRawLayout reads a free-form legacy layout JSON object (e.g. per user_device key) from dashboard_layout.
func (s *SQLiteLayoutStore) GetRawLayout(ctx context.Context, key string) (map[string]any, bool, error) {
	if key == "" {
		key = "default"
	}
	if s.reader == nil {
		s.memMu.RLock()
		obj, ok := s.rawMem[key]
		s.memMu.RUnlock()
		if !ok || obj == nil {
			return nil, false, nil
		}
		cp := make(map[string]any, len(obj))
		for k, v := range obj {
			cp[k] = v
		}
		return cp, true, nil
	}
	var raw string
	err := s.reader.QueryRowContext(
		ctx,
		`SELECT layout_json FROM dashboard_layout WHERE user_id = ?`,
		key,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("analytics: query raw dashboard_layout: %w", err)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil, false, nil
	}
	if obj == nil {
		return map[string]any{}, true, nil
	}
	return obj, true, nil
}

// SaveRawLayout persists a free-form legacy layout JSON object into dashboard_layout.
func (s *SQLiteLayoutStore) SaveRawLayout(ctx context.Context, key string, data map[string]any) error {
	if key == "" {
		key = "default"
	}
	if data == nil {
		data = map[string]any{}
	}
	if s.writer == nil {
		cp := make(map[string]any, len(data))
		for k, v := range data {
			cp[k] = v
		}
		s.memMu.Lock()
		s.rawMem[key] = cp
		s.memMu.Unlock()
		return nil
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("analytics: encode raw dashboard_layout: %w", err)
	}
	_, err = s.writer.ExecContext(
		ctx,
		`INSERT INTO dashboard_layout (user_id, layout_json, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   layout_json = excluded.layout_json,
		   updated_at = excluded.updated_at`,
		key,
		string(payload),
		time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("analytics: upsert raw dashboard_layout: %w", err)
	}
	return nil
}

func cloneLayout(in DashboardLayout) DashboardLayout {
	out := in
	if in.Cards != nil {
		out.Cards = make([]LayoutCard, len(in.Cards))
		copy(out.Cards, in.Cards)
	}
	return out
}

// SQLitePlaybackReader queries the read-only Emby PlaybackActivity table.
// Missing or empty tables degrade safely to empty results.
type SQLitePlaybackReader struct {
	db  *sql.DB
	now func() time.Time
}

// NewSQLitePlaybackReader constructs a PlaybackReader over a read-only SQLite handle.
func NewSQLitePlaybackReader(db *sql.DB) *SQLitePlaybackReader {
	return &SQLitePlaybackReader{
		db: db,
		// Server-local clock (not forced UTC): calendar windows (content
		// ranking "today"/"week"/…) must use the server's own calendar day,
		// which is also the frame the playback source data is stored in
		// (naive server-local wall clock; production TZ=Asia/Shanghai).
		now: func() time.Time { return time.Now() },
	}
}

func (r *SQLitePlaybackReader) hasActivityTable(ctx context.Context) bool {
	if r == nil || r.db == nil {
		return false
	}
	var count int
	err := r.db.QueryRowContext(
		ctx,
		`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = 'PlaybackActivity'`,
	).Scan(&count)
	return err == nil && count > 0
}

func formatSQLiteCutoff(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

// GetPlaybackTotals aggregates play count, duration, and unique users since the given timestamp.
func (r *SQLitePlaybackReader) GetPlaybackTotals(ctx context.Context, since time.Time) (PlaybackTotals, error) {
	if !r.hasActivityTable(ctx) {
		return PlaybackTotals{}, nil
	}
	var totals PlaybackTotals
	var dur sql.NullInt64
	err := r.db.QueryRowContext(
		ctx,
		`SELECT COUNT(1), COALESCE(SUM(PlayDuration), 0), COUNT(DISTINCT NULLIF(UserId, ''))
		 FROM PlaybackActivity
		 WHERE DateCreated >= ?`,
		formatSQLiteCutoff(since),
	).Scan(&totals.PlayCount, &dur, &totals.UniqueUsers)
	if err != nil {
		return PlaybackTotals{}, fmt.Errorf("analytics: query playback totals: %w", err)
	}
	totals.DurationSeconds = dur.Int64
	totals.DurationHours = round2(float64(totals.DurationSeconds) / 3600.0)
	return totals, nil
}

// GetPlaybackTrend returns daily aggregated playback points over the last N days.
func (r *SQLitePlaybackReader) GetPlaybackTrend(ctx context.Context, days int) ([]TrendPoint, error) {
	if days <= 0 {
		days = 7
	}
	if !r.hasActivityTable(ctx) {
		return []TrendPoint{}, nil
	}
	since := r.now().UTC().AddDate(0, 0, -(days - 1)).Truncate(24 * time.Hour)
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT SUBSTR(DateCreated, 1, 10) AS day,
		        COUNT(1),
		        COALESCE(SUM(PlayDuration), 0),
		        COUNT(DISTINCT NULLIF(UserId, ''))
		 FROM PlaybackActivity
		 WHERE DateCreated >= ?
		 GROUP BY day
		 ORDER BY day ASC`,
		formatSQLiteCutoff(since),
	)
	if err != nil {
		return nil, fmt.Errorf("analytics: query playback trend: %w", err)
	}
	defer rows.Close()

	var pts []TrendPoint
	for rows.Next() {
		var pt TrendPoint
		if err := rows.Scan(&pt.Date, &pt.PlayCount, &pt.DurationSeconds, &pt.UniqueUsers); err != nil {
			return nil, fmt.Errorf("analytics: scan trend row: %w", err)
		}
		pt.DurationHours = round2(float64(pt.DurationSeconds) / 3600.0)
		pts = append(pts, pt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pts, nil
}

// GetTopMovies ranks the most played media items over the last N days.
// Passing days <= 0 aggregates across all available history.
func (r *SQLitePlaybackReader) GetTopMovies(ctx context.Context, days int, limit int) ([]TopItemStat, error) {
	if !r.hasActivityTable(ctx) {
		return []TopItemStat{}, nil
	}
	query := `SELECT COALESCE(ItemId, ''), COALESCE(ItemName, ''), COALESCE(ItemType, ''),
		        COUNT(1) AS play_count,
		        COALESCE(SUM(PlayDuration), 0) AS duration_sec,
		        COUNT(DISTINCT NULLIF(UserId, '')) AS unique_users
		 FROM PlaybackActivity
		 `
	args := make([]any, 0, 2)
	if days > 0 {
		query += `WHERE DateCreated >= ? `
		args = append(args, formatSQLiteCutoff(r.now().UTC().AddDate(0, 0, -days)))
	}
	query += `GROUP BY ItemId, ItemName, ItemType
		 ORDER BY play_count DESC, duration_sec DESC
		 LIMIT ?`
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("analytics: query top movies: %w", err)
	}
	defer rows.Close()

	out := make([]TopItemStat, 0)
	for rows.Next() {
		var item TopItemStat
		if err := rows.Scan(&item.ItemID, &item.ItemName, &item.ItemType, &item.PlayCount, &item.DurationSeconds, &item.UniqueUsers); err != nil {
			return nil, fmt.Errorf("analytics: scan top movie: %w", err)
		}
		item.DurationHours = round2(float64(item.DurationSeconds) / 3600.0)
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetTopUsers ranks the most active users over the last N days.
func (r *SQLitePlaybackReader) GetTopUsers(ctx context.Context, days int, limit int) ([]TopUserStat, error) {
	if !r.hasActivityTable(ctx) {
		return []TopUserStat{}, nil
	}
	since := r.now().UTC().AddDate(0, 0, -days)
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT COALESCE(UserId, ''), COALESCE(NULLIF(UserName, ''), UserId, 'unknown'),
		        COUNT(1) AS play_count,
		        COALESCE(SUM(PlayDuration), 0) AS duration_sec,
		        COALESCE(MAX(DateCreated), '')
		 FROM PlaybackActivity
		 WHERE DateCreated >= ?
		 GROUP BY UserId
		 ORDER BY duration_sec DESC, play_count DESC
		 LIMIT ?`,
		formatSQLiteCutoff(since),
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("analytics: query top users: %w", err)
	}
	defer rows.Close()

	out := make([]TopUserStat, 0)
	for rows.Next() {
		var u TopUserStat
		if err := rows.Scan(&u.UserID, &u.UserName, &u.PlayCount, &u.DurationSeconds, &u.LastPlayedAt); err != nil {
			return nil, fmt.Errorf("analytics: scan top user: %w", err)
		}
		u.DurationHours = round2(float64(u.DurationSeconds) / 3600.0)
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetClientStats aggregates playback counts by client application over the last N days.
func (r *SQLitePlaybackReader) GetClientStats(ctx context.Context, days int, limit int) ([]ClientStat, error) {
	if !r.hasActivityTable(ctx) {
		return []ClientStat{}, nil
	}
	since := r.now().UTC().AddDate(0, 0, -days)
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT COALESCE(NULLIF(Client, ''), 'Unknown') AS client_name,
		        COUNT(1) AS play_count,
		        COALESCE(SUM(PlayDuration), 0) AS duration_sec
		 FROM PlaybackActivity
		 WHERE DateCreated >= ?
		 GROUP BY client_name
		 ORDER BY play_count DESC, duration_sec DESC
		 LIMIT ?`,
		formatSQLiteCutoff(since),
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("analytics: query client stats: %w", err)
	}
	defer rows.Close()

	out := make([]ClientStat, 0)
	for rows.Next() {
		var c ClientStat
		if err := rows.Scan(&c.Client, &c.PlayCount, &c.DurationSeconds); err != nil {
			return nil, fmt.Errorf("analytics: scan client stat: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetRecentHistory queries paginated playback history with optional user_id and search filter.
func (r *SQLitePlaybackReader) GetRecentHistory(ctx context.Context, limit int, offset int, userID string, search string) ([]PlaybackHistoryItem, int, error) {
	if !r.hasActivityTable(ctx) {
		return []PlaybackHistoryItem{}, 0, nil
	}
	where := make([]string, 0, 2)
	args := make([]any, 0, 4)

	if uid := strings.TrimSpace(userID); uid != "" {
		where = append(where, `UserId = ?`)
		args = append(args, uid)
	}
	if q := strings.TrimSpace(search); q != "" {
		where = append(where, `(ItemName LIKE ? OR UserName LIKE ? OR Client LIKE ?)`)
		pat := "%" + q + "%"
		args = append(args, pat, pat, pat)
	}

	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM PlaybackActivity`+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("analytics: count recent history: %w", err)
	}
	if total == 0 {
		return []PlaybackHistoryItem{}, 0, nil
	}

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT COALESCE(rowid, 0),
		        COALESCE(DateCreated, ''),
		        COALESCE(UserId, ''),
		        COALESCE(UserName, ''),
		        COALESCE(ItemId, ''),
		        COALESCE(ItemName, ''),
		        COALESCE(ItemType, ''),
		        COALESCE(Client, ''),
		        COALESCE(DeviceName, ''),
		        COALESCE(PlayDuration, 0),
		        COALESCE(RemoteEndPoint, '')
		 FROM PlaybackActivity`+clause+`
		 ORDER BY DateCreated DESC
		 LIMIT ? OFFSET ?`,
		queryArgs...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("analytics: query recent history: %w", err)
	}
	defer rows.Close()

	items := make([]PlaybackHistoryItem, 0, limit)
	for rows.Next() {
		var it PlaybackHistoryItem
		if err := rows.Scan(
			&it.ID, &it.DateCreated, &it.UserID, &it.UserName,
			&it.ItemID, &it.ItemName, &it.ItemType,
			&it.Client, &it.DeviceName, &it.PlayDuration, &it.RemoteEndPoint,
		); err != nil {
			return nil, 0, fmt.Errorf("analytics: scan history row: %w", err)
		}
		items = append(items, it)
	}
	return items, total, rows.Err()
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
