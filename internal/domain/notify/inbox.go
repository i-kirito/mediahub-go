package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// NotificationVisual describes icon/tone metadata consumed by layout.html notification center.
type NotificationVisual struct {
	Icon        string `json:"icon"`
	Tone        string `json:"tone"`
	SourceLabel string `json:"source_label"`
}

// InboxNotification mirrors a row in mediahub.db sys_notifications.
type InboxNotification struct {
	ID           int64              `json:"id"`
	Type         string             `json:"type"`
	Title        string             `json:"title"`
	Message      string             `json:"message"`
	IsRead       int                `json:"is_read"`
	IsCleared    int                `json:"is_cleared"`
	SourceID     string             `json:"source_id"`
	ActionURL    string             `json:"action_url"`
	CreatedAt    string             `json:"created_at"`
	SnoozedUntil string             `json:"snoozed_until,omitempty"`
	Visual       NotificationVisual `json:"visual"`
}

// MountInboxRoutes mounts the legacy system notification inbox routes (/api/notifications*)
// behind admin authentication and CSRF protection.
func (s *Service) MountInboxRoutes(r chi.Router) {
	r.Get("/api/notifications", s.handleListNotifications)
	r.Get("/api/notifications/", s.handleListNotifications)
	r.Post("/api/notifications/read", s.handleMarkNotificationsRead)
	r.Delete("/api/notifications/clear", s.handleClearNotifications)
	r.Post("/api/notifications/clear-read", s.handleClearReadNotifications)
	r.Delete("/api/notifications/{id}", s.handleDeleteNotification)
	r.Post("/api/notifications/{id}/archive", s.handleArchiveNotification)
	r.Post("/api/notifications/{id}/snooze", s.handleSnoozeNotification)

	s.mountRulesCompatRoutes(r)
}

