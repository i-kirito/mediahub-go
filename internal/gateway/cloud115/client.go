package cloud115

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

const (
	DefaultBaseURL         = "https://webapi.115.com"
	DefaultTimeout         = 20 * time.Second
	DefaultUserAgent       = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	DefaultOfflineBaseURL  = "https://115.com"
	defaultMaxResponseByte = 8 << 20 // 8 MiB
	defaultMaxErrorBytes   = 4096
)

var (
	// ErrNotConfigured indicates the 115 cookie is missing.
	ErrNotConfigured = errors.New("cloud115: client not configured")
	// ErrOfflineNotSubmitted means the request was never sent or 115 explicitly rejected it.
	ErrOfflineNotSubmitted = errors.New("cloud115: offline task was not submitted")
	// ErrOfflineRequestNotSent identifies failures before the offline add request was sent.
	ErrOfflineRequestNotSent = fmt.Errorf("%w: add request was not sent", ErrOfflineNotSubmitted)
	// ErrOfflineQuotaExhausted means 115 reported that offline-task quota is unavailable.
	ErrOfflineQuotaExhausted = errors.New("cloud115: offline task quota exhausted")
	// ErrOfflineTaskAlreadyExists indicates 115 reported the offline task already exists on the account.
	ErrOfflineTaskAlreadyExists = errors.New("cloud115: offline task already exists")
	// ErrInvalidArgument indicates missing or malformed request parameters.
	ErrInvalidArgument = errors.New("cloud115: invalid argument")
	// ErrInvalidProxyURL indicates a malformed proxy URL.
	ErrInvalidProxyURL = errors.New("cloud115: invalid proxy url")
	// ErrRiskControl indicates 115 returned a rate-limit or anti-bot risk-control signal.
	ErrRiskControl = errors.New("cloud115: risk control triggered")
	// ErrShareReceiveNotStarted means the transfer ended while waiting for a throttle slot.
	ErrShareReceiveNotStarted = errors.New("cloud115: share receive not sent")

	reCookiePairs = regexp.MustCompile(`(?i)\b(UID|CID|SEID|KID|PHPSESSID|acw_tc|115_lang)=([^;\s,"'&]+)`)

	// 115 Web 离线下载端点（在 115.com 域名下，与 baseURL 使用的 webapi.115.com 不同）。
	offlineSpacePath = "/?ct=offline&ac=space"
	offlineAddPath   = "/web/lixian/?ct=lixian&ac=add_task_url"

	// ed2kFileRE 匹配完整 ed2k 文件链接（哈希允许大小写十六进制）。
	ed2kFileRE = regexp.MustCompile(`ed2k://\|file\|[^|\r\n]+\|\d+\|[0-9a-fA-F]{32}\|(?:[^|\r\n]*\|)*/`)
)

// Client defines the 115 Cloud Drive gateway interface.
// Every mutating / transfer call MUST acquire a slot from the anti-risk BatchThrottle.
type Client interface {
	Configured() bool
	DryRun() bool
	AcquireBatchSlot(ctx context.Context) error
	ThrottleStats() throttle.Stats
	ListFolders(ctx context.Context, cid string) ([]Folder, error)
	ListFiles(ctx context.Context, cid string, limit int) ([]FileEntry, error)
	SearchFiles(ctx context.Context, keyword string, cid string) ([]FileEntry, error)
	CheckQuota(ctx context.Context) (*QuotaInfo, error)
	SafeMove(ctx context.Context, req MoveRequest) (*MoveResult, error)
	SafeDelete(ctx context.Context, req DeleteRequest) (*DeleteResult, error)
	TransferShare(ctx context.Context, req TransferShareRequest) (*TransferShareResult, error)
	CreateOfflineTask(ctx context.Context, req OfflineTaskRequest) (*OfflineTaskResult, error)
	GetShareSnap(ctx context.Context, req ShareSnapRequest) (*ShareSnapResult, error)
	CreateFolder(ctx context.Context, name, parentCID string) (string, error)
	GetVideoPlayInfo(ctx context.Context, pickCode string) (*VideoPlayInfo, error)
}

// Options configures a 115 HTTPClient with anti-risk BatchThrottle and optional DryRun mode.
type Options struct {
	Cookie   string
	Throttle *throttle.BatchThrottle
	BaseURL  string
	// ProBaseURL is the base URL for 115 proapi endpoints such as /app/chrome/downurl (default https://proapi.115.com).
	ProBaseURL string
	// OfflineBaseURL is the base URL for the 115 Web offline endpoints (default https://115.com).
	OfflineBaseURL string
	ProxyURL       string
	Timeout        time.Duration
	HTTPClient     *http.Client
	DryRun         bool
	UserAgent      string
	Logger         *logx.Logger
}

// HTTPClient wraps 115 Cloud access with mandatory anti-risk batch throttling,
// DryRun zero-outbound mode, and strict Cookie redaction.
type HTTPClient struct {
	cookieMu          sync.RWMutex
	cookie            string
	throttle          *throttle.BatchThrottle
	baseURL           string
	proBaseURL        string
	offlineBaseURL    string
	proxyURL          string
	httpClient        *http.Client
	dryRun            bool
	userAgent         string
	logger            *logx.Logger
	m115RSAOverride   *m115RSAParams
	onTransferSuccess func(source string)
}

func (c *HTTPClient) m115RSAParams() m115RSAParams {
	if c != nil && c.m115RSAOverride != nil {
		return *c.m115RSAOverride
	}
	return defaultM115RSA
}

var _ Client = (*HTTPClient)(nil)

// NewClient constructs a 115 gateway client paired with a BatchThrottle (Stage 0 compatible signature).
func NewClient(cookie string, bt *throttle.BatchThrottle) *HTTPClient {
	c, _ := NewClientWithOptions(Options{
		Cookie:   cookie,
		Throttle: bt,
	})
	return c
}

