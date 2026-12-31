package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/migrations"
)

var sqliteTSPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)

// ---------------- Test Fakes ----------------

type fakeEmbyRestarter struct {
	restartCalls atomic.Int32
	lastServerID string
}

func (f *fakeEmbyRestarter) Configured() bool { return true }
func (f *fakeEmbyRestarter) RestartServer(_ context.Context, serverID string) error {
	f.restartCalls.Add(1)
	f.lastServerID = serverID
	return nil
}
func (f *fakeEmbyRestarter) GetServerStatus(_ context.Context, serverID string) (map[string]any, error) {
	return map[string]any{"server_id": serverID, "healthy": true}, nil
}

type fakeCloud115 struct {
	transferCalls atomic.Int32
	uploadCalls   atomic.Int32
	rateLimitNext atomic.Bool
}

func (f *fakeCloud115) Configured() bool { return true }
func (f *fakeCloud115) ListFolders(_ context.Context, parentCID string) ([]Cloud115Folder, error) {
	return []Cloud115Folder{{CID: "100", ParentCID: parentCID, Name: "Movies"}}, nil
}
func (f *fakeCloud115) TransferShare(_ context.Context, _, _, _ string) (*Cloud115TransferResult, error) {
	f.transferCalls.Add(1)
	if f.rateLimitNext.Swap(false) {
		return nil, throttle.ErrRateLimited
	}
	return &Cloud115TransferResult{Success: true, FileID: "f115-1"}, nil
}
func (f *fakeCloud115) UploadFile(_ context.Context, _, _ string, _ int64) (*Cloud115TransferResult, error) {
	f.uploadCalls.Add(1)
	return &Cloud115TransferResult{Success: true, FileID: "up-1"}, nil
}

type fakeQuark struct {
	transferCalls atomic.Int32
	rateLimitOnce atomic.Bool
}

func (f *fakeQuark) Configured() bool { return true }
func (f *fakeQuark) ParseShare(_ context.Context, _ string, _ string) (*QuarkShareInfo, error) {
	return &QuarkShareInfo{
		ShareCode: "abc123",
		Title:     "Test Series",
		Items: []QuarkJobItem{
			{FileID: "qf1", FileName: "S01E01.mkv", Size: 1024, Season: 1, Episode: 1},
			{FileID: "qf2", FileName: "S01E02.mkv", Size: 2048, Season: 1, Episode: 2},
		},
	}, nil
}
func (f *fakeQuark) TransferItem(_ context.Context, _ string, item QuarkJobItem, _ string) (*Cloud115TransferResult, error) {
	f.transferCalls.Add(1)
	if f.rateLimitOnce.Swap(false) {
		return nil, throttle.ErrRateLimited
	}
	return &Cloud115TransferResult{Success: true, FileID: "115-" + item.FileID}, nil
}

type fakeCMS struct {
	rebuildCalls atomic.Int32
}

func (f *fakeCMS) Configured() bool { return true }
func (f *fakeCMS) RebuildSTRM(_ context.Context, _ STRMRebuildRequest) (*STRMRebuildResult, error) {
	f.rebuildCalls.Add(1)
	return &STRMRebuildResult{Success: true, TaskID: "strm-1", Rebuilt: 2}, nil
}

type fakeTelegram struct {
	msgs []TGChannelMessage
}

func (f *fakeTelegram) Configured() bool { return true }
func (f *fakeTelegram) FetchChannelMessages(_ context.Context, _ TGChannelConfig, since int64, _ int) ([]TGChannelMessage, error) {
	var out []TGChannelMessage
	for _, m := range f.msgs {
		if m.MessageID > since {
			out = append(out, m)
		}
	}
	return out, nil
}

type fakeGapMatcher struct{}

func (fakeGapMatcher) FindMatchingTarget(_ context.Context, msg TGChannelMessage) (*GapMatchTarget, error) {
	if strings.Contains(msg.Text, "S01E05") {
		return &GapMatchTarget{
			MatchKind: "gap",
			Title:     "Severance",
			TMDBID:    "95396",
			Season:    1,
			Episode:   5,
		}, nil
	}
	return nil, nil
}

type fakeHDHive struct {
	checkinCalls atomic.Int32
	unlockCalls  atomic.Int32
}

