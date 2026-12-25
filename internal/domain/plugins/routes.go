package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const maxBodyBytes = 1 << 20 // 1 MiB for JSON bodies

// MountResourceSearchRoutes registers the search-only surfaces of resource plugins. They sit
// behind RequirePermission("gaps") instead of RequireAdmin because they are search tools, not
// plugin administration: the gaps page and the global search expose them to every holder of the
// "gaps" permission (sub_admin included). Unlock/checkin/settings stay admin-only.
func (s *Service) MountResourceSearchRoutes(r chi.Router) {
	// hhkan
	r.Get("/api/plugins/hhkan/status", s.handleHHKanStatus)
	r.Get("/api/plugins/hhkan/search", s.handleHHKanSearch)
	r.Get("/api/plugins/hhkan/search_bt", s.handleHHKanSearchBT)
	r.Get("/api/plugins/hhkan/bt", s.handleHHKanBT)
	r.Get("/api/plugins/hhkan/magnet", s.handleHHKanMagnet)
	r.Post("/api/plugins/hhkan/offline", s.handleHHKanOffline)
	// hdhive（仅搜索）
	r.Get("/api/plugins/hdhive/status", s.handleHDHiveStatus)
	r.Get("/api/plugins/hdhive/search", s.handleHDHiveSearchGet)
	r.Post("/api/plugins/hdhive/search", s.handleHDHiveSearchPost)
}

