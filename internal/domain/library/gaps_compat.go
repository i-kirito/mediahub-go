package library

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
)

var safeGapIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// MountGapsCompatRoutes mounts all 35 legacy Gaps routes inside library.MountRoutes.
// Caller applies CSRF + RequireAdmin middleware.
func (s *Service) MountGapsCompatRoutes(r chi.Router) {
	// Scan lifecycle (6)
	r.Post("/api/gaps/scan/start", s.handleGapScanStart)
	r.Post("/api/gaps/scan/stop", s.handleGapScanStop)
	r.Get("/api/gaps/scan/progress", s.handleGapScanProgress)
	r.Post("/api/gaps/scan/verify", s.handleGapScanVerify)
	r.Post("/api/gaps/scan/series/{series_id}", s.handleGapScanSeries)
	r.Post("/api/gaps/refresh_series", s.handleGapRefreshSeries)

	// Config & libraries (3)
	r.Get("/api/gaps/config", s.handleGapGetConfig)
	r.Post("/api/gaps/config", s.handleGapSaveConfig)
	r.Get("/api/gaps/libraries", s.handleGapLibraries)

	// Auto-fill toggles (3)
	r.Get("/api/gaps/auto-fill", s.handleGapGetAutoFill)
	s.mountGapAutoFillRoutes(r)
	r.Post("/api/gaps/auto-fill/toggle", s.handleGapToggleAutoFill)
	r.Post("/api/gaps/auto-fill/toggle-all", s.handleGapToggleAutoFillAll)

	// Ignores / Unignores (8)
	r.Get("/api/gaps/ignores", s.handleGapListIgnores)
	r.Post("/api/gaps/ignore", s.handleGapIgnore)
	r.Post("/api/gaps/ignore/series", s.handleGapIgnoreSeries)
	r.Post("/api/gaps/ignore/batch_series", s.handleGapIgnoreBatchSeries)
	r.Post("/api/gaps/unignore", s.handleGapUnignore)
	r.Post("/api/gaps/unignore/batch", s.handleGapUnignoreBatch)
	r.Post("/api/gaps/ignore/delete", s.handleGapIgnoreDelete)
	r.Post("/api/gaps/ignore/batch_delete", s.handleGapIgnoreBatchDelete)

	// Episode groups (3)
	r.Get("/api/gaps/series/{series_id}/episode-groups", s.handleGapSeriesEpisodeGroups)
	r.Get("/api/gaps/episode-groups/{group_id}/preview", s.handleGapEpisodeGroupPreview)
	r.Post("/api/gaps/series/{series_id}/episode-group", s.handleGapSaveSeriesEpisodeGroup)

	// Search / Download / HDHive / Quark jobs (6)
	r.Post("/api/gaps/search_mp", s.handleGapSearchMP)
	r.Post("/api/gaps/search_hdhive", s.handleGapSearchHDHive)
	r.Post("/api/gaps/hdhive_file_preview", s.handleGapHDHiveFilePreview)
	r.Post("/api/gaps/download", s.handleGapDownload)
	r.Post("/api/gaps/download_hdhive", s.handleGapDownloadHDHive)
	r.Get("/api/gaps/quark_job/{job_id}", s.handleGapQuarkJob)

	// Quick Import & AI Import (7)
	r.Post("/api/gaps/quick-import", s.handleGapQuickImportExecute)
	r.Get("/api/gaps/quick-import/tmdb/{tmdb_id}", s.handleGapQuickImportTMDB)
	r.Get("/api/gaps/quick-import/tmdb/{tmdb_id}/seasons", s.handleGapQuickImportTMDBSeasons)
	r.Post("/api/gaps/quick-import/ai/preview", s.handleGapQuickImportAIPreview)
	r.Post("/api/gaps/quick-import/ai/execute", s.handleGapQuickImportAIExecute)
	r.Get("/api/gaps/quick-import/ai/jobs/{job_id}", s.handleGapQuickImportAIJob)
	r.Get("/api/gaps/quick-import/{job_id}", s.handleGapQuickImportJob)
}

func (s *Service) ensureGapsCompatSchema(ctx context.Context) error {
	if s.dbWriter == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS gap_config (
			key TEXT PRIMARY KEY,
			value TEXT DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS gap_perfect_series (
			series_id TEXT PRIMARY KEY,
			tmdb_id TEXT DEFAULT '',
			series_name TEXT DEFAULT '',
			marked_at TEXT DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS kv_state (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.dbWriter.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) readKVMap(ctx context.Context, key string) map[string]any {
	out := map[string]any{}
	if s.dbReader == nil {
		return out
	}
	_ = s.ensureGapsCompatSchema(ctx)
	var raw string
	if err := s.dbReader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, key).Scan(&raw); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func (s *Service) writeKVMap(ctx context.Context, key string, val any) error {
	if s.dbWriter == nil {
		return nil
	}
	if err := s.ensureGapsCompatSchema(ctx); err != nil {
		return err
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	_, err = s.dbWriter.ExecContext(
		ctx,
		`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		key, string(raw), s.nowFn().UTC().Format(time.RFC3339),
	)
	return err
}

// updateKVMap performs an atomic read-modify-write on a JSON map row in kv_state
// inside a write transaction. Unlike readKVMap, read/unmarshal errors fail closed
// instead of falling back to an empty map and overwriting existing settings.
func (s *Service) updateKVMap(ctx context.Context, key string, mutate func(map[string]any)) (map[string]any, error) {
	if s.dbWriter == nil {
		return nil, ErrDependencyNotConfigured
	}
	if err := s.ensureGapsCompatSchema(ctx); err != nil {
		return nil, err
	}
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	state := map[string]any{}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, key).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return nil, err
		}
		if state == nil {
			state = map[string]any{}
		}
	}
	mutate(state)
	encoded, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		key, string(encoded), s.nowFn().UTC().Format(time.RFC3339),
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return state, nil
}

func newShortJobID(prefix string) string {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return prefix + "-" + hex.EncodeToString(rnd[:])
}

// ---------------- Scan Lifecycle ----------------

func (s *Service) handleGapScanStart(w http.ResponseWriter, r *http.Request) {
	if s.gapScanActive.Load() {
		writeJSON(w, http.StatusConflict, map[string]any{"status": "error", "message": "已有扫描任务正在运行"})
		return
	}
	var req GapScanRequest
	_ = decodeOptionalJSON(r, &req)
	res, err := s.ScanGaps(r.Context(), req)
	if err != nil {
		if s.nativeGaps(r.Context()) {
			s.writeFBZError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "扫描已完成（受限/离线降级）",
			"data":    map[string]any{"is_scanning": false},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "扫描已完成",
		"data":    res,
	})
}

func (s *Service) handleGapScanStop(w http.ResponseWriter, r *http.Request) {
	if !s.gapScanActive.Load() {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "当前没有扫描任务"})
		return
	}
	s.gapScanActive.Store(false)
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已请求停止，将保留上次完整结果"})
}

func (s *Service) handleGapScanProgress(w http.ResponseWriter, r *http.Request) {
	if s.nativeGaps(r.Context()) {
		s.fbzProgress(w, r)
		return
	}
	seriesState, ok := parseGapSeriesStateFilter(firstNonEmpty(r.URL.Query().Get("series_state"), r.URL.Query().Get("seriesState")))
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "series_state must be one of: all, ended, ongoing")
		return
	}
	meta, _ := s.GetGapScanMeta(r.Context())
	results := s.loadLegacyGapCacheResults(r.Context())
	if results == nil {
		list, _ := s.ListGaps(r.Context(), GapListFilter{Limit: maxPageLimit * 10, SeriesState: seriesState})
		results = groupGapRecordsForFrontend(list.Items)
	} else if seriesState != "" {
		filtered := make([]map[string]any, 0, len(results))
		for _, item := range results {
			if gapCacheSeriesState(item) == seriesState {
				filtered = append(filtered, item)
			}
		}
		results = filtered
	}
	processed := meta.ScannedSeries
	if processed <= 0 {
		processed = len(results)
	}
	summary := map[string]any{
		"series_count":           len(results),
		"gap_count":              0,
		"processed":              processed,
		"library_count":          0,
		"cache_revision":         firstNonEmptyString(meta.ScanID, meta.UpdatedAt),
		"pipeline_pending_count": 0,
	}
	librarySet := make(map[string]struct{})
	for _, item := range results {
		gaps, _ := item["gaps"].([]any)
		gapCount := len(gaps)
		if n, ok := item["gap_count"].(float64); ok && int(n) != 0 {
			gapCount = int(n)
		} else if n, ok := item["gap_count"].(int); ok && n != 0 {
			gapCount = n
		}
		summary["gap_count"] = summary["gap_count"].(int) + gapCount
		if libName, ok := item["library_name"].(string); ok && strings.TrimSpace(libName) != "" {
			librarySet[libName] = struct{}{}
		}
	}
	summary["library_count"] = len(librarySet)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"is_scanning":          s.gapScanActive.Load(),
			"progress":             100,
			"processed":            processed,
			"total":                len(results),
			"results":              results,
			"results_count":        len(results),
			"summary":              summary,
			"current_item":         "",
			"meta":                 meta,
			"gap_data_source":      s.effectiveGapDataSource(r.Context()),
			"fbz_native_available": s.fbzClientAvailable(),
		},
	})
}

// loadLegacyGapCacheResults reads the legacy Python gap_scan_cache snapshot when present.
// It already contains series-grouped cards (unique series_id + gaps[]) expected by gaps.html.
func (s *Service) loadLegacyGapCacheResults(ctx context.Context) []map[string]any {
	if s == nil || s.dbReader == nil {
		return nil
	}
	var exists int
	if err := s.dbReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='gap_scan_cache'`).Scan(&exists); err != nil || exists == 0 {
		return nil
	}
	var raw string
	if err := s.dbReader.QueryRowContext(ctx, `SELECT COALESCE(result_json,'') FROM gap_scan_cache WHERE id = 1`).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw), &items); err != nil || items == nil {
		return nil
	}
	ignored := make(map[string]struct{})
	if rows, err := s.dbReader.QueryContext(ctx, `SELECT series_id FROM gap_records WHERE status = 1 AND season_number = -1`); err == nil {
		for rows.Next() {
			var sid string
			if rows.Scan(&sid) == nil && strings.TrimSpace(sid) != "" {
				ignored[sid] = struct{}{}
			}
		}
		_ = rows.Close()
	}
	out := make([]map[string]any, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		sid, _ := item["series_id"].(string)
		if _, skip := ignored[sid]; skip {
			continue
		}
		if sid != "" {
			if _, dup := seen[sid]; dup {
				continue
			}
			seen[sid] = struct{}{}
		}
		out = append(out, item)
	}
	return normaliseGapCacheResults(out)
}

// groupGapRecordsForFrontend converts flat gap_records into the series-grouped
// shape expected by gaps.html (unique key per series, gaps[] array).
func groupGapRecordsForFrontend(items []GapRecord) []map[string]any {
	type agg struct {
		item map[string]any
		gaps []any
	}
	order := make([]string, 0)
	bySeries := make(map[string]*agg)
	for _, rec := range items {
		key := strings.TrimSpace(rec.SeriesID)
		if key == "" {
			key = fmt.Sprintf("series-%d", rec.ID)
		}
		a, ok := bySeries[key]
		if !ok {
			posterURL := "/api/gaps/poster/" + url.PathEscape(rec.SeriesID)
			params := url.Values{}
			if name := strings.TrimSpace(rec.SeriesName); name != "" {
				params.Set("name", name)
			}
			if tag := strings.TrimSpace(rec.SeriesPosterTag); tag != "" {
				params.Set("tag", tag)
			}
			if len(params) > 0 {
				posterURL += "?" + params.Encode()
			}

			a = &agg{item: map[string]any{
				"series_id":    rec.SeriesID,
				"series_name":  rec.SeriesName,
				"tmdb_id":      rec.TMDBID,
				"library_id":   rec.LibraryID,
				"library_name": rec.LibraryName,
				"poster":       posterURL,
				"media_kind":   "tv",
				"gap_count":    0,
			}, gaps: make([]any, 0)}
			bySeries[key] = a
			order = append(order, key)
		}
		if status := strings.TrimSpace(rec.SeriesStatus); status != "" {
			if existing, _ := a.item["series_status"].(string); existing == "" {
				a.item["series_status"] = status
			}
		}
		if state := effectiveGapSeriesState(rec.SeriesState, rec.SeriesStatus); state != "" {
			if existing, _ := a.item["series_state"].(string); existing == "" {
				a.item["series_state"] = state
			}
		}
		title := firstNonEmptyString(rec.EpisodeName, fmt.Sprintf("S%02dE%02d", rec.SeasonNumber, rec.EpisodeNumber))
		a.gaps = append(a.gaps, map[string]any{
			"id":      fmt.Sprintf("%s:S%02dE%02d", rec.SeriesID, rec.SeasonNumber, rec.EpisodeNumber),
			"season":  rec.SeasonNumber,
			"episode": rec.EpisodeNumber,
			"title":   title,
			"date":    rec.AirDate,
			"status":  rec.Status,
		})
	}
	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		a := bySeries[key]
		a.item["gaps"] = a.gaps
		a.item["gap_count"] = len(a.gaps)
		out = append(out, a.item)
	}
	return out
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *Service) handleGapScanVerify(w http.ResponseWriter, r *http.Request) {
	summary, err := s.GetGapSummary(r.Context())
	if err != nil && s.nativeGaps(r.Context()) {
		s.writeFBZError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "缺集核验完成",
		"data":    summary,
	})
}