func (f *fakeHDHive) Configured() bool { return true }
func (f *fakeHDHive) Search(_ context.Context, req HDHiveSearchRequest) ([]HDHiveSearchItem, error) {
	return []HDHiveSearchItem{{Slug: "dune-2", Title: req.Query, PointsCost: 5}}, nil
}
func (f *fakeHDHive) Checkin(_ context.Context, _, _ string) (*HDHiveCheckinOutcome, error) {
	f.checkinCalls.Add(1)
	return &HDHiveCheckinOutcome{Success: true, PointsEarned: 10, Message: "checked in"}, nil
}
func (f *fakeHDHive) Unlock(_ context.Context, _ HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	f.unlockCalls.Add(1)
	return &HDHiveUnlockOutcome{Success: true, ShareURL: "https://115.com/s/sw123?token=supersecret", PointsCost: 5}, nil
}

type fakeNotifier struct {
	mu    sync.Mutex
	calls []NotifyMessage
}

func (f *fakeNotifier) Configured() bool { return true }
func (f *fakeNotifier) Send(_ context.Context, msg NotifyMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, msg)
	return nil
}
func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeUserDir struct {
	users        []ManagedUser
	restoreCalls atomic.Int32
	lastMode     string
}

func (f *fakeUserDir) ListUsers(_ context.Context) ([]ManagedUser, error) {
	return f.users, nil
}
func (f *fakeUserDir) RestoreUsers(_ context.Context, users []ManagedUser, mode string) (int, error) {
	f.restoreCalls.Add(1)
	f.lastMode = mode
	return len(users), nil
}

type fakeCollectionSyncer struct {
	syncCalls atomic.Int32
}

