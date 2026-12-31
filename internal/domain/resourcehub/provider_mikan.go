package resourcehub

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"mediahub-go/internal/domain/subscription"
)

const (
	defaultMikanBaseURL    = "https://mikanani.me/"
	mikanDetailLimit       = 12
	mikanDetailConcurrency = 6
)

var (
	mikanTokenRe         = regexp.MustCompile(`(?i)name="__RequestVerificationToken"[^>]*value="([^"]+)"|value="([^"]+)"[^>]*name="__RequestVerificationToken"`)
	mikanBangumiIDRe     = regexp.MustCompile(`/Home/Bangumi/(\d+)`)
	mikanEpisodeIDRe     = regexp.MustCompile(`/Home/Episode/([0-9a-fA-F]{20,64})`)
	mikanTitleSubgroupRe = regexp.MustCompile(`^\s*[【\[]([^】\]]{1,100})[】\]]`)
	mikanCSSURLRe        = regexp.MustCompile(`url\(['"]?([^'")]+)['"]?\)`)
)

type mikanProvider struct {
	rt providerRuntime
}

func newMikanProvider(rt providerRuntime) *mikanProvider {
	return &mikanProvider{rt: rt}
}

func (p *mikanProvider) Key() string         { return "mikan" }
func (p *mikanProvider) DisplayName() string { return "蜜柑计划 (Mikan)" }
func (p *mikanProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        false,
		Unlock:         false,
		SupportsLogin:  true,
		SupportsMagnet: true,
	}
}

func (p *mikanProvider) resolveBase(cfg ProviderConfig) (*url.URL, error) {
	raw := firstNonEmpty(cfg.BaseURL, defaultMikanBaseURL)
	if !strings.HasSuffix(raw, "/") {
		raw += "/"
	}
	return ValidateExternalURL(raw, p.rt.allowPrivate)
}

func (p *mikanProvider) login(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) (string, error) {
	loginURL, err := resolveURL(base, "Account/Login?ReturnUrl=%2FHome%2FMyBangumi")
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loginURL.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	resp, err := client.Do(req)
	if err != nil {
		return "", redactError(err, cfg.Password, cfg.Cookie)
	}
	bodyBytes, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	body := string(bodyBytes)
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
		return "", err
	}
	token := extractMikanToken(body)
	if token == "" {
		return "", fmt.Errorf("%w: 未在蜜柑登录页找到 __RequestVerificationToken", ErrAuthRequired)
	}

	action := "Account/Login"
	if doc := parseHTML(body); doc != nil {
		form := findFirstNode(doc, func(n *html.Node) bool {
			if n.Type != html.ElementNode || !strings.EqualFold(n.Data, "form") {
				return false
			}
			return getAttr(n, "id") == "loginForm" || strings.Contains(getAttr(n, "action"), "/Account/Login")
		})
		if form != nil {
			if act := strings.TrimSpace(getAttr(form, "action")); act != "" {
				action = act
			}
		}
	}
	postURL, err := resolveURL(base, action)
	if err != nil {
		return "", err
	}
	if !sameSiteHost(base, postURL) {
		return "", fmt.Errorf("%w: 登录表单目标越权跨站", ErrSSRFBlocked)
	}

	formVals := url.Values{
		"__RequestVerificationToken": {token},
		"UserName":                   {strings.TrimSpace(cfg.Username)},
		"Password":                   {cfg.Password},
		"RememberMe":                 {"true"},
	}
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), strings.NewReader(formVals.Encode()))
	if err != nil {
		return "", err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	postReq.Header.Set("Referer", loginURL.String())
	postReq.Header.Set("Origin", base.Scheme+"://"+base.Host)
	postResp, err := client.Do(postReq)
	if err != nil {
		return "", redactError(err, cfg.Password, cfg.Cookie)
	}
	_, _, _ = readBodyCapped(postResp.Body, defaultMaxBodyBytes)
	postResp.Body.Close()

	// Verify MyBangumi does not fall back to login page.
	myURL, _ := resolveURL(base, "Home/MyBangumi")
	checkReq, err := http.NewRequestWithContext(ctx, http.MethodGet, myURL.String(), nil)
	if err != nil {
		return "", err
	}
	checkReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	checkResp, err := client.Do(checkReq)
	if err != nil {
		return "", redactError(err, cfg.Password, cfg.Cookie)
	}
	checkBytes, _, err := readBodyCapped(checkResp.Body, defaultMaxBodyBytes)
	checkResp.Body.Close()
	if err != nil {
		return "", err
	}
	checkBody := string(checkBytes)
	if checkResp.Request != nil && strings.Contains(strings.ToLower(checkResp.Request.URL.Path), "/account/login") {
		return "", fmt.Errorf("%w: 蜜柑登录失败，请检查用户名或密码", ErrAuthRequired)
	}
	if !strings.Contains(checkBody, "logoutForm") && !strings.Contains(checkBody, "user-login") {
		return "", fmt.Errorf("%w: 蜜柑登录态校验未通过", ErrAuthRequired)
	}
	return strings.TrimSpace(cfg.Username), nil
}

