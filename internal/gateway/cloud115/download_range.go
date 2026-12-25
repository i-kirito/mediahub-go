package cloud115

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"mediahub-go/internal/platform/throttle"
)

const (
	// DefaultProBaseURL is 115's proapi host for m115-encrypted direct download resolution.
	DefaultProBaseURL = "https://proapi.115.com"

	chromeDownurlPath = "/app/chrome/downurl"
	webDownloadPath   = "/files/download"
	fileGetInfoPath   = "/files/get_info"

	// MaxSingleRangeBytes caps any single HTTP Range read to 4 MiB so even if an
	// upstream CDN ignores Range and returns 200 OK, we never stream whole video files.
	MaxSingleRangeBytes = 4 << 20

	defaultRangeRequestTimeout = 15 * time.Second
	maxRangeRedirects          = 5
)

var (
	// ErrRangeNotSupported indicates the upstream server ignored a non-zero Range request.
	ErrRangeNotSupported = errors.New("cloud115: upstream ignored byte range")
	// ErrDownloadURLUnavailable indicates 115 returned no usable direct download URL.
	ErrDownloadURLUnavailable = errors.New("cloud115: download url unavailable")

	reInlineHTTPURL  = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	reContentRangeRe = regexp.MustCompile(`(?i)^bytes\s+(\d+)-(\d+)/(\d+|\*)$`)
)

// FileInfoGetter is an optional capability implemented by *HTTPClient to look up
// file metadata (including pick_code) by 115 file_id.
type FileInfoGetter interface {
	GetFileInfo(ctx context.Context, fileID string) (*FileEntry, error)
}

// RangeSessionOpener is an optional capability implemented by *HTTPClient to open
// a bounded HTTP Range reading session for a file's pick_code.
type RangeSessionOpener interface {
	OpenRangeSession(ctx context.Context, pickCode string) (*RangeSession, error)
}

var (
	_ FileInfoGetter     = (*HTTPClient)(nil)
	_ RangeSessionOpener = (*HTTPClient)(nil)
)

// RangeSession holds a resolved 115 direct download URL and its bound headers
// (User-Agent + merged CDN cookies) for performing bounded HTTP Range reads.
type RangeSession struct {
	pickCode            string
	fileID              string
	fileName            string
	fileSize            int64
	cdnURL              string
	userAgent           string
	cookie              string
	allowLoopbackCookie bool
	proxyURL            string
	httpClient          *http.Client
	rangeTimeout        time.Duration
}

func (s *RangeSession) PickCode() string {
	if s == nil {
		return ""
	}
	return s.pickCode
}

func (s *RangeSession) FileID() string {
	if s == nil {
		return ""
	}
	return s.fileID
}

func (s *RangeSession) FileName() string {
	if s == nil {
		return ""
	}
	return s.fileName
}

func (s *RangeSession) FileSize() int64 {
	if s == nil {
		return 0
	}
	return atomic.LoadInt64(&s.fileSize)
}

