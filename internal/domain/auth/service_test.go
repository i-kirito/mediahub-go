package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("s3cr3t-passphrase")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !VerifyPassword(hash, "s3cr3t-passphrase") {
		t.Fatal("expected VerifyPassword to succeed")
	}
	if VerifyPassword(hash, "wrong-password") {
		t.Fatal("expected VerifyPassword to reject wrong password")
	}
}

func TestTokenManagerIssueAndParse(t *testing.T) {
	tm, err := NewTokenManager("0123456789abcdef-test-secret", "mediahub-go")
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	tok, err := tm.Issue("u-1", "admin", "admin", time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claims, err := tm.Parse(tok)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if claims.Subject != "u-1" || claims.Username != "admin" || claims.Role != "admin" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
}

func TestArgon2idAndBcryptPasswordVerify(t *testing.T) {
	argonHash, err := HashPasswordArgon2id("argon-pass-2026!")
	if err != nil {
		t.Fatalf("HashPasswordArgon2id: %v", err)
	}
	if !strings.HasPrefix(argonHash, "$argon2id$") {
		t.Fatalf("unexpected argon2id prefix: %s", argonHash)
	}
	if !VerifyPassword(argonHash, "argon-pass-2026!") {
		t.Fatal("expected VerifyPassword to accept valid argon2id password")
	}
	if VerifyPassword(argonHash, "wrong-argon-pass") {
		t.Fatal("expected VerifyPassword to reject invalid argon2id password")
	}
}

type mockEmbyAuth struct {
	mu            sync.Mutex
	cleanedTokens []string
	users         map[string]struct {
		password string
		result   *emby.AuthResult
	}
}

func (m *mockEmbyAuth) AuthenticateByName(_ context.Context, username, password string) (*emby.AuthResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.users[username]
	if !ok || entry.password != password {
		return nil, errors.New("unauthorized")
	}
	cp := *entry.result
	return &cp, nil
}

func (m *mockEmbyAuth) CleanupEphemeralSession(_ context.Context, userID, accessToken string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanedTokens = append(m.cleanedTokens, userID+":"+accessToken)
	return nil
}

func (m *mockEmbyAuth) cleanedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.cleanedTokens)
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(t time.Time) *testClock {
	return &testClock{now: t}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestAuthEnv(t *testing.T, cfg ServiceConfig) (*Service, chi.Router, *db.Manager, *testClock) {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:  filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath: filepath.Join(dir, "telemetry.db"),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	clk := newTestClock(time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC))
	cfg.DB = mgr.MediaHub
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = "stage1b-unit-test-jwt-secret-0123456789"
	}
	if cfg.NowFunc == nil {
		cfg.NowFunc = clk.Now
	}

	svc, err := NewService(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	r := chi.NewRouter()
	svc.MountRoutes(r)
	return svc, r, mgr, clk
}

func doJSONReq(t *testing.T, handler http.Handler, method, path string, body any, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://mediahub.local"+path, &buf)
	req.Host = "mediahub.local"
	req.RemoteAddr = "127.0.0.1:54321"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func findCookie(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestDualAuthLocalAdminEnvAndLocalUsers(t *testing.T) {
	t.Setenv("LOCAL_ADMIN_USERNAME", "envadmin")
	t.Setenv("LOCAL_ADMIN_PASSWORD", "EnvPass#2026")

	svc, r, _, _ := newTestAuthEnv(t, ServiceConfig{})

	// 1. Login with LOCAL_ADMIN_USERNAME / LOCAL_ADMIN_PASSWORD via /api/login
	rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username": "envadmin",
		"password": "EnvPass#2026",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for env admin login, got %d: %s", rec.Code, rec.Body.String())
	}
	sessCookie := findCookie(rec.Result(), DefaultSessionCookieName)
	if sessCookie == nil || sessCookie.Value == "" {
		t.Fatal("expected session_id cookie to be set")
	}
	if !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteLaxMode || sessCookie.MaxAge != int(DefaultSessionMaxAge.Seconds()) {
		t.Fatalf("unexpected cookie flags: %+v", sessCookie)
	}

	// Verify /api/auth/me with session cookie
	meRec := doJSONReq(t, r, http.MethodGet, "/api/auth/me", nil, nil, sessCookie)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/auth/me, got %d: %s", meRec.Code, meRec.Body.String())
	}
	var meBody struct {
		User Principal `json:"user"`
	}
	_ = json.Unmarshal(meRec.Body.Bytes(), &meBody)
	if meBody.User.Username != "envadmin" || meBody.User.Role != "admin" || meBody.User.AuthSource != "local" {
		t.Fatalf("unexpected /api/auth/me user: %+v", meBody.User)
	}

	// 2. Create Argon2id local user in DB and login via /api/auth/login
	if _, err := svc.CreateLocalUser(context.Background(), "subadmin", "SubArgon!99", "admin", true); err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	rec2 := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "subadmin",
		"password": "SubArgon!99",
	}, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for argon2id local user login, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// Wrong password must fail
	recBad := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "subadmin",
		"password": "wrong",
	}, nil)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong password, got %d", recBad.Code)
	}
}

