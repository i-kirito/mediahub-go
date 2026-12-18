package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWeComCallbackConfigLoadAndRedaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"wecom_callback_enabled":true,"wecom_callback_token":"fixture-file-token",
		"wecom_callback_aes_key":"fixture-file-aes-key","wecom_admin_users":"alice,bob"}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"MH_CONFIG_FILE": path, "WECOM_CALLBACK_ENABLED": "false",
		"WECOM_CALLBACK_TOKEN": "fixture-env-token", "WECOM_ADMIN_USERS": "",
	}
	cfg, err := LoadWithLookup(func(key string) (string, bool) { v, ok := env[key]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WeComCallbackEnabled || cfg.WeComCallbackToken != "fixture-env-token" ||
		cfg.WeComCallbackAESKey != "fixture-file-aes-key" || cfg.WeComAdminUsers != "" {
		t.Fatal("expected environment overrides and JSON fallback")
	}
	summary, err := json.Marshal(cfg.RedactedSummary())
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{cfg.WeComCallbackToken, cfg.WeComCallbackAESKey, "fixture-file-token"} {
		if strings.Contains(string(summary), value) {
			t.Fatal("config summary leaked callback credentials")
		}
	}
}
