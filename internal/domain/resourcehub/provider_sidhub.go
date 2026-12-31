package resourcehub

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"mediahub-go/internal/domain/subscription"
)

var (
	defaultSidhubMirrors = []string{
		"https://seedog.cc/",
		"https://seeduck.cc/",
	}
	legacySidhubHosts = map[string]struct{}{
		"seedhub.pro": {},
		"sidhub.cc":   {},
	}
	sidhubMoviePathRe = regexp.MustCompile(`/movies/(\d+)/`)
	sidhubConstDataRe = regexp.MustCompile(`const\s+data\s*=\s*['"]([^'"]+)['"]`)
	sidhubAtobRe      = regexp.MustCompile(`window\.atob\(\s*['"]([^'"]+)['"]\s*\)`)
)

const sidhubLinkConcurrency = 5

type sidhubProvider struct {
	rt providerRuntime
}

func newSidhubProvider(rt providerRuntime) *sidhubProvider {
	return &sidhubProvider{rt: rt}
}

func (p *sidhubProvider) Key() string         { return "sidhub" }
func (p *sidhubProvider) DisplayName() string { return "SeedHub / SidHub" }
func (p *sidhubProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        false,
		Unlock:         false,
		SupportsMagnet: true,
		Supports115:    true,
	}
}

func isLegacySidhubHost(host string) bool {
	h := strings.TrimPrefix(normalizeHost(host), "www.")
	_, ok := legacySidhubHosts[h]
	return ok
}

func (p *sidhubProvider) mirrorList(cfg ProviderConfig) ([]*url.URL, error) {
	seen := map[string]struct{}{}
	var rawList []string
	if strings.TrimSpace(cfg.BaseURL) != "" {
		rawList = append(rawList, strings.TrimSpace(cfg.BaseURL))
	}
	rawList = append(rawList, cfg.MirrorURLs...)
	if len(rawList) == 0 {
		rawList = append(rawList, defaultSidhubMirrors...)
	}
	var out []*url.URL
	for _, raw := range rawList {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		if !strings.HasSuffix(r, "/") {
			r += "/"
		}
		u, err := ValidateExternalURL(r, p.rt.allowPrivate)
		if err != nil {
			continue
		}
		if isLegacySidhubHost(u.Hostname()) {
			continue
		}
		if _, dup := seen[u.String()]; dup {
			continue
		}
		seen[u.String()] = struct{}{}
		out = append(out, u)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: SidHub 无可用镜像地址（已忽略旧域名 seedhub.pro/sidhub.cc）", ErrInvalidArgument)
	}
	return out, nil
}

func (p *sidhubProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	mirrors, err := p.mirrorList(cfg)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, base := range mirrors {
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
		if err != nil {
			lastErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", effectiveUserAgent(cfg))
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
		if err := detectAntiBot(resp.StatusCode, resp.Header, string(raw), resp.Request.URL.String()); err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusForbidden {
			lastErr = fmt.Errorf("%w（HTTP 403）", ErrBlocked)
			continue
		}
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("SidHub 镜像 %s 返回 HTTP %d", base.Host, resp.StatusCode)
			continue
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        true,
			Status:    "ok",
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   fmt.Sprintf("SidHub 镜像 %s 连通正常", base.Host),
			Details:   map[string]any{"mirror": base.String()},
		}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("SidHub 所有镜像均不可用")
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        false,
		Status:    statusFromErr(lastErr),
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   lastErr.Error(),
	}, lastErr
}

func (p *sidhubProvider) Checkin(_ context.Context, _ ProviderConfig) (*CheckinResult, error) {
	return &CheckinResult{Provider: p.Key(), OK: false, Status: "unsupported", Message: "SidHub 为公开免登站，无签到功能"}, nil
}

func (p *sidhubProvider) Unlock(_ context.Context, _ ProviderConfig, _ UnlockRequest) (*UnlockResult, error) {
	return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Message: "SidHub 资源无需积分解锁"}, nil
}

