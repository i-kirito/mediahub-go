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
	defaultGimyBaseURL    = "https://www.gimy115.top/"
	gimyDetailConcurrency = 4
)

var gimyVodIDRe = regexp.MustCompile(`/vod/(?:detail|down)/id/(\d+)`)

type gimyProvider struct {
	rt providerRuntime
}

func newGimyProvider(rt providerRuntime) *gimyProvider {
	return &gimyProvider{rt: rt}
}

func (p *gimyProvider) Key() string         { return "gimy" }
func (p *gimyProvider) DisplayName() string { return "剧迷 (Gimy)" }
func (p *gimyProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        true,
		Unlock:         true,
		RequiresCookie: true,
		Supports115:    true,
	}
}

func (p *gimyProvider) resolveBase(cfg ProviderConfig) (*url.URL, error) {
	raw := firstNonEmpty(cfg.BaseURL, defaultGimyBaseURL)
	if !strings.HasSuffix(raw, "/") {
		raw += "/"
	}
	return ValidateExternalURL(raw, p.rt.allowPrivate)
}

func (p *gimyProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Cookie) == "" {
		err := fmt.Errorf("%w: 剧迷受 Cloudflare 与验证码保护，请仅通过浏览器复制 Cookie（并按需配置代理）接入", ErrAuthRequired)
		return &PingResult{Provider: p.Key(), OK: false, Status: "auth_required", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		rErr := redactError(err, cfg.Cookie)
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
	if resp.StatusCode >= 400 {
		err := fmt.Errorf("剧迷返回 HTTP %d（可能触发 Cloudflare 拦截）", resp.StatusCode)
		return &PingResult{Provider: p.Key(), OK: false, Status: "blocked", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   "剧迷站点连通正常",
	}, nil
}

func (p *gimyProvider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Cookie) == "" {
		err := fmt.Errorf("%w: 剧迷签到需要有效 Cookie", ErrAuthRequired)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "auth_required", Message: err.Error()}, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
	if err != nil {
		return nil, err
	}
	endpoints := []string{
		"user/ajax_sign.html",
		"index.php/user/ajax_sign.html",
		"index.php/user/ajax_sign",
	}
	methods := []string{http.MethodPost, http.MethodGet}

	var lastErr error
	for _, ep := range endpoints {
		u, uErr := resolveURL(base, ep)
		if uErr != nil {
			continue
		}
		for _, method := range methods {
			req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
			if err != nil {
				continue
			}
			req.Header.Set("User-Agent", effectiveUserAgent(cfg))
			req.Header.Set("X-Requested-With", "XMLHttpRequest")
			req.Header.Set("Referer", base.String())
			applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

			resp, err := client.Do(req)
			if err != nil {
				lastErr = redactError(err, cfg.Cookie)
				continue
			}
			raw, _, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
			resp.Body.Close()
			if rErr != nil {
				lastErr = rErr
				continue
			}
			body := string(raw)
			if err := detectAntiBot(resp.StatusCode, resp.Header, body, u.String()); err != nil {
				return &CheckinResult{Provider: p.Key(), OK: false, Status: "blocked", Message: err.Error()}, err
			}
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
				continue
			}
			var res map[string]any
			if json.Unmarshal(raw, &res) == nil {
				code := stringifyAny(res["code"])
				msg := firstNonEmpty(stringifyAny(res["msg"]), stringifyAny(res["message"]))
				if code == "1" || strings.Contains(msg, "签到成功") {
					return &CheckinResult{Provider: p.Key(), OK: true, Status: "ok", Message: firstNonEmpty(msg, "剧迷签到成功")}, nil
				}
				if strings.Contains(msg, "已签到") || strings.Contains(msg, "已经签到") {
					return &CheckinResult{Provider: p.Key(), OK: true, AlreadyChecked: true, Status: "already_checked", Message: msg}, nil
				}
				lastErr = fmt.Errorf("剧迷签到失败: %s", firstNonEmpty(msg, "code="+code))
				continue
			}
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("未探测到可用的剧迷签到端点")
	}
	return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(lastErr), Message: lastErr.Error()}, lastErr
}

