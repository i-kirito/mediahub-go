package subscription

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// MountRoutes registers all Subscription Center admin HTTP endpoints under /api/subscription-center.
// Caller MUST wrap this router group with CSRF + Auth + Admin middleware.
func (s *Service) MountRoutes(r chi.Router) {
	r.Route("/api/subscription-center", func(sc chi.Router) {
		// Content subscriptions
		sc.Get("/contents", s.handleListContents)
		sc.Post("/contents", s.handleCreateContent)
		sc.Post("/contents/batch", s.handleBatchContents)
		sc.Get("/contents/backup/export", s.handleExportBackup)
		sc.Post("/contents/backup/import", s.handleImportBackup)
		sc.Get("/contents/{id}", s.handleGetContent)
		sc.Put("/contents/{id}", s.handleUpdateContent)
		sc.Delete("/contents/{id}", s.handleDeleteContent)
		sc.Post("/contents/{id}/search", s.handleSearchContent)
		sc.Get("/auto-runner/config", s.handleAutoRunnerConfig)
		sc.Put("/auto-runner/config", s.handleAutoRunnerConfig)
		sc.Post("/auto-runner/run", s.handleAutoRunnerRun)
		sc.Get("/wash/config", s.handleGetWashConfig)
		sc.Put("/wash/config", s.handleUpdateWashConfig)
		sc.Post("/wash/run", s.handleRunWash)
		sc.Post("/fbz-sync", s.handleSyncFBZSubscriptions)

		// Rule templates & sandbox compiler
		sc.Get("/rule-templates", s.handleListRuleTemplates)
		sc.Post("/rule-templates", s.handleCreateRuleTemplate)
		sc.Post("/rule-templates/compile", s.handleCompileRule)
		sc.Post("/rule-templates/test", s.handleTestRuleSandbox)
		sc.Put("/rule-templates/{id}", s.handleUpdateRuleTemplate)
		sc.Delete("/rule-templates/{id}", s.handleDeleteRuleTemplate)

		// Popular chart auto-subscription engine (dynamic FBZ external rankings)
		sc.Get("/popular/config", s.handleGetPopularConfig)
		sc.Put("/popular/config", s.handleUpdatePopularConfig)
		sc.Get("/popular/charts", s.handleListPopularCharts)
		sc.Post("/popular/charts/toggle", s.handleTogglePopularChart)
		sc.Post("/popular/charts/sync", s.handleSyncPopularCharts)
		sc.Post("/popular/run", s.handleRunPopular)
		sc.Get("/popular/runs", s.handleListPopularRuns)
		sc.Get("/popular/runs/{id}", s.handleGetPopularRun)

		// MoviePilot read-only preview & selective batch import
		sc.Post("/mp-import/preview", s.handleMPImportPreview)
		sc.Post("/mp-import/execute", s.handleMPImportExecute)
	})
}

func (s *Service) handleAutoRunnerConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetAutoRunnerConfig(r.Context())
	if err == nil && r.Method == http.MethodPut {
		if err = decodeJSONBody(r, &cfg); err == nil {
			cfg, err = s.UpdateAutoRunnerConfig(r.Context(), cfg)
		}
	}
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{"status": "success", "data": cfg})
}

func (s *Service) handleAutoRunnerRun(w http.ResponseWriter, r *http.Request) {
	if s.autoRunning.Load() {
		writeSubError(w, ErrAutoRunInProgress)
		return
	}
	select {
	case s.autoManualWake <- struct{}{}:
		writeSubJSON(w, http.StatusAccepted, map[string]any{"status": "success", "queued": true})
	default:
		writeSubError(w, ErrAutoRunInProgress)
	}
}

func (s *Service) handleSyncFBZSubscriptions(w http.ResponseWriter, r *http.Request) {
	res, err := s.SyncFBZSubscriptions(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleListContents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var enabledPtr *bool
	if raw := strings.TrimSpace(q.Get("enabled")); raw != "" {
		switch strings.ToLower(raw) {
		case "true", "1":
			v := true
			enabledPtr = &v
		case "false", "0":
			v := false
			enabledPtr = &v
		}
	}
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))
	kw := firstNonEmpty(q.Get("q"), q.Get("keyword"))

	res, err := s.ListContents(r.Context(), ContentFilter{
		MediaType: q.Get("media_type"),
		Status:    q.Get("status"),
		Enabled:   enabledPtr,
		SourceTag: q.Get("source_tag"),
		Keyword:   kw,
		Sort:      q.Get("sort"),
		Page:      page,
		PageSize:  pageSize,
	})
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"data":      res,
		"items":     res.Items,
		"total":     res.Total,
		"page":      res.Page,
		"page_size": res.PageSize,
		"sort":      res.Sort,
		"stats":     res.Stats,
	})
}

func (s *Service) handleGetContent(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	item, err := s.GetContent(r.Context(), id)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   item,
	})
}

func (s *Service) handleCreateContent(w http.ResponseWriter, r *http.Request) {
	var req ContentUpsertRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	item, err := s.CreateContent(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusCreated, map[string]any{
		"status":  "success",
		"data":    item,
		"message": "订阅已创建",
	})
}

func (s *Service) handleUpdateContent(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var req ContentUpsertRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	item, err := s.UpdateContent(r.Context(), id, req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    item,
		"message": "订阅已更新",
	})
}

func (s *Service) handleDeleteContent(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.DeleteContent(r.Context(), id); err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "订阅已删除",
	})
}

func (s *Service) handleBatchContents(w http.ResponseWriter, r *http.Request) {
	var req BatchContentRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.BatchContents(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "批量操作已完成",
	})
}

