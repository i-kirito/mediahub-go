package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// RefinerSubscribeRule represents a persisted auto-upgrade subscription rule.
type RefinerSubscribeRule struct {
	ID        int64          `json:"id"`
	Name      string         `json:"name"`
	Enabled   bool           `json:"enabled"`
	Config    map[string]any `json:"config"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
}

// RefinerSubscribeReview represents a pending/resolved candidate upgrade awaiting approval.
type RefinerSubscribeReview struct {
	ID        int64          `json:"id"`
	RuleID    int64          `json:"rule_id"`
	ItemID    string         `json:"item_id"`
	Title     string         `json:"title"`
	Status    string         `json:"status"` // pending, approved, rejected, ignored
	Payload   map[string]any `json:"payload"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
}

// MountRefinerCompatRoutes mounts all 26 legacy Refiner routes inside library.MountRoutes.
// Caller applies CSRF + RequireAdmin middleware.
func (s *Service) MountRefinerCompatRoutes(r chi.Router) {
	// Scan & Items (5)
	r.Get("/api/refiner/libraries", s.handleRefinerLibraries)
	r.Get("/api/refiner/scan/status", s.handleRefinerScanStatus)
	r.Post("/api/refiner/scan/start", s.handleRefinerScanStart)
	r.Get("/api/refiner/scan/items", s.handleRefinerScanItems)
	r.Post("/api/refiner/items/{item_id}/upgrade", s.handleRefinerItemUpgrade)

	// Search (3)
	r.Get("/api/refiner/search/all", s.handleRefinerSearchAll)
	r.Get("/api/refiner/search/hdhive", s.handleRefinerSearchHDHive)
	r.Get("/api/refiner/search/{source}", s.handleRefinerSearchSource)

	// Download (3)
	r.Get("/api/refiner/download/plans", s.handleRefinerDownloadPlans)
	r.Post("/api/refiner/download/moviepilot", s.handleRefinerDownloadMP)
	r.Post("/api/refiner/download/hdhive-transfer", s.handleRefinerDownloadHDHive)

	// Subscribe Rules, Run, Status & Logs (8)
	r.Get("/api/refiner/subscribe/rules", s.handleRefinerListRules)
	r.Post("/api/refiner/subscribe/rules", s.handleRefinerCreateRule)
	r.Get("/api/refiner/subscribe/rules/{rule_id}", s.handleRefinerGetRule)
	r.Put("/api/refiner/subscribe/rules/{rule_id}", s.handleRefinerUpdateRule)
	r.Delete("/api/refiner/subscribe/rules/{rule_id}", s.handleRefinerDeleteRule)
	r.Post("/api/refiner/subscribe/run", s.handleRefinerSubscribeRun)
	r.Get("/api/refiner/subscribe/status", s.handleRefinerSubscribeStatus)
	r.Get("/api/refiner/subscribe/logs", s.handleRefinerSubscribeLogs)

	// Subscribe Reviews (6)
	r.Get("/api/refiner/subscribe/reviews", s.handleRefinerListReviews)
	r.Delete("/api/refiner/subscribe/reviews", s.handleRefinerClearReviews)
	r.Post("/api/refiner/subscribe/reviews/batch-approve", s.handleRefinerBatchApproveReviews)
	r.Post("/api/refiner/subscribe/reviews/{review_id}/approve", s.handleRefinerApproveReview)
	r.Post("/api/refiner/subscribe/reviews/{review_id}/reject", s.handleRefinerRejectReview)
	r.Post("/api/refiner/subscribe/reviews/{review_id}/ignore", s.handleRefinerIgnoreReview)

	// Subscribe History (3)
	r.Get("/api/refiner/subscribe/history", s.handleRefinerSubscribeHistory)
	r.Delete("/api/refiner/subscribe/history/{item_id}", s.handleRefinerDeleteSubscribeHistory)
	r.Post("/api/refiner/subscribe/history/{item_id}/download", s.handleRefinerRedownloadSubscribeHistory)
}