func (p *gimyProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, false)
	if err != nil {
		return nil, err
	}

	type gimyEntry struct {
		vodID     string
		title     string
		detailURL string
	}
	var entries []gimyEntry

	// 1. Primary JSON endpoint: index.php/ajax/suggest?mid=1&wd=<kw>&limit=20
	sugURL, _ := resolveURL(base, "index.php/ajax/suggest?mid=1&wd="+url.QueryEscape(kw)+"&limit=20")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sugURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	req.Header.Set("Accept", "application/json")
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err == nil {
		raw, _, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
		resp.Body.Close()
		if rErr == nil {
			if cfErr := detectAntiBot(resp.StatusCode, resp.Header, string(raw), sugURL.String()); cfErr != nil {
				return nil, cfErr
			}
			var sug struct {
				List []map[string]any `json:"list"`
			}
			if json.Unmarshal(raw, &sug) == nil && len(sug.List) > 0 {
				for _, item := range sug.List {
					vid := firstNonEmpty(stringifyAny(item["id"]), stringifyAny(item["vod_id"]))
					title := firstNonEmpty(stringifyAny(item["name"]), stringifyAny(item["vod_name"]))
					if vid == "" {
						continue
					}
					dURL, _ := resolveURL(base, fmt.Sprintf("index.php/vod/down/id/%s/sid/1/nid/1.html", url.PathEscape(vid)))
					entries = append(entries, gimyEntry{vodID: vid, title: title, detailURL: dURL.String()})
				}
			}
		}
	}

	// 2. HTML fallback if suggest returned nothing
	if len(entries) == 0 {
		fallbackPaths := []string{
			"index.php/vod/search/wd/" + url.PathEscape(kw) + ".html",
			"search.html?wd=" + url.QueryEscape(kw),
			"search/page/1/wd/" + url.PathEscape(kw) + ".html",
		}
		for _, fp := range fallbackPaths {
			u, uErr := resolveURL(base, fp)
			if uErr != nil {
				continue
			}
			hReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
			if err != nil {
				continue
			}
			hReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
			applyScopedCookie(hReq, cfg.Cookie, []*url.URL{base})
			hResp, err := client.Do(hReq)
			if err != nil {
				continue
			}
			hRaw, _, _ := readBodyCapped(hResp.Body, defaultMaxBodyBytes)
			hResp.Body.Close()
			body := string(hRaw)
			if cfErr := detectAntiBot(hResp.StatusCode, hResp.Header, body, u.String()); cfErr != nil {
				return nil, cfErr
			}
			doc := parseHTML(body)
			if doc == nil {
				continue
			}
			seen := map[string]struct{}{}
			for _, a := range findNodes(doc, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && gimyVodIDRe.MatchString(getAttr(n, "href"))
			}) {
				m := gimyVodIDRe.FindStringSubmatch(getAttr(a, "href"))
				if len(m) < 2 {
					continue
				}
				if _, dup := seen[m[1]]; dup {
					continue
				}
				seen[m[1]] = struct{}{}
				dURL, _ := resolveURL(base, fmt.Sprintf("index.php/vod/down/id/%s/sid/1/nid/1.html", m[1]))
				entries = append(entries, gimyEntry{vodID: m[1], title: firstNonEmpty(nodeText(a), kw), detailURL: dURL.String()})
				if len(entries) >= 12 {
					break
				}
			}
			if len(entries) > 0 {
				break
			}
		}
	}

	if len(entries) > 12 {
		entries = entries[:12]
	}
	results := make([][]Candidate, len(entries))
	sem := make(chan struct{}, gimyDetailConcurrency)
	var wg sync.WaitGroup
	for i, ent := range entries {
		wg.Add(1)
		go func(idx int, e gimyEntry) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			results[idx] = p.fetchDetail(ctx, client, base, cfg, e.vodID, e.title, e.detailURL)
		}(i, ent)
	}
	wg.Wait()

	var all []Candidate
	for _, list := range results {
		all = append(all, list...)
	}
	return &SearchResult{Provider: p.Key(), Candidates: all}, nil
}

