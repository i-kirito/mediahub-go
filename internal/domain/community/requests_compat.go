package community

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/resources"
)

// adminPosterClient fetches TMDB posters server-side so the browser never has
// to reach image.tmdb.org directly (which may be blocked/timed out).
var adminPosterClient = &http.Client{Timeout: 10 * time.Second}

func (s *Service) mountRequestsAdminCompatRoutes(r chi.Router) {
	r.Post("/api/manage/requests/resources/search", s.handleAdminResourceSearch)
	// 1. Admin Requests list + badge + batch + posters + episodes
	r.Get("/api/manage/requests", s.handleAdminRequestsCompatList)
	r.Post("/api/manage/requests/batch", s.handleAdminRequestsBatch)
	r.Post("/api/manage/requests/download_episodes", s.handleAdminRequestsDownloadEpisodes)
	r.Post("/api/manage/requests/search_episodes", s.handleAdminRequestsSearchEpisodes)
	r.Get("/api/manage/requests/poster/{media_type}/{tmdb_id}", s.handleAdminRequestPoster)
	r.Get("/api/manage/requests/posters", s.handleAdminRequestPosters)
	r.Get("/api/manage/requests/{media_type}/{tmdb_id}/quick-import-files", s.handleAdminRequestQuickImportFiles)
	r.Post("/api/manage/requests/{media_type}/{tmdb_id}/refresh-emby", s.handleAdminRequestRefreshEmby)

	// 2. Admin AI Requests endpoints
	r.Get("/api/manage/requests/ai/approvals", s.handleAdminAIApprovalsList)
	r.Post("/api/manage/requests/ai/approvals", s.handleAdminAIApprovalsCreate)
	r.Post("/api/manage/requests/ai/approvals/{id}/approve", s.handleAdminAIApprovalApprove)
	r.Post("/api/manage/requests/ai/approvals/{id}/reject", s.handleAdminAIApprovalReject)
	r.Get("/api/manage/requests/ai/jobs/{id}", s.handleAdminAIJobGet)
	r.Get("/api/manage/requests/ai/ticket-state", s.handleAdminAITicketState)
	r.Get("/api/manage/requests/ai/tmdb-lookup", s.handleAdminAITMDBLookup)
	r.Post("/api/manage/requests/ai/analyze", s.handleAdminAIAnalyze)
	r.Post("/api/manage/requests/ai/fix/apply", s.handleAdminAIFixApply)
	r.Post("/api/manage/requests/ai/hdhive-search", s.handleAdminAIHDHiveSearch)
	r.Post("/api/manage/requests/ai/one-click/execute", s.handleAdminAIOneClickExecute)
	r.Post("/api/manage/requests/ai/one-click/preview", s.handleAdminAIOneClickPreview)
	r.Post("/api/manage/requests/ai/transfer/preview", s.handleAdminAITransferPreview)

	// 3. Admin Auto Requests endpoints
	r.Get("/api/manage/requests/auto/jobs", s.handleAdminAutoJobsList)
	r.Get("/api/manage/requests/auto/settings", s.handleAdminAutoSettingsGet)
	r.Post("/api/manage/requests/auto/settings", s.handleAdminAutoSettingsSave)
	r.Post("/api/manage/requests/auto-status", s.handleAdminAutoStatus)
	r.Post("/api/manage/requests/auto/enqueue-pending", s.handleAdminAutoEnqueuePending)

	// 4. Per-request quick routes (events / quick-approval-status /
	// quick-import-approve / auto-retry / auto-cancel) — legacy-contract
	// compatible degraded implementations, see requests_quick_compat.go.
	s.mountRequestsQuickCompatRoutes(r)
	s.mountFBZSyncRoutes(r)
	s.mountFBZOrganizerRoutes(r)
}

// ---------------- Admin Requests Core ----------------

func (s *Service) handleAdminRequestsCompatList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	q := r.URL.Query()
	page, pageSize, offset := parsePageParams(r, 50)
	if parseBoolQuery(r, "badge") {
		page = 1
		pageSize = maxPageLimit
		offset = 0
	}

	statusParam := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(q.Get("status_filter"), q.Get("status"))))
	if statusParam == "all" {
		statusParam = ""
	}
	var statusFilter *int
	requestTypeFilter := ""
	overdueFilter := false
	switch statusParam {
	case "":
	case "new":
		requestTypeFilter = "new"
	case "update":
		requestTypeFilter = "update"
	case "overdue":
		overdueFilter = true
	default:
		if st, ok := parseRequestStatus(statusParam); ok {
			statusFilter = &st
		}
	}

	slaHours := parseSLALimit(q.Get("sla_limit"))
	if slaHours <= 0 {
		slaHours = 24
	}
	f := RequestFilter{
		Status:      statusFilter,
		MediaType:   strings.TrimSpace(q.Get("media_type")),
		Query:       firstNonEmptyStr(q.Get("search"), q.Get("q")),
		RequestedBy: strings.TrimSpace(q.Get("user_id")),
		RequestType: requestTypeFilter,
		Overdue:     overdueFilter,
		SLAHours:    slaHours,
		Sort:        firstNonEmptyStr(q.Get("sort"), q.Get("order_by"), q.Get("sort_by")),
		Now:         s.nowFn().UTC(),
		Limit:       pageSize,
		Offset:      offset,
	}
	items, total, err := s.ListRequests(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []MediaRequest{}
	}

	// Enrich with HDHive & Emby links.
	if links, lErr := s.ListHDHiveLinks(r.Context(), 0, nil); lErr == nil && len(links) > 0 {
		byKey := make(map[string][]HDHiveRequestLink, len(links))
		for _, l := range links {
			k := reqKey(l.TMDBID, l.Season)
			byKey[k] = append(byKey[k], l)
		}
		for i := range items {
			if matched, ok := byKey[reqKey(items[i].TMDBID, items[i].Season)]; ok {
				items[i].HDHiveLinks = matched
			}
		}
	}
	if s.emby != nil && len(items) > 0 {
		ids := make([]int64, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.TMDBID)
		}
		if libLinks, eErr := s.emby.ListLibraryLinks(r.Context(), ids); eErr == nil {
			byTMDB := make(map[int64]LibraryLink, len(libLinks))
			for _, l := range libLinks {
				byTMDB[l.TMDBID] = l
			}
			for i := range items {
				if l, ok := byTMDB[items[i].TMDBID]; ok {
					cp := l
					items[i].LibraryLink = &cp
				}
			}
		}
	}

	counts, err := s.requestStatusCounts(r.Context(), slaHours)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	// Enrich legacy fields consumed by requests_admin.html (requester names, overdue/SLA wait).
	s.enrichRequestsCompat(r.Context(), items, slaHours)
	// Annotate quick-import state (is_quick_import / quick_submission_id /
	// quick_approval / auto_job) consumed by the requests-admin approve flow.
	s.annotateQuickImportCompat(r.Context(), items)
	s.annotateFBZRequests(r.Context(), items)
	s.annotateFollowInfo(r.Context(), items)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"data":        items,
		"items":       items,
		"requests":    items,
		"total":       total,
		"page":        page,
		"page_size":   pageSize,
		"total_pages": calcTotalPages(total, pageSize),
		"counts":      counts,
		"pending":     counts["0"],
	})
}

