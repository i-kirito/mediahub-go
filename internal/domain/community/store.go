package community

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Store manages persistence for media requests, votes, announcements, user messages,
// feedback tickets, points/checkins, and MOMO code unlocks with an in-memory fallback.
type Store struct {
	reader *sql.DB
	writer *sql.DB
	nowFn  func() time.Time

	schemaMu    sync.Mutex
	schemaReady bool
	writeMu     sync.Mutex

	memMu            sync.RWMutex
	memRequests      map[string]*MediaRequest // key: tmdb_id|season
	memRequestByID   map[int64]string
	memReqNextID     int64
	memVotes         map[string]struct{} // key: tmdb_id|season|user_id
	memHDHiveLinks   map[string]HDHiveRequestLink
	memAnnouncements map[int64]*Announcement
	memAnnNextID     int64
	memMessages      map[int64]*UserMessage
	memMsgNextID     int64
	memFeedback      map[int64]*UserFeedback
	memFbNextID      int64
	memPoints        map[string]*PointsBalance
	memPointTx       []PointTransaction
	memTxNextID      int64
	memMomoUnlocks   map[string]momoUnlockRecord // key: user_id|code
}

type momoUnlockRecord struct {
	UserID       string
	Username     string
	Code         string
	MovieID      string
	Title        string
	PointsCost   int
	PushedCount  int
	LastPushedAt string
	LastPushPath string
	CreatedAt    string
}

// NewStore creates a Store backed by SQLite reader/writer handles (or in-memory if writer is nil).
func NewStore(reader, writer *sql.DB, nowFn func() time.Time) *Store {
	if reader == nil && writer != nil {
		reader = writer
	}
	if writer == nil && reader != nil {
		writer = reader
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		reader:           reader,
		writer:           writer,
		nowFn:            nowFn,
		memRequests:      make(map[string]*MediaRequest),
		memRequestByID:   make(map[int64]string),
		memVotes:         make(map[string]struct{}),
		memHDHiveLinks:   make(map[string]HDHiveRequestLink),
		memAnnouncements: make(map[int64]*Announcement),
		memMessages:      make(map[int64]*UserMessage),
		memFeedback:      make(map[int64]*UserFeedback),
		memPoints:        make(map[string]*PointsBalance),
		memMomoUnlocks:   make(map[string]momoUnlockRecord),
	}
}

func (s *Store) hasSQL() bool {
	return s != nil && s.writer != nil && s.reader != nil
}

// Ping verifies reader/writer SQLite connectivity when configured.
func (s *Store) Ping(ctx context.Context) bool {
	if !s.hasSQL() {
		return true
	}
	if err := s.reader.PingContext(ctx); err != nil {
		return false
	}
	return s.writer.PingContext(ctx) == nil
}

// EnsureSchema idempotently creates all community domain tables, legacy-compatible columns, and indexes.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if !s.hasSQL() {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaReady {
		return nil
	}

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS media_requests (
			tmdb_id INTEGER NOT NULL,
			media_type TEXT NOT NULL DEFAULT 'movie',
			title TEXT NOT NULL DEFAULT '',
			year TEXT NOT NULL DEFAULT '',
			poster_path TEXT NOT NULL DEFAULT '',
			overview TEXT NOT NULL DEFAULT '',
			status INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			episodes TEXT NOT NULL DEFAULT '',
			request_type TEXT NOT NULL DEFAULT 'new',
			series_id TEXT NOT NULL DEFAULT '',
			reject_reason TEXT NOT NULL DEFAULT '',
			vote_count INTEGER NOT NULL DEFAULT 0,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_by_name TEXT NOT NULL DEFAULT '',
			assignee_id TEXT NOT NULL DEFAULT '',
			assignee_name TEXT NOT NULL DEFAULT '',
			accepted_at TEXT NOT NULL DEFAULT '',
			sla_due_at TEXT NOT NULL DEFAULT '',
			sla_reminded_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tmdb_id, season)
		)`,
		`CREATE TABLE IF NOT EXISTS media_request_votes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tmdb_id INTEGER NOT NULL,
			season INTEGER NOT NULL DEFAULT 0,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			UNIQUE (tmdb_id, season, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS hdhive_request_links (
			tmdb_id INTEGER NOT NULL,
			season INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL CHECK(media_type IN ('movie', 'tv')),
			media_url TEXT NOT NULL DEFAULT '',
			media_slug TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tmdb_id, season)
		)`,
		`CREATE TABLE IF NOT EXISTS announcements (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			is_active INTEGER NOT NULL DEFAULT 1,
			priority INTEGER NOT NULL DEFAULT 0,
			view_count INTEGER NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_by_name TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS user_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			sender_id TEXT NOT NULL DEFAULT 'system',
			sender_name TEXT NOT NULL DEFAULT '系统通知',
			category TEXT NOT NULL DEFAULT 'system',
			title TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			is_read INTEGER NOT NULL DEFAULT 0,
			read_at TEXT NOT NULL DEFAULT '',
			ref_type TEXT NOT NULL DEFAULT '',
			ref_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS user_feedback (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			item_name TEXT NOT NULL DEFAULT '',
			issue_type TEXT NOT NULL DEFAULT 'other',
			description TEXT NOT NULL DEFAULT '',
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			poster_path TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'open',
			admin_reply TEXT NOT NULL DEFAULT '',
			replied_by TEXT NOT NULL DEFAULT '',
			replied_by_name TEXT NOT NULL DEFAULT '',
			replied_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS user_points (
			user_id TEXT PRIMARY KEY,
			username TEXT NOT NULL DEFAULT '',
			balance INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0),
			total_earned INTEGER NOT NULL DEFAULT 0,
			total_spent INTEGER NOT NULL DEFAULT 0,
			streak_count INTEGER NOT NULL DEFAULT 0,
			last_checkin_date TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS point_transactions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			amount INTEGER NOT NULL,
			balance_after INTEGER NOT NULL,
			ref_type TEXT NOT NULL DEFAULT '',
			ref_id TEXT NOT NULL DEFAULT '',
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS momo_code_unlocks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			code TEXT NOT NULL,
			movie_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			points_cost INTEGER NOT NULL DEFAULT 0,
			pushed_count INTEGER NOT NULL DEFAULT 0,
			last_pushed_at TEXT NOT NULL DEFAULT '',
			last_push_path TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			UNIQUE (user_id, code)
		)`,
	}

	for _, ddl := range append(ddls, fbzRequestSchema...) {
		if _, err := s.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("community ensure schema: %w", err)
		}
	}

	// Safely migrate additive columns onto legacy media_requests / announcements if loaded from 133MB DB.
	colMigrations := []struct {
		table string
		col   string
		def   string
	}{
		{"media_requests", "fbz_native", "INTEGER NOT NULL DEFAULT 0"},
		{"media_requests", "overview", "TEXT NOT NULL DEFAULT ''"},
		{"media_requests", "vote_count", "INTEGER NOT NULL DEFAULT 0"},
		{"media_requests", "requested_by", "TEXT NOT NULL DEFAULT ''"},
		{"media_requests", "requested_by_name", "TEXT NOT NULL DEFAULT ''"},
		{"media_requests", "episodes", "TEXT NOT NULL DEFAULT ''"},
		{"media_requests", "request_type", "TEXT NOT NULL DEFAULT 'new'"},
		{"media_requests", "series_id", "TEXT NOT NULL DEFAULT ''"},
		{"media_requests", "assignee_id", "TEXT NOT NULL DEFAULT ''"},
		{"media_requests", "assignee_name", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, m := range colMigrations {
		if err := s.ensureColumn(ctx, m.table, m.col, m.def); err != nil {
			return err
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_media_requests_status ON media_requests (status)`,
		`CREATE INDEX IF NOT EXISTS idx_media_requests_status_created ON media_requests (status, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_media_requests_type_created ON media_requests (request_type, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_media_request_votes_target ON media_request_votes (tmdb_id, season)`,
		`CREATE INDEX IF NOT EXISTS idx_media_request_votes_user ON media_request_votes (user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_announcements_active_priority ON announcements (is_active, priority DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_messages_user_read ON user_messages (user_id, is_read, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_feedback_user ON user_feedback (user_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_feedback_status ON user_feedback (status, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_point_transactions_user ON point_transactions (user_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_point_transactions_action ON point_transactions (action, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_momo_code_unlocks_user ON momo_code_unlocks (user_id, created_at DESC)`,
	}
	for _, idx := range indexes {
		if _, err := s.writer.ExecContext(ctx, idx); err != nil {
			return fmt.Errorf("community ensure index: %w", err)
		}
	}

	s.schemaReady = true
	return nil
}

