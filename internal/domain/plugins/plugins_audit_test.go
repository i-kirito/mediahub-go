package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/quark"
)

func TestCloud115ConnectivityProbeAndClearSecret(t *testing.T) {
	mgr := openTestDB(t)
	drive := &fakeCloud115{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("audit-test-secret-key-32bytes!!!")),
		WithDryRun(false),
		WithCloud115Client(drive),
		WithCloud115RelayClientFactory(func(cookie string) cloud115.RelayWorkerClient {
			return &relayFallbackTestWorker{cookie: cookie}
		}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	saveRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"cookie":                "UID=synthetic_primary_cookie",
		"relay_offline_cookie":  "UID=synthetic_relay_cookie",
		"relay_offline_enabled": true,
		"folders":               "电影:1001,剧集:1002",
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save cloud115 config = %d body=%s", saveRec.Code, saveRec.Body.String())
	}
	if strings.Contains(saveRec.Body.String(), "synthetic_primary_cookie") || strings.Contains(saveRec.Body.String(), "synthetic_relay_cookie") {
		t.Fatalf("plaintext cookie leaked in save response: %s", saveRec.Body.String())
	}

	statusRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/cloud115/status", nil)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET cloud115/status = %d body=%s", statusRec.Code, statusRec.Body.String())
	}
	var st map[string]any
	if err := json.Unmarshal(statusRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st["has_cookie"] != true || st["relay_offline_active"] != true || st["relay_offline_configured"] != true {
		t.Fatalf("unexpected cloud115 status flags: %+v", st)
	}

	testRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/cloud115/test", map[string]any{"target": "all"})
	if testRec.Code != http.StatusOK {
		t.Fatalf("POST cloud115/test = %d body=%s", testRec.Code, testRec.Body.String())
	}
	var probe map[string]any
	if err := json.Unmarshal(testRec.Body.Bytes(), &probe); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	primary, _ := probe["primary"].(map[string]any)
	relay, _ := probe["relay"].(map[string]any)
	if primary == nil || primary["ok"] != true || relay == nil || relay["ok"] != true || relay["temp_dir_exists"] != true {
		t.Fatalf("unexpected probe response: %+v", probe)
	}

	// Explicit clear_relay_offline_cookie clears the stored relay secret while preserving primary cookie.
	clearRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"clear_relay_offline_cookie": true,
	})
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clear relay cookie = %d body=%s", clearRec.Code, clearRec.Body.String())
	}
	statusRec2 := doJSONReq(t, r, http.MethodGet, "/api/plugins/cloud115/status", nil)
	var st2 map[string]any
	_ = json.Unmarshal(statusRec2.Body.Bytes(), &st2)
	if st2["has_cookie"] != true || st2["relay_offline_configured"] != false || st2["relay_offline_active"] != false {
		t.Fatalf("expected relay cleared and primary preserved, got %+v", st2)
	}
}

func TestEmbyRestartFBZServerTypeAndServerSliceSecrets(t *testing.T) {
	mgr := openTestDB(t)
	emby := &fakeEmbyRestarter{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("audit-test-secret-key-32bytes!!!")),
		WithDryRun(false),
		WithEmbyRestarter(emby),
		WithServerTypeProvider(func(context.Context) string { return "fbz" }),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	stRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/emby_restart/status", nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET emby_restart/status = %d body=%s", stRec.Code, stRec.Body.String())
	}
	var st map[string]any
	_ = json.Unmarshal(stRec.Body.Bytes(), &st)
	if st["server_type"] != "fbz" || st["server_supported"] != false {
		t.Fatalf("expected fbz server_type & unsupported flag, got %+v", st)
	}

	// Live restart on default FBZ server must be rejected cleanly.
	trigRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/trigger", map[string]any{"dry_run": false})
	if trigRec.Code != http.StatusBadRequest || emby.restartCalls.Load() != 0 {
		t.Fatalf("expected FBZ live default restart rejected (400), got %d calls=%d body=%s", trigRec.Code, emby.restartCalls.Load(), trigRec.Body.String())
	}

	// Slice-of-maps server api_key encryption, redaction, and preserve-on-edit.
	saveRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/config", map[string]any{
		"servers": []any{
			map[string]any{"name": "Main", "host": "http://emby.local:8096", "api_key": "synthetic-server-api-key-123"},
		},
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save servers = %d body=%s", saveRec.Code, saveRec.Body.String())
	}
	if strings.Contains(saveRec.Body.String(), "synthetic-server-api-key-123") {
		t.Fatalf("server api_key leaked in config response: %s", saveRec.Body.String())
	}
	// Editing server name without sending api_key must preserve existing encrypted api_key.
	editRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/config", map[string]any{
		"servers": []any{
			map[string]any{"name": "Main-Renamed", "host": "http://emby.local:8096"},
		},
	})
	if editRec.Code != http.StatusOK {
		t.Fatalf("edit server without api_key = %d body=%s", editRec.Code, editRec.Body.String())
	}
	var editResp struct {
		Config struct {
			Servers []map[string]any `json:"servers"`
		} `json:"config"`
	}
	_ = json.Unmarshal(editRec.Body.Bytes(), &editResp)
	if len(editResp.Config.Servers) != 1 || editResp.Config.Servers[0]["has_api_key"] != true {
		t.Fatalf("expected preserved server api_key after edit, got %+v", editResp.Config.Servers)
	}
}

