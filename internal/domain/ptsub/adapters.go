package ptsub

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	defaultSiteUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxFeedResponseBytes = 8 << 20 // 8 MiB
	maxHTMLResponseBytes = 4 << 20 // 4 MiB
	maxSiteRedirects     = 10
	maxBencodeDepth      = 64
)

var (
	digitsOnlyRe = regexp.MustCompile(`^[0-9,]+$`)
	idQueryRe    = regexp.MustCompile(`[?&]id=([0-9]+)`)
)

// validateHTTPURL enforces that outbound PT site URLs strictly use http or https with a non-empty host.
func validateHTTPURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: URL 格式无效", ErrInvalidArgument)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: 仅支持 http 或 https 协议的 URL", ErrInvalidArgument)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return nil, fmt.Errorf("%w: URL 缺少有效主机名", ErrInvalidArgument)
	}
	return u, nil
}

func isIPHost(host string) bool {
	_, err := netip.ParseAddr(strings.TrimSpace(host))
	return err == nil
}

func matchSiteHostOrSubdomain(targetHost, targetPort, allowedHost, allowedPort string) bool {
	th := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(targetHost), "."))
	ah := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(allowedHost), "."))
	if th == "" || ah == "" {
		return false
	}
	if isIPHost(ah) {
		if th != ah {
			return false
		}
		if allowedPort != "" {
			return targetPort == allowedPort
		}
		return true
	}
	return th == ah || strings.HasSuffix(th, "."+ah)
}

// urlBelongsToSite reports whether target belongs to site (matching site.Domain / subdomain,
// or matching site.SiteURL / site.RSSURL host; IP hosts enforce port equality when configured).
func urlBelongsToSite(target *url.URL, site PTSite) bool {
	if target == nil {
		return false
	}
	tHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target.Hostname()), "."))
	if tHost == "" {
		return false
	}
	tPort := target.Port()

	// Check explicit SiteURL and RSSURL first (preserving port for IP-literal hosts).
	hasExplicitIPPort := false
	for _, rawRef := range []string{site.SiteURL, site.RSSURL} {
		if strings.TrimSpace(rawRef) == "" {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(rawRef))
		if err != nil || u.Hostname() == "" {
			continue
		}
		refHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
		refPort := u.Port()
		if isIPHost(refHost) && refPort != "" {
			hasExplicitIPPort = true
		}
		if matchSiteHostOrSubdomain(tHost, tPort, refHost, refPort) {
			return true
		}
	}

	siteDomain := NormalizeDomain(site.Domain)
	if siteDomain != "" {
		// When site.Domain is an IP literal and SiteURL/RSSURL already specifies a port,
		// do not match arbitrary ports on that IP.
		if isIPHost(siteDomain) && hasExplicitIPPort {
			return false
		}
		if matchSiteHostOrSubdomain(tHost, tPort, siteDomain, "") {
			return true
		}
	}
	return false
}

func (s *Service) httpClientForSite(site PTSite, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	var hc http.Client
	if s != nil && s.httpClient != nil {
		hc = *s.httpClient
	} else {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if site.ProxyEnabled && s != nil && strings.TrimSpace(s.proxyURL) != "" {
			if u, err := url.Parse(strings.TrimSpace(s.proxyURL)); err == nil && u.Scheme != "" && u.Host != "" {
				tr.Proxy = http.ProxyURL(u)
			}
		}
		hc = http.Client{
			Timeout:   timeout,
			Transport: tr,
		}
	}
	if hc.Timeout <= 0 {
		hc.Timeout = timeout
	}
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxSiteRedirects {
			return errors.New("重定向次数超过安全上限")
		}
		if req.URL == nil {
			return fmt.Errorf("%w: 重定向目标 URL 无效", ErrInvalidArgument)
		}
		scheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
		if (scheme != "http" && scheme != "https") || strings.TrimSpace(req.URL.Hostname()) == "" {
			return fmt.Errorf("%w: 拒绝重定向至非 http/https 地址", ErrInvalidArgument)
		}
		if !urlBelongsToSite(req.URL, site) {
			req.Header.Del("Cookie")
			req.Header.Del("Authorization")
			req.Header.Del("x-api-key")
			req.Header.Del("Referer")
		}
		return nil
	}
	return &hc
}

func effectiveUA(site PTSite) string {
	if ua := strings.TrimSpace(site.UserAgent); ua != "" {
		return ua
	}
	return defaultSiteUserAgent
}

func applySiteHeaders(req *http.Request, site PTSite, includeAPIKey bool) {
	req.Header.Set("User-Agent", effectiveUA(site))
	if req.URL == nil || !urlBelongsToSite(req.URL, site) {
		return
	}
	if c := strings.TrimSpace(site.Cookie); c != "" {
		req.Header.Set("Cookie", c)
	}
	if includeAPIKey {
		if k := strings.TrimSpace(site.APIKey); k != "" {
			req.Header.Set("x-api-key", k)
		}
	}
}

