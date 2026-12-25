package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// MountPublicSettingsRoute registers the public /api/auth/settings endpoint and
// community portal authentication routes (/api/requests/auth, /api/requests/check, /api/requests/logout)
// safe for the isolated 10308 user portal listener without exposing admin auth routes.
func (s *Service) MountPublicSettingsRoute(r chi.Router) {
	csrfMW := CSRFMiddleware(CSRFConfig{
		SessionCookieName: s.sessionCookieName(),
		ExemptPaths:       s.cfg.CSRFExemptPaths,
	})
	r.Group(func(g chi.Router) {
		g.Use(csrfMW)
		g.Use(s.AuthMiddleware())
		g.Get("/api/auth/settings", s.handleGetSettings)
		g.Get("/api/auth/avatar/{user_id}", s.handleGetAvatar)
		g.Post("/api/requests/auth", s.handlePortalLogin)
		g.Get("/api/requests/check", s.handlePortalCheck)
		g.Post("/api/requests/logout", s.handleLogout)
	})
}

// MountRoutes registers Stage 1 authentication, session, TOTP 2FA, settings, and API token routes.
func (s *Service) MountRoutes(r chi.Router) {
	csrfMW := CSRFMiddleware(CSRFConfig{
		SessionCookieName: s.sessionCookieName(),
		ExemptPaths:       s.cfg.CSRFExemptPaths,
	})

	r.Group(func(g chi.Router) {
		g.Use(csrfMW)
		g.Use(s.AuthMiddleware())

		// Dual login / logout (legacy + /api/auth/* aliases + GET /logout redirect)
		g.Post("/api/login", s.handleLogin)
		g.Post("/api/auth/login", s.handleLogin)
		g.Post("/api/logout", s.handleLogout)
		g.Post("/api/auth/logout", s.handleLogout)
		g.Get("/logout", s.handleLogoutRedirect)

		// Community portal auth endpoints (also mounted on Main so /request_login works identically)
		g.Post("/api/requests/auth", s.handlePortalLogin)
		g.Get("/api/requests/check", s.handlePortalCheck)
		g.Post("/api/requests/logout", s.handleLogout)

		// Public auth settings & avatar read (safe fields only, never secrets)
		g.Get("/api/auth/settings", s.handleGetSettings)
		g.Get("/api/auth/avatar/{user_id}", s.handleGetAvatar)

		// Legacy /api/me returns {"status":"error","message":"未登录"} when unauthenticated
		g.Get("/api/me", s.handleLegacyMe)

		// TOTP verify supports both login 2FA completion (via pending_token) and authenticated setup verification.
		g.Post("/api/auth/totp/verify", s.handleTOTPVerify)

		// API token self-verification endpoint
		g.Get("/api/tokens/verify", s.handleVerifyAPIToken)

		// Authenticated endpoints
		g.Group(func(authed chi.Router) {
			authed.Use(s.RequireAuth())

			authed.Get("/api/auth/me", s.handleMe)
			authed.Post("/api/auth/refresh", s.handleRefreshSession)
			authed.Get("/api/auth/permissions", s.handleGetPermissions)
			authed.Post("/api/auth/avatar", s.handleUpdateAvatar)
			authed.Put("/api/auth/local-users/{id}/password", s.handleChangeLocalUserPassword)

			// TOTP 2FA management
			authed.Get("/api/auth/totp/setup", s.handleTOTPSetup)
			authed.Post("/api/auth/totp/setup", s.handleTOTPSetup)
			authed.Post("/api/auth/totp/enable", s.handleTOTPEnable)
			authed.Post("/api/auth/totp/disable", s.handleTOTPDisable)
			authed.Get("/api/auth/totp/status", s.handleTOTPStatus)

			// API Token management
			authed.Get("/api/tokens", s.handleListAPITokens)
			authed.Get("/api/tokens/list", s.handleListAPITokens)
			authed.Post("/api/tokens", s.handleCreateAPIToken)
			authed.Post("/api/tokens/create", s.handleCreateAPIToken)
			authed.Delete("/api/tokens/{id}", s.handleDeleteAPIToken)
		})

		// Admin-only endpoints
		g.Group(func(admin chi.Router) {
			admin.Use(s.RequireAdmin())
			admin.Post("/api/auth/settings", s.handleUpdateSettings)
			admin.Get("/api/auth/local-users", s.handleListLocalUsers)
			admin.Post("/api/auth/local-users", s.handleCreateLocalUser)
			admin.Put("/api/auth/local-users/{id}", s.handleUpdateLocalUser)
			admin.Put("/api/auth/local-users/{id}/permissions", s.handleUpdateLocalUserPermissions)
			admin.Delete("/api/auth/local-users/{id}", s.handleDeleteLocalUser)
		})
	})
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	clientIP := extractClientIP(r)
	if allowed, retryAfter, _ := s.rateLimiter.Allow(clientIP); !allowed {
		writeRateLimited(w, s.rateLimiter.Limit(), retryAfter)
		return
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(s.rateLimiter.Limit()))

	var req LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "invalid_json",
			"message": "malformed login payload",
		})
		return
	}

	res, err := s.Login(r.Context(), req)
	if err != nil {
		s.rateLimiter.RecordFailure(clientIP)
		status := http.StatusUnauthorized
		code := "invalid_credentials"
		msg := "invalid username or password"
		switch {
		case errors.Is(err, ErrLocalAuthDisabled):
			status = http.StatusForbidden
			code = "local_auth_disabled"
			msg = "local authentication is disabled"
		case errors.Is(err, ErrEmbyAuthDisabled):
			status = http.StatusForbidden
			code = "emby_auth_disabled"
			msg = fmt.Sprintf("%s 管理员登录已禁用，请使用本地账号登录", s.serverLabel())
		case errors.Is(err, ErrAdminRequired):
			status = http.StatusForbidden
			code = "admin_required"
			msg = fmt.Sprintf("仅 %s 管理员账号可登录管理后台", s.serverLabel())
		case errors.Is(err, ErrEmbyClientBlocked):
			status = http.StatusForbidden
			code = "emby_client_blocked"
			msg = "媒体服务器拒绝了 MediaHub 客户端请求（CLIENT_BLOCKED），请检查 FBZ/Emby 客户端准入规则"
		case errors.Is(err, ErrEmbyUnavailable):
			status = http.StatusServiceUnavailable
			code = "emby_unavailable"
			msg = "媒体服务器未配置或暂时不可用"
		case errors.Is(err, ErrUserDisabled):
			status = http.StatusForbidden
			code = "user_disabled"
			msg = "user account is disabled"
		case errors.Is(err, ErrInvalidTOTP):
			status = http.StatusUnauthorized
			code = "invalid_totp"
			msg = "验证码错误或已过期"
		}
		writeAuthJSON(w, status, map[string]any{
			"status":  "error",
			"error":   code,
			"message": msg,
			"msg":     msg,
		})
		return
	}

	if res.TOTPRequired {
		writeAuthJSON(w, http.StatusOK, map[string]any{
			"status":        "error",
			"message":       "需要验证器验证码",
			"totp_required": true,
			"pending_token": res.PendingToken,
		})
		return
	}

	s.rateLimiter.Reset(clientIP)
	s.SetSessionCookie(w, r, res.Session)
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"message":    "登录成功",
		"user":       res.Principal,
		"expires_at": res.Session.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Service) handlePortalLogin(w http.ResponseWriter, r *http.Request) {
	clientIP := extractClientIP(r)
	if allowed, retryAfter, _ := s.rateLimiter.Allow(clientIP); !allowed {
		writeRateLimited(w, s.rateLimiter.Limit(), retryAfter)
		return
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(s.rateLimiter.Limit()))

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_json",
			"message": "请求参数格式错误",
		})
		return
	}

	res, err := s.LoginPortalWithTOTP(r.Context(), req.Username, req.Password, req.TOTPCode)
	if err != nil {
		s.rateLimiter.RecordFailure(clientIP)
		status := http.StatusUnauthorized
		msg := "用户名或密码错误"
		extra := map[string]any{}
		switch {
		case errors.Is(err, ErrUserDisabled):
			status = http.StatusForbidden
			msg = "您的账号已被禁用，如需启用请联系管理员"
		case errors.Is(err, ErrTOTPRequired):
			status = http.StatusForbidden
			msg = "该账号已开启两步验证，请提供验证码或使用支持 2FA 的登录入口"
			extra["error"] = "totp_required"
			extra["totp_required"] = true
		case errors.Is(err, ErrInvalidTOTP):
			status = http.StatusUnauthorized
			msg = "验证码错误或已过期"
			extra["error"] = "invalid_totp"
		case errors.Is(err, ErrEmbyUnavailable):
			status = http.StatusServiceUnavailable
			msg = "未配置媒体服务器"
		}
		payload := map[string]any{
			"status":  "error",
			"message": msg,
		}
		for k, v := range extra {
			payload[k] = v
		}
		writeAuthJSON(w, status, payload)
		return
	}

	s.rateLimiter.Reset(clientIP)
	s.SetSessionCookie(w, r, res.Session)
	resp := map[string]any{
		"status":  "success",
		"message": "登录成功",
		"user": map[string]any{
			"Id":       res.Principal.UserID,
			"Name":     res.Principal.Username,
			"is_admin": res.Principal.IsAdmin(),
		},
	}
	if res.Session != nil {
		resp["expires_at"] = res.Session.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if s.tokens != nil && res.Principal != nil {
		if tokenStr, err := s.tokens.Issue(res.Principal.UserID, res.Principal.Username, res.Principal.Role, s.sessionMaxAge()); err == nil && tokenStr != "" {
			resp["token"] = tokenStr
		}
	}
	if strings.TrimSpace(res.FBZAccessToken) != "" {
		resp["fbz_token"] = strings.TrimSpace(res.FBZAccessToken)
	}
	writeAuthJSON(w, http.StatusOK, resp)
}

