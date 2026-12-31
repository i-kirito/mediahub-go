package community

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (s *Service) mountPortalCompatRoutes(r chi.Router) {
	// ---------------- Portal Announcements, User Messages & Profile/Points/Register ----------------
	r.Get("/api/announcements/{id}", s.handlePortalAnnouncementGet)
	r.Post("/api/announcements/{id}/view", s.handlePortalAnnouncementView)
	r.Get("/api/user/messages", s.handlePortalUserMessages)
	r.Post("/api/user/messages/send", s.handlePortalUserMessagesSend)
	r.Get("/api/user/announcements", s.handlePortalUserAnnouncements)
	r.Post("/api/user/announcements/{id}/read", s.handlePortalUserAnnouncementRead)
	r.Get("/api/user/image/{id}", s.handlePortalUserImage)
	r.Get("/api/user/libraries", s.handlePortalUserLibraries)
	r.Get("/api/user/mute_status", s.handlePortalUserMuteStatus)
	r.Get("/api/user/bot/menu", s.handleMiniAppBotMenu)
	r.Post("/api/user/bot/exec", s.handleMiniAppBotExec)
	r.Post("/api/user/bot/guest", s.handleMiniAppBotGuest)
	r.Get("/api/user/bot/fbz-public-stats", s.handleMiniAppBotFBZPublicStats)
	r.Get("/api/user/bot/dashboard", s.handleMiniAppBotDashboard)
	r.Get("/api/user/bot/history", s.handleMiniAppBotHistory)
	r.Get("/api/user/bot/leaderboard", s.handleMiniAppBotLeaderboard)
	r.Post("/api/user/bot/password", s.handleMiniAppBotPassword)
	r.Post("/api/user/bot/renew", s.handleMiniAppBotRenew)
	r.Get("/api/user/bot/cloud115/status", s.handleMiniAppBotCloud115Status)
	r.Post("/api/user/bot/cloud115/status", s.handleMiniAppBotCloud115Status)
	r.Post("/api/user/bot/cloud115/login", s.handleMiniAppBotCloud115Login)
	r.Post("/api/user/bot/cloud115/poll", s.handleMiniAppBotCloud115Poll)
	r.Post("/api/user/bot/cloud115/import-cookie", s.handleMiniAppBotCloud115ImportCookie)
	r.Post("/api/user/bot/cloud115/clear-cache", s.handleMiniAppBotCloud115ClearCache)
	r.Post("/api/user/bot/cloud115/disconnect", s.handleMiniAppBotCloud115Disconnect)
	r.Get("/api/user/bot/fbz-requests/policy", s.handleMiniAppBotFBZRequestsPolicy)
	r.Post("/api/user/bot/fbz-requests/policy", s.handleMiniAppBotFBZRequestsPolicy)
	r.Get("/api/user/bot/fbz-requests/search", s.handleMiniAppBotFBZRequestsSearch)
	r.Post("/api/user/bot/fbz-requests/search", s.handleMiniAppBotFBZRequestsSearch)
	r.Get("/api/user/bot/fbz-requests", s.handleMiniAppBotFBZRequestsList)
	r.Post("/api/user/bot/fbz-requests", s.handleMiniAppBotFBZRequestsSubmit)
	r.Post("/api/user/bot/fbz-requests/{id}/vote", s.handleMiniAppBotFBZRequestsVote)
	r.Post("/api/user/bot/fbz-requests/{id}/cancel", s.handleMiniAppBotFBZRequestsCancel)
	r.Get("/api/user/bot/admin/panel", s.handleMiniAppBotAdminPanel)
	r.Get("/api/user/bot/admin/search", s.handleMiniAppBotAdminSearch)
	r.Get("/api/user/bot/admin/whois", s.handleMiniAppBotAdminWhois)
	r.Post("/api/user/bot/admin/restart", s.handleMiniAppBotAdminRestart)
	r.Post("/api/user/avatar", s.handlePortalUserAvatarUpload)
	r.Post("/api/user/hidden_libraries", s.handlePortalUserHiddenLibrariesSave)
	r.Post("/api/user/password", s.handlePortalUserPasswordChange)
	r.Post("/api/user/renew", s.handlePortalUserRenew)
	r.Post("/api/register", s.handlePortalRegister)
	r.Post("/api/ping", s.handlePortalPing)

	// User points portal routes (strictly 404 when PrivateMode=true).
	r.Group(func(pts chi.Router) {
		pts.Use(s.privateModeNotFoundMiddleware())
		pts.Get("/api/user/points/info", s.handlePortalUserPointsInfo)
		pts.Post("/api/user/points/checkin", s.handlePointsCheckin)
	})
}

