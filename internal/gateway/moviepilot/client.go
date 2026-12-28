package moviepilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultTimeout           = 15 * time.Second
	DefaultHealthPath        = "/api/v1/system/health"
	DefaultDownloadsPath       = "/api/v1/download/"
	DefaultSubscribesPath      = "/api/v1/subscribe/"
	DefaultTransferHistoryPath = "/api/v1/history/transfer"
	defaultMaxResponseBytes  = 8 << 20 // 8 MiB
	defaultMaxErrorBodyBytes = 4096
)

var (
	// ErrNotConfigured indicates MoviePilot base URL or token is missing.
	ErrNotConfigured = errors.New("moviepilot: client not configured")
	// ErrInvalidArgument indicates missing or malformed request fields.
	ErrInvalidArgument = errors.New("moviepilot: invalid argument")
	// ErrInvalidProxyURL indicates a malformed proxy URL.
	ErrInvalidProxyURL = errors.New("moviepilot: invalid proxy url")
)

// Client defines the MoviePilot gateway interface.
type Client interface {
	BaseURL() string
	Configured() bool
	Health(ctx context.Context) (*HealthResult, error)
	ListDownloads(ctx context.Context) ([]DownloadTask, error)
	ListSubscribes(ctx context.Context) ([]SubscribeItem, error)
	AddSubscribe(ctx context.Context, req AddSubscribeRequest) (*SubscribeResult, error)
}

// Options configures a MoviePilot HTTPClient.
type Options struct {
	BaseURL    string
	Token      string
	ProxyURL   string
	Timeout    time.Duration
	HTTPClient *http.Client
	Logger     *logx.Logger
	HealthPath string
	NowFunc    func() time.Time
}

// HTTPClient is the MoviePilot HTTP gateway client with strict token redaction.
type HTTPClient struct {
	baseURL    string
	token      string
	proxyURL   string
	httpClient *http.Client
	logger     *logx.Logger
	healthPath string
	nowFn      func() time.Time
}

var _ Client = (*HTTPClient)(nil)

// NewClient constructs a MoviePilot HTTPClient with Stage 0 compatible signature.
func NewClient(baseURL, token string) *HTTPClient {
	c, _ := NewClientWithOptions(Options{
		BaseURL: baseURL,
		Token:   token,
	})
	return c
}

// NewClientWithOptions constructs a MoviePilot HTTPClient with proxy, timeout, and endpoint options.
func NewClientWithOptions(opts Options) (*HTTPClient, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}

	proxyURL := strings.TrimSpace(opts.ProxyURL)
	httpClient := opts.HTTPClient
	if httpClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if proxyURL != "" {
			parsedProxy, err := url.Parse(proxyURL)
			if err != nil || parsedProxy.Scheme == "" || parsedProxy.Host == "" {
				return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, redactSecrets("malformed proxy url", opts.Token, proxyURL))
			}
			tr.Proxy = http.ProxyURL(parsedProxy)
		}
		httpClient = &http.Client{
			Timeout:   timeout,
			Transport: tr,
		}
	}

	healthPath := strings.TrimSpace(opts.HealthPath)
	if healthPath == "" {
		healthPath = DefaultHealthPath
	} else if !strings.HasPrefix(healthPath, "/") {
		healthPath = "/" + healthPath
	}

	return &HTTPClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"),
		token:      strings.TrimSpace(opts.Token),
		proxyURL:   proxyURL,
		httpClient: httpClient,
		logger:     opts.Logger,
		healthPath: healthPath,
		nowFn:      nowFn,
	}, nil
}

func (c *HTTPClient) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.baseURL
}

func (c *HTTPClient) Configured() bool {
	return c != nil && c.baseURL != "" && c.token != ""
}

// HasToken reports whether this client holds a non-empty API token without exposing the secret.
func (c *HTTPClient) HasToken() bool {
	return c != nil && strings.TrimSpace(c.token) != ""
}

// CloneWithOverrides creates a derived HTTPClient inheriting baseURL and/or token from c
// whenever the corresponding override argument is empty.
func (c *HTTPClient) CloneWithOverrides(baseURL, token string, httpClient *http.Client) (*HTTPClient, error) {
	return c.cloneInternal(baseURL, token, httpClient, false)
}

// CloneNoRedirect creates a derived HTTPClient that disables HTTP 3xx redirect following
// (preventing X-API-KEY / Authorization leakage across redirects) while inheriting
// baseURL, token, and transport settings when overrides are empty.
func (c *HTTPClient) CloneNoRedirect(baseURL, token string, httpClient *http.Client) (*HTTPClient, error) {
	return c.cloneInternal(baseURL, token, httpClient, true)
}

