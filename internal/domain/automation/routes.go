package automation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// MountRoutes registers all SubX Phase 2 automation endpoints under /api/subscription-center/automation/*.
// Caller MUST wrap this router group with CSRF + Auth + RequireAdmin middleware.
func (s *Service) MountRoutes(r chi.Router) {
	r.Route("/api/subscription-center/automation", func(auto chi.Router) {
		// 1. Telegram Scheduled Bot Tasks
		auto.Route("/tg-tasks", func(t chi.Router) {
			t.Get("/config", s.handleGetTGConfig)
			t.Put("/config", s.handleUpdateTGConfig)
			t.Post("/discover", s.handleDiscoverTasksDialogs)
			t.Get("/history", s.handleListTaskHistory)
			t.Get("/tasks", s.handleListTasks)
			t.Post("/tasks", s.handleCreateTask)
			t.Put("/tasks/{id}", s.handleUpdateTask)
			t.Delete("/tasks/{id}", s.handleDeleteTask)
			t.Post("/tasks/{id}/run", s.handleRunTask)
		})

		// 2. Telegram Keyword / Threshold Triggers
		auto.Route("/tg-keywords", func(k chi.Router) {
			k.Get("/config", s.handleGetTGConfig)
			k.Put("/config", s.handleUpdateTGConfig)
			k.Post("/discover", s.handleDiscoverKeywordDialogs)
			k.Get("/history", s.handleListKeywordHistory)
			k.Get("/rules", s.handleListKeywordRules)
			k.Post("/rules", s.handleCreateKeywordRule)
			k.Put("/rules/order", s.handleReorderKeywordRules)
			k.Put("/rules/{id}", s.handleUpdateKeywordRule)
			k.Delete("/rules/{id}", s.handleDeleteKeywordRule)
			k.Post("/rules/{id}/rearm", s.handleRearmKeywordRule)
		})

		// 3. Pure-Go WeCom Dynamic IP Detector, CookieCloud & Alerter
		auto.Route("/wecom-ip", func(w chi.Router) {
			w.Get("/config", s.handleGetWeComIPConfig)
			w.Put("/config", s.handleUpdateWeComIPConfig)
			w.Post("/detect", s.handleDetectWeComIP)
			w.Post("/run", s.handleRunWeComIP)
			w.Post("/cookiecloud/test", s.handleTestCookieCloud)
			w.Get("/history", s.handleListWeComIPHistory)
		})
	})
}

// ==================== TG Shared Config ====================

func (s *Service) handleGetTGConfig(w http.ResponseWriter, r *http.Request) {
	view, err := s.GetTelegramConfig(r.Context())
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   view,
	})
}

func (s *Service) handleUpdateTGConfig(w http.ResponseWriter, r *http.Request) {
	var req TelegramConfigUpdateRequest
	if err := decodeAutoJSON(r, &req); err != nil {
		writeAutoError(w, err)
		return
	}
	view, err := s.UpdateTelegramConfig(r.Context(), req)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    view,
		"message": "Telegram 自动化配置已保存",
	})
}

func (s *Service) handleDiscoverTasksDialogs(w http.ResponseWriter, r *http.Request) {
	dialogs, err := s.DiscoverDialogs(r.Context(), false)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   dialogs,
		"items":  dialogs,
	})
}

func (s *Service) handleDiscoverKeywordDialogs(w http.ResponseWriter, r *http.Request) {
	dialogs, err := s.DiscoverDialogs(r.Context(), true)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   dialogs,
		"items":  dialogs,
	})
}

// ==================== TG Scheduled Tasks ====================

func (s *Service) handleListTasks(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListScheduledTasks(r.Context())
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

func (s *Service) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var req ScheduledTask
	if err := decodeAutoJSON(r, &req); err != nil {
		writeAutoError(w, err)
		return
	}
	created, err := s.CreateScheduledTask(r.Context(), req)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusCreated, map[string]any{
		"status":  "success",
		"data":    created,
		"message": "定时任务已创建",
	})
}