// ---------------- Portal Announcements ----------------

func (s *Service) handlePortalAnnouncementGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid announcement id")
		return
	}
	ann, err := s.getAnnouncementByIDCompat(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   ann,
		"item":   ann,
	})
}

func (s *Service) handlePortalAnnouncementView(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid announcement id")
		return
	}
	count, err := s.incrementAnnouncementViewCompat(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"id":         id,
		"view_count": count,
	})
}

func (s *Service) handlePortalUserAnnouncements(w http.ResponseWriter, r *http.Request) {
	items, total, err := s.ListAnnouncements(r.Context(), true, parseIntQuery(r, "limit", 50), parseIntQuery(r, "offset", 0))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var userID string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		userID = strings.TrimSpace(p.UserID)
	}
	readSet := s.loadAnnouncementReadSetCompat(r.Context(), userID)

	out := make([]map[string]any, 0, len(items))
	for _, ann := range items {
		isRead := readSet[ann.ID]
		out = append(out, map[string]any{
			"id":              ann.ID,
			"title":           ann.Title,
			"content":         ann.Content,
			"is_active":       ann.IsActive,
			"priority":        ann.Priority,
			"view_count":      ann.ViewCount,
			"created_by":      ann.CreatedBy,
			"created_by_name": ann.CreatedByName,
			"created_at":      ann.CreatedAt,
			"updated_at":      ann.UpdatedAt,
			"is_read":         isRead,
			"is_new":          !isRead,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
		"items":  out,
		"total":  total,
	})
}

func (s *Service) handlePortalUserAnnouncementRead(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid announcement id")
		return
	}
	if err := s.markAnnouncementReadCompat(r.Context(), id, p.UserID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "success",
		"announcement_id": id,
		"read":            true,
	})
}

func (s *Service) loadAnnouncementReadSetCompat(ctx context.Context, userID string) map[int64]bool {
	res := make(map[int64]bool)
	if userID == "" {
		return res
	}
	if err := s.ensureCompatSchema(ctx); err != nil {
		return res
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		suffix := "|" + userID
		for k := range cs.announcementReads {
			if strings.HasSuffix(k, suffix) {
				if id, err := strconv.ParseInt(strings.TrimSuffix(k, suffix), 10, 64); err == nil {
					res[id] = true
				}
			}
		}
		cs.mu.RUnlock()
		return res
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT announcement_id FROM announcement_reads WHERE user_id = ?`, userID)
	if err != nil {
		return res
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			res[id] = true
		}
	}
	return res
}

func (s *Service) markAnnouncementReadCompat(ctx context.Context, annID int64, userID string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.announcementReads[fmt.Sprintf("%d|%s", annID, userID)] = nowStr
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT OR IGNORE INTO announcement_reads (announcement_id, user_id, read_at)
		VALUES (?, ?, ?)`, annID, userID, nowStr)
	return err
}

// ---------------- Portal User Messages & Mute Status ----------------

func (s *Service) handlePortalUserMessages(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	conv, msgs, err := s.getConversationCompat(r.Context(), p.UserID, false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	// Reset user unread counter upon fetching own conversation.
	if s.store.hasSQL() && conv != nil && conv.ID > 0 && conv.UnreadUser > 0 {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(r.Context(), `UPDATE msg_conversations SET unread_user = 0 WHERE id = ?`, conv.ID)
		s.store.writeMu.Unlock()
	}
	inboxItems, unreadInbox, _, _ := s.ListInboxMessages(r.Context(), p.UserID, false, 50, 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"unread_count": unreadInbox,
		"items":        msgs,
		"inbox":        inboxItems,
		"data": map[string]any{
			"conversation": conv,
			"messages":     msgs,
			"unread_count": unreadInbox,
		},
	})
}