func (c *HTTPClient) cloneInternal(baseURL, token string, httpClient *http.Client, noRedirect bool) (*HTTPClient, error) {
	effBase := strings.TrimSpace(baseURL)
	effToken := strings.TrimSpace(token)
	var proxyURL string
	var logger *logx.Logger
	var healthPath string
	var nowFn func() time.Time
	if c != nil {
		if effBase == "" {
			effBase = c.baseURL
		}
		if effToken == "" {
			effToken = c.token
		}
		proxyURL = c.proxyURL
		logger = c.logger
		healthPath = c.healthPath
		nowFn = c.nowFn
		if httpClient == nil && c.httpClient != nil {
			cloned := *c.httpClient
			httpClient = &cloned
		}
	}
	if noRedirect {
		if httpClient == nil {
			httpClient = &http.Client{Timeout: DefaultTimeout}
		} else {
			cloned := *httpClient
			httpClient = &cloned
		}
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return NewClientWithOptions(Options{
		BaseURL:    effBase,
		Token:      effToken,
		ProxyURL:   proxyURL,
		Timeout:    DefaultTimeout,
		HTTPClient: httpClient,
		Logger:     logger,
		HealthPath: healthPath,
		NowFunc:    nowFn,
	})
}

// Health checks MoviePilot connectivity and health endpoint status.
func (c *HTTPClient) Health(ctx context.Context) (*HealthResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	start := c.nowFn()
	data, statusCode, err := c.doRaw(ctx, http.MethodGet, c.healthPath, nil)
	latency := c.nowFn().Sub(start).Milliseconds()
	if err != nil {
		return nil, err
	}

	res := &HealthResult{
		OK:         true,
		StatusCode: statusCode,
		LatencyMS:  latency,
	}
	if len(bytes.TrimSpace(data)) > 0 {
		var raw struct {
			Success *bool  `json:"success"`
			OK      *bool  `json:"ok"`
			Status  string `json:"status"`
			Version string `json:"version"`
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &raw) == nil {
			res.Status = strings.TrimSpace(raw.Status)
			res.Version = strings.TrimSpace(raw.Version)
			res.Message = strings.TrimSpace(raw.Message)
			if raw.Success != nil {
				res.OK = *raw.Success
			} else if raw.OK != nil {
				res.OK = *raw.OK
			}
		} else {
			res.Message = strings.TrimSpace(string(data))
		}
	}
	if !res.OK {
		return res, c.sanitizeError(fmt.Errorf("moviepilot: health check reported failure: %s", res.Message))
	}
	return res, nil
}

// ListDownloads returns active downloads from MoviePilot /api/v1/download/.
func (c *HTTPClient) ListDownloads(ctx context.Context) ([]DownloadTask, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	data, _, err := c.doRaw(ctx, http.MethodGet, DefaultDownloadsPath, nil)
	if err != nil {
		return nil, err
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []DownloadTask{}, nil
	}
	if trimmed[0] == '[' {
		var tasks []DownloadTask
		if err := json.Unmarshal(trimmed, &tasks); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode downloads array: %w", err))
		}
		return tasks, nil
	}

	var env struct {
		Success *bool           `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode downloads envelope: %w", err))
	}
	if env.Success != nil && !*env.Success {
		return nil, &APIError{
			StatusCode: http.StatusOK,
			Method:     http.MethodGet,
			Path:       DefaultDownloadsPath,
			Message:    env.Message,
			token:      c.token,
		}
	}
	if len(bytes.TrimSpace(env.Data)) == 0 || string(bytes.TrimSpace(env.Data)) == "null" {
		return []DownloadTask{}, nil
	}
	var tasks []DownloadTask
	if err := json.Unmarshal(env.Data, &tasks); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode downloads data: %w", err))
	}
	return tasks, nil
}

// ListSubscribes returns active subscriptions from MoviePilot /api/v1/subscribe/.
func (c *HTTPClient) ListSubscribes(ctx context.Context) ([]SubscribeItem, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	data, _, err := c.doRaw(ctx, http.MethodGet, DefaultSubscribesPath, nil)
	if err != nil {
		return nil, err
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []SubscribeItem{}, nil
	}
	if trimmed[0] == '[' {
		var items []SubscribeItem
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode subscribes array: %w", err))
		}
		return items, nil
	}

	var env struct {
		Success *bool           `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode subscribes envelope: %w", err))
	}
	if env.Success != nil && !*env.Success {
		return nil, &APIError{
			StatusCode: http.StatusOK,
			Method:     http.MethodGet,
			Path:       DefaultSubscribesPath,
			Message:    env.Message,
			token:      c.token,
		}
	}
	if len(bytes.TrimSpace(env.Data)) == 0 || string(bytes.TrimSpace(env.Data)) == "null" {
		return []SubscribeItem{}, nil
	}
	var items []SubscribeItem
	if err := json.Unmarshal(env.Data, &items); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode subscribes data: %w", err))
	}
	return items, nil
}