func (s *Service) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	var req ScheduledTask
	if err := decodeAutoJSON(r, &req); err != nil {
		writeAutoError(w, err)
		return
	}
	updated, err := s.UpdateScheduledTask(r.Context(), id, req)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "定时任务已更新",
	})
}

func (s *Service) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	if err := s.DeleteScheduledTask(r.Context(), id); err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "定时任务已删除",
	})
}

func (s *Service) handleRunTask(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	res, err := s.RunScheduledTaskManual(r.Context(), id)
	if err != nil {
		writeAutoJSON(w, statusCodeForErr(err), map[string]any{
			"status":  "error",
			"error":   errKeyForErr(err),
			"message": err.Error(),
			"data":    res,
		})
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "任务已执行",
	})
}

func (s *Service) handleListTaskHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	taskID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("task_id")), 10, 64)
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	items, err := s.ListScheduledTaskHistory(r.Context(), taskID, limit)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

// ==================== TG Keyword Rules ====================

func (s *Service) handleListKeywordRules(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListKeywordRules(r.Context())
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

func (s *Service) handleCreateKeywordRule(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil {
		writeAutoError(w, ErrInvalidArgument)
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeAutoError(w, errors.Join(ErrInvalidArgument, err))
		return
	}
	var req KeywordRule
	if err := json.Unmarshal(raw, &req); err != nil {
		writeAutoError(w, errors.Join(ErrInvalidArgument, err))
		return
	}
	var rawMap map[string]json.RawMessage
	if json.Unmarshal(raw, &rawMap) == nil {
		if _, ok := rawMap["cooldown_seconds"]; !ok {
			req.CooldownSeconds = 30
		}
	}
	created, err := s.CreateKeywordRule(r.Context(), req)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusCreated, map[string]any{
		"status":  "success",
		"data":    created,
		"message": "关键词规则已创建",
	})
}

func (s *Service) handleUpdateKeywordRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	var req KeywordRule
	if err := decodeAutoJSON(r, &req); err != nil {
		writeAutoError(w, err)
		return
	}
	updated, err := s.UpdateKeywordRule(r.Context(), id, req)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "关键词规则已更新",
	})
}

func (s *Service) handleDeleteKeywordRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	if err := s.DeleteKeywordRule(r.Context(), id); err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "关键词规则已删除",
	})
}

func (s *Service) handleReorderKeywordRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrderedIDs []int64 `json:"ordered_ids"`
		IDs        []int64 `json:"ids"`
	}
	if err := decodeAutoJSON(r, &req); err != nil {
		writeAutoError(w, err)
		return
	}
	ids := req.OrderedIDs
	if len(ids) == 0 {
		ids = req.IDs
	}
	if err := s.ReorderKeywordRules(r.Context(), ids); err != nil {
		writeAutoError(w, err)
		return
	}
	items, err := s.ListKeywordRules(r.Context())
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    items,
		"message": "规则优先级已更新",
	})
}

func (s *Service) handleRearmKeywordRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	updated, err := s.RearmKeywordRule(r.Context(), id)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "阈值规则已重新武装",
	})
}

func (s *Service) handleListKeywordHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ruleID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("rule_id")), 10, 64)
	peerID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("peer_id")), 10, 64)
	status := strings.TrimSpace(q.Get("status"))
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	items, err := s.ListKeywordHistory(r.Context(), ruleID, peerID, status, limit)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

// ==================== WeCom Dynamic IP ====================

func (s *Service) handleGetWeComIPConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	view, err := s.GetWeComIPConfig(r.Context())
	if err != nil {
		writeAutoErrorWithCache(w, err, "private, no-store")
		return
	}
	writeAutoJSONWithCache(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   view,
	}, "private, no-store")
}

func (s *Service) handleUpdateWeComIPConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Body == nil {
		writeAutoErrorWithCache(w, ErrInvalidArgument, "private, no-store")
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeAutoErrorWithCache(w, errors.Join(ErrInvalidArgument, err), "private, no-store")
		return
	}
	var req WeComIPConfigUpdateRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeAutoErrorWithCache(w, errors.Join(ErrInvalidArgument, err), "private, no-store")
		return
	}
	var rawMap map[string]json.RawMessage
	if json.Unmarshal(raw, &rawMap) == nil {
		if _, ok := rawMap["planned_ips"]; ok {
			req.HasPlannedIPs = true
		}
	}

	view, err := s.UpdateWeComIPConfig(r.Context(), req)
	if err != nil {
		writeAutoErrorWithCache(w, err, "private, no-store")
		return
	}
	writeAutoJSONWithCache(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    view,
		"message": "企微动态 IP 配置已保存",
	}, "private, no-store")
}

