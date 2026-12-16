package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/platform/logx"
)

func writeBridgeConfigFile(t *testing.T, dir, token string) string {
	t.Helper()
	p := filepath.Join(dir, "config.json")
	payload, err := json.Marshal(map[string]any{
		"webhook_token": token,
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(p, payload, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return p
}

func TestValidateLoopbackListenAddr(t *testing.T) {
	valid := []string{
		"127.0.0.1:10309",
		"127.0.0.1:0",
		"[::1]:10309",
		"localhost:10309",
		"LOCALHOST:10309",
	}
	for _, addr := range valid {
		if err := ValidateLoopbackListenAddr(addr); err != nil {
			t.Fatalf("expected valid loopback addr %q, got error: %v", addr, err)
		}
	}

	invalid := []string{
		"",
		"0.0.0.0:10309",
		"[::]:10309",
		"192.168.31.213:10309",
		"10.0.0.5:10309",
		"127.0.0.2:10309",
		"example.com:10309",
		"127.0.0.1",
		"127.0.0.1:99999",
		":10309",
	}
	for _, addr := range invalid {
		if err := ValidateLoopbackListenAddr(addr); err == nil {
			t.Fatalf("expected non-loopback/invalid addr %q to be rejected", addr)
		}
	}
}

func TestWebhookBridgeForwardStripQueryAndOverwriteForgedHeaders(t *testing.T) {
	const secretToken = "super-secret-webhook-token-2026"
	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Level: "debug"})

	var gotPath string
	var gotQuery string
	var gotToken string
	var gotAuthMode string
	var gotConnection string
	var gotKeepAlive string
	var gotProxyConn string
	var gotRealIP string
	var gotBody string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotToken = r.Header.Get("X-Webhook-Token")
		gotAuthMode = r.Header.Get("X-EP-Webhook-Auth-Mode")
		gotConnection = r.Header.Get("Connection")
		gotKeepAlive = r.Header.Get("Keep-Alive")
		gotProxyConn = r.Header.Get("Proxy-Connection")
		gotRealIP = r.Header.Get("X-Real-IP")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)

		w.Header().Set("X-Upstream-Reply", "ok")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	defer upstream.Close()

	cfgPath := writeBridgeConfigFile(t, t.TempDir(), secretToken)
	bridge, err := NewWebhookBridge(WebhookBridgeConfig{
		UpstreamURL:     upstream.URL,
		ConfigPath:      cfgPath,
		UpstreamTimeout: 5 * time.Second,
		Logger:          logger,
	})
	if err != nil {
		t.Fatalf("NewWebhookBridge: %v", err)
	}

	reqBody := `{"Event":"library.new","Title":"Inception"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook?foo=bar&token="+secretToken+"&baz=1", strings.NewReader(reqBody))
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("Content-Type", "application/json")
	// Attempt to spoof internal/hop-by-hop headers.
	req.Header.Set("X-Webhook-Token", "forged-token")
	req.Header.Set("X-EP-Webhook-Auth-Mode", "forged-mode")
	req.Header.Set("X-Real-IP", "8.8.8.8")
	req.Header.Set("Keep-Alive", "timeout=60")
	req.Header.Set("Proxy-Connection", "keep-alive")

	rec := httptest.NewRecorder()
	bridge.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != WebhookBridgePath {
		t.Fatalf("expected upstream path %q, got %q", WebhookBridgePath, gotPath)
	}
	if strings.Contains(gotQuery, "token") || gotQuery != "foo=bar&baz=1" {
		t.Fatalf("expected token stripped and other query params preserved, got %q", gotQuery)
	}
	if gotToken != secretToken {
		t.Fatalf("expected trusted X-Webhook-Token to overwrite forged value, got %q", gotToken)
	}
	if gotAuthMode != "bridge" {
		t.Fatalf("expected X-EP-Webhook-Auth-Mode=bridge, got %q", gotAuthMode)
	}
	if !strings.EqualFold(gotConnection, "close") {
		t.Fatalf("expected Connection: close forwarded to upstream, got %q", gotConnection)
	}
	if gotKeepAlive != "" || gotProxyConn != "" || gotRealIP != "" {
		t.Fatalf("expected stripped hop-by-hop & protected headers, got keep-alive=%q proxy-conn=%q real-ip=%q", gotKeepAlive, gotProxyConn, gotRealIP)
	}
	if gotBody != reqBody {
		t.Fatalf("expected body %q, got %q", reqBody, gotBody)
	}
	if strings.Contains(logBuf.String(), secretToken) {
		t.Fatalf("bridge logs MUST NOT leak webhook token: %s", logBuf.String())
	}
}

func TestWebhookBridgeRejectsBadTokenWithoutLoggingToken(t *testing.T) {
	const expectedToken = "real-secret-token-xyz"
	const wrongToken = "attacker-wrong-token-999"

	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Level: "debug"})

	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	cfgPath := writeBridgeConfigFile(t, t.TempDir(), expectedToken)
	bridge, err := NewWebhookBridge(WebhookBridgeConfig{
		UpstreamURL: upstream.URL,
		ConfigPath:  cfgPath,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("NewWebhookBridge: %v", err)
	}

	// Wrong token -> 401
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token="+wrongToken, strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:43211"
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", rec.Code)
	}
	if upstreamCalled {
		t.Fatalf("upstream must not be called on bad token")
	}

	// Missing token -> 401
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:43212"
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing token, got %d", rec.Code)
	}

	logs := logBuf.String()
	if strings.Contains(logs, expectedToken) || strings.Contains(logs, wrongToken) {
		t.Fatalf("bridge logs MUST NEVER contain expected or provided tokens: %s", logs)
	}
}

func TestWebhookBridgeRejectsDisallowedMethodPathAndOversizedHeaders(t *testing.T) {
	cfgPath := writeBridgeConfigFile(t, t.TempDir(), "tok-123")
	bridge, err := NewWebhookBridge(WebhookBridgeConfig{
		UpstreamURL: "http://127.0.0.1:10307",
		ConfigPath:  cfgPath,
	})
	if err != nil {
		t.Fatalf("NewWebhookBridge: %v", err)
	}

	// Wrong path -> 404
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/other?token=tok-123", nil)
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for disallowed path, got %d", rec.Code)
	}

	// Wrong method on /api/v1/webhook -> 405
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/webhook?token=tok-123", nil)
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /api/v1/webhook, got %d", rec.Code)
	}

	// Oversized headers (>64KiB) -> 431
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token=tok-123", nil)
	req.Header.Set("X-Huge", strings.Repeat("a", MaxWebhookBridgeHeaderBytes+128))
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("expected 431 for oversized headers, got %d", rec.Code)
	}
}

func TestWebhookBridgeDynamicTokenReloadFromConfigFile(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := writeBridgeConfigFile(t, tmp, "token-v1")

	var lastReceivedToken string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastReceivedToken = r.Header.Get("X-Webhook-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	bridge, err := NewWebhookBridge(WebhookBridgeConfig{
		UpstreamURL: upstream.URL,
		ConfigPath:  cfgPath,
	})
	if err != nil {
		t.Fatalf("NewWebhookBridge: %v", err)
	}

	// Step 1: token-v1 succeeds.
	rec := httptest.NewRecorder()
	bridge.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token=token-v1", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || lastReceivedToken != "token-v1" {
		t.Fatalf("expected token-v1 200, got code=%d upstreamToken=%q", rec.Code, lastReceivedToken)
	}

	// Step 2: rotate token in config.json to token-v2 (same byte length to test coarse mtime safety).
	writeBridgeConfigFile(t, tmp, "token-v2")

	// Old token-v1 must immediately fail with 401.
	rec = httptest.NewRecorder()
	bridge.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token=token-v1", strings.NewReader(`{}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old token-v1 to be rejected after reload, got %d", rec.Code)
	}

	// New token-v2 must immediately succeed.
	rec = httptest.NewRecorder()
	bridge.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token=token-v2", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || lastReceivedToken != "token-v2" {
		t.Fatalf("expected new token-v2 200, got code=%d upstreamToken=%q", rec.Code, lastReceivedToken)
	}
}

func TestNewWebhookBridgeServerRejectsNonLoopbackAndEnforcesPeer(t *testing.T) {
	cfgPath := writeBridgeConfigFile(t, t.TempDir(), "tok-loop")

	if _, _, err := NewWebhookBridgeServer(WebhookBridgeConfig{
		ListenAddr: "0.0.0.0:10309",
		ConfigPath: cfgPath,
	}); err == nil {
		t.Fatalf("expected NewWebhookBridgeServer to reject 0.0.0.0:10309")
	}

	srv, bridge, err := NewWebhookBridgeServer(WebhookBridgeConfig{
		ListenAddr: "127.0.0.1:0",
		ConfigPath: cfgPath,
	})
	if err != nil {
		t.Fatalf("NewWebhookBridgeServer loopback failed: %v", err)
	}
	if srv.MaxHeaderBytes != MaxWebhookBridgeHeaderBytes {
		t.Fatalf("expected MaxHeaderBytes=%d, got %d", MaxWebhookBridgeHeaderBytes, srv.MaxHeaderBytes)
	}

	// Non-loopback client peer rejected with 403.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token=tok-loop", strings.NewReader(`{}`))
	req.RemoteAddr = "192.168.31.100:55555"
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback peer, got %d", rec.Code)
	}
}
