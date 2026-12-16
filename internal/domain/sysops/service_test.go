package sysops

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

// ---------------- Test Doubles ----------------

type fakeEmbyProvider struct {
	mu             sync.Mutex
	configured     bool
	sessions       []EmbySession
	users          map[string]EmbyUser
	mediaItems     []EmbyMediaItem
	disabledCalls  []string
	enabledCalls   []string
	policyUpdates  []string
	listMediaCalls atomic.Int32
	listDelay      time.Duration
}

func newFakeEmby() *fakeEmbyProvider {
	return &fakeEmbyProvider{
		configured: true,
		users:      make(map[string]EmbyUser),
	}
}

func (f *fakeEmbyProvider) Configured() bool { return f.configured }

func (f *fakeEmbyProvider) GetActiveSessions(_ context.Context) ([]EmbySession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]EmbySession, len(f.sessions))
	copy(out, f.sessions)
	return out, nil
}

func (f *fakeEmbyProvider) ListUsers(_ context.Context) ([]EmbyUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]EmbyUser, 0, len(f.users))
	for _, u := range f.users {
		out = append(out, u)
	}
	return out, nil
}

func (f *fakeEmbyProvider) GetUserByID(_ context.Context, userID string) (*EmbyUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[userID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := u
	return &cp, nil
}

func (f *fakeEmbyProvider) SetUserDisabled(_ context.Context, userID string, disabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if disabled {
		f.disabledCalls = append(f.disabledCalls, userID)
	} else {
		f.enabledCalls = append(f.enabledCalls, userID)
	}
	if u, ok := f.users[userID]; ok {
		u.Policy.IsDisabled = disabled
		f.users[userID] = u
	}
	return nil
}

func (f *fakeEmbyProvider) UpdateUserPolicy(_ context.Context, userID string, policy EmbyUserPolicy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.policyUpdates = append(f.policyUpdates, userID)
	if u, ok := f.users[userID]; ok {
		u.Policy = policy
		f.users[userID] = u
	}
	return nil
}

func (f *fakeEmbyProvider) ListMediaItems(_ context.Context, limit int) ([]EmbyMediaItem, error) {
	f.listMediaCalls.Add(1)
	if f.listDelay > 0 {
		time.Sleep(f.listDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit > 0 && len(f.mediaItems) > limit {
		return append([]EmbyMediaItem{}, f.mediaItems[:limit]...), nil
	}
	return append([]EmbyMediaItem{}, f.mediaItems...), nil
}

func openTestDBManager(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		DataDir:             dir,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	t.Cleanup(func() {
		_ = mgr.Close()
	})
	return mgr
}

func doReq(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode request body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{
		UserID:   "admin-1",
		Username: "admin",
		Role:     "admin",
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

// ---------------- 1. Audit Tests ----------------

func TestAuditSanitizationAndConcurrency(t *testing.T) {
	mgr := openTestDBManager(t)
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema failed: %v", err)
	}

	// Verify sensitive field sanitization across nested maps, inline strings, headers, and query strings.
	err := svc.RecordAudit(context.Background(), AuditEntry{
		UserID:       "u-admin",
		UserName:     "alice",
		Action:       "auth.login",
		ResourceType: "session",
		ResourceID:   "https://emby.local/Users?token=raw-emby-tok-999&uid=1",
		IPAddress:    "10.0.0.5",
		UserAgent:    "Mozilla/5.0 Cookie: session_id=supersecretcookie123",
		Details:      "Authorization: Bearer abc.def.ghi password=myPass123!",
		DetailsMap: map[string]any{
			"token":    "tok-secret-1",
			"password": "hunter2",
			"cookie":   "sid=xyz",
			"secret":   "s3cr3t",
			"nested": map[string]any{
				"api_key": "sk-1234567890abcdef",
				"safe":    "visible_value",
			},
		},
	})
	if err != nil {
		t.Fatalf("RecordAudit failed: %v", err)
	}

	// Concurrent RecordAudit stress test.
	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			_ = svc.RecordAudit(context.Background(), AuditEntry{
				UserID:   fmt.Sprintf("user-%d", i%3),
				UserName: fmt.Sprintf("actor-%d", i%3),
				Action:   "ops.test",
				Details:  fmt.Sprintf("token=leak-%d item=ok-%d", i, i),
			})
		}()
	}
	wg.Wait()

	router := svc.Routes()
	rr := doReq(t, router, http.MethodGet, "/api/audit/logs?actor=alice&limit=10", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/audit/logs status=%d body=%s", rr.Code, rr.Body.String())
	}
	var listResp AuditListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode audit logs: %v", err)
	}
	if listResp.Total != 1 || len(listResp.Items) != 1 {
		t.Fatalf("expected 1 alice log, got total=%d len=%d", listResp.Total, len(listResp.Items))
	}
	item := listResp.Items[0]
	if len(item.CreatedAt) != len(SQLiteTimeLayout) || !strings.HasSuffix(item.CreatedAt, "Z") {
		t.Fatalf("unexpected CreatedAt layout: %q", item.CreatedAt)
	}
	for _, leaked := range []string{"tok-secret-1", "hunter2", "sid=xyz", "s3cr3t", "sk-1234567890abcdef", "raw-emby-tok-999", "supersecretcookie123", "abc.def.ghi", "myPass123!"} {
		combined := item.Details + " " + item.ResourceID + " " + item.UserAgent
		if strings.Contains(combined, leaked) {
			t.Fatalf("sensitive material %q leaked in audit log: %s", leaked, combined)
		}
	}
	if !strings.Contains(item.Details, "visible_value") {
		t.Fatalf("expected non-sensitive nested field preserved, got: %s", item.Details)
	}

	// Verify pagination, q search, and summary.
	rrAll := doReq(t, router, http.MethodGet, "/api/audit/logs?action=ops.test&limit=5&offset=5", nil)
	if rrAll.Code != http.StatusOK {
		t.Fatalf("GET /api/audit/logs paged status=%d", rrAll.Code)
	}
	var paged AuditListResponse
	_ = json.Unmarshal(rrAll.Body.Bytes(), &paged)
	if paged.Total != workers || len(paged.Items) != 5 {
		t.Fatalf("expected total=%d page=5, got total=%d len=%d", workers, paged.Total, len(paged.Items))
	}

	rrSum := doReq(t, router, http.MethodGet, "/api/audit/summary", nil)
	if rrSum.Code != http.StatusOK {
		t.Fatalf("GET /api/audit/summary status=%d", rrSum.Code)
	}
	var sumResp AuditSummaryResponse
	_ = json.Unmarshal(rrSum.Body.Bytes(), &sumResp)
	if sumResp.Total != workers+1 {
		t.Fatalf("expected total=%d in summary, got %d", workers+1, sumResp.Total)
	}
}

// ---------------- 2. Concurrent Playback Risk Tests ----------------

func TestRiskDetectionAndDryRun(t *testing.T) {
	mgr := openTestDBManager(t)
	emby := newFakeEmby()
	emby.users["u1"] = EmbyUser{ID: "u1", Name: "bob", Policy: EmbyUserPolicy{IsAdministrator: false}}
	emby.users["admin1"] = EmbyUser{ID: "admin1", Name: "root", Policy: EmbyUserPolicy{IsAdministrator: true}}
	emby.sessions = []EmbySession{
		// u1 playing on 3 devices across 2 IPs -> violates MaxConcurrentDevices=2 and MaxConcurrentIPs=1
		{SessionID: "s1", UserID: "u1", UserName: "bob", DeviceID: "dev1", RemoteEndPoint: "1.1.1.1:5000", IsPlaying: true, ItemID: "m1"},
		{SessionID: "s2", UserID: "u1", UserName: "bob", DeviceID: "dev2", RemoteEndPoint: "2.2.2.2:5001", IsPlaying: true, ItemID: "m2"},
		{SessionID: "s3", UserID: "u1", UserName: "bob", DeviceID: "dev3", RemoteEndPoint: "2.2.2.2:5002", IsPlaying: true, ItemID: "m3"},
		// admin1 exempt
		{SessionID: "s4", UserID: "admin1", UserName: "root", DeviceID: "dA", RemoteEndPoint: "3.3.3.3", IsPlaying: true, ItemID: "m4"},
		{SessionID: "s5", UserID: "admin1", UserName: "root", DeviceID: "dB", RemoteEndPoint: "4.4.4.4", IsPlaying: true, ItemID: "m5"},
	}

	// First test with WithDryRun(true): must detect violation but NEVER disable u1 in Emby.
	drySvc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithEmbyProvider(emby),
		WithDryRun(true),
	)
	_ = drySvc.EnsureSchema(context.Background())
	dryRouter := drySvc.Routes()

	rrRules := doReq(t, dryRouter, http.MethodPost, "/api/risk/rules", map[string]any{
		"max_concurrent_streams": 2,
		"max_concurrent_devices": 2,
		"max_concurrent_ips":     1,
		"auto_disable_user":      true,
		"exempt_admins":          true,
		"dry_run":                false, // even if rules try false, service DryRun(true) must hold!
	})
	if rrRules.Code != http.StatusOK {
		t.Fatalf("POST /api/risk/rules status=%d body=%s", rrRules.Code, rrRules.Body.String())
	}

	rrCheckDry := doReq(t, dryRouter, http.MethodPost, "/api/risk/check", map[string]any{"dry_run": false})
	if rrCheckDry.Code != http.StatusOK {
		t.Fatalf("POST /api/risk/check status=%d body=%s", rrCheckDry.Code, rrCheckDry.Body.String())
	}
	var dryCheck RiskCheckResponse
	_ = json.Unmarshal(rrCheckDry.Body.Bytes(), &dryCheck)
	if !dryCheck.DryRun || dryCheck.ViolationsFound != 1 || dryCheck.UsersDisabled != 0 {
		t.Fatalf("expected dry_run violation=1 disabled=0, got %+v", dryCheck)
	}
	if dryCheck.Events[0].Action != "would_block" {
		t.Fatalf("expected action=would_block in DryRun, got %s", dryCheck.Events[0].Action)
	}
	if len(emby.disabledCalls) != 0 {
		t.Fatalf("DryRun must NEVER call Emby SetUserDisabled, got %v", emby.disabledCalls)
	}

	// Now test live service (DryRun=false): must disable u1 and then unblock u1.
	liveSvc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithEmbyProvider(emby),
		WithDryRun(false),
	)
	liveRouter := liveSvc.Routes()
	rrCheckLive := doReq(t, liveRouter, http.MethodPost, "/api/risk/check", nil)
	if rrCheckLive.Code != http.StatusOK {
		t.Fatalf("live check status=%d body=%s", rrCheckLive.Code, rrCheckLive.Body.String())
	}
	var liveCheck RiskCheckResponse
	_ = json.Unmarshal(rrCheckLive.Body.Bytes(), &liveCheck)
	if liveCheck.DryRun || liveCheck.ViolationsFound != 1 || liveCheck.UsersDisabled != 1 {
		t.Fatalf("expected live violation=1 disabled=1, got %+v", liveCheck)
	}
	if len(emby.disabledCalls) != 1 || emby.disabledCalls[0] != "u1" {
		t.Fatalf("expected SetUserDisabled(u1), got %v", emby.disabledCalls)
	}

	// Unblock u1.
	rrUnblock := doReq(t, liveRouter, http.MethodPost, "/api/risk/users/u1/unblock", map[string]any{"reason": "verified"})
	if rrUnblock.Code != http.StatusOK {
		t.Fatalf("unblock status=%d body=%s", rrUnblock.Code, rrUnblock.Body.String())
	}
	if len(emby.enabledCalls) != 1 || emby.enabledCalls[0] != "u1" {
		t.Fatalf("expected SetUserDisabled(u1, false), got %v", emby.enabledCalls)
	}

	rrStatus := doReq(t, liveRouter, http.MethodGet, "/api/risk/status", nil)
	if rrStatus.Code != http.StatusOK {
		t.Fatalf("GET /api/risk/status status=%d", rrStatus.Code)
	}
	var st RiskStatusResponse
	_ = json.Unmarshal(rrStatus.Body.Bytes(), &st)
	if st.TotalEvents != 2 || st.BlockedUsersCount != 0 {
		t.Fatalf("expected total_events=2 blocked_users=0 after unblock, got %+v", st)
	}
}