func (s *Service) requestStatusCounts(ctx context.Context, slaHours int) (map[string]int, error) {
	counts := map[string]int{
		"all": 0, "new": 0, "update": 0, "0": 0, "1": 0, "2": 0, "3": 0, "4": 0, "7": 0, "8": 0, "overdue": 0,
		"pending": 0, "approved": 0, "completed": 0, "rejected": 0, "manual": 0, "following": 0,
	}
	if slaHours <= 0 {
		slaHours = 24
	}
	if s.store.hasSQL() {
		var total, newCount, updateCount, s0, s1, s2, s3, s4, s7, s8, overdue int
		nowRef := s.nowFn().UTC()
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT COUNT(*) AS total,
			       COALESCE(SUM(CASE WHEN LOWER(TRIM(COALESCE(request_type, 'new'))) != 'update' THEN 1 ELSE 0 END), 0) AS new_count,
			       COALESCE(SUM(CASE WHEN LOWER(TRIM(COALESCE(request_type, 'new'))) = 'update' THEN 1 ELSE 0 END), 0) AS update_count,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 0 THEN 1 ELSE 0 END), 0) AS status_0,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 1 THEN 1 ELSE 0 END), 0) AS status_1,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 2 THEN 1 ELSE 0 END), 0) AS status_2,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 3 THEN 1 ELSE 0 END), 0) AS status_3,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 4 THEN 1 ELSE 0 END), 0) AS status_4,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 7 THEN 1 ELSE 0 END), 0) AS status_7,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) = 8 THEN 1 ELSE 0 END), 0) AS status_8,
			       COALESCE(SUM(CASE WHEN COALESCE(status, 0) IN (0, 1, 4, 7)
			                         AND datetime(CASE WHEN COALESCE(sla_due_at, '') <> '' THEN sla_due_at ELSE datetime(created_at, ?) END) < ?
			                        THEN 1 ELSE 0 END), 0) AS overdue_count
			FROM media_requests`, fmt.Sprintf("+%d hours", slaHours), formatSQLiteClock(nowRef)).Scan(
			&total, &newCount, &updateCount, &s0, &s1, &s2, &s3, &s4, &s7, &s8, &overdue)
		if err != nil {
			return nil, err
		}
		counts["all"] = total
		counts["new"] = newCount
		counts["update"] = updateCount
		counts["0"] = s0
		counts["1"] = s1
		counts["2"] = s2
		counts["3"] = s3
		counts["4"] = s4
		counts["7"] = s7
		counts["8"] = s8
		counts["overdue"] = overdue
		counts["pending"] = s0
		counts["approved"] = s1
		counts["completed"] = s2
		counts["rejected"] = s3
		counts["manual"] = s4
		counts["following"] = s8
		return counts, nil
	}
	all, _, err := s.ListRequests(ctx, RequestFilter{Limit: maxPageLimit})
	if err != nil {
		return nil, err
	}
	counts["all"] = len(all)
	now := s.nowFn().UTC()
	for _, it := range all {
		isUpdate := strings.EqualFold(strings.TrimSpace(it.RequestType), "update")
		if isUpdate {
			counts["update"]++
		} else {
			counts["new"]++
		}
		counts[strconv.Itoa(it.Status)]++
		switch it.Status {
		case 0:
			counts["pending"]++
		case 1:
			counts["approved"]++
		case 2:
			counts["completed"]++
		case 3:
			counts["rejected"]++
		case 4:
			counts["manual"]++
		case RequestStatusFollowing:
			counts["following"]++
		}
		if it.Status == 0 || it.Status == 1 || it.Status == 4 || it.Status == 7 {
			created := s.parseSQLiteTimeOrZero(it.CreatedAt)
			due := created.Add(time.Duration(slaHours) * time.Hour)
			if parsed := s.parseSQLiteTimeOrZero(it.SLADueAt); !parsed.IsZero() {
				due = parsed
			}
			if !created.IsZero() && due.Before(now) {
				counts["overdue"]++
			}
		}
	}
	return counts, nil
}

func (s *Service) enrichRequestsCompat(ctx context.Context, items []MediaRequest, slaHours int) {
	if len(items) == 0 {
		return
	}
	if slaHours <= 0 {
		slaHours = 24
	}
	type userAgg struct {
		count int
		names string
	}
	agg := make(map[string]*userAgg)
	if s.store.hasSQL() {
		if rows, err := s.store.reader.QueryContext(ctx, `
			SELECT tmdb_id, season, COUNT(*), GROUP_CONCAT(COALESCE(NULLIF(username,''), '系统用户'), ', ')
			FROM request_users GROUP BY tmdb_id, season`); err == nil {
			for rows.Next() {
				var tmdbID int64
				var season, cnt int
				var names sql.NullString
				if rows.Scan(&tmdbID, &season, &cnt, &names) == nil {
					agg[reqKey(tmdbID, season)] = &userAgg{count: cnt, names: names.String}
				}
			}
			_ = rows.Close()
		}
	}
	now := s.nowFn().UTC()
	for i := range items {
		it := &items[i]
		key := reqKey(it.TMDBID, it.Season)
		if a, ok := agg[key]; ok {
			it.RequestCount = a.count
			if strings.TrimSpace(a.names) != "" {
				it.RequestedBy = a.names
			}
		} else if it.RequestCount == 0 {
			it.RequestCount = 1
		}
		it.IsUpdate = strings.EqualFold(it.RequestType, "update")
		it.SLAHours = slaHours
		created := s.parseSQLiteTimeOrZero(it.CreatedAt)
		if !created.IsZero() {
			it.WaitSeconds = int64(now.Sub(created).Seconds())
			if it.WaitSeconds < 0 {
				it.WaitSeconds = 0
			}
		}
		if it.Status == 0 || it.Status == 1 || it.Status == 4 || it.Status == 7 {
			due := created.Add(time.Duration(slaHours) * time.Hour)
			if parsed := s.parseSQLiteTimeOrZero(it.SLADueAt); !parsed.IsZero() {
				it.SLADueAt = parsed.Format("2006-01-02 15:04:05")
				due = parsed
			} else if it.SLADueAt == "" && !created.IsZero() {
				it.SLADueAt = due.Format("2006-01-02 15:04:05")
			}
			if !created.IsZero() && due.Before(now) {
				it.Overdue = true
			}
		}
	}
}

func (s *Service) handleAdminRequestsBatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Items []struct {
			ID     int64 `json:"id"`
			TMDBID int64 `json:"tmdb_id"`
			Season int   `json:"season"`
		} `json:"items"`
		IDs          []string `json:"ids"`
		Action       string   `json:"action"`
		Status       any      `json:"status"`
		RejectReason string   `json:"reject_reason"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	targets := make([]string, 0, len(body.Items)+len(body.IDs))
	for _, it := range body.Items {
		if it.TMDBID > 0 {
			targets = append(targets, fmt.Sprintf("%d:%d", it.TMDBID, it.Season))
		} else if it.ID > 0 {
			targets = append(targets, strconv.FormatInt(it.ID, 10))
		}
	}
	for _, raw := range body.IDs {
		if t := strings.TrimSpace(raw); t != "" {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "items or ids is required")
		return
	}

	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}

	if action == "auto_dispatch" || action == "auto" {
		if p, ok := s.resolvePrincipal(r); ok && p != nil && !p.IsAdmin() && !auth.SubAdminHasPage(p, "requests_approve") {
			writeErrorJSON(w, http.StatusForbidden, "forbidden", "需要工单审批权限才能执行批量自动接单")
			return
		}
		enqueued := 0
		skipped := 0
		for _, rawID := range targets {
			var req *MediaRequest
			if tmdbStr, seasonStr, ok := strings.Cut(rawID, ":"); ok {
				tid, err1 := strconv.ParseInt(strings.TrimSpace(tmdbStr), 10, 64)
				ssn, err2 := strconv.Atoi(strings.TrimSpace(seasonStr))
				if err1 == nil && err2 == nil && tid > 0 {
					if rItem, found := s.findRequestByTMDBSeason(r.Context(), tid, ssn); found {
						req = rItem
					}
				}
			} else if id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64); err == nil && id > 0 {
				if rItem, found := s.findRequestByID(r.Context(), id); found {
					req = rItem
				}
			}
			if req == nil || req.Status == RequestStatusCompleted || req.Status == RequestStatusRejected || req.Status == 7 {
				skipped++
				continue
			}
			if _, created, jErr := s.enqueueAutoDispatchRequest(r.Context(), *req, "batch_auto_dispatch", "", true); jErr == nil && created {
				enqueued++
			} else {
				skipped++
			}
		}
		if enqueued > 0 {
			s.WakeAutoDispatcher()
		}
		msg := fmt.Sprintf("已将 %d 条工单加入自动接单队列（优先网盘资源，无资源自动推 MP）", enqueued)
		if enqueued == 0 && skipped > 0 {
			msg = "所选工单已在处理队列中或无需接单"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "success",
			"message":  msg,
			"enqueued": enqueued,
			"updated":  enqueued,
			"skipped":  skipped,
			"action":   action,
		})
		return
	}

	updated := 0
	deleted := 0
	fbzFailures := 0
	autoEnqueued := 0
	for _, rawID := range targets {
		if action == "delete" || action == "remove" {
			if err := s.deleteRequestCompat(r.Context(), rawID); err == nil {
				deleted++
			}
			continue
		}
		targetStatus := body.Status
		if targetStatus == nil {
			switch action {
			case "approve", "approved", "downloading", "accept", "1":
				targetStatus = RequestStatusApproved
			case "complete", "completed", "done", "finish", "in_library", "2":
				targetStatus = RequestStatusCompleted
			case "reject", "rejected", "decline", "3":
				targetStatus = RequestStatusRejected
			case "manual", "4":
				targetStatus = 4
			case "pending", "reset", "reopen", "0":
				targetStatus = RequestStatusPending
			default:
				writeErrorJSON(w, http.StatusBadRequest, "invalid_action", "unsupported batch action")
				return
			}
		}
		if item, err := s.adminUpdateRequestStatus(r.Context(), rawID, UpdateRequestStatusInput{
			Status:       targetStatus,
			RejectReason: body.RejectReason,
			AssigneeID:   actorID,
			AssigneeName: actorName,
		}); err == nil {
			updated++
			if targetStatus == RequestStatusApproved && item != nil {
				// FBZ 批准求片进入完整自动搜片流程（影巢/爱影/好好看/TG -> MP 兜底）；
				// 非 FBZ 卡片主按钮为「推给 MP」，直接走 MoviePilot 订阅队列。
				dispatchMode := autoDispatchModeMPOnly
				if s.hasOwnedFBZRequest(r.Context(), item) {
					dispatchMode = ""
				}
				if _, created, jErr := s.enqueueAutoDispatchRequest(r.Context(), *item, "admin_approve", dispatchMode, true); jErr == nil && created {
					autoEnqueued++
				}
			}
		} else if item != nil || errors.Is(err, errFBZSyncBusy) || errors.Is(err, errFBZMirror) {
			if item != nil {
				updated++
			}
			fbzFailures++
		}
	}
	if autoEnqueued > 0 {
		s.WakeAutoDispatcher()
	}
	if fbzFailures > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"status": "error", "message": fmt.Sprintf("更新 %d 条，删除 %d 条，%d 条操作需核对", updated, deleted, fbzFailures),
			"updated": updated, "deleted": deleted, "auto_enqueued": autoEnqueued,
		})
		return
	}

	msg := fmt.Sprintf("批量操作完成：更新 %d 条，删除 %d 条", updated, deleted)
	if autoEnqueued > 0 && deleted == 0 {
		msg = fmt.Sprintf("已批准 %d 条求片，已进入自动搜片/接单流程", autoEnqueued)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"message":       msg,
		"updated":       updated,
		"deleted":       deleted,
		"auto_enqueued": autoEnqueued,
		"action":        action,
	})
}

