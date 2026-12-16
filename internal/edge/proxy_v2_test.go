package edge

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"mediahub-go/internal/platform/logx"
)

func buildProxyV2Header(ver, cmd, family, transport byte, payload []byte) []byte {
	var buf bytes.Buffer
	buf.Write(proxyV2Signature[:])
	buf.WriteByte((ver << 4) | (cmd & 0x0F))
	buf.WriteByte((family << 4) | (transport & 0x0F))
	var lenBuf [2]byte
	binary.BigEndian.PutUint16(lenBuf[:], uint16(len(payload)))
	buf.Write(lenBuf[:])
	buf.Write(payload)
	return buf.Bytes()
}

func buildIPv4Payload(srcIP, dstIP string, srcPort, dstPort uint16) []byte {
	s := netip.MustParseAddr(srcIP).As4()
	d := netip.MustParseAddr(dstIP).As4()
	p := make([]byte, 12)
	copy(p[0:4], s[:])
	copy(p[4:8], d[:])
	binary.BigEndian.PutUint16(p[8:10], srcPort)
	binary.BigEndian.PutUint16(p[10:12], dstPort)
	return p
}

func buildIPv6Payload(srcIP, dstIP string, srcPort, dstPort uint16) []byte {
	s := netip.MustParseAddr(srcIP).As16()
	d := netip.MustParseAddr(dstIP).As16()
	p := make([]byte, 36)
	copy(p[0:16], s[:])
	copy(p[16:32], d[:])
	binary.BigEndian.PutUint16(p[32:34], srcPort)
	binary.BigEndian.PutUint16(p[34:36], dstPort)
	return p
}