func isLikelyNonHTMLMachinePayload(headers http.Header, body string) bool {
	ct := ""
	if headers != nil {
		ct = strings.ToLower(strings.TrimSpace(headers.Get("Content-Type")))
	}
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return false
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return false
	}
	// Strip UTF-8 BOM if present.
	trimmed = strings.TrimPrefix(trimmed, "\uFEFF")
	// Valid JSON object or array
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
		return true
	}
	// Valid RSS / Atom / Torznab XML
	lowerHead := strings.ToLower(trimmed)
	if strings.HasPrefix(lowerHead, "<?xml") || strings.HasPrefix(lowerHead, "<rss") || strings.HasPrefix(lowerHead, "<feed") {
		return true
	}
	// Valid bencode torrent dictionary (non-HTML content type or starts with bencode key like d8:announce / d4:info)
	if len(body) >= 4 && body[0] == 'd' {
		if strings.Contains(ct, "bittorrent") || strings.Contains(ct, "octet-stream") {
			return true
		}
		if _, _, ok := readBencodeString([]byte(body), 1); ok {
			return true
		}
	}
	return false
}

// detectAntiBotOrLogin checks HTTP status, headers, and body for Cloudflare / anti-bot challenges or login redirects.
// Per security & compliance rules, we NEVER attempt to bypass anti-bot protections; we fail clearly in Chinese.
func detectAntiBotOrLogin(statusCode int, headers http.Header, body string, finalURL string) error {
	if headers != nil {
		if strings.EqualFold(strings.TrimSpace(headers.Get("cf-mitigated")), "challenge") {
			return fmt.Errorf("%w（检测到 cf-mitigated: challenge，暂不支持自动绕过）", ErrAntiBotBlocked)
		}
	}
	lowerURL := strings.ToLower(finalURL)
	if strings.Contains(lowerURL, "/login.php") || strings.Contains(lowerURL, "/takelogin.php") {
		return fmt.Errorf("%w（被重定向至登录页）", ErrSiteAuthRequired)
	}
	// Avoid false positives on valid HTTP 2xx JSON/XML/bencode payloads whose torrent titles/descriptions
	// happen to contain phrases like "not logged in", "请先登录", or "just a moment...".
	if statusCode >= 200 && statusCode < 300 && isLikelyNonHTMLMachinePayload(headers, body) {
		return nil
	}

	lower := strings.ToLower(body)
	if strings.Contains(lower, "cf-chl-") ||
		strings.Contains(lower, "just a moment...") ||
		strings.Contains(lower, "<title>just a moment") ||
		strings.Contains(lower, "challenges.cloudflare.com") ||
		strings.Contains(lower, "attention required! | cloudflare") ||
		strings.Contains(lower, "checking your browser before accessing") ||
		strings.Contains(lower, "cf-turnstile") {
		return fmt.Errorf("%w（检测到 Cloudflare / 验证码拦截，暂不支持自动绕过，请检查代理或稍后重试）", ErrAntiBotBlocked)
	}

	if strings.Contains(lower, "takelogin.php") ||
		(strings.Contains(lower, "login.php") && strings.Contains(lower, "password")) ||
		strings.Contains(lower, "请先登录") ||
		strings.Contains(lower, "not logged in") {
		return fmt.Errorf("%w（页面包含登录表单，请检查并更新 Cookie/API Key）", ErrSiteAuthRequired)
	}

	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		if strings.Contains(lower, "cloudflare") || strings.Contains(lower, "captcha") {
			return fmt.Errorf("%w（HTTP %d 拦截）", ErrAntiBotBlocked, statusCode)
		}
		return fmt.Errorf("%w（HTTP %d 鉴权失败）", ErrSiteAuthRequired, statusCode)
	}
	return nil
}

// FetchSiteRSS fetches and parses a PT site's RSS 2.0 or Atom feed.
func (s *Service) FetchSiteRSS(ctx context.Context, site PTSite) ([]TorrentCandidate, error) {
	rssURL := strings.TrimSpace(site.RSSURL)
	if rssURL == "" {
		return nil, fmt.Errorf("%w: 站点 %s 未配置 RSS 地址", ErrInvalidArgument, site.Name)
	}
	if _, err := validateHTTPURL(rssURL); err != nil {
		return nil, err
	}
	hc := s.httpClientForSite(site, 20*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rssURL, nil)
	if err != nil {
		return nil, redactError(err, site.RSSURL, site.Cookie, site.APIKey)
	}
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.5")
	applySiteHeaders(req, site, site.AdapterType == AdapterMTeamV2)

	resp, err := hc.Do(req)
	if err != nil {
		return nil, redactError(fmt.Errorf("RSS 请求失败: %w", err), site.RSSURL, site.Cookie, site.APIKey)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedResponseBytes))
	if err != nil {
		return nil, redactError(fmt.Errorf("读取 RSS 响应失败: %w", err), site.RSSURL, site.Cookie, site.APIKey)
	}
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if blockErr := detectAntiBotOrLogin(resp.StatusCode, resp.Header, string(body), finalURL); blockErr != nil {
		return nil, blockErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("RSS 接口返回异常 HTTP %d", resp.StatusCode)
	}
	items, err := ParseFeedXML(body, site)
	if err != nil {
		return nil, redactError(err, site.RSSURL, site.Cookie, site.APIKey)
	}
	return items, nil
}

