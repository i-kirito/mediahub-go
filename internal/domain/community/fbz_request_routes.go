package community

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/emby"
)

func (s *Service) mountFBZSyncRoutes(r chi.Router) {
	r.Route("/api/manage/requests/fbz-sync", func(r chi.Router) {
		// 工单大厅（requests_admin）子管理员可以管理 FBZ 原生求片同步；
		// 路由级权限由 auth.RequireAdminOrPermission 统一校验，这里仅做兜底。
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := s.requirePrincipal(w, r); !ok {
					return
				}
				if !s.requireAdminIfPresent(w, r) {
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/config", s.handleFBZSyncConfig)
		r.Post("/config", s.handleFBZSyncConfig)
		r.Get("/status", s.handleFBZSyncStatus)
		r.Post("/run", s.handleFBZSyncRun)
	})
}

func (s *Service) requireFBZAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.requirePrincipal(w, r)
		if !ok {
			return
		}
		if !p.IsAdmin() {
			writeErrorJSON(w, http.StatusForbidden, "forbidden", "需要管理员权限")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Service) handleFBZSyncConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.fbzConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		if err := decodeRequiredJSON(r, &cfg); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_config", "FBZ 同步配置无效")
			return
		}
		// Periodic polling is retired; requests are synchronized and auto-processed automatically via FBZ webhooks.
		cfg.Enabled = false
		cfg.AutoProcessApproved = true
		if cfg.IntervalMinutes <= 0 {
			cfg.IntervalMinutes = 2
		}
		if !cfg.valid() {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_config", "FBZ 同步配置无效")
			return
		}
		if err := s.setKVJSON(r.Context(), fbzSyncConfigKey, cfg); err != nil {
			writeDomainError(w, err)
			return
		}
		s.fbzSync.mu.Lock()
		select {
		case s.fbzSync.wake <- struct{}{}:
		default:
		}
		s.fbzSync.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfg})
}

func (s *Service) handleFBZSyncStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg, err := s.fbzConfig(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	states, err := s.readFBZRequests(ctx, "ORDER BY last_synced_at DESC, fbz_request_id LIMIT 200")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	total := len(states)
	if len(states) == 200 {
		if err := s.store.reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM fbz_request_sync_state").Scan(&total); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	history, err := s.readFBZHistory(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.fbzSync.mu.Lock()
	running, last, nextRetry := s.fbzSync.running, s.fbzSync.last, s.fbzSync.next
	s.fbzSync.mu.Unlock()
	if last.IsZero() {
		for _, run := range history {
			if run.Trigger != "admin" {
				last = run.Finished
				break
			}
		}
	}
	cfg.Enabled = false
	webhookReady := s.fbzSync.client != nil
	if configuredCheck, ok := s.fbzSync.client.(interface{ Configured() bool }); ok {
		webhookReady = configuredCheck.Configured()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config":        cfg,
		"mode":          "webhook",
		"webhook_ready": webhookReady,
		"running":       running,
		"last_run_at":   formatSQLiteTime(last),
		"next_run_at":   "",
		"next_retry_at": formatSQLiteTime(nextRetry),
		"total":         total,
		"items":         states,
		"history":       history,
	})
}