func (p *gimyProvider) fetchDetail(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, vodID, title, detailURL string) []Candidate {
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
	body := string(raw)
	if detectAntiBot(resp.StatusCode, resp.Header, body, detailURL) != nil {
		return nil
	}

	var out []Candidate
	seen := map[string]struct{}{}
	for idx, link := range ExtractLinks(body) {
		if link.Kind != "115" && link.Kind != "magnet" && link.Kind != "ed2k" {
			continue
		}
		if _, dup := seen[link.URL]; dup {
			continue
		}
		seen[link.URL] = struct{}{}
		c := Candidate{
			ID:           fmt.Sprintf("gimy-%s-%d", vodID, idx+1),
			Provider:     p.Key(),
			Title:        firstNonEmpty(title, link.URL),
			LinkType:     link.Kind,
			URL:          link.URL,
			DetailURL:    detailURL,
			SizeGB:       subscription.ParseSizeToGB(title),
			Transferable: true,
		}
		switch link.Kind {
		case "115":
			c.ShareURL = link.URL
			_, c.Passcode = parse115CodeFromURL(link.URL)
		case "magnet":
			c.Magnet = link.URL
		case "ed2k":
			c.ED2K = link.URL
		}
		out = append(out, c)
	}

	// Locked unlock buttons: a.down-unlock-btn[data-id]
	if doc := parseHTML(body); doc != nil {
		for idx, btn := range findNodes(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && hasClass(n, "down-unlock-btn") && strings.TrimSpace(getAttr(n, "data-id")) != ""
		}) {
			dataID := strings.TrimSpace(getAttr(btn, "data-id"))
			mid := firstNonEmpty(getAttr(btn, "data-mid"), "1")
			sid := firstNonEmpty(getAttr(btn, "data-sid"), "0")
			nid := firstNonEmpty(getAttr(btn, "data-nid"), "0")
			cost, _ := strconv.Atoi(strings.TrimSpace(getAttr(btn, "data-points")))
			out = append(out, Candidate{
				ID:           fmt.Sprintf("gimy-lock-%s-%d", dataID, idx+1),
				Provider:     p.Key(),
				Title:        firstNonEmpty(title, nodeText(btn), "剧迷锁定资源 #"+dataID),
				LinkType:     "locked",
				DetailURL:    detailURL,
				Locked:       true,
				CreditCost:   cost,
				Transferable: false,
				UnlockMeta: map[string]any{
					"link_id":    dataID,
					"mid":        mid,
					"sid":        sid,
					"nid":        nid,
					"detail_url": detailURL,
					"points":     cost,
				},
			})
		}
	}
	return out
}

func (p *gimyProvider) Unlock(ctx context.Context, cfg ProviderConfig, req UnlockRequest) (*UnlockResult, error) {
	linkID := strings.TrimSpace(req.LinkID)
	mid := strings.TrimSpace(req.MediaID)
	sid := strings.TrimSpace(req.SID)
	nid := strings.TrimSpace(req.NID)
	if req.Meta != nil {
		if linkID == "" {
			linkID = stringifyAny(req.Meta["link_id"])
		}
		if mid == "" {
			mid = stringifyAny(req.Meta["mid"])
		}
		if sid == "" {
			sid = stringifyAny(req.Meta["sid"])
		}
		if nid == "" {
			nid = stringifyAny(req.Meta["nid"])
		}
	}
	if linkID == "" {
		return nil, fmt.Errorf("%w: 剧迷解锁缺少 link_id", ErrInvalidArgument)
	}
	if mid == "" {
		mid = "1"
	}
	if sid == "" {
		sid = "0"
	}
	if nid == "" {
		nid = "0"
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
	if strings.TrimSpace(cfg.Cookie) == "" {
		err := fmt.Errorf("%w: 剧迷解锁需要有效 Cookie", ErrAuthRequired)
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "auth_required", Message: err.Error()}, err
	}
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
	if err != nil {
		return nil, err
	}
	u, _ := resolveURL(base, fmt.Sprintf("index.php/user/ajax_buy_popedom.html?id=%s&mid=%s&sid=%s&nid=%s&type=5",
		url.QueryEscape(linkID), url.QueryEscape(mid), url.QueryEscape(sid), url.QueryEscape(nid)))
	hReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	hReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	hReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	applyScopedCookie(hReq, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(hReq)
	if err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: ErrOutcomeUncertain.Error()}, ErrOutcomeUncertain
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: ErrOutcomeUncertain.Error()}, ErrOutcomeUncertain
	}
	if resp.StatusCode >= 500 {
		return &UnlockResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: ErrOutcomeUncertain.Error()}, ErrOutcomeUncertain
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("剧迷解锁响应解析失败: %w", err)
	}
	code := stringifyAny(parsed["code"])
	if code != "1" {
		msg := firstNonEmpty(stringifyAny(parsed["msg"]), stringifyAny(parsed["message"]), "剧迷解锁失败")
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Message: msg}, fmt.Errorf("%s", msg)
	}
	var linkURL string
	if links := ExtractLinks(string(raw)); len(links) > 0 {
		linkURL = links[0].URL
	}
	return &UnlockResult{
		Provider: p.Key(),
		OK:       true,
		Status:   "ok",
		URL:      linkURL,
		ShareURL: linkURL,
		Cost:     expectedCost,
		Message:  firstNonEmpty(stringifyAny(parsed["msg"]), "剧迷权限已解锁"),
	}, nil
}