// SearchSite dispatches a keyword search using the site's configured adapter_type.
func (s *Service) SearchSite(ctx context.Context, site PTSite, keyword, mediaType string) ([]TorrentCandidate, error) {
	switch site.AdapterType {
	case AdapterMTeamV2:
		return s.searchMTeamV2(ctx, site, keyword, mediaType)
	case AdapterNexusPHP:
		return s.searchNexusPHP(ctx, site, keyword)
	case AdapterTorznab:
		return s.searchTorznab(ctx, site, keyword)
	case AdapterRSSGeneric:
		// Generic RSS sites filter cached/live RSS items by keyword.
		items, err := s.FetchSiteRSS(ctx, site)
		if err != nil {
			return nil, err
		}
		kw := strings.ToLower(strings.TrimSpace(keyword))
		if kw == "" {
			return items, nil
		}
		filtered := make([]TorrentCandidate, 0)
		for _, it := range items {
			hay := strings.ToLower(it.Title + " " + it.Subtitle)
			if strings.Contains(hay, kw) {
				filtered = append(filtered, it)
			}
		}
		return filtered, nil
	default:
		return nil, fmt.Errorf("%w: 不支持的站点适配器 %q", ErrInvalidArgument, site.AdapterType)
	}
}

// ---------------- M-Team v2 API Adapter ----------------