func (s *Service) handleExportBackup(w http.ResponseWriter, r *http.Request) {
	payload, err := s.ExportBackup(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"data":          payload,
		"subscriptions": payload.Subscriptions,
		"templates":     payload.Templates,
	})
}

func (s *Service) handleImportBackup(w http.ResponseWriter, r *http.Request) {
	var req BackupImportRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.ImportBackup(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "订阅备份导入完成",
	})
}

func (s *Service) handleSearchContent(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var req SearchContentRequest
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.SearchContent(r.Context(), id, req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleListRuleTemplates(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListRuleTemplates(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

func (s *Service) handleCreateRuleTemplate(w http.ResponseWriter, r *http.Request) {
	var req RuleTemplateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	tpl, err := s.CreateRuleTemplate(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusCreated, map[string]any{
		"status":  "success",
		"data":    tpl,
		"message": "规则模板已创建",
	})
}

func (s *Service) handleUpdateRuleTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var req RuleTemplateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	tpl, err := s.UpdateRuleTemplate(r.Context(), id, req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    tpl,
		"message": "规则模板已更新",
	})
}

func (s *Service) handleDeleteRuleTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.DeleteRuleTemplate(r.Context(), id); err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则模板已删除",
	})
}

func (s *Service) handleCompileRule(w http.ResponseWriter, r *http.Request) {
	var req RuleCompileRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	compiled, err := s.CompileRuleRequest(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   compiled.Summary,
	})
}

func (s *Service) handleTestRuleSandbox(w http.ResponseWriter, r *http.Request) {
	var req RuleTestRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	summary, results, err := s.TestRuleSandbox(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	matched := 0
	for _, res := range results {
		if res.Matched {
			matched++
		}
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"compiled":      summary,
			"total":         len(results),
			"matched_count": matched,
			"results":       results,
		},
	})
}

func (s *Service) handleGetPopularConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetPopularConfig(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleUpdatePopularConfig(w http.ResponseWriter, r *http.Request) {
	var cfg PopularConfig
	if err := decodeJSONBody(r, &cfg); err != nil {
		writeSubError(w, err)
		return
	}
	updated, err := s.UpdatePopularConfig(r.Context(), cfg)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "榜单自动订阅配置已保存",
	})
}

func (s *Service) handleListPopularCharts(w http.ResponseWriter, r *http.Request) {
	rawRefresh := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("refresh")))
	forceRefresh := rawRefresh == "1" || rawRefresh == "true" || rawRefresh == "yes"
	catalog, err := s.ListPopularCharts(r.Context(), forceRefresh)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   catalog,
	})
}

func (s *Service) handleTogglePopularChart(w http.ResponseWriter, r *http.Request) {
	var req PopularChartToggleRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.TogglePopularChart(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleSyncPopularCharts(w http.ResponseWriter, r *http.Request) {
	res, err := s.SyncFBZPopularCharts(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "已触发 FBZ 外部榜单同步",
	})
}

func (s *Service) handleRunPopular(w http.ResponseWriter, r *http.Request) {
	var req PopularRunRequest
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	run, err := s.RunPopularOnce(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   run,
	})
}

func (s *Service) handleListPopularRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	runs, err := s.ListPopularRuns(r.Context(), limit)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   runs,
		"items":  runs,
	})
}

func (s *Service) handleGetPopularRun(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	run, err := s.GetPopularRun(r.Context(), id)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   run,
	})
}

func (s *Service) handleMPImportPreview(w http.ResponseWriter, r *http.Request) {
	var req MPImportPreviewRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	resp, err := s.PreviewMPImport(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   resp,
	})
}

func (s *Service) handleMPImportExecute(w http.ResponseWriter, r *http.Request) {
	var req MPImportExecuteRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	resp, err := s.ExecuteMPImport(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    resp,
		"message": "MoviePilot 订阅批量导入完成",
	})
}

func parseIDParam(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	raw := strings.TrimSpace(chi.URLParam(r, name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeSubJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_id",
			"message": "无效的资源 ID",
		})
		return 0, false
	}
	return id, true
}

func decodeJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrInvalidArgument
	}
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func decodeOptionalJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func writeSubError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	errKey := "internal_error"
	switch {
	case errors.Is(err, ErrInvalidRule):
		code = http.StatusBadRequest
		errKey = "invalid_rule"
	case errors.Is(err, ErrInvalidArgument):
		code = http.StatusBadRequest
		errKey = "invalid_argument"
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
		errKey = "not_found"
	case errors.Is(err, ErrDuplicate):
		code = http.StatusConflict
		errKey = "duplicate"
	case errors.Is(err, ErrPopularRunInProgress):
		code = http.StatusConflict
		errKey = "popular_run_in_progress"
	case errors.Is(err, ErrAutoRunInProgress):
		code = http.StatusConflict
		errKey = "auto_run_in_progress"
	case errors.Is(err, ErrWashRunInProgress):
		code = http.StatusConflict
		errKey = "wash_run_in_progress"
	case errors.Is(err, ErrFBZNotConfigured):
		code = http.StatusBadRequest
		errKey = "fbz_not_configured"
	case errors.Is(err, ErrFBZUnavailable):
		code = http.StatusBadGateway
		errKey = "fbz_unavailable"
	case errors.Is(err, ErrFBZSubscriptionsUnsupported):
		code = http.StatusNotImplemented
		errKey = "fbz_subscriptions_unsupported"
	case errors.Is(err, ErrFBZSubscriptionNotFound):
		code = http.StatusNotFound
		errKey = "fbz_subscription_not_found"
	}
	writeSubJSON(w, code, map[string]any{
		"status":  "error",
		"error":   errKey,
		"message": err.Error(),
	})
}

func writeSubJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
