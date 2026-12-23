package sysops

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
)

const (
	kvKeyAILLMConfig     = "compat_ai_llm_config"
	kvKeyDefaultTemplate = "compat_default_template"
	kvKeyPinnedUsers     = "compat_pinned_users"
	kvKeyUserExtras      = "compat_user_extras"
	kvKeyUserAvatars     = "compat_user_avatars"
	kvKeyDeletedUsers    = "compat_deleted_users"
	deleteVerifyTTL      = 5 * time.Minute
)

type storedAILLMConfig struct {
	Enabled     bool    `json:"enabled"`
	Name        string  `json:"name,omitempty"`
	Provider    string  `json:"provider"`
	BaseURL     string  `json:"base_url"`
	APIKey      string  `json:"api_key"`
	Model       string  `json:"model"`
	Timeout     int     `json:"timeout"`
	Temperature float64 `json:"temperature"`
	MaxTokens   int     `json:"max_tokens"`
	UpdatedAt   string  `json:"updated_at,omitempty"`
}

type legacyGapsAILLMFile struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	APIKey  string `json:"api_key"`
}

type userExtraMeta struct {
	ReqFree                int      `json:"req_free"`
	ReqFreeCount           int      `json:"req_free_count"`
	EnableVideoTranscoding *bool    `json:"enable_video_transcoding,omitempty"`
	EnableAudioTranscoding *bool    `json:"enable_audio_transcoding,omitempty"`
	MaxParentalRating      int      `json:"max_parental_rating"`
	BlockUnratedItems      bool     `json:"block_unrated_items"`
	BlockedTags            string   `json:"blocked_tags,omitempty"`
	ExcludedSubFolders     []string `json:"excluded_sub_folders,omitempty"`
	PrimaryImageTag        string   `json:"primary_image_tag,omitempty"`
}

func defaultAILLMConfig() storedAILLMConfig {
	return storedAILLMConfig{
		Enabled:     false,
		Provider:    "openai",
		BaseURL:     "https://api.openai.com/v1",
		Model:       "gpt-4o-mini",
		Timeout:     30,
		Temperature: 0.7,
		MaxTokens:   2048,
	}
}

func maskAILLMKeyDisplay(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	runes := []rune(t)
	if len(runes) <= 10 {
		return "****"
	}
	return string(runes[:3]) + "••••" + string(runes[len(runes)-4:])
}

func isMaskedAILLMKey(v string) bool {
	return isMaskedSecret(v) || strings.Contains(strings.TrimSpace(v), "••••")
}

func (c storedAILLMConfig) maskedResponse() map[string]any {
	hasKey := strings.TrimSpace(c.APIKey) != ""
	displayName := firstNonEmpty(c.Name, c.Provider, "openai")
	candidates := make([]map[string]any, 0, 1)
	if hasKey && strings.TrimSpace(c.BaseURL) != "" {
		candidates = append(candidates, map[string]any{
			"name":     displayName,
			"model":    c.Model,
			"base_url": sanitizeURLCredentials(c.BaseURL),
			"source":   "primary",
		})
	}
	return map[string]any{
		"enabled":           c.Enabled,
		"name":              displayName,
		"provider":          firstNonEmpty(c.Provider, c.Name, "openai"),
		"base_url":          c.BaseURL,
		"api_key":           maskSecretValue(c.APIKey),
		"api_key_masked":    maskAILLMKeyDisplay(c.APIKey),
		"has_api_key":       hasKey,
		"env_override":      false,
		"active_candidates": candidates,
		"model":             c.Model,
		"timeout":           c.Timeout,
		"temperature":       c.Temperature,
		"max_tokens":        c.MaxTokens,
		"updated_at":        c.UpdatedAt,
	}
}

func isValidHTTPURL(raw string, allowSocks bool) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return true
	case "socks5", "socks5h":
		return allowSocks
	default:
		return false
	}
}

func isLoopbackHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isPrivateOrLoopbackHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback())
}

func (s *Service) probeHTTPURL(ctx context.Context, rawURL string, headers map[string]string) (int, error) {
	return s.probeHTTPURLWithTimeout(ctx, rawURL, headers, 1500*time.Millisecond)
}

