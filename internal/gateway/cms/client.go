package cms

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
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultTimeout           = 15 * time.Second
	DefaultLoginPath         = "/api/auth/login"
	DefaultHealthPath        = "/api/account_115/list?type=3&page=1&page_size=1"
	DefaultSyncPath          = "/api/sync/lift"
	DefaultStatusPath        = "/api/account_115/list?type=3&page=1&page_size=1"
	DefaultCDNRange          = "bytes=0-1023"
	defaultMaxResponseBytes  = 4 << 20 // 4 MiB
	defaultMaxErrorBodyBytes = 16384
	defaultMaxCDNProbeBytes  = 1024
)

var (
	// ErrNotConfigured is returned when CMS base URL or token is missing for authenticated calls.
	ErrNotConfigured = errors.New("cms: client not configured")
	// ErrInvalidArgument indicates a malformed or missing argument.
	ErrInvalidArgument = errors.New("cms: invalid argument")
	// ErrInvalidProxyURL indicates a malformed proxy URL.
	ErrInvalidProxyURL = errors.New("cms: invalid proxy url")
	// ErrUnexpectedRedirect indicates the STRM URL did not respond with HTTP 302 and a Location header.
	ErrUnexpectedRedirect = errors.New("cms: unexpected strm redirect response")
	// ErrCDNProbeFailed indicates the optional 115 CDN byte-range check did not return HTTP 206.
	ErrCDNProbeFailed = errors.New("cms: 115 cdn range probe failed")
	// ErrInsufficientPoints indicates an upstream HDHive proxy operation failed due to insufficient points.
	ErrInsufficientPoints = errors.New("cms: insufficient points")
)

// Client defines the Cloud Media Sync (CMS) gateway interface.
type Client interface {
	BaseURL() string
	Configured() bool
	Health(ctx context.Context) (*HealthResult, error)
	ProbeSTRM(ctx context.Context, strmURL string, opts ...ProbeOption) (*STRMProbeResult, error)
	TriggerSync(ctx context.Context, syncPath string) (*SyncResult, error)
	QueryStatus(ctx context.Context) (*SyncStatus, error)
	HDHiveProxy(ctx context.Context, operation string, payload map[string]any) (map[string]any, error)
	HDHiveInfo(ctx context.Context) (map[string]any, error)
}

// Options configures a CMS HTTPClient.
type Options struct {
	BaseURL    string
	Token      string
	Username   string
	Password   string
	ProxyURL   string
	Timeout    time.Duration
	HTTPClient *http.Client
	Logger     *logx.Logger
	LoginPath  string
	HealthPath string
	SyncPath   string
	StatusPath string
	ProbeCDN   bool
	NowFunc    func() time.Time
}

// ProbeOptions controls ProbeSTRM behavior.
type ProbeOptions struct {
	CheckCDN bool
	CDNRange string
}

// ProbeOption customizes a single ProbeSTRM invocation.
type ProbeOption func(*ProbeOptions)

// WithCheckCDN enables or disables the follow-up 115 CDN Range probe (bytes=0-1023 -> 206).
func WithCheckCDN(enabled bool) ProbeOption {
	return func(o *ProbeOptions) {
		o.CheckCDN = enabled
	}
}

// WithCDNRange overrides the Range header sent to the redirected 115 CDN URL (default "bytes=0-1023").
func WithCDNRange(rangeHeader string) ProbeOption {
	return func(o *ProbeOptions) {
		if strings.TrimSpace(rangeHeader) != "" {
			o.CDNRange = strings.TrimSpace(rangeHeader)
		}
	}
}

// HTTPClient is the CMS HTTP gateway client with strict token redaction.
type HTTPClient struct {
	baseURL     string
	token       string
	username    string
	password    string
	proxyURL    string
	httpClient  *http.Client
	logger      *logx.Logger
	loginPath   string
	healthPath  string
	syncPath    string
	statusPath  string
	probeCDN    bool
	nowFn       func() time.Time
	authMu      sync.Mutex
	cachedToken string
}

var _ Client = (*HTTPClient)(nil)