func (s *Store) ensureSchemaIfNeeded(ctx context.Context) error {
	if !s.hasSQL() {
		return nil
	}
	s.schemaMu.Lock()
	ready := s.schemaReady
	s.schemaMu.Unlock()
	if ready {
		return nil
	}
	return s.EnsureSchema(ctx)
}

func (s *Store) ensureColumn(ctx context.Context, table, col, def string) error {
	rows, err := s.writer.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return fmt.Errorf("pragma table_info(%s): %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		if strings.EqualFold(name, col) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := s.writer.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, col, def)); err != nil {
		return fmt.Errorf("alter table %s add %s: %w", table, col, err)
	}
	return nil
}

func reqKey(tmdbID int64, season int) string {
	return fmt.Sprintf("%d|%d", tmdbID, season)
}

func voteKey(tmdbID int64, season int, userID string) string {
	return fmt.Sprintf("%d|%d|%s", tmdbID, season, userID)
}

func momoKey(userID, code string) string {
	return userID + "|" + code
}

// ---------------- Announcements ----------------

func (s *Store) ListAnnouncements(ctx context.Context, activeOnly bool, limit, offset int) ([]Announcement, int, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, err
	}
	limit = clampInt(limit, defaultPageLimit, 1, maxPageLimit)
	if offset < 0 {
		offset = 0
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		all := make([]Announcement, 0, len(s.memAnnouncements))
		for _, a := range s.memAnnouncements {
			if activeOnly && !a.IsActive {
				continue
			}
			all = append(all, *a)
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].Priority != all[j].Priority {
				return all[i].Priority > all[j].Priority
			}
			return all[i].ID > all[j].ID
		})
		return slicePage(all, limit, offset), len(all), nil
	}

	where := ""
	if activeOnly {
		where = "WHERE COALESCE(is_active, 1) = 1"
	}
	var total int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM announcements `+where).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, COALESCE(title,''), COALESCE(content,''), COALESCE(is_active,1),
		       COALESCE(priority,0), COALESCE(view_count,0), COALESCE(created_by,''),
		       COALESCE(created_by_name,''), COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM announcements `+where+`
		ORDER BY COALESCE(priority,0) DESC, id DESC
		LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]Announcement, 0)
	for rows.Next() {
		var a Announcement
		var activeInt int
		if err := rows.Scan(&a.ID, &a.Title, &a.Content, &activeInt, &a.Priority, &a.ViewCount,
			&a.CreatedBy, &a.CreatedByName, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, 0, err
		}
		a.IsActive = activeInt != 0
		out = append(out, a)
	}
	return out, total, rows.Err()
}

func (s *Store) SaveAnnouncement(ctx context.Context, input SaveAnnouncementInput, actorID, actorName string) (*Announcement, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	isActive := true
	if input.IsActive != nil {
		isActive = *input.IsActive
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if input.ID > 0 {
			existing, ok := s.memAnnouncements[input.ID]
			if !ok {
				return nil, ErrNotFound
			}
			existing.Title = input.Title
			existing.Content = input.Content
			existing.IsActive = isActive
			existing.Priority = input.Priority
			existing.UpdatedAt = nowStr
			cp := *existing
			return &cp, nil
		}
		s.memAnnNextID++
		a := &Announcement{
			ID:            s.memAnnNextID,
			Title:         input.Title,
			Content:       input.Content,
			IsActive:      isActive,
			Priority:      input.Priority,
			CreatedBy:     actorID,
			CreatedByName: actorName,
			CreatedAt:     nowStr,
			UpdatedAt:     nowStr,
		}
		s.memAnnouncements[a.ID] = a
		cp := *a
		return &cp, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if input.ID > 0 {
		res, err := s.writer.ExecContext(ctx, `
			UPDATE announcements
			SET title = ?, content = ?, is_active = ?, priority = ?, updated_at = ?
			WHERE id = ?`,
			input.Title, input.Content, boolToInt(isActive), input.Priority, nowStr, input.ID)
		if err != nil {
			return nil, err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return nil, ErrNotFound
		}
		return s.getAnnouncementByID(ctx, input.ID)
	}

	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO announcements (title, content, is_active, priority, view_count, created_by, created_by_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		input.Title, input.Content, boolToInt(isActive), input.Priority, actorID, actorName, nowStr, nowStr)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.getAnnouncementByID(ctx, id)
}

func (s *Store) getAnnouncementByID(ctx context.Context, id int64) (*Announcement, error) {
	var a Announcement
	var activeInt int
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, COALESCE(title,''), COALESCE(content,''), COALESCE(is_active,1),
		       COALESCE(priority,0), COALESCE(view_count,0), COALESCE(created_by,''),
		       COALESCE(created_by_name,''), COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM announcements WHERE id = ?`, id).
		Scan(&a.ID, &a.Title, &a.Content, &activeInt, &a.Priority, &a.ViewCount,
			&a.CreatedBy, &a.CreatedByName, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.IsActive = activeInt != 0
	return &a, nil
}

func (s *Store) DeleteAnnouncement(ctx context.Context, id int64) error {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if _, ok := s.memAnnouncements[id]; !ok {
			return ErrNotFound
		}
		delete(s.memAnnouncements, id)
		return nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `DELETE FROM announcements WHERE id = ?`, id)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Media Requests & Votes ----------------

