package re0relay

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultUpstreamBaseURL = "https://re0.me"
	defaultTimeout         = 20 * time.Second
	defaultRateLimitRPM    = 120
	maxOAuthBodyBytes      = 64 << 10
	maxAPIBodyBytes        = 2 << 20
	maxUpstreamRespBytes   = 4 << 20
)

// Config defines runtime configuration for the lightweight RE0 OpenAPI relay server.
// All sensitive values (APIKey, SharedToken) must be supplied at runtime via environment variables.
type Config struct {
	ClientID        string
	APIKey          string
	UpstreamBaseURL string
	PublicBaseURL   string
	SharedToken     string
	ProxyURL        string
	RateLimitRPM    int
	TrustProxy      bool
	Timeout         time.Duration
	HTTPClient      *http.Client
	Now             func() time.Time
}

// Server is an HTTP handler that relays RE0 OpenAPI OAuth & API requests while
// keeping the developer's X-API-Key strictly on the server side.
type Server struct {
	cfg        Config
	upstream   string
	publicBase string
	client     *http.Client
	limiter    *ipRateLimiter
	mux        *http.ServeMux
}

// NewServer validates cfg and constructs a ready-to-serve relay HTTP handler.
func NewServer(cfg Config) (*Server, error) {
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.SharedToken = strings.TrimSpace(cfg.SharedToken)
	cfg.ProxyURL = strings.TrimSpace(cfg.ProxyURL)
	if cfg.ClientID == "" {
		return nil, errors.New("re0relay: RE0_CLIENT_ID is required")
	}
	if cfg.APIKey == "" {
		return nil, errors.New("re0relay: RE0_API_KEY is required")
	}

	upstream := strings.TrimRight(strings.TrimSpace(cfg.UpstreamBaseURL), "/")
	if upstream == "" {
		upstream = defaultUpstreamBaseURL
	}
	u, err := url.Parse(upstream)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("re0relay: invalid RE0_UPSTREAM_BASE_URL")
	}

	publicBase := strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	if publicBase != "" {
		pu, err := url.Parse(publicBase)
		if err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Hostname() == "" || pu.User != nil || pu.RawQuery != "" || pu.Fragment != "" {
			return nil, errors.New("re0relay: invalid RE0_RELAY_PUBLIC_URL")
		}
	}

	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient, err = buildHTTPClient(cfg.ProxyURL, cfg.Timeout)
		if err != nil {
			return nil, err
		}
	}

	var limiter *ipRateLimiter
	if cfg.RateLimitRPM > 0 {
		limiter = newIPRateLimiter(cfg.RateLimitRPM, cfg.Now)
	}

	s := &Server{
		cfg:        cfg,
		upstream:   upstream,
		publicBase: publicBase,
		client:     httpClient,
		limiter:    limiter,
		mux:        http.NewServeMux(),
	}
	s.mux.HandleFunc("/health", s.handleHealth)
	s.mux.HandleFunc("/re0/info", s.handleInfo)
	s.mux.HandleFunc("/re0/oauth/token", s.handleOAuthToken)
	s.mux.HandleFunc("/re0/oauth/refresh", s.handleOAuthRefresh)
	s.mux.HandleFunc("/re0/api/", s.handleAPIProxy)
	return s, nil
}

func buildHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyURL != "" {
		pu, err := url.Parse(proxyURL)
		if err != nil || pu.Hostname() == "" {
			return nil, errors.New("re0relay: invalid RE0_UPSTREAM_PROXY")
		}
		switch strings.ToLower(pu.Scheme) {
		case "http", "https", "socks5":
		case "socks5h":
			pu.Scheme = "socks5"
		default:
			return nil, errors.New("re0relay: proxy scheme must be http, https, socks5, or socks5h")
		}
		tr.Proxy = http.ProxyURL(pu)
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// ServeHTTP dispatches incoming requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "METHOD_NOT_ALLOWED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"service":       "mediahub-re0-relay",
		"client_id":     s.cfg.ClientID,
		"upstream":      s.upstream,
		"auth_required": s.cfg.SharedToken != "",
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "METHOD_NOT_ALLOWED"})
		return
	}
	if !s.checkSharedToken(w, r) || !s.checkRateLimit(w, r) {
		return
	}
	base := s.resolvePublicBase(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"client_id":          s.cfg.ClientID,
		"authorize_url_base": s.upstream + "/openapi/authorize",
		"oauth_base":         base + "/re0/oauth",
		"api_base":           base + "/re0/api",
	})
}

func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	s.handleOAuth(w, r, "/token", "authorization_code", "code")
}

func (s *Server) handleOAuthRefresh(w http.ResponseWriter, r *http.Request) {
	s.handleOAuth(w, r, "/refresh", "refresh_token", "refresh_token")
}

func (s *Server) handleOAuth(w http.ResponseWriter, r *http.Request, endpoint, defaultGrant, requiredField string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "METHOD_NOT_ALLOWED"})
		return
	}
	if !s.checkSharedToken(w, r) || !s.checkRateLimit(w, r) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxOAuthBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "INVALID_BODY", "message": "无法读取请求体"})
		return
	}
	if len(raw) > maxOAuthBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"success": false, "error": "BODY_TOO_LARGE"})
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "INVALID_JSON", "message": "请求体必须是有效的 JSON 对象"})
		return
	}
	reqVal, _ := payload[requiredField].(string)
	if strings.TrimSpace(reqVal) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "MISSING_PARAMETER",
			"message": fmt.Sprintf("缺少必填字段 %s", requiredField),
		})
		return
	}
	if gt, _ := payload["grant_type"].(string); strings.TrimSpace(gt) == "" {
		payload["grant_type"] = defaultGrant
	}
	payload["client_id"] = s.cfg.ClientID

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "ENCODE_ERROR"})
		return
	}

	upstreamURL := s.upstream + "/api/public/openapi/oauth" + endpoint
	s.forwardRequest(w, r.Context(), http.MethodPost, upstreamURL, "", "application/json", bytes.NewReader(bodyBytes))
}

