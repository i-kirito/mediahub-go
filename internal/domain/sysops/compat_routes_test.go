package sysops

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
)

func decodeJSONMap(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode JSON failed (status=%d body=%s): %v", rr.Code, rr.Body.String(), err)
	}
	return m
}

func assertStatusSuccess(t *testing.T, rr *httptest.ResponseRecorder, label string) map[string]any {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("%s: expected 200 OK, got %d: %s", label, rr.Code, rr.Body.String())
	}
	m := decodeJSONMap(t, rr)
	if m["status"] != "success" {
		t.Fatalf("%s: expected status=success, got %v (body=%s)", label, m["status"], rr.Body.String())
	}
	return m
}

func setupCompatTestService(t *testing.T, dryRun bool) (*Service, *fakeEmbyProvider, string) {
	t.Helper()
	mgr := openTestDBManager(t)
	emby := newFakeEmby()
	emby.users["u1"] = EmbyUser{
		ID:   "u1",
		Name: "alice",
		Policy: EmbyUserPolicy{
			IsAdministrator:          false,
			EnableAllFolders:         true,
			EnableContentDownloading: false,
		},
	}
	emby.users["admin-1"] = EmbyUser{
		ID:   "admin-1",
		Name: "admin",
		Policy: EmbyUserPolicy{
			IsAdministrator:  true,
			EnableAllFolders: true,
		},
	}
	emby.sessions = []EmbySession{
		{
			SessionID:      "s1",
			UserID:         "u1",
			UserName:       "alice",
			Client:         "Infuse",
			DeviceID:       "dev-1",
			DeviceName:     "Apple TV",
			RemoteEndPoint: "192.168.1.10:5555",
			IsPlaying:      true,
			ItemID:         "item-1",
			ItemName:       "Inception",
		},
		{
			SessionID:      "s2",
			UserID:         "u1",
			UserName:       "alice",
			Client:         "Emby Web",
			DeviceID:       "dev-2",
			DeviceName:     "Chrome",
			RemoteEndPoint: "192.168.1.20:6666",
			IsPlaying:      true,
			ItemID:         "item-2",
			ItemName:       "Interstellar",
		},
	}
	emby.mediaItems = []EmbyMediaItem{
		{
			ID:          "m1",
			Name:        "Inception",
			Type:        "Movie",
			LibraryName: "Movies",
			Path:        "/media/Movies/Inception.mkv",
			SizeBytes:   1024 * 1024 * 800,
			Streams: []EmbyMediaStream{
				{Type: "Video", Codec: "hevc", Height: 2160},
			},
		},
		{
			ID:          "m2",
			Name:        "Interstellar",
			Type:        "Movie",
			LibraryName: "4K Movies",
			Path:        "/media/4K/Interstellar.mkv",
			SizeBytes:   1024 * 1024 * 1500,
		},
	}

	backupDir := filepath.Join(t.TempDir(), "backups")
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		t.Fatalf("mkdir backups: %v", err)
	}
	changelogPath := filepath.Join(t.TempDir(), "CHANGELOG.md")
	_ = os.WriteFile(changelogPath, []byte("# MediaHub\n\n## v2.0.0 (2026-12-15)\n\n> Go release\n\n- Feature A\n- Feature B\n"), 0o600)

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithEmbyProvider(emby),
		WithBackupDir(backupDir),
		WithChangelogPath(changelogPath),
		WithDryRun(dryRun),
		WithClock(func() time.Time { return now }),
		WithWeatherFetcher(func(_ context.Context, city string) (map[string]any, error) {
			return map[string]any{
				"city": city,
				"current_condition": []any{map[string]any{
					"temp_C":      "18",
					"humidity":    "55",
					"weatherDesc": []any{map[string]any{"value": "Sunny"}},
					"lang_zh":     []any{map[string]any{"value": "晴"}},
				}},
				"forecast": []any{map[string]any{"date": "2026-12-15", "desc": "晴", "max": "20", "min": "10"}},
			}, nil
		}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc, emby, backupDir
}

// ---------------- 1. P1:system_search (10 endpoints) ----------------

func TestCompatSystemSearchEndpoints(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	h := svc.Routes()

	// GET /api/global-search
	rr := doReq(t, h, http.MethodGet, "/api/global-search?q=Inception", nil)
	m := assertStatusSuccess(t, rr, "global-search")
	data := m["data"].(map[string]any)
	media := data["media"].([]any)
	if len(media) == 0 {
		t.Fatalf("expected media match for Inception, got empty")
	}

	// GET /api/library/search
	rr = doReq(t, h, http.MethodGet, "/api/library/search?query=Interstellar", nil)
	m = assertStatusSuccess(t, rr, "library-search")
	if int(m["total"].(float64)) != 1 {
		t.Fatalf("expected 1 library search hit, got %v", m["total"])
	}

	// GET /api/release-notes
	rr = doReq(t, h, http.MethodGet, "/api/release-notes", nil)
	m = assertStatusSuccess(t, rr, "release-notes")
	if m["current_version"] != "v2.0.0" {
		t.Fatalf("expected current_version=v2.0.0, got %v", m["current_version"])
	}
	releases := m["releases"].([]any)
	if len(releases) != 1 {
		t.Fatalf("expected 1 parsed release entry, got %d", len(releases))
	}
	compactRec := doReq(t, h, http.MethodGet, "/api/release-notes?compact=1", nil)
	compactMap := assertStatusSuccess(t, compactRec, "release-notes compact")
	compactReleases := compactMap["releases"].([]any)
	if len(compactReleases) != 1 || compactMap["raw"] != nil || compactMap["data"] != nil || compactMap["items"] != nil {
		t.Fatalf("unexpected compact release-notes payload: %s", compactRec.Body.String())
	}
	if compactRec.Body.Len() >= rr.Body.Len() {
		t.Fatalf("compact release notes should be smaller: compact=%d full=%d", compactRec.Body.Len(), rr.Body.Len())
	}

	// POST /api/system/debug & GET /api/system/logs
	rr = doReq(t, h, http.MethodPost, "/api/system/debug", map[string]any{"enable": true})
	m = assertStatusSuccess(t, rr, "system-debug")
	if m["debug"] != true || m["level"] != "DEBUG" {
		t.Fatalf("expected debug=true level=DEBUG, got %v", m)
	}

	rr = doReq(t, h, http.MethodGet, "/api/system/logs", nil)
	m = assertStatusSuccess(t, rr, "system-logs")
	if !strings.Contains(m["data"].(string), "DEBUG") {
		t.Fatalf("expected DEBUG log line in system/logs, got %s", m["data"])
	}

	// GET /api/system/network_check & /api/system/network_summary
	rr = doReq(t, h, http.MethodGet, "/api/system/network_check", nil)
	m = assertStatusSuccess(t, rr, "network-check")
	nd := m["data"].(map[string]any)
	if nd["db_integrity"].(map[string]any)["ok"] != true {
		t.Fatalf("expected db_integrity.ok=true, got %v", nd["db_integrity"])
	}
	rr = doReq(t, h, http.MethodGet, "/api/system/network_summary", nil)
	m = assertStatusSuccess(t, rr, "network-summary")
	if m["healthy"] != true {
		t.Fatalf("expected network_summary healthy=true")
	}

	// GET /api/system/weather & POST /api/system/weather/refresh
	rr = doReq(t, h, http.MethodGet, "/api/system/weather", nil)
	assertStatusSuccess(t, rr, "system-weather")

	rr = doReq(t, h, http.MethodPost, "/api/system/weather/refresh", nil)
	m = assertStatusSuccess(t, rr, "system-weather-refresh")
	if m["refreshed"] != true {
		t.Fatalf("expected refreshed=true")
	}

	// POST /api/system/restart (must return 200 safely without killing process)
	rr = doReq(t, h, http.MethodPost, "/api/system/restart", nil)
	m = assertStatusSuccess(t, rr, "system-restart")
	if m["scheduled"] != true {
		t.Fatalf("expected scheduled=true")
	}
}

