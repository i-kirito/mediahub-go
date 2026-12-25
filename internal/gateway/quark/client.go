package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultBaseURL         = "https://drive-pc.quark.cn"
	DefaultTimeout         = 20 * time.Second
	DefaultUserAgent       = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	DefaultReferer         = "https://pan.quark.cn/"
	defaultMaxResponseByte = 8 << 20 // 8 MiB
	defaultMaxErrorBytes   = 4096
)

var (
	// ErrNotConfigured indicates the Quark cookie is missing.
	ErrNotConfigured = errors.New("quark: client not configured")
	// ErrInvalidArgument indicates missing or malformed request/share parameters.
	ErrInvalidArgument = errors.New("quark: invalid argument")
	// ErrInvalidProxyURL indicates a malformed proxy URL.
	ErrInvalidProxyURL = errors.New("quark: invalid proxy url")
	// ErrInvalidShareURL indicates a malformed or non-Quark share URL.
	ErrInvalidShareURL = errors.New("quark: invalid share url")

	reSharePath     = regexp.MustCompile(`(?i)(?:https?://)?(?:pan|drive)\.quark\.cn/s/([A-Za-z0-9_-]+)`)
	rePasscodeText  = regexp.MustCompile(`(?i)(?:提取码|密码|pwd|passcode|password)\s*[:：=]?\s*([A-Za-z0-9]{4,8})`)
	reCookieSecrets = regexp.MustCompile(`(?i)\b(__pus|__puus|__kp|__kps|__kt|b-user-id|ctoken|PHPSESSID|session_id|Cookie|Set-Cookie)\s*[:=]\s*([^\s;,"'&]+)`)
)

// Client defines the Quark Drive gateway interface.
type Client interface {
	Configured() bool
	DryRun() bool
	ParseShareURL(rawURL string) (pwdID string, passcode string, err error)
	GetShareFiles(ctx context.Context, pwdID, passcode string) (*ShareFilesResult, error)
	CheckQuota(ctx context.Context) (*QuotaInfo, error)
	SaveShare(ctx context.Context, req SaveShareRequest) (*SaveShareResult, error)
}

// Options configures a Quark Drive HTTPClient.
type Options struct {
	Cookie     string
	BaseURL    string
	ProxyURL   string
	Timeout    time.Duration
	HTTPClient *http.Client
	DryRun     *bool // nil defaults to true (zero outbound mutations for SaveShare)
	UserAgent  string
	Logger     *logx.Logger
}

// HTTPClient wraps Quark Drive HTTP operations with DryRun-by-default mutation protection
// and strict Cookie redaction in all returned errors.
type HTTPClient struct {
	cookieMu   sync.RWMutex
	cookie     string
	baseURL    string
	proxyURL   string
	httpClient *http.Client
	dryRun     bool
	userAgent  string
	logger     *logx.Logger
}

var _ Client = (*HTTPClient)(nil)

// NewClient constructs a Quark gateway client with Stage 0 compatible signature.
// Mutating operations default to DryRun=true unless overridden via NewClientWithOptions.
func NewClient(cookie string) *HTTPClient {
	c, _ := NewClientWithOptions(Options{
		Cookie: cookie,
	})
	return c
}

// NewClientWithOptions constructs a Quark gateway client with custom baseURL, proxy, timeout, and DryRun policy.
func NewClientWithOptions(opts Options) (*HTTPClient, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ua := strings.TrimSpace(opts.UserAgent)
	if ua == "" {
		ua = DefaultUserAgent
	}

	proxyURL := strings.TrimSpace(opts.ProxyURL)
	httpClient := opts.HTTPClient
	if httpClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if proxyURL != "" {
			parsedProxy, err := url.Parse(proxyURL)
			if err != nil || parsedProxy.Scheme == "" || parsedProxy.Host == "" {
				return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, redactCookieSecrets("malformed proxy url", opts.Cookie, proxyURL))
			}
			tr.Proxy = http.ProxyURL(parsedProxy)
		}
		httpClient = &http.Client{
			Timeout:   timeout,
			Transport: tr,
		}
	}

	dryRun := true
	if opts.DryRun != nil {
		dryRun = *opts.DryRun
	}

	return &HTTPClient{
		cookie:     strings.TrimSpace(opts.Cookie),
		baseURL:    baseURL,
		proxyURL:   proxyURL,
		httpClient: httpClient,
		dryRun:     dryRun,
		userAgent:  ua,
		logger:     opts.Logger,
	}, nil
}