func (s *Service) ensureInboxSchema(ctx context.Context) error {
	if s.mediahub == nil || s.mediahub.Writer == nil {
		return nil
	}
	var initErr error
	s.inboxSchemaOnce.Do(func() {
		_, initErr = s.mediahub.Writer.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS sys_notifications (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				type TEXT DEFAULT 'system',
				title TEXT DEFAULT '',
				message TEXT DEFAULT '',
				is_read INTEGER DEFAULT 0,
				action_url TEXT DEFAULT '',
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				is_cleared INTEGER DEFAULT 0,
				snoozed_until DATETIME,
				source_id TEXT DEFAULT ''
			)
		`)
	})
	return initErr
}

func notificationVisualFor(notifyType, sourceID string) NotificationVisual {
	switch strings.ToLower(strings.TrimSpace(notifyType)) {
	case "risk":
		return NotificationVisual{Icon: "fa-shield-halved", Tone: "red", SourceLabel: sourceID}
	case "request":
		return NotificationVisual{Icon: "fa-clapperboard", Tone: "violet", SourceLabel: sourceID}
	case "system":
		return NotificationVisual{Icon: "fa-gear", Tone: "indigo", SourceLabel: sourceID}
	case "message":
		return NotificationVisual{Icon: "fa-comments", Tone: "blue", SourceLabel: sourceID}
	case "user":
		return NotificationVisual{Icon: "fa-user", Tone: "cyan", SourceLabel: sourceID}
	case "points":
		return NotificationVisual{Icon: "fa-coins", Tone: "amber", SourceLabel: sourceID}
	case "plugin":
		return NotificationVisual{Icon: "fa-puzzle-piece", Tone: "purple", SourceLabel: sourceID}
	case "download":
		return NotificationVisual{Icon: "fa-cloud-arrow-down", Tone: "blue", SourceLabel: sourceID}
	default:
		return NotificationVisual{Icon: "fa-bell", Tone: "slate", SourceLabel: sourceID}
	}
}

func (s *Service) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parsePositiveInt(q.Get("limit"), 20, 1, 200)
	page := parsePositiveInt(q.Get("page"), 1, 1, 10000)
	offset := (page - 1) * limit
	archiveState := strings.ToLower(strings.TrimSpace(q.Get("archive_state")))
	readState := strings.ToLower(strings.TrimSpace(q.Get("read_state")))
	notifyType := strings.TrimSpace(q.Get("notify_type"))
	if notifyType == "" {
		notifyType = strings.TrimSpace(q.Get("type"))
	}

	if s.mediahub == nil || s.mediahub.Reader == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"status":       "success",
			"unread_count": 0,
			"items":        []InboxNotification{},
			"total":        0,
			"page":         page,
			"page_size":    limit,
			"type_counts":  map[string]int{},
		})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"status":  "error",
			"msg":     "操作失败，请查看日志",
		})
		return
	}

	ctx := r.Context()
	var unreadCount int
	_ = s.mediahub.Reader.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM sys_notifications WHERE COALESCE(is_read, 0) = 0 AND COALESCE(is_cleared, 0) = 0`,
	).Scan(&unreadCount)

	var conds []string
	var args []any
	switch archiveState {
	case "archived":
		conds = append(conds, "COALESCE(is_cleared, 0) = 1")
	case "all":
		// no archive filter
	default:
		conds = append(conds, "COALESCE(is_cleared, 0) = 0")
		conds = append(conds, "(snoozed_until IS NULL OR snoozed_until = '' OR snoozed_until <= datetime('now'))")
	}
	if notifyType != "" && notifyType != "all" {
		conds = append(conds, "type = ?")
		args = append(args, notifyType)
	}
	switch readState {
	case "unread":
		conds = append(conds, "COALESCE(is_read, 0) = 0")
	case "read":
		conds = append(conds, "COALESCE(is_read, 0) = 1")
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	_ = s.mediahub.Reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_notifications"+whereClause, args...).Scan(&total)

	queryArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.mediahub.Reader.QueryContext(
		ctx,
		`SELECT id, COALESCE(type, 'system'), COALESCE(title, ''), COALESCE(message, ''),
		        COALESCE(is_read, 0), COALESCE(is_cleared, 0), COALESCE(source_id, ''),
		        COALESCE(action_url, ''), COALESCE(created_at, ''), COALESCE(snoozed_until, '')
		 FROM sys_notifications`+whereClause+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		queryArgs...,
	)
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
			"success": false,
			"status":  "error",
			"msg":     "操作失败，请查看日志",
		})
		return
	}
	defer rows.Close()

	items := make([]InboxNotification, 0)
	for rows.Next() {
		var it InboxNotification
		if err := rows.Scan(
			&it.ID, &it.Type, &it.Title, &it.Message,
			&it.IsRead, &it.IsCleared, &it.SourceID,
			&it.ActionURL, &it.CreatedAt, &it.SnoozedUntil,
		); err != nil {
			continue
		}
		it.Visual = notificationVisualFor(it.Type, it.SourceID)
		items = append(items, it)
	}

	typeCounts := map[string]int{}
	if tcRows, tcErr := s.mediahub.Reader.QueryContext(
		ctx,
		`SELECT COALESCE(type, 'system'), COUNT(*) FROM sys_notifications WHERE COALESCE(is_cleared, 0) = 0 GROUP BY COALESCE(type, 'system')`,
	); tcErr == nil {
		defer tcRows.Close()
		for tcRows.Next() {
			var tp string
			var cnt int
			if tcRows.Scan(&tp, &cnt) == nil {
				typeCounts[tp] = cnt
			}
		}
	}

	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"status":       "success",
		"unread_count": unreadCount,
		"items":        items,
		"total":        total,
		"page":         page,
		"page_size":    limit,
		"type_counts":  typeCounts,
	})
}