func (s *Service) deleteRequestCompat(ctx context.Context, rawID string) error {
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		s.store.memMu.Lock()
		defer s.store.memMu.Unlock()
		rec, err := s.store.resolveMemRequestLocked(rawID)
		if err != nil {
			return err
		}
		key := reqKey(rec.TMDBID, rec.Season)
		delete(s.store.memRequests, key)
		delete(s.store.memRequestByID, rec.ID)
		return nil
	}

	collectRowIDs := func(query string, args ...any) ([]int64, error) {
		rows, err := s.store.reader.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var rowID int64
			if err := rows.Scan(&rowID); err != nil {
				return nil, err
			}
			ids = append(ids, rowID)
		}
		return ids, rows.Err()
	}

	if strings.Contains(rawID, ":") {
		parts := strings.SplitN(rawID, ":", 2)
		tmdbID, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		season, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil {
			return ErrInvalidArgument
		}
		rowIDs, err := collectRowIDs(`SELECT rowid FROM media_requests WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
		if err != nil {
			return err
		}
		if len(rowIDs) == 0 {
			return ErrNotFound
		}
		for _, rowID := range rowIDs {
			if err := s.cancelManualSubscriptionLinks(ctx, MediaRequest{ID: rowID}); err != nil {
				return err
			}
		}
		s.store.writeMu.Lock()
		defer s.store.writeMu.Unlock()
		res, err := s.store.writer.ExecContext(ctx, `DELETE FROM media_requests WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
		if err != nil {
			return err
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			return ErrNotFound
		}
		_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM media_request_votes WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
		_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM request_auto_jobs WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
		_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM request_quick_approvals WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
		_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM hdhive_request_links WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
		return nil
	}
	id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil {
		return ErrInvalidArgument
	}
	rowIDs, err := collectRowIDs(`SELECT rowid FROM media_requests WHERE rowid = ? OR tmdb_id = ?`, id, id)
	if err != nil {
		return err
	}
	if len(rowIDs) == 0 {
		return ErrNotFound
	}
	for _, rowID := range rowIDs {
		if err := s.cancelManualSubscriptionLinks(ctx, MediaRequest{ID: rowID}); err != nil {
			return err
		}
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `DELETE FROM media_requests WHERE rowid = ? OR tmdb_id = ?`, id, id)
	if err != nil {
		return err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) handleAdminRequestsSearchEpisodes(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID   int64  `json:"tmdb_id"`
		Season   int    `json:"season"`
		Episodes any    `json:"episodes"`
		Title    string `json:"title"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.TMDBID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tmdb_id is required")
		return
	}

	var title string = strings.TrimSpace(body.Title)
	if title == "" && s.tmdb != nil {
		if d, err := s.tmdb.GetDetail(r.Context(), "tv", body.TMDBID); err == nil && d != nil {
			title = d.Title
		}
	}
	links, _ := s.ListHDHiveLinks(r.Context(), body.TMDBID, &body.Season)
	results := make([]map[string]any, 0, len(links))
	for _, l := range links {
		results = append(results, map[string]any{
			"title":      firstNonEmptyStr(title, l.MediaSlug),
			"tmdb_id":    l.TMDBID,
			"season":     l.Season,
			"media_url":  l.MediaURL,
			"media_slug": l.MediaSlug,
			"source":     "hdhive",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"tmdb_id": body.TMDBID,
		"season":  body.Season,
		"title":   title,
		"data":    results,
		"results": results,
		"total":   len(results),
	})
}

func (s *Service) handleAdminRequestsDownloadEpisodes(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		SeriesID   string `json:"series_id"`
		SeriesName string `json:"series_name"`
		TMDBID     int64  `json:"tmdb_id"`
		Season     int    `json:"season"`
		Episodes   any    `json:"episodes"`
		DryRun     bool   `json:"dry_run"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.TMDBID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tmdb_id is required")
		return
	}
	effectiveDryRun := s.dryRun || body.DryRun
	job, err := s.createAutoJobCompat(r.Context(), AutoRequestJob{
		DedupeKey:   fmt.Sprintf("ep:%d:s%d", body.TMDBID, body.Season),
		TMDBID:      body.TMDBID,
		Season:      body.Season,
		MediaType:   "tv",
		Title:       firstNonEmptyStr(body.SeriesName, fmt.Sprintf("TMDB-%d", body.TMDBID)),
		RequestType: "episode_download",
		Episodes:    anyToString(body.Episodes),
		Provider:    "downloader",
		Status:      ternaryStr(effectiveDryRun, "dry_run", "queued"),
		Details: map[string]any{
			"series_id": body.SeriesID,
			"dry_run":   effectiveDryRun,
		},
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": effectiveDryRun,
		"message": ternaryStr(effectiveDryRun, "dry-run: 已预览剧集下载任务，未触发真实下载", "已加入剧集下载队列"),
		"job":     job,
		"data":    job,
	})
}

