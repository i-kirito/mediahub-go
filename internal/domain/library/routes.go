package library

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

// MountRoutes registers all Gaps, Dedupe, and Refiner HTTP endpoints on the given chi.Router.
// Caller (internal/web/router.go) applies CSRF + RequireAdmin middleware around this group.
func (s *Service) MountRoutes(r chi.Router) {
	// Gaps
	r.Get("/api/gaps/summary", s.handleGapSummary)
	r.Get("/api/gaps/list", s.handleGapList)
	r.Post("/api/gaps/scan", s.handleGapScan)
	r.Get("/api/gaps/scan/meta", s.handleGapScanMeta)
	r.Get("/api/gaps/transfer-marks", s.handleListTransferMarks)
	r.Post("/api/gaps/transfer-marks", s.handleCreateTransferMark)
	r.Delete("/api/gaps/transfer-marks/{id}", s.handleDeleteTransferMark)
	r.Get("/api/gaps/115/folders", s.handleList115Folders)
	r.Post("/api/gaps/quick-import/preview", s.handleQuickImportPreview)

	// Dedupe
	r.Get("/api/dedupe/results", s.handleDedupeResults)
	r.Post("/api/dedupe/scan", s.handleDedupeScan)
	r.Post("/api/dedupe/plan", s.handleDedupePlan)
	r.Post("/api/dedupe/execute", s.handleDedupeExecute)

	// Movie Dual-Slot Wash (Scheme 1: 1080p + 4K dual-slot coexistence & per-tier wash)
	r.Get("/api/library/movie-dual-wash/preview", s.handleMovieDualWashPreview)
	r.Post("/api/library/movie-dual-wash/execute", s.handleMovieDualWashExecute)

	// Refiner
	r.Get("/api/refiner/health", s.handleRefinerHealth)
	r.Get("/api/refiner/config", s.handleGetRefinerConfig)
	r.Post("/api/refiner/config", s.handleSaveRefinerConfig)
	r.Get("/api/refiner/items", s.handleListRefinerItems)
	r.Get("/api/refiner/plans", s.handleListRefinerPlans)
	r.Post("/api/refiner/plans", s.handleCreateRefinerPlan)
	r.Post("/api/refiner/plans/{id}/execute", s.handleExecuteRefinerPlan)
	r.Get("/api/refiner/history", s.handleListRefinerHistory)

	// Phase 2B-1 legacy compatibility routes (35 gaps + 7 dedupe + 26 refiner)
	s.MountGapsCompatRoutes(r)
	s.MountDedupeCompatRoutes(r)
	s.MountRefinerCompatRoutes(r)
}

// Routes returns a standalone chi.Router mounted with all library domain routes.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	s.MountRoutes(r)
	return r
}

// ---------------- Gaps HTTP Handlers ----------------