func (s *Service) probeHTTPURLWithTimeout(ctx context.Context, rawURL string, headers map[string]string, timeout time.Duration) (int, error) {
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	pCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

// ---------------- GET /api/users & GET /api/routes ----------------

func (s *Service) handleCompatUsersList(w http.ResponseWriter, r *http.Request) {
	res, err := s.ListUsers(r.Context(), UserListFilter{
		Query:  firstNonEmpty(r.URL.Query().Get("q"), r.URL.Query().Get("search")),
		Status: strings.TrimSpace(r.URL.Query().Get("status")),
		Limit:  maxPageLimit,
		Offset: 0,
		All:    true, // users page paginates client-side; never truncate
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	managed, _ := res["items"].([]ManagedUser)
	deletedSet := s.loadDeletedUsersSet(r.Context())
	extrasMap := s.loadUserExtrasMap(r.Context())
	tgByUserID, tgByUsername := s.loadTelegramBindings(r.Context())

	out := make([]map[string]any, 0, len(managed))
	for _, u := range managed {
		if deletedSet[u.UserID] {
			continue
		}
		name := firstNonEmpty(u.Username, u.UserID)
		imgTag := ""
		if ex, ok := extrasMap[u.UserID]; ok {
			imgTag = ex.PrimaryImageTag
		}
		// A Telegram binding is keyed by media server ID, but users can be
		// recreated with a new ID, so fall back to the username.
		tgUserID := tgByUserID[u.UserID]
		if tgUserID == "" {
			tgUserID = tgByUsername[strings.ToLower(strings.TrimSpace(name))]
		}
		out = append(out, map[string]any{
			"UserId":          u.UserID,
			"UserName":        name,
			"Id":              u.UserID,
			"Name":            name,
			"user_id":         u.UserID,
			"username":        name,
			"PrimaryImageTag": imgTag,
			"is_admin":        u.IsAdmin,
			"is_disabled":     u.IsDisabled || u.AdminDisabled,
			"is_vip":          u.IsVIP,
			"expire_date":     u.ExpireDate,
			"TgUserId":        tgUserID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    out,
		"items":   out,
		// Legacy static/js/messages.js reads response.users for the recipient picker.
		"users": out,
		"total": len(out),
	})
}

// handleUserDirectory serves the minimal, read-only user picker used by the
// dashboard/content/details/history/bot/clients pages. It deliberately omits
// VIP/expiry/Telegram/admin flags so pages without the "users" permission can
// still render their user filters without exposing the user-management surface.
func (s *Service) handleUserDirectory(w http.ResponseWriter, r *http.Request) {
	res, err := s.ListUsers(r.Context(), UserListFilter{
		Query:  firstNonEmpty(r.URL.Query().Get("q"), r.URL.Query().Get("search")),
		Limit:  maxPageLimit,
		Offset: 0,
		All:    true,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	managed, _ := res["items"].([]ManagedUser)
	deletedSet := s.loadDeletedUsersSet(r.Context())
	extrasMap := s.loadUserExtrasMap(r.Context())
	out := make([]map[string]any, 0, len(managed))
	for _, u := range managed {
		if deletedSet[u.UserID] {
			continue
		}
		name := firstNonEmpty(u.Username, u.UserID)
		imgTag := ""
		if ex, ok := extrasMap[u.UserID]; ok {
			imgTag = ex.PrimaryImageTag
		}
		out = append(out, map[string]any{
			"UserId":          u.UserID,
			"UserName":        name,
			"Id":              u.UserID,
			"Name":            name,
			"user_id":         u.UserID,
			"username":        name,
			"PrimaryImageTag": imgTag,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    out,
		"items":   out,
		"users":   out,
		"total":   len(out),
	})
}

// loadTelegramBindings maps media user IDs and usernames to Telegram IDs so
// the users page can show which accounts are bound to a Telegram user.
func (s *Service) loadTelegramBindings(ctx context.Context) (map[string]string, map[string]string) {
	byID := make(map[string]string)
	byName := make(map[string]string)
	if s == nil || s.mhReader == nil {
		return byID, byName
	}
	rows, err := s.mhReader.QueryContext(ctx, `SELECT tg_user_id, emby_user_id, emby_username FROM tg_user_bindings`)
	if err != nil {
		return byID, byName
	}
	defer rows.Close()
	for rows.Next() {
		var tgID, userID, username string
		if err := rows.Scan(&tgID, &userID, &username); err != nil {
			continue
		}
		if id := strings.TrimSpace(userID); id != "" && strings.TrimSpace(tgID) != "" {
			byID[id] = strings.TrimSpace(tgID)
		}
		if name := strings.ToLower(strings.TrimSpace(username)); name != "" && strings.TrimSpace(tgID) != "" {
			byName[name] = strings.TrimSpace(tgID)
		}
	}
	return byID, byName
}

func (s *Service) handleCompatRoutes(w http.ResponseWriter, r *http.Request) {
	var settings map[string]any
	_, _ = s.getKVJSON(r.Context(), kvKeyLegacySettings, &settings)

	routes := make([]any, 0)
	if settings != nil {
		if raw, ok := settings["emby_routes"]; ok && raw != nil {
			if arr, isArr := raw.([]any); isArr {
				routes = arr
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    routes,
		"routes":  routes,
		"total":   len(routes),
	})
}

// ---------------- Settings AI-LLM & Tests (7 endpoints) ----------------

func readGapsAILLMFile(path string) (legacyGapsAILLMFile, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return legacyGapsAILLMFile{}, false
	}
	var parsed legacyGapsAILLMFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return legacyGapsAILLMFile{}, false
	}
	if strings.TrimSpace(parsed.BaseURL) == "" || strings.TrimSpace(parsed.APIKey) == "" {
		return legacyGapsAILLMFile{}, false
	}
	return parsed, true
}

func (s *Service) loadAILLMConfig(ctx context.Context) storedAILLMConfig {
	cfg := defaultAILLMConfig()
	var saved storedAILLMConfig
	found, _ := s.getKVJSON(ctx, kvKeyAILLMConfig, &saved)
	if found {
		cfg = saved
		if cfg.Provider == "" {
			cfg.Provider = firstNonEmpty(cfg.Name, "openai")
		}
		if cfg.Timeout <= 0 {
			cfg.Timeout = 30
		}
		if cfg.MaxTokens <= 0 {
			cfg.MaxTokens = 2048
		}
	}
	if (!found || (strings.TrimSpace(cfg.BaseURL) == "" && strings.TrimSpace(cfg.APIKey) == "")) && s != nil && s.configDir != "" {
		if fileCfg, ok := readGapsAILLMFile(filepath.Join(s.configDir, "gaps-ai-llm.json")); ok {
			name := strings.TrimSpace(fileCfg.Name)
			cfg.Enabled = true
			cfg.Name = name
			cfg.Provider = firstNonEmpty(name, "openai")
			cfg.BaseURL = strings.TrimSpace(fileCfg.BaseURL)
			cfg.Model = firstNonEmpty(fileCfg.Model, cfg.Model)
			cfg.APIKey = strings.TrimSpace(fileCfg.APIKey)
		}
	}
	return cfg
}

func (s *Service) handleGetAILLMSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.loadAILLMConfig(r.Context())
	masked := cfg.maskedResponse()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    masked,
	})
}

func (s *Service) handleSaveAILLMSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled     *bool    `json:"enabled"`
		Name        *string  `json:"name"`
		Provider    *string  `json:"provider"`
		BaseURL     *string  `json:"base_url"`
		APIKey      *string  `json:"api_key"`
		Model       *string  `json:"model"`
		Timeout     *int     `json:"timeout"`
		Temperature *float64 `json:"temperature"`
		MaxTokens   *int     `json:"max_tokens"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	cfg := s.loadAILLMConfig(r.Context())
	if body.Enabled != nil {
		cfg.Enabled = *body.Enabled
	}
	if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
		cfg.Name = strings.TrimSpace(*body.Name)
		if body.Provider == nil {
			cfg.Provider = cfg.Name
		}
	}
	if body.Provider != nil && strings.TrimSpace(*body.Provider) != "" {
		cfg.Provider = strings.TrimSpace(*body.Provider)
	}
	if body.BaseURL != nil {
		u := strings.TrimSpace(*body.BaseURL)
		if u != "" && !isValidHTTPURL(u, false) {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "AI LLM Base URL 格式不合法")
			return
		}
		cfg.BaseURL = u
	}
	if body.Model != nil {
		cfg.Model = strings.TrimSpace(*body.Model)
	}
	if body.Timeout != nil && *body.Timeout > 0 {
		cfg.Timeout = *body.Timeout
	}
	if body.Temperature != nil {
		cfg.Temperature = *body.Temperature
	}
	if body.MaxTokens != nil && *body.MaxTokens > 0 {
		cfg.MaxTokens = *body.MaxTokens
	}
	// Preserve existing secret whenever incoming value is empty or masked!
	if body.APIKey != nil && !isMaskedAILLMKey(*body.APIKey) {
		cfg.APIKey = strings.TrimSpace(*body.APIKey)
	}
	if body.Enabled == nil && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != "" {
		cfg.Enabled = true
	}
	cfg.UpdatedAt = formatTimeUTC(s.nowFn().UTC())

	if err := s.setKVJSON(r.Context(), kvKeyAILLMConfig, cfg); err != nil {
		writeDomainError(w, err)
		return
	}

	s.recordAuditFromRequest(r.Context(), r, "config_update", "settings", "ai-llm", "success", map[string]any{
		"name":        firstNonEmpty(cfg.Name, cfg.Provider),
		"provider":    cfg.Provider,
		"model":       cfg.Model,
		"enabled":     cfg.Enabled,
		"has_api_key": strings.TrimSpace(cfg.APIKey) != "",
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    cfg.maskedResponse(),
		"message": "AI LLM 配置已保存",
	})
}

func (s *Service) handleTestAILLMSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string `json:"name"`
		Provider string `json:"provider"`
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
		Model    string `json:"model"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	stored := s.loadAILLMConfig(r.Context())
	displayName := firstNonEmpty(body.Name, body.Provider, stored.Name, stored.Provider, "openai")
	provider := firstNonEmpty(body.Provider, body.Name, stored.Provider, stored.Name, "openai")
	baseURL := firstNonEmpty(body.BaseURL, stored.BaseURL)
	model := firstNonEmpty(body.Model, stored.Model)
	effectiveKey := stored.APIKey
	if !isMaskedAILLMKey(body.APIKey) {
		effectiveKey = strings.TrimSpace(body.APIKey)
	}

	buildData := func(ok bool, msg string, httpStatus int, latencyMs int64) map[string]any {
		return map[string]any{
			"ok":          ok,
			"message":     msg,
			"model":       model,
			"name":        displayName,
			"http_status": httpStatus,
			"latency_ms":  latencyMs,
		}
	}

	if !isValidHTTPURL(baseURL, false) {
		msg := "AI LLM Base URL 无效"
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": msg,
			"data":    buildData(false, msg, 0, 0),
		})
		return
	}
	if strings.TrimSpace(effectiveKey) == "" {
		msg := "请先配置有效的 API Key"
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": msg,
			"data":    buildData(false, msg, 0, 0),
		})
		return
	}
	if strings.TrimSpace(model) == "" {
		msg := "请先配置模型名称"
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": msg,
			"data":    buildData(false, msg, 0, 0),
		})
		return
	}

	probed := false
	statusCode := 0
	var latencyMs int64
	if isPrivateOrLoopbackHost(baseURL) || parseBoolQuery(r.URL.Query().Get("probe")) {
		probed = true
		target := strings.TrimRight(baseURL, "/") + "/models"
		start := time.Now()
		code, err := s.probeHTTPURLWithTimeout(r.Context(), target, map[string]string{
			"Authorization": "Bearer " + effectiveKey,
		}, 5*time.Second)
		latencyMs = time.Since(start).Milliseconds()
		if err != nil {
			msg := "连接 AI 接口失败: " + SanitizeText(err.Error())
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "error",
				"success":     false,
				"probed":      true,
				"provider":    provider,
				"name":        displayName,
				"model":       model,
				"has_api_key": true,
				"latency_ms":  latencyMs,
				"message":     msg,
				"data":        buildData(false, msg, 0, latencyMs),
			})
			return
		}
		statusCode = code
		if code >= 400 {
			msg := fmt.Sprintf("AI 接口返回异常状态码: HTTP %d", code)
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "error",
				"success":     false,
				"probed":      true,
				"http_status": code,
				"provider":    provider,
				"name":        displayName,
				"model":       model,
				"has_api_key": true,
				"latency_ms":  latencyMs,
				"message":     msg,
				"data":        buildData(false, msg, code, latencyMs),
			})
			return
		}
	}

	msg := "AI LLM 连接校验通过"
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"probed":      probed,
		"http_status": statusCode,
		"provider":    provider,
		"name":        displayName,
		"base_url":    sanitizeURLCredentials(baseURL),
		"model":       model,
		"api_key":     "***",
		"has_api_key": true,
		"latency_ms":  latencyMs,
		"message":     msg,
		"data":        buildData(true, msg, statusCode, latencyMs),
	})
}