func (c *HTTPClient) currentCookie() string {
	if c == nil {
		return ""
	}
	c.cookieMu.RLock()
	defer c.cookieMu.RUnlock()
	return c.cookie
}

// SetCookie updates the active Quark cookie at runtime in a concurrency-safe manner.
func (c *HTTPClient) SetCookie(cookie string) {
	if c == nil {
		return
	}
	c.cookieMu.Lock()
	c.cookie = strings.TrimSpace(cookie)
	c.cookieMu.Unlock()
}

// Configured reports whether a non-empty Quark cookie is configured.
func (c *HTTPClient) Configured() bool {
	return c != nil && c.currentCookie() != ""
}

// DryRun reports whether client-wide DryRun mode is active.
func (c *HTTPClient) DryRun() bool {
	return c == nil || c.dryRun
}

// ParseShareURL extracts pwd_id and optional passcode from a Quark share URL or share text snippet.
func ParseShareURL(rawURL string) (pwdID string, passcode string, err error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: empty share url", ErrInvalidShareURL)
	}

	if m := reSharePath.FindStringSubmatch(trimmed); len(m) >= 2 {
		pwdID = strings.TrimSpace(m[1])
	}

	// Parse URL query params if a valid URL token is present.
	urlCandidate := trimmed
	if fields := strings.Fields(trimmed); len(fields) > 0 {
		for _, f := range fields {
			if strings.Contains(f, "quark.cn/s/") {
				urlCandidate = f
				break
			}
		}
	}
	if !strings.Contains(urlCandidate, "://") && strings.Contains(urlCandidate, "quark.cn/") {
		urlCandidate = "https://" + urlCandidate
	}
	if u, parseErr := url.Parse(urlCandidate); parseErr == nil && u.Host != "" {
		host := strings.ToLower(u.Hostname())
		if host != "pan.quark.cn" && host != "drive.quark.cn" && !strings.HasSuffix(host, ".quark.cn") {
			return "", "", fmt.Errorf("%w: unsupported host %q", ErrInvalidShareURL, host)
		}
		if pwdID == "" {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			for i, p := range parts {
				if p == "s" && i+1 < len(parts) {
					pwdID = strings.TrimSpace(parts[i+1])
					break
				}
			}
		}
		q := u.Query()
		passcode = firstNonEmpty(q.Get("pwd"), q.Get("passcode"), q.Get("password"))
	}

	if passcode == "" {
		// Strip the URL itself before matching text-based passcode patterns so pwd_id isn't misread.
		withoutURL := reSharePath.ReplaceAllString(trimmed, " ")
		if pm := rePasscodeText.FindStringSubmatch(withoutURL); len(pm) >= 2 {
			passcode = strings.TrimSpace(pm[1])
		}
	}

	pwdID = strings.Trim(pwdID, "/?#")
	if pwdID == "" {
		return "", "", fmt.Errorf("%w: missing share pwd_id", ErrInvalidShareURL)
	}
	return pwdID, passcode, nil
}

// ParseShareURL delegates to the package-level ParseShareURL helper.
func (c *HTTPClient) ParseShareURL(rawURL string) (string, string, error) {
	return ParseShareURL(rawURL)
}

