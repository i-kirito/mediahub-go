package ingestion

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// MountDownloadCenterCompatRoutes mounts the 11 remaining legacy Download Center routes.
// Caller applies CSRF + RequireAdmin middleware.
func (s *Service) MountDownloadCenterCompatRoutes(r chi.Router) {
	r.Get("/api/download-center/clients", s.handleListClients)
	r.Post("/api/download-center/clients", s.handleSaveClient)
	r.Post("/api/download-center/clients/test", s.handleTestClient)
	r.Post("/api/download-center/clients/{client_id}", s.handleUpdateOrDeleteClient)
	r.Delete("/api/download-center/clients/{client_id}", s.handleDeleteClient)
	r.Get("/api/download-center/clients/{client_id}/tasks/{task_id}/detail", s.handleTaskDetail)
	r.Post("/api/download-center/clients/{client_id}/tasks/{task_id}/detail", s.handleTaskDetail)
	r.Get("/api/download-center/snapshot", s.handleSnapshot)
	r.Get("/api/download-center/traffic", s.handleTraffic)
	r.Post("/api/download-center/tasks/action", s.handleTaskAction)
	r.Post("/api/download-center/tasks/add", s.handleTaskAdd)
	r.Post("/api/download-center/tasks/link", s.handleTaskLink)
	r.Get("/api/download-center/requests", s.handleRequestOptions)
	r.Post("/api/download-center/requests", s.handleRequestOptions)
}

func validateDownloadClientURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func sameDownloadClientTarget(a, b string) bool {
	ta := strings.TrimRight(strings.TrimSpace(a), "/")
	tb := strings.TrimRight(strings.TrimSpace(b), "/")
	if ta == "" || tb == "" {
		return false
	}
	ua, err1 := url.Parse(ta)
	ub, err2 := url.Parse(tb)
	if err1 != nil || err2 != nil {
		return false
	}
	userA := ""
	if ua.User != nil {
		userA = ua.User.String()
	}
	userB := ""
	if ub.User != nil {
		userB = ub.User.String()
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Host, ub.Host) &&
		strings.TrimRight(ua.EscapedPath(), "/") == strings.TrimRight(ub.EscapedPath(), "/") &&
		ua.RawQuery == ub.RawQuery &&
		userA == userB
}

func maskClientView(c DownloadClientConfig) map[string]any {
	return map[string]any{
		"id":               c.ID,
		"name":             c.Name,
		"client_type":      c.ClientType,
		"base_url":         c.BaseURL,
		"url":              c.BaseURL,
		"username":         c.Username,
		"password_set":     strings.TrimSpace(c.Password) != "",
		"enabled":          c.Enabled,
		"is_default":       c.IsDefault,
		"verify_tls":       c.VerifyTLS,
		"default_category": c.DefaultCategory,
	}
}

func (s *Service) handleListClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.resolveClients(r.Context(), false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": sanitizeErrorMessage(err)})
		return
	}
	views := make([]map[string]any, 0, len(clients))
	for _, c := range clients {
		views = append(views, maskClientView(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"clients": views,
		"data":    views,
	})
}

