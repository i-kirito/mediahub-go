package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/logx"
)

// NotifyTypeDef mirrors the legacy notify_admin.html notification type metadata.
type NotifyTypeDef struct {
	Type            string   `json:"type"`
	Name            string   `json:"name"`
	Desc            string   `json:"desc"`
	DefaultChannels []string `json:"default_channels"`
}

// ChannelOptionDef mirrors the legacy notify_admin.html channel selector options.
type ChannelOptionDef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// NotifyRuleEntry represents one row in notify_rules.
type NotifyRuleEntry struct {
	NotifyType string         `json:"notify_type"`
	NotifyName string         `json:"notify_name"`
	Channels   []string       `json:"channels"`
	Enabled    int            `json:"enabled"`
	Config     map[string]any `json:"config,omitempty"`
}

// TGBotChannelConfig holds the Telegram bot settings inside channels_config.
type TGBotChannelConfig struct {
	Enabled  bool   `json:"enabled"`
	Token    string `json:"token"`
	HasToken bool   `json:"has_token"`
	ChatID   string `json:"chat_id"`
}

// TGChannelTarget holds one additional Telegram/WeCom broadcast channel entry.
type TGChannelTarget struct {
	ChatID      string   `json:"chat_id"`
	Platform    string   `json:"platform"`
	NotifyTypes []string `json:"notify_types"`
}

// WeComChannelConfig holds WeCom webhook settings inside channels_config.
type WeComChannelConfig struct {
	Enabled    bool   `json:"enabled"`
	Webhook    string `json:"webhook"`
	HasWebhook bool   `json:"has_webhook"`
}

// ChannelsConfig represents the unified notification channels payload.
type ChannelsConfig struct {
	TGBot      TGBotChannelConfig `json:"tg_bot"`
	TGChannels []TGChannelTarget  `json:"tg_channels"`
	WeCom      WeComChannelConfig `json:"wecom"`
}

// NotifyRuleUser represents an Emby/local user entry returned by GET /api/notify_rules/users.
type NotifyRuleUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// NotifyMutesPayload represents muted user IDs per event type.
type NotifyMutesPayload struct {
	Playback []string `json:"playback"`
	Login    []string `json:"login"`
}

type storedChannelsConfig struct {
	TGBotEnabled bool              `json:"tg_bot_enabled"`
	TGBotToken   string            `json:"tg_bot_token"`
	TGBotChatID  string            `json:"tg_bot_chat_id"`
	TGChannels   []TGChannelTarget `json:"tg_channels"`
	WeComEnabled bool              `json:"wecom_enabled"`
	WeComWebhook string            `json:"wecom_webhook"`
}

type rulesCompatMemory struct {
	mu       sync.RWMutex
	rules    map[string]NotifyRuleEntry
	channels storedChannelsConfig
	mutes    NotifyMutesPayload
}

func defaultNotifyTypes() []NotifyTypeDef {
	return []NotifyTypeDef{
		{Type: "user_register", Name: "用户注册", Desc: "邀请码注册成功", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "user_login", Name: "用户登录", Desc: "用户登录 Emby", DefaultChannels: []string{"tg_bot"}},
		{Type: "user_delete", Name: "用户删除", Desc: "用户账号删除", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "media_delete", Name: "媒体删除", Desc: "媒体物理删除", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "risk_alert", Name: "风险告警", Desc: "并发/违规检测告警", DefaultChannels: []string{"tg_bot", "wecom", "web"}},
		{Type: "request_new", Name: "工单提交", Desc: "求片申请提交", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "request_done", Name: "工单完成", Desc: "求片入库完成", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "request_update", Name: "追新提交", Desc: "追新请求提交", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "request_update_done", Name: "追新完成", Desc: "追新入库完成", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "request_status", Name: "工单状态变更", Desc: "工单审批/入库/拒绝通知用户", DefaultChannels: []string{"tg_bot", "web"}},
		{Type: "feedback_new", Name: "用户报错", Desc: "用户提交报错反馈", DefaultChannels: []string{"tg_bot", "web"}},
	}
}

func defaultChannelOptions() []ChannelOptionDef {
	return []ChannelOptionDef{
		{ID: "tg_bot", Name: "Telegram 机器人"},
		{ID: "tg_channel", Name: "Telegram 频道"},
		{ID: "wecom", Name: "企业微信"},
		{ID: "web", Name: "站内通知"},
	}
}