func (s *Server) handleAPIProxy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete:
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "METHOD_NOT_ALLOWED"})
		return
	}
	if !s.checkSharedToken(w, r) || !s.checkRateLimit(w, r) {
		return
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if !hasBearerToken(authHeader) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"success": false,
			"error":   "MISSING_ACCESS_TOKEN",
			"message": "缺少影巢用户 Access Token",
		})
		return
	}

	subpath, err := sanitizeAPISubpath(r.URL.Path, r.URL.RawPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "INVALID_PATH",
			"message": err.Error(),
		})
		return
	}

	upstreamURL := s.upstream + "/api/open/" + subpath
	if r.URL.RawQuery != "" {
		upstreamURL += "?" + r.URL.RawQuery
	}

	var body io.Reader
	contentType := ""
	if r.Body != nil && r.Method != http.MethodGet {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBodyBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "INVALID_BODY"})
			return
		}
		if len(raw) > maxAPIBodyBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"success": false, "error": "BODY_TOO_LARGE"})
			return
		}
		if len(raw) > 0 {
			body = bytes.NewReader(raw)
			contentType = strings.TrimSpace(r.Header.Get("Content-Type"))
			if contentType == "" {
				contentType = "application/json"
			}
		}
	}

	s.forwardRequest(w, r.Context(), r.Method, upstreamURL, authHeader, contentType, body)
}

func (s *Server) forwardRequest(w http.ResponseWriter, ctx context.Context, method, upstreamURL, authHeader, contentType string, body io.Reader) {
	req, err := http.NewRequestWithContext(ctx, method, upstreamURL, body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "INVALID_UPSTREAM_URL"})
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", s.cfg.APIKey)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   "UPSTREAM_UNREACHABLE",
			"message": "连接 RE0 上游服务失败",
		})
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamRespBytes))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"success": false,
			"error":   "UPSTREAM_READ_FAILED",
			"message": "读取 RE0 上游响应失败",
		})
		return
	}

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	if retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After")); retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

func (s *Server) checkSharedToken(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.SharedToken == "" {
		return true
	}
	got := strings.TrimSpace(r.Header.Get("X-Relay-Token"))
	if len(got) != len(s.cfg.SharedToken) || subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.SharedToken)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"success": false,
			"error":   "INVALID_RELAY_TOKEN",
			"message": "缺少或无效的中转访问令牌（X-Relay-Token）",
		})
		return false
	}
	return true
}

func (s *Server) checkRateLimit(w http.ResponseWriter, r *http.Request) bool {
	if s.limiter == nil {
		return true
	}
	ip := s.clientIP(r)
	if !s.limiter.allow(ip) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"success": false,
			"error":   "RATE_LIMITED",
			"message": "请求过于频繁，请稍后重试",
		})
		return false
	}
	return true
}

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			if first, _, ok := strings.Cut(xff, ","); ok {
				if ip := strings.TrimSpace(first); ip != "" {
					return ip
				}
			} else {
				return xff
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) resolvePublicBase(r *http.Request) string {
	if s.publicBase != "" {
		return s.publicBase
	}
	if r != nil && r.Host != "" {
		scheme := "http"
		if r.TLS != nil || (s.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return ""
}

func hasBearerToken(header string) bool {
	if len(header) <= len("Bearer ") {
		return false
	}
	if !strings.EqualFold(header[:len("Bearer ")], "Bearer ") {
		return false
	}
	return strings.TrimSpace(header[len("Bearer "):]) != ""
}

func sanitizeAPISubpath(path, rawPath string) (string, error) {
	const prefix = "/re0/api/"
	if !strings.HasPrefix(path, prefix) {
		return "", errors.New("无效的 API 路径")
	}
	if rawPath != "" {
		lowerRaw := strings.ToLower(rawPath)
		if strings.Contains(lowerRaw, "%2e") || strings.Contains(lowerRaw, "%2f") || strings.Contains(lowerRaw, "%5c") {
			return "", errors.New("API 路径包含非法编码字符")
		}
	}
	sub := strings.TrimPrefix(path, prefix)
	sub = strings.TrimLeft(sub, "/")
	if sub == "" {
		return "", errors.New("API 路径不能为空")
	}
	if strings.ContainsAny(sub, "\\\x00\r\n") || strings.Contains(sub, "//") {
		return "", errors.New("API 路径包含非法字符")
	}
	for _, seg := range strings.Split(sub, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("API 路径不允许路径穿越")
		}
	}
	return sub, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

type ipBucket struct {
	windowStart time.Time
	count       int
}

type ipRateLimiter struct {
	mu       sync.Mutex
	rpm      int
	nowFn    func() time.Time
	buckets  map[string]ipBucket
	lastPrun time.Time
}

func newIPRateLimiter(rpm int, nowFn func() time.Time) *ipRateLimiter {
	if rpm <= 0 {
		rpm = defaultRateLimitRPM
	}
	return &ipRateLimiter{
		rpm:      rpm,
		nowFn:    nowFn,
		buckets:  make(map[string]ipBucket),
		lastPrun: nowFn(),
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastPrun) >= 5*time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.windowStart) >= 2*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastPrun = now
	}

	b := l.buckets[ip]
	if b.windowStart.IsZero() || now.Sub(b.windowStart) >= time.Minute {
		l.buckets[ip] = ipBucket{windowStart: now, count: 1}
		return true
	}
	if b.count >= l.rpm {
		return false
	}
	b.count++
	l.buckets[ip] = b
	return true
}
