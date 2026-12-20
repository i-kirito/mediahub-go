package community

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const libraryArrivalSweepInterval = 2 * time.Minute

// completeRequestInLibrary atomically marks an active media_requests row as
// completed (status=2), closes any open auto-dispatch jobs, records a timeline
// event, notifies the requester, and mirrors fulfillment to FBZ when applicable.
func (s *Service) completeRequestInLibrary(ctx context.Context, req MediaRequest, link *LibraryLink, source string) bool {
	if s == nil || s.store == nil || !s.store.hasSQL() || req.TMDBID <= 0 {
		return false
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return false
	}

	nowStr := formatSQLiteTime(s.nowFn())
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx,
		`UPDATE media_requests SET status = 2, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status IN (0, 1, 4, 7)`,
		nowStr, req.TMDBID, req.Season,
	)
	var affected int64
	if err == nil && res != nil {
		affected, _ = res.RowsAffected()
	}
	if affected > 0 {
		_, _ = s.store.writer.ExecContext(ctx,
			`UPDATE request_auto_jobs SET status = 'completed', error_message = '', updated_at = ?
			 WHERE tmdb_id = ? AND season = ? AND status IN ('queued','processing','hdhive_queued','mp_subscribed','waiting_library','manual_required')`,
			nowStr, req.TMDBID, req.Season,
		)
	}
	s.store.writeMu.Unlock()
	if err != nil || affected == 0 {
		return false
	}

	fromStatus := req.Status
	toStatus := RequestStatusCompleted
	details := map[string]any{"source": source}
	if link != nil && link.ItemID != "" {
		details["item_id"] = link.ItemID
	}
	s.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:     req.TMDBID,
		Season:     req.Season,
		EventType:  "library_arrived",
		FromStatus: &fromStatus,
		ToStatus:   &toStatus,
		Source:     firstNonEmptyStr(source, "library_reconcile"),
		ActorName:  "入库检测",
		Message:    "媒体库已检测到该影片，已自动更新为已入库",
		Details:    details,
	})

	if req.RequestedBy != "" {
		title := fmt.Sprintf("求片已入库：%s", firstNonEmptyStr(req.Title, fmt.Sprintf("TMDB-%d", req.TMDBID)))
		content := fmt.Sprintf("您提交的求片《%s》已检测到入库，现在可以观看啦。", firstNonEmptyStr(req.Title, fmt.Sprintf("TMDB-%d", req.TMDBID)))
		_, _ = s.store.CreateMessage(ctx, UserMessage{
			UserID:   req.RequestedBy,
			Username: req.RequestedByName,
			Category: "request",
			Title:    title,
			Content:  content,
			RefType:  "media_request",
			RefID:    fmt.Sprintf("%d:%d", req.TMDBID, req.Season),
		})
	}

	// Mirror completion to linked FBZ native requests when present.
	if s.fbzSync.client != nil && !s.fbzDryRun(ctx) && s.hasOwnedFBZRequest(ctx, &req) {
		_, _ = s.adminUpdateRequestStatus(ctx, fmt.Sprintf("%d:%d", req.TMDBID, req.Season), UpdateRequestStatusInput{
			Status:       RequestStatusCompleted,
			AssigneeName: "入库检测",
		})
	}
	return true
}

// reconcileLibraryArrivalRequests checks active media_requests matching an
// incoming library.new webhook event and marks confirmed arrivals as completed.
func (s *Service) reconcileLibraryArrivalRequests(ctx context.Context, mediaType string, tmdbID int64, title string) int {
	if s == nil || s.emby == nil || s.store == nil || !s.store.hasSQL() || ctx.Err() != nil {
		return 0
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return 0
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	title = strings.TrimSpace(title)
	if tmdbID <= 0 && title == "" {
		return 0
	}

	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT tmdb_id, season, COALESCE(media_type,''), COALESCE(title,''), COALESCE(status,0),
		       COALESCE(requested_by,''), COALESCE(requested_by_name,'')
		FROM media_requests
		WHERE status IN (0, 1, 4, 7)
		  AND (? = '' OR LOWER(COALESCE(media_type,'')) = ?)
		  AND ((? > 0 AND tmdb_id = ?) OR (? = 0 AND LOWER(COALESCE(title,'')) = LOWER(?)))
		LIMIT 20`, mt, mt, tmdbID, tmdbID, tmdbID, title)
	if err != nil {
		return 0
	}
	var candidates []MediaRequest
	for rows.Next() {
		var r MediaRequest
		if scanErr := rows.Scan(&r.TMDBID, &r.Season, &r.MediaType, &r.Title, &r.Status, &r.RequestedBy, &r.RequestedByName); scanErr == nil {
			candidates = append(candidates, r)
		}
	}
	_ = rows.Close()

	completed := 0
	for _, req := range candidates {
		if ctx.Err() != nil {
			break
		}
		link, lErr := s.emby.LookupByTMDB(ctx, req.MediaType, req.TMDBID, req.Season)
		if lErr != nil || link == nil || !link.Exists {
			continue
		}
		if s.completeRequestInLibrary(ctx, req, link, "library_webhook") {
			completed++
		}
	}
	return completed
}

// reconcileActiveRequestsWithLibrary sweeps active waiting/downloading requests
// (status 1, 4, 7) against Emby/FBZ so arrivals that missed a webhook still
// transition to status=2 (已入库) automatically.
func (s *Service) reconcileActiveRequestsWithLibrary(ctx context.Context) int {
	if s == nil || s.emby == nil || s.store == nil || !s.store.hasSQL() || ctx.Err() != nil {
		return 0
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return 0
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT tmdb_id, season, COALESCE(media_type,''), COALESCE(title,''), COALESCE(status,0),
		       COALESCE(requested_by,''), COALESCE(requested_by_name,'')
		FROM media_requests
		WHERE status IN (1, 4, 7) AND tmdb_id > 0
		ORDER BY CASE status WHEN 7 THEN 0 WHEN 1 THEN 1 ELSE 2 END, updated_at DESC
		LIMIT 100`)
	if err != nil {
		return 0
	}
	var candidates []MediaRequest
	for rows.Next() {
		var r MediaRequest
		if scanErr := rows.Scan(&r.TMDBID, &r.Season, &r.MediaType, &r.Title, &r.Status, &r.RequestedBy, &r.RequestedByName); scanErr == nil {
			candidates = append(candidates, r)
		}
	}
	_ = rows.Close()

	completed := 0
	for _, req := range candidates {
		if ctx.Err() != nil {
			break
		}
		link, lErr := s.emby.LookupByTMDB(ctx, req.MediaType, req.TMDBID, req.Season)
		if lErr != nil || link == nil || !link.Exists {
			continue
		}
		if s.completeRequestInLibrary(ctx, req, link, "library_sweep") {
			completed++
		}
	}
	return completed
}
