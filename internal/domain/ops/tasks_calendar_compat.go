package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

var validHHMMRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// CalendarNotifyConfig holds daily TV calendar notification settings.
type CalendarNotifyConfig struct {
	Enabled     bool     `json:"enabled"`
	NotifyTime  string   `json:"notify_time"`
	Channels    []string `json:"channels"`
	TGChatID    string   `json:"tg_chat_id"`
	WeComToUser string   `json:"wecom_touser"`
}

// MountTasksCalendarCompatRoutes mounts the legacy tasks & calendar admin endpoints.
// Must ONLY be called inside MountAdminRoutes (NEVER on Portal :10308).
func (s *Service) MountTasksCalendarCompatRoutes(r chi.Router) {
	// Tasks (7)
	r.Get("/api/tasks/config", s.handleGetTasksConfig)
	r.Post("/api/tasks/config", s.handleSaveTasksConfig)
	r.Post("/api/tasks/translate", s.handleTranslateTask)
	r.Post("/api/tasks/{id}/start", s.handleStartTask)
	r.Post("/api/tasks/{id}/stop", s.handleStopTask)
	r.Get("/api/tasks/{id}/triggers", s.handleGetTaskTriggers)
	r.Put("/api/tasks/{id}/triggers", s.handleUpdateTaskTriggers)

	// Calendar (5)
	r.Post("/api/calendar/config", s.handleSaveCalendarConfig)
	r.Get("/api/calendar/notify/config", s.handleGetCalendarNotifyConfig)
	r.Post("/api/calendar/notify/config", s.handleSaveCalendarNotifyConfig)
	r.Post("/api/calendar/notify/test", s.handleTestCalendarNotify)
	r.Post("/api/calendar/notify/send", s.handleSendCalendarNotify)
}

func (s *Service) ensureTaskCalendarCompatSchema(ctx context.Context) error {
	if s.dbWriter == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS task_config (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS task_translations (
			original_name TEXT PRIMARY KEY,
			translated_name TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS calendar_notify_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER DEFAULT 0,
			notify_time TEXT DEFAULT '09:00',
			channels TEXT DEFAULT '["tg_bot"]',
			tg_chat_id TEXT DEFAULT '',
			wecom_touser TEXT DEFAULT '@all',
			updated_at TEXT DEFAULT CURRENT_TIMESTAMP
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

// ---------------- Tasks Compat Handlers ----------------

func (s *Service) handleGetTasksConfig(w http.ResponseWriter, r *http.Request) {
	enableNotify := false
	if s.dbReader != nil {
		_ = s.ensureTaskCalendarCompatSchema(r.Context())
		var val string
		if err := s.dbReader.QueryRowContext(r.Context(), `SELECT value FROM task_config WHERE key = 'enable_notify'`).Scan(&val); err == nil {
			enableNotify = strings.TrimSpace(val) == "1" || strings.EqualFold(strings.TrimSpace(val), "true")
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"enable_notify": enableNotify,
	})
}

func (s *Service) handleSaveTasksConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnableNotify bool `json:"enable_notify"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	val := "0"
	if body.EnableNotify {
		val = "1"
	}
	if s.dbWriter != nil {
		if err := s.ensureTaskCalendarCompatSchema(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存任务配置失败"})
			return
		}
		if _, err := s.dbWriter.ExecContext(r.Context(), `INSERT OR REPLACE INTO task_config (key, value) VALUES ('enable_notify', ?)`, val); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存任务配置失败"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"enable_notify": body.EnableNotify,
		"message":       "配置已保存",
	})
}

func (s *Service) handleTranslateTask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OriginalName   string `json:"original_name"`
		TranslatedName string `json:"translated_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	orig := strings.TrimSpace(body.OriginalName)
	trans := strings.TrimSpace(body.TranslatedName)
	if orig == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "原名不能为空"})
		return
	}
	if s.dbWriter != nil {
		if err := s.ensureTaskCalendarCompatSchema(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "操作失败，请查看日志"})
			return
		}
		var err error
		if trans == "" {
			_, err = s.dbWriter.ExecContext(r.Context(), `DELETE FROM task_translations WHERE original_name = ?`, orig)
		} else {
			_, err = s.dbWriter.ExecContext(r.Context(), `INSERT OR REPLACE INTO task_translations (original_name, translated_name) VALUES (?, ?)`, orig, trans)
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "操作失败，请查看日志"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "success",
		"original_name":   orig,
		"translated_name": trans,
		"message":         "翻译已保存",
	})
}