func (s *Service) searchMTeamV2(ctx context.Context, site PTSite, keyword, mediaType string) ([]TorrentCandidate, error) {
	base := strings.TrimRight(strings.TrimSpace(site.SiteURL), "/")
	if base == "" {
		return nil, fmt.Errorf("%w: 站点 %s 未配置 site_url", ErrInvalidArgument, site.Name)
	}
	if _, err := validateHTTPURL(base); err != nil {
		return nil, err
	}
	apiKey := strings.TrimSpace(site.APIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("%w: M-Team v2 站点 %s 未配置 API Key (x-api-key)", ErrSiteAuthRequired, site.Name)
	}
	mode := "normal"
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		mode = "movie"
	case "tv":
		mode = "tvshow"
	}

	payload := map[string]any{
		"keyword":    strings.TrimSpace(keyword),
		"pageNumber": 1,
		"pageSize":   30,
		"mode":       mode,
	}
	rawBody, _ := json.Marshal(payload)

	hc := s.httpClientForSite(site, 20*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/torrent/search", bytes.NewReader(rawBody))
	if err != nil {
		return nil, redactError(err, apiKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	applySiteHeaders(req, site, true)

	resp, err := hc.Do(req)
	if err != nil {
		return nil, redactError(fmt.Errorf("M-Team v2 搜索请求失败: %w", err), apiKey)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLResponseBytes))
	if err != nil {
		return nil, redactError(fmt.Errorf("读取 M-Team v2 响应失败: %w", err), apiKey)
	}
	if blockErr := detectAntiBotOrLogin(resp.StatusCode, resp.Header, string(data), ""); blockErr != nil {
		return nil, blockErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("M-Team v2 搜索返回 HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Data    struct {
			Data []struct {
				ID          json.RawMessage `json:"id"`
				Name        string          `json:"name"`
				SmallDescr  string          `json:"smallDescr"`
				Size        FlexInt64       `json:"size"`
				Seeders     FlexInt64       `json:"seeders"`
				Leechers    FlexInt64       `json:"leechers"`
				Discount    string          `json:"discount"`
				CreatedDate string          `json:"createdDate"`
				Status      *struct {
					Seeders  FlexInt64 `json:"seeders"`
					Leechers FlexInt64 `json:"leechers"`
					Discount string    `json:"discount"`
				} `json:"status"`
			} `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("M-Team v2 搜索结果 JSON 解析失败: %w", err)
	}
	codeStr := strings.Trim(strings.TrimSpace(string(parsed.Code)), `"`)
	if codeStr != "" && codeStr != "0" && codeStr != "200" {
		msg := strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = "未知错误"
		}
		return nil, fmt.Errorf("M-Team v2 API 返回错误 (code=%s): %s", codeStr, msg)
	}

	out := make([]TorrentCandidate, 0, len(parsed.Data.Data))
	for _, it := range parsed.Data.Data {
		tid := strings.Trim(strings.TrimSpace(string(it.ID)), `"`)
		seeders := int(it.Seeders)
		leechers := int(it.Leechers)
		discountRaw := strings.TrimSpace(it.Discount)
		if it.Status != nil {
			if seeders == 0 && it.Status.Seeders > 0 {
				seeders = int(it.Status.Seeders)
			}
			if leechers == 0 && it.Status.Leechers > 0 {
				leechers = int(it.Status.Leechers)
			}
			if discountRaw == "" {
				discountRaw = strings.TrimSpace(it.Status.Discount)
			}
		}

		discLabel, isFree, is2x := parseMTeamDiscount(discountRaw)
		cand := TorrentCandidate{
			SiteID:      site.ID,
			SiteName:    site.Name,
			SiteDomain:  site.Domain,
			AdapterType: site.AdapterType,
			TorrentID:   tid,
			Title:       strings.TrimSpace(it.Name),
			Subtitle:    strings.TrimSpace(it.SmallDescr),
			GUID:        fmt.Sprintf("mteam:%s", tid),
			SizeBytes:   int64(it.Size),
			Seeders:     seeders,
			Leechers:    leechers,
			Discount:    discLabel,
			IsFree:      isFree,
			Is2xFree:    is2x,
			PubDate:     strings.TrimSpace(it.CreatedDate),
			MatchedTags: []string{},
		}
		enrichCandidateMetadata(&cand)
		out = append(out, cand)
	}
	return out, nil
}

func parseMTeamDiscount(raw string) (label string, isFree bool, is2x bool) {
	u := strings.ToUpper(strings.TrimSpace(raw))
	switch u {
	case "_2X_FREE", "2X_FREE", "FREE_2X", "2XFREE":
		return "2xFree", true, true
	case "FREE":
		return "Free", true, false
	case "PERCENT_50", "_2X_PERCENT_50":
		return "50%", false, false
	case "PERCENT_30":
		return "30%", false, false
	case "NORMAL", "":
		return "", false, false
	default:
		if strings.Contains(u, "2X") && strings.Contains(u, "FREE") {
			return "2xFree", true, true
		}
		if strings.Contains(u, "FREE") {
			return "Free", true, false
		}
		return u, false, false
	}
}

// GenMTeamDlToken exchanges an M-Team v2 torrent ID for a one-time torrent download URL.
func (s *Service) GenMTeamDlToken(ctx context.Context, site PTSite, torrentID string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(site.SiteURL), "/")
	tid := strings.TrimSpace(torrentID)
	apiKey := strings.TrimSpace(site.APIKey)
	if base == "" || tid == "" {
		return "", fmt.Errorf("%w: 缺少站点地址或 torrent_id", ErrInvalidArgument)
	}
	if _, err := validateHTTPURL(base); err != nil {
		return "", err
	}
	if apiKey == "" {
		return "", fmt.Errorf("%w: M-Team v2 站点缺少 API Key", ErrSiteAuthRequired)
	}

	form := url.Values{}
	form.Set("id", tid)
	endpoint := base + "/api/torrent/genDlToken?id=" + url.QueryEscape(tid)
	hc := s.httpClientForSite(site, 15*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", redactError(err, apiKey)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	applySiteHeaders(req, site, true)

	resp, err := hc.Do(req)
	if err != nil {
		return "", redactError(fmt.Errorf("M-Team genDlToken 请求失败: %w", err), apiKey)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", redactError(err, apiKey)
	}
	if blockErr := detectAntiBotOrLogin(resp.StatusCode, resp.Header, string(data), ""); blockErr != nil {
		return "", blockErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("M-Team genDlToken 返回 HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Data    string          `json:"data"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf("M-Team genDlToken 响应解析失败: %w", err)
	}
	codeStr := strings.Trim(strings.TrimSpace(string(parsed.Code)), `"`)
	if codeStr != "" && codeStr != "0" && codeStr != "200" {
		return "", fmt.Errorf("M-Team genDlToken 返回错误 (code=%s): %s", codeStr, parsed.Message)
	}
	dlURL := strings.TrimSpace(parsed.Data)
	if dlURL == "" {
		return "", fmt.Errorf("M-Team genDlToken 未返回有效下载链接")
	}
	return dlURL, nil
}

// ---------------- NexusPHP HTML Search Adapter ----------------

func (s *Service) searchNexusPHP(ctx context.Context, site PTSite, keyword string) ([]TorrentCandidate, error) {
	base := strings.TrimRight(strings.TrimSpace(site.SiteURL), "/")
	if base == "" {
		return nil, fmt.Errorf("%w: 站点 %s 未配置 site_url", ErrInvalidArgument, site.Name)
	}
	if _, err := validateHTTPURL(base); err != nil {
		return nil, err
	}
	searchURL := base + "/torrents.php?search=" + url.QueryEscape(strings.TrimSpace(keyword))
	hc := s.httpClientForSite(site, 20*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return nil, redactError(err, site.Cookie, site.APIKey)
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	applySiteHeaders(req, site, false)

	resp, err := hc.Do(req)
	if err != nil {
		return nil, redactError(fmt.Errorf("NexusPHP 搜索请求失败: %w", err), site.Cookie, site.APIKey)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLResponseBytes))
	if err != nil {
		return nil, redactError(fmt.Errorf("读取 NexusPHP 页面失败: %w", err), site.Cookie, site.APIKey)
	}
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if blockErr := detectAntiBotOrLogin(resp.StatusCode, resp.Header, string(body), finalURL); blockErr != nil {
		return nil, blockErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("NexusPHP 页面返回异常 HTTP %d", resp.StatusCode)
	}
	return ParseNexusPHPTorrentsHTML(body, site)
}

// ParseNexusPHPTorrentsHTML parses standard NexusPHP `table.torrents` rows into TorrentCandidates.
func ParseNexusPHPTorrentsHTML(htmlBytes []byte, site PTSite) ([]TorrentCandidate, error) {
	doc, err := html.Parse(bytes.NewReader(htmlBytes))
	if err != nil {
		return nil, fmt.Errorf("NexusPHP HTML 解析失败: %w", err)
	}
	baseRaw := strings.TrimRight(strings.TrimSpace(site.SiteURL), "/")
	if baseRaw == "" {
		if dom := NormalizeDomain(site.Domain); dom != "" {
			baseRaw = "https://" + dom
		}
	}
	baseURL, _ := url.Parse(baseRaw + "/")

	table := findElement(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "table" && hasClass(n, "torrents")
	})
	if table == nil {
		return []TorrentCandidate{}, nil
	}

	rows := directTableRows(table)
	out := make([]TorrentCandidate, 0, len(rows))
	for _, tr := range rows {
		tds := directChildren(tr, "td")
		if len(tds) < 3 {
			continue
		}
		var title, subtitle, dlHref, magnetHref, formDLAction, formDLMethod, torrentID string
		var isFree, is2xFree bool
		var discount string
		var sizeBytes int64
		var seeders, leechers int
		sizeColIdx := -1

		// 1. Inspect every td for torrent details / download link / promotion icons / size.
		for idx, td := range tds {
			// Check for details.php / download.php anchors and fallback download.php forms.
			walkNode(td, func(n *html.Node) {
				if n.Type != html.ElementNode {
					return
				}
				switch n.Data {
				case "a":
					href := strings.TrimSpace(getAttr(n, "href"))
					lowerHref := strings.ToLower(href)
					if strings.Contains(lowerHref, "details.php") && title == "" {
						if tAttr := strings.TrimSpace(getAttr(n, "title")); tAttr != "" {
							title = tAttr
						} else {
							title = cleanWhitespace(nodeText(n))
						}
						if m := idQueryRe.FindStringSubmatch(href); len(m) == 2 && torrentID == "" {
							torrentID = m[1]
						}
					}
					if strings.Contains(lowerHref, "download.php") && dlHref == "" {
						dlHref = href
						if m := idQueryRe.FindStringSubmatch(href); len(m) == 2 {
							torrentID = m[1]
						}
					}
					if strings.HasPrefix(lowerHref, "magnet:") && magnetHref == "" {
						magnetHref = href
					}
				case "form":
					action := strings.TrimSpace(getAttr(n, "action"))
					if strings.Contains(strings.ToLower(action), "download.php") && formDLAction == "" {
						formDLAction = action
						formDLMethod = strings.TrimSpace(getAttr(n, "method"))
					}
				case "img":
					cls := strings.ToLower(getAttr(n, "class"))
					alt := strings.ToLower(getAttr(n, "alt") + " " + getAttr(n, "title"))
					if strings.Contains(cls, "pro_free2up") || strings.Contains(cls, "twoupfree") || strings.Contains(alt, "2x free") || strings.Contains(alt, "2xfree") {
						isFree = true
						is2xFree = true
						discount = "2xFree"
					} else if strings.Contains(cls, "pro_free") || strings.Contains(alt, "free") {
						if !is2xFree {
							isFree = true
							discount = "Free"
						}
					}
				case "font", "span":
					cls := strings.ToLower(getAttr(n, "class"))
					if strings.Contains(cls, "twoupfree") || strings.Contains(cls, "free2up") {
						isFree = true
						is2xFree = true
						discount = "2xFree"
					} else if cls == "free" || strings.Contains(cls, "pro_free") {
						if !is2xFree {
							isFree = true
							discount = "Free"
						}
					}
				}
			})

			// Extract subtitle from the title cell (text lines after title).
			if title != "" && subtitle == "" && containsLinkMatching(td, "details.php") {
				subtitle = extractNexusSubtitle(td, title)
			}

			// Detect size cell.
			if sizeColIdx < 0 {
				cellText := cleanWhitespace(nodeTextWithSpaces(td))
				if sz := ParseSizeBytes(cellText); sz > 0 && len(cellText) <= 32 {
					sizeBytes = sz
					sizeColIdx = idx
				}
			}
		}

		if title == "" {
			continue
		}

		// Parse seeders and leechers from integer columns immediately following size column.
		if sizeColIdx >= 0 {
			numsFound := 0
			for j := sizeColIdx + 1; j < len(tds) && numsFound < 2; j++ {
				txt := strings.TrimSpace(cleanWhitespace(nodeText(tds[j])))
				if digitsOnlyRe.MatchString(txt) {
					n, _ := strconv.Atoi(strings.ReplaceAll(txt, ",", ""))
					if numsFound == 0 {
						seeders = n
					} else {
						leechers = n
					}
					numsFound++
				}
			}
		}

		dlMethod := ""
		if dlHref == "" && magnetHref == "" && formDLAction != "" {
			dlHref = formDLAction
			if strings.EqualFold(formDLMethod, http.MethodPost) {
				dlMethod = http.MethodPost
			}
			if m := idQueryRe.FindStringSubmatch(formDLAction); len(m) == 2 && torrentID == "" {
				torrentID = m[1]
			}
		}

		resolvedDL := ""
		if dlHref != "" {
			if baseURL != nil {
				if ref, err := url.Parse(dlHref); err == nil {
					resolvedDL = baseURL.ResolveReference(ref).String()
				}
			}
			if resolvedDL == "" {
				resolvedDL = dlHref
			}
		}

		guid := ""
		if torrentID != "" {
			guid = fmt.Sprintf("nexusphp:%s:%s", site.Domain, torrentID)
		}
		cand := TorrentCandidate{
			SiteID:         site.ID,
			SiteName:       site.Name,
			SiteDomain:     site.Domain,
			AdapterType:    site.AdapterType,
			TorrentID:      torrentID,
			Title:          title,
			Subtitle:       subtitle,
			DownloadURL:    resolvedDL,
			DownloadMethod: dlMethod,
			MagnetURL:      magnetHref,
			GUID:           guid,
			SizeBytes:   sizeBytes,
			Seeders:     seeders,
			Leechers:    leechers,
			Discount:    discount,
			IsFree:      isFree,
			Is2xFree:    is2xFree,
			MatchedTags: []string{},
		}
		enrichCandidateMetadata(&cand)
		out = append(out, cand)
	}
	return out, nil
}

// ---------------- Torznab Adapter ----------------

func (s *Service) searchTorznab(ctx context.Context, site PTSite, keyword string) ([]TorrentCandidate, error) {
	base := strings.TrimRight(strings.TrimSpace(site.SiteURL), "/")
	if base == "" {
		return nil, fmt.Errorf("%w: Torznab 站点 %s 未配置 site_url", ErrInvalidArgument, site.Name)
	}
	u, err := validateHTTPURL(base)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("t", "search")
	q.Set("q", strings.TrimSpace(keyword))
	if k := strings.TrimSpace(site.APIKey); k != "" {
		q.Set("apikey", k)
	}
	u.RawQuery = q.Encode()

	hc := s.httpClientForSite(site, 20*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, redactError(err, site.APIKey, site.Cookie)
	}
	applySiteHeaders(req, site, false)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, redactError(fmt.Errorf("Torznab 搜索请求失败: %w", err), site.APIKey, site.Cookie)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedResponseBytes))
	if err != nil {
		return nil, redactError(err, site.APIKey, site.Cookie)
	}
	if blockErr := detectAntiBotOrLogin(resp.StatusCode, resp.Header, string(body), ""); blockErr != nil {
		return nil, blockErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Torznab 返回 HTTP %d", resp.StatusCode)
	}
	return ParseFeedXML(body, site)
}