func (s *Service) mountRulesCompatRoutes(r chi.Router) {
	r.Get("/api/notify/types", s.handleGetNotifyTypes)
	r.Get("/api/notify/rules", s.handleGetNotifyRules)
	r.Post("/api/notify/rules", s.handleSaveNotifyRules)
	r.Get("/api/notify/channels_config", s.handleGetChannelsConfig)
	r.Post("/api/notify/channels_config", s.handleSaveChannelsConfig)
	r.Get("/api/notify_rules/users", s.handleGetNotifyRuleUsers)
	r.Get("/api/notify_rules/mutes", s.handleGetNotifyMutes)
	r.Post("/api/notify_rules/mutes", s.handleSaveNotifyMutes)
}

func (s *Service) compatMemory() *rulesCompatMemory {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.compatMem == nil {
		s.compatMem = &rulesCompatMemory{
			rules: make(map[string]NotifyRuleEntry),
			channels: storedChannelsConfig{
				TGChannels: []TGChannelTarget{},
			},
			mutes: NotifyMutesPayload{
				Playback: []string{},
				Login:    []string{},
			},
		}
	}
	return s.compatMem
}

func (s *Service) ensureRulesCompatSchema(ctx context.Context) error {
	if s.mediahub == nil || s.mediahub.Writer == nil {
		return nil
	}
	var initErr error
	s.compatOnce.Do(func() {
		ddls := []string{
			`CREATE TABLE IF NOT EXISTS notify_rules (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				notify_type TEXT UNIQUE NOT NULL,
				notify_name TEXT NOT NULL,
				channels TEXT DEFAULT '[]',
				enabled INTEGER DEFAULT 1,
				config TEXT DEFAULT '{}',
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
			)`,
			`CREATE TABLE IF NOT EXISTS notify_channels_config (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				config_json TEXT NOT NULL DEFAULT '{}',
				updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
			)`,
			`CREATE TABLE IF NOT EXISTS bot_notify_mutes (
				user_id TEXT,
				event_type TEXT,
				created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
				PRIMARY KEY (user_id, event_type)
			)`,
		}
		for _, ddl := range ddls {
			if _, err := s.mediahub.Writer.ExecContext(ctx, ddl); err != nil {
				initErr = err
				return
			}
		}
	})
	return initErr
}

// GET /api/notify/types
func (s *Service) handleGetNotifyTypes(w http.ResponseWriter, r *http.Request) {
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"data":     defaultNotifyTypes(),
		"channels": defaultChannelOptions(),
	})
}

