package resourcehub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"mediahub-go/internal/domain/subscription"
)

const (
	defaultDian115BaseURL = "https://m.dian115.com/"
	dian115DetailLimit    = 6
	dian115JSONMaxDepth   = 32
)

var (
	dianSizeRe           = regexp.MustCompile(`(?i)\b\d+(?:\.\d+)?\s*(?:TB|GB|MB|KB|TiB|GiB|MiB|KiB)\b`)
	dianDateRe           = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[ T]\d{2}:\d{2}(?::\d{2})?)?\b`)
	dianShareIDJSONRe    = regexp.MustCompile(`"share_id"\s*:\s*(?:"([^"]+)"|(\d+))`)
	dianResourceIDJSONRe = regexp.MustCompile(`"resource_id"\s*:\s*(?:"([^"]+)"|(\d+))`)
	dianUnlockCostJSONRe = regexp.MustCompile(`"(?:unlock_cost|cost|points)"\s*:\s*(?:"(\d+)"|(\d+))`)

	dianBlockedTokens = []string{
		"browser_proof_invalid",
		"browser-challenge",
		"attention required",
		"cf-mitigated",
		"sorry, you have been blocked",
		"just a moment",
		"checking your browser",
		"verify you are human",
		"challenge-platform",
	}

	dianLoginPhrases = []string{
		"请先登录",
		"需要登录",
		"请登录",
		"尚未登录",
		"登录以继续",
		"登录后查看",
		"please log in",
		"please login",
		"login required",
	}

	dianRegionBlockedPhrases = []string{
		"当前地区暂未提供服务",
		"所在地区暂不可用",
		"所在地区不支持",
		"地区限制",
		"not available in your region",
		"not available in your country",
		"geo-blocked",
		"geoblocked",
		"region blocked",
		"region not supported",
	}

	dianSkipDetailSegments = map[string]struct{}{
		"login":    {},
		"signin":   {},
		"register": {},
		"user":     {},
		"profile":  {},
		"setting":  {},
		"settings": {},
		"vip":      {},
		"logout":   {},
	}
)

type dian115Provider struct {
	rt providerRuntime
}

func newDian115Provider(rt providerRuntime) *dian115Provider {
	return &dian115Provider{rt: rt}
}

func (p *dian115Provider) Key() string         { return "dian115" }
func (p *dian115Provider) DisplayName() string { return "癫影 (Dian115 · Cookie)" }

func (p *dian115Provider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        true,
		Unlock:         true,
		RequiresCookie: true,
		Supports115:    true,
		SupportsMagnet: true,
	}
}

func (p *dian115Provider) resolveBases(cfg ProviderConfig) ([]*url.URL, error) {
	var rawList []string
	if b := strings.TrimSpace(cfg.BaseURL); b != "" {
		rawList = append(rawList, b)
	}
	for _, m := range cfg.MirrorURLs {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			rawList = append(rawList, trimmed)
		}
	}
	if len(rawList) == 0 {
		rawList = append(rawList, defaultDian115BaseURL)
	}

	seen := map[string]struct{}{}
	out := make([]*url.URL, 0, len(rawList))
	var firstErr error
	for _, raw := range rawList {
		r := raw
		if !strings.HasSuffix(r, "/") {
			r += "/"
		}
		u, err := ValidateExternalURL(r, p.rt.allowPrivate)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		key := u.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, u)
	}
	if len(out) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("%w: 癫影未配置有效站点地址", ErrInvalidArgument)
	}
	return out, nil
}

func requireDianCookie(cfg ProviderConfig) error {
	if strings.TrimSpace(cfg.Cookie) == "" {
		return fmt.Errorf("%w: 请先在浏览器登录癫影后复制 Cookie 到资源站配置（纯 Go Cookie 模式，不内置闭源 SDK）", ErrAuthRequired)
	}
	return nil
}

func (p *dian115Provider) redact(err error, cfg ProviderConfig) error {
	return redactError(err, cfg.Cookie, p.rt.effectiveProxy(cfg))
}

func (p *dian115Provider) redactMsg(msg string, cfg ProviderConfig) string {
	return truncateRunes(redactSecretsText(msg, cfg.Cookie, p.rt.effectiveProxy(cfg)), 400)
}

func isDianBlocked(status int, body string, headers http.Header) bool {
	if headers != nil && strings.TrimSpace(headers.Get("cf-mitigated")) != "" {
		return true
	}
	if detectAntiBot(status, headers, body, "") != nil {
		return true
	}
	lower := strings.ToLower(body)
	for _, tok := range dianBlockedTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

func isDianRegionBlocked(body string) bool {
	lower := strings.ToLower(body)
	for _, phrase := range dianRegionBlockedPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func classifyDianHTTPFailure(status int, finalURL *url.URL, body string, headers http.Header, action string) error {
	if isDianBlocked(status, body, headers) {
		return fmt.Errorf("%w: 癫影%s触发人机验证或风控拦截（HTTP %d），请在浏览器通过验证后更新 Cookie", ErrBlocked, action, status)
	}
	if isDianRegionBlocked(body) {
		return fmt.Errorf("%w: 癫影%s受地区限制（HTTP %d），请配置合适代理后重试", ErrRegionBlocked, action, status)
	}
	if isDianLoginRequired(status, finalURL, body) {
		return fmt.Errorf("%w: 癫影 Cookie 已失效或未登录，无法%s，请重新从浏览器复制 Cookie", ErrAuthRequired, action)
	}
	if status == http.StatusForbidden {
		return fmt.Errorf("%w: 癫影%s拒绝访问（HTTP 403，请检查账号权限或 Cookie 是否有效）", ErrAuthRequired, action)
	}
	return nil
}

func isDianLoginRequired(status int, finalURL *url.URL, body string) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	if finalURL != nil {
		for _, seg := range strings.Split(strings.ToLower(finalURL.Path), "/") {
			if seg == "login" || seg == "passport" {
				return true
			}
		}
	}
	lower := strings.ToLower(body)
	for _, phrase := range dianLoginPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func dianOriginHeader(base *url.URL) string {
	if base == nil {
		return ""
	}
	return base.Scheme + "://" + base.Host
}

func extractDianUserLabel(body string) string {
	doc := parseHTML(body)
	if doc == nil {
		return ""
	}
	if n := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.TrimSpace(getAttr(n, "data-user-name")) != ""
	}); n != nil {
		return strings.TrimSpace(getAttr(n, "data-user-name"))
	}
	if n := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && (hasClass(n, "username") || hasClass(n, "user-name") || hasClass(n, "nickname") || hasClass(n, "profile-name"))
	}); n != nil {
		return nodeText(n)
	}
	return ""
}