// MountRoutes registers the 14-plugin registry, lifecycle management, and plugin-specific HTTP routes.
// Caller (internal/web/router.go) applies CSRF + Auth + RequireAdmin middleware around this group.
func (s *Service) MountRoutes(r chi.Router) {
	s.mountAiyingRoutes(r)
	// Generic Plugin Center
	r.Get("/api/plugins", s.handleListPlugins)
	r.Get("/api/plugins/{id}", s.handleGetPlugin)
	r.Post("/api/plugins/{id}/enable", s.handleEnablePlugin)
	r.Post("/api/plugins/{id}/disable", s.handleDisablePlugin)
	r.Post("/api/plugins/{id}/toggle", s.handleTogglePlugin)
	r.Get("/api/plugins/{id}/config", s.handleGetPluginConfig)
	r.Post("/api/plugins/{id}/config", s.handleSavePluginConfig)
	r.Get("/api/plugins/{id}/logs", s.handleListPluginLogs)
	r.Post("/api/plugins/{id}/logs/clear", s.handleClearPluginLogs)
	r.Get("/api/plugin-center/panels/{id}", s.handleGetPluginPanel)

	// tg_channel_monitor
	r.Get("/api/plugins/tg_channel_monitor/status", s.handleTGStatus)
	r.Get("/api/plugins/tg_channel_monitor/config", s.handleNamedConfigGet("tg_channel_monitor"))
	r.Post("/api/plugins/tg_channel_monitor/config", s.handleNamedConfigSave("tg_channel_monitor"))
	r.Get("/api/plugins/tg_channel_monitor/channels", s.handleTGListChannels)
	r.Post("/api/plugins/tg_channel_monitor/channels", s.handleTGSaveChannels)
	r.Get("/api/plugins/tg_channel_monitor/matches", s.handleTGMatches)
	r.Get("/api/plugins/tg_channel_monitor/records", s.handleTGMatches)
	r.Post("/api/plugins/tg_channel_monitor/records/{record_id}/retry", s.handleTGRetry)
	r.Post("/api/plugins/tg_channel_monitor/scan", s.handleTGScan)
	r.Get("/api/plugins/tg_channel_monitor/dry-run", s.handleTGDryRun)
	r.Get("/api/plugins/tg_channel_monitor/logs", s.handleNamedLogs("tg_channel_monitor"))

	// quark115
	r.Get("/api/plugins/quark115/status", s.handleQuarkStatus)
	r.Get("/api/plugins/quark115/jobs", s.handleQuarkListJobs)
	r.Post("/api/plugins/quark115/jobs", s.handleQuarkSubmit)
	r.Get("/api/plugins/quark115/jobs/{id}", s.handleQuarkGetJob)
	r.Post("/api/plugins/quark115/jobs/{id}/cancel", s.handleQuarkCancelJob)
	r.Post("/api/plugins/quark115/jobs/{id}/retry", s.handleQuarkRetryJob)
	r.Post("/api/plugins/quark115/submit", s.handleQuarkSubmit)
	r.Post("/api/plugins/quark115/parse", s.handleQuarkParse)

	// hdhive: 管理面（签到 / 解锁历史 / 设置）继续 admin-only
	r.Post("/api/plugins/hdhive/checkin", s.handleHDHiveCheckin)
	r.Post("/api/plugins/hdhive/auto-checkin", s.handleHDHiveAutoCheckin)
	r.Get("/api/plugins/hdhive/checkins", s.handleHDHiveCheckins)
	r.Get("/api/plugins/hdhive/unlock-history", s.handleHDHiveUnlockHistory)
	r.Get("/api/plugins/hdhive/unlock/jobs", s.handleHDHiveUnlockHistory)
	r.Post("/api/plugins/hdhive/unlock", s.handleHDHiveUnlock)
	r.Get("/api/plugins/hdhive/settings", s.handleNamedConfigGet("hdhive"))
	r.Post("/api/plugins/hdhive/settings", s.handleNamedConfigSave("hdhive"))

	// emby_restart
	r.Get("/api/plugins/emby_restart/status", s.handleEmbyRestartStatus)
	r.Get("/api/plugins/emby_restart/config", s.handleNamedConfigGet("emby_restart"))
	r.Post("/api/plugins/emby_restart/config", s.handleNamedConfigSave("emby_restart"))
	r.Post("/api/plugins/emby_restart/trigger", s.handleEmbyRestartTrigger)
	r.Post("/api/plugins/emby_restart/restart", s.handleEmbyRestartTrigger)
	r.Post("/api/plugins/emby_restart/restart_single", s.handleEmbyRestartTrigger)
	r.Get("/api/plugins/emby_restart/history", s.handleEmbyRestartHistory)
	r.Get("/api/plugins/emby_restart/cron_explain", s.handleEmbyRestartCronExplain)

	// notify_template
	r.Get("/api/plugins/notify_template/config", s.handleNamedConfigGet("notify_template"))
	r.Post("/api/plugins/notify_template/config", s.handleNamedConfigSave("notify_template"))
	r.Post("/api/plugins/notify_template/preview", s.handleNotifyTemplatePreview)
	r.Post("/api/plugins/notify_template/test", s.handleNotifyTemplateTest)
	r.Get("/api/plugins/notify_template/template/{template_key}", s.handleNotifyTemplateGetKey)

	// smart_collections
	r.Get("/api/plugins/smart_collections/list", s.handleSmartCollectionsList)
	r.Get("/api/plugins/smart_collections/collections", s.handleSmartCollectionsList)
	r.Get("/api/plugins/smart_collections/rules", s.handleSmartCollectionsList)
	r.Post("/api/plugins/smart_collections/rules", s.handleSmartCollectionCreate)
	r.Put("/api/plugins/smart_collections/rules/{id}", s.handleSmartCollectionUpdate)
	r.Delete("/api/plugins/smart_collections/rules/{id}", s.handleSmartCollectionDelete)
	r.Post("/api/plugins/smart_collections/collection", s.handleSmartCollectionCreate)
	r.Put("/api/plugins/smart_collections/collection/{id}", s.handleSmartCollectionUpdate)
	r.Delete("/api/plugins/smart_collections/collection/{id}", s.handleSmartCollectionDelete)
	r.Post("/api/plugins/smart_collections/collection/{id}/sync", s.handleSmartCollectionSyncOne)
	r.Post("/api/plugins/smart_collections/sync", s.handleSmartCollectionSync)
	r.Post("/api/plugins/smart_collections/sync_all", s.handleSmartCollectionSync)
	r.Get("/api/plugins/smart_collections/logs", s.handleSmartCollectionsLogs)

	// user_backup
	r.Get("/api/plugins/user_backup/status", s.handleUserBackupStatus)
	r.Get("/api/plugins/user_backup/config", s.handleNamedConfigGet("user_backup"))
	r.Post("/api/plugins/user_backup/config", s.handleNamedConfigSave("user_backup"))
	r.Get("/api/plugins/user_backup/list", s.handleUserBackupList)
	r.Post("/api/plugins/user_backup/export", s.handleUserBackupExport)
	r.Post("/api/plugins/user_backup/create", s.handleUserBackupExport)
	r.Post("/api/plugins/user_backup/restore", s.handleUserBackupRestore)
	r.Post("/api/plugins/user_backup/preview", s.handleUserBackupPreview)
	r.Post("/api/plugins/user_backup/upload", s.handleUserBackupUpload)
	r.Get("/api/plugins/user_backup/download/{filename}", s.handleUserBackupDownload)
	r.Delete("/api/plugins/user_backup/delete/{filename}", s.handleUserBackupDelete)

	// view_report
	r.Get("/api/plugins/view_report/status", s.handleViewReportStatus)
	r.Get("/api/plugins/view_report/config", s.handleNamedConfigGet("view_report"))
	r.Post("/api/plugins/view_report/config", s.handleNamedConfigSave("view_report"))
	r.Get("/api/plugins/view_report/preview", s.handleViewReportPreview)
	r.Post("/api/plugins/view_report/preview", s.handleViewReportPreview)
	r.Get("/api/plugins/view_report/preview/{report_type}", s.handleViewReportPreview)
	r.Post("/api/plugins/view_report/send", s.handleViewReportSend)
	r.Post("/api/plugins/view_report/send/{report_type}", s.handleViewReportSend)
	r.Get("/api/plugins/view_report/logs", s.handleNamedLogs("view_report"))
	r.Delete("/api/plugins/view_report/logs", s.handleNamedLogsClear("view_report"))

	// cloud115
	r.Get("/api/plugins/cloud115/status", s.handleCloud115Status)
	r.Get("/api/plugins/cloud115/folders", s.handleCloud115Folders)
	r.Post("/api/plugins/cloud115/test", s.handleCloud115Test)
	r.Post("/api/plugins/cloud115/transfer", s.handleCloud115Transfer)
	r.Post("/api/plugins/cloud115/transfer_link", s.handleCloud115Transfer)
	r.Post("/api/plugins/cloud115/offline", s.handleCloud115Offline)

	// P1 legacy frontend compatibility endpoints
	s.mountCompatRoutes(r)
}

