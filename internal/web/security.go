package web

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	stdpath "path"
	"regexp"
	"strconv"
	"strings"
)

const (
	portalBlockedHTML = `<h1>404 Not Found</h1><p>非法越界，后台管理界面已被物理阻断。</p>`

	DefaultBackupUploadMaxBytes int64 = 512 << 20 // 512 MiB
	DefaultUploadMaxBytes       int64 = 16 << 20  // 16 MiB
	DefaultWebhookMaxBytes      int64 = 16 << 20  // 16 MiB
	DefaultWriteMaxBytes        int64 = 8 << 20   // 8 MiB
	DefaultReadMaxBytes         int64 = 1 << 20   // 1 MiB
)

// PortalAllowlistExactPaths defines exact paths (no subpaths permitted) allowed on the 10308
// user portal port.
var PortalAllowlistExactPaths = []string{
	"/api/requests/auth",
	"/api/requests/check",
	"/api/requests/logout",
	"/api/requests/search",
}

// PortalAllowlistPrefixes defines the base path prefixes allowed on the 10308 user portal port
// (invite registration, WeChat MiniProgram APIs, WeCom callback, and shared public assets).
var PortalAllowlistPrefixes = []string{
	"/static",
	"/favicon.ico",
	"/invite",
	"/api/register",
	"/api/auth/settings",
	"/api/auth/avatar/",
	"/api/user/",
	"/api/proxy/",
	"/api/stats/",
	"/api/points/",
	"/api/calendar/weekly",
	"/api/wallpaper",
	"/api/pwa/",
	"/api/announcements",
	"/api/ping",
	"/api/v1/wecom/callback",
}

var portalLibraryImageRe = regexp.MustCompile(`^/api/library/image/[A-Za-z0-9_-]{1,128}$`)

// IsPortalAllowed checks whether (method, reqPath) is permitted on the 10308 User Portal listener.
// Admin/health/diagnostic paths (/health, /ready, /healthz, /readyz, /api/go/status, etc.) and any
// path traversal attempts (.., \) are strictly rejected.
func IsPortalAllowed(method, reqPath string) bool {
	if reqPath == "" || strings.Contains(reqPath, "\\") {
		return false
	}
	for _, seg := range strings.Split(reqPath, "/") {
		if seg == ".." {
			return false
		}
	}
	cleaned := stdpath.Clean(reqPath)
	if !strings.HasPrefix(cleaned, "/") {
		return false
	}
	if cleaned == "/sw.js" && (method == http.MethodGet || method == http.MethodHead) {
		return true
	}
	if portalLibraryImageRe.MatchString(cleaned) {
		return true
	}
	for _, exact := range PortalAllowlistExactPaths {
		if cleaned == exact {
			return true
		}
	}
	for _, pref := range PortalAllowlistPrefixes {
		if strings.HasSuffix(pref, "/") {
			if strings.HasPrefix(cleaned, pref) {
				return true
			}
			continue
		}
		if cleaned == pref || strings.HasPrefix(cleaned, pref+"/") {
			return true
		}
	}
	return false
}

// PortalAllowlistMiddleware enforces the 10308 User Portal physical isolation firewall.
// Root "/" is rewritten to "/invite/<code>" when query param code is present; bare "/" and
// unlisted paths return HTTP 404 HTML.
func PortalAllowlistMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			if path == "" || path == "/" {
				code := strings.TrimSpace(r.URL.Query().Get("code"))
				if code != "" {
					r2 := r.Clone(r.Context())
					u := *r.URL
					u.Path = "/invite/" + url.PathEscape(code)
					r2.URL = &u
					next.ServeHTTP(w, r2)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(portalBlockedHTML))
				return
			}

			if !IsPortalAllowed(r.Method, path) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(portalBlockedHTML))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// BodyLimitConfig configures the 5-tier pre-parse request body limit middleware.
type BodyLimitConfig struct {
	BackupUploadMaxBytes int64
	UploadMaxBytes       int64
	WebhookMaxBytes      int64
	WriteMaxBytes        int64
	ReadMaxBytes         int64
}

// DefaultBodyLimitConfig returns the 5-tier default body limits from edge-and-bridge-spec.md Section 4.2.
func DefaultBodyLimitConfig() BodyLimitConfig {
	return BodyLimitConfig{
		BackupUploadMaxBytes: DefaultBackupUploadMaxBytes,
		UploadMaxBytes:       DefaultUploadMaxBytes,
		WebhookMaxBytes:      DefaultWebhookMaxBytes,
		WriteMaxBytes:        DefaultWriteMaxBytes,
		ReadMaxBytes:         DefaultReadMaxBytes,
	}
}

