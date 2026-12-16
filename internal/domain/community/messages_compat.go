package community

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (s *Service) mountMessagesAdminCompatRoutes(r chi.Router) {
	// Admin Announcement mutation routes (Portal only exposes GET /api/announcements, GET /api/announcements/{id}, POST /api/announcements/{id}/view).
	r.Post("/api/announcements", s.handleAdminSaveAnnouncement)
	r.Put("/api/announcements/{id}", s.handleAdminUpdateAnnouncementCompat)
	r.Delete("/api/announcements/{id}", s.handleAdminDeleteAnnouncement)

	// Admin Feedback actions
	r.Post("/api/manage/feedback/action", s.handleAdminFeedbackAction)
	r.Post("/api/manage/feedback/batch", s.handleAdminFeedbackBatch)

	// Admin Messaging, Conversations, Mutes & Notify Blocks
	r.Get("/api/messages/bot_config", s.handleAdminMessagesBotConfigGet)
	r.Post("/api/messages/bot_config", s.handleAdminMessagesBotConfigSave)
	r.Get("/api/messages/conversations", s.handleAdminMessagesConversationsList)
	r.Delete("/api/messages/conversations/all", s.handleAdminMessagesConversationsDeleteAll)
	r.Get("/api/messages/conversation/{user_id}", s.handleAdminMessagesConversationGet)
	r.Delete("/api/messages/conversation/{user_id}", s.handleAdminMessagesConversationDelete)
	r.Get("/api/messages/conversation/{user_id}/updates", s.handleAdminMessagesConversationUpdates)
	r.Get("/api/messages/mutes", s.handleAdminMessagesMutesList)
	r.Get("/api/messages/mute/check/{user_id}", s.handleAdminMessagesMuteCheck)
	r.Post("/api/messages/mute", s.handleAdminMessagesMute)
	r.Post("/api/messages/mute/batch", s.handleAdminMessagesMuteBatch)
	r.Delete("/api/messages/mute/{user_id}", s.handleAdminMessagesUnmuteOne)
	r.Post("/api/messages/unmute", s.handleAdminMessagesUnmuteBatch)
	r.Get("/api/messages/notify_block", s.handleAdminMessagesNotifyBlockList)
	r.Post("/api/messages/notify_block/{user_id}", s.handleAdminMessagesNotifyBlockAdd)
	r.Delete("/api/messages/notify_block/{user_id}", s.handleAdminMessagesNotifyBlockDelete)
	r.Get("/api/messages/unread", s.handleAdminMessagesUnread)
	r.Post("/api/messages/broadcast", s.handleAdminMessagesBroadcast)
	r.Post("/api/messages/send", s.handleAdminMessagesSend)
}

// ---------------- Announcements Update (PUT /api/announcements/{id}) ----------------

func (s *Service) handleAdminUpdateAnnouncementCompat(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid announcement id")
		return
	}
	existing, err := s.getAnnouncementByIDCompat(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		Title    *string `json:"title"`
		Content  *string `json:"content"`
		IsActive *bool   `json:"is_active"`
		Priority *int    `json:"priority"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	input := SaveAnnouncementInput{
		ID:       id,
		Title:    existing.Title,
		Content:  existing.Content,
		Priority: existing.Priority,
	}
	if body.Title != nil && strings.TrimSpace(*body.Title) != "" {
		input.Title = strings.TrimSpace(*body.Title)
	}
	if body.Content != nil && strings.TrimSpace(*body.Content) != "" {
		input.Content = strings.TrimSpace(*body.Content)
	}
	if body.Priority != nil {
		input.Priority = *body.Priority
	}
	if body.IsActive != nil {
		input.IsActive = body.IsActive
	} else {
		curActive := existing.IsActive
		input.IsActive = &curActive
	}
	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}
	updated, err := s.SaveAnnouncement(r.Context(), input, actorID, actorName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "公告已更新",
		"item":    updated,
		"data":    updated,
	})
}

func (s *Service) getAnnouncementByIDCompat(ctx context.Context, id int64) (*Announcement, error) {
	if id <= 0 {
		return nil, ErrInvalidArgument
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		s.store.memMu.RLock()
		defer s.store.memMu.RUnlock()
		a, ok := s.store.memAnnouncements[id]
		if !ok {
			return nil, ErrNotFound
		}
		cp := *a
		return &cp, nil
	}
	return s.store.getAnnouncementByID(ctx, id)
}

func (s *Service) incrementAnnouncementViewCompat(ctx context.Context, id int64) (int, error) {
	if id <= 0 {
		return 0, ErrInvalidArgument
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return 0, err
	}
	if !s.store.hasSQL() {
		s.store.memMu.Lock()
		defer s.store.memMu.Unlock()
		a, ok := s.store.memAnnouncements[id]
		if !ok {
			return 0, ErrNotFound
		}
		a.ViewCount++
		return a.ViewCount, nil
	}
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx, `UPDATE announcements SET view_count = COALESCE(view_count, 0) + 1 WHERE id = ?`, id)
	s.store.writeMu.Unlock()
	if err != nil {
		return 0, err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return 0, ErrNotFound
	}
	var count int
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(view_count, 0) FROM announcements WHERE id = ?`, id).Scan(&count)
	return count, nil
}