// ---------------- Torrent File Fetcher & InfoHash Extractor ----------------

// FetchTorrentFile downloads a .torrent file using HTTP GET with the site's authentication credentials and proxy settings.
// It validates the response is not an HTML login/CF page and does not exceed MaxTorrentBytes (20 MiB).
func (s *Service) FetchTorrentFile(ctx context.Context, site PTSite, downloadURL string) ([]byte, string, error) {
	return s.FetchTorrentFileWithMethod(ctx, site, downloadURL, http.MethodGet)
}

func siteRefererURL(site PTSite, target *url.URL) string {
	if base := strings.TrimRight(strings.TrimSpace(site.SiteURL), "/"); base != "" {
		if u, err := validateHTTPURL(base); err == nil {
			if u.Path == "" || u.Path == "/" {
				return base + "/torrents.php"
			}
			return base
		}
	}
	if domain := NormalizeDomain(site.Domain); domain != "" {
		scheme := "https"
		if target != nil && strings.EqualFold(target.Scheme, "http") {
			scheme = "http"
		}
		return scheme + "://" + domain + "/torrents.php"
	}
	return ""
}

func isValidBencodeTorrent(raw []byte) bool {
	if len(raw) < 4 || raw[0] != 'd' {
		return false
	}
	endPos, ok := skipBencodeValue(raw, 0)
	if !ok || endPos <= 2 {
		return false
	}
	if len(bytes.TrimSpace(raw[endPos:])) != 0 {
		return false
	}
	return ExtractTorrentInfoHash(raw) != ""
}

