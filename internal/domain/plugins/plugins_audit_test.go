package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"mediahub-go/internal/gateway/cloud115"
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