// ---------------- 3. Quality Insight & Singleflight Tests ----------------

func TestInsightAggregationsAndSingleflight(t *testing.T) {
	mgr := openTestDBManager(t)
	emby := newFakeEmby()
	emby.listDelay = 30 * time.Millisecond
	emby.mediaItems = []EmbyMediaItem{
		{
			ID: "1", Name: "4K Movie", Type: "Movie", LibraryName: "Movies", SizeBytes: 40_000_000_000, Bitrate: 35_000_000,
			Streams: []EmbyMediaStream{{Type: "video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "Dolby Vision"}},
		},
		{
			ID: "2", Name: "720p Old", Type: "Movie", LibraryName: "Movies", SizeBytes: 2_000_000_000, Bitrate: 1_500_000,
			Streams: []EmbyMediaStream{{Type: "video", Codec: "h264", Width: 1280, Height: 720}},
		},
	}

	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithEmbyProvider(emby),
		WithInsightCacheTTL(5*time.Minute),
	)
	_ = svc.EnsureSchema(context.Background())
	router := svc.Routes()

	// Concurrent summary calls must be deduplicated via singleflight (ListMediaItems called once).
	var wg sync.WaitGroup
	const callers = 8
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			rr := doReq(t, router, http.MethodGet, "/api/insight/summary", nil)
			if rr.Code != http.StatusOK {
				t.Errorf("GET /api/insight/summary status=%d", rr.Code)
			}
		}()
	}
	wg.Wait()

	if calls := emby.listMediaCalls.Load(); calls != 1 {
		t.Fatalf("expected singleflight to coalesce 8 concurrent calls into 1 loader call, got %d", calls)
	}

	// Next call should be a cache hit.
	rrHit := doReq(t, router, http.MethodGet, "/api/insight/summary", nil)
	var sum InsightSummaryResponse
	_ = json.Unmarshal(rrHit.Body.Bytes(), &sum)
	if !sum.Cached || sum.TotalItems != 2 || sum.DoViCount != 1 || sum.LowQualityCount != 1 {
		t.Fatalf("unexpected cached insight summary: %+v", sum)
	}

	rrCodecs := doReq(t, router, http.MethodGet, "/api/insight/codecs", nil)
	if rrCodecs.Code != http.StatusOK {
		t.Fatalf("GET /api/insight/codecs status=%d", rrCodecs.Code)
	}
	rrRes := doReq(t, router, http.MethodGet, "/api/insight/resolutions", nil)
	if rrRes.Code != http.StatusOK {
		t.Fatalf("GET /api/insight/resolutions status=%d", rrRes.Code)
	}
	rrLow := doReq(t, router, http.MethodGet, "/api/insight/low-quality", nil)
	if rrLow.Code != http.StatusOK {
		t.Fatalf("GET /api/insight/low-quality status=%d", rrLow.Code)
	}
	var low InsightLowQualityResponse
	_ = json.Unmarshal(rrLow.Body.Bytes(), &low)
	if low.Total != 1 || low.Items[0].ItemID != "2" {
		t.Fatalf("expected low-quality item 2, got %+v", low)
	}
}

