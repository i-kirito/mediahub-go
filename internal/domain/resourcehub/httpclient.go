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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	defaultUserAgent        = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxCustomUserAgentBytes = 512
	defaultMaxBodyBytes     = 4 << 20 // 4 MiB
	quanyibaoMaxBodyBytes   = 2 << 20 // 2 MiB
	whitelistMaxBodyBytes   = 1 << 20 // 1 MiB
	maxRedirectHops         = 10
)

// effectiveUserAgent resolves cfg.Extra["user_agent"], trimming whitespace, stripping
// CR/LF and control characters to prevent header injection, and capping length to 512 bytes.
func effectiveUserAgent(cfg ProviderConfig) string {
	if cfg.Extra == nil {
		return defaultUserAgent
	}
	raw, ok := cfg.Extra["user_agent"].(string)
	if !ok {
		return defaultUserAgent
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultUserAgent
	}
	var b strings.Builder
	if len(raw) < maxCustomUserAgentBytes {
		b.Grow(len(raw))
	} else {
		b.Grow(maxCustomUserAgentBytes)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxCustomUserAgentBytes {
			break
		}
		b.WriteRune(r)
	}
	ua := strings.TrimSpace(b.String())
	if ua == "" {
		return defaultUserAgent
	}
	return ua
}

var sensitiveRedirectHeaders = []string{
	"Cookie",
	"Authorization",
	"x-api-key",
	"x-app-id",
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
	if addr.IsLoopback() || addr.IsPrivate() || isMetadataAddr(addr) || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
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
	if h == "metadata" || h == "instance-data" || h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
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

// ValidateProxyURL allows operator-configured LAN proxies, with a separate
// policy from the external destinations reached through them.
func ValidateProxyURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: 代理 URL 格式无效", ErrInvalidArgument)
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("%w: 不支持的代理协议", ErrSSRFBlocked)
	}
	host := normalizeHost(u.Hostname())
	ip, _ := netip.ParseAddr(host)
	if !validProxyHost(host) || strings.HasPrefix(u.Host, "[") && !ip.Is6() || strings.HasSuffix(u.Host, ":") ||
		(u.Path != "" && u.Path != "/") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: 代理 URL 需要有效的主机和端口", ErrInvalidArgument)
	}
	if rawPort := u.Port(); rawPort != "" {
		if port, err := strconv.ParseUint(rawPort, 10, 16); err != nil || port == 0 {
			return nil, fmt.Errorf("%w: 代理端口无效", ErrInvalidArgument)
		}
	}
	if host == "metadata" || host == "metadata.google.internal" || host == "instance-data" ||
		host == "instance-data.ec2.internal" || isMetadataAddr(ip) {
		return nil, fmt.Errorf("%w: 禁止使用云元数据代理", ErrSSRFBlocked)
	}
	return u, nil
}

func validProxyHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.IsUnspecified() && !ip.IsMulticast()
	}
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func isMetadataAddr(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	return ip.IsLinkLocalUnicast() ||
		ip == netip.MustParseAddr("fd00:ec2::254") ||
		ip == netip.MustParseAddr("100.100.100.200") ||
		ip == netip.MustParseAddr("168.63.129.16")
}

func proxyDialContext(proxyURL *url.URL) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	host := proxyURL.Hostname()
	port := proxyURL.Port()
	if port == "" {
		port = effectivePort(proxyURL)
		if proxyURL.Scheme == "socks5" || proxyURL.Scheme == "socks5h" {
			port = "1080"
		}
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != net.JoinHostPort(host, port) {
			return nil, fmt.Errorf("%w: 代理连接目标不匹配", ErrSSRFBlocked)
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if ip.IsUnspecified() || ip.IsMulticast() || isMetadataAddr(ip) {
				return nil, fmt.Errorf("%w: 代理主机解析至受限地址", ErrSSRFBlocked)
			}
		}
		err = errors.New("代理主机没有可用地址")
		for _, ip := range ips {
			var conn net.Conn
			conn, err = dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, err
	}
}

type validatedTransport struct {
	http.RoundTripper
	allowPrivate bool
	proxied      bool
}