func extractMikanToken(body string) string {
	m := mikanTokenRe.FindStringSubmatch(body)
	if len(m) >= 3 {
		if m[1] != "" {
			return m[1]
		}
		return m[2]
	}
	if doc := parseHTML(body); doc != nil {
		inp := findFirstNode(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "input") && getAttr(n, "name") == "__RequestVerificationToken"
		})
		if inp != nil {
			return strings.TrimSpace(getAttr(inp, "value"))
		}
	}
	return ""
}

func (p *mikanProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(cfg.Username) != "" && strings.TrimSpace(cfg.Password) != "" {
		user, err := p.login(ctx, client, base, cfg)
		if err != nil {
			return &PingResult{
				Provider:  p.Key(),
				OK:        false,
				Status:    statusFromErr(err),
				LatencyMS: time.Since(start).Milliseconds(),
				Message:   err.Error(),
			}, err
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        true,
			Status:    "ok",
			Username:  user,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   "蜜柑计划账号登录校验成功",
		}, nil
	}

	// Public connectivity check on Home/Search
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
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
	bodyBytes, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	body := string(bodyBytes)
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
		return &PingResult{Provider: p.Key(), OK: false, Status: "blocked", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	if resp.StatusCode >= 400 {
		err := fmt.Errorf("蜜柑计划返回 HTTP %d", resp.StatusCode)
		return &PingResult{Provider: p.Key(), OK: false, Status: "error", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   "蜜柑计划公开站点连通正常（无需登录）",
	}, nil
}

func (p *mikanProvider) Checkin(_ context.Context, _ ProviderConfig) (*CheckinResult, error) {
	return &CheckinResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "unsupported",
		Message:  "蜜柑计划无签到功能",
	}, nil
}

func (p *mikanProvider) Unlock(_ context.Context, _ ProviderConfig, _ UnlockRequest) (*UnlockResult, error) {
	return &UnlockResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "error",
		Message:  "蜜柑计划为公开磁链，无需积分解锁",
	}, nil
}

