package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/gateway/cloud115"
)

type relayFallbackTestPrimary struct {
	stubCategoryCloud115
	mu             sync.Mutex
	filesByCID     map[string][]cloud115.FileEntry
	offlineErr     error
	transferErr    error
	offlineCalls   atomic.Int32
	transferCalls  atomic.Int32
	lastTransferTo string
	lastShareURL   string
	lastPasscode   string
}

func (p *relayFallbackTestPrimary) ListFiles(_ context.Context, cid string, _ int) ([]cloud115.FileEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]cloud115.FileEntry(nil), p.filesByCID[cid]...), nil
}

func (p *relayFallbackTestPrimary) CreateOfflineTask(_ context.Context, offlineURL, targetCID string) (map[string]any, error) {
	p.offlineCalls.Add(1)
	if p.offlineErr != nil {
		return nil, p.offlineErr
	}
	return map[string]any{"ok": true, "url": offlineURL, "target_cid": targetCID}, nil
}

func (p *relayFallbackTestPrimary) TransferShare(_ context.Context, shareURL, passcode, targetCID string) (*Cloud115TransferResult, error) {
	n := p.transferCalls.Add(1)
	p.lastShareURL = shareURL
	p.lastPasscode = passcode
	p.lastTransferTo = targetCID
	if p.transferErr != nil {
		return nil, p.transferErr
	}
	p.mu.Lock()
	if p.filesByCID == nil {
		p.filesByCID = make(map[string][]cloud115.FileEntry)
	}
	p.filesByCID[targetCID] = append(p.filesByCID[targetCID], cloud115.FileEntry{
		FileID: fmt.Sprintf("received-%d", n),
		CID:    targetCID,
		Name:   fmt.Sprintf("Movie_%d.mkv", n),
	})
	p.mu.Unlock()
	return &Cloud115TransferResult{Success: true, SavePath: targetCID, Message: "ok"}, nil
}

type relayFallbackTestWorker struct {
	mu            sync.Mutex
	cookie        string
	waitCompleted bool
	waitErr       error
	calls         int
	shareCreated  bool
	shareCanceled bool
	deletedPID    string
	deletedFIDs   []string
}

func (w *relayFallbackTestWorker) Configured() bool { return strings.TrimSpace(w.cookie) != "" }
func (w *relayFallbackTestWorker) DryRun() bool     { return false }
func (w *relayFallbackTestWorker) ListFolders(_ context.Context, _ string) ([]cloud115.Folder, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return []cloud115.Folder{{CID: "8001", ParentCID: "0", Name: "临时离线中转"}}, nil
}
func (w *relayFallbackTestWorker) ListFiles(_ context.Context, _ string, _ int) ([]cloud115.FileEntry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return []cloud115.FileEntry{{FileID: "99001", Name: "Movie.mkv"}}, nil
}
func (w *relayFallbackTestWorker) CreateFolder(_ context.Context, _, _ string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return "8002", nil
}
func (w *relayFallbackTestWorker) CreateOfflineTask(_ context.Context, req cloud115.OfflineTaskRequest) (*cloud115.OfflineTaskResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return &cloud115.OfflineTaskResult{OK: true, URL: req.URL, TargetCID: req.TargetCID}, nil
}
func (w *relayFallbackTestWorker) ListOfflineTasks(_ context.Context, _ int) ([]cloud115.OfflineTask, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return nil, nil
}
func (w *relayFallbackTestWorker) WaitOfflineTask(_ context.Context, _ string, _ time.Duration) (*cloud115.OfflineTask, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return &cloud115.OfflineTask{Status: 2, PercentDone: 100}, w.waitCompleted, w.waitErr
}
func (w *relayFallbackTestWorker) CreateShareLink(_ context.Context, _ []string, _ int) (*cloud115.ShareLinkResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	w.shareCreated = true
	return &cloud115.ShareLinkResult{ShareCode: "sw3relay", ReceiveCode: "z9y8", ShareURL: "https://115cdn.com/s/sw3relay?password=z9y8"}, nil
}
func (w *relayFallbackTestWorker) CancelShareLink(_ context.Context, _ string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	w.shareCanceled = true
	return nil
}
func (w *relayFallbackTestWorker) DeleteFiles(_ context.Context, parentCID string, fileIDs []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	w.deletedPID = parentCID
	w.deletedFIDs = append([]string(nil), fileIDs...)
	return nil
}