// GetFileInfo queries GET /files/get_info?file_id=... to retrieve a file's
// pick_code, name, parent CID, and size when only file_id is persisted.
func (c *HTTPClient) GetFileInfo(ctx context.Context, fileID string) (*FileEntry, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	fid := strings.TrimSpace(fileID)
	if fid == "" {
		return nil, fmt.Errorf("%w: file_id is required", ErrInvalidArgument)
	}
	q := url.Values{}
	q.Set("file_id", fid)
	body, err := c.doHTTP(ctx, http.MethodGet, fileGetInfoPath, q, nil, false)
	if err != nil {
		return nil, err
	}
	// /files/get_info normally returns {"state":true,"data":[{...}]}, matching decodeFileEntries.
	if entries, decErr := c.decodeFileEntries(fileGetInfoPath, body); decErr == nil {
		for i := range entries {
			if entries[i].FileID == fid || len(entries) == 1 {
				cp := entries[i]
				if cp.FileID == "" {
					cp.FileID = fid
				}
				return &cp, nil
			}
		}
		return nil, nil
	} else {
		var apiErr *APIError
		if errors.As(decErr, &apiErr) || errors.Is(decErr, ErrRiskControl) || errors.Is(decErr, throttle.ErrRateLimited) {
			return nil, decErr
		}
	}

	// Fallback if data is a single object instead of a slice.
	var single struct {
		State   any             `json:"state"`
		ErrNo   int             `json:"errNo"`
		Errno   int             `json:"errno"`
		Error   string          `json:"error"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &single); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode %s response: %w", fileGetInfoPath, err))
	}
	if err := c.checkAPIState(http.MethodGet, fileGetInfoPath, http.StatusOK, nil, single.State, firstNonZero(single.ErrNo, single.Errno), firstNonEmpty(single.Error, single.Message), false); err != nil {
		return nil, err
	}
	if len(single.Data) > 0 && single.Data[0] == '{' {
		wrapped, _ := json.Marshal(map[string]any{
			"state": true,
			"data":  []json.RawMessage{single.Data},
		})
		if entries, err := c.decodeFileEntries(fileGetInfoPath, wrapped); err == nil && len(entries) > 0 {
			cp := entries[0]
			if cp.FileID == "" {
				cp.FileID = fid
			}
			return &cp, nil
		}
	}
	return nil, nil
}

type resolvedDownloadTicket struct {
	pickCode  string
	fileID    string
	fileName  string
	fileSize  int64
	cdnURL    string
	userAgent string
	cookie    string
}

// OpenRangeSession resolves a 115 direct download URL for pickCode (via m115
// proapi /app/chrome/downurl with /files/download fallback) and returns a
// RangeSession configured to preserve User-Agent & Range across 302 redirects,
// cap every read via io.LimitReader, and redact all signed CDN URLs/cookies on error.
func (c *HTTPClient) OpenRangeSession(ctx context.Context, pickCode string) (*RangeSession, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	pc := strings.TrimSpace(pickCode)
	if pc == "" {
		return nil, fmt.Errorf("%w: pick_code is required", ErrInvalidArgument)
	}

	ticket, err := c.resolveDownloadTicket(ctx, pc)
	if err != nil {
		return nil, err
	}

	rangeTimeout := defaultRangeRequestTimeout
	if c.httpClient != nil && c.httpClient.Timeout > 0 && c.httpClient.Timeout < rangeTimeout {
		rangeTimeout = c.httpClient.Timeout
	}

	allowLoopbackCookie := isLoopbackBaseURL(c.proBaseURL) || isLoopbackBaseURL(c.baseURL)

	var baseTransport http.RoundTripper
	if c.httpClient != nil {
		baseTransport = c.httpClient.Transport
	}
	rangeClient := &http.Client{
		Transport: baseTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRangeRedirects {
				return errors.New("too many cdn redirects")
			}
			var origCookie string
			if len(via) > 0 {
				orig := via[0]
				if ua := orig.Header.Get("User-Agent"); ua != "" {
					req.Header.Set("User-Agent", ua)
				}
				if rng := orig.Header.Get("Range"); rng != "" {
					req.Header.Set("Range", rng)
				}
				origCookie = orig.Header.Get("Cookie")
			}
			ck := ticket.cookie
			if ck == "" {
				ck = origCookie
			}
			if ck != "" && isTrusted115CookieURL(req.URL, allowLoopbackCookie) {
				req.Header.Set("Cookie", ck)
			} else {
				req.Header.Del("Cookie")
			}
			return nil
		},
	}

	return &RangeSession{
		pickCode:            pc,
		fileID:              ticket.fileID,
		fileName:            ticket.fileName,
		fileSize:            ticket.fileSize,
		cdnURL:              ticket.cdnURL,
		userAgent:           ticket.userAgent,
		cookie:              ticket.cookie,
		allowLoopbackCookie: allowLoopbackCookie,
		proxyURL:            c.proxyURL,
		httpClient:          rangeClient,
		rangeTimeout:        rangeTimeout,
	}, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func isLoopbackBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

func isTrusted115CookieURL(target *url.URL, allowLoopback bool) bool {
	if target == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(target.Hostname()))
	if host == "" {
		return false
	}
	if isLoopbackHost(host) {
		return allowLoopback && (strings.EqualFold(target.Scheme, "http") || strings.EqualFold(target.Scheme, "https"))
	}
	if !strings.EqualFold(target.Scheme, "https") {
		return false
	}
	for _, domain := range []string{"115.com", "115cdn.com", "115cdn.net", "anxia.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func (c *HTTPClient) resolveDownloadTicket(ctx context.Context, pickCode string) (*resolvedDownloadTicket, error) {
	ticket, primaryErr := c.resolveChromeDownurl(ctx, pickCode)
	if primaryErr == nil && ticket != nil && ticket.cdnURL != "" {
		return ticket, nil
	}
	if primaryErr != nil && (errors.Is(primaryErr, ErrRiskControl) || errors.Is(primaryErr, throttle.ErrRateLimited) || errors.Is(primaryErr, context.Canceled) || errors.Is(primaryErr, context.DeadlineExceeded)) {
		return nil, primaryErr
	}

	// Fallback to /files/download?pickcode=... (e.g. small files or webapi-only mock environments).
	fallbackTicket, fbErr := c.resolveWebDownloadURL(ctx, pickCode)
	if fbErr == nil && fallbackTicket != nil && fallbackTicket.cdnURL != "" {
		return fallbackTicket, nil
	}
	if fbErr != nil && (errors.Is(fbErr, ErrRiskControl) || errors.Is(fbErr, throttle.ErrRateLimited)) {
		return nil, fbErr
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	if fbErr != nil {
		return nil, fbErr
	}
	return nil, ErrDownloadURLUnavailable
}

func (c *HTTPClient) resolveChromeDownurl(ctx context.Context, pickCode string) (*resolvedDownloadTicket, error) {
	key, err := generateM115Key()
	if err != nil {
		return nil, fmt.Errorf("cloud115: generate m115 key: %w", err)
	}
	reqJSON, err := json.Marshal(map[string]string{"pickcode": pickCode})
	if err != nil {
		return nil, err
	}
	encoded := m115EncodeWithRSA(reqJSON, key, c.m115RSAParams())

	form := url.Values{}
	form.Set("data", encoded)

	targetURL := fmt.Sprintf("%s%s?t=%d", c.proBaseURL, chromeDownurlPath, time.Now().Unix())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, sanitizeCDNError("POST "+chromeDownurlPath, 0, err, c.cookie, c.proxyURL)
	}
	req.Header.Set("Accept", "application/json;charset=UTF-8")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, sanitizeCDNError("POST "+chromeDownurlPath, 0, err, c.cookie, c.proxyURL)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseByte))
	if err != nil {
		return nil, sanitizeCDNError("POST "+chromeDownurlPath, resp.StatusCode, err, c.cookie, c.proxyURL)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > defaultMaxErrorBytes {
			snippet = snippet[:defaultMaxErrorBytes]
		}
		if isRiskHTTPStatus(resp.StatusCode) || looksLikeRiskMessage(snippet) {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			c.RecordRiskError(retryAfter, fmt.Sprintf("POST %s http=%d", chromeDownurlPath, resp.StatusCode))
			return nil, fmt.Errorf("%w: %w: %w",
				throttle.ErrRateLimited,
				ErrRiskControl,
				&APIError{
					StatusCode:  resp.StatusCode,
					Method:      http.MethodPost,
					Path:        chromeDownurlPath,
					Message:     redactInlineURLs(snippet),
					RiskControl: true,
					cookie:      c.cookie,
					proxyURL:    c.proxyURL,
				},
			)
		}
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodPost,
			Path:       chromeDownurlPath,
			Message:    redactInlineURLs(snippet),
			cookie:     c.cookie,
			proxyURL:   c.proxyURL,
		}
	}

	var env struct {
		State   any             `json:"state"`
		ErrNo   any             `json:"errNo"`
		Errno   any             `json:"errno"`
		ErrCode any             `json:"errcode"`
		Error   string          `json:"error"`
		Msg     string          `json:"msg"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, sanitizeCDNError("decode "+chromeDownurlPath, resp.StatusCode, err, c.cookie, c.proxyURL)
	}
	errNo := firstNonZero(int(rawAnyInt64(env.ErrNo)), int(rawAnyInt64(env.Errno)), int(rawAnyInt64(env.ErrCode)))
	msg := redactInlineURLs(firstNonEmpty(env.Error, env.Msg, env.Message))
	if err := c.checkAPIState(http.MethodPost, chromeDownurlPath, resp.StatusCode, resp.Header, env.State, errNo, msg, false); err != nil {
		return nil, err
	}

	var decodedPayload []byte
	trimmedData := bytesTrimSpace(env.Data)
	if len(trimmedData) == 0 || string(trimmedData) == "null" || string(trimmedData) == "false" {
		return nil, ErrDownloadURLUnavailable
	}
	if trimmedData[0] == '"' {
		var cipherStr string
		if err := json.Unmarshal(trimmedData, &cipherStr); err != nil {
			return nil, sanitizeCDNError("decode "+chromeDownurlPath, resp.StatusCode, err, c.cookie, c.proxyURL)
		}
		dec, err := m115DecodeWithRSA(strings.TrimSpace(cipherStr), key, c.m115RSAParams())
		if err != nil {
			return nil, err
		}
		decodedPayload = dec
	} else {
		decodedPayload = trimmedData
	}

	ticket, err := parseDownurlDecodedPayload(pickCode, decodedPayload)
	if err != nil {
		return nil, err
	}
	ticket.userAgent = c.userAgent
	ticket.cookie = mergeRequestAndResponseCookies(c.cookie, resp.Cookies())
	return ticket, nil
}

