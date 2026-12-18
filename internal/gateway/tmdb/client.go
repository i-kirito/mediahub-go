package tmdb

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultBaseURL         = "https://api.themoviedb.org/3"
	DefaultImageBaseURL    = "https://image.tmdb.org/t/p"
	DefaultLanguage        = "zh-CN"
	DefaultPosterSize      = "w500"
	DefaultTimeout         = 15 * time.Second
	DefaultCacheTTL        = 10 * time.Minute
	DefaultCacheMaxEntries = 2048
	DefaultRateLimitRPS    = 35.0
	DefaultRateLimitBurst  = 10
	defaultMaxBodyBytes    = 8 << 20 // 8 MiB
	defaultMaxErrBytes     = 4096
)

var (
	// ErrNotConfigured is returned when TMDB API key is missing.
	ErrNotConfigured = errors.New("tmdb: client not configured")
	// ErrInvalidArgument indicates missing or invalid search/detail parameters.
	ErrInvalidArgument = errors.New("tmdb: invalid argument")
	// ErrInvalidProxyURL indicates a malformed or unsupported proxy URL.
	ErrInvalidProxyURL = errors.New("tmdb: invalid proxy url")
)

// Client defines the TMDB metadata gateway interface.
type Client interface {
	Configured() bool
	SearchMulti(ctx context.Context, query string, page int, opts ...SearchOption) (*SearchResponse, error)
	SearchMovie(ctx context.Context, query string, page int, opts ...SearchOption) (*SearchResponse, error)
	SearchTV(ctx context.Context, query string, page int, opts ...SearchOption) (*SearchResponse, error)
	GetMovie(ctx context.Context, movieID int, opts ...DetailOption) (*MovieDetail, error)
	GetTV(ctx context.Context, tvID int, opts ...DetailOption) (*TVDetail, error)
	GetTVSeason(ctx context.Context, tvID int, seasonNumber int, opts ...DetailOption) (*TVSeasonDetail, error)
	PosterURL(path, size string) string
}

// Options configures a TMDB HTTPClient with optional proxy, TTL response cache, and rate limiting.
type Options struct {
	APIKey          string
	BaseURL         string
	ImageBaseURL    string
	Language        string
	ProxyURL        string
	Timeout         time.Duration
	HTTPClient      *http.Client
	Logger          *logx.Logger
	CacheTTL        time.Duration
	CacheMaxEntries int
	DisableCache    bool
	RateLimitRPS    float64 // 0 uses DefaultRateLimitRPS; < 0 disables rate limiting
	RateLimitBurst  int
	NowFunc         func() time.Time
	SleepFunc       func(ctx context.Context, d time.Duration) error
}

type searchConfig struct {
	language     string
	year         int
	includeAdult bool
}

// SearchOption customizes SearchMulti / SearchMovie / SearchTV requests.
type SearchOption func(*searchConfig)

// WithLanguage overrides the default language query parameter for a search call.
func WithLanguage(lang string) SearchOption {
	return func(c *searchConfig) {
		if strings.TrimSpace(lang) != "" {
			c.language = strings.TrimSpace(lang)
		}
	}
}

// WithYear filters SearchMovie / SearchTV by release or first-air year.
func WithYear(year int) SearchOption {
	return func(c *searchConfig) {
		if year > 0 {
			c.year = year
		}
	}
}

// WithIncludeAdult sets include_adult on search requests.
func WithIncludeAdult(include bool) SearchOption {
	return func(c *searchConfig) {
		c.includeAdult = include
	}
}

type detailConfig struct {
	language         string
	appendToResponse []string
}

// DetailOption customizes GetMovie / GetTV / GetTVSeason requests.
type DetailOption func(*detailConfig)

// WithDetailLanguage overrides the default language for a detail request.
func WithDetailLanguage(lang string) DetailOption {
	return func(c *detailConfig) {
		if strings.TrimSpace(lang) != "" {
			c.language = strings.TrimSpace(lang)
		}
	}
}

// WithAppendToResponse sets TMDB append_to_response query parameter.
func WithAppendToResponse(fields ...string) DetailOption {
	return func(c *detailConfig) {
		for _, f := range fields {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				c.appendToResponse = append(c.appendToResponse, trimmed)
			}
		}
	}
}

type cacheEntry struct {
	payload    []byte
	expiresAt  time.Time
	lastAccess time.Time
}

type rateLimiter struct {
	mu         sync.Mutex
	rps        float64
	burst      float64
	tokens     float64
	lastRefill time.Time
	nowFn      func() time.Time
	sleepFn    func(ctx context.Context, d time.Duration) error
}

