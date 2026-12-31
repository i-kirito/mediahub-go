package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadLegacyConfigAndEnvOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	dataDir := filepath.Join(tmp, "data")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	legacy := `{
		"emby_host": "http://192.168.1.100:8096",
		"emby_public_url": "[{\"name\":\"备\",\"url\":\"https://emby2.example.com\",\"is_main\":false},{\"name\":\"主\",\"url\":\"https://emby.example.com\",\"is_main\":true}]",
		"emby_api_key": "legacy-secret-emby-key",
		"tmdb_api_key": "legacy-tmdb-key",
		"cloud115_cookie": "UID=1;CID=secret-115",
		"wecom_webhook": "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=secret-wecom-key",
		"webhook_token": "legacy-secret-webhook-token",
		"proxy_url": "http://proxyuser:proxypass@127.0.0.1:7890",
		"wecom_proxy_url": "http://wcuser:wcpass@127.0.0.1:7891",
		"library_notify_blocked_library_ids": ["lib-cospuri", "lib-blocked"],
		"playback_notify_excluded_library_ids": ["lib-private"],
		"library_notify_mosaic_library_ids": ["lib-mosaic"],
		"local_auth_enabled": true,
		"local_admin_username": "admin",
		"local_admin_password": "legacy-admin-password",
		"go_takeover_prefixes": ["/api/auth", "api/ops"],
		"excluded_libraries": ["Cospuri"],
		"custom_plugin_flag": "kept-intact",
		"nested_plugin_block": {
			"custom_token": "hidden-nested-token",
			"safe_label": "ok-visible"
		}
	}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	routesYAML := "takeover_prefixes:\n  - /api/analytics\n  - /api/library\n"
	routesPath := filepath.Join(cfgDir, "routes.yaml")
	if err := os.WriteFile(routesPath, []byte(routesYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"MH_CONFIG_DIR":              cfgDir,
		"MH_DATA_DIR":                dataDir,
		"MH_ROUTES_FILE":             routesPath,
		"MH_ROUTES_RELOAD_INTERVAL":  "3s",
		"MH_PORT":                    "10327",
		"MH_PORTAL_LISTEN":           "127.0.0.1:10308",
		"MH_LEGACY_UPSTREAM":         "http://127.0.0.1:10307",
		"MH_EDGE_LISTEN":             ":10318",
		"MH_EDGE_UPSTREAM":           "127.0.0.1:10308",
		"MH_EDGE_TRUSTED":            "127.0.0.1/32,::1/128",
		"MH_EDGE_HEADER_TIMEOUT":                   "5",
		"MH_WEBHOOK_BRIDGE_LISTEN":                 "127.0.0.1:10319",
		"MH_STATUS_ALLOW_REMOTE":                   "true",
		"MH_NOTIFY_DRY_RUN":                        "true",
		"EP_WEBHOOK_TOKEN":                         "override-secret-webhook-token",
		"EP_LIBRARY_NOTIFY_EPISODE_QUIET_SECONDS":  "420",
		"EP_LIBRARY_NOTIFY_DELETE_AFTER_SECONDS":   "900",
		"EP_PLAYBACK_DB_SOURCE":                    "/emby-data/custom_playback.db",
		"EP_PLAYBACK_DB_SNAPSHOT":                  filepath.Join(dataDir, "custom.snapshot.db"),
		"EP_PLAYBACK_DB_SNAPSHOT_INTERVAL":         "45s",
		"MH_TEMPLATES_DIR":                         "/app/templates",
		"MH_STATIC_DIRS":                           "/app/overlay/static,/app/static",
		"MH_CHANGELOG_PATH":                        "/app/CHANGELOG.md",
		"EP_SYSTEM_DB":                             "/data/system.db",
		"EMBY_API_KEY":               "override-secret-emby-key",
		"MH_CLOUD115_BATCH_SIZE":     "8",
		"MH_CLOUD115_BATCH_COOLDOWN": "90s",
	}

	cfg, err := LoadWithLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("LoadWithLookup failed: %v", err)
	}

	if !cfg.ConfigLoaded {
		t.Fatal("expected ConfigLoaded=true")
	}
	if cfg.Port != 10327 {
		t.Fatalf("expected port 10327, got %d", cfg.Port)
	}
	if cfg.EdgeListen != ":10318" || cfg.WebhookBridgeListen != "127.0.0.1:10319" {
		t.Fatalf("unexpected edge/bridge listen: %q / %q", cfg.EdgeListen, cfg.WebhookBridgeListen)
	}
	if !cfg.NotifyDryRun || cfg.WebhookToken != "override-secret-webhook-token" {
		t.Fatalf("unexpected notify/webhook config: dryRun=%v tokenSet=%v", cfg.NotifyDryRun, cfg.WebhookToken != "")
	}
	if cfg.EpisodeDebounceSeconds != 420 || cfg.NotifyDeleteAfterSeconds != 900 {
		t.Fatalf("unexpected notify timings: debounce=%d deleteAfter=%d", cfg.EpisodeDebounceSeconds, cfg.NotifyDeleteAfterSeconds)
	}
	if len(cfg.LibraryNotifyBlockedIDs) != 2 || len(cfg.PlaybackNotifyExcludedIDs) != 1 || len(cfg.LibraryNotifyMosaicIDs) != 1 {
		t.Fatalf("unexpected library filter IDs: blocked=%v excluded=%v mosaic=%v", cfg.LibraryNotifyBlockedIDs, cfg.PlaybackNotifyExcludedIDs, cfg.LibraryNotifyMosaicIDs)
	}
	if cfg.PlaybackDBSource != "/emby-data/custom_playback.db" || cfg.PlaybackSnapshotInterval != 45*time.Second {
		t.Fatalf("unexpected playback db config: src=%q interval=%s", cfg.PlaybackDBSource, cfg.PlaybackSnapshotInterval)
	}
	if cfg.TemplatesDir != "/app/templates" || len(cfg.StaticDirs) != 2 || cfg.ChangelogPath != "/app/CHANGELOG.md" {
		t.Fatalf("unexpected web asset config: tpl=%q static=%v changelog=%q", cfg.TemplatesDir, cfg.StaticDirs, cfg.ChangelogPath)
	}
	if cfg.PortalListen != "127.0.0.1:10308" || cfg.EdgeUpstream != "127.0.0.1:10308" {
		t.Fatalf("unexpected portal/edge upstream: %q / %q", cfg.PortalListen, cfg.EdgeUpstream)
	}
	if cfg.EdgeHeaderTimeout != 5*time.Second || cfg.RoutesReloadInterval != 3*time.Second || !cfg.StatusAllowRemote {
		t.Fatalf("unexpected timeout/reload/status flags: %v / %v / %v", cfg.EdgeHeaderTimeout, cfg.RoutesReloadInterval, cfg.StatusAllowRemote)
	}
	if cfg.SystemDBPath != "/data/system.db" {
		t.Fatalf("expected EP_SYSTEM_DB=/data/system.db, got %q", cfg.SystemDBPath)
	}
	if cfg.EmbyAPIKey != "override-secret-emby-key" {
		t.Fatalf("expected env override for EMBY_API_KEY")
	}
	if cfg.EmbyPublicURL != "https://emby.example.com" {
		t.Fatalf("expected main URL extracted from emby_public_url JSON array, got %q", cfg.EmbyPublicURL)
	}
	if cfg.Cloud115BatchSize != 8 || cfg.Cloud115BatchCooldown != 90*time.Second {
		t.Fatalf("unexpected 115 batch settings: %d / %s", cfg.Cloud115BatchSize, cfg.Cloud115BatchCooldown)
	}
	if len(cfg.TakeoverPrefixes) != 2 || cfg.TakeoverPrefixes[0] != "/api/analytics" {
		t.Fatalf("expected routes.yaml takeover prefixes, got %#v", cfg.TakeoverPrefixes)
	}
	if cfg.Raw["custom_plugin_flag"] != "kept-intact" {
		t.Fatalf("expected unknown legacy key preserved in Raw, got %#v", cfg.Raw["custom_plugin_flag"])
	}

	// Verify RedactedSummary leaks ZERO secrets.
	summaryBytes, err := json.Marshal(cfg.RedactedSummary())
	if err != nil {
		t.Fatalf("marshal RedactedSummary: %v", err)
	}
	summaryStr := string(summaryBytes)
	secrets := []string{
		"legacy-secret-emby-key",
		"override-secret-emby-key",
		"legacy-tmdb-key",
		"UID=1;CID=secret-115",
		"secret-wecom-key",
		"legacy-secret-webhook-token",
		"override-secret-webhook-token",
		"proxypass",
		"wcpass",
		"legacy-admin-password",
		"hidden-nested-token",
	}
	for _, s := range secrets {
		if strings.Contains(summaryStr, s) {
			t.Fatalf("RedactedSummary leaked secret %q: %s", s, summaryStr)
		}
	}
	if !strings.Contains(summaryStr, "ok-visible") {
		t.Fatalf("expected non-secret nested value to remain visible in summary: %s", summaryStr)
	}
	if !strings.Contains(summaryStr, `"webhook_bridge_listen":"127.0.0.1:10319"`) {
		t.Fatalf("expected webhook_bridge_listen to remain unredacted in summary: %s", summaryStr)
	}
	// Verify MH_LEGACY_UPSTREAM=none disables legacy upstream cleanly for standalone Stage 4 production mode.
	standaloneCfg, err := LoadWithLookup(func(k string) (string, bool) {
		if k == "MH_LEGACY_UPSTREAM" {
			return "none", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("LoadWithLookup(MH_LEGACY_UPSTREAM=none): %v", err)
	}
	if standaloneCfg.LegacyUpstream != "" {
		t.Fatalf("expected empty LegacyUpstream for MH_LEGACY_UPSTREAM=none, got %q", standaloneCfg.LegacyUpstream)
	}
}

func TestLoadCMSBindingAndCredentialEnvOverrides(t *testing.T) {
	tmp := t.TempDir()
	bindingPath := filepath.Join(tmp, "cms-binding.json")
	if err := os.WriteFile(bindingPath, []byte(`{"cms_base_url":"http://127.0.0.1:9527","cms_username":"cmsadmin","cms_password":"secret-cms-bind-pass"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_CONFIG_DIR":
			return tmp, true
		case "CLOUD115_COOKIE":
			return "UID=1;CID=env115secret", true
		case "QUARK_COOKIE":
			return "__pus=envquarksecret", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("LoadWithLookup: %v", err)
	}
	if cfg.CMSURL != "http://127.0.0.1:9527" || cfg.CMSUsername != "cmsadmin" || cfg.CMSPassword != "secret-cms-bind-pass" {
		t.Fatalf("unexpected CMS binding load: url=%q user=%q hasPass=%v", cfg.CMSURL, cfg.CMSUsername, cfg.CMSPassword != "")
	}
	if cfg.Cloud115Cookie != "UID=1;CID=env115secret" || cfg.QuarkCookie != "__pus=envquarksecret" {
		t.Fatalf("expected CLOUD115_COOKIE and QUARK_COOKIE env overrides")
	}
	sumBytes, _ := json.Marshal(cfg.RedactedSummary())
	sumStr := string(sumBytes)
	for _, s := range []string{"secret-cms-bind-pass", "env115secret", "envquarksecret"} {
		if strings.Contains(sumStr, s) {
			t.Fatalf("RedactedSummary leaked secret %q", s)
		}
	}
	sp := cfg.RedactedSummary()["secrets_present"].(map[string]bool)
	if !sp["cms_credentials"] || !sp["cms_password"] || !sp["cloud115_cookie"] || !sp["quark_cookie"] {
		t.Fatalf("expected secrets_present true for cms/115/quark, got %+v", sp)
	}
}

