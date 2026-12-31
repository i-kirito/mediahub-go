package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

const legacySettingsKVKey = "legacy_system_settings"

type settingsCompatHandler struct {
	deps Dependencies

	mu        sync.RWMutex
	overrides map[string]any
}

func newSettingsCompatHandler(deps Dependencies) *settingsCompatHandler {
	h := &settingsCompatHandler{
		deps:      deps,
		overrides: make(map[string]any),
	}
	h.loadOverrides(context.Background())
	return h
}

func (h *settingsCompatHandler) mountAdminRoutes(admin chi.Router) {
	// Public-safe read-only subset for pages without the "settings" permission
	// (dashboard weather greeting, ticket hall portal link).
	admin.Get("/api/settings/public", h.handleGetPublicSettings)
	admin.Get("/api/settings", h.handleGetSettings)
	admin.Post("/api/settings", h.handleUpdateSettings)
	admin.Post("/api/settings/weather_greeting", h.handleUpdateWeatherGreeting)
}

// handleGetPublicSettings exposes only non-secret display fields so sub-admins
// without the "settings" page permission can still render dashboard/ticket UI.
func (h *settingsCompatHandler) handleGetPublicSettings(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{
		"user_portal_url":  "",
		"weather_greeting": "",
	}
	h.mu.RLock()
	if v, ok := h.overrides["user_portal_url"].(string); ok {
		data["user_portal_url"] = v
	}
	if v, ok := h.overrides["weather_greeting"].(string); ok {
		data["weather_greeting"] = v
	}
	h.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

func (h *settingsCompatHandler) loadOverrides(ctx context.Context) {
	if h.deps.DB == nil || h.deps.DB.MediaHub == nil || h.deps.DB.MediaHub.Reader == nil {
		return
	}
	var raw string
	if err := h.deps.DB.MediaHub.Reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, legacySettingsKVKey).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) == nil && m != nil {
		h.mu.Lock()
		h.overrides = m
		h.mu.Unlock()
	}
}

