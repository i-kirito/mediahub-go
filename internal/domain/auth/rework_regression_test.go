package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestExplicitLocalAuthTypeRespectsLocalAuthDisabled(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             tmp,
		MediaHubDBPath:      filepath.Join(tmp, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(tmp, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	disabled := false
	svc, err := NewService(ctx, ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "0123456789abcdef0123456789abcdef",
		LocalAuthEnabled:   &disabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "secret-password-123",
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	if _, err := svc.CreateLocalUser(ctx, "localops", "ops-pass-123", "admin", true); err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}

	// Direct service check for both local admin and local_users with auth_type="local".
	for _, user := range []struct{ u, p string }{
		{"admin", "secret-password-123"},
		{"localops", "ops-pass-123"},
	} {
		_, err := svc.Login(ctx, LoginRequest{
			Username: user.u,
			Password: user.p,
			AuthType: "local",
		})
		if !errors.Is(err, ErrLocalAuthDisabled) {
			t.Fatalf("expected ErrLocalAuthDisabled for %s with auth_type=local, got %v", user.u, err)
		}
	}

	// HTTP endpoint must return 403 local_auth_disabled.
	r := chi.NewRouter()
	svc.MountRoutes(r)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"secret-password-123","auth_type":"local"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on disabled local login, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["error"] != "local_auth_disabled" {
		t.Fatalf("expected error=local_auth_disabled, got %s", rec.Body.String())
	}
}

func TestJWTSecretAndSessionsSurviveRestartWhenPersistedInDB(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "mediahub.db")
	telPath := filepath.Join(tmp, "telemetry.db")

	openDB := func() *db.Manager {
		mgr, err := db.Open(ctx, db.Options{
			DataDir:             tmp,
			MediaHubDBPath:      dbPath,
			TelemetryDBPath:     telPath,
			MediaHubMigrations:  migrations.MediaHubFS(),
			TelemetryMigrations: migrations.TelemetryFS(),
		})
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		return mgr
	}

	emptyEnv := func(string) (string, bool) { return "", false }
	enabled := true

	// Instance #1 starts with no explicit JWT_SECRET -> persists secret into kv_state.
	mgr1 := openDB()
	svc1, err := NewService(ctx, ServiceConfig{
		DB:                 mgr1.MediaHub,
		EnvLookup:          emptyEnv,
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "restart-test-password",
	})
	if err != nil {
		mgr1.Close()
		t.Fatalf("NewService #1: %v", err)
	}

	loginRes, err := svc1.Login(ctx, LoginRequest{
		Username: "admin",
		Password: "restart-test-password",
	})
	if err != nil {
		mgr1.Close()
		t.Fatalf("Login #1: %v", err)
	}
	jwtTok, err := svc1.TokenManager().Issue(loginRes.Principal.UserID, loginRes.Principal.Username, loginRes.Principal.Role, 0)
	if err != nil {
		mgr1.Close()
		t.Fatalf("Issue JWT #1: %v", err)
	}
	sessCookie := &http.Cookie{Name: DefaultSessionCookieName, Value: loginRes.Session.ID}
	if err := mgr1.Close(); err != nil {
		t.Fatalf("Close mgr1: %v", err)
	}

	// Instance #2 restarts against the same DB with no explicit JWT_SECRET -> MUST verify both session & JWT!
	mgr2 := openDB()
	defer mgr2.Close()
	svc2, err := NewService(ctx, ServiceConfig{
		DB:                 mgr2.MediaHub,
		EnvLookup:          emptyEnv,
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "restart-test-password",
	})
	if err != nil {
		t.Fatalf("NewService #2: %v", err)
	}

	cookieReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	cookieReq.AddCookie(sessCookie)
	p1, err := svc2.AuthenticateRequest(cookieReq)
	if err != nil || p1 == nil || p1.Username != "admin" {
		t.Fatalf("expected session cookie to survive restart, got principal=%+v err=%v", p1, err)
	}

	jwtReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	jwtReq.Header.Set("Authorization", "Bearer "+jwtTok)
	p2, err := svc2.AuthenticateRequest(jwtReq)
	if err != nil || p2 == nil || p2.Username != "admin" {
		t.Fatalf("expected JWT to survive restart, got principal=%+v err=%v", p2, err)
	}
}
