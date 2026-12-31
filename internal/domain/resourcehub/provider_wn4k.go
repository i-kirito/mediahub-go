package resourcehub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"mediahub-go/internal/domain/subscription"
)

const (
	defaultWN4KBaseURL    = "https://wn4k.com"
	wn4kMaxPages          = 3
	wn4kMaxCards          = 20
	wn4kDetailConcurrency = 2
)

var (
	wn4kDetailPathRe = regexp.MustCompile(`/voddetail/(\d+)/`)
	wn4kDigitsRe     = regexp.MustCompile(`(\d+)`)
)

type wn4kProvider struct {
	rt providerRuntime
}

func newWN4KProvider(rt providerRuntime) *wn4kProvider {
	return &wn4kProvider{rt: rt}
}

func (p *wn4kProvider) Key() string         { return "wn4k" }
func (p *wn4kProvider) DisplayName() string { return "蜗牛4K (WN4K)" }
func (p *wn4kProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        true,
		Unlock:         false,
		SupportsLogin:  true,
		SupportsMagnet: true,
		Supports115:    true,
	}
}

func (p *wn4kProvider) resolveBase(cfg ProviderConfig) (*url.URL, error) {
	raw := firstNonEmpty(cfg.BaseURL, defaultWN4KBaseURL)
	u, err := ValidateExternalURL(raw, p.rt.allowPrivate)
	if err != nil {
		return nil, err
	}
	// Production strict same-origin check against https://wn4k.com unless test seam enabled.
	if !p.rt.allowPrivate {
		defURL, _ := url.Parse(defaultWN4KBaseURL)
		if !sameOriginURL(defURL, u) {
			return nil, fmt.Errorf("%w: 蜗牛4K 仅允许同源地址 %s", ErrInvalidArgument, defaultWN4KBaseURL)
		}
	}
	return u, nil
}

func (p *wn4kProvider) ensureLogin(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) error {
	if strings.TrimSpace(cfg.Cookie) != "" {
		return nil
	}
	if strings.TrimSpace(cfg.Username) == "" || strings.TrimSpace(cfg.Password) == "" {
		return fmt.Errorf("%w: 蜗牛4K 需要 Cookie 或账号密码", ErrAuthRequired)
	}
	loginPageURL, _ := resolveURL(base, "/user/login/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loginPageURL.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	resp, err := client.Do(req)
	if err != nil {
		return redactError(err, cfg.Password, cfg.Cookie)
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return err
	}
	body := string(raw)
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
		return err
	}
	lower := strings.ToLower(body)
	if strings.Contains(lower, `name="verify"`) || strings.Contains(lower, `id="verify"`) || strings.Contains(lower, "cf-turnstile") || strings.Contains(lower, "g-recaptcha") {
		return fmt.Errorf("%w: 蜗牛4K 登录页包含图形验证码/Turnstile，请在浏览器登录后填入 Cookie", ErrBlocked)
	}

	postURL, _ := resolveURL(base, "/user/login.html")
	form := url.Values{
		"user_name": {strings.TrimSpace(cfg.Username)},
		"user_pwd":  {cfg.Password},
	}
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	postReq.Header.Set("Referer", loginPageURL.String())
	postReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	postResp, err := client.Do(postReq)
	if err != nil {
		return redactError(err, cfg.Password, cfg.Cookie)
	}
	postRaw, _, err := readBodyCapped(postResp.Body, defaultMaxBodyBytes)
	postResp.Body.Close()
	if err != nil {
		return err
	}
	if err := rejectUnexpectedHTML(postResp.StatusCode, postResp.Header, string(postRaw)); err != nil {
		return err
	}
	var loginRes struct {
		Code any    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(postRaw, &loginRes); err != nil {
		return fmt.Errorf("蜗牛4K 登录响应解析失败: %w", err)
	}
	if stringifyAny(loginRes.Code) != "1" {
		return fmt.Errorf("%w: 蜗牛4K 登录失败 (%s)", ErrAuthRequired, firstNonEmpty(loginRes.Msg, "未知原因"))
	}
	return nil
}

func (p *wn4kProvider) parseCheckinPage(body string) (username string, checkedToday bool, continuousDays, points int, hasSubmit bool) {
	doc := parseHTML(body)
	if doc == nil {
		return
	}
	if meta := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "user-side-meta")
	}); meta != nil {
		if strong := findFirstNode(meta, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "strong")
		}); strong != nil {
			username = nodeText(strong)
		}
	}
	hasSubmit = findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && getAttr(n, "id") == "checkinSubmit"
	}) != nil

	for _, item := range findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "user-home-item")
	}) {
		lbl := ""
		val := ""
		if l := findFirstNode(item, func(n *html.Node) bool { return n.Type == html.ElementNode && hasClass(n, "label") }); l != nil {
			lbl = nodeText(l)
		}
		if v := findFirstNode(item, func(n *html.Node) bool { return n.Type == html.ElementNode && hasClass(n, "value") }); v != nil {
			val = nodeText(v)
		}
		if strings.Contains(lbl, "今日状态") && strings.Contains(val, "已签到") {
			checkedToday = true
		}
		if strings.Contains(lbl, "连续签到") {
			if m := wn4kDigitsRe.FindStringSubmatch(val); len(m) == 2 {
				continuousDays, _ = strconv.Atoi(m[1])
			}
		}
	}
	if pt := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "user-side-points")
	}); pt != nil {
		if m := wn4kDigitsRe.FindStringSubmatch(nodeText(pt)); len(m) == 2 {
			points, _ = strconv.Atoi(m[1])
		}
	}
	return
}