func (s *Service) handlePortalUserMessagesSend(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	isMuted, muteInfo, err := s.checkMuteCompat(r.Context(), p.UserID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if isMuted {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"status":    "error",
			"error":     "muted",
			"message":   "您已被禁言，暂时无法发送消息",
			"is_muted":  true,
			"mute_info": muteInfo,
		})
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	content := strings.TrimSpace(body.Content)
	if content == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "content is required")
		return
	}
	msg, err := s.appendConversationMessageCompat(r.Context(), p.UserID, p.Username, "user", p.UserID, firstNonEmptyStr(p.Username, p.UserID), content)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "消息已发送",
		"data":    msg,
		"item":    msg,
	})
}

func (s *Service) handlePortalUserMuteStatus(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	isMuted, info, err := s.checkMuteCompat(r.Context(), p.UserID)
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

// ---------------- Portal User Points Info ----------------

func (s *Service) handlePortalUserPointsInfo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	bal, err := s.GetPointsBalance(r.Context(), p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	cfg, _ := s.loadPointConfigsCompat(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"user_id":           bal.UserID,
			"username":          bal.Username,
			"balance":           bal.Balance,
			"points":            bal.Balance,
			"total_earned":      bal.TotalEarned,
			"total_spent":       bal.TotalSpent,
			"streak_count":      bal.StreakCount,
			"last_checkin_date": bal.LastCheckinDate,
			"checked_in_today":  bal.CheckedInToday,
			"req_free":          0,
			"req_free_count":    -1,
			"config":            cfg,
		},
	})
}

// ---------------- Portal User Profile: Avatar, Image, Libraries, Password, Renew ----------------

func (s *Service) handlePortalUserImage(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(chi.URLParam(r, "id"))
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "user id is required")
		return
	}
	if blob, ok := s.loadUserAvatarCompat(r.Context(), userID); ok && len(blob.Data) > 0 {
		w.Header().Set("Content-Type", firstNonEmptyStr(blob.ContentType, "image/png"))
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(blob.Data)
		return
	}
	initial := "U"
	for _, ch := range userID {
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			initial = strings.ToUpper(string(ch))
			break
		}
	}
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 128 128"><rect width="128" height="128" rx="64" fill="#3b82f6"/><text x="64" y="76" text-anchor="middle" fill="#ffffff" font-family="sans-serif" font-size="48" font-weight="bold">%s</text></svg>`, initial)
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

func (s *Service) handlePortalUserAvatarUpload(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	var data []byte
	var imgType string = "image/png"

	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxBodyBytes); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_upload", "failed to parse multipart upload")
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			file, hdr, err = r.FormFile("avatar")
		}
		if err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_upload", "avatar file is required")
			return
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, maxBodyBytes+1))
		if err != nil || len(raw) == 0 || len(raw) > maxBodyBytes {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_upload", "avatar size must be between 1B and 1MiB")
			return
		}
		data = raw
		if hdr != nil && hdr.Header.Get("Content-Type") != "" {
			imgType = hdr.Header.Get("Content-Type")
		} else {
			imgType = http.DetectContentType(raw)
		}
	} else {
		var body struct {
			Avatar      string `json:"avatar"`
			ContentType string `json:"content_type"`
		}
		if err := decodeRequiredJSON(r, &body); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		b64 := strings.TrimSpace(body.Avatar)
		if idx := strings.Index(b64, ","); idx > 0 && strings.HasPrefix(b64, "data:") {
			b64 = b64[idx+1:]
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(decoded) == 0 || len(decoded) > maxBodyBytes {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_avatar", "invalid base64 avatar payload")
			return
		}
		data = decoded
		imgType = firstNonEmptyStr(body.ContentType, http.DetectContentType(decoded))
	}

	if err := s.saveUserAvatarCompat(r.Context(), p.UserID, imgType, data); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"message":    "头像已更新",
		"avatar_url": "/api/user/image/" + p.UserID,
		"bytes":      len(data),
	})
}

