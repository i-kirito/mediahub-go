package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/automation"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestSubscriptionCenterAuthAndPortalIsolation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB: mgr.MediaHub,
		Emby: &portalSSRStubEmbyAuth{
			users: map[string]struct {
				password string
				res      *emby.AuthResult
			}{
				"viewer": {
					password: "viewer-password-123",
					res: &emby.AuthResult{
						User:        emby.User{ID: "portal-user-1", Name: "viewer", Policy: emby.UserPolicy{IsAdministrator: false}},
						AccessToken: "portal-token-1",
					},
				},
			},
		},
		JWTSecret:          "subscription-auth-test-secret-0123456789",
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-test-password",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subSvc.EnsureSchema: %v", err)
	}

	ptSvc := ptsub.NewService(
		ptsub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, authSvc.DeriveKey("ptsub-site-credentials")),
		ptsub.WithSubscriptionService(subSvc),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ptSvc.EnsureSchema: %v", err)
	}

	rhSvc := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, authSvc.DeriveKey("resourcehub-provider-credentials")),
		resourcehub.WithSubscriptionService(subSvc),
	)
	if err := rhSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("rhSvc.EnsureSchema: %v", err)
	}

	autoSvc := automation.NewService(
		automation.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, authSvc.DeriveKey("subx-phase2-automation")),
	)
	if err := autoSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("autoSvc.EnsureSchema: %v", err)
	}

	tplEngine := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{filepath.Join("..", "..", "frontend", "templates")},
		AppVersion:   "2.1.12-test",
	})

	deps := Dependencies{
		DB:           mgr,
		Auth:         authSvc,
		Templates:    tplEngine,
		Subscription: subSvc,
		PTSub:        ptSvc,
		ResourceHub:  rhSvc,
		Automation:   autoSvc,
	}
	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	endpoints := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/subscription-center/contents"},
		{http.MethodPost, "/api/subscription-center/contents"},
		{http.MethodPut, "/api/subscription-center/contents/1"},
		{http.MethodDelete, "/api/subscription-center/contents/1"},
		{http.MethodPost, "/api/subscription-center/contents/batch"},
		{http.MethodGet, "/api/subscription-center/contents/backup/export"},
		{http.MethodPost, "/api/subscription-center/contents/backup/import"},
		{http.MethodPost, "/api/subscription-center/contents/1/search"},
		{http.MethodGet, "/api/subscription-center/rule-templates"},
		{http.MethodPost, "/api/subscription-center/rule-templates"},
		{http.MethodPut, "/api/subscription-center/rule-templates/1"},
		{http.MethodDelete, "/api/subscription-center/rule-templates/1"},
		{http.MethodPost, "/api/subscription-center/rule-templates/compile"},
		{http.MethodPost, "/api/subscription-center/rule-templates/test"},
		{http.MethodGet, "/api/subscription-center/popular/config"},
		{http.MethodPut, "/api/subscription-center/popular/config"},
		{http.MethodPost, "/api/subscription-center/popular/run"},
		{http.MethodGet, "/api/subscription-center/popular/runs"},
		{http.MethodGet, "/api/subscription-center/popular/runs/1"},
		{http.MethodPost, "/api/subscription-center/mp-import/preview"},
		{http.MethodPost, "/api/subscription-center/mp-import/execute"},
		// PT subscription engine endpoints
		{http.MethodGet, "/api/subscription-center/pt/config"},
		{http.MethodPut, "/api/subscription-center/pt/config"},
		{http.MethodGet, "/api/subscription-center/pt/sites"},
		{http.MethodPost, "/api/subscription-center/pt/sites"},
		{http.MethodPut, "/api/subscription-center/pt/sites/1"},
		{http.MethodDelete, "/api/subscription-center/pt/sites/1"},
		{http.MethodPost, "/api/subscription-center/pt/sites/1/test"},
		{http.MethodPost, "/api/subscription-center/pt/import-mp-sites"},
		{http.MethodGet, "/api/subscription-center/pt/mp-snapshot"},
		{http.MethodPost, "/api/subscription-center/pt/mp-snapshot/sync"},
		{http.MethodPost, "/api/subscription-center/pt/rss/run"},
		{http.MethodPost, "/api/subscription-center/pt/search"},
		{http.MethodPost, "/api/subscription-center/pt/push"},
		{http.MethodGet, "/api/subscription-center/pt/history"},
		// Phase 1B Resource Providers endpoints
		{http.MethodGet, "/api/subscription-center/providers"},
		{http.MethodPut, "/api/subscription-center/providers/mikan"},
		{http.MethodPost, "/api/subscription-center/providers/mikan/ping"},
		{http.MethodPost, "/api/subscription-center/providers/mikan/checkin"},
		{http.MethodPost, "/api/subscription-center/providers/framehdr/unlock"},
		{http.MethodPost, "/api/subscription-center/providers/search"},
		{http.MethodPost, "/api/subscription-center/providers/check-115"},
		{http.MethodPost, "/api/subscription-center/providers/transfer"},
		{http.MethodGet, "/api/subscription-center/providers/snapshots"},
		{http.MethodGet, "/api/subscription-center/providers/snapshots/1"},
		// Phase 2 Automation endpoints
		{http.MethodGet, "/api/subscription-center/automation/tg-tasks/config"},
		{http.MethodPut, "/api/subscription-center/automation/tg-tasks/config"},
		{http.MethodPost, "/api/subscription-center/automation/tg-tasks/discover"},
		{http.MethodGet, "/api/subscription-center/automation/tg-tasks/history"},
		{http.MethodGet, "/api/subscription-center/automation/tg-tasks/tasks"},
		{http.MethodPost, "/api/subscription-center/automation/tg-tasks/tasks"},
		{http.MethodPut, "/api/subscription-center/automation/tg-tasks/tasks/1"},
		{http.MethodDelete, "/api/subscription-center/automation/tg-tasks/tasks/1"},
		{http.MethodPost, "/api/subscription-center/automation/tg-tasks/tasks/1/run"},
		{http.MethodGet, "/api/subscription-center/automation/tg-keywords/config"},
		{http.MethodPut, "/api/subscription-center/automation/tg-keywords/config"},
		{http.MethodPost, "/api/subscription-center/automation/tg-keywords/discover"},
		{http.MethodGet, "/api/subscription-center/automation/tg-keywords/history"},
		{http.MethodGet, "/api/subscription-center/automation/tg-keywords/rules"},
		{http.MethodPost, "/api/subscription-center/automation/tg-keywords/rules"},
		{http.MethodPut, "/api/subscription-center/automation/tg-keywords/rules/1"},
		{http.MethodDelete, "/api/subscription-center/automation/tg-keywords/rules/1"},
		{http.MethodPut, "/api/subscription-center/automation/tg-keywords/rules/order"},
		{http.MethodPost, "/api/subscription-center/automation/tg-keywords/rules/1/rearm"},
		{http.MethodGet, "/api/subscription-center/automation/wecom-ip/config"},
		{http.MethodPut, "/api/subscription-center/automation/wecom-ip/config"},
		{http.MethodPost, "/api/subscription-center/automation/wecom-ip/detect"},
		{http.MethodPost, "/api/subscription-center/automation/wecom-ip/run"},
		{http.MethodPost, "/api/subscription-center/automation/wecom-ip/cookiecloud/test"},
		{http.MethodGet, "/api/subscription-center/automation/wecom-ip/history"},
	}

	// 1. Unauthenticated requests to every new API endpoint MUST return 401 or 403.
	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, "http://mediahub.local"+ep.path, bytes.NewBufferString(`{}`))
		req.Header.Set("Origin", "http://mediahub.local")
		rec := httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated %s %s = %d want 401/403", ep.method, ep.path, rec.Code)
		}
	}

	// 2. Portal listener MUST NEVER expose /api/subscription-center/* or /subscriptions (404).
	for _, path := range []string{"/subscriptions", "/api/subscription-center/contents", "/api/subscription-center/rule-templates", "/api/subscription-center/pt/config", "/api/subscription-center/pt/sites", "/api/subscription-center/pt/history", "/api/subscription-center/providers", "/api/subscription-center/providers/snapshots", "/api/subscription-center/automation/tg-tasks/config", "/api/subscription-center/automation/tg-keywords/rules", "/api/subscription-center/automation/wecom-ip/config", "/api/subscription-center/automation/wecom-ip/cookiecloud/test"} {
		req := httptest.NewRequest(http.MethodGet, "http://portal.local"+path, nil)
		rec := httptest.NewRecorder()
		portalHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("portal GET %s = %d want 404", path, rec.Code)
		}
	}

	// 3. Authenticated admin can access /subscriptions and /api/subscription-center/rule-templates.
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin-test-password"})
	loginReq := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/login", bytes.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login = %d: %s", loginRec.Code, loginRec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			cookie = c
			break
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}

	pageReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/subscriptions", nil)
	pageReq.AddCookie(cookie)
	pageRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("admin GET /subscriptions = %d", pageRec.Code)
	}

	apiReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/rule-templates", nil)
	apiReq.AddCookie(cookie)
	apiRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/subscription-center/rule-templates = %d: %s", apiRec.Code, apiRec.Body.String())
	}

	ptCfgReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/pt/config", nil)
	ptCfgReq.AddCookie(cookie)
	ptCfgRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(ptCfgRec, ptCfgReq)
	if ptCfgRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/subscription-center/pt/config = %d: %s", ptCfgRec.Code, ptCfgRec.Body.String())
	}

	rhReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/providers", nil)
	rhReq.AddCookie(cookie)
	rhRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(rhRec, rhReq)
	if rhRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/subscription-center/providers = %d: %s", rhRec.Code, rhRec.Body.String())
	}

	autoWeComReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/automation/wecom-ip/config", nil)
	autoWeComReq.AddCookie(cookie)
	autoWeComRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(autoWeComRec, autoWeComReq)
	if autoWeComRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/subscription-center/automation/wecom-ip/config = %d: %s", autoWeComRec.Code, autoWeComRec.Body.String())
	}
	if cc := autoWeComRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("expected Cache-Control=private, no-store on wecom-ip/config, got %q", cc)
	}

	// 4. P1-5 regression: regular portal user (role="user") MUST be rejected on /subscriptions (307) & /api/subscription-center/* (403).
	userLoginBody, _ := json.Marshal(map[string]string{"username": "viewer", "password": "viewer-password-123"})
	userLoginReq := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/requests/auth", bytes.NewReader(userLoginBody))
	userLoginReq.Header.Set("Content-Type", "application/json")
	userLoginRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(userLoginRec, userLoginReq)
	if userLoginRec.Code != http.StatusOK {
		t.Fatalf("portal viewer login = %d: %s", userLoginRec.Code, userLoginRec.Body.String())
	}
	var userCookie *http.Cookie
	for _, c := range userLoginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			userCookie = c
			break
		}
	}
	if userCookie == nil {
		t.Fatal("missing portal user session cookie")
	}

	userPageReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/subscriptions", nil)
	userPageReq.AddCookie(userCookie)
	userPageRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(userPageRec, userPageReq)
	if userPageRec.Code != http.StatusTemporaryRedirect && userPageRec.Code != http.StatusForbidden {
		t.Fatalf("portal user GET /subscriptions = %d want 307/403", userPageRec.Code)
	}
	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, "http://mediahub.local"+ep.path, bytes.NewBufferString(`{}`))
		req.Header.Set("Origin", "http://mediahub.local")
		req.AddCookie(userCookie)
		rec := httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("portal user %s %s = %d want 403", ep.method, ep.path, rec.Code)
		}
	}

	// 5. P1-5 regression: local sub_admin (even with permissions=["all"]) MUST be denied on /subscriptions & /api/subscription-center/* (403).
	subHash, err := bcrypt.GenerateFromPassword([]byte("subadmin-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt hash: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (7, 'allsub', ?, 'sub_admin', 1, '["all"]')`,
		string(subHash)); err != nil {
		t.Fatalf("seed sub_admin local_user: %v", err)
	}
	subLoginBody, _ := json.Marshal(map[string]string{"username": "allsub", "password": "subadmin-pass-123"})
	subLoginReq := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/login", bytes.NewReader(subLoginBody))
	subLoginReq.Header.Set("Content-Type", "application/json")
	subLoginRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(subLoginRec, subLoginReq)
	if subLoginRec.Code != http.StatusOK {
		t.Fatalf("sub_admin login = %d: %s", subLoginRec.Code, subLoginRec.Body.String())
	}
	var subCookie *http.Cookie
	for _, c := range subLoginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			subCookie = c
			break
		}
	}
	if subCookie == nil {
		t.Fatal("missing sub_admin session cookie")
	}

	subPageReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/subscriptions", nil)
	subPageReq.AddCookie(subCookie)
	subPageRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(subPageRec, subPageReq)
	if subPageRec.Code != http.StatusForbidden {
		t.Fatalf("sub_admin(all) GET /subscriptions = %d want 403", subPageRec.Code)
	}
	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, "http://mediahub.local"+ep.path, bytes.NewBufferString(`{}`))
		req.Header.Set("Origin", "http://mediahub.local")
		req.AddCookie(subCookie)
		rec := httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("sub_admin(all) %s %s = %d want 403", ep.method, ep.path, rec.Code)
		}
	}
}