// NewClientWithOptions constructs a 115 gateway client with DryRun, custom baseURL, proxy, and BatchThrottle.
func NewClientWithOptions(opts Options) (*HTTPClient, error) {
	bt := opts.Throttle
	if bt == nil {
		bt = throttle.NewBatchThrottle(throttle.Config{})
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	proBaseURL := strings.TrimRight(strings.TrimSpace(opts.ProBaseURL), "/")
	if proBaseURL == "" {
		if opts.BaseURL != "" && baseURL != DefaultBaseURL {
			proBaseURL = baseURL
		} else {
			proBaseURL = DefaultProBaseURL
		}
	}
	offlineBaseURL := strings.TrimRight(strings.TrimSpace(opts.OfflineBaseURL), "/")
	if offlineBaseURL == "" {
		offlineBaseURL = DefaultOfflineBaseURL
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

	return &HTTPClient{
		cookie:         strings.TrimSpace(opts.Cookie),
		throttle:       bt,
		baseURL:        baseURL,
		proBaseURL:     proBaseURL,
		offlineBaseURL: offlineBaseURL,
		proxyURL:       proxyURL,
		httpClient:     httpClient,
		dryRun:         opts.DryRun,
		userAgent:      ua,
		logger:         opts.Logger,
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

// SetCookie updates the active 115 cookie at runtime in a concurrency-safe manner.
func (c *HTTPClient) SetCookie(cookie string) {
	if c == nil {
		return
	}
	c.cookieMu.Lock()
	c.cookie = strings.TrimSpace(cookie)
	c.cookieMu.Unlock()
}

func (c *HTTPClient) Configured() bool {
	return c != nil && c.currentCookie() != ""
}

func (c *HTTPClient) DryRun() bool {
	return c != nil && c.dryRun
}

func (c *HTTPClient) AcquireBatchSlot(ctx context.Context) error {
	if c == nil || c.throttle == nil {
		return nil
	}
	return c.throttle.Acquire(ctx)
}

func (c *HTTPClient) ThrottleStats() throttle.Stats {
	if c == nil || c.throttle == nil {
		return throttle.Stats{}
	}
	return c.throttle.Snapshot()
}

// RecordRiskError trips the injected BatchThrottle circuit breaker with a cookie-redacted reason.
func (c *HTTPClient) RecordRiskError(retryAfter time.Duration, reason string) time.Duration {
	if c == nil || c.throttle == nil {
		return 0
	}
	return c.throttle.RecordRateLimit(retryAfter, redactCookieSecrets(reason, c.currentCookie(), c.proxyURL))
}

// ListFolders lists child directories under cid (defaults to "0" root).
func (c *HTTPClient) ListFolders(ctx context.Context, cid string) ([]Folder, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	targetCID := strings.TrimSpace(cid)
	if targetCID == "" {
		targetCID = "0"
	}

	q := url.Values{}
	q.Set("aid", "1")
	q.Set("cid", targetCID)
	q.Set("o", "user_ptime")
	q.Set("asc", "0")
	q.Set("offset", "0")
	q.Set("show_dir", "1")
	q.Set("limit", "115")
	q.Set("natsort", "1")
	q.Set("format", "json")

	body, err := c.doHTTP(ctx, http.MethodGet, "/files", q, nil, false)
	if err != nil {
		return nil, err
	}

	var raw struct {
		State   any               `json:"state"`
		ErrNo   int               `json:"errNo"`
		Errno   int               `json:"errno"`
		Error   string            `json:"error"`
		Message string            `json:"message"`
		Data    []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode ListFolders response: %w", err))
	}
	if err := c.checkAPIState(http.MethodGet, "/files", http.StatusOK, nil, raw.State, firstNonZero(raw.ErrNo, raw.Errno), firstNonEmpty(raw.Error, raw.Message), false); err != nil {
		return nil, err
	}

	folders := make([]Folder, 0, len(raw.Data))
	for _, entry := range raw.Data {
		var item struct {
			CID json.RawMessage `json:"cid"`
			PID json.RawMessage `json:"pid"`
			FID json.RawMessage `json:"fid"`
			N   string          `json:"n"`
			Nam string          `json:"name"`
			C   int             `json:"c"`
			Cnt int             `json:"count"`
			T   string          `json:"t"`
			Te  string          `json:"te"`
		}
		if err := json.Unmarshal(entry, &item); err != nil {
			continue
		}
		// In 115 /files response, files have a non-empty fid, while folders only have cid/pid.
		fid := rawJSONString(item.FID)
		folderCID := rawJSONString(item.CID)
		if fid != "" || folderCID == "" {
			continue
		}
		name := strings.TrimSpace(item.N)
		if name == "" {
			name = strings.TrimSpace(item.Nam)
		}
		cnt := item.Cnt
		if cnt == 0 {
			cnt = item.C
		}
		folders = append(folders, Folder{
			CID:       folderCID,
			ParentCID: rawJSONString(item.PID),
			Name:      name,
			Count:     cnt,
			UpdatedAt: firstNonEmpty(item.Te, item.T),
		})
	}
	return folders, nil
}

// ListFiles lists both files and child directories under cid via GET /files.
func (c *HTTPClient) ListFiles(ctx context.Context, cid string, limit int) ([]FileEntry, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	targetCID := strings.TrimSpace(cid)
	if targetCID == "" {
		targetCID = "0"
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 1150 {
		limit = 1150
	}

	q := url.Values{}
	q.Set("aid", "1")
	q.Set("cid", targetCID)
	q.Set("o", "user_ptime")
	q.Set("asc", "0")
	q.Set("offset", "0")
	q.Set("show_dir", "1")
	q.Set("limit", strconv.Itoa(limit))
	q.Set("natsort", "1")
	q.Set("format", "json")

	body, err := c.doHTTP(ctx, http.MethodGet, "/files", q, nil, false)
	if err != nil {
		return nil, err
	}
	return c.decodeFileEntries("/files", body)
}

// IsDirStrictlyEmpty checks whether a 115 folder is strictly empty by parsing
// the raw /files API JSON response without silently skipping malformed entries.
// Returns (true, nil) ONLY when state is truthy, count is explicitly 0, and
// data is an empty JSON array (len == 0) with zero decode errors.
func (c *HTTPClient) IsDirStrictlyEmpty(ctx context.Context, cid string) (bool, error) {
	if !c.Configured() {
		return false, ErrNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	targetCID := strings.TrimSpace(cid)
	if targetCID == "" || targetCID == "0" {
		return false, ErrInvalidArgument
	}
	q := url.Values{}
	q.Set("aid", "1")
	q.Set("cid", targetCID)
	q.Set("o", "user_ptime")
	q.Set("asc", "0")
	q.Set("offset", "0")
	q.Set("show_dir", "1")
	q.Set("limit", "1")
	q.Set("natsort", "1")
	q.Set("format", "json")

	body, err := c.doHTTP(ctx, http.MethodGet, "/files", q, nil, false)
	if err != nil {
		return false, err
	}
	return c.decodeStrictEmptyDir("/files", body)
}

func isStrictCloud115StateToken(raw json.RawMessage) bool {
	tok := string(bytes.TrimSpace(raw))
	return tok == "true" || tok == "1" || tok == `"1"` || tok == `"true"`
}

func (c *HTTPClient) decodeStrictEmptyDir(path string, body []byte) (bool, error) {
	var raw struct {
		State   json.RawMessage `json:"state"`
		ErrNo   int             `json:"errNo"`
		Errno   int             `json:"errno"`
		Error   string          `json:"error"`
		Message string          `json:"message"`
		Count   json.RawMessage `json:"count"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return false, c.sanitizeError(fmt.Errorf("cloud115: decode %s strict empty response: %w", path, err))
	}
	var stateAny any
	if len(raw.State) > 0 {
		_ = json.Unmarshal(raw.State, &stateAny)
	}
	if err := c.checkAPIState(http.MethodGet, path, http.StatusOK, nil, stateAny, firstNonZero(raw.ErrNo, raw.Errno), firstNonEmpty(raw.Error, raw.Message), false); err != nil {
		return false, err
	}
	if !isStrictCloud115StateToken(raw.State) {
		return false, fmt.Errorf("cloud115: %s response has non-whitelisted state %q", path, string(bytes.TrimSpace(raw.State)))
	}
	trimmedData := strings.TrimSpace(string(raw.Data))
	if !strings.HasPrefix(trimmedData, "[") {
		return false, fmt.Errorf("cloud115: %s response missing explicit data array", path)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw.Data, &items); err != nil {
		return false, c.sanitizeError(fmt.Errorf("cloud115: decode %s data array: %w", path, err))
	}
	if len(raw.Count) == 0 {
		return false, fmt.Errorf("cloud115: %s response missing count", path)
	}
	countStr := strings.TrimSpace(string(raw.Count))
	if strings.HasPrefix(countStr, "\"") {
		var s string
		if err := json.Unmarshal(raw.Count, &s); err != nil {
			return false, fmt.Errorf("cloud115: invalid count in %s response", path)
		}
		countStr = strings.TrimSpace(s)
	}
	countVal, err := strconv.ParseInt(countStr, 10, 64)
	if err != nil || countVal < 0 {
		return false, fmt.Errorf("cloud115: invalid count %q in %s response", countStr, path)
	}
	if countVal != 0 || len(items) != 0 {
		return false, nil
	}
	return true, nil
}

// SearchFiles searches files and directories in 115 Cloud Drive via GET /files/search.
func (c *HTTPClient) SearchFiles(ctx context.Context, keyword string, cid string) ([]FileEntry, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return c.ListFiles(ctx, cid, 200)
	}
	targetCID := strings.TrimSpace(cid)
	if targetCID == "" {
		targetCID = "0"
	}

	q := url.Values{}
	q.Set("search_value", kw)
	q.Set("cid", targetCID)
	q.Set("offset", "0")
	q.Set("limit", "115")
	q.Set("aid", "1")
	q.Set("format", "json")

	body, err := c.doHTTP(ctx, http.MethodGet, "/files/search", q, nil, false)
	if err != nil {
		return nil, err
	}
	return c.decodeFileEntries("/files/search", body)
}

func (c *HTTPClient) decodeFileEntries(path string, body []byte) ([]FileEntry, error) {
	var raw struct {
		State   any               `json:"state"`
		ErrNo   int               `json:"errNo"`
		Errno   int               `json:"errno"`
		Error   string            `json:"error"`
		Message string            `json:"message"`
		Data    []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode %s response: %w", path, err))
	}
	if err := c.checkAPIState(http.MethodGet, path, http.StatusOK, nil, raw.State, firstNonZero(raw.ErrNo, raw.Errno), firstNonEmpty(raw.Error, raw.Message), false); err != nil {
		return nil, err
	}

	entries := make([]FileEntry, 0, len(raw.Data))
	for _, entry := range raw.Data {
		var item struct {
			FID          json.RawMessage `json:"fid"`
			FileID       json.RawMessage `json:"file_id"`
			CID          json.RawMessage `json:"cid"`
			PID          json.RawMessage `json:"pid"`
			ParentID     json.RawMessage `json:"parent_id"`
			N            string          `json:"n"`
			Nam          string          `json:"name"`
			FileName     string          `json:"file_name"`
			PC           string          `json:"pc"`
			PickCode     string          `json:"pick_code"`
			S            json.RawMessage `json:"s"`
			Size         json.RawMessage `json:"size"`
			FileSize     json.RawMessage `json:"file_size"`
			SizeByte     json.RawMessage `json:"size_byte"`
			Sha          string          `json:"sha"`
			Sha1         string          `json:"sha1"`
			FileCategory json.RawMessage `json:"file_category"`
			VDI          json.RawMessage `json:"vdi"`
			PlayLong     json.RawMessage `json:"play_long"`
			T            string          `json:"t"`
			Te           string          `json:"te"`
		}
		if err := json.Unmarshal(entry, &item); err != nil {
			continue
		}
		fid := firstNonEmpty(rawJSONString(item.FID), rawJSONString(item.FileID))
		cid := rawJSONString(item.CID)
		pid := firstNonEmpty(rawJSONString(item.PID), rawJSONString(item.ParentID))
		name := firstNonEmpty(item.N, item.Nam, item.FileName)
		if name == "" && fid == "" && cid == "" {
			continue
		}
		size := rawJSONInt64(item.S)
		if size == 0 {
			size = rawJSONInt64(item.Size)
		}
		if size == 0 {
			size = rawJSONInt64(item.FileSize)
		}
		if size == 0 {
			size = rawJSONInt64(item.SizeByte)
		}
		isDir := fid == ""
		if fc := rawJSONString(item.FileCategory); fc == "0" {
			isDir = true
		} else if fc == "1" {
			isDir = false
		}
		entries = append(entries, FileEntry{
			FileID:          fid,
			CID:             cid,
			ParentCID:       pid,
			Name:            name,
			PickCode:        firstNonEmpty(item.PC, item.PickCode),
			Size:            size,
			Sha1:            firstNonEmpty(item.Sha1, item.Sha),
			IsDir:           isDir,
			VideoDefinition: int(rawJSONInt64(item.VDI)),
			PlayLong:        rawJSONFloat64(item.PlayLong),
			UpdatedAt:       firstNonEmpty(item.Te, item.T),
		})
	}
	return entries, nil
}

// CheckQuota fetches 115 account total/used/remaining space quota.
func (c *HTTPClient) CheckQuota(ctx context.Context) (*QuotaInfo, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	body, err := c.doHTTP(ctx, http.MethodGet, "/files/index_info", nil, nil, false)
	if err != nil {
		return nil, err
	}

	var raw struct {
		State   any    `json:"state"`
		ErrNo   int    `json:"errNo"`
		Errno   int    `json:"errno"`
		Error   string `json:"error"`
		Message string `json:"message"`
		Data    struct {
			SpaceInfo struct {
				AllTotal struct {
					Size int64 `json:"size"`
				} `json:"all_total"`
				AllUse struct {
					Size int64 `json:"size"`
				} `json:"all_use"`
				AllRemain struct {
					Size int64 `json:"size"`
				} `json:"all_remain"`
			} `json:"space_info"`
			TotalBytes  int64 `json:"total_bytes"`
			UsedBytes   int64 `json:"used_bytes"`
			RemainBytes int64 `json:"remain_bytes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode CheckQuota response: %w", err))
	}
	if err := c.checkAPIState(http.MethodGet, "/files/index_info", http.StatusOK, nil, raw.State, firstNonZero(raw.ErrNo, raw.Errno), firstNonEmpty(raw.Error, raw.Message), false); err != nil {
		return nil, err
	}

	total := raw.Data.SpaceInfo.AllTotal.Size
	used := raw.Data.SpaceInfo.AllUse.Size
	remain := raw.Data.SpaceInfo.AllRemain.Size
	if total == 0 && raw.Data.TotalBytes > 0 {
		total = raw.Data.TotalBytes
		used = raw.Data.UsedBytes
		remain = raw.Data.RemainBytes
	}
	if remain == 0 && total > used {
		remain = total - used
	}
	var usedPct float64
	if total > 0 {
		usedPct = (float64(used) / float64(total)) * 100.0
	}
	return &QuotaInfo{
		TotalBytes:  total,
		UsedBytes:   used,
		RemainBytes: remain,
		UsedPercent: usedPct,
	}, nil
}

// SafeMove moves 115 file/folder IDs to TargetCID through the mandatory BatchThrottle gate.
// In DryRun mode, zero outbound HTTP requests are sent.
func (c *HTTPClient) SafeMove(ctx context.Context, req MoveRequest) (*MoveResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	ids := cleanIDs(req.FileIDs)
	targetCID := strings.TrimSpace(req.TargetCID)
	if len(ids) == 0 || targetCID == "" {
		return nil, fmt.Errorf("%w: file_ids and target_cid are required", ErrInvalidArgument)
	}

	if c.dryRun || req.DryRun {
		return &MoveResult{
			OK:         true,
			DryRun:     true,
			TargetCID:  targetCID,
			FileIDs:    ids,
			MovedCount: len(ids),
			Message:    "dry-run: zero outbound requests sent",
		}, nil
	}

	if err := c.throttle.Acquire(ctx); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: throttle acquire: %w", err))
	}

	form := url.Values{}
	form.Set("pid", targetCID)
	for i, id := range ids {
		form.Set(fmt.Sprintf("fid[%d]", i), id)
	}

	body, err := c.doHTTP(ctx, http.MethodPost, "/files/move", nil, form, true)
	if err != nil {
		return nil, err
	}

	msg, _, err := c.parseMutateResponse(http.MethodPost, "/files/move", body)
	if err != nil {
		return nil, err
	}
	c.throttle.RecordSuccess()

	return &MoveResult{
		OK:         true,
		DryRun:     false,
		TargetCID:  targetCID,
		FileIDs:    ids,
		MovedCount: len(ids),
		Message:    msg,
	}, nil
}

// SafeDelete moves 115 file/folder IDs into the recycle bin through the mandatory BatchThrottle gate.
// In DryRun mode, zero outbound HTTP requests are sent.
func (c *HTTPClient) SafeDelete(ctx context.Context, req DeleteRequest) (*DeleteResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	ids := cleanIDs(req.FileIDs)
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: file_ids are required", ErrInvalidArgument)
	}
	parentCID := strings.TrimSpace(req.ParentCID)

	if c.dryRun || req.DryRun {
		return &DeleteResult{
			OK:           true,
			DryRun:       true,
			ParentCID:    parentCID,
			FileIDs:      ids,
			DeletedCount: len(ids),
			Message:      "dry-run: zero outbound requests sent",
		}, nil
	}

	if err := c.throttle.Acquire(ctx); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: throttle acquire: %w", err))
	}

	form := url.Values{}
	if parentCID != "" {
		form.Set("pid", parentCID)
	}
	for i, id := range ids {
		form.Set(fmt.Sprintf("fid[%d]", i), id)
	}

	body, err := c.doHTTP(ctx, http.MethodPost, "/rb/delete", nil, form, true)
	if err != nil {
		return nil, err
	}

	msg, _, err := c.parseMutateResponse(http.MethodPost, "/rb/delete", body)
	if err != nil {
		return nil, err
	}
	c.throttle.RecordSuccess()

	return &DeleteResult{
		OK:           true,
		DryRun:       false,
		ParentCID:    parentCID,
		FileIDs:      ids,
		DeletedCount: len(ids),
		Message:      msg,
	}, nil
}

// TransferShare saves items from a 115 share link into TargetCID through the mandatory BatchThrottle gate.
// In DryRun mode, zero outbound HTTP requests are sent.
func (c *HTTPClient) TransferShare(ctx context.Context, req TransferShareRequest) (*TransferShareResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	shareCode := strings.TrimSpace(req.ShareCode)
	receiveCode := strings.TrimSpace(req.ReceiveCode)
	if shareCode == "" && strings.TrimSpace(req.ShareURL) != "" {
		parsedCode, parsedPwd := parseShareURL(req.ShareURL)
		shareCode = parsedCode
		if receiveCode == "" {
			receiveCode = parsedPwd
		}
	}
	targetCID := strings.TrimSpace(req.TargetCID)
	if shareCode == "" || targetCID == "" {
		return nil, fmt.Errorf("%w: share_code and target_cid are required", ErrInvalidArgument)
	}

	if c.dryRun || req.DryRun {
		return &TransferShareResult{
			OK:        true,
			DryRun:    true,
			ShareCode: shareCode,
			TargetCID: targetCID,
			Message:   "dry-run: zero outbound requests sent",
		}, nil
	}

	if err := c.throttle.Acquire(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrShareReceiveNotStarted, c.sanitizeError(err))
	}

	form := url.Values{}
	form.Set("share_code", shareCode)
	form.Set("cid", targetCID)
	if receiveCode != "" {
		form.Set("receive_code", receiveCode)
	}
	if ids := cleanIDs(req.FileIDs); len(ids) > 0 {
		form.Set("file_id", strings.Join(ids, ","))
	}

	body, err := c.doHTTP(ctx, http.MethodPost, "/share/receive", nil, form, true)
	if err != nil {
		return nil, err
	}

	msg, confirmed, err := c.parseMutateResponse(http.MethodPost, "/share/receive", body)
	if err != nil {
		return nil, err
	}
	c.throttle.RecordSuccess()
	if confirmed {
		c.notifyTransferSuccess(ctx)
	}

	return &TransferShareResult{
		OK:        true,
		Confirmed: confirmed,
		DryRun:    false,
		ShareCode: shareCode,
		TargetCID: targetCID,
		Message:   msg,
	}, nil
}