func (p *dian115Provider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	if err := requireDianCookie(cfg); err != nil {
		return &PingResult{
			Provider:  p.Key(),
			OK:        false,
			Status:    "auth_required",
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   err.Error(),
		}, err
	}
	bases, err := p.resolveBases(cfg)
	if err != nil {
		rErr := p.redact(err, cfg)
		return &PingResult{
			Provider:  p.Key(),
			OK:        false,
			Status:    statusFromErr(rErr),
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   rErr.Error(),
		}, rErr
	}

	var lastErr error
	for _, base := range bases {
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
		if err != nil {
			lastErr = p.redact(err, cfg)
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
		if err != nil {
			lastErr = p.redact(err, cfg)
			continue
		}
		req.Header.Set("User-Agent", defaultUserAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Referer", base.String())
		applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

		resp, err := client.Do(req)
		if err != nil {
			lastErr = p.redact(err, cfg)
			continue
		}
		raw, _, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
		resp.Body.Close()
		if rErr != nil {
			lastErr = p.redact(rErr, cfg)
			continue
		}
		body := string(raw)
		var finalURL *url.URL
		if resp.Request != nil {
			finalURL = resp.Request.URL
		}
		if clsErr := classifyDianHTTPFailure(resp.StatusCode, finalURL, body, resp.Header, "连通性检测"); clsErr != nil {
			return &PingResult{
				Provider:  p.Key(),
				OK:        false,
				Status:    statusFromErr(clsErr),
				LatencyMS: time.Since(start).Milliseconds(),
				Message:   clsErr.Error(),
			}, clsErr
		}
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("癫影返回 HTTP %d", resp.StatusCode)
			continue
		}

		userLabel := extractDianUserLabel(body)
		msg := "癫影站点连通正常（Cookie 模式）"
		if userLabel != "" {
			msg = fmt.Sprintf("癫影站点连通正常（当前账号：%s）", userLabel)
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        true,
			Status:    "ok",
			Username:  userLabel,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   msg,
		}, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("癫影站点不可达")
	}
	lastErr = p.redact(lastErr, cfg)
	return &PingResult{
		Provider:  p.Key(),
		OK:        false,
		Status:    statusFromErr(lastErr),
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   lastErr.Error(),
	}, lastErr
}

type dianDetailTask struct {
	title       string
	sizeText    string
	publishedAt string
	detailURL   string
}

func build115ShareURL(shareCode, passcode string) string {
	code := strings.TrimSpace(shareCode)
	if !shareCode115Re.MatchString(code) {
		return ""
	}
	raw := "https://115.com/s/" + code
	if pw := strings.TrimSpace(passcode); pw != "" {
		raw += "?password=" + url.QueryEscape(pw)
	}
	return raw
}

func isDianSkippedDetailPath(u *url.URL) bool {
	if u == nil {
		return true
	}
	trimmedPath := strings.Trim(strings.ToLower(strings.TrimSpace(u.Path)), "/")
	if trimmedPath == "" && strings.TrimSpace(u.RawQuery) == "" {
		return true
	}
	for _, seg := range strings.Split(trimmedPath, "/") {
		if _, skip := dianSkipDetailSegments[seg]; skip {
			return true
		}
	}
	return false
}

func normalizeDianResourceURL(rawURL, passcode string) (fullURL, linkType, resolvedPasscode string, transferable bool) {
	cleaned := strings.TrimRight(strings.TrimSpace(rawURL), ".,;)]}>")
	if cleaned == "" {
		return "", "", "", false
	}
	lt, tr := classifyLinkType(cleaned)
	if lt == "115" {
		withPW := attachPasswordQuery(cleaned, passcode)
		norm, _, recv, ok := Normalize115ShareURL(withPW)
		if ok {
			return norm, "115", recv, true
		}
		_, recv = parse115CodeFromURL(withPW)
		return withPW, "115", firstNonEmpty(recv, passcode), true
	}
	if lt == "magnet" || lt == "ed2k" {
		return cleaned, lt, "", tr
	}
	return "", "", "", false
}

func makeDianDirectCandidate(providerKey, title, sizeText, publishedAt, detailURL, rawURL, passcode string) (Candidate, bool) {
	fullURL, lt, pw, tr := normalizeDianResourceURL(rawURL, passcode)
	if !tr || fullURL == "" {
		return Candidate{}, false
	}
	c := Candidate{
		Provider:     providerKey,
		Title:        firstNonEmpty(title, fullURL),
		LinkType:     lt,
		URL:          fullURL,
		DetailURL:    detailURL,
		SizeText:     sizeText,
		SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
		PublishedAt:  publishedAt,
		Transferable: true,
		Locked:       false,
	}
	switch lt {
	case "115":
		c.ShareURL = fullURL
		c.Passcode = pw
	case "magnet":
		c.Magnet = fullURL
	case "ed2k":
		c.ED2K = fullURL
	}
	return c, true
}

func makeDianLockedCandidate(providerKey, title, sizeText, publishedAt, detailURL, shareID, resourceID string, unlockCost int, hasCost bool) Candidate {
	meta := map[string]any{
		"share_id": shareID,
		"link_id":  shareID,
	}
	if hasCost {
		meta["unlock_cost"] = unlockCost
		meta["cost"] = unlockCost
		meta["points"] = unlockCost
	}
	if resourceID != "" {
		meta["resource_id"] = resourceID
	}
	if detailURL != "" {
		meta["detail_url"] = detailURL
	}
	return Candidate{
		ID:           "dian115-lock-" + shareID,
		Provider:     providerKey,
		Title:        firstNonEmpty(title, "癫影锁定资源 #"+shareID),
		LinkType:     "locked",
		DetailURL:    detailURL,
		SizeText:     sizeText,
		SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
		PublishedAt:  publishedAt,
		Transferable: false,
		Locked:       true,
		CreditCost:   unlockCost,
		UnlockMeta:   meta,
	}
}

func (p *dian115Provider) parseJSONPayload(base *url.URL, raw []byte, fallbackTitle, fallbackDetailURL string) ([]Candidate, []dianDetailTask) {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, nil
	}
	var cands []Candidate
	var details []dianDetailTask

	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > dian115JSONMaxDepth || v == nil {
			return
		}
		switch node := v.(type) {
		case []any:
			for _, elem := range node {
				walk(elem, depth+1)
			}
		case map[string]any:
			title := firstNonEmpty(
				stringifyAny(node["title"]),
				stringifyAny(node["name"]),
				stringifyAny(node["resource_name"]),
				stringifyAny(node["share_name"]),
				fallbackTitle,
			)
			sizeText := firstNonEmpty(
				stringifyAny(node["size_text"]),
				stringifyAny(node["total_size_human"]),
				stringifyAny(node["size"]),
			)
			publishedAt := firstNonEmpty(
				stringifyAny(node["published_at"]),
				stringifyAny(node["created_at"]),
			)
			passcode := firstNonEmpty(
				stringifyAny(node["receive_code"]),
				stringifyAny(node["password"]),
				stringifyAny(node["pwd"]),
				stringifyAny(node["access_code"]),
			)

			detailURL := fallbackDetailURL
			for _, dk := range []string{"detail_url", "page_url", "url"} {
				ref := stringifyAny(node[dk])
				if ref == "" {
					continue
				}
				// Skip if this URL is itself a resource link rather than a detail page.
				if lt, tr := classifyLinkType(ref); tr && (lt == "115" || lt == "magnet" || lt == "ed2k") {
					continue
				}
				if abs, err := resolveURL(base, ref); err == nil && sameSiteHost(base, abs) && !isDianSkippedDetailPath(abs) {
					detailURL = abs.String()
					break
				}
			}

			beforeCount := len(cands)
			if sc := stringifyAny(node["share_code"]); sc != "" {
				if shareURL := build115ShareURL(sc, passcode); shareURL != "" {
					if c, ok := makeDianDirectCandidate(p.Key(), title, sizeText, publishedAt, detailURL, shareURL, passcode); ok {
						cands = append(cands, c)
					}
				}
			}

			// Extract direct links from string fields of this object.
			for _, val := range node {
				str, ok := val.(string)
				if !ok || strings.TrimSpace(str) == "" {
					continue
				}
				for _, link := range ExtractLinks(str) {
					if link.Kind != "115" && link.Kind != "magnet" && link.Kind != "ed2k" {
						continue
					}
					if c, ok := makeDianDirectCandidate(p.Key(), title, sizeText, publishedAt, detailURL, link.URL, passcode); ok {
						cands = append(cands, c)
					}
				}
			}

			addedDirect := len(cands) > beforeCount
			if !addedDirect {
				shareID := stringifyAny(node["share_id"])
				resourceID := stringifyAny(node["resource_id"])
				unlockCost := 0
				hasCost := false
				for _, ck := range []string{"unlock_cost", "points", "cost"} {
					if rawVal, exists := node[ck]; exists {
						if n, ok := parseExplicitCost(rawVal); ok {
							hasCost = true
							if n > unlockCost {
								unlockCost = n
							}
						}
					}
				}
				lockedFlag, _ := node["locked"].(bool)
				if shareID != "" && (lockedFlag || unlockCost > 0 || fallbackDetailURL != "") {
					cands = append(cands, makeDianLockedCandidate(p.Key(), title, sizeText, publishedAt, detailURL, shareID, resourceID, unlockCost, hasCost))
				} else if detailURL != "" && detailURL != fallbackDetailURL && title != "" {
					details = append(details, dianDetailTask{
						title:       title,
						sizeText:    sizeText,
						publishedAt: publishedAt,
						detailURL:   detailURL,
					})
				}
			}

			for _, val := range node {
				switch val.(type) {
				case map[string]any, []any:
					walk(val, depth+1)
				}
			}
		}
	}

	walk(root, 0)
	return cands, details
}

