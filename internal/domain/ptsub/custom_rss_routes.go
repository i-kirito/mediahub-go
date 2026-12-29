package ptsub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

const maxImportMPStateBytes = 16 << 20 // 16 MiB

func (s *Service) mountCustomRSSRoutes(pt chi.Router) {
	pt.Get("/rss-tasks", s.handleListCustomRSSTasks)
	pt.Post("/rss-tasks", s.handleCreateCustomRSSTask)
	pt.Put("/rss-tasks/{id}", s.handleUpdateCustomRSSTask)
	pt.Delete("/rss-tasks/{id}", s.handleDeleteCustomRSSTask)

	pt.Post("/rss-tasks/{id}/run", s.handleRunCustomRSSTask)
	pt.Get("/rss-tasks/{id}/records", s.handleListCustomRSSRecords)
	pt.Delete("/rss-tasks/{id}/records", s.handleDeleteCustomRSSRecord)
	pt.Delete("/rss-tasks/{id}/records/{key}", s.handleDeleteCustomRSSRecord)
	pt.Get("/rss-tasks/{id}/history", s.handleListCustomRSSHistory)
	pt.Delete("/rss-tasks/{id}/history/{hid}", s.handleDeleteCustomRSSHistory)
	pt.Post("/rss-tasks/{id}/import-mp-state", s.handleImportCustomRSSMPState)
}

func (s *Service) handleListCustomRSSTasks(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListCustomRSSTaskViews(r.Context())
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

func (s *Service) handleCreateCustomRSSTask(w http.ResponseWriter, r *http.Request) {
	var req CustomRSSTaskUpsertRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	item, err := s.CreateCustomRSSTask(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusCreated, map[string]any{
		"status":  "success",
		"data":    item,
		"message": "自定义 RSS 任务已创建",
	})
}

func (s *Service) handleUpdateCustomRSSTask(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	var req CustomRSSTaskUpsertRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	item, err := s.UpdateCustomRSSTask(r.Context(), id, req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    item,
		"message": "自定义 RSS 任务已更新",
	})
}

func (s *Service) handleDeleteCustomRSSTask(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	if err := s.DeleteCustomRSSTask(r.Context(), id); err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "自定义 RSS 任务已删除",
	})
}

func (s *Service) handleRunCustomRSSTask(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	var req CustomRSSRunRequest
	if err := decodeOptionalPTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	res, err := s.RunCustomRSSTask(r.Context(), id, req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleListCustomRSSRecords(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	if _, err := s.store.GetCustomRSSTask(r.Context(), id); err != nil {
		writePTError(w, err)
		return
	}
	q := r.URL.Query()
	pendingOnly := strings.EqualFold(strings.TrimSpace(q.Get("pending_only")), "true") || strings.TrimSpace(q.Get("pending_only")) == "1"
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	rows, err := s.store.ListCustomRSSRecords(r.Context(), id, CustomRSSRecordsFilter{
		PendingOnly: pendingOnly,
		Query:       q.Get("q"),
		Limit:       limit,
	})
	if err != nil {
		writePTError(w, err)
		return
	}
	sanitized := make([]CustomRSSRecord, 0, len(rows))
	pendingCount := 0
	for _, row := range rows {
		if row.Pending != nil && len(row.Pending.Candidates) > 0 {
			pendingCount++
		}
		sanitized = append(sanitized, row.SanitizedForAPI())
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"data":          sanitized,
		"items":         sanitized,
		"total":         len(sanitized),
		"pending_count": pendingCount,
	})
}

func (s *Service) handleDeleteCustomRSSRecord(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		rawParam := strings.TrimSpace(chi.URLParam(r, "key"))
		if decoded, err := url.PathUnescape(rawParam); err == nil {
			key = strings.TrimSpace(decoded)
		} else {
			key = rawParam
		}
	}
	if key == "" {
		writePTError(w, errors.Join(ErrInvalidArgument, errors.New("缺少媒体记录 key")))
		return
	}
	if err := s.store.DeleteCustomRSSRecord(r.Context(), id, key); err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "媒体质量记录已删除",
	})
}

func (s *Service) handleListCustomRSSHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	if _, err := s.store.GetCustomRSSTask(r.Context(), id); err != nil {
		writePTError(w, err)
		return
	}
	q := r.URL.Query()
	var dryPtr *bool
	if raw := strings.TrimSpace(q.Get("dry_run")); raw != "" {
		switch strings.ToLower(raw) {
		case "true", "1":
			v := true
			dryPtr = &v
		case "false", "0":
			v := false
			dryPtr = &v
		}
	}
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))
	res, err := s.store.ListCustomRSSHistory(r.Context(), id, CustomRSSHistoryFilter{
		Action:   q.Get("action"),
		DryRun:   dryPtr,
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"data":      res,
		"items":     res.Items,
		"total":     res.Total,
		"page":      res.Page,
		"page_size": res.PageSize,
	})
}

func (s *Service) handleDeleteCustomRSSHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	hid, ok := parsePTID(w, r, "hid")
	if !ok {
		return
	}
	if err := s.store.DeleteCustomRSSHistory(r.Context(), id, hid); err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "运行历史已删除",
	})
}

func (s *Service) handleImportCustomRSSMPState(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	if r.Body == nil {
		writePTError(w, ErrInvalidArgument)
		return
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxImportMPStateBytes+1))
	if err != nil {
		writePTError(w, errors.Join(ErrInvalidArgument, err))
		return
	}
	if int64(len(body)) > maxImportMPStateBytes {
		writePTJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"status":  "error",
			"error":   "payload_too_large",
			"message": "导入 JSON 超过 16 MiB 上限",
		})
		return
	}
	var req CustomRSSImportMPStateRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writePTError(w, errors.Join(ErrInvalidArgument, err))
		return
	}
	res, err := s.ImportCustomRSSMPState(r.Context(), id, req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "MoviePilot 状态导入完成",
	})
}
