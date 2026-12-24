package community

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// mountRequestsQuickCompatRoutes registers the five per-request admin routes
// that the legacy media_request module owned (round-1 review left-overs):
//
//	GET  /api/manage/requests/{tmdb_id}/{season}/events
//	GET  /api/manage/requests/{tmdb_id}/{season}/quick-approval-status
//	POST /api/manage/requests/{tmdb_id}/{season}/quick-import-approve
//	POST /api/manage/requests/{tmdb_id}/{season}/auto-retry
//	POST /api/manage/requests/{tmdb_id}/{season}/auto-cancel
//
// They are implemented in legacy-contract-compatible degraded form: the Go
// community store has no media_request_events table and no 115 transfer
// worker, so the timeline is synthesized from the request record itself,
// approval status is read from request_quick_approvals (written by the AI
// approval flow), and retry/cancel operate on request_auto_jobs records.
// quick-import-approve returns an explicit "not enabled" error instead of
// pretending a transfer happened (see handleAdminQuickImportApprove).
func (s *Service) mountRequestsQuickCompatRoutes(r chi.Router) {
	r.Get("/api/manage/requests/{tmdb_id}/{season}/events", s.handleAdminRequestEvents)
	r.Get("/api/manage/requests/{tmdb_id}/{season}/quick-approval-status", s.handleAdminQuickApprovalStatus)
	r.Post("/api/manage/requests/{tmdb_id}/{season}/quick-import-approve", s.handleAdminQuickImportApprove)
	r.Post("/api/manage/requests/{tmdb_id}/{season}/auto-retry", s.handleAdminRequestAutoRetry)
	r.Post("/api/manage/requests/{tmdb_id}/{season}/auto-cancel", s.handleAdminRequestAutoCancel)
}

func parseRequestPathKey(r *http.Request) (int64, int, bool) {
	tmdbID, err1 := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "tmdb_id")), 10, 64)
	season, err2 := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "season")))
	if err1 != nil || err2 != nil || tmdbID <= 0 {
		return 0, 0, false
	}
	if season < 0 {
		season = 0
	}
	return tmdbID, season, true
}

// findRequestByTMDBSeason returns the single request matching tmdb_id+season.
func (s *Service) findRequestByTMDBSeason(ctx context.Context, tmdbID int64, season int) (*MediaRequest, bool) {
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, false
	}
	if !s.store.hasSQL() {
		s.store.memMu.RLock()
		defer s.store.memMu.RUnlock()
		for i := range s.store.memRequests {
			rec := s.store.memRequests[i]
			if rec.TMDBID == tmdbID && rec.Season == season {
				cp := *rec
				return &cp, true
			}
		}
		return nil, false
	}
	var r MediaRequest
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT rowid, tmdb_id, COALESCE(media_type,''), COALESCE(title,''), COALESCE(year,''),
		       COALESCE(poster_path,''), COALESCE(overview,''), COALESCE(status,0), COALESCE(season,0),
		       COALESCE(episodes,''), COALESCE(request_type,'new'), COALESCE(series_id,''),
		       COALESCE(reject_reason,''), COALESCE(vote_count,0), COALESCE(requested_by,''),
		       COALESCE(requested_by_name,''), COALESCE(assignee_id,''), COALESCE(assignee_name,''),
		       COALESCE(created_at,''), COALESCE(updated_at,''),
		       COALESCE(accepted_at,''), COALESCE(sla_due_at,''), COALESCE(sla_reminded_at,'')
		FROM media_requests WHERE tmdb_id = ? AND season = ? LIMIT 1`, tmdbID, season).Scan(
		&r.ID, &r.TMDBID, &r.MediaType, &r.Title, &r.Year, &r.PosterPath, &r.Overview,
		&r.Status, &r.Season, &r.Episodes, &r.RequestType, &r.SeriesID, &r.RejectReason,
		&r.VoteCount, &r.RequestedBy, &r.RequestedByName, &r.AssigneeID, &r.AssigneeName,
		&r.CreatedAt, &r.UpdatedAt, &r.AcceptedAt, &r.SLADueAt, &r.SLARemindedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, false
		}
		return nil, false
	}
	return &r, true
}

// mediaServerDisplayName returns the active media server's display name
// ("FBZ", "Jellyfin", or "Emby") based on persisted settings, startup style,
// or config file fallback.
func (s *Service) mediaServerDisplayName(ctx context.Context) string {
	style := ""
	if s != nil && s.store != nil && s.store.hasSQL() {
		var raw string
		if err := s.store.reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = 'legacy_settings_v1'`).Scan(&raw); err == nil && strings.TrimSpace(raw) != "" {
			var m map[string]any
			if json.Unmarshal([]byte(raw), &m) == nil && m != nil {
				if v := strings.ToLower(strings.TrimSpace(anyToString(m["server_type"]))); v != "" {
					style = v
				} else if v := strings.ToLower(strings.TrimSpace(anyToString(m["emby_link_style"]))); v != "" {
					style = v
				}
			}
		}
	}
	if style == "" && s != nil {
		style = strings.ToLower(strings.TrimSpace(s.botMediaStyle))
	}
	if style == "" && s != nil {
		cfgFile := s.loadConfigFileMap()
		if v := strings.ToLower(strings.TrimSpace(anyToString(cfgFile["server_type"]))); v != "" {
			style = v
		} else if v := strings.ToLower(strings.TrimSpace(anyToString(cfgFile["emby_link_style"]))); v != "" {
			style = v
		} else if strings.TrimSpace(anyToString(cfgFile["fbz_host"])) != "" {
			style = "fbz"
		}
	}
	switch style {
	case "fbz", "fzb":
		return "FBZ"
	case "jellyfin":
		return "Jellyfin"
	default:
		return "Emby"
	}
}