func (p *mikanProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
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

	searchURL, err := resolveURL(base, "Home/Search?searchstr="+url.QueryEscape(kw))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	bodyBytes, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	body := string(bodyBytes)
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("蜜柑搜索返回 HTTP %d", resp.StatusCode)
	}

	doc := parseHTML(body)
	if doc == nil {
		return &SearchResult{Provider: p.Key(), Candidates: []Candidate{}}, nil
	}

	// 1. Subgroup mapping: a.subgroup-longname[data-subgroupid] (skip 显示全部)
	subgroupByID := map[string]*Subgroup{}
	subgroupByName := map[string]*Subgroup{}
	for _, a := range findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && hasClass(n, "subgroup-longname")
	}) {
		sgID := strings.TrimSpace(getAttr(a, "data-subgroupid"))
		name := nodeText(a)
		if name == "" || strings.Contains(name, "显示全部") {
			continue
		}
		sg := &Subgroup{ID: sgID, Name: name}
		if sgID != "" {
			subgroupByID[sgID] = sg
		}
		subgroupByName[strings.ToLower(name)] = sg
	}

	// 2. Related posters: ul.an-ul li a[href] -> /Home/Bangumi/(\d+) + span[data-src]
	var defaultPoster string
	for _, ul := range findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.EqualFold(n.Data, "ul") && hasClass(n, "an-ul")
	}) {
		for _, li := range findNodes(ul, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "li")
		}) {
			a := findFirstNode(li, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && mikanBangumiIDRe.MatchString(getAttr(n, "href"))
			})
			sp := findFirstNode(li, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "span") && strings.TrimSpace(getAttr(n, "data-src")) != ""
			})
			if a != nil && sp != nil {
				src := strings.TrimSpace(getAttr(sp, "data-src"))
				if !isPlaceholderPoster(src) {
					if abs, uErr := resolveURL(base, src); uErr == nil && defaultPoster == "" {
						defaultPoster = abs.String()
					}
				}
			}
		}
	}

	// 3. Search rows: tr.js-search-results-row (td >= 4)
	rows := findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.EqualFold(n.Data, "tr") && hasClass(n, "js-search-results-row")
	})

	candidates := make([]Candidate, 0, len(rows))
	limit := q.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	for idx, tr := range rows {
		if len(candidates) >= limit {
			break
		}
		tds := directChildrenByTag(tr, "td")
		if len(tds) < 4 {
			continue
		}
		linkNode := findFirstNode(tr, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && hasClass(n, "magnet-link-wrap")
		})
		title := ""
		detailURL := ""
		episodeID := ""
		if linkNode != nil {
			title = nodeText(linkNode)
			href := strings.TrimSpace(getAttr(linkNode, "href"))
			if m := mikanEpisodeIDRe.FindStringSubmatch(href); len(m) == 2 {
				episodeID = m[1]
			}
			if abs, uErr := resolveURL(base, href); uErr == nil && sameSiteHost(base, abs) {
				detailURL = abs.String()
			}
		}
		if title == "" {
			title = nodeText(tds[1])
		}
		if title == "" {
			continue
		}

		// Magnet extraction
		magnet := ""
		if inp := findFirstNode(tr, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "input") && hasClass(n, "js-episode-select")
		}); inp != nil {
			if m := strings.TrimSpace(getAttr(inp, "data-magnet")); strings.HasPrefix(strings.ToLower(m), "magnet:?") {
				magnet = m
			}
		}
		if magnet == "" {
			if a := findFirstNode(tr, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && hasClass(n, "js-magnet")
			}); a != nil {
				if m := strings.TrimSpace(getAttr(a, "data-clipboard-text")); strings.HasPrefix(strings.ToLower(m), "magnet:?") {
					magnet = m
				}
			}
		}

		subgroup := ""
		if m := mikanTitleSubgroupRe.FindStringSubmatch(title); len(m) == 2 {
			subgroup = strings.TrimSpace(m[1])
		}
		sizeText := nodeText(tds[2])
		pubDate := nodeText(tds[3])

		id := episodeID
		if id == "" {
			id = fmt.Sprintf("mikan-%d", idx+1)
		}
		cand := Candidate{
			ID:           id,
			Provider:     p.Key(),
			Title:        title,
			Subgroup:     subgroup,
			LinkType:     "magnet",
			URL:          magnet,
			Magnet:       magnet,
			DetailURL:    detailURL,
			PosterURL:    defaultPoster,
			SizeText:     sizeText,
			SizeGB:       subscription.ParseSizeToGB(sizeText),
			PublishedAt:  pubDate,
			Transferable: strings.HasPrefix(strings.ToLower(magnet), "magnet:?"),
		}
		candidates = append(candidates, cand)
	}

	// 4. Bounded concurrent detail fetch (detail_limit=12, concurrency 6)
	detailCount := len(candidates)
	if detailCount > mikanDetailLimit {
		detailCount = mikanDetailLimit
	}
	sem := make(chan struct{}, mikanDetailConcurrency)
	var wg sync.WaitGroup
	for i := 0; i < detailCount; i++ {
		if candidates[i].DetailURL == "" {
			continue
		}
		if candidates[i].Magnet != "" && candidates[i].Subgroup != "" && candidates[i].PosterURL != "" {
			continue
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			p.enrichDetail(ctx, client, base, cfg, &candidates[idx])
		}(i)
	}
	wg.Wait()

	// Aggregate subgroup counts
	for _, c := range candidates {
		if c.Subgroup == "" {
			continue
		}
		key := strings.ToLower(c.Subgroup)
		if sg, ok := subgroupByName[key]; ok {
			sg.Count++
		} else {
			sg := &Subgroup{ID: "", Name: c.Subgroup, Count: 1}
			subgroupByName[key] = sg
		}
	}
	subgroups := make([]Subgroup, 0, len(subgroupByName))
	for _, sg := range subgroupByName {
		subgroups = append(subgroups, *sg)
	}
	sort.Slice(subgroups, func(i, j int) bool {
		if subgroups[i].Count != subgroups[j].Count {
			return subgroups[i].Count > subgroups[j].Count
		}
		return subgroups[i].Name < subgroups[j].Name
	})

	return &SearchResult{
		Provider:   p.Key(),
		Candidates: candidates,
		Subgroups:  subgroups,
	}, nil
}

