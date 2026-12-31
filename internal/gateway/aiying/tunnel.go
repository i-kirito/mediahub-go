package aiying

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

type dialTelegram func(context.Context, string) (net.Conn, error)

// Gogram's synchronous proxy handshake can outlive its RPC timeout. Give it
// an authenticated local tunnel whose upstream dial and streams share the
// operation context. The Telegram DC address stays intact in Gogram sessions.
type tunnelState struct {
	url              *url.URL
	stop             context.CancelFunc
	failure          context.Context
	fail             context.CancelCauseFunc
	authInvalid      atomic.Bool
	preventReconnect atomic.Pointer[func()]
}

func (t *tunnelState) report(err error) {
	if errors.Is(err, resources.Unauthorized) {
		t.authInvalid.Store(true)
	}
	if prevent := t.preventReconnect.Load(); prevent != nil {
		(*prevent)()
	}
	t.fail(err)
}

func startTunnel(parent context.Context, upstream *url.URL) (*tunnelState, error) {
	return startTunnelWithLogger(parent, upstream, nil)
}

func classifyTunnelError(err error) string {
	switch {
	case errors.Is(err, resources.Unauthorized):
		return "unauthorized_404"
	case err == nil, errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	default:
		return "read_error"
	}
}

func startTunnelWithLogger(parent context.Context, upstream *url.URL, logger *logx.Logger) (*tunnelState, error) {
	dialer := &net.Dialer{Timeout: 15 * time.Second}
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
			return nil, err
		}
		contextDialer, ok := socks.(proxy.ContextDialer)
		if !ok {
			return nil, ErrProxy
		}
		dial = func(ctx context.Context, target string) (net.Conn, error) {
			return contextDialer.DialContext(ctx, "tcp", target)
		}
	}

	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	password := base64.RawURLEncoding.EncodeToString(token[:])
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	failure, fail := context.WithCancelCause(ctx)
	state := &tunnelState{stop: cancel, failure: failure, fail: fail,
		url: &url.URL{Scheme: "http", Host: listener.Addr().String(), User: url.UserPassword("mediahub", password)}}
	var accepted atomic.Int32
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
			if accepted.Add(1) > 2 || state.authInvalid.Load() {
				http.Error(w, "Tunnel connection limit reached", http.StatusForbidden)
				return
			}
			dialCtx, cancelDial := context.WithTimeout(r.Context(), 15*time.Second)
			peer, err := dial(dialCtx, r.Host)
			cancelDial()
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
			err = copyAbridged(local, peer)
			if ctx.Err() == nil {
				if logger != nil {
					logger.WarnContext(ctx, "Aiying tunnel stream closed", "err_kind", classifyTunnelError(err))
				}
				if !errors.Is(err, resources.Unauthorized) {
					err = resources.Failed
				}
				state.report(err)
			}
			_ = local.Close()
			_ = peer.Close()
			<-done
		}),
	}
	context.AfterFunc(ctx, func() { _ = server.Close(); _ = listener.Close() })
	go func() { _ = server.Serve(listener) }()
	return state, nil
}

// Inspect each Abridged frame before forwarding its header. Reads may split
// the length byte and the four-byte transport error across TCP packets.
func copyAbridged(dst io.Writer, src io.Reader) error {
	var header [4]byte
	var code [4]byte
	for {
		if _, err := io.ReadFull(src, header[:1]); err != nil {
			return err
		}
		n := 1
		words := uint32(header[0])
		if words == 0x7f {
			if _, err := io.ReadFull(src, header[1:]); err != nil {
				return err
			}
			n = 4
			words = binary.LittleEndian.Uint32(header[:]) >> 8
		}
		if words == 1 {
			if _, err := io.ReadFull(src, code[:]); err != nil {
				return err
			}
			if int32(binary.LittleEndian.Uint32(code[:])) == -404 {
				return resources.Unauthorized
			}
			if _, err := dst.Write(header[:n]); err != nil {
				return err
			}
			if _, err := dst.Write(code[:]); err != nil {
				return err
			}
			continue
		}
		if _, err := dst.Write(header[:n]); err != nil {
			return err
		}
		if _, err := io.CopyN(dst, src, int64(words)*4); err != nil {
			return err
		}
	}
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
	deadline := time.Now().Add(15 * time.Second)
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