// Routes returns a standalone chi.Router mounted with all plugin routes.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	s.MountRoutes(r)
	return r
}

// ---------------- Generic Handlers ----------------

func (s *Service) handleListPlugins(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListPlugins(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"plugins": items,
		"data":    items,
		"total":   len(items),
	})
}

func (s *Service) handleGetPlugin(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	item, err := s.GetPlugin(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"plugin":  item,
	})
}

func (s *Service) handleEnablePlugin(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	item, err := s.EnablePlugin(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"plugin":  item,
	})
}

func (s *Service) handleDisablePlugin(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	item, err := s.DisablePlugin(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"plugin":  item,
	})
}

func (s *Service) handleTogglePlugin(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	_ = decodeOptionalJSON(r, &req)
	item, err := s.TogglePlugin(r.Context(), id, req.Enabled)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"plugin":  item,
	})
}

func (s *Service) handleGetPluginConfig(w http.ResponseWriter, r *http.Request) {
	s.serveConfigGet(w, r, chi.URLParam(r, "id"))
}

func (s *Service) handleSavePluginConfig(w http.ResponseWriter, r *http.Request) {
	s.serveConfigSave(w, r, chi.URLParam(r, "id"))
}

func (s *Service) handleNamedConfigGet(pluginID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveConfigGet(w, r, pluginID)
	}
}

func (s *Service) handleNamedConfigSave(pluginID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveConfigSave(w, r, pluginID)
	}
}

func (s *Service) serveConfigGet(w http.ResponseWriter, r *http.Request, pluginID string) {
	view, err := s.GetPluginConfig(r.Context(), pluginID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	def, _ := s.GetPlugin(r.Context(), pluginID)
	schemaValues := view.Config
	if def.ID == "view_report" && s.libraryLister != nil {
		if _, hasLibs := view.Config["available_libraries"]; !hasLibs {
			lCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			libs, lErr := s.libraryLister(lCtx)
			cancel()
			if lErr == nil && len(libs) > 0 {
				rawLibs := make([]any, 0, len(libs))
				for _, m := range libs {
					rawLibs = append(rawLibs, m)
				}
				copied := cloneMap(view.Config)
				if copied == nil {
					copied = make(map[string]any)
				}
				copied["available_libraries"] = rawLibs
				schemaValues = copied
			}
		}
	}
	data := map[string]any{
		"schema": pluginConfigSchema(def, schemaValues),
		"values": view.Config,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"plugin_id":  view.PluginID,
		"enabled":    view.Enabled,
		"retired":    view.Retired,
		"config":     view.Config,
		"data":       data,
		"updated_by": view.UpdatedBy,
		"updated_at": view.UpdatedAt,
	})
}

func (s *Service) serveConfigSave(w http.ResponseWriter, r *http.Request, pluginID string) {
	if strings.EqualFold(strings.TrimSpace(pluginID), aiyingID) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	}
	var body map[string]any
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	incoming := body
	if wrapped, ok := body["config"].(map[string]any); ok && len(body) <= 2 {
		incoming = wrapped
	}
	actor, _ := body["actor"].(string)
	if actor == "" {
		actor = "admin"
	}
	view, err := s.SavePluginConfig(r.Context(), pluginID, incoming, actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	def, _ := s.GetPlugin(r.Context(), pluginID)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"plugin_id": view.PluginID,
		"config":    view.Config,
		"data": map[string]any{
			"schema": pluginConfigSchema(def, view.Config),
			"values": view.Config,
		},
		"updated_by": view.UpdatedBy,
		"updated_at": view.UpdatedAt,
	})
}

