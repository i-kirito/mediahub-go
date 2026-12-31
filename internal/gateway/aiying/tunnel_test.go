package aiying

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

func TestTunnelHTTPAndCancellation(t *testing.T) {
	const target = "192.0.2.123:443"
	remoteClosed := make(chan struct{})
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != target || r.Header.Get("Proxy-Authorization") != "Basic dGVzdDpmaXh0dXJl" {
			t.Errorf("unexpected proxy request %s %s", r.Method, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		defer close(remoteClosed)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		_, _ = conn.Write(append([]byte{1}, buf...))
		_, _ = conn.Read(buf)
	}))
	defer proxyServer.Close()
	upstream, err := url.Parse(proxyServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	upstream.User = url.UserPassword("test", "fixture")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tunnel, err := startTunnel(ctx, upstream)
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.stop()
	local := tunnel.url
	client, err := net.Dial("tcp", local.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	req := &http.Request{Method: http.MethodConnect, Header: make(http.Header)}
	password, _ := local.User.Password()
	req.SetBasicAuth(local.User.Username(), password)
	if _, err = fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nProxy-Authorization: %s\r\n\r\n", target, req.Header.Get("Authorization")); err != nil {
		t.Fatal(err)
	}
	buffer := bufio.NewReader(client)
	resp, err := http.ReadResponse(buffer, req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("local CONNECT response %v %v", resp, err)
	}
	_, _ = io.WriteString(client, "ping")
	reply := make([]byte, 5)
	if _, err = io.ReadFull(buffer, reply); err != nil || string(reply) != "\x01ping" {
		t.Fatalf("proxy round trip %q %v", reply, err)
	}
	cancel()
	select {
	case <-remoteClosed:
	case <-time.After(time.Second):
		t.Fatal("cancellation did not close upstream stream")
	}
}

func TestHTTPProxyStalledHandshakeCancels(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	closed := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			close(closed)
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	proxy := &url.URL{Scheme: "http", Host: listener.Addr().String()}
	if conn, err := dialHTTP(ctx, &net.Dialer{}, proxy, "192.0.2.123:443"); err == nil {
		_ = conn.Close()
		t.Fatal("stalled proxy reported success")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("stalled proxy socket was left open")
	}
}