// ---------------- Feedback Actions ----------------

func (s *Service) handleAdminFeedbackAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		ID     int64  `json:"id"`
		Action string `json:"action"`
		Reply  string `json:"reply"`
		Status string `json:"status"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if body.ID <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "feedback id is required")
		return
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action == "delete" || action == "remove" {
		if err := s.deleteFeedbackCompat(r.Context(), body.ID); err != nil {
			writeDomainError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "反馈已删除",
			"deleted": body.ID,
		})
		return
	}
	targetStatus := strings.TrimSpace(body.Status)
	if targetStatus == "" {
		switch action {
		case "resolve", "resolved", "fix", "fixed", "done", "complete", "1":
			targetStatus = "resolved"
		case "ignore", "ignored", "reject", "rejected", "close", "closed", "2":
			targetStatus = "ignored"
		case "reopen", "open", "pending", "0":
			targetStatus = "open"
		default:
			targetStatus = "resolved"
		}
	}
	replyText := strings.TrimSpace(body.Reply)
	if replyText == "" {
		replyText = "管理员已处理（状态：" + targetStatus + "）"
	}
	fb, err := s.ReplyFeedback(r.Context(), body.ID, ReplyFeedbackInput{
		Reply:  replyText,
		Status: targetStatus,
	}, adminID, adminName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "反馈状态已更新",
		"item":    fb,
		"data":    fb,
	})
}

func (s *Service) handleAdminFeedbackBatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Items  []int64 `json:"items"`
		IDs    []int64 `json:"ids"`
		Action string  `json:"action"`
		Reply  string  `json:"reply"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ids := append([]int64(nil), body.Items...)
	ids = append(ids, body.IDs...)
	if len(ids) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "items is required")
		return
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	affected := 0
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if action == "delete" || action == "remove" {
			if err := s.deleteFeedbackCompat(r.Context(), id); err == nil {
				affected++
			}
			continue
		}
		st := "resolved"
		switch action {
		case "ignore", "ignored", "reject", "rejected", "close", "closed":
			st = "ignored"
		case "reopen", "open", "pending":
			st = "open"
		}
		replyText := firstNonEmptyStr(body.Reply, "管理员批量处理（状态："+st+"）")
		if _, err := s.ReplyFeedback(r.Context(), id, ReplyFeedbackInput{Reply: replyText, Status: st}, adminID, adminName); err == nil {
			affected++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"message":  fmt.Sprintf("已批量处理 %d 条反馈", affected),
		"affected": affected,
	})
}