func (s *Service) handleAdminRequestPoster(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	mediaType := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "media_type")))
	tmdbID, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "tmdb_id")), 10, 64)
	if err != nil || tmdbID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_tmdb_id", "invalid tmdb_id")
		return
	}
	var posterPath string
	if reqs, _, err := s.ListRequests(r.Context(), RequestFilter{Limit: maxPageLimit}); err == nil {
		for _, it := range reqs {
			if it.TMDBID == tmdbID && it.PosterPath != "" {
				posterPath = it.PosterPath
				break
			}
		}
	}
	if posterPath == "" && s.tmdb != nil {
		if d, dErr := s.tmdb.GetDetail(r.Context(), mediaType, tmdbID); dErr == nil && d != nil {
			posterPath = d.PosterPath
		}
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "success",
			"media_type":  mediaType,
			"tmdb_id":     tmdbID,
			"poster_path": posterPath,
		})
		return
	}
	// Proxy the real TMDB poster (same-origin) so clients never depend on
	// reaching image.tmdb.org themselves.
	if posterPath != "" {
		imgURL := "https://image.tmdb.org/t/p/w500" + posterPath
		if imgReq, imgErr := http.NewRequestWithContext(r.Context(), http.MethodGet, imgURL, nil); imgErr == nil {
			if resp, doErr := adminPosterClient.Do(imgReq); doErr == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					w.Header().Set("Content-Type", "image/jpeg")
					w.Header().Set("Cache-Control", "public, max-age=86400")
					w.WriteHeader(http.StatusOK)
					_, _ = io.Copy(w, io.LimitReader(resp.Body, 4<<20))
					return
				}
			}
		}
	}
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="300" height="450" viewBox="0 0 300 450"><rect width="300" height="450" fill="#1e293b"/><text x="150" y="220" text-anchor="middle" fill="#94a3b8" font-family="sans-serif" font-size="18">%s #%d</text></svg>`, mediaType, tmdbID)
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

func (s *Service) handleAdminRequestPosters(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	rawIDs := strings.TrimSpace(r.URL.Query().Get("tmdb_ids"))
	want := make(map[int64]bool)
	if rawIDs != "" {
		for _, part := range strings.Split(rawIDs, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
				want[id] = true
			}
		}
	}
	posters := make(map[string]string)
	if reqs, _, err := s.ListRequests(r.Context(), RequestFilter{Limit: maxPageLimit}); err == nil {
		for _, it := range reqs {
			if len(want) > 0 && !want[it.TMDBID] {
				continue
			}
			if it.PosterPath != "" {
				posters[strconv.FormatInt(it.TMDBID, 10)] = it.PosterPath
			}
		}
	}
	if s.tmdb != nil {
		for id := range want {
			key := strconv.FormatInt(id, 10)
			if _, ok := posters[key]; ok {
				continue
			}
			if d, err := s.tmdb.GetDetail(r.Context(), "movie", id); err == nil && d != nil && d.PosterPath != "" {
				posters[key] = d.PosterPath
			} else if d, err := s.tmdb.GetDetail(r.Context(), "tv", id); err == nil && d != nil && d.PosterPath != "" {
				posters[key] = d.PosterPath
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   posters,
	})
}

// parseRequestPathTarget accepts both frontend "/{tmdb_id}/{season}/..." and
// legacy "/{media_type}/{tmdb_id}/..." path parameter orders.
func (s *Service) parseRequestPathTarget(r *http.Request, bodyMediaType string) (mediaType string, tmdbID int64, season int, ok bool) {
	p1 := strings.TrimSpace(chi.URLParam(r, "media_type"))
	p2 := strings.TrimSpace(chi.URLParam(r, "tmdb_id"))
	if id1, err1 := strconv.ParseInt(p1, 10, 64); err1 == nil && id1 > 0 {
		if s2, err2 := strconv.Atoi(p2); err2 == nil && s2 >= 0 {
			mt := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(bodyMediaType, r.URL.Query().Get("media_type"))))
			if mt == "" && s.store != nil && s.store.hasSQL() {
				_ = s.store.reader.QueryRowContext(r.Context(),
					`SELECT LOWER(COALESCE(media_type,'')) FROM media_requests WHERE tmdb_id = ? AND season = ? LIMIT 1`,
					id1, s2,
				).Scan(&mt)
			}
			if mt != "movie" && mt != "tv" {
				if s2 > 0 {
					mt = "tv"
				} else {
					mt = "movie"
				}
			}
			return mt, id1, s2, true
		}
	}
	id2, err2 := strconv.ParseInt(p2, 10, 64)
	if err2 != nil || id2 <= 0 {
		return "", 0, 0, false
	}
	return strings.ToLower(p1), id2, parseIntQuery(r, "season", 0), true
}

