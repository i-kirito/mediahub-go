package edge

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	// MaxProxyV2PayloadBytes enforces the strict 512-byte upper bound on PROXY v2 extra payload.
	MaxProxyV2PayloadBytes = 512
	// DefaultHeaderTimeout is the default deadline for reading the full PROXY Protocol v2 header.
	DefaultHeaderTimeout = 5 * time.Second
	// DefaultUpstreamDialTimeout is the default TCP dial timeout to MH_EDGE_UPSTREAM.
	DefaultUpstreamDialTimeout = 5 * time.Second
	// PumpBufferSize is the 64KiB copy buffer size for bidirectional TCP passthrough.
	PumpBufferSize = 64 * 1024
)

var proxyV2Signature = [12]byte{'\r', '\n', '\r', '\n', 0x00, '\r', '\n', 'Q', 'U', 'I', 'T', '\n'}

var (
	ErrEmptyTrustedCIDRs   = errors.New("edge: trusted CIDR list must not be empty")
	ErrBadSignature        = errors.New("edge: invalid PROXY protocol v2 signature")
	ErrBadVersion          = errors.New("edge: unsupported PROXY protocol version")
	ErrUnsupportedCommand  = errors.New("edge: only PROXY(1) command is permitted (LOCAL rejected)")
	ErrPayloadTooLarge     = errors.New("edge: PROXY v2 payload length exceeds 512 bytes")
	ErrMissingProxyHeader  = errors.New("edge: unsupported or truncated PROXY v2 address family")
	ErrUntrustedSource     = errors.New("edge: source IP not in trusted CIDR allowlist")
)

// Config configures the raw TCP PROXY Protocol v2 Edge Guard server.
type Config struct {
	ListenAddr    string
	UpstreamAddr  string
	TrustedCIDRs  []string
	HeaderTimeout time.Duration
	DialTimeout   time.Duration
	Logger        *logx.Logger
}

// Server is a raw TCP PROXY Protocol v2 guard that verifies the client source IP
// against TrustedCIDRs, strips the v2 binary header, and transparently pumps raw TCP
// traffic to UpstreamAddr.
type Server struct {
	cfg     Config
	trusted []netip.Prefix
	logger  *logx.Logger

	mu       sync.Mutex
	listener net.Listener
	addr     string
	closed   bool
	conns    map[net.Conn]struct{}
	wg       sync.WaitGroup
}

// ParseTrustedCIDRs parses comma-separated IP addresses or CIDRs into normalized netip.Prefix entries.
// IPv4-mapped IPv6 entries are normalized to pure IPv4 prefixes.
func ParseTrustedCIDRs(entries []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(entries))
	for _, raw := range entries {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q: %w", s, err)
			}
			// Normalize IPv4-mapped IPv6 CIDR (e.g. ::ffff:127.0.0.1/128) to IPv4 prefix.
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("invalid IP %q: %w", s, err)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	if len(out) == 0 {
		return nil, ErrEmptyTrustedCIDRs
	}
	return out, nil
}

// NewServer constructs and validates a raw TCP PROXY v2 Edge Server.
func NewServer(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		return nil, errors.New("edge: listen address is required")
	}
	if strings.TrimSpace(cfg.UpstreamAddr) == "" {
		return nil, errors.New("edge: upstream address is required")
	}
	trusted, err := ParseTrustedCIDRs(cfg.TrustedCIDRs)
	if err != nil {
		return nil, err
	}
	if cfg.HeaderTimeout <= 0 {
		cfg.HeaderTimeout = DefaultHeaderTimeout
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DefaultUpstreamDialTimeout
	}
	return &Server{
		cfg:     cfg,
		trusted: trusted,
		logger:  cfg.Logger,
		addr:    cfg.ListenAddr,
		conns:   make(map[net.Conn]struct{}),
	}, nil
}

// Addr returns the bound TCP address after Start succeeds.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Start binds the TCP socket synchronously and begins accepting connections in a goroutine.
func (s *Server) Start(errCh chan<- error) error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("edge listen %s: %w", s.cfg.ListenAddr, err)
	}
	s.mu.Lock()
	s.listener = ln
	s.addr = ln.Addr().String()
	s.closed = false
	s.mu.Unlock()

	if s.logger != nil {
		s.logger.Info("edge proxy-v2 listener started",
			"addr", s.addr,
			"upstream", s.cfg.UpstreamAddr,
			"header_timeout", s.cfg.HeaderTimeout.String(),
		)
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.acceptLoop(ln, errCh)
	}()
	return nil
}

// Shutdown stops accepting new connections and waits for active connections to drain until ctx expires.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	ln := s.listener
	s.mu.Unlock()

	var closeErr error
	if ln != nil {
		closeErr = ln.Close()
		if errors.Is(closeErr, net.ErrClosed) {
			closeErr = nil
		}
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return closeErr
	case <-ctx.Done():
		s.forceCloseConns()
		<-done
		return errors.Join(closeErr, ctx.Err())
	}
}

