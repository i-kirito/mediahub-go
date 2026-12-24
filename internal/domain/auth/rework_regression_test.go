package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestPortalLoginEnforcesTOTPAndPrevents2FABypass(t *testing.T) {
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

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	enabled := true
	svc, err := NewService(ctx, ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "0123456789abcdef0123456789abcdef",
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-strong-password",
		NowFunc:            func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	setup, err := svc.SetupTOTP(ctx, localAdminUserID, "admin")
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	validCode, err := GenerateTOTPCode(setup.Secret, fixedNow)
	if err != nil {
		t.Fatalf("GenerateTOTPCode: %v", err)
	}
	if err := svc.VerifyAndEnableTOTP(ctx, localAdminUserID, validCode); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}

	r := chi.NewRouter()
	svc.MountPublicSettingsRoute(r)

	// 1. Portal login without totp_code must be rejected with 403 and emit no session cookie or JWT.
	req := httptest.NewRequest(http.MethodPost, "/api/requests/auth", strings.NewReader(`{"username":"admin","password":"admin-strong-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when TOTP-enabled account hits /api/requests/auth without code, got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("expected no session cookie on TOTP rejection, got %+v", rec.Result().Cookies())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["totp_required"] != true || body["token"] != nil {
		t.Fatalf("expected totp_required=true and no token, got %+v", body)
	}

	// 2. Portal login with invalid totp_code must be rejected with 401.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/requests/auth", strings.NewReader(`{"username":"admin","password":"admin-strong-password","totp_code":"000000"}`))
	reqBad.Header.Set("Content-Type", "application/json")
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong TOTP code, got %d body=%s", recBad.Code, recBad.Body.String())
	}

	// 3. Portal login with valid totp_code succeeds.
	reqOK := httptest.NewRequest(http.MethodPost, "/api/requests/auth", strings.NewReader(`{"username":"admin","password":"admin-strong-password","totp_code":"`+validCode+`"}`))
	reqOK.Header.Set("Content-Type", "application/json")
	recOK := httptest.NewRecorder()
	r.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid TOTP code, got %d body=%s", recOK.Code, recOK.Body.String())
	}
}

func TestCompleteTOTPLoginSyncsLocalPermissionsAndRejectsDisabledUser(t *testing.T) {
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

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	enabled := true
	svc, err := NewService(ctx, ServiceConfig{
		DB:               mgr.MediaHub,
		JWTSecret:        "0123456789abcdef0123456789abcdef",
		LocalAuthEnabled: &enabled,
		NowFunc:          func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	uidNum, err := svc.CreateLocalUser(ctx, "subops", "subops-pass-123", "sub_admin", true)
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET permissions = '["gaps","refine"]' WHERE id = ?`, uidNum); err != nil {
		t.Fatalf("set permissions: %v", err)
	}
	uid := "local:1"
	setup, err := svc.SetupTOTP(ctx, uid, "subops")
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	code, err := GenerateTOTPCode(setup.Secret, fixedNow)
	if err != nil {
		t.Fatalf("GenerateTOTPCode: %v", err)
	}
	if err := svc.VerifyAndEnableTOTP(ctx, uid, code); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}

	step1, err := svc.Login(ctx, LoginRequest{Username: "subops", Password: "subops-pass-123"})
	if err != nil || !step1.TOTPRequired || step1.PendingToken == "" {
		t.Fatalf("expected TOTP pending step, got res=%+v err=%v", step1, err)
	}

	// Completing 2FA must populate persisted sub_admin permissions.
	step2, err := svc.CompleteTOTPLogin(ctx, step1.PendingToken, code)
	if err != nil {
		t.Fatalf("CompleteTOTPLogin: %v", err)
	}
	if !HasPermission(step2.Principal.Permissions, "gaps") || !HasPermission(step2.Session.Data.Permissions, "refine") {
		t.Fatalf("expected sub_admin permissions populated on TOTP completion, got principal=%+v session=%+v", step2.Principal.Permissions, step2.Session.Data.Permissions)
	}

	// Disable account while pending_token is still valid -> CompleteTOTPLogin must reject.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET is_enabled = 0 WHERE id = ?`, uidNum); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if _, err := svc.CompleteTOTPLogin(ctx, step1.PendingToken, code); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for disabled local user completing TOTP, got %v", err)
	}
}

func TestGetAvatarBlocksSVGAndSetsSecurityHeaders(t *testing.T) {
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

	svc, err := NewService(ctx, ServiceConfig{
		DB:        mgr.MediaHub,
		JWTSecret: "0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	svgData := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(`<svg onload="alert(1)"></svg>`))
	rawSVG, _ := json.Marshal(svgData)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO kv_state (key, value_json, updated_at) VALUES ('avatar:u-svg', ?, '2026-06-01T00:00:00Z')`, string(rawSVG))

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	pngData := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	rawPNG, _ := json.Marshal(pngData)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO kv_state (key, value_json, updated_at) VALUES ('avatar:u-png', ?, '2026-06-01T00:00:00Z')`, string(rawPNG))

	r := chi.NewRouter()
	svc.MountPublicSettingsRoute(r)

	// SVG stored in DB must NOT be served as image/svg+xml; must redirect to default avatar.
	recSVG := httptest.NewRecorder()
	r.ServeHTTP(recSVG, httptest.NewRequest(http.MethodGet, "/api/auth/avatar/u-svg", nil))
	if recSVG.Code != http.StatusFound {
		t.Fatalf("expected 302 fallback for stored SVG avatar, got %d content-type=%q", recSVG.Code, recSVG.Header().Get("Content-Type"))
	}

	// Valid PNG is served with nosniff + sandbox CSP.
	recPNG := httptest.NewRecorder()
	r.ServeHTTP(recPNG, httptest.NewRequest(http.MethodGet, "/api/auth/avatar/u-png", nil))
	if recPNG.Code != http.StatusOK || recPNG.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("expected 200 image/png, got %d ct=%q", recPNG.Code, recPNG.Header().Get("Content-Type"))
	}
	if recPNG.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(recPNG.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("expected nosniff + sandbox CSP headers, got %+v", recPNG.Header())
	}
}