func TestNotifyTemplateAllVariableGroupsAndTestSend(t *testing.T) {
	mgr := openTestDB(t)
	notifier := &fakeNotifier{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithDryRun(false),
		WithNotifier(notifier),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	cfgRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/notify_template/config", nil)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET notify_template/config = %d body=%s", cfgRec.Code, cfgRec.Body.String())
	}
	var cfgResp struct {
		Data struct {
			Schema []map[string]any `json:"schema"`
		} `json:"data"`
	}
	_ = json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp)
	textareaWithGroups := 0
	for _, f := range cfgResp.Data.Schema {
		if f["type"] == "textarea" {
			groups, _ := f["variable_groups"].([]any)
			defTpl, _ := f["default_template"].(string)
			if len(groups) > 0 && strings.TrimSpace(defTpl) != "" {
				textareaWithGroups++
			}
		}
	}
	if textareaWithGroups != 5 {
		t.Fatalf("expected all 5 notify_template textareas to expose variable_groups and default_template, got %d", textareaWithGroups)
	}

	testRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/notify_template/test", map[string]any{
		"template_key":  "playback_start",
		"template_text": "▶️ {username} 正在播放 {title}",
		"dry_run":       false,
	})
	if testRec.Code != http.StatusOK || notifier.count() != 1 {
		t.Fatalf("expected notify_template test send to deliver once, code=%d count=%d body=%s", testRec.Code, notifier.count(), testRec.Body.String())
	}
}

func TestViewReportDynamicLibrariesAndAllPosterThemes(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithLibraryLister(func(context.Context) ([]map[string]any, error) {
			return []map[string]any{
				{"id": "lib-1", "name": "4K 电影"},
				{"id": "lib-2", "name": "日漫番剧"},
			}, nil
		}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	cfgRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/view_report/config", nil)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET view_report/config = %d", cfgRec.Code)
	}
	if !strings.Contains(cfgRec.Body.String(), "4K 电影") || !strings.Contains(cfgRec.Body.String(), "日漫番剧") {
		t.Fatalf("expected dynamic libraries in view_report schema: %s", cfgRec.Body.String())
	}

	// CSV string multiselect save must normalize cleanly into slice.
	saveRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/view_report/config", map[string]any{
		"exclude_types":     "Audio, Book",
		"exclude_libraries": "lib-1,lib-2",
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST view_report/config = %d body=%s", saveRec.Code, saveRec.Body.String())
	}

	for _, theme := range []string{"aurora", "editorial", "theater", "ticket", "cinema", "waterfall", "grid", "list", "poster", "neon", "sunset", "ocean", "forest"} {
		rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/view_report/preview/daily/poster?theme="+theme, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "image/png") || rec.Body.Len() < 100 {
			t.Fatalf("poster theme %q failed: code=%d ct=%q len=%d", theme, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
	}
}