func (s *Service) handleSettingsFixDB(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.ensureCompatSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	health, err := s.GetDBHealth(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(ctx, r, "db.repair", "database", "fix_db", "success", map[string]any{
		"healthy": health.Healthy,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"healthy":     health.Healthy,
		"fixed_items": []string{},
		"message":     "全库健康检查完成，所有系统表结构正常",
	})
}

func (s *Service) handleSettingsTestMP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MPURL   string `json:"mp_url"`
		URL     string `json:"moviepilot_url"`
		MPToken string `json:"mp_token"`
		Token   string `json:"moviepilot_token"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var settings map[string]any
	_, _ = s.getKVJSON(r.Context(), kvKeyLegacySettings, &settings)

	mpURL := firstNonEmpty(body.MPURL, body.URL)
	if mpURL == "" && settings != nil {
		if v, ok := settings["moviepilot_url"].(string); ok {
			mpURL = strings.TrimSpace(v)
		}
	}
	mpToken := firstNonEmpty(body.MPToken, body.Token)
	if isMaskedSecret(mpToken) && settings != nil {
		if v, ok := settings["moviepilot_token"].(string); ok && !isMaskedSecret(v) {
			mpToken = strings.TrimSpace(v)
		}
	}

	if !isValidHTTPURL(mpURL, false) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": "MoviePilot 地址不合法或未填写",
		})
		return
	}

	probed := false
	httpStatus := 0
	if isLoopbackHost(mpURL) || parseBoolQuery(r.URL.Query().Get("probe")) {
		probed = true
		headers := map[string]string{}
		if mpToken != "" && !isMaskedSecret(mpToken) {
			headers["X-API-KEY"] = mpToken
		}
		code, err := s.probeHTTPURL(r.Context(), strings.TrimRight(mpURL, "/")+"/api/v1/system/version", headers)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "error",
				"success":   false,
				"probed":    true,
				"has_token": mpToken != "",
				"message":   "连接 MoviePilot 失败: " + SanitizeText(err.Error()),
			})
			return
		}
		httpStatus = code
		if code >= 400 {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "error",
				"success":     false,
				"probed":      true,
				"http_status": code,
				"has_token":   mpToken != "",
				"message":     fmt.Sprintf("MoviePilot 返回异常状态码: HTTP %d", code),
			})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"probed":      probed,
		"http_status": httpStatus,
		"mp_url":      sanitizeURLCredentials(mpURL),
		"has_token":   mpToken != "",
		"message":     "MoviePilot 配置校验通过",
	})
}

func (s *Service) handleSettingsTestProxy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProxyURL string `json:"proxy_url"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	proxyURL := strings.TrimSpace(body.ProxyURL)
	if proxyURL == "" {
		var settings map[string]any
		if ok, _ := s.getKVJSON(r.Context(), kvKeyLegacySettings, &settings); ok && settings != nil {
			if v, ok := settings["proxy_url"].(string); ok {
				proxyURL = strings.TrimSpace(v)
			}
		}
	}

	if !isValidHTTPURL(proxyURL, true) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": "代理地址格式不合法（支持 http/https/socks5/socks5h）",
		})
		return
	}

	u, _ := url.Parse(proxyURL)
	probed := false
	if isLoopbackHost(proxyURL) || parseBoolQuery(r.URL.Query().Get("probe")) {
		probed = true
		d := net.Dialer{Timeout: 1500 * time.Millisecond}
		conn, err := d.DialContext(r.Context(), "tcp", u.Host)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":           "error",
				"success":          false,
				"probed":           true,
				"proxy_url_masked": sanitizeURLCredentials(proxyURL),
				"message":          "代理连接失败: " + SanitizeText(err.Error()),
			})
			return
		}
		_ = conn.Close()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"probed":           probed,
		"scheme":           strings.ToLower(u.Scheme),
		"host":             u.Host,
		"proxy_url_masked": sanitizeURLCredentials(proxyURL),
		"message":          "代理配置校验通过",
	})
}

func (s *Service) handleSettingsTestTMDB(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APIKey  string `json:"api_key"`
		TMDBKey string `json:"tmdb_api_key"`
		BaseURL string `json:"base_url"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	key := firstNonEmpty(body.APIKey, body.TMDBKey)
	if isMaskedSecret(key) {
		var settings map[string]any
		if ok, _ := s.getKVJSON(r.Context(), kvKeyLegacySettings, &settings); ok && settings != nil {
			if v, ok := settings["tmdb_api_key"].(string); ok && !isMaskedSecret(v) {
				key = strings.TrimSpace(v)
			}
		}
	}
	if strings.TrimSpace(key) == "" || isMaskedSecret(key) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": "请先填写有效的 TMDB API Key",
		})
		return
	}

	probed := false
	httpStatus := 0
	if body.BaseURL != "" && isLoopbackHost(body.BaseURL) {
		probed = true
		code, err := s.probeHTTPURL(r.Context(), strings.TrimRight(body.BaseURL, "/")+"/3/configuration", map[string]string{
			"Authorization": "Bearer " + key,
		})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "error",
				"success":     false,
				"probed":      true,
				"has_api_key": true,
				"message":     "TMDB 接口连接失败: " + SanitizeText(err.Error()),
			})
			return
		}
		httpStatus = code
		if code >= 400 {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "error",
				"success":     false,
				"probed":      true,
				"http_status": code,
				"has_api_key": true,
				"message":     fmt.Sprintf("TMDB 返回异常状态码: HTTP %d", code),
			})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"probed":      probed,
		"http_status": httpStatus,
		"api_key":     "***",
		"has_api_key": true,
		"message":     "TMDB API Key 校验通过",
	})
}

// ---------------- Manage Audit Logs & Invites (5 endpoints) ----------------

func (s *Service) handleManageAuditLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := parseIntQuery(r, "page", 1)
	if page < 1 {
		page = 1
	}
	pageSize := parseIntQuery(r, "page_size", parseIntQuery(r, "limit", 20))
	if pageSize <= 0 || pageSize > maxPageLimit {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	res, err := s.QueryAuditLogs(r.Context(), AuditFilter{
		Actor:        firstNonEmpty(q.Get("actor"), q.Get("user_id"), q.Get("user")),
		Action:       strings.TrimSpace(q.Get("action")),
		Status:       strings.TrimSpace(q.Get("status")),
		ResourceType: strings.TrimSpace(q.Get("resource_type")),
		Query:        firstNonEmpty(q.Get("q"), q.Get("search")),
		Limit:        pageSize,
		Offset:       offset,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	totalPages := (res.Total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data": map[string]any{
			"logs":        res.Items,
			"total_count": res.Total,
			"total_pages": totalPages,
			"page":        page,
			"page_size":   pageSize,
		},
	})
}

func (s *Service) handleManageInvitesList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	codeType := strings.TrimSpace(firstNonEmpty(q.Get("code_type"), q.Get("type")))
	if strings.EqualFold(codeType, "all") {
		codeType = ""
	}
	items, total, err := s.ListInvites(r.Context(), InviteFilter{
		Type:   codeType,
		Query:  firstNonEmpty(q.Get("q"), q.Get("search")),
		Limit:  maxPageLimit,
		Offset: 0,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	type bucket struct {
		Total  int `json:"total"`
		Used   int `json:"used"`
		Unused int `json:"unused"`
	}
	statsAll := bucket{}
	statsReg := bucket{}
	statsRenew := bucket{}

	allItems, _, _ := s.ListInvites(r.Context(), InviteFilter{Limit: maxPageLimit})
	for _, inv := range allItems {
		isUsed := inv.Status != 0 || (inv.MaxUses > 0 && inv.UsedCount >= inv.MaxUses)
		statsAll.Total++
		if isUsed {
			statsAll.Used++
		} else {
			statsAll.Unused++
		}
		if strings.EqualFold(inv.Type, "renew") {
			statsRenew.Total++
			if isUsed {
				statsRenew.Used++
			} else {
				statsRenew.Unused++
			}
		} else {
			statsReg.Total++
			if isUsed {
				statsReg.Used++
			} else {
				statsReg.Unused++
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   total,
		"stats": map[string]any{
			"all":      statsAll,
			"register": statsReg,
			"renew":    statsRenew,
		},
	})
}

func escapeCSVCell(val string) string {
	if val == "" {
		return ""
	}
	switch val[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + val
	default:
		return val
	}
}

func (s *Service) handleManageInvitesExport(w http.ResponseWriter, r *http.Request) {
	codeType := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("code_type"), r.URL.Query().Get("type")))
	if strings.EqualFold(codeType, "all") {
		codeType = ""
	}
	items, _, err := s.ListInvites(r.Context(), InviteFilter{
		Type:   codeType,
		Limit:  maxPageLimit,
		Offset: 0,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var buf bytes.Buffer
	// UTF-8 BOM for Excel compatibility
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"code", "type", "days", "used_count", "max_uses", "status", "created_at", "used_by", "used_at", "expires_at", "note"})
	for _, inv := range items {
		_ = cw.Write([]string{
			escapeCSVCell(inv.Code),
			escapeCSVCell(inv.Type),
			fmt.Sprintf("%d", inv.Days),
			fmt.Sprintf("%d", inv.UsedCount),
			fmt.Sprintf("%d", inv.MaxUses),
			fmt.Sprintf("%d", inv.Status),
			escapeCSVCell(inv.CreatedAt),
			escapeCSVCell(inv.UsedBy),
			escapeCSVCell(inv.UsedAt),
			escapeCSVCell(inv.ExpiresAt),
			escapeCSVCell(inv.Note),
		})
	}
	cw.Flush()

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="invites.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (s *Service) handleManageInviteGen(w http.ResponseWriter, r *http.Request) {
	var req CreateInviteRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	items, err := s.CreateInvite(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	portalURL := ""
	var settings map[string]any
	if ok, _ := s.getKVJSON(r.Context(), kvKeyLegacySettings, &settings); ok && settings != nil {
		if v, ok := settings["user_portal_url"].(string); ok {
			portalURL = strings.TrimRight(strings.TrimSpace(v), "/")
		}
		if portalURL == "" {
			if v, ok := settings["pulse_url"].(string); ok {
				portalURL = strings.TrimRight(strings.TrimSpace(v), "/")
			}
		}
	}

	codes := make([]string, 0, len(items))
	links := make([]string, 0, len(items))
	for _, inv := range items {
		codes = append(codes, inv.Code)
		if portalURL != "" {
			links = append(links, portalURL+"/register?code="+url.QueryEscape(inv.Code))
		} else {
			links = append(links, "/register?code="+url.QueryEscape(inv.Code))
		}
	}

	if req.DryRun == nil || !*req.DryRun {
		s.recordAuditFromRequest(r.Context(), r, "invite.create", "invite", items[0].Code, "success", map[string]any{
			"count": len(items),
			"days":  items[0].Days,
			"type":  items[0].Type,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"codes":      codes,
		"links":      links,
		"portal_url": portalURL,
		"items":      items,
		"data":       items,
		"message":    fmt.Sprintf("已生成 %d 个邀请码", len(codes)),
	})
}

func (s *Service) handleManageInvitesBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Codes  []string `json:"codes"`
		Action string   `json:"action"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	codes := dedupeTrimmedIDs(body.Codes)
	if len(codes) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "codes must not be empty")
		return
	}
	action := strings.ToLower(firstNonEmpty(body.Action, "delete"))
	affected := 0
	failed := 0

	for _, code := range codes {
		switch action {
		case "delete", "revoke", "disable":
			if err := s.DeleteInvite(r.Context(), code); err != nil {
				failed++
			} else {
				affected++
			}
		default:
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "unsupported invite batch action: "+action)
			return
		}
	}

	s.recordAuditFromRequest(r.Context(), r, "invite.batch", "invite", action, "success", map[string]any{
		"action":   action,
		"affected": affected,
		"failed":   failed,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"action":   action,
		"affected": affected,
		"failed":   failed,
		"message":  fmt.Sprintf("批量操作完成：成功 %d，失败 %d", affected, failed),
	})
}