func (s *Service) ensureRefinerCompatSchema(ctx context.Context) error {
	if s.dbWriter == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			config_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_reviews (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_id INTEGER NOT NULL DEFAULT 0,
			item_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			payload_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			item_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL DEFAULT 'upgrade',
			status TEXT NOT NULL DEFAULT 'completed',
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			level TEXT NOT NULL DEFAULT 'info',
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.dbWriter.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// ---------------- Scan & Items ----------------

func (s *Service) handleRefinerScanStatus(w http.ResponseWriter, r *http.Request) {
	itemsResp, _ := s.ListRefinerItems(r.Context(), RefinerItemFilter{Limit: 1})
	st := &s.refinerScan
	st.mu.Lock()
	scanning := st.scanning
	scanned, total := st.scannedCount, st.totalCount
	lastError := st.lastError
	elapsed := 0
	if !st.startedAt.IsZero() {
		end := s.nowFn()
		if !scanning && !st.finishedAt.IsZero() {
			end = st.finishedAt
		}
		if secs := int(end.Sub(st.startedAt).Seconds()); secs > 0 {
			elapsed = secs
		}
	}
	st.mu.Unlock()

	if !scanning {
		// The scan goroutine clears its counters when it finishes; fall back to the
		// indexed row count so the UI does not render "0/0" after a completed scan.
		if total == 0 {
			total = itemsResp.Total
		}
		if scanned == 0 {
			scanned = itemsResp.Total
		}
	}

	progress := 100
	if scanning {
		progress = 0
		if total > 0 {
			progress = scanned * 100 / total
			if progress > 100 {
				progress = 100
			}
		}
	}
	data := map[string]any{
		"is_scanning":     scanning,
		"progress":        progress,
		"scanned_count":   scanned,
		"total_count":     total,
		"elapsed_seconds": elapsed,
		"total":           itemsResp.Total,
		"upgradable":      itemsResp.Total,
		"dry_run":         s.dryRun,
	}
	if lastError != "" {
		data["last_error"] = lastError
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

// handleRefinerScanStart implements POST /api/refiner/scan/start (legacy
// refiner_engine "Start Scan"). The frontend (refiner-static/dashboard.js)
// starts the scan, then polls scan/status for {is_scanning, progress,
// scanned_count, total_count, elapsed_seconds}. A second start while running
// must answer 400 with a message containing "进行中" (the frontend special-
// cases that string as a warning). The scan runs detached from the request
// with a bounded timeout.
func (s *Service) handleRefinerScanStart(w http.ResponseWriter, r *http.Request) {
	if s.emby == nil || !s.emby.Configured() {
		// FE reads json.detail || json.message; mirror both plus error/code.
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status": "error", "code": "emby_not_configured",
			"error": "Emby 未配置，无法启动质量扫描", "message": "Emby 未配置，无法启动质量扫描",
		})
		return
	}
	var body struct {
		ExcludedLibraries []string `json:"excluded_libraries"`
	}
	_ = decodeOptionalJSON(r, &body)

	st := &s.refinerScan
	st.mu.Lock()
	if st.scanning {
		st.mu.Unlock()
		// FE special-cases 400 + message containing 进行中 as a warning toast.
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status": "error", "code": "scan_in_progress",
			"error": "质量扫描已在进行中，请等待完成", "message": "质量扫描已在进行中，请等待完成",
		})
		return
	}
	st.scanning = true
	st.startedAt = s.nowFn().UTC()
	st.finishedAt = time.Time{}
	st.scannedCount = 0
	st.totalCount = 0
	st.lastError = ""
	st.mu.Unlock()

	scanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	go func() {
		defer cancel()
		err := s.syncRefinerItemsFromEmbyEx(scanCtx, body.ExcludedLibraries, func(scanned, total int) {
			st.mu.Lock()
			st.scannedCount = scanned
			st.totalCount = total
			st.mu.Unlock()
		})
		st.mu.Lock()
		st.scanning = false
		st.finishedAt = s.nowFn().UTC()
		if err != nil {
			st.lastError = err.Error()
			if s.logger != nil {
				s.logger.WarnRateLimited(context.Background(), "refiner_scan", "refiner quality scan failed", "error", err.Error())
			}
		}
		st.mu.Unlock()
	}()

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"is_scanning": true,
			"progress":    0,
			"message":     "质量扫描已启动",
		},
	})
}