func isDianCardNode(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if hasClass(n, "resource-card") ||
		hasClass(n, "share-card") ||
		hasClass(n, "movie-card") ||
		hasClass(n, "result-item") ||
		hasClass(n, "search-item") {
		return true
	}
	tag := strings.ToLower(n.Data)
	return tag == "article" || tag == "li" || tag == "tr"
}

func findDianCardNodes(doc *html.Node) []*html.Node {
	if doc == nil {
		return nil
	}
	var out []*html.Node
	var walk func(n *html.Node, inChrome bool)
	walk = func(n *html.Node, inChrome bool) {
		if n == nil {
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" || tag == "noscript" {
				return
			}
			chrome := inChrome || tag == "nav" || tag == "header" || tag == "footer"
			isExplicitCard := hasClass(n, "resource-card") ||
				hasClass(n, "share-card") ||
				hasClass(n, "movie-card") ||
				hasClass(n, "result-item") ||
				hasClass(n, "search-item")
			if isExplicitCard || (!chrome && isDianCardNode(n)) {
				out = append(out, n)
				return
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, chrome)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inChrome)
		}
	}
	walk(doc, false)
	return out
}

func extractNodeRawTextAndAttrs(root *html.Node) (allAttrValues []string, hrefs []string) {
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n == nil {
			return
		}
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				v := strings.TrimSpace(a.Val)
				if v == "" {
					continue
				}
				allAttrValues = append(allAttrValues, v)
				if strings.EqualFold(a.Key, "href") || strings.EqualFold(a.Key, "data-href") || strings.EqualFold(a.Key, "data-url") {
					hrefs = append(hrefs, v)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return allAttrValues, hrefs
}

func extractCardTitle(card *html.Node) string {
	if titleNode := findFirstNode(card, func(n *html.Node) bool {
		if n.Type != html.ElementNode {
			return false
		}
		tag := strings.ToLower(n.Data)
		return tag == "h1" || tag == "h2" || tag == "h3" || tag == "h4" ||
			hasClass(n, "card-title") || hasClass(n, "title") || hasClass(n, "name") || hasClass(n, "resource-title")
	}); titleNode != nil {
		if t := nodeText(titleNode); t != "" {
			return t
		}
	}
	if a := findFirstNode(card, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && nodeText(n) != ""
	}); a != nil {
		return nodeText(a)
	}
	return truncateRunes(nodeText(card), 160)
}

