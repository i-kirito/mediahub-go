package ingestion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/legacycrypto"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/migrations"
)

var sqliteTSPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)

type fakeDownloader struct {
	mu          sync.Mutex
	pingErr     map[int64]error
	listErr     map[int64]error
	deleteErr   error
	tasks       map[int64][]DownloadTask
	deleted     []string
	deleteCalls atomic.Int32
}

func (f *fakeDownloader) Ping(_ context.Context, client DownloadClientConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pingErr != nil {
		if err := f.pingErr[client.ID]; err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeDownloader) ListTasks(_ context.Context, client DownloadClientConfig) ([]DownloadTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		if err := f.listErr[client.ID]; err != nil {
			return nil, err
		}
	}
	src := f.tasks[client.ID]
	out := make([]DownloadTask, len(src))
	copy(out, src)
	return out, nil
}

func (f *fakeDownloader) DeleteTasks(_ context.Context, _ DownloadClientConfig, hashes []string, _ bool) error {
	f.deleteCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, hashes...)
	return nil
}

type fakeTransferTester struct {
	results map[string]TransferTestResult
}

func (f *fakeTransferTester) TestBackend(_ context.Context, backend string, cfg TransferSettings) TransferTestResult {
	if res, ok := f.results[backend]; ok {
		return res
	}
	return defaultTestBackend(backend, cfg)
}

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func TestEnsureSchemaIdempotentAndTimestamps(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 4, 30, 0, 123456789, time.UTC)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey([]byte("unit-test-secret-key-32-bytes!!")),
		WithClock(func() time.Time { return now }),
	)

	// Calling EnsureSchema repeatedly must be idempotent.
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("first EnsureSchema failed: %v", err)
	}
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema failed: %v", err)
	}

	// Verify fixed-width 2006-01-02T15:04:05.000000000Z timestamp in SQLite rows.
	cookie := "UID=12345_secret_cookie_value"
	_, err := svc.SaveTransferSettings(context.Background(), TransferSettingsUpdate{
		Cloud115: &struct {
			Enabled         *bool   `json:"enabled,omitempty"`
			Cookie          *string `json:"cookie,omitempty"`
			ClearCookie     bool    `json:"clear_cookie,omitempty"`
			TargetCID       *string `json:"target_cid,omitempty"`
			BatchSize       *int    `json:"batch_size,omitempty"`
			BatchCooldownMS *int64  `json:"batch_cooldown_ms,omitempty"`
		}{
			Cookie: &cookie,
		},
	}, "admin")
	if err != nil {
		t.Fatalf("SaveTransferSettings: %v", err)
	}

	var updatedAt, rawValue string
	err = mgr.MediaHub.Reader.QueryRow(
		`SELECT updated_at, value_json FROM system_settings WHERE key = ?`,
		transferSettingsKey,
	).Scan(&updatedAt, &rawValue)
	if err != nil {
		t.Fatalf("query system_settings: %v", err)
	}
	if !sqliteTSPattern.MatchString(updatedAt) {
		t.Fatalf("expected fixed-width UTC timestamp, got %q", updatedAt)
	}
	if strings.Contains(rawValue, cookie) {
		t.Fatalf("expected secret cookie to be encrypted at rest, got plaintext in value_json")
	}
}