func (f *fakeCollectionSyncer) Configured() bool { return true }
func (f *fakeCollectionSyncer) SyncRule(_ context.Context, rule SmartCollectionRule, _ bool) (int, []map[string]any, error) {
	f.syncCalls.Add(1)
	return 3, []map[string]any{{"title": rule.Name + " Item 1"}}, nil
}

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func doJSONReq(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ---------------- Tests ----------------

func TestRegistryPlugins_RetiredBlocked_AndSchemaIdempotent(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 15, 5, 30, 0, 123456789, time.UTC)

	// Simulate a legacy plugin_state table containing rows for removed plugins before EnsureSchema runs.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER DEFAULT 0, config TEXT DEFAULT '{}');
		INSERT OR IGNORE INTO plugin_state (plugin_id, enabled, config) VALUES ('re0_to_fcloudpan', 1, '{}');
		INSERT OR IGNORE INTO plugin_state (plugin_id, enabled, config) VALUES ('emby_restart', 1, '{}');
		INSERT OR IGNORE INTO plugin_state (plugin_id, enabled, config) VALUES ('smart_collections', 1, '{}');
	`); err != nil {
		t.Fatalf("seed legacy plugin_state: %v", err)
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return fixedNow }),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("first EnsureSchema: %v", err)
	}
	// Idempotent second call must succeed cleanly.
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}

	router := svc.Routes()
	rec := doJSONReq(t, router, http.MethodGet, "/api/plugins", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/plugins status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Plugins []PluginDefinition `json:"plugins"`
		Total   int                `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if listResp.Total != 6 || len(listResp.Plugins) != 6 {
		t.Fatalf("expected 6 visible plugins (cloud115, hdhive & aiying hidden from center), got total=%d len=%d", listResp.Total, len(listResp.Plugins))
	}

	removedSet := map[string]bool{
		"emby_restart":      true,
		"smart_collections": true,
		"re0_to_fcloudpan":  true,
		"hhkan":             true,
	}
	enabledCount := 0
	for i := range listResp.Plugins {
		p := &listResp.Plugins[i]
		if removedSet[p.ID] || p.ID == "hdhive" || p.ID == "aiying" || p.ID == "cloud115" {
			t.Fatalf("removed or hidden plugin %q must not appear in GET /api/plugins", p.ID)
		}
		if p.Retired {
			t.Fatalf("unexpected retired plugin in builtin registry: %+v", p)
		}
		if p.Enabled {
			enabledCount++
		}
		if !sqliteTSPattern.MatchString(p.UpdatedAt) {
			t.Fatalf("plugin %s updated_at %q does not match fixed-width SQLiteTimeLayout", p.ID, p.UpdatedAt)
		}
	}
	if enabledCount != 6 {
		t.Fatalf("expected 6 enabled visible plugins, got %d", enabledCount)
	}
	if c115Def, c115Err := svc.GetPlugin(ctx, "cloud115"); c115Err != nil || c115Def.ID != "cloud115" || !c115Def.Enabled || !c115Def.HiddenInCenter {
		t.Fatalf("cloud115 must remain accessible via GetPlugin (enabled, hidden in center): def=%+v err=%v", c115Def, c115Err)
	}
	if hdDef, hdErr := svc.GetPlugin(ctx, "hdhive"); hdErr != nil || hdDef.ID != "hdhive" || !hdDef.Enabled {
		t.Fatalf("hdhive must remain accessible via GetPlugin: def=%+v err=%v", hdDef, hdErr)
	}
	if ayDef, ayErr := svc.GetPlugin(ctx, "aiying"); ayErr != nil || ayDef.ID != "aiying" || ayDef.Enabled || !ayDef.HiddenInCenter {
		t.Fatalf("aiying must remain accessible via GetPlugin (disabled by default, hidden in center): def=%+v err=%v", ayDef, ayErr)
	}

	// Removed plugins must return 404 on generic lifecycle/config/panel endpoints.
	for pid := range removedSet {
		if r := doJSONReq(t, router, http.MethodGet, "/api/plugins/"+pid, nil); r.Code != http.StatusNotFound {
			t.Fatalf("expected 404 getting removed plugin %s, got %d body=%s", pid, r.Code, r.Body.String())
		}
		if r := doJSONReq(t, router, http.MethodPost, "/api/plugins/"+pid+"/enable", nil); r.Code != http.StatusNotFound {
			t.Fatalf("expected 404 enabling removed plugin %s, got %d body=%s", pid, r.Code, r.Body.String())
		}
		if r := doJSONReq(t, router, http.MethodPost, "/api/plugins/"+pid+"/toggle", map[string]any{"enabled": true}); r.Code != http.StatusNotFound {
			t.Fatalf("expected 404 toggling removed plugin %s, got %d body=%s", pid, r.Code, r.Body.String())
		}
		if r := doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/"+pid, nil); r.Code != http.StatusNotFound {
			t.Fatalf("expected 404 fetching removed panel %s, got %d body=%s", pid, r.Code, r.Body.String())
		}
	}

	// Generic Retired guard: a synthetic retired registry entry must still reject enable/toggle/config writes with 403.
	svc.registryMap["synthetic_retired"] = PluginDefinition{
		ID:      "synthetic_retired",
		Name:    "Synthetic Retired",
		Retired: true,
		Enabled: false,
	}
	if enRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/synthetic_retired/enable", nil); enRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 enabling synthetic retired plugin, got %d body=%s", enRec.Code, enRec.Body.String())
	}
	if togRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/synthetic_retired/toggle", map[string]any{"enabled": true}); togRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 toggling synthetic retired plugin, got %d body=%s", togRec.Code, togRec.Body.String())
	}
	delete(svc.registryMap, "synthetic_retired")

	// Non-retired plugin enable persists across service restarts.
	if r := doJSONReq(t, router, http.MethodPost, "/api/plugins/notify_template/enable", nil); r.Code != http.StatusOK {
		t.Fatalf("enable notify_template failed: %d %s", r.Code, r.Body.String())
	}
	svc2 := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	ka, err := svc2.GetPlugin(ctx, "notify_template")
	if err != nil || !ka.Enabled {
		t.Fatalf("expected notify_template enabled across restart, got %#v err=%v", ka, err)
	}
}