type quickTimelineEvent struct {
	ID         int64          `json:"id"`
	EventType  string         `json:"event_type"`
	EventLabel string         `json:"event_label"`
	Message    string         `json:"message"`
	ActorName  string         `json:"actor_name"`
	Source     string         `json:"source"`
	CreatedAt  string         `json:"created_at"`
	Details    map[string]any `json:"details"`
}

// handleAdminRequestEvents serves the ticket timeline modal. When durable
// media_request_events rows exist (legacy request_event_service), they are
// returned newest first with their localized labels; otherwise the timeline is
// synthesized from the request record (submission, status transitions, SLA
// breach) so legacy tickets without event history keep rendering.
func (s *Service) handleAdminRequestEvents(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	tmdbID, season, ok := parseRequestPathKey(r)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的工单标识")
		return
	}
	req, found := s.findRequestByTMDBSeason(r.Context(), tmdbID, season)
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "request_not_found", "工单不存在")
		return
	}

	if durable, err := s.GetRequestEvents(r.Context(), tmdbID, season, 200); err == nil && len(durable) > 0 {
		events := make([]quickTimelineEvent, 0, len(durable))
		for _, ev := range durable {
			details := ev.Details
			if details == nil {
				details = map[string]any{}
			}
			events = append(events, quickTimelineEvent{
				ID:         ev.ID,
				EventType:  ev.EventType,
				EventLabel: RequestEventLabel(ev.EventType),
				Message:    ev.Message,
				ActorName:  firstNonEmptyStr(ev.ActorName, "系统"),
				Source:     ev.Source,
				CreatedAt:  ev.CreatedAt,
				Details:    details,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"data":   events,
			"events": events,
			"total":  len(events),
		})
		return
	}

	events := make([]quickTimelineEvent, 0, 6)
	add := func(eventType, label, message, actorName, createdAt string) {
		events = append(events, quickTimelineEvent{
			ID:         int64(len(events) + 1),
			EventType:  eventType,
			EventLabel: label,
			Message:    message,
			ActorName:  actorName,
			Source:     "mediahub-go",
			CreatedAt:  createdAt,
			Details:    map[string]any{},
		})
	}

	isUpdate := strings.EqualFold(req.RequestType, "update")
	submitType := "submitted"
	if isUpdate {
		submitType = "update_submitted"
	}
	add(submitType, "提交工单", req.Title, firstNonEmptyStr(req.RequestedByName, req.RequestedBy), req.CreatedAt)

	serverName := s.mediaServerDisplayName(r.Context())
	switch req.Status {
	case RequestStatusApproved:
		add("approve", "审核通过", firstNonEmptyStr(req.AssigneeName, "管理员")+" 已接单", firstNonEmptyStr(req.AssigneeName, "管理员"), firstNonEmptyStr(req.AcceptedAt, req.UpdatedAt))
	case RequestStatusCompleted:
		add("finish", "已入库", "媒体已入库", "系统", firstNonEmptyStr(req.UpdatedAt, req.AcceptedAt))
	case RequestStatusRejected:
		add("reject", "已拒绝", firstNonEmptyStr(req.RejectReason, "未填写原因"), firstNonEmptyStr(req.AssigneeName, "管理员"), firstNonEmptyStr(req.UpdatedAt, req.AcceptedAt))
	case 4:
		add("manual", "人工处理", "工单转人工处理", "系统", firstNonEmptyStr(req.UpdatedAt, req.AcceptedAt))
	case 7:
		add("download_started", "审核转存完成", "已转存，等待 "+serverName+" 入库", "系统", firstNonEmptyStr(req.UpdatedAt, req.AcceptedAt))
	case RequestStatusFollowing:
		add("follow", "连载追更中", serverName+" 已有部分集数，持续追踪新集入库", "系统", firstNonEmptyStr(req.UpdatedAt, req.AcceptedAt))
	}

	// SLA breach marker (same clock basis as the list/count overdue logic).
	if req.Status == RequestStatusPending || req.Status == RequestStatusApproved || req.Status == 4 || req.Status == 7 {
		slaHours := 24
		created := s.parseSQLiteTimeOrZero(req.CreatedAt)
		due := created.Add(time.Duration(slaHours) * time.Hour)
		if parsed := s.parseSQLiteTimeOrZero(req.SLADueAt); !parsed.IsZero() {
			due = parsed
		}
		if !created.IsZero() && due.Before(s.nowFn().UTC()) {
			add("sla_overdue", "SLA 超时", "工单超过 SLA 时限仍未完成", "系统", formatSQLiteTime(s.nowFn().UTC()))
		}
	}

	// Newest first: reverse the construction order (events built oldest->newest).
	for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
		events[i], events[j] = events[j], events[i]
	}
	for i := range events {
		events[i].ID = int64(i + 1)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   events,
		"events": events,
		"total":  len(events),
	})
}