func TestDualAuthEmbyMockLoginAndSettings(t *testing.T) {
	embyMock := &mockEmbyAuth{
		users: map[string]struct {
			password string
			result   *emby.AuthResult
		}{
			"alice": {
				password: "emby-password-1",
				result: &emby.AuthResult{
					User:        emby.User{ID: "emby-u-1", Name: "alice", Policy: emby.UserPolicy{IsAdministrator: true}},
					AccessToken: "emby-secret-token",
				},
			},
			"bob": {
				password: "emby-password-2",
				result: &emby.AuthResult{
					User:        emby.User{ID: "emby-u-2", Name: "bob", Policy: emby.UserPolicy{IsAdministrator: false}},
					AccessToken: "emby-secret-token-2",
				},
			},
		},
	}

	_, r, _, _ := newTestAuthEnv(t, ServiceConfig{
		Emby:               embyMock,
		LocalAdminUsername: "localadmin",
		LocalAdminPassword: "localpass",
	})

	// Emby normal user login to admin backend must be rejected with 403 admin_required and no cookie.
	recBobAdmin := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "bob",
		"password": "emby-password-2",
	}, nil)
	if recBobAdmin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin Emby user bob on admin login, got %d: %s", recBobAdmin.Code, recBobAdmin.Body.String())
	}
	if findCookie(recBobAdmin.Result(), DefaultSessionCookieName) != nil {
		t.Fatal("must not set backend session cookie when rejecting non-admin media server user")
	}

	// Emby normal user bob CAN still log in via community portal (/api/requests/auth),
	// and still cannot update admin /api/auth/settings.
	recBobPortal := doJSONReq(t, r, http.MethodPost, "/api/requests/auth", map[string]string{
		"username": "bob",
		"password": "emby-password-2",
	}, nil)
	if recBobPortal.Code != http.StatusOK {
		t.Fatalf("expected 200 for Emby user bob on portal login, got %d: %s", recBobPortal.Code, recBobPortal.Body.String())
	}
	bobCookie := findCookie(recBobPortal.Result(), DefaultSessionCookieName)
	if bobCookie == nil {
		t.Fatal("missing bob portal session cookie")
	}

	// Non-admin bob cannot update /api/auth/settings
	updBob := doJSONReq(t, r, http.MethodPost, "/api/auth/settings", map[string]any{
		"session_max_age_seconds": 3600,
	}, map[string]string{"Origin": "http://mediahub.local"}, bobCookie)
	if updBob.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin settings update, got %d", updBob.Code)
	}

	// Emby admin alice login and update settings
	recAlice := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username": "alice",
		"password": "emby-password-1",
	}, nil)
	if recAlice.Code != http.StatusOK {
		t.Fatalf("expected 200 for Emby admin alice, got %d", recAlice.Code)
	}
	aliceCookie := findCookie(recAlice.Result(), DefaultSessionCookieName)
	updAlice := doJSONReq(t, r, http.MethodPost, "/api/auth/settings", map[string]any{
		"session_max_age_seconds": 86400,
		"totp_issuer":             "MediaHub-Test",
	}, map[string]string{"Origin": "http://mediahub.local"}, aliceCookie)
	if updAlice.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin settings update, got %d: %s", updAlice.Code, updAlice.Body.String())
	}

	getSettings := doJSONReq(t, r, http.MethodGet, "/api/auth/settings", nil, nil, aliceCookie)
	if getSettings.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/settings failed: %d", getSettings.Code)
	}
	if !strings.Contains(getSettings.Body.String(), `"session_max_age_seconds":86400`) || !strings.Contains(getSettings.Body.String(), `"emby_configured":true`) {
		t.Fatalf("unexpected settings body: %s", getSettings.Body.String())
	}
}

