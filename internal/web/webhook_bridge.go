package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	// WebhookBridgePath is the sole HTTP path allowed by the loopback webhook bridge.
	WebhookBridgePath = "/api/v1/webhook"
	// MaxWebhookBridgeHeaderBytes enforces the 64KiB request header size cap from edge-and-bridge-spec.md.
	MaxWebhookBridgeHeaderBytes = 64 << 10
	// DefaultWebhookBridgeUpstream is the default admin upstream target.
	DefaultWebhookBridgeUpstream = "http://127.0.0.1:10307"
	// DefaultWebhookBridgeTimeout is the default upstream forwarding timeout.
	DefaultWebhookBridgeTimeout = 10 * time.Second
	// DefaultWebhookBridgeReadHeaderTimeout is the header read timeout matching edge-and-bridge-spec.md.
	DefaultWebhookBridgeReadHeaderTimeout = 10 * time.Second
)

var (
	// ErrNonLoopbackListenAddr indicates a listen address is not restricted to 127.0.0.1, ::1, or localhost.
	ErrNonLoopbackListenAddr = errors.New("webhook bridge: listen address must be loopback (127.0.0.1, ::1, or localhost)")
	// ErrInvalidWebhookBridgeConfig indicates invalid webhook bridge configuration.
	ErrInvalidWebhookBridgeConfig = errors.New("webhook bridge: invalid configuration")
)

// WebhookBridgeConfig configures the 1:1 loopback Emby webhook compatibility bridge.
type WebhookBridgeConfig struct {
	// ListenAddr is validated by ValidateLoopbackListenAddr when creating a managed HTTP server.
	ListenAddr string
	// UpstreamURL is the target MediaHub admin base URL (default http://127.0.0.1:10307).
	UpstreamURL string
	// ConfigPath is the path to config.json containing the dynamic webhook_token field.
	ConfigPath string
	// UpstreamTimeout bounds the end-to-end upstream forwarding request (default 10s).
	UpstreamTimeout time.Duration
	// MaxHeaderBytes caps incoming HTTP headers (default 64KiB).
	MaxHeaderBytes int
	// EnforceLoopbackPeer rejects non-loopback RemoteAddr peers with 403 when true.
	EnforceLoopbackPeer bool
	// HTTPClient optionally overrides the upstream HTTP client (primarily for tests).
	HTTPClient *http.Client
	// Logger receives secret-free structured accept/reject logs.
	Logger *logx.Logger
}

// ValidateLoopbackListenAddr strictly verifies that addr is a valid host:port bound only to
// 127.0.0.1, ::1, or localhost. Wildcard (0.0.0.0, ::), LAN IPs, and external hostnames are rejected.
func ValidateLoopbackListenAddr(addr string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return fmt.Errorf("%w: empty listen address", ErrNonLoopbackListenAddr)
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNonLoopbackListenAddr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("%w: invalid port %q", ErrNonLoopbackListenAddr, portStr)
	}

	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if h == "" {
		return fmt.Errorf("%w: empty host in %q", ErrNonLoopbackListenAddr, addr)
	}
	if h == "localhost" {
		return nil
	}
	ip, err := netip.ParseAddr(h)
	if err != nil {
		return fmt.Errorf("%w: host %q is not 127.0.0.1, ::1, or localhost", ErrNonLoopbackListenAddr, host)
	}
	ip = ip.Unmap()
	if ip == netip.MustParseAddr("127.0.0.1") || ip == netip.MustParseAddr("::1") {
		return nil
	}
	return fmt.Errorf("%w: host %q is forbidden", ErrNonLoopbackListenAddr, host)
}

// WebhookBridge implements the 1:1 loopback Emby webhook bridge from edge-and-bridge-spec.md Section 3.
type WebhookBridge struct {
	upstreamURL         *url.URL
	configPath          string
	upstreamTimeout     time.Duration
	maxHeaderBytes      int
	enforceLoopbackPeer bool
	client              *http.Client
	logger              *logx.Logger

	tokenMu        sync.RWMutex
	cachedToken    string
	cachedModTime  time.Time
	cachedSize     int64
	cachedLoadedAt time.Time
	hasCache       bool
}