// ---------------- 4. Scrape History & 30-day TTL Eviction Tests ----------------

func TestScrapeHistoryAnd30DayTTL(t *testing.T) {
	mgr := openTestDBManager(t)
	curNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	svc := NewService(
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithClock(func() time.Time { return curNow }),
	)
	_ = svc.EnsureSchema(context.Background())

	// Insert an old event at now - 31 days.
	if _, _, err := svc.RecordScrapeEvent(context.Background(), ScrapeEventInput{
		ItemKey:   "movie:old-1",
		EventType: "metadata_updated",
		CreatedAt: curNow.AddDate(0, 0, -31),
	}); err != nil {
		t.Fatalf("insert old scrape event: %v", err)
	}

	// Recording a fresh event triggers automatic 30-day TTL eviction.
	router := svc.Routes()
	rrRec := doReq(t, router, http.MethodPost, "/api/scrape-history/record", map[string]any{
		"item_key":   "movie:new-2",
		"event_type": "tmdb_matched",
		"detail":     map[string]any{"tmdb_id": 550, "token": "should-redact"},
	})
	if rrRec.Code != http.StatusOK {
		t.Fatalf("POST /api/scrape-history/record status=%d body=%s", rrRec.Code, rrRec.Body.String())
	}
	var recResp struct {
		Status      string `json:"status"`
		PrunedCount int64  `json:"pruned_count"`
	}
	_ = json.Unmarshal(rrRec.Body.Bytes(), &recResp)
	if recResp.PrunedCount != 1 {
		t.Fatalf("expected 1 expired event pruned via 30d TTL, got %d", recResp.PrunedCount)
	}

	rrList := doReq(t, router, http.MethodGet, "/api/scrape-history/events", nil)
	var listResp ScrapeHistoryListResponse
	_ = json.Unmarshal(rrList.Body.Bytes(), &listResp)
	if listResp.Total != 1 || listResp.Items[0].ItemKey != "movie:new-2" {
		t.Fatalf("expected only movie:new-2 remaining, got %+v", listResp)
	}
	if strings.Contains(listResp.Items[0].DetailJSON, "should-redact") {
		t.Fatalf("secret leaked in scrape detail_json: %s", listResp.Items[0].DetailJSON)
	}

	rrSum := doReq(t, router, http.MethodGet, "/api/scrape-history/summary", nil)
	if rrSum.Code != http.StatusOK {
		t.Fatalf("GET /api/scrape-history/summary status=%d", rrSum.Code)
	}
}

