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
	defaultFrameHDRBaseURL    = "https://framehdr.com/"
	framehdrDetailLimit       = 12
	framehdrDetailConcurrency = 4
)

var (
	framehdrPointsRe       = regexp.MustCompile(`(?:积分|Points?)\s*[:：]?\s*(\d+)`)
	framehdrLocationHrefRe = regexp.MustCompile(`location\.href\s*=\s*['"]([^'"]+)['"]`)
	framehdrPurchaseLinkRe = regexp.MustCompile(`purchaseLink\(\s*(\d+)\s*,\s*(\d+)\s*\)`)
	framehdrCopyCallRe     = regexp.MustCompile(`copyToClipboard\(([^)]+)\)`)
	framehdrJSStringArgRe  = regexp.MustCompile(`'((?:\\'|[^'])*)'|"((?:\\"|[^"])*)"|(\d+)`)
	framehdrCSRFVarRe      = regexp.MustCompile(`(?:_csrfToken|_ckCsrfToken|csrf_token)\s*[:=]\s*['"]([^'"]+)['"]`)
)

type framehdrProvider struct {
	rt providerRuntime
}

func newFrameHDRProvider(rt providerRuntime) *framehdrProvider {
	return &framehdrProvider{rt: rt}
}

func (p *framehdrProvider) Key() string         { return "framehdr" }
func (p *framehdrProvider) DisplayName() string { return "帧影 (FrameHDR)" }
func (p *framehdrProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        true,
		Unlock:         true,
		SupportsLogin:  true,
		SupportsMagnet: true,
		Supports115:    true,
	}
}

func (p *framehdrProvider) resolveBase(cfg ProviderConfig) (*url.URL, error) {
	raw := firstNonEmpty(cfg.BaseURL, defaultFrameHDRBaseURL)
	if !strings.HasSuffix(raw, "/") {
		raw += "/"
	}
	return ValidateExternalURL(raw, p.rt.allowPrivate)
}

func (p *framehdrProvider) ensureLogin(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) error {
	if strings.TrimSpace(cfg.Cookie) != "" {
		return nil
	}
	if strings.TrimSpace(cfg.Username) == "" || strings.TrimSpace(cfg.Password) == "" {
		return fmt.Errorf("%w: 帧影需要 Cookie 或账号密码", ErrAuthRequired)
	}
	loginURL, _ := resolveURL(base, "login.php")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loginURL.String(), nil)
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

	form := url.Values{
		"login_mode":  {"password"},
		"username":    {strings.TrimSpace(cfg.Username)},
		"password":    {cfg.Password},
		"remember_me": {"on"},
	}
	if doc := parseHTML(body); doc != nil {
		formNode := findFirstNode(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "form") && getAttr(n, "id") == "loginForm"
		})
		if formNode != nil {
			for _, inp := range findNodes(formNode, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "input") && strings.EqualFold(getAttr(n, "type"), "hidden")
			}) {
				if name := strings.TrimSpace(getAttr(inp, "name")); name != "" {
					form.Set(name, getAttr(inp, "value"))
				}
			}
		}
	}

	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Referer", loginURL.String())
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
	postBody := string(postRaw)
	lower := strings.ToLower(postBody)
	if !strings.Contains(lower, "checkinbtn") && !strings.Contains(lower, "user/index.php") && !strings.Contains(lower, "logout") && !strings.Contains(postBody, "退出") && !strings.Contains(postBody, "签到") {
		return fmt.Errorf("%w: 帧影登录失败，请检查账号密码或填入浏览器 Cookie", ErrAuthRequired)
	}
	return nil
}

