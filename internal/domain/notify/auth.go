package notify

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	// DefaultWebhookMaxSkew is the ±300s HMAC-SHA256 replay window from edge-and-bridge-spec.md Section 4.2.
	DefaultWebhookMaxSkew = 300 * time.Second
	// DefaultWebhookMaxBodyBytes caps body buffering during HMAC signature verification (16 MiB).
	DefaultWebhookMaxBodyBytes int64 = 16 << 20
	maxReplayCacheEntries            = 4096
)

// WebhookAuthConfig configures WebhookAuthMiddleware for POST /api/v1/webhook.
type WebhookAuthConfig struct {
	// Token is a static expected webhook_token (used when TokenProvider is nil).
	Token string
	// TokenProvider dynamically resolves the current expected webhook_token (e.g. from config.json).
	TokenProvider func() string
	// AllowQueryToken enables Mode 3 (query ?token=) for loopback-to-loopback requests.
	// Mirrors EP_WEBHOOK_ALLOW_QUERY_TOKEN.
	AllowQueryToken bool
	// MaxTimestampSkew sets the allowed ±skew for HMAC-SHA256 timestamps (default 300s).
	MaxTimestampSkew time.Duration
	// MaxBodyBytes bounds body reads for signature verification (default 16 MiB).
	MaxBodyBytes int64
	// NowFunc overrides the clock for deterministic unit tests.
	NowFunc func() time.Time
	// Logger receives secret-free warning logs on auth rejection.
	Logger *logx.Logger
}

// ComputeWebhookSignature computes hex(HMAC-SHA256(token, "{timestamp}.{sha256_hex(body)}")),
// matching edge-and-bridge-spec.md Section 4.2.
func ComputeWebhookSignature(token, timestamp string, body []byte) string {
	bodySum := sha256.Sum256(body)
	payload := fmt.Sprintf("%s.%s", strings.TrimSpace(timestamp), hex.EncodeToString(bodySum[:]))
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

type replayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
}

func newReplayCache() *replayCache {
	return &replayCache{entries: make(map[string]time.Time)}
}

