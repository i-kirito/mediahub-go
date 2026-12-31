package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/queue"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/migrations"
)

func TestHealthReadyAndStatusEndpointsNoSecretLeak(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return tmp, true
		case "MH_CONFIG_DIR":
			return tmp, true
		case "EMBY_API_KEY":
			return "top-secret-emby-api-key", true
		case "LOCAL_ADMIN_PASSWORD":
			return "top-secret-admin-pass", true
		case "MH_TAKEOVER_PREFIXES":
			return "/api/ops", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("config.LoadWithLookup: %v", err)
	}

	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             tmp,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()

	q := queue.New(dbMgr.MediaHub, queue.Options{Concurrency: 1})
	bt := throttle.NewBatchThrottle(throttle.Config{BatchSize: 5, BatchCooldown: time.Minute})
	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})
	policy := NewTakeoverPolicy(cfg.TakeoverPrefixes)
	sp, err := NewStranglerProxy(cfg.LegacyUpstream, policy, logger)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}

	handler := NewMainHandler(Dependencies{
		Config:           cfg,
		DB:               dbMgr,
		Queue:            q,
		Cloud115Throttle: bt,
		Strangler:        sp,
		Logger:           logger,
		Build:            BuildInfo{Version: "2.0.0-stage0", Commit: "local", BuildTime: "test"},
		StartedAt:        time.Now().UTC().Add(-5 * time.Second),
	})

	// /healthz
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", rec.Code)
	}

	// /readyz
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /readyz, got %d body=%s", rec.Code, rec.Body.String())
	}

	// /api/go/status (loopback allowed by default)
	rec = httptest.NewRecorder()
	statusReq := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	statusReq.RemoteAddr = "127.0.0.1:54321"
	handler.ServeHTTP(rec, statusReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on loopback /api/go/status, got %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"top-secret-emby-api-key", "top-secret-admin-pass"} {
		if strings.Contains(body, secret) {
			t.Fatalf("/api/go/status leaked secret %q!", secret)
		}
	}

	// /api/go/status rejects non-loopback when MH_STATUS_ALLOW_REMOTE=false
	recRemote := httptest.NewRecorder()
	remoteReq := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	remoteReq.RemoteAddr = "192.168.31.100:54321"
	handler.ServeHTTP(recRemote, remoteReq)
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote /api/go/status by default, got %d", recRemote.Code)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("unmarshal /api/go/status: %v", err)
	}
	if parsed["databases"] == nil || parsed["memory"] == nil || parsed["domains"] == nil {
		t.Fatalf("expected databases, memory, and domains in /api/go/status: %s", body)
	}

	// Taken-over domain skeleton route (/api/ops/ping) responds from Go.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ops/ping", nil))
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected Go domain skeleton 200, got code=%d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}

	// Embedded static asset test
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/go/assets/robots.txt", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Disallow") {
		t.Fatalf("expected embedded robots.txt, got code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestStatusEndpointAllowRemoteFlag(t *testing.T) {
	cfg := &config.Config{StatusAllowRemote: true}
	handler := NewMainHandler(Dependencies{Config: cfg})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	req.RemoteAddr = "192.168.31.50:44444"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when StatusAllowRemote=true, got %d", rec.Code)
	}
}

