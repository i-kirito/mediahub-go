package resourcehub

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/subscription"
)

var defaultGuanyingMirrors = []string{
	"https://www.xn--wcv59z.com/",
	"https://www.xn--kivn76b41nnhi.com/",
	"https://www.xn--rhqp87dfoiv9a830g.com/",
	"https://www.xn--74qy8dk4drvg29x.com/",
	"https://www.xn--10vr61a3xc5x3b.com/",
	"https://www.xn--74qz10cqsltibh40akss.com/",
	"https://www.xn--dpqv20e8ug6r8a.com/",
	"https://www.xn--vcsx1ip8b8w4i.com/",
}

const (
	guanyingMagnetDetailConcurrency = 5
	guanyingMagnetDetailLimit       = 16
	guanyingDefaultPoWFloor         = 800 * time.Millisecond
	guanyingMaxPoWHexLen            = 2048
	guanyingMaxPoWIter              = 2_000_000
	guanyingJSObjMaxDepth           = 128
	guanyingJSObjMaxAttempts        = 16
)

var guanyingMagnetRe = regexp.MustCompile(`magnet:\?xt=urn:[A-Za-z0-9]+:[A-Za-z0-9]{32,64}[^\s"'<>]*`)

type guanyingProvider struct {
	rt providerRuntime
}

func newGuanyingProvider(rt providerRuntime) *guanyingProvider {
	return &guanyingProvider{rt: rt}
}

func (p *guanyingProvider) Key() string         { return "guanying" }
func (p *guanyingProvider) DisplayName() string { return "观影 (Guanying)" }
func (p *guanyingProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        false,
		Unlock:         false,
		SupportsLogin:  true,
		SupportsMagnet: true,
		Supports115:    true,
	}
}

func (p *guanyingProvider) mirrorList(cfg ProviderConfig) ([]*url.URL, error) {
	seen := map[string]struct{}{}
	var rawList []string
	if strings.TrimSpace(cfg.BaseURL) != "" {
		rawList = append(rawList, strings.TrimSpace(cfg.BaseURL))
	}
	rawList = append(rawList, cfg.MirrorURLs...)
	if len(rawList) == 0 {
		rawList = append(rawList, defaultGuanyingMirrors...)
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
		if _, dup := seen[r]; dup {
			continue
		}
		u, err := ValidateExternalURL(r, p.rt.allowPrivate)
		if err != nil {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, u)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: 观影未配置有效的镜像地址", ErrInvalidArgument)
	}
	return out, nil
}

// SolveGuanyingPoW computes y = x^(2^t) mod N via iterative squaring using math/big,
// returning a lowercase hex string.
func SolveGuanyingPoW(nHex, xHex string, t int) (string, error) {
	return SolveGuanyingPoWContext(context.Background(), nHex, xHex, t)
}

// SolveGuanyingPoWContext computes y = x^(2^t) mod N with strict DoS bounds and context cancellation checks.
func SolveGuanyingPoWContext(ctx context.Context, nHex, xHex string, t int) (string, error) {
	nHex = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(nHex), "0x"), "0X")
	xHex = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(xHex), "0x"), "0X")
	if nHex == "" || xHex == "" {
		return "", fmt.Errorf("%w: PoW 参数 N/x 不能为空", ErrInvalidArgument)
	}
	if len(nHex) > guanyingMaxPoWHexLen || len(xHex) > guanyingMaxPoWHexLen {
		return "", fmt.Errorf("%w: PoW 参数长度超过安全上限 (%d)", ErrInvalidArgument, guanyingMaxPoWHexLen)
	}
	n, ok := new(big.Int).SetString(nHex, 16)
	if !ok || n.Sign() <= 0 {
		return "", fmt.Errorf("%w: PoW 模数 N 非法", ErrInvalidArgument)
	}
	y, ok := new(big.Int).SetString(xHex, 16)
	if !ok {
		return "", fmt.Errorf("%w: PoW 初始值 x 非法", ErrInvalidArgument)
	}
	if t < 0 {
		t = 0
	}
	if t > guanyingMaxPoWIter {
		return "", fmt.Errorf("%w: PoW 迭代次数超出安全上限 (%d)", ErrInvalidArgument, guanyingMaxPoWIter)
	}
	y.Mod(y, n)
	for i := 0; i < t; i++ {
		if i&1023 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		y.Mul(y, y)
		y.Mod(y, n)
	}
	return fmt.Sprintf("%x", y), nil
}