// ---------------- 5. SQLite DB Tools, Backup & Restore Security Tests ----------------

func TestDBToolsBackupAndRestoreSecurity(t *testing.T) {
	mgr := openTestDBManager(t)
	backupDir := filepath.Join(t.TempDir(), "backups")
	outsideDir := t.TempDir()

	// Seed a sentinel row in mediahub kv_state before backup.
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `INSERT INTO kv_state (key, value_json, updated_at) VALUES ('sentinel', '{"v":1}', '2026-12-15T00:00:00.000000000Z')`); err != nil {
		t.Fatalf("seed kv_state: %v", err)
	}

	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithBackupDir(backupDir),
	)
	_ = svc.EnsureSchema(context.Background())
	router := svc.Routes()

	// 1. Health & Tables & Checkpoint
	rrHealth := doReq(t, router, http.MethodGet, "/api/db/health", nil)
	if rrHealth.Code != http.StatusOK {
		t.Fatalf("GET /api/db/health status=%d body=%s", rrHealth.Code, rrHealth.Body.String())
	}
	var health DBHealthResponse
	_ = json.Unmarshal(rrHealth.Body.Bytes(), &health)
	if !health.Healthy || health.MediaHub.QuickCheck != "ok" || health.Telemetry.QuickCheck != "ok" {
		t.Fatalf("expected healthy dual DB, got %+v", health)
	}
	if !strings.EqualFold(health.MediaHub.JournalMode, "wal") {
		t.Fatalf("expected WAL mode, got %q", health.MediaHub.JournalMode)
	}

	rrTables := doReq(t, router, http.MethodGet, "/api/db/tables?db=mediahub", nil)
	if rrTables.Code != http.StatusOK {
		t.Fatalf("GET /api/db/tables status=%d", rrTables.Code)
	}
	rrCP := doReq(t, router, http.MethodPost, "/api/db/checkpoint", map[string]any{"db": "all"})
	if rrCP.Code != http.StatusOK {
		t.Fatalf("POST /api/db/checkpoint status=%d", rrCP.Code)
	}

	// 2. Create hot backup
	rrBackup := doReq(t, router, http.MethodPost, "/api/db/backup", map[string]any{"db": "mediahub", "filename": "mh_good.db"})
	if rrBackup.Code != http.StatusOK {
		t.Fatalf("POST /api/db/backup status=%d body=%s", rrBackup.Code, rrBackup.Body.String())
	}

	rrList := doReq(t, router, http.MethodGet, "/api/db/backups", nil)
	if rrList.Code != http.StatusOK || !strings.Contains(rrList.Body.String(), "mh_good.db") {
		t.Fatalf("expected mh_good.db in backup list, got code=%d body=%s", rrList.Code, rrList.Body.String())
	}

	// 3. Block path traversal & symlink escape & corrupt files on /api/db/restore
	outsideVictim := filepath.Join(outsideDir, "outside.db")
	_ = os.WriteFile(outsideVictim, []byte("not-a-db"), 0o600)
	symlinkEscape := filepath.Join(backupDir, "escape.db")
	if err := os.Symlink(outsideVictim, symlinkEscape); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	corruptBackup := filepath.Join(backupDir, "corrupt.db")
	_ = os.WriteFile(corruptBackup, []byte("this is definitely corrupt garbage"), 0o600)

	for _, badFile := range []string{"../outside.db", "/etc/passwd", "sub/mh_good.db", "..\\evil.db", "escape.db", "corrupt.db"} {
		rrBad := doReq(t, router, http.MethodPost, "/api/db/restore", map[string]any{
			"db":       "mediahub",
			"filename": badFile,
			"confirm":  true,
		})
		if rrBad.Code == http.StatusOK {
			t.Fatalf("expected restore to reject unsafe/corrupt file %q, got 200", badFile)
		}
	}

	// 4. Block confirm=false
	rrNoConfirm := doReq(t, router, http.MethodPost, "/api/db/restore", map[string]any{
		"db":       "mediahub",
		"filename": "mh_good.db",
		"confirm":  false,
	})
	if rrNoConfirm.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 confirmation_required when confirm=false, got %d body=%s", rrNoConfirm.Code, rrNoConfirm.Body.String())
	}

	// 5. Mutate DB after backup, test DryRun=true does NOT restore
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `UPDATE kv_state SET value_json = '{"v":999}' WHERE key = 'sentinel'`); err != nil {
		t.Fatalf("mutate kv_state: %v", err)
	}
	dryRestoreSvc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithBackupDir(backupDir),
		WithDryRun(true),
	)
	rrDryRestore := doReq(t, dryRestoreSvc.Routes(), http.MethodPost, "/api/db/restore", map[string]any{
		"db":       "mediahub",
		"filename": "mh_good.db",
		"confirm":  true,
		"dry_run":  false,
	})
	if rrDryRestore.Code != http.StatusOK {
		t.Fatalf("expected 200 dry-run preview, got %d body=%s", rrDryRestore.Code, rrDryRestore.Body.String())
	}
	var dryRes DBRestoreResponse
	_ = json.Unmarshal(rrDryRestore.Body.Bytes(), &dryRes)
	if !dryRes.DryRun || dryRes.Restored {
		t.Fatalf("expected DryRun=true Restored=false, got %+v", dryRes)
	}

	// 6. Live restore onto standalone target path and verify restored content!
	restoreTarget := filepath.Join(t.TempDir(), "restored.db")
	_ = os.WriteFile(restoreTarget, []byte("stale"), 0o600)
	liveRestoreSvc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, restoreTarget),
		WithBackupDir(backupDir),
		WithDryRun(false),
	)
	rrLiveRestore := doReq(t, liveRestoreSvc.Routes(), http.MethodPost, "/api/db/restore", map[string]any{
		"db":       "mediahub",
		"filename": "mh_good.db",
		"confirm":  true,
		"dry_run":  false,
	})
	if rrLiveRestore.Code != http.StatusOK {
		t.Fatalf("expected live restore 200, got %d body=%s", rrLiveRestore.Code, rrLiveRestore.Body.String())
	}
	var liveRes DBRestoreResponse
	_ = json.Unmarshal(rrLiveRestore.Body.Bytes(), &liveRes)
	if !liveRes.Restored || liveRes.QuickCheck != "ok" {
		t.Fatalf("expected Restored=true quick_check=ok, got %+v", liveRes)
	}
	restoredConn, err := sql.Open("sqlite", restoreTarget)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer restoredConn.Close()
	var val string
	if err := restoredConn.QueryRow(`SELECT value_json FROM kv_state WHERE key = 'sentinel'`).Scan(&val); err != nil || val != `{"v":1}` {
		t.Fatalf("expected sentinel v=1 in restored db, got %q err=%v", val, err)
	}
}