func (p *sidhubProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	mirrors, err := p.mirrorList(cfg)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, base := range mirrors {
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, false)
		if err != nil {
			lastErr = err
			continue
		}
		searchURL, err := resolveURL(base, "s/"+url.PathEscape(kw)+"/")
		if err != nil {
			lastErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL.String(), nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", effectiveUserAgent(cfg))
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
		if err := detectAntiBot(resp.StatusCode, resp.Header, body, resp.Request.URL.String()); err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusForbidden {
			lastErr = fmt.Errorf("%w（SidHub HTTP 403）", ErrBlocked)
			continue
		}
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("SidHub 搜索返回 HTTP %d", resp.StatusCode)
			continue
		}

		doc := parseHTML(body)
		if doc == nil {
			return &SearchResult{Provider: p.Key(), Candidates: []Candidate{}}, nil
		}

		type movieEntry struct {
			id        string
			title     string
			detailURL string
		}
		seen := map[string]struct{}{}
		var movies []movieEntry
		for _, cover := range findNodes(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && hasClass(n, "cover")
		}) {
			if len(movies) >= 10 {
				break
			}
			a := findFirstNode(cover, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && sidhubMoviePathRe.MatchString(getAttr(n, "href"))
			})
			if a == nil {
				continue
			}
			href := strings.TrimSpace(getAttr(a, "href"))
			m := sidhubMoviePathRe.FindStringSubmatch(href)
			if len(m) < 2 {
				continue
			}
			if _, dup := seen[m[1]]; dup {
				continue
			}
			abs, uErr := resolveURL(base, href)
			if uErr != nil || !sameSiteHost(base, abs) {
				continue
			}
			title := nodeText(a)
			if h2 := findFirstNode(cover, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "h2")
			}); h2 != nil {
				title = firstNonEmpty(nodeText(h2), title)
			}
			seen[m[1]] = struct{}{}
			movies = append(movies, movieEntry{id: m[1], title: title, detailURL: abs.String()})
		}

		type pendingLink struct {
			cand      Candidate
			linkStart string
		}
		var pending []pendingLink
		for _, mv := range movies {
			dReq, err := http.NewRequestWithContext(ctx, http.MethodGet, mv.detailURL, nil)
			if err != nil {
				continue
			}
			dReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
			applyScopedCookie(dReq, cfg.Cookie, []*url.URL{base})
			dResp, err := client.Do(dReq)
			if err != nil {
				continue
			}
			dRaw, _, _ := readBodyCapped(dResp.Body, defaultMaxBodyBytes)
			dResp.Body.Close()
			if err := detectAntiBot(dResp.StatusCode, dResp.Header, string(dRaw), mv.detailURL); err != nil {
				continue
			}
			dDoc := parseHTML(string(dRaw))
			if dDoc == nil {
				continue
			}

			// ul.seeds li
			for _, ul := range findNodes(dDoc, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "ul") && hasClass(n, "seeds")
			}) {
				for idx, li := range directChildrenByTag(ul, "li") {
					a := findFirstNode(li, func(n *html.Node) bool {
						if n.Type != html.ElementNode || !strings.EqualFold(n.Data, "a") {
							return false
						}
						h := getAttr(n, "href")
						return strings.Contains(h, "/link_start/") && strings.Contains(h, "seed_id=")
					})
					if a == nil {
						continue
					}
					lsURL, uErr := resolveURL(base, getAttr(a, "href"))
					if uErr != nil || !sameSiteHost(base, lsURL) {
						continue
					}
					sizeText := ""
					if sz := findFirstNode(li, func(n *html.Node) bool { return n.Type == html.ElementNode && hasClass(n, "size") }); sz != nil {
						sizeText = nodeText(sz)
					}
					var tags []string
					for _, feat := range findNodes(li, func(n *html.Node) bool { return n.Type == html.ElementNode && hasClass(n, "seed-feature") }) {
						if t := nodeText(feat); t != "" {
							tags = append(tags, t)
						}
					}
					pub := ""
					if ct := findFirstNode(li, func(n *html.Node) bool { return n.Type == html.ElementNode && hasClass(n, "create-time") }); ct != nil {
						pub = nodeText(ct)
					}
					title := firstNonEmpty(nodeText(a), mv.title)
					if len(tags) > 0 {
						title = strings.TrimSpace(title + " " + strings.Join(tags, " "))
					}
					pending = append(pending, pendingLink{
						cand: Candidate{
							ID:          fmt.Sprintf("sh-seed-%s-%d", mv.id, idx+1),
							Provider:    p.Key(),
							Title:       title,
							DetailURL:   mv.detailURL,
							SizeText:    sizeText,
							SizeGB:      subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
							PublishedAt: pub,
							Tags:        tags,
						},
						linkStart: lsURL.String(),
					})
				}
			}

			// ul.pan-links a[href*='/link_start/']
			for _, ul := range findNodes(dDoc, func(n *html.Node) bool {
				return n.Type == html.ElementNode && strings.EqualFold(n.Data, "ul") && hasClass(n, "pan-links")
			}) {
				for idx, a := range findNodes(ul, func(n *html.Node) bool {
					return n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") && strings.Contains(getAttr(n, "href"), "/link_start/")
				}) {
					lsURL, uErr := resolveURL(base, getAttr(a, "href"))
					if uErr != nil || !sameSiteHost(base, lsURL) {
						continue
					}
					title := strings.TrimSpace(mv.title + " " + nodeText(a))
					pending = append(pending, pendingLink{
						cand: Candidate{
							ID:        fmt.Sprintf("sh-pan-%s-%d", mv.id, idx+1),
							Provider:  p.Key(),
							Title:     firstNonEmpty(title, mv.title),
							DetailURL: mv.detailURL,
						},
						linkStart: lsURL.String(),
					})
				}
			}
		}

		// Resolve /link_start/ pages with concurrency 5
		noRedirClient, _ := buildSafeHTTPClient(httpClientOptions{
			Timeout:        12 * time.Second,
			ProxyURL:       p.rt.effectiveProxy(cfg),
			AllowedURLs:    []*url.URL{base},
			AllowPrivate:   p.rt.allowPrivate,
			NoRedirect:     true,
			BaseHTTPClient: p.rt.baseHTTPClient,
		})
		out := make([]Candidate, len(pending))
		okMask := make([]bool, len(pending))
		sem := make(chan struct{}, sidhubLinkConcurrency)
		var wg sync.WaitGroup
		for i, pl := range pending {
			wg.Add(1)
			go func(idx int, item pendingLink) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				resolved := p.resolveLinkStart(ctx, noRedirClient, base, cfg, item.linkStart)
				if resolved == "" {
					return
				}
				c := item.cand
				lt, tr := classifyLinkType(resolved)
				c.LinkType = lt
				c.URL = resolved
				c.Transferable = tr
				switch lt {
				case "115":
					c.ShareURL = resolved
					_, c.Passcode = parse115CodeFromURL(resolved)
				case "magnet":
					c.Magnet = resolved
				case "ed2k":
					c.ED2K = resolved
				}
				out[idx] = c
				okMask[idx] = true
			}(i, pl)
		}
		wg.Wait()

		var candidates []Candidate
		for i, ok := range okMask {
			if ok {
				candidates = append(candidates, out[i])
			}
		}
		return &SearchResult{Provider: p.Key(), Candidates: candidates}, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("SidHub 搜索失败")
	}
	return nil, lastErr
}