func extractCardSize(card *html.Node, cardText string) string {
	if n := findFirstNode(card, func(n *html.Node) bool {
		return n.Type == html.ElementNode && (hasClass(n, "size") || hasClass(n, "file-size") || hasClass(n, "resource-size"))
	}); n != nil {
		if t := nodeText(n); t != "" {
			return t
		}
	}
	return dianSizeRe.FindString(cardText)
}

func extractCardDate(card *html.Node, cardText string) string {
	if n := findFirstNode(card, func(n *html.Node) bool {
		return n.Type == html.ElementNode && (strings.EqualFold(n.Data, "time") || hasClass(n, "date") || hasClass(n, "time") || hasClass(n, "published-at") || hasClass(n, "created-at"))
	}); n != nil {
		if dt := firstNonEmpty(getAttr(n, "datetime"), nodeText(n)); dt != "" {
			return dt
		}
	}
	return dianDateRe.FindString(cardText)
}

func extractLockedMetaFromNode(root *html.Node, rawBody string) (shareID, resourceID string, unlockCost int, hasCost bool) {
	if root != nil {
		for _, n := range findNodes(root, func(n *html.Node) bool {
			return n.Type == html.ElementNode && (getAttr(n, "data-share-id") != "" || getAttr(n, "data-resource-id") != "" || getAttr(n, "data-unlock-cost") != "" || getAttr(n, "data-points") != "" || getAttr(n, "data-cost") != "")
		}) {
			if shareID == "" {
				shareID = strings.TrimSpace(getAttr(n, "data-share-id"))
			}
			if resourceID == "" {
				resourceID = strings.TrimSpace(getAttr(n, "data-resource-id"))
			}
			for _, attr := range []string{"data-unlock-cost", "data-points", "data-cost"} {
				if c, ok := parseExplicitCost(getAttr(n, attr)); ok {
					hasCost = true
					if c > unlockCost {
						unlockCost = c
					}
				}
			}
		}
	}
	if rawBody != "" {
		if shareID == "" {
			if m := dianShareIDJSONRe.FindStringSubmatch(rawBody); len(m) == 3 {
				shareID = firstNonEmpty(m[1], m[2])
			}
		}
		if resourceID == "" {
			if m := dianResourceIDJSONRe.FindStringSubmatch(rawBody); len(m) == 3 {
				resourceID = firstNonEmpty(m[1], m[2])
			}
		}
		if !hasCost {
			if m := dianUnlockCostJSONRe.FindStringSubmatch(rawBody); len(m) == 3 {
				if c, err := strconv.Atoi(firstNonEmpty(m[1], m[2])); err == nil && c >= 0 {
					unlockCost = c
					hasCost = true
				}
			}
		}
	}
	return shareID, resourceID, unlockCost, hasCost
}