func (p *wn4kProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}
	if err := p.ensureLogin(ctx, client, base, cfg); err != nil {
		return &PingResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}

	checkinURL, _ := resolveURL(base, "/user/checkin/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checkinURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		rErr := redactError(err, cfg.Cookie, cfg.Password)
		return &PingResult{Provider: p.Key(), OK: false, Status: "error", LatencyMS: time.Since(start).Milliseconds(), Message: rErr.Error()}, rErr
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	body := string(raw)
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
		return &PingResult{Provider: p.Key(), OK: false, Status: "blocked", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	user, checkedToday, contDays, points, hasSubmit := p.parseCheckinPage(body)
	if !hasSubmit {
		err := fmt.Errorf("%w: 蜗牛4K 登录态已失效（未检测到 #checkinSubmit），请更新 Cookie", ErrAuthRequired)
		return &PingResult{Provider: p.Key(), OK: false, Status: "auth_required", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		Username:  user,
		Points:    points,
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("蜗牛4K 登录有效（今日签到: %v，连续 %d 天）", checkedToday, contDays),
		Details:   map[string]any{"checked_today": checkedToday, "continuous_days": contDays},
	}, nil
}

func (p *wn4kProvider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}
	if err := p.ensureLogin(ctx, client, base, cfg); err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	checkinPageURL, _ := resolveURL(base, "/user/checkin/")
	postURL, _ := resolveURL(base, "/user/checkin.html")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Referer", checkinPageURL.String())
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err != nil {
		rErr := redactError(err, cfg.Cookie, cfg.Password)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "error", Message: rErr.Error()}, rErr
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}
	var res struct {
		Code any    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("蜗牛4K 签到响应解析失败: %w", err)
	}
	code := stringifyAny(res.Code)
	if code == "1" {
		return &CheckinResult{Provider: p.Key(), OK: true, Status: "ok", Message: firstNonEmpty(res.Msg, "签到成功")}, nil
	}
	if code == "1001" {
		return &CheckinResult{Provider: p.Key(), OK: true, AlreadyChecked: true, Status: "already_checked", Message: firstNonEmpty(res.Msg, "今日已签到")}, nil
	}
	err = fmt.Errorf("蜗牛4K 签到失败 (code=%s): %s", code, res.Msg)
	return &CheckinResult{Provider: p.Key(), OK: false, Status: "error", Message: err.Error()}, err
}

func (p *wn4kProvider) Unlock(_ context.Context, _ ProviderConfig, _ UnlockRequest) (*UnlockResult, error) {
	return &UnlockResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "error",
		Message:  "蜗牛4K 暂不支持积分解锁接口",
	}, nil
}

func (p *wn4kProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, true)
	if err != nil {
		return nil, err
	}
	if cfg.Cookie == "" && cfg.Username != "" && cfg.Password != "" {
		if err := p.ensureLogin(ctx, client, base, cfg); err != nil {
			return nil, err
		}
	}

	nextURL, err := resolveURL(base, "/vodsearch/-------------/?wd="+url.QueryEscape(kw))
	if err != nil {
		return nil, err
	}

	seenDetails := map[string]struct{}{}
	var detailURLs []string

	for page := 1; page <= wn4kMaxPages && nextURL != nil && len(detailURLs) < wn4kMaxCards; page++ {
		if !sameOriginURL(base, nextURL) {
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, nextURL.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", effectiveUserAgent(cfg))
		applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
		resp, err := client.Do(req)
		if err != nil {
			return nil, redactError(err, cfg.Cookie, cfg.Password)
		}
		raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		body := string(raw)
		if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("蜗牛4K 搜索返回 HTTP %d", resp.StatusCode)
		}
		doc := parseHTML(body)
		if doc == nil {
			break
		}

		for _, a := range findNodes(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && hasClass(n, "video-card")
		}) {
			href := strings.TrimSpace(getAttr(a, "href"))
			if !wn4kDetailPathRe.MatchString(href) {
				continue
			}
			abs, uErr := resolveURL(base, href)
			if uErr != nil || !sameOriginURL(base, abs) {
				continue
			}
			key := abs.String()
			if _, dup := seenDetails[key]; dup {
				continue
			}
			seenDetails[key] = struct{}{}
			detailURLs = append(detailURLs, key)
			if len(detailURLs) >= wn4kMaxCards {
				break
			}
		}

		// Find next page link (text 下一页/下页 or rel=next)
		var nextPage *url.URL
		for _, a := range findNodes(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && strings.TrimSpace(getAttr(n, "href")) != ""
		}) {
			txt := nodeText(a)
			rel := strings.ToLower(strings.TrimSpace(getAttr(a, "rel")))
			if rel == "next" || strings.Contains(txt, "下一页") || strings.Contains(txt, "下页") {
				if u, uErr := resolveURL(base, getAttr(a, "href")); uErr == nil && sameOriginURL(base, u) && u.String() != nextURL.String() {
					nextPage = u
					break
				}
			}
		}
		nextURL = nextPage
	}

	// Fetch detail pages with concurrency 2
	type detailOut struct {
		cands []Candidate
		err   error
	}
	results := make([]detailOut, len(detailURLs))
	sem := make(chan struct{}, wn4kDetailConcurrency)
	var wg sync.WaitGroup
	for i, dURL := range detailURLs {
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			cands, dErr := p.fetchDetail(ctx, client, base, cfg, target)
			results[idx] = detailOut{cands: cands, err: dErr}
		}(i, dURL)
	}
	wg.Wait()

	var all []Candidate
	for _, r := range results {
		if errorsIsAuthOrBlocked(r.err) && len(all) == 0 {
			return nil, r.err
		}
		all = append(all, r.cands...)
	}
	return &SearchResult{Provider: p.Key(), Candidates: all}, nil
}