func newRateLimiter(rps float64, burst int, nowFn func() time.Time, sleepFn func(context.Context, time.Duration) error) *rateLimiter {
	if rps < 0 {
		return nil
	}
	if rps == 0 {
		rps = DefaultRateLimitRPS
	}
	if burst <= 0 {
		burst = DefaultRateLimitBurst
	}
	return &rateLimiter{
		rps:        rps,
		burst:      float64(burst),
		tokens:     float64(burst),
		lastRefill: nowFn(),
		nowFn:      nowFn,
		sleepFn:    sleepFn,
	}
}

func (rl *rateLimiter) Wait(ctx context.Context) error {
	if rl == nil {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		rl.mu.Lock()
		now := rl.nowFn()
		if now.After(rl.lastRefill) {
			elapsed := now.Sub(rl.lastRefill).Seconds()
			rl.tokens += elapsed * rl.rps
			if rl.tokens > rl.burst {
				rl.tokens = rl.burst
			}
			rl.lastRefill = now
		}

		if rl.tokens >= 1.0 {
			rl.tokens -= 1.0
			rl.mu.Unlock()
			return nil
		}

		missing := 1.0 - rl.tokens
		waitDur := time.Duration((missing / rl.rps) * float64(time.Second))
		if waitDur < time.Millisecond {
			waitDur = time.Millisecond
		}
		rl.mu.Unlock()

		if err := rl.sleepFn(ctx, waitDur); err != nil {
			return err
		}
	}
}

// HTTPClient is the concurrency-safe TMDB v3 HTTP client with proxy support,
// bounded TTL caching, token-bucket rate limiting, and strict api_key redaction.
type HTTPClient struct {
	apiKey       string
	baseURL      string
	imageBaseURL string
	language     string
	proxyURL     string
	httpClient   *http.Client
	logger       *logx.Logger

	cacheEnabled bool
	cacheTTL     time.Duration
	cacheMax     int
	cacheMu      sync.Mutex
	cache        map[string]cacheEntry

	limiter *rateLimiter
	nowFn   func() time.Time
}

var _ Client = (*HTTPClient)(nil)

// NewClient constructs a TMDB HTTPClient with Stage 0 compatible signature.
func NewClient(apiKey string) *HTTPClient {
	c, _ := NewClientWithOptions(Options{
		APIKey: apiKey,
	})
	return c
}

// NewClientWithOptions constructs a TMDB HTTPClient with proxy, TTL cache, and rate limiting.
func NewClientWithOptions(opts Options) (*HTTPClient, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	imageBaseURL := strings.TrimRight(strings.TrimSpace(opts.ImageBaseURL), "/")
	if imageBaseURL == "" {
		imageBaseURL = DefaultImageBaseURL
	}
	language := strings.TrimSpace(opts.Language)
	if language == "" {
		language = DefaultLanguage
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.SleepFunc
	if sleepFn == nil {
		sleepFn = defaultSleep
	}

	cacheTTL := opts.CacheTTL
	if cacheTTL <= 0 {
		cacheTTL = DefaultCacheTTL
	}
	cacheMax := opts.CacheMaxEntries
	if cacheMax <= 0 {
		cacheMax = DefaultCacheMaxEntries
	}

	proxyURL := strings.TrimSpace(opts.ProxyURL)
	httpClient := opts.HTTPClient
	if httpClient == nil {
		tr, err := buildProxyTransport(proxyURL, timeout)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, redactSecrets(err.Error(), opts.APIKey, proxyURL))
		}
		httpClient = &http.Client{
			Transport: tr,
			Timeout:   timeout,
		}
	}

	return &HTTPClient{
		apiKey:       strings.TrimSpace(opts.APIKey),
		baseURL:      baseURL,
		imageBaseURL: imageBaseURL,
		language:     language,
		proxyURL:     proxyURL,
		httpClient:   httpClient,
		logger:       opts.Logger,
		cacheEnabled: !opts.DisableCache,
		cacheTTL:     cacheTTL,
		cacheMax:     cacheMax,
		cache:        make(map[string]cacheEntry),
		limiter:      newRateLimiter(opts.RateLimitRPS, opts.RateLimitBurst, nowFn, sleepFn),
		nowFn:        nowFn,
	}, nil
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *HTTPClient) Configured() bool {
	return c != nil && c.apiKey != ""
}

// ClearCache removes all cached TMDB responses.
func (c *HTTPClient) ClearCache() {
	if c == nil {
		return
	}
	c.cacheMu.Lock()
	c.cache = make(map[string]cacheEntry)
	c.cacheMu.Unlock()
}