// ExtractJSObject scans a JS assignment like `_obj.search = {...}` using bracket-depth
// matching (handling single/double/template strings and backslash escapes) without a JS engine.
// Enforces a max nesting depth and bounded byte-scan budget to prevent O(N^2) CPU DoS.
func ExtractJSObject(body, varName string) (string, bool) {
	if body == "" || varName == "" {
		return "", false
	}
	scanBudget := 2 * len(body)
	if scanBudget < 1024 {
		scanBudget = 1024
	}
	scanned := 0
	attempts := 0

	idx := strings.Index(body, varName)
	for idx >= 0 && attempts < guanyingJSObjMaxAttempts && scanned < scanBudget {
		attempts++
		rest := body[idx+len(varName):]
		pos := 0
		for pos < len(rest) && (rest[pos] == ' ' || rest[pos] == '\t' || rest[pos] == '\r' || rest[pos] == '\n') {
			pos++
			scanned++
		}
		if pos < len(rest) && rest[pos] == '=' {
			pos++
			scanned++
			for pos < len(rest) && (rest[pos] == ' ' || rest[pos] == '\t' || rest[pos] == '\r' || rest[pos] == '\n') {
				pos++
				scanned++
			}
			if pos < len(rest) && (rest[pos] == '{' || rest[pos] == '[') {
				openCh := rest[pos]
				closeCh := byte('}')
				if openCh == '[' {
					closeCh = ']'
				}
				depth := 0
				inStr := byte(0)
				escaped := false
				aborted := false
				for i := pos; i < len(rest); i++ {
					scanned++
					if scanned > scanBudget {
						return "", false
					}
					ch := rest[i]
					if inStr != 0 {
						if escaped {
							escaped = false
							continue
						}
						if ch == '\\' {
							escaped = true
							continue
						}
						if ch == inStr {
							inStr = 0
						}
						continue
					}
					if ch == '"' || ch == '\'' || ch == '`' {
						inStr = ch
						continue
					}
					if ch == openCh {
						depth++
						if depth > guanyingJSObjMaxDepth {
							aborted = true
							break
						}
					} else if ch == closeCh {
						depth--
						if depth == 0 {
							return rest[pos : i+1], true
						}
					}
				}
				if aborted {
					return "", false
				}
			}
		}
		next := strings.Index(body[idx+len(varName):], varName)
		if next < 0 {
			break
		}
		idx = idx + len(varName) + next
	}
	return "", false
}

func isGuanyingPoWPage(body string) bool {
	return strings.Contains(body, "浏览器安全验证") ||
		strings.Contains(body, "/res/pow") ||
		strings.Contains(body, "powSolve")
}

func isGuanyingNoLogin(body string) bool {
	return strings.Contains(body, "未登录，访问受限") ||
		strings.Contains(body, "_BT.PC.HTML('nologin')") ||
		strings.Contains(body, `_BT.PC.HTML("nologin")`)
}