func (h *settingsCompatHandler) persistOverrides(ctx context.Context, merged map[string]any) error {
	h.mu.Lock()
	h.overrides = merged
	h.mu.Unlock()

	if h.deps.DB == nil || h.deps.DB.MediaHub == nil || h.deps.DB.MediaHub.Writer == nil {
		return nil
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	_, err = h.deps.DB.MediaHub.Writer.ExecContext(
		ctx,
		`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		legacySettingsKVKey, string(raw), time.Now().UTC().Format(time.RFC3339),
	)
	return err
}

func maskSecretField(v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return "****"
}

func (h *settingsCompatHandler) effectiveWebhookToken() string {
	if h.deps.WebhookTokenStore != nil {
		return strings.TrimSpace(h.deps.WebhookTokenStore.Get())
	}
	if h.deps.Config != nil {
		return strings.TrimSpace(h.deps.Config.WebhookToken)
	}
	return ""
}

func (h *settingsCompatHandler) isWebhookTokenEnvLocked() bool {
	if h.deps.WebhookTokenStore != nil {
		return h.deps.WebhookTokenStore.EnvLocked()
	}
	return strings.TrimSpace(os.Getenv("EP_WEBHOOK_TOKEN")) != ""
}

func (h *settingsCompatHandler) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{
		"server_type":                    "emby",
		"emby_host":                      "",
		"emby_api_key":                   "",
		"tmdb_api_key":                   "",
		"proxy_url":                      "",
		"hidden_users":                   []string{},
		"emby_public_url":                "",
		"welcome_message":                "",
		"client_download_url":            "",
		"moviepilot_url":                 "",
		"moviepilot_token":               "",
		"pulse_url":                      "",
		"user_portal_url":                "",
		"register_redirect_to_community": "false",
		"playback_data_mode":             "sqlite",
		"notify_user_login":              false,
		"notify_item_deleted":            false,
		"weather_greeting":               "",
		"weather_source":                 "wttr",
		"weather_qweather_key":           "",
		"weather_qweather_host":          "",
		"weather_amap_key":               "",
		"webhook_token":                  "",
		"webhook_token_configured":       false,
		"webhook_token_readonly":         false,
		"webhook_token_source":           "config",
		"webhook_allow_query_token":      false,
		"webhook_bridge_enabled":         false,
		"emby_routes":                    []any{},
	}

	configuredStyle := ""
	if cfg := h.deps.Config; cfg != nil {
		configuredStyle = cfg.EmbyLinkStyle
		data["emby_host"] = cfg.EmbyHost
		data["emby_api_key"] = maskSecretField(cfg.EmbyAPIKey)
		data["tmdb_api_key"] = maskSecretField(cfg.TMDBAPIKey)
		data["proxy_url"] = cfg.ProxyURL
		data["emby_public_url"] = cfg.EmbyPublicURL
		data["moviepilot_url"] = cfg.MoviePilotURL
		data["moviepilot_token"] = maskSecretField(cfg.MoviePilotToken)
		data["pulse_url"] = cfg.PulseURL
		data["webhook_allow_query_token"] = cfg.WebhookAllowQueryToken
		data["webhook_bridge_enabled"] = strings.TrimSpace(cfg.WebhookBridgeListen) != ""
	}
	var (
		serverName  string
		productName string
		linkStyle   EmbyLinkStyle
	)
	if h.deps.Templates != nil {
		serverName = h.deps.Templates.MediaServerName()
		productName = h.deps.Templates.MediaProductName()
		linkStyle = h.deps.Templates.EmbyLinkStyleValue()
	}
	data["server_type"] = ResolveDefaultMediaServerType(configuredStyle, serverName, productName, linkStyle)

	h.mu.RLock()
	for k, v := range h.overrides {
		// Never leak secret fields even if present in overrides.
		switch k {
		case "webhook_token", "webhook_token_configured", "webhook_token_readonly", "webhook_token_source", "webhook_allow_query_token", "webhook_bridge_enabled":
			continue
		case "emby_api_key", "tmdb_api_key", "moviepilot_token", "weather_qweather_key", "weather_amap_key":
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				data[k] = "****"
			}
		default:
			data[k] = v
		}
	}
	h.mu.RUnlock()

	webhookToken := h.effectiveWebhookToken()
	webhookEnvLocked := h.isWebhookTokenEnvLocked()
	webhookSource := "config"
	if webhookEnvLocked {
		webhookSource = "env"
	}
	data["webhook_token"] = maskSecretField(webhookToken)
	data["webhook_token_configured"] = webhookToken != ""
	data["webhook_token_readonly"] = webhookEnvLocked
	data["webhook_token_source"] = webhookSource

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

func validateOptionalURL(raw string, allowSocks bool) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return true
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

func (h *settingsCompatHandler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}

	urlFields := []struct {
		key        string
		label      string
		allowSocks bool
	}{
		{"emby_host", "Emby 地址", false},
		{"emby_public_url", "公网地址", false},
		{"pulse_url", "站点地址", false},
		{"user_portal_url", "用户门户地址", false},
		{"moviepilot_url", "MoviePilot 地址", false},
		{"client_download_url", "客户端下载地址", false},
		{"proxy_url", "代理地址", true},
	}
	for _, uf := range urlFields {
		if raw, ok := payload[uf.key]; ok {
			if s, isStr := raw.(string); isStr && !validateOptionalURL(s, uf.allowSocks) {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"status":  "error",
					"message": uf.label + "不合法",
				})
				return
			}
		}
	}

	var pendingWebhookToken string
	if rawToken, ok := payload["webhook_token"]; ok {
		if strToken, isStr := rawToken.(string); isStr {
			trimmed := strings.TrimSpace(strToken)
			if trimmed != "" && !strings.HasPrefix(trimmed, "****") {
				if h.isWebhookTokenEnvLocked() {
					writeJSON(w, http.StatusBadRequest, map[string]any{
						"status":  "error",
						"message": "Webhook Token 由环境变量 EP_WEBHOOK_TOKEN 控制，无法在界面修改",
					})
					return
				}
				if err := ValidateWebhookToken(trimmed); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{
						"status":  "error",
						"message": "Webhook Token 格式不合法：长度需为 8-256 个字符，且禁止包含空白字符或控制字符",
					})
					return
				}
				if h.deps.WebhookTokenStore == nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{
						"status":  "error",
						"message": "Webhook Token 持久化路径未配置",
					})
					return
				}
				pendingWebhookToken = trimmed
			}
		}
	}

	allowedKeys := map[string]bool{
		"server_type":                    true,
		"emby_link_style":                true,
		"emby_host":                      true,
		"proxy_url":                      true,
		"hidden_users":                   true,
		"emby_public_url":                true,
		"welcome_message":                true,
		"client_download_url":            true,
		"moviepilot_url":                 true,
		"pulse_url":                      true,
		"user_portal_url":                true,
		"register_redirect_to_community": true,
		"playback_data_mode":             true,
		"notify_user_login":              true,
		"notify_item_deleted":            true,
		"weather_greeting":               true,
		"weather_source":                 true,
		"weather_qweather_host":          true,
		"emby_routes":                    true,
	}

	h.mu.RLock()
	merged := make(map[string]any, len(h.overrides)+len(payload))
	for k, v := range h.overrides {
		merged[k] = v
	}
	h.mu.RUnlock()

	for k, v := range payload {
		if !allowedKeys[k] {
			continue
		}
		if s, ok := v.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "****") {
			continue
		}
		merged[k] = v
	}

	// Media-server flavour drives the FBZ-specific adaptations (item link style,
	// tolerant poster lookups). Keep server_type and emby_link_style in sync so
	// the choice survives restarts and is consumed at startup.
	if raw, ok := merged["server_type"].(string); ok {
		switch normalizedServerType(raw) {
		case "fbz":
			merged["server_type"] = "fbz"
			merged["emby_link_style"] = "fbz"
		case "jellyfin":
			merged["server_type"] = "jellyfin"
			merged["emby_link_style"] = "emby"
		default:
			merged["server_type"] = "emby"
			merged["emby_link_style"] = "emby"
		}
	}

	delete(merged, "webhook_token")

	if pendingWebhookToken != "" {
		if err := h.deps.WebhookTokenStore.Update(pendingWebhookToken); err != nil {
			switch {
			case errors.Is(err, ErrWebhookTokenEnvLocked):
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"status":  "error",
					"message": "Webhook Token 由环境变量 EP_WEBHOOK_TOKEN 控制，无法在界面修改",
				})
			case errors.Is(err, ErrInvalidWebhookToken):
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"status":  "error",
					"message": "Webhook Token 格式不合法：长度需为 8-256 个字符，且禁止包含空白字符或控制字符",
				})
			default:
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"status":  "error",
					"message": "保存 Webhook Token 失败",
				})
			}
			return
		}
	}

	if err := h.persistOverrides(r.Context(), merged); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "保存配置失败",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "设置保存成功",
	})
}

// ResolveDefaultMediaServerType resolves the default media-server type
// ("fbz", "jellyfin", or "emby") before any kv_state override is saved.
func ResolveDefaultMediaServerType(configuredStyle, serverName, productName string, linkStyle EmbyLinkStyle) string {
	switch strings.ToLower(strings.TrimSpace(configuredStyle)) {
	case "fbz", "fzb":
		return "fbz"
	case "jellyfin":
		return "jellyfin"
	case "emby":
		return "emby"
	}
	haystack := strings.ToLower(strings.TrimSpace(serverName) + " " + strings.TrimSpace(productName))
	if strings.Contains(haystack, "fbz") {
		return "fbz"
	}
	if strings.Contains(haystack, "jellyfin") {
		return "jellyfin"
	}
	if linkStyle == EmbyLinkStyleFBZ {
		return "fbz"
	}
	return "emby"
}

// normalizedServerType maps the settings radio value onto the supported
// media-server flavours. "fbz" is the aggregator gateway (UUID item ids,
// /movie/:id SPA links) that needs its own adaptations.
func normalizedServerType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "jellyfin":
		return "jellyfin"
	case "fbz", "fzb":
		return "fbz"
	default:
		return "emby"
	}
}

// StoredMediaServerType reads the persisted server_type from kv_state without
// starting a full settings handler (used at startup to pick FBZ adaptations).
func StoredMediaServerType(ctx context.Context, reader *sql.DB) string {
	if reader == nil {
		return ""
	}
	var raw string
	if err := reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, legacySettingsKVKey).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil || m == nil {
		return ""
	}
	if v, ok := m["server_type"].(string); ok {
		return normalizedServerType(v)
	}
	return ""
}

func (h *settingsCompatHandler) handleUpdateWeatherGreeting(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WeatherGreeting string `json:"weather_greeting"`
		Greeting        string `json:"greeting"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	val := strings.TrimSpace(body.WeatherGreeting)
	if val == "" {
		val = strings.TrimSpace(body.Greeting)
	}

	h.mu.RLock()
	merged := make(map[string]any, len(h.overrides)+1)
	for k, v := range h.overrides {
		merged[k] = v
	}
	h.mu.RUnlock()
	merged["weather_greeting"] = val

	if err := h.persistOverrides(r.Context(), merged); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "保存问候语失败",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "问候语已保存",
	})
}