func (s *Store) SubmitRequest(ctx context.Context, input SubmitRequestInput, userID, username string) (*MediaRequest, bool, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, false, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	reqType := strings.TrimSpace(input.RequestType)
	if reqType == "" {
		reqType = "new"
	}
	season := input.Season
	if strings.EqualFold(input.MediaType, "movie") {
		season = 0
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		k := reqKey(input.TMDBID, season)
		existing, exists := s.memRequests[k]
		created := false
		if !exists {
			s.memReqNextID++
			existing = &MediaRequest{
				ID:              s.memReqNextID,
				TMDBID:          input.TMDBID,
				MediaType:       input.MediaType,
				Title:           input.Title,
				Year:            input.Year,
				PosterPath:      input.PosterPath,
				Overview:        input.Overview,
				Status:          RequestStatusPending,
				StatusLabel:     RequestStatusLabel(RequestStatusPending),
				Season:          season,
				Episodes:        input.Episodes,
				RequestType:     reqType,
				SeriesID:        input.SeriesID,
				RequestedBy:     userID,
				RequestedByName: username,
				CreatedAt:       nowStr,
				UpdatedAt:       nowStr,
			}
			s.memRequests[k] = existing
			s.memRequestByID[existing.ID] = k
			created = true
		} else {
			existing.UpdatedAt = nowStr
		}
		vk := voteKey(input.TMDBID, season, userID)
		if _, voted := s.memVotes[vk]; !voted {
			s.memVotes[vk] = struct{}{}
			existing.VoteCount++
		}
		cp := *existing
		cp.UserVoted = true
		return &cp, created, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var dummy int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM media_requests WHERE tmdb_id = ? AND season = ?`, input.TMDBID, season).Scan(&dummy)
	created := errors.Is(err, sql.ErrNoRows)
	if err != nil && !created {
		return nil, false, err
	}

	if created {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO media_requests (
				tmdb_id, media_type, title, year, poster_path, overview,
				status, season, episodes, request_type, series_id,
				reject_reason, vote_count, requested_by, requested_by_name,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, '', 0, ?, ?, ?, ?)`,
			input.TMDBID, input.MediaType, input.Title, input.Year, input.PosterPath, input.Overview,
			season, input.Episodes, reqType, input.SeriesID,
			userID, username, nowStr, nowStr)
		if err != nil {
			return nil, false, err
		}
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE media_requests
			SET updated_at = ?,
			    title = CASE WHEN COALESCE(title,'') = '' THEN ? ELSE title END,
			    poster_path = CASE WHEN COALESCE(poster_path,'') = '' THEN ? ELSE poster_path END,
			    overview = CASE WHEN COALESCE(overview,'') = '' THEN ? ELSE overview END
			WHERE tmdb_id = ? AND season = ?`,
			nowStr, input.Title, input.PosterPath, input.Overview, input.TMDBID, season)
		if err != nil {
			return nil, false, err
		}
	}

	res, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO media_request_votes (tmdb_id, season, user_id, username, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		input.TMDBID, season, userID, username, nowStr)
	if err != nil {
		return nil, false, err
	}
	if aff, _ := res.RowsAffected(); aff > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE media_requests
			SET vote_count = COALESCE(vote_count, 0) + 1, updated_at = ?
			WHERE tmdb_id = ? AND season = ?`,
			nowStr, input.TMDBID, season); err != nil {
			return nil, false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, false, err
	}

	item, err := s.getRequestByTarget(ctx, input.TMDBID, season, userID)
	if err != nil {
		return nil, false, err
	}
	return item, created, nil
}

func (s *Store) VoteRequest(ctx context.Context, rawID, userID, username string) (*VoteResult, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		req, err := s.resolveMemRequestLocked(rawID)
		if err != nil {
			return nil, err
		}
		vk := voteKey(req.TMDBID, req.Season, userID)
		if _, exists := s.memVotes[vk]; exists {
			return &VoteResult{
				RequestID:  req.ID,
				TMDBID:     req.TMDBID,
				Season:     req.Season,
				VoteCount:  req.VoteCount,
				Voted:      true,
				AlreadyHit: true,
			}, ErrAlreadyVoted
		}
		s.memVotes[vk] = struct{}{}
		req.VoteCount++
		req.UpdatedAt = nowStr
		return &VoteResult{
			RequestID: req.ID,
			TMDBID:    req.TMDBID,
			Season:    req.Season,
			VoteCount: req.VoteCount,
			Voted:     true,
		}, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	reqID, tmdbID, season, voteCount, err := resolveSQLRequestTx(ctx, tx, rawID)
	if err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO media_request_votes (tmdb_id, season, user_id, username, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		tmdbID, season, userID, username, nowStr)
	if err != nil {
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		_ = tx.Rollback()
		return &VoteResult{
			RequestID:  reqID,
			TMDBID:     tmdbID,
			Season:     season,
			VoteCount:  voteCount,
			Voted:      true,
			AlreadyHit: true,
		}, ErrAlreadyVoted
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE media_requests
		SET vote_count = COALESCE(vote_count, 0) + 1, updated_at = ?
		WHERE tmdb_id = ? AND season = ?`,
		nowStr, tmdbID, season); err != nil {
		return nil, err
	}

	var newCount int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(vote_count, 0) FROM media_requests WHERE tmdb_id = ? AND season = ?`, tmdbID, season).Scan(&newCount); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &VoteResult{
		RequestID: reqID,
		TMDBID:    tmdbID,
		Season:    season,
		VoteCount: newCount,
		Voted:     true,
	}, nil
}