func (p *dian115Provider) parseHTMLSearch(base *url.URL, body string) ([]Candidate, []dianDetailTask) {
	doc := parseHTML(body)
	if doc == nil {
		return nil, nil
	}
	cards := findDianCardNodes(doc)
	var cands []Candidate
	var details []dianDetailTask

	for _, card := range cards {
		cardText := nodeText(card)
		title := extractCardTitle(card)
		sizeText := extractCardSize(card, cardText)
		publishedAt := extractCardDate(card, cardText)
		attrs, hrefs := extractNodeRawTextAndAttrs(card)

		// Resolve first valid same-site detail URL on the card (never cross-site).
		detailURL := ""
		for _, href := range hrefs {
			lower := strings.ToLower(href)
			if strings.HasPrefix(lower, "#") || strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "mailto:") {
				continue
			}
			if lt, tr := classifyLinkType(href); tr && (lt == "115" || lt == "magnet" || lt == "ed2k") {
				continue
			}
			abs, err := resolveURL(base, href)
			if err != nil || !sameSiteHost(base, abs) || isDianSkippedDetailPath(abs) {
				continue
			}
			detailURL = abs.String()
			break
		}

		// Extract direct 115/magnet/ed2k links from attributes and text.
		var directLinks []ExtractedLink
		seenCardLinks := map[string]struct{}{}
		collectLinks := func(s string) {
			for _, link := range ExtractLinks(s) {
				if link.Kind != "115" && link.Kind != "magnet" && link.Kind != "ed2k" {
					continue
				}
				if _, dup := seenCardLinks[link.URL]; dup {
					continue
				}
				seenCardLinks[link.URL] = struct{}{}
				directLinks = append(directLinks, link)
			}
		}
		for _, av := range attrs {
			collectLinks(av)
		}
		collectLinks(cardText)

		if len(directLinks) > 0 {
			for _, link := range directLinks {
				if c, ok := makeDianDirectCandidate(p.Key(), title, sizeText, publishedAt, detailURL, link.URL, link.Passcode); ok {
					cands = append(cands, c)
				}
			}
			continue
		}

		// Check card-level share_code attribute.
		shareCode := strings.TrimSpace(getAttr(card, "data-share-code"))
		recvCode := firstNonEmpty(getAttr(card, "data-receive-code"), getAttr(card, "data-password"))
		if shareCode != "" {
			if shareURL := build115ShareURL(shareCode, recvCode); shareURL != "" {
				if c, ok := makeDianDirectCandidate(p.Key(), title, sizeText, publishedAt, detailURL, shareURL, recvCode); ok {
					cands = append(cands, c)
					continue
				}
			}
		}

		// No direct link on card: queue same-site detail URL if present, else check locked metadata.
		if detailURL != "" {
			details = append(details, dianDetailTask{
				title:       title,
				sizeText:    sizeText,
				publishedAt: publishedAt,
				detailURL:   detailURL,
			})
			continue
		}

		if shareID, resourceID, cost, hasCost := extractLockedMetaFromNode(card, ""); shareID != "" {
			cands = append(cands, makeDianLockedCandidate(p.Key(), title, sizeText, publishedAt, "", shareID, resourceID, cost, hasCost))
		}
	}

	return cands, details
}

func (p *dian115Provider) fetchDetailPage(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, task dianDetailTask) ([]Candidate, error) {
	targetURL, err := ValidateExternalURL(task.detailURL, p.rt.allowPrivate)
	if err != nil || !sameSiteHost(base, targetURL) {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL.String(), nil)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "application/json, text/html;q=0.9, */*;q=0.8")
	req.Header.Set("Referer", base.String())
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err != nil {
		return nil, p.redact(err, cfg)
	}
	raw, _, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if rErr != nil {
		return nil, p.redact(rErr, cfg)
	}
	body := string(raw)
	var finalURL *url.URL
	if resp.Request != nil {
		finalURL = resp.Request.URL
	}
	if clsErr := classifyDianHTTPFailure(resp.StatusCode, finalURL, body, resp.Header, "详情页访问"); clsErr != nil {
		return nil, clsErr
	}
	if resp.StatusCode >= 400 {
		return nil, nil
	}

	if looksLikeDianJSON(resp.Header, body) {
		cands, _ := p.parseJSONPayload(base, raw, task.title, targetURL.String())
		return cands, nil
	}

	var out []Candidate
	seen := map[string]struct{}{}
	doc := parseHTML(body)
	if doc != nil {
		attrs, _ := extractNodeRawTextAndAttrs(doc)
		for _, av := range attrs {
			for _, link := range ExtractLinks(av) {
				if link.Kind != "115" && link.Kind != "magnet" && link.Kind != "ed2k" {
					continue
				}
				if _, dup := seen[link.URL]; dup {
					continue
				}
				seen[link.URL] = struct{}{}
				if c, ok := makeDianDirectCandidate(p.Key(), task.title, task.sizeText, task.publishedAt, targetURL.String(), link.URL, link.Passcode); ok {
					out = append(out, c)
				}
			}
		}
	}
	for _, link := range ExtractLinks(body) {
		if link.Kind != "115" && link.Kind != "magnet" && link.Kind != "ed2k" {
			continue
		}
		if _, dup := seen[link.URL]; dup {
			continue
		}
		seen[link.URL] = struct{}{}
		if c, ok := makeDianDirectCandidate(p.Key(), task.title, task.sizeText, task.publishedAt, targetURL.String(), link.URL, link.Passcode); ok {
			out = append(out, c)
		}
	}
	if len(out) > 0 {
		return out, nil
	}

	if shareID, resourceID, unlockCost, hasCost := extractLockedMetaFromNode(doc, body); shareID != "" {
		out = append(out, makeDianLockedCandidate(p.Key(), task.title, task.sizeText, task.publishedAt, targetURL.String(), shareID, resourceID, unlockCost, hasCost))
	}
	return out, nil
}

func looksLikeDianJSON(headers http.Header, body string) bool {
	if looksLikeJSON(headers, body) {
		return true
	}
	if headers != nil && strings.Contains(strings.ToLower(headers.Get("Content-Type")), "json") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF"))
		return strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")
	}
	return false
}

func dedupeAndAssignDianIDs(providerKey string, in []Candidate) []Candidate {
	seen := map[string]struct{}{}
	out := make([]Candidate, 0, len(in))
	for _, c := range in {
		c.Provider = providerKey
		var key string
		if c.Locked {
			sid := ""
			if c.UnlockMeta != nil {
				sid = stringifyAny(c.UnlockMeta["share_id"])
			}
			key = "lock:" + firstNonEmpty(sid, c.ID, c.DetailURL)
		} else {
			key = "link:" + firstNonEmpty(c.ShareURL, c.Magnet, c.ED2K, c.URL)
		}
		if key == "link:" || key == "lock:" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if c.ID == "" {
			c.ID = fmt.Sprintf("%s-%d", providerKey, len(out)+1)
		}
		out = append(out, c)
	}
	return out
}