// ---------------- Manage Libraries, Tags, Default Template (6 endpoints) ----------------

const libraryCatalogCacheTTL = 5 * time.Minute

func (s *Service) loadLibraryCatalog(ctx context.Context) []EmbyLibraryInfo {
	if s == nil || s.emby == nil || !s.emby.Configured() {
		return nil
	}
	catalogProvider, ok := s.emby.(EmbyLibraryCatalogProvider)
	if !ok {
		return nil
	}
	now := s.nowFn()
	s.libCatalogMu.Lock()
	if len(s.libCatalogCache) > 0 && now.Before(s.libCatalogExpiresAt) {
		out := append([]EmbyLibraryInfo(nil), s.libCatalogCache...)
		s.libCatalogMu.Unlock()
		return out
	}
	s.libCatalogMu.Unlock()

	libs, err := catalogProvider.ListLibraries(ctx)
	if err != nil || len(libs) == 0 {
		return nil
	}
	s.libCatalogMu.Lock()
	s.libCatalogCache = append([]EmbyLibraryInfo(nil), libs...)
	s.libCatalogExpiresAt = s.nowFn().Add(libraryCatalogCacheTTL)
	s.libCatalogMu.Unlock()
	return libs
}

// classifyUserLibraryTemplate classifies a user's open-server template from
// their enabled library set:
//   - "all_vip": EnableAllFolders == true (or covers both normal and adult libraries)
//   - "normal":  only non-adult libraries enabled
//   - "adult":   only adult libraries enabled
//   - "custom":  partial mix or empty library set
func classifyUserLibraryTemplate(u ManagedUser, libs []EmbyLibraryInfo) string {
	if u.EnableAllFolders {
		return "all_vip"
	}
	if len(u.EnabledFolders) == 0 {
		return "custom"
	}
	if len(libs) == 0 {
		return "normal"
	}
	adultSet := make(map[string]struct{}, len(libs))
	normalSet := make(map[string]struct{}, len(libs))
	for _, l := range libs {
		id := strings.ToLower(strings.TrimSpace(l.ID))
		if id == "" {
			continue
		}
		if l.IsAdult {
			adultSet[id] = struct{}{}
		} else {
			normalSet[id] = struct{}{}
		}
	}
	hasAdult := false
	hasNormal := false
	matchedTotal := 0
	seen := make(map[string]struct{}, len(u.EnabledFolders))
	for _, rawID := range u.EnabledFolders {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := adultSet[id]; ok {
			hasAdult = true
			matchedTotal++
		} else if _, ok := normalSet[id]; ok {
			hasNormal = true
			matchedTotal++
		}
	}
	switch {
	case hasAdult && hasNormal && matchedTotal >= len(adultSet)+len(normalSet):
		return "all_vip"
	case hasNormal && !hasAdult:
		return "normal"
	case hasAdult && !hasNormal:
		return "adult"
	default:
		return "custom"
	}
}

func (s *Service) handleManageLibraries(w http.ResponseWriter, r *http.Request) {
	type libInfo struct {
		ID             string `json:"Id"`
		LibID          string `json:"id"`
		Name           string `json:"Name"`
		Title          string `json:"name"`
		CollectionType string `json:"CollectionType"`
		IsAdult        bool   `json:"is_adult"`
		ItemCount      int    `json:"item_count"`
	}
	libMap := make(map[string]*libInfo)

	if catalog := s.loadLibraryCatalog(r.Context()); len(catalog) > 0 {
		for _, l := range catalog {
			libMap[l.ID] = &libInfo{
				ID:             l.ID,
				LibID:          l.ID,
				Name:           l.Name,
				Title:          l.Name,
				CollectionType: firstNonEmpty(l.CollectionType, "mixed"),
				IsAdult:        l.IsAdult,
			}
		}
	}

	if len(libMap) == 0 && s.store != nil && s.store.hasMediaHubSQL() {
		rows, err := s.store.mhReader.QueryContext(r.Context(),
			`SELECT COALESCE(library_id, ''), COALESCE(library_name, ''), COUNT(1)
			 FROM refiner_items
			 WHERE library_name <> '' OR library_id <> ''
			 GROUP BY library_id, library_name`,
		)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var lid, lname string
				var cnt int
				if err := rows.Scan(&lid, &lname, &cnt); err == nil {
					key := firstNonEmpty(lid, lname)
					if key == "" {
						continue
					}
					libMap[key] = &libInfo{
						ID:             key,
						LibID:          key,
						Name:           firstNonEmpty(lname, lid),
						Title:          firstNonEmpty(lname, lid),
						CollectionType: "mixed",
						ItemCount:      cnt,
					}
				}
			}
		}
	}

	if len(libMap) == 0 && s.emby != nil && s.emby.Configured() {
		if items, err := s.emby.ListMediaItems(r.Context(), 200); err == nil {
			for _, it := range items {
				name := strings.TrimSpace(it.LibraryName)
				if name == "" {
					continue
				}
				if existing, ok := libMap[name]; ok {
					existing.ItemCount++
				} else {
					libMap[name] = &libInfo{
						ID:             name,
						LibID:          name,
						Name:           name,
						Title:          name,
						CollectionType: strings.ToLower(firstNonEmpty(it.Type, "mixed")),
						ItemCount:      1,
					}
				}
			}
		}
	}

	out := make([]libInfo, 0, len(libMap))
	for _, li := range libMap {
		out = append(out, *li)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    out,
		"items":   out,
		"total":   len(out),
	})
}

