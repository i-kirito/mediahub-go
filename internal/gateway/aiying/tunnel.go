package aiying

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/proxy"
)

type dialTelegram func(context.Context, string) (net.Conn, error)

// Gogram's synchronous proxy handshake can outlive its RPC timeout. Give it
// an authenticated local tunnel whose upstream dial and streams share the
// operation context. The Telegram DC address stays intact in Gogram sessions.
func startTunnel(parent context.Context, upstream *url.URL) (*url.URL, context.CancelFunc, error) {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	var dial dialTelegram
	switch {
	case upstream == nil:
		dial = func(ctx context.Context, target string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", target)
		}
	case upstream.Scheme == "http":
		dial = func(ctx context.Context, target string) (net.Conn, error) {
			return dialHTTP(ctx, dialer, upstream, target)
		}
	default:
		socks, err := proxy.FromURL(upstream, dialer)
		if err != nil {
			return nil, nil, err
		}
		contextDialer, ok := socks.(proxy.ContextDialer)
		if !ok {
			return nil, nil, ErrProxy
		}
		dial = func(ctx context.Context, target string) (net.Conn, error) {
			return contextDialer.DialContext(ctx, "tcp", target)
		}
	}

	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, nil, err
	}
	password := base64.RawURLEncoding.EncodeToString(token[:])
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("mediahub:"+password))
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    4096,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect ||
				subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(expected)) != 1 {
				http.Error(w, "Invalid tunnel request", http.StatusForbidden)
				return
			}
			host, port, err := net.SplitHostPort(r.Host)
			ip := net.ParseIP(host)
			if err != nil || ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || port == "" {
				http.Error(w, "Invalid DC address", http.StatusForbidden)
				return
			}
			peer, err := dial(r.Context(), r.Host)
			if err != nil {
				http.Error(w, "Tunnel connection failed", http.StatusBadGateway)
				return
			}
			defer peer.Close()
			local, buffer, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer local.Close()
			stop := context.AfterFunc(ctx, func() { _ = peer.Close(); _ = local.Close() })
			defer stop()
			if _, err = local.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
				return
			}
			done := make(chan struct{})
			go func() {
				_, _ = io.Copy(peer, buffer.Reader)
				_ = peer.Close()
				close(done)
			}()
			_, _ = io.Copy(local, peer)
			_ = local.Close()
			<-done
		}),
	}
	context.AfterFunc(ctx, func() { _ = server.Close(); _ = listener.Close() })
	go func() { _ = server.Serve(listener) }()
	return &url.URL{Scheme: "http", Host: listener.Addr().String(), User: url.UserPassword("mediahub", password)}, cancel, nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

func dialHTTP(ctx context.Context, dialer *net.Dialer, upstream *url.URL, target string) (net.Conn, error) {
	conn, err := dialer.DialContext(ctx, "tcp", upstream.Host)
	if err != nil {
		return nil, err
	}
	failed := true
	defer func() {
		if failed {
			_ = conn.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok {
		deadline = minTime(deadline, d)
	}
	if err = conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	headers := ""
	if upstream.User != nil && upstream.User.Username() != "" {
		password, _ := upstream.User.Password()
		basic := base64.StdEncoding.EncodeToString([]byte(upstream.User.Username() + ":" + password))
		headers = "Proxy-Authorization: Basic " + basic + "\r\n"
	}
	if _, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, headers); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrProxy
	}
	if err = conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	failed = false
	return bufferedConn{Conn: conn, reader: reader}, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