func (c *HTTPClient) parseMutateResponse(method, path string, body []byte) (string, bool, error) {
	var raw struct {
		State    any    `json:"state"`
		ErrNo    any    `json:"errNo"`
		Errno    any    `json:"errno"`
		Error    string `json:"error"`
		ErrorMsg string `json:"error_msg"`
		Message  string `json:"message"`
		Msg      string `json:"msg"`
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return "", false, nil
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", false, c.sanitizeError(fmt.Errorf("cloud115: decode %s response: %w", path, err))
	}
	errNo, _ := strconv.Atoi(strings.TrimSpace(rawStringValue(raw.ErrNo)))
	errno, _ := strconv.Atoi(strings.TrimSpace(rawStringValue(raw.Errno)))
	msg := firstNonEmpty(raw.Error, raw.ErrorMsg, raw.Message, raw.Msg)
	if err := c.checkAPIState(method, path, http.StatusOK, nil, raw.State, firstNonZero(errNo, errno), msg, true); err != nil {
		return "", false, err
	}
	confirmed := raw.State == true || raw.State == float64(1) || raw.State == "1"
	if state, ok := raw.State.(string); ok && strings.EqualFold(state, "true") {
		confirmed = true
	}
	return msg, confirmed, nil
}

func (c *HTTPClient) doHTTP(ctx context.Context, method, path string, query url.Values, form url.Values, isMutation bool) ([]byte, error) {
	return c.doRequest(ctx, method, path, c.baseURL+path, query, form, "", nil, isMutation)
}