func (p *guanyingProvider) solvePoW(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) error {
	powURL, err := resolveURL(base, "res/pow")
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, powURL.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return redactError(err, cfg.Cookie, cfg.Password)
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return err
	}

	var challenge struct {
		N string `json:"N"`
		X string `json:"x"`
		T int    `json:"t"`
	}
	if err := json.Unmarshal(raw, &challenge); err != nil {
		return fmt.Errorf("解析观影 PoW 挑战失败: %w", err)
	}
	yHex, err := SolveGuanyingPoWContext(ctx, challenge.N, challenge.X, challenge.T)
	if err != nil {
		return err
	}

	floor := p.rt.powMinDuration
	if floor == 0 {
		floor = guanyingDefaultPoWFloor
	}
	if floor > 0 {
		if elapsed := time.Since(start); elapsed < floor {
			timer := time.NewTimer(floor - elapsed)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}

	form := url.Values{"y": {yHex}}
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, powURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Accept", "application/json")
	postReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(postReq, cfg.Cookie, []*url.URL{base})

	postResp, err := client.Do(postReq)
	if err != nil {
		return redactError(err, cfg.Cookie, cfg.Password)
	}
	postRaw, _, err := readBodyCapped(postResp.Body, defaultMaxBodyBytes)
	postResp.Body.Close()
	if err != nil {
		return err
	}
	var result struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(postRaw, &result); err != nil || !result.Success {
		return fmt.Errorf("观影 PoW 验证未通过: %s", firstNonEmpty(result.Msg, truncateRunes(string(postRaw), 120)))
	}
	return nil
}

func (p *guanyingProvider) login(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) error {
	if strings.TrimSpace(cfg.Username) == "" || strings.TrimSpace(cfg.Password) == "" {
		return fmt.Errorf("%w: 观影未登录，请配置有效 Cookie 或账号密码", ErrAuthRequired)
	}
	loginURL, err := resolveURL(base, "user/login")
	if err != nil {
		return err
	}
	form := url.Values{
		"username":   {strings.TrimSpace(cfg.Username)},
		"password":   {cfg.Password},
		"cookietime": {"120"},
		"code":       {""},
		"siteid":     {"10506240"},
		"dosubmit":   {"1"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	req.Header.Set("Referer", base.String())
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err != nil {
		return redactError(err, cfg.Password, cfg.Cookie)
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return err
	}
	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("观影登录响应解析失败: %w", err)
	}
	if res.Code == 200 {
		return nil
	}
	lowerMsg := strings.ToLower(res.Msg)
	if strings.Contains(lowerMsg, "captcha") || strings.Contains(res.Msg, "验证码") {
		return fmt.Errorf("%w: 观影登录触发验证码，请从浏览器复制有效 Cookie 填入配置", ErrBlocked)
	}
	return fmt.Errorf("%w: 观影登录失败 (%s)", ErrAuthRequired, firstNonEmpty(res.Msg, fmt.Sprintf("code=%d", res.Code)))
}

func (p *guanyingProvider) fetchPageWithPoW(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, relPath string) (string, error) {
	targetURL := base
	if strings.TrimSpace(relPath) != "" {
		var err error
		targetURL, err = resolveURL(base, relPath)
		if err != nil {
			return "", err
		}
	}
	doGet := func() (string, int, http.Header, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL.String(), nil)
		if err != nil {
			return "", 0, nil, err
		}
		req.Header.Set("User-Agent", effectiveUserAgent(cfg))
		applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, nil, redactError(err, cfg.Cookie, cfg.Password)
		}
		raw, _, rErr := readBodyCapped(resp.Body, defaultMaxBodyBytes)
		resp.Body.Close()
		return string(raw), resp.StatusCode, resp.Header, rErr
	}

	body, code, hdrs, err := doGet()
	if err != nil {
		return "", err
	}
	if isGuanyingPoWPage(body) {
		if err := p.solvePoW(ctx, client, base, cfg); err != nil {
			return "", err
		}
		body, code, hdrs, err = doGet()
		if err != nil {
			return "", err
		}
	}
	if err := detectAntiBot(code, hdrs, body, targetURL.String()); err != nil {
		return "", err
	}
	if isGuanyingNoLogin(body) {
		if err := p.login(ctx, client, base, cfg); err != nil {
			return "", err
		}
		body, code, hdrs, err = doGet()
		if err != nil {
			return "", err
		}
		if isGuanyingNoLogin(body) {
			return "", fmt.Errorf("%w: 观影仍处于未登录状态，请更新 Cookie", ErrAuthRequired)
		}
	}
	if code >= 400 {
		return "", fmt.Errorf("观影页面请求失败 HTTP %d", code)
	}
	return body, nil
}