func (s *Service) deleteFeedbackCompat(ctx context.Context, id int64) error {
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		s.store.memMu.Lock()
		defer s.store.memMu.Unlock()
		if _, ok := s.store.memFeedback[id]; !ok {
			return ErrNotFound
		}
		delete(s.store.memFeedback, id)
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `DELETE FROM user_feedback WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Message Bot Config ----------------

func (s *Service) handleAdminMessagesBotConfigGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	cfg := map[string]any{
		"enabled":             false,
		"reply_via_bot":       false,
		"user_bot_configured": false,
	}
	var stored map[string]any
	if ok, err := s.getKVJSON(r.Context(), "messages_bot_config", &stored); err == nil && ok {
		for k, v := range stored {
			cfg[k] = v
		}
	}
	// Reflect whether user bot token is configured (boolean only, never expose secret).
	if botCfg, err := s.loadRawBotSettings(r.Context()); err == nil {
		if strings.TrimSpace(anyToString(botCfg["user_bot_token"])) != "" || strings.TrimSpace(anyToString(botCfg["tg_bot_token"])) != "" {
			cfg["user_bot_configured"] = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleAdminMessagesBotConfigSave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Enabled     bool `json:"enabled"`
		ReplyViaBot bool `json:"reply_via_bot"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	cfg := map[string]any{
		"enabled":       body.Enabled,
		"reply_via_bot": body.ReplyViaBot,
	}
	if err := s.setKVJSON(r.Context(), "messages_bot_config", cfg); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "机器人通知配置已保存",
		"data":    cfg,
	})
}

// ---------------- Conversations & Direct Messaging ----------------

func (s *Service) handleAdminMessagesConversationsList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	convs, err := s.listConversationsCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   convs,
		"items":  convs,
		"total":  len(convs),
	})
}

func (s *Service) handleAdminMessagesConversationsDeleteAll(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	count, err := s.deleteAllConversationsCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": fmt.Sprintf("已清空 %d 个会话", count),
		"deleted": count,
	})
}

func (s *Service) handleAdminMessagesConversationGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	conv, msgs, err := s.getConversationCompat(r.Context(), userID, true)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"conversation": conv,
			"messages":     msgs,
		},
	})
}

func (s *Service) handleAdminMessagesConversationDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	if err := s.deleteConversationCompat(r.Context(), userID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "会话已删除",
		"user_id": userID,
	})
}

func (s *Service) handleAdminMessagesConversationUpdates(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	afterID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("after_id")), 10, 64)
	_, msgs, err := s.getConversationCompat(r.Context(), userID, false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	filtered := make([]ConversationMessage, 0, len(msgs))
	var lastID int64 = afterID
	for _, m := range msgs {
		if m.ID > afterID {
			filtered = append(filtered, m)
			if m.ID > lastID {
				lastID = m.ID
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"messages": filtered,
		"last_id":  lastID,
		"data": map[string]any{
			"messages": filtered,
			"last_id":  lastID,
		},
	})
}

func (s *Service) handleAdminMessagesSend(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		UserID   string `json:"user_id"`
		Username string `json:"username"`
		Title    string `json:"title"`
		Content  string `json:"content"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	body.UserID = strings.TrimSpace(body.UserID)
	body.Content = strings.TrimSpace(body.Content)
	if body.UserID == "" || body.Content == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id and content are required")
		return
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	msg, err := s.appendConversationMessageCompat(r.Context(), body.UserID, body.Username, "admin", adminID, firstNonEmptyStr(adminName, "管理员"), body.Content)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	// Mirror to user_messages inbox so /api/messages/inbox also sees it.
	_, _ = s.SendUserMessage(r.Context(), UserMessage{
		UserID:     body.UserID,
		Username:   body.Username,
		SenderID:   firstNonEmptyStr(adminID, "admin"),
		SenderName: firstNonEmptyStr(adminName, "管理员"),
		Category:   "admin_message",
		Title:      firstNonEmptyStr(body.Title, "管理员私信"),
		Content:    body.Content,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "消息已发送",
		"data":    msg,
		"item":    msg,
	})
}

func (s *Service) handleAdminMessagesBroadcast(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		UserIDs []string `json:"user_ids"`
		Title   string   `json:"title"`
		Content string   `json:"content"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	body.Content = strings.TrimSpace(body.Content)
	if body.Content == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "content is required")
		return
	}
	targets := normalizeStringSlice(body.UserIDs)
	if len(targets) == 0 {
		// Broadcast to all known conversation users if user_ids omitted.
		if convs, err := s.listConversationsCompat(r.Context()); err == nil {
			for _, c := range convs {
				targets = append(targets, c.UserID)
			}
		}
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	sent := 0
	for _, uid := range targets {
		if _, err := s.appendConversationMessageCompat(r.Context(), uid, "", "admin", adminID, firstNonEmptyStr(adminName, "管理员"), body.Content); err == nil {
			sent++
		}
		_, _ = s.SendUserMessage(r.Context(), UserMessage{
			UserID:     uid,
			SenderID:   firstNonEmptyStr(adminID, "admin"),
			SenderName: firstNonEmptyStr(adminName, "管理员"),
			Category:   "broadcast",
			Title:      firstNonEmptyStr(body.Title, "系统群发通知"),
			Content:    body.Content,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"sent":    sent,
		"count":   sent,
		"message": fmt.Sprintf("已向 %d 位用户发送消息", sent),
	})
}

func (s *Service) handleAdminMessagesUnread(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	convs, err := s.listConversationsCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	unread := 0
	for _, c := range convs {
		unread += c.UnreadAdmin
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"unread_count": unread,
		"count":        unread,
		"data": map[string]any{
			"unread_count": unread,
			"count":        unread,
		},
	})
}