func TestCloud115RelayConfigEncryptionMaskingPreservationAndStatus(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	primary := &relayFallbackTestPrimary{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("cloud115-relay-test-master-key-32")),
		WithCloud115Client(primary),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	router := svc.Routes()

	// 1. Initial status shows primary ok=true and relay_offline_configured=false.
	stRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/cloud115/status", nil)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET /api/plugins/cloud115/status code=%d body=%s", stRec.Code, stRec.Body.String())
	}
	var stBody map[string]any
	if err := json.Unmarshal(stRec.Body.Bytes(), &stBody); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if stBody["ok"] != true || stBody["relay_offline_configured"] != false || stBody["relay_offline_enabled"] != true {
		t.Fatalf("unexpected initial cloud115 status: %+v", stBody)
	}

	// 2. Seed primary cookie (including legacy ENC2: format) and save relay_offline_cookie via POST /config.
	primaryCookie := "UID=100001_A1_1; CID=primary-secret-cid; SEID=primary-secret-seid"
	relayCookie := "UID=200002_A1_1; CID=relay-vip-secret-cid; SEID=relay-vip-secret-seid"
	saveRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"cookie":                         primaryCookie,
		"relay_offline_enabled":          true,
		"relay_offline_cookie":           relayCookie,
		"relay_offline_temp_dir":         "/临时离线中转",
		"relay_offline_poll_timeout_sec": "120", // string from HTML number input
		"dry_run":                        false,
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST /api/plugins/cloud115/config code=%d body=%s", saveRec.Code, saveRec.Body.String())
	}
	if strings.Contains(saveRec.Body.String(), relayCookie) || strings.Contains(saveRec.Body.String(), primaryCookie) || strings.Contains(saveRec.Body.String(), encPrefix) {
		t.Fatalf("save response leaked plaintext or ciphertext: %s", saveRec.Body.String())
	}

	// Verify encrypted at rest in SQLite (no plaintext cookie).
	var storedJSON string
	if err := mgr.MediaHub.Reader.QueryRow(`SELECT config_json FROM plugin_configs WHERE plugin_id = 'cloud115'`).Scan(&storedJSON); err != nil {
		t.Fatalf("query plugin_configs: %v", err)
	}
	if strings.Contains(storedJSON, relayCookie) || strings.Contains(storedJSON, primaryCookie) || !strings.Contains(storedJSON, encPrefix) {
		t.Fatalf("expected encrypted ciphertext at rest in SQLite, got %s", storedJSON)
	}

	// 3. GET config returns masked values + schema containing all 4 relay fields.
	getRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/cloud115/config", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/plugins/cloud115/config code=%d body=%s", getRec.Code, getRec.Body.String())
	}
	if strings.Contains(getRec.Body.String(), relayCookie) || strings.Contains(getRec.Body.String(), primaryCookie) {
		t.Fatalf("GET config leaked plaintext cookie: %s", getRec.Body.String())
	}
	var cfgResp struct {
		Config map[string]any `json:"config"`
		Data   struct {
			Schema []map[string]any `json:"schema"`
			Values map[string]any   `json:"values"`
		} `json:"data"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode GET config: %v", err)
	}
	if cfgResp.Config["has_relay_offline_cookie"] != true || cfgResp.Config["has_cookie"] != true {
		t.Fatalf("expected has_cookie & has_relay_offline_cookie true, got %+v", cfgResp.Config)
	}
	schemaKeys := map[string]bool{}
	for _, f := range cfgResp.Data.Schema {
		if k, ok := f["key"].(string); ok {
			schemaKeys[k] = true
		}
	}
	for _, wantKey := range []string{"relay_offline_enabled", "relay_offline_cookie", "relay_offline_temp_dir", "relay_offline_poll_timeout_sec"} {
		if !schemaKeys[wantKey] {
			t.Fatalf("cloud115 schema missing key %q", wantKey)
		}
	}

	// 4. Saving other fields while echoing masked cookie & relay_offline_cookie preserves BOTH secrets untouched!
	updRec := doJSONReq(t, router, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"cookie":                         cfgResp.Config["cookie"],
		"relay_offline_cookie":           cfgResp.Config["relay_offline_cookie"],
		"relay_offline_temp_dir":         "/自定义中转",
		"relay_offline_poll_timeout_sec": 999, // clamped to 300
	})
	if updRec.Code != http.StatusOK {
		t.Fatalf("update config failed: %d %s", updRec.Code, updRec.Body.String())
	}
	row, err := svc.store.getRawConfig(ctx, "cloud115")
	if err != nil {
		t.Fatalf("getRawConfig: %v", err)
	}
	if gotPrimary := svc.decryptCloud115Secret(row.Config["cookie"].(string)); gotPrimary != primaryCookie {
		t.Fatalf("primary cookie was wiped/corrupted: got %q", gotPrimary)
	}
	relaySettings := svc.Cloud115RelaySettings(ctx)
	if relaySettings.Cookie != relayCookie || relaySettings.TempDir != "/自定义中转" || relaySettings.PollTimeoutSec != 300 {
		t.Fatalf("unexpected relay settings after masked update: %+v", relaySettings)
	}

	// 5. Status now reports relay_offline_configured=true (still zero secret leakage).
	stRec2 := doJSONReq(t, router, http.MethodGet, "/api/plugins/cloud115/status", nil)
	if strings.Contains(stRec2.Body.String(), relayCookie) || strings.Contains(stRec2.Body.String(), primaryCookie) {
		t.Fatalf("status leaked cookie: %s", stRec2.Body.String())
	}
	var stBody2 map[string]any
	_ = json.Unmarshal(stRec2.Body.Bytes(), &stBody2)
	if stBody2["relay_offline_configured"] != true || stBody2["relay_offline_enabled"] != true || stBody2["relay_offline_active"] != true {
		t.Fatalf("expected relay_offline_configured=true, got %+v", stBody2)
	}
}

func TestCloud115OfflineFallback_PrimarySucceeds_RelayNeverCalled(t *testing.T) {
	ctx := context.Background()
	primary := &relayFallbackTestPrimary{}
	var factoryCalls atomic.Int32
	svc := NewService(
		WithSecretKey([]byte("cloud115-relay-test-master-key-32")),
		WithCloud115Client(primary),
		WithCloud115RelayClientFactory(func(cookie string) cloud115.RelayWorkerClient {
			factoryCalls.Add(1)
			return &relayFallbackTestWorker{cookie: cookie, waitCompleted: true}
		}),
	)
	_, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":               false,
		"target_cid":            "5555",
		"relay_offline_enabled": true,
		"relay_offline_cookie":  "UID=2222_A_1; CID=relay; SEID=relay",
	}, "test")
	if err != nil {
		t.Fatalf("SavePluginConfig: %v", err)
	}

	res, err := svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		TargetCID: "5555",
	})
	if err != nil {
		t.Fatalf("TransferCloud115Offline: %v", err)
	}
	if res["submitted"] != true || res["relayed"] == true {
		t.Fatalf("expected direct primary submission, got %+v", res)
	}
	if factoryCalls.Load() != 0 {
		t.Fatalf("relay factory must NOT be called when primary succeeds, got %d", factoryCalls.Load())
	}
}

func TestCloud115OfflineFallback_QuotaExhausted_RelaysAndHotReloadsCookie(t *testing.T) {
	ctx := context.Background()
	primary := &relayFallbackTestPrimary{
		offlineErr: fmt.Errorf("%w: %w", cloud115.ErrOfflineNotSubmitted, cloud115.ErrOfflineQuotaExhausted),
	}
	var seenCookies []string
	var lastWorker *relayFallbackTestWorker
	svc := NewService(
		WithSecretKey([]byte("cloud115-relay-test-master-key-32")),
		WithCloud115Client(primary),
		WithCloud115RelayClientFactory(func(cookie string) cloud115.RelayWorkerClient {
			seenCookies = append(seenCookies, cookie)
			w := &relayFallbackTestWorker{cookie: cookie, waitCompleted: true}
			lastWorker = w
			return w
		}),
	)
	_, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":               false,
		"target_cid":            "6666",
		"relay_offline_enabled": true,
		"relay_offline_cookie":  "UID=2222_A_1; CID=cookie-v1; SEID=s1",
	}, "test")
	if err != nil {
		t.Fatalf("SavePluginConfig v1: %v", err)
	}

	res, err := svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		TargetCID: "6666",
		Title:     "Dune Part Two",
	})
	if err != nil {
		t.Fatalf("TransferCloud115Offline relay failed: %v", err)
	}
	if res["submitted"] != true || res["relayed"] != true || res["pending"] != false {
		t.Fatalf("expected relayed=true pending=false, got %+v", res)
	}
	if primary.lastTransferTo != "6666" || !lastWorker.shareCanceled || lastWorker.deletedPID != "8001" || len(lastWorker.deletedFIDs) != 1 || lastWorker.deletedFIDs[0] != "8002" {
		t.Fatalf("relay verification mismatch: transferTo=%q canceled=%v deletedPID=%q deletedFIDs=%v", primary.lastTransferTo, lastWorker.shareCanceled, lastWorker.deletedPID, lastWorker.deletedFIDs)
	}

	// Hot-reload: save a new relay_offline_cookie and immediately trigger another fallback without recreating Service.
	_, err = svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"relay_offline_cookie": "UID=3333_A_1; CID=cookie-v2; SEID=s2",
	}, "admin")
	if err != nil {
		t.Fatalf("SavePluginConfig v2: %v", err)
	}
	_, err = svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98",
		TargetCID: "6666",
	})
	if err != nil {
		t.Fatalf("TransferCloud115Offline hot-reload failed: %v", err)
	}
	if len(seenCookies) != 2 || seenCookies[0] != "UID=2222_A_1; CID=cookie-v1; SEID=s1" || seenCookies[1] != "UID=3333_A_1; CID=cookie-v2; SEID=s2" {
		t.Fatalf("expected hot-reload to rebuild relay client with new cookie, got %+v", seenCookies)
	}
}

func TestCloud115OfflineFallback_PrimaryReceiveFailsAndDryRun(t *testing.T) {
	ctx := context.Background()
	primary := &relayFallbackTestPrimary{
		offlineErr:  fmt.Errorf("%w: %w", cloud115.ErrOfflineNotSubmitted, cloud115.ErrOfflineQuotaExhausted),
		transferErr: errors.New("primary receive failed"),
	}
	var worker *relayFallbackTestWorker
	svc := NewService(
		WithSecretKey([]byte("cloud115-relay-test-master-key-32")),
		WithCloud115Client(primary),
		WithCloud115RelayClientFactory(func(cookie string) cloud115.RelayWorkerClient {
			worker = &relayFallbackTestWorker{cookie: cookie, waitCompleted: true}
			return worker
		}),
	)
	_, _ = svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":               false,
		"target_cid":            "7777",
		"relay_offline_enabled": true,
		"relay_offline_cookie":  "UID=4444_A_1; CID=c; SEID=s",
	}, "test")

	// Dry-run=true: zero outbound calls to primary or relay.
	dry := true
	dryRes, err := svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		TargetCID: "7777",
		DryRun:    &dry,
	})
	if err != nil || dryRes["dry_run"] != true || primary.offlineCalls.Load() != 0 || worker != nil {
		t.Fatalf("dry_run must perform zero outbound calls: res=%+v err=%v primaryCalls=%d worker=%v", dryRes, err, primary.offlineCalls.Load(), worker)
	}

	// Live call: primary receive fails -> share revoked, relay temp folder NOT deleted.
	_, err = svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		TargetCID: "7777",
	})
	if err == nil {
		t.Fatalf("expected error when primary ReceiveShare fails")
	}
	if worker == nil || !worker.shareCanceled || len(worker.deletedFIDs) != 0 {
		t.Fatalf("expected share revoked and temp folder preserved on primary receive error, got %+v", worker)
	}
}
