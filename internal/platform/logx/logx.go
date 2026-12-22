package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const RedactedValue = "[REDACTED]"

var (
	reBearerToken        = regexp.MustCompile(`(?i)\b(Bearer\s+)[A-Za-z0-9._~+/=-]+`)
	reBasicAuth          = regexp.MustCompile(`(?i)\b(Basic\s+)[A-Za-z0-9+/=-]+`)
	reSKSecret           = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
	reJSONQuotedSecret   = regexp.MustCompile(`(?im)(["'](?:[a-z0-9_-]*(?:token|secret|password|passwd|pwd|cookie|api[_-]?key|access[_-]?key|session(?:[_-]?(?:id|string))?|authorization|access[_-]?code|receive[_-]?code|passcode|credential))["']\s*:\s*")((?:\\[^\r\n]|[^"\\\r\n])*\\?)("|\r?\n|$)`)
	reEscapedJSONSecret  = regexp.MustCompile(`(?im)(\\"(?:[a-z0-9_-]*(?:token|secret|password|passwd|pwd|cookie|api[_-]?key|access[_-]?key|session(?:[_-]?(?:id|string))?|authorization|access[_-]?code|receive[_-]?code|passcode|credential))\\"\s*:\s*\\")((?:\\\\[^\r\n]|[^\\"\r\n])*\\?)(\\"|\r?\n|$)`)
	reSingleQuotedSecret = regexp.MustCompile(`(?im)(['"](?:[a-z0-9_-]*(?:token|secret|password|passwd|pwd|cookie|api[_-]?key|access[_-]?key|session(?:[_-]?(?:id|string))?|authorization|access[_-]?code|receive[_-]?code|passcode|credential))['"]\s*[:=]\s*')((?:\\[^\r\n]|[^'\\\r\n])*\\?)('|\r?\n|$)`)
	reCookieHeader       = regexp.MustCompile(`(?im)\b((?:set-)?cookie\s*[:=]\s*)([^\r\n]+)`)
	reAuthHeader         = regexp.MustCompile(`(?im)\b(authorization\s*[:=]\s*)([^\r\n,"'&;\]\)\}]+)`)
	reKeyValueSecret     = regexp.MustCompile(`(?i)\b([a-z0-9_-]*(?:token|api[_-]?key|password|passwd|pwd|secret|access[_-]?key|session(?:[_-]?(?:id|string))?|access[_-]?code|receive[_-]?code|passcode))(\s*[=:]\s*)([^\s&;,"'\]\)\}]+)`)
	reURLBasicAuth       = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^:@/\s]+):([^@/\s]+)@`)
)

// RedactInlineSecrets masks secret-like patterns embedded inside free-form strings or error messages
// (e.g. sk-*, Bearer/Basic tokens, multi-segment cookies, JSON-quoted credentials,
// token=..., password=..., api_key=..., and URL basic auth credentials).
func RedactInlineSecrets(s string) string {
	if s == "" {
		return s
	}
	out := reURLBasicAuth.ReplaceAllString(s, "${1}${2}:"+RedactedValue+"@")
	out = reJSONQuotedSecret.ReplaceAllString(out, "${1}"+RedactedValue+"${3}")
	out = reEscapedJSONSecret.ReplaceAllString(out, "${1}"+RedactedValue+"${3}")
	out = reSingleQuotedSecret.ReplaceAllString(out, "${1}"+RedactedValue+"${3}")
	out = reCookieHeader.ReplaceAllString(out, "${1}"+RedactedValue)
	out = reAuthHeader.ReplaceAllString(out, "${1}"+RedactedValue)
	out = reBearerToken.ReplaceAllString(out, "${1}"+RedactedValue)
	out = reBasicAuth.ReplaceAllString(out, "${1}"+RedactedValue)
	out = reSKSecret.ReplaceAllString(out, RedactedValue)
	out = reKeyValueSecret.ReplaceAllString(out, "${1}${2}"+RedactedValue)
	return out
}

// Options configures the structured logger and error-key rate limiter.
type Options struct {
	Level            string
	Format           string // "json" (default) or "text"
	Writer           io.Writer
	RateLimitWindow  time.Duration
	RateLimitBurst   int
	RateLimitMaxKeys int
	NowFunc          func() time.Time
}

// Logger wraps slog.Logger with redaction and per-error-key rate limiting.
type Logger struct {
	*slog.Logger
	limiter *ErrorRateLimiter
}

// New creates a structured Logger with automatic secret redaction and error rate limiting.
func New(opts Options) *Logger {
	w := opts.Writer
	if w == nil {
		w = os.Stdout
	}
	lvl := ParseLevel(opts.Level)
	hOpts := &slog.HandlerOptions{
		Level: lvl,
	}

	var base slog.Handler
	if strings.EqualFold(strings.TrimSpace(opts.Format), "text") {
		base = slog.NewTextHandler(w, hOpts)
	} else {
		base = slog.NewJSONHandler(w, hOpts)
	}

	redacting := NewRedactingHandler(base)
	limiter := NewErrorRateLimiter(opts.RateLimitBurst, opts.RateLimitWindow, opts.RateLimitMaxKeys, opts.NowFunc)

	return &Logger{
		Logger:  slog.New(redacting),
		limiter: limiter,
	}
}

// ParseLevel converts a string log level into slog.Level.
func ParseLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// LogRateLimited emits a log record if allowed by the per-error-key rate limiter.
// When events were suppressed in the previous window, it attaches suppressed_count.
// Returns true if the record was emitted, false if suppressed.
func (l *Logger) LogRateLimited(ctx context.Context, level slog.Level, errorKey, msg string, args ...any) bool {
	if l == nil || l.Logger == nil {
		return false
	}
	allowed, suppressed := l.limiter.Allow(errorKey)
	if !allowed {
		return false
	}
	allArgs := make([]any, 0, len(args)+4)
	allArgs = append(allArgs, "error_key", errorKey)
	if suppressed > 0 {
		allArgs = append(allArgs, "suppressed_count", suppressed)
	}
	allArgs = append(allArgs, args...)
	l.Logger.Log(ctx, level, msg, allArgs...)
	return true
}

// ErrorRateLimited is a convenience helper for rate-limited error logs (e.g. Emby PlaybackInfo 500 floods).
func (l *Logger) ErrorRateLimited(ctx context.Context, errorKey, msg string, args ...any) bool {
	return l.LogRateLimited(ctx, slog.LevelError, errorKey, msg, args...)
}

// WarnRateLimited is a convenience helper for rate-limited warning logs.
func (l *Logger) WarnRateLimited(ctx context.Context, errorKey, msg string, args ...any) bool {
	return l.LogRateLimited(ctx, slog.LevelWarn, errorKey, msg, args...)
}

// With returns a child Logger sharing the same rate limiter.
func (l *Logger) With(args ...any) *Logger {
	if l == nil {
		return nil
	}
	return &Logger{
		Logger:  l.Logger.With(args...),
		limiter: l.limiter,
	}
}

// IsSensitiveKey reports whether an attribute or config key likely holds secret material.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" || k == "error_key" {
		return false
	}
	sensitiveSubstrings := []string{
		"secret",
		"token",
		"password",
		"passwd",
		"pwd",
		"receive_code",
		"receive-code",
		"receivecode",
		"apikey",
		"api_key",
		"api-key",
		"aeskey",
		"aes_key",
		"cookie",
		"authorization",
		"credential",
		"private_key",
		"privatekey",
		"webhook_url",
		"webhook_secret",
		"webhook_token",
		"wecom_webhook",
		"session_id",
		"sessionid",
		"access_key",
		"accesskey",
		"dsn",
		"signature",
	}
	for _, sub := range sensitiveSubstrings {
		if strings.Contains(k, sub) {
			return true
		}
	}
	return strings.HasSuffix(k, "_key") || strings.HasSuffix(k, "-key")
}

// RedactingHandler wraps an slog.Handler and replaces values of sensitive keys with [REDACTED].
type RedactingHandler struct {
	next slog.Handler
}

// NewRedactingHandler wraps next with automatic secret key redaction.
func NewRedactingHandler(next slog.Handler) *RedactingHandler {
	return &RedactingHandler{next: next}
}

func (h *RedactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *RedactingHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, RedactInlineSecrets(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(sanitizeAttr(a))
		return true
	})
	return h.next.Handle(ctx, clean)
}

func (h *RedactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	sanitized := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		sanitized[i] = sanitizeAttr(a)
	}
	return &RedactingHandler{next: h.next.WithAttrs(sanitized)}
}

func (h *RedactingHandler) WithGroup(name string) slog.Handler {
	return &RedactingHandler{next: h.next.WithGroup(name)}
}

func sanitizeAttr(a slog.Attr) slog.Attr {
	if IsSensitiveKey(a.Key) {
		return slog.String(a.Key, RedactedValue)
	}
	val := a.Value.Resolve()
	switch val.Kind() {
	case slog.KindGroup:
		group := val.Group()
		cleaned := make([]slog.Attr, len(group))
		for i, ga := range group {
			cleaned[i] = sanitizeAttr(ga)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(cleaned...)}
	case slog.KindString:
		return slog.String(a.Key, RedactInlineSecrets(val.String()))
	case slog.KindAny:
		return slog.Any(a.Key, sanitizeAnyValue(val.Any()))
	default:
		return slog.Attr{Key: a.Key, Value: val}
	}
}

func sanitizeAnyValue(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case error:
		return RedactInlineSecrets(val.Error())
	case string:
		return RedactInlineSecrets(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for mk, mv := range val {
			if IsSensitiveKey(mk) {
				out[mk] = RedactedValue
				continue
			}
			out[mk] = sanitizeAnyValue(mv)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(val))
		for mk, mv := range val {
			if IsSensitiveKey(mk) {
				out[mk] = RedactedValue
				continue
			}
			out[mk] = RedactInlineSecrets(mv)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeAnyValue(item)
		}
		return out
	case []string:
		out := make([]string, len(val))
		for i, item := range val {
			out[i] = RedactInlineSecrets(item)
		}
		return out
	default:
		return v
	}
}

type rateEntry struct {
	windowStart time.Time
	count       int
	suppressed  int64
	lastSeen    time.Time
}

// ErrorRateLimiter bounds log volume per error key within a sliding/fixed window
// while keeping memory bounded via MaxKeys eviction.
type ErrorRateLimiter struct {
	mu      sync.Mutex
	burst   int
	window  time.Duration
	maxKeys int
	nowFn   func() time.Time
	entries map[string]*rateEntry
}

// NewErrorRateLimiter constructs a bounded per-key rate limiter.
func NewErrorRateLimiter(burst int, window time.Duration, maxKeys int, nowFn func() time.Time) *ErrorRateLimiter {
	if burst <= 0 {
		burst = 3
	}
	if window <= 0 {
		window = 60 * time.Second
	}
	if maxKeys <= 0 {
		maxKeys = 1024
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ErrorRateLimiter{
		burst:   burst,
		window:  window,
		maxKeys: maxKeys,
		nowFn:   nowFn,
		entries: make(map[string]*rateEntry),
	}
}

// Allow checks whether a log event with key may be emitted now.
// Returns (true, suppressedFromPrevWindow) when allowed, or (false, 0) when suppressed.
func (r *ErrorRateLimiter) Allow(key string) (bool, int64) {
	if key == "" {
		key = "_default"
	}
	now := r.nowFn()

	r.mu.Lock()
	defer r.mu.Unlock()

	e, ok := r.entries[key]
	if !ok {
		if len(r.entries) >= r.maxKeys {
			r.evictOldestLocked()
		}
		r.entries[key] = &rateEntry{
			windowStart: now,
			count:       1,
			lastSeen:    now,
		}
		return true, 0
	}

	e.lastSeen = now
	if now.Sub(e.windowStart) >= r.window {
		prevSuppressed := e.suppressed
		e.windowStart = now
		e.count = 1
		e.suppressed = 0
		return true, prevSuppressed
	}

	if e.count < r.burst {
		e.count++
		return true, 0
	}

	e.suppressed++
	return false, 0
}

// KeyCount returns the current number of tracked error keys.
func (r *ErrorRateLimiter) KeyCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

func (r *ErrorRateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, e := range r.entries {
		if first || e.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = e.lastSeen
			first = false
		}
	}
	if !first {
		delete(r.entries, oldestKey)
	}
}