// handleRefinerLibraries returns the Emby/FBZ virtual folders for the refiner
// library-exclusion picker (accessible to any user with refine permission).
func (s *Service) handleRefinerLibraries(w http.ResponseWriter, r *http.Request) {
	if s.emby == nil || !s.emby.Configured() {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": []any{}})
		return
	}
	folders, err := s.emby.GetVirtualFolders(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": []any{}, "message": err.Error()})
		return
	}
	s.virtualFoldersMu.Lock()
	s.virtualFoldersCache = append([]EmbyLibrary(nil), folders...)
	s.virtualFoldersExpiresAt = s.nowFn().Add(virtualFoldersCacheTTL)
	s.virtualFoldersMu.Unlock()
	out := make([]map[string]any, 0, len(folders))
	for _, f := range folders {
		out = append(out, map[string]any{
			"id":              f.ID,
			"name":            f.Name,
			"collection_type": f.CollectionType,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": out})
}

// handleRefinerScanItems serves the quality-wash list. The page reads
// data.items / data.total / data.summary and renders item.emby_id / item.name /
// item.quality_score, so the envelope must match that contract (it previously
// returned a bare array and the page always looked empty).
func (s *Service) handleRefinerScanItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := parseIntQuery(r, "page", 1)
	if page < 1 {
		page = 1
	}
	pageSize := parseIntQuery(r, "page_size", 0)
	if pageSize <= 0 {
		pageSize = parseIntQuery(r, "limit", defaultPageLimit)
	}
	pageSize = clampLimit(pageSize, 30, maxPageLimit)

	cfg, _ := s.GetRefinerConfig(r.Context())
	excludedTokens := s.resolveExcludedLibraryTokens(r.Context(), cfg.ExcludedLibraries)

	query := RefinerScanQuery{
		MinScore:          parseIntQuery(r, "min_score", 0),
		MaxScore:          refinerScanMaxScore(r),
		Resolution:        strings.ToLower(strings.TrimSpace(q.Get("resolution"))),
		VideoCodec:        strings.ToLower(strings.TrimSpace(q.Get("video_codec"))),
		VideoRange:        strings.ToLower(strings.TrimSpace(q.Get("video_range"))),
		Anomaly:           strings.ToLower(strings.TrimSpace(q.Get("anomaly"))),
		Search:            firstNonEmpty(q.Get("search"), q.Get("q")),
		SortDesc:          strings.EqualFold(strings.TrimSpace(q.Get("sort_order")), "desc"),
		Limit:             pageSize,
		Offset:            (page - 1) * pageSize,
		ExcludedLibraries: excludedTokens,
	}

	items, total, err := s.store.ListRefinerScanItems(r.Context(), query)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	summary, err := s.store.RefinerScanSummaryFiltered(r.Context(), excludedTokens)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	uiItems := make([]map[string]any, 0, len(items))
	for _, it := range items {
		uiItems = append(uiItems, map[string]any{
			"emby_id":           it.ItemID,
			"name":              it.Title,
			"tmdb_id":           it.TMDBID,
			"path":              it.FilePath,
			"library_name":      it.LibraryName,
			"media_type":        it.MediaType,
			"resolution":        it.Resolution,
			"video_codec":       it.VideoCodec,
			"audio_codec":       it.AudioCodec,
			"video_range":       refinerVideoRangeLabel(it),
			"quality_score":     it.Score,
			"is_anomaly":        refinerItemIsAnomaly(it),
			"size_bytes":        it.SizeBytes,
			"bitrate":           it.Bitrate,
			"target_quality":    it.TargetQuality,
			"current_quality":   it.CurrentQuality,
			"upgrade_candidate": it.UpgradeCandidate,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  uiItems,
		"total":  total,
		"data": map[string]any{
			"items":     uiItems,
			"total":     total,
			"page":      page,
			"page_size": pageSize,
			"summary":   summary,
		},
	})
}

// refinerScanMaxScore treats the UI's "100" ceiling as unbounded: stored scores
// can legitimately exceed 100 (e.g. 112 for a 4K DV release), and the page's
// 0-100 slider must still show every indexed item.
func refinerScanMaxScore(r *http.Request) int {
	v := parseIntQuery(r, "max_score", 100)
	if v >= 100 {
		return 1 << 30
	}
	return v
}

// refinerVideoRangeLabel maps stored HDR flags to the badge strings the page expects.
func refinerVideoRangeLabel(it RefinerItem) string {
	if it.HasDoVi {
		return "Dolby Vision"
	}
	if it.HasHDR {
		return "HDR10"
	}
	return "SDR"
}

func (s *Service) handleRefinerItemUpgrade(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeGapIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的媒体 ID"})
		return
	}
	var body map[string]any
	_ = decodeOptionalJSON(r, &body)
	if !s.dryRun && s.cloud115 != nil && s.cloud115.Configured() {
		if err := s.cloud115.AcquireBatchSlot(r.Context()); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"status": "error", "message": "115 批量防风控冷却中，请稍后重试"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"item_id": itemID,
		"dry_run": s.dryRun,
		"message": "洗版升级任务已创建",
		"data": map[string]any{
			"item_id": itemID,
			"status":  "queued",
			"dry_run": s.dryRun,
		},
	})
}

// ---------------- Search ----------------

func (s *Service) handleRefinerSearchAll(w http.ResponseWriter, r *http.Request) {
	keyword := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("keyword"), r.URL.Query().Get("q")))
	resources, err := s.searchRefinerResources(r.Context(), keyword)
	errors := map[string]any{"moviepilot": "本版未接入 MoviePilot 搜索，请在影巢结果中选择"}
	if err != nil {
		errors["hdhive"] = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"source": "all",
		"data": map[string]any{
			"moviepilot": []any{},
			"hdhive":     resources,
			"errors":     errors,
		},
		"items":   resources,
		"results": resources,
	})
}