// FetchTorrentFileWithMethod downloads a .torrent file using GET (default) or POST (for form-based NexusPHP sites
// such as HDSky), sending Cookie/User-Agent/Referer and configured proxy settings, and validates the payload is a
// valid bencoded torrent file rather than an HTML login/error page.
func (s *Service) FetchTorrentFileWithMethod(ctx context.Context, site PTSite, downloadURL, method string) ([]byte, string, error) {
	target := strings.TrimSpace(downloadURL)
	if target == "" {
		return nil, "", fmt.Errorf("%w: 缺少种子下载链接", ErrInvalidArgument)
	}
	if _, err := validateHTTPURL(target); err != nil {
		return nil, "", err
	}
	reqMethod := http.MethodGet
	if m := strings.ToUpper(strings.TrimSpace(method)); m != "" {
		switch m {
		case http.MethodGet:
			reqMethod = http.MethodGet
		case http.MethodPost:
			reqMethod = http.MethodPost
		default:
			return nil, "", fmt.Errorf("%w: 不支持的种子下载 HTTP 方法 %q", ErrInvalidArgument, m)
		}
	}

	hc := s.httpClientForSite(site, 30*time.Second)
	var reqBody io.Reader
	if reqMethod == http.MethodPost {
		reqBody = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, reqMethod, target, reqBody)
	if err != nil {
		return nil, "", redactError(stripURLQueryFromError(err), target, site.Cookie, site.APIKey, site.RSSURL)
	}
	if reqMethod == http.MethodPost {
		req.ContentLength = 0
	}
	applySiteHeaders(req, site, site.AdapterType == AdapterMTeamV2)
	if reqMethod == http.MethodPost && req.URL != nil && urlBelongsToSite(req.URL, site) {
		if ref := siteRefererURL(site, req.URL); ref != "" {
			req.Header.Set("Referer", ref)
		}
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", redactError(fmt.Errorf("下载种子文件失败: %w", stripURLQueryFromError(err)), target, site.Cookie, site.APIKey, site.RSSURL)
	}
	defer resp.Body.Close()

	// Read up to MaxTorrentBytes + 1 to detect oversized files.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxTorrentBytes+1))
	if err != nil {
		return nil, "", redactError(fmt.Errorf("读取种子字节失败: %w", stripURLQueryFromError(err)), target, site.Cookie, site.APIKey, site.RSSURL)
	}
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("下载到的种子文件为空")
	}
	if len(raw) > MaxTorrentBytes {
		return nil, "", fmt.Errorf("种子文件超过 %d MiB 安全上限", MaxTorrentBytes/(1<<20))
	}

	previewLen := len(raw)
	if previewLen > 4096 {
		previewLen = 4096
	}
	preview := string(raw[:previewLen])
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if blockErr := detectAntiBotOrLogin(resp.StatusCode, resp.Header, preview, finalURL); blockErr != nil {
		return nil, "", blockErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("下载种子失败，站点返回 HTTP %d", resp.StatusCode)
	}

	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	trimmedHead := strings.ToLower(strings.TrimSpace(preview))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") ||
		strings.HasPrefix(trimmedHead, "<!doctype html") || strings.HasPrefix(trimmedHead, "<html") {
		return nil, "", fmt.Errorf("%w（种子下载链接返回了 HTML 页面而非 .torrent 文件）", ErrSiteAuthRequired)
	}
	if !isValidBencodeTorrent(raw) {
		return nil, "", fmt.Errorf("下载内容不是有效的 bencode .torrent 文件")
	}

	infoHash := ExtractTorrentInfoHash(raw)
	return raw, infoHash, nil
}