// NewWebhookBridge validates cfg and constructs a WebhookBridge http.Handler.
func NewWebhookBridge(cfg WebhookBridgeConfig) (*WebhookBridge, error) {
	if strings.TrimSpace(cfg.ListenAddr) != "" {
		if err := ValidateLoopbackListenAddr(cfg.ListenAddr); err != nil {
			return nil, err
		}
	}

	rawUpstream := strings.TrimSpace(cfg.UpstreamURL)
	if rawUpstream == "" {
		rawUpstream = DefaultWebhookBridgeUpstream
	}
	if !strings.Contains(rawUpstream, "://") {
		rawUpstream = "http://" + rawUpstream
	}
	upstreamURL, err := url.Parse(rawUpstream)
	if err != nil || (upstreamURL.Scheme != "http" && upstreamURL.Scheme != "https") || upstreamURL.Host == "" {
		return nil, fmt.Errorf("%w: invalid upstream URL %q", ErrInvalidWebhookBridgeConfig, rawUpstream)
	}

	configPath := strings.TrimSpace(cfg.ConfigPath)
	if configPath == "" {
		return nil, fmt.Errorf("%w: config path is required", ErrInvalidWebhookBridgeConfig)
	}

	timeout := cfg.UpstreamTimeout
	if timeout <= 0 {
		timeout = DefaultWebhookBridgeTimeout
	}

	maxHeaders := cfg.MaxHeaderBytes
	if maxHeaders <= 0 {
		maxHeaders = MaxWebhookBridgeHeaderBytes
	}

	client := cfg.HTTPClient
	if client == nil {
		transport := &http.Transport{
			Proxy: nil, // Never route loopback bridge traffic through external proxies.
			DialContext: (&net.Dialer{
				Timeout: 5 * time.Second,
			}).DialContext,
			DisableKeepAlives:     true, // Enforce Connection: close to upstream per spec.
			ResponseHeaderTimeout: timeout,
			ForceAttemptHTTP2:     false,
		}
		client = &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	return &WebhookBridge{
		upstreamURL:         upstreamURL,
		configPath:          configPath,
		upstreamTimeout:     timeout,
		maxHeaderBytes:      maxHeaders,
		enforceLoopbackPeer: cfg.EnforceLoopbackPeer,
		client:              client,
		logger:              cfg.Logger,
	}, nil
}

// NewWebhookBridgeServer validates cfg.ListenAddr as strictly loopback and returns a hardened *http.Server.
func NewWebhookBridgeServer(cfg WebhookBridgeConfig) (*http.Server, *WebhookBridge, error) {
	if err := ValidateLoopbackListenAddr(cfg.ListenAddr); err != nil {
		return nil, nil, err
	}
	cfg.EnforceLoopbackPeer = true
	bridge, err := NewWebhookBridge(cfg)
	if err != nil {
		return nil, nil, err
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           bridge,
		MaxHeaderBytes:    bridge.maxHeaderBytes,
		ReadHeaderTimeout: DefaultWebhookBridgeReadHeaderTimeout,
		IdleTimeout:       15 * time.Second,
	}
	return srv, bridge, nil
}

// ServeHTTP enforces loopback peer (when enabled), 64KiB header limit, strict POST /api/v1/webhook allowlist,
// dynamic constant-time query token validation, protected/hop-by-hop header stripping, and upstream forwarding.
func (b *WebhookBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if b.enforceLoopbackPeer && !isLoopbackRemoteAddr(r.RemoteAddr) {
		b.logReject(r.Context(), "non-loopback", r)
		writeBridgeError(w, http.StatusForbidden, "Forbidden")
		return
	}

	if estimateRequestHeaderBytes(r) > b.maxHeaderBytes {
		b.logReject(r.Context(), "header-too-large", r)
		writeBridgeError(w, http.StatusRequestHeaderFieldsTooLarge, "Header too large")
		return
	}

	if r.URL.Path != WebhookBridgePath {
		b.logReject(r.Context(), "path", r)
		writeBridgeError(w, http.StatusNotFound, "Not Found")
		return
	}

	if r.Method != http.MethodPost {
		b.logReject(r.Context(), "method", r)
		w.Header().Set("Allow", http.MethodPost)
		writeBridgeError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}

	expectedToken, err := b.loadExpectedToken()
	if err != nil || expectedToken == "" {
		b.logReject(r.Context(), "config-error", r)
		writeBridgeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	providedToken, sanitizedQuery, err := extractAndStripQueryToken(r.URL.RawQuery)
	if err != nil || providedToken == "" {
		b.logReject(r.Context(), "bad-token", r)
		writeBridgeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	if subtle.ConstantTimeCompare([]byte(providedToken), []byte(expectedToken)) != 1 {
		b.logReject(r.Context(), "bad-token", r)
		writeBridgeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	// Build rewritten upstream request: strip query token, strip client-forged internal/hop-by-hop headers,
	// inject verified X-Webhook-Token, X-EP-Webhook-Auth-Mode: bridge, and Connection: close.
	targetURL := *b.upstreamURL
	targetURL.Path = WebhookBridgePath
	targetURL.RawPath = ""
	targetURL.RawQuery = sanitizedQuery

	forwardCtx, cancel := context.WithTimeout(r.Context(), b.upstreamTimeout)
	defer cancel()

	outReq, err := http.NewRequestWithContext(forwardCtx, http.MethodPost, targetURL.String(), r.Body)
	if err != nil {
		b.logReject(r.Context(), "upstream-request-error", r)
		writeBridgeError(w, http.StatusBadGateway, "Bad Gateway")
		return
	}
	outReq.ContentLength = r.ContentLength

	// Copy client headers, then strip protected and hop-by-hop headers.
	for k, vals := range r.Header {
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	// Also strip any header names listed in client's Connection header (RFC 7230 Section 6.1).
	extraStrip := []string{
		"Connection",
		"Keep-Alive",
		"Proxy-Connection",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Te",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	}
	for _, connVal := range r.Header.Values("Connection") {
		for _, field := range strings.Split(connVal, ",") {
			if trimmed := strings.TrimSpace(field); trimmed != "" {
				extraStrip = append(extraStrip, trimmed)
			}
		}
	}
	StripProtectedHeaders(outReq.Header, extraStrip...)

	// Inject trusted bridge headers.
	outReq.Header.Set("X-Webhook-Token", expectedToken)
	outReq.Header.Set("X-EP-Webhook-Auth-Mode", "bridge")
	outReq.Header.Set("Connection", "close")
	outReq.Close = true

	resp, err := b.client.Do(outReq)
	if err != nil {
		b.logReject(r.Context(), "upstream-error", r)
		writeBridgeError(w, http.StatusBadGateway, "Upstream error")
		return
	}
	defer resp.Body.Close()

	if b.logger != nil {
		b.logger.Info("webhook bridge accept",
			"path", WebhookBridgePath,
			"src", extractHostOnly(r.RemoteAddr),
			"upstream_status", resp.StatusCode,
		)
	}

	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("Connection", "close")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (b *WebhookBridge) loadExpectedToken() (string, error) {
	info, err := os.Stat(b.configPath)
	if err != nil {
		return "", err
	}

	modTime := info.ModTime()
	size := info.Size()

	b.tokenMu.RLock()
	// Use cached value only when mtime and size match AND the file wasn't modified within the
	// last 2 seconds (guards against coarse filesystem mtime granularity during rapid updates).
	if b.hasCache &&
		b.cachedModTime.Equal(modTime) &&
		b.cachedSize == size &&
		time.Since(modTime) >= 2*time.Second {
		tok := b.cachedToken
		b.tokenMu.RUnlock()
		return tok, nil
	}
	b.tokenMu.RUnlock()

	data, err := os.ReadFile(b.configPath)
	if err != nil {
		return "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", err
	}

	token := ""
	if raw, ok := doc["webhook_token"]; ok && raw != nil {
		if s, ok := raw.(string); ok {
			token = strings.TrimSpace(s)
		}
	}

	b.tokenMu.Lock()
	b.cachedToken = token
	b.cachedModTime = modTime
	b.cachedSize = size
	b.cachedLoadedAt = time.Now()
	b.hasCache = true
	b.tokenMu.Unlock()

	return token, nil
}

func (b *WebhookBridge) logReject(ctx context.Context, reason string, r *http.Request) {
	if b.logger == nil {
		return
	}
	// Never log query string, Authorization, or any token material.
	b.logger.Warn("webhook bridge reject",
		"reason", reason,
		"method", r.Method,
		"path", r.URL.Path,
		"src", extractHostOnly(r.RemoteAddr),
	)
}

// extractAndStripQueryToken extracts the first `token` query parameter value and returns a
// re-encoded query string with all `token` parameters removed.
func extractAndStripQueryToken(rawQuery string) (token string, sanitized string, err error) {
	if rawQuery == "" {
		return "", "", nil
	}
	parts := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(parts))
	foundToken := false

	for _, part := range parts {
		if part == "" {
			continue
		}
		kRaw, vRaw, hasEq := strings.Cut(part, "=")
		k, kErr := url.QueryUnescape(kRaw)
		if kErr != nil {
			return "", "", kErr
		}
		if k == "token" {
			if !foundToken {
				v := ""
				if hasEq {
					v, err = url.QueryUnescape(vRaw)
					if err != nil {
						return "", "", err
					}
				}
				token = strings.TrimSpace(v)
				foundToken = true
			}
			continue
		}
		kept = append(kept, part)
	}

	return token, strings.Join(kept, "&"), nil
}

func estimateRequestHeaderBytes(r *http.Request) int {
	total := len(r.Method) + 1 + len(r.RequestURI) + 1 + len(r.Proto) + 2
	if r.RequestURI == "" && r.URL != nil {
		total += len(r.URL.RequestURI())
	}
	if r.Host != "" {
		total += len("Host: ") + len(r.Host) + 2
	}
	for k, vals := range r.Header {
		for _, v := range vals {
			total += len(k) + 2 + len(v) + 2
		}
	}
	return total + 2
}

func copyResponseHeaders(dst, src http.Header) {
	hopByHop := map[string]struct{}{
		"Connection":          {},
		"Keep-Alive":          {},
		"Proxy-Authenticate":  {},
		"Proxy-Authorization": {},
		"Proxy-Connection":    {},
		"Te":                  {},
		"Trailer":             {},
		"Transfer-Encoding":   {},
		"Upgrade":             {},
	}
	for k, vals := range src {
		if _, skip := hopByHop[http.CanonicalHeaderKey(k)]; skip {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func writeBridgeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "error",
		"message": msg,
	})
}