func TestDownloadCenterStatusTasksFakeSeedsAndCleanupRun(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	var currentNow atomic.Value
	currentNow.Store(now)

	dl := &fakeDownloader{
		tasks: map[int64][]DownloadTask{
			1: {
				{
					ID:              "t1",
					Hash:            "hash-good",
					Name:            "Ubuntu.24.04.mkv",
					State:           "downloading",
					Progress:        55,
					SizeBytes:       1000,
					DownloadedBytes: 550,
					DownloadSpeed:   102400,
					Seeds:           10,
					Peers:           5,
					Category:        "movies",
					AddedAt:         now.Add(-10 * time.Minute).Format(SQLiteTimeLayout),
				},
				{
					ID:              "t2",
					Hash:            "hash-trap",
					Name:            "Movie.2026.1080p.exe",
					State:           "stalled",
					Progress:        10,
					SizeBytes:       1000,
					DownloadedBytes: 100,
					DownloadSpeed:   0,
					Seeds:           0,
					Peers:           0,
					Category:        "movies",
					AddedAt:         now.Add(-5 * time.Minute).Format(SQLiteTimeLayout),
				},
				{
					ID:              "t3",
					Hash:            "hash-stalled",
					Name:            "Old.Dead.Torrent.mkv",
					State:           "stalled",
					Progress:        12,
					SizeBytes:       2000,
					DownloadedBytes: 240,
					DownloadSpeed:   0,
					Seeds:           0,
					Peers:           0,
					Category:        "tv",
					AddedAt:         now.Add(-45 * time.Minute).Format(SQLiteTimeLayout),
				},
				{
					ID:            "t4",
					Hash:          "hash-protected",
					Name:          "Protected.Trap.exe",
					State:         "stalled",
					Progress:      0,
					SizeBytes:     500,
					DownloadSpeed: 0,
					Category:      "keep",
					AddedAt:       now.Add(-60 * time.Minute).Format(SQLiteTimeLayout),
				},
			},
			2: {},
		},
		pingErr: map[int64]error{
			2: errors.New("connect failed: password=supersecretqbpass token=abc123"),
		},
	}

	bt := throttle.NewBatchThrottle(throttle.Config{NowFunc: func() time.Time { return currentNow.Load().(time.Time) }})

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithDownloader(dl),
		WithDownloadClients(
			DownloadClientConfig{
				ID:         1,
				Name:       "qB-Main",
				ClientType: "qbittorrent",
				BaseURL:    "http://127.0.0.1:8080",
				Password:   "supersecretqbpass",
				Enabled:    true,
				IsDefault:  true,
			},
			DownloadClientConfig{
				ID:         2,
				Name:       "TR-Backup",
				ClientType: "transmission",
				BaseURL:    "http://user:supersecretqbpass@127.0.0.1:9091",
				Password:   "supersecretqbpass",
				Enabled:    true,
			},
		),
		WithThrottle(bt),
		WithCleanupPolicy(CleanupPolicy{
			Enabled:           true,
			DryRunDefault:     true,
			IntervalMinutes:   15,
			StalledMinutes:    30,
			ProtectCategories: []string{"keep"},
		}),
		WithClock(func() time.Time { return currentNow.Load().(time.Time) }),
	)

	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. GET /api/download-center/status (check degradation + secret redaction)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download-center/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "supersecretqbpass") || strings.Contains(rec.Body.String(), "abc123") {
		t.Fatalf("secret leaked in /api/download-center/status: %s", rec.Body.String())
	}
	var statusResp DownloadCenterStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if statusResp.Status != "degraded" || statusResp.ClientsOnline != 1 || statusResp.TotalTasks != 4 || statusResp.FakeSeedCount != 3 {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}

	// 2. GET /api/download-center/tasks?fake_only=true
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download-center/tasks?fake_only=true", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("tasks code = %d", rec.Code)
	}
	var tasksResp DownloadTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tasksResp); err != nil {
		t.Fatalf("decode tasks: %v", err)
	}
	if tasksResp.Total != 3 {
		t.Fatalf("expected 3 fake tasks, got %d (%+v)", tasksResp.Total, tasksResp.Items)
	}

	// 3. GET /api/download-center/fake-seeds
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download-center/fake-seeds", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("fake-seeds code = %d", rec.Code)
	}
	var fakeResp FakeSeedsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &fakeResp); err != nil {
		t.Fatalf("decode fake-seeds: %v", err)
	}
	if fakeResp.Total != 3 {
		t.Fatalf("expected 3 fake seeds, got %d", fakeResp.Total)
	}

	// 4. POST /api/download-center/cleanup-run with empty body MUST default DryRun=true
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/download-center/cleanup-run", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup-run dry default code = %d, body = %s", rec.Code, rec.Body.String())
	}
	var dryRunResp CleanupRunResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &dryRunResp); err != nil {
		t.Fatalf("decode dry cleanup-run: %v", err)
	}
	if !dryRunResp.DryRun || !dryRunResp.Run.DryRun {
		t.Fatalf("expected default dry_run=true, got %+v", dryRunResp)
	}
	if dryRunResp.Run.MatchedCount != 2 || dryRunResp.Run.DeletedCount != 0 {
		t.Fatalf("expected 2 matched (excluding protected) and 0 deleted, got %+v", dryRunResp.Run)
	}
	if dl.deleteCalls.Load() != 0 {
		t.Fatalf("expected 0 DeleteTasks calls during dry run, got %d", dl.deleteCalls.Load())
	}

	// 5. POST /api/download-center/cleanup-run with {"dry_run": false} deletes non-protected fake seeds
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/download-center/cleanup-run", bytes.NewBufferString(`{"dry_run":false}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup-run real code = %d, body = %s", rec.Code, rec.Body.String())
	}
	var realRunResp CleanupRunResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &realRunResp); err != nil {
		t.Fatalf("decode real cleanup-run: %v", err)
	}
	if realRunResp.DryRun || realRunResp.Run.DeletedCount != 2 {
		t.Fatalf("expected dry_run=false and 2 deleted, got %+v", realRunResp)
	}
	if dl.deleteCalls.Load() != 1 {
		t.Fatalf("expected 1 DeleteTasks call, got %d", dl.deleteCalls.Load())
	}

	// 6. GET /api/download-center/cleanup-status and cleanup-history
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download-center/cleanup-status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup-status code = %d", rec.Code)
	}
	var cleanStatus CleanupStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cleanStatus); err != nil {
		t.Fatalf("decode cleanup-status: %v", err)
	}
	if cleanStatus.TotalRuns != 2 || cleanStatus.TotalDeleted != 2 || cleanStatus.LastRun == nil {
		t.Fatalf("unexpected cleanup-status: %+v", cleanStatus)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download-center/cleanup-history?dry_run=false", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup-history code = %d", rec.Code)
	}
	var cleanHist CleanupHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cleanHist); err != nil {
		t.Fatalf("decode cleanup-history: %v", err)
	}
	if cleanHist.TotalRuns != 1 || cleanHist.TotalItems != 2 {
		t.Fatalf("unexpected cleanup-history counts: %+v", cleanHist)
	}

	// Verify cleanup timestamps stored in telemetry DB match SQLiteTimeLayout.
	var startedAt string
	if err := mgr.Telemetry.Reader.QueryRow(`SELECT started_at FROM download_cleanup_runs LIMIT 1`).Scan(&startedAt); err != nil {
		t.Fatalf("query cleanup_runs timestamp: %v", err)
	}
	if !sqliteTSPattern.MatchString(startedAt) {
		t.Fatalf("expected SQLiteTimeLayout in cleanup_runs, got %q", startedAt)
	}
}