func (s *Store) ListRequests(ctx context.Context, f RequestFilter) ([]MediaRequest, int, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, err
	}
	limit := clampInt(f.Limit, defaultPageLimit, 1, maxPageLimit)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	qLower := strings.ToLower(strings.TrimSpace(f.Query))
	mediaType := strings.ToLower(strings.TrimSpace(f.MediaType))

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		all := make([]MediaRequest, 0, len(s.memRequests))
		for _, r := range s.memRequests {
			if f.Status != nil && r.Status != *f.Status {
				continue
			}
			if f.RequestType == "update" && !strings.EqualFold(strings.TrimSpace(r.RequestType), "update") {
				continue
			}
			if f.RequestType == "new" && strings.EqualFold(strings.TrimSpace(r.RequestType), "update") {
				continue
			}
			if mediaType != "" && mediaType != "all" && !strings.EqualFold(r.MediaType, mediaType) {
				continue
			}
			if f.RequestedBy != "" && r.RequestedBy != f.RequestedBy {
				continue
			}
			if qLower != "" && !strings.Contains(strings.ToLower(r.Title), qLower) && !strings.Contains(strconv.FormatInt(r.TMDBID, 10), qLower) {
				continue
			}
			cp := *r
			if f.ViewerID != "" {
				_, cp.UserVoted = s.memVotes[voteKey(r.TMDBID, r.Season, f.ViewerID)]
			}
			all = append(all, cp)
		}
		sort.Slice(all, func(i, j int) bool {
			return lessRequestsBySort(all[i], all[j], f.Sort)
		})
		return slicePage(all, limit, offset), len(all), nil
	}

	clauses := make([]string, 0, 7)
	args := make([]any, 0, 8)
	if f.Status != nil {
		clauses = append(clauses, "COALESCE(status, 0) = ?")
		args = append(args, *f.Status)
	}
	if f.RequestType == "update" {
		clauses = append(clauses, "LOWER(TRIM(COALESCE(request_type, 'new'))) = 'update'")
	} else if f.RequestType == "new" {
		clauses = append(clauses, "LOWER(TRIM(COALESCE(request_type, 'new'))) != 'update'")
	}
	if f.Overdue {
		sla := f.SLAHours
		if sla <= 0 {
			sla = 24
		}
		nowRef := f.Now
		if nowRef.IsZero() {
			nowRef = time.Now().UTC()
		}
		// Normalize both sides through datetime() so mixed stored layouts
		// (ISO-with-T or "YYYY-MM-DD HH:MM:SS") compare chronologically; the
		// bound reference uses the canonical datetime() layout.
		clauses = append(clauses, "COALESCE(status,0) IN (0,1,4,7) AND datetime(CASE WHEN COALESCE(sla_due_at,'') <> '' THEN sla_due_at ELSE datetime(created_at, ?) END) < ?")
		args = append(args, fmt.Sprintf("+%d hours", sla), formatSQLiteClock(nowRef))
	}
	if mediaType != "" && mediaType != "all" {
		clauses = append(clauses, "LOWER(COALESCE(media_type, '')) = ?")
		args = append(args, mediaType)
	}
	if f.RequestedBy != "" {
		clauses = append(clauses, "COALESCE(requested_by, '') = ?")
		args = append(args, f.RequestedBy)
	}
	if qLower != "" {
		clauses = append(clauses, "(LOWER(COALESCE(title, '')) LIKE ? OR CAST(tmdb_id AS TEXT) = ?)")
		args = append(args, "%"+qLower+"%", strings.TrimSpace(f.Query))
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_requests `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT rowid, tmdb_id, COALESCE(media_type,''), COALESCE(title,''), COALESCE(year,''),
		       COALESCE(poster_path,''), COALESCE(overview,''), COALESCE(status,0), COALESCE(season,0),
		       COALESCE(episodes,''), COALESCE(request_type,'new'), COALESCE(series_id,''),
		       COALESCE(reject_reason,''), COALESCE(vote_count,0), COALESCE(requested_by,''),
		       COALESCE(requested_by_name,''), COALESCE(assignee_id,''), COALESCE(assignee_name,''),
		       COALESCE(created_at,''), COALESCE(updated_at,''),
		       COALESCE(accepted_at,''), COALESCE(sla_due_at,''), COALESCE(sla_reminded_at,'')
		FROM media_requests `+where+`
		ORDER BY `+requestsOrderBy(f.Sort)+`
		LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]MediaRequest, 0)
	for rows.Next() {
		var r MediaRequest
		if err := rows.Scan(
			&r.ID, &r.TMDBID, &r.MediaType, &r.Title, &r.Year, &r.PosterPath, &r.Overview,
			&r.Status, &r.Season, &r.Episodes, &r.RequestType, &r.SeriesID, &r.RejectReason,
			&r.VoteCount, &r.RequestedBy, &r.RequestedByName, &r.AssigneeID, &r.AssigneeName,
			&r.CreatedAt, &r.UpdatedAt,
			&r.AcceptedAt, &r.SLADueAt, &r.SLARemindedAt,
		); err != nil {
			return nil, 0, err
		}
		r.StatusLabel = RequestStatusLabel(r.Status)
		trimmedType := strings.TrimSpace(r.RequestType)
		if trimmedType == "" {
			r.RequestType = "new"
		} else if strings.EqualFold(trimmedType, "update") {
			r.RequestType = "update"
		} else {
			r.RequestType = trimmedType
		}
		r.IsUpdate = r.RequestType == "update"
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	if f.ViewerID != "" && len(out) > 0 {
		votedSet, err := s.loadUserVoteKeys(ctx, f.ViewerID)
		if err == nil {
			for i := range out {
				_, out[i].UserVoted = votedSet[reqKey(out[i].TMDBID, out[i].Season)]
			}
		}
	}
	return out, total, nil
}

// requestsOrderBy maps the requests_admin.html sort dropdown values onto SQL
// ORDER BY clauses. Unknown/empty values keep the historical newest-first
// ordering. "status_asc" (the page default, 未处理优先) puts pending requests
// first, then in-flight statuses (approved/manual/waiting_library), then
// completed/rejected; "hot_desc" orders by vote count.
func requestsOrderBy(sort string) string {
	switch strings.ToLower(strings.TrimSpace(sort)) {
	case "time_asc":
		return `COALESCE(created_at,'') ASC, rowid ASC`
	case "status_asc":
		return `CASE WHEN COALESCE(status,0) = 0 THEN 0 WHEN COALESCE(status,0) IN (1,4,7) THEN 1 ELSE 2 END ASC, COALESCE(created_at,'') DESC, rowid DESC`
	case "hot_desc":
		return `COALESCE(vote_count,0) DESC, COALESCE(created_at,'') DESC, rowid DESC`
	default: // "time_desc" and anything unrecognized
		return `COALESCE(created_at,'') DESC, rowid DESC`
	}
}

// lessRequestsBySort mirrors requestsOrderBy for the in-memory store path.
func lessRequestsBySort(a, b MediaRequest, sort string) bool {
	switch strings.ToLower(strings.TrimSpace(sort)) {
	case "time_asc":
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt < b.CreatedAt
		}
		return a.ID < b.ID
	case "status_asc":
		rank := func(status int) int {
			switch status {
			case 0:
				return 0
			case 1, 4, 7:
				return 1
			default:
				return 2
			}
		}
		ra, rb := rank(a.Status), rank(b.Status)
		if ra != rb {
			return ra < rb
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt > b.CreatedAt
		}
		return a.ID > b.ID
	case "hot_desc":
		if a.VoteCount != b.VoteCount {
			return a.VoteCount > b.VoteCount
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt > b.CreatedAt
		}
		return a.ID > b.ID
	default: // "time_desc"
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt > b.CreatedAt
		}
		return a.ID > b.ID
	}
}

func (s *Store) loadUserVoteKeys(ctx context.Context, userID string) (map[string]struct{}, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT tmdb_id, season FROM media_request_votes WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := make(map[string]struct{})
	for rows.Next() {
		var tid int64
		var season int
		if err := rows.Scan(&tid, &season); err == nil {
			set[reqKey(tid, season)] = struct{}{}
		}
	}
	return set, rows.Err()
}

func (s *Store) LookupRequestStatusesByTMDB(ctx context.Context, tmdbIDs []int64) (map[int64]MediaRequest, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	out := make(map[int64]MediaRequest)
	if len(tmdbIDs) == 0 {
		return out, nil
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		want := make(map[int64]struct{}, len(tmdbIDs))
		for _, id := range tmdbIDs {
			want[id] = struct{}{}
		}
		for _, r := range s.memRequests {
			if _, ok := want[r.TMDBID]; ok {
				if prev, exists := out[r.TMDBID]; !exists || r.Season < prev.Season {
					out[r.TMDBID] = *r
				}
			}
		}
		return out, nil
	}

	placeholders := make([]string, len(tmdbIDs))
	args := make([]any, len(tmdbIDs))
	for i, id := range tmdbIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT rowid, tmdb_id, COALESCE(media_type,''), COALESCE(title,''), COALESCE(status,0), COALESCE(season,0), COALESCE(vote_count,0)
		FROM media_requests
		WHERE tmdb_id IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY season ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r MediaRequest
		if err := rows.Scan(&r.ID, &r.TMDBID, &r.MediaType, &r.Title, &r.Status, &r.Season, &r.VoteCount); err != nil {
			return nil, err
		}
		r.StatusLabel = RequestStatusLabel(r.Status)
		if _, exists := out[r.TMDBID]; !exists {
			out[r.TMDBID] = r
		}
	}
	return out, rows.Err()
}

func (s *Store) UpdateRequestStatus(ctx context.Context, rawID string, status int, rejectReason, assigneeID, assigneeName string) (*MediaRequest, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		req, err := s.resolveMemRequestLocked(rawID)
		if err != nil {
			return nil, err
		}
		req.Status = status
		req.StatusLabel = RequestStatusLabel(status)
		if status == RequestStatusRejected || rejectReason != "" {
			req.RejectReason = rejectReason
		}
		if assigneeID != "" {
			req.AssigneeID = assigneeID
		}
		if assigneeName != "" {
			req.AssigneeName = assigneeName
		}
		req.UpdatedAt = nowStr
		cp := *req
		return &cp, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	_, tmdbID, season, _, err := resolveSQLRequestTx(ctx, tx, rawID)
	if err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE media_requests
		SET status = ?,
		    reject_reason = CASE WHEN ? <> '' OR ? = 3 THEN ? ELSE COALESCE(reject_reason, '') END,
		    assignee_id = CASE WHEN ? <> '' THEN ? ELSE COALESCE(assignee_id, '') END,
		    assignee_name = CASE WHEN ? <> '' THEN ? ELSE COALESCE(assignee_name, '') END,
		    updated_at = ?
		WHERE tmdb_id = ? AND season = ?`,
		status, rejectReason, status, rejectReason, assigneeID, assigneeID, assigneeName, assigneeName, nowStr, tmdbID, season); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getRequestByTarget(ctx, tmdbID, season, "")
}

