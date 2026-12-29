package resourcehub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	default115SnapEndpoint = "https://webapi.115.com/share/snap"
	check115Timeout        = 10 * time.Second
	check115Concurrency    = 4
	check115CacheTTL       = 5 * time.Minute
	check115CacheMaxSize   = 512
)

var (
	shareCode115Re   = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	invalid115Tokens = []string{
		"已失效",
		"已过期",
		"已取消",
		"不存在",
		"访问码错误",
		"提取码错误",
		"分享已取消",
		"分享不存在",
		"违规",
	}
)

type check115CacheEntry struct {
	res       Check115Result
	storedAt  time.Time
	expiresAt time.Time
}

// LinkChecker115 performs unauthenticated batch 115 share link validity checks
// against GET https://webapi.115.com/share/snap with bounded concurrency and short TTL cache.
type LinkChecker115 struct {
	endpoint       string
	allowPrivate   bool
	proxyURL       string
	baseHTTPClient *http.Client
	ttl            time.Duration
	nowFn          func() time.Time

	mu    sync.Mutex
	cache map[string]check115CacheEntry
}

// NewLinkChecker115 constructs a batch 115 share link checker.
func NewLinkChecker115(proxyURL string, allowPrivate bool, baseHTTPClient *http.Client) *LinkChecker115 {
	return &LinkChecker115{
		endpoint:       default115SnapEndpoint,
		allowPrivate:   allowPrivate,
		proxyURL:       proxyURL,
		baseHTTPClient: baseHTTPClient,
		ttl:            check115CacheTTL,
		nowFn:          func() time.Time { return time.Now().UTC() },
		cache:          make(map[string]check115CacheEntry, 32),
	}
}

// Normalize115ShareURL normalizes 115.com/s/<code> and 115cdn.com/s/<code> links.
// Returns (normalizedURL, shareCode, receiveCode, supported).
// 115://, magnet:, ed2k://, and arbitrary URLs return supported=false.
func Normalize115ShareURL(raw string) (normalizedURL, shareCode, receiveCode string, supported bool) {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	if trimmed == "" || strings.HasPrefix(lower, "115://") || strings.HasPrefix(lower, "magnet:") || strings.HasPrefix(lower, "ed2k://") {
		return "", "", "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", "", false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", "", "", false
	}
	host := strings.TrimPrefix(normalizeHost(u.Hostname()), "www.")
	if host != "115.com" && host != "115cdn.com" {
		return "", "", "", false
	}
	if !strings.HasPrefix(u.Path, "/s/") {
		return "", "", "", false
	}
	code := strings.Trim(strings.TrimPrefix(u.Path, "/s/"), "/")
	if idx := strings.IndexByte(code, '/'); idx >= 0 {
		code = code[:idx]
	}
	if !shareCode115Re.MatchString(code) {
		return "", "", "", false
	}
	q := u.Query()
	recv := firstNonEmpty(q.Get("password"), q.Get("receive_code"), q.Get("pwd"))
	norm := "https://115.com/s/" + code
	if recv != "" {
		norm += "?password=" + url.QueryEscape(recv)
	}
	return norm, code, recv, true
}

func parse115CodeFromURL(raw string) (string, string) {
	_, code, recv, ok := Normalize115ShareURL(raw)
	if !ok {
		return "", ""
	}
	return code, recv
}

func ShareURLFor115Check(raw, passcode string) string {
	normalized, code, embedded, ok := Normalize115ShareURL(raw)
	if !ok {
		return raw
	}
	if passcode = strings.TrimSpace(passcode); passcode != "" && passcode != embedded {
		return "https://115.com/s/" + code + "?password=" + url.QueryEscape(passcode)
	}
	return normalized
}

func (c *LinkChecker115) getCached(key string) (Check115Result, bool) {
	now := c.nowFn()
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.cache[key]
	if !ok {
		return Check115Result{}, false
	}
	if now.After(ent.expiresAt) {
		delete(c.cache, key)
		return Check115Result{}, false
	}
	res := ent.res
	res.Cached = true
	return res, true
}

func (c *LinkChecker115) putCached(key string, res Check115Result) {
	now := c.nowFn()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = make(map[string]check115CacheEntry, 32)
	}
	for k, v := range c.cache {
		if now.After(v.expiresAt) {
			delete(c.cache, k)
		}
	}
	if _, exists := c.cache[key]; !exists && len(c.cache) >= check115CacheMaxSize {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, v := range c.cache {
			if first || v.storedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.storedAt
				first = false
			}
		}
		if !first {
			delete(c.cache, oldestKey)
		}
	}
	res.Cached = false
	c.cache[key] = check115CacheEntry{
		res:       res,
		storedAt:  now,
		expiresAt: now.Add(c.ttl),
	}
}