func (s *Service) handleGapSummary(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetGapSummary(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGapList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	seriesState, ok := parseGapSeriesStateFilter(firstNonEmpty(q.Get("series_state"), q.Get("seriesState")))
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "series_state must be one of: all, ended, ongoing")
		return
	}
	f := GapListFilter{
		SeriesID:    strings.TrimSpace(q.Get("series_id")),
		LibraryID:   strings.TrimSpace(q.Get("library_id")),
		LibraryName: strings.TrimSpace(q.Get("library_name")),
		SeriesState: seriesState,
		Search:      firstNonEmpty(q.Get("q"), q.Get("search")),
		Season:      parseOptionalInt(q.Get("season")),
		Status:      parseOptionalInt(q.Get("status")),
		Limit:       parseIntQuery(r, "limit", defaultPageLimit),
		Offset:      parseIntQuery(r, "offset", 0),
	}
	res, err := s.ListGaps(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGapScan(w http.ResponseWriter, r *http.Request) {
	var req GapScanRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.ScanGaps(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGapScanMeta(w http.ResponseWriter, r *http.Request) {
	meta, err := s.GetGapScanMeta(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	data := map[string]any{
		"is_scanning":          s.gapScanActive.Load(),
		"scan_id":              meta.ScanID,
		"status":               meta.Status,
		"created_at":           meta.StartedAt,
		"updated_at":           meta.UpdatedAt,
		"progress":             100,
		"processed":            meta.ScannedSeries,
		"total":                meta.TotalSeries,
		"results_count":        meta.GapSeries,
		"gap_data_source":      s.effectiveGapDataSource(r.Context()),
		"fbz_native_available": s.fbzClientAvailable(),
		"summary": map[string]any{
			"series_count":   meta.GapSeries,
			"gap_count":      meta.TotalMissing,
			"processed":      meta.ScannedSeries,
			"library_count":  0,
			"cache_revision": firstNonEmptyString(meta.ScanID, meta.UpdatedAt),
		},
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
		"meta":   meta,
	})
}

func (s *Service) handleListTransferMarks(w http.ResponseWriter, r *http.Request) {
	marks, err := s.ListTransferMarks(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  marks,
		"total":  len(marks),
	})
}

func (s *Service) handleCreateTransferMark(w http.ResponseWriter, r *http.Request) {
	var req CreateTransferMarkRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	mark, err := s.CreateTransferMark(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   mark,
	})
}

func (s *Service) handleDeleteTransferMark(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "id")
	if decoded, err := url.PathUnescape(rawID); err == nil {
		rawID = decoded
	}
	if err := s.DeleteTransferMark(r.Context(), rawID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"deleted": rawID,
	})
}

func (s *Service) handleList115Folders(w http.ResponseWriter, r *http.Request) {
	cid := firstNonEmpty(r.URL.Query().Get("cid"), r.URL.Query().Get("parent_cid"), "0")
	folders, err := s.List115Folders(r.Context(), cid)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"cid":     cid,
		"folders": folders,
	})
}