// NewClient constructs a CMS HTTPClient with Stage 0 compatible signature.
func NewClient(baseURL, token string) *HTTPClient {
	c, _ := NewClientWithOptions(Options{
		BaseURL: baseURL,
		Token:   token,
	})
	return c
}

// NewClientWithOptions constructs a CMS HTTPClient with proxy, timeout, endpoint overrides, and logger.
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
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if proxyURL != "" {
			parsedProxy, err := url.Parse(proxyURL)
			if err != nil || parsedProxy.Scheme == "" || parsedProxy.Host == "" {
				return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, redactSecrets("malformed proxy url", opts.Token, proxyURL))
			}
			transport.Proxy = http.ProxyURL(parsedProxy)
		}
		httpClient = &http.Client{
			Timeout:   timeout,
			Transport: transport,
		}
	}

	return &HTTPClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"),
		token:      strings.TrimSpace(opts.Token),
		username:   strings.TrimSpace(opts.Username),
		password:   strings.TrimSpace(opts.Password),
		proxyURL:   proxyURL,
		httpClient: httpClient,
		logger:     opts.Logger,
		loginPath:  normalizeEndpointPath(opts.LoginPath, DefaultLoginPath),
		healthPath: normalizeEndpointPath(opts.HealthPath, DefaultHealthPath),
		syncPath:   normalizeEndpointPath(opts.SyncPath, DefaultSyncPath),
		statusPath: normalizeEndpointPath(opts.StatusPath, DefaultStatusPath),
		probeCDN:   opts.ProbeCDN,
		nowFn:      nowFn,
	}, nil
}

func normalizeEndpointPath(raw, fallback string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return fallback
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func (c *HTTPClient) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.baseURL
}

func (c *HTTPClient) Configured() bool {
	return c != nil && c.baseURL != "" && (c.token != "" || (c.username != "" && c.password != ""))
}

// Health probes the real authenticated CMS endpoint (POST /api/auth/login when using
// username/password, followed by authenticated GET /api/account_115/list).
func (c *HTTPClient) Health(ctx context.Context) (*HealthResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	start := c.nowFn()
	data, statusCode, err := c.doRaw(ctx, http.MethodGet, c.healthPath, nil, true)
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
			Code    any    `json:"code"`
			OK      *bool  `json:"ok"`
			Success *bool  `json:"success"`
			Status  string `json:"status"`
			Version string `json:"version"`
			Message string `json:"message"`
			Msg     string `json:"msg"`
		}
		if json.Unmarshal(data, &raw) == nil {
			res.Status = strings.TrimSpace(raw.Status)
			res.Version = strings.TrimSpace(raw.Version)
			res.Message = strings.TrimSpace(raw.Message)
			if res.Message == "" {
				res.Message = strings.TrimSpace(raw.Msg)
			}
			if !isCMSCodeOK(raw.Code) {
				res.OK = false
			}
			if raw.OK != nil {
				res.OK = *raw.OK
			} else if raw.Success != nil {
				res.OK = *raw.Success
			}
		} else {
			res.Message = strings.TrimSpace(string(data))
		}
	}
	if !res.OK {
		return res, c.sanitizeError(fmt.Errorf("cms: health check reported unhealthy: %s", res.Message))
	}
	return res, nil
}