func (s *Service) saveUserAvatarCompat(ctx context.Context, userID, contentType string, data []byte) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.userAvatars[userID] = userAvatarBlob{ContentType: contentType, Data: append([]byte(nil), data...), UpdatedAt: nowStr}
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO community_user_avatars (user_id, content_type, data, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET content_type = excluded.content_type, data = excluded.data, updated_at = excluded.updated_at`,
		userID, contentType, data, nowStr)
	return err
}

func (s *Service) loadUserAvatarCompat(ctx context.Context, userID string) (userAvatarBlob, bool) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return userAvatarBlob{}, false
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		blob, ok := cs.userAvatars[userID]
		cs.mu.RUnlock()
		return blob, ok
	}
	var blob userAvatarBlob
	err := s.store.reader.QueryRowContext(ctx, `SELECT content_type, data, updated_at FROM community_user_avatars WHERE user_id = ?`, userID).
		Scan(&blob.ContentType, &blob.Data, &blob.UpdatedAt)
	if err != nil {
		return userAvatarBlob{}, false
	}
	return blob, true
}

func (s *Service) handlePortalUserLibraries(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var hidden struct {
		HiddenLibraries []string `json:"hidden_libraries"`
	}
	_, _ = s.getKVJSON(r.Context(), "user_hidden_libs:"+p.UserID, &hidden)
	hiddenSet := make(map[string]bool, len(hidden.HiddenLibraries))
	for _, id := range hidden.HiddenLibraries {
		hiddenSet[id] = true
	}
	libs := s.defaultLibrariesList()
	out := make([]map[string]any, 0, len(libs))
	for _, lib := range libs {
		id := anyToString(lib["id"])
		out = append(out, map[string]any{
			"id":     id,
			"name":   lib["name"],
			"type":   lib["type"],
			"hidden": hiddenSet[id],
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
	})
}

func (s *Service) handlePortalUserHiddenLibrariesSave(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		HiddenLibraries []string `json:"hidden_libraries"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ids := normalizeStringSlice(body.HiddenLibraries)
	if err := s.setKVJSON(r.Context(), "user_hidden_libs:"+p.UserID, map[string]any{"hidden_libraries": ids}); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"message":          "媒体库显示设置已保存",
		"hidden_libraries": ids,
	})
}

func (s *Service) handlePortalUserPasswordChange(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if len(strings.TrimSpace(body.NewPassword)) < 6 {
		writeErrorJSON(w, http.StatusBadRequest, "weak_password", "新密码长度不能少于 6 位")
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	// Media-server accounts change the password on FBZ (小A猪崽) itself, using
	// the verified old password to obtain an interactive session token.
	if p != nil && p.AuthSource == "emby" && s.embyAdmin != nil && s.embyAdmin.Configured() {
		oldPassword := strings.TrimSpace(body.OldPassword)
		if oldPassword == "" {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_password", "原密码不正确")
			return
		}
		authRes, cleanupSession, authErr := authenticateForTokenUse(r.Context(), s.embyAdmin, s.embyAdmin.AuthenticateByName, p.Username, oldPassword)
		defer cleanupSession()
		if authErr != nil || authRes == nil || strings.TrimSpace(authRes.AccessToken) == "" {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_password", "原密码不正确")
			return
		}
		if err := s.embyAdmin.SetUserPasswordWithToken(r.Context(), p.UserID, oldPassword, strings.TrimSpace(body.NewPassword), authRes.AccessToken); err != nil {
			writeErrorJSON(w, http.StatusBadGateway, "password_sync_failed", "同步媒体服务器密码失败，请稍后重试")
			return
		}
		newHash := hashPasswordSalted(body.NewPassword)
		_ = s.saveUserPasswordHashCompat(r.Context(), p.UserID, p.Username, newHash)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "密码修改成功，已同步到媒体服务器",
		})
		return
	}
	// If user already has a stored password hash, verify old_password.
	if storedHash := s.getUserPasswordHashCompat(r.Context(), p.UserID); storedHash != "" {
		if body.OldPassword == "" || !verifyPasswordSalted(body.OldPassword, storedHash) {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_password", "原密码不正确")
			return
		}
	}
	newHash := hashPasswordSalted(body.NewPassword)
	if err := s.saveUserPasswordHashCompat(r.Context(), p.UserID, p.Username, newHash); err != nil {
		writeDomainError(w, err)
		return
	}
	// NEVER return password or hash in response.
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "密码修改成功",
	})
}