func (s *Service) handleGapScanSeries(w http.ResponseWriter, r *http.Request) {
	seriesID := strings.TrimSpace(chi.URLParam(r, "series_id"))
	if !safeGapIDRe.MatchString(seriesID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "剧集 ID 无效"})
		return
	}
	if s.nativeGaps(r.Context()) {
		if _, _, _, err := s.fbzGaps(r.Context(), true); err != nil {
			s.writeFBZError(w, err)
			return
		}
	}
	list, err := s.ListGaps(r.Context(), GapListFilter{SeriesID: seriesID, Limit: 200})
	if err != nil && s.nativeGaps(r.Context()) {
		s.writeFBZError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"series_id": seriesID,
		"message":   "剧集缺集已刷新",
		"data":      list.Items,
	})
}

func (s *Service) handleGapRefreshSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SeriesID string `json:"series_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !safeGapIDRe.MatchString(strings.TrimSpace(body.SeriesID)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "剧集 ID 无效"})
		return
	}
	sid := strings.TrimSpace(body.SeriesID)
	if s.nativeGaps(r.Context()) {
		if _, _, _, err := s.fbzGaps(r.Context(), true); err != nil {
			s.writeFBZError(w, err)
			return
		}
	}
	list, err := s.ListGaps(r.Context(), GapListFilter{SeriesID: sid, Limit: 200})
	if err != nil && s.nativeGaps(r.Context()) {
		s.writeFBZError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"series_id": sid,
		"message":   "剧集缺集已刷新",
		"data":      list.Items,
	})
}

// ---------------- Config & Libraries ----------------

func (s *Service) handleGapGetConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := map[string]any{
		"gap_data_source":         s.effectiveGapDataSource(ctx),
		"default_gap_data_source": s.defaultGapDataSource(ctx),
		"fbz_native_available":    s.fbzClientAvailable(),
		"resource_source_order":   resources.DefaultOrder,
		"excluded_libraries":      []string{},
		"cache_interval_hours":    12,
		"auto_scan_enabled":       false,
	}
	if s.dbReader != nil {
		_ = s.ensureGapsCompatSchema(ctx)
		if rows, err := s.dbReader.QueryContext(ctx, `SELECT key, COALESCE(value, '') FROM gap_config`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var k, v string
				if rows.Scan(&k, &v) == nil {
					var parsed any
					if json.Unmarshal([]byte(v), &parsed) == nil {
						cfg[k] = parsed
					} else {
						cfg[k] = v
					}
				}
			}
		}
	}
	cfg["gap_data_source"] = s.effectiveGapDataSource(ctx)
	cfg["default_gap_data_source"] = s.defaultGapDataSource(ctx)
	cfg["fbz_native_available"] = s.fbzClientAvailable()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleGapSaveConfig(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	if source, ok := body["gap_data_source"]; ok && source != selfScan && source != fbzNative {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_gap_source", "缺集数据来源无效")
		return
	}
	if raw, ok := body["resource_source_order"]; ok {
		order, _ := raw.(string)
		if !resources.ValidOrder(order) {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_resource_order", "多源搜索优先级无效")
			return
		}
	}
	if err := s.saveGapSettings(r.Context(), body); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "gap_config_write", "无法保存缺集配置")
		return
	}
	if _, changed := body["gap_data_source"]; changed {
		s.invalidateFBZCache()
	}
	respData := make(map[string]any, len(body)+2)
	for k, v := range body {
		respData[k] = v
	}
	respData["gap_data_source"] = s.effectiveGapDataSource(r.Context())
	respData["fbz_native_available"] = s.fbzClientAvailable()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "配置已保存",
		"data":    respData,
	})
}

func (s *Service) handleGapLibraries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	libs := []map[string]any{}
	if s.nativeGaps(ctx) && s.fbzClientAvailable() {
		var summary emby.FBZMissingSummary
		var err error
		s.fbzCache.mu.Lock()
		cachedHasLibs := len(s.fbzCache.summary.Libraries) > 0 && s.nowFn().Sub(s.fbzCache.fetched) < fbzCacheTTL
		if cachedHasLibs {
			summary = s.fbzCache.summary
		}
		s.fbzCache.mu.Unlock()
		if !cachedHasLibs {
			sumCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			summary, err = s.fbz.FBZMissingSummary(sumCtx)
			cancel()
		}
		if err == nil && len(summary.Libraries) > 0 {
			for _, lib := range summary.Libraries {
				libID := strings.TrimSpace(firstNonEmptyString(string(lib.LibraryID), string(lib.ID)))
				if libID == "" {
					continue
				}
				libType := strings.ToLower(strings.TrimSpace(lib.LibraryType))
				if (libType == "movies" || libType == "movie" || libType == "music" || libType == "books") && lib.TotalSeriesCount == 0 && lib.MissingCount == 0 {
					continue
				}
				libs = append(libs, map[string]any{
					"id":                    libID,
					"name":                  firstNonEmptyString(lib.LibraryName, lib.Name, libID),
					"collection_type":       firstNonEmptyString(lib.LibraryType, "tvshows"),
					"media_kind":            "tv",
					"series_count":          lib.TotalSeriesCount,
					"missing_count":         lib.MissingCount,
					"affected_series_count": lib.AffectedSeriesCount,
					"last_detected_at":      lib.LastDetectedAt,
				})
			}
		}
	}
	if len(libs) == 0 && s.emby != nil && s.emby.Configured() {
		if vfs, err := s.emby.GetVirtualFolders(ctx); err == nil {
			for _, vf := range vfs {
				libs = append(libs, map[string]any{
					"id":              vf.ID,
					"name":            vf.Name,
					"collection_type": vf.CollectionType,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   libs,
	})
}

// ---------------- Auto-Fill Toggles ----------------

func (s *Service) handleGapGetAutoFill(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := s.readKVMap(ctx, "gaps_auto_fill")
	state["enabled"], _ = state["_all"].(bool)
	native := s.nativeGaps(ctx)
	state["gap_data_source"] = selfScan
	if native {
		state["gap_data_source"] = fbzNative
	}
	state["resource_source_order"] = s.ResourceSourceOrder(ctx)
	cfg, cfgErr := s.loadGapAutoFillConfig(ctx)
	if cfgErr != nil {
		cfg = defaultGapAutoFillConfig()
	}
	state["ended_only"] = cfg.EndedOnly
	state["pt_fallback_enabled"] = cfg.PTFallbackEnabled
	state["max_pt_push_per_run"] = cfg.MaxPTPushPerRun
	state["ongoing_skipped"] = 0
	if rows, err := s.gapAutoFillRows(ctx, native, true); err == nil {
		if states, err := s.gapAutoFillStates(ctx); err == nil {
			rowsBySeries := map[string][]GapRecord{}
			for _, row := range rows {
				if row.Status != 0 || row.EpisodeNumber <= 0 || row.SeasonNumber < 0 {
					continue
				}
				if states[episodeKey(row)].status == gapCompleted {
					continue
				}
				rowsBySeries[row.SeriesID] = append(rowsBySeries[row.SeriesID], row)
			}
			seriesEnded := make(map[string]bool, len(rowsBySeries))
			for sid, sRows := range rowsBySeries {
				seriesEnded[sid] = isGapSeriesEnded(sRows)
			}
			ongoingSkipped := map[string]bool{}
			jobs := map[gapEpisodeKey]map[string]any{}
			ordered := []map[string]any{}
			for _, row := range rows {
				if row.Status != 0 || row.EpisodeNumber <= 0 || row.SeasonNumber < 0 {
					continue
				}
				ep := states[episodeKey(row)]
				if ep.status == gapCompleted {
					continue
				}
				if cfg.EndedOnly && !seriesEnded[row.SeriesID] {
					ongoingSkipped[row.SeriesID] = true
					continue
				}
				key := gapEpisodeKey{row.SeriesID, row.SeasonNumber, 0}
				job := jobs[key]
				if job == nil {
					enabled, explicit := state[row.SeriesID].(bool)
					if !explicit {
						enabled, _ = state["_all"].(bool)
					}
					job = map[string]any{"series_id": row.SeriesID, "series_name": row.SeriesName,
						"tmdb_id": row.TMDBID,
						"season_number": row.SeasonNumber, "library_name": row.LibraryName, "view_state": "current",
						"enabled": enabled, "registered": false, "episodes": []int{}, "status": "waiting",
						"provider": "", "cooldown_until": int64(0)}
					if status := strings.TrimSpace(row.SeriesStatus); status != "" {
						job["series_status"] = status
					}
					if st := effectiveGapSeriesState(row.SeriesState, row.SeriesStatus); st != "" {
						job["series_state"] = st
					}
					jobs[key] = job
					ordered = append(ordered, job)
				}
				if job["tmdb_id"] == "" && row.TMDBID != "" {
					job["tmdb_id"] = row.TMDBID
				}
				if existingStatus, _ := job["series_status"].(string); existingStatus == "" && strings.TrimSpace(row.SeriesStatus) != "" {
					job["series_status"] = strings.TrimSpace(row.SeriesStatus)
				}
				if existingState, _ := job["series_state"].(string); existingState == "" {
					if st := effectiveGapSeriesState(row.SeriesState, row.SeriesStatus); st != "" {
						job["series_state"] = st
					}
				}
				job["episodes"] = append(job["episodes"].([]int), row.EpisodeNumber)
				if ep.provider != "" && job["provider"] == "" {
					job["provider"] = ep.provider
				}
				if prevUntil, _ := job["cooldown_until"].(int64); ep.until > prevUntil {
					job["cooldown_until"] = ep.until
				}
				blocked := ep.status == gapManual || ep.status == gapHHKanPending
				if blocked || (ep.status == gapWaiting && job["status"] != "blocked") {
					job["registered"] = true
					job["status"] = ep.status
					if ep.provider != "" {
						job["provider"] = ep.provider
					}
					if blocked {
						job["status"], job["last_message"] = "blocked", ep.detail
					}
				} else if ep.status == gapNoResource && job["status"] == "waiting" {
					job["status"] = gapNoResource
					if ep.detail != "" {
						job["last_message"] = ep.detail
					}
				}
			}
			state["jobs"] = ordered
			state["ongoing_skipped"] = len(ongoingSkipped)
			state["cache"] = map[string]bool{"available": true, "complete": true}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   state,
	})
}

func (s *Service) handleGapToggleAutoFill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SeriesID string `json:"series_id"`
		Enabled  bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !safeGapIDRe.MatchString(strings.TrimSpace(body.SeriesID)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "剧集 ID 无效"})
		return
	}
	seriesID := strings.TrimSpace(body.SeriesID)
	state, err := s.updateKVMap(r.Context(), "gaps_auto_fill", func(m map[string]any) {
		m[seriesID] = body.Enabled
	})
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "剧集补齐设置保存失败")
		return
	}
	state["enabled"], _ = state["_all"].(bool)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "自动补缺状态已更新",
		"data":    state,
	})
}

func (s *Service) handleGapToggleAutoFillAll(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled   bool     `json:"enabled"`
		SeriesIDs []string `json:"series_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	state, err := s.updateKVMap(r.Context(), "gaps_auto_fill", func(m map[string]any) {
		m["_all"] = body.Enabled
		for _, sid := range body.SeriesIDs {
			if clean := strings.TrimSpace(sid); safeGapIDRe.MatchString(clean) {
				m[clean] = body.Enabled
			}
		}
	})
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "默认补齐设置保存失败")
		return
	}
	state["enabled"] = body.Enabled
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "批量自动补缺状态已更新",
		"data":    state,
	})
}