// PosterURL builds a full TMDB image URL for a poster/backdrop path and size (defaults to w500).
func (c *HTTPClient) PosterURL(posterPath, size string) string {
	p := strings.TrimSpace(posterPath)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	sz := strings.Trim(strings.TrimSpace(size), "/")
	if sz == "" {
		sz = DefaultPosterSize
	}
	base := DefaultImageBaseURL
	if c != nil && c.imageBaseURL != "" {
		base = c.imageBaseURL
	}
	return base + "/" + sz + "/" + strings.TrimLeft(p, "/")
}

// SearchMulti searches movies, TV shows, and people via /search/multi.
func (c *HTTPClient) SearchMulti(ctx context.Context, query string, page int, opts ...SearchOption) (*SearchResponse, error) {
	return c.search(ctx, "/search/multi", query, page, false, opts...)
}

// SearchMovie searches movies via /search/movie.
func (c *HTTPClient) SearchMovie(ctx context.Context, query string, page int, opts ...SearchOption) (*SearchResponse, error) {
	return c.search(ctx, "/search/movie", query, page, true, opts...)
}

// SearchTV searches TV series via /search/tv.
func (c *HTTPClient) SearchTV(ctx context.Context, query string, page int, opts ...SearchOption) (*SearchResponse, error) {
	return c.search(ctx, "/search/tv", query, page, false, opts...)
}