func TestTransferSettingsRedactionAndSecretPreservation(t *testing.T) {
	mgr := openTestDB(t)
	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Format: "json"})

	raw115Cookie := "UID=998877; CID=abcdef0123456789; SEID=supersecret115seid"
	rawCD2Pass := "cd2-ultra-secret-password"
	rawCD2Tok := "cd2-api-token-987654321"
	rawCMSTok := "cms-secret-token-xyz123"
	rawMPTok := "mp-secret-apikey-456789"
	rawQuarkCookie := "quark_sess=verysecretquarkvalue"

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey([]byte("transfer-encryption-key-material")),
		WithLogger(logger),
		WithTransferTester(&fakeTransferTester{
			results: map[string]TransferTestResult{
				"115": {
					Backend:    "115",
					Configured: true,
					OK:         false,
					Message:    "probe failed with cookie=" + raw115Cookie + " token=" + rawCMSTok,
				},
			},
		}),
	)

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. Save initial secrets
	saveBody := `{
		"default_backend": "115",
		"auto_transfer": true,
		"cloud115": {"enabled": true, "cookie": "` + raw115Cookie + `", "target_cid": "123456"},
		"cd2": {"enabled": true, "base_url": "http://127.0.0.1:19798", "username": "admin", "password": "` + rawCD2Pass + `", "api_token": "` + rawCD2Tok + `"},
		"cms": {"enabled": true, "base_url": "http://127.0.0.1:9527", "api_token": "` + rawCMSTok + `"},
		"moviepilot": {"enabled": true, "base_url": "http://127.0.0.1:3000", "token": "` + rawMPTok + `"},
		"quark": {"enabled": true, "cookie": "` + rawQuarkCookie + `", "target_dir_fid": "qdir1"}
	}`
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/transfer-settings", bytes.NewBufferString(saveBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save transfer settings code = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Ensure NO plaintext secret appears in POST response, GET response, or logs.
	for _, secret := range []string{raw115Cookie, rawCD2Pass, rawCD2Tok, rawCMSTok, rawMPTok, rawQuarkCookie} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("POST response leaked plaintext secret %q", secret)
		}
		if strings.Contains(logBuf.String(), secret) {
			t.Fatalf("logs leaked plaintext secret %q", secret)
		}
	}

	// 2. GET /api/system/transfer-settings
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/system/transfer-settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("get transfer settings code = %d", rec.Code)
	}
	getBody := rec.Body.String()
	for _, secret := range []string{raw115Cookie, rawCD2Pass, rawCD2Tok, rawCMSTok, rawMPTok, rawQuarkCookie} {
		if strings.Contains(getBody, secret) {
			t.Fatalf("GET response leaked plaintext secret %q", secret)
		}
	}
	var view TransferSettingsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode view: %v", err)
	}
	if !view.Cloud115.HasCookie || !view.CD2.HasPassword || !view.CD2.HasAPIToken || !view.CMS.HasAPIToken || !view.MoviePilot.HasToken || !view.Quark.HasCookie {
		t.Fatalf("expected all secret presence booleans true, got %+v", view)
	}

	// 3. Partial POST omitting / sending masked / empty secrets MUST preserve existing secrets!
	updateBody := `{
		"default_backend": "cms",
		"cloud115": {"target_cid": "654321", "cookie": "` + view.Cloud115.CookieMasked + `"},
		"cd2": {"mount_path": "/CloudNAS/115", "password": "", "api_token": "[REDACTED]"},
		"cms": {"base_url": "http://127.0.0.1:9528"}
	}`
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/transfer-settings", bytes.NewBufferString(updateBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("partial update code = %d, body = %s", rec.Code, rec.Body.String())
	}

	internal, found, err := svc.store.GetTransferSettings(context.Background())
	if err != nil || !found {
		t.Fatalf("load internal transfer settings: found=%v err=%v", found, err)
	}
	if internal.Cloud115Cookie != raw115Cookie ||
		internal.CD2Password != rawCD2Pass ||
		internal.CD2APIToken != rawCD2Tok ||
		internal.CMSAPIToken != rawCMSTok ||
		internal.MoviePilotToken != rawMPTok ||
		internal.QuarkCookie != rawQuarkCookie {
		t.Fatalf("partial update overwrote preserved secrets: %+v", internal)
	}
	if internal.Cloud115TargetCID != "654321" || internal.CD2MountPath != "/CloudNAS/115" || internal.DefaultBackend != "cms" {
		t.Fatalf("non-secret updates not applied: %+v", internal)
	}

	// 4. Test endpoint must redact secrets even if tester embeds them in Message
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/transfer-settings/test", bytes.NewBufferString(`{"target":"115"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("test transfer code = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), raw115Cookie) || strings.Contains(rec.Body.String(), rawCMSTok) {
		t.Fatalf("test response leaked secret: %s", rec.Body.String())
	}

	// 5. Explicit clear_cookie wipes only that secret
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/transfer-settings", bytes.NewBufferString(`{"quark":{"clear_cookie":true}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear quark cookie code = %d", rec.Code)
	}
	internal2, _, _ := svc.store.GetTransferSettings(context.Background())
	if internal2.QuarkCookie != "" || internal2.Cloud115Cookie != raw115Cookie {
		t.Fatalf("clear_cookie did not behave as expected: quark=%q 115=%q", internal2.QuarkCookie, internal2.Cloud115Cookie)
	}
}