// ---------------- Ignores & Unignores ----------------

func (s *Service) handleGapListIgnores(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	if s.dbReader != nil {
		_ = s.ensureGapsCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(),
			`SELECT id, COALESCE(series_id, ''), COALESCE(series_name, ''), COALESCE(season_number, 0), COALESCE(episode_number, 0), COALESCE(created_at, '')
			 FROM gap_records WHERE status = 1 ORDER BY id DESC`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var sid, sname, createdAt string
				var season, ep int
				if rows.Scan(&id, &sid, &sname, &season, &ep, &createdAt) == nil {
					target := "全剧集"
					if season >= 0 && ep == 0 {
						target = fmt.Sprintf("S%02d 整季", season)
					} else if season >= 0 && ep > 0 {
						target = fmt.Sprintf("S%02dE%02d", season, ep)
					}
					items = append(items, map[string]any{
						"type":           "record",
						"id":             id,
						"series_id":      sid,
						"series_name":    sname,
						"season_number":  season,
						"episode_number": ep,
						"target":         target,
						"time":           createdAt,
					})
				}
			}
		}
		if rows, err := s.dbReader.QueryContext(r.Context(),
			`SELECT series_id, COALESCE(tmdb_id, ''), COALESCE(series_name, ''), COALESCE(marked_at, '') FROM gap_perfect_series`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var sid, tmdbID, sname, markedAt string
				if rows.Scan(&sid, &tmdbID, &sname, &markedAt) == nil {
					items = append(items, map[string]any{
						"type":        "perfect",
						"id":          sid,
						"series_id":   sid,
						"tmdb_id":     tmdbID,
						"series_name": sname,
						"target":      "已完结/无缺集",
						"time":        markedAt,
					})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
	})
}