func (c *HTTPClient) resolveWebDownloadURL(ctx context.Context, pickCode string) (*resolvedDownloadTicket, error) {
	q := url.Values{}
	q.Set("pickcode", pickCode)
	targetURL := c.baseURL + webDownloadPath + "?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, sanitizeCDNError("GET "+webDownloadPath, 0, err, c.cookie, c.proxyURL)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Referer", c.baseURL+"/")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, sanitizeCDNError("GET "+webDownloadPath, 0, err, c.cookie, c.proxyURL)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseByte))
	if err != nil {
		return nil, sanitizeCDNError("GET "+webDownloadPath, resp.StatusCode, err, c.cookie, c.proxyURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > defaultMaxErrorBytes {
			snippet = snippet[:defaultMaxErrorBytes]
		}
		if isRiskHTTPStatus(resp.StatusCode) || looksLikeRiskMessage(snippet) {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			c.RecordRiskError(retryAfter, fmt.Sprintf("GET %s http=%d", webDownloadPath, resp.StatusCode))
			return nil, fmt.Errorf("%w: %w: %w",
				throttle.ErrRateLimited,
				ErrRiskControl,
				&APIError{
					StatusCode:  resp.StatusCode,
					Method:      http.MethodGet,
					Path:        webDownloadPath,
					Message:     redactInlineURLs(snippet),
					RiskControl: true,
					cookie:      c.cookie,
					proxyURL:    c.proxyURL,
				},
			)
		}
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodGet,
			Path:       webDownloadPath,
			Message:    redactInlineURLs(snippet),
			cookie:     c.cookie,
			proxyURL:   c.proxyURL,
		}
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, sanitizeCDNError("decode "+webDownloadPath, resp.StatusCode, err, c.cookie, c.proxyURL)
	}
	errNo := firstNonZero(int(rawAnyInt64(raw["errNo"])), int(rawAnyInt64(raw["errno"])), int(rawAnyInt64(raw["errcode"])))
	msg := redactInlineURLs(firstNonEmpty(rawStringValue(raw["error"]), rawStringValue(raw["msg"]), rawStringValue(raw["message"])))
	if err := c.checkAPIState(http.MethodGet, webDownloadPath, resp.StatusCode, resp.Header, raw["state"], errNo, msg, false); err != nil {
		return nil, err
	}

	cdnURL := extractURLFromAnyMap(raw)
	fileName := strings.TrimSpace(rawStringValue(raw["file_name"]))
	fileSize := rawAnyInt64(raw["file_size"])
	fileID := strings.TrimSpace(rawStringValue(raw["file_id"]))
	if dataMap, ok := raw["data"].(map[string]any); ok {
		if cdnURL == "" {
			cdnURL = extractURLFromAnyMap(dataMap)
		}
		if fileName == "" {
			fileName = strings.TrimSpace(rawStringValue(dataMap["file_name"]))
		}
		if fileSize <= 0 {
			fileSize = rawAnyInt64(dataMap["file_size"])
		}
		if fileID == "" {
			fileID = strings.TrimSpace(rawStringValue(dataMap["file_id"]))
		}
	}
	if !isValidHTTPDownloadURL(cdnURL) {
		return nil, ErrDownloadURLUnavailable
	}
	return &resolvedDownloadTicket{
		pickCode:  pickCode,
		fileID:    fileID,
		fileName:  fileName,
		fileSize:  fileSize,
		cdnURL:    cdnURL,
		userAgent: c.userAgent,
		cookie:    mergeRequestAndResponseCookies(c.cookie, resp.Cookies()),
	}, nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func parseDownurlDecodedPayload(pickCode string, payload []byte) (*resolvedDownloadTicket, error) {
	var top map[string]any
	if err := json.Unmarshal(payload, &top); err != nil {
		return nil, ErrDownloadURLUnavailable
	}
	// Standard /app/chrome/downurl decoded shape:
	// { "<file_id>": { "file_name": "...", "file_size": "12345", "pick_code": "...", "url": { "url": "https://..." } } }
	if u := extractURLFromAnyMap(top); isValidHTTPDownloadURL(u) {
		return &resolvedDownloadTicket{
			pickCode: firstNonEmpty(strings.TrimSpace(rawStringValue(top["pick_code"])), pickCode),
			fileID:   strings.TrimSpace(rawStringValue(top["file_id"])),
			fileName: strings.TrimSpace(rawStringValue(top["file_name"])),
			fileSize: rawAnyInt64(top["file_size"]),
			cdnURL:   u,
		}, nil
	}
	for k, v := range top {
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		u := extractURLFromAnyMap(entry)
		if !isValidHTTPDownloadURL(u) {
			continue
		}
		fid := firstNonEmpty(strings.TrimSpace(rawStringValue(entry["file_id"])), strings.TrimSpace(k))
		return &resolvedDownloadTicket{
			pickCode: firstNonEmpty(strings.TrimSpace(rawStringValue(entry["pick_code"])), pickCode),
			fileID:   fid,
			fileName: strings.TrimSpace(rawStringValue(entry["file_name"])),
			fileSize: rawAnyInt64(entry["file_size"]),
			cdnURL:   u,
		}, nil
	}
	return nil, ErrDownloadURLUnavailable
}