func TestUserBackupIncrementModeCompatAndRetiredPluginsNoPanel(t *testing.T) {
	mgr := openTestDB(t)
	users := &fakeUserDir{
		users: []ManagedUser{{UserID: "u1", Username: "alice", Enabled: true}},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithBackupDir(t.TempDir()),
		WithDryRun(false),
		WithUserDirectory(users),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	// Export then restore with legacy mode="increment" + confirm=true.
	expRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/create", map[string]any{"format": "json"})
	if expRec.Code != http.StatusOK {
		t.Fatalf("export backup = %d body=%s", expRec.Code, expRec.Body.String())
	}
	var exp struct {
		Backup BackupFileInfo `json:"backup"`
	}
	_ = json.Unmarshal(expRec.Body.Bytes(), &exp)

	// Missing confirm must still fail with 400 when dry_run=false.
	noConfirm := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
		"filename": exp.Backup.Filename,
		"mode":     "increment",
		"dry_run":  false,
	})
	if noConfirm.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without confirm, got %d body=%s", noConfirm.Code, noConfirm.Body.String())
	}

	okRestore := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
		"filename": exp.Backup.Filename,
		"mode":     "increment",
		"confirm":  true,
		"dry_run":  false,
	})
	if okRestore.Code != http.StatusOK {
		t.Fatalf("expected 200 restoring with mode=increment & confirm=true, got %d body=%s", okRestore.Code, okRestore.Body.String())
	}

	// Retired plugins (re0_to_fcloudpan, smart_collections) must never advertise a panel or allow enable/config write.
	listRec := doJSONReq(t, r, http.MethodGet, "/api/plugins", nil)
	var list struct {
		Data []PluginDefinition `json:"data"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &list)
	for _, p := range list.Data {
		if p.ID == "re0_to_fcloudpan" || p.ID == "smart_collections" {
			if !p.Retired || p.Enabled || p.HasPanel || p.Panel != nil {
				t.Fatalf("retired plugin %s must have retired=true enabled=false panel=nil, got %+v", p.ID, p)
			}
		}
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/re0_to_fcloudpan/config", map[string]any{"retired": false}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 saving retired re0_to_fcloudpan config, got %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/aiying/transfer", map[string]any{"slug": "invalid"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid aiying transfer slug, got %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/aiying/transfer", map[string]any{"slug": "aiying:expired"}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on expired aiying transfer slug, got %d", rec.Code)
	}
}

type configurableDryRunNotifier struct {
	configured bool
	dryRun     bool
	calls      atomic.Int32
}

func (n *configurableDryRunNotifier) Configured() bool { return n.configured }
func (n *configurableDryRunNotifier) DryRun() bool     { return n.dryRun }
func (n *configurableDryRunNotifier) Send(_ context.Context, _ NotifyMessage) error {
	n.calls.Add(1)
	return nil
}

type customShareHDHive struct {
	shareURL    string
	unlockCalls atomic.Int32
}

func (h *customShareHDHive) Configured() bool { return true }
func (h *customShareHDHive) Search(_ context.Context, _ HDHiveSearchRequest) ([]HDHiveSearchItem, error) {
	return nil, nil
}
func (h *customShareHDHive) Checkin(_ context.Context, _, _ string) (*HDHiveCheckinOutcome, error) {
	return &HDHiveCheckinOutcome{Success: true}, nil
}
func (h *customShareHDHive) Unlock(_ context.Context, _ HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	h.unlockCalls.Add(1)
	return &HDHiveUnlockOutcome{
		Success:    true,
		ShareURL:   h.shareURL,
		PointsCost: 5,
		Message:    "unlocked",
	}, nil
}

func TestCloud115AndQuarkCookieObserverAndHydrateRuntimeCookies(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	secretKey := []byte("audit-r1-cookie-test-secret-32b!")

	c115 := cloud115.NewClient("", nil)
	qk := quark.NewClient("")
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey(secretKey),
		WithDryRun(false),
		WithCloud115CookieObserver(c115.SetCookie),
		WithQuarkCookieObserver(qk.SetCookie),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	if c115.Configured() || qk.Configured() {
		t.Fatalf("expected fresh clients unconfigured")
	}

	// Saving cloud115 & quark115 cookies hot-updates runtime clients immediately.
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"cookie": "UID=synthetic_hot_115",
	}); rec.Code != http.StatusOK {
		t.Fatalf("save cloud115 cookie = %d body=%s", rec.Code, rec.Body.String())
	}
	if !c115.Configured() {
		t.Fatalf("expected cloud115 client Configured() == true after SavePluginConfig")
	}

	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/config", map[string]any{
		"quark_cookie": "__pus=synthetic_hot_quark",
	}); rec.Code != http.StatusOK {
		t.Fatalf("save quark115 cookie = %d body=%s", rec.Code, rec.Body.String())
	}
	if !qk.Configured() {
		t.Fatalf("expected quark client Configured() == true after SavePluginConfig")
	}

	// Simulate restart: brand-new empty clients hydrated from encrypted enc:v1: DB rows.
	var received115, receivedQuark string
	c115Restart := cloud115.NewClient("", nil)
	qkRestart := quark.NewClient("")
	svcRestart := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey(secretKey),
		WithCloud115CookieObserver(func(c string) {
			received115 = c
			c115Restart.SetCookie(c)
		}),
		WithQuarkCookieObserver(func(c string) {
			receivedQuark = c
			qkRestart.SetCookie(c)
		}),
	)
	if err := svcRestart.EnsureSchema(ctx); err != nil {
		t.Fatalf("restart EnsureSchema: %v", err)
	}
	svcRestart.HydrateRuntimeCookies(ctx)
	if received115 != "UID=synthetic_hot_115" || !c115Restart.Configured() {
		t.Fatalf("expected decrypted cloud115 cookie after restart, got %q configured=%v", received115, c115Restart.Configured())
	}
	if receivedQuark != "__pus=synthetic_hot_quark" || !qkRestart.Configured() {
		t.Fatalf("expected decrypted quark cookie after restart, got %q configured=%v", receivedQuark, qkRestart.Configured())
	}

	// Clearing cookies hot-updates runtime clients back to unconfigured.
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"clear_cookie": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("clear cloud115 cookie = %d body=%s", rec.Code, rec.Body.String())
	}
	if c115.Configured() {
		t.Fatalf("expected cloud115 client Configured() == false after clear_cookie")
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/config", map[string]any{
		"clear_quark_cookie": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("clear quark115 cookie = %d body=%s", rec.Code, rec.Body.String())
	}
	if qk.Configured() {
		t.Fatalf("expected quark client Configured() == false after clear_quark_cookie")
	}

	// Empty DB seed must NOT overwrite an existing startup environment cookie during HydrateRuntimeCookies.
	envClient115 := cloud115.NewClient("UID=synthetic_env_115", nil)
	envClientQuark := quark.NewClient("__pus=synthetic_env_quark")
	svcEnv := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey(secretKey),
		WithCloud115CookieObserver(envClient115.SetCookie),
		WithQuarkCookieObserver(envClientQuark.SetCookie),
	)
	svcEnv.HydrateRuntimeCookies(ctx)
	if !envClient115.Configured() || !envClientQuark.Configured() {
		t.Fatalf("HydrateRuntimeCookies overwrote startup env cookies with empty DB seed")
	}

	// Verify cloud115 config schema exposes dry_run toggle with default true.
	cfgRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/cloud115/config", nil)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET cloud115/config = %d body=%s", cfgRec.Code, cfgRec.Body.String())
	}
	var cfgResp struct {
		Data struct {
			Schema []map[string]any `json:"schema"`
		} `json:"data"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode cloud115 schema: %v", err)
	}
	foundDryRun := false
	for _, field := range cfgResp.Data.Schema {
		if field["key"] == "dry_run" && field["type"] == "toggle" && field["default"] == true {
			foundDryRun = true
			break
		}
	}
	if !foundDryRun {
		t.Fatalf("expected cloud115 schema to expose dry_run toggle defaulting to true, got %+v", cfgResp.Data.Schema)
	}
}