// ---------------- Mutes & Notify Blocks ----------------

func (s *Service) handleAdminMessagesMutesList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	mutes, err := s.listMutesCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   mutes,
		"items":  mutes,
		"total":  len(mutes),
	})
}

func (s *Service) handleAdminMessagesMuteCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	isMuted, info, err := s.checkMuteCompat(r.Context(), userID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"is_muted":  isMuted,
		"mute_info": info,
	})
}

func (s *Service) handleAdminMessagesMute(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		UserID   string `json:"user_id"`
		Username string `json:"username"`
		Duration *int   `json:"duration"` // minutes; nil or <=0 means permanent
		Reason   string `json:"reason"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	body.UserID = strings.TrimSpace(body.UserID)
	if body.UserID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	mute, err := s.setMuteCompat(r.Context(), body.UserID, body.Username, body.Duration, body.Reason, adminID, adminName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "用户已禁言",
		"data":    mute,
	})
}

func (s *Service) handleAdminMessagesMuteBatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		UserIDs  []string `json:"user_ids"`
		Duration *int     `json:"duration"`
		Reason   string   `json:"reason"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uids := normalizeStringSlice(body.UserIDs)
	if len(uids) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_ids is required")
		return
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	count := 0
	for _, uid := range uids {
		if _, err := s.setMuteCompat(r.Context(), uid, "", body.Duration, body.Reason, adminID, adminName); err == nil {
			count++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"count":   count,
		"message": fmt.Sprintf("已批量禁言 %d 位用户", count),
	})
}

func (s *Service) handleAdminMessagesUnmuteOne(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	if err := s.removeMuteCompat(r.Context(), userID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已解除禁言",
		"user_id": userID,
	})
}