func (s *Service) loadNotifyRulesMap(ctx context.Context) (map[string]NotifyRuleEntry, error) {
	result := make(map[string]NotifyRuleEntry)
	for _, def := range defaultNotifyTypes() {
		chCopy := append([]string(nil), def.DefaultChannels...)
		result[def.Type] = NotifyRuleEntry{
			NotifyType: def.Type,
			NotifyName: def.Name,
			Channels:   chCopy,
			Enabled:    1,
			Config:     map[string]any{},
		}
	}

	if s.mediahub == nil || s.mediahub.Reader == nil {
		mem := s.compatMemory()
		mem.mu.RLock()
		for k, v := range mem.rules {
			cp := v
			cp.Channels = append([]string(nil), v.Channels...)
			if cp.Channels == nil {
				cp.Channels = []string{}
			}
			result[k] = cp
		}
		mem.mu.RUnlock()
		return result, nil
	}

	if err := s.ensureRulesCompatSchema(ctx); err != nil {
		return nil, err
	}

	rows, err := s.mediahub.Reader.QueryContext(ctx, `
		SELECT notify_type, COALESCE(notify_name, ''), COALESCE(channels, '[]'), COALESCE(enabled, 1), COALESCE(config, '{}')
		FROM notify_rules
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var nType, nName, chRaw, cfgRaw string
		var enabled int
		if err := rows.Scan(&nType, &nName, &chRaw, &enabled, &cfgRaw); err != nil {
			continue
		}
		nType = strings.TrimSpace(nType)
		if nType == "" {
			continue
		}
		var channels []string
		if err := json.Unmarshal([]byte(chRaw), &channels); err != nil || channels == nil {
			channels = []string{}
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(cfgRaw), &cfg); err != nil || cfg == nil {
			cfg = map[string]any{}
		}
		if nName == "" {
			if existing, ok := result[nType]; ok {
				nName = existing.NotifyName
			} else {
				nName = nType
			}
		}
		en := 0
		if enabled != 0 {
			en = 1
		}
		result[nType] = NotifyRuleEntry{
			NotifyType: nType,
			NotifyName: nName,
			Channels:   channels,
			Enabled:    en,
			Config:     cfg,
		}
	}
	return result, nil
}

// GET /api/notify/rules
func (s *Service) handleGetNotifyRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.loadNotifyRulesMap(r.Context())
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"success": false,
			"message": "获取通知规则失败，请稍后重试",
		})
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    rules,
	})
}

// POST /api/notify/rules
func (s *Service) handleSaveNotifyRules(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeNotifyJSONBody(r, &body); err != nil {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": "无效的请求体",
		})
		return
	}

	rawRules, ok := body["rules"].(map[string]any)
	if !ok {
		rawRules = body
	}

	defNames := make(map[string]string)
	for _, d := range defaultNotifyTypes() {
		defNames[d.Type] = d.Name
	}

	parsed := make([]NotifyRuleEntry, 0, len(rawRules))
	for key, val := range rawRules {
		m, ok := val.(map[string]any)
		if !ok {
			continue
		}
		nType := strings.TrimSpace(key)
		if v, ok := m["notify_type"].(string); ok && strings.TrimSpace(v) != "" {
			nType = strings.TrimSpace(v)
		}
		if nType == "" {
			continue
		}
		nName := ""
		if v, ok := m["notify_name"].(string); ok && strings.TrimSpace(v) != "" {
			nName = strings.TrimSpace(v)
		} else if dn, ok := defNames[nType]; ok {
			nName = dn
		} else {
			nName = nType
		}

		enabled := 1
		if ev, exists := m["enabled"]; exists {
			if parseFlexBool(ev) {
				enabled = 1
			} else {
				enabled = 0
			}
		}

		channels := extractStringSlice(m["channels"])
		cfg := map[string]any{}
		if cm, ok := m["config"].(map[string]any); ok && cm != nil {
			cfg = cm
		}
		parsed = append(parsed, NotifyRuleEntry{
			NotifyType: nType,
			NotifyName: nName,
			Channels:   channels,
			Enabled:    enabled,
			Config:     cfg,
		})
	}

	ctx := r.Context()
	if s.mediahub == nil || s.mediahub.Writer == nil {
		mem := s.compatMemory()
		mem.mu.Lock()
		for _, entry := range parsed {
			mem.rules[entry.NotifyType] = entry
		}
		mem.mu.Unlock()
	} else {
		if err := s.ensureRulesCompatSchema(ctx); err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"message": "保存通知规则失败，请稍后重试",
			})
			return
		}
		tx, err := s.mediahub.Writer.BeginTx(ctx, nil)
		if err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"message": "保存通知规则失败，请稍后重试",
			})
			return
		}
		for _, entry := range parsed {
			chBytes, _ := json.Marshal(entry.Channels)
			cfgBytes, _ := json.Marshal(entry.Config)
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO notify_rules (notify_type, notify_name, channels, enabled, config, updated_at)
				VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
				ON CONFLICT(notify_type) DO UPDATE SET
					notify_name = excluded.notify_name,
					channels = excluded.channels,
					enabled = excluded.enabled,
					config = excluded.config,
					updated_at = CURRENT_TIMESTAMP
			`, entry.NotifyType, entry.NotifyName, string(chBytes), entry.Enabled, string(cfgBytes)); err != nil {
				_ = tx.Rollback()
				writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
					"status":  "error",
					"success": false,
					"message": "保存通知规则失败，请稍后重试",
				})
				return
			}
		}
		if err := tx.Commit(); err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"message": "保存通知规则失败，请稍后重试",
			})
			return
		}
	}

	updated, _ := s.loadNotifyRulesMap(ctx)
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": "保存成功",
		"data":    updated,
	})
}