func TestTOTPSetupVerifyAndTwoStepLogin(t *testing.T) {
	_, r, _, clk := newTestAuthEnv(t, ServiceConfig{
		LocalAdminUsername: "admin",
		LocalAdminPassword: "AdminPassword#1",
	})

	// 1. Initial login
	loginRec := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "AdminPassword#1",
	}, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("initial login failed: %d", loginRec.Code)
	}
	sessCookie := findCookie(loginRec.Result(), DefaultSessionCookieName)

	// 2. Setup TOTP
	setupRec := doJSONReq(t, r, http.MethodGet, "/api/auth/totp/setup", nil, nil, sessCookie)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("TOTP setup failed: %d: %s", setupRec.Code, setupRec.Body.String())
	}
	var setupBody struct {
		Secret     string `json:"secret"`
		OtpAuthURL string `json:"otpauth_url"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupBody)
	if setupBody.Secret == "" || !strings.HasPrefix(setupBody.OtpAuthURL, "otpauth://totp/") {
		t.Fatalf("unexpected TOTP setup response: %+v", setupBody)
	}

	// 3. Reject wrong TOTP code during binding
	badVerify := doJSONReq(t, r, http.MethodPost, "/api/auth/totp/verify", map[string]string{
		"code": "000000",
	}, map[string]string{"Origin": "http://mediahub.local"}, sessCookie)
	if badVerify.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong totp code, got %d", badVerify.Code)
	}

	// 4. Generate valid RFC 6238 code and enable TOTP via /api/auth/totp/verify
	code, err := GenerateTOTPCode(setupBody.Secret, clk.Now())
	if err != nil {
		t.Fatalf("GenerateTOTPCode: %v", err)
	}
	okVerify := doJSONReq(t, r, http.MethodPost, "/api/auth/totp/verify", map[string]string{
		"code": code,
	}, map[string]string{"Origin": "http://mediahub.local"}, sessCookie)
	if okVerify.Code != http.StatusOK {
		t.Fatalf("expected 200 to enable TOTP, got %d: %s", okVerify.Code, okVerify.Body.String())
	}

	// 5. Re-login without TOTP code must require 2FA and NOT set session_id cookie yet.
	login2 := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "AdminPassword#1",
	}, nil)
	if login2.Code != http.StatusOK {
		t.Fatalf("2FA step 1 failed: %d", login2.Code)
	}
	if findCookie(login2.Result(), DefaultSessionCookieName) != nil {
		t.Fatal("must not set session_id cookie before TOTP verification")
	}
	var step1 struct {
		TOTPRequired bool   `json:"totp_required"`
		PendingToken string `json:"pending_token"`
	}
	_ = json.Unmarshal(login2.Body.Bytes(), &step1)
	if !step1.TOTPRequired || step1.PendingToken == "" {
		t.Fatalf("expected totp_required + pending_token, got %+v", step1)
	}

	// Pending token must NOT grant access to /api/auth/me!
	mePending := doJSONReq(t, r, http.MethodGet, "/api/auth/me", nil, map[string]string{
		"Authorization": "Bearer " + step1.PendingToken,
	})
	if mePending.Code != http.StatusUnauthorized {
		t.Fatalf("pending_token must not authenticate /api/auth/me, got %d", mePending.Code)
	}

	// 6. Complete 2FA with valid TOTP code (+25s within +/- 1 step skew)
	clk.Advance(25 * time.Second)
	code2, _ := GenerateTOTPCode(setupBody.Secret, clk.Now())
	step2 := doJSONReq(t, r, http.MethodPost, "/api/auth/totp/verify", map[string]string{
		"pending_token": step1.PendingToken,
		"code":          code2,
	}, nil)
	if step2.Code != http.StatusOK {
		t.Fatalf("2FA step 2 failed: %d: %s", step2.Code, step2.Body.String())
	}
	finalCookie := findCookie(step2.Result(), DefaultSessionCookieName)
	if finalCookie == nil || finalCookie.Value == "" {
		t.Fatal("expected final session_id cookie after 2FA")
	}

	meFinal := doJSONReq(t, r, http.MethodGet, "/api/auth/me", nil, nil, finalCookie)
	if meFinal.Code != http.StatusOK || !strings.Contains(meFinal.Body.String(), `"totp_enabled":true`) {
		t.Fatalf("expected authenticated /api/auth/me with totp_enabled=true, got %d: %s", meFinal.Code, meFinal.Body.String())
	}
}

func TestSessionLifecycleRefreshExpiryCleanupLogout(t *testing.T) {
	svc, r, _, clk := newTestAuthEnv(t, ServiceConfig{
		LocalAdminUsername: "admin",
		LocalAdminPassword: "pass",
		SessionMaxAge:      2 * time.Hour,
	})

	// Create two sessions
	s1, err := svc.CreateSession(context.Background(), SessionData{UserID: "u1", Username: "u1", Role: "user", AuthSource: "local"})
	if err != nil {
		t.Fatalf("CreateSession s1: %v", err)
	}
	s2, err := svc.CreateSession(context.Background(), SessionData{UserID: "u2", Username: "u2", Role: "admin", AuthSource: "local"})
	if err != nil {
		t.Fatalf("CreateSession s2: %v", err)
	}

	// Advance 90m and refresh s2 only
	clk.Advance(90 * time.Minute)
	if _, err := svc.RefreshSession(context.Background(), s2.ID); err != nil {
		t.Fatalf("RefreshSession s2: %v", err)
	}

	// Advance 40m: s1 is now expired (130m > 120m), s2 still valid (40m < 120m)
	clk.Advance(40 * time.Minute)
	if _, err := svc.GetSession(context.Background(), s1.ID); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired for s1, got %v", err)
	}
	if _, err := svc.GetSession(context.Background(), s2.ID); err != nil {
		t.Fatalf("expected s2 still valid, got %v", err)
	}

	// Create another expired session and verify CleanupExpiredSessions removes it
	s3, _ := svc.CreateSession(context.Background(), SessionData{UserID: "u3", Username: "u3", Role: "user"})
	_ = s3
	clk.Advance(3 * time.Hour)
	cleaned, err := svc.CleanupExpiredSessions(context.Background())
	if err != nil || cleaned < 2 {
		t.Fatalf("expected >=2 cleaned sessions, got cleaned=%d err=%v", cleaned, err)
	}

	// Test HTTP login -> logout revokes session
	loginRec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "pass"}, nil)
	c := findCookie(loginRec.Result(), DefaultSessionCookieName)
	if c == nil {
		t.Fatal("missing cookie on login")
	}
	logoutRec := doJSONReq(t, r, http.MethodPost, "/api/auth/logout", nil, map[string]string{"Origin": "http://mediahub.local"}, c)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d: %s", logoutRec.Code, logoutRec.Body.String())
	}
	meAfter := doJSONReq(t, r, http.MethodGet, "/api/auth/me", nil, nil, c)
	if meAfter.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", meAfter.Code)
	}
}

func TestAPITokenSHA256StorageAndAuth(t *testing.T) {
	_, r, mgr, clk := newTestAuthEnv(t, ServiceConfig{
		LocalAdminUsername: "admin",
		LocalAdminPassword: "pass",
	})

	loginRec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "pass"}, nil)
	c := findCookie(loginRec.Result(), DefaultSessionCookieName)

	// Create token expiring in 1 day
	createRec := doJSONReq(t, r, http.MethodPost, "/api/tokens", map[string]any{
		"name":            "ci-token",
		"expires_in_days": 1,
	}, map[string]string{"Origin": "http://mediahub.local"}, c)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create token failed: %d: %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Token string   `json:"token"`
		Meta  APIToken `json:"meta"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)
	if !strings.HasPrefix(created.Token, "mh_") || created.Meta.ID <= 0 {
		t.Fatalf("unexpected created token: %+v", created)
	}

	// Verify plaintext token is NEVER stored in SQLite!
	var storedToken, storedHash string
	if err := mgr.MediaHub.Reader.QueryRow(`SELECT token, token_hash FROM api_tokens WHERE id = ?`, created.Meta.ID).Scan(&storedToken, &storedHash); err != nil {
		t.Fatalf("query api_tokens: %v", err)
	}
	if strings.Contains(storedToken, created.Token) || strings.Contains(storedHash, created.Token) {
		t.Fatalf("plaintext API token found in database! token=%q hash=%q", storedToken, storedHash)
	}
	if storedHash != HashAPIToken(created.Token) {
		t.Fatalf("expected sha256 hash %q, got %q", HashAPIToken(created.Token), storedHash)
	}

	// Authenticate via Authorization: Bearer
	meBearer := doJSONReq(t, r, http.MethodGet, "/api/auth/me", nil, map[string]string{
		"Authorization": "Bearer " + created.Token,
	})
	if meBearer.Code != http.StatusOK {
		t.Fatalf("expected 200 with Bearer token, got %d: %s", meBearer.Code, meBearer.Body.String())
	}

	// Authenticate via X-API-Key
	verifyKey := doJSONReq(t, r, http.MethodGet, "/api/tokens/verify", nil, map[string]string{
		"X-API-Key": created.Token,
	})
	if verifyKey.Code != http.StatusOK {
		t.Fatalf("expected 200 with X-API-Key, got %d: %s", verifyKey.Code, verifyKey.Body.String())
	}

	// List tokens must not leak plaintext
	listRec := doJSONReq(t, r, http.MethodGet, "/api/tokens", nil, nil, c)
	if listRec.Code != http.StatusOK || strings.Contains(listRec.Body.String(), created.Token) {
		t.Fatalf("list tokens failed or leaked plaintext: %d %s", listRec.Code, listRec.Body.String())
	}

	// Advance past expiry -> rejected
	clk.Advance(25 * time.Hour)
	expiredRec := doJSONReq(t, r, http.MethodGet, "/api/tokens/verify", nil, map[string]string{
		"X-API-Key": created.Token,
	})
	if expiredRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired API token, got %d", expiredRec.Code)
	}

	// Revoke token
	delRec := doJSONReq(t, r, http.MethodDelete, fmt.Sprintf("/api/tokens/%d", created.Meta.ID), nil, map[string]string{
		"Origin": "http://mediahub.local",
	}, c)
	if delRec.Code != http.StatusOK {
		t.Fatalf("revoke token failed: %d: %s", delRec.Code, delRec.Body.String())
	}
}