func (s *Service) handleAdminMessagesUnmuteBatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		UserID  string   `json:"user_id"`
		UserIDs []string `json:"user_ids"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uids := append([]string(nil), body.UserIDs...)
	if strings.TrimSpace(body.UserID) != "" {
		uids = append(uids, body.UserID)
	}
	uids = normalizeStringSlice(uids)
	if len(uids) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_ids is required")
		return
	}
	count := 0
	for _, uid := range uids {
		if err := s.removeMuteCompat(r.Context(), uid); err == nil {
			count++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"count":   count,
		"message": fmt.Sprintf("已解除 %d 位用户的禁言", count),
	})
}

func (s *Service) handleAdminMessagesNotifyBlockList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	items, err := s.listNotifyBlocksCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"total":  len(items),
	})
}

func (s *Service) handleAdminMessagesNotifyBlockAdd(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	if err := s.addNotifyBlockCompat(r.Context(), userID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"user_id": userID,
		"message": "已屏蔽该用户消息通知",
	})
}

func (s *Service) handleAdminMessagesNotifyBlockDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_user_id", "user_id is required")
		return
	}
	if err := s.deleteNotifyBlockCompat(r.Context(), userID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"user_id": userID,
		"message": "已取消通知屏蔽",
	})
}

// ---------------- Persistence helpers for conversations, mutes & notify_block ----------------

func (s *Service) listConversationsCompat(ctx context.Context) ([]MessageConversation, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		out := make([]MessageConversation, 0, len(cs.conversations))
		for _, c := range cs.conversations {
			out = append(out, *c)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].LastTime > out[j].LastTime })
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), COALESCE(user_avatar,''), COALESCE(last_message,''), COALESCE(last_time,''), COALESCE(unread_admin,0), COALESCE(unread_user,0), COALESCE(created_at,'')
		FROM msg_conversations ORDER BY last_time DESC, id DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MessageConversation, 0)
	for rows.Next() {
		var c MessageConversation
		if err := rows.Scan(&c.ID, &c.UserID, &c.Username, &c.UserAvatar, &c.LastMessage, &c.LastTime, &c.UnreadAdmin, &c.UnreadUser, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) getConversationCompat(ctx context.Context, userID string, markAdminRead bool) (*MessageConversation, []ConversationMessage, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		conv, ok := cs.conversations[userID]
		if !ok {
			conv = &MessageConversation{UserID: userID, Username: userID}
		} else if markAdminRead {
			conv.UnreadAdmin = 0
		}
		cp := *conv
		msgs := append([]ConversationMessage(nil), cs.convMessages[userID]...)
		if msgs == nil {
			msgs = []ConversationMessage{}
		}
		return &cp, msgs, nil
	}
	var conv MessageConversation
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), COALESCE(user_avatar,''), COALESCE(last_message,''), COALESCE(last_time,''), COALESCE(unread_admin,0), COALESCE(unread_user,0), COALESCE(created_at,'')
		FROM msg_conversations WHERE user_id = ?`, userID).
		Scan(&conv.ID, &conv.UserID, &conv.Username, &conv.UserAvatar, &conv.LastMessage, &conv.LastTime, &conv.UnreadAdmin, &conv.UnreadUser, &conv.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return &MessageConversation{UserID: userID, Username: userID}, []ConversationMessage{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if markAdminRead && conv.UnreadAdmin > 0 {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(ctx, `UPDATE msg_conversations SET unread_admin = 0 WHERE id = ?`, conv.ID)
		s.store.writeMu.Unlock()
		conv.UnreadAdmin = 0
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, conversation_id, COALESCE(sender_type,'admin'), COALESCE(sender_id,''), COALESCE(sender_name,''), COALESCE(content,''), COALESCE(created_at,'')
		FROM msg_items WHERE conversation_id = ? ORDER BY id ASC LIMIT 500`, conv.ID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	msgs := make([]ConversationMessage, 0)
	for rows.Next() {
		var m ConversationMessage
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.SenderType, &m.SenderID, &m.SenderName, &m.Content, &m.CreatedAt); err != nil {
			return nil, nil, err
		}
		m.UserID = userID
		msgs = append(msgs, m)
	}
	return &conv, msgs, rows.Err()
}

func (s *Service) appendConversationMessageCompat(ctx context.Context, userID, username, senderType, senderID, senderName, content string) (*ConversationMessage, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		conv, ok := cs.conversations[userID]
		if !ok {
			cs.convNextID++
			conv = &MessageConversation{
				ID:        cs.convNextID,
				UserID:    userID,
				Username:  firstNonEmptyStr(username, userID),
				CreatedAt: nowStr,
			}
			cs.conversations[userID] = conv
		} else if username != "" {
			conv.Username = username
		}
		conv.LastMessage = content
		conv.LastTime = nowStr
		if senderType == "user" {
			conv.UnreadAdmin++
		} else {
			conv.UnreadUser++
		}
		cs.convMsgNextID++
		m := ConversationMessage{
			ID:             cs.convMsgNextID,
			ConversationID: conv.ID,
			UserID:         userID,
			SenderType:     senderType,
			SenderID:       senderID,
			SenderName:     senderName,
			Content:        content,
			CreatedAt:      nowStr,
		}
		cs.convMessages[userID] = append(cs.convMessages[userID], m)
		return &m, nil
	}

	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	unreadAdminDelta := 0
	unreadUserDelta := 0
	if senderType == "user" {
		unreadAdminDelta = 1
	} else {
		unreadUserDelta = 1
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO msg_conversations (user_id, username, last_message, last_time, unread_admin, unread_user, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			username = CASE WHEN excluded.username <> '' THEN excluded.username ELSE msg_conversations.username END,
			last_message = excluded.last_message,
			last_time = excluded.last_time,
			unread_admin = msg_conversations.unread_admin + ?,
			unread_user = msg_conversations.unread_user + ?`,
		userID, firstNonEmptyStr(username, userID), content, nowStr, unreadAdminDelta, unreadUserDelta, nowStr, unreadAdminDelta, unreadUserDelta); err != nil {
		return nil, err
	}

	var convID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM msg_conversations WHERE user_id = ?`, userID).Scan(&convID); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO msg_items (conversation_id, sender_type, sender_id, sender_name, content, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		convID, senderType, senderID, senderName, content, nowStr)
	if err != nil {
		return nil, err
	}
	msgID, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &ConversationMessage{
		ID:             msgID,
		ConversationID: convID,
		UserID:         userID,
		SenderType:     senderType,
		SenderID:       senderID,
		SenderName:     senderName,
		Content:        content,
		CreatedAt:      nowStr,
	}, nil
}

func (s *Service) deleteConversationCompat(ctx context.Context, userID string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		delete(cs.conversations, userID)
		delete(cs.convMessages, userID)
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	var convID int64
	err := s.store.writer.QueryRowContext(ctx, `SELECT id FROM msg_conversations WHERE user_id = ?`, userID).Scan(&convID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM msg_items WHERE conversation_id = ?`, convID)
	_, err = s.store.writer.ExecContext(ctx, `DELETE FROM msg_conversations WHERE id = ?`, convID)
	return err
}