// ---------------- 6. Users, Invites & Batch Operation Dual-Gate Tests ----------------

func TestUsersInvitesAndBatchGates(t *testing.T) {
	mgr := openTestDBManager(t)
	emby := newFakeEmby()
	emby.users["u1"] = EmbyUser{ID: "u1", Name: "alice", Policy: EmbyUserPolicy{SimultaneousStreamLimit: 2}}
	emby.users["u2"] = EmbyUser{ID: "u2", Name: "bob", Policy: EmbyUserPolicy{SimultaneousStreamLimit: 1}}

	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithEmbyProvider(emby),
		WithClock(func() time.Time { return now }),
	)
	_ = svc.EnsureSchema(context.Background())
	router := svc.Routes()

	// Users list & detail
	rrUsers := doReq(t, router, http.MethodGet, "/api/users/list", nil)
	if rrUsers.Code != http.StatusOK || !strings.Contains(rrUsers.Body.String(), "alice") {
		t.Fatalf("GET /api/users/list unexpected: code=%d body=%s", rrUsers.Code, rrUsers.Body.String())
	}
	rrUser1 := doReq(t, router, http.MethodGet, "/api/users/u1", nil)
	if rrUser1.Code != http.StatusOK {
		t.Fatalf("GET /api/users/u1 status=%d", rrUser1.Code)
	}

	// Expiry & Policy DryRun protection
	days30 := 30
	rrExpDry := doReq(t, router, http.MethodPost, "/api/users/u1/expiry", map[string]any{
		"days":    days30,
		"dry_run": true,
	})
	if rrExpDry.Code != http.StatusOK || !strings.Contains(rrExpDry.Body.String(), `"dry_run":true`) {
		t.Fatalf("expected dry_run expiry preview, got %s", rrExpDry.Body.String())
	}
	// Policy live update
	isVIP := true
	rrPol := doReq(t, router, http.MethodPost, "/api/users/u1/policy", map[string]any{
		"is_vip":                    isVIP,
		"simultaneous_stream_limit": 4,
	})
	if rrPol.Code != http.StatusOK || len(emby.policyUpdates) != 1 {
		t.Fatalf("expected live policy update, code=%d updates=%v body=%s", rrPol.Code, emby.policyUpdates, rrPol.Body.String())
	}

	// Invites: crypto random creation, max_uses, expiration, delete
	rrInvCreate := doReq(t, router, http.MethodPost, "/api/invites/create", map[string]any{
		"days":             15,
		"max_uses":         2,
		"expires_in_hours": 24,
		"count":            2,
		"note":             "vip batch",
	})
	if rrInvCreate.Code != http.StatusOK {
		t.Fatalf("POST /api/invites/create status=%d body=%s", rrInvCreate.Code, rrInvCreate.Body.String())
	}
	var invResp struct {
		Items []Invite `json:"items"`
	}
	_ = json.Unmarshal(rrInvCreate.Body.Bytes(), &invResp)
	if len(invResp.Items) != 2 || invResp.Items[0].Code == invResp.Items[1].Code || !strings.HasPrefix(invResp.Items[0].Code, "MH-") {
		t.Fatalf("expected 2 unique MH-* crypto invite codes, got %+v", invResp.Items)
	}
	code1 := invResp.Items[0].Code
	if _, err := svc.RedeemInvite(context.Background(), code1, "reg-1"); err != nil {
		t.Fatalf("1st redeem failed: %v", err)
	}
	if _, err := svc.RedeemInvite(context.Background(), code1, "reg-2"); err != nil {
		t.Fatalf("2nd redeem failed: %v", err)
	}
	if _, err := svc.RedeemInvite(context.Background(), code1, "reg-3"); err == nil {
		t.Fatalf("expected 3rd redeem to fail with max uses exhausted")
	}

	rrInvList := doReq(t, router, http.MethodGet, "/api/invites/list", nil)
	if rrInvList.Code != http.StatusOK {
		t.Fatalf("GET /api/invites/list status=%d", rrInvList.Code)
	}
	rrInvDel := doReq(t, router, http.MethodDelete, "/api/invites/"+invResp.Items[1].Code, nil)
	if rrInvDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/invites status=%d", rrInvDel.Code)
	}

	// Batch Renew: 1) default DryRun when dry_run omitted
	rrBatchPreview := doReq(t, router, http.MethodPost, "/api/operations/batch-renew", map[string]any{
		"user_ids": []string{"u1", "u2"},
		"days":     60,
	})
	if rrBatchPreview.Code != http.StatusOK {
		t.Fatalf("batch-renew preview status=%d body=%s", rrBatchPreview.Code, rrBatchPreview.Body.String())
	}
	var previewRes BatchOperationResponse
	_ = json.Unmarshal(rrBatchPreview.Body.Bytes(), &previewRes)
	if !previewRes.DryRun || previewRes.Executed || previewRes.AffectedCount != 2 {
		t.Fatalf("expected DryRun=true Executed=false by default, got %+v", previewRes)
	}

	// Batch Renew: 2) dry_run=false without confirm=true must reject with 400!
	rrBatchNoConfirm := doReq(t, router, http.MethodPost, "/api/operations/batch-renew", map[string]any{
		"user_ids": []string{"u1", "u2"},
		"days":     60,
		"dry_run":  false,
		"confirm":  false,
	})
	if rrBatchNoConfirm.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 confirmation_required, got %d body=%s", rrBatchNoConfirm.Code, rrBatchNoConfirm.Body.String())
	}

	// Batch Renew: 3) dry_run=false && confirm=true executes and writes audit log
	rrBatchExec := doReq(t, router, http.MethodPost, "/api/operations/batch-renew", map[string]any{
		"user_ids": []string{"u1", "u2"},
		"days":     60,
		"dry_run":  false,
		"confirm":  true,
		"note":     "annual renewal",
	})
	if rrBatchExec.Code != http.StatusOK {
		t.Fatalf("batch-renew exec status=%d body=%s", rrBatchExec.Code, rrBatchExec.Body.String())
	}
	var execRes BatchOperationResponse
	_ = json.Unmarshal(rrBatchExec.Body.Bytes(), &execRes)
	if execRes.DryRun || !execRes.Executed || execRes.AffectedCount != 2 {
		t.Fatalf("expected live batch-renew execution, got %+v", execRes)
	}

	// Batch Disable: default preview, missing confirm rejection, and live execution
	rrDisPreview := doReq(t, router, http.MethodPost, "/api/operations/batch-disable", map[string]any{
		"user_ids": []string{"u2"},
		"reason":   "test",
	})
	var disPreview BatchOperationResponse
	_ = json.Unmarshal(rrDisPreview.Body.Bytes(), &disPreview)
	if !disPreview.DryRun || disPreview.Executed || len(emby.disabledCalls) != 0 {
		t.Fatalf("batch-disable default must be DryRun preview without Emby call, got %+v calls=%v", disPreview, emby.disabledCalls)
	}

	rrDisNoConfirm := doReq(t, router, http.MethodPost, "/api/operations/batch-disable", map[string]any{
		"user_ids": []string{"u2"},
		"dry_run":  false,
	})
	if rrDisNoConfirm.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on batch-disable without confirm, got %d", rrDisNoConfirm.Code)
	}

	rrDisExec := doReq(t, router, http.MethodPost, "/api/operations/batch-disable", map[string]any{
		"user_ids": []string{"u2"},
		"dry_run":  false,
		"confirm":  true,
		"reason":   "abuse",
	})
	if rrDisExec.Code != http.StatusOK || len(emby.disabledCalls) != 1 || emby.disabledCalls[0] != "u2" {
		t.Fatalf("expected batch-disable to disable u2, code=%d calls=%v body=%s", rrDisExec.Code, emby.disabledCalls, rrDisExec.Body.String())
	}

	// Verify audit logs captured batch operations
	auditRes, err := svc.QueryAuditLogs(context.Background(), AuditFilter{Action: "operations.batch_disable"})
	if err != nil || auditRes.Total < 2 {
		t.Fatalf("expected audit logs for operations.batch_disable, got total=%d err=%v", auditRes.Total, err)
	}
}