func (s *Store) getRequestByTarget(ctx context.Context, tmdbID int64, season int, viewerID string) (*MediaRequest, error) {
	var r MediaRequest
	err := s.reader.QueryRowContext(ctx, `
		SELECT rowid, tmdb_id, COALESCE(media_type,''), COALESCE(title,''), COALESCE(year,''),
		       COALESCE(poster_path,''), COALESCE(overview,''), COALESCE(status,0), COALESCE(season,0),
		       COALESCE(episodes,''), COALESCE(request_type,'new'), COALESCE(series_id,''),
		       COALESCE(reject_reason,''), COALESCE(vote_count,0), COALESCE(requested_by,''),
		       COALESCE(requested_by_name,''), COALESCE(assignee_id,''), COALESCE(assignee_name,''),
		       COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM media_requests WHERE tmdb_id = ? AND season = ?`, tmdbID, season).
		Scan(&r.ID, &r.TMDBID, &r.MediaType, &r.Title, &r.Year, &r.PosterPath, &r.Overview,
			&r.Status, &r.Season, &r.Episodes, &r.RequestType, &r.SeriesID, &r.RejectReason,
			&r.VoteCount, &r.RequestedBy, &r.RequestedByName, &r.AssigneeID, &r.AssigneeName,
			&r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.StatusLabel = RequestStatusLabel(r.Status)
	if viewerID != "" {
		var dummy int
		if err := s.reader.QueryRowContext(ctx, `SELECT 1 FROM media_request_votes WHERE tmdb_id = ? AND season = ? AND user_id = ?`, tmdbID, season, viewerID).Scan(&dummy); err == nil {
			r.UserVoted = true
		}
	}
	return &r, nil
}

func (s *Store) resolveMemRequestLocked(rawID string) (*MediaRequest, error) {
	trimmed := strings.TrimSpace(rawID)
	if strings.Contains(trimmed, ":") {
		parts := strings.SplitN(trimmed, ":", 2)
		tid, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		season, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || tid <= 0 || season < 0 {
			return nil, ErrInvalidArgument
		}
		if r, ok := s.memRequests[reqKey(tid, season)]; ok {
			return r, nil
		}
		return nil, ErrNotFound
	}
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return nil, ErrInvalidArgument
	}
	k, ok := s.memRequestByID[id]
	if !ok {
		return nil, ErrNotFound
	}
	r, ok := s.memRequests[k]
	if !ok {
		return nil, ErrNotFound
	}
	return r, nil
}

func resolveSQLRequestTx(ctx context.Context, tx *sql.Tx, rawID string) (reqID int64, tmdbID int64, season int, voteCount int, err error) {
	trimmed := strings.TrimSpace(rawID)
	if strings.Contains(trimmed, ":") {
		parts := strings.SplitN(trimmed, ":", 2)
		tid, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		ssn, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || tid <= 0 || ssn < 0 {
			return 0, 0, 0, 0, ErrInvalidArgument
		}
		err = tx.QueryRowContext(ctx, `SELECT rowid, tmdb_id, season, COALESCE(vote_count,0) FROM media_requests WHERE tmdb_id = ? AND season = ?`, tid, ssn).
			Scan(&reqID, &tmdbID, &season, &voteCount)
	} else {
		id, parseErr := strconv.ParseInt(trimmed, 10, 64)
		if parseErr != nil || id <= 0 {
			return 0, 0, 0, 0, ErrInvalidArgument
		}
		err = tx.QueryRowContext(ctx, `SELECT rowid, tmdb_id, season, COALESCE(vote_count,0) FROM media_requests WHERE rowid = ?`, id).
			Scan(&reqID, &tmdbID, &season, &voteCount)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, 0, 0, ErrNotFound
	}
	return reqID, tmdbID, season, voteCount, err
}

// ---------------- HDHive Request Links ----------------

func (s *Store) ListHDHiveLinks(ctx context.Context, tmdbID int64, season *int) ([]HDHiveRequestLink, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]HDHiveRequestLink, 0, len(s.memHDHiveLinks))
		for _, link := range s.memHDHiveLinks {
			if tmdbID > 0 && link.TMDBID != tmdbID {
				continue
			}
			if season != nil && link.Season != *season {
				continue
			}
			out = append(out, link)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].TMDBID != out[j].TMDBID {
				return out[i].TMDBID < out[j].TMDBID
			}
			return out[i].Season < out[j].Season
		})
		return out, nil
	}

	clauses := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if tmdbID > 0 {
		clauses = append(clauses, "tmdb_id = ?")
		args = append(args, tmdbID)
	}
	if season != nil {
		clauses = append(clauses, "season = ?")
		args = append(args, *season)
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT tmdb_id, season, COALESCE(media_type,'movie'), COALESCE(media_url,''), COALESCE(media_slug,''), COALESCE(updated_at,'')
		FROM hdhive_request_links `+where+`
		ORDER BY tmdb_id ASC, season ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HDHiveRequestLink, 0)
	for rows.Next() {
		var l HDHiveRequestLink
		if err := rows.Scan(&l.TMDBID, &l.Season, &l.MediaType, &l.MediaURL, &l.MediaSlug, &l.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) SaveHDHiveLink(ctx context.Context, link HDHiveRequestLink) (*HDHiveRequestLink, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	link.UpdatedAt = nowStr

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memHDHiveLinks[reqKey(link.TMDBID, link.Season)] = link
		cp := link
		return &cp, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO hdhive_request_links (tmdb_id, season, media_type, media_url, media_slug, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(tmdb_id, season) DO UPDATE SET
			media_type = excluded.media_type,
			media_url = excluded.media_url,
			media_slug = excluded.media_slug,
			updated_at = excluded.updated_at`,
		link.TMDBID, link.Season, link.MediaType, link.MediaURL, link.MediaSlug, nowStr)
	if err != nil {
		return nil, err
	}
	cp := link
	return &cp, nil
}

// ---------------- User Messages ----------------

func (s *Store) CreateMessage(ctx context.Context, msg UserMessage) (*UserMessage, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if msg.SenderID == "" {
		msg.SenderID = "system"
	}
	if msg.SenderName == "" {
		msg.SenderName = "系统通知"
	}
	if msg.Category == "" {
		msg.Category = "system"
	}
	msg.CreatedAt = nowStr

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memMsgNextID++
		msg.ID = s.memMsgNextID
		cp := msg
		s.memMessages[msg.ID] = &cp
		res := cp
		return &res, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO user_messages (user_id, username, sender_id, sender_name, category, title, content, is_read, read_at, ref_type, ref_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, '', ?, ?, ?)`,
		msg.UserID, msg.Username, msg.SenderID, msg.SenderName, msg.Category, msg.Title, msg.Content, msg.RefType, msg.RefID, nowStr)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	msg.ID = id
	return &msg, nil
}

func (s *Store) ListUserMessages(ctx context.Context, userID string, unreadOnly bool, limit, offset int) ([]UserMessage, int, int, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, 0, err
	}
	limit = clampInt(limit, defaultPageLimit, 1, maxPageLimit)
	if offset < 0 {
		offset = 0
	}

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		all := make([]UserMessage, 0)
		unread := 0
		for _, m := range s.memMessages {
			if m.UserID != userID {
				continue
			}
			if !m.IsRead {
				unread++
			}
			if unreadOnly && m.IsRead {
				continue
			}
			all = append(all, *m)
		}
		sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
		return slicePage(all, limit, offset), unread, len(all), nil
	}

	var unread int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_messages WHERE user_id = ? AND is_read = 0`, userID).Scan(&unread); err != nil {
		return nil, 0, 0, err
	}

	where := "WHERE user_id = ?"
	args := []any{userID}
	if unreadOnly {
		where += " AND is_read = 0"
	}

	var total int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_messages `+where, args...).Scan(&total); err != nil {
		return nil, 0, 0, err
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), COALESCE(sender_id,''), COALESCE(sender_name,''),
		       COALESCE(category,''), COALESCE(title,''), COALESCE(content,''), COALESCE(is_read,0),
		       COALESCE(read_at,''), COALESCE(ref_type,''), COALESCE(ref_id,''), COALESCE(created_at,'')
		FROM user_messages `+where+`
		ORDER BY id DESC
		LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()

	out := make([]UserMessage, 0)
	for rows.Next() {
		var m UserMessage
		var readInt int
		if err := rows.Scan(&m.ID, &m.UserID, &m.Username, &m.SenderID, &m.SenderName,
			&m.Category, &m.Title, &m.Content, &readInt, &m.ReadAt, &m.RefType, &m.RefID, &m.CreatedAt); err != nil {
			return nil, 0, 0, err
		}
		m.IsRead = readInt != 0
		out = append(out, m)
	}
	return out, unread, total, rows.Err()
}

