package community

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/gateway/emby"
)

const (
	fbzTicketTypeConflict   = "工单 TMDB ID 与媒体类型冲突"
	fbzTicketSourceConflict = "同一媒体季已有非 FBZ 工单"
	maxFBZTitleBytes        = 512
)

// Always revalidate persisted links. Older versions could associate a portal ticket.
const fbzTicketLink = `EXISTS (SELECT 1 FROM media_requests AS ticket
	WHERE ticket.rowid = fbz_request_sync_state.mediahub_request_id AND ticket.fbz_native = 1
	AND ticket.tmdb_id = fbz_request_sync_state.tmdb_id AND ticket.season = fbz_request_sync_state.ticket_season
	AND ticket.media_type = fbz_request_sync_state.media_type`

const (
	fbzOwnedTicket     = fbzTicketLink + `)`
	fbzAutomaticTicket = fbzTicketLink + ` AND COALESCE(ticket.status,0) <> 4)`
)

var fbzRequestSchema = []string{
	`CREATE TABLE IF NOT EXISTS fbz_request_sync_state (
		fbz_request_id TEXT PRIMARY KEY, media_type TEXT NOT NULL, tmdb_id INTEGER NOT NULL,
		title TEXT NOT NULL, year INTEGER NOT NULL, season_numbers TEXT NOT NULL,
		fbz_status TEXT NOT NULL, local_status TEXT NOT NULL, mediahub_request_id INTEGER NOT NULL,
		matched_provider TEXT NOT NULL, transfer_target TEXT NOT NULL, attempts INTEGER NOT NULL,
		cooldown_until TEXT NOT NULL, last_error TEXT NOT NULL, last_synced_at TEXT NOT NULL, updated_at TEXT NOT NULL,
		ticket_season INTEGER NOT NULL, metadata TEXT NOT NULL, admin_intent TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_fbz_request_ticket ON fbz_request_sync_state(tmdb_id, ticket_season)`,
	`CREATE INDEX IF NOT EXISTS idx_fbz_request_arrival ON fbz_request_sync_state(fbz_status, tmdb_id)`,
	`CREATE TABLE IF NOT EXISTS fbz_request_sync_history (
		id INTEGER PRIMARY KEY, entry TEXT NOT NULL
	)`,
}

type fbzRequestState struct {
	Request           emby.FBZRequest `json:"request"`
	FBZRequestID      string          `json:"fbz_request_id"`
	FBZStatus         string          `json:"fbz_status"`
	LocalStatus       string          `json:"local_status"`
	MediaHubRequestID int64           `json:"mediahub_request_id"`
	MatchedProvider   string          `json:"matched_provider,omitempty"`
	TransferTarget    string          `json:"transfer_target,omitempty"`
	Attempts          int             `json:"attempts"`
	CooldownUntil     string          `json:"cooldown_until,omitempty"`
	LastError         string          `json:"last_error,omitempty"`
	LastSyncedAt      string          `json:"last_synced_at"`
	UpdatedAt         string          `json:"updated_at"`
	AdminIntent       string          `json:"admin_intent,omitempty"`
	ticketSeason      int
	ticketManual      bool
}

func (st fbzRequestState) cooling(now time.Time) bool {
	return st.CooldownUntil > formatSQLiteTime(now)
}

func (st fbzRequestState) ticketStatus() int {
	switch st.LocalStatus {
	case "fulfilled":
		return RequestStatusCompleted
	case "cancelled", "rejected":
		return RequestStatusRejected
	case "manual_required":
		return 4
	case "mp_subscribed":
		return RequestStatusApproved
	case "processing", "waiting_library":
		return 7
	}
	switch st.FBZStatus {
	case "approved":
		return RequestStatusApproved
	case "processing":
		return 7
	default:
		return RequestStatusPending
	}
}

const fbzStateFields = `fbz_request_id, fbz_status, local_status, mediahub_request_id, matched_provider,
	transfer_target, attempts, cooldown_until, last_error, last_synced_at, updated_at, ticket_season, metadata, admin_intent`

func scanFBZRequest(row interface{ Scan(...any) error }) (fbzRequestState, error) {
	var st fbzRequestState
	var metadata string
	err := row.Scan(&st.FBZRequestID, &st.FBZStatus, &st.LocalStatus, &st.MediaHubRequestID, &st.MatchedProvider,
		&st.TransferTarget, &st.Attempts, &st.CooldownUntil, &st.LastError, &st.LastSyncedAt, &st.UpdatedAt, &st.ticketSeason, &metadata, &st.AdminIntent)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal([]byte(metadata), &st.Request)
}