func (s *Service) handleQuickImportPreview(w http.ResponseWriter, r *http.Request) {
	var req QuickImportPreviewRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.PreviewQuickImport(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------- Dedupe HTTP Handlers ----------------

func (s *Service) handleDedupeResults(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// The dedupe page (templates/dedupe.html) pages by group with
	// {page, page_size=40, q}; older callers use {limit, offset}. Support both.
	pageSize := parseIntQuery(r, "page_size", 0)
	if pageSize <= 0 {
		pageSize = parseIntQuery(r, "limit", defaultPageLimit)
	}
	offset := parseIntQuery(r, "offset", 0)
	page := parseIntQuery(r, "page", 0)
	if page > 1 && offset <= 0 {
		offset = (page - 1) * pageSize
	}
	f := DedupeFilter{
		MediaType:      strings.TrimSpace(q.Get("media_type")),
		Classification: strings.TrimSpace(q.Get("classification")),
		LibraryName:    firstNonEmpty(q.Get("library_name"), q.Get("library")),
		Search:         firstNonEmpty(q.Get("q"), q.Get("search")),
		IncludeExempt:  parseBoolQuery(q.Get("include_exempt")),
		Limit:          pageSize,
		Offset:         offset,
	}
	facets, err := s.GetDedupeResultsWithFacets(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	res := facets.Response

	// Legacy envelope consumed by dedupe.html: {success, data: {groupKey: [items]},
	// pagination, emby_url, server_id}. Items carry 0/1 numeric flags and
	// 4K/1080P-style resolution labels the page's badge logic compares with ===.
	// emby_url/server_id stay empty so the frontend falls back to the globally
	// configured EmbyLinks base (layout.html ep_emby_link_base / server_id).
	data := make(map[string]any, len(res.Groups))
	for _, g := range res.Groups {
		items := make([]map[string]any, 0, len(g.Items))
		for _, it := range g.Items {
			items = append(items, dedupeCompatItem(it))
		}
		data[g.GroupKey] = items
	}
	totalPages := 1
	if res.Total > 0 && res.Limit > 0 {
		totalPages = (res.Total + res.Limit - 1) / res.Limit
	}
	respPage := page
	if respPage < 1 {
		if res.Limit > 0 {
			respPage = res.Offset/res.Limit + 1
		} else {
			respPage = 1
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"data":             data,
		"groups":           res.Groups,
		"items":            res.Items,
		"total":            res.Total,
		"limit":            res.Limit,
		"offset":           res.Offset,
		"libraries":        facets.Libraries,
		"total_all_groups": facets.TotalAllGroups,
		"type_counts":      facets.TypeCounts,
		"pagination": map[string]any{
			"page":        respPage,
			"page_size":   res.Limit,
			"total":       res.Total,
			"total_pages": totalPages,
		},
		"emby_url":  "",
		"server_id": "",
	})
}

// dedupeCompatItem serializes a dedupe item onto the legacy JSON shape:
// boolean flags as 0/1 integers (the page compares item.has_dovi === 1 etc.)
// and resolution normalized to the 4K/1080P labels the badges expect.
func dedupeCompatItem(it DedupeItem) map[string]any {
	raw, err := json.Marshal(it)
	m := map[string]any{}
	if err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	flag := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	m["has_dovi"] = flag(it.HasDoVi)
	m["has_ass_sub"] = flag(it.HasASSSub)
	m["has_hdr"] = flag(it.HasHDR)
	m["has_chi_sub"] = flag(it.HasChiSub)
	m["is_strm"] = flag(it.IsSTRM)
	m["is_exempt"] = flag(it.IsExempt)
	m["is_recommended_del"] = flag(it.IsRecommendedDel)
	m["resolution"] = dedupeCompatResolution(it.Resolution)
	return m
}

func dedupeCompatResolution(res string) string {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "2160p", "4k", "uhd":
		return "4K"
	case "1080p", "1080":
		return "1080P"
	case "720p", "720":
		return "720P"
	case "480p", "480", "sd":
		return "480P"
	default:
		return res
	}
}

func (s *Service) handleDedupeScan(w http.ResponseWriter, r *http.Request) {
	var req DedupeScanRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"status":  "error",
			"code":    "invalid_json",
			"error":   err.Error(),
			"msg":     "扫描参数格式错误",
		})
		return
	}
	res, err := s.ScanDedupe(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrScanInProgress) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"success":     false,
				"status":      "conflict",
				"code":        "scan_in_progress",
				"error":       err.Error(),
				"is_scanning": true,
				"msg":         "去重扫描正在进行中",
			})
			return
		}
		if errors.Is(err, ErrDependencyNotConfigured) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"success": false,
				"status":  "error",
				"code":    "dependency_not_configured",
				"error":   err.Error(),
				"msg":     "媒体服务器未配置，无法启动去重扫描",
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"status":  "error",
			"code":    "internal_error",
			"error":   sanitizeDedupeScanError(err),
			"msg":     "去重扫描失败: " + sanitizeDedupeScanError(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleDedupePlan(w http.ResponseWriter, r *http.Request) {
	var req DedupePlanRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	plan, err := s.CreateDedupePlan(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"plan":   plan,
	})
}

func (s *Service) handleDedupeExecute(w http.ResponseWriter, r *http.Request) {
	var req DedupeExecuteRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.ExecuteDedupe(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------- Refiner HTTP Handlers ----------------

func (s *Service) handleRefinerHealth(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetRefinerHealth(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGetRefinerConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetRefinerConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"config": cfg,
	})
}

func (s *Service) handleSaveRefinerConfig(w http.ResponseWriter, r *http.Request) {
	var cfg RefinerConfig
	if err := decodeRequiredJSON(r, &cfg); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	saved, err := s.SaveRefinerConfig(r.Context(), cfg)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"config": saved,
	})
}

func (s *Service) handleListRefinerItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := RefinerItemFilter{
		MediaType:   strings.TrimSpace(q.Get("media_type")),
		LibraryName: strings.TrimSpace(q.Get("library_name")),
		StorageType: strings.TrimSpace(q.Get("storage_type")),
		Search:      firstNonEmpty(q.Get("q"), q.Get("search")),
		UpgradeOnly: parseBoolQuery(q.Get("upgrade_only")),
		Refresh:     parseBoolQuery(q.Get("refresh")),
		Limit:       parseIntQuery(r, "limit", defaultPageLimit),
		Offset:      parseIntQuery(r, "offset", 0),
	}
	res, err := s.ListRefinerItems(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleListRefinerPlans(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := RefinerPlanFilter{
		ItemID: strings.TrimSpace(q.Get("item_id")),
		Status: RefinerPlanStatus(strings.TrimSpace(q.Get("status"))),
		Limit:  parseIntQuery(r, "limit", defaultPageLimit),
		Offset: parseIntQuery(r, "offset", 0),
	}
	plans, err := s.ListRefinerPlans(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"plans":  plans,
		"total":  len(plans),
	})
}