// mapQuickApprovalStatus converts request_quick_approvals statuses (written by
// the AI approval flow: pending/approved/rejected/...) onto the status set the
// requests_admin.html polling loop understands.
func mapQuickApprovalStatus(st string) string {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "pending", "queued":
		return "queued"
	case "approved":
		return "processing"
	case "rejected", "failed":
		return "failed"
	case "processing", "waiting_library", "completed", "uncertain", "conflict":
		return strings.ToLower(strings.TrimSpace(st))
	default:
		return "processing"
	}
}

type quickApprovalRecord struct {
	ID              int64
	EventID         int64
	Status          string
	Message         string
	TransferStarted bool
	CreatedAt       string
	UpdatedAt       string
}

func (s *Service) findQuickApprovalRecord(ctx context.Context, eventID int64, tmdbID int64, season int) (quickApprovalRecord, bool) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return quickApprovalRecord{}, false
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		var best quickApprovalRecord
		found := false
		for id, a := range cs.approvals {
			match := (eventID > 0 && a.EventID == eventID) || (eventID <= 0 && a.TMDBID == tmdbID && a.Season == season)
			if !match {
				continue
			}
			if !found || id > best.ID {
				best = quickApprovalRecord{ID: id, EventID: a.EventID, Status: a.Status, Message: a.Message, TransferStarted: a.TransferStarted, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
				found = true
			}
		}
		return best, found
	}
	q := `SELECT id, event_id, status, COALESCE(message,''), transfer_started, COALESCE(created_at,''), COALESCE(updated_at,'') FROM request_quick_approvals WHERE `
	var args []any
	if eventID > 0 {
		q += `event_id = ? ORDER BY id DESC LIMIT 1`
		args = append(args, eventID)
	} else {
		q += `tmdb_id = ? AND season = ? ORDER BY id DESC LIMIT 1`
		args = append(args, tmdbID, season)
	}
	var rec quickApprovalRecord
	var ts int
	err := s.store.reader.QueryRowContext(ctx, q, args...).Scan(&rec.ID, &rec.EventID, &rec.Status, &rec.Message, &ts, &rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		return quickApprovalRecord{}, false
	}
	rec.TransferStarted = ts != 0
	return rec, true
}

