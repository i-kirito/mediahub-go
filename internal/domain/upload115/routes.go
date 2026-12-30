package upload115

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// MountRoutes registers all native 115 local uploader admin endpoints under /api/upload115.
// Caller MUST wrap this router group with CSRF + Auth + Admin middleware.
func (s *Service) MountRoutes(r chi.Router) {
	r.Route("/api/upload115", func(u chi.Router) {
		u.Get("/config", s.handleGetConfig)
		u.Put("/config", s.handleUpdateConfig)
		u.Get("/status", s.handleGetStatus)
		u.Get("/history", s.handleGetHistory)
		u.Post("/scan", s.handleScan)
		u.Post("/jobs/{id}/retry", s.handleRetryJob)
		u.Post("/jobs/{id}/cancel", s.handleCancelJob)
	})
}

func (s *Service) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetConfig(r.Context())
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req ConfigUpdateRequest
	if err := decodeUploadJSON(r, &req); err != nil {
		writeUploadError(w, err)
		return
	}
	updated, err := s.UpdateConfig(r.Context(), req)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "115 本地上传引擎配置已保存",
	})
}

func (s *Service) handleGetStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.GetStatus(r.Context())
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   st,
	})
}

func (s *Service) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	offset, _ := strconv.Atoi(strings.TrimSpace(q.Get("offset")))
	status := strings.TrimSpace(q.Get("status"))

	res, err := s.ListHistory(r.Context(), HistoryFilter{
		Status: status,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status":         "success",
		"data":           res,
		"items":          res.Items,
		"total":          res.Total,
		"limit":          res.Limit,
		"offset":         res.Offset,
		"active_summary": res.ActiveSummary,
	})
}

func (s *Service) handleScan(w http.ResponseWriter, r *http.Request) {
	res, err := s.ScanOnce(r.Context())
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "扫描已完成",
	})
}

func (s *Service) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	id, ok := parseJobID(w, r)
	if !ok {
		return
	}
	job, err := s.RetryJob(r.Context(), id)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    job,
		"message": "上传任务已重新加入队列",
	})
}

func (s *Service) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id, ok := parseJobID(w, r)
	if !ok {
		return
	}
	job, err := s.CancelJob(r.Context(), id)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	writeUploadJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    job,
		"message": "上传任务已取消",
	})
}

func parseJobID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(chi.URLParam(r, "id"))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeUploadJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_id",
			"message": "无效的任务 ID",
		})
		return 0, false
	}
	return id, true
}

func decodeUploadJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrInvalidArgument
	}
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func writeUploadError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	errKey := "internal_error"
	switch {
	case errors.Is(err, ErrInvalidArgument):
		code = http.StatusBadRequest
		errKey = "invalid_argument"
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
		errKey = "not_found"
	case errors.Is(err, ErrConflict):
		code = http.StatusConflict
		errKey = "conflict"
	case errors.Is(err, ErrNotConfigured):
		code = http.StatusPreconditionFailed
		errKey = "not_configured"
	}
	writeUploadJSON(w, code, map[string]any{
		"status":  "error",
		"error":   errKey,
		"message": redactUploadSecrets(err.Error()),
	})
}

func writeUploadJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
