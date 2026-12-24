package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/re0relay"
)

func TestHDHiveRe0OAuthFlowRefreshAndProxyMasking(t *testing.T) {
	var tokenCalls, refreshCalls atomic.Int32
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "synthetic-re0-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "description": "无效的API密钥"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/public/openapi/oauth/token":
			tokenCalls.Add(1)
			if body["grant_type"] != "authorization_code" || body["code"] != "good-auth-code" || body["client_id"] != "app_test_client" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "description": "授权码无效"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"access_token":  "fresh-access-token-1",
					"refresh_token": "fresh-refresh-token-1",
					"expires_in":    3600,
				},
			})
		case "/api/public/openapi/oauth/refresh":
			refreshCalls.Add(1)
			if body["grant_type"] != "refresh_token" || body["refresh_token"] != "fresh-refresh-token-1" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "description": "refresh_token 无效"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"access_token":  "rotated-access-token-2",
					"refresh_token": "rotated-refresh-token-2",
					"expires_in":    7200,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oauthSrv.Close()

	mgr := openTestDB(t)
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("unit-test-hdhive-oauth-secret-key")),
		WithClock(func() time.Time { return now }),
	)
	svc.hdhiveOAuthHTTPClient = oauthSrv.Client()
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Save direct re0.me settings with proxy credentials; verify proxy password is masked in view and decrypted internally.
	view, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source":   "direct",
		"direct_base_url":  oauthSrv.URL,
		"direct_client_id": "app_test_client",
		"direct_api_key":   "synthetic-re0-secret",
		"direct_proxy":     "http://proxyuser:proxypass@127.0.0.1:7890",
	}, "test")
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if gotProxy, _ := view.Config["direct_proxy"].(string); strings.Contains(gotProxy, "proxypass") || !strings.Contains(gotProxy, "proxyuser:") {
		t.Fatalf("expected masked direct_proxy, got %q", gotProxy)
	}
	if gotPlain := svc.HDHiveDirectProxy(ctx); gotPlain != "http://proxyuser:proxypass@127.0.0.1:7890" {
		t.Fatalf("HDHiveDirectProxy = %q", gotPlain)
	}

	t.Setenv("EP_HDHIVE_OAUTH_CALLBACK_BASE", "https://mh.example.com")
	router := svc.Routes()

	// 1. Authorize generates standard re0.me /openapi/authorize URL with state.
	rec := doJSONReq(t, router, http.MethodGet, "/api/plugins/hdhive/oauth/authorize", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorize status=%d body=%s", rec.Code, rec.Body.String())
	}
	var authResp struct {
		Status       string `json:"status"`
		AuthorizeURL string `json:"authorize_url"`
		RedirectURI  string `json:"redirect_uri"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &authResp); err != nil {
		t.Fatalf("decode authorize resp: %v", err)
	}
	parsedAuth, err := url.Parse(authResp.AuthorizeURL)
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	if parsedAuth.Path != "/openapi/authorize" || parsedAuth.Query().Get("client_id") != "app_test_client" {
		t.Fatalf("unexpected authorize_url: %s", authResp.AuthorizeURL)
	}
	if authResp.RedirectURI != "https://mh.example.com/api/plugins/hdhive/oauth/callback" {
		t.Fatalf("unexpected redirect_uri: %s", authResp.RedirectURI)
	}
	state := parsedAuth.Query().Get("state")
	if state == "" {
		t.Fatal("missing state in authorize_url")
	}

	// 2. Callback exchanges code for tokens and saves them encrypted at rest.
	cbReq := httptest.NewRequest(http.MethodGet, "/api/plugins/hdhive/oauth/callback?code=good-auth-code&state="+url.QueryEscape(state), nil)
	cbRec := httptest.NewRecorder()
	router.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusOK || !strings.Contains(cbRec.Body.String(), "授权成功") {
		t.Fatalf("callback status=%d body=%s", cbRec.Code, cbRec.Body.String())
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected 1 token exchange call, got %d", tokenCalls.Load())
	}

	// 3. Replaying the same state must be rejected.
	replayReq := httptest.NewRequest(http.MethodGet, "/api/plugins/hdhive/oauth/callback?code=good-auth-code&state="+url.QueryEscape(state), nil)
	replayRec := httptest.NewRecorder()
	router.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("replayed state expected 400, got %d", replayRec.Code)
	}

	// Verify tokens decrypted properly.
	full := svc.HDHiveDirectFullSettings(ctx)
	if full.AccessToken != "fresh-access-token-1" || full.RefreshToken != "fresh-refresh-token-1" {
		t.Fatalf("unexpected saved tokens: access=%q refresh=%q", full.AccessToken, full.RefreshToken)
	}

	// 4. RefreshHDHiveDirectToken rotates tokens via /oauth/refresh.
	fresh, err := svc.RefreshHDHiveDirectToken(ctx)
	if err != nil {
		t.Fatalf("RefreshHDHiveDirectToken: %v", err)
	}
	if fresh != "rotated-access-token-2" || refreshCalls.Load() != 1 {
		t.Fatalf("unexpected refresh result: %q calls=%d", fresh, refreshCalls.Load())
	}
	full2 := svc.HDHiveDirectFullSettings(ctx)
	if full2.AccessToken != "rotated-access-token-2" || full2.RefreshToken != "rotated-refresh-token-2" {
		t.Fatalf("unexpected rotated tokens: access=%q refresh=%q", full2.AccessToken, full2.RefreshToken)
	}
}

func TestHDHiveDirectAuthorizeRequiresClientIDAndAPIKey(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("unit-test-hdhive-oauth-secret-key")),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "direct"}, "test"); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	rec := doJSONReq(t, svc.Routes(), http.MethodGet, "/api/plugins/hdhive/oauth/authorize", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when direct client_id missing, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHDHiveRelayOAuthAutoDiscoveryCallbackAndRefresh(t *testing.T) {
	var seenKey string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKey = r.Header.Get("X-API-Key")
		switch r.URL.Path {
		case "/api/public/openapi/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"access_token":  "relay-access-1",
					"refresh_token": "relay-refresh-1",
					"expires_in":    3600,
				},
			})
		case "/api/public/openapi/oauth/refresh":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"access_token":  "relay-access-2",
					"refresh_token": "relay-refresh-2",
					"expires_in":    7200,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	relayHandler, err := re0relay.NewServer(re0relay.Config{
		ClientID:        "app_owner_relay_cid",
		APIKey:          "owner-server-only-secret",
		UpstreamBaseURL: upstream.URL,
		SharedToken:     "shared-relay-tok",
		HTTPClient:      upstream.Client(),
	})
	if err != nil {
		t.Fatalf("re0relay.NewServer: %v", err)
	}
	relaySrv := httptest.NewTLSServer(relayHandler)
	defer relaySrv.Close()

	mgr := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("unit-test-hdhive-relay-secret-key")),
	)
	svc.hdhiveOAuthHTTPClient = relaySrv.Client()
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Only configure relay URL + optional shared token; NO client_id or X-API-Key needed on client!
	view, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source":     "direct",
		"direct_relay_url":   relaySrv.URL,
		"direct_relay_token": "shared-relay-tok",
	}, "test")
	if err != nil {
		t.Fatalf("SavePluginConfig: %v", err)
	}
	if view.Config["has_direct_relay_token"] != true || view.Config["direct_relay_token"] == "shared-relay-tok" {
		t.Fatalf("expected direct_relay_token encrypted & masked, got %+v", view.Config)
	}

	// 1. Authorize auto-discovers client_id & authorize_url_base from relay /re0/info.
	authRec := doJSONReq(t, svc.Routes(), http.MethodGet, "/api/plugins/hdhive/oauth/authorize", nil)
	if authRec.Code != http.StatusOK {
		t.Fatalf("authorize via relay failed: %d %s", authRec.Code, authRec.Body.String())
	}
	var authOut map[string]any
	_ = json.Unmarshal(authRec.Body.Bytes(), &authOut)
	parsedAuth, err := url.Parse(authOut["authorize_url"].(string))
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	if parsedAuth.Query().Get("client_id") != "app_owner_relay_cid" {
		t.Fatalf("expected auto-discovered client_id, got %q", parsedAuth.Query().Get("client_id"))
	}
	state := parsedAuth.Query().Get("state")

	// 2. Callback exchanges code through relay (relay injects X-API-Key).
	cbRec := doJSONReq(t, svc.Routes(), http.MethodGet, "/api/plugins/hdhive/oauth/callback?code=relay-code&state="+url.QueryEscape(state), nil)
	if cbRec.Code != http.StatusOK {
		t.Fatalf("callback via relay failed: %d %s", cbRec.Code, cbRec.Body.String())
	}
	if seenKey != "owner-server-only-secret" {
		t.Fatalf("expected relay to inject X-API-Key, upstream saw %q", seenKey)
	}

	// 3. Refresh via relay rotates tokens cleanly.
	fresh, err := svc.RefreshHDHiveDirectToken(ctx)
	if err != nil || fresh != "relay-access-2" {
		t.Fatalf("RefreshHDHiveDirectToken via relay: fresh=%q err=%v", fresh, err)
	}
}

func TestConsumeHDHiveOAuthStateIsSingleUseUnderConcurrency(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("unit-test-hdhive-oauth-atomic-key")),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source":   "direct",
		"direct_client_id": "cid-atomic",
		"direct_api_key":   "key-atomic",
	}, "test"); err != nil {
		t.Fatalf("SavePluginConfig: %v", err)
	}

	authRec := doJSONReq(t, svc.Routes(), http.MethodGet, "/api/plugins/hdhive/oauth/authorize", nil)
	if authRec.Code != http.StatusOK {
		t.Fatalf("authorize failed: %d %s", authRec.Code, authRec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(authRec.Body.Bytes(), &out)
	parsed, err := url.Parse(out["authorize_url"].(string))
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	state := parsed.Query().Get("state")

	const workers = 12
	var successes atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := svc.consumeHDHiveOAuthState(ctx, state); err == nil {
				successes.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := successes.Load(); got != 1 {
		t.Fatalf("expected exactly 1 concurrent OAuth state consumption to succeed, got %d", got)
	}
}