func TestCSRFMiddlewareRejectAndAllow(t *testing.T) {
	_, r, _, _ := newTestAuthEnv(t, ServiceConfig{
		LocalAdminUsername: "admin",
		LocalAdminPassword: "pass",
	})

	// Add an exempt webhook path to verify CSRF exemption
	r.Post("/api/v1/webhook", func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	loginRec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "pass"}, nil)
	c := findCookie(loginRec.Result(), DefaultSessionCookieName)

	// 1. Unsafe method with session_id cookie and NO Origin/Referer -> 403
	noOrigin := doJSONReq(t, r, http.MethodPost, "/api/tokens", map[string]string{"name": "x"}, nil, c)
	if noOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Origin/Referer missing with session cookie, got %d", noOrigin.Code)
	}

	// 2. Cross-origin Origin -> 403
	crossOrigin := doJSONReq(t, r, http.MethodPost, "/api/tokens", map[string]string{"name": "x"}, map[string]string{
		"Origin": "https://evil.example.com",
	}, c)
	if crossOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Origin, got %d", crossOrigin.Code)
	}

	// 3. Cross-origin Referer -> 403
	crossReferer := doJSONReq(t, r, http.MethodPost, "/api/tokens", map[string]string{"name": "x"}, map[string]string{
		"Referer": "https://evil.example.com/attack",
	}, c)
	if crossReferer.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Referer, got %d", crossReferer.Code)
	}

	// 4. Same-host Origin -> 201 allowed
	sameOrigin := doJSONReq(t, r, http.MethodPost, "/api/tokens", map[string]string{"name": "ok-origin"}, map[string]string{
		"Origin": "http://mediahub.local",
	}, c)
	if sameOrigin.Code != http.StatusCreated {
		t.Fatalf("expected 201 for same-host Origin, got %d: %s", sameOrigin.Code, sameOrigin.Body.String())
	}

	// 5. Same-host Referer -> 201 allowed
	sameReferer := doJSONReq(t, r, http.MethodPost, "/api/tokens", map[string]string{"name": "ok-referer"}, map[string]string{
		"Referer": "http://mediahub.local/settings",
	}, c)
	if sameReferer.Code != http.StatusCreated {
		t.Fatalf("expected 201 for same-host Referer, got %d: %s", sameReferer.Code, sameReferer.Body.String())
	}

	// 6. Exempt webhook path with CSRFMiddleware wrapped directly -> allowed even with cross-origin
	exemptHandler := CSRFMiddleware(CSRFConfig{})(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	whRec := doJSONReq(t, exemptHandler, http.MethodPost, "/api/v1/webhook", map[string]string{"event": "test"}, map[string]string{
		"Origin": "https://external-emby.example.com",
	}, c)
	if whRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on exempt webhook path, got %d", whRec.Code)
	}
}

func TestLoginRateLimiter429AndResetAndConcurrentRace(t *testing.T) {
	svc, r, _, clk := newTestAuthEnv(t, ServiceConfig{
		LocalAdminUsername:   "admin",
		LocalAdminPassword:   "correct-pass",
		LoginRateLimitMax:    3,
		LoginRateLimitWindow: 60 * time.Second,
	})

	// 3 failed logins -> 401
	for i := 0; i < 3; i++ {
		rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
			"username": "admin",
			"password": "wrong",
		}, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}

	// 4th attempt -> 429 Too Many Requests with Retry-After
	rec429 := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username": "admin",
		"password": "correct-pass",
	}, nil)
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 4th attempt, got %d: %s", rec429.Code, rec429.Body.String())
	}
	if rec429.Header().Get("Retry-After") == "" || rec429.Header().Get("X-RateLimit-Limit") != "3" {
		t.Fatalf("missing rate-limit headers: %+v", rec429.Header())
	}

	// Manual Reset unlocks immediately
	svc.RateLimiter().Reset("127.0.0.1")
	recOK := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username": "admin",
		"password": "correct-pass",
	}, nil)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 after limiter reset, got %d", recOK.Code)
	}

	// Trigger 429 again and verify sliding window expiry unlocks
	for i := 0; i < 3; i++ {
		_ = doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "bad"}, nil)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "bad"}, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 before window expiry, got %d", rec.Code)
	}
	clk.Advance(61 * time.Second)
	if rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "correct-pass"}, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after sliding window expiry, got %d", rec.Code)
	}

	// Concurrent race check on LoginRateLimiter & auth endpoints
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := fmt.Sprintf("10.0.0.%d", idx%4)
			svc.RateLimiter().RecordFailure(key)
			_, _, _ = svc.RateLimiter().Allow(key)
			if idx%5 == 0 {
				svc.RateLimiter().Reset(key)
			}
		}(i)
	}
	wg.Wait()
}