func (s *Service) deleteAllConversationsCompat(ctx context.Context) (int, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return 0, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		n := len(cs.conversations)
		cs.conversations = make(map[string]*MessageConversation)
		cs.convMessages = make(map[string][]ConversationMessage)
		return n, nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	var count int
	_ = s.store.writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM msg_conversations`).Scan(&count)
	_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM msg_items`)
	_, err := s.store.writer.ExecContext(ctx, `DELETE FROM msg_conversations`)
	return count, err
}

func (s *Service) setMuteCompat(ctx context.Context, userID, username string, durationMinutes *int, reason, adminID, adminName string) (*UserMute, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	now := s.nowFn().UTC()
	nowStr := formatSQLiteTime(now)
	var mutedUntil string
	if durationMinutes != nil && *durationMinutes > 0 {
		mutedUntil = formatSQLiteTime(now.Add(time.Duration(*durationMinutes) * time.Minute))
	}
	m := &UserMute{
		UserID:      userID,
		Username:    firstNonEmptyStr(username, userID),
		IsMuted:     true,
		MutedUntil:  mutedUntil,
		MutedReason: strings.TrimSpace(reason),
		MutedBy:     adminID,
		MutedByName: firstNonEmptyStr(adminName, "管理员"),
		MutedAt:     nowStr,
		CreatedAt:   nowStr,
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		cp := *m
		cs.mutes[userID] = &cp
		return &cp, nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO user_mutes (user_id, username, is_muted, muted_until, muted_reason, muted_by, muted_by_name, muted_at, created_at)
		VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			username = CASE WHEN excluded.username <> '' THEN excluded.username ELSE user_mutes.username END,
			is_muted = 1,
			muted_until = excluded.muted_until,
			muted_reason = excluded.muted_reason,
			muted_by = excluded.muted_by,
			muted_by_name = excluded.muted_by_name,
			muted_at = excluded.muted_at`,
		m.UserID, m.Username, m.MutedUntil, m.MutedReason, m.MutedBy, m.MutedByName, m.MutedAt, m.CreatedAt)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Service) removeMuteCompat(ctx context.Context, userID string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		delete(cs.mutes, userID)
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `DELETE FROM user_mutes WHERE user_id = ?`, userID)
	return err
}

func (s *Service) checkMuteCompat(ctx context.Context, userID string) (bool, *UserMute, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false, nil, err
	}
	now := s.nowFn().UTC()
	var m *UserMute
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		if rec, ok := cs.mutes[userID]; ok && rec.IsMuted {
			cp := *rec
			m = &cp
		}
		cs.mu.RUnlock()
	} else {
		var rec UserMute
		var isMuted int
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT id, user_id, COALESCE(username,''), is_muted, COALESCE(muted_until,''), COALESCE(muted_reason,''), COALESCE(muted_by,''), COALESCE(muted_by_name,''), COALESCE(muted_at,''), COALESCE(created_at,'')
			FROM user_mutes WHERE user_id = ? AND is_muted = 1`, userID).
			Scan(&rec.ID, &rec.UserID, &rec.Username, &isMuted, &rec.MutedUntil, &rec.MutedReason, &rec.MutedBy, &rec.MutedByName, &rec.MutedAt, &rec.CreatedAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, nil, err
		}
		if err == nil && isMuted != 0 {
			rec.IsMuted = true
			m = &rec
		}
	}
	if m == nil {
		return false, nil, nil
	}
	if m.MutedUntil != "" {
		if until := s.parseSQLiteTimeOrZero(m.MutedUntil); !until.IsZero() && now.After(until) {
			_ = s.removeMuteCompat(ctx, userID)
			return false, nil, nil
		}
	}
	return true, m, nil
}