// doRequest is the shared HTTP execution used by doHTTP and the 115 Web offline endpoints:
// target is the actual request URL (offline endpoints live on 115.com, not the baseURL host webapi.115.com),
// path is only used for error messages and risk records; an empty referer falls back to baseURL+"/",
// and extraHeaders are applied after the defaults and may override them.
func (c *HTTPClient) doRequest(ctx context.Context, method, path, target string, query url.Values, form url.Values, referer string, extraHeaders map[string]string, isMutation bool) ([]byte, error) {
	fullURL := target
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(fullURL, "?") {
			sep = "&"
		}
		fullURL += sep + query.Encode()
	}

	var bodyReader io.Reader
	if form != nil {
		bodyReader = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		clean := c.sanitizeError(fmt.Errorf("cloud115: build request: %w", err))
		if path == offlineAddPath {
			clean = fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, clean)
		}
		return nil, clean
	}
	cookie := c.currentCookie()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", c.userAgent)
	if referer == "" {
		referer = c.baseURL + "/"
	}
	req.Header.Set("Referer", referer)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		clean := c.sanitizeError(fmt.Errorf("cloud115 %s %s: %w", method, path, err))
		var op *net.OpError
		if path == offlineAddPath && errors.As(err, &op) && op.Op == "dial" {
			clean = fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, clean)
		}
		return nil, clean
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseByte))
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: read response body: %w", err))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(data)
		if len(snippet) > defaultMaxErrorBytes {
			snippet = snippet[:defaultMaxErrorBytes]
		}
		if isRiskHTTPStatus(resp.StatusCode) || looksLikeRiskMessage(snippet) {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			reason := fmt.Sprintf("%s %s http=%d", method, path, resp.StatusCode)
			if isMutation || isRiskHTTPStatus(resp.StatusCode) {
				c.RecordRiskError(retryAfter, reason)
			}
			return nil, fmt.Errorf("%w: %w: %w",
				throttle.ErrRateLimited,
				ErrRiskControl,
				&APIError{
					StatusCode:  resp.StatusCode,
					Method:      method,
					Path:        path,
					Message:     snippet,
					RiskControl: true,
					cookie:      cookie,
					proxyURL:    c.proxyURL,
				},
			)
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

	return data, nil
}

// NormalizeED2KURL extracts and normalizes the first ed2k file link from arbitrary text
// (same behavior as the Python refiner_engine cloud115.normalize_ed2k_url; hash hex is case-insensitive).
func NormalizeED2KURL(text string) string {
	return ed2kFileRE.FindString(strings.TrimSpace(text))
}