func (s *Service) handleListPluginLogs(w http.ResponseWriter, r *http.Request) {
	s.serveLogsList(w, r, chi.URLParam(r, "id"))
}

func (s *Service) handleClearPluginLogs(w http.ResponseWriter, r *http.Request) {
	s.serveLogsClear(w, r, chi.URLParam(r, "id"))
}

func (s *Service) handleNamedLogs(pluginID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveLogsList(w, r, pluginID)
	}
}

func (s *Service) handleNamedLogsClear(pluginID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.serveLogsClear(w, r, pluginID)
	}
}

func (s *Service) serveLogsList(w http.ResponseWriter, r *http.Request, pluginID string) {
	limit := parseIntQuery(r, "limit", 100)
	level := strings.TrimSpace(r.URL.Query().Get("level"))
	logs, err := s.ListPluginLogs(r.Context(), pluginID, level, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"plugin_id": pluginID,
		"logs":      logs,
		"items":     logs,
		"data":      logs,
		"total":     len(logs),
	})
}

func (s *Service) serveLogsClear(w http.ResponseWriter, r *http.Request, pluginID string) {
	if err := s.ClearPluginLogs(r.Context(), pluginID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"plugin_id": pluginID,
		"cleared":   true,
	})
}

// ---------------- tg_channel_monitor Handlers ----------------

func (s *Service) handleTGStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetTGMonitorStatus(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleTGListChannels(w http.ResponseWriter, r *http.Request) {
	chans, err := s.ListTGChannels(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"channels": chans,
		"items":    chans,
		"total":    len(chans),
	})
}

