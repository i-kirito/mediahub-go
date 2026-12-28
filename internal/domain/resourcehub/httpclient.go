package resourcehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	defaultUserAgent      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	defaultMaxBodyBytes   = 4 << 20 // 4 MiB
	quanyibaoMaxBodyBytes = 2 << 20 // 2 MiB
	whitelistMaxBodyBytes = 1 << 20 // 1 MiB
	maxRedirectHops       = 10
)

var sensitiveRedirectHeaders = []string{
	"Cookie",
	"Authorization",
	"x-api-key",
	"x-app-key",
	"x-app-user-token",
	"X-CSRFToken",
}

// isBlockedAddr reports whether addr is loopback, private, link-local, multicast, unspecified, or CGNAT.
func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	// Block RFC 6598 CGNAT (100.64.0.0/10) and IPv4 benchmark/reserved ranges.
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 100 && (b[1]&0xc0) == 64 {
			return true
		}
		if b[0] == 0 || b[0] >= 240 {
			return true
		}
	}
	return false
}

func isBlockedHostname(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return true
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return isBlockedAddr(addr)
	}
	return false
}

// ValidateExternalURL enforces http/https schemes and SSRF private/loopback IP blocking.
// allowPrivate is ONLY set true by explicit test seams for httptest.Server.
func ValidateExternalURL(raw string, allowPrivate bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: URL 不能为空", ErrInvalidArgument)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: URL 格式无效", ErrInvalidArgument)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: 仅允许 http 或 https 协议", ErrSSRFBlocked)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: URL 缺少有效主机名", ErrInvalidArgument)
	}
	if !allowPrivate && isBlockedHostname(host) {
		return nil, fmt.Errorf("%w: 禁止访问内网或回环主机 (%s)", ErrSSRFBlocked, host)
	}
	return u, nil
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

// sameSiteHost checks strict hostname + IP port scoping so credentials never leak cross-host.
func sameSiteHost(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	ha := normalizeHost(a.Hostname())
	hb := normalizeHost(b.Hostname())
	if ha == "" || hb == "" {
		return false
	}
	if ha != hb {
		return false
	}
	if _, err := netip.ParseAddr(ha); err == nil {
		return effectivePort(a) == effectivePort(b)
	}
	return true
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// sameOriginURL enforces exact scheme + host + port equality (required by wn4k / quanyibao).
func sameOriginURL(base, target *url.URL) bool {
	if base == nil || target == nil {
		return false
	}
	return strings.EqualFold(base.Scheme, target.Scheme) &&
		normalizeHost(base.Hostname()) == normalizeHost(target.Hostname()) &&
		effectivePort(base) == effectivePort(target)
}

func urlBelongsToAllowedHosts(target *url.URL, allowed []*url.URL) bool {
	if target == nil {
		return false
	}
	for _, ref := range allowed {
		if sameSiteHost(ref, target) {
			return true
		}
	}
	return false
}

func stripSensitiveHeaders(h http.Header) {
	if h == nil {
		return
	}
	for _, k := range sensitiveRedirectHeaders {
		h.Del(k)
	}
}

func safeDialContext(allowPrivate bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("%w: 无效地址 %q", ErrSSRFBlocked, addr)
		}
		if allowPrivate {
			return dialer.DialContext(ctx, network, addr)
		}
		if isBlockedHostname(host) {
			return nil, fmt.Errorf("%w: 禁止连接内网或回环地址 (%s)", ErrSSRFBlocked, host)
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if isBlockedAddr(ip) {
				return nil, fmt.Errorf("%w: 禁止连接内网 IP (%s)", ErrSSRFBlocked, ip.String())
			}
			return dialer.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("无法解析主机 %s", host)
		}
		var allowed []netip.Addr
		for _, ip := range ips {
			if isBlockedAddr(ip) {
				return nil, fmt.Errorf("%w: 主机 %s 解析至受限内网 IP (%s)", ErrSSRFBlocked, host, ip.String())
			}
			allowed = append(allowed, ip)
		}
		var lastErr error
		for _, ip := range allowed {
			conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		return nil, lastErr
	}
}

type httpClientOptions struct {
	Timeout         time.Duration
	ProxyURL        string
	AllowedURLs     []*url.URL
	AllowPrivate    bool
	UseCookieJar    bool
	NoRedirect      bool
	BaseHTTPClient  *http.Client
}