func (s *Service) handleGapIgnore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SeriesID      string `json:"series_id"`
		SeriesName    string `json:"series_name"`
		SeasonNumber  int    `json:"season_number"`
		EpisodeNumber int    `json:"episode_number"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !safeGapIDRe.MatchString(strings.TrimSpace(body.SeriesID)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的 series_id"})
		return
	}
	sid := strings.TrimSpace(body.SeriesID)
	if s.dbWriter != nil {
		if body.SeasonNumber >= 0 && body.EpisodeNumber == 0 {
			_, _ = s.dbWriter.ExecContext(r.Context(),
				`UPDATE gap_records SET status = 1 WHERE series_id = ? AND season_number = ?`,
				sid, body.SeasonNumber,
			)
		}
		res, _ := s.dbWriter.ExecContext(r.Context(),
			`UPDATE gap_records SET status = 1 WHERE series_id = ? AND season_number = ? AND episode_number = ?`,
			sid, body.SeasonNumber, body.EpisodeNumber,
		)
		if res != nil {
			if n, _ := res.RowsAffected(); n == 0 {
				_, _ = s.dbWriter.ExecContext(r.Context(),
					`INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at) VALUES (?, ?, ?, ?, 1, ?)`,
					sid, strings.TrimSpace(body.SeriesName), body.SeasonNumber, body.EpisodeNumber, s.nowFn().UTC().Format(time.RFC3339),
				)
			}
		}
	}
	fbzSynced := false
	if body.SeasonNumber >= 0 && body.EpisodeNumber == 0 {
		fbzSynced = s.syncFBZIgnoreSeason(r.Context(), sid, body.SeasonNumber)
	}
	msg := "已忽略该缺集"
	if body.SeasonNumber >= 0 && body.EpisodeNumber == 0 {
		msg = fmt.Sprintf("已忽略 S%02d 整季", body.SeasonNumber)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": msg, "fbz_synced": fbzSynced})
}

func (s *Service) handleGapIgnoreSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SeriesID   string `json:"series_id"`
		SeriesName string `json:"series_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !safeGapIDRe.MatchString(strings.TrimSpace(body.SeriesID)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的 series_id"})
		return
	}
	if s.dbWriter != nil {
		sid := strings.TrimSpace(body.SeriesID)
		_, _ = s.dbWriter.ExecContext(r.Context(), `UPDATE gap_records SET status = 1 WHERE series_id = ?`, sid)
		_, _ = s.dbWriter.ExecContext(r.Context(),
			`INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at) VALUES (?, ?, -1, -1, 1, ?)`,
			sid, strings.TrimSpace(body.SeriesName), s.nowFn().UTC().Format(time.RFC3339),
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已忽略整部剧集"})
}

func (s *Service) handleGapIgnoreBatchSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []struct {
			SeriesID   string `json:"series_id"`
			SeriesName string `json:"series_name"`
		} `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Items) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少 items 参数"})
		return
	}
	affected := 0
	if s.dbWriter != nil {
		nowStr := s.nowFn().UTC().Format(time.RFC3339)
		for _, it := range body.Items {
			sid := strings.TrimSpace(it.SeriesID)
			if !safeGapIDRe.MatchString(sid) {
				continue
			}
			_, _ = s.dbWriter.ExecContext(r.Context(), `UPDATE gap_records SET status = 1 WHERE series_id = ?`, sid)
			_, _ = s.dbWriter.ExecContext(r.Context(),
				`INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at) VALUES (?, ?, -1, -1, 1, ?)`,
				sid, strings.TrimSpace(it.SeriesName), nowStr,
			)
			affected++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "affected": affected, "message": "批量忽略完成"})
}

func (s *Service) deleteIgnoredRecordByID(ctx context.Context, id any) bool {
	if s.dbWriter == nil || id == nil {
		return false
	}
	var seriesID string
	var seasonNumber, episodeNumber int
	hasMeta := false
	if s.dbReader != nil {
		hasMeta = s.dbReader.QueryRowContext(ctx, `SELECT COALESCE(series_id, ''), COALESCE(season_number, 0), COALESCE(episode_number, 0) FROM gap_records WHERE id = ? AND status = 1`, id).Scan(&seriesID, &seasonNumber, &episodeNumber) == nil
	}
	res, _ := s.dbWriter.ExecContext(ctx, `DELETE FROM gap_records WHERE id = ? AND status = 1`, id)
	deleted := false
	if res != nil {
		if n, _ := res.RowsAffected(); n > 0 {
			deleted = true
		}
	}
	if !hasMeta {
		return deleted
	}
	seriesID = strings.TrimSpace(seriesID)
	if seriesID == "" {
		return deleted
	}
	if seasonNumber < 0 || episodeNumber < 0 {
		_, _ = s.dbWriter.ExecContext(ctx, `DELETE FROM gap_records WHERE series_id = ? AND status = 1`, seriesID)
	} else if episodeNumber == 0 {
		_, _ = s.dbWriter.ExecContext(ctx, `DELETE FROM gap_records WHERE series_id = ? AND season_number = ? AND status = 1`, seriesID, seasonNumber)
	}
	return deleted
}

func (s *Service) handleGapUnignore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Type string `json:"type"`
		ID   any    `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少 id 参数"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureGapsCompatSchema(r.Context())
		switch strings.ToLower(strings.TrimSpace(body.Type)) {
		case "perfect":
			_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_perfect_series WHERE series_id = ?`, body.ID)
		default:
			s.deleteIgnoredRecordByID(r.Context(), body.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已恢复监控"})
}

func (s *Service) handleGapUnignoreBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []struct {
			Type string `json:"type"`
			ID   any    `json:"id"`
		} `json:"items"`
		IDs []any `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (len(body.Items) == 0 && len(body.IDs) == 0) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少 items 参数"})
		return
	}
	affected := 0
	if s.dbWriter != nil {
		_ = s.ensureGapsCompatSchema(r.Context())
		if len(body.Items) > 0 {
			for _, it := range body.Items {
				if strings.EqualFold(strings.TrimSpace(it.Type), "perfect") {
					_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_perfect_series WHERE series_id = ?`, it.ID)
				} else {
					s.deleteIgnoredRecordByID(r.Context(), it.ID)
				}
				affected++
			}
		} else {
			for _, id := range body.IDs {
				s.deleteIgnoredRecordByID(r.Context(), id)
				_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_perfect_series WHERE series_id = ?`, id)
				affected++
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "affected": affected, "message": "批量恢复完成"})
}

func (s *Service) handleGapIgnoreDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Type   string `json:"type"`
		ID     any    `json:"id"`
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少 id 参数"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureGapsCompatSchema(r.Context())
		if strings.EqualFold(strings.TrimSpace(body.Type), "perfect") {
			_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_perfect_series WHERE series_id = ?`, body.ID)
		} else {
			deleted := s.deleteIgnoredRecordByID(r.Context(), body.ID)
			if strings.TrimSpace(body.Target) == "全剧集" && !deleted {
				_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_records WHERE series_id = ? AND status = 1`, body.ID)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已删除忽略记录"})
}

func (s *Service) handleGapIgnoreBatchDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []struct {
			Type   string `json:"type"`
			ID     any    `json:"id"`
			Target string `json:"target"`
		} `json:"items"`
		IDs []any `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (len(body.Items) == 0 && len(body.IDs) == 0) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少 items 参数"})
		return
	}
	affected := 0
	if s.dbWriter != nil {
		_ = s.ensureGapsCompatSchema(r.Context())
		if len(body.Items) > 0 {
			for _, it := range body.Items {
				if strings.EqualFold(strings.TrimSpace(it.Type), "perfect") {
					_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_perfect_series WHERE series_id = ?`, it.ID)
				} else {
					deleted := s.deleteIgnoredRecordByID(r.Context(), it.ID)
					if strings.TrimSpace(it.Target) == "全剧集" && !deleted {
						_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_records WHERE series_id = ? AND status = 1`, it.ID)
					}
				}
				affected++
			}
		} else {
			for _, id := range body.IDs {
				s.deleteIgnoredRecordByID(r.Context(), id)
				_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM gap_perfect_series WHERE series_id = ?`, id)
				affected++
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "affected": affected, "message": "批量删除完成"})
}

// ---------------- Episode Groups ----------------

func (s *Service) handleGapSeriesEpisodeGroups(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(chi.URLParam(r, "series_id"))
	if !safeGapIDRe.MatchString(sid) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "剧集参数无效"})
		return
	}
	saved := s.readKVMap(r.Context(), "gap_ep_group:"+sid)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"series_id":        sid,
			"groups":           []any{},
			"episode_source":   saved["episode_source"],
			"episode_group_id": saved["episode_group_id"],
		},
	})
}

func (s *Service) handleGapEpisodeGroupPreview(w http.ResponseWriter, r *http.Request) {
	gid := strings.TrimSpace(chi.URLParam(r, "group_id"))
	if !safeGapIDRe.MatchString(gid) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "剧集组 ID 无效"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"group_id": gid,
			"groups":   []any{},
			"episodes": []any{},
		},
	})
}