func TestPluginConfig_SecretRedaction_PlaceholderPreserve_AndFailClosed(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// 1. Without encryption key, saving a non-empty secret MUST fail closed (503 encryption_key_required).
	noKeySvc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := noKeySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	noKeyRouter := noKeySvc.Routes()
	failRec := doJSONReq(t, noKeyRouter, http.MethodPost, "/api/plugins/hdhive/config", map[string]any{
		"cookie":       "hdhive_session=super-secret-cookie-value",
		"access_token": "tok_live_1234567890",
	})
	if failRec.Code != http.StatusServiceUnavailable || !strings.Contains(failRec.Body.String(), "encryption_key_required") {
		t.Fatalf("expected 503 encryption_key_required without key, got %d body=%s", failRec.Code, failRec.Body.String())
	}

	// 2. With explicit encryption key, saving encrypts at rest and GET returns only has_* + masked preview.
	keySvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("mediahub-plugin-test-master-key-32")),
	)
	keyRouter := keySvc.Routes()
	rawCookie := "hdhive_session=super-secret-cookie-value"
	rawToken := "tok_live_1234567890"
	saveRec := doJSONReq(t, keyRouter, http.MethodPost, "/api/plugins/hdhive/config", map[string]any{
		"cookie":       rawCookie,
		"access_token": rawToken,
		"checkin_mode": "vip",
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save hdhive config failed: %d %s", saveRec.Code, saveRec.Body.String())
	}
	if strings.Contains(saveRec.Body.String(), rawCookie) || strings.Contains(saveRec.Body.String(), rawToken) || strings.Contains(saveRec.Body.String(), encPrefix) {
		t.Fatalf("response leaked plaintext or ciphertext: %s", saveRec.Body.String())
	}

	// Verify SQLite row stores enc:v1: ciphertext, not plaintext.
	var storedJSON string
	if err := mgr.MediaHub.Reader.QueryRow(`SELECT config_json FROM plugin_configs WHERE plugin_id = 'hdhive'`).Scan(&storedJSON); err != nil {
		t.Fatalf("query plugin_configs: %v", err)
	}
	if strings.Contains(storedJSON, rawCookie) || strings.Contains(storedJSON, rawToken) || !strings.Contains(storedJSON, encPrefix) {
		t.Fatalf("expected encrypted enc:v1: in SQLite, got %s", storedJSON)
	}

	// GET config returns has_cookie=true, has_access_token=true, masked values.
	getRec := doJSONReq(t, keyRouter, http.MethodGet, "/api/plugins/hdhive/config", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get hdhive config failed: %d %s", getRec.Code, getRec.Body.String())
	}
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode get config: %v", err)
	}
	if cfgResp.Config["has_cookie"] != true || cfgResp.Config["has_access_token"] != true {
		t.Fatalf("expected has_cookie & has_access_token true, got %#v", cfgResp.Config)
	}
	if cfgResp.Config["cookie"] == rawCookie || cfgResp.Config["access_token"] == rawToken {
		t.Fatalf("GET config leaked plaintext secrets: %#v", cfgResp.Config)
	}

	// 3. Updating non-secret field while omitting/placeholder secrets preserves original ciphertext!
	updRec := doJSONReq(t, keyRouter, http.MethodPost, "/api/plugins/hdhive/config", map[string]any{
		"cookie":       "***",
		"access_token": cfgResp.Config["access_token"], // masked echo
		"checkin_mode": "normal",
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("update with placeholders failed: %d %s", updRec.Code, updRec.Body.String())
	}
	row, err := keySvc.store.getRawConfig(ctx, "hdhive")
	if err != nil {
		t.Fatalf("getRawConfig: %v", err)
	}
	plainCookie, ok := keySvc.cipher.decrypt(row.Config["cookie"].(string))
	if !ok || plainCookie != rawCookie {
		t.Fatalf("expected original cookie ciphertext preserved, got plain=%q ok=%v", plainCookie, ok)
	}
	plainTok, ok := keySvc.cipher.decrypt(row.Config["access_token"].(string))
	if !ok || plainTok != rawToken {
		t.Fatalf("expected original access_token ciphertext preserved, got plain=%q ok=%v", plainTok, ok)
	}
}