func buildSafeHTTPClient(opts httpClientOptions) (*http.Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}

	var proxyURL *url.URL
	if rawProxy := strings.TrimSpace(opts.ProxyURL); rawProxy != "" {
		u, err := ValidateExternalURL(rawProxy, opts.AllowPrivate)
		if err != nil {
			return nil, fmt.Errorf("代理地址校验失败: %w", err)
		}
		proxyURL = u
	}

	var hc http.Client
	if opts.BaseHTTPClient != nil {
		hc = *opts.BaseHTTPClient
		if opts.BaseHTTPClient.Transport != nil {
			if tr, ok := opts.BaseHTTPClient.Transport.(*http.Transport); ok {
				cloned := tr.Clone()
				if proxyURL != nil {
					cloned.Proxy = http.ProxyURL(proxyURL)
				}
				if !opts.AllowPrivate {
					cloned.DialContext = safeDialContext(false)
				}
				hc.Transport = cloned
			}
		}
	} else {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = safeDialContext(opts.AllowPrivate)
		if proxyURL != nil {
			tr.Proxy = http.ProxyURL(proxyURL)
		} else {
			tr.Proxy = nil
		}
		hc = http.Client{
			Timeout:   timeout,
			Transport: tr,
		}
	}

	if hc.Timeout <= 0 {
		hc.Timeout = timeout
	}
	if opts.UseCookieJar {
		jar, _ := cookiejar.New(nil)
		hc.Jar = jar
	}
	if opts.NoRedirect {
		hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	} else {
		hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirectHops {
				return errors.New("重定向次数超过安全上限 (10)")
			}
			if req.URL == nil {
				return fmt.Errorf("%w: 重定向目标为空", ErrSSRFBlocked)
			}
			if _, err := ValidateExternalURL(req.URL.String(), opts.AllowPrivate); err != nil {
				return err
			}
			origin := via[0].URL
			sameAsOrigin := sameSiteHost(origin, req.URL)
			inAllowed := len(opts.AllowedURLs) > 0 && urlBelongsToAllowedHosts(req.URL, opts.AllowedURLs)
			if !sameAsOrigin && !inAllowed {
				stripSensitiveHeaders(req.Header)
			}
			return nil
		}
	}
	return &hc, nil
}

func readBodyCapped(r io.Reader, limit int64) ([]byte, bool, error) {
	if r == nil {
		return nil, false, nil
	}
	if limit <= 0 {
		limit = defaultMaxBodyBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

func looksLikeJSON(headers http.Header, body string) bool {
	ct := ""
	if headers != nil {
		ct = strings.ToLower(strings.TrimSpace(headers.Get("Content-Type")))
	}
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return false
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF"))
	return (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed))
}

func looksLikeHTMLDocument(headers http.Header, body string) bool {
	ct := ""
	if headers != nil {
		ct = strings.ToLower(strings.TrimSpace(headers.Get("Content-Type")))
	}
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF")))
	return strings.HasPrefix(trimmed, "<!doctype html") ||
		strings.HasPrefix(trimmed, "<html") ||
		strings.HasPrefix(trimmed, "<head") ||
		strings.HasPrefix(trimmed, "<title")
}

// detectAntiBot detects Cloudflare / Turnstile / captcha / 429 anti-bot challenges without bypassing.
func detectAntiBot(statusCode int, headers http.Header, body string, finalURL string) error {
	if headers != nil && strings.EqualFold(strings.TrimSpace(headers.Get("cf-mitigated")), "challenge") {
		return fmt.Errorf("%w（检测到 cf-mitigated: challenge，请手动获取 Cookie 或配置代理）", ErrBlocked)
	}
	if statusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%w（HTTP 429 触发限流/人机校验，请稍后重试或更新 Cookie）", ErrBlocked)
	}
	if statusCode >= 200 && statusCode < 300 && looksLikeJSON(headers, body) {
		return nil
	}
	lower := strings.ToLower(body)
	if strings.Contains(lower, "cf-chl-") ||
		strings.Contains(lower, "challenge-platform") ||
		strings.Contains(lower, "cf-browser-verification") ||
		strings.Contains(lower, "cdn-cgi/challenge") ||
		strings.Contains(lower, "<title>just a moment") ||
		strings.Contains(lower, "just a moment...") ||
		strings.Contains(lower, "challenges.cloudflare.com") ||
		strings.Contains(lower, "attention required! | cloudflare") ||
		strings.Contains(lower, "checking your browser before accessing") ||
		strings.Contains(lower, "cf-turnstile") ||
		strings.Contains(lower, "g-recaptcha") {
		return fmt.Errorf("%w（检测到 Cloudflare / Turnstile / 验证码拦截，请在浏览器完成验证后填入有效 Cookie）", ErrBlocked)
	}
	if statusCode == http.StatusForbidden && (strings.Contains(lower, "cloudflare") || strings.Contains(lower, "access denied")) {
		return fmt.Errorf("%w（HTTP 403 访问被站方防护拦截，请检查 Cookie 或代理）", ErrBlocked)
	}
	_ = finalURL
	return nil
}

// rejectUnexpectedHTML ensures JSON API calls reject reverse-proxy 200 HTML error/landing pages cleanly.
func rejectUnexpectedHTML(statusCode int, headers http.Header, body string) error {
	if err := detectAntiBot(statusCode, headers, body, ""); err != nil {
		return err
	}
	if looksLikeHTMLDocument(headers, body) {
		return fmt.Errorf("上游返回了 HTML 页面而非 JSON（可能为反向代理拦截、登录跳转或维护页，HTTP %d）", statusCode)
	}
	return nil
}

func resolveURL(base *url.URL, ref string) (*url.URL, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("%w: 相对地址为空", ErrInvalidArgument)
	}
	u, err := url.Parse(ref)
	if err != nil {
		return nil, err
	}
	if base != nil {
		return base.ResolveReference(u), nil
	}
	return u, nil
}

func applyScopedCookie(req *http.Request, cookie string, allowed []*url.URL) {
	c := strings.TrimSpace(cookie)
	if c == "" || req == nil || req.URL == nil {
		return
	}
	if urlBelongsToAllowedHosts(req.URL, allowed) {
		req.Header.Set("Cookie", c)
	}
}