func extractURLFromAnyMap(m map[string]any) string {
	for _, key := range []string{"url", "file_url", "down_url", "download_url"} {
		v, ok := m[key]
		if !ok || v == nil {
			continue
		}
		switch tv := v.(type) {
		case string:
			if s := strings.TrimSpace(tv); isValidHTTPDownloadURL(s) {
				return s
			}
		case map[string]any:
			if s := strings.TrimSpace(rawStringValue(tv["url"])); isValidHTTPDownloadURL(s) {
				return s
			}
		}
	}
	return ""
}

func isValidHTTPDownloadURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

func mergeRequestAndResponseCookies(baseCookie string, respCookies []*http.Cookie) string {
	base := strings.TrimSpace(baseCookie)
	if len(respCookies) == 0 {
		return base
	}
	parts := make([]string, 0, len(respCookies)+1)
	if base != "" {
		parts = append(parts, strings.TrimRight(base, "; "))
	}
	for _, ck := range respCookies {
		if ck == nil || strings.TrimSpace(ck.Name) == "" {
			continue
		}
		parts = append(parts, strings.TrimSpace(ck.Name)+"="+strings.TrimSpace(ck.Value))
	}
	return strings.Join(parts, "; ")
}

// ReadRange fetches at most length bytes (hard-capped at MaxSingleRangeBytes = 4 MiB)
// starting at offset from the resolved 115 CDN URL, enforcing io.LimitReader and
// immediate Body.Close() even if the upstream server ignores Range and returns 200 OK.
func (s *RangeSession) ReadRange(ctx context.Context, offset int64, length int) ([]byte, error) {
	if s == nil || s.cdnURL == "" {
		return nil, ErrDownloadURLUnavailable
	}
	if offset < 0 || length <= 0 {
		return nil, fmt.Errorf("%w: invalid range offset=%d length=%d", ErrInvalidArgument, offset, length)
	}
	if length > MaxSingleRangeBytes {
		length = MaxSingleRangeBytes
	}
	if knownSize := s.FileSize(); knownSize > 0 {
		if offset >= knownSize {
			return nil, io.EOF
		}
		if rem := knownSize - offset; int64(length) > rem {
			length = int(rem)
		}
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if s.rangeTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, s.rangeTimeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.cdnURL, nil)
	if err != nil {
		return nil, sanitizeCDNError("cdn range build", 0, err, s.cookie, s.proxyURL)
	}
	endByte := offset + int64(length) - 1
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, endByte))
	req.Header.Set("User-Agent", s.userAgent)
	req.Header.Set("Accept", "*/*")
	if s.cookie != "" && isTrusted115CookieURL(req.URL, s.allowLoopbackCookie) {
		req.Header.Set("Cookie", s.cookie)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, sanitizeCDNError("cdn range get", 0, err, s.cookie, s.proxyURL)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		if cr := strings.TrimSpace(resp.Header.Get("Content-Range")); cr != "" {
			if start, _, total, ok := parseContentRangeHeader(cr); ok {
				if total > 0 && s.FileSize() <= 0 {
					atomic.StoreInt64(&s.fileSize, total)
				}
				if start != offset {
					return nil, ErrRangeNotSupported
				}
			}
		}
		data, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(length)))
		_ = resp.Body.Close()
		if rErr != nil {
			return nil, sanitizeCDNError("cdn range read", resp.StatusCode, rErr, s.cookie, s.proxyURL)
		}
		return data, nil

	case http.StatusOK:
		// Upstream ignored Range and returned 200 OK!
		// Never read or discard gigabytes for non-zero offsets; for offset == 0,
		// strictly cap at length via io.LimitReader and close the body immediately.
		if offset > 0 {
			_ = resp.Body.Close()
			return nil, ErrRangeNotSupported
		}
		if resp.ContentLength > 0 && s.FileSize() <= 0 {
			atomic.StoreInt64(&s.fileSize, resp.ContentLength)
		}
		data, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(length)))
		_ = resp.Body.Close()
		if rErr != nil {
			return nil, sanitizeCDNError("cdn range read", resp.StatusCode, rErr, s.cookie, s.proxyURL)
		}
		return data, nil

	case http.StatusRequestedRangeNotSatisfiable:
		return nil, io.EOF

	default:
		snippetBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		snippet := redactInlineURLs(string(snippetBytes))
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable || looksLikeRiskMessage(snippet) {
			return nil, fmt.Errorf("%w: %w: cloud115 cdn range status=%d", throttle.ErrRateLimited, ErrRiskControl, resp.StatusCode)
		}
		return nil, sanitizeCDNError(fmt.Sprintf("cdn range status=%d", resp.StatusCode), resp.StatusCode, errors.New(snippet), s.cookie, s.proxyURL)
	}
}

