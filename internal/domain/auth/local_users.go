package auth

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const maxAvatarDataBytes = 1536 * 1024 // 1.5 MiB

// LocalUserRecord is the safe public representation of a row in local_users (never includes password_hash or totp_secret).
type LocalUserRecord struct {
	ID          int64    `json:"id"`
	Username    string   `json:"username"`
	Role        string   `json:"role"`
	Remark      string   `json:"remark"`
	IsEnabled   int      `json:"is_enabled"`
	Permissions []string `json:"permissions"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
	LastLoginAt string   `json:"last_login_at,omitempty"`
	TOTPEnabled int      `json:"totp_enabled"`
}

var defaultPermissionCatalog = []map[string]string{
	{"key": "dashboard", "label": "仪表盘", "path": "/"},
	{"key": "content", "label": "内容排行", "path": "/content"},
	{"key": "details", "label": "数据洞察", "path": "/details"},
	{"key": "gaps", "label": "缺失管理", "path": "/gaps"},
	{"key": "refine", "label": "画质与洗版", "path": "/refine"},
	{"key": "dedupe", "label": "去重管理", "path": "/dedupe"},
	{"key": "history", "label": "播放历史", "path": "/history"},
	{"key": "requests_admin", "label": "工单大厅", "path": "/requests_admin"},
	{"key": "requests_approve", "label": "工单审核与处理", "path": "/requests_admin"},
	{"key": "users", "label": "用户管理", "path": "/users"},
	{"key": "points", "label": "积分引擎", "path": "/points"},
	{"key": "clients", "label": "客户端管控", "path": "/clients"},
	{"key": "calendar", "label": "追剧日历", "path": "/calendar"},
	{"key": "bot", "label": "机器人助手", "path": "/bot"},
	{"key": "audit", "label": "审计日志", "path": "/audit"},
	{"key": "operations", "label": "运行事件中心", "path": "/operations"},
	{"key": "settings", "label": "系统设置", "path": "/settings"},
	{"key": "plugins", "label": "插件中心", "path": "/plugins"},
	{"key": "about", "label": "关于与支持", "path": "/about"},
}

func (s *Service) handleListLocalUsers(w http.ResponseWriter, r *http.Request) {
	items := []LocalUserRecord{}
	if s.reader != nil {
		rows, err := s.reader.QueryContext(r.Context(), `
			SELECT id, username, COALESCE(role, 'admin'), COALESCE(remark, ''),
			       COALESCE(is_enabled, 1), COALESCE(permissions, '[]'),
			       COALESCE(created_at, ''), COALESCE(updated_at, ''),
			       COALESCE(last_login_at, ''), COALESCE(totp_enabled, 0)
			FROM local_users
			ORDER BY id ASC
		`)
		if err != nil {
			writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"message": "获取本地用户列表失败",
			})
			return
		}
		defer rows.Close()
		for rows.Next() {
			var rec LocalUserRecord
			var permsRaw string
			if err := rows.Scan(
				&rec.ID, &rec.Username, &rec.Role, &rec.Remark,
				&rec.IsEnabled, &permsRaw, &rec.CreatedAt, &rec.UpdatedAt,
				&rec.LastLoginAt, &rec.TOTPEnabled,
			); err != nil {
				continue
			}
			var perms []string
			_ = json.Unmarshal([]byte(permsRaw), &perms)
			if perms == nil {
				perms = []string{}
			}
			rec.Permissions = perms
			items = append(items, rec)
		}
		if err := rows.Err(); err != nil {
			writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"message": "读取本地用户列表失败",
			})
			return
		}
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
	})
}

func (s *Service) handleCreateLocalUser(w http.ResponseWriter, r *http.Request) {
	if s.writer == nil {
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":  "error",
			"message": "数据库未初始化",
		})
		return
	}
	var body struct {
		Username    string   `json:"username"`
		Password    string   `json:"password"`
		Role        string   `json:"role"`
		Remark      string   `json:"remark"`
		IsEnabled   *bool    `json:"is_enabled"`
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	username := strings.TrimSpace(body.Username)
	if len(username) < 3 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "用户名至少需要 3 个字符",
		})
		return
	}
	if len(body.Password) < 8 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "密码至少需要 8 个字符",
		})
		return
	}
	role := strings.TrimSpace(body.Role)
	if role == "" {
		role = "sub_admin"
	}
	if role != "admin" && role != "sub_admin" {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "角色必须是 admin 或 sub_admin",
		})
		return
	}

	var existing int64
	if err := s.reader.QueryRowContext(r.Context(), `SELECT id FROM local_users WHERE username = ? LIMIT 1`, username).Scan(&existing); err == nil {
		writeAuthJSON(w, http.StatusConflict, map[string]any{
			"status":  "error",
			"message": "用户名已存在",
		})
		return
	}

	hash, err := HashPasswordArgon2id(body.Password)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "创建用户失败",
		})
		return
	}
	isEnabled := 1
	if body.IsEnabled != nil && !*body.IsEnabled {
		isEnabled = 0
	}
	perms := body.Permissions
	if perms == nil {
		perms = []string{}
	}
	permsJSON, _ := json.Marshal(perms)
	nowStr := s.now().UTC().Format("2006-01-02 15:04:05")

	res, err := s.writer.ExecContext(
		r.Context(),
		`INSERT INTO local_users (username, password_hash, role, remark, is_enabled, permissions, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		username, hash, role, strings.TrimSpace(body.Remark), isEnabled, string(permsJSON), nowStr, nowStr,
	)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "创建用户失败",
		})
		return
	}
	id, _ := res.LastInsertId()
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "用户创建成功",
		"data": map[string]any{
			"id":       id,
			"username": username,
			"role":     role,
		},
	})
}

