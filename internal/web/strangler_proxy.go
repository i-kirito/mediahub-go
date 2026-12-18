package web

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"sort"
	"strings"

	"mediahub-go/internal/gateway/wecom"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/logx"
)

// HandlerHeader identifies whether Go or the legacy Python upstream served the response.
const HandlerHeader = "X-MediaHub-Handler"

// ProtectedInternalHeaders lists internal trust/auth/forwarding headers that untrusted
// clients must never be able to spoof through StranglerProxy or webhook-bridge.
var ProtectedInternalHeaders = []string{
	"X-Webhook-Token",
	"X-EP-Webhook-Auth-Mode",
	"X-Real-IP",
	"X-Original-Forwarded-For",
	"X-Forwarded-User",
	"X-Forwarded-Email",
	"X-Forwarded-Groups",
	"X-Forwarded-Port",
	"X-Forwarded-Prefix",
	"X-Forwarded-Server",
}

// StripProtectedHeaders deletes all protected internal trust headers (plus any optional extra
// headers) from h so client-forged values never reach upstream services.
// Reusable by Stage 1 webhook-bridge before injecting verified internal headers.
func StripProtectedHeaders(h http.Header, extra ...string) {
	if h == nil {
		return
	}
	for _, name := range ProtectedInternalHeaders {
		h.Del(name)
	}
	for _, name := range extra {
		if strings.TrimSpace(name) != "" {
			h.Del(name)
		}
	}
}

var builtinGoPrefixes = []string{
	"/healthz",
	"/readyz",
	"/api/go",
}

// TakeoverPolicy controls which URL path prefixes are handled natively by Go
// and which fall back to the legacy upstream via StranglerProxy.
// It is concurrency-safe and supports live updates for 5-second canary rollout and rollback.
type TakeoverPolicy struct {
	mu       sync.RWMutex
	prefixes []string
}

// NewTakeoverPolicy initializes a TakeoverPolicy with the given dynamic prefixes.
func NewTakeoverPolicy(prefixes []string) *TakeoverPolicy {
	p := &TakeoverPolicy{}
	p.SetPrefixes(prefixes)
	return p
}

// SetPrefixes replaces the active Go-handled route prefixes atomically.
func (p *TakeoverPolicy) SetPrefixes(prefixes []string) {
	cleaned := cleanPrefixes(prefixes)
	p.mu.Lock()
	p.prefixes = cleaned
	p.mu.Unlock()
}

// Prefixes returns a copy of currently active dynamic takeover prefixes.
func (p *TakeoverPolicy) Prefixes() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, len(p.prefixes))
	copy(out, p.prefixes)
	return out
}

// BuiltinPrefixes returns the always-on Go system route prefixes.
func BuiltinPrefixes() []string {
	out := make([]string, len(builtinGoPrefixes))
	copy(out, builtinGoPrefixes)
	return out
}

// IsBuiltinPath reports whether reqPath belongs to Go's always-on builtin prefixes
// and whether it is the exact WeCom callback path. These never go to the legacy upstream.
func IsBuiltinPath(reqPath string) bool {
	if reqPath == wecom.CallbackPath {
		return true
	}
	if reqPath == "" {
		reqPath = "/"
	}
	for _, bp := range builtinGoPrefixes {
		if matchPrefix(reqPath, bp) {
			return true
		}
	}
	return false
}

// ShouldHandleInGo reports whether reqPath should be routed to Go instead of the legacy proxy.
func (p *TakeoverPolicy) ShouldHandleInGo(reqPath string) bool {
	if reqPath == "" {
		reqPath = "/"
	}
	if IsBuiltinPath(reqPath) {
		return true
	}
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, pref := range p.prefixes {
		if matchPrefix(reqPath, pref) {
			return true
		}
	}
	return false
}

// LoadFromFile reloads takeover prefixes from a YAML (.yaml/.yml) or JSON (.json) file.
func (p *TakeoverPolicy) LoadFromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	prefixes, err := parseTakeoverPrefixes(path, data)
	if err != nil {
		return err
	}
	p.SetPrefixes(prefixes)
	return nil
}