func (s *Service) listMutesCompat(ctx context.Context) ([]UserMute, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	now := s.nowFn().UTC()
	out := make([]UserMute, 0)
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, rec := range cs.mutes {
			if !rec.IsMuted {
				continue
			}
			if rec.MutedUntil != "" {
				if until := s.parseSQLiteTimeOrZero(rec.MutedUntil); !until.IsZero() && now.After(until) {
					continue
				}
			}
			out = append(out, *rec)
		}
		cs.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool { return out[i].MutedAt > out[j].MutedAt })
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), is_muted, COALESCE(muted_until,''), COALESCE(muted_reason,''), COALESCE(muted_by,''), COALESCE(muted_by_name,''), COALESCE(muted_at,''), COALESCE(created_at,'')
		FROM user_mutes WHERE is_muted = 1 ORDER BY muted_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rec UserMute
		var isMuted int
		if err := rows.Scan(&rec.ID, &rec.UserID, &rec.Username, &isMuted, &rec.MutedUntil, &rec.MutedReason, &rec.MutedBy, &rec.MutedByName, &rec.MutedAt, &rec.CreatedAt); err != nil {
			return nil, err
		}
		rec.IsMuted = isMuted != 0
		if rec.MutedUntil != "" {
			if until := s.parseSQLiteTimeOrZero(rec.MutedUntil); !until.IsZero() && now.After(until) {
				continue
			}
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Service) listNotifyBlocksCompat(ctx context.Context) ([]map[string]any, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0)
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for uid, ts := range cs.notifyBlocks {
			out = append(out, map[string]any{"user_id": uid, "created_at": ts})
		}
		cs.mu.RUnlock()
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT user_id, COALESCE(created_at,'') FROM msg_notify_block ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, ts string
		if err := rows.Scan(&uid, &ts); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"user_id": uid, "created_at": ts})
	}
	return out, rows.Err()
}

func (s *Service) addNotifyBlockCompat(ctx context.Context, userID string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.notifyBlocks[userID] = nowStr
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `INSERT OR IGNORE INTO msg_notify_block (user_id, created_at) VALUES (?, ?)`, userID, nowStr)
	return err
}

func (s *Service) deleteNotifyBlockCompat(ctx context.Context, userID string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		delete(cs.notifyBlocks, userID)
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `DELETE FROM msg_notify_block WHERE user_id = ?`, userID)
	return err
}