func (s *Store) MarkMessageRead(ctx context.Context, msgID int64, userID string) (*UserMessage, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		m, ok := s.memMessages[msgID]
		if !ok {
			return nil, ErrNotFound
		}
		if m.UserID != userID {
			return nil, ErrForbidden
		}
		if !m.IsRead {
			m.IsRead = true
			m.ReadAt = nowStr
		}
		cp := *m
		return &cp, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var ownerID string
	err := s.reader.QueryRowContext(ctx, `SELECT user_id FROM user_messages WHERE id = ?`, msgID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if ownerID != userID {
		return nil, ErrForbidden
	}

	if _, err := s.writer.ExecContext(ctx, `
		UPDATE user_messages
		SET is_read = 1, read_at = CASE WHEN COALESCE(read_at,'') = '' THEN ? ELSE read_at END
		WHERE id = ? AND user_id = ?`, nowStr, msgID, userID); err != nil {
		return nil, err
	}

	var m UserMessage
	var readInt int
	err = s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), COALESCE(sender_id,''), COALESCE(sender_name,''),
		       COALESCE(category,''), COALESCE(title,''), COALESCE(content,''), COALESCE(is_read,0),
		       COALESCE(read_at,''), COALESCE(ref_type,''), COALESCE(ref_id,''), COALESCE(created_at,'')
		FROM user_messages WHERE id = ? AND user_id = ?`, msgID, userID).
		Scan(&m.ID, &m.UserID, &m.Username, &m.SenderID, &m.SenderName,
			&m.Category, &m.Title, &m.Content, &readInt, &m.ReadAt, &m.RefType, &m.RefID, &m.CreatedAt)
	if err != nil {
		return nil, err
	}
	m.IsRead = readInt != 0
	return &m, nil
}

// ---------------- User Feedback ----------------

func (s *Store) SubmitFeedback(ctx context.Context, input SubmitFeedbackInput, userID, username string) (*UserFeedback, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	issueType := strings.TrimSpace(input.IssueType)
	if issueType == "" {
		issueType = "other"
	}

	fb := UserFeedback{
		UserID:      userID,
		Username:    username,
		ItemName:    strings.TrimSpace(input.ItemName),
		IssueType:   issueType,
		Description: strings.TrimSpace(input.Description),
		TMDBID:      input.TMDBID,
		Season:      input.Season,
		PosterPath:  strings.TrimSpace(input.PosterPath),
		Status:      "open",
		CreatedAt:   nowStr,
		UpdatedAt:   nowStr,
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memFbNextID++
		fb.ID = s.memFbNextID
		cp := fb
		s.memFeedback[fb.ID] = &cp
		return &fb, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO user_feedback (
			user_id, username, item_name, issue_type, description,
			tmdb_id, season, poster_path, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?)`,
		fb.UserID, fb.Username, fb.ItemName, fb.IssueType, fb.Description,
		fb.TMDBID, fb.Season, fb.PosterPath, nowStr, nowStr)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	fb.ID = id
	return &fb, nil
}

func (s *Store) ListFeedback(ctx context.Context, statusFilter, q string, limit, offset int) ([]UserFeedback, int, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, err
	}
	limit = clampInt(limit, defaultPageLimit, 1, maxPageLimit)
	if offset < 0 {
		offset = 0
	}
	statusLower := strings.ToLower(strings.TrimSpace(statusFilter))
	qLower := strings.ToLower(strings.TrimSpace(q))

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		all := make([]UserFeedback, 0, len(s.memFeedback))
		for _, fb := range s.memFeedback {
			if statusLower != "" && statusLower != "all" && strings.ToLower(fb.Status) != statusLower {
				continue
			}
			if qLower != "" &&
				!strings.Contains(strings.ToLower(fb.ItemName), qLower) &&
				!strings.Contains(strings.ToLower(fb.Description), qLower) &&
				!strings.Contains(strings.ToLower(fb.Username), qLower) {
				continue
			}
			all = append(all, *fb)
		}
		sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
		return slicePage(all, limit, offset), len(all), nil
	}

	clauses := make([]string, 0, 2)
	args := make([]any, 0, 4)
	if statusLower != "" && statusLower != "all" {
		clauses = append(clauses, "LOWER(COALESCE(status,'')) = ?")
		args = append(args, statusLower)
	}
	if qLower != "" {
		clauses = append(clauses, "(LOWER(COALESCE(item_name,'')) LIKE ? OR LOWER(COALESCE(description,'')) LIKE ? OR LOWER(COALESCE(username,'')) LIKE ?)")
		args = append(args, "%"+qLower+"%", "%"+qLower+"%", "%"+qLower+"%")
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_feedback `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), COALESCE(item_name,''), COALESCE(issue_type,''),
		       COALESCE(description,''), COALESCE(tmdb_id,0), COALESCE(season,0), COALESCE(poster_path,''),
		       COALESCE(status,'open'), COALESCE(admin_reply,''), COALESCE(replied_by,''),
		       COALESCE(replied_by_name,''), COALESCE(replied_at,''), COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM user_feedback `+where+`
		ORDER BY id DESC
		LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]UserFeedback, 0)
	for rows.Next() {
		var fb UserFeedback
		if err := rows.Scan(
			&fb.ID, &fb.UserID, &fb.Username, &fb.ItemName, &fb.IssueType,
			&fb.Description, &fb.TMDBID, &fb.Season, &fb.PosterPath,
			&fb.Status, &fb.AdminReply, &fb.RepliedBy, &fb.RepliedByName,
			&fb.RepliedAt, &fb.CreatedAt, &fb.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, fb)
	}
	return out, total, rows.Err()
}

func (s *Store) ReplyFeedback(ctx context.Context, id int64, reply, status, adminID, adminName string) (*UserFeedback, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if strings.TrimSpace(status) == "" {
		status = "resolved"
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		fb, ok := s.memFeedback[id]
		if !ok {
			return nil, ErrNotFound
		}
		fb.AdminReply = reply
		fb.Status = status
		fb.RepliedBy = adminID
		fb.RepliedByName = adminName
		fb.RepliedAt = nowStr
		fb.UpdatedAt = nowStr
		cp := *fb
		return &cp, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	res, err := s.writer.ExecContext(ctx, `
		UPDATE user_feedback
		SET admin_reply = ?, status = ?, replied_by = ?, replied_by_name = ?, replied_at = ?, updated_at = ?
		WHERE id = ?`,
		reply, status, adminID, adminName, nowStr, nowStr, id)
	if err != nil {
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return nil, ErrNotFound
	}

	var fb UserFeedback
	err = s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), COALESCE(item_name,''), COALESCE(issue_type,''),
		       COALESCE(description,''), COALESCE(tmdb_id,0), COALESCE(season,0), COALESCE(poster_path,''),
		       COALESCE(status,'open'), COALESCE(admin_reply,''), COALESCE(replied_by,''),
		       COALESCE(replied_by_name,''), COALESCE(replied_at,''), COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM user_feedback WHERE id = ?`, id).
		Scan(&fb.ID, &fb.UserID, &fb.Username, &fb.ItemName, &fb.IssueType,
			&fb.Description, &fb.TMDBID, &fb.Season, &fb.PosterPath,
			&fb.Status, &fb.AdminReply, &fb.RepliedBy, &fb.RepliedByName,
			&fb.RepliedAt, &fb.CreatedAt, &fb.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &fb, nil
}