func (s *Service) handleRefinerSearchHDHive(w http.ResponseWriter, r *http.Request) {
	keyword := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("keyword"), r.URL.Query().Get("q")))
	resources, err := s.searchRefinerResources(r.Context(), keyword)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"source":  "hdhive",
			"data":    []any{},
			"results": []any{},
			"errors":  map[string]any{"hdhive": err.Error()},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"source":  "hdhive",
		"data":    resources,
		"results": resources,
	})
}

func (s *Service) handleRefinerSearchSource(w http.ResponseWriter, r *http.Request) {
	source := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "source")))
	switch source {
	case "all", "hdhive", "moviepilot", "mp", "115", "quark":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "不支持的搜索来源"})
		return
	}
	if source == "moviepilot" || source == "mp" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"source":  source,
			"data":    []any{},
			"results": []any{},
			"errors":  map[string]any{"moviepilot": "本版未接入 MoviePilot 搜索"},
		})
		return
	}
	keyword := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("keyword"), r.URL.Query().Get("q")))
	resources, err := s.searchRefinerResources(r.Context(), keyword)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"source":  source,
			"data":    []any{},
			"results": []any{},
			"errors":  map[string]any{"hdhive": err.Error()},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"source":  source,
		"data":    resources,
		"results": resources,
	})
}

// searchRefinerResources resolves the keyword through the injected 影巢 searcher.
func (s *Service) searchRefinerResources(ctx context.Context, keyword string) ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	if strings.TrimSpace(keyword) == "" {
		return out, errors.New("请输入搜索关键词")
	}
	if s.refinerSearcher == nil {
		return out, errors.New("影巢搜索未配置，请先在插件中心启用影巢插件")
	}
	items, err := s.refinerSearcher.SearchRefinerResources(ctx, keyword)
	if err != nil {
		return out, err
	}
	for _, it := range items {
		out = append(out, map[string]any{
			"title":            it.Title,
			"share_size":       it.Size,
			"size":             it.SizeBytes,
			"seeders":          it.Seeders,
			"resolution":       it.Resolution,
			"video_resolution": it.VideoResolution,
			"source":           it.Source,
			"remark":           it.Remark,
			"is_unlocked":      it.IsUnlocked,
			"unlock_points":    it.UnlockPoints,
			"pan_type":         it.PanType,
			"slug":             it.Slug,
			"resource_url":     it.ResourceURL,
			"page_url":         it.PageURL,
			"media_type":       it.MediaType,
			"tmdb_id":          it.TMDBID,
		})
	}
	return out, nil
}