func (s *Service) handlePortalCheck(w http.ResponseWriter, r *http.Request) {
	p, ok := PrincipalFromContext(r.Context())
	if !ok || p == nil {
		writeAuthJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "未登录",
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"user": map[string]any{
			"Id":          p.UserID,
			"Name":        p.Username,
			"is_admin":    p.IsAdmin(),
			"expire_date": "永久有效",
		},
	})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(s.sessionCookieName()); err == nil && strings.TrimSpace(cookie.Value) != "" {
		_ = s.DeleteSession(r.Context(), cookie.Value)
	} else if p, ok := PrincipalFromContext(r.Context()); ok && p.SessionID != "" {
		_ = s.DeleteSession(r.Context(), p.SessionID)
	}
	s.ClearSessionCookie(w, r)
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已登出",
	})
}

func (s *Service) handleLogoutRedirect(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(s.sessionCookieName()); err == nil && strings.TrimSpace(cookie.Value) != "" {
		_ = s.DeleteSession(r.Context(), cookie.Value)
	} else if p, ok := PrincipalFromContext(r.Context()); ok && p.SessionID != "" {
		_ = s.DeleteSession(r.Context(), p.SessionID)
	}
	s.ClearSessionCookie(w, r)
	http.Redirect(w, r, "/login", http.StatusTemporaryRedirect)
}