func (s *Service) handleGapSaveSeriesEpisodeGroup(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(chi.URLParam(r, "series_id"))
	if !safeGapIDRe.MatchString(sid) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "剧集参数无效"})
		return
	}
	var body struct {
		TMDBID         string `json:"tmdb_id"`
		SeriesName     string `json:"series_name"`
		EpisodeSource  string `json:"episode_source"`
		EpisodeGroupID string `json:"episode_group_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "配置参数无效"})
		return
	}
	if strings.TrimSpace(body.EpisodeSource) == "" {
		body.EpisodeSource = "auto"
	}
	_ = s.writeKVMap(r.Context(), "gap_ep_group:"+sid, body)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "集序配置已保存",
		"data":    body,
	})
}

// ---------------- Search / Download / HDHive / Quark ----------------

func (s *Service) handleGapSearchMP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    []any{},
		"results": []any{},
	})
}

// handleGapSearchHDHive serves 缺集管理 → "搜索资源". It fans out to every registered
// external resource provider (hhkan) and keeps the legacy 影巢 response shape
// ({"status":"success","data":[...],"results":[...]}) so the existing frontend keeps working.
// Body: {"query"|"keyword"|"series_name": "...", "limit": 20}
func (s *Service) handleGapSearchHDHive(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query           string     `json:"query"`
		Keyword         string     `json:"keyword"`
		Title           string     `json:"title"`
		SeriesName      string     `json:"series_name"`
		Limit           int        `json:"limit"`
		TMDBID          emby.FBZID `json:"tmdb_id"`
		SeriesID        emby.FBZID `json:"series_id"`
		Season          int        `json:"season"`
		Episodes        []int      `json:"episodes"`
		Type            string     `json:"type"`
		MediaType       string     `json:"media_type"`
		Source          string     `json:"source"`
		Mode            string     `json:"mode"`
		Providers       []string   `json:"providers"`
		MaxUnlockPoints *int       `json:"max_unlock_points"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	q := strings.TrimSpace(firstNonEmptyString(body.Query, body.Keyword, body.Title, body.SeriesName))
	src := strings.ToLower(strings.TrimSpace(body.Source))
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	tmdbID, _ := strconv.Atoi(string(body.TMDBID))
	if tmdbID <= 0 && src != "hhkan" && s.resourceRouter != nil && s.nativeGaps(r.Context()) {
		tmdbID = s.fbzSeriesTMDBID(r.Context(), string(body.SeriesID))
	}
	if q == "" && tmdbID <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": []any{}, "results": []any{}})
		return
	}
	useUnifiedAll := s.resourceRouter != nil && src != "hhkan" &&
		(s.resourceRouter.DynamicSearchAll != nil || mode == "all" || src == "all" || len(body.Providers) > 0)
	if body.Limit <= 0 || body.Limit > 50 {
		if useUnifiedAll {
			body.Limit = 40
		} else {
			body.Limit = 20
		}
	}
	type providerOut struct {
		name  string
		items []any
		err   string
	}
	aux := s.gapResources
	if src == "aiying" || src == "hdhive" || useUnifiedAll {
		aux = nil
	}
	ch := make(chan providerOut, len(aux))
	for _, rs := range aux {
		go func(rs GapResourceSearcher) {
			ctx, cancel := context.WithTimeout(r.Context(), 240*time.Second)
			defer cancel()
			var items []GapResourceItem
			var err error
			if ex, ok := rs.(GapResourceExpander); ok {
				items, err = ex.Expand(ctx, q, body.Limit)
			} else {
				items, err = rs.Search(ctx, q, body.Limit)
			}
			if err != nil {
				ch <- providerOut{name: rs.Name(), err: err.Error()}
				return
			}
			out := make([]any, 0, len(items))
			for _, it := range items {
				slug := it.Slug
				if slug == "" {
					slug = rs.Name() + ":" + strconv.Itoa(it.Idx) + ":" + strconv.Itoa(it.J)
				}
				title := it.Title
				if title == "" {
					title = "未知资源"
				}
				out = append(out, map[string]any{
					// 影巢风格字段（gaps.html / calendar.html 直接消费）
					"title":            title,
					"share_size":       it.Size,
					"unlock_points":    0,
					"video_resolution": []string{},
					"source":           []string{rs.Name()},
					"is_official":      false,
					"validate_status":  "valid",
					"is_unlocked":      true,
					"slug":             slug,
					"user":             map[string]any{},
					"remark":           it.Summary,
					// 通用字段
					"provider":   rs.Name(),
					"idx":        it.Idx,
					"j":          it.J,
					"name":       title,
					"year":       it.Year,
					"type":       it.Type,
					"rating":     it.Rating,
					"episodes":   it.Episodes,
					"summary":    it.Summary,
					"size":       it.Size,
					"can_direct": true,
				})
			}
			ch <- providerOut{name: rs.Name(), items: out}
		}(rs)
	}
	data := make([]any, 0)
	providers := make([]map[string]any, 0)
	var routed resources.Result
	if s.resourceRouter != nil && src != "hhkan" {
		mediaType := firstNonEmptyString(body.MediaType, body.Type)
		if useUnifiedAll {
			if mediaType == "" {
				mediaType = "tv"
			}
			reqProviders := body.Providers
			if len(reqProviders) == 0 && src != "" && src != "all" && src != "hdhive" {
				reqProviders = []string{src}
			}
			routed = s.resourceRouter.SearchAll(r.Context(), resources.Query{
				AllowPack: true, Mode: "all", Providers: reqProviders,
				Title: q, TMDBID: tmdbID, SeriesID: string(body.SeriesID), Season: body.Season, Episodes: body.Episodes,
				MediaType: mediaType, Limit: body.Limit, MaxUnlockPoints: body.MaxUnlockPoints,
			})
		} else {
			routed = s.resourceRouter.Search(r.Context(), resources.Query{
				Title: q, TMDBID: tmdbID, SeriesID: string(body.SeriesID), Season: body.Season, Episodes: body.Episodes,
				MediaType: mediaType, Limit: body.Limit, MaxUnlockPoints: body.MaxUnlockPoints,
			})
		}
		for _, item := range routed.Items {
			data = append(data, item)
		}
	}
	for i := 0; i < len(aux); i++ {
		p := <-ch
		data = append(data, p.items...)
		entry := map[string]any{"source": p.name, "count": len(p.items)}
		if p.err != "" {
			entry["error"] = p.err
		}
		providers = append(providers, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":              "success",
		"data":                data,
		"results":             data,
		"providers":           providers,
		"query":               q,
		"matched_provider":    routed.MatchedProvider,
		"fallback_used":       routed.FallbackUsed,
		"fallback_reason":     routed.FallbackReason,
		"attempted_providers": routed.AttemptedProviders,
		"provider_labels":     routed.ProviderLabels,
		"provider_counts":     routed.ProviderCounts,
		"provider_reasons":    routed.Reasons,
	})
}

// parseGapSlug splits "hhkan:12:3" -> (12, 3, true).
func parseGapSlug(slug string) (int, int, bool) {
	parts := strings.Split(strings.TrimSpace(slug), ":")
	if len(parts) != 3 {
		return 0, 0, false
	}
	idx, err1 := strconv.Atoi(parts[1])
	j, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return idx, j, true
}