func TestTransferSettings_FailClosedWithoutEncryptionKeyAndRestartDecryption(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// 1. Without encryption key, saving any non-empty secret MUST fail closed (ErrEncryptionKeyRequired)
	noKeySvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
	)
	rawCookie := "UID=12345; CID=secretcid; SEID=secretseid"
	_, err := noKeySvc.SaveTransferSettings(ctx, TransferSettingsUpdate{
		Cloud115Cookie: &rawCookie,
	}, "admin")
	if !errors.Is(err, ErrEncryptionKeyRequired) {
		t.Fatalf("expected ErrEncryptionKeyRequired without secret key, got %v", err)
	}
	var count int
	if qErr := mgr.MediaHub.Reader.QueryRow(`SELECT COUNT(1) FROM system_settings WHERE key = ?`, transferSettingsKey).Scan(&count); qErr != nil {
		t.Fatalf("query system_settings: %v", qErr)
	}
	if count != 0 {
		t.Fatalf("expected 0 persisted transfer_settings rows on fail-closed reject, got %d", count)
	}

	// 2. Without JWT_SECRET env, auth.Service persists a stable secret in kv_state and DeriveKey survives restart
	authSvc1, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:        mgr.MediaHub,
		EnvLookup: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatalf("auth.NewService #1: %v", err)
	}
	svc1 := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey(authSvc1.DeriveKey("ingestion-transfer-settings")),
	)
	cmsToken := "cms-persisted-secret-token"
	if _, err := svc1.SaveTransferSettings(ctx, TransferSettingsUpdate{
		Cloud115Cookie: &rawCookie,
		CMSAPIToken:    &cmsToken,
	}, "admin"); err != nil {
		t.Fatalf("svc1.SaveTransferSettings: %v", err)
	}

	// Verify DB row is encrypted (no plaintext)
	var storedJSON string
	if err := mgr.MediaHub.Reader.QueryRow(`SELECT value_json FROM system_settings WHERE key = ?`, transferSettingsKey).Scan(&storedJSON); err != nil {
		t.Fatalf("query stored transfer_settings: %v", err)
	}
	if strings.Contains(storedJSON, rawCookie) || strings.Contains(storedJSON, cmsToken) {
		t.Fatalf("plaintext secret leaked into sqlite value_json: %s", storedJSON)
	}

	// Simulate process restart: new auth.Service without JWT_SECRET reads kv_state and derives identical key
	authSvc2, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:        mgr.MediaHub,
		EnvLookup: func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatalf("auth.NewService #2: %v", err)
	}
	svc2 := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey(authSvc2.DeriveKey("ingestion-transfer-settings")),
	)
	loaded, found, err := svc2.store.GetTransferSettings(ctx)
	if err != nil || !found {
		t.Fatalf("svc2.GetTransferSettings failed: found=%v err=%v", found, err)
	}
	if loaded.Cloud115Cookie != rawCookie || loaded.CMSAPIToken != cmsToken {
		t.Fatalf("restarted service failed to decrypt transfer settings: got cookie=%q cms=%q", loaded.Cloud115Cookie, loaded.CMSAPIToken)
	}
}