func (p *mikanProvider) enrichDetail(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, cand *Candidate) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cand.DetailURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	bodyBytes, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil || resp.StatusCode >= 400 {
		return
	}
	doc := parseHTML(string(bodyBytes))
	if doc == nil {
		return
	}

	// Subgroup from .bangumi-info containing 字幕组 -> a
	if cand.Subgroup == "" {
		for _, info := range findNodes(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "bangumi-info") && strings.Contains(nodeText(n), "字幕组")
		}) {
			if a := findFirstNode(info, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a")
			}); a != nil {
				if name := nodeText(a); name != "" {
					cand.Subgroup = name
					break
				}
			}
		}
	}

	// Magnet from .leftbar-nav a[href^="magnet:?"]
	if cand.Magnet == "" {
		for _, nav := range findNodes(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "leftbar-nav")
		}) {
			a := findFirstNode(nav, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && strings.HasPrefix(strings.ToLower(strings.TrimSpace(getAttr(n, "href"))), "magnet:?")
			})
			if a != nil {
				cand.Magnet = strings.TrimSpace(getAttr(a, "href"))
				cand.URL = cand.Magnet
				cand.Transferable = true
				break
			}
		}
	}

	// Title from .episode-title if present
	if ep := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "episode-title")
	}); ep != nil {
		if t := nodeText(ep); t != "" && len(t) > len(cand.Title) {
			cand.Title = t
		}
	}

	// Poster from .bangumi-poster style url(...) or img[src]
	if poster := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "bangumi-poster")
	}); poster != nil {
		var rawPoster string
		if style := getAttr(poster, "style"); style != "" {
			if m := mikanCSSURLRe.FindStringSubmatch(style); len(m) == 2 {
				rawPoster = strings.TrimSpace(m[1])
			}
		}
		if rawPoster == "" {
			if img := findFirstNode(poster, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "img")
			}); img != nil {
				rawPoster = strings.TrimSpace(getAttr(img, "src"))
			}
		}
		if rawPoster != "" && !isPlaceholderPoster(rawPoster) {
			if abs, uErr := resolveURL(base, rawPoster); uErr == nil {
				cand.PosterURL = abs.String()
			}
		}
	}
}

func isPlaceholderPoster(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return lower == "" ||
		strings.Contains(lower, "noimage") ||
		strings.Contains(lower, "no-image") ||
		strings.Contains(lower, "placeholder")
}
