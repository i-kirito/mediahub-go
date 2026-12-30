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

type slowAsyncRelayTestPrimary struct {
	stubCategoryCloud115
	mu           sync.Mutex
	filesByCID   map[string][]cloud115.FileEntry
	offlineErr   error
	materialize  atomic.Bool
	listCalls    atomic.Int32
	transferDone atomic.Bool
}

func (p *slowAsyncRelayTestPrimary) ListFiles(_ context.Context, cid string, _ int) ([]cloud115.FileEntry, error) {
	p.listCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.materialize.Load() {
		return append([]cloud115.FileEntry(nil), p.filesByCID[cid]...), nil
	}
	out := append([]cloud115.FileEntry(nil), p.filesByCID[cid]...)
	out = append(out, cloud115.FileEntry{
		FileID: "async-prim-1",
		CID:    cid,
		Name:   "Movie.mkv",
	})
	return out, nil
}

func (p *slowAsyncRelayTestPrimary) CreateOfflineTask(_ context.Context, _, _ string) (map[string]any, error) {
	return nil, p.offlineErr
}

func (p *slowAsyncRelayTestPrimary) TransferShare(_ context.Context, _, _, targetCID string) (*Cloud115TransferResult, error) {
	p.transferDone.Store(true)
	return &Cloud115TransferResult{Success: true, SavePath: targetCID, Message: "ok"}, nil
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

func TestCloud115OfflineFallback_DeferredBackgroundVerifyAndAutoCleanup(t *testing.T) {
	ctx := context.Background()
	primary := &slowAsyncRelayTestPrimary{
		offlineErr: fmt.Errorf("%w: %w", cloud115.ErrOfflineNotSubmitted, cloud115.ErrOfflineQuotaExhausted),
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
	defer svc.StopCloud115RelayVerifiers()
	svc.relayShareSettleDelay = -1
	svc.relaySyncVerifyInterval = 2 * time.Millisecond
	svc.relaySyncVerifyTimeout = 12 * time.Millisecond
	svc.relayBgVerifyInterval = 5 * time.Millisecond
	svc.relayBgVerifyTimeout = 2 * time.Second

	_, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":               false,
		"target_cid":            "8888",
		"relay_offline_enabled": true,
		"relay_offline_cookie":  "UID=5555_A_1; CID=c; SEID=s",
	}, "test")
	if err != nil {
		t.Fatalf("SavePluginConfig: %v", err)
	}

	res, err := svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:1234567890abcdef1234567890abcdef12345678",
		TargetCID: "8888",
		Title:     "SlowAsyncMovie",
	})
	if err != nil {
		t.Fatalf("TransferCloud115Offline deferred handoff failed: %v", err)
	}
	if res["submitted"] != true || res["relayed"] != true || res["pending"] != true {
		t.Fatalf("expected submitted=true relayed=true pending=true, got %+v", res)
	}
	if msg, _ := res["message"].(string); !strings.Contains(msg, "异步落盘中") {
		t.Fatalf("expected async deferred message, got %q", msg)
	}

	// Verify initial logs have info for pending/async receiving and ZERO error logs.
	logs, err := svc.ListPluginLogs(ctx, "cloud115", "", 50)
	if err != nil {
		t.Fatalf("ListPluginLogs: %v", err)
	}
	var sawPendingInfo bool
	for _, entry := range logs {
		if entry.Level == "error" {
			t.Fatalf("expected zero error logs on deferred async receive, got: %+v", entry)
		}
		if entry.Level == "info" && strings.Contains(entry.Message, "relay offline task pending/async receiving cid=8888") && strings.Contains(entry.Message, "异步落盘中") {
			sawPendingInfo = true
		}
	}
	if !sawPendingInfo {
		t.Fatalf("expected info log for pending/async receiving with message, got logs=%+v", logs)
	}

	// Before file appears: share and temp folder MUST still be preserved.
	worker.mu.Lock()
	canceledBefore := worker.shareCanceled
	deletedBefore := len(worker.deletedFIDs)
	worker.mu.Unlock()
	if canceledBefore || deletedBefore != 0 {
		t.Fatalf("share/temp folder cleaned up prematurely before materialization")
	}

	// Simulate primary file appearing; background verifier should verify, revoke share, delete temp folder, and log info.
	primary.materialize.Store(true)

	waitForCondition(t, 2*time.Second, func() bool {
		worker.mu.Lock()
		done := worker.shareCanceled && worker.deletedPID == "8001" && len(worker.deletedFIDs) == 1 && worker.deletedFIDs[0] == "8002"
		worker.mu.Unlock()
		return done
	})

	waitForCondition(t, 2*time.Second, func() bool {
		entries, lErr := svc.ListPluginLogs(ctx, "cloud115", "info", 50)
		if lErr != nil {
			return false
		}
		for _, entry := range entries {
			if strings.Contains(entry.Message, "relay async receive verified; share revoked and relay temp folder cleaned cid=8888") {
				return true
			}
		}
		return false
	})

	// Ensure zero error logs overall and active verifier slot released.
	errLogs, _ := svc.ListPluginLogs(ctx, "cloud115", "error", 50)
	if len(errLogs) != 0 {
		t.Fatalf("expected zero error logs, got %+v", errLogs)
	}
	waitForCondition(t, time.Second, func() bool {
		svc.relayBgMu.Lock()
		active := len(svc.relayBgActive)
		svc.relayBgMu.Unlock()
		return active == 0
	})
}