func TestCleanup_ExplicitHashesRespectProtectedCategoryAndForce(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	dl := &fakeDownloader{
		tasks: map[int64][]DownloadTask{
			1: {
				{
					ID:       "t-keep",
					Hash:     "hash-protected-keep",
					Name:     "Protected.Movie.mkv",
					State:    "seeding",
					Progress: 100,
					Category: "keep",
				},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithDownloader(dl),
		WithDownloadClients(DownloadClientConfig{
			ID:         1,
			Name:       "qB",
			ClientType: "qbittorrent",
			BaseURL:    "http://127.0.0.1:8080",
			Enabled:    true,
		}),
		WithCleanupPolicy(CleanupPolicy{
			Enabled:           true,
			DryRunDefault:     true,
			ProtectCategories: []string{"keep"},
		}),
	)

	// 1. Explicit hash targeting protected category with force=false MUST skip and NOT delete.
	dryFalse := false
	resSkip, err := svc.RunCleanup(ctx, CleanupRunRequest{
		DryRun: &dryFalse,
		Hashes: []string{"hash-protected-keep"},
		Force:  false,
	}, "manual")
	if err != nil {
		t.Fatalf("RunCleanup force=false: %v", err)
	}
	if resSkip.Run.MatchedCount != 0 || resSkip.Run.DeletedCount != 0 || dl.deleteCalls.Load() != 0 {
		t.Fatalf("expected protected category hash to be skipped when force=false, got run=%+v deleteCalls=%d", resSkip.Run, dl.deleteCalls.Load())
	}
	if len(resSkip.Items) != 1 || resSkip.Items[0].Action != "skipped" {
		t.Fatalf("expected skipped history item for protected hash, got %+v", resSkip.Items)
	}

	// 2. Explicit hash with force=true IS allowed and history marks forced.
	resForce, err := svc.RunCleanup(ctx, CleanupRunRequest{
		DryRun: &dryFalse,
		Hashes: []string{"hash-protected-keep"},
		Force:  true,
		Reason: "admin_override",
	}, "manual")
	if err != nil {
		t.Fatalf("RunCleanup force=true: %v", err)
	}
	if resForce.Run.MatchedCount != 1 || resForce.Run.DeletedCount != 1 || dl.deleteCalls.Load() != 1 {
		t.Fatalf("expected forced cleanup to delete 1, got run=%+v deleteCalls=%d", resForce.Run, dl.deleteCalls.Load())
	}
	if len(resForce.Items) != 1 || !resForce.Items[0].Forced || !strings.Contains(resForce.Items[0].Reason, "forced:") {
		t.Fatalf("expected forced marker in cleanup history item, got %+v", resForce.Items)
	}
}

func TestStoreLegacyENC2DecryptionFailClosedAndReEncrypt(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

	legacyKey := "synthetic-legacy-secret-key-0123456789"
	nativeKey := []byte("synthetic-native-secret-key-0123456789")

	qbPassPlain := "synthetic-qb-password-01"
	cookiePlain := "UID=1001; CID=synthetic_cid; SEID=synthetic_seid"
	cd2PassPlain := "synthetic-cd2-pass-02"
	cmsTokPlain := "synthetic-cms-tok-03"
	mpTokPlain := "synthetic-mp-tok-04"
	quarkPlain := "synthetic-quark-cookie-05"

	enc2QBPass, err := legacycrypto.Encrypt(qbPassPlain, legacyKey)
	if err != nil {
		t.Fatalf("legacycrypto.Encrypt qb pass: %v", err)
	}
	enc2Cookie, err := legacycrypto.Encrypt(cookiePlain, legacyKey)
	if err != nil {
		t.Fatalf("legacycrypto.Encrypt 115 cookie: %v", err)
	}
	enc2CD2Pass, err := legacycrypto.Encrypt(cd2PassPlain, legacyKey)
	if err != nil {
		t.Fatalf("legacycrypto.Encrypt cd2 pass: %v", err)
	}
	enc2CMSTok, err := legacycrypto.Encrypt(cmsTokPlain, legacyKey)
	if err != nil {
		t.Fatalf("legacycrypto.Encrypt cms token: %v", err)
	}
	enc2MPTok, err := legacycrypto.Encrypt(mpTokPlain, legacyKey)
	if err != nil {
		t.Fatalf("legacycrypto.Encrypt mp token: %v", err)
	}
	enc2Quark, err := legacycrypto.Encrypt(quarkPlain, legacyKey)
	if err != nil {
		t.Fatalf("legacycrypto.Encrypt quark cookie: %v", err)
	}

	// Seed schema via a service with both native and legacy keys.
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey(nativeKey),
		WithLegacySecretKey("  "+legacyKey+"  "),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	ts := now.Format(SQLiteTimeLayout)
	// Insert a migrated download_client row with padded ENC2: password.
	res, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_clients (name, client_type, base_url, username, password_enc, enabled, is_default, verify_tls, default_category, created_at, updated_at)
		VALUES ('LegacyQB', 'qbittorrent', 'http://127.0.0.1:8080', 'admin', ?, 1, 1, 0, 'media', ?, ?)
	`, "  "+enc2QBPass+"  ", ts, ts)
	if err != nil {
		t.Fatalf("seed legacy download_client: %v", err)
	}
	clientID, _ := res.LastInsertId()

	// Insert migrated transfer_settings JSON carrying ENC2: ciphertexts.
	rawTransfer, err := json.Marshal(TransferSettings{
		DefaultBackend:  "115",
		Cloud115Enabled: true,
		Cloud115Cookie:  " " + enc2Cookie + " ",
		CD2Password:     enc2CD2Pass,
		CMSAPIToken:     enc2CMSTok,
		MoviePilotToken: enc2MPTok,
		QuarkCookie:     enc2Quark,
	})
	if err != nil {
		t.Fatalf("marshal transfer settings: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO system_settings (key, value_json, category, description, updated_by, updated_at)
		VALUES (?, ?, 'transfer', 'migrated', 'migration', ?)
	`, transferSettingsKey, string(rawTransfer), ts); err != nil {
		t.Fatalf("seed transfer_settings: %v", err)
	}

	// 1. With matching legacy secret key, both download_clients and transfer_settings decrypt cleanly.
	clients, err := svc.ListClientsForDispatch(ctx, false)
	if err != nil {
		t.Fatalf("ListClientsForDispatch: %v", err)
	}
	if len(clients) != 1 || clients[0].Password != qbPassPlain {
		t.Fatalf("expected decrypted ENC2 password %q, got %+v", qbPassPlain, clients)
	}

	loadedTransfer, found, err := svc.store.GetTransferSettings(ctx)
	if err != nil || !found {
		t.Fatalf("GetTransferSettings: found=%v err=%v", found, err)
	}
	if loadedTransfer.Cloud115Cookie != cookiePlain ||
		loadedTransfer.CD2Password != cd2PassPlain ||
		loadedTransfer.CMSAPIToken != cmsTokPlain ||
		loadedTransfer.MoviePilotToken != mpTokPlain ||
		loadedTransfer.QuarkCookie != quarkPlain {
		t.Fatalf("expected all ENC2 transfer secrets decrypted, got %+v", loadedTransfer)
	}

	// 2. Fail-closed: missing or wrong legacy secret key MUST return "" (never raw ENC2: ciphertext).
	for _, tc := range []struct {
		name string
		key  string
	}{
		{name: "missing_legacy_key", key: ""},
		{name: "wrong_legacy_key", key: "wrong-legacy-key-999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badSvc := NewService(
				WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
				WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
				WithSecretKey(nativeKey),
				WithLegacySecretKey(tc.key),
			)
			badClients, err := badSvc.ListClientsForDispatch(ctx, false)
			if err != nil {
				t.Fatalf("ListClientsForDispatch: %v", err)
			}
			if len(badClients) != 1 || badClients[0].Password != "" {
				t.Fatalf("expected fail-closed empty password, got %q", badClients[0].Password)
			}
			badTransfer, found, err := badSvc.store.GetTransferSettings(ctx)
			if err != nil || !found {
				t.Fatalf("GetTransferSettings: found=%v err=%v", found, err)
			}
			for field, val := range map[string]string{
				"Cloud115Cookie":  badTransfer.Cloud115Cookie,
				"CD2Password":     badTransfer.CD2Password,
				"CMSAPIToken":     badTransfer.CMSAPIToken,
				"MoviePilotToken": badTransfer.MoviePilotToken,
				"QuarkCookie":     badTransfer.QuarkCookie,
			} {
				if val != "" {
					t.Fatalf("expected fail-closed empty %s, got %q", field, val)
				}
			}
			// Padded enc:v1: must also fail closed when secret key is absent.
			noKeyStore := NewStore(nil, nil, nil, nil, nil)
			if got := noKeyStore.decryptString("  enc:v1:not-valid-base64  "); got != "" {
				t.Fatalf("expected padded enc:v1: to fail closed without key, got %q", got)
			}
		})
	}

	// 3. UpsertDownloadClient with empty password transparently upgrades valid ENC2: row to enc:v1: when hasKey is true.
	updated, err := svc.store.UpsertDownloadClient(ctx, DownloadClientConfig{
		ID:              clientID,
		Name:            "LegacyQB-Renamed",
		ClientType:      "qbittorrent",
		BaseURL:         "http://127.0.0.1:8080",
		Username:        "admin",
		Password:        "",
		Enabled:         true,
		IsDefault:       true,
		VerifyTLS:       false,
		DefaultCategory: "media",
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("UpsertDownloadClient upgrade: %v", err)
	}
	if updated.Password != qbPassPlain {
		t.Fatalf("expected upgraded client plaintext %q, got %q", qbPassPlain, updated.Password)
	}

	var storedPassEnc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT password_enc FROM download_clients WHERE id = ?`, clientID).Scan(&storedPassEnc); err != nil {
		t.Fatalf("query upgraded password_enc: %v", err)
	}
	if !strings.HasPrefix(storedPassEnc, encPrefix) {
		t.Fatalf("expected password_enc upgraded to %q prefix, got %q", encPrefix, storedPassEnc)
	}
	if legacycrypto.IsEncrypted(storedPassEnc) || strings.Contains(storedPassEnc, qbPassPlain) {
		t.Fatalf("unexpected password_enc after upgrade: %q", storedPassEnc)
	}

	// Verify upgraded row decrypts even WITHOUT legacy key.
	nativeOnlySvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey(nativeKey),
	)
	reloaded, err := nativeOnlySvc.ListClientsForDispatch(ctx, false)
	if err != nil || len(reloaded) != 1 || reloaded[0].Password != qbPassPlain {
		t.Fatalf("expected native-only reload to decrypt %q, got err=%v clients=%+v", qbPassPlain, err, reloaded)
	}
}