func (t validatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil {
		return nil, fmt.Errorf("%w: 请求目标为空", ErrSSRFBlocked)
	}
	if _, err := ValidateExternalURL(req.URL.String(), t.allowPrivate); err != nil {
		return nil, err
	}
	if t.proxied && !t.allowPrivate {
		host := req.URL.Hostname()
		if _, err := netip.ParseAddr(host); err != nil {
			ips, err := net.DefaultResolver.LookupNetIP(req.Context(), "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("%w: 无法核验代理请求目标的 DNS", ErrSSRFBlocked)
			}
			for _, ip := range ips {
				if isBlockedAddr(ip) {
					return nil, fmt.Errorf("%w: 代理请求目标解析至受限 IP", ErrSSRFBlocked)
				}
			}
		}
	}
	return t.RoundTripper.RoundTrip(req)
}

func (t validatedTransport) CloseIdleConnections() {
	if closer, ok := t.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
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
	Timeout        time.Duration
	ProxyURL       string
	AllowedURLs    []*url.URL
	AllowPrivate   bool
	UseCookieJar   bool
	NoRedirect     bool
	BaseHTTPClient *http.Client
}

func buildSafeHTTPClient(opts httpClientOptions) (*http.Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}

	var proxyURL *url.URL
	if rawProxy := strings.TrimSpace(opts.ProxyURL); rawProxy != "" {
		u, err := ValidateProxyURL(rawProxy)
		if err != nil {
			return nil, fmt.Errorf("代理地址校验失败: %w", err)
		}
		proxyURL = u
	}

	var hc http.Client
	if opts.BaseHTTPClient != nil {
		hc = *opts.BaseHTTPClient
	}
	if hc.Transport == nil {
		hc.Transport = http.DefaultTransport
	}
	if tr, ok := hc.Transport.(*http.Transport); ok {
		cloned := tr.Clone()
		cloned.Proxy = nil
		cloned.DialContext = safeDialContext(opts.AllowPrivate)
		if proxyURL != nil {
			cloned.Proxy = http.ProxyURL(proxyURL)
			cloned.DialContext = proxyDialContext(proxyURL)
		}
		cloned.DialTLSContext = nil
		cloned.DialTLS = nil
		hc.Transport = cloned
	} else if proxyURL != nil {
		return nil, fmt.Errorf("%w: 当前 HTTP transport 不支持配置代理", ErrInvalidArgument)
	}
	hc.Transport = validatedTransport{RoundTripper: hc.Transport, allowPrivate: opts.AllowPrivate, proxied: proxyURL != nil}

	if hc.Timeout <= 0 {
		hc.Timeout = timeout
	}
	if opts.UseCookieJar {
		jar, _ := cookiejar.New(nil)
		hc.Jar = jar
	} else {
		hc.Jar = nil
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
			if !sameOriginURL(origin, req.URL) {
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

var (
	antiBotTitleMarkers = []string{
		"just a moment",
		"attention required",
		"checking your browser",
		"verify you are human",
		"browser-challenge",
	}
	antiBotInterstitialMarkers = []string{
		"cdn-cgi/challenge-platform",
		"cf-browser-verification",
		"_cf_chl_opt",
		"window._cf_chl_opt",
	}
	antiBotBrowserProofMarkers = []string{
		"browser_proof_invalid",
		"browser-challenge",
	}
	antiBotNon2xxMarkers = []string{
		"cf-chl-",
		"challenge-platform",
		"cf-browser-verification",
		"cdn-cgi/challenge",
		"_cf_chl_opt",
		"just a moment...",
		"challenges.cloudflare.com",
		"attention required! | cloudflare",
		"checking your browser before accessing",
		"sorry, you have been blocked",
		"verify you are human",
		"cf-turnstile",
		"g-recaptcha",
		"browser_proof_invalid",
		"browser-challenge",
	}
)

func extractHTMLTitleLower(body string) string {
	if !strings.Contains(strings.ToLower(body), "<title") {
		return ""
	}
	doc := parseHTML(body)
	if doc == nil {
		return ""
	}
	titleNode := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.EqualFold(n.Data, "title")
	})
	if titleNode == nil {
		return ""
	}
	return strings.ToLower(nodeText(titleNode))
}