func (p *dian115Provider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	if err := requireDianCookie(cfg); err != nil {
		return nil, err
	}
	bases, err := p.resolveBases(cfg)
	if err != nil {
		return nil, p.redact(err, cfg)
	}

	escaped := url.QueryEscape(kw)
	candidatePaths := []string{
		"search?keyword=" + escaped,
		"search?q=" + escaped,
		"?keyword=" + escaped,
	}

	var lastErr error
	for _, base := range bases {
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, false)
		if err != nil {
			lastErr = p.redact(err, cfg)
			continue
		}

		for _, relPath := range candidatePaths {
			targetURL, err := resolveURL(base, relPath)
			if err != nil {
				continue
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL.String(), nil)
			if err != nil {
				continue
			}
			req.Header.Set("User-Agent", defaultUserAgent)
			req.Header.Set("Accept", "application/json, text/html;q=0.9, */*;q=0.8")
			req.Header.Set("Referer", base.String())
			applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

			resp, err := client.Do(req)
			if err != nil {
				lastErr = p.redact(err, cfg)
				continue
			}
			raw, _, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
			resp.Body.Close()
			if rErr != nil {
				lastErr = p.redact(rErr, cfg)
				continue
			}
			body := string(raw)
			var finalURL *url.URL
			if resp.Request != nil {
				finalURL = resp.Request.URL
			}
			if clsErr := classifyDianHTTPFailure(resp.StatusCode, finalURL, body, resp.Header, "搜索"); clsErr != nil {
				return nil, clsErr
			}
			if resp.StatusCode >= 400 {
				lastErr = fmt.Errorf("癫影搜索返回 HTTP %d", resp.StatusCode)
				continue
			}

			var (
				cands   []Candidate
				details []dianDetailTask
			)
			if looksLikeDianJSON(resp.Header, body) {
				cands, details = p.parseJSONPayload(base, raw, "", "")
			} else {
				cands, details = p.parseHTMLSearch(base, body)
			}

			// Follow at most 6 unique same-site detail pages for cards lacking direct links.
			seenDetail := map[string]struct{}{}
			followed := 0
			for _, dt := range details {
				if followed >= dian115DetailLimit {
					break
				}
				if _, dup := seenDetail[dt.detailURL]; dup {
					continue
				}
				u, uErr := ValidateExternalURL(dt.detailURL, p.rt.allowPrivate)
				if uErr != nil || !sameSiteHost(base, u) {
					continue
				}
				seenDetail[dt.detailURL] = struct{}{}
				followed++
				detailCands, dErr := p.fetchDetailPage(ctx, client, base, cfg, dt)
				if dErr != nil {
					if errorsIsAuthOrBlocked(dErr) {
						if len(cands) == 0 {
							return nil, dErr
						}
						break
					}
					continue
				}
				cands = append(cands, detailCands...)
			}

			normalized := dedupeAndAssignDianIDs(p.Key(), cands)
			if len(normalized) > 0 {
				return &SearchResult{
					Provider:   p.Key(),
					Candidates: normalized,
				}, nil
			}
		}
	}

	if lastErr != nil {
		return nil, p.redact(lastErr, cfg)
	}
	return &SearchResult{
		Provider:   p.Key(),
		Candidates: []Candidate{},
	}, nil
}