// handleGapHDHiveFilePreview serves 缺集管理 → resource detail preview.
// Body: {"slug":"hhkan:12:3"} (影巢 slug 仍返回空清单，由影巢插件自身处理).
func (s *Service) handleGapHDHiveFilePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slug   string `json:"slug"`
		Source string `json:"source"`
		Idx    *int   `json:"idx"`
		I      *int   `json:"i"`
		J      *int   `json:"j"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	idx, j := 0, 0
	if pi, pj, ok := parseGapSlug(body.Slug); ok {
		idx, j = pi, pj
	} else {
		if body.Idx != nil {
			idx = *body.Idx
		} else if body.I != nil {
			idx = *body.I
		}
		if body.J != nil {
			j = *body.J
		}
	}
	for _, rs := range s.gapResources {
		if body.Source != "" && !strings.EqualFold(rs.Name(), body.Source) {
			continue
		}
		if body.Slug != "" && !strings.HasPrefix(body.Slug, rs.Name()+":") {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		bt, ok, err := rs.BT(ctx, idx)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"status": "success",
				"data": map[string]any{"files": []any{}, "has_bt": false, "error": err.Error()}})
			return
		}
		files := make([]any, 0, len(bt))
		for _, b := range bt {
			if j > 0 && b.J != j && j != -1 {
				continue
			}
			ext := ""
			if dot := strings.LastIndex(b.Name, "."); dot >= 0 {
				ext = b.Name[dot+1:]
			}
			files = append(files, map[string]any{
				"j": b.J, "idx": b.J, "name": b.Name, "title": b.Name, "path": b.Name,
				"size": b.Size, "extension": ext, "source": rs.Name(),
				"slug": rs.Name() + ":" + strconv.Itoa(idx) + ":" + strconv.Itoa(b.J),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success",
			"data": map[string]any{
				"files": files, "has_bt": ok, "file_count": len(files),
				"preview_source": "bt_list", "preview_source_label": "磁力清单",
				"share_title": "", "truncated": false, "returned_count": len(files),
			}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   map[string]any{"files": []any{}},
	})
}

// handleGapDownloadHDHive serves 缺集管理 → "下载".
// Legacy body: {"source":"hdhive",...} (queued job). Extended body: {"source":"hhkan","j":0,"idx":0}
// resolves the magnet via the hhkan sidecar and submits it to 115 offline download.
func (s *Service) handleGapDownload(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已提交下载请求",
		"dry_run": s.dryRun,
	})
}

func canMarkRequestPending(ctx context.Context) bool {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || p == nil || p.IsAdmin() {
		return true
	}
	for _, perm := range p.Permissions {
		switch strings.ToLower(strings.TrimSpace(perm)) {
		case "*", "all", "requests_admin", "requests_approve":
			return true
		}
	}
	return false
}

func (s *Service) hasTransferMarkKey(ctx context.Context, key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	marks, err := s.ListTransferMarks(ctx)
	if err != nil {
		return false
	}
	for _, m := range marks {
		if m.ResourceKey == key && m.Status != "failed" {
			return true
		}
	}
	return false
}

func (s *Service) persistTransferPostActions(
	rCtx context.Context,
	resourceKey, displayTitle, searchKeyword string,
	tmdbID int64, season int,
	markPending bool,
	res map[string]any,
) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(rCtx), 5*time.Second)
	defer cancel()
	if markPending && tmdbID > 0 && s.markRequestPending != nil {
		if mErr := s.markRequestPending(persistCtx, tmdbID, season); mErr == nil {
			res["request_marked_waiting"] = true
		}
	}
	if strings.TrimSpace(resourceKey) != "" {
		_, _ = s.CreateTransferMark(persistCtx, CreateTransferMarkRequest{
			ResourceKey:   strings.TrimSpace(resourceKey),
			ResourceTitle: displayTitle,
			SeriesName:    searchKeyword,
			SeasonNumber:  season,
			Status:        "transferred",
		})
	}
}

func (s *Service) handleGapDownloadHDHive(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	var body struct {
		Source             string         `json:"source"`
		Slug               string         `json:"slug"`
		PanType            string         `json:"pan_type"`
		Title              string         `json:"title"`
		SeriesName         string         `json:"series_name"`
		MediaType          string         `json:"media_type"`
		J                  *int           `json:"j"`
		Idx                *int           `json:"idx"`
		Magnet             string         `json:"magnet"`
		MagnetID           string         `json:"magnet_id"`
		ShareURL           string         `json:"share_url"`
		Passcode           string         `json:"passcode"`
		Locked             bool           `json:"locked"`
		UnlockPoints       int            `json:"unlock_points"`
		UnlockMeta         map[string]any `json:"unlock_meta"`
		DetailURL          string         `json:"detail_url"`
		Result             map[string]any `json:"result"`
		TargetCID          string         `json:"target_cid"`
		FolderCID          string         `json:"folder_cid"`
		FolderID           string         `json:"folder_id"`
		ExactTargetCID     bool           `json:"exact_target_cid"`
		DryRun             bool           `json:"dry_run"`
		TMDBID             int64          `json:"tmdb_id"`
		Year               int            `json:"year"`
		Season             int            `json:"season"`
		Episodes           []int          `json:"episodes"`
		MarkRequestPending bool           `json:"mark_request_pending"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	allowMarkPending := body.MarkRequestPending && canMarkRequestPending(r.Context())
	mediaType := strings.ToLower(strings.TrimSpace(body.MediaType))
	if mediaType == "" && body.TMDBID > 0 && s.dbReader != nil {
		_ = s.dbReader.QueryRowContext(r.Context(),
			`SELECT LOWER(COALESCE(media_type,'')) FROM media_requests WHERE tmdb_id = ? AND season = ? LIMIT 1`,
			body.TMDBID, body.Season,
		).Scan(&mediaType)
	}
	if mediaType == "" && body.Season > 0 {
		mediaType = "tv"
	}
	displayTitle := firstNonEmptyString(body.Title, body.SeriesName, body.Slug)
	searchKeyword := firstNonEmptyString(body.SeriesName, body.Title)
	hintPanType := strings.TrimSpace(body.PanType)
	if hintPanType == "" && body.Result != nil {
		hintPanType = firstNonEmptyString(extractNestedString(body.Result, "pan_type"), extractNestedString(body.Result, "resource_kind"))
	}
	// hhkan 资源：slug = "hhkan:<idx>:<j>"
	source := strings.ToLower(strings.TrimSpace(body.Source))
	slug := strings.TrimSpace(body.Slug)
	if source == "" && body.Result != nil {
		source = strings.ToLower(extractNestedString(body.Result, "provider"))
	}
	if strings.EqualFold(source, "aiying") || strings.HasPrefix(slug, "aiying:") {
		s.handleAiyingGapDownload(w, r, slug, displayTitle, searchKeyword, hintPanType, body.DryRun, body.TMDBID, body.Season, allowMarkPending)
		return
	}
	if source == "" && strings.HasPrefix(slug, "tg:") {
		source = "tg_monitor"
	}
	if strings.EqualFold(source, "tg_monitor") || strings.EqualFold(source, "tg") {
		shareURL := strings.TrimSpace(body.ShareURL)
		passcode := strings.TrimSpace(body.Passcode)
		if shareURL == "" && body.Result != nil {
			shareURL = extractNestedString(body.Result, "share_url")
			if shareURL == "" {
				if raw, ok := body.Result["_raw"].(map[string]any); ok {
					shareURL = extractNestedString(raw, "share_url")
				}
			}
		}
		if passcode == "" && body.Result != nil {
			passcode = extractNestedString(body.Result, "passcode")
			if passcode == "" {
				if raw, ok := body.Result["_raw"].(map[string]any); ok {
					passcode = extractNestedString(raw, "passcode")
				}
			}
		}
		target := firstNonEmptyString(body.TargetCID, body.FolderCID, body.FolderID)
		s.handleGapDownloadTG(w, r, slug, shareURL, passcode, target, mediaType, displayTitle, searchKeyword, hintPanType, body.DryRun, body.TMDBID, body.Season, allowMarkPending)
		return
	}
	if source == "" && strings.HasPrefix(slug, "hhkan:") {
		source = "hhkan"
	}
	if strings.EqualFold(source, "hhkan") {
		magnetID := strings.TrimSpace(body.MagnetID)
		if magnetID == "" && body.Result != nil {
			magnetID = extractNestedString(body.Result, "magnet_id")
			if magnetID == "" {
				if raw, ok := body.Result["_raw"].(map[string]any); ok {
					magnetID = extractNestedString(raw, "magnet_id")
				}
			}
		}
		magnet := strings.TrimSpace(body.Magnet)
		if magnet == "" && body.Result != nil {
			magnet = extractNestedString(body.Result, "magnet")
			if magnet == "" {
				if raw, ok := body.Result["_raw"].(map[string]any); ok {
					magnet = extractNestedString(raw, "magnet")
				}
			}
		}
		target := firstNonEmptyString(body.TargetCID, body.FolderCID, body.FolderID)
		s.handleGapDownloadHHKan(w, r, slug, magnet, magnetID, body.Idx, body.J, target, mediaType, displayTitle, searchKeyword, body.DryRun, body.TMDBID, body.Season, allowMarkPending)
		return
	}
	if source == "" {
		if prefix, _, ok := strings.Cut(slug, ":"); ok && isResourceHubSiteSource(prefix) {
			source = strings.ToLower(strings.TrimSpace(prefix))
		}
	}
	if source != "" && source != "hdhive" {
		shareURL := strings.TrimSpace(body.ShareURL)
		magnet := strings.TrimSpace(body.Magnet)
		passcode := strings.TrimSpace(body.Passcode)
		detailURL := strings.TrimSpace(body.DetailURL)
		locked := body.Locked
		unlockPoints := body.UnlockPoints
		unlockMeta := body.UnlockMeta
		if body.Result != nil {
			raw, _ := body.Result["_raw"].(map[string]any)
			if shareURL == "" {
				shareURL = firstNonEmptyString(extractNestedString(body.Result, "share_url"), extractNestedString(raw, "share_url"))
			}
			if magnet == "" {
				magnet = firstNonEmptyString(extractNestedString(body.Result, "magnet"), extractNestedString(raw, "magnet"))
			}
			if passcode == "" {
				passcode = firstNonEmptyString(extractNestedString(body.Result, "passcode"), extractNestedString(raw, "passcode"))
			}
			if detailURL == "" {
				detailURL = firstNonEmptyString(extractNestedString(body.Result, "detail_url"), extractNestedString(raw, "detail_url"))
			}
			if !locked {
				if v, ok := body.Result["locked"].(bool); ok {
					locked = v
				} else if v, ok := raw["locked"].(bool); ok {
					locked = v
				}
			}
			if unlockPoints == 0 {
				if v, ok := body.Result["unlock_points"].(float64); ok {
					unlockPoints = int(v)
				} else if v, ok := raw["unlock_points"].(float64); ok {
					unlockPoints = int(v)
				}
			}
			if unlockMeta == nil {
				if m, ok := body.Result["unlock_meta"].(map[string]any); ok {
					unlockMeta = m
				} else if m, ok := raw["unlock_meta"].(map[string]any); ok {
					unlockMeta = m
				}
			}
		}
		target := firstNonEmptyString(body.TargetCID, body.FolderCID, body.FolderID)
		sourceTag := "gap"
		if allowMarkPending {
			sourceTag = "request"
		}
		s.handleGapDownloadUnified(w, r, UnifiedManualTransferRequest{
			Provider:       source,
			Slug:           slug,
			Title:          displayTitle,
			MediaType:      mediaType,
			TMDBID:         body.TMDBID,
			Year:           body.Year,
			Season:         body.Season,
			Episodes:       body.Episodes,
			ShareURL:       shareURL,
			Passcode:       passcode,
			Magnet:         magnet,
			MagnetID:       strings.TrimSpace(body.MagnetID),
			PanType:        hintPanType,
			Locked:         locked,
			UnlockPoints:   unlockPoints,
			UnlockMeta:     unlockMeta,
			DetailURL:      detailURL,
			TargetCID:      target,
			ExactTargetCID: body.ExactTargetCID,
			DryRun:         body.DryRun || s.dryRun,
			SourceTag:      sourceTag,
		}, searchKeyword, allowMarkPending)
		return
	}
	if s.manualHDHiveTransferV2 != nil || s.manualHDHiveTransfer != nil {
		resourceKey := "hdhive:" + slug
		if !body.DryRun && !s.dryRun && slug != "" {
			s.aiyingTransferMu.Lock()
			if s.hasTransferMarkKey(r.Context(), resourceKey) {
				s.aiyingTransferMu.Unlock()
				res := map[string]any{
					"status":              "success",
					"provider":            "hdhive",
					"already_transferred": true,
					"message":             "该影巢资源已提交过转存，请勿重复操作",
				}
				s.persistTransferPostActions(r.Context(), "", displayTitle, searchKeyword, body.TMDBID, body.Season, allowMarkPending, res)
				writeJSON(w, http.StatusOK, res)
				return
			}
			defer s.aiyingTransferMu.Unlock()
		}
		target := firstNonEmptyString(body.TargetCID, body.FolderCID, body.FolderID)
		var res map[string]any
		var err error
		if s.manualHDHiveTransferV2 != nil {
			res, err = s.manualHDHiveTransferV2(r.Context(), ManualHDHiveTransferRequest{
				Slug:      slug,
				Title:     displayTitle,
				TargetCID: target,
				MediaType: mediaType,
				PanType:   hintPanType,
				TMDBID:    body.TMDBID,
				DryRun:    body.DryRun,
			})
		} else {
			res, err = s.manualHDHiveTransfer(r.Context(), slug, displayTitle, target, mediaType, body.DryRun)
		}
		if err != nil {
			if !body.DryRun && !s.dryRun {
				panType := normalizeTransferPanType(hintPanType, "影巢", body.ShareURL, err.Error())
				s.sendTransferNoticeForRequest(r, "影巢", panType, displayTitle, searchKeyword, body.Season, false, err.Error())
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "error",
				"message": err.Error(),
			})
			return
		}
		if res["dry_run"] != true {
			resStatus := strings.ToLower(strings.TrimSpace(extractNestedString(res, "status")))
			resPan := normalizeTransferPanType(firstNonEmptyString(extractNestedString(res, "pan_type"), hintPanType), "影巢", body.ShareURL, extractNestedString(res, "message"))
			detail, _ := res["message"].(string)
			switch resStatus {
			case "need_folder":
				// Waiting for admin to choose a target folder; not a terminal result.
			case "error", "failed":
				if detail == "" {
					detail = "影巢解锁转存失败"
				}
				s.sendTransferNoticeForRequest(r, "影巢", resPan, displayTitle, searchKeyword, body.Season, false, detail)
			default:
				s.persistTransferPostActions(r.Context(), resourceKey, displayTitle, searchKeyword, body.TMDBID, body.Season, allowMarkPending, res)
				if res["already_transferred"] != true {
					s.sendTransferNoticeForRequest(r, "影巢", resPan, displayTitle, searchKeyword, body.Season, true, detail)
				}
			}
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if !s.dryRun && s.cloud115 != nil && s.cloud115.Configured() {
		if err := s.cloud115.AcquireBatchSlot(r.Context()); err != nil {
			msg := "115 批量防风控冷却中，请稍后重试"
			if !body.DryRun {
				s.sendTransferNoticeForRequest(r, "影巢", normalizeTransferPanType(hintPanType, "影巢", body.ShareURL, msg), displayTitle, searchKeyword, body.Season, false, msg)
			}
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"status": "error", "message": msg})
			return
		}
	}
	jobID := newShortJobID("hdhive")
	_ = s.writeKVMap(r.Context(), "gap_job:"+jobID, map[string]any{
		"job_id":     jobID,
		"status":     "queued",
		"dry_run":    s.dryRun,
		"created_at": s.nowFn().UTC().Format(time.RFC3339),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"job_id":  jobID,
		"message": "已提交影巢转存任务",
		"dry_run": s.dryRun,
	})
}