func (s *Service) handleTGSaveChannels(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Channels []TGChannelConfig `json:"channels"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	chans, err := s.SaveTGChannels(r.Context(), body.Channels)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"channels": chans,
		"items":    chans,
		"total":    len(chans),
	})
}

func (s *Service) handleTGMatches(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := s.ListTGMatches(r.Context(), q.Get("channel"), q.Get("status"), parseIntQuery(r, "limit", 50))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"matches": items,
		"records": items,
		"items":   items,
		"total":   len(items),
	})
}

func (s *Service) handleTGScan(w http.ResponseWriter, r *http.Request) {
	var req TGScanRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.ScanTGChannels(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleTGDryRun(w http.ResponseWriter, r *http.Request) {
	dry := true
	res, err := s.ScanTGChannels(r.Context(), TGScanRequest{
		Channel: r.URL.Query().Get("channel"),
		DryRun:  &dry,
		Limit:   parseIntQuery(r, "limit", 50),
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleTGRetry(w http.ResponseWriter, r *http.Request) {
	recordID := chi.URLParam(r, "record_id")
	if r.URL.RawPath != "" {
		var err error
		recordID, err = url.PathUnescape(recordID)
		if err != nil {
			writeDomainError(w, ErrInvalidArgument)
			return
		}
	}
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &req)
	rec, err := s.RetryTGMatch(r.Context(), recordID, req.DryRun)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"record":  rec,
		"job_ref": rec.DedupeKey,
	})
}

// ---------------- quark115 Handlers ----------------

func (s *Service) handleQuarkStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetQuark115Status(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleQuarkListJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.ListQuark115Jobs(r.Context(), r.URL.Query().Get("status"), parseIntQuery(r, "limit", 50))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		failedCnt := 0
		for _, it := range j.Items {
			if it.Status == "failed" {
				failedCnt++
			}
		}
		st := j.Status
		if st == "completed" {
			st = "done"
		} else if st == "cancelled" {
			st = "canceled"
		} else if st == "pending" {
			st = "queued"
		}
		items = append(items, map[string]any{
			"id":              j.ID,
			"share_url":       j.ShareURL,
			"share_code":      j.ShareCode,
			"series_id":       j.SeriesID,
			"series_name":     firstNonEmpty(j.SeriesName, j.ShareCode, j.ID),
			"status":          st,
			"total":           j.TotalItems,
			"total_items":     j.TotalItems,
			"done":            j.ProcessedItems,
			"processed_items": j.ProcessedItems,
			"failed":          failedCnt,
			"error":           j.LastError,
			"last_error":      j.LastError,
			"dry_run":         j.DryRun,
			"created_at":      j.CreatedAt,
			"updated_at":      j.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"jobs":   jobs,
		"items":  items,
		"total":  len(jobs),
	})
}

func (s *Service) handleQuarkGetJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.GetQuark115Job(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"job":    job,
	})
}

func (s *Service) handleQuarkSubmit(w http.ResponseWriter, r *http.Request) {
	var req QuarkSubmitRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	job, err := s.SubmitQuark115Job(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"id":     job.ID,
		"job":    job,
	})
}

func (s *Service) handleQuarkParse(w http.ResponseWriter, r *http.Request) {
	var req QuarkParseRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	info, err := s.ParseQuarkShare(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	files := make([]map[string]any, 0, len(info.Items))
	for _, it := range info.Items {
		files = append(files, map[string]any{
			"fid":       it.FileID,
			"fid_token": "",
			"name":      it.FileName,
			"path":      "/" + it.FileName,
			"size":      it.Size,
			"season":    it.Season,
			"episode":   it.Episode,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"title":  info.Title,
		"files":  files,
		"share":  info,
	})
}

func (s *Service) handleQuarkCancelJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.CancelQuark115Job(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"job":    job,
	})
}

func (s *Service) handleQuarkRetryJob(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &req)
	job, err := s.RetryQuark115Job(r.Context(), chi.URLParam(r, "id"), req.DryRun)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"reset":  job.TotalItems,
		"job":    job,
	})
}

// ---------------- hdhive Handlers ----------------

func (s *Service) handleHDHiveStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetHDHiveStatus(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleHDHiveSearchGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.SearchHDHive(r.Context(), HDHiveSearchRequest{
		Query:     firstNonEmpty(q.Get("q"), q.Get("query")),
		MediaType: q.Get("media_type"),
		TMDBID:    q.Get("tmdb_id"),
		Page:      parseIntQuery(r, "page", 1),
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleHDHiveSearchPost(w http.ResponseWriter, r *http.Request) {
	var req HDHiveSearchRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.SearchHDHive(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleHDHiveCheckin(w http.ResponseWriter, r *http.Request) {
	var raw struct {
		AccountID any    `json:"account_id"`
		Mode      string `json:"mode"`
		IsGambler *bool  `json:"is_gambler"`
		DryRun    *bool  `json:"dry_run"`
	}
	if err := decodeOptionalJSON(r, &raw); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var accID string
	switch v := raw.AccountID.(type) {
	case string:
		accID = strings.TrimSpace(v)
	case float64:
		accID = strconv.FormatInt(int64(v), 10)
	case int:
		accID = strconv.Itoa(v)
	}
	mode := strings.TrimSpace(raw.Mode)
	if mode == "" && raw.IsGambler != nil {
		if *raw.IsGambler {
			mode = "gambler"
		} else {
			mode = "normal"
		}
	}
	rec, err := s.CheckinHDHive(r.Context(), HDHiveCheckinRequest{
		AccountID: accID,
		Mode:      mode,
		DryRun:    raw.DryRun,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"checkin": rec,
		"data":    rec,
		"message": rec.Message,
	})
}

func (s *Service) handleHDHiveCheckins(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListHDHiveCheckinHistory(r.Context(), parseIntQuery(r, "limit", 50))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"checkins": items,
		"total":    len(items),
	})
}

func (s *Service) handleHDHiveUnlockHistory(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListHDHiveUnlockHistory(r.Context(), parseIntQuery(r, "limit", 50))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"history": items,
		"total":   len(items),
	})
}

func (s *Service) handleHDHiveUnlock(w http.ResponseWriter, r *http.Request) {
	var req HDHiveUnlockRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rec, err := s.UnlockHDHive(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"unlock": rec,
	})
}

// ---------------- emby_restart Handlers ----------------

func (s *Service) handleEmbyRestartStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetEmbyRestartStatus(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleEmbyRestartTrigger(w http.ResponseWriter, r *http.Request) {
	var raw struct {
		ServerID string `json:"server_id"`
		Mode     string `json:"mode"`
		Index    any    `json:"index"`
		DryRun   *bool  `json:"dry_run"`
	}
	if err := decodeOptionalJSON(r, &raw); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	serverID := strings.TrimSpace(raw.ServerID)
	if serverID == "" && raw.Index != nil {
		if idx, ok := asInt(raw.Index); ok && idx >= 0 {
			if row, err := s.store.getRawConfig(r.Context(), "emby_restart"); err == nil {
				if servers, ok := row.Config["servers"].([]any); ok && idx < len(servers) {
					if srv, ok := servers[idx].(map[string]any); ok {
						if name, ok := srv["name"].(string); ok && strings.TrimSpace(name) != "" {
							serverID = strings.TrimSpace(name)
						}
					}
				}
			}
			if serverID == "" {
				serverID = "server-" + strconv.Itoa(idx)
			}
		}
	}
	res, err := s.TriggerEmbyRestart(r.Context(), EmbyRestartTriggerRequest{
		ServerID: serverID,
		Mode:     raw.Mode,
		DryRun:   raw.DryRun,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleEmbyRestartHistory(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListEmbyRestartHistory(r.Context(), parseIntQuery(r, "limit", 50))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"history": items,
		"total":   len(items),
	})
}

func (s *Service) handleEmbyRestartCronExplain(w http.ResponseWriter, r *http.Request) {
	expr := firstNonEmpty(
		r.URL.Query().Get("expr"),
		r.URL.Query().Get("cron"),
		s.configString(r.Context(), "emby_restart", "cron", "0 4 * * *"),
	)
	res, err := s.ExplainCron(expr)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------- notify_template Handlers ----------------

func (s *Service) handleNotifyTemplatePreview(w http.ResponseWriter, r *http.Request) {
	var req NotifyTemplatePreviewRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.PreviewNotifyTemplate(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleNotifyTemplateTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TemplateKey  string            `json:"template_key"`
		Template     string            `json:"template,omitempty"`
		TemplateText string            `json:"template_text,omitempty"`
		Variables    map[string]string `json:"variables,omitempty"`
		Target       string            `json:"target,omitempty"`
		DryRun       *bool             `json:"dry_run,omitempty"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.SendTestNotifyTemplate(r.Context(), NotifyTemplatePreviewRequest{
		TemplateKey:  req.TemplateKey,
		Template:     req.Template,
		TemplateText: req.TemplateText,
		Variables:    req.Variables,
	}, req.Target, req.DryRun)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleNotifyTemplateGetKey(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "template_key")
	tpl := s.configString(r.Context(), "notify_template", key, "")
	if tpl == "" {
		writeDomainError(w, ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"template_key": key,
		"template":     tpl,
	})
}