func (s *Service) handleCreateRefinerPlan(w http.ResponseWriter, r *http.Request) {
	var req CreateRefinerPlanRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	plan, err := s.CreateRefinerPlan(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"plan":   plan,
	})
}

func (s *Service) handleExecuteRefinerPlan(w http.ResponseWriter, r *http.Request) {
	planID := chi.URLParam(r, "id")
	var req RefinerExecuteRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.ExecuteRefinerPlan(r.Context(), planID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleListRefinerHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := RefinerHistoryFilter{
		PlanID: strings.TrimSpace(q.Get("plan_id")),
		ItemID: strings.TrimSpace(q.Get("item_id")),
		Limit:  parseIntQuery(r, "limit", defaultPageLimit),
		Offset: parseIntQuery(r, "offset", 0),
	}
	items, err := s.ListRefinerHistory(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  len(items),
	})
}

// ---------------- HTTP Helpers ----------------

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBodyBytes {
		return errors.New("request body too large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func decodeRequiredJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("request body is required")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBodyBytes {
		return errors.New("request body too large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("request body is empty")
	}
	return json.Unmarshal(raw, dst)
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrConfirmationRequired):
		writeErrorJSON(w, http.StatusBadRequest, "confirmation_required", err.Error())
	case errors.Is(err, ErrInvalidDedupeAction):
		writeErrorJSON(w, http.StatusBadRequest, "invalid_dedupe_action", err.Error())
	case errors.Is(err, ErrSTRMDirectDeleteForbidden):
		writeErrorJSON(w, http.StatusUnprocessableEntity, "strm_direct_delete_forbidden", err.Error())
	case errors.Is(err, ErrCrossDirMergeForbidden):
		writeErrorJSON(w, http.StatusUnprocessableEntity, "cross_dir_merge_forbidden", err.Error())
	case errors.Is(err, ErrUniqueLocalDeleteForbidden):
		writeErrorJSON(w, http.StatusUnprocessableEntity, "unique_local_delete_forbidden", err.Error())
	case errors.Is(err, ErrMissingCloud115FileID):
		writeErrorJSON(w, http.StatusUnprocessableEntity, "missing_cloud115_file_id", err.Error())
	case errors.Is(err, ErrSameSourceAndCandidate):
		writeErrorJSON(w, http.StatusUnprocessableEntity, "same_source_and_candidate", err.Error())
	case errors.Is(err, ErrLocalUploadNotSupported):
		writeErrorJSON(w, http.StatusNotImplemented, "local_upload_not_supported", err.Error())
	case errors.Is(err, ErrInvalidPlanTransition):
		writeErrorJSON(w, http.StatusConflict, "invalid_plan_transition", err.Error())
	case errors.Is(err, ErrScanInProgress):
		writeErrorJSON(w, http.StatusConflict, "scan_in_progress", err.Error())
	case errors.Is(err, ErrNotFound):
		writeErrorJSON(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidArgument):
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
	case errors.Is(err, ErrDependencyNotConfigured):
		writeErrorJSON(w, http.StatusServiceUnavailable, "dependency_not_configured", err.Error())
	default:
		writeErrorJSON(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func writeErrorJSON(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{
		"status": "error",
		"code":   errCode,
		"error":  msg,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func parseIntQuery(r *http.Request, name string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func parseOptionalInt(raw string) *int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil {
		return nil
	}
	return &v
}

func parseBoolQuery(raw string) bool {
	v := strings.TrimSpace(strings.ToLower(raw))
	return v == "1" || v == "true" || v == "yes"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