func TestPortalAllowlistAndHealthIsolation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("portal-upstream:" + r.URL.Path))
	}))
	defer upstream.Close()

	sp, err := NewStranglerProxy(upstream.URL, NewTakeoverPolicy(nil), nil)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}
	portal := NewPortalHandler(Dependencies{
		Strangler: sp,
		Logger:    logx.New(logx.Options{Writer: &bytes.Buffer{}}),
	})

	// 1. Root behavior: bare "/" returns 404 HTML; "/?code=..." rewrites to "/invite/<code>"
	rec := httptest.NewRecorder()
	portal.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "404 Not Found") {
		t.Fatalf("expected bare / -> 404 HTML, got code=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	portal.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?code=INV-2026", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "portal-upstream:/invite/INV-2026" {
		t.Fatalf("expected /?code=INV-2026 -> /invite/INV-2026, got code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 2. Allowed portal prefixes + 2 overlay exemptions
	allowedPaths := []string{
		"/static/app.js",
		"/favicon.ico",
		"/invite",
		"/invite/abc",
		"/api/requests/auth",
		"/api/requests/check",
		"/api/requests/logout",
		"/api/requests/search",
		"/api/register",
		"/api/auth/settings",
		"/api/auth/avatar/u1",
		"/api/user/profile",
		"/api/user/bot/menu",
		"/api/user/bot/fbz-public-stats",
		"/api/proxy/img",
		"/api/stats/summary",
		"/api/points/balance",
		"/api/calendar/weekly",
		"/api/wallpaper",
		"/api/pwa/manifest",
		"/api/announcements",
		"/api/ping",
		"/api/library/image/item_123-ABC",
		"/sw.js",
	}
	for _, p := range allowedPaths {
		rec = httptest.NewRecorder()
		portal.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected allowed portal path %q -> 200, got %d", p, rec.Code)
		}
	}

	// 3. Blocked admin/health/diagnostic and removed Web user portal paths MUST return 404 on Portal port
	blockedPaths := []string{
		"/",
		"/request",
		"/request_login",
		"/api/requests/list",
		"/api/requests/submit",
		"/api/requests/hub_data",
		"/api/requests/check/movie/603",
		"/api/requests/auth/extra",
		"/api/requests/logout/extra",
		"/api/requests/search/extra",
		"/api/slot/spin",
		"/api/scratch/play",
		"/api/wheel/spin",
		"/api/guess/play",
		"/api/lottery/draw",
		"/health",
		"/ready",
		"/healthz",
		"/readyz",
		"/api/go/status",
		"/api/go/assets/robots.txt",
		"/openapi.json",
		"/admin",
		"/api/ops/ping",
		"/request_admin",
		"/api/library/image/../../etc/passwd",
		"/api/library/image/sub/path",
		"/request/../settings",
		"/static/../api/db/restore",
		"/api/requests/../admin",
	}
	for _, p := range blockedPaths {
		rec = httptest.NewRecorder()
		portal.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected blocked portal path %q -> 404, got %d body=%q", p, rec.Code, rec.Body.String())
		}
	}

	// POST /sw.js must be blocked (only GET/HEAD exempted)
	rec = httptest.NewRecorder()
	portal.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sw.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected POST /sw.js -> 404, got %d", rec.Code)
	}
}

func TestRequestBodyLimitAndHttpsEnforcementSkeletons(t *testing.T) {
	// Verify 5-tier body limit classification and pre-parse enforcement.
	mw := RequestBodyLimitMiddleware(BodyLimitConfig{
		BackupUploadMaxBytes: 100,
		UploadMaxBytes:       50,
		WebhookMaxBytes:      40,
		WriteMaxBytes:        20,
		ReadMaxBytes:         10,
	})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Malformed Content-Length -> 400
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/items", strings.NewReader("abc"))
	req.Header.Set("Content-Length", "not-a-number")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed Content-Length, got %d", rec.Code)
	}

	// Over write tier (>20) -> 413
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/items", strings.NewReader(strings.Repeat("x", 25)))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized write body, got %d", rec.Code)
	}

	// Backup tier allows 80 bytes (<=100)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/db/restore", strings.NewReader(strings.Repeat("x", 80)))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for backup-upload within tier limit, got %d", rec.Code)
	}

	// Verify HTTPS enforcement skeleton.
	httpsMW := HttpsEnforcementMiddleware(HttpsEnforcementConfig{
		Enabled:  true,
		PulseURL: "https://media.example.com",
	})
	hh := httpsMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Non-LAN plain HTTP POST to auth path -> 403 https_required
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "203.0.113.10:12345"
	hh.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain HTTP auth write, got %d", rec.Code)
	}

	// Non-LAN plain HTTP GET HTML -> 308 Permanent Redirect to pulse_url
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://media.example.com/request?tab=1", nil)
	req.RemoteAddr = "203.0.113.10:12345"
	hh.ServeHTTP(rec, req)
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://media.example.com/request?tab=1" {
		t.Fatalf("expected 308 redirect to pulse_url, got code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// External plain HTTP POST spoofing X-Forwarded-Proto: https must STILL be rejected (403)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "203.0.113.10:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	hh.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when external client spoofs X-Forwarded-Proto: https, got %d", rec.Code)
	}

	// HTTPS request adds exactly one HSTS header even if downstream also sets one
	hhDup := httpsMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		w.WriteHeader(http.StatusOK)
	}))
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "https://media.example.com/request", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Forwarded-Proto", "https")
	hhDup.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(rec.Header().Values("Strict-Transport-Security")) != 1 {
		t.Fatalf("expected exactly 1 HSTS header, got code=%d values=%v", rec.Code, rec.Header().Values("Strict-Transport-Security"))
	}
}

func TestRouterFailClosedWhenAuthIsNil(t *testing.T) {
	handler := NewMainHandler(Dependencies{
		Analytics: analytics.NewService(),
		Notify:    notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{}),
		Library:   library.NewService(),
	})

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/stats/overview"},
		{http.MethodGet, "/api/notify/status"},
		{http.MethodPost, "/api/notify/test"},
		{http.MethodGet, "/api/gaps/summary"},
		{http.MethodPost, "/api/dedupe/execute"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 fail-closed when deps.Auth == nil for %s %s, got %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