func (p *guanyingProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	mirrors, err := p.mirrorList(cfg)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, base := range mirrors {
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := p.fetchPageWithPoW(ctx, client, base, cfg, "")
		if err != nil {
			lastErr = err
			continue
		}
		username := ""
		level := ""
		if rawObj, ok := ExtractJSObject(body, "_obj.header"); ok {
			var hdr map[string]any
			if json.Unmarshal([]byte(rawObj), &hdr) == nil {
				if u, ok := hdr["u"].(map[string]any); ok {
					username = stringifyAny(u["n"])
					level = stringifyAny(u["t"])
				}
			}
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        true,
			Status:    "ok",
			Username:  username,
			Level:     level,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   fmt.Sprintf("观影镜像 %s 连通正常", base.Host),
			Details:   map[string]any{"mirror": base.String()},
		}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("观影所有镜像均不可达")
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        false,
		Status:    statusFromErr(lastErr),
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   lastErr.Error(),
	}, lastErr
}

func (p *guanyingProvider) Checkin(_ context.Context, _ ProviderConfig) (*CheckinResult, error) {
	return &CheckinResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "unsupported",
		Message:  "观影暂不支持自动签到接口",
	}, nil
}

func (p *guanyingProvider) Unlock(_ context.Context, _ ProviderConfig, _ UnlockRequest) (*UnlockResult, error) {
	return &UnlockResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "error",
		Message:  "观影资源无需单独积分解锁",
	}, nil
}

func (p *guanyingProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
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
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, true)
		if err != nil {
			lastErr = err
			continue
		}

		var candidates []Candidate
		// 1. 115 网盘搜索: search?q=<kw>&type=5&mode=1&ziyuan=115网盘
		panPath := "search?q=" + url.QueryEscape(kw) + "&type=5&mode=1&ziyuan=" + url.QueryEscape("115网盘")
		panBody, panErr := p.fetchPageWithPoW(ctx, client, base, cfg, panPath)
		if panErr == nil {
			candidates = append(candidates, parseGuanying115Search(panBody, p.Key())...)
		}

		// 2. 磁力搜索: search?q=<kw>&type=4&mode=1
		btPath := "search?q=" + url.QueryEscape(kw) + "&type=4&mode=1"
		btBody, btErr := p.fetchPageWithPoW(ctx, client, base, cfg, btPath)
		if btErr == nil {
			btCands := parseGuanyingMagnetSearch(btBody, base, p.Key())
			p.enrichGuanyingMagnetDetails(ctx, client, base, cfg, btCands)
			candidates = append(candidates, btCands...)
		}

		if panErr != nil && btErr != nil {
			lastErr = panErr
			continue
		}
		return &SearchResult{
			Provider:   p.Key(),
			Candidates: candidates,
		}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("观影所有镜像搜索均失败")
	}
	return nil, lastErr
}

func parseGuanying115Search(body, providerKey string) []Candidate {
	rawObj, ok := ExtractJSObject(body, "_obj.search")
	if !ok {
		return nil
	}
	var payload struct {
		L []map[string]any `json:"l"`
	}
	if err := json.Unmarshal([]byte(rawObj), &payload); err != nil {
		return nil
	}
	out := make([]Candidate, 0, len(payload.L))
	for i, item := range payload.L {
		title := firstNonEmpty(stringifyAny(item["title"]), stringifyAny(item["tname"]))
		rawURL := strings.TrimSpace(stringifyAny(item["url"]))
		pw := strings.TrimSpace(stringifyAny(item["pw"]))
		if rawURL == "" {
			continue
		}
		normURL := attachPasswordQuery(rawURL, pw)
		linkType, transferable := classifyLinkType(normURL)
		out = append(out, Candidate{
			ID:           fmt.Sprintf("gy-115-%d", i+1),
			Provider:     providerKey,
			Title:        firstNonEmpty(title, normURL),
			LinkType:     linkType,
			URL:          normURL,
			ShareURL:     normURL,
			Passcode:     pw,
			PublishedAt:  stringifyAny(item["time"]),
			Transferable: transferable,
		})
	}
	return out
}