func startEchoUpstream(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				data, _ := io.ReadAll(conn)
				_, _ = conn.Write(append([]byte("UPSTREAM:"), data...))
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func startTestEdgeServer(t *testing.T, upstream string, trusted []string, headerTimeout time.Duration) *Server {
	t.Helper()
	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})
	srv, err := NewServer(Config{
		ListenAddr:    "127.0.0.1:0",
		UpstreamAddr:  upstream,
		TrustedCIDRs:  trusted,
		HeaderTimeout: headerTimeout,
		DialTimeout:   2 * time.Second,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	errCh := make(chan error, 1)
	if err := srv.Start(errCh); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv
}

func TestEdgeNewServerRejectsEmptyOrInvalidTrusted(t *testing.T) {
	if _, err := NewServer(Config{
		ListenAddr:   "127.0.0.1:0",
		UpstreamAddr: "127.0.0.1:10308",
		TrustedCIDRs: nil,
	}); !errors.Is(err, ErrEmptyTrustedCIDRs) {
		t.Fatalf("expected ErrEmptyTrustedCIDRs, got %v", err)
	}

	if _, err := NewServer(Config{
		ListenAddr:   "127.0.0.1:0",
		UpstreamAddr: "127.0.0.1:10308",
		TrustedCIDRs: []string{"bad-cidr/999"},
	}); err == nil {
		t.Fatal("expected error for malformed CIDR")
	}
}

func TestEdgeProxyV2ValidForwardIPv4AndMappedIPv6AndIPv6(t *testing.T) {
	upstream, stopUpstream := startEchoUpstream(t)
	defer stopUpstream()

	srv := startTestEdgeServer(t, upstream, []string{"127.0.0.1/32", "::1/128"}, 2*time.Second)

	cases := []struct {
		name   string
		header []byte
		body   string
	}{
		{
			name:   "ipv4-trusted",
			header: buildProxyV2Header(2, 1, 1, 1, buildIPv4Payload("127.0.0.1", "127.0.0.2", 50000, 19298)),
			body:   "GET /request HTTP/1.1\r\nHost: demo\r\n\r\n",
		},
		{
			name:   "ipv4-mapped-ipv6-normalized",
			header: buildProxyV2Header(2, 1, 2, 1, buildIPv6Payload("::ffff:127.0.0.1", "::1", 50001, 19298)),
			body:   "HELLO-MAPPED-V6",
		},
		{
			name:   "ipv6-trusted",
			header: buildProxyV2Header(2, 1, 2, 1, buildIPv6Payload("::1", "::1", 50002, 19298)),
			body:   "HELLO-PURE-V6",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", srv.Addr(), 2*time.Second)
			if err != nil {
				t.Fatalf("dial edge: %v", err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

			if _, err := conn.Write(tc.header); err != nil {
				t.Fatalf("write header: %v", err)
			}
			if _, err := conn.Write([]byte(tc.body)); err != nil {
				t.Fatalf("write body: %v", err)
			}
			if tcpConn, ok := conn.(*net.TCPConn); ok {
				_ = tcpConn.CloseWrite()
			}

			got, err := io.ReadAll(conn)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			want := "UPSTREAM:" + tc.body
			if string(got) != want {
				t.Fatalf("expected stripped clean passthrough %q, got %q", want, string(got))
			}
		})
	}
}

func TestEdgeProxyV2RejectsInvalidHeadersAndUntrustedCIDR(t *testing.T) {
	upstream, stopUpstream := startEchoUpstream(t)
	defer stopUpstream()

	srv := startTestEdgeServer(t, upstream, []string{"127.0.0.1/32"}, 2*time.Second)

	badSignature := append([]byte("GET / HTTP/1.1\r\n"), []byte("Host: evil\r\n\r\n")...)
	localCmd := buildProxyV2Header(2, 0, 1, 1, buildIPv4Payload("127.0.0.1", "127.0.0.2", 50000, 19298))
	badVersion := buildProxyV2Header(1, 1, 1, 1, buildIPv4Payload("127.0.0.1", "127.0.0.2", 50000, 19298))
	oversize := buildProxyV2Header(2, 1, 1, 1, make([]byte, MaxProxyV2PayloadBytes+1))
	untrustedIP := buildProxyV2Header(2, 1, 1, 1, buildIPv4Payload("203.0.113.9", "127.0.0.2", 50000, 19298))
	untrustedMappedV6 := buildProxyV2Header(2, 1, 2, 1, buildIPv6Payload("::ffff:203.0.113.9", "::1", 50000, 19298))

	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "bad-signature", raw: badSignature},
		{name: "local-command-rejected", raw: localCmd},
		{name: "bad-version-rejected", raw: badVersion},
		{name: "payload-gt-512-rejected", raw: oversize},
		{name: "untrusted-ipv4-rejected", raw: untrustedIP},
		{name: "untrusted-mapped-v6-rejected", raw: untrustedMappedV6},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", srv.Addr(), 2*time.Second)
			if err != nil {
				t.Fatalf("dial edge: %v", err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

			_, _ = conn.Write(tc.raw)
			_, _ = conn.Write([]byte("SHOULD-NOT-PASS"))

			got, err := io.ReadAll(conn)
			if err != nil && !errors.Is(err, net.ErrClosed) {
				// Connection reset by peer is also acceptable when server closes immediately.
				if len(got) > 0 {
					t.Fatalf("expected 0 bytes before close, got %q", string(got))
				}
				return
			}
			if len(got) != 0 {
				t.Fatalf("expected rejected connection to return 0 bytes, got %q", string(got))
			}
		})
	}
}

func TestEdgeProxyV2RejectsHeaderTimeout(t *testing.T) {
	upstream, stopUpstream := startEchoUpstream(t)
	defer stopUpstream()

	srv := startTestEdgeServer(t, upstream, []string{"127.0.0.1/32"}, 120*time.Millisecond)

	conn, err := net.DialTimeout("tcp", srv.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	// Send incomplete header (only 6 bytes) and stall past 120ms header timeout.
	if _, err := conn.Write(proxyV2Signature[:6]); err != nil {
		t.Fatalf("write partial header: %v", err)
	}

	start := time.Now()
	got, _ := io.ReadAll(conn)
	elapsed := time.Since(start)
	if len(got) != 0 {
		t.Fatalf("expected 0 bytes on header timeout, got %q", string(got))
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("expected server to close stalled connection shortly after 120ms timeout, took %v", elapsed)
	}
}