func (p *dian115Provider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
	if err := requireDianCookie(cfg); err != nil {
		return &CheckinResult{
			Provider: p.Key(),
			OK:       false,
			Status:   "auth_required",
			Message:  err.Error(),
		}, err
	}
	bases, err := p.resolveBases(cfg)
	if err != nil {
		rErr := p.redact(err, cfg)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(rErr), Message: rErr.Error()}, rErr
	}
	base := bases[0]
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
	if err != nil {
		rErr := p.redact(err, cfg)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(rErr), Message: rErr.Error()}, rErr
	}

	signinURL, err := resolveURL(base, "api/portal/signin")
	if err != nil {
		return nil, p.redact(err, cfg)
	}
	refererURL, _ := resolveURL(base, "me/signin")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, signinURL.String(), bytes.NewReader([]byte(`{"mode":"normal"}`)))
	if err != nil {
		return nil, p.redact(err, cfg)
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", dianOriginHeader(base))
	if refererURL != nil {
		req.Header.Set("Referer", refererURL.String())
	}
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err != nil {
		uErr := fmt.Errorf("%w: %s", ErrOutcomeUncertain, p.redactMsg(err.Error(), cfg))
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Message:        uErr.Error(),
		}, uErr
	}
	raw, truncated, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if rErr != nil {
		uErr := fmt.Errorf("%w: %s", ErrOutcomeUncertain, p.redactMsg(rErr.Error(), cfg))
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Message:        uErr.Error(),
		}, uErr
	}
	if truncated {
		uErr := fmt.Errorf("%w: 癫影签到响应体超过大小上限被截断，结果未知，已禁止自动重试", ErrOutcomeUncertain)
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Message:        uErr.Error(),
		}, uErr
	}
	if resp.StatusCode >= 500 {
		uErr := fmt.Errorf("%w: 癫影签到返回 HTTP %d，结果未知，已禁止自动重试", ErrOutcomeUncertain, resp.StatusCode)
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Message:        uErr.Error(),
		}, uErr
	}

	body := string(raw)
	var finalURL *url.URL
	if resp.Request != nil {
		finalURL = resp.Request.URL
	}
	if clsErr := classifyDianHTTPFailure(resp.StatusCode, finalURL, body, resp.Header, "签到"); clsErr != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(clsErr), Message: clsErr.Error()}, clsErr
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, body); err != nil {
		rErr := p.redact(err, cfg)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(rErr), Message: rErr.Error()}, rErr
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		fErr := fmt.Errorf("癫影签到响应解析失败（HTTP %d）", resp.StatusCode)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "error", Message: fErr.Error()}, fErr
	}
	dataMap := nestedMap(parsed, "data")

	lookupBool := func(keys ...string) (bool, bool) {
		for _, k := range keys {
			if v, ok := parsed[k].(bool); ok {
				return v, true
			}
			if dataMap != nil {
				if v, ok := dataMap[k].(bool); ok {
					return v, true
				}
			}
		}
		return false, false
	}
	lookupInt := func(keys ...string) int {
		for _, k := range keys {
			if n := toIntAny(parsed[k]); n > 0 {
				return n
			}
			if dataMap != nil {
				if n := toIntAny(dataMap[k]); n > 0 {
					return n
				}
			}
		}
		return 0
	}
	lookupStr := func(keys ...string) string {
		for _, k := range keys {
			if s := stringifyAny(parsed[k]); s != "" {
				return s
			}
			if dataMap != nil {
				if s := stringifyAny(dataMap[k]); s != "" {
					return s
				}
			}
		}
		return ""
	}

	msg := lookupStr("message", "msg", "error")
	points := lookupInt("award", "points", "reward", "earned_points")
	streak := lookupInt("streak", "continuous_days", "sign_days")

	alreadySigned, hasAlready := lookupBool("already_signed", "already_checked")
	lowerMsg := strings.ToLower(msg)
	if (hasAlready && alreadySigned) || strings.Contains(msg, "已签到") || strings.Contains(msg, "已经签到") || strings.Contains(lowerMsg, "already signed") {
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             true,
			AlreadyChecked: true,
			Status:         "already_checked",
			ContinuousDays: streak,
			Points:         points,
			Message:        firstNonEmpty(msg, "癫影今日已签到"),
		}, nil
	}

	okVal, hasOK := lookupBool("success", "ok")
	if (hasOK && okVal) || (!hasOK && resp.StatusCode >= 200 && resp.StatusCode < 300 && (points > 0 || streak > 0)) {
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             true,
			Status:         "ok",
			ContinuousDays: streak,
			Points:         points,
			Message:        firstNonEmpty(msg, "癫影签到成功"),
		}, nil
	}

	cleanMsg := p.redactMsg(firstNonEmpty(msg, fmt.Sprintf("HTTP %d", resp.StatusCode)), cfg)
	fErr := fmt.Errorf("癫影签到失败: %s", cleanMsg)
	return &CheckinResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "error",
		Message:  fErr.Error(),
	}, fErr
}