func parseGuanyingMagnetSearch(body string, base *url.URL, providerKey string) []Candidate {
	rawObj, ok := ExtractJSObject(body, "_obj.search")
	if !ok {
		return nil
	}
	var payload struct {
		L []map[string]any `json:"l"`
	}
	if err := json.Unmarshal([]byte(rawObj), &payload); err != nil {
		return nil
	}
	out := make([]Candidate, 0, len(payload.L))
	for i, item := range payload.L {
		title := stringifyAny(item["title"])
		if title == "" {
			continue
		}
		sizeText := stringifyAny(item["size"])
		seeds, _ := strconv.Atoi(stringifyAny(item["seeds"]))
		kVal := stringifyAny(item["k"])
		dVal := stringifyAny(item["d"])
		iVal := stringifyAny(item["i"])
		detailRef := firstNonEmpty(dVal, kVal)
		detailURL := ""
		if detailRef != "" {
			if strings.HasPrefix(detailRef, "/") || strings.HasPrefix(detailRef, "http") {
				if abs, err := resolveURL(base, detailRef); err == nil && sameSiteHost(base, abs) {
					detailURL = abs.String()
				}
			} else if iVal != "" {
				if abs, err := resolveURL(base, fmt.Sprintf("bt/%s/%s", kVal, iVal)); err == nil && sameSiteHost(base, abs) {
					detailURL = abs.String()
				}
			} else {
				if abs, err := resolveURL(base, "bt/"+detailRef); err == nil && sameSiteHost(base, abs) {
					detailURL = abs.String()
				}
			}
		}
		magnet := strings.TrimSpace(stringifyAny(item["magnet"]))
		out = append(out, Candidate{
			ID:           firstNonEmpty(iVal, kVal, fmt.Sprintf("gy-bt-%d", i+1)),
			Provider:     providerKey,
			Title:        title,
			LinkType:     "magnet",
			URL:          magnet,
			Magnet:       magnet,
			DetailURL:    detailURL,
			SizeText:     sizeText,
			SizeGB:       subscription.ParseSizeToGB(sizeText),
			Seeders:      seeds,
			UseCount:     seeds,
			PublishedAt:  stringifyAny(item["time"]),
			Transferable: strings.HasPrefix(strings.ToLower(magnet), "magnet:?"),
		})
	}
	return out
}

func (p *guanyingProvider) enrichGuanyingMagnetDetails(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, cands []Candidate) {
	limit := len(cands)
	if limit > guanyingMagnetDetailLimit {
		limit = guanyingMagnetDetailLimit
	}
	sem := make(chan struct{}, guanyingMagnetDetailConcurrency)
	var wg sync.WaitGroup
	for i := 0; i < limit; i++ {
		if cands[i].Magnet != "" || cands[i].DetailURL == "" {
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
			rel := strings.TrimPrefix(cands[idx].DetailURL, base.String())
			body, err := p.fetchPageWithPoW(ctx, client, base, cfg, rel)
			if err != nil {
				return
			}
			magnet := ""
			if rawBT, ok := ExtractJSObject(body, "_obj.bt"); ok {
				var bt map[string]any
				if json.Unmarshal([]byte(rawBT), &bt) == nil {
					magnet = strings.TrimSpace(stringifyAny(bt["magnet"]))
				}
			}
			if magnet == "" {
				magnet = guanyingMagnetRe.FindString(body)
			}
			if strings.HasPrefix(strings.ToLower(magnet), "magnet:?") {
				cands[idx].Magnet = magnet
				cands[idx].URL = magnet
				cands[idx].Transferable = true
			}
		}(i)
	}
	wg.Wait()
}

func attachPasswordQuery(rawURL, pw string) string {
	pw = strings.TrimSpace(pw)
	if pw == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if q.Get("password") == "" && q.Get("receive_code") == "" && q.Get("pwd") == "" {
		q.Set("password", pw)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func stringifyAny(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case bool:
		return strconv.FormatBool(t)
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}