// CreateOfflineTask creates a 115 Web offline-download task (magnet / ed2k / direct link → 115 离线下载),
// ported from the Python refiner_engine cloud115.create_offline_task:
// GET /?ct=offline&ac=space first to fetch the sign/time bound to the current cookie,
// then POST /web/lixian/?ct=lixian&ac=add_task_url with the link and target folder.
// Both endpoints live on the 115.com domain (different from the baseURL host webapi.115.com).
func (c *HTTPClient) CreateOfflineTask(ctx context.Context, req OfflineTaskRequest) (*OfflineTaskResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	offlineURL := strings.TrimSpace(req.URL)
	if offlineURL == "" {
		return nil, fmt.Errorf("%w: url is required", ErrInvalidArgument)
	}
	if strings.HasPrefix(strings.ToLower(offlineURL), "ed2k://") {
		normalized := NormalizeED2KURL(offlineURL)
		if normalized == "" {
			return nil, fmt.Errorf("%w: invalid ed2k url", ErrInvalidArgument)
		}
		offlineURL = normalized
	}
	targetCID := strings.TrimSpace(req.TargetCID)
	if targetCID == "" {
		targetCID = "0"
	}
	if c.dryRun || req.DryRun {
		return &OfflineTaskResult{
			OK:        true,
			DryRun:    true,
			URL:       offlineURL,
			TargetCID: targetCID,
			Message:   "dry-run: zero outbound requests sent",
		}, nil
	}
	if err := c.throttle.Acquire(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, c.sanitizeError(err))
	}

	if req.HTTPTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.HTTPTimeout)
		defer cancel()
	}

	spaceURL := c.offlineBaseURL + offlineSpacePath
	offlineHeaders := map[string]string{
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
	}

	spaceBody, err := c.doRequest(ctx, http.MethodGet, offlineSpacePath, spaceURL, nil, nil, spaceURL, offlineHeaders, true)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, err)
	}
	// 115 returns `data` as a bare UID number on success and as an object on some
	// legacy/region variants; decode leniently so neither shape breaks offline add.
	var space struct {
		State    any             `json:"state"`
		Sign     string          `json:"sign"`
		Time     json.RawMessage `json:"time"`
		Data     json.RawMessage `json:"data"`
		ErrNo    json.RawMessage `json:"errNo"`
		Errno    json.RawMessage `json:"errno"`
		ErrCode  json.RawMessage `json:"errcode"`
		Error    string          `json:"error"`
		ErrorMsg string          `json:"error_msg"`
		Message  string          `json:"message"`
	}
	if err := json.Unmarshal(spaceBody, &space); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, c.sanitizeError(err))
	}
	var dataObj struct {
		Sign string          `json:"sign"`
		Time json.RawMessage `json:"time"`
	}
	if len(space.Data) > 0 && space.Data[0] == '{' {
		_ = json.Unmarshal(space.Data, &dataObj)
	}
	spaceErrNo := firstNonZero(int(rawJSONInt64(space.ErrNo)), int(rawJSONInt64(space.Errno)), int(rawJSONInt64(space.ErrCode)))
	spaceMessage := firstNonEmpty(space.ErrorMsg, space.Error, space.Message)
	if offlineQuotaExhausted(spaceMessage) {
		return nil, fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, ErrOfflineQuotaExhausted)
	}
	if err := c.checkAPIState(http.MethodGet, offlineSpacePath, http.StatusOK, nil, space.State, spaceErrNo, spaceMessage, true); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, err)
	}
	sign := firstNonEmpty(space.Sign, dataObj.Sign)
	timestamp := firstNonEmpty(rawJSONString(space.Time), rawJSONString(dataObj.Time))
	if sign == "" || timestamp == "" {
		return nil, fmt.Errorf("%w: offline space response missing sign/time", ErrOfflineRequestNotSent)
	}

	form := url.Values{}
	form.Set("url", offlineURL)
	form.Set("wp_path_id", targetCID)
	form.Set("sign", sign)
	form.Set("time", timestamp)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOfflineRequestNotSent, err)
	}
	addBody, err := c.doRequest(ctx, http.MethodPost, offlineAddPath, c.offlineBaseURL+offlineAddPath, nil, form, spaceURL, offlineHeaders, true)
	if err != nil {
		var api *APIError
		if errors.As(err, &api) {
			if isOfflineTaskAlreadyExists(api.ErrNo, api.Message) || apiErrorMessageHasOfflineAlreadyExistsCode(api.Message) {
				return nil, fmt.Errorf("%w: %w", ErrOfflineTaskAlreadyExists, err)
			}
			switch api.StatusCode {
			case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
				http.StatusUnprocessableEntity, http.StatusTooManyRequests:
				return nil, fmt.Errorf("%w: %w", ErrOfflineNotSubmitted, err)
			}
		}
		return nil, err
	}
	var added struct {
		State    any             `json:"state"`
		ErrNo    json.RawMessage `json:"errNo"`
		Errno    json.RawMessage `json:"errno"`
		ErrCode  json.RawMessage `json:"errcode"`
		Error    string          `json:"error"`
		ErrorMsg string          `json:"error_msg"`
		Message  string          `json:"message"`
	}
	if err := json.Unmarshal(addBody, &added); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode offline add response: %w", err))
	}
	addRawErrNo := int(rawJSONInt64(added.ErrNo))
	addRawErrno := int(rawJSONInt64(added.Errno))
	addErrCode := int(rawJSONInt64(added.ErrCode))
	addErrNo := firstNonZero(addRawErrNo, addRawErrno, addErrCode)
	msg := firstNonEmpty(added.ErrorMsg, added.Error, added.Message)
	if addErrCode != 0 && msg != "" {
		msg = fmt.Sprintf("[%d] %s", addErrCode, msg)
	}
	if hasOfflineTaskAlreadyExistsCode(addRawErrNo, addRawErrno, addErrCode) || existingOfflineTask(msg) {
		// An existing task might be ours. Keep the caller's reservation.
		return nil, ErrOfflineTaskAlreadyExists
	}
	if offlineQuotaExhausted(msg) {
		return nil, fmt.Errorf("%w: %w", ErrOfflineNotSubmitted, ErrOfflineQuotaExhausted)
	}
	if err := c.checkAPIState(http.MethodPost, offlineAddPath, http.StatusOK, nil, added.State, addErrNo, msg, true); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOfflineNotSubmitted, err)
	}
	switch added.State {
	case true, float64(1), "1", "true":
		if added.Error != "" || added.ErrorMsg != "" {
			return nil, c.sanitizeError(fmt.Errorf("cloud115: conflicting offline receipt: %s", msg))
		}
	default:
		return nil, c.sanitizeError(fmt.Errorf("cloud115: unconfirmed offline receipt: %s", msg))
	}
	c.throttle.RecordSuccess()

	c.notifyTransferSuccess(ctx)
	return &OfflineTaskResult{
		OK:        true,
		DryRun:    false,
		URL:       offlineURL,
		TargetCID: targetCID,
		Message:   msg,
		Raw:       json.RawMessage(addBody),
	}, nil
}

const errnoOfflineTaskAlreadyExists = 10008

func hasOfflineTaskAlreadyExistsCode(errNos ...int) bool {
	for _, code := range errNos {
		if code == errnoOfflineTaskAlreadyExists {
			return true
		}
	}
	return false
}