// GetShareFiles resolves a Quark share's stoken and lists its top-level entries.
func (c *HTTPClient) GetShareFiles(ctx context.Context, pwdID, passcode string) (*ShareFilesResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	pwdID = strings.TrimSpace(pwdID)
	passcode = strings.TrimSpace(passcode)
	if pwdID == "" {
		return nil, fmt.Errorf("%w: pwd_id is required", ErrInvalidArgument)
	}

	tokenPayload := map[string]any{
		"pwd_id":   pwdID,
		"passcode": passcode,
	}
	tokenQuery := url.Values{}
	tokenQuery.Set("pr", "ucpro")
	tokenQuery.Set("fr", "pc")

	tokenBody, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/share/sharepage/token", tokenQuery, tokenPayload)
	if err != nil {
		return nil, err
	}

	var tokenResp struct {
		Status  int    `json:"status"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Stoken string `json:"stoken"`
			Title  string `json:"title"`
		} `json:"data"`
	}
	if err := json.Unmarshal(tokenBody, &tokenResp); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark: decode token response: %w", err))
	}
	if err := checkAPIStatus(http.MethodPost, "/1/clouddrive/share/sharepage/token", tokenResp.Status, tokenResp.Code, tokenResp.Message, c.currentCookie(), c.proxyURL); err != nil {
		return nil, err
	}
	if strings.TrimSpace(tokenResp.Data.Stoken) == "" {
		return nil, c.sanitizeError(errors.New("quark: missing stoken in share token response"))
	}

	detailQuery := url.Values{}
	detailQuery.Set("pr", "ucpro")
	detailQuery.Set("fr", "pc")
	detailQuery.Set("pwd_id", pwdID)
	detailQuery.Set("stoken", tokenResp.Data.Stoken)
	detailQuery.Set("pdir_fid", "0")
	detailQuery.Set("force", "0")
	detailQuery.Set("_page", "1")
	detailQuery.Set("_size", "100")
	detailQuery.Set("_sort", "file_type:asc,updated_at:desc")

	detailBody, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/share/sharepage/detail", detailQuery, nil)
	if err != nil {
		return nil, err
	}

	var detailResp struct {
		Status  int    `json:"status"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Share struct {
				Title string `json:"title"`
			} `json:"share"`
			List []struct {
				FID           string `json:"fid"`
				FileName      string `json:"file_name"`
				ParentFID     string `json:"pdir_fid"`
				Size          int64  `json:"size"`
				Dir           bool   `json:"dir"`
				FileType      int    `json:"file_type"`
				ShareFIDToken string `json:"share_fid_token"`
				FormatType    string `json:"format_type"`
				UpdatedAt     int64  `json:"updated_at"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(detailBody, &detailResp); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark: decode share detail response: %w", err))
	}
	if err := checkAPIStatus(http.MethodGet, "/1/clouddrive/share/sharepage/detail", detailResp.Status, detailResp.Code, detailResp.Message, c.currentCookie(), c.proxyURL); err != nil {
		return nil, err
	}

	files := make([]ShareFile, 0, len(detailResp.Data.List))
	for _, item := range detailResp.Data.List {
		files = append(files, ShareFile{
			FID:           strings.TrimSpace(item.FID),
			FileName:      strings.TrimSpace(item.FileName),
			ParentFID:     strings.TrimSpace(item.ParentFID),
			Size:          item.Size,
			IsDir:         item.Dir || item.FileType == 0,
			ShareFIDToken: strings.TrimSpace(item.ShareFIDToken),
			FormatType:    strings.TrimSpace(item.FormatType),
			UpdatedAt:     item.UpdatedAt,
		})
	}

	title := firstNonEmpty(detailResp.Data.Share.Title, tokenResp.Data.Title)
	return &ShareFilesResult{
		PwdID:  pwdID,
		Stoken: strings.TrimSpace(tokenResp.Data.Stoken),
		Title:  title,
		Files:  files,
	}, nil
}

// CheckQuota fetches Quark account storage capacity and usage.
func (c *HTTPClient) CheckQuota(ctx context.Context) (*QuotaInfo, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	q := url.Values{}
	q.Set("pr", "ucpro")
	q.Set("fr", "pc")
	q.Set("fetch_subscribe", "true")
	q.Set("_ch", "home")
	q.Set("fetch_identity", "true")

	body, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/member", q, nil)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Status  int    `json:"status"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			TotalCapacity int64  `json:"total_capacity"`
			UseCapacity   int64  `json:"use_capacity"`
			MemberType    string `json:"member_type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark: decode quota response: %w", err))
	}
	if err := checkAPIStatus(http.MethodGet, "/1/clouddrive/member", resp.Status, resp.Code, resp.Message, c.currentCookie(), c.proxyURL); err != nil {
		return nil, err
	}

	remain := resp.Data.TotalCapacity - resp.Data.UseCapacity
	if remain < 0 {
		remain = 0
	}
	var usedPct float64
	if resp.Data.TotalCapacity > 0 {
		usedPct = (float64(resp.Data.UseCapacity) / float64(resp.Data.TotalCapacity)) * 100.0
	}
	return &QuotaInfo{
		TotalBytes:  resp.Data.TotalCapacity,
		UsedBytes:   resp.Data.UseCapacity,
		RemainBytes: remain,
		UsedPercent: usedPct,
		MemberType:  strings.TrimSpace(resp.Data.MemberType),
	}, nil
}

// SaveShare saves shared Quark files to TargetDirID.
// By default (c.DryRun() == true or req.DryRun == nil or *req.DryRun == true), zero outbound HTTP requests are sent.
func (c *HTTPClient) SaveShare(ctx context.Context, req SaveShareRequest) (*SaveShareResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	pwdID := strings.TrimSpace(req.PwdID)
	passcode := strings.TrimSpace(req.Passcode)
	if pwdID == "" && strings.TrimSpace(req.ShareURL) != "" {
		parsedPwd, parsedPass, err := ParseShareURL(req.ShareURL)
		if err != nil {
			return nil, err
		}
		pwdID = parsedPwd
		if passcode == "" {
			passcode = parsedPass
		}
	}
	if pwdID == "" {
		return nil, fmt.Errorf("%w: pwd_id or share_url is required", ErrInvalidArgument)
	}

	targetDirID := strings.TrimSpace(req.TargetDirID)
	if targetDirID == "" {
		targetDirID = "0"
	}

	fileIDs := cleanNonEmpty(req.FileIDs)
	fidTokens := cleanNonEmpty(req.FIDTokens)

	// Default zero outbound when client DryRun is enabled OR request DryRun is omitted/true.
	effectiveDryRun := c.dryRun || req.DryRun == nil || *req.DryRun
	if effectiveDryRun {
		return &SaveShareResult{
			OK:          true,
			DryRun:      true,
			PwdID:       pwdID,
			TargetDirID: targetDirID,
			FileIDs:     fileIDs,
			SavedCount:  len(fileIDs),
			Message:     "dry-run: zero outbound requests sent",
		}, nil
	}

	stoken := strings.TrimSpace(req.Stoken)
	if stoken == "" || len(fileIDs) == 0 || len(fidTokens) == 0 {
		shareRes, err := c.GetShareFiles(ctx, pwdID, passcode)
		if err != nil {
			return nil, err
		}
		if stoken == "" {
			stoken = shareRes.Stoken
		}
		if len(fileIDs) == 0 {
			for _, f := range shareRes.Files {
				if f.FID != "" {
					fileIDs = append(fileIDs, f.FID)
					fidTokens = append(fidTokens, f.ShareFIDToken)
				}
			}
		} else if len(fidTokens) == 0 {
			tokenByID := make(map[string]string, len(shareRes.Files))
			for _, f := range shareRes.Files {
				tokenByID[f.FID] = f.ShareFIDToken
			}
			for _, id := range fileIDs {
				fidTokens = append(fidTokens, tokenByID[id])
			}
		}
	}
	if len(fileIDs) == 0 {
		return nil, fmt.Errorf("%w: no share files available to save", ErrInvalidArgument)
	}

	q := url.Values{}
	q.Set("pr", "ucpro")
	q.Set("fr", "pc")

	payload := map[string]any{
		"fid_list":       fileIDs,
		"fid_token_list": fidTokens,
		"to_pdir_fid":    targetDirID,
		"pwd_id":         pwdID,
		"stoken":         stoken,
		"pdir_fid":       "0",
		"scene":          "link",
	}
	body, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/share/sharepage/save", q, payload)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Status  int    `json:"status"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			TaskID string `json:"task_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark: decode save response: %w", err))
	}
	if err := checkAPIStatus(http.MethodPost, "/1/clouddrive/share/sharepage/save", resp.Status, resp.Code, resp.Message, c.currentCookie(), c.proxyURL); err != nil {
		return nil, err
	}

	return &SaveShareResult{
		OK:          true,
		DryRun:      false,
		PwdID:       pwdID,
		TaskID:      strings.TrimSpace(resp.Data.TaskID),
		TargetDirID: targetDirID,
		FileIDs:     fileIDs,
		SavedCount:  len(fileIDs),
		Message:     firstNonEmpty(resp.Message, "saved"),
	}, nil
}

func (c *HTTPClient) doJSON(ctx context.Context, method, path string, query url.Values, payload any) ([]byte, error) {
	fullURL := c.baseURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}

	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, c.sanitizeError(fmt.Errorf("quark: marshal payload: %w", err))
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark: build request: %w", err))
	}
	cookie := c.currentCookie()
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Referer", DefaultReferer)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark %s %s: %w", method, path, err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseByte))
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("quark %s %s: read body: %w", method, path, err))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > defaultMaxErrorBytes {
			snippet = snippet[:defaultMaxErrorBytes]
		}
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Method:     method,
			Path:       path,
			Message:    snippet,
			cookie:     cookie,
			proxyURL:   c.proxyURL,
		}
	}
	return body, nil
}

func checkAPIStatus(method, path string, status, code int, msg, cookie, proxyURL string) error {
	if (status == 0 || status == 200) && code == 0 {
		return nil
	}
	return &APIError{
		StatusCode: status,
		Code:       code,
		Method:     method,
		Path:       path,
		Message:    msg,
		cookie:     cookie,
		proxyURL:   proxyURL,
	}
}

func (c *HTTPClient) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	clean := redactCookieSecrets(err.Error(), c.currentCookie(), c.proxyURL)
	for _, sentinel := range []error{ErrNotConfigured, ErrInvalidArgument, ErrInvalidProxyURL, ErrInvalidShareURL, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, sentinel) {
			return fmt.Errorf("%w: %s", sentinel, strings.TrimPrefix(clean, sentinel.Error()+": "))
		}
	}
	return errors.New(clean)
}

func redactCookieSecrets(s, cookie, proxyURL string) string {
	out := s
	if cookie != "" {
		out = strings.ReplaceAll(out, cookie, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(cookie), logx.RedactedValue)
		for _, part := range strings.Split(cookie, ";") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) != 2 {
				continue
			}
			val := strings.TrimSpace(kv[1])
			if len(val) >= 4 {
				out = strings.ReplaceAll(out, val, logx.RedactedValue)
				out = strings.ReplaceAll(out, url.QueryEscape(val), logx.RedactedValue)
			}
		}
	}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				out = strings.ReplaceAll(out, pass, logx.RedactedValue)
			}
		}
	}
	out = reCookieSecrets.ReplaceAllString(out, "${1}="+logx.RedactedValue)
	return logx.RedactInlineSecrets(out)
}

func cleanNonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