// handleAdminQuickApprovalStatus serves the approval polling loop
// (monitorQuickApproval). It returns the full request_quick_approvals row
// (id/status/message/transfer_started/timestamps) the frontend button states
// and terminal-status set are built from. Unknown event ids degrade to a
// terminal "failed" state with an honest message so the frontend stops polling
// instead of reporting a transient error.
func (s *Service) handleAdminQuickApprovalStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	tmdbID, season, ok := parseRequestPathKey(r)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的工单标识")
		return
	}
	eventID := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("event_id")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
			eventID = parsed
		}
	}
	rec, found := s.findQuickApprovalRecord(r.Context(), eventID, tmdbID, season)
	if !found {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"quick_approval": map[string]any{
				"status":           "failed",
				"message":          "未找到审核记录（该工单尚未经过快速审核转存流程）",
				"transfer_started": false,
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"quick_approval": map[string]any{
			"id":               rec.ID,
			"status":           mapQuickApprovalStatus(rec.Status),
			"message":          firstNonEmptyStr(rec.Message, "审核状态已同步"),
			"transfer_started": rec.TransferStarted,
			"created_at":       rec.CreatedAt,
			"updated_at":       rec.UpdatedAt,
		},
	})
}

// handleAdminQuickImportApprove is the manual "审核并转存" action (legacy
// overlay/admin_quick_approval.py approve_route). It performs the atomic
// multi-season reservation (ApproveQuickImport) and queues the 115 transfer
// for the background executor; the frontend then polls quick-approval-status.
// Validation failures map to HTTP 409 with the legacy message (the frontend
// surfaces result.message as a toast); unknown tickets stay 404.
func (s *Service) handleAdminQuickImportApprove(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	tmdbID, season, ok := parseRequestPathKey(r)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的工单标识")
		return
	}
	var body struct {
		EventID int64 `json:"event_id"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.EventID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "event_id 必须大于 0")
		return
	}
	if _, found := s.findRequestByTMDBSeason(r.Context(), tmdbID, season); !found {
		writeErrorJSON(w, http.StatusNotFound, "request_not_found", "工单不存在")
		return
	}
	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}
	result, err := s.ApproveQuickImport(r.Context(), tmdbID, season, body.EventID, actorID, actorName)
	if err != nil {
		switch {
		case errors.Is(err, ErrQuickApprovalConflict):
			writeErrorJSON(w, http.StatusConflict, "quick_import_conflict",
				strings.TrimPrefix(err.Error(), ErrQuickApprovalConflict.Error()+": "))
		case errors.Is(err, ErrInvalidArgument):
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument",
				strings.TrimPrefix(err.Error(), ErrInvalidArgument.Error()+": "))
		default:
			writeErrorJSON(w, http.StatusInternalServerError, "quick_import_error", err.Error())
		}
		return
	}
	// Kick the executor so a queued approval starts without waiting for the
	// next tick (legacy approve_route calls start() after approve()).
	s.StartQuickImportWorker()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "success",
		"approval_status": result.Status,
		"job_id":          result.JobID,
		"created":         result.Created,
		"message":         result.Message,
	})
}

func (s *Service) findLatestAutoJob(ctx context.Context, tmdbID int64, season int) (AutoRequestJob, bool) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return AutoRequestJob{}, false
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		var best AutoRequestJob
		found := false
		for id, j := range cs.autoJobs {
			if j.TMDBID == tmdbID && j.Season == season && (!found || id > best.ID) {
				best = *j
				found = true
			}
		}
		return best, found
	}
	q := `SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes, provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts, details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'') FROM request_auto_jobs WHERE tmdb_id = ? AND season = ? ORDER BY id DESC LIMIT 1`
	var j AutoRequestJob
	var subRaw string
	err := s.store.reader.QueryRowContext(ctx, q, tmdbID, season).Scan(
		&j.ID, &j.DedupeKey, &j.TMDBID, &j.Season, &j.MediaType, &j.Title, &j.Year, &j.RequestType,
		&j.Episodes, &j.Provider, &j.Status, &j.SelectedSlug, &j.SelectedTitle, &j.SelectedScore,
		&j.Attempts, &subRaw, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt)
	if err != nil {
		return AutoRequestJob{}, false
	}
	j.Details = map[string]any{}
	_ = json.Unmarshal([]byte(subRaw), &j.Details)
	return j, true
}

func (s *Service) setAutoJobStatusCompat(ctx context.Context, id int64, status, errorMessage string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		j, ok := cs.autoJobs[id]
		if !ok {
			return ErrNotFound
		}
		j.Status = status
		j.ErrorMessage = errorMessage
		j.UpdatedAt = nowStr
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx,
		`UPDATE request_auto_jobs SET status = ?, error_message = ?, updated_at = ? WHERE id = ?`,
		status, errorMessage, nowStr, id)
	if err != nil {
		return err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return ErrNotFound
	}
	return nil
}

// handleAdminRequestAutoRetry re-queues the auto-request job for one ticket.
// It operates on request_auto_jobs records: an existing job is re-queued, a
// missing job is created from the request record (matching the legacy
// "重新加入自动接单队列" semantics), and a missing ticket is a 404.
func (s *Service) handleAdminRequestAutoRetry(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	tmdbID, season, ok := parseRequestPathKey(r)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的工单标识")
		return
	}
	jobStatus := "queued"
	if s.dryRun {
		jobStatus = "dry_run"
	}
	if job, found := s.findLatestAutoJob(r.Context(), tmdbID, season); found {
		if strings.EqualFold(strings.TrimSpace(job.Status), "processing") {
			writeErrorJSON(w, http.StatusConflict, "auto_job_running", "该工单正在自动接单处理中，请勿重复重试")
			return
		}
		src := anyToString(job.Details["source"])
		if strings.HasPrefix(src, QuickImportSourcePrefix+":") {
			if err := s.setAutoJobStatusCompat(r.Context(), job.ID, jobStatus, ""); err != nil {
				writeDomainError(w, err)
				return
			}
			job.Status = jobStatus
			job.ErrorMessage = ""
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "success",
				"message": "已重新加入自动接单队列",
				"job":     job,
				"data":    job,
			})
			return
		}
		if req, hasReq := s.findRequestByTMDBSeason(r.Context(), tmdbID, season); hasReq {
			requeued, _, err := s.enqueueAutoDispatchRequest(r.Context(), *req, "admin_retry", "", true)
			if err != nil {
				writeDomainError(w, err)
				return
			}
			if requeued != nil && requeued.Status == "queued" {
				s.WakeAutoDispatcher()
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "success",
				"message": "已重新加入自动接单队列",
				"job":     requeued,
				"data":    requeued,
			})
			return
		}
		if err := s.setAutoJobStatusCompat(r.Context(), job.ID, jobStatus, ""); err != nil {
			writeDomainError(w, err)
			return
		}
		job.Status = jobStatus
		job.ErrorMessage = ""
		if jobStatus == "queued" {
			s.WakeAutoDispatcher()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "已重新加入自动接单队列",
			"job":     job,
			"data":    job,
		})
		return
	}
	req, found := s.findRequestByTMDBSeason(r.Context(), tmdbID, season)
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "request_not_found", "未找到该工单或自动接单任务")
		return
	}
	created, _, err := s.enqueueAutoDispatchRequest(r.Context(), *req, "admin_retry", "", true)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if created != nil && created.Status == "queued" {
		s.WakeAutoDispatcher()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已重新加入自动接单队列",
		"job":     created,
		"data":    created,
	})
}

// handleAdminRequestAutoCancel stops active auto-request jobs for one ticket.
// The frontend fires this without reading the response (openHDHiveSearch), so
// the handler stays idempotent: cancelling when nothing is active is success.
func (s *Service) handleAdminRequestAutoCancel(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	tmdbID, season, ok := parseRequestPathKey(r)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的工单标识")
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	cancelled := 0
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		for _, j := range cs.autoJobs {
			if j.TMDBID == tmdbID && j.Season == season && (j.Status == "queued" || j.Status == "running" || j.Status == "dry_run") {
				j.Status = "cancelled"
				j.ErrorMessage = "管理员已停止自动接单"
				j.UpdatedAt = formatSQLiteTime(s.nowFn())
				cancelled++
			}
		}
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		res, err := s.store.writer.ExecContext(r.Context(),
			`UPDATE request_auto_jobs SET status = 'cancelled', error_message = ?, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status IN ('queued','running','dry_run')`,
			"管理员已停止自动接单", formatSQLiteTime(s.nowFn()), tmdbID, season)
		s.store.writeMu.Unlock()
		if err != nil {
			writeDomainError(w, err)
			return
		}
		if n, affErr := res.RowsAffected(); affErr == nil {
			cancelled = int(n)
		}
	}
	message := "已停止自动接单"
	if cancelled == 0 {
		message = "当前没有进行中的自动接单任务"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"message":   message,
		"cancelled": cancelled,
	})
}

// ---------------- list annotation (legacy _mark_quick_import_rows / annotate) ----------------

// annotateQuickImportCompat enriches admin list rows with the quick-import
// state the requests-admin.js button/pill logic reads: is_quick_import,
// quick_submission_id/source/scope/episodes/seasons (latest durable
// submission per ticket), quick_approval (request_quick_approvals row by
// source) and auto_job (latest auto-dispatch job). It mirrors the legacy
// annotate() but keeps one card per ticket row (the legacy per-episode virtual
// card expansion is not ported; see the round-3 report).
func (s *Service) annotateQuickImportCompat(ctx context.Context, items []MediaRequest) {
	if len(items) == 0 {
		return
	}
	// Keep the queue aligned with ticket completion (legacy _sync_quick_approval_statuses).
	s.SyncQuickApprovalStatuses(ctx)

	ids := make([]int64, 0, len(items))
	seenID := map[int64]struct{}{}
	for _, it := range items {
		if _, ok := seenID[it.TMDBID]; ok {
			continue
		}
		seenID[it.TMDBID] = struct{}{}
		ids = append(ids, it.TMDBID)
	}

	type quickEventRow struct {
		id, tmdbID int64
		season     int
		source     string
		details    map[string]any
	}
	eventsByKey := map[string][]quickEventRow{}
	approvalsBySource := map[string]QuickApprovalView{}
	latestJobByTicket := map[string]*AutoRequestJob{}

	if s.store.hasSQL() {
		placeholders := strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, 0, len(ids))
		for _, id := range ids {
			args = append(args, id)
		}
		rows, err := s.store.reader.QueryContext(ctx, fmt.Sprintf(`
			SELECT id, tmdb_id, season, source, details FROM media_request_events
			WHERE tmdb_id IN (%s) AND event_type = 'quick_import_requested' ORDER BY id`, placeholders), args...)
		if err == nil {
			for rows.Next() {
				var ev quickEventRow
				var detailsRaw string
				if err := rows.Scan(&ev.id, &ev.tmdbID, &ev.season, &ev.source, &detailsRaw); err != nil {
					continue
				}
				ev.details = map[string]any{}
				_ = json.Unmarshal([]byte(detailsRaw), &ev.details)
				key := reqKey(ev.tmdbID, ev.season)
				eventsByKey[key] = append(eventsByKey[key], ev)
			}
			rows.Close()
		}
		if rows, err := s.store.reader.QueryContext(ctx, fmt.Sprintf(`
			SELECT id, status, COALESCE(message,''), transfer_started, COALESCE(created_at,''), COALESCE(updated_at,''), source
			FROM request_quick_approvals WHERE tmdb_id IN (%s)`, placeholders), args...); err == nil {
			for rows.Next() {
				var (
					view   QuickApprovalView
					ts     int
					source string
				)
				if err := rows.Scan(&view.ID, &view.Status, &view.Message, &ts, &view.CreatedAt, &view.UpdatedAt, &source); err != nil {
					continue
				}
				view.TransferStarted = ts != 0
				view.Status = strings.ToLower(strings.TrimSpace(view.Status))
				approvalsBySource[source] = view
			}
			rows.Close()
		}
		if rows, err := s.store.reader.QueryContext(ctx, fmt.Sprintf(`
			SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes,
			       provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts,
			       details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'')
			FROM request_auto_jobs WHERE tmdb_id IN (%s) ORDER BY id`, placeholders), args...); err == nil {
			for rows.Next() {
				var j AutoRequestJob
				var subRaw string
				if err := rows.Scan(&j.ID, &j.DedupeKey, &j.TMDBID, &j.Season, &j.MediaType, &j.Title, &j.Year,
					&j.RequestType, &j.Episodes, &j.Provider, &j.Status, &j.SelectedSlug, &j.SelectedTitle,
					&j.SelectedScore, &j.Attempts, &subRaw, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt); err != nil {
					continue
				}
				j.Details = map[string]any{}
				_ = json.Unmarshal([]byte(subRaw), &j.Details)
				key := reqKey(j.TMDBID, j.Season)
				if prev, ok := latestJobByTicket[key]; !ok || j.ID > prev.ID {
					cp := j
					latestJobByTicket[key] = &cp
				}
			}
			rows.Close()
		}
	} else {
		cs := s.compatState()
		cs.mu.RLock()
		for i := range cs.events {
			ev := &cs.events[i]
			if ev.EventType != "quick_import_requested" {
				continue
			}
			eventsByKey[reqKey(ev.TMDBID, ev.Season)] = append(eventsByKey[reqKey(ev.TMDBID, ev.Season)], quickEventRow{
				id: ev.ID, tmdbID: ev.TMDBID, season: ev.Season, source: ev.Source, details: ev.Details,
			})
		}
		for _, a := range cs.approvals {
			approvalsBySource[a.Source] = a.view()
		}
		for _, j := range cs.autoJobs {
			key := reqKey(j.TMDBID, j.Season)
			if prev, ok := latestJobByTicket[key]; !ok || j.ID > prev.ID {
				cp := *j
				latestJobByTicket[key] = &cp
			}
		}
		cs.mu.RUnlock()
	}

	for i := range items {
		key := reqKey(items[i].TMDBID, items[i].Season)
		subs := eventsByKey[key]
		if len(subs) == 0 {
			continue
		}
		latest := subs[len(subs)-1] // ordered by id asc
		items[i].IsQuickImport = true
		items[i].QuickSubmissionID = latest.id
		items[i].QuickSource = latest.source
		scope := anyToString(latest.details["scope"])
		items[i].QuickScope = scope
		if eps := anyIntSlice(latest.details["episodes"]); len(eps) > 0 {
			items[i].QuickEpisodes = eps
		}
		if seasons := anyIntSlice(latest.details["seasons"]); len(seasons) > 0 {
			items[i].QuickSeasons = seasons
		} else {
			items[i].QuickSeasons = []int{items[i].Season}
		}
		if view, ok := approvalsBySource[latest.source]; ok {
			cp := view
			items[i].QuickApproval = &cp
		}
		if job, ok := latestJobByTicket[key]; ok {
			items[i].AutoJob = job
		}
	}
}