// ---------------- 2. P2:audit (2) + P2:db_tools (6) ----------------

func TestCompatAuditAndDBToolsEndpoints(t *testing.T) {
	svc, _, backupDir := setupCompatTestService(t, false)
	h := svc.Routes()

	_ = svc.RecordAudit(context.Background(), AuditEntry{
		UserID: "admin-1", UserName: "admin", Action: "login", Status: "success",
	})
	_ = svc.RecordAudit(context.Background(), AuditEntry{
		UserID: "admin-1", UserName: "admin", Action: "login_failed", Status: "failed",
	})

	// GET /api/audit/actions
	rr := doReq(t, h, http.MethodGet, "/api/audit/actions", nil)
	m := assertStatusSuccess(t, rr, "audit-actions")
	acts := m["data"].(map[string]any)
	if acts["login"] == nil {
		t.Fatalf("expected login action label")
	}

	// GET /api/audit/stats
	rr = doReq(t, h, http.MethodGet, "/api/audit/stats?days=7", nil)
	m = assertStatusSuccess(t, rr, "audit-stats")
	stats := m["data"].(map[string]any)
	if int(stats["total"].(float64)) < 2 {
		t.Fatalf("expected >=2 audit records in stats, got %v", stats["total"])
	}
	if int(stats["failed_count"].(float64)) < 1 {
		t.Fatalf("expected >=1 failed count, got %v", stats["failed_count"])
	}

	// GET /api/db/deep_check
	rr = doReq(t, h, http.MethodGet, "/api/db/deep_check", nil)
	m = assertStatusSuccess(t, rr, "db-deep-check")
	if m["is_healthy"] != true {
		t.Fatalf("expected deep_check is_healthy=true, got %v", m)
	}
	sysDB := m["system_db"].(map[string]any)
	if sysDB["integrity_check"] != "ok" || sysDB["quick_check"] != "ok" {
		t.Fatalf("expected integrity_check=ok & quick_check=ok, got %v", sysDB)
	}

	// GET /api/db/maintenance/status
	rr = doReq(t, h, http.MethodGet, "/api/db/maintenance/status", nil)
	assertStatusSuccess(t, rr, "db-maintenance-status")

	// GET /api/db/migration/check
	rr = doReq(t, h, http.MethodGet, "/api/db/migration/check", nil)
	m = assertStatusSuccess(t, rr, "db-migration-check")
	if m["old_db_exists"] != false {
		t.Fatalf("expected old_db_exists=false")
	}

	// POST /api/db/migrate & POST /api/db/repair
	rr = doReq(t, h, http.MethodPost, "/api/db/migrate?mode=incremental", nil)
	assertStatusSuccess(t, rr, "db-migrate")

	rr = doReq(t, h, http.MethodPost, "/api/db/repair", nil)
	m = assertStatusSuccess(t, rr, "db-repair")
	if m["repaired"] != true {
		t.Fatalf("expected repaired=true")
	}

	// Create a valid backup then test DELETE /api/db/backup/{filename} security + deletion
	rr = doReq(t, h, http.MethodPost, "/api/db/backup", map[string]any{"db": "mediahub", "filename": "safe_backup.db"})
	assertStatusSuccess(t, rr, "create-backup")

	// Security test 1: outside file & symlink inside backupDir MUST be rejected!
	outsideFile := filepath.Join(filepath.Dir(backupDir), "secret.db")
	if err := os.WriteFile(outsideFile, []byte("do-not-delete"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	symlinkPath := filepath.Join(backupDir, "evil_link.db")
	if err := os.Symlink(outsideFile, symlinkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	rr = doReq(t, h, http.MethodDelete, "/api/db/backup/evil_link.db", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for symlink backup delete, got %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside file should NOT have been deleted!")
	}

	// Security test 2: encoded path traversal MUST be rejected!
	rr = doReq(t, h, http.MethodDelete, "/api/db/backup/..%2Fsecret.db", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for traversal backup delete, got %d: %s", rr.Code, rr.Body.String())
	}

	// Security test 3: non-.db file MUST be rejected!
	rr = doReq(t, h, http.MethodDelete, "/api/db/backup/notes.txt", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-.db filename, got %d: %s", rr.Code, rr.Body.String())
	}

	// Valid backup delete MUST succeed and remove file.
	rr = doReq(t, h, http.MethodDelete, "/api/db/backup/safe_backup.db", nil)
	m = assertStatusSuccess(t, rr, "delete-valid-backup")
	if m["deleted"] != true || m["success"] != true {
		t.Fatalf("expected deleted=true & success=true, got %v", m)
	}
	if _, err := os.Stat(filepath.Join(backupDir, "safe_backup.db")); !os.IsNotExist(err) {
		t.Fatalf("expected safe_backup.db to be removed")
	}
}

// ---------------- 3. P2:risk (9 endpoints) ----------------

func TestCompatRiskEndpoints(t *testing.T) {
	svc, emby, _ := setupCompatTestService(t, false)
	h := svc.Routes()

	// GET /api/risk/config & POST /api/risk/config
	rr := doReq(t, h, http.MethodGet, "/api/risk/config", nil)
	assertStatusSuccess(t, rr, "risk-get-config")

	rr = doReq(t, h, http.MethodPost, "/api/risk/config", map[string]any{
		"enable_risk_control":     true,
		"enable_sys_notification": true,
		"default_max_concurrent":  1,
		"violation_action":        "ban",
		"dry_run":                 false,
	})
	m := assertStatusSuccess(t, rr, "risk-save-config")
	if int(m["default_max_concurrent"].(float64)) != 1 || m["violation_action"] != "ban" {
		t.Fatalf("unexpected risk config response: %v", m)
	}

	// GET /api/risk/online (alice has 2 sessions > limit 1 -> warning)
	rr = doReq(t, h, http.MethodGet, "/api/risk/online", nil)
	m = assertStatusSuccess(t, rr, "risk-online")
	online := m["data"].([]any)
	if len(online) != 1 {
		t.Fatalf("expected 1 online user, got %d", len(online))
	}
	u0 := online[0].(map[string]any)
	if u0["is_warning"] != true || int(u0["current_count"].(float64)) != 2 {
		t.Fatalf("expected alice is_warning=true count=2, got %v", u0)
	}

	// POST /api/risk/kick
	rr = doReq(t, h, http.MethodPost, "/api/risk/kick", map[string]any{
		"user_id": "u1", "username": "alice", "session_id": "s1", "device_id": "dev-1",
	})
	m = assertStatusSuccess(t, rr, "risk-kick")
	if m["kicked"] != true {
		t.Fatalf("expected kicked=true")
	}

	// POST /api/risk/ban
	rr = doReq(t, h, http.MethodPost, "/api/risk/ban", map[string]any{
		"user_id": "u1", "username": "alice", "reason": "shared account",
	})
	m = assertStatusSuccess(t, rr, "risk-ban")
	if m["banned"] != true {
		t.Fatalf("expected banned=true")
	}
	if len(emby.disabledCalls) == 0 || emby.disabledCalls[0] != "u1" {
		t.Fatalf("expected emby SetUserDisabled(u1, true) called")
	}

	// GET /api/risk/user_status/{user_id}
	rr = doReq(t, h, http.MethodGet, "/api/risk/user_status/u1", nil)
	m = assertStatusSuccess(t, rr, "risk-user-status-banned")
	if m["is_banned"] != true {
		t.Fatalf("expected is_banned=true after ban, got %v", m)
	}

	// GET /api/risk/logs & GET /api/risk/summary
	rr = doReq(t, h, http.MethodGet, "/api/risk/logs", nil)
	m = assertStatusSuccess(t, rr, "risk-logs")
	if len(m["data"].([]any)) < 2 {
		t.Fatalf("expected >=2 risk logs")
	}

	rr = doReq(t, h, http.MethodGet, "/api/risk/summary", nil)
	m = assertStatusSuccess(t, rr, "risk-summary")
	if len(m["top_offenders"].([]any)) == 0 {
		t.Fatalf("expected top_offenders populated")
	}

	// POST /api/risk/unban
	rr = doReq(t, h, http.MethodPost, "/api/risk/unban", map[string]any{
		"user_id": "u1", "username": "alice",
	})
	m = assertStatusSuccess(t, rr, "risk-unban")
	if m["unbanned"] != true {
		t.Fatalf("expected unbanned=true")
	}
	rr = doReq(t, h, http.MethodGet, "/api/risk/user_status/u1", nil)
	m = assertStatusSuccess(t, rr, "risk-user-status-unbanned")
	if m["is_banned"] != false {
		t.Fatalf("expected is_banned=false after unban")
	}
}

// ---------------- 4. P2:operations (17 endpoints) ----------------

func TestCompatOperationsEndpoints(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	ctx := context.Background()
	if err := svc.ensureCompatSchema(ctx); err != nil {
		t.Fatalf("ensureCompatSchema: %v", err)
	}
	nowStr := formatTimeUTC(svc.nowFn().UTC())
	futureStr := formatTimeUTC(svc.nowFn().UTC().Add(30 * time.Minute))

	// Seed login_failures, notification_deliveries, webhook_events, webhook_dispatches, ops_task_states, proxy_url
	_, _ = svc.store.mhWriter.ExecContext(ctx,
		`INSERT INTO login_failures (lock_key, lock_type, failure_count, locked_until, created_at, updated_at) VALUES (?, 'user', 5, ?, ?, ?)`,
		"user:bob", futureStr, nowStr, nowStr,
	)
	_, _ = svc.store.mhWriter.ExecContext(ctx,
		`INSERT INTO login_failures (lock_key, lock_type, failure_count, locked_until, created_at, updated_at) VALUES (?, 'ip', 8, ?, ?, ?)`,
		"ip:10.0.0.9", futureStr, nowStr, nowStr,
	)
	_, _ = svc.store.mhWriter.ExecContext(ctx,
		`INSERT INTO ops_task_states (task_id, status, last_run_at, run_count, fail_count, updated_at) VALUES ('sync_playback', 'succeeded', ?, 12, 0, ?)`,
		nowStr, nowStr,
	)
	_, _ = svc.store.telWriter.ExecContext(ctx,
		`INSERT INTO notification_deliveries (channel, target_masked, message_type, status, content_preview, error, retryable, source, retry_count, created_at, updated_at)
		 VALUES ('telegram', 'chat***12', 'text', 'failed', 'test alert', 'timeout', 1, 'system', 0, ?, ?)`,
		nowStr, nowStr,
	)
	_, _ = svc.store.telWriter.ExecContext(ctx,
		`INSERT INTO webhook_events (event_uid, event_name, status, source_ip, content_type, payload, payload_size, message, received_at, created_at)
		 VALUES ('ev-100', 'library.new', 'failed', '127.0.0.1', 'application/json', '{}', 2, 'handler err', ?, ?)`,
		nowStr, nowStr,
	)
	_, _ = svc.store.mhWriter.ExecContext(ctx,
		`INSERT INTO webhook_dispatches (event_key, handler_key, event_type, payload, status, error, created_at, updated_at)
		 VALUES ('ev-100', 'notify_handler', 'library.new', '{}', 'failed', 'boom', 1, 1)`,
	)
	_ = svc.setKVJSON(ctx, kvKeyLegacySettings, map[string]any{
		"proxy_url": "http://proxyuser:SuperSecretProxyPwd@127.0.0.1:7890",
	})

	h := svc.Routes()

	// POST & GET /api/operations/frontend-events (dedupe + secret scrub)
	rr := doReq(t, h, http.MethodPost, "/api/operations/frontend-events", map[string]any{
		"event_type": "unhandledrejection",
		"message":    "boom api_key=my_secret_key_123",
		"source":     "app.js:10",
		"page_url":   "/users",
	})
	m := assertStatusSuccess(t, rr, "create-frontend-event-1")
	if strings.Contains(rr.Body.String(), "my_secret_key_123") {
		t.Fatalf("frontend event leaked secret: %s", rr.Body.String())
	}
	if int(m["event"].(map[string]any)["occurrences"].(float64)) != 1 {
		t.Fatalf("expected occurrences=1")
	}
	// Duplicate increments occurrences
	rr = doReq(t, h, http.MethodPost, "/api/operations/frontend-events", map[string]any{
		"event_type": "unhandledrejection",
		"message":    "boom api_key=my_secret_key_123",
		"source":     "app.js:10",
		"page_url":   "/users",
	})
	m = assertStatusSuccess(t, rr, "create-frontend-event-2")
	if int(m["event"].(map[string]any)["occurrences"].(float64)) != 2 {
		t.Fatalf("expected deduplicated occurrences=2")
	}

	rr = doReq(t, h, http.MethodGet, "/api/operations/frontend-events", nil)
	m = assertStatusSuccess(t, rr, "list-frontend-events")
	if int(m["total"].(float64)) != 1 {
		t.Fatalf("expected 1 unique frontend event, got %v", m["total"])
	}

	// GET /api/operations, anomaly-diagnosis, diagnostics, proxy-diagnostics, task-traces
	assertStatusSuccess(t, doReq(t, h, http.MethodGet, "/api/operations", nil), "operations-overview")

	rr = doReq(t, h, http.MethodGet, "/api/operations/anomaly-diagnosis", nil)
	m = assertStatusSuccess(t, rr, "anomaly-diagnosis")
	if int(m["total"].(float64)) < 2 {
		t.Fatalf("expected anomalies detected for failed notif/webhook/locks, got %v", m["total"])
	}

	assertStatusSuccess(t, doReq(t, h, http.MethodGet, "/api/operations/diagnostics", nil), "operations-diagnostics")

	rr = doReq(t, h, http.MethodGet, "/api/operations/proxy-diagnostics", nil)
	assertStatusSuccess(t, rr, "proxy-diagnostics")
	if strings.Contains(rr.Body.String(), "SuperSecretProxyPwd") {
		t.Fatalf("proxy-diagnostics leaked proxy password: %s", rr.Body.String())
	}

	rr = doReq(t, h, http.MethodGet, "/api/operations/task-traces", nil)
	m = assertStatusSuccess(t, rr, "task-traces")
	if int(m["total"].(float64)) < 1 {
		t.Fatalf("expected >=1 task trace")
	}

	// Login locks: GET, unlock, unlock-ip
	rr = doReq(t, h, http.MethodGet, "/api/operations/login-locks", nil)
	m = assertStatusSuccess(t, rr, "login-locks-list")
	if int(m["total"].(float64)) != 2 {
		t.Fatalf("expected 2 login locks, got %v", m["total"])
	}
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/operations/login-locks/unlock", map[string]any{"username": "bob"}), "unlock-user")
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/operations/login-locks/unlock-ip", map[string]any{"ip": "10.0.0.9"}), "unlock-ip")

	rr = doReq(t, h, http.MethodGet, "/api/operations/login-locks", nil)
	m = assertStatusSuccess(t, rr, "login-locks-after-unlock")
	if int(m["total"].(float64)) != 0 {
		t.Fatalf("expected 0 login locks after unlock, got %v", m["total"])
	}

	// Notifications: GET list, GET /{id}, POST /{id}/retry
	rr = doReq(t, h, http.MethodGet, "/api/operations/notifications", nil)
	m = assertStatusSuccess(t, rr, "list-notifications")
	if int(m["total"].(float64)) != 1 {
		t.Fatalf("expected 1 notification")
	}
	assertStatusSuccess(t, doReq(t, h, http.MethodGet, "/api/operations/notifications/1", nil), "get-notification")
	rr = doReq(t, h, http.MethodPost, "/api/operations/notifications/1/retry", nil)
	m = assertStatusSuccess(t, rr, "retry-notification")
	if int(m["data"].(map[string]any)["retry_count"].(float64)) != 1 {
		t.Fatalf("expected retry_count=1")
	}

	// Webhooks: GET list, GET /{id}, POST /{id}/handler-retry, POST /{id}/replay
	rr = doReq(t, h, http.MethodGet, "/api/operations/webhooks", nil)
	m = assertStatusSuccess(t, rr, "list-webhooks")
	if int(m["total"].(float64)) != 1 {
		t.Fatalf("expected 1 webhook")
	}
	rr = doReq(t, h, http.MethodGet, "/api/operations/webhooks/1", nil)
	m = assertStatusSuccess(t, rr, "get-webhook")
	if len(m["dispatches"].([]any)) != 1 {
		t.Fatalf("expected 1 webhook dispatch")
	}
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/operations/webhooks/1/handler-retry", map[string]any{"handler_key": "notify_handler"}), "webhook-handler-retry")
	rr = doReq(t, h, http.MethodPost, "/api/operations/webhooks/1/replay", nil)
	m = assertStatusSuccess(t, rr, "webhook-replay")
	if int(m["replay_count"].(float64)) < 2 {
		t.Fatalf("expected replay_count>=2, got %v", m["replay_count"])
	}
}

// ---------------- 5. Settings Secret Masking & Probes ----------------

func TestCompatSettingsAndSecretsMasking(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	h := svc.Routes()

	// Mock loopback LLM & MoviePilot & TMDB servers to verify preserved secret forwarding.
	var receivedLLMAuth string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedLLMAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer llmSrv.Close()

	mpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"version":"2.0"}`))
	}))
	defer mpSrv.Close()

	// POST /api/settings/ai-llm with plaintext secret
	const secretKey = "sk-top-secret-llm-key-987654"
	rr := doReq(t, h, http.MethodPost, "/api/settings/ai-llm", map[string]any{
		"enabled":  true,
		"provider": "openai",
		"base_url": llmSrv.URL,
		"api_key":  secretKey,
		"model":    "gpt-4o-mini",
	})
	m := assertStatusSuccess(t, rr, "save-ai-llm")
	if strings.Contains(rr.Body.String(), secretKey) {
		t.Fatalf("POST /api/settings/ai-llm leaked plaintext API key!")
	}
	d := m["data"].(map[string]any)
	if d["api_key"] != "***" || d["has_api_key"] != true {
		t.Fatalf("expected masked api_key=*** and has_api_key=true, got %v", d)
	}

	// GET /api/settings/ai-llm must stay masked
	rr = doReq(t, h, http.MethodGet, "/api/settings/ai-llm", nil)
	m = assertStatusSuccess(t, rr, "get-ai-llm")
	if strings.Contains(rr.Body.String(), secretKey) {
		t.Fatalf("GET /api/settings/ai-llm leaked plaintext API key!")
	}

	// POST /api/settings/ai-llm with masked "***" must preserve stored secret!
	rr = doReq(t, h, http.MethodPost, "/api/settings/ai-llm", map[string]any{
		"model":   "gpt-4.1",
		"api_key": "***",
	})
	assertStatusSuccess(t, rr, "update-ai-llm-masked")

	// POST /api/settings/ai-llm/test with masked key must use preserved real key against loopback server
	rr = doReq(t, h, http.MethodPost, "/api/settings/ai-llm/test", map[string]any{
		"api_key": "***",
	})
	assertStatusSuccess(t, rr, "test-ai-llm")
	if strings.Contains(rr.Body.String(), secretKey) {
		t.Fatalf("POST /api/settings/ai-llm/test leaked plaintext API key!")
	}
	if receivedLLMAuth != "Bearer "+secretKey {
		t.Fatalf("expected preserved API key to be forwarded to LLM endpoint, got %q", receivedLLMAuth)
	}

	// GET /api/routes & POST /api/settings/fix_db
	assertStatusSuccess(t, doReq(t, h, http.MethodGet, "/api/routes", nil), "get-routes")
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/settings/fix_db", nil), "fix-db")

	// POST /api/settings/test_mp
	rr = doReq(t, h, http.MethodPost, "/api/settings/test_mp", map[string]any{
		"mp_url":   mpSrv.URL,
		"mp_token": "mp-secret-token-xyz",
	})
	assertStatusSuccess(t, rr, "test-mp")
	if strings.Contains(rr.Body.String(), "mp-secret-token-xyz") {
		t.Fatalf("test_mp leaked mp_token!")
	}

	// POST /api/settings/test_proxy (must not leak credentials)
	proxyAddr := strings.TrimPrefix(mpSrv.URL, "http://")
	rr = doReq(t, h, http.MethodPost, "/api/settings/test_proxy", map[string]any{
		"proxy_url": "http://u:ProxyPass123@" + proxyAddr,
	})
	assertStatusSuccess(t, rr, "test-proxy")
	if strings.Contains(rr.Body.String(), "ProxyPass123") {
		t.Fatalf("test_proxy leaked proxy password!")
	}

	// POST /api/settings/test_tmdb (must not leak api key)
	rr = doReq(t, h, http.MethodPost, "/api/settings/test_tmdb", map[string]any{
		"api_key": "tmdb-secret-key-456",
	})
	assertStatusSuccess(t, rr, "test-tmdb")
	if strings.Contains(rr.Body.String(), "tmdb-secret-key-456") {
		t.Fatalf("test_tmdb leaked tmdb api_key!")
	}
}

// ---------------- 6. Manage Users, Invites, Tags & Password Security ----------------

func TestCompatManageUsersInvitesTagsEndpoints(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	ctx := context.Background()
	h := svc.Routes()

	// Seed local_users table with an Argon2id admin password to test verify_password strictly!
	hash, err := auth.HashPassword("CorrectAdminPass!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	_, err = svc.store.mhWriter.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS local_users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'admin',
		is_enabled INTEGER NOT NULL DEFAULT 1
	)`)
	if err != nil {
		t.Fatalf("create local_users: %v", err)
	}
	_, err = svc.store.mhWriter.ExecContext(ctx,
		`INSERT INTO local_users (username, password_hash, role, is_enabled) VALUES ('admin', ?, 'admin', 1)`, hash,
	)
	if err != nil {
		t.Fatalf("insert local_users: %v", err)
	}

	// GET /api/users & GET /api/manage/users
	rr := doReq(t, h, http.MethodGet, "/api/users", nil)
	assertStatusSuccess(t, rr, "compat-users")
	if strings.Contains(rr.Body.String(), "password") || strings.Contains(rr.Body.String(), hash) {
		t.Fatalf("GET /api/users leaked password/hash!")
	}

	rr = doReq(t, h, http.MethodGet, "/api/manage/users", nil)
	assertStatusSuccess(t, rr, "manage-users")
	if strings.Contains(rr.Body.String(), "password_hash") || strings.Contains(rr.Body.String(), hash) {
		t.Fatalf("GET /api/manage/users leaked password/hash!")
	}

	// GET /api/manage/user/admin_list
	rr = doReq(t, h, http.MethodGet, "/api/manage/user/admin_list", nil)
	m := assertStatusSuccess(t, rr, "admin-list")
	if len(m["data"].([]any)) == 0 {
		t.Fatalf("expected at least 1 admin")
	}

	// POST /api/manage/user/new (must NEVER echo password)
	rr = doReq(t, h, http.MethodPost, "/api/manage/user/new", map[string]any{
		"name":        "charlie",
		"password":    "PlainUserPwd777!",
		"expire_date": "2027-01-01",
		"is_vip":      true,
		"remark":      "vip friend",
	})
	m = assertStatusSuccess(t, rr, "manage-user-new")
	if strings.Contains(rr.Body.String(), "PlainUserPwd777!") {
		t.Fatalf("POST /api/manage/user/new leaked password!")
	}
	newUID := m["user_id"].(string)

	// GET /api/manage/user/{user_id} & lifecycle
	rr = doReq(t, h, http.MethodGet, "/api/manage/user/"+newUID, nil)
	assertStatusSuccess(t, rr, "manage-get-user")
	assertStatusSuccess(t, doReq(t, h, http.MethodGet, "/api/manage/user/"+newUID+"/lifecycle", nil), "manage-user-lifecycle")

	// POST /api/manage/user/pin, update, library, image
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/manage/user/pin", map[string]any{"user_id": newUID, "pinned": true}), "manage-user-pin")
	rr = doReq(t, h, http.MethodPost, "/api/manage/user/update", map[string]any{
		"user_id": newUID, "password": "UpdatedPwd888!", "remark": "updated", "tags": "VIP",
	})
	assertStatusSuccess(t, rr, "manage-user-update")
	if strings.Contains(rr.Body.String(), "UpdatedPwd888!") {
		t.Fatalf("POST /api/manage/user/update leaked password!")
	}
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/manage/user/library", map[string]any{
		"user_id": newUID, "enable_all_folders": false, "enabled_folders": []string{"Movies"},
	}), "manage-user-library")

	// Multipart upload to POST /api/manage/user/image
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("user_id", newUID)
	fw, _ := mw.CreateFormFile("file", "avatar.png")
	_, _ = fw.Write([]byte("\x89PNG\r\n\x1a\nfake-png-bytes"))
	_ = mw.Close()
	imgReq := httptest.NewRequest(http.MethodPost, "/api/manage/user/image", &mpBuf)
	imgReq.Header.Set("Content-Type", mw.FormDataContentType())
	imgReq = imgReq.WithContext(auth.WithPrincipal(imgReq.Context(), &auth.Principal{UserID: "admin-1", Username: "admin", Role: "admin"}))
	imgRR := httptest.NewRecorder()
	h.ServeHTTP(imgRR, imgReq)
	assertStatusSuccess(t, imgRR, "manage-user-image")

	// verify_password + check_delete_verified
	rr = doReq(t, h, http.MethodPost, "/api/manage/user/check_delete_verified", nil)
	m = assertStatusSuccess(t, rr, "check-delete-before-verify")
	if m["verified"] != false {
		t.Fatalf("expected verified=false before verify_password")
	}

	rr = doReq(t, h, http.MethodPost, "/api/manage/user/verify_password", map[string]any{
		"username": "admin", "password": "WrongPassword",
	})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong admin password, got %d", rr.Code)
	}

	rr = doReq(t, h, http.MethodPost, "/api/manage/user/verify_password", map[string]any{
		"username": "admin", "password": "CorrectAdminPass!",
	})
	assertStatusSuccess(t, rr, "verify-password-ok")
	if strings.Contains(rr.Body.String(), "CorrectAdminPass!") {
		t.Fatalf("verify_password leaked password!")
	}

	rr = doReq(t, h, http.MethodPost, "/api/manage/user/check_delete_verified", nil)
	m = assertStatusSuccess(t, rr, "check-delete-after-verify")
	if m["verified"] != true {
		t.Fatalf("expected verified=true after verify_password")
	}

	// Batch preview & batch execute
	rr = doReq(t, h, http.MethodPost, "/api/manage/users/batch/preview", map[string]any{
		"user_ids": []string{newUID}, "action": "renew", "days": 30,
	})
	m = assertStatusSuccess(t, rr, "users-batch-preview")
	if m["dry_run"] != true || m["executed"] != false {
		t.Fatalf("expected preview dry_run=true executed=false")
	}

	rr = doReq(t, h, http.MethodPost, "/api/manage/users/batch", map[string]any{
		"user_ids": []string{newUID}, "action": "set_routes", "allow_routes": "HK", "block_routes": "US",
	})
	assertStatusSuccess(t, rr, "users-batch-exec")

	// DELETE /api/manage/user/{user_id}
	assertStatusSuccess(t, doReq(t, h, http.MethodDelete, "/api/manage/user/"+newUID, nil), "manage-delete-user")

	// Tags: POST, GET, DELETE
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/manage/tags", map[string]any{"name": "VIP", "color": "amber"}), "create-tag")
	rr = doReq(t, h, http.MethodGet, "/api/manage/tags", nil)
	m = assertStatusSuccess(t, rr, "list-tags")
	if int(m["total"].(float64)) != 1 {
		t.Fatalf("expected 1 tag, got %v", m["total"])
	}
	assertStatusSuccess(t, doReq(t, h, http.MethodDelete, "/api/manage/tags/name/VIP", nil), "delete-tag")

	// Default template: POST, GET
	assertStatusSuccess(t, doReq(t, h, http.MethodPost, "/api/manage/template/default", map[string]any{"template_user_id": "u1"}), "set-default-tpl")
	rr = doReq(t, h, http.MethodGet, "/api/manage/template/default", nil)
	m = assertStatusSuccess(t, rr, "get-default-tpl")
	if m["template_user_id"] != "u1" {
		t.Fatalf("expected template_user_id=u1, got %v", m["template_user_id"])
	}

	// Libraries & Audit Logs
	rr = doReq(t, h, http.MethodGet, "/api/manage/libraries", nil)
	m = assertStatusSuccess(t, rr, "manage-libraries")
	if int(m["total"].(float64)) < 2 {
		t.Fatalf("expected >=2 libraries from Emby mock, got %v", m["total"])
	}

	rr = doReq(t, h, http.MethodGet, "/api/manage/audit_logs?page=1&page_size=50", nil)
	assertStatusSuccess(t, rr, "manage-audit-logs")
	if strings.Contains(rr.Body.String(), "PlainUserPwd777!") || strings.Contains(rr.Body.String(), "CorrectAdminPass!") {
		t.Fatalf("audit logs leaked a password!")
	}

	// Invites: gen, list, export (CSV formula protection), batch delete
	rr = doReq(t, h, http.MethodPost, "/api/manage/invite/gen", map[string]any{
		"days": 30, "count": 2, "type": "register", "note": "=CMD|'/C calc'!A0",
	})
	m = assertStatusSuccess(t, rr, "manage-invite-gen")
	codesRaw := m["codes"].([]any)
	if len(codesRaw) != 2 {
		t.Fatalf("expected 2 generated codes, got %d", len(codesRaw))
	}

	rr = doReq(t, h, http.MethodGet, "/api/manage/invites", nil)
	m = assertStatusSuccess(t, rr, "manage-invites-list")
	if int(m["total"].(float64)) != 2 {
		t.Fatalf("expected 2 invites")
	}

	rr = doReq(t, h, http.MethodGet, "/api/manage/invites/export?code_type=all", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("expected 200 text/csv from invites/export, got %d %s", rr.Code, rr.Header().Get("Content-Type"))
	}
	if !strings.Contains(rr.Body.String(), "'=CMD") {
		t.Fatalf("expected CSV formula injection guard on note cell, got: %s", rr.Body.String())
	}

	rr = doReq(t, h, http.MethodPost, "/api/manage/invites/batch", map[string]any{
		"codes":  []string{codesRaw[0].(string), codesRaw[1].(string)},
		"action": "delete",
	})
	m = assertStatusSuccess(t, rr, "manage-invites-batch")
	if int(m["affected"].(float64)) != 2 {
		t.Fatalf("expected 2 invites deleted, got %v", m["affected"])
	}
}

