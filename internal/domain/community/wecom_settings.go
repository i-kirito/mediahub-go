package community

import (
	"context"
	"strings"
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
	}, nil
}