func apiErrorMessageHasOfflineAlreadyExistsCode(message string) bool {
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var payload struct {
		ErrNo   json.RawMessage `json:"errNo"`
		Errno   json.RawMessage `json:"errno"`
		ErrCode json.RawMessage `json:"errcode"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return false
	}
	return hasOfflineTaskAlreadyExistsCode(
		int(rawJSONInt64(payload.ErrNo)),
		int(rawJSONInt64(payload.Errno)),
		int(rawJSONInt64(payload.ErrCode)),
	)
}

func isOfflineTaskAlreadyExists(errno int, message string) bool {
	if errno == errnoOfflineTaskAlreadyExists {
		return true
	}
	return existingOfflineTask(message)
}

func existingOfflineTask(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "已存在") || strings.Contains(m, "已添加") ||
		strings.Contains(m, "already exist") || strings.Contains(m, "already added") ||
		strings.Contains(m, "重复") || strings.Contains(m, "duplicate")
}

func offlineQuotaExhausted(message string) bool {
	m := strings.ToLower(message)
	if strings.Contains(m, "quota") {
		return strings.Contains(m, "exhaust") || strings.Contains(m, "exceed") ||
			strings.Contains(m, "insufficient") || strings.Contains(m, "out of quota") || strings.Contains(m, "reached")
	}
	if strings.Contains(m, "额度") || strings.Contains(m, "配额") || strings.Contains(m, "次数") || strings.Contains(m, "任务数") {
		return strings.Contains(m, "不足") || strings.Contains(m, "用完") || strings.Contains(m, "用尽") ||
			strings.Contains(m, "上限") || strings.Contains(m, "超出") || strings.Contains(m, "超过") ||
			strings.Contains(m, "已满") || strings.Contains(m, "已达")
	}
	return false
}

func (c *HTTPClient) checkAPIState(method, path string, httpStatus int, headers http.Header, state any, errno int, msg string, recordRisk bool) error {
	failed := errno != 0
	if state != nil {
		switch v := state.(type) {
		case bool:
			if !v {
				failed = true
			}
		case float64:
			if v == 0 {
				failed = true
			}
		case string:
			if strings.EqualFold(v, "false") || v == "0" {
				failed = true
			}
		}
	}
	if !failed {
		return nil
	}

	// Transient 115 share-snapshot generation (errno=4100021 / 正在生成文件快照) is not
	// a risk-control error and must never trip the circuit breaker.
	if !isShareSnapshotGenerating(errno, msg) && (isRiskErrno(errno) || looksLikeRiskMessage(msg)) {
		var retryAfter time.Duration
		if headers != nil {
			retryAfter = parseRetryAfter(headers.Get("Retry-After"))
		}
		if recordRisk || isRiskErrno(errno) {
			c.RecordRiskError(retryAfter, fmt.Sprintf("%s %s errno=%d", method, path, errno))
		}
		return fmt.Errorf("%w: %w: %w",
			throttle.ErrRateLimited,
			ErrRiskControl,
			&APIError{
				StatusCode:  httpStatus,
				ErrNo:       errno,
				Method:      method,
				Path:        path,
				Message:     msg,
				RiskControl: true,
				cookie:      c.currentCookie(),
				proxyURL:    c.proxyURL,
			},
		)
	}

	return &APIError{
		StatusCode: httpStatus,
		ErrNo:      errno,
		Method:     method,
		Path:       path,
		Message:    msg,
		cookie:     c.currentCookie(),
		proxyURL:   c.proxyURL,
	}
}

func isRiskHTTPStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusForbidden || code == http.StatusServiceUnavailable
}

func isRiskErrno(errno int) bool {
	switch errno {
	case 405, 911, 50003, 91002, 990001, 990002, 4100012, 4100013, 4200041:
		return true
	default:
		return false
	}
}

func looksLikeRiskMessage(msg string) bool {
	lower := strings.ToLower(msg)
	for _, kw := range []string{"rate limit", "too many", "captcha", "risk", "blocked", "风控", "频繁", "验证码", "操作异常", "限制接收", "已被限制"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func parseShareURL(rawURL string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	var code string
	for i, p := range parts {
		if p == "s" && i+1 < len(parts) {
			code = strings.TrimSpace(parts[i+1])
			break
		}
	}
	if code == "" && len(parts) > 0 {
		code = strings.TrimSpace(parts[len(parts)-1])
	}
	pwd := strings.TrimSpace(u.Query().Get("password"))
	return code, pwd
}

func cleanIDs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, id := range in {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func rawJSONString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		var unq string
		if json.Unmarshal(raw, &unq) == nil {
			return strings.TrimSpace(unq)
		}
	}
	return s
}

func rawJSONInt64(raw json.RawMessage) int64 {
	s := rawJSONString(raw)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (c *HTTPClient) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	clean := redactCookieSecrets(err.Error(), c.currentCookie(), c.proxyURL)
	for _, sentinel := range []error{ErrNotConfigured, ErrInvalidArgument, ErrInvalidProxyURL, ErrRiskControl, throttle.ErrRateLimited, context.Canceled, context.DeadlineExceeded} {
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
			if len(val) >= 6 {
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
	out = reCookiePairs.ReplaceAllString(out, "${1}="+logx.RedactedValue)
	return logx.RedactInlineSecrets(out)
}

// ErrDryRun indicates a read/mutate that dry-run mode cannot simulate without
// faking success (share snapshots and folder creation are verification-critical).
var ErrDryRun = errors.New("cloud115: dry-run mode does not perform outbound 115 calls")

// GetShareSnap reads one page of a 115 share file listing (legacy
// Cloud115Client.get_share_snap: GET /share/snap with share-specific headers).
// It is used by the quick-import worker to verify user-supplied shares before
// transferring, so dry-run mode fails honestly instead of inventing files.
func (c *HTTPClient) GetShareSnap(ctx context.Context, req ShareSnapRequest) (*ShareSnapResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if c.dryRun {
		return nil, ErrDryRun
	}
	shareCode := strings.TrimSpace(req.ShareCode)
	if shareCode == "" {
		return nil, fmt.Errorf("%w: share_code is required", ErrInvalidArgument)
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 100 {
		limit = 100
	}
	cid := strings.TrimSpace(req.CID)
	if cid == "" {
		cid = "0"
	}

	q := url.Values{}
	q.Set("share_code", shareCode)
	if rc := strings.TrimSpace(req.ReceiveCode); rc != "" {
		q.Set("receive_code", rc)
	}
	q.Set("cid", cid)
	q.Set("offset", strconv.Itoa(offset))
	q.Set("limit", strconv.Itoa(limit))
	q.Set("asc", "1")
	q.Set("o", "file_name")
	q.Set("format", "json")

	referer := "https://115cdn.com/s/" + shareCode
	if rc := strings.TrimSpace(req.ReceiveCode); rc != "" {
		referer += "?password=" + rc
	}
	extraHeaders := map[string]string{
		"User-Agent":       "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
		"Accept":           "application/json, text/plain, */*",
		"Origin":           "https://115cdn.com",
		"X-Requested-With": "XMLHttpRequest",
	}
	body, err := c.doRequest(ctx, http.MethodGet, "/share/snap", c.baseURL+"/share/snap", q, nil, referer, extraHeaders, false)
	if err != nil {
		return nil, err
	}
	snapshot, err := decodeShareSnap(body, offset)
	var apiErr *APIError
	if errors.As(err, &apiErr) && (isRiskErrno(apiErr.ErrNo) || looksLikeRiskMessage(apiErr.Message)) {
		c.RecordRiskError(0, "GET /share/snap rate limited")
		return nil, fmt.Errorf("%w: %w", ErrRiskControl, throttle.ErrRateLimited)
	}
	return snapshot, err
}

func decodeShareSnap(body []byte, offset int) (*ShareSnapResult, error) {
	var raw struct {
		State   any    `json:"state"`
		ErrNo   any    `json:"errNo"`
		Errno   any    `json:"errno"`
		Error   string `json:"error"`
		ErrMsg  string `json:"error_msg"`
		Message string `json:"message"`
		Data    struct {
			List  []map[string]any `json:"list"`
			Count any              `json:"count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("cloud115: decode /share/snap response: %w", err)
	}
	stateOK := raw.State == true || raw.State == float64(1) ||
		strings.EqualFold(strings.TrimSpace(fmt.Sprint(raw.State)), "1") ||
		strings.EqualFold(strings.TrimSpace(fmt.Sprint(raw.State)), "success")
	if !stateOK {
		msg := firstNonEmpty(raw.Error, raw.ErrMsg, raw.Message)
		if msg == "" {
			msg = "分享快照读取失败"
		}
		errNo, _ := strconv.Atoi(rawStringValue(raw.ErrNo))
		errno, _ := strconv.Atoi(rawStringValue(raw.Errno))
		return nil, &APIError{StatusCode: http.StatusOK, Method: "GET", Path: "/share/snap", ErrNo: firstNonZero(errNo, errno), Message: msg}
	}
	out := &ShareSnapResult{Offset: offset, Items: make([]ShareSnapItem, 0, len(raw.Data.List))}
	for _, item := range raw.Data.List {
		name := strings.TrimSpace(firstNonEmpty(rawStringValue(item["n"]), rawStringValue(item["name"])))
		if name == "" {
			continue
		}
		fc := strings.TrimSpace(rawStringValue(item["fc"]))
		fileID := rawStringValue(item["fid"])
		childCID := rawStringValue(item["cid"])
		isDir := fc == "0" || (childCID != "" && childCID != "0" && fileID == "")
		size := int64(0)
		if v, ok := item["s"].(float64); ok {
			size = int64(v)
		} else if v, ok := item["size"].(float64); ok {
			size = int64(v)
		}
		out.Items = append(out.Items, ShareSnapItem{
			Name:   name,
			FileID: fileID,
			CID:    childCID,
			IsDir:  isDir,
			Size:   size,
		})
	}
	switch v := raw.Data.Count.(type) {
	case float64:
		out.Count = int(v)
	case string:
		out.Count, _ = strconv.Atoi(v)
	}
	return out, nil
}

func rawStringValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case bool:
		if t {
			return "1"
		}
		return "0"
	}
	return ""
}

// CreateFolder creates a 115 folder (legacy Cloud115Client.create_folder:
// POST /files/add with pid + cname) and returns the new folder's cid.
func (c *HTTPClient) CreateFolder(ctx context.Context, name, parentCID string) (string, error) {
	if !c.Configured() {
		return "", ErrNotConfigured
	}
	if c.dryRun {
		return "", ErrDryRun
	}
	folderName := strings.TrimSpace(name)
	if folderName == "" {
		return "", fmt.Errorf("%w: folder name is required", ErrInvalidArgument)
	}
	pid := strings.TrimSpace(parentCID)
	if pid == "" {
		pid = "0"
	}
	if c.throttle != nil {
		if err := c.throttle.Acquire(ctx); err != nil {
			return "", err
		}
	}
	form := url.Values{}
	form.Set("pid", pid)
	form.Set("cname", folderName)
	body, err := c.doHTTP(ctx, http.MethodPost, "/files/add", nil, form, true)
	if err != nil {
		return "", err
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", c.sanitizeError(fmt.Errorf("cloud115: decode /files/add response: %w", err))
	}
	errNo, _ := strconv.Atoi(strings.TrimSpace(rawStringValue(raw["errNo"])))
	errno, _ := strconv.Atoi(strings.TrimSpace(rawStringValue(raw["errno"])))
	msg := firstNonEmpty(rawStringValue(raw["error"]), rawStringValue(raw["message"]))
	if msg == "" {
		msg = "115 目录创建失败"
	}
	if err := c.checkAPIState(http.MethodPost, "/files/add", http.StatusOK, nil, raw["state"], firstNonZero(errNo, errno), msg, true); err != nil {
		return "", err
	}
	candidates := []map[string]any{raw}
	if data, ok := raw["data"].(map[string]any); ok {
		candidates = append(candidates, data)
	}
	for _, cand := range candidates {
		for _, key := range []string{"cid", "file_id", "id"} {
			if v := strings.TrimSpace(rawStringValue(cand[key])); v != "" && v != "0" {
				return v, nil
			}
		}
	}
	return "", &APIError{StatusCode: http.StatusOK, Method: "POST", Path: "/files/add", Message: "115 目录创建响应缺少目录标识"}
}

// GetVideoPlayInfo queries 115's native video metadata endpoint (/files/video?pickcode=...)
// to obtain true video dimensions, duration, definition tier, and file size without
// downloading video bytes.
func (c *HTTPClient) GetVideoPlayInfo(ctx context.Context, pickCode string) (*VideoPlayInfo, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	pc := strings.TrimSpace(pickCode)
	if pc == "" {
		return nil, fmt.Errorf("%w: pick_code is required", ErrInvalidArgument)
	}

	q := url.Values{}
	q.Set("pickcode", pc)
	q.Set("share_id", "0")
	q.Set("local", "1")
	body, err := c.doHTTP(ctx, http.MethodGet, "/files/video", q, nil, false)
	if err != nil {
		return nil, err
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode /files/video response: %w", err))
	}
	errNo := int(rawAnyInt64(raw["errNo"]))
	if errNo == 0 {
		errNo = int(rawAnyInt64(raw["errno"]))
	}
	if err := c.checkAPIState(http.MethodGet, "/files/video", http.StatusOK, nil, raw["state"], errNo, firstNonEmpty(rawStringValue(raw["error"]), rawStringValue(raw["msg"]), rawStringValue(raw["message"])), false); err != nil {
		return nil, err
	}

	payload := raw
	if dataMap, ok := raw["data"].(map[string]any); ok && len(dataMap) > 0 {
		if raw["file_name"] == nil && raw["video_url"] == nil && raw["play_long"] == nil {
			payload = dataMap
		}
	}

	info := &VideoPlayInfo{
		PickCode:        pc,
		FileName:        strings.TrimSpace(rawStringValue(payload["file_name"])),
		FileSize:        rawAnyInt64(payload["file_size"]),
		Width:           int(rawAnyInt64(payload["width"])),
		Height:          int(rawAnyInt64(payload["height"])),
		PlayLong:        rawAnyFloat64(payload["play_long"]),
		VideoDefinition: sanitizeExplicit115VDI(int(rawAnyInt64(payload["definition"]))),
	}
	if info.VideoDefinition == 0 {
		info.VideoDefinition = sanitizeExplicit115VDI(int(rawAnyInt64(payload["vdi"])))
	}

	// Parse video_url across []any and map[string]any (single object or keyed dictionary).
	absorbVideoURLPayload(info, payload["video_url"])

	// Parse definition_list and definition_list_new (only explicit pixel/VDI tiers;
	// pure "原画" / "original" / vdi>=100 without dimensions MUST keep Width/Height=0).
	absorbDefinitionListPayload(info, payload["definition_list"])
	absorbDefinitionListPayload(info, payload["definition_list_new"])

	if info.Width == 0 && info.Height == 0 && info.VideoDefinition > 0 {
		w, h := nominalDimensionsForVDI(info.VideoDefinition)
		info.Width = w
		info.Height = h
	}

	if explicitCodec := normalizeExplicitVideoCodec(firstNonEmpty(rawStringValue(payload["video_codec"]), rawStringValue(payload["codec"]))); explicitCodec != "" {
		info.VideoCodec = explicitCodec
	}

	// Some 115 payloads expose codec / HDR hints via title or definition_list.
	lowerName := strings.ToLower(info.FileName)
	if strings.Contains(lowerName, "dovi") || strings.Contains(lowerName, ".dv.") || strings.Contains(lowerName, "dolby.vision") || strings.Contains(lowerName, "dolby vision") {
		info.HasDoVi = true
		info.HasHDR = true
	} else if strings.Contains(lowerName, "hdr") {
		info.HasHDR = true
	}
	if info.VideoCodec == "" {
		switch {
		case strings.Contains(lowerName, "av1"):
			info.VideoCodec = "av1"
		case strings.Contains(lowerName, "hevc") || strings.Contains(lowerName, "x265") || strings.Contains(lowerName, "h265") || strings.Contains(lowerName, "h.265"):
			info.VideoCodec = "hevc"
		case strings.Contains(lowerName, "h264") || strings.Contains(lowerName, "x264") || strings.Contains(lowerName, "h.264") || strings.Contains(lowerName, "avc"):
			info.VideoCodec = "h264"
		}
	}
	return info, nil
}