func cleanPrefixes(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if !strings.HasPrefix(s, "/") {
			s = "/" + s
		}
		if len(s) > 1 {
			s = strings.TrimRight(s, "/")
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func matchPrefix(reqPath, prefix string) bool {
	if prefix == "/" {
		return true
	}
	trimmed := strings.TrimRight(prefix, "/")
	if reqPath == trimmed {
		return true
	}
	return strings.HasPrefix(reqPath, trimmed+"/")
}

// StranglerProxy transparently proxies unmigrated routes to the legacy MediaHub upstream,
// preserving cookies/headers, supporting SSE (FlushInterval: -1), and WebSocket upgrades.
type StranglerProxy struct {
	upstream *url.URL
	proxy    *httputil.ReverseProxy
	policy   *TakeoverPolicy
	logger   *logx.Logger
}

// NewStranglerProxy constructs a StranglerProxy targeting upstreamURL.
func NewStranglerProxy(upstreamURL string, policy *TakeoverPolicy, logger *logx.Logger) (*StranglerProxy, error) {
	if strings.TrimSpace(upstreamURL) == "" {
		return nil, errors.New("strangler proxy: upstream URL is required")
	}
	u, err := url.Parse(upstreamURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("strangler proxy: invalid upstream URL %q", upstreamURL)
	}
	if policy == nil {
		policy = NewTakeoverPolicy(nil)
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// Keep HTTP/1.1 for local upstream so WebSocket upgrades and SSE streaming behave predictably.
		ForceAttemptHTTP2: false,
	}

	sp := &StranglerProxy{
		upstream: u,
		policy:   policy,
		logger:   logger,
	}

	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1, // Zero-buffering flush for SSE (text/event-stream) and streaming responses.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			// Strip all client-forged internal trust & proxy forwarding headers before forwarding.
			StripProtectedHeaders(pr.Out.Header)
			// Keep pr.Out.Host pinned to the trusted upstream host (from pr.SetURL) so untrusted
			// client Host headers cannot spoof legacy upstream host checks; SetXForwarded() sets
			// canonical X-Forwarded-Host / X-Forwarded-For / X-Forwarded-Proto safely.
			pr.SetXForwarded()
			// Explicitly preserve incoming Cookie and Authorization headers.
			if cookie := pr.In.Header.Get("Cookie"); cookie != "" {
				pr.Out.Header.Set("Cookie", cookie)
			}
			if auth := pr.In.Header.Get("Authorization"); auth != "" {
				pr.Out.Header.Set("Authorization", auth)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set(HandlerHeader, "legacy-proxy")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if logger != nil {
				logger.ErrorRateLimited(r.Context(), "strangler:upstream_error:"+r.URL.Path,
					"legacy upstream proxy error",
					"method", r.Method,
					"path", r.URL.Path,
					"upstream", u.Host,
					"error", err.Error(),
				)
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set(HandlerHeader, "legacy-proxy")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"legacy upstream unavailable","code":"upstream_bad_gateway"}`))
		},
	}

	sp.proxy = rp
	return sp, nil
}

// Policy returns the active dynamic TakeoverPolicy.
func (s *StranglerProxy) Policy() *TakeoverPolicy {
	return s.policy
}

// Upstream returns the configured upstream target string.
func (s *StranglerProxy) Upstream() string {
	return s.upstream.String()
}

// ServeHTTP proxies a request directly to the legacy upstream.
func (s *StranglerProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.proxy.ServeHTTP(w, r)
}

// Wrap returns an http.Handler that dispatches matching takeover routes to goHandler
// and falls back all other requests transparently to the legacy upstream.
// When goHandler implements chi.Routes, non-builtin routes whose (method, path) are not
// registered in Go transparently fall back to the legacy upstream instead of returning a Go 404.
func (s *StranglerProxy) Wrap(goHandler http.Handler) http.Handler {
	chiRoutes, hasChiRoutes := goHandler.(chi.Routes)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if IsBuiltinPath(r.URL.Path) {
			w.Header().Set(HandlerHeader, "go")
			goHandler.ServeHTTP(w, r)
			return
		}
		if s.policy.ShouldHandleInGo(r.URL.Path) {
			if hasChiRoutes {
				rctx := chi.NewRouteContext()
				if !chiRoutes.Match(rctx, r.Method, r.URL.Path) {
					s.proxy.ServeHTTP(w, r)
					return
				}
			}
			w.Header().Set(HandlerHeader, "go")
			goHandler.ServeHTTP(w, r)
			return
		}
		s.proxy.ServeHTTP(w, r)
	})
}