func (s *Service) readFBZRequests(ctx context.Context, where string, args ...any) ([]fbzRequestState, error) {
	items := []fbzRequestState{}
	if !s.store.hasSQL() {
		return items, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT `+fbzStateFields+` FROM fbz_request_sync_state `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		st, err := scanFBZRequest(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, st)
	}
	return items, rows.Err()
}

// saveFBZRequest commits the association and the hall projection together.
func (s *Service) saveFBZRequest(ctx context.Context, st *fbzRequestState) error {
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	req := st.Request
	req.Status = st.FBZStatus
	st.UpdatedAt = formatSQLiteTime(s.nowFn())
	created := st.UpdatedAt
	if parsed, err := time.Parse(time.RFC3339Nano, req.CreatedAt); err == nil {
		created = formatSQLiteTime(parsed)
	}
	year := ""
	if req.Year > 0 {
		year = strconv.Itoa(req.Year)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO media_requests
		(tmdb_id,media_type,title,year,poster_path,overview,status,season,requested_by_name,vote_count,created_at,updated_at,fbz_native)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,1) ON CONFLICT(tmdb_id,season) DO NOTHING`,
		req.TMDBID, req.MediaType, req.Title, year, req.PosterURL, req.Overview,
		st.ticketStatus(), st.ticketSeason, req.RequesterUsername, req.VoteCount, created, st.UpdatedAt)
	if err != nil {
		return err
	}
	var ticketType string
	var native bool
	var ticketStatus int
	err = tx.QueryRowContext(ctx, `SELECT rowid, COALESCE(media_type,''), COALESCE(fbz_native,0), COALESCE(status,0)
		FROM media_requests WHERE tmdb_id=? AND season=?`, req.TMDBID, st.ticketSeason).
		Scan(&st.MediaHubRequestID, &ticketType, &native, &ticketStatus)
	if err != nil {
		return err
	}
	st.ticketManual = ticketStatus == 4
	switch {
	case !native:
		st.MediaHubRequestID, st.LastError, st.AdminIntent = 0, fbzTicketSourceConflict, ""
	case ticketType != req.MediaType:
		st.MediaHubRequestID, st.LastError, st.AdminIntent = 0, fbzTicketTypeConflict, ""
	case st.LastError == fbzTicketSourceConflict || st.LastError == fbzTicketTypeConflict:
		st.LastError = ""
	}
	if st.MediaHubRequestID == 0 && !fbzTerminalStatus(st.FBZStatus) {
		st.LocalStatus = "manual_required"
	}
	seasons, _ := json.Marshal(req.SeasonNumbers)
	metadata, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO fbz_request_sync_state (`+fbzStateFields+`,media_type,tmdb_id,title,year,season_numbers)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(fbz_request_id) DO UPDATE SET fbz_status=excluded.fbz_status, local_status=excluded.local_status,
		mediahub_request_id=excluded.mediahub_request_id, matched_provider=excluded.matched_provider,
		transfer_target=excluded.transfer_target, attempts=excluded.attempts, cooldown_until=excluded.cooldown_until,
		last_error=excluded.last_error,last_synced_at=excluded.last_synced_at,updated_at=excluded.updated_at,
		ticket_season=excluded.ticket_season, metadata=excluded.metadata, title=excluded.title,
		year=excluded.year, season_numbers=excluded.season_numbers, admin_intent=excluded.admin_intent`,
		st.FBZRequestID, st.FBZStatus, st.LocalStatus, st.MediaHubRequestID, st.MatchedProvider, st.TransferTarget,
		st.Attempts, st.CooldownUntil, st.LastError, st.LastSyncedAt, st.UpdatedAt, st.ticketSeason, string(metadata), st.AdminIntent,
		req.MediaType, req.TMDBID, req.Title, req.Year, string(seasons))
	if err != nil {
		return err
	}
	if st.MediaHubRequestID != 0 {
		if err := projectFBZTicket(ctx, tx, st); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	st.Request = req
	return nil
}

func projectFBZTicket(ctx context.Context, tx *sql.Tx, st *fbzRequestState) error {
	req := st.Request
	// Prefer active requests when several FBZ requests share the same hall ticket.
	projected, err := scanFBZRequest(tx.QueryRowContext(ctx, `SELECT `+fbzStateFields+` FROM fbz_request_sync_state
		WHERE tmdb_id=? AND ticket_season=? AND media_type=? AND mediahub_request_id=?
		ORDER BY CASE fbz_status WHEN 'processing' THEN 0 WHEN 'approved' THEN 1 WHEN 'pending' THEN 2
			WHEN 'fulfilled' THEN 3 ELSE 4 END, fbz_request_id LIMIT 1`, req.TMDBID, st.ticketSeason, req.MediaType, st.MediaHubRequestID))
	if err != nil {
		return err
	}
	status := projected.ticketStatus()
	// Never downgrade an ongoing MediaHub "following" (8) TV ticket back to completed (2)
	// when FBZ auto-fulfills a single episode-batch request.
	if status == RequestStatusCompleted && projected.Request.MediaType == "tv" && isSQLFollowingStatus(ctx, tx, st.MediaHubRequestID) {
		status = RequestStatusFollowing
	}
	reason := projected.Request.RejectReason
	if projected.LocalStatus == "cancelled" {
		reason = "FBZ 求片已取消"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE media_requests SET status=?, reject_reason=?, updated_at=?
		WHERE rowid=? AND fbz_native=1 AND (COALESCE(status,0) <> 4 OR ?)
		AND (COALESCE(status,0) <> ? OR COALESCE(reject_reason,'') <> ?)`,
		status, reason, st.UpdatedAt, st.MediaHubRequestID, fbzTerminalStatus(projected.FBZStatus), status, reason); err != nil {
		return err
	}
	display := projected.Request
	displayYear := ""
	if display.Year > 0 {
		displayYear = strconv.Itoa(display.Year)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE media_requests SET title=?, year=?, poster_path=?, overview=?,
		requested_by_name=?, vote_count=MAX(COALESCE(vote_count, 0), ?) WHERE rowid=? AND fbz_native=1`,
		display.Title, displayYear, display.PosterURL, display.Overview, display.RequesterUsername, display.VoteCount,
		st.MediaHubRequestID); err != nil {
		return err
	}
	return nil
}

func fbzTerminalStatus(status string) bool {
	return status == "fulfilled" || status == "rejected" || status == "cancelled"
}

func normalizeFBZRequest(req emby.FBZRequest) (emby.FBZRequest, bool) {
	switch req.Status {
	case "pending", "approved", "processing", "fulfilled", "rejected", "cancelled":
	default:
		return req, false
	}
	if !req.ValidID() || req.ValidateMediaScope() != nil ||
		math.IsNaN(req.VoteAverage) || math.IsInf(req.VoteAverage, 0) {
		return req, false
	}
	req.Title = strings.TrimSpace(req.Title)
	req.OriginalTitle = strings.TrimSpace(req.OriginalTitle)
	if req.Title == "" {
		req.Title = req.OriginalTitle
	}
	if req.Title == "" || len(req.Title) > maxFBZTitleBytes || len(req.OriginalTitle) > maxFBZTitleBytes ||
		len(req.ReleaseDate)+len(req.PosterURL)+len(req.Overview)+len(req.RequesterUsername)+
			len(req.UserNote)+len(req.AdminNote)+len(req.RejectReason)+len(req.CreatedAt)+len(req.UpdatedAt)+
			len(req.FulfilledMediaItemID) > 32<<10 {
		return req, false
	}
	req.SeasonNumbers = slices.Clone(req.SeasonNumbers)
	slices.Sort(req.SeasonNumbers)
	req.SeasonNumbers = slices.Compact(req.SeasonNumbers)
	if req.MediaType == "movie" {
		req.SeasonNumbers = []int{}
		req.EpisodeTargets = nil
	} else {
		if len(req.SeasonNumbers) == 0 {
			req.SeasonNumbers = []int{}
		}
		if len(req.EpisodeTargets) > 0 {
			normTargets := make(map[string][]int, len(req.EpisodeTargets))
			for k, eps := range req.EpisodeTargets {
				sNum, err := strconv.Atoi(strings.TrimSpace(k))
				if err != nil || sNum < 0 || len(eps) == 0 {
					continue
				}
				c := slices.Clone(eps)
				slices.Sort(c)
				c = slices.Compact(c)
				if len(c) > 0 {
					normTargets[strconv.Itoa(sNum)] = c
					if !slices.Contains(req.SeasonNumbers, sNum) {
						req.SeasonNumbers = append(req.SeasonNumbers, sNum)
					}
				}
			}
			slices.Sort(req.SeasonNumbers)
			req.SeasonNumbers = slices.Compact(req.SeasonNumbers)
			if len(normTargets) > 0 {
				req.EpisodeTargets = normTargets
			} else {
				req.EpisodeTargets = nil
			}
		}
	}
	return req, true
}

func (s *Service) appendFBZHistory(ctx context.Context, run fbzSyncRun) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO fbz_request_sync_history(entry) VALUES (?)`, string(raw)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM fbz_request_sync_history WHERE id NOT IN
		(SELECT id FROM fbz_request_sync_history ORDER BY id DESC LIMIT 100)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) readFBZHistory(ctx context.Context) ([]fbzSyncRun, error) {
	out := []fbzSyncRun{}
	if !s.store.hasSQL() {
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT entry FROM fbz_request_sync_history ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var run fbzSyncRun
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}