func (s *Service) loadStoredChannelsConfig(ctx context.Context) (storedChannelsConfig, error) {
	if s.mediahub == nil || s.mediahub.Reader == nil {
		mem := s.compatMemory()
		mem.mu.RLock()
		cfg := mem.channels
		cfg.TGChannels = append([]TGChannelTarget(nil), mem.channels.TGChannels...)
		mem.mu.RUnlock()
		if cfg.TGChannels == nil {
			cfg.TGChannels = []TGChannelTarget{}
		}
		return cfg, nil
	}

	if err := s.ensureRulesCompatSchema(ctx); err != nil {
		return storedChannelsConfig{}, err
	}

	var raw string
	err := s.mediahub.Reader.QueryRowContext(ctx, `SELECT config_json FROM notify_channels_config WHERE id = 1`).Scan(&raw)
	if err != nil {
		return storedChannelsConfig{TGChannels: []TGChannelTarget{}}, nil
	}
	var cfg storedChannelsConfig
	if uErr := json.Unmarshal([]byte(raw), &cfg); uErr != nil {
		return storedChannelsConfig{TGChannels: []TGChannelTarget{}}, nil
	}
	if cfg.TGChannels == nil {
		cfg.TGChannels = []TGChannelTarget{}
	}
	return cfg, nil
}

func sanitizeChannelsConfig(stored storedChannelsConfig) ChannelsConfig {
	chs := make([]TGChannelTarget, 0, len(stored.TGChannels))
	for _, ch := range stored.TGChannels {
		types := append([]string(nil), ch.NotifyTypes...)
		if types == nil {
			types = []string{}
		}
		chs = append(chs, TGChannelTarget{
			ChatID:      ch.ChatID,
			Platform:    ch.Platform,
			NotifyTypes: types,
		})
	}
	hasToken := strings.TrimSpace(stored.TGBotToken) != ""
	hasWebhook := strings.TrimSpace(stored.WeComWebhook) != ""
	return ChannelsConfig{
		TGBot: TGBotChannelConfig{
			Enabled:  stored.TGBotEnabled,
			Token:    maskNotifySecret(stored.TGBotToken),
			HasToken: hasToken,
			ChatID:   stored.TGBotChatID,
		},
		TGChannels: chs,
		WeCom: WeComChannelConfig{
			Enabled:    stored.WeComEnabled,
			Webhook:    maskNotifySecret(stored.WeComWebhook),
			HasWebhook: hasWebhook,
		},
	}
}

// GET /api/notify/channels_config
func (s *Service) handleGetChannelsConfig(w http.ResponseWriter, r *http.Request) {
	stored, err := s.loadStoredChannelsConfig(r.Context())
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"success": false,
			"message": "获取渠道配置失败，请稍后重试",
		})
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    sanitizeChannelsConfig(stored),
	})
}

