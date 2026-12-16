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
	mu    sync.Mutex
	users map[string]struct {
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
	return entry.result, nil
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

	// Emby normal user login
	recBob := doJSONReq(t, r, http.MethodPost, "/api/auth/login", map[string]string{
		"username": "bob",
		"password": "emby-password-2",
	}, nil)
	if recBob.Code != http.StatusOK {
		t.Fatalf("expected 200 for Emby user bob, got %d: %s", recBob.Code, recBob.Body.String())
	}
	bobCookie := findCookie(recBob.Result(), DefaultSessionCookieName)
	if bobCookie == nil {
		t.Fatal("missing bob session cookie")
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