// sanitizeExplicit115VDI keeps explicit 115 transcode resolution tiers (1..5) and
// discards 100+ ("原画" untranscoded sentinel, which carries no resolution guarantee).
func sanitizeExplicit115VDI(vdi int) int {
	if vdi >= 1 && vdi <= 5 {
		return vdi
	}
	return 0
}

func nominalDimensionsForVDI(vdi int) (int, int) {
	switch vdi {
	case 5:
		return 3840, 2160
	case 3, 4:
		return 1920, 1080
	case 2:
		return 1280, 720
	case 1:
		return 854, 480
	default:
		return 0, 0
	}
}

func isPureOriginalLabel(label string) bool {
	switch strings.ToUpper(strings.TrimSpace(label)) {
	case "原画", "原片", "源文件", "ORIGINAL", "ORIGIN", "RAW", "SOURCE":
		return true
	default:
		return false
	}
}

func parseDefinitionLabelVDI(label string) int {
	s := strings.ToUpper(strings.TrimSpace(label))
	if s == "" || isPureOriginalLabel(s) || s == "100" {
		return 0
	}
	// If it's a numeric VDI key ("1".."5"), use sanitizeExplicit115VDI.
	if n, err := strconv.Atoi(s); err == nil {
		return sanitizeExplicit115VDI(n)
	}
	switch {
	case strings.Contains(s, "2160P") || strings.Contains(s, "2160I") || strings.Contains(s, "4K") || strings.Contains(s, "UHD") || strings.Contains(s, "超高清"):
		return 5
	case strings.Contains(s, "1080P") || strings.Contains(s, "1080I") || strings.Contains(s, "FHD") || strings.Contains(s, "FULLHD") || strings.Contains(s, "FULL HD"):
		return 4
	case strings.Contains(s, "超清"):
		return 3
	case strings.Contains(s, "720P") || strings.Contains(s, "高清") || hasStandaloneToken(s, "HD"):
		return 2
	case strings.Contains(s, "576P") || strings.Contains(s, "540P") || strings.Contains(s, "480P") || strings.Contains(s, "360P") || strings.Contains(s, "标清") || hasStandaloneToken(s, "SD"):
		return 1
	default:
		return 0
	}
}

func hasStandaloneToken(upperText, token string) bool {
	if upperText == token {
		return true
	}
	fields := strings.FieldsFunc(upperText, func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
	for _, f := range fields {
		if f == token {
			return true
		}
	}
	return false
}

func absorbVideoEntryMap(info *VideoPlayInfo, keyHint string, m map[string]any) {
	if info == nil || len(m) == 0 {
		return
	}
	w := int(rawAnyInt64(m["width"]))
	h := int(rawAnyInt64(m["height"]))
	if w > info.Width {
		info.Width = w
	}
	if h > info.Height {
		info.Height = h
	}
	var entryLabel string
	for _, k := range []string{"title", "name", "label"} {
		if v := strings.TrimSpace(rawStringValue(m[k])); v != "" {
			entryLabel = v
			break
		}
	}
	pureOrig := isPureOriginalLabel(entryLabel)
	if !pureOrig {
		for _, k := range []string{"definition", "definition_n", "vdi"} {
			if def := sanitizeExplicit115VDI(int(rawAnyInt64(m[k]))); def > info.VideoDefinition {
				info.VideoDefinition = def
			}
		}
	}
	for _, k := range []string{"title", "name", "label", "definition", "definition_n"} {
		if pureOrig && (k == "definition" || k == "definition_n") {
			continue
		}
		if vdi := parseDefinitionLabelVDI(rawStringValue(m[k])); vdi > info.VideoDefinition {
			info.VideoDefinition = vdi
		}
	}
	if keyHint != "" && !pureOrig {
		if vdi := parseDefinitionLabelVDI(keyHint); vdi > info.VideoDefinition {
			info.VideoDefinition = vdi
		}
	}
	if c := normalizeExplicitVideoCodec(firstNonEmpty(rawStringValue(m["video_codec"]), rawStringValue(m["codec"]))); c != "" && info.VideoCodec == "" {
		info.VideoCodec = c
	}
}

func isSingleVideoEntryMap(m map[string]any) bool {
	if len(m) == 0 {
		return false
	}
	if _, hasURL := m["url"]; hasURL {
		if _, ok := m["url"].(string); ok {
			return true
		}
	}
	if m["width"] != nil || m["height"] != nil {
		return true
	}
	return false
}

func absorbVideoURLPayload(info *VideoPlayInfo, rawVideoURL any) {
	if info == nil || rawVideoURL == nil {
		return
	}
	switch v := rawVideoURL.(type) {
	case []any:
		for _, entry := range v {
			if m, ok := entry.(map[string]any); ok {
				absorbVideoEntryMap(info, "", m)
			}
		}
	case map[string]any:
		if isSingleVideoEntryMap(v) {
			absorbVideoEntryMap(info, "", v)
			return
		}
		for k, entry := range v {
			switch ev := entry.(type) {
			case map[string]any:
				absorbVideoEntryMap(info, k, ev)
			case string:
				if strings.TrimSpace(ev) != "" {
					if vdi := parseDefinitionLabelVDI(k); vdi > info.VideoDefinition {
						info.VideoDefinition = vdi
					}
				}
			}
		}
	}
}

func absorbDefinitionListPayload(info *VideoPlayInfo, rawDefList any) {
	if info == nil || rawDefList == nil {
		return
	}
	switch v := rawDefList.(type) {
	case map[string]any:
		for k, entry := range v {
			switch ev := entry.(type) {
			case map[string]any:
				absorbVideoEntryMap(info, k, ev)
			default:
				label := strings.TrimSpace(rawStringValue(ev))
				if isPureOriginalLabel(label) {
					continue
				}
				labelVDI := parseDefinitionLabelVDI(label)
				keyVDI := parseDefinitionLabelVDI(k)
				if labelVDI > info.VideoDefinition {
					info.VideoDefinition = labelVDI
				}
				if keyVDI > info.VideoDefinition {
					info.VideoDefinition = keyVDI
				}
			}
		}
	case []any:
		for _, entry := range v {
			switch ev := entry.(type) {
			case map[string]any:
				absorbVideoEntryMap(info, "", ev)
			default:
				if vdi := parseDefinitionLabelVDI(rawStringValue(ev)); vdi > info.VideoDefinition {
					info.VideoDefinition = vdi
				}
			}
		}
	}
}

func normalizeExplicitVideoCodec(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "h264", "avc", "avc1", "x264", "h.264":
		return "h264"
	case "hevc", "h265", "hvc1", "hev1", "x265", "h.265":
		return "hevc"
	case "av1", "av01":
		return "av1"
	case "vp9", "vp09":
		return "vp9"
	case "vp8", "vp08":
		return "vp8"
	case "mpeg4", "mp4v", "xvid", "divx":
		return "mpeg4"
	case "mpeg2", "mpeg2video":
		return "mpeg2video"
	default:
		return ""
	}
}

func rawJSONFloat64(raw json.RawMessage) float64 {
	if len(raw) == 0 {
		return 0
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return parsed
		}
	}
	return 0
}

func rawAnyInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case json.Number:
		n, _ := t.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	}
	return 0
}

func rawAnyFloat64(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int64:
		return float64(t)
	case int:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f
	}
	return 0
}