// Trending fetches trending items from /trending/{media_type}/{time_window}.
// mediaType defaults to "all" and timeWindow defaults to "week".
func (c *HTTPClient) Trending(ctx context.Context, mediaType, timeWindow string, page int) (*SearchResponse, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "movie" && mt != "tv" {
		mt = "all"
	}
	tw := strings.ToLower(strings.TrimSpace(timeWindow))
	if tw != "day" {
		tw = "week"
	}
	if page <= 0 {
		page = 1
	}
	params := url.Values{}
	params.Set("page", strconv.Itoa(page))
	if c.language != "" {
		params.Set("language", c.language)
	}
	var out SearchResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/trending/%s/%s", mt, tw), params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *HTTPClient) search(ctx context.Context, endpoint, query string, page int, isMovie bool, opts ...SearchOption) (*SearchResponse, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("%w: query is required", ErrInvalidArgument)
	}
	cfg := searchConfig{language: c.language}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if page <= 0 {
		page = 1
	}

	params := url.Values{}
	params.Set("query", q)
	params.Set("page", strconv.Itoa(page))
	if cfg.language != "" {
		params.Set("language", cfg.language)
	}
	if cfg.includeAdult {
		params.Set("include_adult", "true")
	}
	if cfg.year > 0 {
		if isMovie {
			params.Set("year", strconv.Itoa(cfg.year))
		} else if endpoint == "/search/tv" {
			params.Set("first_air_date_year", strconv.Itoa(cfg.year))
		}
	}

	var out SearchResponse
	if err := c.getJSON(ctx, endpoint, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetMovie fetches movie details from /movie/{movie_id}.
func (c *HTTPClient) GetMovie(ctx context.Context, movieID int, opts ...DetailOption) (*MovieDetail, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if movieID <= 0 {
		return nil, fmt.Errorf("%w: movieID must be positive", ErrInvalidArgument)
	}
	params := c.detailParams(opts...)
	var out MovieDetail
	if err := c.getJSON(ctx, fmt.Sprintf("/movie/%d", movieID), params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTV fetches TV series details from /tv/{tv_id}.
func (c *HTTPClient) GetTV(ctx context.Context, tvID int, opts ...DetailOption) (*TVDetail, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if tvID <= 0 {
		return nil, fmt.Errorf("%w: tvID must be positive", ErrInvalidArgument)
	}
	params := c.detailParams(opts...)
	var out TVDetail
	if err := c.getJSON(ctx, fmt.Sprintf("/tv/%d", tvID), params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTVSeason fetches season and episode details from /tv/{tv_id}/season/{season_number}.
func (c *HTTPClient) GetTVSeason(ctx context.Context, tvID int, seasonNumber int, opts ...DetailOption) (*TVSeasonDetail, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if tvID <= 0 || seasonNumber < 0 {
		return nil, fmt.Errorf("%w: invalid tvID or seasonNumber", ErrInvalidArgument)
	}
	params := c.detailParams(opts...)
	var out TVSeasonDetail
	if err := c.getJSON(ctx, fmt.Sprintf("/tv/%d/season/%d", tvID, seasonNumber), params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *HTTPClient) detailParams(opts ...DetailOption) url.Values {
	cfg := detailConfig{language: c.language}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	params := url.Values{}
	if cfg.language != "" {
		params.Set("language", cfg.language)
	}
	if len(cfg.appendToResponse) > 0 {
		params.Set("append_to_response", strings.Join(cfg.appendToResponse, ","))
	}
	return params
}

func (c *HTTPClient) getJSON(ctx context.Context, path string, query url.Values, out any) error {
	cacheKey := path + "?" + query.Encode()
	if c.cacheEnabled {
		if raw, ok := c.lookupCache(cacheKey); ok {
			if err := json.Unmarshal(raw, out); err != nil {
				return c.sanitizeError(fmt.Errorf("tmdb: decode cached response: %w", err))
			}
			return nil
		}
	}

	if err := c.limiter.Wait(ctx); err != nil {
		return c.sanitizeError(fmt.Errorf("tmdb: rate limiter wait: %w", err))
	}

	reqQuery := url.Values{}
	for k, vs := range query {
		for _, v := range vs {
			reqQuery.Add(k, v)
		}
	}
	reqQuery.Set("api_key", c.apiKey)
	fullURL := c.baseURL + path + "?" + reqQuery.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return c.sanitizeError(fmt.Errorf("tmdb: build request: %w", err))
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return c.sanitizeError(fmt.Errorf("tmdb GET %s: %w", path, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrBytes))
		var tmdbErr struct {
			StatusCode    int    `json:"status_code"`
			StatusMessage string `json:"status_message"`
		}
		_ = json.Unmarshal(errBody, &tmdbErr)
		msg := strings.TrimSpace(tmdbErr.StatusMessage)
		if msg == "" {
			msg = string(errBody)
		}
		return &APIError{
			StatusCode:    resp.StatusCode,
			TMDBStatus:    tmdbErr.StatusCode,
			Method:        http.MethodGet,
			Path:          path,
			StatusMessage: redactSecrets(msg, c.apiKey, c.proxyURL),
			apiKey:        c.apiKey,
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxBodyBytes))
	if err != nil {
		return c.sanitizeError(fmt.Errorf("tmdb: read response body: %w", err))
	}

	if err := json.Unmarshal(data, out); err != nil {
		return c.sanitizeError(fmt.Errorf("tmdb: decode response for GET %s: %w", path, err))
	}
	if c.cacheEnabled {
		c.storeCache(cacheKey, data)
	}
	return nil
}

func (c *HTTPClient) lookupCache(key string) ([]byte, bool) {
	now := c.nowFn()
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()

	entry, ok := c.cache[key]
	if !ok {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.cache, key)
		return nil, false
	}
	entry.lastAccess = now
	c.cache[key] = entry
	return entry.payload, true
}

func (c *HTTPClient) storeCache(key string, payload []byte) {
	now := c.nowFn()
	copied := make([]byte, len(payload))
	copy(copied, payload)

	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()

	if len(c.cache) >= c.cacheMax {
		c.evictCacheLocked(now)
	}
	c.cache[key] = cacheEntry{
		payload:    copied,
		expiresAt:  now.Add(c.cacheTTL),
		lastAccess: now,
	}
}

func (c *HTTPClient) evictCacheLocked(now time.Time) {
	evicted := false
	for k, v := range c.cache {
		if !now.Before(v.expiresAt) {
			delete(c.cache, k)
			evicted = true
		}
	}
	if evicted && len(c.cache) < c.cacheMax {
		return
	}
	var oldestKey string
	var oldestAccess time.Time
	first := true
	for k, v := range c.cache {
		if first || v.lastAccess.Before(oldestAccess) {
			oldestKey = k
			oldestAccess = v.lastAccess
			first = false
		}
	}
	if !first {
		delete(c.cache, oldestKey)
	}
}

func (c *HTTPClient) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	clean := redactSecrets(err.Error(), c.apiKey, c.proxyURL)
	for _, sentinel := range []error{ErrNotConfigured, ErrInvalidArgument, ErrInvalidProxyURL, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, sentinel) {
			return fmt.Errorf("%w: %s", sentinel, strings.TrimPrefix(clean, sentinel.Error()+": "))
		}
	}
	return errors.New(clean)
}

func redactSecrets(s, apiKey, proxyURL string) string {
	out := s
	if apiKey != "" {
		out = strings.ReplaceAll(out, apiKey, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(apiKey), logx.RedactedValue)
	}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				out = strings.ReplaceAll(out, pass, logx.RedactedValue)
			}
		}
	}
	return logx.RedactInlineSecrets(out)
}

