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
)

func (s *Service) mountFBZSyncRoutes(r chi.Router) {
	r.Route("/api/manage/requests/fbz-sync", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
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
		})
		r.Get("/config", s.handleFBZSyncConfig)
		r.Post("/config", s.handleFBZSyncConfig)
		r.Get("/status", s.handleFBZSyncStatus)
		r.Post("/run", s.handleFBZSyncRun)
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
		if err := decodeRequiredJSON(r, &cfg); err != nil || !cfg.valid() {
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
	states, err := s.readFBZRequests(ctx, "ORDER BY last_synced_at DESC, fbz_request_id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	history, err := s.readFBZHistory(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.fbzSync.mu.Lock()
	running, last, next := s.fbzSync.running, s.fbzSync.last, s.fbzSync.next
	s.fbzSync.mu.Unlock()
	if last.IsZero() {
		for _, run := range history {
			if run.Trigger != "admin" {
				last = run.Finished
				break
			}
		}
	}
	if !cfg.Enabled {
		next = time.Time{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfg, "running": running,
		"last_run_at": formatSQLiteTime(last), "next_run_at": formatSQLiteTime(next),
		"total": len(states), "items": states, "history": history})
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
	run, err := s.runFBZSync(r.Context(), input.DryRun, "manual", 0, "")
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
	states, err := s.readFBZRequests(ctx, "WHERE mediahub_request_id IN ("+strings.Join(values, ",")+") ORDER BY fbz_request_id", keys...)
	if err != nil {
		return
	}
	for _, st := range states {
		item := index[reqKey(st.Request.TMDBID, st.ticketSeason)]
		if item == nil || item.MediaType != st.Request.MediaType {
			continue
		}
		if item.RequestedBy == "" {
			item.RequestedBy = item.RequestedByName
		}
		item.FBZRequests = append(item.FBZRequests, FBZRequestBadge{ID: st.FBZRequestID, Status: st.FBZStatus,
			LocalStatus: st.LocalStatus, Seasons: st.Request.SeasonNumbers})
	}
}

var errFBZMirror = errors.New("FBZ 工单回写未完全更新")

func (s *Service) adminUpdateRequestStatus(ctx context.Context, rawID string, input UpdateRequestStatusInput) (*MediaRequest, error) {
	status, _ := parseRequestStatus(input.Status)
	if s.fbzSync.client == nil || !s.store.hasSQL() ||
		(status != RequestStatusApproved && status != RequestStatusRejected && status != RequestStatusCompleted) {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	where := "WHERE mediahub_request_id=?"
	args := []any{strings.TrimSpace(rawID)}
	if tmdb, season, ok := strings.Cut(rawID, ":"); ok {
		where = "WHERE tmdb_id=? AND ticket_season=?"
		args = []any{strings.TrimSpace(tmdb), strings.TrimSpace(season)}
	} else if id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64); err == nil {
		where += " AND tmdb_id=(SELECT tmdb_id FROM media_requests WHERE rowid=?)"
		args = append(args, id)
	}
	states, err := s.readFBZRequests(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	cfg, err := s.fbzConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled || s.fbzDryRun(ctx) {
		return s.UpdateRequestStatus(ctx, rawID, input)
	}
	ctx, end, err := s.beginFBZOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	states, err = s.readFBZRequests(ctx, where, args...)
	if err != nil {
		return nil, err
	}
	updated, err := s.UpdateRequestStatus(ctx, rawID, input)
	if err != nil {
		return updated, err
	}
	run := fbzSyncRun{Trigger: "admin", Started: s.nowFn().UTC()}
	for i := range states {
		st := &states[i]
		if st.Request.TMDBID != updated.TMDBID || st.Request.MediaType != updated.MediaType ||
			st.ticketSeason != updated.Season || st.FBZStatus == "cancelled" ||
			st.FBZStatus == "rejected" || st.FBZStatus == "fulfilled" {
			continue
		}
		var action, target string
		var writeFBZ func() error
		switch status {
		case RequestStatusApproved:
			if st.FBZStatus != "pending" {
				continue
			}
			action, target = "批准", "approved"
			writeFBZ = func() error {
				return s.fbzSync.client.ApproveFBZRequest(ctx, st.FBZRequestID, "MediaHub 管理员已批准")
			}
		case RequestStatusRejected:
			action, target = "拒绝", "rejected"
			st.Request.RejectReason = updated.RejectReason
			writeFBZ = func() error { return s.fbzSync.client.RejectFBZRequest(ctx, st.FBZRequestID, updated.RejectReason) }
		case RequestStatusCompleted:
			action, target = "完成", "fulfilled"
			writeFBZ = func() error {
				return s.fbzSync.client.FulfillFBZRequest(ctx, st.FBZRequestID, "MediaHub 管理员已确认完成")
			}
		}
		st.AdminIntent, st.LastError = target, "等待 FBZ 确认管理员操作"
		if err := s.saveFBZResult(ctx, st); err != nil {
			return updated, err
		}
		if remoteErr := writeFBZ(); remoteErr != nil {
			st.LastError = fbzStatusError("回写 FBZ "+action, remoteErr)
			run.Errors++
			if err := s.saveFBZActionError(ctx, st); err != nil {
				return updated, err
			}
			continue
		}
		st.FBZStatus, st.LocalStatus, st.AdminIntent = target, target, ""
		if target == "approved" {
			st.LocalStatus = "synced"
		}
		st.CooldownUntil, st.LastError = "", ""
		if err := s.saveFBZResult(ctx, st); err != nil {
			return updated, err
		}
		run.Synced++
	}
	if run.Synced+run.Errors > 0 {
		run.Finished = s.nowFn().UTC()
		if err := s.appendFBZHistory(ctx, run); err != nil {
			return updated, err
		}
	}
	if run.Errors > 0 {
		return updated, fmt.Errorf("%w：%d 条回写失败", errFBZMirror, run.Errors)
	}
	return updated, nil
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