// ExtractTorrentInfoHash computes the BitTorrent v1 SHA-1 info_hash from a bencoded .torrent payload.
func ExtractTorrentInfoHash(bencode []byte) string {
	if len(bencode) < 4 || bencode[0] != 'd' {
		return ""
	}
	pos := 1
	for pos < len(bencode) && bencode[pos] != 'e' {
		key, nextPos, ok := readBencodeString(bencode, pos)
		if !ok {
			return ""
		}
		valStart := nextPos
		valEnd, ok := skipBencodeValue(bencode, valStart)
		if !ok {
			return ""
		}
		if key == "info" && valEnd > valStart {
			sum := sha1.Sum(bencode[valStart:valEnd])
			return hex.EncodeToString(sum[:])
		}
		pos = valEnd
	}
	return ""
}

func readBencodeString(b []byte, pos int) (string, int, bool) {
	if pos < 0 || pos >= len(b) {
		return "", 0, false
	}
	colon := bytes.IndexByte(b[pos:], ':')
	if colon <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(string(b[pos : pos+colon]))
	start := pos + colon + 1
	if err != nil || n < 0 || n > len(b)-start {
		return "", 0, false
	}
	end := start + n
	return string(b[start:end]), end, true
}

func skipBencodeValue(b []byte, pos int) (int, bool) {
	return skipBencodeValueDepth(b, pos, 0)
}