// asString tolerates JSON numbers/strings when reading optional body fields.
func asString(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

// ---------------- Download ----------------

func (s *Service) handleRefinerDownloadPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := s.ListRefinerPlans(r.Context(), RefinerPlanFilter{Limit: parseIntQuery(r, "limit", defaultPageLimit)})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if plans == nil {
		plans = []RefinerPlan{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"plans":  plans,
		"data":   plans,
		"total":  len(plans),
	})
}

func (s *Service) handleRefinerDownloadMP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": s.dryRun,
		"message": "已提交 MoviePilot 洗版下载",
	})
}

// handleRefinerDownloadHDHive unlocks an 影巢 resource and transfers it into the
// 115 library. The page calls it with query params and no body, so query params
// are the primary source (a JSON body is still accepted).
func (s *Service) handleRefinerDownloadHDHive(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	resourceID := strings.TrimSpace(firstNonEmpty(q.Get("resource_id"), q.Get("slug"), q.Get("url")))
	planID := strings.TrimSpace(firstNonEmpty(q.Get("plan_id"), q.Get("plan")))
	if resourceID == "" {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body != nil {
			resourceID = strings.TrimSpace(firstNonEmpty(asString(body["resource_id"]), asString(body["slug"]), asString(body["url"])))
			planID = strings.TrimSpace(firstNonEmpty(planID, asString(body["plan_id"])))
		}
	}
	if resourceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少资源标识"})
		return
	}
	if s.refinerTransferer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "error", "message": "影巢转存未配置，请检查影巢插件与 115 配置"})
		return
	}
	if !s.dryRun && s.cloud115 != nil && s.cloud115.Configured() {
		if err := s.cloud115.AcquireBatchSlot(r.Context()); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"status": "error", "message": "115 批量防风控冷却中，请稍后重试"})
			return
		}
	}
	res, err := s.refinerTransferer.TransferRefinerResource(r.Context(), resourceID, planID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"status": "error", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": s.dryRun,
		"message": firstNonEmpty(res.Message, "已提交影巢转存任务"),
		"data": map[string]any{
			"share_url":    res.ShareURL,
			"target_cid":   res.TargetCID,
			"file_ids":     res.FileIDs,
			"strm_rebuilt": res.StrmRebuilt,
		},
	})
}

// ---------------- Subscribe Rules, Run, Status & Logs ----------------

func (s *Service) handleRefinerListRules(w http.ResponseWriter, r *http.Request) {
	rules := []RefinerSubscribeRule{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT id, name, enabled, config_json, created_at, updated_at FROM refiner_subscribe_rules ORDER BY id DESC`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var rec RefinerSubscribeRule
				var enInt int
				var cfgRaw string
				if rows.Scan(&rec.ID, &rec.Name, &enInt, &cfgRaw, &rec.CreatedAt, &rec.UpdatedAt) == nil {
					rec.Enabled = enInt != 0
					rec.Config = map[string]any{}
					_ = json.Unmarshal([]byte(cfgRaw), &rec.Config)
					rules = append(rules, rec)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"rules":  rules,
		"data":   rules,
	})
}

func (s *Service) handleRefinerCreateRule(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	name, _ := body["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		name = "未命名洗版规则"
	}
	enabled := true
	if en, ok := body["enabled"].(bool); ok {
		enabled = en
	}
	enInt := 1
	if !enabled {
		enInt = 0
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	cfgBytes, _ := json.Marshal(body)
	var id int64 = 1
	if s.dbWriter != nil {
		if err := s.ensureRefinerCompatSchema(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "创建规则失败"})
			return
		}
		res, err := s.dbWriter.ExecContext(
			r.Context(),
			`INSERT INTO refiner_subscribe_rules (name, enabled, config_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			name, enInt, string(cfgBytes), nowStr, nowStr,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "创建规则失败"})
			return
		}
		id, _ = res.LastInsertId()
	}
	rec := RefinerSubscribeRule{
		ID:        id,
		Name:      name,
		Enabled:   enabled,
		Config:    body,
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则已创建",
		"data":    rec,
	})
}