func (p *wn4kProvider) fetchDetail(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, detailURL string) ([]Candidate, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, detailURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	body := string(raw)
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
		return nil, err
	}
	doc := parseHTML(body)
	if doc == nil {
		return nil, nil
	}
	// Check login degradation: #fm or a[href*="user/login"] without .pan-link-item
	panItems := findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "pan-link-item")
	})
	if len(panItems) == 0 {
		hasLoginPrompt := findFirstNode(doc, func(n *html.Node) bool {
			if n.Type != html.ElementNode {
				return false
			}
			return getAttr(n, "id") == "fm" || (strings.EqualFold(n.Data, "a") && strings.Contains(getAttr(n, "href"), "user/login"))
		}) != nil
		if hasLoginPrompt {
			return nil, fmt.Errorf("%w: 蜗牛4K 详情页需要登录查看资源，请更新 Cookie", ErrAuthRequired)
		}
	}

	pageTitle := ""
	if pt := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && (hasClass(n, "premium-title") || strings.EqualFold(n.Data, "h1"))
	}); pt != nil {
		pageTitle = nodeText(pt)
	}
	var tags []string
	for _, t := range findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "p-tag")
	}) {
		if txt := nodeText(t); txt != "" {
			tags = append(tags, txt)
		}
	}
	posterURL := ""
	if pBox := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "premium-poster")
	}); pBox != nil {
		if img := findFirstNode(pBox, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "img")
		}); img != nil {
			if src := firstNonEmpty(getAttr(img, "src"), getAttr(img, "data-src")); src != "" {
				if abs, uErr := resolveURL(base, src); uErr == nil {
					posterURL = abs.String()
				}
			}
		}
	}

	var out []Candidate
	for idx, item := range panItems {
		itemTitle := pageTitle
		if lt := findFirstNode(item, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "pan-link-title")
		}); lt != nil {
			if t := nodeText(lt); t != "" {
				if pageTitle != "" && !strings.Contains(strings.ToLower(t), strings.ToLower(pageTitle)) {
					itemTitle = pageTitle + " " + t
				} else {
					itemTitle = t
				}
			}
		}
		var href string
		if act := findFirstNode(item, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "pan-link-actions")
		}); act != nil {
			if a := findFirstNode(act, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && strings.TrimSpace(getAttr(n, "href")) != ""
			}); a != nil {
				href = strings.TrimSpace(getAttr(a, "href"))
			}
		}
		if href == "" {
			if a := findFirstNode(item, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && strings.TrimSpace(getAttr(n, "href")) != ""
			}); a != nil {
				href = strings.TrimSpace(getAttr(a, "href"))
			}
		}
		if href == "" {
			continue
		}
		linkType, transferable := classifyLinkType(href)
		cand := Candidate{
			ID:           fmt.Sprintf("wn4k-%d-%d", len(out)+1, idx+1),
			Provider:     p.Key(),
			Title:        firstNonEmpty(itemTitle, href),
			LinkType:     linkType,
			URL:          href,
			DetailURL:    detailURL,
			PosterURL:    posterURL,
			SizeGB:       subscription.ParseSizeToGB(itemTitle),
			Tags:         append([]string(nil), tags...),
			Transferable: transferable,
		}
		switch linkType {
		case "115":
			cand.ShareURL = href
			_, cand.Passcode = parse115CodeFromURL(href)
		case "magnet":
			cand.Magnet = href
		case "ed2k":
			cand.ED2K = href
		}
		out = append(out, cand)
	}
	return out, nil
}