// ---------------- smart_collections Handlers ----------------

func smartCollectionView(rule SmartCollectionRule) map[string]any {
	return map[string]any{
		"id":            rule.ID,
		"name":          rule.Name,
		"icon":          "fa-layer-group",
		"icon_color":    "from-purple-500 to-pink-500",
		"source_type":   rule.SourceType,
		"source_config": rule.SourceConfig,
		"min_rating":    rule.MinRating,
		"update_mode":   rule.UpdateMode,
		"enabled":       rule.Enabled,
		"is_enabled":    rule.Enabled,
		"last_sync":     rule.LastSyncAt,
		"last_sync_at":  rule.LastSyncAt,
		"last_count":    rule.LastCount,
		"item_count":    rule.LastCount,
		"created_at":    rule.CreatedAt,
		"updated_at":    rule.UpdatedAt,
	}
}

func decodeSmartCollectionRule(r *http.Request) (SmartCollectionRule, error) {
	var raw struct {
		ID           int64          `json:"id"`
		Name         string         `json:"name"`
		SourceType   string         `json:"source_type"`
		SourceConfig map[string]any `json:"source_config"`
		MinRating    float64        `json:"min_rating"`
		UpdateMode   string         `json:"update_mode"`
		Enabled      *bool          `json:"enabled"`
		IsEnabled    *bool          `json:"is_enabled"`
	}
	if err := decodeRequiredJSON(r, &raw); err != nil {
		return SmartCollectionRule{}, err
	}
	enabled := true
	if raw.Enabled != nil {
		enabled = *raw.Enabled
	} else if raw.IsEnabled != nil {
		enabled = *raw.IsEnabled
	}
	return SmartCollectionRule{
		ID:           raw.ID,
		Name:         raw.Name,
		SourceType:   raw.SourceType,
		SourceConfig: raw.SourceConfig,
		MinRating:    raw.MinRating,
		UpdateMode:   raw.UpdateMode,
		Enabled:      enabled,
	}, nil
}

func (s *Service) handleSmartCollectionsList(w http.ResponseWriter, r *http.Request) {
	rules, err := s.ListSmartCollections(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	views := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		views = append(views, smartCollectionView(rule))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   views,
		"rules":  rules,
		"items":  rules,
		"total":  len(rules),
	})
}

func (s *Service) handleSmartCollectionCreate(w http.ResponseWriter, r *http.Request) {
	rule, err := decodeSmartCollectionRule(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	saved, err := s.UpsertSmartCollectionRule(r.Context(), rule)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   smartCollectionView(saved),
		"rule":   saved,
	})
}

func (s *Service) handleSmartCollectionUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid rule id")
		return
	}
	rule, err := decodeSmartCollectionRule(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rule.ID = id
	saved, err := s.UpsertSmartCollectionRule(r.Context(), rule)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   smartCollectionView(saved),
		"rule":   saved,
	})
}

func (s *Service) handleSmartCollectionDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid rule id")
		return
	}
	if err := s.DeleteSmartCollectionRule(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"deleted": id,
	})
}