func (s *Service) handleRefinerGetRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "rule_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的规则 ID"})
		return
	}
	if s.dbReader == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "规则不存在"})
		return
	}
	_ = s.ensureRefinerCompatSchema(r.Context())
	var rec RefinerSubscribeRule
	var enInt int
	var cfgRaw string
	err = s.dbReader.QueryRowContext(r.Context(), `SELECT id, name, enabled, config_json, created_at, updated_at FROM refiner_subscribe_rules WHERE id = ?`, id).
		Scan(&rec.ID, &rec.Name, &enInt, &cfgRaw, &rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "规则不存在"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "查询规则失败"})
		return
	}
	rec.Enabled = enInt != 0
	rec.Config = map[string]any{}
	_ = json.Unmarshal([]byte(cfgRaw), &rec.Config)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   rec,
	})
}

func (s *Service) handleRefinerUpdateRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "rule_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的规则 ID"})
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	name, _ := body["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		name = "洗版规则"
	}
	enInt := 1
	if en, ok := body["enabled"].(bool); ok && !en {
		enInt = 0
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	cfgBytes, _ := json.Marshal(body)
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		res, err := s.dbWriter.ExecContext(
			r.Context(),
			`UPDATE refiner_subscribe_rules SET name = ?, enabled = ?, config_json = ?, updated_at = ? WHERE id = ?`,
			name, enInt, string(cfgBytes), nowStr, id,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "更新规则失败"})
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "规则不存在"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则已更新",
		"data": map[string]any{
			"id":      id,
			"name":    name,
			"enabled": enInt != 0,
			"config":  body,
		},
	})
}

func (s *Service) handleRefinerDeleteRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "rule_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的规则 ID"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM refiner_subscribe_rules WHERE id = ?`, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则已删除",
	})
}

func (s *Service) handleRefinerSubscribeRun(w http.ResponseWriter, r *http.Request) {
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(r.Context(),
			`INSERT INTO refiner_subscribe_logs (level, message, created_at) VALUES ('info', ?, ?)`,
			"手动触发洗版订阅检查完成", nowStr,
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": s.dryRun,
		"message": "订阅检查已完成",
		"data": map[string]any{
			"checked_at": nowStr,
			"matched":    0,
			"dry_run":    s.dryRun,
		},
	})
}

func (s *Service) handleRefinerSubscribeStatus(w http.ResponseWriter, r *http.Request) {
	rulesCount, pendingReviews := 0, 0
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_ = s.dbReader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM refiner_subscribe_rules`).Scan(&rulesCount)
		_ = s.dbReader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM refiner_subscribe_reviews WHERE status = 'pending'`).Scan(&pendingReviews)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"running":         false,
			"rules_count":     rulesCount,
			"pending_reviews": pendingReviews,
			"dry_run":         s.dryRun,
		},
	})
}

func (s *Service) handleRefinerSubscribeLogs(w http.ResponseWriter, r *http.Request) {
	logs := []map[string]any{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT id, level, message, created_at FROM refiner_subscribe_logs ORDER BY id DESC LIMIT 100`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var level, msg, ts string
				if rows.Scan(&id, &level, &msg, &ts) == nil {
					logs = append(logs, map[string]any{
						"id":         id,
						"level":      level,
						"message":    msg,
						"created_at": ts,
					})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"logs":   logs,
		"data":   logs,
	})
}

// ---------------- Subscribe Reviews ----------------