func (s *Service) handleAdminRequestQuickImportFiles(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	mediaType, tmdbID, season, ok := s.parseRequestPathTarget(r, "")
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_tmdb_id", "invalid tmdb_id")
		return
	}
	links, _ := s.ListHDHiveLinks(r.Context(), tmdbID, nil)
	files := make([]map[string]any, 0, len(links))
	for _, l := range links {
		files = append(files, map[string]any{
			"name":       firstNonEmptyStr(l.MediaSlug, fmt.Sprintf("%s-%d", mediaType, tmdbID)),
			"media_url":  l.MediaURL,
			"media_slug": l.MediaSlug,
			"season":     l.Season,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"media_type": mediaType,
		"tmdb_id":    tmdbID,
		"season":     season,
		"files":      files,
		"data":       files,
		"total":      len(files),
	})
}

func (s *Service) handleAdminRequestRefreshEmby(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		MediaType string `json:"media_type"`
	}
	_ = decodeOptionalJSON(r, &body)
	mediaType, tmdbID, season, ok := s.parseRequestPathTarget(r, body.MediaType)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_tmdb_id", "invalid tmdb_id")
		return
	}
	var link *LibraryLink
	if s.emby != nil {
		if l, lErr := s.emby.LookupByTMDB(r.Context(), mediaType, tmdbID, season); lErr == nil {
			link = l
		}
	}
	inLibrary := link != nil && link.Exists
	respMsg := ternaryStr(inLibrary, "媒体库中已检测到该影片，已更新为已入库", "已刷新媒体库检测，暂未发现入库条目")
	if s.store != nil && s.store.hasSQL() {
		reqObj, found := s.findRequestByTMDBSeason(r.Context(), tmdbID, season)
		if found && reqObj != nil && reqObj.Status == RequestStatusFollowing {
			followMsg, newStatus := s.checkFollowingRequestNow(r.Context(), tmdbID, season)
			respMsg = followMsg
			inLibrary = newStatus == RequestStatusCompleted || inLibrary
		} else if inLibrary {
			if found && reqObj != nil {
				s.completeRequestInLibrary(r.Context(), *reqObj, link, "admin_refresh_emby")
				if refreshed, ok := s.findRequestByTMDBSeason(r.Context(), tmdbID, season); ok && refreshed != nil && refreshed.Status == RequestStatusFollowing {
					respMsg = "媒体库已有部分集数，但本季尚未完结，已自动转入追更中"
				}
			} else {
				nowStr := formatSQLiteTime(s.nowFn())
				s.store.writeMu.Lock()
				_, _ = s.store.writer.ExecContext(r.Context(),
					`UPDATE media_requests SET status = 2, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status IN (0, 1, 4, 7)`,
					nowStr, tmdbID, season,
				)
				s.store.writeMu.Unlock()
			}
		}
	}
	dataObj := map[string]any{
		"found":    inLibrary,
		"complete": inLibrary,
	}
	if link != nil {
		dataObj["item_id"] = link.ItemID
		dataObj["emby_url"] = link.EmbyURL
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"media_type":   mediaType,
		"tmdb_id":      tmdbID,
		"season":       season,
		"in_library":   inLibrary,
		"library_link": link,
		"data":         dataObj,
		"dry_run":      s.dryRun,
		"message":      respMsg,
	})
}

// ---------------- Admin AI Requests (13 endpoints) ----------------

func (s *Service) handleAdminAIApprovalsList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	items, err := s.listAIApprovalsCompat(r.Context(), statusFilter)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
		"total":  len(items),
	})
}

func (s *Service) handleAdminAIApprovalsCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Source     string         `json:"source"`
		EventID    int64          `json:"event_id"`
		TMDBID     int64          `json:"tmdb_id"`
		Season     int            `json:"season"`
		MediaType  string         `json:"media_type"`
		Title      string         `json:"title"`
		Message    string         `json:"message"`
		Submission map[string]any `json:"submission"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.TMDBID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tmdb_id is required")
		return
	}
	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}
	src := strings.TrimSpace(body.Source)
	if src == "" {
		src = fmt.Sprintf("ai:%d:%d:%d", body.TMDBID, body.Season, s.nowFn().UnixNano())
	}
	sub := body.Submission
	if sub == nil {
		sub = map[string]any{}
	}
	if body.MediaType != "" {
		sub["media_type"] = body.MediaType
	}
	if body.Title != "" {
		sub["title"] = body.Title
	}
	created, err := s.createAIApprovalCompat(r.Context(), AIApproval{
		Source:     src,
		EventID:    body.EventID,
		TMDBID:     body.TMDBID,
		Season:     body.Season,
		MediaType:  firstNonEmptyStr(body.MediaType, "movie"),
		Title:      body.Title,
		Status:     "pending",
		Submission: sub,
		ActorID:    actorID,
		ActorName:  actorName,
		Message:    body.Message,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   created,
		"item":   created,
	})
}

func (s *Service) handleAdminAIApprovalApprove(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid approval id")
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	_ = decodeOptionalJSON(r, &body)
	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}
	item, err := s.updateAIApprovalStatusCompat(r.Context(), id, "approved", firstNonEmptyStr(body.Message, "approved"), actorID, actorName, !s.dryRun)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "审批已通过",
		"data":    item,
		"item":    item,
	})
}

func (s *Service) handleAdminAIApprovalReject(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid approval id")
		return
	}
	var body struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	}
	_ = decodeOptionalJSON(r, &body)
	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}
	item, err := s.updateAIApprovalStatusCompat(r.Context(), id, "rejected", firstNonEmptyStr(body.Reason, body.Message, "rejected"), actorID, actorName, false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "审批已拒绝",
		"data":    item,
		"item":    item,
	})
}

func (s *Service) handleAdminAIJobGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid job id")
		return
	}
	job, err := s.getAutoJobCompat(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   job,
		"job":    job,
	})
}

func (s *Service) handleAdminAITicketState(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	tmdbID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("tmdb_id")), 10, 64)
	season := parseIntQuery(r, "season", 0)

	var req *MediaRequest
	if tmdbID > 0 {
		if items, _, err := s.ListRequests(r.Context(), RequestFilter{Limit: maxPageLimit}); err == nil {
			for i := range items {
				if items[i].TMDBID == tmdbID && items[i].Season == season {
					cp := items[i]
					req = &cp
					break
				}
			}
		}
	}
	var libLink *LibraryLink
	if tmdbID > 0 && s.emby != nil {
		mt := firstNonEmptyStr(r.URL.Query().Get("media_type"), "movie")
		if season > 0 {
			mt = "tv"
		}
		if l, err := s.emby.LookupByTMDB(r.Context(), mt, tmdbID, season); err == nil {
			libLink = l
		}
	}
	links, _ := s.ListHDHiveLinks(r.Context(), tmdbID, &season)
	jobs, _ := s.listAutoJobsCompat(r.Context(), "", 20)
	matchedJobs := make([]AutoRequestJob, 0)
	for _, j := range jobs {
		if tmdbID == 0 || (j.TMDBID == tmdbID && j.Season == season) {
			matchedJobs = append(matchedJobs, j)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"tmdb_id":      tmdbID,
			"season":       season,
			"request":      req,
			"in_library":   libLink != nil && libLink.Exists,
			"library_link": libLink,
			"hdhive_links": links,
			"jobs":         matchedJobs,
		},
	})
}

func (s *Service) handleAdminAITMDBLookup(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	q := r.URL.Query()
	query := firstNonEmptyStr(q.Get("q"), q.Get("query"), q.Get("title"))
	mediaType := firstNonEmptyStr(q.Get("media_type"), q.Get("type"), "all")
	tmdbID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("tmdb_id")), 10, 64)

	if tmdbID > 0 && s.tmdb != nil {
		mt := mediaType
		if mt == "all" || mt == "" {
			mt = "movie"
		}
		if d, err := s.tmdb.GetDetail(r.Context(), mt, tmdbID); err == nil && d != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "success",
				"data":    []TMDBSearchItem{*d},
				"items":   []TMDBSearchItem{*d},
				"results": []TMDBSearchItem{*d},
				"total":   1,
			})
			return
		}
	}
	if query == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"data":    []TMDBSearchItem{},
			"items":   []TMDBSearchItem{},
			"results": []TMDBSearchItem{},
			"total":   0,
		})
		return
	}
	if s.tmdb == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"data":    []TMDBSearchItem{},
			"items":   []TMDBSearchItem{},
			"results": []TMDBSearchItem{},
			"total":   0,
		})
		return
	}
	items, total, err := s.SearchMedia(r.Context(), query, mediaType, 1)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    items,
		"items":   items,
		"results": items,
		"total":   total,
	})
}

func (s *Service) handleAdminAIAnalyze(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID    int64  `json:"tmdb_id"`
		Season    int    `json:"season"`
		MediaType string `json:"media_type"`
		Title     string `json:"title"`
		Query     string `json:"query"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	q := firstNonEmptyStr(body.Title, body.Query, fmt.Sprintf("tmdb:%d", body.TMDBID))
	var recs []AIAssistRecommendation
	if resp, err := s.AIAssist(r.Context(), AIAssistRequest{Query: q, MediaType: body.MediaType, Limit: 5}); err == nil && resp != nil {
		recs = resp.Recommendations
	}
	if recs == nil {
		recs = []AIAssistRecommendation{}
	}
	inLib := false
	if body.TMDBID > 0 && s.emby != nil {
		if l, err := s.emby.LookupByTMDB(r.Context(), firstNonEmptyStr(body.MediaType, "movie"), body.TMDBID, body.Season); err == nil && l != nil {
			inLib = l.Exists
		}
	}
	action := "search_sources"
	if inLib {
		action = "mark_completed"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"tmdb_id":            body.TMDBID,
			"season":             body.Season,
			"media_type":         firstNonEmptyStr(body.MediaType, "movie"),
			"title":              body.Title,
			"in_library":         inLib,
			"recommended_action": action,
			"read_only":          true,
			"recommendations":    recs,
			"summary":            fmt.Sprintf("AI 只读分析完成（in_library=%v，建议动作=%s）", inLib, action),
		},
	})
}

func (s *Service) handleAdminAIFixApply(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID    int64  `json:"tmdb_id"`
		Season    int    `json:"season"`
		NewStatus any    `json:"status"`
		Title     string `json:"title"`
		DryRun    bool   `json:"dry_run"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.TMDBID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tmdb_id is required")
		return
	}
	effectiveDryRun := s.dryRun || body.DryRun
	var updated *MediaRequest
	if !effectiveDryRun && body.NewStatus != nil {
		if u, err := s.UpdateRequestStatus(r.Context(), fmt.Sprintf("%d:%d", body.TMDBID, body.Season), UpdateRequestStatusInput{
			Status: body.NewStatus,
		}); err == nil {
			updated = u
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": effectiveDryRun,
		"applied": !effectiveDryRun,
		"item":    updated,
		"message": ternaryStr(effectiveDryRun, "dry-run: AI 修复预览完成", "AI 修复已应用"),
	})
}

func (s *Service) handleAdminAIHDHiveSearch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID    int64  `json:"tmdb_id"`
		Season    int    `json:"season"`
		MediaType string `json:"media_type"`
		Title     string `json:"title"`
		Keyword   string `json:"keyword"`
		Episodes  []int  `json:"episodes"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if s.resourceRouter != nil {
		out := s.resourceRouter.Search(r.Context(), resources.Query{
			TMDBID: int(body.TMDBID), Title: firstNonEmptyStr(body.Title, body.Keyword), MediaType: body.MediaType,
			Season: body.Season, Episodes: body.Episodes, Limit: 20,
		})
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"items": out.Items},
			"results": out.Items, "total": len(out.Items), "matched_provider": out.MatchedProvider,
			"fallback_used": out.FallbackUsed, "fallback_reason": out.FallbackReason,
			"attempted_providers": out.AttemptedProviders, "hdhive": out.HDHiveRows,
		})
		return
	}
	var seasonPtr *int
	if body.Season > 0 {
		seasonPtr = &body.Season
	}
	links, err := s.ListHDHiveLinks(r.Context(), body.TMDBID, seasonPtr)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if links == nil {
		links = []HDHiveRequestLink{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    links,
		"results": links,
		"total":   len(links),
	})
}

func (s *Service) handleAdminAIOneClickPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID    int64  `json:"tmdb_id"`
		Season    int    `json:"season"`
		MediaType string `json:"media_type"`
		Title     string `json:"title"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	links, _ := s.ListHDHiveLinks(r.Context(), body.TMDBID, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"tmdb_id":    body.TMDBID,
			"season":     body.Season,
			"media_type": firstNonEmptyStr(body.MediaType, "movie"),
			"title":      body.Title,
			"ready":      body.TMDBID > 0,
			"dry_run":    true,
			"candidates": links,
			"steps":      []string{"check_emby", "match_hdhive", "queue_transfer"},
		},
	})
}

func (s *Service) handleAdminAIOneClickExecute(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID             int64  `json:"tmdb_id"`
		Season             int    `json:"season"`
		MediaType          string `json:"media_type"`
		Title              string `json:"title"`
		DryRun             bool   `json:"dry_run"`
		Slug               string `json:"slug"`
		HDHiveSlug         string `json:"hdhive_slug"`
		MarkRequestPending bool   `json:"mark_request_pending"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	slug := firstNonEmptyStr(body.Slug, body.HDHiveSlug)
	if strings.HasPrefix(slug, "aiying:") {
		s.sendAiyingRequestResource(w, r, slug, body.DryRun, body.TMDBID, body.Season, body.MarkRequestPending)
		return
	}
	if body.TMDBID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tmdb_id is required")
		return
	}
	effectiveDryRun := s.dryRun || body.DryRun
	job, err := s.createAutoJobCompat(r.Context(), AutoRequestJob{
		DedupeKey:   fmt.Sprintf("oneclick:%d:%d", body.TMDBID, body.Season),
		TMDBID:      body.TMDBID,
		Season:      body.Season,
		MediaType:   firstNonEmptyStr(body.MediaType, "movie"),
		Title:       firstNonEmptyStr(body.Title, fmt.Sprintf("TMDB-%d", body.TMDBID)),
		RequestType: "one_click",
		Provider:    "ai_one_click",
		Status:      ternaryStr(effectiveDryRun, "dry_run", "queued"),
		Details:     map[string]any{"dry_run": effectiveDryRun},
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": effectiveDryRun,
		"job_id":  job.ID,
		"job":     job,
		"data":    job,
		"message": ternaryStr(effectiveDryRun, "dry-run: 一键执行已模拟入队", "一键执行任务已入队"),
	})
}

func (s *Service) handleAdminAITransferPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TMDBID    int64  `json:"tmdb_id"`
		Season    int    `json:"season"`
		MediaType string `json:"media_type"`
		MediaURL  string `json:"media_url"`
		Title     string `json:"title"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"tmdb_id":     body.TMDBID,
			"season":      body.Season,
			"media_type":  firstNonEmptyStr(body.MediaType, "movie"),
			"media_url":   body.MediaURL,
			"title":       body.Title,
			"dry_run":     true,
			"can_execute": body.TMDBID > 0,
			"target_dir":  ternaryStr(body.MediaType == "tv", "/115/TV", "/115/Movies"),
		},
	})
}

// ---------------- Admin Auto Requests (5 endpoints) ----------------

func (s *Service) handleAdminAutoJobsList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	limit := parseIntQuery(r, "limit", 50)
	jobs, err := s.listAutoJobsCompat(r.Context(), statusFilter, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   jobs,
		"jobs":   jobs,
		"items":  jobs,
		"total":  len(jobs),
	})
}

// autoCapabilities reports readiness of the auto-order backends. HDHive
// credentials are owned by CMS, so the provider checks the CMS RE0 account
// snapshot rather than local OAuth rows.
func (s *Service) autoCapabilities(ctx context.Context) map[string]bool {
	out := map[string]bool{"moviepilot": false, "hdhive": false, "aiying": false, "hhkan": false, "tg_monitor": false}
	if p, ok := s.autoStatus.(AutoCapabilityProvider); ok && p != nil {
		for k, v := range p.AutoCapabilities(ctx) {
			out[k] = v
		}
	}
	return out
}

func (s *Service) handleAdminAutoSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	settings, err := s.getAutoSettingsCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"data":         settings,
		"capabilities": s.autoCapabilities(r.Context()),
	})
}

func (s *Service) handleAdminAutoSettingsSave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var payload map[string]any
	if err := decodeRequiredJSON(r, &payload); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if anyToBool(payload["auto_approve"], false) {
		if _, hasEnabled := payload["enabled"]; !hasEnabled {
			payload["enabled"] = true
		}
	}
	saved, err := s.saveAutoSettingsCompat(r.Context(), payload)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	enqueued := 0
	if anyToBool(saved["enabled"], false) && anyToBool(saved["auto_approve"], false) {
		enqueued = s.sweepPendingForAutoApprove(r.Context(), saved)
	}
	msg := "自动求片配置已保存"
	if enqueued > 0 {
		msg = fmt.Sprintf("自动审批已开启，已自动将 %d 条待审批工单加入自动接单队列", enqueued)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"message":      msg,
		"enqueued":     enqueued,
		"data":         saved,
		"capabilities": s.autoCapabilities(r.Context()),
	})
}

func (s *Service) handleAdminAutoStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Enabled *bool            `json:"enabled"`
		Items   []AutoStatusItem `json:"items"`
	}
	_ = decodeOptionalJSON(r, &body)
	settings, err := s.getAutoSettingsCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if body.Enabled != nil {
		settings["enabled"] = *body.Enabled
		settings, err = s.saveAutoSettingsCompat(r.Context(), settings)
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}

	items := normalizeAutoStatusItems(body.Items)
	if len(items) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"enabled": anyToBool(settings["enabled"], false),
			"data":    map[string]any{},
		})
		return
	}

	// Built-in MP cache (5m) + HDHive 1-hour cache with serial staggered multi-item probing.
	data := s.resolveAutoStatusItems(r.Context(), items)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"enabled": anyToBool(settings["enabled"], false),
		"data":    data,
	})
}

func (s *Service) handleAdminAutoEnqueuePending(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	pending := RequestStatusPending
	reqs, _, err := s.ListRequests(r.Context(), RequestFilter{Status: &pending, Limit: maxPageLimit})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	enqueued := 0
	for _, it := range reqs {
		if _, created, jErr := s.enqueueAutoDispatchRequest(r.Context(), it, "manual_enqueue_pending", "", true); jErr == nil && created {
			enqueued++
		}
	}
	if enqueued > 0 {
		s.WakeAutoDispatcher()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"enqueued": enqueued,
		"message":  fmt.Sprintf("已将 %d 条待审批求片加入自动接单队列（优先网盘资源，无资源推 MP）", enqueued),
	})
}

// ---------------- Persistence helpers for AI approvals & Auto jobs/settings ----------------

func (s *Service) listAIApprovalsCompat(ctx context.Context, statusFilter string) ([]AIApproval, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		out := make([]AIApproval, 0, len(cs.approvals))
		for _, a := range cs.approvals {
			if statusFilter != "" && !strings.EqualFold(a.Status, statusFilter) {
				continue
			}
			out = append(out, *a)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
		return out, nil
	}
	q := `SELECT id, source, event_id, tmdb_id, season, status, submission, COALESCE(actor_id,''), COALESCE(actor_name,''), COALESCE(message,''), transfer_started, COALESCE(created_at,''), COALESCE(updated_at,'') FROM request_quick_approvals`
	var args []any
	if statusFilter != "" {
		q += ` WHERE status = ?`
		args = append(args, statusFilter)
	}
	q += ` ORDER BY id DESC LIMIT 200`
	rows, err := s.store.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AIApproval, 0)
	for rows.Next() {
		var a AIApproval
		var subRaw string
		var ts int
		if err := rows.Scan(&a.ID, &a.Source, &a.EventID, &a.TMDBID, &a.Season, &a.Status, &subRaw, &a.ActorID, &a.ActorName, &a.Message, &ts, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.TransferStarted = ts != 0
		a.Submission = map[string]any{}
		_ = json.Unmarshal([]byte(subRaw), &a.Submission)
		a.MediaType = firstNonEmptyStr(anyToString(a.Submission["media_type"]), "movie")
		a.Title = anyToString(a.Submission["title"])
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) createAIApprovalCompat(ctx context.Context, a AIApproval) (*AIApproval, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	a.CreatedAt = nowStr
	a.UpdatedAt = nowStr
	if a.Status == "" {
		a.Status = "pending"
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		cs.approvalNextID++
		a.ID = cs.approvalNextID
		cp := a
		cs.approvals[a.ID] = &cp
		return &cp, nil
	}
	subBytes, _ := json.Marshal(a.Submission)
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO request_quick_approvals (source, event_id, tmdb_id, season, status, submission, actor_id, actor_name, message, transfer_started, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		a.Source, a.EventID, a.TMDBID, a.Season, a.Status, string(subBytes), a.ActorID, a.ActorName, a.Message, nowStr, nowStr)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	a.ID = id
	return &a, nil
}

func (s *Service) updateAIApprovalStatusCompat(ctx context.Context, id int64, status, msg, actorID, actorName string, transferStarted bool) (*AIApproval, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		a, ok := cs.approvals[id]
		if !ok {
			return nil, ErrNotFound
		}
		a.Status = status
		a.Message = msg
		a.ActorID = actorID
		a.ActorName = actorName
		a.TransferStarted = transferStarted
		a.UpdatedAt = nowStr
		cp := *a
		return &cp, nil
	}
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx, `
		UPDATE request_quick_approvals
		SET status = ?, message = ?, actor_id = ?, actor_name = ?, transfer_started = ?, updated_at = ?
		WHERE id = ?`, status, msg, actorID, actorName, boolToIntCompat(transferStarted), nowStr, id)
	s.store.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return nil, ErrNotFound
	}
	items, err := s.listAIApprovalsCompat(ctx, "")
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].ID == id {
			cp := items[i]
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *Service) createAutoJobCompat(ctx context.Context, j AutoRequestJob) (*AutoRequestJob, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	j.CreatedAt = nowStr
	j.UpdatedAt = nowStr
	if j.Status == "" {
		j.Status = "queued"
	}
	if j.Details == nil {
		j.Details = map[string]any{}
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		cs.autoJobNextID++
		j.ID = cs.autoJobNextID
		cp := j
		cs.autoJobs[j.ID] = &cp
		return &cp, nil
	}
	detBytes, _ := json.Marshal(j.Details)
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO request_auto_jobs (dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes, provider, status, selected_slug, selected_title, selected_score, attempts, details, error_message, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.DedupeKey, j.TMDBID, j.Season, j.MediaType, j.Title, j.Year, j.RequestType, j.Episodes, j.Provider, j.Status, j.SelectedSlug, j.SelectedTitle, j.SelectedScore, j.Attempts, string(detBytes), j.ErrorMessage, nowStr, nowStr)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	j.ID = id
	return &j, nil
}

func (s *Service) getAutoJobCompat(ctx context.Context, id int64) (*AutoRequestJob, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		j, ok := cs.autoJobs[id]
		if !ok {
			return nil, ErrNotFound
		}
		cp := *j
		return &cp, nil
	}
	var j AutoRequestJob
	var detRaw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes, provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts, details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM request_auto_jobs WHERE id = ?`, id).
		Scan(&j.ID, &j.DedupeKey, &j.TMDBID, &j.Season, &j.MediaType, &j.Title, &j.Year, &j.RequestType, &j.Episodes, &j.Provider, &j.Status, &j.SelectedSlug, &j.SelectedTitle, &j.SelectedScore, &j.Attempts, &detRaw, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.Details = map[string]any{}
	_ = json.Unmarshal([]byte(detRaw), &j.Details)
	return &j, nil
}