func TestAdminOnlyMediaServerLoginAndDynamicServerTypeLabels(t *testing.T) {
	embyMock := &mockEmbyAuth{
		users: map[string]struct {
			password string
			result   *emby.AuthResult
		}{
			"fbz_admin": {
				password: "synth-admin-pass-01",
				result: &emby.AuthResult{
					User:        emby.User{ID: "fbz-admin-uuid-1", Name: "fbz_admin", Policy: emby.UserPolicy{IsAdministrator: true}},
					AccessToken: "ephemeral-admin-tok",
				},
			},
			"fbz_member": {
				password: "synth-member-pass-01",
				result: &emby.AuthResult{
					User:        emby.User{ID: "fbz-member-uuid-2", Name: "fbz_member", Policy: emby.UserPolicy{IsAdministrator: false}},
					AccessToken: "ephemeral-member-tok",
				},
			},
			"fbz_demoted_totp": {
				password: "synth-demoted-pass-01",
				result: &emby.AuthResult{
					User:        emby.User{ID: "fbz-demoted-uuid-3", Name: "fbz_demoted_totp", Policy: emby.UserPolicy{IsAdministrator: false}},
					AccessToken: "ephemeral-demoted-tok",
				},
			},
		},
	}

	var srvMu sync.RWMutex
	activeServerType := "emby"
	setServerType := func(v string) {
		srvMu.Lock()
		activeServerType = v
		srvMu.Unlock()
	}
	getServerType := func() string {
		srvMu.RLock()
		defer srvMu.RUnlock()
		return activeServerType
	}

	svc, r, mgr, clk := newTestAuthEnv(t, ServiceConfig{
		Emby:               embyMock,
		LocalAdminUsername: "root_local",
		LocalAdminPassword: "RootLocalPassword#1",
		LoginRateLimitMax:  100,
		ServerTypeProvider: getServerType,
	})
	ctx := context.Background()

	// Seed TOTP on fbz_demoted_totp to verify non-admin rejection happens BEFORE TOTP pending state.
	demotedSetup, err := svc.SetupTOTP(ctx, "fbz-demoted-uuid-3", "fbz_demoted_totp")
	if err != nil {
		t.Fatalf("SetupTOTP demoted: %v", err)
	}
	demotedCode, _ := GenerateTOTPCode(demotedSetup.Secret, clk.Now())
	if err := svc.VerifyAndEnableTOTP(ctx, "fbz-demoted-uuid-3", demotedCode); err != nil {
		t.Fatalf("VerifyAndEnableTOTP demoted: %v", err)
	}

	// 1. Closed-whitelist normalization on GET /api/auth/settings (never reflects arbitrary strings).
	checkSettings := func(rawType, wantType, wantLabel string) {
		t.Helper()
		setServerType(rawType)
		rec := doJSONReq(t, r, http.MethodGet, "/api/auth/settings", nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/auth/settings (%q): status=%d body=%s", rawType, rec.Code, rec.Body.String())
		}
		var body struct {
			Status      string `json:"status"`
			ServerType  string `json:"server_type"`
			ServerLabel string `json:"server_label"`
			Data        struct {
				EnableLocalAuth bool   `json:"enable_local_auth"`
				DisableEmbyAuth bool   `json:"disable_emby_auth"`
				EmbyConfigured  bool   `json:"emby_configured"`
				ServerType      string `json:"server_type"`
				ServerLabel     string `json:"server_label"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal /api/auth/settings: %v", err)
		}
		if body.ServerType != wantType || body.ServerLabel != wantLabel ||
			body.Data.ServerType != wantType || body.Data.ServerLabel != wantLabel {
			t.Fatalf("server type/label mismatch for %q: got top=(%q,%q) data=(%q,%q), want (%q,%q)",
				rawType, body.ServerType, body.ServerLabel, body.Data.ServerType, body.Data.ServerLabel, wantType, wantLabel)
		}
		if !body.Data.EmbyConfigured || !body.Data.EnableLocalAuth {
			t.Fatalf("expected existing fields preserved: %+v", body.Data)
		}
	}
	checkSettings("", "emby", "Emby")
	checkSettings("<script>alert(1)</script>", "emby", "Emby")
	checkSettings("jellyfin", "jellyfin", "Jellyfin")
	checkSettings("FBZ", "fbz", "FBZ")

	// 2. Non-admin media-server users calling /api/login or /api/auth/login with "", "emby", "fbz", "jellyfin", "media_server"
	// must get 403 admin_required with dynamic FBZ message, NO cookie, NO totp_required/pending_token, and ephemeral session cleaned up.
	beforeClean := embyMock.cleanedCount()
	expectedClean := beforeClean
	for _, endpoint := range []string{"/api/login", "/api/auth/login"} {
		for _, authType := range []string{"", "emby", "fbz", "jellyfin", "media_server"} {
			for _, user := range []struct{ u, p string }{
				{"fbz_member", "synth-member-pass-01"},
				{"fbz_demoted_totp", "synth-demoted-pass-01"},
			} {
				payload := map[string]string{
					"username": user.u,
					"password": user.p,
				}
				if authType != "" {
					payload["auth_type"] = authType
				}
				rec := doJSONReq(t, r, http.MethodPost, endpoint, payload, nil)
				expectedClean++
				if rec.Code != http.StatusForbidden {
					t.Fatalf("POST %s (user=%s auth_type=%q): expected 403, got %d body=%s",
						endpoint, user.u, authType, rec.Code, rec.Body.String())
				}
				if findCookie(rec.Result(), DefaultSessionCookieName) != nil {
					t.Fatalf("POST %s (user=%s auth_type=%q): must NOT issue session cookie", endpoint, user.u, authType)
				}
				var errResp map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
					t.Fatalf("unmarshal 403 response: %v", err)
				}
				if errResp["error"] != "admin_required" {
					t.Fatalf("expected error=admin_required, got %v", errResp["error"])
				}
				wantMsg := "仅 FBZ 管理员账号可登录管理后台"
				if errResp["message"] != wantMsg || errResp["msg"] != wantMsg {
					t.Fatalf("expected message/msg %q, got message=%q msg=%q", wantMsg, errResp["message"], errResp["msg"])
				}
				if errResp["totp_required"] != nil || errResp["pending_token"] != nil {
					t.Fatalf("non-admin must never enter TOTP pending state: %+v", errResp)
				}
			}
		}
	}
	if got := embyMock.cleanedCount(); got != expectedClean {
		t.Fatalf("expected ephemeral session cleanup on every rejected non-admin attempt: got=%d want=%d", got, expectedClean)
	}

	// 3. Boundary A: The exact same non-admin user can still log into the user portal (/api/requests/auth) with 200 OK.
	portalRec := doJSONReq(t, r, http.MethodPost, "/api/requests/auth", map[string]string{
		"username": "fbz_member",
		"password": "synth-member-pass-01",
	}, nil)
	if portalRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on portal login /api/requests/auth for fbz_member, got %d: %s", portalRec.Code, portalRec.Body.String())
	}
	if findCookie(portalRec.Result(), DefaultSessionCookieName) == nil {
		t.Fatal("expected portal session cookie on /api/requests/auth")
	}

	// 4. Media-server administrator (IsAdministrator: true) succeeds via "emby" and "fbz", including 2FA TOTP flow.
	for _, authType := range []string{"emby", "fbz"} {
		rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
			"username":  "fbz_admin",
			"password":  "synth-admin-pass-01",
			"auth_type": authType,
		}, nil)
		if rec.Code != http.StatusOK || findCookie(rec.Result(), DefaultSessionCookieName) == nil {
			t.Fatalf("expected 200 + cookie for fbz_admin with auth_type=%q, got %d: %s", authType, rec.Code, rec.Body.String())
		}
	}

	adminSetup, err := svc.SetupTOTP(ctx, "fbz-admin-uuid-1", "fbz_admin")
	if err != nil {
		t.Fatalf("SetupTOTP fbz_admin: %v", err)
	}
	adminCode, _ := GenerateTOTPCode(adminSetup.Secret, clk.Now())
	if err := svc.VerifyAndEnableTOTP(ctx, "fbz-admin-uuid-1", adminCode); err != nil {
		t.Fatalf("VerifyAndEnableTOTP fbz_admin: %v", err)
	}
	step1Rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username":  "fbz_admin",
		"password":  "synth-admin-pass-01",
		"auth_type": "fbz",
	}, nil)
	if step1Rec.Code != http.StatusOK || findCookie(step1Rec.Result(), DefaultSessionCookieName) != nil {
		t.Fatalf("expected 200 totp_required without cookie for fbz_admin, got %d: %s", step1Rec.Code, step1Rec.Body.String())
	}
	var step1Body struct {
		TOTPRequired bool   `json:"totp_required"`
		PendingToken string `json:"pending_token"`
	}
	_ = json.Unmarshal(step1Rec.Body.Bytes(), &step1Body)
	if !step1Body.TOTPRequired || step1Body.PendingToken == "" {
		t.Fatalf("expected totp_required + pending_token for fbz_admin, got %+v", step1Body)
	}
	step2Rec := doJSONReq(t, r, http.MethodPost, "/api/auth/totp/verify", map[string]string{
		"pending_token": step1Body.PendingToken,
		"code":          adminCode,
	}, nil)
	if step2Rec.Code != http.StatusOK || findCookie(step2Rec.Result(), DefaultSessionCookieName) == nil {
		t.Fatalf("expected 200 + cookie on TOTP completion for fbz_admin, got %d: %s", step2Rec.Code, step2Rec.Body.String())
	}

	// 5. Boundary B: Local sub_admin (auth_type: "local" and "") logs into backend without being blocked by ErrAdminRequired.
	subID, err := svc.CreateLocalUser(ctx, "sub_operator", "SubOperator#2026", "sub_admin", true)
	if err != nil {
		t.Fatalf("CreateLocalUser sub_operator: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET permissions = '["dashboard","gaps"]' WHERE id = ?`, subID); err != nil {
		t.Fatalf("update sub_operator permissions: %v", err)
	}
	for _, authType := range []string{"local", ""} {
		rec := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
			"username":  "sub_operator",
			"password":  "SubOperator#2026",
			"auth_type": authType,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for local sub_admin (auth_type=%q), got %d: %s", authType, rec.Code, rec.Body.String())
		}
		subCookie := findCookie(rec.Result(), DefaultSessionCookieName)
		if subCookie == nil {
			t.Fatalf("missing session cookie for local sub_admin (auth_type=%q)", authType)
		}
		meRec := doJSONReq(t, r, http.MethodGet, "/api/auth/me", nil, nil, subCookie)
		if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), `"role":"sub_admin"`) {
			t.Fatalf("unexpected /api/auth/me for local sub_admin: %d %s", meRec.Code, meRec.Body.String())
		}
	}

	// 6. Dynamic ServerTypeProvider switch updates both ErrAdminRequired and ErrEmbyAuthDisabled messages in real time.
	setServerType("jellyfin")
	jfDeny := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username":  "fbz_member",
		"password":  "synth-member-pass-01",
		"auth_type": "jellyfin",
	}, nil)
	if jfDeny.Code != http.StatusForbidden || !strings.Contains(jfDeny.Body.String(), "仅 Jellyfin 管理员账号可登录管理后台") {
		t.Fatalf("expected Jellyfin admin_required message, got %d: %s", jfDeny.Code, jfDeny.Body.String())
	}

	disableTrue := true
	enableTrue := true
	if _, err := svc.UpdateSettings(ctx, AuthSettingsUpdate{
		EnableLocalAuth: &enableTrue,
		DisableEmbyAuth: &disableTrue,
	}); err != nil {
		t.Fatalf("UpdateSettings DisableEmbyAuth: %v", err)
	}

	for _, tc := range []struct {
		srvType  string
		authType string
		wantMsg  string
	}{
		{"fbz", "fbz", "FBZ 管理员登录已禁用，请使用本地账号登录"},
		{"jellyfin", "jellyfin", "Jellyfin 管理员登录已禁用，请使用本地账号登录"},
		{"emby", "emby", "Emby 管理员登录已禁用，请使用本地账号登录"},
	} {
		setServerType(tc.srvType)
		rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
			"username":  "fbz_admin",
			"password":  "synth-admin-pass-01",
			"auth_type": tc.authType,
		}, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"emby_auth_disabled"`) || !strings.Contains(rec.Body.String(), tc.wantMsg) {
			t.Fatalf("expected 403 %q for server_type=%s, got %d: %s", tc.wantMsg, tc.srvType, rec.Code, rec.Body.String())
		}
	}
}

func TestNonAdminFBZLoginRejectCleansUpRealHTTPClientGhostDevice(t *testing.T) {
	const (
		synthAdminKey = "synth-fbz-admin-api-key"
		synthToken    = "synth-ephemeral-user-token"
		synthUserUUID = "11111111-2222-3333-4444-555555555555"
	)

	var (
		mu             sync.Mutex
		logoutCount    int
		deletedDevices []string
	)

	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Users/AuthenticateByName":
			_ = json.NewEncoder(w).Encode(emby.AuthResult{
				User: emby.User{
					ID:     synthUserUUID,
					Name:   "regular_viewer",
					Policy: emby.UserPolicy{IsAdministrator: false},
				},
				AccessToken: synthToken,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Sessions/Logout":
			if r.Header.Get("X-Emby-Token") == synthToken {
				mu.Lock()
				logoutCount++
				mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/hosting/users/"+synthUserUUID+"/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": "dev-keep-player", "deviceId": "player-device-01", "deviceName": "Apple TV", "clientName": "SenPlayer"},
					{"id": "dev-ghost-ephemeral", "deviceId": "mediahub-go-server", "deviceName": "MediaHub-Server", "clientName": "MediaHub-Go"},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/admin/hosting/users/"+synthUserUUID+"/devices/"):
			devID := strings.TrimPrefix(r.URL.Path, "/api/admin/hosting/users/"+synthUserUUID+"/devices/")
			mu.Lock()
			deletedDevices = append(deletedDevices, devID)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fbzSrv.Close()

	realClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL: fbzSrv.URL + "/emby",
		APIKey:  synthAdminKey,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	_, r, _, _ := newTestAuthEnv(t, ServiceConfig{
		Emby:               realClient,
		ServerTypeProvider: func() string { return "fbz" },
	})

	rec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username":  "regular_viewer",
		"password":  "synth-viewer-pass",
		"auth_type": "fbz",
	}, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin FBZ login, got %d: %s", rec.Code, rec.Body.String())
	}
	if findCookie(rec.Result(), DefaultSessionCookieName) != nil {
		t.Fatal("must not issue backend cookie on 403 admin_required")
	}
	if !strings.Contains(rec.Body.String(), `"admin_required"`) || !strings.Contains(rec.Body.String(), "仅 FBZ 管理员账号可登录管理后台") {
		t.Fatalf("unexpected 403 response body: %s", rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if logoutCount != 1 {
		t.Fatalf("expected /Sessions/Logout called once, got %d", logoutCount)
	}
	if len(deletedDevices) != 1 || deletedDevices[0] != "dev-ghost-ephemeral" {
		t.Fatalf("expected only ephemeral hosting device deleted, got %v", deletedDevices)
	}
}

func TestUpdateSettingsRejectsDisableEmbyAuthWithoutLocalAdmin(t *testing.T) {
	embyMock := &mockEmbyAuth{
		users: map[string]struct {
			password string
			result   *emby.AuthResult
		}{
			"fbz_admin": {
				password: "synth-admin-pass-02",
				result: &emby.AuthResult{
					User:        emby.User{ID: "fbz-admin-lockout-1", Name: "fbz_admin", Policy: emby.UserPolicy{IsAdministrator: true}},
					AccessToken: "ephemeral-admin-lockout-tok",
				},
			},
		},
	}

	var srvMu sync.RWMutex
	activeServerType := "fbz"
	setServerType := func(v string) {
		srvMu.Lock()
		activeServerType = v
		srvMu.Unlock()
	}
	getServerType := func() string {
		srvMu.RLock()
		defer srvMu.RUnlock()
		return activeServerType
	}

	// No LocalAdminUsername configured and empty local_users table.
	svc, r, mgr, _ := newTestAuthEnv(t, ServiceConfig{
		Emby:               embyMock,
		LoginRateLimitMax:  50,
		ServerTypeProvider: getServerType,
	})
	ctx := context.Background()

	// Media-server admin logs in.
	loginRec := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username":  "fbz_admin",
		"password":  "synth-admin-pass-02",
		"auth_type": "fbz",
	}, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("fbz_admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	adminCookie := findCookie(loginRec.Result(), DefaultSessionCookieName)
	if adminCookie == nil {
		t.Fatal("missing admin session cookie")
	}

	// Subcase A: Empty local_users -> enabling disable_emby_auth must be rejected with 400 + dynamic server label.
	badEmpty := doJSONReq(t, r, http.MethodPost, "/api/auth/settings", map[string]any{
		"enable_local_auth": true,
		"disable_emby_auth": true,
	}, map[string]string{"Origin": "http://mediahub.local"}, adminCookie)
	if badEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when disabling media server auth with no local admin, got %d: %s", badEmpty.Code, badEmpty.Body.String())
	}
	if !strings.Contains(badEmpty.Body.String(), "禁用 FBZ 登录前必须至少保留一个启用的本地管理员账号") {
		t.Fatalf("expected dynamic FBZ lockout guard message, got: %s", badEmpty.Body.String())
	}

	// Verify media server admin is NOT locked out after rejected update.
	relogin1 := doJSONReq(t, r, http.MethodPost, "/api/login", map[string]string{
		"username":  "fbz_admin",
		"password":  "synth-admin-pass-02",
		"auth_type": "fbz",
	}, nil)
	if relogin1.Code != http.StatusOK {
		t.Fatalf("fbz_admin must not be locked out after rejected settings update, got %d: %s", relogin1.Code, relogin1.Body.String())
	}

	// Subcase B: Only a local sub_admin and a disabled local admin -> still rejected with 400 (and dynamic Jellyfin label).
	if _, err := svc.CreateLocalUser(ctx, "only_sub", "SubPass#2026!", "sub_admin", true); err != nil {
		t.Fatalf("CreateLocalUser sub_admin: %v", err)
	}
	disabledAdminID, err := svc.CreateLocalUser(ctx, "disabled_admin", "DisPass#2026!", "admin", true)
	if err != nil {
		t.Fatalf("CreateLocalUser disabled admin: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET is_enabled = 0 WHERE id = ?`, disabledAdminID); err != nil {
		t.Fatalf("disable local admin: %v", err)
	}
	setServerType("jellyfin")
	badSubOnly := doJSONReq(t, r, http.MethodPost, "/api/auth/settings", map[string]any{
		"enable_local_auth": true,
		"disable_emby_auth": true,
	}, map[string]string{"Origin": "http://mediahub.local"}, adminCookie)
	if badSubOnly.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when only sub_admin / disabled admin exist, got %d: %s", badSubOnly.Code, badSubOnly.Body.String())
	}
	if !strings.Contains(badSubOnly.Body.String(), "禁用 Jellyfin 登录前必须至少保留一个启用的本地管理员账号") {
		t.Fatalf("expected dynamic Jellyfin lockout guard message, got: %s", badSubOnly.Body.String())
	}

	// Subcase C: Creating an enabled local admin in DB allows enabling disable_emby_auth.
	if _, err := svc.CreateLocalUser(ctx, "real_local_admin", "AdminPass#2026!", "admin", true); err != nil {
		t.Fatalf("CreateLocalUser admin: %v", err)
	}
	okWithDBAdmin := doJSONReq(t, r, http.MethodPost, "/api/auth/settings", map[string]any{
		"enable_local_auth": true,
		"disable_emby_auth": true,
	}, map[string]string{"Origin": "http://mediahub.local"}, adminCookie)
	if okWithDBAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 after enabling DB local admin, got %d: %s", okWithDBAdmin.Code, okWithDBAdmin.Body.String())
	}

	// Subcase D: Env/config LocalAdminUsername without DB rows also allows enabling disable_emby_auth.
	_, rEnv, _, _ := newTestAuthEnv(t, ServiceConfig{
		Emby:               embyMock,
		LocalAdminUsername: "env_root_admin",
		LocalAdminPassword: "EnvRootPass#2026!",
		ServerTypeProvider: func() string { return "fbz" },
	})
	envLogin := doJSONReq(t, rEnv, http.MethodPost, "/api/login", map[string]string{
		"username":  "env_root_admin",
		"password":  "EnvRootPass#2026!",
		"auth_type": "local",
	}, nil)
	if envLogin.Code != http.StatusOK {
		t.Fatalf("env_root_admin login failed: %d", envLogin.Code)
	}
	envCookie := findCookie(envLogin.Result(), DefaultSessionCookieName)
	okWithEnvAdmin := doJSONReq(t, rEnv, http.MethodPost, "/api/auth/settings", map[string]any{
		"enable_local_auth": true,
		"disable_emby_auth": true,
	}, map[string]string{"Origin": "http://mediahub.local"}, envCookie)
	if okWithEnvAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 with configured LocalAdminUsername, got %d: %s", okWithEnvAdmin.Code, okWithEnvAdmin.Body.String())
	}
}