func skipBencodeValueDepth(b []byte, pos, depth int) (int, bool) {
	if depth > maxBencodeDepth || pos < 0 || pos >= len(b) {
		return 0, false
	}
	switch b[pos] {
	case 'i':
		end := bytes.IndexByte(b[pos+1:], 'e')
		if end < 0 {
			return 0, false
		}
		return pos + 1 + end + 1, true
	case 'l':
		p := pos + 1
		for p < len(b) && b[p] != 'e' {
			var ok bool
			p, ok = skipBencodeValueDepth(b, p, depth+1)
			if !ok {
				return 0, false
			}
		}
		if p >= len(b) {
			return 0, false
		}
		return p + 1, true
	case 'd':
		p := pos + 1
		for p < len(b) && b[p] != 'e' {
			var ok bool
			_, p, ok = readBencodeString(b, p)
			if !ok {
				return 0, false
			}
			p, ok = skipBencodeValueDepth(b, p, depth+1)
			if !ok {
				return 0, false
			}
		}
		if p >= len(b) {
			return 0, false
		}
		return p + 1, true
	default:
		if b[pos] >= '0' && b[pos] <= '9' {
			_, end, ok := readBencodeString(b, pos)
			return end, ok
		}
		return 0, false
	}
}

// ---------------- HTML DOM Helpers ----------------

func findElement(n *html.Node, match func(*html.Node) bool) *html.Node {
	if n == nil {
		return nil
	}
	if match(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findElement(c, match); found != nil {
			return found
		}
	}
	return nil
}

func walkNode(n *html.Node, fn func(*html.Node)) {
	if n == nil {
		return
	}
	fn(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkNode(c, fn)
	}
}

func directTableRows(table *html.Node) []*html.Node {
	var rows []*html.Node
	for c := table.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		switch c.Data {
		case "tr":
			rows = append(rows, c)
		case "tbody", "thead":
			for r := c.FirstChild; r != nil; r = r.NextSibling {
				if r.Type == html.ElementNode && r.Data == "tr" {
					rows = append(rows, r)
				}
			}
		}
	}
	return rows
}

func directChildren(parent *html.Node, tag string) []*html.Node {
	var out []*html.Node
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == tag {
			out = append(out, c)
		}
	}
	return out
}

func hasClass(n *html.Node, className string) bool {
	for _, cls := range strings.Fields(getAttr(n, "class")) {
		if strings.EqualFold(cls, className) {
			return true
		}
	}
	return false
}

func getAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val
		}
	}
	return ""
}

func nodeText(n *html.Node) string {
	var sb strings.Builder
	walkNode(n, func(cur *html.Node) {
		if cur.Type == html.TextNode {
			sb.WriteString(cur.Data)
		}
	})
	return sb.String()
}

func nodeTextWithSpaces(n *html.Node) string {
	var sb strings.Builder
	walkNode(n, func(cur *html.Node) {
		if cur.Type == html.TextNode {
			sb.WriteString(cur.Data)
		} else if cur.Type == html.ElementNode && cur.Data == "br" {
			sb.WriteByte(' ')
		}
	})
	return sb.String()
}

func containsLinkMatching(n *html.Node, substr string) bool {
	found := false
	walkNode(n, func(cur *html.Node) {
		if !found && cur.Type == html.ElementNode && cur.Data == "a" {
			if strings.Contains(strings.ToLower(getAttr(cur, "href")), substr) {
				found = true
			}
		}
	})
	return found
}

func extractNexusSubtitle(td *html.Node, title string) string {
	var lines []string
	var cur strings.Builder
	flush := func() {
		s := cleanWhitespace(cur.String())
		if s != "" {
			lines = append(lines, s)
		}
		cur.Reset()
	}
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if n.Type == html.TextNode {
			cur.WriteString(n.Data)
			return
		}
		if n.Type == html.ElementNode && (n.Data == "br" || n.Data == "div" || n.Data == "p") {
			flush()
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			visit(c)
		}
		if n.Type == html.ElementNode && (n.Data == "div" || n.Data == "p") {
			flush()
		}
	}
	visit(td)
	flush()

	cleanTitle := strings.ToLower(cleanWhitespace(title))
	for _, ln := range lines {
		low := strings.ToLower(ln)
		if low == cleanTitle || strings.Contains(cleanTitle, low) {
			continue
		}
		return ln
	}
	return ""
}

func cleanWhitespace(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}
