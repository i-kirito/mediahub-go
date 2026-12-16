package web

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/platform/logx"
)

func TestStranglerProxyFallbackHeadersCookiesAndCanaryRollback(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "mh_upstream", Value: "from-python", Path: "/"})
		w.Header().Set("X-Upstream-Echo-Cookie", r.Header.Get("Cookie"))
		w.Header().Set("X-Upstream-Echo-Query", r.URL.RawQuery)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("legacy:" + r.URL.Path))
	}))
	defer upstream.Close()

	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})
	policy := NewTakeoverPolicy(nil)
	sp, err := NewStranglerProxy(upstream.URL, policy, logger)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}

	goHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("go:" + r.URL.Path))
	})
	srv := httptest.NewServer(sp.Wrap(goHandler))
	defer srv.Close()

	// 1. Default: /api/ops/ping falls back to legacy upstream with cookies & query preserved.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/ops/ping?x=1", nil)
	req.Header.Set("Cookie", "session=abc123")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET fallback: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if string(body) != "legacy:/api/ops/ping" {
		t.Fatalf("expected legacy body, got %q", string(body))
	}
	if resp.Header.Get(HandlerHeader) != "legacy-proxy" {
		t.Fatalf("expected legacy-proxy header, got %q", resp.Header.Get(HandlerHeader))
	}
	if resp.Header.Get("X-Upstream-Echo-Cookie") != "session=abc123" {
		t.Fatalf("expected Cookie forwarded, got %q", resp.Header.Get("X-Upstream-Echo-Cookie"))
	}
	if resp.Header.Get("X-Upstream-Echo-Query") != "x=1" {
		t.Fatalf("expected query forwarded, got %q", resp.Header.Get("X-Upstream-Echo-Query"))
	}
	if !strings.Contains(resp.Header.Get("Set-Cookie"), "mh_upstream=from-python") {
		t.Fatalf("expected Set-Cookie preserved, got %q", resp.Header.Get("Set-Cookie"))
	}

	// 2. Dynamic canary enable: take over /api/ops in Go immediately.
	policy.SetPrefixes([]string{"/api/ops"})
	resp2, err := http.Get(srv.URL + "/api/ops/ping")
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if string(body2) != "go:/api/ops/ping" || resp2.Header.Get(HandlerHeader) != "go" {
		t.Fatalf("expected Go takeover, got header=%q body=%q", resp2.Header.Get(HandlerHeader), string(body2))
	}

	// Prefix boundary check: /api/ops2 must still fall back to legacy!
	respBoundary, err := http.Get(srv.URL + "/api/ops2/ping")
	if err != nil {
		t.Fatal(err)
	}
	bodyBoundary, _ := io.ReadAll(respBoundary.Body)
	respBoundary.Body.Close()
	if string(bodyBoundary) != "legacy:/api/ops2/ping" {
		t.Fatalf("expected boundary mismatch to fall back to legacy, got %q", string(bodyBoundary))
	}

	// 3. Instant rollback via YAML reload (empty takeover list).
	yamlPath := filepath.Join(t.TempDir(), "routes.yaml")
	if err := os.WriteFile(yamlPath, []byte("takeover_prefixes: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := policy.LoadFromFile(yamlPath); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	resp3, err := http.Get(srv.URL + "/api/ops/ping")
	if err != nil {
		t.Fatal(err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if string(body3) != "legacy:/api/ops/ping" {
		t.Fatalf("expected instant rollback to legacy, got %q", string(body3))
	}
}

func TestStranglerProxySSEStreamingFlush(t *testing.T) {
	releaseSecond := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream ResponseWriter does not implement Flusher")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: chunk-1\n\n"))
		flusher.Flush()

		<-releaseSecond
		_, _ = w.Write([]byte("data: chunk-2\n\n"))
		flusher.Flush()
	}))
	defer upstream.Close()

	sp, err := NewStranglerProxy(upstream.URL, NewTakeoverPolicy(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sp)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/events/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	lineCh := make(chan string, 1)
	go func() {
		line, _ := reader.ReadString('\n')
		lineCh <- line
	}()

	select {
	case line := <-lineCh:
		if strings.TrimSpace(line) != "data: chunk-1" {
			t.Fatalf("unexpected first SSE line: %q", line)
		}
	case <-time.After(2 * time.Second):
		close(releaseSecond)
		t.Fatal("timed out waiting for immediate SSE chunk flush (FlushInterval:-1 broken)")
	}
	close(releaseSecond)
}

func TestStranglerProxyWebSocketUpgradePassthrough(t *testing.T) {
	// Raw HTTP/1.1 101 Switching Protocols echo server to verify WebSocket tunnel passthrough.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "missing upgrade", http.StatusBadRequest)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		_, _ = rw.WriteString("echo:" + line)
		_ = rw.Flush()
	}))
	defer upstream.Close()

	sp, err := NewStranglerProxy(upstream.URL, NewTakeoverPolicy(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sp)
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	req := "GET /ws/live HTTP/1.1\r\nHost: " + addr + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.Contains(statusLine, "101 Switching Protocols") {
		t.Fatalf("expected 101 Switching Protocols, got %q", statusLine)
	}
	// Drain headers until blank line.
	for {
		h, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read upgrade headers: %v", err)
		}
		if h == "\r\n" {
			break
		}
	}

	// Send payload through upgraded tunnel and verify echo.
	if _, err := conn.Write([]byte("hello-ws\n")); err != nil {
		t.Fatal(err)
	}
	echo, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read ws echo: %v", err)
	}
	if echo != "echo:hello-ws\n" {
		t.Fatalf("expected 'echo:hello-ws\\n', got %q", echo)
	}
}

func TestStranglerProxyStripsForgedInternalTrustHeaders(t *testing.T) {
	received := make(http.Header)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, vals := range r.Header {
			received[k] = append([]string(nil), vals...)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	sp, err := NewStranglerProxy(upstream.URL, NewTakeoverPolicy(nil), nil)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}
	srv := httptest.NewServer(sp)
	defer srv.Close()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/webhook", strings.NewReader(`{"event":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	// Inject forged internal trust headers.
	req.Header.Set("X-Webhook-Token", "forged-webhook-token")
	req.Header.Set("X-EP-Webhook-Auth-Mode", "header")
	req.Header.Set("X-Real-IP", "127.0.0.1")
	req.Header.Set("X-Original-Forwarded-For", "127.0.0.1")
	req.Header.Set("X-Forwarded-User", "admin")
	req.Header.Set("X-Forwarded-Email", "admin@local")
	req.Header.Set("X-Forwarded-Groups", "superadmin")
	// Inject normal client headers that should still pass through.
	req.Header.Set("Cookie", "session_id=normal-cookie")
	req.Header.Set("Authorization", "Bearer normal-user-jwt")
	req.Header.Set("X-Client-Trace", "trace-123")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("proxy request failed: %v", err)
	}
	resp.Body.Close()

	for _, hdr := range ProtectedInternalHeaders {
		if got := received.Get(hdr); got != "" {
			t.Fatalf("expected protected header %q to be stripped before upstream, but upstream received %q", hdr, got)
		}
	}
	if received.Get("Cookie") != "session_id=normal-cookie" {
		t.Fatalf("expected normal Cookie preserved, got %q", received.Get("Cookie"))
	}
	if received.Get("Authorization") != "Bearer normal-user-jwt" {
		t.Fatalf("expected normal Authorization preserved, got %q", received.Get("Authorization"))
	}
	if received.Get("X-Client-Trace") != "trace-123" {
		t.Fatalf("expected normal custom header preserved, got %q", received.Get("X-Client-Trace"))
	}
}