func TestPortalLoginTOTPCleansUpEphemeralSessionOnRejection(t *testing.T) {
	embyMock := &mockEmbyAuth{
		users: map[string]struct {
			password string
			result   *emby.AuthResult
		}{
			"portal_totp_user": {
				password: "synth-portal-totp-pass",
				result: &emby.AuthResult{
					User:        emby.User{ID: "fbz-portal-totp-1", Name: "portal_totp_user", Policy: emby.UserPolicy{IsAdministrator: false}},
					AccessToken: "synth-portal-ephemeral-tok",
				},
			},
			"malformed_user": {
				password: "synth-malformed-pass",
				result: &emby.AuthResult{
					User:        emby.User{ID: "", Name: "malformed_user"},
					AccessToken: "synth-malformed-tok",
				},
			},
		},
	}

	svc, r, _, clk := newTestAuthEnv(t, ServiceConfig{
		Emby:              embyMock,
		LoginRateLimitMax: 50,
	})
	ctx := context.Background()

	setup, err := svc.SetupTOTP(ctx, "fbz-portal-totp-1", "portal_totp_user")
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	validCode, err := GenerateTOTPCode(setup.Secret, clk.Now())
	if err != nil {
		t.Fatalf("GenerateTOTPCode: %v", err)
	}
	if err := svc.VerifyAndEnableTOTP(ctx, "fbz-portal-totp-1", validCode); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}

	// (a) Missing totp_code -> 403 totp_required, ephemeral session cleaned up (+1).
	before := embyMock.cleanedCount()
	recMissing := doJSONReq(t, r, http.MethodPost, "/api/requests/auth", map[string]string{
		"username": "portal_totp_user",
		"password": "synth-portal-totp-pass",
	}, nil)
	if recMissing.Code != http.StatusForbidden || !strings.Contains(recMissing.Body.String(), `"totp_required"`) {
		t.Fatalf("expected 403 totp_required, got %d: %s", recMissing.Code, recMissing.Body.String())
	}
	if got := embyMock.cleanedCount(); got != before+1 {
		t.Fatalf("expected cleanup count +1 on missing TOTP, got %d (before=%d)", got, before)
	}

	// (b) Invalid totp_code -> 401 invalid_totp, ephemeral session cleaned up (+1).
	before = embyMock.cleanedCount()
	recInvalid := doJSONReq(t, r, http.MethodPost, "/api/requests/auth", map[string]string{
		"username":  "portal_totp_user",
		"password":  "synth-portal-totp-pass",
		"totp_code": "000000",
	}, nil)
	if recInvalid.Code != http.StatusUnauthorized || !strings.Contains(recInvalid.Body.String(), `"invalid_totp"`) {
		t.Fatalf("expected 401 invalid_totp, got %d: %s", recInvalid.Code, recInvalid.Body.String())
	}
	if got := embyMock.cleanedCount(); got != before+1 {
		t.Fatalf("expected cleanup count +1 on invalid TOTP, got %d (before=%d)", got, before)
	}

	// (c) Valid totp_code -> 200 OK, preserves fbz_token without premature cleanup (+0).
	before = embyMock.cleanedCount()
	recOK := doJSONReq(t, r, http.MethodPost, "/api/requests/auth", map[string]string{
		"username":  "portal_totp_user",
		"password":  "synth-portal-totp-pass",
		"totp_code": validCode,
	}, nil)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid portal TOTP login, got %d: %s", recOK.Code, recOK.Body.String())
	}
	if !strings.Contains(recOK.Body.String(), `"fbz_token":"synth-portal-ephemeral-tok"`) {
		t.Fatalf("expected fbz_token preserved on successful portal login, got: %s", recOK.Body.String())
	}
	if got := embyMock.cleanedCount(); got != before {
		t.Fatalf("must not clean up fbz_token on successful portal login: got=%d want=%d", got, before)
	}

	// (d) Abnormal upstream response with empty User.ID and non-empty AccessToken cleans up ephemeral session.
	before = embyMock.cleanedCount()
	if _, _, err := svc.authenticateEmbyWithToken(ctx, "malformed_user", "synth-malformed-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for empty User.ID, got %v", err)
	}
	if got := embyMock.cleanedCount(); got != before+1 {
		t.Fatalf("expected cleanup count +1 on empty User.ID with AccessToken, got %d (before=%d)", got, before)
	}
}