func (s *Service) handleMarkNotificationsRead(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID *int64 `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	if s.mediahub == nil || s.mediahub.Writer == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success"})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}

	var err error
	if body.ID != nil && *body.ID > 0 {
		_, err = s.mediahub.Writer.ExecContext(r.Context(), `UPDATE sys_notifications SET is_read = 1 WHERE id = ?`, *body.ID)
	} else {
		_, err = s.mediahub.Writer.ExecContext(r.Context(), `UPDATE sys_notifications SET is_read = 1 WHERE COALESCE(is_read, 0) = 0 AND COALESCE(is_cleared, 0) = 0`)
	}
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success"})
}

func (s *Service) handleClearNotifications(w http.ResponseWriter, r *http.Request) {
	if s.mediahub == nil || s.mediahub.Writer == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success"})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	if _, err := s.mediahub.Writer.ExecContext(r.Context(), `DELETE FROM sys_notifications`); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success"})
}

func (s *Service) handleClearReadNotifications(w http.ResponseWriter, r *http.Request) {
	if s.mediahub == nil || s.mediahub.Writer == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success", "affected": 0})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	res, err := s.mediahub.Writer.ExecContext(r.Context(), `UPDATE sys_notifications SET is_cleared = 1 WHERE COALESCE(is_read, 0) = 1 AND COALESCE(is_cleared, 0) = 0`)
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	affected, _ := res.RowsAffected()
	writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success", "affected": affected})
}

func (s *Service) handleDeleteNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := parseNotificationIDParam(r)
	if !ok {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "无效的通知 ID"})
		return
	}
	if s.mediahub == nil || s.mediahub.Writer == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success"})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	if _, err := s.mediahub.Writer.ExecContext(r.Context(), `DELETE FROM sys_notifications WHERE id = ?`, id); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success"})
}

func (s *Service) handleArchiveNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := parseNotificationIDParam(r)
	if !ok {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "无效的通知 ID"})
		return
	}
	if s.mediahub == nil || s.mediahub.Writer == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success", "affected": 0})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	res, err := s.mediahub.Writer.ExecContext(r.Context(), `UPDATE sys_notifications SET is_read = 1, is_cleared = 1 WHERE id = ?`, id)
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	affected, _ := res.RowsAffected()
	writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success", "affected": affected})
}

func (s *Service) handleSnoozeNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := parseNotificationIDParam(r)
	if !ok {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "无效的通知 ID"})
		return
	}
	var body struct {
		Hours int `json:"hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		body.Hours = 24
	}
	if body.Hours != 1 && body.Hours != 24 && body.Hours != 72 {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"status":  "error",
			"msg":     "仅支持稍后 1 小时、1 天或 3 天",
		})
		return
	}
	if s.mediahub == nil || s.mediahub.Writer == nil {
		writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success", "affected": 0, "hours": body.Hours})
		return
	}
	if err := s.ensureInboxSchema(r.Context()); err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	offsetExpr := fmt.Sprintf("+%d hours", body.Hours)
	res, err := s.mediahub.Writer.ExecContext(
		r.Context(),
		`UPDATE sys_notifications SET is_read = 1, snoozed_until = datetime('now', ?) WHERE id = ? AND COALESCE(is_cleared, 0) = 0`,
		offsetExpr, id,
	)
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "操作失败，请查看日志"})
		return
	}
	affected, _ := res.RowsAffected()
	writeNotifyJSON(w, http.StatusOK, map[string]any{"success": true, "status": "success", "affected": affected, "hours": body.Hours})
}

func parseNotificationIDParam(r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(chi.URLParam(r, "id"))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func parsePositiveInt(raw string, def, minVal, maxVal int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return def
	}
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

// SeedInboxNotification inserts a notification into sys_notifications (helper for tests & internal alerts).
func (s *Service) SeedInboxNotification(ctx context.Context, nType, title, message, actionURL, sourceID string) (int64, error) {
	if s.mediahub == nil || s.mediahub.Writer == nil {
		return 0, sql.ErrConnDone
	}
	if err := s.ensureInboxSchema(ctx); err != nil {
		return 0, err
	}
	if strings.TrimSpace(nType) == "" {
		nType = "system"
	}
	res, err := s.mediahub.Writer.ExecContext(
		ctx,
		`INSERT INTO sys_notifications (type, title, message, is_read, action_url, is_cleared, source_id) VALUES (?, ?, ?, 0, ?, 0, ?)`,
		nType, title, message, actionURL, sourceID,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}