func (s *Service) handleDetectWeComIP(w http.ResponseWriter, r *http.Request) {
	res, err := s.DetectPublicIP(r.Context())
	if err != nil {
		writeAutoJSON(w, statusCodeForErr(err), map[string]any{
			"status":  "error",
			"error":   errKeyForErr(err),
			"message": err.Error(),
			"data":    res,
		})
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleRunWeComIP(w http.ResponseWriter, r *http.Request) {
	res, err := s.RunWeComIPCheck(r.Context(), "manual")
	if err != nil {
		writeAutoJSON(w, statusCodeForErr(err), map[string]any{
			"status":  "error",
			"error":   errKeyForErr(err),
			"message": err.Error(),
			"data":    res,
		})
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleTestCookieCloud(w http.ResponseWriter, r *http.Request) {
	summary, err := s.TestCookieCloud(r.Context())
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    summary,
		"message": summary.Message,
	})
}

func (s *Service) handleListWeComIPHistory(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	items, err := s.ListWeComIPHistory(r.Context(), limit)
	if err != nil {
		writeAutoError(w, err)
		return
	}
	writeAutoJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

// ==================== Helpers ====================

func parsePathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%w: 无效 ID", ErrInvalidArgument)
	}
	return id, nil
}

func decodeAutoJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrInvalidArgument
	}
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func statusCodeForErr(err error) int {
	switch {
	case errors.Is(err, ErrInvalidArgument), errors.Is(err, ErrSSRFBlocked):
		return http.StatusBadRequest
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrLeaseBusy):
		return http.StatusConflict
	case errors.Is(err, ErrNotConfigured), errors.Is(err, ErrEncryptionKeyRequired):
		return http.StatusPreconditionFailed
	case errors.Is(err, ErrFloodWait):
		return http.StatusTooManyRequests
	case errors.Is(err, ErrSessionInvalid), errors.Is(err, ErrPermissionDenied):
		return http.StatusForbidden
	case errors.Is(err, ErrConsensusFailed), errors.Is(err, ErrCookieCloudDecrypt):
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func errKeyForErr(err error) string {
	switch {
	case errors.Is(err, ErrInvalidArgument):
		return "invalid_argument"
	case errors.Is(err, ErrSSRFBlocked):
		return "ssrf_blocked"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrLeaseBusy):
		return "lease_busy"
	case errors.Is(err, ErrNotConfigured):
		return "not_configured"
	case errors.Is(err, ErrEncryptionKeyRequired):
		return "encryption_key_required"
	case errors.Is(err, ErrFloodWait):
		return "flood_wait"
	case errors.Is(err, ErrSessionInvalid):
		return "session_invalid"
	case errors.Is(err, ErrPermissionDenied):
		return "permission_denied"
	case errors.Is(err, ErrConsensusFailed):
		return "consensus_failed"
	case errors.Is(err, ErrCookieCloudDecrypt):
		return "cookiecloud_decrypt_failed"
	default:
		return "internal_error"
	}
}

func writeAutoError(w http.ResponseWriter, err error) {
	writeAutoErrorWithCache(w, err, "private, no-store")
}

func writeAutoErrorWithCache(w http.ResponseWriter, err error, cacheControl string) {
	writeAutoJSONWithCache(w, statusCodeForErr(err), map[string]any{
		"status":  "error",
		"error":   errKeyForErr(err),
		"message": err.Error(),
	}, cacheControl)
}

func writeAutoJSON(w http.ResponseWriter, code int, v any) {
	writeAutoJSONWithCache(w, code, v, "private, no-store")
}

func writeAutoJSONWithCache(w http.ResponseWriter, code int, v any, cacheControl string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