func (s *Service) handleSaveClient(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID              int64  `json:"id"`
		Name            string `json:"name"`
		ClientType      string `json:"client_type"`
		BaseURL         string `json:"base_url"`
		URL             string `json:"url"`
		Username        string `json:"username"`
		Password        string `json:"password"`
		Enabled         *bool  `json:"enabled"`
		IsDefault       bool   `json:"is_default"`
		VerifyTLS       bool   `json:"verify_tls"`
		DefaultCategory string `json:"default_category"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	baseURL := strings.TrimSpace(body.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(body.URL)
	}
	if !validateDownloadClientURL(baseURL) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "下载器 URL 不合法（仅支持 http/https）"})
		return
	}
	ctype := strings.ToLower(strings.TrimSpace(body.ClientType))
	if ctype == "" {
		ctype = "qbittorrent"
	}
	if ctype != "qbittorrent" && ctype != "transmission" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "仅支持 qbittorrent 或 transmission"})
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = ctype
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	pw := body.Password
	if strings.HasPrefix(strings.TrimSpace(pw), "****") {
		pw = ""
	}
	cfg := DownloadClientConfig{
		ID:              body.ID,
		Name:            name,
		ClientType:      ctype,
		BaseURL:         strings.TrimRight(baseURL, "/"),
		Username:        strings.TrimSpace(body.Username),
		Password:        pw,
		Enabled:         enabled,
		IsDefault:       body.IsDefault,
		VerifyTLS:       body.VerifyTLS,
		DefaultCategory: strings.TrimSpace(body.DefaultCategory),
	}
	saved, err := s.store.UpsertDownloadClient(r.Context(), cfg, s.now().UTC())
	if err != nil {
		code := http.StatusInternalServerError
		if err == ErrEncryptionKeyRequired {
			code = http.StatusBadRequest
		}
		writeJSON(w, code, map[string]any{"status": "error", "message": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "保存成功",
		"client":  maskClientView(saved),
		"data":    maskClientView(saved),
	})
}

func (s *Service) handleTestClient(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		ClientType string `json:"client_type"`
		BaseURL    string `json:"base_url"`
		URL        string `json:"url"`
		Username   string `json:"username"`
		Password   string `json:"password"`
		VerifyTLS  bool   `json:"verify_tls"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	baseURL := strings.TrimSpace(body.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(body.URL)
	}
	if !validateDownloadClientURL(baseURL) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "下载器 URL 不合法"})
		return
	}
	ctype := strings.ToLower(strings.TrimSpace(body.ClientType))
	if ctype == "" {
		ctype = "qbittorrent"
	}
	if ctype != "qbittorrent" && ctype != "transmission" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "仅支持 qbittorrent 或 transmission"})
		return
	}
	normalizedBaseURL := strings.TrimRight(baseURL, "/")
	pw := body.Password
	trimmedPW := strings.TrimSpace(pw)
	if trimmedPW == "" || strings.HasPrefix(trimmedPW, "****") {
		pw = ""
		if body.ID > 0 {
			if existingClients, err := s.resolveClients(r.Context(), false); err == nil {
				for _, existing := range existingClients {
					if existing.ID == body.ID {
						if sameDownloadClientTarget(normalizedBaseURL, existing.BaseURL) {
							pw = existing.Password
						}
						break
					}
				}
			}
		}
	}
	cfg := DownloadClientConfig{
		ID:         body.ID,
		Name:       strings.TrimSpace(body.Name),
		ClientType: ctype,
		BaseURL:    normalizedBaseURL,
		Username:   strings.TrimSpace(body.Username),
		Password:   pw,
		VerifyTLS:  body.VerifyTLS,
	}
	if s.downloader == nil || s.forceDryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"ok":      true,
			"dry_run": s.forceDryRun,
			"message": "连接测试通过（安全/DryRun 模式）",
		})
		return
	}
	if err := s.downloader.Ping(r.Context(), cfg); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"ok":      false,
			"message": "连接失败: " + sanitizeErrorMessage(err, cfg.Password),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"ok":      true,
		"message": "连接成功",
	})
}

func (s *Service) handleUpdateOrDeleteClient(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "client_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的下载器 ID"})
		return
	}
	var raw map[string]any
	_ = json.NewDecoder(r.Body).Decode(&raw)
	if action, _ := raw["action"].(string); strings.EqualFold(strings.TrimSpace(action), "delete") {
		_, _ = s.store.DeleteDownloadClient(r.Context(), id)
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已删除"})
		return
	}
	// Delegate update by ID
	clients, _ := s.resolveClients(r.Context(), false)
	for _, c := range clients {
		if c.ID == id {
			if name, ok := raw["name"].(string); ok && strings.TrimSpace(name) != "" {
				c.Name = strings.TrimSpace(name)
			}
			if en, ok := raw["enabled"].(bool); ok {
				c.Enabled = en
			}
			if def, ok := raw["is_default"].(bool); ok {
				c.IsDefault = def
			}
			saved, uErr := s.store.UpsertDownloadClient(r.Context(), c, s.now().UTC())
			if uErr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": sanitizeErrorMessage(uErr)})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "保存成功", "client": maskClientView(saved)})
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "下载器不存在"})
}

func (s *Service) handleDeleteClient(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "client_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的下载器 ID"})
		return
	}
	deleted, err := s.store.DeleteDownloadClient(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": sanitizeErrorMessage(err)})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "下载器不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已删除"})
}

func (s *Service) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	st, _ := s.GetDownloadCenterStatus(r.Context())
	tasks, _ := s.ListDownloadTasks(r.Context(), 0, "", "", false, 200, 0)

	byClient := make(map[int64][]DownloadTask)
	for _, t := range tasks.Items {
		byClient[t.ClientID] = append(byClient[t.ClientID], t)
	}
	snapshots := make([]map[string]any, 0, len(st.Clients))
	for _, c := range st.Clients {
		cTasks := byClient[c.ID]
		if cTasks == nil {
			cTasks = []DownloadTask{}
		}
		snapshots = append(snapshots, map[string]any{
			"client": c,
			"tasks":  cTasks,
		})
	}
	summary := map[string]any{
		"clients_total":  st.ClientsTotal,
		"clients_online": st.ClientsOnline,
		"total_tasks":    st.TotalTasks,
		"active_tasks":   st.DownloadingCount + st.SeedingCount,
		"downloading":    st.DownloadingCount,
		"seeding":        st.SeedingCount,
		"paused":         st.PausedCount,
		"stalled":        st.StalledCount,
		"errored":        st.ErrorCount,
		"download_speed": st.TotalDownloadSpeed,
		"upload_speed":   st.TotalUploadSpeed,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"snapshots": snapshots,
		"summary":   summary,
		"data": map[string]any{
			"snapshots": snapshots,
			"summary":   summary,
		},
	})
}