func TestUserBackup_PathTraversal_SymlinkEscape_AndConfirmDryRunGates(t *testing.T) {
	mgr := openTestDB(t)
	tmpRoot := t.TempDir()
	backupDir := filepath.Join(tmpRoot, "backups")
	outsideSecret := filepath.Join(tmpRoot, "outside_secret.json")
	if err := os.WriteFile(outsideSecret, []byte(`{"users":[{"user_id":"u99","username":"evil"}]}`), 0o600); err != nil {
		t.Fatalf("write outside secret: %v", err)
	}
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		t.Fatalf("mkdir backupDir: %v", err)
	}
	// Plant a symlink inside backupDir escaping to outsideSecret.
	symlinkFile := filepath.Join(backupDir, "symlink_escape.json")
	if err := os.Symlink(outsideSecret, symlinkFile); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	userDir := &fakeUserDir{
		users: []ManagedUser{
			{UserID: "u1", Username: "alice", Enabled: true},
			{UserID: "u2", Username: "bob", Enabled: true},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithBackupDir(backupDir),
		WithUserDirectory(userDir),
	)
	router := svc.Routes()

	// 1. Path traversal attempts across download, delete, restore, upload MUST all be rejected!
	for _, evil := range []string{
		"../outside_secret.json",
		"..\\outside_secret.json",
		"/etc/passwd",
		"sub/backup.json",
		"symlink_escape.json",
		".hidden.json",
	} {
		rec := doJSONReq(t, router, http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
			"filename": evil,
			"confirm":  true,
			"dry_run":  false,
		})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "path_traversal_forbidden") {
			t.Fatalf("expected path_traversal_forbidden for %q, got %d body=%s", evil, rec.Code, rec.Body.String())
		}
	}

	// URL-encoded traversal on download endpoint.
	dlEvil := doJSONReq(t, router, http.MethodGet, "/api/plugins/user_backup/download/..%2foutside_secret.json", nil)
	if dlEvil.Code != http.StatusBadRequest || !strings.Contains(dlEvil.Body.String(), "path_traversal_forbidden") {
		t.Fatalf("expected path_traversal_forbidden on encoded download, got %d body=%s", dlEvil.Code, dlEvil.Body.String())
	}

	// Symlink upload/download MUST be rejected.
	dlSym := doJSONReq(t, router, http.MethodGet, "/api/plugins/user_backup/download/symlink_escape.json", nil)
	if dlSym.Code != http.StatusBadRequest || !strings.Contains(dlSym.Body.String(), "path_traversal_forbidden") {
		t.Fatalf("expected path_traversal_forbidden on symlink download, got %d body=%s", dlSym.Code, dlSym.Body.String())
	}

	// Multipart upload with traversal filename MUST be rejected.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "../../evil.json")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = fw.Write([]byte(`{"users":[]}`))
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/plugins/user_backup/upload", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	router.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusBadRequest || !strings.Contains(upRec.Body.String(), "path_traversal_forbidden") {
		t.Fatalf("expected path_traversal_forbidden on upload, got %d body=%s", upRec.Code, upRec.Body.String())
	}

	// 2. Legitimate export -> list -> DryRun restore -> unconfirmed live restore -> confirmed live restore.
	expRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/user_backup/export", map[string]any{
		"filename": "clean_users.json",
		"format":   "json",
	})
	if expRec.Code != http.StatusOK {
		t.Fatalf("export failed: %d %s", expRec.Code, expRec.Body.String())
	}

	// List must exclude symlink_escape.json and include clean_users.json.
	listRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/user_backup/list", nil)
	if listRec.Code != http.StatusOK || strings.Contains(listRec.Body.String(), "symlink_escape.json") || !strings.Contains(listRec.Body.String(), "clean_users.json") {
		t.Fatalf("unexpected backup list: %d %s", listRec.Code, listRec.Body.String())
	}

	// DryRun restore (default): zero calls to RestoreUsers.
	dryRes := doJSONReq(t, router, http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
		"filename": "clean_users.json",
	})
	if dryRes.Code != http.StatusOK || userDir.restoreCalls.Load() != 0 {
		t.Fatalf("expected dry_run restore ok with 0 calls, got %d calls=%d body=%s", dryRes.Code, userDir.restoreCalls.Load(), dryRes.Body.String())
	}

	// Live restore without confirm=true MUST fail with confirmation_required.
	noConf := doJSONReq(t, router, http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
		"filename": "clean_users.json",
		"dry_run":  false,
		"confirm":  false,
	})
	if noConf.Code != http.StatusBadRequest || !strings.Contains(noConf.Body.String(), "confirmation_required") || userDir.restoreCalls.Load() != 0 {
		t.Fatalf("expected confirmation_required, got %d calls=%d body=%s", noConf.Code, userDir.restoreCalls.Load(), noConf.Body.String())
	}

	// Live restore with confirm=true executes once.
	liveRes := doJSONReq(t, router, http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
		"filename": "clean_users.json",
		"dry_run":  false,
		"confirm":  true,
		"mode":     "overwrite",
	})
	if liveRes.Code != http.StatusOK || userDir.restoreCalls.Load() != 1 || userDir.lastMode != "overwrite" {
		t.Fatalf("expected confirmed live restore, got %d calls=%d mode=%s body=%s", liveRes.Code, userDir.restoreCalls.Load(), userDir.lastMode, liveRes.Body.String())
	}

	// Forced WithDryRun(true) blocks even dry_run=false + confirm=true!
	forcedDrySvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithBackupDir(backupDir),
		WithUserDirectory(userDir),
		WithDryRun(true),
	)
	forcedRec := doJSONReq(t, forcedDrySvc.Routes(), http.MethodPost, "/api/plugins/user_backup/restore", map[string]any{
		"filename": "clean_users.json",
		"dry_run":  false,
		"confirm":  true,
	})
	if forcedRec.Code != http.StatusOK || userDir.restoreCalls.Load() != 1 {
		t.Fatalf("expected service-wide DryRun to block live restore, got %d calls=%d body=%s", forcedRec.Code, userDir.restoreCalls.Load(), forcedRec.Body.String())
	}
}