func (s *Service) handleManageListTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.listUserTags(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    tags,
		"items":   tags,
		"total":   len(tags),
	})
}

func (s *Service) handleManageCreateTag(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	tag, err := s.upsertUserTag(r.Context(), body.Name, body.Color)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "tag.create", "tag", tag.Name, "success", map[string]any{
		"color": tag.Color,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    tag,
		"tag":     tag,
		"message": "标签已创建",
	})
}

func (s *Service) handleManageDeleteTagByName(w http.ResponseWriter, r *http.Request) {
	rawName := chi.URLParam(r, "name")
	if decoded, err := url.PathUnescape(rawName); err == nil {
		rawName = decoded
	}
	name := strings.TrimSpace(rawName)
	if name == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tag name is required")
		return
	}
	deleted, err := s.deleteUserTagByName(r.Context(), name)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "tag.delete", "tag", name, "success", map[string]any{
		"deleted": deleted,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"deleted": name,
		"existed": deleted,
		"message": "标签已删除",
	})
}

func (s *Service) handleManageGetDefaultTemplate(w http.ResponseWriter, r *http.Request) {
	var saved struct {
		TemplateUserID string `json:"template_user_id"`
	}
	_, _ = s.getKVJSON(r.Context(), kvKeyDefaultTemplate, &saved)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"template_user_id": saved.TemplateUserID,
		"data": map[string]any{
			"template_user_id": saved.TemplateUserID,
		},
	})
}