func (s *Service) getUserPasswordHashCompat(ctx context.Context, userID string) string {
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		h := cs.userPasswordHashes[userID]
		cs.mu.RUnlock()
		return h
	}
	var h string
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(password_hash,'') FROM community_user_credentials WHERE user_id = ?`, userID).Scan(&h)
	return h
}

func (s *Service) saveUserPasswordHashCompat(ctx context.Context, userID, username, hash string) error {
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.userPasswordHashes[userID] = hash
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO community_user_credentials (user_id, username, password_hash, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET username = CASE WHEN excluded.username <> '' THEN excluded.username ELSE community_user_credentials.username END, password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
		userID, username, hash, nowStr)
	return err
}

func (s *Service) handlePortalUserRenew(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	code := strings.TrimSpace(body.Code)
	if code == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_code", "请输入续费码")
		return
	}
	days, expireDate, err := s.redeemCodeAtomicCompat(r.Context(), code, p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"message":     fmt.Sprintf("续期成功，延长 %d 天", days),
		"days":        days,
		"expire_date": expireDate,
	})
}

func (s *Service) handlePortalRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code     string `json:"code"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	username := strings.TrimSpace(body.Username)
	code := strings.TrimSpace(body.Code)
	if username == "" || len(username) < 2 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_username", "用户名至少需要 2 个字符")
		return
	}
	if len(strings.TrimSpace(body.Password)) < 6 {
		writeErrorJSON(w, http.StatusBadRequest, "weak_password", "密码长度不能少于 6 位")
		return
	}
	if code == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_code", "邀请码不能为空")
		return
	}
	// Portal accounts are created directly on the media server (FBZ / 小A猪崽)
	// so user-center login and media-server login share one account/password.
	userID := "reg-" + strings.ToLower(username)
	createdFBZ := false
	if s.embyAdmin != nil && s.embyAdmin.Configured() {
		// Validate the invite code before creating the media-server account so
		// invalid codes never leave a half-created user behind.
		if s.store.hasSQL() {
			var days, used, maxUses int
			err := s.store.reader.QueryRowContext(r.Context(), `
				SELECT COALESCE(days,30), COALESCE(used_count,0), COALESCE(max_uses,1)
				FROM invitations WHERE code = ? AND status = 0 AND (type = 'register' OR type IS NULL)`, code).Scan(&days, &used, &maxUses)
			if err != nil {
				writeDomainError(w, err)
				return
			}
			if used >= maxUses {
				writeErrorJSON(w, http.StatusBadRequest, "invalid_code", "该注册码已达使用上限")
				return
			}
		}
		users, err := s.embyAdmin.GetUsers(r.Context())
		if err != nil {
			writeDomainError(w, err)
			return
		}
		for _, u := range users {
			if strings.EqualFold(strings.TrimSpace(u.Name), username) {
				writeErrorJSON(w, http.StatusConflict, "username_taken", "用户名已被占用，请换一个")
				return
			}
		}
		created, err := s.embyAdmin.CreateUserWithPassword(r.Context(), username, body.Password)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		createdFBZ = true
		if id := strings.TrimSpace(created.ID); id != "" {
			userID = id
		}
	}
	days, expireDate, err := s.redeemCodeAtomicCompat(r.Context(), code, userID, username)
	if err != nil {
		if createdFBZ && userID != "" {
			_ = s.embyAdmin.DeleteUser(r.Context(), userID)
		}
		writeDomainError(w, err)
		return
	}
	hash := hashPasswordSalted(body.Password)
	if err := s.saveUserPasswordHashCompat(r.Context(), userID, username, hash); err != nil {
		writeDomainError(w, err)
		return
	}
	// Record registration log (without password).
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.regLogNextID++
		cs.regLogs = append(cs.regLogs, RegLogEntry{
			ID:           cs.regLogNextID,
			EmbyUsername: username,
			EmbyUserID:   userID,
			RegType:      "invite",
			CreatedAt:    nowStr,
		})
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(r.Context(), `
			INSERT INTO tg_reg_logs (tg_user_id, emby_username, emby_user_id, reg_type, created_at)
			VALUES ('', ?, ?, 'invite', ?)`, username, userID, nowStr)
		s.store.writeMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"message":     "注册成功",
		"user_id":     userID,
		"username":    username,
		"days":        days,
		"expire_date": expireDate,
	})
}