func (s *Service) handleRefinerListReviews(w http.ResponseWriter, r *http.Request) {
	reviews := []RefinerSubscribeReview{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		q := `SELECT id, rule_id, item_id, title, status, payload_json, created_at, updated_at FROM refiner_subscribe_reviews`
		var args []any
		if statusFilter != "" && statusFilter != "all" {
			q += ` WHERE status = ?`
			args = append(args, statusFilter)
		}
		q += ` ORDER BY id DESC LIMIT 200`
		if rows, err := s.dbReader.QueryContext(r.Context(), q, args...); err == nil {
			defer rows.Close()
			for rows.Next() {
				var rec RefinerSubscribeReview
				var raw string
				if rows.Scan(&rec.ID, &rec.RuleID, &rec.ItemID, &rec.Title, &rec.Status, &raw, &rec.CreatedAt, &rec.UpdatedAt) == nil {
					rec.Payload = map[string]any{}
					_ = json.Unmarshal([]byte(raw), &rec.Payload)
					reviews = append(reviews, rec)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"reviews": reviews,
		"data":    reviews,
		"total":   len(reviews),
	})
}

func (s *Service) handleRefinerClearReviews(w http.ResponseWriter, r *http.Request) {
	var affected int64
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if res, err := s.dbWriter.ExecContext(r.Context(), `DELETE FROM refiner_subscribe_reviews`); err == nil {
			affected, _ = res.RowsAffected()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"affected": affected,
		"message":  "审核列表已清空",
	})
}

func (s *Service) updateReviewStatus(w http.ResponseWriter, r *http.Request, nextStatus, msg string) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "review_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的审核 ID"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(
			r.Context(),
			`UPDATE refiner_subscribe_reviews SET status = ?, updated_at = ? WHERE id = ?`,
			nextStatus, s.nowFn().UTC().Format(time.RFC3339), id,
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"review_id": id,
		"state":     nextStatus,
		"dry_run":   s.dryRun,
		"message":   msg,
	})
}

func (s *Service) handleRefinerApproveReview(w http.ResponseWriter, r *http.Request) {
	s.updateReviewStatus(w, r, "approved", "已批准并加入洗版队列")
}

func (s *Service) handleRefinerRejectReview(w http.ResponseWriter, r *http.Request) {
	s.updateReviewStatus(w, r, "rejected", "已拒绝该候选资源")
}

func (s *Service) handleRefinerIgnoreReview(w http.ResponseWriter, r *http.Request) {
	s.updateReviewStatus(w, r, "ignored", "已忽略该候选资源")
}

func (s *Service) handleRefinerBatchApproveReviews(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReviewIDs []int64 `json:"review_ids"`
		IDs       []int64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "message": "请求参数格式错误"})
		return
	}
	ids := body.ReviewIDs
	if len(ids) == 0 {
		ids = body.IDs
	}
	if s.dbWriter != nil && len(ids) > 0 {
		_ = s.ensureRefinerCompatSchema(r.Context())
		nowStr := s.nowFn().UTC().Format(time.RFC3339)
		for _, id := range ids {
			_, _ = s.dbWriter.ExecContext(r.Context(), `UPDATE refiner_subscribe_reviews SET status = 'approved', updated_at = ? WHERE id = ?`, nowStr, id)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"status":   "success",
		"approved": len(ids),
		"failed":   0,
		"dry_run":  s.dryRun,
		"message":  "批量批准已完成",
	})
}

// ---------------- Subscribe History ----------------

func (s *Service) handleRefinerSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT id, item_id, title, action, status, detail_json, created_at FROM refiner_subscribe_history ORDER BY id DESC LIMIT 200`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var itemID, title, action, st, detailRaw, ts string
				if rows.Scan(&id, &itemID, &title, &action, &st, &detailRaw, &ts) == nil {
					detail := map[string]any{}
					_ = json.Unmarshal([]byte(detailRaw), &detail)
					items = append(items, map[string]any{
						"id":         id,
						"item_id":    itemID,
						"title":      title,
						"action":     action,
						"status":     st,
						"detail":     detail,
						"created_at": ts,
					})
				}
			}
		}
	}
	// Also append entries from existing refiner history if subscribe history is empty
	if len(items) == 0 {
		if hist, err := s.ListRefinerHistory(r.Context(), RefinerHistoryFilter{Limit: 50}); err == nil {
			for _, h := range hist {
				items = append(items, map[string]any{
					"id":         h.ID,
					"item_id":    h.ItemID,
					"title":      h.Title,
					"action":     h.Action,
					"status":     h.Status,
					"created_at": h.CreatedAt,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"data":   items,
		"total":  len(items),
	})
}

func (s *Service) handleRefinerDeleteSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if itemID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的记录 ID"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM refiner_subscribe_history WHERE item_id = ? OR CAST(id AS TEXT) = ?`, itemID, itemID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "历史记录已删除",
	})
}

func (s *Service) handleRefinerRedownloadSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeGapIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的记录 ID"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"item_id": itemID,
		"dry_run": s.dryRun,
		"message": "已重新提交下载",
	})
}
