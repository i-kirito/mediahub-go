package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
)

// TestWebUserPortalRemovalRegression guards the removal of the Web user portal
// (/request, /request_login, Web-only endpoints, and dead frontend links) while
// verifying invite registration, WeChat MiniProgram APIs, and WeCom callback
// remain intact on :10308.
func TestWebUserPortalRemovalRegression(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:  filepath.Join(tmp, "mediahub.db"),
		TelemetryDBPath: filepath.Join(tmp, "telemetry.db"),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:        mgr.MediaHub,
		JWTSecret: "portal-removal-regression-secret-0123456789",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	communitySvc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithDryRun(true),
	)
	if err := communitySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("community.EnsureSchema: %v", err)
	}

	tplDir := filepath.Join("..", "..", "frontend", "templates")
	templates := NewTemplateEngine(TemplateEngineOptions{
		AppVersion:   "test",
		TemplateDirs: []string{tplDir},
	})

	deps := Dependencies{
		DB:        mgr,
		Auth:      authSvc,
		Community: communitySvc,
		Templates: templates,
		Logger:    logx.New(logx.Options{Writer: &bytes.Buffer{}}),
	}

	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// 1. /request and /request_login MUST return 404 on both :10307 (Main) and :10308 (Portal).
	for _, path := range []string{"/request", "/request_login"} {
		mainRec := httptest.NewRecorder()
		mainHandler.ServeHTTP(mainRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10307"+path, nil))
		if mainRec.Code != http.StatusNotFound {
			t.Fatalf("Main (:10307) GET %s = %d, want 404", path, mainRec.Code)
		}

		portalRec := httptest.NewRecorder()
		portalReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308"+path, nil)
		portalReq.Header.Set("X-Forwarded-Proto", "https")
		portalHandler.ServeHTTP(portalRec, portalReq)
		if portalRec.Code != http.StatusNotFound {
			t.Fatalf("Portal (:10308) GET %s = %d, want 404", path, portalRec.Code)
		}
	}

	// 2. :10308 bare "/" returns 404 HTML; "/?code=INV-2026" rewrites to "/invite/INV-2026" and returns 200.
	bareRec := httptest.NewRecorder()
	bareReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/", nil)
	bareReq.Header.Set("X-Forwarded-Proto", "https")
	portalHandler.ServeHTTP(bareRec, bareReq)
	if bareRec.Code != http.StatusNotFound || !strings.Contains(bareRec.Body.String(), "404 Not Found") {
		t.Fatalf("Portal (:10308) GET / = %d body=%q, want 404 HTML", bareRec.Code, bareRec.Body.String())
	}

	inviteRec := httptest.NewRecorder()
	inviteReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/?code=INV-2026", nil)
	inviteReq.Header.Set("X-Forwarded-Proto", "https")
	portalHandler.ServeHTTP(inviteRec, inviteReq)
	if inviteRec.Code != http.StatusOK || !strings.Contains(inviteRec.Body.String(), `code: "INV-2026",`) || !strings.Contains(inviteRec.Body.String(), "/api/register") {
		t.Fatalf("Portal (:10308) GET /?code=INV-2026 = %d, expected 200 register.html with JSON-encoded INV-2026", inviteRec.Code)
	}

	bareInviteRec := httptest.NewRecorder()
	bareInviteReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/invite", nil)
	bareInviteReq.Header.Set("X-Forwarded-Proto", "https")
	portalHandler.ServeHTTP(bareInviteRec, bareInviteReq)
	if bareInviteRec.Code != http.StatusOK || !strings.Contains(bareInviteRec.Body.String(), `code: "",`) {
		t.Fatalf("Portal (:10308) GET /invite = %d, expected 200 register.html with empty JSON string code", bareInviteRec.Code)
	}

	escapedInviteRec := httptest.NewRecorder()
	escapedInviteReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/invite?code=INV%5C%0A%3C/script%3E", nil)
	escapedInviteReq.Header.Set("X-Forwarded-Proto", "https")
	portalHandler.ServeHTTP(escapedInviteRec, escapedInviteReq)
	escapedBody := escapedInviteRec.Body.String()
	const wantEscapedCode = `code: "INV\\\n\u003c/script\u003e",`
	if escapedInviteRec.Code != http.StatusOK || !strings.Contains(escapedBody, wantEscapedCode) || strings.Contains(escapedBody, "INV\\\n") {
		t.Fatalf("Portal (:10308) GET /invite?code=INV%%5C%%0A%%3C/script%%3E = %d, expected safely escaped %s", escapedInviteRec.Code, wantEscapedCode)
	}

	// 3. :10308 retained MiniProgram, WeCom callback, announcements, register, and auth settings routes remain mounted (never 404).
	fbzStatsStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"movies":10,"series":5}}`))
	}))
	defer fbzStatsStub.Close()
	t.Setenv("MH_FBZ_PUBLIC_STATS_URL", fbzStatsStub.URL)

	retained := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, wecom.CallbackPath, ""},
		{http.MethodGet, "/api/user/bot/menu", ""},
		{http.MethodGet, "/api/user/bot/fbz-public-stats", ""},
		{http.MethodGet, "/api/announcements", ""},
		{http.MethodPost, "/api/register", `{}`},
		{http.MethodGet, "/api/auth/settings", ""},
	}
	for _, tc := range retained {
		var rBody *strings.Reader
		if tc.body != "" {
			rBody = strings.NewReader(tc.body)
		} else {
			rBody = strings.NewReader("")
		}
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:10308"+tc.path, rBody)
		req.Header.Set("X-Forwarded-Proto", "https")
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		portalHandler.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Fatalf("Portal (:10308) %s %s unexpectedly returned 404: %s", tc.method, tc.path, rec.Body.String())
		}
	}

	// 4. Template integrity assertions:
	//    - requests_admin.html no longer contains user-portal-link / 前往前台
	//    - register.html has no dead links to /request and retains /api/register & /api/ping
	reqAdminBytes, err := os.ReadFile(filepath.Join(tplDir, "requests_admin.html"))
	if err != nil {
		t.Fatalf("read requests_admin.html: %v", err)
	}
	reqAdminHTML := string(reqAdminBytes)
	if strings.Contains(reqAdminHTML, "user-portal-link") || strings.Contains(reqAdminHTML, "前往前台") {
		t.Fatalf("requests_admin.html still contains removed portal link (user-portal-link / 前往前台)")
	}

	regBytes, err := os.ReadFile(filepath.Join(tplDir, "register.html"))
	if err != nil {
		t.Fatalf("read register.html: %v", err)
	}
	regHTML := string(regBytes)
	if strings.Contains(regHTML, `href="/request"`) || strings.Contains(regHTML, "user-center-btn") || strings.Contains(regHTML, "user-center-tip") {
		t.Fatalf("register.html still contains dead Web user center links/elements")
	}
	if !strings.Contains(regHTML, "/api/register") || !strings.Contains(regHTML, "/api/ping") {
		t.Fatalf("register.html lost required /api/register or /api/ping endpoints")
	}
}
