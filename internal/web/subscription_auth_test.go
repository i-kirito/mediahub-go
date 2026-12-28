package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/subscription"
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
		DB:                 mgr.MediaHub,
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

	tplEngine := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{filepath.Join("..", "..", "frontend", "templates")},
		AppVersion:   "2.1.12-test",
	})

	deps := Dependencies{
		DB:           mgr,
		Auth:         authSvc,
		Templates:    tplEngine,
		Subscription: subSvc,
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
	for _, path := range []string{"/subscriptions", "/api/subscription-center/contents", "/api/subscription-center/rule-templates"} {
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
}