func (s *Service) handleSmartCollectionSync(w http.ResponseWriter, r *http.Request) {
	var req SmartCollectionSyncRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.SyncSmartCollections(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleSmartCollectionSyncOne(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid rule id")
		return
	}
	var req SmartCollectionSyncRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	req.RuleID = id
	res, err := s.SyncSmartCollections(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleSmartCollectionsLogs(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r, "limit", 20)
	level := strings.TrimSpace(r.URL.Query().Get("level"))
	logs, err := s.ListPluginLogs(r.Context(), "smart_collections", level, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	enriched := make([]map[string]any, 0, len(logs))
	for _, entry := range logs {
		st := "success"
		switch strings.ToLower(entry.Level) {
		case "error":
			st = "error"
		case "warn", "warning":
			st = "warning"
		}
		action := "sync"
		if strings.Contains(entry.Message, "saved rule") {
			action = "save"
		}
		enriched = append(enriched, map[string]any{
			"id":              entry.ID,
			"plugin_id":       entry.PluginID,
			"level":           entry.Level,
			"status":          st,
			"action":          action,
			"collection_name": "系统",
			"message":         entry.Message,
			"created_at":      entry.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"plugin_id": "smart_collections",
		"logs":      logs,
		"items":     enriched,
		"data":      enriched,
		"total":     len(enriched),
	})
}

// ---------------- user_backup Handlers ----------------

func (s *Service) handleUserBackupStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetUserBackupStatus(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func defaultUserBackupRestoreFields() []map[string]any {
	return []map[string]any{
		{"key": "username", "label": "用户名"},
		{"key": "email", "label": "邮箱"},
		{"key": "enabled", "label": "账号状态"},
		{"key": "expires_at", "label": "到期时间"},
	}
}

func (s *Service) handleUserBackupList(w http.ResponseWriter, r *http.Request) {
	files, err := s.ListUserBackups(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    files,
		"backups": files,
		"total":   len(files),
	})
}

func (s *Service) handleUserBackupExport(w http.ResponseWriter, r *http.Request) {
	var req BackupExportRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	info, err := s.ExportUserBackup(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"backup": info,
		"data": map[string]any{
			"filename":        info.Filename,
			"size":            info.SizeBytes,
			"size_bytes":      info.SizeBytes,
			"created_at":      info.CreatedAt,
			"webdav_uploaded": false,
		},
	})
}

func (s *Service) handleUserBackupRestore(w http.ResponseWriter, r *http.Request) {
	var req BackupRestoreRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.RestoreUserBackup(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	msg := "恢复已完成"
	if res.DryRun {
		msg = "dry_run 预览完成"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      res.Status,
		"filename":    res.Filename,
		"mode":        res.Mode,
		"dry_run":     res.DryRun,
		"confirmed":   res.Confirmed,
		"user_count":  res.UserCount,
		"restored":    res.Restored,
		"executed_at": res.ExecutedAt,
		"message":     msg,
		"data": map[string]any{
			"success_count": res.Restored,
			"user_count":    res.UserCount,
			"restored":      res.Restored,
			"dry_run":       res.DryRun,
		},
	})
}

func (s *Service) handleUserBackupPreview(w http.ResponseWriter, r *http.Request) {
	var req BackupRestoreRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	dry := true
	req.DryRun = &dry
	res, err := s.RestoreUserBackup(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      res.Status,
		"filename":    res.Filename,
		"mode":        res.Mode,
		"dry_run":     res.DryRun,
		"confirmed":   res.Confirmed,
		"user_count":  res.UserCount,
		"restored":    res.Restored,
		"executed_at": res.ExecutedAt,
		"data": map[string]any{
			"diffs":      []any{},
			"diff_count": 0,
			"user_count": res.UserCount,
			"filename":   res.Filename,
		},
	})
}

func (s *Service) handleUserBackupUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_multipart", err.Error())
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "missing_file", "multipart field 'file' is required")
		return
	}
	defer file.Close()
	rawDisposition := header.Header.Get("Content-Disposition")
	if strings.Contains(rawDisposition, "..") || strings.Contains(rawDisposition, "/") || strings.Contains(rawDisposition, `\`) {
		writeDomainError(w, ErrPathTraversal)
		return
	}
	filename := firstNonEmpty(r.FormValue("filename"), header.Filename)
	info, err := s.UploadUserBackup(r.Context(), filename, file, 10<<20)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	formattedUsers := make([]map[string]any, 0)
	if _, rawBytes, rErr := s.ReadUserBackupFile(r.Context(), info.Filename); rErr == nil {
		if parsed, pErr := parseBackupUsers(info.Filename, rawBytes); pErr == nil {
			for _, u := range parsed {
				formattedUsers = append(formattedUsers, map[string]any{
					"用户ID":     u.UserID,
					"用户名":      u.Username,
					"user_id":  u.UserID,
					"username": u.Username,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"backup": info,
		"data": map[string]any{
			"temp_filename":  info.Filename,
			"filename":       info.Filename,
			"size":           info.SizeBytes,
			"user_count":     len(formattedUsers),
			"users":          formattedUsers,
			"restore_fields": defaultUserBackupRestoreFields(),
		},
	})
}

func (s *Service) handleUserBackupDownload(w http.ResponseWriter, r *http.Request) {
	rawName := rawPathParam(r, "filename")
	cleanName, data, err := s.ReadUserBackupFile(r.Context(), rawName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+cleanName+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Service) handleUserBackupDelete(w http.ResponseWriter, r *http.Request) {
	rawName := rawPathParam(r, "filename")
	if err := s.DeleteUserBackup(r.Context(), rawName); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"deleted": rawName,
	})
}

// ---------------- view_report Handlers ----------------

func (s *Service) handleViewReportStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetViewReportStatus(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleViewReportPreview(w http.ResponseWriter, r *http.Request) {
	rt := firstNonEmpty(chi.URLParam(r, "report_type"), r.URL.Query().Get("report_type"), "daily")
	if r.Method == http.MethodPost {
		var body struct {
			ReportType string `json:"report_type"`
		}
		if err := decodeOptionalJSON(r, &body); err == nil && strings.TrimSpace(body.ReportType) != "" {
			rt = body.ReportType
		}
	}
	res, err := s.PreviewViewReport(r.Context(), rt)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"report":  res,
		"data": map[string]any{
			"text":          res.SummaryText,
			"report_type":   res.ReportType,
			"period_label":  res.PeriodLabel,
			"total_plays":   res.TotalPlays,
			"total_minutes": res.TotalMinutes,
			"active_users":  res.ActiveUsers,
			"top_items":     res.TopItems,
			"generated_at":  res.GeneratedAt,
		},
	})
}

func (s *Service) handleViewReportSend(w http.ResponseWriter, r *http.Request) {
	var req ViewReportSendRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if rt := strings.TrimSpace(chi.URLParam(r, "report_type")); rt != "" {
		req.ReportType = rt
	}
	res, err := s.SendViewReport(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------- cloud115 Handlers ----------------

func (s *Service) handleCloud115Status(w http.ResponseWriter, r *http.Request) {
	status, err := s.GetCloud115Status(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Service) handleCloud115Folders(w http.ResponseWriter, r *http.Request) {
	folders, err := s.ListCloud115Folders(r.Context(), r.URL.Query().Get("cid"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"folders": folders,
		"total":   len(folders),
	})
}

func (s *Service) handleCloud115Test(w http.ResponseWriter, r *http.Request) {
	var req Cloud115ConnectivityRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.TestCloud115Connectivity(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleCloud115Transfer(w http.ResponseWriter, r *http.Request) {
	var req Cloud115TransferRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.TransferCloud115Link(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------- HTTP Utilities ----------------

func rawPathParam(r *http.Request, key string) string {
	val := chi.URLParam(r, key)
	if r != nil && r.URL != nil && r.URL.RawPath != "" {
		parts := strings.Split(strings.Trim(r.URL.RawPath, "/"), "/")
		if len(parts) > 0 {
			last := parts[len(parts)-1]
			if last != "" {
				return last
			}
		}
	}
	if unesc, err := url.PathUnescape(val); err == nil {
		_ = unesc
	}
	return val
}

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
	case errors.Is(err, errTGScanBusy), errors.Is(err, errTGTransferDeferred):
		writeErrorJSON(w, http.StatusConflict, "tg_busy", err.Error())
	case errors.Is(err, ErrPluginRetired):
		writeErrorJSON(w, http.StatusForbidden, "plugin_retired", err.Error())
	case errors.Is(err, ErrPluginDisabled):
		writeErrorJSON(w, http.StatusConflict, "plugin_disabled", err.Error())
	case errors.Is(err, ErrEncryptionKeyRequired):
		writeErrorJSON(w, http.StatusServiceUnavailable, "encryption_key_required", err.Error())
	case errors.Is(err, ErrPathTraversal):
		writeErrorJSON(w, http.StatusBadRequest, "path_traversal_forbidden", err.Error())
	case errors.Is(err, ErrConfirmationRequired):
		writeErrorJSON(w, http.StatusBadRequest, "confirmation_required", err.Error())
	case errors.Is(err, ErrInvalidStateTransition):
		writeErrorJSON(w, http.StatusConflict, "invalid_state_transition", err.Error())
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
		"status":  "error",
		"success": false,
		"code":    errCode,
		"error":   msg,
		"message": msg,
		"detail":  msg,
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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