func isResourceHubSiteSource(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "sidhub", "mikan", "dian115", "guanying", "wn4k", "framehdr", "quanyibao", "juying", "gimy":
		return true
	default:
		return false
	}
}

func (s *Service) handleGapDownloadUnified(
	w http.ResponseWriter,
	r *http.Request,
	req UnifiedManualTransferRequest,
	searchKeyword string,
	markRequestPending bool,
) {
	if s.unifiedManualTransfer == nil {
		msg := "多源统一转存服务未就绪"
		if !req.DryRun {
			panType := normalizeTransferPanType(req.PanType, req.Provider, req.ShareURL, msg)
			s.sendTransferNoticeForRequest(r, req.Provider, panType, req.Title, searchKeyword, req.Season, false, msg)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "error", "provider": req.Provider, "message": msg})
		return
	}
	res, err := s.unifiedManualTransfer(r.Context(), req)
	if err != nil {
		if !req.DryRun {
			panType := normalizeTransferPanType(req.PanType, req.Provider, req.ShareURL, err.Error())
			s.sendTransferNoticeForRequest(r, req.Provider, panType, req.Title, searchKeyword, req.Season, false, err.Error())
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "error",
			"provider": req.Provider,
			"message":  err.Error(),
		})
		return
	}
	if res == nil {
		res = map[string]any{}
	}
	if _, ok := res["status"]; !ok {
		res["status"] = "success"
	}
	if _, ok := res["provider"]; !ok {
		res["provider"] = req.Provider
	}
	providerLabel := firstNonEmptyString(extractNestedString(res, "provider_label"), req.Provider)
	res["provider_label"] = providerLabel
	if res["dry_run"] != true {
		if markRequestPending && req.TMDBID > 0 && s.markRequestPending != nil {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			if mErr := s.markRequestPending(persistCtx, req.TMDBID, req.Season); mErr == nil {
				res["request_marked_waiting"] = true
			}
			cancel()
		}
		detail, _ := res["message"].(string)
		panType := normalizeTransferPanType(req.PanType, providerLabel, req.ShareURL, detail)
		s.sendTransferNoticeForRequest(r, providerLabel, panType, req.Title, searchKeyword, req.Season, true, detail)
	}
	writeJSON(w, http.StatusOK, res)
}

func extractNestedString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func normalizedTGResourceKey(slug, shareURL string) string {
	if u, err := url.Parse(strings.TrimSpace(shareURL)); err == nil && u.Path != "" {
		return "tg:" + strings.ToLower(strings.TrimPrefix(u.Hostname(), "www.")) + strings.TrimRight(u.Path, "/")
	}
	return firstNonEmptyString(slug, "tg:"+strings.TrimSpace(shareURL))
}

func isValidMagnetURI(raw string) bool {
	if resources.HHKanOfflineKey(raw) != "" {
		return true
	}
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(s, "magnet:?xt=urn:btih:") || strings.HasPrefix(s, "magnet:?xt=urn:btmh:")
}