func TestCloud115OfflineFallback_DeferredBackgroundTimeoutLogsWarnAndPreserves(t *testing.T) {
	ctx := context.Background()
	primary := &slowAsyncRelayTestPrimary{
		offlineErr: fmt.Errorf("%w: %w", cloud115.ErrOfflineNotSubmitted, cloud115.ErrOfflineQuotaExhausted),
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
	defer svc.StopCloud115RelayVerifiers()
	svc.relayShareSettleDelay = -1
	svc.relaySyncVerifyInterval = 2 * time.Millisecond
	svc.relaySyncVerifyTimeout = 10 * time.Millisecond
	svc.relayBgVerifyInterval = 5 * time.Millisecond
	svc.relayBgVerifyTimeout = 30 * time.Millisecond

	_, _ = svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":               false,
		"target_cid":            "8889",
		"relay_offline_enabled": true,
		"relay_offline_cookie":  "UID=6666_A_1; CID=c; SEID=s",
	}, "test")

	res, err := svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "magnet:?xt=urn:btih:abcdef1234567890abcdef1234567890abcdef12",
		TargetCID: "8889",
	})
	if err != nil || res["pending"] != true {
		t.Fatalf("expected deferred pending result, got res=%+v err=%v", res, err)
	}

	// Wait for background timeout warn log.
	waitForCondition(t, 2*time.Second, func() bool {
		entries, lErr := svc.ListPluginLogs(ctx, "cloud115", "warn", 50)
		if lErr != nil {
			return false
		}
		for _, entry := range entries {
			if strings.Contains(entry.Message, "relay async receive unverified after") &&
				strings.Contains(entry.Message, "share and relay temp folder preserved cid=8889") {
				return true
			}
		}
		return false
	})

	worker.mu.Lock()
	canceled := worker.shareCanceled
	deletedCount := len(worker.deletedFIDs)
	worker.mu.Unlock()
	if canceled || deletedCount != 0 {
		t.Fatalf("timeout MUST preserve share and temp folder; canceled=%v deletedCount=%d", canceled, deletedCount)
	}
}

type blockingRelayPrimary struct {
	gate   <-chan struct{}
	hits   atomic.Int32
}