// TierLimitForRequest returns the tier name and byte limit applicable to req.
func (c BodyLimitConfig) TierLimitForRequest(req *http.Request) (string, int64) {
	cfg := c.withDefaults()
	p := req.URL.Path
	switch {
	case p == "/api/plugins/user_backup/upload" || p == "/api/db/restore":
		return "backup-upload", cfg.BackupUploadMaxBytes
	case strings.Contains(p, "/avatar") || strings.Contains(p, "/upload") || strings.Contains(p, "/icon") ||
		strings.HasPrefix(p, "/api/plugins/cover_studio/assets") || strings.HasPrefix(p, "/api/plugins/cover_studio/fonts"):
		return "upload", cfg.UploadMaxBytes
	case p == "/api/v1/webhook" || strings.HasPrefix(p, "/api/bot/"):
		return "webhook", cfg.WebhookMaxBytes
	case req.Method == http.MethodPost || req.Method == http.MethodPut || req.Method == http.MethodPatch:
		return "default-write", cfg.WriteMaxBytes
	default:
		return "read", cfg.ReadMaxBytes
	}
}

func (c BodyLimitConfig) withDefaults() BodyLimitConfig {
	d := DefaultBodyLimitConfig()
	if c.BackupUploadMaxBytes > 0 {
		d.BackupUploadMaxBytes = c.BackupUploadMaxBytes
	}
	if c.UploadMaxBytes > 0 {
		d.UploadMaxBytes = c.UploadMaxBytes
	}
	if c.WebhookMaxBytes > 0 {
		d.WebhookMaxBytes = c.WebhookMaxBytes
	}
	if c.WriteMaxBytes > 0 {
		d.WriteMaxBytes = c.WriteMaxBytes
	}
	if c.ReadMaxBytes > 0 {
		d.ReadMaxBytes = c.ReadMaxBytes
	}
	return d
}

// RequestBodyLimitMiddleware enforces 5-tier pre-parse Content-Length validation and streaming body caps.
func RequestBodyLimitMiddleware(cfg BodyLimitConfig) func(http.Handler) http.Handler {
	resolved := cfg.withDefaults()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tier, limit := resolved.TierLimitForRequest(r)

			if rawCL := strings.TrimSpace(r.Header.Get("Content-Length")); rawCL != "" {
				parsed, err := strconv.ParseInt(rawCL, 10, 64)
				if err != nil || parsed < 0 {
					writeJSON(w, http.StatusBadRequest, map[string]any{
						"error":   "invalid_content_length",
						"message": "malformed Content-Length header",
					})
					return
				}
				if parsed > limit {
					writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
						"error":       "payload_too_large",
						"tier":        tier,
						"limit_bytes": limit,
					})
					return
				}
			} else if r.ContentLength > limit {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
					"error":       "payload_too_large",
					"tier":        tier,
					"limit_bytes": limit,
				})
				return
			}

			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// BoolPtr returns a pointer to b for optional boolean configuration fields.
func BoolPtr(b bool) *bool { return &b }

// HttpsEnforcementConfig configures the HTTPS enforcement middleware.
type HttpsEnforcementConfig struct {
	Enabled  bool
	PulseURL string
	// TrustedProxyMode enables trusting X-Forwarded-Proto: https from loopback reverse proxies
	// (such as Nginx/FRP -> Edge -> 10308 Portal). When false, X-Forwarded-Proto is never trusted.
	TrustedProxyMode bool
	// TrustLoopbackAsLocal controls whether plain HTTP requests arriving from loopback RemoteAddr
	// (127.0.0.0/8, ::1) without TLS or trusted HTTPS headers are treated as local.
	// When nil, defaults to true when TrustedProxyMode is false (direct admin 10307),
	// and false when TrustedProxyMode is true (Edge-forwarded 10308 portal).
	TrustLoopbackAsLocal *bool
}

func (c HttpsEnforcementConfig) trustLoopbackAsLocal() bool {
	if c.TrustLoopbackAsLocal != nil {
		return *c.TrustLoopbackAsLocal
	}
	return !c.TrustedProxyMode
}

var authExactPaths = map[string]struct{}{
	"/api/login":            {},
	"/api/register":         {},
	"/api/requests/auth":    {},
	"/api/community/login":  {},
	"/api/auth/login":       {},
	"/api/auth/register":    {},
	"/api/auth/totp/verify": {},
}

var authPathSubstrings = []string{"/login", "/register", "/auth", "/password", "/token"}