func (p *framehdrProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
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
	userURL, _ := resolveURL(base, "user/index.php")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userURL.String(), nil)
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
	if resp.Request != nil && strings.Contains(strings.ToLower(resp.Request.URL.Path), "login.php") {
		err := fmt.Errorf("%w: 帧影登录态已失效", ErrAuthRequired)
		return &PingResult{Provider: p.Key(), OK: false, Status: "auth_required", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}

	username := ""
	if doc := parseHTML(body); doc != nil {
		node := findFirstNode(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && (hasClass(n, "username") || hasClass(n, "user-name") || hasClass(n, "nickname") || hasClass(n, "profile-name"))
		})
		if node != nil {
			username = nodeText(node)
		}
	}
	points := 0
	if m := framehdrPointsRe.FindStringSubmatch(body); len(m) == 2 {
		points, _ = strconv.Atoi(m[1])
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		Username:  username,
		Points:    points,
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("帧影连通正常（积分 %d）", points),
	}, nil
}

func (p *framehdrProvider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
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

	now := time.Now()
	initURL, _ := resolveURL(base, fmt.Sprintf("api/checkin.php?action=init&year=%d&month=%d", now.Year(), int(now.Month())))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, initURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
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
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	var initRes struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			HasCheckedToday bool   `json:"has_checked_today"`
			ContinuousDays  int    `json:"continuous_days"`
			TotalDays       int    `json:"total_days"`
			Points          int    `json:"points"`
			CSRFToken       string `json:"csrf_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &initRes); err != nil {
		return nil, fmt.Errorf("帧影签到初始化解析失败: %w", err)
	}
	if initRes.Data.HasCheckedToday {
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             true,
			AlreadyChecked: true,
			Status:         "already_checked",
			ContinuousDays: initRes.Data.ContinuousDays,
			TotalDays:      initRes.Data.TotalDays,
			Points:         initRes.Data.Points,
			Message:        "帧影今日已签到",
		}, nil
	}

	postURL, _ := resolveURL(base, "api/checkin.php")
	form := url.Values{
		"action":     {"checkin"},
		"csrf_token": {initRes.Data.CSRFToken},
	}
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	postReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(postReq, cfg.Cookie, []*url.URL{base})

	postResp, err := client.Do(postReq)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	postRaw, _, err := readBodyCapped(postResp.Body, defaultMaxBodyBytes)
	postResp.Body.Close()
	if err != nil {
		return nil, err
	}
	if err := rejectUnexpectedHTML(postResp.StatusCode, postResp.Header, string(postRaw)); err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}
	var postRes struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			ContinuousDays int `json:"continuous_days"`
			TotalDays      int `json:"total_days"`
			Points         int `json:"points"`
		} `json:"data"`
	}
	if err := json.Unmarshal(postRaw, &postRes); err != nil {
		return nil, fmt.Errorf("帧影签到响应解析失败: %w", err)
	}
	if !postRes.Success {
		err := fmt.Errorf("帧影签到失败: %s", firstNonEmpty(postRes.Message, "未知错误"))
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "error", Message: err.Error()}, err
	}
	return &CheckinResult{
		Provider:       p.Key(),
		OK:             true,
		Status:         "ok",
		ContinuousDays: postRes.Data.ContinuousDays,
		TotalDays:      postRes.Data.TotalDays,
		Points:         postRes.Data.Points,
		Message:        firstNonEmpty(postRes.Message, "帧影签到成功"),
	}, nil
}

func (p *framehdrProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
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

	searchURL, _ := resolveURL(base, "search.php?q="+url.QueryEscape(kw))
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
		return &SearchResult{Provider: p.Key(), Candidates: []Candidate{}}, nil
	}

	type cardMeta struct {
		title     string
		detailURL string
		posterURL string
		year      string
	}
	var cards []cardMeta
	for _, card := range findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "resource-card")
	}) {
		if len(cards) >= framehdrDetailLimit {
			break
		}
		var detailRef string
		if oc := getAttr(card, "onclick"); oc != "" {
			if m := framehdrLocationHrefRe.FindStringSubmatch(oc); len(m) == 2 {
				detailRef = m[1]
			}
		}
		if detailRef == "" {
			if a := findFirstNode(card, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && strings.Contains(getAttr(n, "href"), "detail.php")
			}); a != nil {
				detailRef = strings.TrimSpace(getAttr(a, "href"))
			}
		}
		if detailRef == "" {
			continue
		}
		abs, uErr := resolveURL(base, detailRef)
		if uErr != nil || !sameSiteHost(base, abs) {
			continue
		}
		title := ""
		if tNode := findFirstNode(card, func(n *html.Node) bool {
			return n.Type == html.ElementNode && (hasClass(n, "card-title") || strings.EqualFold(n.Data, "h3") || hasClass(n, "title"))
		}); tNode != nil {
			title = nodeText(tNode)
		}
		poster := ""
		if img := findFirstNode(card, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "img")
		}); img != nil {
			if src := firstNonEmpty(getAttr(img, "src"), getAttr(img, "data-src")); src != "" {
				if pAbs, pErr := resolveURL(base, src); pErr == nil {
					poster = pAbs.String()
				}
			}
		}
		year := ""
		if mNode := findFirstNode(card, func(n *html.Node) bool {
			return n.Type == html.ElementNode && (hasClass(n, "card-meta") || hasClass(n, "meta-info") || hasClass(n, "meta"))
		}); mNode != nil {
			year = nodeText(mNode)
		}
		cards = append(cards, cardMeta{title: title, detailURL: abs.String(), posterURL: poster, year: year})
	}

	results := make([][]Candidate, len(cards))
	sem := make(chan struct{}, framehdrDetailConcurrency)
	var wg sync.WaitGroup
	for i, c := range cards {
		wg.Add(1)
		go func(idx int, cm cardMeta) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			results[idx] = p.fetchDetailLinks(ctx, client, base, cfg, cm.title, cm.detailURL, cm.posterURL, cm.year)
		}(i, c)
	}
	wg.Wait()

	var out []Candidate
	for _, list := range results {
		out = append(out, list...)
	}
	return &SearchResult{Provider: p.Key(), Candidates: out}, nil
}

func isAllowedFrameHDRDisk(disk string) bool {
	d := strings.ToLower(strings.TrimSpace(disk))
	return d == "" || d == "115网盘" || d == "115" || d == "磁力" || d == "magnet" || d == "ed2k"
}

func (p *framehdrProvider) fetchDetailLinks(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, cardTitle, detailURL, posterURL, year string) []Candidate {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, detailURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil || resp.StatusCode >= 400 {
		return nil
	}
	doc := parseHTML(string(raw))
	if doc == nil {
		return nil
	}

	var out []Candidate
	diskSections := findNodes(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && hasClass(n, "disk-content")
	})
	if len(diskSections) == 0 {
		diskSections = []*html.Node{doc}
	}
	for _, sec := range diskSections {
		diskName := getAttr(sec, "data-disk")
		if !isAllowedFrameHDRDisk(diskName) {
			continue
		}
		for idx, dl := range findNodes(sec, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "download-link")
		}) {
			label := nodeText(dl)
			title := cardTitle
			if label != "" && !strings.Contains(strings.ToLower(label), strings.ToLower(cardTitle)) {
				title = strings.TrimSpace(cardTitle + " " + label)
			} else if title == "" {
				title = label
			}

			// Check unlocked copyToClipboard
			if btn := findFirstNode(dl, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.Contains(getAttr(n, "onclick"), "copyToClipboard")
			}); btn != nil {
				link, pw, linkID := parseFrameHDRCopyArgs(getAttr(btn, "onclick"))
				if link != "" {
					fullURL := attachPasswordQuery(link, pw)
					linkType, transferable := classifyLinkType(fullURL)
					cand := Candidate{
						ID:           firstNonEmpty(linkID, fmt.Sprintf("fh-u-%d", idx+1)),
						Provider:     p.Key(),
						Title:        firstNonEmpty(title, fullURL),
						LinkType:     linkType,
						URL:          fullURL,
						DetailURL:    detailURL,
						PosterURL:    posterURL,
						Year:         year,
						SizeGB:       subscription.ParseSizeToGB(title),
						Transferable: transferable,
						Locked:       false,
					}
					switch linkType {
					case "115":
						cand.ShareURL = fullURL
						cand.Passcode = pw
					case "magnet":
						cand.Magnet = fullURL
					case "ed2k":
						cand.ED2K = fullURL
					}
					out = append(out, cand)
					continue
				}
			}

			// Check locked purchaseLink(link_id, points)
			if btn := findFirstNode(dl, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.Contains(getAttr(n, "onclick"), "purchaseLink")
			}); btn != nil {
				if m := framehdrPurchaseLinkRe.FindStringSubmatch(getAttr(btn, "onclick")); len(m) == 3 {
					linkID := m[1]
					pts, _ := strconv.Atoi(m[2])
					out = append(out, Candidate{
						ID:           "fh-lock-" + linkID,
						Provider:     p.Key(),
						Title:        firstNonEmpty(title, "锁定资源 #"+linkID),
						LinkType:     "locked",
						DetailURL:    detailURL,
						PosterURL:    posterURL,
						Year:         year,
						SizeGB:       subscription.ParseSizeToGB(title),
						Transferable: false,
						Locked:       true,
						CreditCost:   pts,
						UnlockMeta: map[string]any{
							"link_id":    linkID,
							"detail_url": detailURL,
							"points":     pts,
						},
					})
				}
			}
		}
	}
	return out
}

func parseFrameHDRCopyArgs(onclick string) (link, password, linkID string) {
	m := framehdrCopyCallRe.FindStringSubmatch(onclick)
	if len(m) < 2 {
		return "", "", ""
	}
	matches := framehdrJSStringArgRe.FindAllStringSubmatch(m[1], -1)
	args := make([]string, 0, len(matches))
	for _, seg := range matches {
		val := firstNonEmpty(seg[1], seg[2], seg[3])
		val = strings.ReplaceAll(val, `\'`, `'`)
		val = strings.ReplaceAll(val, `\"`, `"`)
		args = append(args, val)
	}
	if len(args) >= 1 {
		link = strings.TrimSpace(args[0])
	}
	if len(args) >= 2 {
		password = strings.TrimSpace(args[1])
	}
	if len(args) >= 3 {
		linkID = strings.TrimSpace(args[2])
	}
	return link, password, linkID
}

func extractFrameHDRCSRF(body string) string {
	if m := framehdrCSRFVarRe.FindStringSubmatch(body); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if doc := parseHTML(body); doc != nil {
		if inp := findFirstNode(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "input") && getAttr(n, "name") == "csrf_token"
		}); inp != nil {
			return strings.TrimSpace(getAttr(inp, "value"))
		}
	}
	return ""
}

func (p *framehdrProvider) Unlock(ctx context.Context, cfg ProviderConfig, req UnlockRequest) (*UnlockResult, error) {
	linkID := strings.TrimSpace(req.LinkID)
	if linkID == "" && req.Meta != nil {
		linkID = stringifyAny(req.Meta["link_id"])
	}
	if linkID == "" {
		return nil, fmt.Errorf("%w: 帧影解锁缺少 link_id", ErrInvalidArgument)
	}
	expectedCost := req.ExpectedCost
	if expectedCost <= 0 && req.Meta != nil {
		expectedCost = toIntAny(req.Meta["points"])
		if expectedCost <= 0 {
			expectedCost = toIntAny(req.Meta["cost"])
		}
	}
	maxCredit := effectiveMaxCredit(cfg, req)
	if expectedCost > 0 && expectedCost > maxCredit {
		return &UnlockResult{
			Provider: p.Key(),
			OK:       false,
			Status:   "credit_exceeded",
			Cost:     expectedCost,
			Message:  fmt.Sprintf("%s（需要 %d 积分 > 上限 %d）", ErrCreditLimitExceeded.Error(), expectedCost, maxCredit),
		}, ErrCreditLimitExceeded
	}

	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}
	if err := p.ensureLogin(ctx, client, base, cfg); err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	detailURLStr := strings.TrimSpace(req.DetailURL)
	if detailURLStr == "" && req.Meta != nil {
		detailURLStr = stringifyAny(req.Meta["detail_url"])
	}
	if detailURLStr == "" {
		detailURLStr = base.String()
	}
	detailURL, err := resolveURL(base, detailURLStr)
	if err != nil || !sameSiteHost(base, detailURL) {
		return nil, fmt.Errorf("%w: detail_url 与帧影域名不匹配", ErrSSRFBlocked)
	}

	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, detailURL.String(), nil)
	if err != nil {
		return nil, err
	}
	getReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(getReq, cfg.Cookie, []*url.URL{base})
	getResp, err := client.Do(getReq)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	getRaw, _, err := readBodyCapped(getResp.Body, defaultMaxBodyBytes)
	getResp.Body.Close()
	if err != nil {
		return nil, err
	}
	csrf := extractFrameHDRCSRF(string(getRaw))

	postURL, _ := resolveURL(base, "api/purchase_link.php")
	form := url.Values{
		"link_id":    {linkID},
		"csrf_token": {csrf},
	}
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	postReq.Header.Set("Referer", detailURL.String())
	postReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(postReq, cfg.Cookie, []*url.URL{base})

	postResp, err := client.Do(postReq)
	if err != nil {
		return &UnlockResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: true,
			Status:         "uncertain",
			Message:        fmt.Sprintf("%s: %s", ErrOutcomeUncertain.Error(), redactSecretsText(err.Error(), cfg.Cookie, cfg.Password)),
		}, ErrOutcomeUncertain
	}
	postRaw, _, err := readBodyCapped(postResp.Body, defaultMaxBodyBytes)
	postResp.Body.Close()
	if err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: ErrOutcomeUncertain.Error()}, ErrOutcomeUncertain
	}
	if postResp.StatusCode >= 500 {
		return &UnlockResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: fmt.Sprintf("帧影解锁返回 HTTP %d，结果未知，禁止自动重试", postResp.StatusCode)}, ErrOutcomeUncertain
	}
	if err := rejectUnexpectedHTML(postResp.StatusCode, postResp.Header, string(postRaw)); err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	var parsed map[string]any
	if err := json.Unmarshal(postRaw, &parsed); err != nil {
		return nil, fmt.Errorf("帧影解锁响应解析失败: %w", err)
	}
	okBool, _ := parsed["success"].(bool)
	if !okBool {
		msg := firstNonEmpty(stringifyAny(parsed["message"]), stringifyAny(parsed["msg"]), "帧影解锁失败")
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Message: msg}, fmt.Errorf("%s", msg)
	}

	dataMap := parsed
	if sub, ok := parsed["data"].(map[string]any); ok {
		dataMap = sub
	}
	rawLink := firstNonEmpty(stringifyAny(dataMap["url"]), stringifyAny(dataMap["link"]), stringifyAny(dataMap["share_url"]))
	pw := firstNonEmpty(stringifyAny(dataMap["password"]), stringifyAny(dataMap["receive_code"]), stringifyAny(dataMap["access_code"]))
	fullURL := attachPasswordQuery(rawLink, pw)
	return &UnlockResult{
		Provider: p.Key(),
		OK:       true,
		Status:   "ok",
		URL:      fullURL,
		ShareURL: fullURL,
		Passcode: pw,
		Cost:     expectedCost,
		Message:  firstNonEmpty(stringifyAny(parsed["message"]), "解锁成功"),
	}, nil
}