func TestTunnelConnectLimitAndAuthKey404(t *testing.T) {
	const target = "192.0.2.123:443"
	var upstreamHits atomic.Int32
	var send404 atomic.Bool
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		if send404.Load() {
			// Split the 5-byte Abridged -404 frame across two TCP writes.
			_, _ = conn.Write([]byte{0x01, 0x6c})
			time.Sleep(10 * time.Millisecond)
			_, _ = conn.Write([]byte{0xfe, 0xff, 0xff})
			return
		}
		buf := make([]byte, 4)
		_, _ = conn.Read(buf)
	}))
	defer proxyServer.Close()
	upstream, err := url.Parse(proxyServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	connectOnce := func(tunnel *tunnelState) (net.Conn, *bufio.Reader, int) {
		t.Helper()
		client, err := net.Dial("tcp", tunnel.url.Host)
		if err != nil {
			t.Fatal(err)
		}
		_ = client.SetDeadline(time.Now().Add(2 * time.Second))
		req := &http.Request{Method: http.MethodConnect, Header: make(http.Header)}
		password, _ := tunnel.url.User.Password()
		req.SetBasicAuth(tunnel.url.User.Username(), password)
		if _, err = fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nProxy-Authorization: %s\r\n\r\n", target, req.Header.Get("Authorization")); err != nil {
			t.Fatal(err)
		}
		buf := bufio.NewReader(client)
		resp, err := http.ReadResponse(buf, req)
		if err != nil {
			t.Fatal(err)
		}
		return client, buf, resp.StatusCode
	}

	// 1. Tunnel allows at most 2 CONNECTs; the 3rd must get 403 Forbidden.
	tunnel, err := startTunnel(context.Background(), upstream)
	if err != nil {
		t.Fatal(err)
	}
	c1, _, s1 := connectOnce(tunnel)
	c2, _, s2 := connectOnce(tunnel)
	c3, _, s3 := connectOnce(tunnel)
	_ = c1.Close()
	_ = c2.Close()
	_ = c3.Close()
	tunnel.stop()
	if s1 != http.StatusOK || s2 != http.StatusOK || s3 != http.StatusForbidden {
		t.Fatalf("connect statuses = %d, %d, %d (want 200, 200, 403)", s1, s2, s3)
	}

	// 2. Abridged -404 frame must NOT be forwarded, must set authInvalid + Unauthorized cause,
	// invoke preventReconnect, and reject subsequent CONNECTs with 403.
	send404.Store(true)
	tunnel2, err := startTunnel(context.Background(), upstream)
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel2.stop()
	var prevented atomic.Bool
	prevent := func() { prevented.Store(true) }
	tunnel2.preventReconnect.Store(&prevent)
	c4, buf4, s4 := connectOnce(tunnel2)
	if s4 != http.StatusOK {
		t.Fatalf("first connect status = %d", s4)
	}
	leaked, _ := io.ReadAll(buf4)
	_ = c4.Close()
	if len(leaked) != 0 {
		t.Fatalf("-404 frame was forwarded to client: %x", leaked)
	}
	select {
	case <-tunnel2.failure.Done():
	case <-time.After(time.Second):
		t.Fatal("tunnel failure context was not canceled on -404")
	}
	if !tunnel2.authInvalid.Load() || !prevented.Load() || !errors.Is(context.Cause(tunnel2.failure), resources.Unauthorized) {
		t.Fatalf("authInvalid=%v prevented=%v cause=%v", tunnel2.authInvalid.Load(), prevented.Load(), context.Cause(tunnel2.failure))
	}
	c5, _, s5 := connectOnce(tunnel2)
	_ = c5.Close()
	if s5 != http.StatusForbidden {
		t.Fatalf("post-404 connect status = %d (want 403)", s5)
	}

	// 3. End-to-end openClient against a server replying with Abridged -404 must
	// cleanly map to resources.Unauthorized without panicking.
	raw := append([]byte{2}, net.ParseIP("192.0.2.123").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	session := "1" + base64.RawURLEncoding.EncodeToString(raw)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := openClient(ctx, Config{
		AppID:   123,
		AppHash: "fixture-hash",
		Session: session,
		Proxy:   proxyServer.URL,
	}, 0)
	if client != nil {
		client.Close()
	}
	if !errors.Is(err, resources.Unauthorized) {
		t.Fatalf("openClient on -404 got err=%v (want resources.Unauthorized)", err)
	}
}

func TestTunnelWithLoggerEmitsRedactedErrKind(t *testing.T) {
	const target = "192.0.2.123:443"
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		// Immediately close upstream to trigger EOF on copyAbridged.
	}))
	defer proxyServer.Close()
	upstream, err := url.Parse(proxyServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	upstream.User = url.UserPassword("proxy-user-secret", "proxy-pass-secret")

	var logs bytes.Buffer
	tunnel, err := startTunnelWithLogger(context.Background(), upstream, logx.New(logx.Options{Writer: &logs}))
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.stop()

	client, err := net.Dial("tcp", tunnel.url.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	req := &http.Request{Method: http.MethodConnect, Header: make(http.Header)}
	password, _ := tunnel.url.User.Password()
	req.SetBasicAuth(tunnel.url.User.Username(), password)
	if _, err = fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nProxy-Authorization: %s\r\n\r\n", target, req.Header.Get("Authorization")); err != nil {
		t.Fatal(err)
	}
	buf := bufio.NewReader(client)
	resp, err := http.ReadResponse(buf, req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connect response=%v err=%v", resp, err)
	}
	select {
	case <-tunnel.failure.Done():
	case <-time.After(time.Second):
		t.Fatal("tunnel failure was not signaled on EOF")
	}
	out := logs.String()
	if !strings.Contains(out, `"err_kind":"eof"`) {
		t.Fatalf("expected err_kind=eof in tunnel log, got %s", out)
	}
	for _, secret := range []string{"proxy-user-secret", "proxy-pass-secret", upstream.Host} {
		if strings.Contains(out, secret) {
			t.Fatalf("tunnel log leaked %q: %s", secret, out)
		}
	}
}