// ProbeSTRM validates a CMS .strm endpoint (e.g. :9527 -> HTTP 302 with Location)
// after safely encoding '[' and ']' in the URL path, and optionally checks the redirected
// 115 CDN URL with Range: bytes=0-1023 expecting HTTP 206.
func (c *HTTPClient) ProbeSTRM(ctx context.Context, strmURL string, opts ...ProbeOption) (*STRMProbeResult, error) {
	if c == nil {
		return nil, ErrNotConfigured
	}
	probeOpts := ProbeOptions{
		CheckCDN: c.probeCDN,
		CDNRange: DefaultCDNRange,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&probeOpts)
		}
	}
	if probeOpts.CDNRange == "" {
		probeOpts.CDNRange = DefaultCDNRange
	}

	encodedURL, err := encodeSTRMURL(c.baseURL, strmURL)
	if err != nil {
		return nil, c.sanitizeError(err)
	}

	// Build a shallow client copy that never follows redirects so we inspect the exact 302 status.
	noRedirectClient := *c.httpClient
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, encodedURL, nil)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cms: build strm probe request: %w", err))
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("X-API-Key", c.token)
	}

	start := c.nowFn()
	resp, err := noRedirectClient.Do(req)
	latency := c.nowFn().Sub(start).Milliseconds()
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cms: probe strm request failed: %w", err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	location := strings.TrimSpace(resp.Header.Get("Location"))
	res := &STRMProbeResult{
		URL:        strings.TrimSpace(strmURL),
		EncodedURL: encodedURL,
		StatusCode: resp.StatusCode,
		Location:   location,
		LatencyMS:  latency,
	}

	if resp.StatusCode != http.StatusFound {
		return res, c.sanitizeError(fmt.Errorf("%w: expected 302, got %d", ErrUnexpectedRedirect, resp.StatusCode))
	}
	if location == "" {
		return res, c.sanitizeError(fmt.Errorf("%w: 302 response missing Location header", ErrUnexpectedRedirect))
	}

	if !probeOpts.CheckCDN {
		return res, nil
	}

	cdnStart := c.nowFn()
	cdnReq, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return res, c.sanitizeError(fmt.Errorf("%w: invalid redirect url: %v", ErrCDNProbeFailed, err))
	}
	// Do not forward CMS token to external 115 CDN endpoints.
	cdnReq.Header.Set("Range", probeOpts.CDNRange)

	cdnResp, err := c.httpClient.Do(cdnReq)
	res.CDNChecked = true
	res.CDNLatencyMS = c.nowFn().Sub(cdnStart).Milliseconds()
	if err != nil {
		return res, c.sanitizeError(fmt.Errorf("%w: request error: %v", ErrCDNProbeFailed, err))
	}
	defer cdnResp.Body.Close()

	buf, _ := io.ReadAll(io.LimitReader(cdnResp.Body, defaultMaxCDNProbeBytes))
	res.CDNStatusCode = cdnResp.StatusCode
	res.ContentRange = strings.TrimSpace(cdnResp.Header.Get("Content-Range"))
	res.BytesRead = len(buf)
	res.CDNRangeOK = cdnResp.StatusCode == http.StatusPartialContent

	if !res.CDNRangeOK {
		return res, c.sanitizeError(fmt.Errorf("%w: expected 206, got %d", ErrCDNProbeFailed, cdnResp.StatusCode))
	}
	return res, nil
}

// TriggerSync asks CMS to synchronize a directory or full library via authenticated GET /api/sync/lift.
func (c *HTTPClient) TriggerSync(ctx context.Context, syncPath string) (*SyncResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	reqPath := c.syncPath
	if trimmed := strings.TrimSpace(syncPath); trimmed != "" {
		sep := "?"
		if strings.Contains(reqPath, "?") {
			sep = "&"
		}
		reqPath = reqPath + sep + "path=" + url.QueryEscape(trimmed)
	}

	data, _, err := c.doRaw(ctx, http.MethodGet, reqPath, nil, true)
	if err != nil {
		return nil, err
	}

	res := &SyncResult{
		OK:   true,
		Path: strings.TrimSpace(syncPath),
	}
	if len(bytes.TrimSpace(data)) > 0 {
		var raw struct {
			Code    any    `json:"code"`
			OK      *bool  `json:"ok"`
			Success *bool  `json:"success"`
			TaskID  string `json:"task_id"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Msg     string `json:"msg"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("cms: decode trigger sync response: %w", err))
		}
		res.TaskID = strings.TrimSpace(raw.TaskID)
		res.Status = strings.TrimSpace(raw.Status)
		res.Message = strings.TrimSpace(raw.Message)
		if res.Message == "" {
			res.Message = strings.TrimSpace(raw.Msg)
		}
		if res.Message == "" {
			res.Message = strings.TrimSpace(raw.Error)
		}
		if !isCMSCodeOK(raw.Code) {
			res.OK = false
		}
		if raw.OK != nil {
			res.OK = *raw.OK
		} else if raw.Success != nil {
			res.OK = *raw.Success
		}
		if !res.OK {
			return res, c.sanitizeError(fmt.Errorf("cms: trigger sync rejected: %s", res.Message))
		}
	}
	return res, nil
}

