package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Principal represents the authenticated caller attached to a request context.
type Principal struct {
	UserID      string   `json:"user_id"`
	Username    string   `json:"username"`
	Role        string   `json:"role"`
	AuthSource  string   `json:"auth_source"` // "local", "emby", "api_token", "jwt"
	SessionID   string   `json:"-"`
	TokenID     int64    `json:"token_id,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

// IsAdmin reports whether the principal has administrator privileges.
func (p *Principal) IsAdmin() bool {
	if p == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(p.Role), "admin")
}

type principalContextKey struct{}

// WithPrincipal attaches an authenticated Principal to ctx.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext retrieves the authenticated Principal from ctx, if present.
func PrincipalFromContext(ctx context.Context) (*Principal, bool) {
	if ctx == nil {
		return nil, false
	}
	p, ok := ctx.Value(principalContextKey{}).(*Principal)
	return p, ok && p != nil
}

// CSRFConfig configures the CSRF protection middleware.
type CSRFConfig struct {
	SessionCookieName string
	ExemptPaths       []string
}

var defaultCSRFExemptPaths = map[string]struct{}{
	"/api/health":      {},
	"/api/v1/webhook":  {},
	"/api/status":      {},
	"/api/webhook":     {},
	"/api/bot/webhook": {},
	"/api/telegram":    {},
}

// CSRFMiddleware enforces same-host Origin/Referer validation on unsafe HTTP methods
// matching edge-and-bridge-spec.md Section 4.2:
//   - Safe methods (GET, HEAD, OPTIONS) pass through.
//   - Exact exempt webhook/health paths pass through.
//   - Stateless API-token requests without a session cookie pass through.
//   - If Origin or Referer is present, its hostname must match the request Host hostname.
//   - If both Origin and Referer are absent and the session_id cookie is present, returns 403.
func CSRFMiddleware(cfg CSRFConfig) func(http.Handler) http.Handler {
	cookieName := strings.TrimSpace(cfg.SessionCookieName)
	if cookieName == "" {
		cookieName = DefaultSessionCookieName
	}
	exempt := make(map[string]struct{}, len(defaultCSRFExemptPaths)+len(cfg.ExemptPaths))
	for k := range defaultCSRFExemptPaths {
		exempt[k] = struct{}{}
	}
	for _, p := range cfg.ExemptPaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			exempt[trimmed] = struct{}{}
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}

			if _, ok := exempt[r.URL.Path]; ok {
				next.ServeHTTP(w, r)
				return
			}

			_, cookieErr := r.Cookie(cookieName)
			hasSessionCookie := cookieErr == nil

			// Stateless API token calls without a session cookie are not vulnerable to CSRF.
			if tok, _ := ExtractBearerOrAPIKey(r); tok != "" && !hasSessionCookie {
				next.ServeHTTP(w, r)
				return
			}

			origin := strings.TrimSpace(r.Header.Get("Origin"))
			referer := strings.TrimSpace(r.Header.Get("Referer"))

			// WeChat Mini Program runtime (wx.request) injects Referer: https://servicewechat.com/...
			// When no session cookie is attached (e.g. login / guest registration), allow it safely.
			if !hasSessionCookie && origin == "" && isWeChatMiniProgramReferer(referer) {
				next.ServeHTTP(w, r)
				return
			}

			if origin == "" && referer == "" {
				if hasSessionCookie {
					writeAuthJSON(w, http.StatusForbidden, map[string]any{
						"error":   "csrf_failed",
						"message": "missing Origin/Referer header for authenticated request",
					})
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			reqHost := normalizeHostname(r.Host)
			if reqHost == "" {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "csrf_failed",
					"message": "missing Host header",
				})
				return
			}

			candidate := origin
			if candidate == "" {
				candidate = referer
			}
			parsed, err := url.Parse(candidate)
			if err != nil || parsed.Host == "" {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "csrf_failed",
					"message": "invalid Origin/Referer header",
				})
				return
			}

			if !strings.EqualFold(normalizeHostname(parsed.Host), reqHost) {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "csrf_failed",
					"message": "cross-origin request blocked",
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func isWeChatMiniProgramReferer(referer string) bool {
	if referer == "" {
		return false
	}
	parsed, err := url.Parse(referer)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") {
		return false
	}
	return strings.EqualFold(normalizeHostname(parsed.Host), "servicewechat.com")
}

func normalizeHostname(hostport string) string {
	s := strings.TrimSpace(hostport)
	if s == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	return strings.ToLower(strings.Trim(s, "[]"))
}

// LoginRateLimiter implements a thread-safe in-memory sliding-window limiter for login failures.
type LoginRateLimiter struct {
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	maxKeys     int
	nowFn       func() time.Time
	buckets     map[string][]time.Time
}

// NewLoginRateLimiter creates a sliding-window limiter (default: 10 failures per 60s).
func NewLoginRateLimiter(maxAttempts int, window time.Duration, nowFn func() time.Time) *LoginRateLimiter {
	if maxAttempts <= 0 {
		maxAttempts = 10
	}
	if window <= 0 {
		window = 60 * time.Second
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &LoginRateLimiter{
		maxAttempts: maxAttempts,
		window:      window,
		maxKeys:     4096,
		nowFn:       nowFn,
		buckets:     make(map[string][]time.Time),
	}
}

// Limit returns the configured max failure attempts per window.
func (l *LoginRateLimiter) Limit() int {
	return l.maxAttempts
}

// Allow reports whether key is currently permitted to attempt login.
func (l *LoginRateLimiter) Allow(key string) (allowed bool, retryAfter time.Duration, remaining int) {
	if l == nil {
		return true, 0, 1
	}
	k := strings.TrimSpace(key)
	if k == "" {
		k = "_unknown"
	}
	now := l.nowFn()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	ts := pruneTimestamps(l.buckets[k], cutoff)
	if len(ts) == 0 {
		delete(l.buckets, k)
		return true, 0, l.maxAttempts
	}
	l.buckets[k] = ts

	if len(ts) >= l.maxAttempts {
		retry := ts[0].Add(l.window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry, 0
	}
	return true, 0, l.maxAttempts - len(ts)
}

// RecordFailure records one failed login attempt for key inside the sliding window.
func (l *LoginRateLimiter) RecordFailure(key string) {
	if l == nil {
		return
	}
	k := strings.TrimSpace(key)
	if k == "" {
		k = "_unknown"
	}
	now := l.nowFn()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, exists := l.buckets[k]; !exists && len(l.buckets) >= l.maxKeys {
		l.evictLocked(cutoff)
	}
	ts := pruneTimestamps(l.buckets[k], cutoff)
	ts = append(ts, now)
	l.buckets[k] = ts
}

// Reset clears recorded failures for a single key (e.g. on successful login or admin unlock).
func (l *LoginRateLimiter) Reset(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.buckets, strings.TrimSpace(key))
	l.mu.Unlock()
}

// ResetAll clears all rate-limit tracking state.
func (l *LoginRateLimiter) ResetAll() {
	if l == nil {
		return
	}
	l.mu.Lock()
	clear(l.buckets)
	l.mu.Unlock()
}

func (l *LoginRateLimiter) evictLocked(cutoff time.Time) {
	for k, ts := range l.buckets {
		pruned := pruneTimestamps(ts, cutoff)
		if len(pruned) == 0 {
			delete(l.buckets, k)
		} else {
			l.buckets[k] = pruned
		}
	}
	if len(l.buckets) < l.maxKeys {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, ts := range l.buckets {
		last := ts[len(ts)-1]
		if first || last.Before(oldestTime) {
			oldestKey = k
			oldestTime = last
			first = false
		}
	}
	if !first {
		delete(l.buckets, oldestKey)
	}
}

func pruneTimestamps(ts []time.Time, cutoff time.Time) []time.Time {
	if len(ts) == 0 {
		return nil
	}
	idx := 0
	for idx < len(ts) && !ts[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return ts
	}
	if idx >= len(ts) {
		return nil
	}
	out := make([]time.Time, len(ts)-idx)
	copy(out, ts[idx:])
	return out
}

// AuthenticateRequest resolves the caller from session_id cookie, API Token (Bearer / X-API-Key), or JWT.
func (s *Service) AuthenticateRequest(r *http.Request) (*Principal, error) {
	if r == nil {
		return nil, errors.New("auth: nil request")
	}

	// 1. Try API Token or JWT in Authorization: Bearer / X-API-Key.
	if rawToken, _ := ExtractBearerOrAPIKey(r); rawToken != "" {
		if tok, err := s.VerifyAPIToken(r.Context(), rawToken); err == nil && tok != nil {
			p := s.principalForUserID(r.Context(), tok.UserID)
			p.AuthSource = "api_token"
			p.TokenID = tok.ID
			if err := s.syncLocalPrincipal(r.Context(), p); err != nil {
				return nil, err
			}
			return p, nil
		}
		if s.tokens != nil {
			if claims, err := s.tokens.Parse(rawToken); err == nil && claims != nil {
				// Reject temporary TOTP pending tokens from accessing authenticated routes.
				if claims.Role != totpPendingRole {
					p := &Principal{
						UserID:     claims.Subject,
						Username:   claims.Username,
						Role:       claims.Role,
						AuthSource: "jwt",
					}
					if err := s.syncLocalPrincipal(r.Context(), p); err != nil {
						return nil, err
					}
					return p, nil
				}
			}
		}
	}

	// 2. Try persistent session_id cookie.
	if cookie, err := r.Cookie(s.sessionCookieName()); err == nil && strings.TrimSpace(cookie.Value) != "" {
		sess, err := s.GetSession(r.Context(), cookie.Value)
		if err != nil {
			return nil, err
		}
		p := &Principal{
			UserID:      sess.Data.UserID,
			Username:    sess.Data.Username,
			Role:        sess.Data.Role,
			AuthSource:  sess.Data.AuthSource,
			SessionID:   sess.ID,
			Permissions: append([]string(nil), sess.Data.Permissions...),
		}
		// Refresh local_users-backed principals so permission edits and
		// disabling apply to existing sessions immediately.
		if err := s.syncLocalPrincipal(r.Context(), p); err != nil {
			return nil, err
		}
		return p, nil
	}

	return nil, ErrUnauthorized
}

// CSRFMiddleware returns the service-configured same-origin CSRF protection middleware.
func (s *Service) CSRFMiddleware() func(http.Handler) http.Handler {
	return CSRFMiddleware(CSRFConfig{
		SessionCookieName: s.sessionCookieName(),
		ExemptPaths:       s.cfg.CSRFExemptPaths,
	})
}

// AuthMiddleware populates Principal into the request context when valid credentials are present.
func (s *Service) AuthMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, err := s.AuthenticateRequest(r); err == nil && p != nil {
				r = r.WithContext(WithPrincipal(r.Context(), p))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAuth blocks unauthenticated requests with 401 Unauthorized.
func (s *Service) RequireAuth() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFromContext(r.Context())
			if !ok || p == nil || strings.TrimSpace(p.UserID) == "" {
				var err error
				p, err = s.AuthenticateRequest(r)
				if err != nil || p == nil || strings.TrimSpace(p.UserID) == "" {
					writeAuthJSON(w, http.StatusUnauthorized, map[string]any{
						"error":   "unauthorized",
						"message": "authentication required",
					})
					return
				}
				r = r.WithContext(WithPrincipal(r.Context(), p))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequirePermission blocks callers that are neither administrators nor holders of the given
// permission key (or the "all" wildcard). It composes on top of RequireAuth exactly like
// RequireAdmin, so unauthenticated callers still get 401 and only authenticated, unauthorized
// callers get 403. Used for resource-search surfaces that sub-admins with a scoped permission
// (e.g. "gaps") should be able to use.
func (s *Service) RequirePermission(key string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return s.RequireAuth()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := PrincipalFromContext(r.Context())
			if p == nil {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "forbidden",
					"message": "permission required: " + key,
				})
				return
			}
			if !p.IsAdmin() && strings.EqualFold(strings.TrimSpace(p.Role), "sub_admin") && strings.EqualFold(strings.TrimSpace(p.AuthSource), "local") {
				perms, ok := s.persistedSubAdminPermissions(r.Context(), p)
				if !ok {
					writeAuthJSON(w, http.StatusForbidden, map[string]any{
						"error":   "forbidden",
						"message": "账号不可用或角色已变更，请重新登录",
					})
					return
				}
				p.Permissions = append([]string(nil), perms...)
				r = r.WithContext(WithPrincipal(r.Context(), p))
			}
			if !p.IsAdmin() && !HasPermission(p.Permissions, key) {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "forbidden",
					"message": "permission required: " + key,
				})
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

// HasPermission reports whether perms grant key (or "all").
func HasPermission(perms []string, key string) bool {
	for _, x := range perms {
		if x == "all" || strings.EqualFold(strings.TrimSpace(x), key) {
			return true
		}
	}
	return false
}

// RequireAdmin blocks non-administrator requests with 403 Forbidden.
func (s *Service) RequireAdmin() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return s.RequireAuth()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := PrincipalFromContext(r.Context())
			if !p.IsAdmin() {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "forbidden",
					"message": "administrator role required",
				})
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

func extractClientIP(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return strings.Trim(h, "[]")
	}
	if host == "" {
		return "unknown"
	}
	return strings.Trim(host, "[]")
}

func writeRateLimited(w http.ResponseWriter, limit int, retryAfter time.Duration) {
	secs := int(retryAfter.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
	writeAuthJSON(w, http.StatusTooManyRequests, map[string]any{
		"error":       "rate_limited",
		"message":     "too many failed login attempts, please retry later",
		"retry_after": secs,
	})
}

func writeAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