func (s *Server) acceptLoop(ln net.Listener, errCh chan<- error) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case errCh <- fmt.Errorf("edge accept failed: %w", err):
			default:
			}
			return
		}
		if !s.trackConn(conn) {
			_ = conn.Close()
			continue
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer s.untrackConn(c)
			s.handleConn(c)
		}(conn)
	}
}

func (s *Server) trackConn(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *Server) untrackConn(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	_ = c.Close()
}

func (s *Server) forceCloseConns() {
	s.mu.Lock()
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (s *Server) handleConn(client net.Conn) {
	srcIP, reason, err := ReadAndVerifyProxyV2Header(client, s.cfg.HeaderTimeout, s.trusted)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(context.Background(), "edge:reject:"+reason, "edge reject",
				"reason", reason,
				"src", srcIPString(srcIP),
				"peer", client.RemoteAddr().String(),
				"error", err.Error(),
			)
		}
		return
	}

	upstream, err := net.DialTimeout("tcp", s.cfg.UpstreamAddr, s.cfg.DialTimeout)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(context.Background(), "edge:reject:upstream-error", "edge reject",
				"reason", "upstream-error",
				"src", srcIP.String(),
				"upstream", s.cfg.UpstreamAddr,
				"error", err.Error(),
			)
		}
		return
	}
	if !s.trackConn(upstream) {
		_ = upstream.Close()
		return
	}
	defer s.untrackConn(upstream)

	if s.logger != nil {
		s.logger.Info("edge accept", "src", srcIP.String(), "upstream", s.cfg.UpstreamAddr)
	}

	pumpBidirectional(client, upstream)
}

// ReadAndVerifyProxyV2Header reads the binary PROXY Protocol v2 header from conn within timeout,
// normalizes IPv4-mapped IPv6 addresses to pure IPv4, and verifies membership in trusted CIDRs.
// On success, the read deadline on conn is cleared and the remaining stream starts at the clean payload.
func ReadAndVerifyProxyV2Header(conn net.Conn, timeout time.Duration, trusted []netip.Prefix) (netip.Addr, string, error) {
	if timeout <= 0 {
		timeout = DefaultHeaderTimeout
	}
	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return netip.Addr{}, "deadline-error", err
	}
	defer func() {
		_ = conn.SetReadDeadline(time.Time{})
	}()

	var head [16]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return netip.Addr{}, "header-timeout", err
		}
		return netip.Addr{}, "missing-proxy-header", err
	}

	if !bytes.Equal(head[0:12], proxyV2Signature[:]) {
		return netip.Addr{}, "bad-signature", ErrBadSignature
	}

	ver := head[12] >> 4
	if ver != 2 {
		return netip.Addr{}, "bad-version", fmt.Errorf("%w: got %d", ErrBadVersion, ver)
	}

	cmd := head[12] & 0x0F
	if cmd != 1 {
		return netip.Addr{}, "unsupported-command", fmt.Errorf("%w: got %d", ErrUnsupportedCommand, cmd)
	}

	length := int(binary.BigEndian.Uint16(head[14:16]))
	if length > MaxProxyV2PayloadBytes {
		return netip.Addr{}, "payload-too-large", fmt.Errorf("%w: got %d", ErrPayloadTooLarge, length)
	}

	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(conn, payload); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return netip.Addr{}, "header-timeout", err
			}
			return netip.Addr{}, "truncated-payload", err
		}
	}

	family := head[13] >> 4
	var srcIP netip.Addr
	switch family {
	case 1: // AF_INET
		if len(payload) < 12 {
			return netip.Addr{}, "missing-proxy-header", fmt.Errorf("%w: AF_INET payload %d < 12", ErrMissingProxyHeader, len(payload))
		}
		var b4 [4]byte
		copy(b4[:], payload[0:4])
		srcIP = netip.AddrFrom4(b4)
	case 2: // AF_INET6
		if len(payload) < 36 {
			return netip.Addr{}, "missing-proxy-header", fmt.Errorf("%w: AF_INET6 payload %d < 36", ErrMissingProxyHeader, len(payload))
		}
		var b16 [16]byte
		copy(b16[:], payload[0:16])
		// Normalize IPv4-mapped IPv6 (e.g. ::ffff:127.0.0.1) to pure IPv4.
		srcIP = netip.AddrFrom16(b16).Unmap()
	default:
		return netip.Addr{}, "missing-proxy-header", fmt.Errorf("%w: family %d", ErrMissingProxyHeader, family)
	}

	if !isTrusted(srcIP, trusted) {
		return srcIP, "untrusted-source", fmt.Errorf("%w: %s", ErrUntrustedSource, srcIP.String())
	}
	return srcIP, "", nil
}

func isTrusted(ip netip.Addr, trusted []netip.Prefix) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	for _, p := range trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func srcIPString(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	return ip.String()
}

type closeWriter interface {
	CloseWrite() error
}

func pumpBidirectional(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)

	copySide := func(dst, src net.Conn) {
		defer wg.Done()
		buf := make([]byte, PumpBufferSize)
		_, _ = io.CopyBuffer(dst, src, buf)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}

	go copySide(b, a)
	go copySide(a, b)
	wg.Wait()
}