// ---------------- Points, Check-in & MOMO Unlocks ----------------

func (s *Store) GrantPoints(ctx context.Context, userID, username string, delta int, action, note string) (*PointsBalance, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	if delta == 0 {
		return s.GetPointsBalance(ctx, userID, username)
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if action == "" {
		action = "grant"
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		pb := s.getOrCreateMemPointsLocked(userID, username, nowStr)
		if pb.Balance+delta < 0 {
			return nil, ErrInsufficientPoints
		}
		pb.Balance += delta
		if delta > 0 {
			pb.TotalEarned += delta
		} else {
			pb.TotalSpent += -delta
		}
		pb.UpdatedAt = nowStr
		s.memTxNextID++
		s.memPointTx = append(s.memPointTx, PointTransaction{
			ID:           s.memTxNextID,
			UserID:       userID,
			Username:     username,
			Action:       action,
			Amount:       delta,
			BalanceAfter: pb.Balance,
			Note:         note,
			CreatedAt:    nowStr,
		})
		cp := *pb
		return &cp, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO user_points (user_id, username, balance, total_earned, total_spent, streak_count, last_checkin_date, created_at, updated_at)
		VALUES (?, ?, 0, 0, 0, 0, '', ?, ?)`, userID, username, nowStr, nowStr); err != nil {
		return nil, err
	}

	if delta < 0 {
		cost := -delta
		res, err := tx.ExecContext(ctx, `
			UPDATE user_points
			SET balance = balance - ?, total_spent = total_spent + ?, updated_at = ?
			WHERE user_id = ? AND balance >= ?`, cost, cost, nowStr, userID, cost)
		if err != nil {
			return nil, err
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			return nil, ErrInsufficientPoints
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE user_points
			SET balance = balance + ?, total_earned = total_earned + ?,
			    username = CASE WHEN ? <> '' THEN ? ELSE username END,
			    updated_at = ?
			WHERE user_id = ?`, delta, delta, username, username, nowStr, userID); err != nil {
			return nil, err
		}
	}

	var pb PointsBalance
	if err := tx.QueryRowContext(ctx, `
		SELECT user_id, COALESCE(username,''), balance, total_earned, total_spent, streak_count, COALESCE(last_checkin_date,''), COALESCE(updated_at,'')
		FROM user_points WHERE user_id = ?`, userID).
		Scan(&pb.UserID, &pb.Username, &pb.Balance, &pb.TotalEarned, &pb.TotalSpent, &pb.StreakCount, &pb.LastCheckinDate, &pb.UpdatedAt); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO point_transactions (user_id, username, action, amount, balance_after, ref_type, ref_id, note, created_at)
		VALUES (?, ?, ?, ?, ?, '', '', ?, ?)`,
		userID, pb.Username, action, delta, pb.Balance, note, nowStr); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	today := s.nowFn().UTC().Format("2006-01-02")
	pb.CheckedInToday = pb.LastCheckinDate == today
	return &pb, nil
}

func (s *Store) GetPointsBalance(ctx context.Context, userID, username string) (*PointsBalance, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	today := s.nowFn().UTC().Format("2006-01-02")

	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if pb, ok := s.memPoints[userID]; ok {
			cp := *pb
			cp.CheckedInToday = cp.LastCheckinDate == today
			return &cp, nil
		}
		return &PointsBalance{
			UserID:   userID,
			Username: username,
		}, nil
	}

	var pb PointsBalance
	err := s.reader.QueryRowContext(ctx, `
		SELECT user_id, COALESCE(username,''), balance, total_earned, total_spent, streak_count, COALESCE(last_checkin_date,''), COALESCE(updated_at,'')
		FROM user_points WHERE user_id = ?`, userID).
		Scan(&pb.UserID, &pb.Username, &pb.Balance, &pb.TotalEarned, &pb.TotalSpent, &pb.StreakCount, &pb.LastCheckinDate, &pb.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return &PointsBalance{
			UserID:   userID,
			Username: username,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	if pb.Username == "" {
		pb.Username = username
	}
	pb.CheckedInToday = pb.LastCheckinDate == today
	return &pb, nil
}

func (s *Store) CheckinPoints(ctx context.Context, userID, username string, reward int) (*CheckinResult, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	now := s.nowFn().UTC()
	nowStr := formatSQLiteTime(now)
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		pb := s.getOrCreateMemPointsLocked(userID, username, nowStr)
		if pb.LastCheckinDate == today {
			return &CheckinResult{
				Status:          "error",
				Date:            today,
				StreakCount:     pb.StreakCount,
				Balance:         pb.Balance,
				LastCheckinDate: pb.LastCheckinDate,
			}, ErrAlreadyCheckedIn
		}
		if pb.LastCheckinDate == yesterday {
			pb.StreakCount++
		} else {
			pb.StreakCount = 1
		}
		pb.LastCheckinDate = today
		pb.Balance += reward
		pb.TotalEarned += reward
		pb.UpdatedAt = nowStr
		s.memTxNextID++
		s.memPointTx = append(s.memPointTx, PointTransaction{
			ID:           s.memTxNextID,
			UserID:       userID,
			Username:     username,
			Action:       "checkin",
			Amount:       reward,
			BalanceAfter: pb.Balance,
			RefType:      "checkin",
			RefID:        today,
			Note:         "daily checkin",
			CreatedAt:    nowStr,
		})
		return &CheckinResult{
			Status:          "success",
			Date:            today,
			Reward:          reward,
			StreakCount:     pb.StreakCount,
			Balance:         pb.Balance,
			LastCheckinDate: today,
		}, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO user_points (user_id, username, balance, total_earned, total_spent, streak_count, last_checkin_date, created_at, updated_at)
		VALUES (?, ?, 0, 0, 0, 0, '', ?, ?)`, userID, username, nowStr, nowStr); err != nil {
		return nil, err
	}

	var curBalance, curStreak int
	var lastDate string
	if err := tx.QueryRowContext(ctx, `
		SELECT balance, streak_count, COALESCE(last_checkin_date,'')
		FROM user_points WHERE user_id = ?`, userID).
		Scan(&curBalance, &curStreak, &lastDate); err != nil {
		return nil, err
	}
	if lastDate == today {
		_ = tx.Rollback()
		return &CheckinResult{
			Status:          "error",
			Date:            today,
			StreakCount:     curStreak,
			Balance:         curBalance,
			LastCheckinDate: lastDate,
		}, ErrAlreadyCheckedIn
	}

	newStreak := 1
	if lastDate == yesterday {
		newStreak = curStreak + 1
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE user_points
		SET balance = balance + ?,
		    total_earned = total_earned + ?,
		    streak_count = ?,
		    last_checkin_date = ?,
		    username = CASE WHEN ? <> '' THEN ? ELSE username END,
		    updated_at = ?
		WHERE user_id = ? AND COALESCE(last_checkin_date,'') <> ?`,
		reward, reward, newStreak, today, username, username, nowStr, userID, today)
	if err != nil {
		return nil, err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		_ = tx.Rollback()
		return nil, ErrAlreadyCheckedIn
	}

	newBalance := curBalance + reward
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO point_transactions (user_id, username, action, amount, balance_after, ref_type, ref_id, note, created_at)
		VALUES (?, ?, 'checkin', ?, ?, 'checkin', ?, 'daily checkin', ?)`,
		userID, username, reward, newBalance, today, nowStr); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &CheckinResult{
		Status:          "success",
		Date:            today,
		Reward:          reward,
		StreakCount:     newStreak,
		Balance:         newBalance,
		LastCheckinDate: today,
	}, nil
}