// POST /api/notify/channels_config
func (s *Service) handleSaveChannelsConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TGBot *struct {
			Enabled    *bool   `json:"enabled"`
			Token      *string `json:"token"`
			ClearToken bool    `json:"clear_token"`
			ChatID     *string `json:"chat_id"`
		} `json:"tg_bot"`
		TGChannels *[]TGChannelTarget `json:"tg_channels"`
		WeCom      *struct {
			Enabled      *bool   `json:"enabled"`
			Webhook      *string `json:"webhook"`
			ClearWebhook bool    `json:"clear_webhook"`
		} `json:"wecom"`
	}
	if err := decodeNotifyJSONBody(r, &body); err != nil {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"message": "无效的请求体",
		})
		return
	}

	ctx := r.Context()
	current, err := s.loadStoredChannelsConfig(ctx)
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"success": false,
			"message": "读取渠道配置失败，请稍后重试",
		})
		return
	}

	if body.TGBot != nil {
		if body.TGBot.Enabled != nil {
			current.TGBotEnabled = *body.TGBot.Enabled
		}
		if body.TGBot.ChatID != nil {
			current.TGBotChatID = strings.TrimSpace(*body.TGBot.ChatID)
		}
		if body.TGBot.ClearToken {
			current.TGBotToken = ""
		} else if body.TGBot.Token != nil {
			incoming := strings.TrimSpace(*body.TGBot.Token)
			if !isNotifySecretPlaceholder(incoming, current.TGBotToken) {
				current.TGBotToken = incoming
			}
		}
	}

	if body.TGChannels != nil {
		cleaned := make([]TGChannelTarget, 0, len(*body.TGChannels))
		for _, ch := range *body.TGChannels {
			platform := strings.ToLower(strings.TrimSpace(ch.Platform))
			if platform == "" {
				platform = "tg"
			}
			types := make([]string, 0, len(ch.NotifyTypes))
			for _, t := range ch.NotifyTypes {
				if tt := strings.TrimSpace(t); tt != "" {
					types = append(types, tt)
				}
			}
			cleaned = append(cleaned, TGChannelTarget{
				ChatID:      strings.TrimSpace(ch.ChatID),
				Platform:    platform,
				NotifyTypes: types,
			})
		}
		current.TGChannels = cleaned
	}

	if body.WeCom != nil {
		if body.WeCom.Enabled != nil {
			current.WeComEnabled = *body.WeCom.Enabled
		}
		if body.WeCom.ClearWebhook {
			current.WeComWebhook = ""
		} else if body.WeCom.Webhook != nil {
			incoming := strings.TrimSpace(*body.WeCom.Webhook)
			if !isNotifySecretPlaceholder(incoming, current.WeComWebhook) {
				current.WeComWebhook = incoming
			}
		}
	}

	if s.mediahub == nil || s.mediahub.Writer == nil {
		mem := s.compatMemory()
		mem.mu.Lock()
		mem.channels = current
		mem.mu.Unlock()
	} else {
		if err := s.ensureRulesCompatSchema(ctx); err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"message": "保存渠道配置失败，请稍后重试",
			})
			return
		}
		rawBytes, _ := json.Marshal(current)
		if _, err := s.mediahub.Writer.ExecContext(ctx, `
			INSERT INTO notify_channels_config (id, config_json, updated_at)
			VALUES (1, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(id) DO UPDATE SET
				config_json = excluded.config_json,
				updated_at = CURRENT_TIMESTAMP
		`, string(rawBytes)); err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"message": "保存渠道配置失败，请稍后重试",
			})
			return
		}
	}

	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": "保存成功",
		"data":    sanitizeChannelsConfig(current),
	})
}

// GET /api/notify_rules/users
func (s *Service) handleGetNotifyRuleUsers(w http.ResponseWriter, r *http.Request) {
	users := make([]NotifyRuleUser, 0)
	seen := make(map[string]struct{})
	addUser := func(id, name string) {
		id = strings.TrimSpace(id)
		name = strings.TrimSpace(name)
		if id == "" {
			return
		}
		if name == "" {
			name = id
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		users = append(users, NotifyRuleUser{ID: id, Name: name})
	}

	if s.mediahub != nil && s.mediahub.Reader != nil {
		ctx := r.Context()
		// Try known user tables safely without failing if any table does not exist.
		queries := []string{
			`SELECT CAST(id AS TEXT), COALESCE(NULLIF(nickname, ''), username) FROM local_users ORDER BY id ASC`,
			`SELECT COALESCE(emby_user_id, ''), COALESCE(emby_username, '') FROM tg_user_bindings ORDER BY emby_username ASC`,
			`SELECT COALESCE(user_id, ''), COALESCE(NULLIF(remark, ''), user_id) FROM users_meta ORDER BY user_id ASC`,
		}
		for _, q := range queries {
			rows, err := s.mediahub.Reader.QueryContext(ctx, q)
			if err != nil {
				continue
			}
			for rows.Next() {
				var uid, uname string
				if rows.Scan(&uid, &uname) == nil {
					addUser(uid, uname)
				}
			}
			_ = rows.Close()
		}
	}

	sort.Slice(users, func(i, j int) bool {
		return strings.ToLower(users[i].Name) < strings.ToLower(users[j].Name)
	})

	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    users,
	})
}

func (s *Service) loadNotifyMutes(ctx context.Context) (NotifyMutesPayload, error) {
	out := NotifyMutesPayload{
		Playback: []string{},
		Login:    []string{},
	}
	if s.mediahub == nil || s.mediahub.Reader == nil {
		mem := s.compatMemory()
		mem.mu.RLock()
		out.Playback = append(out.Playback, mem.mutes.Playback...)
		out.Login = append(out.Login, mem.mutes.Login...)
		mem.mu.RUnlock()
		return out, nil
	}
	if err := s.ensureRulesCompatSchema(ctx); err != nil {
		return out, err
	}
	rows, err := s.mediahub.Reader.QueryContext(ctx, `SELECT user_id, event_type FROM bot_notify_mutes ORDER BY user_id ASC`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, evType string
		if rows.Scan(&uid, &evType) != nil {
			continue
		}
		uid = strings.TrimSpace(uid)
		if uid == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(evType)) {
		case "playback":
			out.Playback = append(out.Playback, uid)
		case "login":
			out.Login = append(out.Login, uid)
		}
	}
	return out, nil
}