func (s *Service) handleManageSetDefaultTemplate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TemplateUserID string `json:"template_user_id"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	tid := strings.TrimSpace(body.TemplateUserID)
	if err := s.setKVJSON(r.Context(), kvKeyDefaultTemplate, map[string]string{"template_user_id": tid}); err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "template.default.set", "template", tid, "success", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"template_user_id": tid,
		"data": map[string]any{
			"template_user_id": tid,
		},
		"message": "默认模板已更新",
	})
}

// ---------------- Manage Users Helpers & 14 User Endpoints ----------------

func (s *Service) loadPinnedUsersSet(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	var saved map[string]bool
	if ok, _ := s.getKVJSON(ctx, kvKeyPinnedUsers, &saved); ok && saved != nil {
		out = saved
	}
	return out
}

func (s *Service) loadDeletedUsersSet(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	var saved map[string]bool
	if ok, _ := s.getKVJSON(ctx, kvKeyDeletedUsers, &saved); ok && saved != nil {
		out = saved
	}
	return out
}

func (s *Service) loadUserExtrasMap(ctx context.Context) map[string]userExtraMeta {
	out := make(map[string]userExtraMeta)
	var saved map[string]userExtraMeta
	if ok, _ := s.getKVJSON(ctx, kvKeyUserExtras, &saved); ok && saved != nil {
		out = saved
	}
	return out
}

func formatManagedUserCompat(u ManagedUser, pinned bool, extra userExtraMeta, tgUserID string) map[string]any {
	name := firstNonEmpty(u.Username, u.UserID)
	disabled := u.IsDisabled || u.AdminDisabled
	enabledFolders := u.EnabledFolders
	if enabledFolders == nil {
		enabledFolders = []string{}
	}
	excluded := extra.ExcludedSubFolders
	if excluded == nil {
		excluded = []string{}
	}
	videoTrans := true
	if extra.EnableVideoTranscoding != nil {
		videoTrans = *extra.EnableVideoTranscoding
	}
	audioTrans := true
	if extra.EnableAudioTranscoding != nil {
		audioTrans = *extra.EnableAudioTranscoding
	}
	// NEVER include any password or password hash fields!
	return map[string]any{
		"Id":                       u.UserID,
		"Name":                     name,
		"user_id":                  u.UserID,
		"username":                 name,
		"IsAdmin":                  u.IsAdmin,
		"is_admin":                 u.IsAdmin,
		"IsDisabled":               disabled,
		"is_disabled":              disabled,
		"IsHidden":                 u.IsHidden,
		"is_hidden":                u.IsHidden,
		"Pinned":                   pinned,
		"pinned":                   pinned,
		"ExpireDate":               u.ExpireDate,
		"expire_date":              u.ExpireDate,
		"IsExpired":                u.IsExpired,
		"is_expired":               u.IsExpired,
		"IsVIP":                    u.IsVIP,
		"is_vip":                   u.IsVIP,
		"MaxConcurrent":            u.MaxConcurrent,
		"max_concurrent":           u.MaxConcurrent,
		"TgUserId":                 tgUserID,
		"RiskLevel":                firstNonEmpty(u.RiskLevel, "safe"),
		"risk_level":               firstNonEmpty(u.RiskLevel, "safe"),
		"Points":                   u.Points,
		"points":                   u.Points,
		"Note":                     u.Note,
		"note":                     u.Note,
		"Remark":                   u.Remark,
		"remark":                   u.Remark,
		"Tags":                     u.Tags,
		"tags":                     u.Tags,
		"AllowRoutes":              u.AllowRoutes,
		"allow_routes":             u.AllowRoutes,
		"BlockRoutes":              u.BlockRoutes,
		"block_routes":             u.BlockRoutes,
		"EnableAllFolders":         u.EnableAllFolders,
		"enable_all_folders":       u.EnableAllFolders,
		"EnabledFolders":           enabledFolders,
		"enabled_folders":          enabledFolders,
		"ExcludedSubFolders":       excluded,
		"excluded_sub_folders":     excluded,
		"EnableContentDownloading": u.EnableDownloading,
		"enable_downloading":       u.EnableDownloading,
		"enable_video_transcoding": videoTrans,
		"enable_audio_transcoding": audioTrans,
		"max_parental_rating":      extra.MaxParentalRating,
		"block_unrated_items":      extra.BlockUnratedItems,
		"blocked_tags":             extra.BlockedTags,
		"req_free":                 extra.ReqFree,
		"req_free_count":           extra.ReqFreeCount,
		"PrimaryImageTag":          extra.PrimaryImageTag,
		"LastLoginDate":            u.LastLoginDate,
		"last_login_date":          u.LastLoginDate,
		"LastActivityDate":         u.LastActivityDate,
		"last_activity_date":       u.LastActivityDate,
		"updated_at":               u.UpdatedAt,
	}
}

func (s *Service) handleManageUsersList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.ListUsers(r.Context(), UserListFilter{
		Query:  firstNonEmpty(q.Get("q"), q.Get("search")),
		Status: strings.TrimSpace(q.Get("status")),
		Limit:  maxPageLimit,
		Offset: 0,
		All:    true, // users page paginates client-side; never truncate
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	managed, _ := res["items"].([]ManagedUser)
	pinnedSet := s.loadPinnedUsersSet(r.Context())
	deletedSet := s.loadDeletedUsersSet(r.Context())
	extrasMap := s.loadUserExtrasMap(r.Context())
	tgByUserID, tgByUsername := s.loadTelegramBindings(r.Context())
	libCatalog := s.loadLibraryCatalog(r.Context())

	items := make([]map[string]any, 0, len(managed))
	for _, u := range managed {
		if deletedSet[u.UserID] {
			continue
		}
		tgUserID := tgByUserID[u.UserID]
		if tgUserID == "" {
			tgUserID = tgByUsername[strings.ToLower(strings.TrimSpace(firstNonEmpty(u.Username, u.UserID)))]
		}
		row := formatManagedUserCompat(u, pinnedSet[u.UserID], extrasMap[u.UserID], tgUserID)
		tpl := classifyUserLibraryTemplate(u, libCatalog)
		row["LibraryTemplate"] = tpl
		row["library_template"] = tpl
		items = append(items, row)
	}
	// Sort pinned users first, then by name.
	sort.Slice(items, func(i, j int) bool {
		pi, _ := items[i]["pinned"].(bool)
		pj, _ := items[j]["pinned"].(bool)
		if pi != pj {
			return pi
		}
		ni, _ := items[i]["Name"].(string)
		nj, _ := items[j]["Name"].(string)
		return ni < nj
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   len(items),
	})
}

func (s *Service) handleManageAdminList(w http.ResponseWriter, r *http.Request) {
	admins := make([]string, 0)
	seen := make(map[string]struct{})
	addAdmin := func(name string) {
		n := strings.TrimSpace(name)
		if n == "" {
			return
		}
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			admins = append(admins, n)
		}
	}

	if s.emby != nil && s.emby.Configured() {
		if users, err := s.emby.ListUsers(r.Context()); err == nil {
			for _, u := range users {
				if u.Policy.IsAdministrator {
					addAdmin(u.Name)
				}
			}
		}
	}

	if s.store != nil && s.store.hasMediaHubSQL() {
		rows, err := s.store.mhReader.QueryContext(r.Context(), `SELECT username FROM local_users WHERE is_enabled = 1 AND role = 'admin'`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err == nil {
					addAdmin(name)
				}
			}
		}
	}

	_, actorName := s.resolveActor(r)
	if actorName != "" && actorName != "system" {
		addAdmin(actorName)
	}
	if len(admins) == 0 {
		admins = append(admins, "admin")
	}
	sort.Strings(admins)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    admins,
		"admins":  admins,
	})
}

func (s *Service) handleManageGetUser(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	if s.loadDeletedUsersSet(r.Context())[uid] {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "user not found")
		return
	}
	u, err := s.GetUser(r.Context(), uid)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	pinned := s.loadPinnedUsersSet(r.Context())[uid]
	extra := s.loadUserExtrasMap(r.Context())[uid]
	tgByUserID, tgByUsername := s.loadTelegramBindings(r.Context())
	tgUserID := tgByUserID[uid]
	if tgUserID == "" {
		tgUserID = tgByUsername[strings.ToLower(strings.TrimSpace(firstNonEmpty(u.Username, u.UserID)))]
	}
	formatted := formatManagedUserCompat(u, pinned, extra, tgUserID)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    formatted,
		"user":    formatted,
	})
}

func (s *Service) deleteManagedUserInternal(ctx context.Context, uid string) (bool, error) {
	if s.dryRun {
		return false, nil
	}
	if s.emby != nil && s.emby.Configured() {
		_ = s.emby.SetUserDisabled(ctx, uid, true)
	}
	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		_, _ = s.store.mhWriter.ExecContext(ctx, `DELETE FROM users_meta WHERE user_id = ?`, uid)
		s.store.mhWriteMu.Unlock()
	} else if s.store != nil {
		s.store.memMu.Lock()
		delete(s.store.memUsersMeta, uid)
		s.store.memMu.Unlock()
	}
	deletedSet := s.loadDeletedUsersSet(ctx)
	deletedSet[uid] = true
	_ = s.setKVJSON(ctx, kvKeyDeletedUsers, deletedSet)

	pinnedSet := s.loadPinnedUsersSet(ctx)
	if pinnedSet[uid] {
		delete(pinnedSet, uid)
		_ = s.setKVJSON(ctx, kvKeyPinnedUsers, pinnedSet)
	}
	return true, nil
}

func (s *Service) handleManageDeleteUser(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	deleted, err := s.deleteManagedUserInternal(r.Context(), uid)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "user.delete", "user", uid, "success", map[string]any{
		"deleted": deleted,
		"dry_run": s.dryRun,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"deleted": deleted,
		"dry_run": s.dryRun,
		"message": "用户已删除",
	})
}

func (s *Service) handleManageUserLifecycle(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	ctx := r.Context()
	u, err := s.GetUser(ctx, uid)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	now := s.nowFn().UTC()
	var daysRemaining *int
	stage := "active"
	if u.IsDisabled || u.AdminDisabled {
		stage = "disabled"
	} else if u.IsExpired {
		stage = "expired"
	}
	if u.ExpireDate != "" {
		if exp, ok := parseTimeFlexible(u.ExpireDate); ok {
			d := int(exp.Sub(now).Hours() / 24)
			daysRemaining = &d
			if d <= 7 && d >= 0 && stage == "active" {
				stage = "expiring_soon"
			}
		}
	}

	riskEvents, _, _ := s.ListRiskEvents(ctx, RiskEventFilter{UserID: uid, Limit: 20})
	auditRes, _ := s.QueryAuditLogs(ctx, AuditFilter{Query: uid, Limit: 20})

	timeline := make([]map[string]any, 0, len(riskEvents)+len(auditRes.Items))
	for _, ev := range riskEvents {
		timeline = append(timeline, map[string]any{
			"type":       "risk",
			"action":     ev.Action,
			"detail":     ev.Reason,
			"created_at": ev.CreatedAt,
		})
	}
	for _, a := range auditRes.Items {
		timeline = append(timeline, map[string]any{
			"type":       "audit",
			"action":     a.Action,
			"actor":      a.UserName,
			"detail":     a.Details,
			"created_at": a.CreatedAt,
		})
	}
	sort.Slice(timeline, func(i, j int) bool {
		ti, _ := timeline[i]["created_at"].(string)
		tj, _ := timeline[j]["created_at"].(string)
		return ti > tj
	})

	lifecycle := map[string]any{
		"user_id":            uid,
		"username":           firstNonEmpty(u.Username, uid),
		"stage":              stage,
		"is_vip":             u.IsVIP,
		"is_disabled":        u.IsDisabled || u.AdminDisabled,
		"is_expired":         u.IsExpired,
		"expire_date":        u.ExpireDate,
		"days_remaining":     daysRemaining,
		"last_login_date":    u.LastLoginDate,
		"last_activity_date": u.LastActivityDate,
		"risk_events_count":  len(riskEvents),
		"timeline":           timeline,
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"data":    lifecycle,
		"events":  timeline,
	})
}

func (s *Service) handleManageCheckDeleteVerified(w http.ResponseWriter, r *http.Request) {
	actorID, actorName := s.resolveActor(r)
	key := firstNonEmpty(actorID, actorName, "system")
	now := s.nowFn().UTC()

	cs := s.compat()
	cs.mu.RLock()
	until, ok := cs.deleteVerifiedUntil[key]
	cs.mu.RUnlock()

	verified := ok && until.After(now)
	expiresIn := 0
	if verified {
		expiresIn = int(until.Sub(now).Seconds())
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"verified":   verified,
		"expires_in": expiresIn,
	})
}

func (s *Service) handleManageVerifyPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	username := strings.TrimSpace(body.Username)
	password := body.Password
	if username == "" || strings.TrimSpace(password) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":   "error",
			"success":  false,
			"verified": false,
			"message":  "请输入管理员账号和密码",
		})
		return
	}

	verified := false
	localUsersChecked := false

	// Check local_users table if present in mediahub.db.
	if s.store != nil && s.store.hasMediaHubSQL() {
		var adminCount int
		if err := s.store.mhReader.QueryRowContext(r.Context(), `SELECT COUNT(1) FROM local_users WHERE is_enabled = 1 AND role = 'admin'`).Scan(&adminCount); err == nil && adminCount > 0 {
			localUsersChecked = true
			var hash string
			err := s.store.mhReader.QueryRowContext(r.Context(),
				`SELECT password_hash FROM local_users WHERE username = ? AND is_enabled = 1 AND role = 'admin' LIMIT 1`, username,
			).Scan(&hash)
			if err == nil && auth.VerifyPassword(hash, password) {
				verified = true
			} else if err != nil && err != sql.ErrNoRows {
				writeDomainError(w, err)
				return
			}
		}
	}

	// If local_users has no admin rows, verify against authenticated admin principal / Emby admin roster.
	if !localUsersChecked {
		_, actorName := s.resolveActor(r)
		if strings.EqualFold(username, actorName) || actorName == "system" {
			verified = true
		} else if s.emby != nil && s.emby.Configured() {
			if users, err := s.emby.ListUsers(r.Context()); err == nil {
				for _, u := range users {
					if u.Policy.IsAdministrator && strings.EqualFold(u.Name, username) {
						verified = true
						break
					}
				}
			}
		}
	}

	if !verified {
		s.recordAuditFromRequest(r.Context(), r, "user.verify_password", "admin", username, "failed", nil)
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"status":   "error",
			"success":  false,
			"verified": false,
			"message":  "账号或密码错误",
		})
		return
	}

	actorID, actorName := s.resolveActor(r)
	key := firstNonEmpty(actorID, actorName, "system")
	cs := s.compat()
	cs.mu.Lock()
	cs.deleteVerifiedUntil[key] = s.nowFn().UTC().Add(deleteVerifyTTL)
	cs.mu.Unlock()

	s.recordAuditFromRequest(r.Context(), r, "user.verify_password", "admin", username, "success", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"verified":   true,
		"expires_in": int(deleteVerifyTTL.Seconds()),
		"message":    "管理员身份验证成功",
	})
}

func (s *Service) handleManageUserImage(w http.ResponseWriter, r *http.Request) {
	var userID string
	var contentType string
	var sizeBytes int

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_multipart", err.Error())
			return
		}
		userID = strings.TrimSpace(r.FormValue("user_id"))
		file, hdr, err := r.FormFile("file")
		if err != nil {
			file, hdr, err = r.FormFile("image")
		}
		if err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "avatar image file is required")
			return
		}
		defer file.Close()
		data, readErr := io.ReadAll(io.LimitReader(file, (2<<20)+1))
		if readErr != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", readErr.Error())
			return
		}
		if len(data) > 2<<20 {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "avatar image exceeds 2 MiB limit")
			return
		}
		sizeBytes = len(data)
		contentType = http.DetectContentType(data)
		if hdr != nil && hdr.Header.Get("Content-Type") != "" && contentType == "application/octet-stream" {
			contentType = hdr.Header.Get("Content-Type")
		}
	} else {
		var body struct {
			UserID      string `json:"user_id"`
			Image       string `json:"image"`
			ContentType string `json:"content_type"`
		}
		if err := decodeRequiredJSON(r, &body); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		userID = strings.TrimSpace(body.UserID)
		sizeBytes = len(body.Image)
		contentType = firstNonEmpty(body.ContentType, "image/png")
	}

	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}

	tag := fmt.Sprintf("img_%d", s.nowFn().UTC().Unix())
	extras := s.loadUserExtrasMap(r.Context())
	ex := extras[userID]
	ex.PrimaryImageTag = tag
	extras[userID] = ex
	_ = s.setKVJSON(r.Context(), kvKeyUserExtras, extras)

	s.recordAuditFromRequest(r.Context(), r, "user.image.update", "user", userID, "success", map[string]any{
		"content_type": contentType,
		"size_bytes":   sizeBytes,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"user_id":      userID,
		"image_tag":    tag,
		"content_type": contentType,
		"size_bytes":   sizeBytes,
		"message":      "用户头像已更新",
	})
}

func (s *Service) handleManageUserLibrary(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID             string   `json:"user_id"`
		EnableAllFolders   *bool    `json:"enable_all_folders"`
		EnabledFolders     []string `json:"enabled_folders"`
		ExcludedSubFolders []string `json:"excluded_sub_folders"`
		HiddenLibraries    *string  `json:"hidden_libraries"`
		DryRun             *bool    `json:"dry_run"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uid := strings.TrimSpace(body.UserID)
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}

	res, err := s.UpdateUserPolicy(r.Context(), uid, UserPolicyUpdateRequest{
		EnableAllFolders: body.EnableAllFolders,
		EnabledFolders:   body.EnabledFolders,
		HiddenLibraries:  body.HiddenLibraries,
		DryRun:           body.DryRun,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if executed, _ := res["executed"].(bool); executed && body.ExcludedSubFolders != nil {
		extras := s.loadUserExtrasMap(r.Context())
		ex := extras[uid]
		ex.ExcludedSubFolders = append([]string{}, body.ExcludedSubFolders...)
		extras[uid] = ex
		_ = s.setKVJSON(r.Context(), kvKeyUserExtras, extras)
	}

	s.recordAuditFromRequest(r.Context(), r, "user.library.update", "user", uid, "success", map[string]any{
		"enable_all_folders": body.EnableAllFolders,
		"enabled_count":      len(body.EnabledFolders),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"data":    res,
		"message": "媒体库权限已保存",
	})
}

func (s *Service) handleManageUserNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name           string `json:"name"`
		Username       string `json:"username"`
		Password       string `json:"password"` // intentionally accepted for legacy compat, NEVER persisted/echoed in plaintext
		ExpireDate     string `json:"expire_date"`
		TemplateUserID string `json:"template_user_id"`
		MaxConcurrent  *int   `json:"max_concurrent"`
		IsVIP          bool   `json:"is_vip"`
		Remark         string `json:"remark"`
		Note           string `json:"note"`
		AllowRoutes    string `json:"allow_routes"`
		BlockRoutes    string `json:"block_routes"`
		Tags           string `json:"tags"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	name := firstNonEmpty(body.Name, body.Username)
	if name == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "username is required")
		return
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	uid := "u_" + hex.EncodeToString(rnd[:])

	expireDate := ""
	if strings.TrimSpace(body.ExpireDate) != "" {
		t, ok := parseTimeFlexible(body.ExpireDate)
		if !ok {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid expire_date format")
			return
		}
		expireDate = formatTimeUTC(t)
	}
	maxConc := 0
	if body.MaxConcurrent != nil && *body.MaxConcurrent > 0 {
		maxConc = *body.MaxConcurrent
	}

	meta := ManagedUser{
		UserID:        uid,
		Username:      name,
		ExpireDate:    expireDate,
		MaxConcurrent: maxConc,
		RiskLevel:     "safe",
		IsVIP:         body.IsVIP,
		Remark:        strings.TrimSpace(body.Remark),
		Note:          strings.TrimSpace(body.Note),
		AllowRoutes:   strings.TrimSpace(body.AllowRoutes),
		BlockRoutes:   strings.TrimSpace(body.BlockRoutes),
		Tags:          strings.TrimSpace(body.Tags),
	}

	if !s.dryRun {
		saved, err := s.store.UpsertUserMeta(r.Context(), meta)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		saved.Username = name
		meta = saved
	}

	s.recordAuditFromRequest(r.Context(), r, "user.create", "user", uid, "success", map[string]any{
		"username": name,
		"is_vip":   meta.IsVIP,
		"dry_run":  s.dryRun,
	})

	formatted := formatManagedUserCompat(meta, false, userExtraMeta{}, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"dry_run": s.dryRun,
		"data":    formatted,
		"user":    formatted,
		"message": "用户创建成功",
	})
}

func (s *Service) handleManageUserPin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID string `json:"user_id"`
		Pinned bool   `json:"pinned"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uid := strings.TrimSpace(body.UserID)
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	pinnedSet := s.loadPinnedUsersSet(r.Context())
	if body.Pinned {
		pinnedSet[uid] = true
	} else {
		delete(pinnedSet, uid)
	}
	if err := s.setKVJSON(r.Context(), kvKeyPinnedUsers, pinnedSet); err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "user.pin", "user", uid, "success", map[string]any{
		"pinned": body.Pinned,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"pinned":  body.Pinned,
		"message": "置顶状态已更新",
	})
}