// QueryStatus queries the current CMS sync worker status.
func (c *HTTPClient) QueryStatus(ctx context.Context) (*SyncStatus, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	data, _, err := c.doRaw(ctx, http.MethodGet, c.statusPath, nil, true)
	if err != nil {
		return nil, err
	}

	var status SyncStatus
	status.OK = true
	if len(bytes.TrimSpace(data)) > 0 {
		var raw struct {
			OK          *bool  `json:"ok"`
			Success     *bool  `json:"success"`
			Running     bool   `json:"running"`
			State       string `json:"state"`
			Status      string `json:"status"`
			QueueSize   int    `json:"queue_size"`
			SyncedCount int64  `json:"synced_count"`
			LastSyncAt  string `json:"last_sync_at"`
			Version     string `json:"version"`
			Message     string `json:"message"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("cms: decode status response: %w", err))
		}
		status.Running = raw.Running
		status.State = strings.TrimSpace(raw.State)
		if status.State == "" {
			status.State = strings.TrimSpace(raw.Status)
		}
		status.QueueSize = raw.QueueSize
		status.SyncedCount = raw.SyncedCount
		status.LastSyncAt = strings.TrimSpace(raw.LastSyncAt)
		status.Version = strings.TrimSpace(raw.Version)
		status.Message = strings.TrimSpace(raw.Message)
		if raw.OK != nil {
			status.OK = *raw.OK
		} else if raw.Success != nil {
			status.OK = *raw.Success
		}
	}
	return &status, nil
}

// HDHiveProxy forwards a high-level HDHive operation to the CMS-owned credential
// gateway (/api/hdhive/proxy). CMS stays the sole owner of the OAuth token; the
// caller only passes an operation name and its payload.
func (c *HTTPClient) HDHiveProxy(ctx context.Context, operation string, payload map[string]any) (map[string]any, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	op := strings.TrimSpace(operation)
	if op == "" {
		return nil, fmt.Errorf("cms: hdhive proxy: operation is required")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	body := map[string]any{"operation": op, "payload": payload}
	data, _, err := c.doRaw(ctx, http.MethodPost, "/api/hdhive/proxy", body, true)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusPaymentRequired || isCMSInsufficientPointsBody(apiErr.Message)) {
			return nil, fmt.Errorf("%w: %w", ErrInsufficientPoints, err)
		}
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cms: decode hdhive proxy response: %w", err))
	}
	if cmsProxyPayloadFailed(out) {
		msg, code := cmsProxyErrorDetails(out)
		msg = c.sanitizeProxyField(msg, 200)
		code = c.sanitizeProxyField(code, 64)
		if msg == "" {
			msg = "hdhive proxy request failed"
		}
		if isCMSInsufficientPointsValue(out, 0, false) {
			if code != "" {
				return nil, fmt.Errorf("%w: hdhive %s: %s (%s)", ErrInsufficientPoints, op, msg, code)
			}
			return nil, fmt.Errorf("%w: hdhive %s: %s", ErrInsufficientPoints, op, msg)
		}
		if code != "" {
			return nil, fmt.Errorf("cms: hdhive %s: %s (%s)", op, msg, code)
		}
		return nil, fmt.Errorf("cms: hdhive %s: %s", op, msg)
	}
	return out, nil
}

func (c *HTTPClient) sanitizeProxyField(raw string, maxRunes int) string {
	clean := strings.TrimSpace(c.redactAllSecrets(raw))
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return clean
}

// cmsProxyPayloadFailed reports whether a 200 OK CMS proxy envelope represents
// an error, giving nested data failures and HTTP-402 codes strict priority over
// an outer success=true flag.
func cmsProxyPayloadFailed(out map[string]any) bool {
	if out == nil {
		return true
	}
	if ok, _ := out["success"].(bool); !ok {
		return true
	}
	if ok, exists := out["ok"].(bool); exists && !ok {
		return true
	}
	for _, key := range []string{"code", "status_code", "http_status", "http_code"} {
		if cmsScalarCode(out[key]) == "402" {
			return true
		}
	}
	if data, ok := out["data"].(map[string]any); ok {
		if v, exists := data["success"].(bool); exists && !v {
			return true
		}
		if v, exists := data["ok"].(bool); exists && !v {
			return true
		}
		for _, key := range []string{"code", "status_code", "http_status", "http_code"} {
			if cmsScalarCode(data[key]) == "402" {
				return true
			}
		}
		if errStr, ok := data["error"].(string); ok && strings.TrimSpace(errStr) != "" {
			return true
		}
		if errMap, ok := data["error"].(map[string]any); ok && len(errMap) > 0 {
			return true
		}
		if isCMSInsufficientPointsValue(data, 0, false) {
			return true
		}
	}
	return false
}

func cmsProxyErrorDetails(out map[string]any) (msg, code string) {
	return cmsProxyErrorDetailsDepth(out, 0)
}

func cmsProxyErrorDetailsDepth(out map[string]any, depth int) (msg, code string) {
	if out == nil || depth > 6 {
		return "", ""
	}
	// Prefer nested error/data details when outer success=true wraps an inner failure.
	for _, nestedKey := range []string{"error", "data"} {
		if sub, ok := out[nestedKey].(map[string]any); ok {
			subMsg, subCode := cmsProxyErrorDetailsDepth(sub, depth+1)
			if msg == "" {
				msg = subMsg
			}
			if code == "" {
				code = subCode
			}
		}
	}
	if msg == "" {
		for _, key := range []string{"message", "msg", "detail", "summary", "error"} {
			if s, ok := out[key].(string); ok && strings.TrimSpace(s) != "" {
				msg = strings.TrimSpace(s)
				break
			}
		}
	}
	if code == "" {
		for _, key := range []string{"code", "error_code", "err_code", "status_code", "http_status", "http_code", "status"} {
			if s := cmsScalarCode(out[key]); s != "" {
				code = s
				break
			}
		}
	}
	return msg, code
}

func cmsScalarCode(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case float64:
		if val == float64(int64(val)) {
			return fmt.Sprintf("%d", int64(val))
		}
	case int:
		return fmt.Sprintf("%d", val)
	case int64:
		return fmt.Sprintf("%d", val)
	case json.Number:
		return strings.TrimSpace(val.String())
	}
	return ""
}

func isCMSInsufficientPointsBody(body string) bool {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return false
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			return isCMSInsufficientPointsValue(parsed, 0, false)
		}
		return false
	}
	return isCMSInsufficientPointsText(trimmed)
}

func isCMSInsufficientPointsText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "insufficient_points") ||
		strings.Contains(lower, "insufficient points") ||
		strings.Contains(lower, "积分不足") ||
		strings.Contains(lower, "余额不足") ||
		strings.Contains(lower, "http 402") ||
		strings.Contains(lower, "status 402")
}

// isCMSInsufficientPointsValue inspects only explicit error/status fields so
// unrelated fields (such as media titles) cannot trigger false positives.
func isCMSInsufficientPointsValue(value any, depth int, inErrorField bool) bool {
	if value == nil || depth > 8 {
		return false
	}
	switch v := value.(type) {
	case string:
		return inErrorField && isCMSInsufficientPointsText(v)
	case map[string]any:
		for key, child := range v {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "code", "error_code", "err_code", "status", "status_code", "http_status", "http_code":
				if cmsScalarCode(child) == "402" {
					return true
				}
				if s, ok := child.(string); ok && isCMSInsufficientPointsText(s) {
					return true
				}
			case "error", "err", "message", "msg", "detail", "details", "summary", "reason", "error_message", "err_msg":
				if s, ok := child.(string); ok && isCMSInsufficientPointsText(s) {
					return true
				}
				if isCMSInsufficientPointsValue(child, depth+1, true) {
					return true
				}
			case "data", "raw_result", "result", "results", "errors":
				if isCMSInsufficientPointsValue(child, depth+1, inErrorField) {
					return true
				}
			}
		}
	case []any:
		for _, child := range v {
			if isCMSInsufficientPointsValue(child, depth+1, inErrorField) {
				return true
			}
		}
	}
	return false
}

// HDHiveInfo returns the CMS-owned RE0 account snapshot
// (GET /api/hdhive/info → {code:200, data:{nickname,username,points,level,...}}).
// The gateway response wraps the account in a `data` object; we return that
// object flattened so callers can map its fields directly.
func (c *HTTPClient) HDHiveInfo(ctx context.Context) (map[string]any, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	raw, _, err := c.doRaw(ctx, http.MethodGet, "/api/hdhive/info", nil, true)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cms: decode hdhive info response: %w", err))
	}
	if code, ok := out["code"].(float64); ok && int(code) != 200 {
		msg, _ := out["message"].(string)
		if strings.TrimSpace(msg) == "" {
			msg = "hdhive account info request failed"
		}
		return nil, fmt.Errorf("cms: hdhive info: %s (%d)", msg, int(code))
	}
	if success, ok := out["success"].(bool); ok && !success {
		msg, _ := out["message"].(string)
		if strings.TrimSpace(msg) == "" {
			msg = "hdhive account info request failed"
		}
		return nil, fmt.Errorf("cms: hdhive info: %s", msg)
	}
	if data, ok := out["data"].(map[string]any); ok && len(data) > 0 {
		return data, nil
	}
	return out, nil
}

func (c *HTTPClient) doRaw(ctx context.Context, method, path string, body any, withAuth bool) ([]byte, int, error) {
	var rawBody []byte
	if body != nil {
		var err error
		rawBody, err = json.Marshal(body)
		if err != nil {
			return nil, 0, c.sanitizeError(fmt.Errorf("cms: marshal request body: %w", err))
		}
	}

	canRelogin := withAuth && c.token == "" && c.username != "" && c.password != ""
	maxAttempts := 1
	if canRelogin {
		maxAttempts = 2
	}

	fullURL := c.baseURL + path
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var bearer string
		if withAuth {
			var tErr error
			bearer, tErr = c.resolveBearerToken(ctx, attempt > 0)
			if tErr != nil {
				return nil, 0, tErr
			}
		}

		var reader io.Reader
		if rawBody != nil {
			reader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
		if err != nil {
			return nil, 0, c.sanitizeError(fmt.Errorf("cms: build request: %w", err))
		}
		req.Header.Set("Accept", "application/json")
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if withAuth && bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
			if c.token != "" {
				req.Header.Set("X-API-Key", bearer)
			}
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, 0, c.sanitizeError(fmt.Errorf("cms %s %s: %w", method, path, err))
		}

		if resp.StatusCode == http.StatusUnauthorized && canRelogin && attempt == 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
			_ = resp.Body.Close()
			c.clearCachedToken()
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
			_ = resp.Body.Close()
			return nil, resp.StatusCode, &APIError{
				StatusCode: resp.StatusCode,
				Method:     method,
				Path:       path,
				Message:    c.redactAllSecrets(string(errBody)),
				token:      c.token,
			}
		}

		data, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseBytes))
		_ = resp.Body.Close()
		if err != nil {
			return nil, resp.StatusCode, c.sanitizeError(fmt.Errorf("cms: read response body: %w", err))
		}
		return data, resp.StatusCode, nil
	}
	return nil, http.StatusUnauthorized, c.sanitizeError(errors.New("cms: authentication failed after retry"))
}

func (c *HTTPClient) clearCachedToken() {
	c.authMu.Lock()
	c.cachedToken = ""
	c.authMu.Unlock()
}

func (c *HTTPClient) resolveBearerToken(ctx context.Context, forceRefresh bool) (string, error) {
	if c.token != "" {
		return c.token, nil
	}
	if c.username == "" || c.password == "" {
		return "", ErrNotConfigured
	}

	c.authMu.Lock()
	defer c.authMu.Unlock()
	if !forceRefresh && c.cachedToken != "" {
		return c.cachedToken, nil
	}

	loginPayload, err := json.Marshal(map[string]string{
		"username": c.username,
		"password": c.password,
	})
	if err != nil {
		return "", c.sanitizeErrorWithCached(fmt.Errorf("cms: marshal login body: %w", err), c.cachedToken)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+c.loginPath, bytes.NewReader(loginPayload))
	if err != nil {
		return "", c.sanitizeErrorWithCached(fmt.Errorf("cms: build login request: %w", err), c.cachedToken)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", c.sanitizeErrorWithCached(fmt.Errorf("cms POST %s: %w", c.loginPath, err), c.cachedToken)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
		return "", &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodPost,
			Path:       c.loginPath,
			Message:    c.redactAllSecretsWithCached(string(errBody), c.cachedToken),
			token:      c.token,
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseBytes))
	if err != nil {
		return "", c.sanitizeErrorWithCached(fmt.Errorf("cms: read login response: %w", err), c.cachedToken)
	}

	var parsed struct {
		Code  any    `json:"code"`
		Token string `json:"token"`
		Data  struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", c.sanitizeErrorWithCached(fmt.Errorf("cms: decode login response: %w", err), c.cachedToken)
	}
	if !isCMSCodeOK(parsed.Code) {
		return "", c.sanitizeErrorWithCached(errors.New("cms: login rejected by upstream"), c.cachedToken)
	}
	tok := strings.TrimSpace(parsed.Data.Token)
	if tok == "" {
		tok = strings.TrimSpace(parsed.Token)
	}
	if tok == "" {
		return "", c.sanitizeErrorWithCached(errors.New("cms: login response contained no token"), c.cachedToken)
	}
	c.cachedToken = tok
	return tok, nil
}

func isCMSCodeOK(code any) bool {
	if code == nil {
		return true
	}
	switch v := code.(type) {
	case float64:
		iv := int(v)
		return iv == 0 || iv == 200
	case int:
		return v == 0 || v == 200
	case string:
		s := strings.TrimSpace(v)
		return s == "" || s == "0" || s == "200"
	default:
		return true
	}
}

// encodeSTRMURL resolves relative paths against baseURL and ensures '[' and ']' in path/query
// are percent-encoded (%5B / %5D) without altering IPv6 hosts or double-encoding existing escapes.
func encodeSTRMURL(baseURL, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: strm url is required", ErrInvalidArgument)
	}
	if !strings.Contains(trimmed, "://") {
		if strings.HasPrefix(trimmed, "/") && baseURL != "" {
			trimmed = strings.TrimRight(baseURL, "/") + trimmed
		} else {
			return "", fmt.Errorf("%w: strm url must be absolute", ErrInvalidArgument)
		}
	}

	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%w: invalid strm url", ErrInvalidArgument)
	}

	escapedPath := u.EscapedPath()
	if escapedPath != "" {
		escapedPath = strings.ReplaceAll(escapedPath, "[", "%5B")
		escapedPath = strings.ReplaceAll(escapedPath, "]", "%5D")
		u.RawPath = escapedPath
	}
	if u.RawQuery != "" {
		u.RawQuery = strings.ReplaceAll(strings.ReplaceAll(u.RawQuery, "[", "%5B"), "]", "%5D")
	}
	return u.String(), nil
}

func (c *HTTPClient) redactAllSecrets(msg string) string {
	c.authMu.Lock()
	cached := c.cachedToken
	c.authMu.Unlock()
	return c.redactAllSecretsWithCached(msg, cached)
}

func (c *HTTPClient) redactAllSecretsWithCached(msg, cached string) string {
	clean := redactSecrets(msg, c.token, c.proxyURL)
	if c.password != "" {
		clean = redactSecrets(clean, c.password, "")
	}
	if cached != "" {
		clean = redactSecrets(clean, cached, "")
	}
	return clean
}

func (c *HTTPClient) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	c.authMu.Lock()
	cached := c.cachedToken
	c.authMu.Unlock()
	return c.sanitizeErrorWithCached(err, cached)
}

func (c *HTTPClient) sanitizeErrorWithCached(err error, cached string) error {
	if err == nil {
		return nil
	}
	clean := c.redactAllSecretsWithCached(err.Error(), cached)
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return err
	}
	// Preserve sentinel errors when wrapped via fmt.Errorf("%w", ...).
	for _, sentinel := range []error{ErrNotConfigured, ErrInvalidArgument, ErrInvalidProxyURL, ErrUnexpectedRedirect, ErrCDNProbeFailed, context.Canceled, context.DeadlineExceeded} {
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