func buildProxyTransport(rawProxyURL string, timeout time.Duration) (*http.Transport, error) {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if rawProxyURL == "" {
		tr.Proxy = http.ProxyFromEnvironment
		return tr, nil
	}

	u, err := url.Parse(rawProxyURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("malformed proxy URL")
	}

	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
		return tr, nil
	case "socks5", "socks5h":
		tr.Proxy = nil
		tr.DialContext = newSOCKS5DialContext(u, dialer)
		return tr, nil
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
}

func newSOCKS5DialContext(proxyURL *url.URL, baseDialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	proxyAddr := proxyURL.Host
	var username, password string
	var hasAuth bool
	if proxyURL.User != nil {
		username = proxyURL.User.Username()
		password, _ = proxyURL.User.Password()
		hasAuth = true
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, fmt.Errorf("socks5: unsupported network %q", network)
		}
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("socks5: split host port: %w", err)
		}
		portNum, err := strconv.Atoi(portStr)
		if err != nil || portNum < 0 || portNum > 65535 {
			return nil, fmt.Errorf("socks5: invalid port %q", portStr)
		}

		conn, err := baseDialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("socks5: dial proxy: %w", err)
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		defer func() {
			if err != nil {
				_ = conn.Close()
			} else {
				_ = conn.SetDeadline(time.Time{})
			}
		}()

		methods := []byte{0x05, 0x01, 0x00}
		if hasAuth {
			methods = []byte{0x05, 0x02, 0x00, 0x02}
		}
		if _, err = conn.Write(methods); err != nil {
			return nil, fmt.Errorf("socks5: write greeting: %w", err)
		}
		var reply [2]byte
		if _, err = io.ReadFull(conn, reply[:]); err != nil {
			return nil, fmt.Errorf("socks5: read greeting reply: %w", err)
		}
		if reply[0] != 0x05 {
			err = fmt.Errorf("socks5: unexpected version %d", reply[0])
			return nil, err
		}

		switch reply[1] {
		case 0x00:
		case 0x02:
			if !hasAuth || len(username) > 255 || len(password) > 255 {
				err = errors.New("socks5: username/password authentication required")
				return nil, err
			}
			authReq := make([]byte, 0, 3+len(username)+len(password))
			authReq = append(authReq, 0x01, byte(len(username)))
			authReq = append(authReq, username...)
			authReq = append(authReq, byte(len(password)))
			authReq = append(authReq, password...)
			if _, err = conn.Write(authReq); err != nil {
				return nil, fmt.Errorf("socks5: write auth: %w", err)
			}
			var authReply [2]byte
			if _, err = io.ReadFull(conn, authReply[:]); err != nil {
				return nil, fmt.Errorf("socks5: read auth reply: %w", err)
			}
			if authReply[1] != 0x00 {
				err = errors.New("socks5: authentication failed")
				return nil, err
			}
		default:
			err = fmt.Errorf("socks5: unsupported auth method 0x%02x", reply[1])
			return nil, err
		}

		req := []byte{0x05, 0x01, 0x00}
		if ip := net.ParseIP(host); ip != nil {
			if ip4 := ip.To4(); ip4 != nil {
				req = append(req, 0x01)
				req = append(req, ip4...)
			} else {
				req = append(req, 0x04)
				req = append(req, ip.To16()...)
			}
		} else {
			if len(host) > 255 {
				err = errors.New("socks5: domain name too long")
				return nil, err
			}
			req = append(req, 0x03, byte(len(host)))
			req = append(req, host...)
		}
		var portBuf [2]byte
		binary.BigEndian.PutUint16(portBuf[:], uint16(portNum))
		req = append(req, portBuf[:]...)

		if _, err = conn.Write(req); err != nil {
			return nil, fmt.Errorf("socks5: write connect: %w", err)
		}

		var head [4]byte
		if _, err = io.ReadFull(conn, head[:]); err != nil {
			return nil, fmt.Errorf("socks5: read connect reply: %w", err)
		}
		if head[1] != 0x00 {
			err = fmt.Errorf("socks5: connect failed with status 0x%02x", head[1])
			return nil, err
		}
		var skipLen int
		switch head[3] {
		case 0x01:
			skipLen = 4 + 2
		case 0x04:
			skipLen = 16 + 2
		case 0x03:
			var domLen [1]byte
			if _, err = io.ReadFull(conn, domLen[:]); err != nil {
				return nil, fmt.Errorf("socks5: read bind domain len: %w", err)
			}
			skipLen = int(domLen[0]) + 2
		default:
			err = fmt.Errorf("socks5: unknown bind address type 0x%02x", head[3])
			return nil, err
		}
		if _, err = io.CopyN(io.Discard, conn, int64(skipLen)); err != nil {
			return nil, fmt.Errorf("socks5: read bind addr: %w", err)
		}
		return conn, nil
	}
}