func extractVisibleHTMLTextLower(body string) string {
	doc := parseHTML(body)
	if doc == nil {
		return strings.ToLower(strings.TrimSpace(body))
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch strings.ToLower(n.Data) {
			case "head", "script", "style", "noscript", "template":
				return
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return strings.ToLower(strings.TrimSpace(strings.Join(strings.Fields(b.String()), " ")))
}

func detectJSONBrowserProofRejection(body string) (string, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF"))
	if !strings.HasPrefix(trimmed, "{") {
		return "", false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", false
	}
	if okVal, exists := obj["ok"].(bool); exists && okVal {
		return "", false
	}
	if okVal, exists := obj["success"].(bool); exists && okVal {
		return "", false
	}
	checkMap := func(m map[string]any) (string, bool) {
		if m == nil {
			return "", false
		}
		for _, field := range []string{"error", "code", "reason", "status", "msg", "message", "type", "detail", "err"} {
			v, ok := m[field].(string)
			if !ok {
				continue
			}
			lv := strings.ToLower(strings.TrimSpace(v))
			for _, marker := range antiBotBrowserProofMarkers {
				if strings.Contains(lv, marker) {
					return marker, true
				}
			}
		}
		return "", false
	}
	if sig, hit := checkMap(obj); hit {
		return sig, true
	}
	if nested, ok := obj["data"].(map[string]any); ok {
		if sig, hit := checkMap(nested); hit {
			return sig, true
		}
	}
	return "", false
}

func detectShortNonAppRejection(headers http.Header, body string) (string, bool) {
	if looksLikeJSON(headers, body) {
		return detectJSONBrowserProofRejection(body)
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF"))
	if trimmed == "" {
		return "", false
	}
	if !looksLikeHTMLDocument(headers, trimmed) {
		if len(trimmed) > 1024 {
			return "", false
		}
		lower := strings.ToLower(trimmed)
		for _, marker := range antiBotBrowserProofMarkers {
			if strings.Contains(lower, marker) {
				return marker, true
			}
		}
		return "", false
	}
	visible := extractVisibleHTMLTextLower(trimmed)
	if visible == "" || len(visible) > 256 {
		return "", false
	}
	for _, marker := range antiBotBrowserProofMarkers {
		if strings.Contains(visible, marker) {
			return marker, true
		}
	}
	return "", false
}

// detectAntiBotSignal classifies Cloudflare / Turnstile / browser-proof anti-bot blocks
// and returns a sanitized diagnostic signal name without echoing cookies or raw response text.
func detectAntiBotSignal(statusCode int, headers http.Header, body string, finalURL string) (string, bool) {
	_ = finalURL
	if headers != nil && strings.EqualFold(strings.TrimSpace(headers.Get("cf-mitigated")), "challenge") {
		return "cf-mitigated", true
	}
	if statusCode == http.StatusTooManyRequests {
		return "rate_limit", true
	}

	// JSON explicit browser_proof_invalid / browser-challenge rejection applies on any status code.
	if looksLikeJSON(headers, body) {
		if sig, hit := detectJSONBrowserProofRejection(body); hit {
			return sig, true
		}
		if statusCode >= 200 && statusCode < 300 {
			return "", false
		}
	}

	// Strong HTML <title> challenge page detection (ignores <title> strings inside <script>).
	if title := extractHTMLTitleLower(body); title != "" {
		for _, marker := range antiBotTitleMarkers {
			if strings.Contains(title, marker) {
				return "title", true
			}
		}
	}

	// Strong Cloudflare interstitial markers.
	lower := strings.ToLower(body)
	for _, marker := range antiBotInterstitialMarkers {
		if strings.Contains(lower, marker) {
			return "interstitial", true
		}
	}

	// On HTTP 2xx without cf-mitigated, avoid false positives on normal HTML pages that embed
	// Turnstile/reCAPTCHA widgets or frontend JS strings mentioning "just a moment" / "browser-challenge".
	if statusCode >= 200 && statusCode < 300 {
		if sig, hit := detectShortNonAppRejection(headers, body); hit {
			return sig, true
		}
		return "", false
	}

	// Non-2xx (including HTTP 403 / 503): retain broader Cloudflare / Turnstile / captcha detection.
	for _, marker := range antiBotNon2xxMarkers {
		if strings.Contains(lower, marker) {
			if marker == "browser_proof_invalid" || marker == "browser-challenge" {
				return marker, true
			}
			return "interstitial", true
		}
	}
	if (statusCode == http.StatusForbidden || statusCode == http.StatusServiceUnavailable) &&
		(strings.Contains(lower, "cloudflare") || strings.Contains(lower, "access denied")) {
		return "cloudflare", true
	}
	return "", false
}

// detectAntiBot detects Cloudflare / Turnstile / captcha / 429 anti-bot challenges without bypassing.
func detectAntiBot(statusCode int, headers http.Header, body string, finalURL string) error {
	signal, blocked := detectAntiBotSignal(statusCode, headers, body, finalURL)
	if !blocked {
		return nil
	}
	return fmt.Errorf("%w（诊断信号: HTTP %d / %s；请核对浏览器 Cookie、匹配 User-Agent 与相同出口代理 IP）", ErrBlocked, statusCode, signal)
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