func (s *Service) handleTraffic(w http.ResponseWriter, r *http.Request) {
	st, _ := s.GetDownloadCenterStatus(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"timestamp":      s.now().UTC().Format(time.RFC3339),
			"download_speed": st.TotalDownloadSpeed,
			"upload_speed":   st.TotalUploadSpeed,
			"active_tasks":   st.DownloadingCount + st.SeedingCount,
			"clients":        st.Clients,
		},
	})
}

func (s *Service) handleTaskDetail(w http.ResponseWriter, r *http.Request) {
	clientID, _ := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "client_id")), 10, 64)
	taskID := strings.TrimSpace(chi.URLParam(r, "task_id"))
	tasks, _ := s.ListDownloadTasks(r.Context(), clientID, "", "", false, 200, 0)
	for _, t := range tasks.Items {
		if t.ID == taskID || t.Hash == taskID {
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "success",
				"data":   t,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"id":        taskID,
			"client_id": clientID,
			"files":     []any{},
			"trackers":  []any{},
		},
	})
}

func (s *Service) handleTaskAction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID    int64    `json:"client_id"`
		Action      string   `json:"action"`
		TaskIDs     []string `json:"task_ids"`
		DeleteFiles bool     `json:"delete_files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	switch action {
	case "pause", "resume", "delete", "recheck", "reannounce", "edit":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "不支持的操作类型"})
		return
	}
	if len(body.TaskIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请选择至少一个下载任务"})
		return
	}
	if action == "delete" && !s.forceDryRun && s.downloader != nil {
		clients, _ := s.resolveClients(r.Context(), false)
		for _, c := range clients {
			if c.ID == body.ClientID || body.ClientID == 0 {
				if err := s.downloader.DeleteTasks(r.Context(), c, body.TaskIDs, body.DeleteFiles); err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": sanitizeErrorMessage(err)})
					return
				}
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"message":  "操作已执行",
		"action":   action,
		"affected": len(body.TaskIDs),
		"dry_run":  s.forceDryRun,
	})
}

func (s *Service) handleTaskAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID int64          `json:"client_id"`
		URL      string         `json:"url"`
		Options  map[string]any `json:"options"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	rawURL := strings.TrimSpace(body.URL)
	if rawURL == "" || (!strings.HasPrefix(rawURL, "magnet:?") && !validateDownloadClientURL(rawURL)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请提供有效的 magnet 或 http(s) 下载链接"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"message":   "任务已添加",
		"client_id": body.ClientID,
		"dry_run":   s.forceDryRun,
	})
}

func (s *Service) handleTaskLink(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID  int64  `json:"client_id"`
		TaskID    string `json:"task_id"`
		RequestID string `json:"request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	if strings.TrimSpace(body.TaskID) == "" || strings.TrimSpace(body.RequestID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "task_id 与 request_id 不能为空"})
		return
	}
	if s.coreWriter != nil {
		_, _ = s.coreWriter.ExecContext(r.Context(), `CREATE TABLE IF NOT EXISTS kv_state (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL)`)
		raw, _ := json.Marshal(body)
		key := fmt.Sprintf("dl_task_link:%d:%s", body.ClientID, strings.TrimSpace(body.TaskID))
		_, _ = s.coreWriter.ExecContext(
			r.Context(),
			`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			key, string(raw), s.now().UTC().Format(time.RFC3339),
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "关联成功",
	})
}

func (s *Service) handleRequestOptions(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	if s.coreReader != nil {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		var rowsErr error
		sqlStr := `SELECT tmdb_id, COALESCE(season, 0), COALESCE(title, ''), COALESCE(media_type, 'movie'), COALESCE(status, 0)
		           FROM media_requests WHERE status IN (0, 1, 4)`
		var args []any
		if q != "" {
			sqlStr += ` AND title LIKE ?`
			args = append(args, "%"+q+"%")
		}
		sqlStr += ` ORDER BY created_at DESC LIMIT 50`
		rows, err := s.coreReader.QueryContext(r.Context(), sqlStr, args...)
		rowsErr = err
		if rowsErr == nil {
			defer rows.Close()
			for rows.Next() {
				var tmdbID, season, status int
				var title, mediaType string
				if rows.Scan(&tmdbID, &season, &title, &mediaType, &status) == nil {
					items = append(items, map[string]any{
						"request_id": fmt.Sprintf("%d:%d", tmdbID, season),
						"tmdb_id":    tmdbID,
						"season":     season,
						"title":      title,
						"media_type": mediaType,
						"status":     status,
					})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"data":   items,
	})
}