// AddSubscribe creates a new subscription in MoviePilot via POST /api/v1/subscribe/.
func (c *HTTPClient) AddSubscribe(ctx context.Context, req AddSubscribeRequest) (*SubscribeResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if strings.TrimSpace(req.Name) == "" && req.TMDBID <= 0 {
		return nil, fmt.Errorf("%w: name or tmdbid is required", ErrInvalidArgument)
	}

	data, _, err := c.doRaw(ctx, http.MethodPost, DefaultSubscribesPath, req)
	if err != nil {
		return nil, err
	}

	res := &SubscribeResult{OK: true}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return res, nil
	}

	var raw struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
		ID      int    `json:"id"`
		Data    struct {
			ID int `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode add subscribe response: %w", err))
	}
	res.Message = strings.TrimSpace(raw.Message)
	if raw.Data.ID > 0 {
		res.ID = raw.Data.ID
	} else {
		res.ID = raw.ID
	}
	if raw.Success != nil {
		res.OK = *raw.Success
	}
	if !res.OK {
		return res, &APIError{
			StatusCode: http.StatusOK,
			Method:     http.MethodPost,
			Path:       DefaultSubscribesPath,
			Message:    res.Message,
			token:      c.token,
		}
	}
	return res, nil
}

// ListTransferHistory fetches recent transfer records from MoviePilot
// GET /api/v1/history/transfer?page=<page>&count=<count>.
func (c *HTTPClient) ListTransferHistory(ctx context.Context, page, count int) ([]TransferHistoryItem, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if page <= 0 {
		page = 1
	}
	if count <= 0 {
		count = 50
	}
	path := fmt.Sprintf("%s?page=%d&count=%d", DefaultTransferHistoryPath, page, count)
	data, _, err := c.doRaw(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []TransferHistoryItem{}, nil
	}
	if trimmed[0] == '[' {
		var items []TransferHistoryItem
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode transfer history array: %w", err))
		}
		return items, nil
	}
	var env struct {
		Success *bool           `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode transfer history envelope: %w", err))
	}
	if env.Success != nil && !*env.Success {
		return nil, &APIError{
			StatusCode: http.StatusOK,
			Method:     http.MethodGet,
			Path:       DefaultTransferHistoryPath,
			Message:    env.Message,
			token:      c.token,
		}
	}
	d := bytes.TrimSpace(env.Data)
	if len(d) == 0 || string(d) == "null" {
		return []TransferHistoryItem{}, nil
	}
	if d[0] == '[' {
		var items []TransferHistoryItem
		if err := json.Unmarshal(d, &items); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode transfer history list: %w", err))
		}
		return items, nil
	}
	var pageData struct {
		List []TransferHistoryItem `json:"list"`
	}
	if err := json.Unmarshal(d, &pageData); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("moviepilot: decode transfer history page: %w", err))
	}
	if pageData.List == nil {
		return []TransferHistoryItem{}, nil
	}
	return pageData.List, nil
}

// DoReadOnlyGet executes a strictly read-only GET request against a MoviePilot API path
// (e.g. /api/v1/site/ or /api/v1/site/userdata/latest) with automatic token redaction.
func (c *HTTPClient) DoReadOnlyGet(ctx context.Context, apiPath string) ([]byte, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	p := strings.TrimSpace(apiPath)
	if p == "" || !strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("%w: api path must start with /", ErrInvalidArgument)
	}
	data, _, err := c.doRaw(ctx, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (c *HTTPClient) doRaw(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	fullURL := c.baseURL + path

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, c.sanitizeError(fmt.Errorf("moviepilot: marshal request body: %w", err))
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return nil, 0, c.sanitizeError(fmt.Errorf("moviepilot: build request: %w", err))
	}
	req.Header.Set("Accept", "application/json")
	if strings.Count(c.token, ".") == 2 {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		req.Header.Set("X-API-KEY", c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, c.sanitizeError(fmt.Errorf("moviepilot %s %s: %w", method, path, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
		return nil, resp.StatusCode, &APIError{
			StatusCode: resp.StatusCode,
			Method:     method,
			Path:       path,
			Message:    redactSecrets(string(errBody), c.token, c.proxyURL),
			token:      c.token,
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseBytes))
	if err != nil {
		return nil, resp.StatusCode, c.sanitizeError(fmt.Errorf("moviepilot: read response body: %w", err))
	}
	return data, resp.StatusCode, nil
}

func (c *HTTPClient) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	clean := redactSecrets(err.Error(), c.token, c.proxyURL)
	for _, sentinel := range []error{ErrNotConfigured, ErrInvalidArgument, ErrInvalidProxyURL, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, sentinel) {
			return fmt.Errorf("%w: %s", sentinel, strings.TrimPrefix(clean, sentinel.Error()+": "))
		}
	}
	return errors.New(clean)
}

func redactSecrets(s, token, proxyURL string) string {
	out := s
	if token != "" {
		out = strings.ReplaceAll(out, token, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(token), logx.RedactedValue)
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