func TestInsightRefinerItemsAndInviteExpiryAndMemoryFallback(t *testing.T) {
	mgr := openTestDBManager(t)
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// Seed refiner_items directly in mediahub.db.
	_, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `
		INSERT INTO refiner_items (
			item_id, title, media_type, library_name, resolution, video_codec, audio_codec,
			bitrate, size_bytes, has_hdr, has_dovi, score, upgrade_candidate, updated_at
		) VALUES
		('r1', 'Dune Part Two', 'Movie', '4K Movies', '2160p', 'hevc', 'truehd', 45000000, 60000000000, 1, 1, 130, 0, '2026-12-15T00:00:00.000000000Z'),
		('r2', 'Old Show', 'Episode', 'TV', '720p', 'h264', 'aac', 1800000, 900000000, 0, 0, 60, 1, '2026-12-15T00:00:00.000000000Z')
	`)
	if err != nil {
		t.Fatalf("seed refiner_items: %v", err)
	}

	curNow := now
	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithClock(func() time.Time { return curNow }),
	)
	_ = svc.EnsureSchema(context.Background())

	sum, err := svc.GetInsightSummary(context.Background(), "", "", false)
	if err != nil {
		t.Fatalf("GetInsightSummary failed: %v", err)
	}
	if sum.Source != "refiner_items" || sum.TotalItems != 2 || sum.HDRCount != 1 || sum.DoViCount != 1 || sum.UpgradeCandidateCount != 1 {
		t.Fatalf("unexpected refiner_items insight summary: %+v", sum)
	}
	// Verify refresh=true bypasses cache
	sumRefreshed, err := svc.GetInsightSummary(context.Background(), "", "", true)
	if err != nil || sumRefreshed.Cached {
		t.Fatalf("expected refresh=true to bypass cache, got cached=%v err=%v", sumRefreshed.Cached, err)
	}

	// Invite expiration test
	created, err := svc.CreateInvite(context.Background(), CreateInviteRequest{
		Days:           7,
		MaxUses:        5,
		ExpiresInHours: 2,
	})
	if err != nil || len(created) != 1 {
		t.Fatalf("CreateInvite failed: %v", err)
	}
	curNow = curNow.Add(3 * time.Hour)
	if _, err := svc.RedeemInvite(context.Background(), created[0].Code, "late-user"); err != ErrInviteExpired {
		t.Fatalf("expected ErrInviteExpired after 3h, got %v", err)
	}

	// Zero-DB in-memory fallback smoke check
	memSvc := NewService()
	if err := memSvc.RecordAudit(context.Background(), AuditEntry{Action: "mem.test", Details: "password=123"}); err != nil {
		t.Fatalf("mem RecordAudit failed: %v", err)
	}
	memLogs, err := memSvc.QueryAuditLogs(context.Background(), AuditFilter{})
	if err != nil || memLogs.Total != 1 || strings.Contains(memLogs.Items[0].Details, "123") {
		t.Fatalf("unexpected mem audit logs: %+v err=%v", memLogs, err)
	}
}