// HttpsEnforcementMiddleware enforces HTTPS redirection / rejection on non-LAN plain HTTP access
// while attaching HSTS headers to secure/local responses, matching edge-and-bridge-spec.md Section 4.2.
func HttpsEnforcementMiddleware(cfg HttpsEnforcementConfig) func(http.Handler) http.Handler {
	pulseBase := strings.TrimRight(strings.TrimSpace(cfg.PulseURL), "/")

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secureOrLocal := isSecureOrLocalRequest(r, cfg)
			if secureOrLocal {
				hw := &hstsResponseWriter{ResponseWriter: w}
				next.ServeHTTP(hw, r)
				return
			}

			if !cfg.Enabled {
				next.ServeHTTP(w, r)
				return
			}

			if isWriteMethod(r.Method) && isAuthSensitivePath(r.URL.Path) {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error":   "https_required",
					"message": "authentication endpoints require HTTPS",
				})
				return
			}

			if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
				(!strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")) {
				if pulseBase == "" {
					writeJSON(w, http.StatusForbidden, map[string]any{
						"error":   "https_required",
						"message": "HTTPS is required and no public pulse_url is configured",
					})
					return
				}
				target := pulseBase + r.URL.Path
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusPermanentRedirect)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// isSecureOrLocalRequest determines whether r arrived over TLS, via a trusted local reverse proxy
// carrying X-Forwarded-Proto: https, or from a genuine local/LAN TCP peer.
// It NEVER trusts the client-controlled Host header to bypass HTTPS enforcement.
func isSecureOrLocalRequest(r *http.Request, cfg HttpsEnforcementConfig) bool {
	if r.TLS != nil {
		return true
	}

	fromEdge127002 := false
	if localAddr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && localAddr != nil {
		if extractHostOnly(localAddr.String()) == "127.0.0.2" {
			fromEdge127002 = true
		}
	}

	fromLoopback := isLoopbackRemoteAddr(r.RemoteAddr)

	// Only trust X-Forwarded-Proto: https when TrustedProxyMode is explicitly enabled
	// AND the TCP connection arrived from loopback or the FRP edge socket.
	if cfg.TrustedProxyMode && (fromLoopback || fromEdge127002) &&
		strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}

	// Traffic arriving on the FRP Edge listener (127.0.0.2) represents external internet clients
	// and must never be treated as local without TLS or a trusted HTTPS marker.
	if fromEdge127002 {
		return false
	}

	if fromLoopback {
		return cfg.trustLoopbackAsLocal()
	}

	// Direct LAN peers (RFC1918 private or link-local RemoteAddr) are local.
	// Client-supplied r.Host is intentionally ignored here so external clients cannot spoof localhost/LAN.
	return isPrivateOrLinkLocalRemoteAddr(r.RemoteAddr)
}

// hstsResponseWriter ensures Strict-Transport-Security is set once on write without
// colliding with upstream HSTS headers copied by httputil.ReverseProxy.
type hstsResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (h *hstsResponseWriter) ensureHSTS() {
	if h.wroteHeader {
		return
	}
	h.wroteHeader = true
	if h.Header().Get("Strict-Transport-Security") == "" {
		h.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
}

func (h *hstsResponseWriter) WriteHeader(code int) {
	h.ensureHSTS()
	h.ResponseWriter.WriteHeader(code)
}

func (h *hstsResponseWriter) Write(b []byte) (int, error) {
	h.ensureHSTS()
	return h.ResponseWriter.Write(b)
}

func (h *hstsResponseWriter) Unwrap() http.ResponseWriter {
	return h.ResponseWriter
}

func isWriteMethod(m string) bool {
	switch m {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isAuthSensitivePath(p string) bool {
	lp := strings.ToLower(p)
	if _, ok := authExactPaths[lp]; ok {
		return true
	}
	for _, sub := range authPathSubstrings {
		if strings.Contains(lp, sub) {
			return true
		}
	}
	return false
}

func extractHostOnly(hostport string) string {
	s := strings.TrimSpace(hostport)
	if s == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(s, "[]")
}

// isPrivateOrLinkLocalRemoteAddr strictly verifies that r.RemoteAddr is a private RFC1918 or link-local IP.
func isPrivateOrLinkLocalRemoteAddr(remoteAddr string) bool {
	host := extractHostOnly(remoteAddr)
	if host == "" {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// isLoopbackRemoteAddr strictly verifies that r.RemoteAddr belongs to 127.0.0.0/8 or ::1.
func isLoopbackRemoteAddr(remoteAddr string) bool {
	host := extractHostOnly(remoteAddr)
	if host == "" {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}