func (s *Service) handleUpdateLocalUser(w http.ResponseWriter, r *http.Request) {
	if s.writer == nil {
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "error", "message": "数据库未初始化"})
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的用户 ID"})
		return
	}
	var currentRole string
	if err := s.reader.QueryRowContext(r.Context(), `SELECT COALESCE(role, 'sub_admin') FROM local_users WHERE id = ?`, id).Scan(&currentRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAuthJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "用户不存在"})
			return
		}
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "查询用户失败"})
		return
	}

	var body struct {
		Role        *string  `json:"role"`
		Remark      *string  `json:"remark"`
		IsEnabled   *bool    `json:"is_enabled"`
		Permissions []string `json:"permissions"`
		HasPerms    bool     `json:"-"`
	}
	var rawMap map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&rawMap); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	rawBytes, _ := json.Marshal(rawMap)
	_ = json.Unmarshal(rawBytes, &body)
	_, body.HasPerms = rawMap["permissions"]

	var sets []string
	var args []any
	revokeSessions := false

	if body.Role != nil {
		role := strings.TrimSpace(*body.Role)
		if role != "admin" && role != "sub_admin" {
			writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "角色必须是 admin 或 sub_admin"})
			return
		}
		if role != currentRole {
			revokeSessions = true
		}
		sets = append(sets, "role = ?")
		args = append(args, role)
	}
	if body.Remark != nil {
		sets = append(sets, "remark = ?")
		args = append(args, strings.TrimSpace(*body.Remark))
	}
	if body.IsEnabled != nil {
		val := 0
		if *body.IsEnabled {
			val = 1
		} else {
			revokeSessions = true
		}
		sets = append(sets, "is_enabled = ?")
		args = append(args, val)
	}
	if body.HasPerms {
		perms := body.Permissions
		if perms == nil {
			perms = []string{}
		}
		permsJSON, _ := json.Marshal(perms)
		sets = append(sets, "permissions = ?")
		args = append(args, string(permsJSON))
	}
	if len(sets) == 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "没有要更新的内容"})
		return
	}

	sets = append(sets, "updated_at = ?")
	args = append(args, s.now().UTC().Format("2006-01-02 15:04:05"), id)
	if _, err := s.writer.ExecContext(r.Context(), "UPDATE local_users SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "更新用户失败"})
		return
	}
	if revokeSessions {
		_, _ = s.writer.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id = ?`, fmt.Sprintf("local:%d", id))
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "用户信息已更新",
	})
}

func (s *Service) handleChangeLocalUserPassword(w http.ResponseWriter, r *http.Request) {
	if s.writer == nil {
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "error", "message": "数据库未初始化"})
		return
	}
	p, _ := PrincipalFromContext(r.Context())
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的用户 ID"})
		return
	}

	// Non-admin local accounts may only change their own password.
	if !p.IsAdmin() {
		selfID, ok := parseLocalUserID(p.UserID)
		if !ok || selfID != id {
			writeAuthJSON(w, http.StatusForbidden, map[string]any{"status": "error", "message": "子账号只能修改自己的密码"})
			return
		}
	}

	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
		Password    string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	newPass := body.NewPassword
	if newPass == "" {
		newPass = body.Password
	}
	if len(newPass) < 8 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "密码至少需要 8 个字符"})
		return
	}

	var currentHash string
	if err := s.reader.QueryRowContext(r.Context(), `SELECT password_hash FROM local_users WHERE id = ?`, id).Scan(&currentHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAuthJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "用户不存在"})
			return
		}
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "修改密码失败"})
		return
	}
	if !p.IsAdmin() {
		if body.OldPassword == "" {
			writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请输入旧密码"})
			return
		}
		if !VerifyPassword(currentHash, body.OldPassword) {
			writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "旧密码不正确"})
			return
		}
	}

	newHash, err := HashPasswordArgon2id(newPass)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "修改密码失败"})
		return
	}
	if _, err := s.writer.ExecContext(
		r.Context(),
		`UPDATE local_users SET password_hash = ?, updated_at = ? WHERE id = ?`,
		newHash, s.now().UTC().Format("2006-01-02 15:04:05"), id,
	); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "修改密码失败"})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "密码修改成功",
	})
}

func (s *Service) handleUpdateLocalUserPermissions(w http.ResponseWriter, r *http.Request) {
	if s.writer == nil {
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "error", "message": "数据库未初始化"})
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的用户 ID"})
		return
	}
	var role string
	if err := s.reader.QueryRowContext(r.Context(), `SELECT COALESCE(role, 'sub_admin') FROM local_users WHERE id = ?`, id).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAuthJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "用户不存在"})
			return
		}
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "更新权限失败"})
		return
	}
	if role == "admin" {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "管理员账号自动拥有全部权限，无需设置"})
		return
	}
	var body struct {
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	perms := body.Permissions
	if perms == nil {
		perms = []string{}
	}
	permsJSON, _ := json.Marshal(perms)
	if _, err := s.writer.ExecContext(
		r.Context(),
		`UPDATE local_users SET permissions = ?, updated_at = ? WHERE id = ?`,
		string(permsJSON), s.now().UTC().Format("2006-01-02 15:04:05"), id,
	); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "更新权限失败"})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "权限更新成功",
	})
}

func (s *Service) handleDeleteLocalUser(w http.ResponseWriter, r *http.Request) {
	if s.writer == nil {
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "error", "message": "数据库未初始化"})
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的用户 ID"})
		return
	}
	var role string
	if err := s.reader.QueryRowContext(r.Context(), `SELECT COALESCE(role, 'sub_admin') FROM local_users WHERE id = ?`, id).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAuthJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "用户不存在"})
			return
		}
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "删除用户失败"})
		return
	}
	if role == "admin" {
		var adminCount int
		_ = s.reader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM local_users WHERE role = 'admin' AND is_enabled = 1`).Scan(&adminCount)
		hasEnvAdmin := s.localAdminUser != "" && s.localAdminPass != ""
		if adminCount <= 1 && !hasEnvAdmin {
			writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "不能删除最后一个管理员账号"})
			return
		}
	}
	if _, err := s.writer.ExecContext(r.Context(), `DELETE FROM local_users WHERE id = ?`, id); err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "删除用户失败"})
		return
	}
	_, _ = s.writer.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id = ?`, fmt.Sprintf("local:%d", id))
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "用户已删除",
	})
}

func (s *Service) handleUpdateAvatar(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	// Media-server accounts (Emby / FBZ) can also upload an avatar here: FBZ
	// exposes no user images and Emby avatar writes may be read-only, so the
	// upload is stored locally in kv_state and served by /api/proxy/user_image.
	var body struct {
		Avatar string `json:"avatar"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	avatar := strings.TrimSpace(body.Avatar)
	if len(avatar) > maxAvatarDataBytes {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "头像数据过大，请压缩后重试（最大 1.5MB）"})
		return
	}
	if !strings.HasPrefix(avatar, "data:image/") {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "头像数据不是有效的图片格式"})
		return
	}
	comma := strings.IndexByte(avatar, ',')
	if comma <= 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "头像数据解析失败"})
		return
	}
	header := strings.ToLower(avatar[:comma])
	if !strings.Contains(header, "image/png") && !strings.Contains(header, "image/jpeg") &&
		!strings.Contains(header, "image/jpg") && !strings.Contains(header, "image/gif") &&
		!strings.Contains(header, "image/webp") {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "不支持的头像格式"})
		return
	}
	if _, err := base64.StdEncoding.DecodeString(avatar[comma+1:]); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "头像数据解析失败"})
		return
	}

	if s.writer != nil {
		if p.AuthSource == "local" {
			if localID, ok := parseLocalUserID(p.UserID); ok {
				_, err := s.writer.ExecContext(
					r.Context(),
					`UPDATE local_users SET avatar = ?, updated_at = ? WHERE id = ?`,
					avatar, s.now().UTC().Format("2006-01-02 15:04:05"), localID,
				)
				if err != nil {
					writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "头像更新失败，请稍后重试"})
					return
				}
			} else {
				// Env-configured local-admin stores avatar in kv_state.
				raw, _ := json.Marshal(avatar)
				_, _ = s.writer.ExecContext(
					r.Context(),
					`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
					 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
					"avatar:"+p.UserID, string(raw), s.now().UTC().Format(time.RFC3339),
				)
			}
		} else {
			// Emby / FBZ accounts: store the uploaded avatar locally.
			raw, _ := json.Marshal(avatar)
			if _, err := s.writer.ExecContext(
				r.Context(),
				`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
				 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				"avatar:"+p.UserID, string(raw), s.now().UTC().Format(time.RFC3339),
			); err != nil {
				writeAuthJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "头像更新失败，请稍后重试"})
				return
			}
		}
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "头像更新成功",
	})
}

