package aiying

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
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
		_, _ = conn.Write(buf)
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
	local, stop, err := startTunnel(ctx, upstream)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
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
	reply := make([]byte, 4)
	if _, err = io.ReadFull(buffer, reply); err != nil || string(reply) != "ping" {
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