func TestLoadDefaultsWhenConfigMissing(t *testing.T) {
	tmp := t.TempDir()
	cfg, err := LoadWithLookup(func(k string) (string, bool) {
		if k == "MH_CONFIG_DIR" {
			return filepath.Join(tmp, "nonexistent"), true
		}
		if k == "MH_DATA_DIR" {
			return filepath.Join(tmp, "data"), true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("expected missing config.json to fall back to defaults, got error: %v", err)
	}
	if cfg.ConfigLoaded {
		t.Fatal("expected ConfigLoaded=false when config.json does not exist")
	}
	if cfg.Port != DefaultPort {
		t.Fatalf("expected default port %d, got %d", DefaultPort, cfg.Port)
	}
	if cfg.LegacyUpstream != DefaultLegacyUpstream {
		t.Fatalf("expected default upstream %q, got %q", DefaultLegacyUpstream, cfg.LegacyUpstream)
	}
	if cfg.EdgeUpstream != DefaultEdgeUpstream || cfg.EdgeHeaderTimeout != DefaultEdgeHeaderTimeout {
		t.Fatalf("unexpected edge defaults: %q / %v", cfg.EdgeUpstream, cfg.EdgeHeaderTimeout)
	}
	if cfg.RoutesReloadInterval != DefaultRoutesReloadInterval || cfg.StatusAllowRemote {
		t.Fatalf("unexpected reload/status defaults: %v / %v", cfg.RoutesReloadInterval, cfg.StatusAllowRemote)
	}
	if cfg.NotifyDryRun {
		t.Fatal("expected NotifyDryRun default false")
	}
	if cfg.EpisodeDebounceSeconds != DefaultEpisodeDebounceSeconds || cfg.NotifyDeleteAfterSeconds != DefaultNotifyDeleteAfterSeconds {
		t.Fatalf("unexpected default notify timings: %d / %d", cfg.EpisodeDebounceSeconds, cfg.NotifyDeleteAfterSeconds)
	}
	if cfg.PlaybackDBSource != DefaultPlaybackDBSource || cfg.PlaybackSnapshotInterval != DefaultPlaybackSnapshotInterval {
		t.Fatalf("unexpected default playback settings: %q / %s", cfg.PlaybackDBSource, cfg.PlaybackSnapshotInterval)
	}
	wantSnap := filepath.Join(tmp, "data", "playback-reporting.snapshot.db")
	if cfg.PlaybackSnapshotPath != wantSnap {
		t.Fatalf("expected default PlaybackSnapshotPath %q, got %q", wantSnap, cfg.PlaybackSnapshotPath)
	}
}

func TestWebhookBridgeLoopbackValidationAndTakeoverAlias(t *testing.T) {
	tmp := t.TempDir()

	// Valid loopback addresses must pass.
	for _, addr := range []string{"127.0.0.1:10309", "[::1]:10309", "localhost:10309"} {
		cfg, err := LoadWithLookup(func(k string) (string, bool) {
			switch k {
			case "MH_DATA_DIR", "MH_CONFIG_DIR":
				return tmp, true
			case "MH_WEBHOOK_BRIDGE_LISTEN":
				return addr, true
			case "MH_GO_TAKEOVER_PREFIXES":
				return "/api/stats,/api/notify", true
			default:
				return "", false
			}
		})
		if err != nil {
			t.Fatalf("expected loopback addr %q to be accepted, got error: %v", addr, err)
		}
		if len(cfg.TakeoverPrefixes) != 2 || cfg.TakeoverPrefixes[0] != "/api/stats" {
			t.Fatalf("expected MH_GO_TAKEOVER_PREFIXES parsed, got %#v", cfg.TakeoverPrefixes)
		}
	}

	// Non-loopback / wildcard addresses must be rejected.
	for _, badAddr := range []string{":10309", "0.0.0.0:10309", "[::]:10309", "192.168.1.100:10309", "mediahub.local:10309", "127.0.0.1"} {
		_, err := LoadWithLookup(func(k string) (string, bool) {
			switch k {
			case "MH_DATA_DIR", "MH_CONFIG_DIR":
				return tmp, true
			case "MH_WEBHOOK_BRIDGE_LISTEN":
				return badAddr, true
			default:
				return "", false
			}
		})
		if err == nil {
			t.Fatalf("expected non-loopback addr %q to fail validation", badAddr)
		}
	}
}

func TestEdgeValidationRejectsEmptyOrInvalidTrustedCIDR(t *testing.T) {
	tmp := t.TempDir()
	// 1. Edge enabled without MH_EDGE_TRUSTED must fail.
	_, err := LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return tmp, true
		case "MH_CONFIG_DIR":
			return tmp, true
		case "MH_EDGE_LISTEN":
			return "127.0.0.2:19298", true
		default:
			return "", false
		}
	})
	if err == nil {
		t.Fatal("expected error when MH_EDGE_LISTEN is set without MH_EDGE_TRUSTED")
	}

	// 2. Edge enabled with malformed CIDR must fail.
	_, err = LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return tmp, true
		case "MH_CONFIG_DIR":
			return tmp, true
		case "MH_EDGE_LISTEN":
			return "127.0.0.2:19298", true
		case "MH_EDGE_TRUSTED":
			return "not-a-cidr", true
		default:
			return "", false
		}
	})
	if err == nil {
		t.Fatal("expected error when MH_EDGE_TRUSTED contains invalid CIDR")
	}

	// 3. MH_ROUTES_RELOAD_INTERVAL out of [1s, 5s] must fail.
	_, err = LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return tmp, true
		case "MH_CONFIG_DIR":
			return tmp, true
		case "MH_ROUTES_RELOAD_INTERVAL":
			return "10s", true
		default:
			return "", false
		}
	})
	if err == nil {
		t.Fatal("expected error when MH_ROUTES_RELOAD_INTERVAL exceeds 5s")
	}
}