// CheckOne validates a single URL (returning unsupported for non-115 share links).
func (c *LinkChecker115) CheckOne(ctx context.Context, rawURL string) Check115Result {
	norm, code, recv, supported := Normalize115ShareURL(rawURL)
	if !supported {
		return Check115Result{
			URL:     rawURL,
			Status:  "unsupported",
			Message: "仅支持 115.com/s/ 与 115cdn.com/s/ 分享链接验活（magnet/ed2k/115:// 不适用）",
		}
	}
	cacheKey := code + "|" + recv
	if cached, ok := c.getCached(cacheKey); ok {
		cached.URL = rawURL
		return cached
	}

	ep := c.endpoint
	if ep == "" {
		ep = default115SnapEndpoint
	}
	client, err := buildSafeHTTPClient(httpClientOptions{
		Timeout:        check115Timeout,
		ProxyURL:       c.proxyURL,
		AllowPrivate:   c.allowPrivate,
		NoRedirect:     true, // strictly NO redirects
		BaseHTTPClient: c.baseHTTPClient,
	})
	if err != nil {
		return Check115Result{
			URL:           rawURL,
			NormalizedURL: norm,
			ShareCode:     code,
			ReceiveCode:   recv,
			Status:        "unknown",
			Message:       err.Error(),
		}
	}

	reqURL, err := url.Parse(ep)
	if err != nil {
		return Check115Result{URL: rawURL, NormalizedURL: norm, ShareCode: code, ReceiveCode: recv, Status: "unknown", Message: "115 验活端点无效"}
	}
	q := reqURL.Query()
	q.Set("share_code", code)
	q.Set("cid", "0")
	q.Set("offset", "0")
	q.Set("limit", "1")
	if recv != "" {
		q.Set("receive_code", recv)
	}
	reqURL.RawQuery = q.Encode()

	reqCtx, cancel := context.WithTimeout(ctx, check115Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return Check115Result{URL: rawURL, NormalizedURL: norm, ShareCode: code, ReceiveCode: recv, Status: "unknown", Message: err.Error()}
	}
	req.Header.Set("Referer", "https://115.com/s/"+code)
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := client.Do(req)
	if err != nil {
		return Check115Result{
			URL:           rawURL,
			NormalizedURL: norm,
			ShareCode:     code,
			ReceiveCode:   recv,
			Status:        "unknown",
			Message:       "网络请求失败: " + truncateRunes(redactSecretsText(err.Error(), c.proxyURL), 120),
		}
	}
	raw, _, rErr := readBodyCapped(resp.Body, 512<<10)
	resp.Body.Close()
	if rErr != nil || resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("115 接口返回 HTTP %d", resp.StatusCode)
		if rErr != nil {
			msg = "读取 115 响应失败"
		}
		return Check115Result{
			URL:           rawURL,
			NormalizedURL: norm,
			ShareCode:     code,
			ReceiveCode:   recv,
			Status:        "unknown",
			Message:       msg,
		}
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return Check115Result{
			URL:           rawURL,
			NormalizedURL: norm,
			ShareCode:     code,
			ReceiveCode:   recv,
			Status:        "unknown",
			Message:       "115 响应非有效 JSON 对象",
		}
	}

	state, _ := parsed["state"].(bool)
	errText := firstNonEmpty(stringifyAny(parsed["error"]), stringifyAny(parsed["message"]), stringifyAny(parsed["msg"]))
	res := Check115Result{
		URL:           rawURL,
		NormalizedURL: norm,
		ShareCode:     code,
		ReceiveCode:   recv,
	}
	if state {
		res.Status = "valid"
		res.Message = "链接有效"
		c.putCached(cacheKey, res)
		return res
	}
	isInvalid := false
	for _, tok := range invalid115Tokens {
		if strings.Contains(errText, tok) {
			isInvalid = true
			break
		}
	}
	if isInvalid {
		res.Status = "invalid"
		res.Message = errText
		c.putCached(cacheKey, res)
		return res
	}
	res.Status = "unknown"
	res.Message = firstNonEmpty(errText, "115 返回 state=false 但缺少明确原因")
	return res
}

// CheckBatch verifies multiple URLs with bounded concurrency (4) preserving input order.
func (c *LinkChecker115) CheckBatch(ctx context.Context, urls []string) []Check115Result {
	out := make([]Check115Result, len(urls))
	if len(urls) == 0 {
		return out
	}
	sem := make(chan struct{}, check115Concurrency)
	var wg sync.WaitGroup
	for i, raw := range urls {
		wg.Add(1)
		go func(idx int, u string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				out[idx] = Check115Result{URL: u, Status: "unknown", Message: "验活已取消"}
				return
			}
			out[idx] = c.CheckOne(ctx, u)
		}(i, raw)
	}
	wg.Wait()
	return out
}