func TestEmbyRestartCustomServersUnderFBZSingleAndBatch(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	var srv1Tokens, srv2Tokens []string
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/System/Restart" {
			mu.Lock()
			srv1Tokens = append(srv1Tokens, r.Header.Get("X-Emby-Token"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/System/Restart" {
			mu.Lock()
			srv2Tokens = append(srv2Tokens, r.Header.Get("X-Emby-Token"))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv2.Close()

	defaultEmby := &fakeEmbyRestarter{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("audit-r1-emby-test-secret-32byte")),
		WithDryRun(false),
		WithEmbyRestarter(defaultEmby),
		WithEmbyRestartHTTPClient(srv1.Client()),
		WithServerTypeProvider(func(context.Context) string { return "fbz" }),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	// Without custom servers, default FBZ live restart is still blocked with 400.
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/trigger", map[string]any{"dry_run": false}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on FBZ default restart with no custom servers, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Save two encrypted custom Emby/Jellyfin servers.
	saveRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/config", map[string]any{
		"servers": []any{
			map[string]any{"name": "Emby-Node-A", "host": srv1.URL, "api_key": "synthetic-emby-token-alpha"},
			map[string]any{"name": "Jellyfin-Node-B", "host": srv2.URL, "api_key": "synthetic-emby-token-beta"},
		},
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save custom servers = %d body=%s", saveRec.Code, saveRec.Body.String())
	}

	// Single custom server live restart under FBZ must decrypt api_key and hit srv1 only.
	singleRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/restart_single", map[string]any{
		"index":   0,
		"dry_run": false,
	})
	if singleRec.Code != http.StatusOK {
		t.Fatalf("restart_single = %d body=%s", singleRec.Code, singleRec.Body.String())
	}
	if defaultEmby.restartCalls.Load() != 0 {
		t.Fatalf("default EmbyRestarter must not be called for custom server restart")
	}
	mu.Lock()
	if len(srv1Tokens) != 1 || srv1Tokens[0] != "synthetic-emby-token-alpha" || len(srv2Tokens) != 0 {
		mu.Unlock()
		t.Fatalf("unexpected single restart calls: srv1=%v srv2=%v", srv1Tokens, srv2Tokens)
	}
	mu.Unlock()

	// Out-of-range index returns 400.
	if badIdx := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/restart_single", map[string]any{
		"index":   9,
		"dry_run": false,
	}); badIdx.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range index, got %d body=%s", badIdx.Code, badIdx.Body.String())
	}

	// Batch restart under FBZ must call /System/Restart on every configured custom server.
	batchRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/restart", map[string]any{
		"confirm": true,
		"dry_run": false,
	})
	if batchRec.Code != http.StatusOK {
		t.Fatalf("batch restart = %d body=%s", batchRec.Code, batchRec.Body.String())
	}
	if defaultEmby.restartCalls.Load() != 0 {
		t.Fatalf("default EmbyRestarter must not be called for custom batch restart")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(srv1Tokens) != 2 || srv1Tokens[1] != "synthetic-emby-token-alpha" ||
		len(srv2Tokens) != 1 || srv2Tokens[0] != "synthetic-emby-token-beta" {
		t.Fatalf("unexpected batch restart calls: srv1=%v srv2=%v", srv1Tokens, srv2Tokens)
	}
}