func TestLoadFBZBridgeConfigAndRedaction(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	legacy := `{
		"fbz_bridge_url": "http://bridgeuser:legacy-bridge-pass@127.0.0.1:18781",
		"fbz_bridge_token": "legacy-secret-bridge-token"
	}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Load from legacy config.json
	cfgFromJSON, err := LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_CONFIG_DIR":
			return cfgDir, true
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("LoadWithLookup(json): %v", err)
	}
	if cfgFromJSON.FBZBridgeURL != "http://bridgeuser:legacy-bridge-pass@127.0.0.1:18781" {
		t.Fatalf("unexpected FBZBridgeURL from JSON: %q", cfgFromJSON.FBZBridgeURL)
	}
	if cfgFromJSON.FBZBridgeToken != "legacy-secret-bridge-token" {
		t.Fatalf("expected FBZBridgeToken loaded from JSON")
	}

	// 2. Environment variable overrides legacy JSON
	cfgFromEnv, err := LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_CONFIG_DIR":
			return cfgDir, true
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "FBZ_BRIDGE_URL":
			return "http://envuser:env-bridge-pass@127.0.0.1:18781", true
		case "FBZ_BRIDGE_TOKEN":
			return "env-override-bridge-token", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("LoadWithLookup(env): %v", err)
	}
	if cfgFromEnv.FBZBridgeURL != "http://envuser:env-bridge-pass@127.0.0.1:18781" {
		t.Fatalf("expected env override for FBZBridgeURL, got %q", cfgFromEnv.FBZBridgeURL)
	}
	if cfgFromEnv.FBZBridgeToken != "env-override-bridge-token" {
		t.Fatalf("expected env override for FBZBridgeToken")
	}

	// 3. RedactedSummary must expose fbz_bridge_configured=true, count fbz_bridge_token as sensitive,
	// and never leak tokens or URL credentials.
	summary := cfgFromEnv.RedactedSummary()
	if configured, ok := summary["fbz_bridge_configured"].(bool); !ok || !configured {
		t.Fatalf("expected fbz_bridge_configured=true, got %#v", summary["fbz_bridge_configured"])
	}
	if count, ok := summary["legacy_config_sensitive_key_count"].(int); !ok || count < 1 {
		t.Fatalf("expected fbz_bridge_token counted in legacy_config_sensitive_key_count, got %#v", summary["legacy_config_sensitive_key_count"])
	}
	sp, ok := summary["secrets_present"].(map[string]bool)
	if !ok || !sp["fbz_bridge_token"] {
		t.Fatalf("expected secrets_present[fbz_bridge_token]=true, got %#v", summary["secrets_present"])
	}

	sumBytes, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	sumStr := string(sumBytes)
	for _, secret := range []string{
		"legacy-secret-bridge-token",
		"env-override-bridge-token",
		"legacy-bridge-pass",
		"env-bridge-pass",
	} {
		if strings.Contains(sumStr, secret) {
			t.Fatalf("RedactedSummary leaked sensitive value %q: %s", secret, sumStr)
		}
	}
}