// ---------------- 7. Route Registry Completeness & In-Memory Fallback ----------------

func TestCompatAllRoutesMountedAndNilDBFallback(t *testing.T) {
	svc := NewService() // zero-arg nil DB fallback
	r := svc.Routes()

	mounted := make(map[string]bool)
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		mounted[method+" "+route] = true
		return nil
	})
	if err != nil {
		t.Fatalf("chi.Walk failed: %v", err)
	}

	expected := []string{
		// P1:system_search (10)
		"GET /api/global-search",
		"GET /api/library/search",
		"GET /api/release-notes",
		"GET /api/system/logs",
		"GET /api/system/network_check",
		"GET /api/system/network_summary",
		"GET /api/system/weather",
		"POST /api/system/weather/refresh",
		"POST /api/system/debug",
		"POST /api/system/restart",
		// P2:audit (2)
		"GET /api/audit/actions",
		"GET /api/audit/stats",
		// P2:db_tools (6)
		"DELETE /api/db/backup/{filename}",
		"GET /api/db/deep_check",
		"GET /api/db/maintenance/status",
		"GET /api/db/migration/check",
		"POST /api/db/migrate",
		"POST /api/db/repair",
		// P2:risk (9)
		"GET /api/risk/config",
		"POST /api/risk/config",
		"GET /api/risk/logs",
		"GET /api/risk/online",
		"GET /api/risk/summary",
		"GET /api/risk/user_status/{user_id}",
		"POST /api/risk/ban",
		"POST /api/risk/kick",
		"POST /api/risk/unban",
		// P2:operations (17)
		"GET /api/operations",
		"GET /api/operations/anomaly-diagnosis",
		"GET /api/operations/diagnostics",
		"GET /api/operations/frontend-events",
		"POST /api/operations/frontend-events",
		"GET /api/operations/login-locks",
		"POST /api/operations/login-locks/unlock",
		"POST /api/operations/login-locks/unlock-ip",
		"GET /api/operations/notifications",
		"GET /api/operations/notifications/{id}",
		"POST /api/operations/notifications/{id}/retry",
		"GET /api/operations/proxy-diagnostics",
		"GET /api/operations/task-traces",
		"GET /api/operations/webhooks",
		"GET /api/operations/webhooks/{id}",
		"POST /api/operations/webhooks/{id}/handler-retry",
		"POST /api/operations/webhooks/{id}/replay",
		// P2:other Admin subset + GET /api/users (34)
		"GET /api/users",
		"GET /api/routes",
		"GET /api/settings/ai-llm",
		"POST /api/settings/ai-llm",
		"POST /api/settings/ai-llm/test",
		"POST /api/settings/fix_db",
		"POST /api/settings/test_mp",
		"POST /api/settings/test_proxy",
		"POST /api/settings/test_tmdb",
		"GET /api/manage/audit_logs",
		"GET /api/manage/invites",
		"GET /api/manage/invites/export",
		"POST /api/manage/invite/gen",
		"POST /api/manage/invites/batch",
		"GET /api/manage/libraries",
		"GET /api/manage/tags",
		"POST /api/manage/tags",
		"DELETE /api/manage/tags/name/{name}",
		"GET /api/manage/template/default",
		"POST /api/manage/template/default",
		"GET /api/manage/users",
		"GET /api/manage/user/admin_list",
		"GET /api/manage/user/{user_id}",
		"DELETE /api/manage/user/{user_id}",
		"GET /api/manage/user/{user_id}/lifecycle",
		"POST /api/manage/user/check_delete_verified",
		"POST /api/manage/user/image",
		"POST /api/manage/user/library",
		"POST /api/manage/user/new",
		"POST /api/manage/user/pin",
		"POST /api/manage/user/update",
		"POST /api/manage/user/verify_password",
		"POST /api/manage/users/batch",
		"POST /api/manage/users/batch/preview",
	}

	for _, ep := range expected {
		if !mounted[ep] {
			t.Errorf("missing expected mounted route: %s", ep)
		}
	}

	// Quick nil-DB smoke check
	assertStatusSuccess(t, doReq(t, r, http.MethodGet, "/api/operations", nil), "nil-db-operations")
	assertStatusSuccess(t, doReq(t, r, http.MethodGet, "/api/manage/tags", nil), "nil-db-tags")
	assertStatusSuccess(t, doReq(t, r, http.MethodGet, "/api/risk/config", nil), "nil-db-risk-config")
}