func (p *dian115Provider) Unlock(ctx context.Context, cfg ProviderConfig, req UnlockRequest) (*UnlockResult, error) {
	shareID := firstNonEmpty(req.LinkID, req.SID, req.PostID)
	resourceID := ""
	metaCost := 0
	hasExplicitMetaCost := false
	explicitFree := req.UseDailyFree
	if req.Meta != nil {
		if shareID == "" {
			shareID = firstNonEmpty(stringifyAny(req.Meta["share_id"]), stringifyAny(req.Meta["link_id"]))
		}
		resourceID = stringifyAny(req.Meta["resource_id"])
		for _, k := range []string{"unlock_cost", "points", "cost"} {
			if rawVal, exists := req.Meta[k]; exists {
				if n, ok := parseExplicitCost(rawVal); ok {
					hasExplicitMetaCost = true
					if n > metaCost {
						metaCost = n
					}
				}
			}
		}
		if isTruthyBool(req.Meta["dian_free_unlock"]) || isTruthyBool(req.Meta["free"]) || isTruthyBool(req.Meta["already_unlocked"]) {
			explicitFree = true
		}
	}
	if shareID == "" {
		return nil, fmt.Errorf("%w: 癫影解锁缺少 share_id", ErrInvalidArgument)
	}

	cost := maxInt(req.ExpectedCost, metaCost)
	costKnown := req.ExpectedCost > 0 || hasExplicitMetaCost || explicitFree
	if !costKnown {
		return &UnlockResult{
			Provider: p.Key(),
			OK:       false,
			Status:   "credit_exceeded",
			Message:  fmt.Sprintf("%s（缺少明确解锁积分成本，出于安全默认拒绝自动解锁）", ErrCreditLimitExceeded.Error()),
		}, ErrCreditLimitExceeded
	}

	effectiveLimit := effectiveMaxCredit(cfg, req)
	if cost > 0 && cost > effectiveLimit {
		return &UnlockResult{
			Provider: p.Key(),
			OK:       false,
			Status:   "credit_exceeded",
			Cost:     cost,
			Message:  fmt.Sprintf("%s（需要 %d 积分 > 上限 %d）", ErrCreditLimitExceeded.Error(), cost, effectiveLimit),
		}, ErrCreditLimitExceeded
	}

	if err := requireDianCookie(cfg); err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "auth_required", Message: err.Error()}, err
	}
	bases, err := p.resolveBases(cfg)
	if err != nil {
		rErr := p.redact(err, cfg)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(rErr), Message: rErr.Error()}, rErr
	}
	base := bases[0]
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
	if err != nil {
		rErr := p.redact(err, cfg)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(rErr), Message: rErr.Error()}, rErr
	}

	unlockURL, err := resolveURL(base, "api/portal/unlock")
	if err != nil {
		return nil, p.redact(err, cfg)
	}
	refererURL, _ := resolveURL(base, "s")

	payload := map[string]any{
		"share_id": shareID,
	}
	if resourceID != "" {
		payload["resource_id"] = resourceID
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, unlockURL.String(), bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, p.redact(err, cfg)
	}
	httpReq.Header.Set("User-Agent", defaultUserAgent)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/plain, */*")
	httpReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	httpReq.Header.Set("Origin", dianOriginHeader(base))
	if refererURL != nil {
		httpReq.Header.Set("Referer", refererURL.String())
	}
	applyScopedCookie(httpReq, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(httpReq)
	if err != nil {
		uErr := fmt.Errorf("%w: %s", ErrOutcomeUncertain, p.redactMsg(err.Error(), cfg))
		return &UnlockResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Cost:           cost,
			Message:        uErr.Error(),
		}, uErr
	}
	raw, truncated, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if rErr != nil {
		uErr := fmt.Errorf("%w: %s", ErrOutcomeUncertain, p.redactMsg(rErr.Error(), cfg))
		return &UnlockResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Cost:           cost,
			Message:        uErr.Error(),
		}, uErr
	}
	if truncated {
		uErr := fmt.Errorf("%w: 癫影解锁响应体超过大小上限被截断，结果未知，已禁止自动重试", ErrOutcomeUncertain)
		return &UnlockResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Cost:           cost,
			Message:        uErr.Error(),
		}, uErr
	}
	if resp.StatusCode >= 500 {
		uErr := fmt.Errorf("%w: 癫影解锁返回 HTTP %d，结果未知，已禁止自动重试", ErrOutcomeUncertain, resp.StatusCode)
		return &UnlockResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Cost:           cost,
			Message:        uErr.Error(),
		}, uErr
	}

	body := string(raw)
	var finalURL *url.URL
	if resp.Request != nil {
		finalURL = resp.Request.URL
	}
	if clsErr := classifyDianHTTPFailure(resp.StatusCode, finalURL, body, resp.Header, "解锁"); clsErr != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(clsErr), Cost: cost, Message: clsErr.Error()}, clsErr
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, body); err != nil {
		rErr := p.redact(err, cfg)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(rErr), Cost: cost, Message: rErr.Error()}, rErr
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		fErr := fmt.Errorf("癫影解锁响应解析失败（HTTP %d）", resp.StatusCode)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Cost: cost, Message: fErr.Error()}, fErr
	}

	if okVal, hasOK := parsed["success"].(bool); hasOK && !okVal {
		msg := p.redactMsg(firstNonEmpty(stringifyAny(parsed["message"]), stringifyAny(parsed["msg"]), stringifyAny(parsed["error"]), "癫影解锁失败"), cfg)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Cost: cost, Message: msg}, fmt.Errorf("%s", msg)
	}
	if okVal, hasOK := parsed["ok"].(bool); hasOK && !okVal {
		msg := p.redactMsg(firstNonEmpty(stringifyAny(parsed["message"]), stringifyAny(parsed["msg"]), stringifyAny(parsed["error"]), "癫影解锁失败"), cfg)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Cost: cost, Message: msg}, fmt.Errorf("%s", msg)
	}

	unlockedURL, passcode := extractDianUnlockedLink(parsed, body)
	if unlockedURL == "" {
		msg := p.redactMsg(firstNonEmpty(stringifyAny(parsed["message"]), stringifyAny(parsed["msg"]), "癫影解锁未返回有效资源链接"), cfg)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Cost: cost, Message: msg}, fmt.Errorf("%s", msg)
	}

	msg := firstNonEmpty(stringifyAny(parsed["message"]), stringifyAny(parsed["msg"]), "癫影资源解锁成功")
	return &UnlockResult{
		Provider: p.Key(),
		OK:       true,
		Status:   "ok",
		URL:      unlockedURL,
		ShareURL: unlockedURL,
		Passcode: passcode,
		Cost:     cost,
		Message:  msg,
	}, nil
}

func extractDianUnlockedLink(parsed map[string]any, rawBody string) (unlockedURL, passcode string) {
	containers := []map[string]any{parsed}
	if dataMap := nestedMap(parsed, "data"); dataMap != nil {
		containers = append([]map[string]any{dataMap}, containers...)
		if shareMap := nestedMap(dataMap, "share"); shareMap != nil {
			containers = append([]map[string]any{shareMap}, containers...)
		}
	}
	if shareMap := nestedMap(parsed, "share"); shareMap != nil {
		containers = append([]map[string]any{shareMap}, containers...)
	}

	for _, m := range containers {
		pw := firstNonEmpty(
			stringifyAny(m["receive_code"]),
			stringifyAny(m["password"]),
			stringifyAny(m["pwd"]),
			stringifyAny(m["access_code"]),
		)
		if sc := stringifyAny(m["share_code"]); sc != "" {
			if u := build115ShareURL(sc, pw); u != "" {
				return u, pw
			}
		}
		for _, k := range []string{"share_url", "url", "link", "pan_url", "download_url", "magnet", "ed2k"} {
			rawLink := stringifyAny(m[k])
			if rawLink == "" {
				continue
			}
			if norm, _, resolvedPW, tr := normalizeDianResourceURL(rawLink, pw); tr && norm != "" {
				return norm, resolvedPW
			}
		}
	}

	for _, link := range ExtractLinks(rawBody) {
		if link.Kind == "115" || link.Kind == "magnet" || link.Kind == "ed2k" {
			if norm, _, resolvedPW, tr := normalizeDianResourceURL(link.URL, link.Passcode); tr && norm != "" {
				return norm, resolvedPW
			}
		}
	}
	return "", ""
}

func parseExplicitCost(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		if t >= 0 {
			return t, true
		}
	case int64:
		if t >= 0 {
			return int(t), true
		}
	case float64:
		if t >= 0 && t == float64(int(t)) {
			return int(t), true
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			return n, true
		}
	}
	return 0, false
}

func isTruthyBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true", "1", "yes":
			return true
		}
	case int:
		return t == 1
	case float64:
		return t == 1
	}
	return false
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