func TestQuark115_TGMonitor_DryRunZeroExternalCalls_AndLiveFlow(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	c115 := &fakeCloud115{}
	qk := &fakeQuark{}
	cms := &fakeCMS{}
	tg := &fakeTelegram{
		msgs: []TGChannelMessage{
			{
				Channel:   "media_share",
				MessageID: 101,
				Text:      "Severance S01E05 4K https://115.com/s/sw999",
				ShareURLs: []string{"https://115.com/s/sw999"},
			},
		},
	}
	bt := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:            5,
		BatchCooldown:        time.Millisecond,
		CircuitBreakDuration: time.Second,
		SleepFunc:            func(context.Context, time.Duration) error { return nil },
	})

	// 1. Forced DryRun service: ZERO 115 transfers, ZERO CMS rebuilds.
	drySvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("test-key-32-bytes-long-enough-123")),
		WithDryRun(true),
		WithThrottle(bt),
		WithEmbyRestarter(&fakeEmbyRestarter{}),
		WithCloud115Client(c115),
		WithQuarkClient(qk),
		WithCMSClient(cms),
		WithTelegramClient(tg),
		WithGapMatcher(fakeGapMatcher{}),
	)
	dryRouter := drySvc.Routes()

	// Removed emby_restart endpoints MUST cleanly return 404.
	erRec := doJSONReq(t, dryRouter, http.MethodPost, "/api/plugins/emby_restart/trigger", map[string]any{
		"server_id": "prod-emby",
		"dry_run":   false,
	})
	if erRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for removed emby_restart/trigger, got %d body=%s", erRec.Code, erRec.Body.String())
	}

	// quark115 submit under DryRun (even with dry_run: false) MUST create dry_run_preview job with zero transfers/CMS calls!
	qkDry := doJSONReq(t, dryRouter, http.MethodPost, "/api/plugins/quark115/submit", map[string]any{
		"share_url":  "https://pan.quark.cn/s/abc123",
		"passcode":   "8888",
		"target_cid": "555",
		"dry_run":    false,
	})
	if qkDry.Code != http.StatusOK || qk.transferCalls.Load() != 0 || cms.rebuildCalls.Load() != 0 {
		t.Fatalf("expected quark115 dry_run zero writes, got %d qk=%d cms=%d body=%s", qkDry.Code, qk.transferCalls.Load(), cms.rebuildCalls.Load(), qkDry.Body.String())
	}
	var qkDryResp struct {
		Job Quark115Job `json:"job"`
	}
	_ = json.Unmarshal(qkDry.Body.Bytes(), &qkDryResp)
	if qkDryResp.Job.Status != "dry_run_preview" || !qkDryResp.Job.HasPasscode {
		t.Fatalf("unexpected dry_run quark job: %#v", qkDryResp.Job)
	}
	// Cancel preview job works.
	canRec := doJSONReq(t, dryRouter, http.MethodPost, "/api/plugins/quark115/jobs/"+qkDryResp.Job.ID+"/cancel", nil)
	if canRec.Code != http.StatusOK || !strings.Contains(canRec.Body.String(), `"cancelled"`) {
		t.Fatalf("cancel quark job failed: %d %s", canRec.Code, canRec.Body.String())
	}

	// tg_channel_monitor channels + DryRun scan MUST record deduplicated match with zero 115 transfers!
	chRec := doJSONReq(t, dryRouter, http.MethodPost, "/api/plugins/tg_channel_monitor/channels", map[string]any{
		"channels": []TGChannelConfig{{Name: "media_share", URL: "https://t.me/media_share", Enabled: true}},
	})
	if chRec.Code != http.StatusOK {
		t.Fatalf("save tg channels failed: %d %s", chRec.Code, chRec.Body.String())
	}
	tgDry := doJSONReq(t, dryRouter, http.MethodPost, "/api/plugins/tg_channel_monitor/scan", map[string]any{
		"dry_run": false, // forced DryRun overrides
	})
	if tgDry.Code != http.StatusOK || c115.transferCalls.Load() != 0 {
		t.Fatalf("expected tg scan zero 115 transfers under DryRun, got %d c115=%d body=%s", tgDry.Code, c115.transferCalls.Load(), tgDry.Body.String())
	}
	// Re-scan deduplicates the already recorded message_id=101!
	tg.msgs = append(tg.msgs, TGChannelMessage{Channel: "media_share", MessageID: 101, Text: "dup", ShareURLs: []string{"https://115.com/s/sw999"}})
	tgDry2, err := drySvc.ScanTGChannels(ctx, TGScanRequest{})
	if err != nil {
		t.Fatalf("second tg scan: %v", err)
	}
	if tgDry2.MatchedCount != 0 {
		t.Fatalf("expected 0 new matches on duplicate scan, got %d", tgDry2.MatchedCount)
	}

	// 2. Live service (WithDryRun(false) + explicit dry_run: false) executes real calls with throttle + CMS callback.
	liveSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("test-key-32-bytes-long-enough-123")),
		WithDryRun(false),
		WithThrottle(bt),
		WithEmbyRestarter(&fakeEmbyRestarter{}),
		WithCloud115Client(c115),
		WithQuarkClient(qk),
		WithCMSClient(cms),
		WithTelegramClient(tg),
		WithGapMatcher(fakeGapMatcher{}),
	)
	liveRouter := liveSvc.Routes()

	qkLive := doJSONReq(t, liveRouter, http.MethodPost, "/api/plugins/quark115/submit", map[string]any{
		"share_url":  "https://pan.quark.cn/s/abc123",
		"target_cid": "555",
		"dry_run":    false,
	})
	if qkLive.Code != http.StatusOK || qk.transferCalls.Load() != 2 || cms.rebuildCalls.Load() != 1 {
		t.Fatalf("expected live quark115 transfer (2 items) + CMS rebuild (1), got %d qk=%d cms=%d body=%s",
			qkLive.Code, qk.transferCalls.Load(), cms.rebuildCalls.Load(), qkLive.Body.String())
	}
}