func (p *sidhubProvider) resolveLinkStart(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, linkStartURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, linkStartURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	raw, _, _ := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()

	if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
		if lt, _ := classifyLinkType(loc); lt == "115" || lt == "magnet" || lt == "ed2k" {
			return loc
		}
	}
	body := string(raw)
	if links := ExtractLinks(body); len(links) > 0 {
		return links[0].URL
	}
	for _, re := range []*regexp.Regexp{sidhubConstDataRe, sidhubAtobRe} {
		if m := re.FindStringSubmatch(body); len(m) == 2 {
			if decoded := decodeBase64Link(m[1]); decoded != "" {
				return decoded
			}
		}
	}
	return ""
}

func decodeBase64Link(encoded string) string {
	s := strings.TrimSpace(encoded)
	if s == "" {
		return ""
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		b, err := enc.DecodeString(s)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(string(b))
		if links := ExtractLinks(text); len(links) > 0 {
			return links[0].URL
		}
		if strings.HasPrefix(strings.ToLower(text), "magnet:?") || strings.HasPrefix(strings.ToLower(text), "ed2k://") || strings.Contains(strings.ToLower(text), "115.com/s/") || strings.Contains(strings.ToLower(text), "115cdn.com/s/") {
			return text
		}
	}
	return ""
}