func (s *Service) handleFBZSyncRun(w http.ResponseWriter, r *http.Request) {
	var input struct {
		DryRun bool `json:"dry_run"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := decodeOptionalJSON(r, &input); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", "FBZ 同步请求格式无效")
		return
	}
	run, err := s.runFBZSync(r.Context(), input.DryRun, "manual", fbzLibraryArrival{})
	switch {
	case errors.Is(err, errFBZSyncBusy):
		writeErrorJSON(w, http.StatusConflict, "fbz_sync_busy", err.Error())
	case err != nil:
		message := run.Error
		if message == "" {
			message = "FBZ 同步未完成"
		}
		writeErrorJSON(w, http.StatusServiceUnavailable, "fbz_sync_failed", message)
	default:
		writeJSON(w, http.StatusOK, run)
	}
}

func (s *Service) annotateFBZRequests(ctx context.Context, items []MediaRequest) {
	if !s.store.hasSQL() || len(items) == 0 {
		return
	}
	keys := make([]any, 0, len(items))
	values := make([]string, 0, len(items))
	index := make(map[string]*MediaRequest, len(items))
	for i := range items {
		item := &items[i]
		keys = append(keys, item.ID)
		values = append(values, "?")
		index[reqKey(item.TMDBID, item.Season)] = item
	}
	states, err := s.readFBZRequests(ctx, "WHERE mediahub_request_id IN ("+strings.Join(values, ",")+") AND "+fbzOwnedTicket+" ORDER BY fbz_request_id", keys...)
	if err != nil {
		return
	}
	for _, st := range states {
		item := index[reqKey(st.Request.TMDBID, st.ticketSeason)]
		if item == nil || item.ID != st.MediaHubRequestID || item.MediaType != st.Request.MediaType {
			continue
		}
		if item.RequestedBy == "" {
			item.RequestedBy = item.RequestedByName
		}
		badge := FBZRequestBadge{ID: st.FBZRequestID, Status: st.FBZStatus,
			LocalStatus: st.LocalStatus, Seasons: st.Request.SeasonNumbers, AdminIntent: st.AdminIntent}
		if st.AdminIntent == "rejected" {
			badge.RejectReason = st.Request.RejectReason
		}
		item.FBZRequests = append(item.FBZRequests, badge)
	}
}

func (s *Service) hasOwnedFBZRequest(ctx context.Context, item *MediaRequest) bool {
	if item == nil || !s.store.hasSQL() || item.TMDBID <= 0 {
		return false
	}
	states, err := s.readFBZRequests(ctx, "WHERE tmdb_id=? AND ticket_season=? AND "+fbzOwnedTicket, item.TMDBID, item.Season)
	return err == nil && len(states) > 0
}

var errFBZMirror = errors.New("FBZ 工单回写未完全更新")

func (s *Service) adminUpdateRequestStatus(ctx context.Context, rawID string, input UpdateRequestStatusInput) (*MediaRequest, error) {
	status, _ := parseRequestStatus(input.Status)
	if s.fbzSync.client == nil || !s.store.hasSQL() ||
		(status != RequestStatusApproved && status != RequestStatusRejected && status != RequestStatusCompleted && status != 4) {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	var where string
	var args []any
	if tmdb, season, ok := strings.Cut(rawID, ":"); ok {
		id, idErr := strconv.ParseInt(strings.TrimSpace(tmdb), 10, 64)
		seasonNumber, seasonErr := strconv.Atoi(strings.TrimSpace(season))
		if idErr != nil || seasonErr != nil || id <= 0 || seasonNumber < 0 {
			return nil, ErrInvalidArgument
		}
		where, args = "WHERE tmdb_id=? AND ticket_season=?", []any{id, seasonNumber}
	} else {
		id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || id <= 0 {
			return nil, ErrInvalidArgument
		}
		where, args = "WHERE mediahub_request_id=?", []any{id}
	}
	where += " AND " + fbzOwnedTicket
	states, err := s.readFBZRequests(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	// Explicit admin actions (approve/reject/finish) on already-synced FBZ tickets
	// must still mirror back to FBZ even when periodic background FBZ sync is off.
	if s.fbzDryRun(ctx) {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	ctx, end, err := s.beginFBZOperationTimeout(ctx, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer end()
	states, err = s.readFBZRequests(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 || status == 4 {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	run := fbzSyncRun{Trigger: "admin", Started: s.nowFn().UTC()}
	var liveByID map[string]emby.FBZRequest
	liveLoaded := false
	for i := range states {
		st := &states[i]
		if fbzTerminalStatus(st.FBZStatus) {
			continue
		}
		if status == RequestStatusApproved && st.FBZStatus != "pending" {
			continue
		}
		if !liveLoaded {
			live, liveErr := s.fetchLiveFBZRequestStatuses(ctx)
			if liveErr != nil {
				st.LastError = fbzStatusError("核对 FBZ 工单状态", liveErr)
				run.Errors++
				if err := s.saveFBZActionError(ctx, st); err != nil {
					return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
				}
				break
			}
			liveByID = live
			liveLoaded = true
		}
		if liveReq, ok := liveByID[st.FBZRequestID]; ok {
			if fbzTerminalStatus(liveReq.Status) {
				if err := s.convergeFBZTerminalState(ctx, st, liveReq); err != nil {
					return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
				}
				if s.subscriptionRequests != nil && (liveReq.Status == "rejected" || liveReq.Status == "cancelled" || status == RequestStatusCompleted) {
					if err := s.subscriptionRequests.CancelRequestSubscription(ctx, "fbz:"+st.FBZRequestID); err != nil {
						return nil, err
					}
				}
				run.Synced++
				continue
			}
			prevRejectReason := st.Request.RejectReason
			if liveReq.TMDBID == st.Request.TMDBID && liveReq.MediaType == st.Request.MediaType {
				st.Request = liveReq
				if st.AdminIntent == "rejected" && st.Request.RejectReason == "" {
					st.Request.RejectReason = prevRejectReason
				}
			}
			st.FBZStatus = liveReq.Status
			st.LastSyncedAt = formatSQLiteTime(s.nowFn())
			if status == RequestStatusApproved && st.FBZStatus != "pending" {
				st.AdminIntent, st.LastError = "", ""
				if st.FBZStatus == "approved" && fbzTerminalStatus(st.LocalStatus) {
					st.LocalStatus = "synced"
				}
				if err := s.saveFBZResult(ctx, st); err != nil {
					return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
				}
				if err := s.bridgeFBZApproval(ctx, *st); err != nil {
					return nil, err
				}
				run.Synced++
				continue
			}
		}
		var action, target string
		var writeFBZ func() error
		switch status {
		case RequestStatusApproved:
			action, target = "批准", "approved"
			writeFBZ = func() error {
				return s.fbzSync.client.ApproveFBZRequest(ctx, st.FBZRequestID, "MediaHub 管理员已批准")
			}
		case RequestStatusRejected:
			action, target = "拒绝", "rejected"
			reason := strings.TrimSpace(input.RejectReason)
			if reason == "" && st.AdminIntent == "rejected" {
				reason = st.Request.RejectReason
			}
			st.Request.RejectReason = reason
			writeFBZ = func() error { return s.fbzSync.client.RejectFBZRequest(ctx, st.FBZRequestID, reason) }
		case RequestStatusCompleted:
			action, target = "完成", "fulfilled"
			writeFBZ = func() error {
				return s.fbzSync.client.FulfillFBZRequest(ctx, st.FBZRequestID, "MediaHub 管理员已确认完成")
			}
		}
		st.AdminIntent, st.LastError = target, "等待 FBZ 确认管理员操作"
		if err := s.saveFBZResult(ctx, st); err != nil {
			return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
		}
		if st.MediaHubRequestID == 0 {
			return nil, errFBZMirror
		}
		if remoteErr := writeFBZ(); remoteErr != nil {
			st.LastError = fbzStatusError("回写 FBZ "+action, remoteErr)
			run.Errors++
			if err := s.saveFBZActionError(ctx, st); err != nil {
				return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
			}
			continue
		}
		s.recordFBZSelfMutation(st.FBZRequestID, target)
		st.FBZStatus, st.LocalStatus, st.AdminIntent = target, target, ""
		if target == "approved" {
			st.LocalStatus = "synced"
		}
		st.CooldownUntil, st.LastError = "", ""
		if err := s.saveFBZResult(ctx, st); err != nil {
			return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
		}
		if status == RequestStatusCompleted && s.subscriptionRequests != nil {
			if err := s.subscriptionRequests.CancelRequestSubscription(ctx, "fbz:"+st.FBZRequestID); err != nil {
				return nil, err
			}
		} else if err := s.bridgeFBZApproval(ctx, *st); err != nil {
			return nil, err
		}
		run.Synced++
	}
	if run.Synced+run.Errors > 0 {
		run.Finished = s.nowFn().UTC()
		if err := s.appendFBZHistory(ctx, run); err != nil {
			return nil, fmt.Errorf("%w: %v", errFBZMirror, err)
		}
	}
	if run.Errors > 0 {
		return nil, fmt.Errorf("%w：%d 条回写失败", errFBZMirror, run.Errors)
	}
	return s.store.getRequestByTarget(ctx, states[0].Request.TMDBID, states[0].ticketSeason, "")
}

func (s *Service) saveFBZActionError(ctx context.Context, st *fbzRequestState) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `UPDATE fbz_request_sync_state SET last_error=?, updated_at=?
		WHERE fbz_request_id=?`, st.LastError, formatSQLiteTime(s.nowFn()), st.FBZRequestID)
	return err
}