func (s *Store) IsMomoCodeUnlocked(ctx context.Context, userID, code string) (bool, string, error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return false, "", err
	}
	if userID == "" || code == "" {
		return false, "", nil
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		rec, ok := s.memMomoUnlocks[momoKey(userID, code)]
		return ok, rec.CreatedAt, nil
	}

	var createdAt string
	err := s.reader.QueryRowContext(ctx, `
		SELECT COALESCE(created_at,'') FROM momo_code_unlocks WHERE user_id = ? AND code = ?`, userID, code).
		Scan(&createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, createdAt, nil
}

// UnlockMomoCode atomically verifies points, deducts cost, records the unlock, and writes a point transaction.
// Concurrent requests for the same (user, code) or concurrent requests racing against limited balance never double-spend.
func (s *Store) UnlockMomoCode(ctx context.Context, userID, username, code, movieID, title string, cost int) (balance int, unlockedAt string, alreadyUnlocked bool, err error) {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return 0, "", false, err
	}
	if cost < 0 {
		cost = 0
	}
	nowStr := formatSQLiteTime(s.nowFn())

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		pb := s.getOrCreateMemPointsLocked(userID, username, nowStr)
		if existing, ok := s.memMomoUnlocks[momoKey(userID, code)]; ok {
			return pb.Balance, existing.CreatedAt, true, nil
		}
		if pb.Balance < cost {
			return pb.Balance, "", false, ErrInsufficientPoints
		}
		pb.Balance -= cost
		pb.TotalSpent += cost
		pb.UpdatedAt = nowStr
		s.memMomoUnlocks[momoKey(userID, code)] = momoUnlockRecord{
			UserID:     userID,
			Username:   username,
			Code:       code,
			MovieID:    movieID,
			Title:      title,
			PointsCost: cost,
			CreatedAt:  nowStr,
		}
		if cost > 0 {
			s.memTxNextID++
			s.memPointTx = append(s.memPointTx, PointTransaction{
				ID:           s.memTxNextID,
				UserID:       userID,
				Username:     username,
				Action:       "momo_unlock",
				Amount:       -cost,
				BalanceAfter: pb.Balance,
				RefType:      "momo_code",
				RefID:        code,
				Note:         "unlock code " + code,
				CreatedAt:    nowStr,
			})
		}
		return pb.Balance, nowStr, false, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", false, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO user_points (user_id, username, balance, total_earned, total_spent, streak_count, last_checkin_date, created_at, updated_at)
		VALUES (?, ?, 0, 0, 0, 0, '', ?, ?)`, userID, username, nowStr, nowStr); err != nil {
		return 0, "", false, err
	}

	var existingAt string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_at,'') FROM momo_code_unlocks WHERE user_id = ? AND code = ?`, userID, code).Scan(&existingAt)
	if err == nil {
		var curBal int
		_ = tx.QueryRowContext(ctx, `SELECT balance FROM user_points WHERE user_id = ?`, userID).Scan(&curBal)
		if cErr := tx.Commit(); cErr != nil {
			return 0, "", false, cErr
		}
		return curBal, existingAt, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, err
	}

	if cost > 0 {
		res, err := tx.ExecContext(ctx, `
			UPDATE user_points
			SET balance = balance - ?,
			    total_spent = total_spent + ?,
			    username = CASE WHEN ? <> '' THEN ? ELSE username END,
			    updated_at = ?
			WHERE user_id = ? AND balance >= ?`,
			cost, cost, username, username, nowStr, userID, cost)
		if err != nil {
			return 0, "", false, err
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			return 0, "", false, ErrInsufficientPoints
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO momo_code_unlocks (user_id, username, code, movie_id, title, points_cost, pushed_count, last_pushed_at, last_push_path, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, '', '', ?)`,
		userID, username, code, movieID, title, cost, nowStr); err != nil {
		return 0, "", false, err
	}

	var newBalance int
	if err := tx.QueryRowContext(ctx, `SELECT balance FROM user_points WHERE user_id = ?`, userID).Scan(&newBalance); err != nil {
		return 0, "", false, err
	}

	if cost > 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO point_transactions (user_id, username, action, amount, balance_after, ref_type, ref_id, note, created_at)
			VALUES (?, ?, 'momo_unlock', ?, ?, 'momo_code', ?, ?, ?)`,
			userID, username, -cost, newBalance, code, "unlock code "+code, nowStr); err != nil {
			return 0, "", false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, "", false, err
	}
	return newBalance, nowStr, false, nil
}

func (s *Store) RecordMomoPush(ctx context.Context, userID, code, savePath string) error {
	if err := s.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		rec, ok := s.memMomoUnlocks[momoKey(userID, code)]
		if !ok {
			return ErrCodeNotUnlocked
		}
		rec.PushedCount++
		rec.LastPushedAt = nowStr
		rec.LastPushPath = savePath
		s.memMomoUnlocks[momoKey(userID, code)] = rec
		return nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.writer.ExecContext(ctx, `
		UPDATE momo_code_unlocks
		SET pushed_count = pushed_count + 1, last_pushed_at = ?, last_push_path = ?
		WHERE user_id = ? AND code = ?`, nowStr, savePath, userID, code)
	if err != nil {
		return err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return ErrCodeNotUnlocked
	}
	return nil
}

func (s *Store) getOrCreateMemPointsLocked(userID, username, nowStr string) *PointsBalance {
	pb, ok := s.memPoints[userID]
	if !ok {
		pb = &PointsBalance{
			UserID:    userID,
			Username:  username,
			UpdatedAt: nowStr,
		}
		s.memPoints[userID] = pb
	} else if pb.Username == "" && username != "" {
		pb.Username = username
	}
	return pb
}

func clampInt(val, def, minVal, maxVal int) int {
	if val <= 0 {
		val = def
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func slicePage[T any](in []T, limit, offset int) []T {
	if offset >= len(in) {
		return []T{}
	}
	end := offset + limit
	if end > len(in) {
		end = len(in)
	}
	out := make([]T, end-offset)
	copy(out, in[offset:end])
	return out
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