// GET /api/notify_rules/mutes
func (s *Service) handleGetNotifyMutes(w http.ResponseWriter, r *http.Request) {
	mutes, err := s.loadNotifyMutes(r.Context())
	if err != nil {
		writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"success": false,
			"msg":     "操作失败，请查看日志",
		})
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    mutes,
	})
}

// POST /api/notify_rules/mutes
func (s *Service) handleSaveNotifyMutes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Playback []string `json:"playback"`
		Login    []string `json:"login"`
	}
	if err := decodeNotifyJSONBody(r, &body); err != nil {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"success": false,
			"msg":     "无效的请求体",
		})
		return
	}

	playback := dedupeTrimmedStrings(body.Playback)
	login := dedupeTrimmedStrings(body.Login)

	ctx := r.Context()
	if s.mediahub == nil || s.mediahub.Writer == nil {
		mem := s.compatMemory()
		mem.mu.Lock()
		mem.mutes = NotifyMutesPayload{Playback: playback, Login: login}
		mem.mu.Unlock()
	} else {
		if err := s.ensureRulesCompatSchema(ctx); err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"msg":     "操作失败，请查看日志",
			})
			return
		}
		tx, err := s.mediahub.Writer.BeginTx(ctx, nil)
		if err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"msg":     "操作失败，请查看日志",
			})
			return
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bot_notify_mutes`); err != nil {
			_ = tx.Rollback()
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"msg":     "操作失败，请查看日志",
			})
			return
		}
		for _, uid := range playback {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO bot_notify_mutes (user_id, event_type) VALUES (?, 'playback')`, uid); err != nil {
				_ = tx.Rollback()
				writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
					"status":  "error",
					"success": false,
					"msg":     "操作失败，请查看日志",
				})
				return
			}
		}
		for _, uid := range login {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO bot_notify_mutes (user_id, event_type) VALUES (?, 'login')`, uid); err != nil {
				_ = tx.Rollback()
				writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
					"status":  "error",
					"success": false,
					"msg":     "操作失败，请查看日志",
				})
				return
			}
		}
		if err := tx.Commit(); err != nil {
			writeNotifyJSON(w, http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"success": false,
				"msg":     "操作失败，请查看日志",
			})
			return
		}
	}

	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"msg":     "降噪规则保存成功！新规即刻生效。",
		"message": "降噪规则保存成功！新规即刻生效。",
		"data": NotifyMutesPayload{
			Playback: playback,
			Login:    login,
		},
	})
}

// ---------------- Helpers ----------------

func decodeNotifyJSONBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return io.EOF
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > (1<<20) || len(strings.TrimSpace(string(raw))) == 0 {
		return io.ErrUnexpectedEOF
	}
	return json.Unmarshal(raw, dst)
}

func parseFlexBool(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case float64:
		return val != 0
	case int:
		return val != 0
	case int64:
		return val != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(val))
		return s == "1" || s == "true" || s == "yes" || s == "on"
	default:
		return false
	}
}

func extractStringSlice(v any) []string {
	out := make([]string, 0)
	switch sl := v.(type) {
	case []any:
		for _, item := range sl {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
	case []string:
		for _, s := range sl {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func dedupeTrimmedStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func maskNotifySecret(plain string) string {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= 8 {
		return "****"
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}

func isNotifySecretPlaceholder(incoming, existingPlain string) bool {
	trimmed := strings.TrimSpace(incoming)
	if trimmed == "" {
		return true
	}
	if strings.Contains(trimmed, "****") || trimmed == "***" || trimmed == "__KEEP__" || trimmed == logx.RedactedValue {
		return true
	}
	if strings.Trim(trimmed, "*•") == "" {
		return true
	}
	if existingPlain != "" && trimmed == maskNotifySecret(existingPlain) {
		return true
	}
	return false
}