func (s *Service) handleLegacyMe(w http.ResponseWriter, r *http.Request) {
	if _, ok := PrincipalFromContext(r.Context()); !ok {
		writeAuthJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "未登录",
		})
		return
	}
	s.handleMe(w, r)
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	totpEnabled, _ := s.IsTOTPEnabled(r.Context(), p.UserID)
	perms := p.Permissions
	if perms == nil {
		perms = []string{}
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"id":          p.UserID,
			"name":        p.Username,
			"role":        p.Role,
			"auth_type":   p.AuthSource,
			"permissions": perms,
			"is_admin":    p.IsAdmin(),
		},
		"user":         p,
		"totp_enabled": totpEnabled,
	})
}

func (s *Service) handleRefreshSession(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if p.SessionID == "" {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "no_session",
			"message": "active session cookie required for refresh",
		})
		return
	}
	sess, err := s.RefreshSession(r.Context(), p.SessionID)
	if err != nil {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
			"status":  "error",
			"error":   "session_invalid",
			"message": "unable to refresh session",
		})
		return
	}
	s.SetSessionCookie(w, r, sess)
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"expires_at": sess.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Service) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	st := s.GetSettings()
	localUsersCount, hasLocalAdmin := s.LocalAuthStats(r.Context())
	totpEnabled := false
	if p, ok := PrincipalFromContext(r.Context()); ok {
		totpEnabled, _ = s.IsTOTPEnabled(r.Context(), p.UserID)
	}
	srvType := s.serverType()
	srvLabel := s.serverLabel()
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"enable_local_auth": st.LocalAuthEnabled,
			"disable_emby_auth": st.DisableEmbyAuth,
			"local_users_count": localUsersCount,
			"has_local_admin":   hasLocalAdmin,
			"emby_configured":   st.EmbyConfigured,
			"server_type":       srvType,
			"server_label":      srvLabel,
		},
		"local_auth_enabled":      st.LocalAuthEnabled,
		"disable_emby_auth":       st.DisableEmbyAuth,
		"session_max_age_seconds": st.SessionMaxAgeSeconds,
		"totp_issuer":             st.TOTPIssuer,
		"emby_configured":         st.EmbyConfigured,
		"totp_enabled":            totpEnabled,
		"server_type":             srvType,
		"server_label":            srvLabel,
	})
}