func TestNotifyTemplateAndViewReportRespectNotifierConfiguredAndDryRun(t *testing.T) {
	ctx := context.Background()

	// 1. Unconfigured notifier -> 200 OK with sent=false (never 500).
	mgr1 := openTestDB(t)
	unconfiguredNotifier := &configurableDryRunNotifier{configured: false, dryRun: false}
	svc1 := NewService(
		WithDB(mgr1.MediaHub.Reader, mgr1.MediaHub.Writer),
		WithDryRun(false),
		WithNotifier(unconfiguredNotifier),
	)
	if err := svc1.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	rec1 := doJSONReq(t, svc1.Routes(), http.MethodPost, "/api/plugins/notify_template/test", map[string]any{
		"template_key":  "playback_start",
		"template_text": "▶️ {username} 正在播放 {title}",
		"dry_run":       false,
	})
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 when notifier unconfigured, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	var resp1 map[string]any
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1["sent"] != false || unconfiguredNotifier.calls.Load() != 0 {
		t.Fatalf("expected sent=false and 0 send calls when unconfigured, got %+v", resp1)
	}

	// 2. Configured notifier with DryRun() == true -> dry_run=true, sent=false, never reports sent=true.
	mgr2 := openTestDB(t)
	dryNotifier := &configurableDryRunNotifier{configured: true, dryRun: true}
	svc2 := NewService(
		WithDB(mgr2.MediaHub.Reader, mgr2.MediaHub.Writer),
		WithDryRun(false),
		WithNotifier(dryNotifier),
	)
	if err := svc2.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r2 := svc2.Routes()

	rec2 := doJSONReq(t, r2, http.MethodPost, "/api/plugins/notify_template/test", map[string]any{
		"template_key":  "playback_start",
		"template_text": "▶️ {username} 正在播放 {title}",
		"dry_run":       false,
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("notify_template/test under dry notifier = %d body=%s", rec2.Code, rec2.Body.String())
	}
	var resp2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2["dry_run"] != true || resp2["sent"] != false || dryNotifier.calls.Load() != 0 {
		t.Fatalf("expected dry_run=true sent=false under dry notifier, got %+v", resp2)
	}

	vrRec := doJSONReq(t, r2, http.MethodPost, "/api/plugins/view_report/send/daily", map[string]any{
		"dry_run": false,
	})
	if vrRec.Code != http.StatusOK {
		t.Fatalf("view_report/send under dry notifier = %d body=%s", vrRec.Code, vrRec.Body.String())
	}
	var vrResp map[string]any
	_ = json.Unmarshal(vrRec.Body.Bytes(), &vrResp)
	if vrResp["dry_run"] != true || vrResp["sent"] != false || dryNotifier.calls.Load() != 0 {
		t.Fatalf("expected view_report dry_run=true sent=false under dry notifier, got %+v", vrResp)
	}
}

func TestHDHiveTransferRequireTransferPrecheckAndQuarkRouting(t *testing.T) {
	ctx := context.Background()

	// 1. Live require_transfer with no configured cloud drive must block BEFORE unlock (0 points spent).
	mgr1 := openTestDB(t)
	hdNoDrive := &customShareHDHive{shareURL: "https://115.com/s/synthetic115"}
	svc1 := NewService(
		WithDB(mgr1.MediaHub.Reader, mgr1.MediaHub.Writer),
		WithDryRun(false),
		WithHDHiveClient(hdNoDrive),
	)
	if err := svc1.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r1 := svc1.Routes()
	if rec := doJSONReq(t, r1, http.MethodPost, "/api/plugins/hdhive/settings", map[string]any{"dry_run": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable hdhive dry_run = %d body=%s", rec.Code, rec.Body.String())
	}
	blockRec := doJSONReq(t, r1, http.MethodPost, "/api/plugins/hdhive/transfer", map[string]any{
		"slug":             "synthetic-no-drive",
		"title":            "Synthetic Movie",
		"require_transfer": true,
	})
	if blockRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when no drive configured with require_transfer=true, got %d body=%s", blockRec.Code, blockRec.Body.String())
	}
	if hdNoDrive.unlockCalls.Load() != 0 {
		t.Fatalf("expected unlockCalls == 0 before drive precheck failure, got %d", hdNoDrive.unlockCalls.Load())
	}

	// 2. Live unlock returning pan.quark.cn link must route to quark115 rather than cloud115.
	mgr2 := openTestDB(t)
	hdQuark := &customShareHDHive{shareURL: "https://pan.quark.cn/s/syntheticqk123"}
	c115 := &fakeCloud115{}
	qk := &fakeQuark{}
	svc2 := NewService(
		WithDB(mgr2.MediaHub.Reader, mgr2.MediaHub.Writer),
		WithDryRun(false),
		WithHDHiveClient(hdQuark),
		WithCloud115Client(c115),
		WithQuarkClient(qk),
	)
	if err := svc2.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r2 := svc2.Routes()
	if rec := doJSONReq(t, r2, http.MethodPost, "/api/plugins/hdhive/settings", map[string]any{"dry_run": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable hdhive dry_run = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r2, http.MethodPost, "/api/plugins/quark115/enable", nil); rec.Code != http.StatusOK {
		t.Fatalf("enable quark115 = %d body=%s", rec.Code, rec.Body.String())
	}
	qkRec := doJSONReq(t, r2, http.MethodPost, "/api/plugins/hdhive/transfer", map[string]any{
		"slug":             "synthetic-quark-item",
		"title":            "Synthetic Quark Show",
		"require_transfer": true,
	})
	if qkRec.Code != http.StatusOK {
		t.Fatalf("expected 200 routing quark share to quark115, got %d body=%s", qkRec.Code, qkRec.Body.String())
	}
	if hdQuark.unlockCalls.Load() != 1 || qk.transferCalls.Load() == 0 || c115.transferCalls.Load() != 0 {
		t.Fatalf("expected quark transfer invoked and cloud115 untouched: unlock=%d quark=%d cloud115=%d body=%s",
			hdQuark.unlockCalls.Load(), qk.transferCalls.Load(), c115.transferCalls.Load(), qkRec.Body.String())
	}
	var qkResp map[string]any
	_ = json.Unmarshal(qkRec.Body.Bytes(), &qkResp)
	tr, _ := qkResp["transfer"].(map[string]any)
	if tr == nil || tr["backend"] != "quark115" {
		t.Fatalf("expected transfer.backend == quark115, got %+v", qkResp)
	}
}