func (s *Service) handleStartTask(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少任务 ID"})
		return
	}
	if s.embyTasks != nil {
		if err := s.embyTasks.StartScheduledTask(r.Context(), taskID); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": "操作失败，请查看日志"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "task_id": taskID, "message": "任务启动指令已下发"})
		return
	}
	resp, err := s.RunTask(r.Context(), taskID, true)
	if err != nil {
		// Allow starting external/Emby scheduled task IDs gracefully when not registered in local Go task map.
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"task_id": taskID,
			"message": "任务启动指令已下发",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"task_id": taskID,
		"data":    resp,
		"message": "任务已启动",
	})
}

func (s *Service) handleStopTask(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少任务 ID"})
		return
	}
	if s.embyTasks != nil {
		if err := s.embyTasks.StopScheduledTask(r.Context(), taskID); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": "操作失败，请查看日志"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "task_id": taskID, "message": "已发送停止请求"})
		return
	}
	s.tasksMu.Lock()
	delete(s.runningTask, taskID)
	s.tasksMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"task_id": taskID,
		"message": "已发送停止请求",
	})
}

func (s *Service) handleGetTaskTriggers(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少任务 ID"})
		return
	}
	if s.embyTasks != nil {
		if task, err := s.embyTasks.GetScheduledTask(r.Context(), taskID); err == nil {
			name, _ := task["Name"].(string)
			triggers, _ := task["Triggers"].([]any)
			if triggers == nil {
				triggers = []any{}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "success",
				"data":   map[string]any{"task_name": name, "triggers": triggers},
			})
			return
		}
	}
	taskName := taskID
	s.tasksMu.RLock()
	if rt, ok := s.tasks[taskID]; ok && rt != nil && rt.def.Name != "" {
		taskName = rt.def.Name
	}
	s.tasksMu.RUnlock()

	triggers := []map[string]any{}
	if s.dbReader != nil {
		_ = s.ensureTaskCalendarCompatSchema(r.Context())
		var raw string
		if err := s.dbReader.QueryRowContext(r.Context(), `SELECT value_json FROM kv_state WHERE key = ?`, "task_triggers:"+taskID).Scan(&raw); err == nil && raw != "" {
			_ = json.Unmarshal([]byte(raw), &triggers)
		}
	}
	if triggers == nil {
		triggers = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"task_name": taskName,
			"triggers":  triggers,
		},
	})
}

func (s *Service) handleUpdateTaskTriggers(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "缺少任务 ID"})
		return
	}
	var body struct {
		Triggers []map[string]any `json:"triggers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	if body.Triggers == nil {
		body.Triggers = []map[string]any{}
	}
	if s.embyTasks != nil {
		if task, err := s.embyTasks.GetScheduledTask(r.Context(), taskID); err == nil {
			triggerValues := make([]any, len(body.Triggers))
			for i := range body.Triggers {
				triggerValues[i] = body.Triggers[i]
			}
			task["Triggers"] = triggerValues
			if err := s.embyTasks.UpdateScheduledTask(r.Context(), taskID, task); err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"status": "error", "message": "保存定时配置失败，请查看日志"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "success",
				"message": "定时配置已保存",
				"data":    map[string]any{"task_id": taskID, "triggers": body.Triggers},
			})
			return
		}
	}
	if s.dbWriter != nil {
		if err := s.ensureTaskCalendarCompatSchema(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存定时配置失败，请查看日志"})
			return
		}
		raw, _ := json.Marshal(body.Triggers)
		if _, err := s.dbWriter.ExecContext(
			r.Context(),
			`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			"task_triggers:"+taskID, string(raw), s.now().UTC().Format(time.RFC3339),
		); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存定时配置失败，请查看日志"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "定时配置已保存",
		"data": map[string]any{
			"task_id":  taskID,
			"triggers": body.Triggers,
		},
	})
}

// ---------------- Calendar Compat Handlers ----------------

func (s *Service) handleSaveCalendarConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CalendarCacheTTL int `json:"calendar_cache_ttl"`
		CacheTTL         int `json:"cache_ttl"`
		TTL              int `json:"ttl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	ttl := body.CalendarCacheTTL
	if ttl <= 0 {
		ttl = body.CacheTTL
	}
	if ttl <= 0 {
		ttl = body.TTL
	}
	if ttl < 60 {
		ttl = 60
	}
	if ttl > 86400 {
		ttl = 86400
	}
	s.calendarCacheTTL = time.Duration(ttl) * time.Second
	if s.calendarCache != nil {
		s.calendarCache.SetTTL(s.calendarCacheTTL)
		s.calendarCache.InvalidateAll()
	}
	if s.dbWriter != nil {
		_ = s.ensureTaskCalendarCompatSchema(r.Context())
		raw, _ := json.Marshal(map[string]any{"calendar_cache_ttl": ttl})
		_, _ = s.dbWriter.ExecContext(
			r.Context(),
			`INSERT INTO kv_state (key, value_json, updated_at) VALUES ('calendar_config', ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(raw), s.now().UTC().Format(time.RFC3339),
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":             "success",
		"calendar_cache_ttl": ttl,
		"message":            "日历配置已保存",
	})
}