func (b *blockingRelayPrimary) Configured() bool { return true }
func (b *blockingRelayPrimary) DryRun() bool     { return false }
func (b *blockingRelayPrimary) ListFiles(ctx context.Context, _ string, _ int) ([]cloud115.FileEntry, error) {
	b.hits.Add(1)
	select {
	case <-b.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return nil, nil
}
func (b *blockingRelayPrimary) TransferShare(_ context.Context, req cloud115.TransferShareRequest) (*cloud115.TransferShareResult, error) {
	return &cloud115.TransferShareResult{OK: true, Confirmed: true, ShareCode: req.ShareCode, TargetCID: req.TargetCID}, nil
}

func TestCloud115DeferredCleanup_DeduplicationAndConcurrencyCap(t *testing.T) {
	svc := NewService(WithSecretKey([]byte("cloud115-relay-test-master-key-32")))
	svc.relayBgVerifyInterval = 5 * time.Millisecond
	svc.relayBgVerifyTimeout = 5 * time.Second

	gate := make(chan struct{})
	primary := &blockingRelayPrimary{gate: gate}
	worker := &relayFallbackTestWorker{cookie: "UID=7777_A_1", waitCompleted: true}

	// Nil and empty share code must be ignored cleanly.
	svc.scheduleCloud115DeferredCleanup(nil)
	svc.scheduleCloud115DeferredCleanup(&cloud115.RelayDeferredCleanup{PrimaryClient: primary, RelayClient: worker, ShareCode: "   "})

	// Schedule maxCloud115RelayBgVerifiers (16) unique share codes + duplicates.
	for i := 0; i < maxCloud115RelayBgVerifiers; i++ {
		code := fmt.Sprintf("sw3cap-%02d", i)
		task := &cloud115.RelayDeferredCleanup{
			PrimaryClient:  primary,
			RelayClient:    worker,
			TargetCID:      "9900",
			ShareCode:      code,
			OwnsTaskFolder: true,
			TaskFolderCID:  "8002",
			TempRootCID:    "8001",
		}
		svc.scheduleCloud115DeferredCleanup(task)
		// Duplicate shareCode must be deduplicated cleanly.
		svc.scheduleCloud115DeferredCleanup(task)
	}

	svc.relayBgMu.Lock()
	activeCount := len(svc.relayBgActive)
	svc.relayBgMu.Unlock()
	if activeCount != maxCloud115RelayBgVerifiers {
		t.Fatalf("active verifiers = %d, want %d", activeCount, maxCloud115RelayBgVerifiers)
	}

	// 17th unique shareCode must be rejected with a warn log and NOT exceed cap.
	svc.scheduleCloud115DeferredCleanup(&cloud115.RelayDeferredCleanup{
		PrimaryClient:  primary,
		RelayClient:    worker,
		TargetCID:      "9917",
		ShareCode:      "sw3cap-overflow",
		OwnsTaskFolder: true,
		TaskFolderCID:  "8002",
		TempRootCID:    "8001",
	})

	svc.relayBgMu.Lock()
	activeAfterOverflow := len(svc.relayBgActive)
	_, overflowTracked := svc.relayBgActive["sw3cap-overflow"]
	svc.relayBgMu.Unlock()
	if activeAfterOverflow != maxCloud115RelayBgVerifiers || overflowTracked {
		t.Fatalf("overflow task must not be scheduled: active=%d overflowTracked=%v", activeAfterOverflow, overflowTracked)
	}

	warnLogs, err := svc.ListPluginLogs(context.Background(), "cloud115", "warn", 50)
	if err != nil {
		t.Fatalf("ListPluginLogs: %v", err)
	}
	var sawCapWarn bool
	for _, entry := range warnLogs {
		if strings.Contains(entry.Message, "verifier limit reached (16)") && strings.Contains(entry.Message, "cid=9917") {
			sawCapWarn = true
			break
		}
	}
	if !sawCapWarn {
		t.Fatalf("expected warn log for verifier cap overflow, got %+v", warnLogs)
	}

	// Stop all active verifiers cleanly without deleting shares/folders.
	svc.StopCloud115RelayVerifiers()
	close(gate)

	svc.relayBgMu.Lock()
	activeFinal := len(svc.relayBgActive)
	svc.relayBgMu.Unlock()
	if activeFinal != 0 {
		t.Fatalf("expected 0 active verifiers after StopCloud115RelayVerifiers, got %d", activeFinal)
	}
	worker.mu.Lock()
	canceled := worker.shareCanceled
	deletedCount := len(worker.deletedFIDs)
	worker.mu.Unlock()
	if canceled || deletedCount != 0 {
		t.Fatalf("cancelled verifiers MUST preserve shares and temp folders; canceled=%v deletedCount=%d", canceled, deletedCount)
	}
}

func TestCloud115DeferredCleanup_ConcurrentStopRacePostStopNoOpZeroValueAndLog(t *testing.T) {
	t.Run("concurrent_schedule_and_stop_no_race_and_post_stop_noop", func(t *testing.T) {
		for round := 0; round < 20; round++ {
			svc := NewService(WithSecretKey([]byte("cloud115-relay-test-master-key-32")))
			svc.relayBgVerifyInterval = 2 * time.Millisecond
			svc.relayBgVerifyTimeout = 5 * time.Second

			gate := make(chan struct{})
			primary := &blockingRelayPrimary{gate: gate}
			worker := &relayFallbackTestWorker{cookie: "UID=8888_A_1", waitCompleted: true}

			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start
					for j := 0; j < 4; j++ {
						svc.scheduleCloud115DeferredCleanup(&cloud115.RelayDeferredCleanup{
							PrimaryClient:  primary,
							RelayClient:    worker,
							TargetCID:      "9920",
							ShareCode:      fmt.Sprintf("sw3race-%d-%d-%d", round, idx, j),
							OwnsTaskFolder: true,
							TaskFolderCID:  "8002",
							TempRootCID:    "8001",
						})
					}
				}(i)
			}
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				svc.StopCloud115RelayVerifiers()
			}()
			go func() {
				defer wg.Done()
				<-start
				svc.StopCloud115RelayVerifiers()
			}()

			close(start)
			wg.Wait()
			// Idempotent final stop ensures all started verifiers exited cleanly.
			svc.StopCloud115RelayVerifiers()
			close(gate)

			hitsAfterStop := primary.hits.Load()
			svc.scheduleCloud115DeferredCleanup(&cloud115.RelayDeferredCleanup{
				PrimaryClient:  primary,
				RelayClient:    worker,
				TargetCID:      "9921",
				ShareCode:      fmt.Sprintf("sw3afterstop-%d", round),
				OwnsTaskFolder: true,
				TaskFolderCID:  "8002",
				TempRootCID:    "8001",
			})

			svc.relayBgMu.Lock()
			active := len(svc.relayBgActive)
			stopped := svc.relayBgStopped
			svc.relayBgMu.Unlock()
			if !stopped || active != 0 {
				t.Fatalf("round %d: expected stopped=true active=0 after stop, got stopped=%v active=%d", round, stopped, active)
			}
			if primary.hits.Load() != hitsAfterStop {
				t.Fatalf("round %d: post-stop schedule unexpectedly invoked primary ListFiles", round)
			}
		}
	})

	t.Run("zero_value_service_stop_is_safe_and_blocks_future_schedule", func(t *testing.T) {
		var zeroSvc Service
		zeroSvc.StopCloud115RelayVerifiers()
		zeroSvc.StopCloud115RelayVerifiers()

		gate := make(chan struct{})
		defer close(gate)
		primary := &blockingRelayPrimary{gate: gate}
		worker := &relayFallbackTestWorker{cookie: "UID=8889_A_1", waitCompleted: true}

		zeroSvc.scheduleCloud115DeferredCleanup(&cloud115.RelayDeferredCleanup{
			PrimaryClient:  primary,
			RelayClient:    worker,
			TargetCID:      "9922",
			ShareCode:      "sw3zero",
			OwnsTaskFolder: true,
			TaskFolderCID:  "8002",
			TempRootCID:    "8001",
		})

		zeroSvc.relayBgMu.Lock()
		active := len(zeroSvc.relayBgActive)
		stopped := zeroSvc.relayBgStopped
		zeroSvc.relayBgMu.Unlock()
		if !stopped || active != 0 {
			t.Fatalf("zero-value Service expected stopped=true active=0, got stopped=%v active=%d", stopped, active)
		}
		if primary.hits.Load() != 0 {
			t.Fatalf("zero-value Service after stop must not invoke primary ListFiles, got %d hits", primary.hits.Load())
		}
	})

	t.Run("stop_cancellation_logs_stopped_instead_of_after_45m", func(t *testing.T) {
		svc := NewService(WithSecretKey([]byte("cloud115-relay-test-master-key-32")))
		svc.relayBgVerifyInterval = 5 * time.Millisecond
		// Keep default 45m timeout to ensure stop cancellation never reports "after 45m".
		svc.relayBgVerifyTimeout = defaultCloud115RelayBgVerifyTimeout

		gate := make(chan struct{})
		primary := &blockingRelayPrimary{gate: gate}
		worker := &relayFallbackTestWorker{cookie: "UID=8890_A_1", waitCompleted: true}

		svc.scheduleCloud115DeferredCleanup(&cloud115.RelayDeferredCleanup{
			PrimaryClient:  primary,
			RelayClient:    worker,
			TargetCID:      "9923",
			ShareCode:      "sw3stoplog",
			OwnsTaskFolder: true,
			TaskFolderCID:  "8002",
			TempRootCID:    "8001",
		})

		waitForCondition(t, time.Second, func() bool {
			return primary.hits.Load() > 0
		})

		svc.StopCloud115RelayVerifiers()
		close(gate)

		warnLogs, err := svc.ListPluginLogs(context.Background(), "cloud115", "warn", 50)
		if err != nil {
			t.Fatalf("ListPluginLogs: %v", err)
		}
		var sawStoppedLog bool
		for _, entry := range warnLogs {
			if strings.Contains(entry.Message, "after 45m") {
				t.Fatalf("stop cancellation must NOT log misleading timeout message: %q", entry.Message)
			}
			if strings.Contains(entry.Message, "verifier stopped before completion") && strings.Contains(entry.Message, "cid=9923") {
				sawStoppedLog = true
			}
		}
		if !sawStoppedLog {
			t.Fatalf("expected warn log containing 'verifier stopped before completion' for cid=9923, got %+v", warnLogs)
		}
		worker.mu.Lock()
		canceled := worker.shareCanceled
		deletedCount := len(worker.deletedFIDs)
		worker.mu.Unlock()
		if canceled || deletedCount != 0 {
			t.Fatalf("stop cancellation MUST preserve share and temp folder; canceled=%v deletedCount=%d", canceled, deletedCount)
		}
	})
}