// checkAndMark returns false if key was already seen and has not expired.
func (c *replayCache) checkAndMark(key string, now time.Time, ttl time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Prune expired entries opportunistically.
	if len(c.entries) >= maxReplayCacheEntries {
		for k, exp := range c.entries {
			if !now.Before(exp) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxReplayCacheEntries {
			// Drop oldest entry to keep memory strictly bounded.
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, exp := range c.entries {
				if first || exp.Before(oldestExp) {
					oldestKey = k
					oldestExp = exp
					first = false
				}
			}
			if !first {
				delete(c.entries, oldestKey)
			}
		}
	}

	if exp, exists := c.entries[key]; exists && now.Before(exp) {
		return false
	}
	c.entries[key] = now.Add(ttl)
	return true
}

// WebhookAuthMiddleware authenticates incoming webhook requests using the 3 modes defined in
// edge-and-bridge-spec.md Section 4.2:
//  1. Header X-Webhook-Token constant-time comparison (mode=header)
//  2. HMAC-SHA256 X-Webhook-Signature + X-Webhook-Timestamp within ±300s + replay protection (mode=signature)
//  3. Loopback query ?token= when AllowQueryToken is true and both client and server are loopback (mode=query)
func WebhookAuthMiddleware(cfg WebhookAuthConfig) func(http.Handler) http.Handler {
	maxSkew := cfg.MaxTimestampSkew
	if maxSkew <= 0 {
		maxSkew = DefaultWebhookMaxSkew
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultWebhookMaxBodyBytes
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	replays := newReplayCache()

	resolveToken := func() string {
		if cfg.TokenProvider != nil {
			return strings.TrimSpace(cfg.TokenProvider())
		}
		return strings.TrimSpace(cfg.Token)
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			expected := resolveToken()
			if expected == "" {
				writeNotifyJSON(w, http.StatusServiceUnavailable, map[string]any{
					"status":  "error",
					"message": "webhook token not configured",
				})
				return
			}

			// Mode 1: Header X-Webhook-Token
			if hdrToken := strings.TrimSpace(r.Header.Get("X-Webhook-Token")); hdrToken != "" {
				if subtle.ConstantTimeCompare([]byte(hdrToken), []byte(expected)) == 1 {
					r.Header.Set("X-Webhook-Token", expected)
					if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-EP-Webhook-Auth-Mode")), "bridge") {
						r.Header.Set("X-EP-Webhook-Auth-Mode", "header")
					}
					next.ServeHTTP(w, r)
					return
				}
				logAuthReject(cfg.Logger, r, "bad-header-token")
				writeAuthForbidden(w)
				return
			}

			// Mode 2: HMAC-SHA256 X-Webhook-Signature + X-Webhook-Timestamp (±300s)
			rawSig := strings.TrimSpace(r.Header.Get("X-Webhook-Signature"))
			rawTS := strings.TrimSpace(r.Header.Get("X-Webhook-Timestamp"))
			if rawSig != "" || rawTS != "" {
				if rawSig == "" || rawTS == "" {
					logAuthReject(cfg.Logger, r, "incomplete-signature-headers")
					writeAuthForbidden(w)
					return
				}
				ts, err := parseWebhookTimestamp(rawTS)
				if err != nil {
					logAuthReject(cfg.Logger, r, "invalid-timestamp")
					writeAuthForbidden(w)
					return
				}
				now := nowFn().UTC()
				skew := math.Abs(now.Sub(ts).Seconds())
				if skew > maxSkew.Seconds() {
					logAuthReject(cfg.Logger, r, "timestamp-out-of-window")
					writeAuthForbidden(w)
					return
				}

				bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
				if err != nil || int64(len(bodyBytes)) > maxBody {
					logAuthReject(cfg.Logger, r, "body-read-failed")
					writeAuthForbidden(w)
					return
				}
				// Restore body for downstream webhook parser.
				r.Body = io.NopCloser(bytes.NewReader(bodyBytes))

				providedSig := strings.ToLower(strings.TrimPrefix(rawSig, "sha256="))
				expectedSig := ComputeWebhookSignature(expected, rawTS, bodyBytes)
				if subtle.ConstantTimeCompare([]byte(providedSig), []byte(expectedSig)) != 1 {
					logAuthReject(cfg.Logger, r, "bad-signature")
					writeAuthForbidden(w)
					return
				}

				replayKey := rawTS + ":" + providedSig
				if !replays.checkAndMark(replayKey, now, maxSkew*2) {
					logAuthReject(cfg.Logger, r, "signature-replay")
					writeAuthForbidden(w)
					return
				}

				r.Header.Set("X-Webhook-Token", expected)
				r.Header.Set("X-EP-Webhook-Auth-Mode", "signature")
				next.ServeHTTP(w, r)
				return
			}

			// Mode 3: Loopback query ?token=
			if cfg.AllowQueryToken && isLoopbackRequestPair(r) {
				queryToken, strippedQuery := extractAndRemoveQueryToken(r.URL.RawQuery)
				if queryToken != "" && subtle.ConstantTimeCompare([]byte(queryToken), []byte(expected)) == 1 {
					u := *r.URL
					u.RawQuery = strippedQuery
					r2 := r.Clone(r.Context())
					r2.URL = &u
					r2.Header.Set("X-Webhook-Token", expected)
					r2.Header.Set("X-EP-Webhook-Auth-Mode", "query")
					next.ServeHTTP(w, r2)
					return
				}
			}

			logAuthReject(cfg.Logger, r, "invalid-token")
			writeAuthForbidden(w)
		})
	}
}

func parseWebhookTimestamp(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
		// Support milliseconds if accidentally sent as 13-digit epoch.
		if secs > 1e12 {
			return time.UnixMilli(secs).UTC(), nil
		}
		return time.Unix(secs, 0).UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid timestamp")
}

func isLoopbackRequestPair(r *http.Request) bool {
	if !isLoopbackAddrString(r.RemoteAddr) {
		return false
	}
	if localAddr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && localAddr != nil {
		return isLoopbackAddrString(localAddr.String())
	}
	return true
}

func isLoopbackAddrString(addr string) bool {
	s := strings.TrimSpace(addr)
	if s == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.Trim(s, "[]")
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip == netip.MustParseAddr("127.0.0.1") || ip == netip.MustParseAddr("::1")
}

func extractAndRemoveQueryToken(rawQuery string) (token, stripped string) {
	if rawQuery == "" {
		return "", ""
	}
	parts := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(parts))
	found := false
	for _, part := range parts {
		if part == "" {
			continue
		}
		kRaw, vRaw, hasEq := strings.Cut(part, "=")
		k, err := url.QueryUnescape(kRaw)
		if err != nil {
			kept = append(kept, part)
			continue
		}
		if k == "token" {
			if !found && hasEq {
				if v, vErr := url.QueryUnescape(vRaw); vErr == nil {
					token = strings.TrimSpace(v)
				}
				found = true
			}
			continue
		}
		kept = append(kept, part)
	}
	return token, strings.Join(kept, "&")
}

func logAuthReject(logger *logx.Logger, r *http.Request, reason string) {
	if logger == nil {
		return
	}
	logger.Warn("webhook auth rejected",
		"reason", reason,
		"path", r.URL.Path,
		"remote", r.RemoteAddr,
	)
}

func writeAuthForbidden(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	writeNotifyJSON(w, http.StatusForbidden, map[string]any{
		"status":  "error",
		"message": "Invalid Token",
	})
}

func writeNotifyJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