func TestOtherPlugins_HDHive_NotifyTemplate_ViewReport(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	hd := &fakeHDHive{}
	notifier := &fakeNotifier{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
		WithHDHiveClient(hd),
		WithNotifier(notifier),
		WithCollectionSyncer(&fakeCollectionSyncer{}),
	)
	router := svc.Routes()

	// HDHive DryRun checkin + live unlock + scrubbed unlock-history.
	chkDry := doJSONReq(t, router, http.MethodPost, "/api/plugins/hdhive/checkin", map[string]any{})
	if chkDry.Code != http.StatusOK || hd.checkinCalls.Load() != 0 {
		t.Fatalf("expected hdhive dry_run checkin, got %d calls=%d", chkDry.Code, hd.checkinCalls.Load())
	}
	unlLive := doJSONReq(t, router, http.MethodPost, "/api/plugins/hdhive/unlock", map[string]any{
		"slug":    "dune-2",
		"title":   "Dune 2",
		"dry_run": false,
	})
	if unlLive.Code != http.StatusOK || hd.unlockCalls.Load() != 1 || strings.Contains(unlLive.Body.String(), "supersecret") {
		t.Fatalf("expected hdhive unlock with scrubbed token, got %d body=%s", unlLive.Code, unlLive.Body.String())
	}
	histRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/hdhive/unlock-history", nil)
	if histRec.Code != http.StatusOK || strings.Contains(histRec.Body.String(), "supersecret") {
		t.Fatalf("unlock-history leaked secret token: %s", histRec.Body.String())
	}

	// view_report: DryRun sends 0 notifications, live sends 1.
	vrDry := doJSONReq(t, router, http.MethodPost, "/api/plugins/view_report/send/weekly", map[string]any{})
	if vrDry.Code != http.StatusOK || notifier.count() != 0 {
		t.Fatalf("expected view_report DryRun 0 notifications, got %d count=%d", vrDry.Code, notifier.count())
	}
	vrLive := doJSONReq(t, router, http.MethodPost, "/api/plugins/view_report/send/weekly", map[string]any{"dry_run": false})
	if vrLive.Code != http.StatusOK || notifier.count() != 1 {
		t.Fatalf("expected view_report live notification, got %d count=%d", vrLive.Code, notifier.count())
	}

	// notify_template: safe XSS-escaped rendering.
	tplRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/notify_template/preview", map[string]any{
		"template_key": "library_new",
		"variables":    map[string]string{"title": `<script>alert(1)</script>`},
	})
	if tplRec.Code != http.StatusOK || strings.Contains(tplRec.Body.String(), "<script>") {
		t.Fatalf("notify_template failed to escape HTML: %d %s", tplRec.Code, tplRec.Body.String())
	}

	// Removed smart_collections and emby_restart endpoints must return 404.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/plugins/smart_collections/rules"},
		{http.MethodPost, "/api/plugins/smart_collections/sync"},
		{http.MethodGet, "/api/plugins/smart_collections/list"},
		{http.MethodGet, "/api/plugins/emby_restart/status"},
		{http.MethodGet, "/api/plugins/emby_restart/cron_explain?cron=0+4+*+*+*"},
	} {
		rec := doJSONReq(t, router, tc.method, tc.path, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("removed %s %s expected 404, got %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Verify router mounts cleanly under chi with CSRF/admin wrapper pattern.
	parent := chi.NewRouter()
	svc.MountRoutes(parent)

	// Verify plugin logs query and clear on an active plugin.
	logsRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/view_report/logs", nil)
	if logsRec.Code != http.StatusOK || !strings.Contains(logsRec.Body.String(), "weekly") {
		t.Fatalf("expected view_report plugin logs, got %d %s", logsRec.Code, logsRec.Body.String())
	}
	clrRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/view_report/logs/clear", nil)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear logs failed: %d %s", clrRec.Code, clrRec.Body.String())
	}
}

func TestQuark115_RateLimitTripsThrottleCircuitBreaker(t *testing.T) {
	mgr := openTestDB(t)
	qk := &fakeQuark{}
	qk.rateLimitOnce.Store(true)
	bt := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:            5,
		BatchCooldown:        time.Millisecond,
		CircuitBreakDuration: 30 * time.Second,
		SleepFunc:            func(context.Context, time.Duration) error { return nil },
	})
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithDryRun(false),
		WithThrottle(bt),
		WithQuarkClient(qk),
	)
	router := svc.Routes()
	dryFalse := false
	job, err := svc.SubmitQuark115Job(context.Background(), QuarkSubmitRequest{
		ShareURL: "https://pan.quark.cn/s/abc123",
		DryRun:   &dryFalse,
	})
	if err != nil {
		t.Fatalf("SubmitQuark115Job unexpected err: %v", err)
	}
	if job.Status != "failed" {
		t.Fatalf("expected failed job on rate limit, got %s", job.Status)
	}
	stRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/quark115/status", nil)
	if stRec.Code != http.StatusOK || !strings.Contains(stRec.Body.String(), `"circuit_open"`) {
		t.Fatalf("expected throttle circuit_open in status, got %d %s", stRec.Code, stRec.Body.String())
	}
}