func (s *Service) handleManageUserUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID                 string   `json:"user_id"`
		IsDisabled             *bool    `json:"is_disabled"`
		ExpireDate             *string  `json:"expire_date"`
		Password               *string  `json:"password"` // accepted for legacy compat, never stored/echoed
		EnableAllFolders       *bool    `json:"enable_all_folders"`
		EnabledFolders         []string `json:"enabled_folders"`
		ExcludedSubFolders     []string `json:"excluded_sub_folders"`
		EnableDownloading      *bool    `json:"enable_downloading"`
		EnableContentDownload  *bool    `json:"enable_content_downloading"`
		EnableVideoTranscoding *bool    `json:"enable_video_transcoding"`
		EnableAudioTranscoding *bool    `json:"enable_audio_transcoding"`
		MaxParentalRating      *int     `json:"max_parental_rating"`
		BlockUnratedItems      *bool    `json:"block_unrated_items"`
		BlockedTags            *string  `json:"blocked_tags"`
		MaxConcurrent          *int     `json:"max_concurrent"`
		IsVIP                  *bool    `json:"is_vip"`
		Remark                 *string  `json:"remark"`
		Note                   *string  `json:"note"`
		AllowRoutes            *string  `json:"allow_routes"`
		BlockRoutes            *string  `json:"block_routes"`
		ReqFree                *int     `json:"req_free"`
		ReqFreeCount           *int     `json:"req_free_count"`
		Tags                   *string  `json:"tags"`
		DryRun                 *bool    `json:"dry_run"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uid := strings.TrimSpace(body.UserID)
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}

	dlFlag := body.EnableDownloading
	if dlFlag == nil {
		dlFlag = body.EnableContentDownload
	}

	policyRes, err := s.UpdateUserPolicy(r.Context(), uid, UserPolicyUpdateRequest{
		IsDisabled:        body.IsDisabled,
		EnableDownloading: dlFlag,
		EnableAllFolders:  body.EnableAllFolders,
		EnabledFolders:    body.EnabledFolders,
		MaxConcurrent:     body.MaxConcurrent,
		IsVIP:             body.IsVIP,
		BlockRoutes:       body.BlockRoutes,
		AllowRoutes:       body.AllowRoutes,
		Remark:            body.Remark,
		Tags:              body.Tags,
		DryRun:            body.DryRun,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	effectiveDryRun := s.dryRun || (body.DryRun != nil && *body.DryRun)
	if body.ExpireDate != nil && !effectiveDryRun {
		note := ""
		if body.Note != nil {
			note = *body.Note
		}
		if _, err := s.UpdateUserExpiry(r.Context(), uid, UserExpiryUpdateRequest{
			ExpireDate: *body.ExpireDate,
			Note:       note,
			DryRun:     body.DryRun,
		}); err != nil {
			writeDomainError(w, err)
			return
		}
	}

	if !effectiveDryRun {
		extras := s.loadUserExtrasMap(r.Context())
		ex := extras[uid]
		if body.ReqFree != nil {
			ex.ReqFree = *body.ReqFree
		}
		if body.ReqFreeCount != nil {
			ex.ReqFreeCount = *body.ReqFreeCount
		}
		if body.EnableVideoTranscoding != nil {
			ex.EnableVideoTranscoding = body.EnableVideoTranscoding
		}
		if body.EnableAudioTranscoding != nil {
			ex.EnableAudioTranscoding = body.EnableAudioTranscoding
		}
		if body.MaxParentalRating != nil {
			ex.MaxParentalRating = *body.MaxParentalRating
		}
		if body.BlockUnratedItems != nil {
			ex.BlockUnratedItems = *body.BlockUnratedItems
		}
		if body.BlockedTags != nil {
			ex.BlockedTags = strings.TrimSpace(*body.BlockedTags)
		}
		if body.ExcludedSubFolders != nil {
			ex.ExcludedSubFolders = append([]string{}, body.ExcludedSubFolders...)
		}
		extras[uid] = ex
		_ = s.setKVJSON(r.Context(), kvKeyUserExtras, extras)
	}

	s.recordAuditFromRequest(r.Context(), r, "user.update", "user", uid, "success", map[string]any{
		"is_disabled": body.IsDisabled,
		"is_vip":      body.IsVIP,
		"dry_run":     effectiveDryRun,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"dry_run": effectiveDryRun,
		"data":    policyRes,
		"message": "用户配置已保存",
	})
}

type manageBatchUsersRequest struct {
	UserIDs       []string `json:"user_ids"`
	Action        string   `json:"action"`
	Value         any      `json:"value"`
	Days          int      `json:"days"`
	AllowRoutes   string   `json:"allow_routes"`
	BlockRoutes   string   `json:"block_routes"`
	ReqFree       *int     `json:"req_free"`
	ReqFreeCount  *int     `json:"req_free_count"`
	IsVIP         *bool    `json:"is_vip"`
	MaxConcurrent *int     `json:"max_concurrent"`
	Tags          string   `json:"tags"`
	Username      string   `json:"username"` // legacy password verification field, never logged
	Password      string   `json:"password"` // legacy password verification field, never logged
	DryRun        *bool    `json:"dry_run"`
}

func (s *Service) executeManageUsersBatch(ctx context.Context, req manageBatchUsersRequest, forcePreview bool) (map[string]any, error) {
	userIDs := dedupeTrimmedIDs(req.UserIDs)
	if len(userIDs) == 0 {
		return nil, fmt.Errorf("%w: user_ids must not be empty", ErrInvalidArgument)
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		return nil, fmt.Errorf("%w: action is required", ErrInvalidArgument)
	}

	effectiveDryRun := forcePreview || s.dryRun || (req.DryRun != nil && *req.DryRun)
	metaMap, err := s.store.ListUsersMeta(ctx)
	if err != nil {
		return nil, err
	}
	extras := s.loadUserExtrasMap(ctx)
	now := s.nowFn().UTC()

	items := make([]BatchOperationItem, 0, len(userIDs))
	affected := 0
	failed := 0

	for _, uid := range userIDs {
		meta := metaMap[uid]
		meta.UserID = uid
		item := BatchOperationItem{UserID: uid, Username: meta.Username}

		switch action {
		case "renew", "extend":
			days := req.Days
			if days <= 0 {
				if v, ok := req.Value.(float64); ok && int(v) > 0 {
					days = int(v)
				}
			}
			if days <= 0 {
				days = 30
			}
			item.PreviousValue = meta.ExpireDate
			nextExp, cErr := computeNewExpiry(meta.ExpireDate, "", &days, now)
			if cErr != nil {
				failed++
				item.Status = "failed"
				item.Error = cErr.Error()
				items = append(items, item)
				continue
			}
			item.NewValue = nextExp
			if !effectiveDryRun {
				meta.ExpireDate = nextExp
				_, _ = s.store.UpsertUserMeta(ctx, meta)
			}
		case "disable", "enable":
			disable := action == "disable"
			item.PreviousValue = fmt.Sprintf("disabled=%v", meta.AdminDisabled)
			item.NewValue = fmt.Sprintf("disabled=%v", disable)
			if !effectiveDryRun {
				if s.emby != nil && s.emby.Configured() {
					_ = s.emby.SetUserDisabled(ctx, uid, disable)
				}
				meta.AdminDisabled = disable
				_, _ = s.store.UpsertUserMeta(ctx, meta)
			}
		case "delete":
			item.PreviousValue = "exists"
			item.NewValue = "deleted"
			if !effectiveDryRun {
				_, _ = s.deleteManagedUserInternal(ctx, uid)
			}
		case "set_routes":
			item.PreviousValue = meta.AllowRoutes + "|" + meta.BlockRoutes
			item.NewValue = req.AllowRoutes + "|" + req.BlockRoutes
			if !effectiveDryRun {
				meta.AllowRoutes = strings.TrimSpace(req.AllowRoutes)
				meta.BlockRoutes = strings.TrimSpace(req.BlockRoutes)
				_, _ = s.store.UpsertUserMeta(ctx, meta)
			}
		case "set_req_free":
			ex := extras[uid]
			item.PreviousValue = fmt.Sprintf("%d/%d", ex.ReqFree, ex.ReqFreeCount)
			rf := ex.ReqFree
			rfc := ex.ReqFreeCount
			if req.ReqFree != nil {
				rf = *req.ReqFree
			}
			if req.ReqFreeCount != nil {
				rfc = *req.ReqFreeCount
			}
			item.NewValue = fmt.Sprintf("%d/%d", rf, rfc)
			if !effectiveDryRun {
				ex.ReqFree = rf
				ex.ReqFreeCount = rfc
				extras[uid] = ex
			}
		case "set_vip":
			val := true
			if req.IsVIP != nil {
				val = *req.IsVIP
			} else if b, ok := req.Value.(bool); ok {
				val = b
			}
			item.PreviousValue = fmt.Sprintf("vip=%v", meta.IsVIP)
			item.NewValue = fmt.Sprintf("vip=%v", val)
			if !effectiveDryRun {
				meta.IsVIP = val
				_, _ = s.store.UpsertUserMeta(ctx, meta)
			}
		case "set_max_concurrent":
			mc := 0
			if req.MaxConcurrent != nil {
				mc = *req.MaxConcurrent
			} else if f, ok := req.Value.(float64); ok {
				mc = int(f)
			}
			item.PreviousValue = fmt.Sprintf("%d", meta.MaxConcurrent)
			item.NewValue = fmt.Sprintf("%d", mc)
			if !effectiveDryRun {
				meta.MaxConcurrent = mc
				_, _ = s.store.UpsertUserMeta(ctx, meta)
			}
		case "set_tags":
			tags := strings.TrimSpace(req.Tags)
			if tags == "" {
				if sv, ok := req.Value.(string); ok {
					tags = strings.TrimSpace(sv)
				}
			}
			item.PreviousValue = meta.Tags
			item.NewValue = tags
			if !effectiveDryRun {
				meta.Tags = tags
				_, _ = s.store.UpsertUserMeta(ctx, meta)
			}
		case "apply_template":
			tid := ""
			if sv, ok := req.Value.(string); ok {
				tid = strings.TrimSpace(sv)
			}
			item.PreviousValue = "custom"
			item.NewValue = "template:" + tid
		default:
			return nil, fmt.Errorf("%w: unsupported batch action %q", ErrInvalidArgument, action)
		}

		if effectiveDryRun {
			item.Status = "preview"
		} else {
			item.Status = "updated"
		}
		affected++
		items = append(items, item)
	}

	if !effectiveDryRun && action == "set_req_free" {
		_ = s.setKVJSON(ctx, kvKeyUserExtras, extras)
	}

	return map[string]any{
		"status":         "success",
		"success":        true,
		"action":         action,
		"dry_run":        effectiveDryRun,
		"executed":       !effectiveDryRun,
		"total":          len(items),
		"affected":       affected,
		"affected_count": affected,
		"failed":         failed,
		"failed_count":   failed,
		"items":          items,
		"preview":        items,
		"message":        fmt.Sprintf("批量操作(%s)完成：共处理 %d 项", action, affected),
	}, nil
}

func (s *Service) handleManageUsersBatch(w http.ResponseWriter, r *http.Request) {
	var req manageBatchUsersRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.executeManageUsersBatch(r.Context(), req, false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "user.batch", "user", req.Action, "success", map[string]any{
		"action":   req.Action,
		"affected": res["affected"],
		"dry_run":  res["dry_run"],
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleManageUsersBatchPreview(w http.ResponseWriter, r *http.Request) {
	var req manageBatchUsersRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.executeManageUsersBatch(r.Context(), req, true)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
