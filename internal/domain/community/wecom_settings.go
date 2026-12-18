package community

import (
	"context"
	"strconv"
	"strings"

	"mediahub-go/internal/gateway/wecom"
)

type WeComCallbackSettings struct {
	Enabled    bool
	Token      string
	AESKey     string
	AdminUsers string
	App        WeComAppSettings
}

type WeComAppSettings struct {
	CorpID  string
	Secret  string
	AgentID string
	BaseURL string
}

// WeComCallbackConfig reads the same effective settings the admin sees.
func (s *Service) WeComCallbackConfig(ctx context.Context) (WeComCallbackSettings, error) {
	raw, err := s.loadRawBotSettings(ctx)
	if err != nil {
		return WeComCallbackSettings{}, err
	}
	return wecomCallbackSettings(raw), nil
}

func wecomCallbackSettings(raw map[string]any) WeComCallbackSettings {
	get := func(key string) string { return strings.TrimSpace(anyToString(raw[key])) }
	return WeComCallbackSettings{
		Enabled:    anyToBool(raw["wecom_callback_enabled"], false),
		Token:      get("wecom_callback_token"),
		AESKey:     get("wecom_callback_aes_key"),
		AdminUsers: get("wecom_admin_users"),
		App: WeComAppSettings{
			CorpID:  get("wecom_corpid"),
			Secret:  get("wecom_corpsecret"),
			AgentID: get("wecom_agentid"),
			BaseURL: get("wecom_proxy_url"),
		},
	}
}

func (cfg WeComCallbackSettings) invalidFields() []string {
	var invalid []string
	if cfg.App.CorpID == "" {
		invalid = append(invalid, "CorpID（wecom_corpid）")
	}
	if id, err := strconv.Atoi(cfg.App.AgentID); err != nil || id <= 0 || strconv.Itoa(id) != cfg.App.AgentID {
		invalid = append(invalid, "AgentID（wecom_agentid，须为正整数）")
	}
	if cfg.App.Secret == "" {
		invalid = append(invalid, "应用 Secret（wecom_corpsecret）")
	}
	if cfg.Token == "" {
		invalid = append(invalid, "Token（wecom_callback_token）")
	}
	if !wecom.ValidCallbackAESKey(cfg.AESKey) {
		invalid = append(invalid, "EncodingAESKey（wecom_callback_aes_key，须为 43 位有效 Base64）")
	}
	hasAdmin, badAdmin := false, false
	for _, id := range strings.Split(cfg.AdminUsers, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			hasAdmin = true
			badAdmin = badAdmin || !wecom.ValidCallbackUserID(id)
		}
	}
	if !hasAdmin || badAdmin {
		invalid = append(invalid, "管理员 UserID（wecom_admin_users，填写有效 UserID，多个用英文逗号分隔）")
	}
	return invalid
}