func (s *Service) redeemCodeAtomicCompat(ctx context.Context, code, userID, username string) (int, string, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return 0, "", err
	}
	now := s.nowFn().UTC()
	nowStr := formatSQLiteTime(now)

	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		inv, ok := cs.invitations[code]
		if !ok || inv.UsedCount >= inv.MaxUses {
			return 0, "", fmt.Errorf("%w: 邀请码/续费码无效或已被使用", ErrInvalidArgument)
		}
		inv.UsedCount++
		inv.UsedBy = userID
		inv.UsedAt = nowStr
		if inv.UsedCount >= inv.MaxUses {
			inv.Status = 1
		}
		days := inv.Days
		if days <= 0 {
			days = 30
		}
		base := now
		if prev := s.parseSQLiteTimeOrZero(cs.userExpiries[userID]); prev.After(now) {
			base = prev
		}
		exp := base.AddDate(0, 0, days).Format("2006-01-02")
		cs.userExpiries[userID] = exp
		return days, exp, nil
	}

	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = tx.Rollback() }()

	var days, usedCount, maxUses int
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(days, 30), COALESCE(used_count, 0), COALESCE(max_uses, 1) FROM invitations WHERE code = ?`, code).
		Scan(&days, &usedCount, &maxUses)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", fmt.Errorf("%w: 邀请码/续费码无效", ErrInvalidArgument)
	}
	if err != nil {
		return 0, "", err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE invitations
		SET used_count = used_count + 1,
		    used_by = ?,
		    used_at = ?,
		    status = CASE WHEN used_count + 1 >= max_uses THEN 1 ELSE status END
		WHERE code = ? AND used_count < max_uses`, userID, nowStr, code)
	if err != nil {
		return 0, "", err
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		return 0, "", fmt.Errorf("%w: 邀请码/续费码已用尽", ErrInvalidArgument)
	}
	if days <= 0 {
		days = 30
	}
	var prevExpStr string
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(expire_date,'') FROM community_user_credentials WHERE user_id = ?`, userID).Scan(&prevExpStr)
	base := now
	if prev := s.parseSQLiteTimeOrZero(prevExpStr); prev.After(now) {
		base = prev
	}
	exp := base.AddDate(0, 0, days).Format("2006-01-02")
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO community_user_credentials (user_id, username, expire_date, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET expire_date = excluded.expire_date, updated_at = excluded.updated_at`,
		userID, username, exp, nowStr); err != nil {
		return 0, "", err
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}
	return days, exp, nil
}

// ---------------- Portal Ping ----------------

const defaultFBZPublicStatsUpstreamURL = "http://127.0.0.1:1879/api/public/stats"

var fbzPublicStatsUpstreamURL = defaultFBZPublicStatsUpstreamURL

var fbzPublicStatsHTTPClient = &http.Client{
	Timeout: 6 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func resolveFBZPublicStatsUpstreamURL() string {
	configured := strings.TrimSpace(fbzPublicStatsUpstreamURL)
	if configured != defaultFBZPublicStatsUpstreamURL {
		return configured
	}
	if envURL := strings.TrimSpace(os.Getenv("MH_FBZ_PUBLIC_STATS_URL")); envURL != "" {
		return envURL
	}
	return configured
}

func writeFBZPublicStatsUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte(`{"error":"upstream_unavailable","message":"FBZ 实时统计暂不可用"}`))
}

func (s *Service) handleMiniAppBotFBZPublicStats(w http.ResponseWriter, r *http.Request) {
	targetURL := resolveFBZPublicStatsUpstreamURL()
	if targetURL == "" {
		writeFBZPublicStatsUnavailable(w)
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("refresh")) == "1" {
		if strings.Contains(targetURL, "?") {
			targetURL += "&refresh=1"
		} else {
			targetURL += "?refresh=1"
		}
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, targetURL, nil)
	if err != nil {
		writeFBZPublicStatsUnavailable(w)
		return
	}
	req.Header.Set("Accept", "application/json")

	resp, err := fbzPublicStatsHTTPClient.Do(req)
	if err != nil {
		writeFBZPublicStatsUnavailable(w)
		return
	}
	defer resp.Body.Close()

	const maxStatsBodyBytes = 512 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStatsBodyBytes+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) > maxStatsBodyBytes {
		writeFBZPublicStatsUnavailable(w)
		return
	}

	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil || parsed == nil {
		writeFBZPublicStatsUnavailable(w)
		return
	}
	if summary, ok := parsed["summary"]; !ok || summary == nil {
		writeFBZPublicStatsUnavailable(w)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Service) handlePortalPing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL  string `json:"url"`
		Host string `json:"host"`
	}
	_ = decodeOptionalJSON(r, &body)
	start := time.Now()
	dbOK := s.store.Ping(r.Context())
	latencyMs := time.Since(start).Milliseconds()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"ok":         dbOK,
		"pong":       true,
		"latency_ms": latencyMs,
		"timestamp":  formatSQLiteTime(s.nowFn()),
	})
}