func TestAILLMConfigDirFallbackAndFrontendContract(t *testing.T) {
	var receivedAuth string
	var receivedPath string
	llmOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		receivedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"}]}`))
	}))
	defer llmOK.Close()

	llmFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"bad gateway"}`))
	}))
	defer llmFail.Close()

	configDir := t.TempDir()
	const fileSecret = "sk-test-secret-key-4321"
	rawCfg, err := json.Marshal(map[string]any{
		"name":     "my-channel",
		"base_url": llmOK.URL + "/v1",
		"model":    "gpt-4o-mini",
		"api_key":  fileSecret,
	})
	if err != nil {
		t.Fatalf("marshal gaps-ai-llm.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "gaps-ai-llm.json"), rawCfg, 0o600); err != nil {
		t.Fatalf("write gaps-ai-llm.json: %v", err)
	}

	mgr := openTestDBManager(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithConfigDir(configDir),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	h := svc.Routes()

	// 1. GET /api/settings/ai-llm loads from <configDir>/gaps-ai-llm.json when kv_state is absent.
	rr := doReq(t, h, http.MethodGet, "/api/settings/ai-llm", nil)
	m := assertStatusSuccess(t, rr, "get-ai-llm-from-config-dir")
	if strings.Contains(rr.Body.String(), fileSecret) {
		t.Fatalf("GET /api/settings/ai-llm leaked plaintext API key!")
	}
	d := m["data"].(map[string]any)
	if d["enabled"] != true || d["name"] != "my-channel" || d["provider"] != "my-channel" {
		t.Fatalf("unexpected enabled/name/provider: %v", d)
	}
	if d["base_url"] != llmOK.URL+"/v1" || d["model"] != "gpt-4o-mini" {
		t.Fatalf("unexpected base_url/model: %v", d)
	}
	if d["api_key"] != "***" || d["api_key_masked"] != "sk-••••4321" || d["has_api_key"] != true || d["env_override"] != false {
		t.Fatalf("unexpected secret/mask/override fields: %v", d)
	}
	cands, ok := d["active_candidates"].([]any)
	if !ok || len(cands) != 1 {
		t.Fatalf("expected 1 active_candidate, got %v", d["active_candidates"])
	}
	c0 := cands[0].(map[string]any)
	if c0["name"] != "my-channel" || c0["model"] != "gpt-4o-mini" || c0["source"] != "primary" || c0["base_url"] != llmOK.URL+"/v1" {
		t.Fatalf("unexpected active_candidates[0]: %v", c0)
	}

	// 2. POST /api/settings/ai-llm/test probes /models and returns frontend data contract.
	rr = doReq(t, h, http.MethodPost, "/api/settings/ai-llm/test", map[string]any{
		"api_key": "sk-••••4321",
	})
	m = assertStatusSuccess(t, rr, "test-ai-llm-from-config-dir")
	if strings.Contains(rr.Body.String(), fileSecret) {
		t.Fatalf("POST /api/settings/ai-llm/test leaked plaintext API key!")
	}
	if receivedPath != "/v1/models" || receivedAuth != "Bearer "+fileSecret {
		t.Fatalf("unexpected probe request path=%q auth=%q", receivedPath, receivedAuth)
	}
	td := m["data"].(map[string]any)
	if td["ok"] != true || td["name"] != "my-channel" || td["model"] != "gpt-4o-mini" || int(td["http_status"].(float64)) != 200 {
		t.Fatalf("unexpected test data payload: %v", td)
	}
	if _, hasLatency := td["latency_ms"]; !hasLatency {
		t.Fatalf("expected latency_ms in test data payload: %v", td)
	}

	// 3. POST /api/settings/ai-llm/test error path also includes data.ok=false and metadata.
	rr = doReq(t, h, http.MethodPost, "/api/settings/ai-llm/test", map[string]any{
		"name":     "failing-gateway",
		"base_url": llmFail.URL + "/v1",
		"model":    "gpt-4o-mini",
		"api_key":  "***",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 on upstream 502 probe error, got %d: %s", rr.Code, rr.Body.String())
	}
	errMap := decodeJSONMap(t, rr)
	if errMap["status"] != "error" || errMap["success"] != false {
		t.Fatalf("expected status=error success=false, got %v", errMap)
	}
	errData := errMap["data"].(map[string]any)
	if errData["ok"] != false || errData["name"] != "failing-gateway" || int(errData["http_status"].(float64)) != http.StatusBadGateway {
		t.Fatalf("unexpected error data payload: %v", errData)
	}
	if strings.Contains(rr.Body.String(), fileSecret) {
		t.Fatalf("error response leaked plaintext API key!")
	}

	// 4. POST /api/settings/ai-llm accepts name (syncing provider when omitted), auto-enables, and preserves secret.
	rr = doReq(t, h, http.MethodPost, "/api/settings/ai-llm", map[string]any{
		"name":    "custom-channel",
		"model":   "gpt-4o",
		"api_key": "",
	})
	m = assertStatusSuccess(t, rr, "save-ai-llm-name-preserve-key")
	sd := m["data"].(map[string]any)
	if sd["name"] != "custom-channel" || sd["provider"] != "custom-channel" || sd["enabled"] != true || sd["has_api_key"] != true || sd["api_key_masked"] != "sk-••••4321" {
		t.Fatalf("unexpected saved ai-llm data: %v", sd)
	}
	if strings.Contains(rr.Body.String(), fileSecret) {
		t.Fatalf("save response leaked plaintext API key!")
	}

	// 5. Fallback also triggers if kv_state holds an entry with empty base_url and empty api_key.
	if err := svc.setKVJSON(context.Background(), kvKeyAILLMConfig, storedAILLMConfig{}); err != nil {
		t.Fatalf("set empty kv_state: %v", err)
	}
	rr = doReq(t, h, http.MethodGet, "/api/settings/ai-llm", nil)
	m = assertStatusSuccess(t, rr, "get-ai-llm-empty-kv-fallback")
	fd := m["data"].(map[string]any)
	if fd["name"] != "my-channel" || fd["has_api_key"] != true || fd["enabled"] != true {
		t.Fatalf("expected fallback to gaps-ai-llm.json for empty kv entry, got %v", fd)
	}

	// 6. Helper unit checks: isPrivateOrLoopbackHost & maskAILLMKeyDisplay.
	hostCases := []struct {
		raw  string
		want bool
	}{
		{"http://127.0.0.1:3425/v1", true},
		{"http://localhost:3425/v1", true},
		{"http://10.0.0.10:8080/v1", true},
		{"http://10.0.0.8:8000/v1", true},
		{"http://172.16.10.2:8000/v1", true},
		{"https://api.openai.com/v1", false},
		{"https://8.8.8.8/v1", false},
		{"not-a-url", false},
	}
	for _, tc := range hostCases {
		if got := isPrivateOrLoopbackHost(tc.raw); got != tc.want {
			t.Errorf("isPrivateOrLoopbackHost(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	if got := maskAILLMKeyDisplay(""); got != "" {
		t.Errorf("maskAILLMKeyDisplay(empty) = %q, want empty", got)
	}
	if got := maskAILLMKeyDisplay("shortkey"); got != "****" {
		t.Errorf("maskAILLMKeyDisplay(short) = %q, want ****", got)
	}
	if got := maskAILLMKeyDisplay("sk-1234567890abcd"); got != "sk-••••abcd" {
		t.Errorf("maskAILLMKeyDisplay(long) = %q, want sk-••••abcd", got)
	}
}

type fakeEmbyWithCatalog struct {
	*fakeEmbyProvider
	libs []EmbyLibraryInfo
}

func (f *fakeEmbyWithCatalog) ListLibraries(_ context.Context) ([]EmbyLibraryInfo, error) {
	return f.libs, nil
}

func TestManageUsersLibraryTemplateClassification(t *testing.T) {
	base := newFakeEmby()
	base.users["u-vip"] = EmbyUser{
		ID:   "u-vip",
		Name: "vip_all",
		Policy: EmbyUserPolicy{
			EnableAllFolders: true,
			EnabledFolders:   []string{"lib-n1", "lib-n2", "lib-a1"},
		},
	}
	base.users["u-norm"] = EmbyUser{
		ID:   "u-norm",
		Name: "normal_user",
		Policy: EmbyUserPolicy{
			EnableAllFolders: false,
			EnabledFolders:   []string{"lib-n1", "lib-n2"},
		},
	}
	base.users["u-adult"] = EmbyUser{
		ID:   "u-adult",
		Name: "adult_user",
		Policy: EmbyUserPolicy{
			EnableAllFolders: false,
			EnabledFolders:   []string{"lib-a1"},
		},
	}
	catalog := &fakeEmbyWithCatalog{
		fakeEmbyProvider: base,
		libs: []EmbyLibraryInfo{
			{ID: "lib-n1", Name: "华语电影", CollectionType: "movies", IsAdult: false},
			{ID: "lib-n2", Name: "国产剧", CollectionType: "tvshows", IsAdult: false},
			{ID: "lib-a1", Name: "里番", CollectionType: "movies", IsAdult: true},
		},
	}
	svc := NewService(WithEmbyProvider(catalog))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rrLibs := doReq(t, r, http.MethodGet, "/api/manage/libraries", nil)
	mLibs := assertStatusSuccess(t, rrLibs, "manage-libraries")
	if int(mLibs["total"].(float64)) != 3 {
		t.Fatalf("expected 3 libraries from catalog, got %v", mLibs["total"])
	}

	rrUsers := doReq(t, r, http.MethodGet, "/api/manage/users", nil)
	mUsers := assertStatusSuccess(t, rrUsers, "manage-users")
	got := map[string]string{}
	for _, raw := range mUsers["data"].([]any) {
		row := raw.(map[string]any)
		got[row["Name"].(string)] = row["LibraryTemplate"].(string)
	}
	if got["vip_all"] != "all_vip" || got["normal_user"] != "normal" || got["adult_user"] != "adult" {
		t.Fatalf("unexpected LibraryTemplate classification: %+v", got)
	}
}

func TestParseChangelogMarkdownFormatsAndReleaseNotesParity(t *testing.T) {
	md := `# MediaHub 更新日志