func (s *Service) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var upd AuthSettingsUpdate
	if err := json.NewDecoder(r.Body).Decode(&upd); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_json",
			"message": "malformed settings payload",
		})
		return
	}
	st, err := s.UpdateSettings(r.Context(), upd)
	if err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_settings",
			"message": err.Error(),
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"message":  "设置已保存",
		"settings": st,
	})
}

func (s *Service) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	setup, err := s.SetupTOTP(r.Context(), p.UserID, p.Username)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"error":   "totp_setup_failed",
			"message": "failed to initialize TOTP",
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"secret":      setup.Secret,
		"otpauth_url": setup.URL,
		"issuer":      setup.Issuer,
		"account":     setup.Account,
	})
}

func (s *Service) handleTOTPVerify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PendingToken string `json:"pending_token"`
		Code         string `json:"code"`
		TOTPCode     string `json:"totp_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "invalid_json",
			"message": "malformed TOTP payload",
		})
		return
	}
	code := strings.TrimSpace(body.Code)
	if code == "" {
		code = strings.TrimSpace(body.TOTPCode)
	}

	// Flow A: Second-factor login completion using pending_token.
	if strings.TrimSpace(body.PendingToken) != "" {
		clientIP := extractClientIP(r)
		if allowed, retryAfter, _ := s.rateLimiter.Allow(clientIP); !allowed {
			writeRateLimited(w, s.rateLimiter.Limit(), retryAfter)
			return
		}
		res, err := s.CompleteTOTPLogin(r.Context(), body.PendingToken, code)
		if err != nil {
			s.rateLimiter.RecordFailure(clientIP)
			if errors.Is(err, ErrAdminRequired) {
				msg := fmt.Sprintf("仅 %s 管理员账号可登录管理后台", s.serverLabel())
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"status":  "error",
					"error":   "admin_required",
					"message": msg,
					"msg":     msg,
				})
				return
			}
			writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
				"error":   "invalid_totp",
				"message": "invalid or expired TOTP verification",
			})
			return
		}
		s.rateLimiter.Reset(clientIP)
		s.SetSessionCookie(w, r, res.Session)
		writeAuthJSON(w, http.StatusOK, map[string]any{
			"status":     "success",
			"message":    "登录成功",
			"user":       res.Principal,
			"expires_at": res.Session.ExpiresAt.UTC().Format(time.RFC3339),
		})
		return
	}

	// Flow B: Authenticated user verifying and enabling TOTP binding.
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "unauthorized",
			"message": "authentication or pending_token required",
		})
		return
	}
	if err := s.VerifyAndEnableTOTP(r.Context(), p.UserID, code); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrInvalidTOTP) {
			status = http.StatusUnauthorized
		}
		writeAuthJSON(w, status, map[string]any{
			"error":   "totp_verify_failed",
			"message": err.Error(),
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"message":      "验证成功",
		"totp_enabled": true,
	})
}

func (s *Service) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_json",
			"message": "malformed payload",
		})
		return
	}
	if err := s.VerifyAndEnableTOTP(r.Context(), p.UserID, body.Code); err != nil {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
			"status":  "error",
			"error":   "totp_enable_failed",
			"message": err.Error(),
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"message":      "两步验证已启用",
		"totp_enabled": true,
	})
}

func (s *Service) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_json",
			"message": "malformed payload",
		})
		return
	}
	if err := s.DisableTOTP(r.Context(), p.UserID, body.Code); err != nil {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
			"status":  "error",
			"error":   "totp_disable_failed",
			"message": err.Error(),
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"message":      "两步验证已禁用",
		"totp_enabled": false,
	})
}

func (s *Service) handleTOTPStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	enabled, err := s.IsTOTPEnabled(r.Context(), p.UserID)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"error":   "internal_error",
			"message": "failed to query TOTP status",
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"data":         map[string]any{"enabled": enabled},
		"totp_enabled": enabled,
	})
}

func (s *Service) handleListAPITokens(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	filterUser := p.UserID
	if p.IsAdmin() && r.URL.Query().Get("all") == "1" {
		filterUser = ""
	}
	tokens, err := s.ListAPITokens(r.Context(), filterUser)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"error":   "internal_error",
			"message": "failed to list api tokens",
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"tokens": tokens,
	})
}

func (s *Service) handleCreateAPIToken(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var body struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"expires_in_days"`
		ExpiresAt     string `json:"expires_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "invalid_json",
			"message": "malformed token payload",
		})
		return
	}

	var expiresAt *time.Time
	if strings.TrimSpace(body.ExpiresAt) != "" {
		parsed, ok := parseFlexibleTime(body.ExpiresAt)
		if !ok {
			writeAuthJSON(w, http.StatusBadRequest, map[string]any{
				"error":   "invalid_expires_at",
				"message": "invalid expires_at timestamp",
			})
			return
		}
		expiresAt = &parsed
	} else if body.ExpiresInDays > 0 {
		t := s.now().UTC().AddDate(0, 0, body.ExpiresInDays)
		expiresAt = &t
	}

	created, err := s.CreateAPIToken(r.Context(), p.UserID, body.Name, expiresAt)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"error":   "create_token_failed",
			"message": "failed to create api token",
		})
		return
	}
	writeAuthJSON(w, http.StatusCreated, map[string]any{
		"status": "success",
		"token":  created.Token,
		"meta":   created.APIToken,
	})
}

func (s *Service) handleDeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "invalid_id",
			"message": "invalid token id",
		})
		return
	}
	ownerFilter := p.UserID
	if p.IsAdmin() {
		ownerFilter = ""
	}
	deleted, err := s.RevokeAPIToken(r.Context(), id, ownerFilter)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]any{
			"error":   "revoke_failed",
			"message": "failed to revoke api token",
		})
		return
	}
	if !deleted {
		writeAuthJSON(w, http.StatusNotFound, map[string]any{
			"status":  "error",
			"error":   "not_found",
			"message": "api token not found",
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
	})
}

func (s *Service) handleVerifyAPIToken(w http.ResponseWriter, r *http.Request) {
	raw, _ := ExtractBearerOrAPIKey(r)
	if raw == "" {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "unauthorized",
			"message": "missing Authorization Bearer or X-API-Key header",
		})
		return
	}
	tok, err := s.VerifyAPIToken(r.Context(), raw)
	if err != nil {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "invalid_token",
			"message": err.Error(),
		})
		return
	}
	writeAuthJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"valid":  true,
		"token":  tok,
	})
}