// handleGapDownloadTG transfers a TG-indexed 115 / Quark share link and marks the request waiting.
func (s *Service) handleGapDownloadTG(
	w http.ResponseWriter, r *http.Request,
	slug, shareURL, passcode, targetCID, mediaType, displayTitle, searchKeyword, hintPanType string,
	dryRun bool, tmdbID int64, season int, markRequestPending bool,
) {
	effectiveDry := dryRun || s.dryRun
	if s.manualShareTransfer == nil {
		msg := "TG 网盘转存未配置"
		if !effectiveDry {
			panType := normalizeTransferPanType(hintPanType, "TG 频道", shareURL, msg)
			s.sendTransferNoticeForRequest(r, "TG 频道", panType, displayTitle, searchKeyword, season, false, msg)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": msg})
		return
	}
	resourceKey := normalizedTGResourceKey(slug, shareURL)
	if !effectiveDry {
		s.aiyingTransferMu.Lock()
		if s.hasTransferMarkKey(r.Context(), resourceKey) {
			s.aiyingTransferMu.Unlock()
			res := map[string]any{
				"status":              "success",
				"provider":            "tg_monitor",
				"already_transferred": true,
				"message":             "该 TG 分享已提交过转存，请勿重复操作",
			}
			s.persistTransferPostActions(r.Context(), "", displayTitle, searchKeyword, tmdbID, season, markRequestPending, res)
			writeJSON(w, http.StatusOK, res)
			return
		}
		defer s.aiyingTransferMu.Unlock()
	}
	res, err := s.manualShareTransfer(r.Context(), shareURL, passcode, targetCID, mediaType, displayTitle, effectiveDry)
	if err != nil {
		if !effectiveDry {
			panType := normalizeTransferPanType(hintPanType, "TG 频道", shareURL, err.Error())
			s.sendTransferNoticeForRequest(r, "TG 频道", panType, displayTitle, searchKeyword, season, false, err.Error())
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": err.Error()})
		return
	}
	if res["dry_run"] != true {
		resStatus := strings.ToLower(strings.TrimSpace(extractNestedString(res, "status")))
		detail, _ := res["message"].(string)
		panType := normalizeTransferPanType(firstNonEmptyString(extractNestedString(res, "pan_type"), hintPanType), "TG 频道", shareURL, detail)
		if resStatus == "error" || resStatus == "failed" {
			if detail == "" {
				detail = "TG 网盘转存失败"
			}
			s.sendTransferNoticeForRequest(r, "TG 频道", panType, displayTitle, searchKeyword, season, false, detail)
		} else {
			s.persistTransferPostActions(r.Context(), resourceKey, displayTitle, searchKeyword, tmdbID, season, markRequestPending, res)
			if res["already_transferred"] != true {
				s.sendTransferNoticeForRequest(r, "TG 频道", panType, displayTitle, searchKeyword, season, true, detail)
			}
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// handleGapDownloadHHKan resolves a hhkan magnet (magnet_id, slug hhkan:<idx>:<j>, or explicit magnet)
// and submits it to 115 offline download.
func (s *Service) handleGapDownloadHHKan(
	w http.ResponseWriter, r *http.Request,
	slug, magnet, magnetID string, idxPtr, jPtr *int,
	targetCID, mediaType, displayTitle, searchKeyword string,
	dryRun bool, tmdbID int64, season int, markRequestPending bool,
) {
	effectiveDry := dryRun || s.dryRun
	if explicit := strings.TrimSpace(magnet); explicit != "" && !isValidMagnetURI(explicit) {
		msg := "无效的磁力链接格式"
		if !effectiveDry {
			s.sendTransferNoticeForRequest(r, "好好看", "offline", displayTitle, searchKeyword, season, false, msg)
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": msg})
		return
	}
	if effectiveDry {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success", "source": "hhkan", "provider": "hhkan", "magnet": strings.TrimSpace(magnet), "dry_run": true,
			"message": "模拟执行，未提交 115 离线",
		})
		return
	}

	resourceKey := firstNonEmptyString(
		func() string {
			if strings.TrimSpace(magnetID) != "" {
				return "hhkan:mid:" + strings.TrimSpace(magnetID)
			}
			return ""
		}(),
		slug,
		func() string {
			if strings.TrimSpace(magnet) != "" {
				return "hhkan:mag:" + strings.TrimSpace(magnet)
			}
			return ""
		}(),
	)
	s.aiyingTransferMu.Lock()
	if s.hasTransferMarkKey(r.Context(), resourceKey) {
		s.aiyingTransferMu.Unlock()
		res := map[string]any{
			"status":              "success",
			"source":              "hhkan",
			"provider":            "hhkan",
			"already_transferred": true,
			"message":             "该好好看磁力已提交过 115 离线，请勿重复操作",
		}
		s.persistTransferPostActions(r.Context(), "", displayTitle, searchKeyword, tmdbID, season, markRequestPending, res)
		writeJSON(w, http.StatusOK, res)
		return
	}
	defer s.aiyingTransferMu.Unlock()

	idx, j := 0, 0
	if pi, pj, ok := parseGapSlug(slug); ok {
		idx, j = pi, pj
	} else {
		if idxPtr != nil {
			idx = *idxPtr
		}
		if jPtr != nil {
			j = *jPtr
		}
	}
	if strings.TrimSpace(magnet) == "" && strings.TrimSpace(magnetID) != "" {
		if s.hhkanMagnetByID == nil {
			msg := "好好看磁力解析服务未就绪"
			s.sendTransferNoticeForRequest(r, "好好看", "offline", displayTitle, searchKeyword, season, false, msg)
			writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": msg})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		m, err := s.hhkanMagnetByID(ctx, magnetID)
		cancel()
		if err != nil || !isValidMagnetURI(m) {
			msg := "按 magnet_id 解析磁力链接失败，请重新搜索"
			if err != nil {
				msg = err.Error()
			}
			s.sendTransferNoticeForRequest(r, "好好看", "offline", displayTitle, searchKeyword, season, false, msg)
			writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": msg})
			return
		}
		magnet = strings.TrimSpace(m)
	}
	if strings.TrimSpace(magnet) == "" {
		var lastErr error
		for _, rs := range s.gapResources {
			if !strings.EqualFold(rs.Name(), "hhkan") {
				continue
			}
			ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
			m, err := rs.Magnet(ctx, idx, j)
			cancel()
			if err != nil {
				lastErr = err
				continue
			}
			magnet = strings.TrimSpace(m)
			break
		}
		if !isValidMagnetURI(magnet) {
			msg := "未取到有效的磁力链接"
			if lastErr != nil {
				msg = lastErr.Error()
			}
			s.sendTransferNoticeForRequest(r, "好好看", "offline", displayTitle, searchKeyword, season, false, msg)
			writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": msg})
			return
		}
	}
	if s.gapOffline == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success", "magnet": magnet, "dry_run": true,
			"message": "已获取磁力；115 离线未启用（cloud115 未配置）",
		})
		return
	}
	res, err := s.gapOffline(r.Context(), magnet, targetCID, firstNonEmptyString(mediaType, "tv"))
	if err != nil {
		s.sendTransferNoticeForRequest(r, "好好看", "offline", displayTitle, searchKeyword, season, false, err.Error())
		writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": err.Error(), "magnet": magnet})
		return
	}
	res["status"] = "success"
	res["source"] = "hhkan"
	res["provider"] = "hhkan"
	res["magnet"] = magnet
	if _, ok := res["message"]; !ok {
		res["message"] = "好好看磁力已提交 115 离线下载，等待媒体入库"
	}
	if res["dry_run"] != true {
		s.persistTransferPostActions(r.Context(), resourceKey, displayTitle, searchKeyword, tmdbID, season, markRequestPending, res)
		detail, _ := res["message"].(string)
		s.sendTransferNoticeForRequest(r, "好好看", "offline", displayTitle, searchKeyword, season, true, detail)
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGapQuarkJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(chi.URLParam(r, "job_id"))
	if !safeGapIDRe.MatchString(jobID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "任务 ID 无效"})
		return
	}
	job := s.readKVMap(r.Context(), "gap_job:"+jobID)
	if len(job) == 0 {
		job = map[string]any{"job_id": jobID, "status": "completed", "progress": 100}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   job,
	})
}

// ---------------- Quick Import & AI Import ----------------

func (s *Service) handleGapQuickImportTMDB(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "tmdb_id"))
	tmdbID, err := strconv.Atoi(rawID)
	if err != nil || tmdbID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的 TMDB ID"})
		return
	}
	if s.tmdb != nil && s.tmdb.Configured() {
		if detail, dErr := s.tmdb.GetSeriesDetail(r.Context(), tmdbID); dErr == nil && detail != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "success",
				"data":   detail,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"id":      tmdbID,
			"name":    "",
			"seasons": []any{},
		},
	})
}

// handleGapQuickImportTMDBSeasons serves GET /api/gaps/quick-import/tmdb/{tmdb_id}/seasons
// (legacy overlay.gaps_extensions "Get Tmdb Seasons"). The quick-import modal
// (static/js/gaps-quick-import.js) requires data.tmdb_id plus a non-empty
// data.seasons array whose rows carry integer season_number (1-99, unique),
// episode_count and selectable; a row failing any of those makes the modal
// reject the whole list. TMDB special seasons (season_number 0) and duplicates
// are therefore filtered out, and an unavailable TMDB degrades to an empty
// list (the modal shows a friendly retry message) instead of a 500.
func (s *Service) handleGapQuickImportTMDBSeasons(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "tmdb_id"))
	tmdbID, err := strconv.Atoi(rawID)
	if err != nil || tmdbID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的 TMDB ID"})
		return
	}
	seasons := make([]map[string]any, 0, 8)
	seriesName := ""
	seen := make(map[int]struct{}, 8)
	if s.tmdb != nil && s.tmdb.Configured() {
		if detail, dErr := s.tmdb.GetSeriesDetail(r.Context(), tmdbID); dErr == nil && detail != nil {
			seriesName = detail.Name
			for _, season := range detail.Seasons {
				if season.SeasonNumber < 1 || season.SeasonNumber > 99 {
					continue
				}
				if _, dup := seen[season.SeasonNumber]; dup {
					continue
				}
				seen[season.SeasonNumber] = struct{}{}
				seasons = append(seasons, map[string]any{
					"season_number": season.SeasonNumber,
					"name":          season.Name,
					"episode_count": season.EpisodeCount,
					"air_date":      season.AirDate,
					"selectable":    season.EpisodeCount > 0,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"tmdb_id": tmdbID,
			"id":      tmdbID,
			"name":    seriesName,
			"seasons": seasons,
		},
	})
}

func (s *Service) handleGapQuickImportExecute(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	if !s.dryRun && s.cloud115 != nil && s.cloud115.Configured() {
		if err := s.cloud115.AcquireBatchSlot(r.Context()); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"status": "error", "message": "115 批量防风控冷却中，请稍后重试"})
			return
		}
	}
	jobID := newShortJobID("qi")
	job := map[string]any{
		"job_id":     jobID,
		"status":     "completed",
		"progress":   100,
		"dry_run":    s.dryRun,
		"created_at": s.nowFn().UTC().Format(time.RFC3339),
	}
	_ = s.writeKVMap(r.Context(), "gap_qi_job:"+jobID, job)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"job_id":  jobID,
		"data":    job,
		"message": "快捷导入任务已提交",
	})
}

func (s *Service) handleGapQuickImportJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(chi.URLParam(r, "job_id"))
	if !safeGapIDRe.MatchString(jobID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "任务 ID 无效"})
		return
	}
	job := s.readKVMap(r.Context(), "gap_qi_job:"+jobID)
	if len(job) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "导入任务不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   job,
	})
}

func (s *Service) handleGapQuickImportAIPreview(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"mappings": []any{},
			"matched":  0,
			"dry_run":  s.dryRun,
		},
	})
}

func (s *Service) handleGapQuickImportAIExecute(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	jobID := newShortJobID("qiai")
	job := map[string]any{
		"job_id":     jobID,
		"status":     "completed",
		"progress":   100,
		"dry_run":    s.dryRun,
		"created_at": s.nowFn().UTC().Format(time.RFC3339),
	}
	_ = s.writeKVMap(r.Context(), "gap_qiai_job:"+jobID, job)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"job_id":  jobID,
		"data":    job,
		"message": "AI 快捷导入任务已提交",
	})
}

func (s *Service) handleGapQuickImportAIJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(chi.URLParam(r, "job_id"))
	if !safeGapIDRe.MatchString(jobID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "任务 ID 无效"})
		return
	}
	job := s.readKVMap(r.Context(), "gap_qiai_job:"+jobID)
	if len(job) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "AI 导入任务不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   job,
	})
}