func (s *Service) listAutoJobsCompat(ctx context.Context, statusFilter string, limit int) ([]AutoRequestJob, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		out := make([]AutoRequestJob, 0, len(cs.autoJobs))
		for _, j := range cs.autoJobs {
			if statusFilter != "" && !strings.EqualFold(j.Status, statusFilter) {
				continue
			}
			out = append(out, *j)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}
	q := `SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes, provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts, details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'') FROM request_auto_jobs`
	var args []any
	if statusFilter != "" {
		q += ` WHERE status = ?`
		args = append(args, statusFilter)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.store.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AutoRequestJob, 0)
	for rows.Next() {
		var j AutoRequestJob
		var detRaw string
		if err := rows.Scan(&j.ID, &j.DedupeKey, &j.TMDBID, &j.Season, &j.MediaType, &j.Title, &j.Year, &j.RequestType, &j.Episodes, &j.Provider, &j.Status, &j.SelectedSlug, &j.SelectedTitle, &j.SelectedScore, &j.Attempts, &detRaw, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		j.Details = map[string]any{}
		_ = json.Unmarshal([]byte(detRaw), &j.Details)
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Service) getAutoSettingsCompat(ctx context.Context) (map[string]any, error) {
	defaults := map[string]any{
		"enabled":              false,
		"interval_minutes":     30,
		"max_attempts":         3,
		"auto_approve":         false,
		"notify_admin":         true,
		"preferred_resolution": "1080p",
	}
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		var stored map[string]any
		if ok, err := s.getKVJSON(ctx, "request_auto_settings", &stored); err == nil && ok {
			for k, v := range stored {
				defaults[k] = v
			}
		}
		return defaults, nil
	}
	var enabled int
	var cfgRaw string
	err := s.store.reader.QueryRowContext(ctx, `SELECT enabled, config FROM request_auto_settings WHERE id = 1`).Scan(&enabled, &cfgRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return defaults, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(cfgRaw), &cfg); err == nil {
		for k, v := range cfg {
			defaults[k] = v
		}
	}
	defaults["enabled"] = enabled != 0
	return defaults, nil
}

func (s *Service) saveAutoSettingsCompat(ctx context.Context, payload map[string]any) (map[string]any, error) {
	cur, err := s.getAutoSettingsCompat(ctx)
	if err != nil {
		return nil, err
	}
	for k, v := range payload {
		cur[k] = v
	}
	if !s.store.hasSQL() {
		if err := s.setKVJSON(ctx, "request_auto_settings", cur); err != nil {
			return nil, err
		}
		return cur, nil
	}
	nowStr := formatSQLiteTime(s.nowFn())
	enabled := boolToIntCompat(anyToBool(cur["enabled"], false))
	cfgBytes, _ := json.Marshal(cur)
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO request_auto_settings (id, enabled, config, updated_at)
		VALUES (1, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled, config = excluded.config, updated_at = excluded.updated_at`,
		enabled, string(cfgBytes), nowStr)
	if err != nil {
		return nil, err
	}
	return cur, nil
}

func boolToIntCompat(b bool) int {
	if b {
		return 1
	}
	return 0
}

// parseSLALimit parses the optional sla_limit query parameter (hours) used by
// request-overdue settings. Invalid/non-positive values fall back to the default 24h.
func parseSLALimit(raw string) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return 0
	}
	if v > 24*30 {
		v = 24 * 30
	}
	return v
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