## v2.1.8 (2026-12-24)

> 2.1.8 版本：围绕生产稳定性全面收敛，
> 并修复大库分页与安全防线。

- **修复与增强 · 探测匹配** 条目一
- **修复 · 分页拉取** 条目二
- **加固 · 中转校验** 条目三
- **加固 · 安全收敛** 条目四
- **优化 · 门户兼容** 条目五

## [2.0.1] - 2026-01-01 历史副标题
- 历史条目甲

## v1.9.0 - 2025-12-31
- 无概括段版本

## 升级建议

- 非版本章节不应出现在 releases 列表
`
	entries := parseChangelogMarkdown(md)
	if len(entries) != 3 {
		t.Fatalf("expected 3 parsed release entries (excluding non-version H2), got %d: %+v", len(entries), entries)
	}
	if entries[0].Version != "v2.1.8" || entries[0].Date != "2026-12-24" || len(entries[0].Items) != 5 {
		t.Fatalf("entries[0] mismatch: %+v", entries[0])
	}
	if entries[0].Summary != "2.1.8 版本：围绕生产稳定性全面收敛， 并修复大库分页与安全防线。" {
		t.Fatalf("entries[0] summary mismatch: %q", entries[0].Summary)
	}
	if entries[1].Version != "v2.0.1" || entries[1].Date != "2026-01-01" || entries[1].Title != "历史副标题" || entries[1].Summary != "历史副标题" {
		t.Fatalf("entries[1] legacy bracket format mismatch: %+v", entries[1])
	}
	if entries[2].Version != "v1.9.0" || entries[2].Date != "2025-12-31" || len(entries[2].Items) != 1 {
		t.Fatalf("entries[2] hyphen date format mismatch: %+v", entries[2])
	}
}