func parseContentRangeHeader(raw string) (start int64, end int64, total int64, ok bool) {
	m := reContentRangeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 4 {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(m[1], 10, 64)
	e, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, 0, 0, false
	}
	var tot int64
	if m[3] != "*" {
		if t, err3 := strconv.ParseInt(m[3], 10, 64); err3 == nil && t > 0 {
			tot = t
		}
	}
	return s, e, tot, true
}

func redactInlineURLs(s string) string {
	if s == "" {
		return ""
	}
	return reInlineHTTPURL.ReplaceAllString(s, "<redacted-url>")
}

func sanitizeCDNError(op string, statusCode int, err error, cookie, proxyURL string) error {
	if err == nil {
		return nil
	}
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded, ErrRiskControl, throttle.ErrRateLimited, ErrRangeNotSupported, ErrDownloadURLUnavailable} {
		if errors.Is(err, sentinel) {
			return sentinel
		}
	}
	// Strip *url.Error.URL explicitly so signed CDN URLs and query tokens never surface.
	inner := err
	var uErr *url.Error
	if errors.As(err, &uErr) && uErr.Err != nil {
		inner = uErr.Err
	}
	msg := redactInlineURLs(inner.Error())
	msg = redactCookieSecrets(msg, cookie, proxyURL)
	msg = strings.TrimSpace(msg)
	if len(msg) > 200 {
		msg = msg[:200] + "..."
	}
	if statusCode > 0 {
		if msg == "" {
			return fmt.Errorf("cloud115 %s (http=%d)", op, statusCode)
		}
		return fmt.Errorf("cloud115 %s (http=%d): %s", op, statusCode, msg)
	}
	if msg == "" {
		return fmt.Errorf("cloud115 %s failed", op)
	}
	return fmt.Errorf("cloud115 %s: %s", op, msg)
}
