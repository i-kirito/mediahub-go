package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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

	// Removed plugins (emby_restart, smart_collections, re0_to_fcloudpan) must be absent from GET /api/plugins and return 404 everywhere.
	listRec := doJSONReq(t, r, http.MethodGet, "/api/plugins", nil)
	var list struct {
		Data []PluginDefinition `json:"data"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &list)
	for _, p := range list.Data {
		if p.ID == "emby_restart" || p.ID == "smart_collections" || p.ID == "re0_to_fcloudpan" || p.ID == "hhkan" {
			t.Fatalf("removed plugin %s must not appear in GET /api/plugins", p.ID)
		}
	}
	for _, pid := range []string{"emby_restart", "smart_collections", "re0_to_fcloudpan", "hhkan"} {
		if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/"+pid+"/config", map[string]any{"retired": false}); rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 saving removed %s config, got %d", pid, rec.Code)
		}
		if rec := doJSONReq(t, r, http.MethodGet, "/api/plugin-center/panels/"+pid, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 loading removed %s panel, got %d", pid, rec.Code)
		}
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