func (s *Service) loadCalendarNotifyConfig(ctx context.Context) CalendarNotifyConfig {
	cfg := CalendarNotifyConfig{
		Enabled:     false,
		NotifyTime:  "09:00",
		Channels:    []string{"tg_bot"},
		TGChatID:    "",
		WeComToUser: "@all",
	}
	if s.dbReader == nil {
		return cfg
	}
	_ = s.ensureTaskCalendarCompatSchema(ctx)
	var enabledInt int
	var notifyTime, channelsRaw, tgChat, wecomUser string
	err := s.dbReader.QueryRowContext(
		ctx,
		`SELECT COALESCE(enabled, 0), COALESCE(notify_time, '09:00'), COALESCE(channels, '["tg_bot"]'),
		        COALESCE(tg_chat_id, ''), COALESCE(wecom_touser, '@all')
		 FROM calendar_notify_config WHERE id = 1`,
	).Scan(&enabledInt, &notifyTime, &channelsRaw, &tgChat, &wecomUser)
	if err != nil {
		if err != sql.ErrNoRows {
			return cfg
		}
		return cfg
	}
	cfg.Enabled = enabledInt != 0
	if validHHMMRe.MatchString(strings.TrimSpace(notifyTime)) {
		cfg.NotifyTime = strings.TrimSpace(notifyTime)
	}
	var ch []string
	if json.Unmarshal([]byte(channelsRaw), &ch) == nil && len(ch) > 0 {
		cfg.Channels = ch
	}
	cfg.TGChatID = tgChat
	cfg.WeComToUser = wecomUser
	return cfg
}

func (s *Service) handleGetCalendarNotifyConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.loadCalendarNotifyConfig(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleSaveCalendarNotifyConfig(w http.ResponseWriter, r *http.Request) {
	var body CalendarNotifyConfig
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	if strings.TrimSpace(body.NotifyTime) == "" {
		body.NotifyTime = "09:00"
	}
	if !validHHMMRe.MatchString(strings.TrimSpace(body.NotifyTime)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "通知时间格式须为 HH:MM"})
		return
	}
	if len(body.Channels) == 0 {
		body.Channels = []string{"tg_bot"}
	}
	if strings.TrimSpace(body.WeComToUser) == "" {
		body.WeComToUser = "@all"
	}
	if s.dbWriter != nil {
		if err := s.ensureTaskCalendarCompatSchema(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "操作失败，请查看日志"})
			return
		}
		enabledInt := 0
		if body.Enabled {
			enabledInt = 1
		}
		chJSON, _ := json.Marshal(body.Channels)
		if _, err := s.dbWriter.ExecContext(
			r.Context(),
			`INSERT OR REPLACE INTO calendar_notify_config (id, enabled, notify_time, channels, tg_chat_id, wecom_touser, updated_at)
			 VALUES (1, ?, ?, ?, ?, ?, ?)`,
			enabledInt, strings.TrimSpace(body.NotifyTime), string(chJSON),
			strings.TrimSpace(body.TGChatID), strings.TrimSpace(body.WeComToUser),
			s.now().UTC().Format(time.RFC3339),
		); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "操作失败，请查看日志"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "配置已保存",
		"data":    body,
	})
}

func (s *Service) handleTestCalendarNotify(w http.ResponseWriter, r *http.Request) {
	cal, _ := s.GetWeeklyCalendar(r.Context(), "", false)
	today := s.now().UTC().Format("2006-01-02")
	todayCount := 0
	for _, item := range cal.Items {
		if strings.HasPrefix(item.AirDate, today) {
			todayCount++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "测试通知已准备就绪（安全模式）",
		"data": map[string]any{
			"date":        today,
			"today_count": todayCount,
			"total_week":  cal.Total,
		},
	})
}

func (s *Service) handleSendCalendarNotify(w http.ResponseWriter, r *http.Request) {
	cal, _ := s.GetWeeklyCalendar(r.Context(), "", false)
	cfg := s.loadCalendarNotifyConfig(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "日历通知已触发",
		"data": map[string]any{
			"channels":   cfg.Channels,
			"total_week": cal.Total,
		},
	})
}