func (s *Service) handleGetAvatar(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(chi.URLParam(r, "user_id"))
	var avatar string
	if s.reader != nil && uid != "" {
		if localID, ok := parseLocalUserID(uid); ok {
			_ = s.reader.QueryRowContext(r.Context(), `SELECT COALESCE(avatar, '') FROM local_users WHERE id = ?`, localID).Scan(&avatar)
		} else if numID, err := strconv.ParseInt(uid, 10, 64); err == nil && numID > 0 {
			_ = s.reader.QueryRowContext(r.Context(), `SELECT COALESCE(avatar, '') FROM local_users WHERE id = ?`, numID).Scan(&avatar)
		} else {
			var raw string
			if err := s.reader.QueryRowContext(r.Context(), `SELECT value_json FROM kv_state WHERE key = ?`, "avatar:"+uid).Scan(&raw); err == nil {
				_ = json.Unmarshal([]byte(raw), &avatar)
			}
		}
	}

	if strings.HasPrefix(avatar, "data:image/") {
		if comma := strings.IndexByte(avatar, ','); comma > 0 {
			meta := avatar[len("data:"):comma]
			mimeType := strings.ToLower(strings.TrimSpace(strings.SplitN(meta, ";", 2)[0]))
			switch mimeType {
			case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp":
				if mimeType == "image/jpg" {
					mimeType = "image/jpeg"
				}
				if decoded, err := base64.StdEncoding.DecodeString(avatar[comma+1:]); err == nil && len(decoded) > 0 {
					w.Header().Set("Content-Type", mimeType)
					w.Header().Set("Cache-Control", "public, max-age=3600")
					w.Header().Set("X-Content-Type-Options", "nosniff")
					w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(decoded)
					return
				}
			}
		}
	}
	http.Redirect(w, r, "/static/img/avatar-default.svg", http.StatusFound)
}

func (s *Service) handleGetPermissions(w http.ResponseWriter, r *http.Request) {
	pageMap := make(map[string]string, len(defaultPermissionCatalog)+1)
	for _, p := range defaultPermissionCatalog {
		pageMap[p["key"]] = p["path"]
	}
	// Legacy sub-admins holding "insight" redirect cleanly to the unified /refine page.
	pageMap["insight"] = "/refine"
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"permissions": defaultPermissionCatalog,
			"page_map":    pageMap,
		},
	})
}
