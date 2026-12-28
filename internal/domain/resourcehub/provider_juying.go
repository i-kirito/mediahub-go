package resourcehub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mediahub-go/internal/domain/subscription"
)

const (
	defaultJuyingBaseURL = "https://www.jying.top/"
	legacyJuyingHost     = "share.huamucang.top"
)

type juyingProvider struct {
	rt providerRuntime
}

func newJuyingProvider(rt providerRuntime) *juyingProvider {
	return &juyingProvider{rt: rt}
}

func (p *juyingProvider) Key() string         { return "juying" }
func (p *juyingProvider) DisplayName() string { return "聚影 (Juying)" }
func (p *juyingProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        true,
		Unlock:         false,
		RequiresAPIKey: true,
		SupportsLogin:  true,
		Supports115:    true,
		SupportsMagnet: true,
	}
}

func (p *juyingProvider) resolveBase(cfg ProviderConfig) (*url.URL, error) {
	raw := firstNonEmpty(cfg.BaseURL, defaultJuyingBaseURL)
	if !strings.HasSuffix(raw, "/") {
		raw += "/"
	}
	u, err := ValidateExternalURL(raw, p.rt.allowPrivate)
	if err != nil {
		return nil, err
	}
	host := normalizeHost(u.Hostname())
	if host == legacyJuyingHost || strings.HasSuffix(host, "."+legacyJuyingHost) {
		return nil, fmt.Errorf("%w: 聚影已废弃旧域名 %s，请使用 %s", ErrInvalidArgument, legacyJuyingHost, defaultJuyingBaseURL)
	}
	return u, nil
}

// requireUserDevCreds strictly enforces ZERO hardcoded/embedded app_id or app_key.
func requireUserDevCreds(cfg ProviderConfig) (string, string, error) {
	appID := strings.TrimSpace(cfg.APIID)
	appKey := strings.TrimSpace(cfg.APIKey)
	if appID == "" || appKey == "" {
		return "", "", fmt.Errorf("%w: 聚影 Dev API 需由用户自行填写 app_id (API ID) 与 app_key (API Key)，系统不内置任何默认凭据", ErrAuthRequired)
	}
	return appID, appKey, nil
}

func (p *juyingProvider) doJSON(
	ctx context.Context,
	client *http.Client,
	base *url.URL,
	cfg ProviderConfig,
	method string,
	relPath string,
	bodyObj any,
	useDevHeaders bool,
	appToken string,
	csrfToken string,
) (map[string]any, string, error) {
	isMutating := method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
	targetURL, err := resolveURL(base, relPath)
	if err != nil {
		return nil, appToken, err
	}
	if !sameSiteHost(base, targetURL) {
		return nil, appToken, fmt.Errorf("%w: 聚影请求越权跨站", ErrSSRFBlocked)
	}

	var bodyReader *bytes.Reader
	if bodyObj != nil {
		rawBody, err := json.Marshal(bodyObj)
		if err != nil {
			return nil, appToken, err
		}
		bodyReader = bytes.NewReader(rawBody)
	} else {
		bodyReader = bytes.NewReader(nil)
	}

	req, err := http.NewRequestWithContext(ctx, method, targetURL.String(), bodyReader)
	if err != nil {
		return nil, appToken, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", defaultUserAgent)
	if bodyObj != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if useDevHeaders {
		req.Header.Set("x-app-id", strings.TrimSpace(cfg.APIID))
		req.Header.Set("x-app-key", strings.TrimSpace(cfg.APIKey))
	}
	if strings.TrimSpace(appToken) != "" {
		req.Header.Set("x-app-user-token", strings.TrimSpace(appToken))
	}
	if strings.TrimSpace(csrfToken) != "" {
		req.Header.Set("X-CSRFToken", strings.TrimSpace(csrfToken))
	}
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err != nil {
		if isMutating {
			return nil, appToken, fmt.Errorf("%w: 聚影写请求传输异常，禁止自动重试 (%s)", ErrOutcomeUncertain, redactSecretsText(err.Error(), cfg.APIKey, cfg.AppToken, cfg.Password))
		}
		return nil, appToken, redactError(err, cfg.APIKey, cfg.AppToken, cfg.Password, cfg.Cookie)
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		if isMutating {
			return nil, appToken, fmt.Errorf("%w: 聚影写请求响应读取中断，禁止自动重试", ErrOutcomeUncertain)
		}
		return nil, appToken, err
	}

	// Token rotation via x-refreshed-token
	nextToken := appToken
	if refreshed := strings.TrimSpace(resp.Header.Get("x-refreshed-token")); refreshed != "" && refreshed != appToken {
		nextToken = refreshed
		if p.rt.onTokenRefreshed != nil {
			p.rt.onTokenRefreshed(p.Key(), refreshed)
		}
	}

	if resp.StatusCode >= 500 {
		if isMutating {
			return nil, nextToken, fmt.Errorf("%w: 聚影写请求返回 HTTP %d，结果未知且严禁自动重试", ErrOutcomeUncertain, resp.StatusCode)
		}
		return nil, nextToken, fmt.Errorf("聚影接口返回 HTTP %d", resp.StatusCode)
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return nil, nextToken, err
	}
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, nextToken, fmt.Errorf("聚影 JSON 响应解析失败: %w", err)
		}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		msg := firstNonEmpty(stringifyAny(out["detail"]), stringifyAny(out["message"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		return out, nextToken, fmt.Errorf("%w: 聚影鉴权失败 (%s)", ErrAuthRequired, msg)
	}
	if resp.StatusCode >= 400 {
		msg := firstNonEmpty(stringifyAny(out["detail"]), stringifyAny(out["message"]), stringifyAny(out["error"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		return out, nextToken, fmt.Errorf("聚影请求失败 (%d): %s", resp.StatusCode, msg)
	}
	return out, nextToken, nil
}

func (p *juyingProvider) ensureAppToken(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) (string, error) {
	if tok := strings.TrimSpace(cfg.AppToken); tok != "" {
		return tok, nil
	}
	if strings.TrimSpace(cfg.Username) == "" || strings.TrimSpace(cfg.Password) == "" {
		return "", fmt.Errorf("%w: 聚影 App API 需配置 app_token 或账号密码", ErrAuthRequired)
	}
	res, nextTok, err := p.doJSON(ctx, client, base, cfg, http.MethodPost, "api/app/login/", map[string]any{
		"username": strings.TrimSpace(cfg.Username),
		"password": cfg.Password,
	}, false, "", "")
	if err != nil {
		return "", err
	}
	tok := firstNonEmpty(nextTok, stringifyAny(res["token"]), stringifyAny(nestedMap(res, "data")["token"]))
	if tok == "" {
		return "", fmt.Errorf("%w: 聚影登录未返回 token", ErrAuthRequired)
	}
	if p.rt.onTokenRefreshed != nil {
		p.rt.onTokenRefreshed(p.Key(), tok)
	}
	return tok, nil
}

func (p *juyingProvider) fetchCSRFToken(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, appToken string) (string, error) {
	csrfURL, err := resolveURL(base, "api/csrf/")
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, csrfURL.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", defaultUserAgent)
	if appToken != "" {
		req.Header.Set("x-app-user-token", appToken)
	}
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return "", redactError(err, cfg.AppToken, cfg.Cookie)
	}
	raw, _, _ := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()

	for _, c := range resp.Cookies() {
		if c.Name == "csrftoken" && strings.TrimSpace(c.Value) != "" {
			return strings.TrimSpace(c.Value), nil
		}
	}
	if client.Jar != nil {
		for _, c := range client.Jar.Cookies(base) {
			if c.Name == "csrftoken" && strings.TrimSpace(c.Value) != "" {
				return strings.TrimSpace(c.Value), nil
			}
		}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if tok := firstNonEmpty(stringifyAny(m["csrfToken"]), stringifyAny(m["csrftoken"]), stringifyAny(m["token"])); tok != "" {
			return tok, nil
		}
	}
	return "", nil
}

func (p *juyingProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	if _, _, err := requireUserDevCreds(cfg); err != nil {
		return &PingResult{Provider: p.Key(), OK: false, Status: "auth_required", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}
	_, _, err = p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/dev/movies/?page_size=1", nil, true, cfg.AppToken, "")
	if err != nil {
		return &PingResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		Username:  cfg.Username,
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   "聚影 Dev API 连通正常",
	}, nil
}

func (p *juyingProvider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}
	tok, err := p.ensureAppToken(ctx, client, base, cfg)
	if err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	// 1. Check stats first
	stats, tok, err := p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/app/checkin/stats/", nil, false, tok, "")
	if err == nil {
		if checked, _ := stats["checked_in_today"].(bool); checked {
			return &CheckinResult{
				Provider:       p.Key(),
				OK:             true,
				AlreadyChecked: true,
				Status:         "already_checked",
				ContinuousDays: toIntAny(stats["continuous_days"]),
				TotalDays:      toIntAny(stats["total_days"]),
				Points:         toIntAny(stats["points"]),
				Message:        "聚影今日已签到",
				RefreshedToken: tok,
			}, nil
		}
	}

	// 2. Acquire CSRF token before mutating POST api/app/checkin/do/
	csrf, _ := p.fetchCSRFToken(ctx, client, base, cfg, tok)
	res, tok, err := p.doJSON(ctx, client, base, cfg, http.MethodPost, "api/app/checkin/do/", map[string]any{}, false, tok, csrf)
	if err != nil {
		if errors.Is(err, ErrOutcomeUncertain) {
			return &CheckinResult{
				Provider:       p.Key(),
				OK:             false,
				OutcomeUnknown: true,
				Status:         "uncertain",
				Message:        err.Error(),
				RefreshedToken: tok,
			}, err
		}
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error(), RefreshedToken: tok}, err
	}
	return &CheckinResult{
		Provider:       p.Key(),
		OK:             true,
		Status:         "ok",
		ContinuousDays: toIntAny(res["continuous_days"]),
		TotalDays:      toIntAny(res["total_days"]),
		Points:         toIntAny(res["points"]),
		Message:        firstNonEmpty(stringifyAny(res["message"]), "聚影签到成功"),
		RefreshedToken: tok,
	}, nil
}

func (p *juyingProvider) Unlock(_ context.Context, _ ProviderConfig, _ UnlockRequest) (*UnlockResult, error) {
	return &UnlockResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "error",
		Message:  "聚影暂不支持单独积分解锁接口",
	}, nil
}

func (p *juyingProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	hasDev := strings.TrimSpace(cfg.APIID) != "" && strings.TrimSpace(cfg.APIKey) != ""
	hasApp := strings.TrimSpace(cfg.AppToken) != "" || (strings.TrimSpace(cfg.Username) != "" && strings.TrimSpace(cfg.Password) != "")
	if !hasDev && !hasApp {
		_, _, err := requireUserDevCreds(cfg)
		return nil, err
	}
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, true)
	if err != nil {
		return nil, err
	}

	var candidates []Candidate
	var firstErr error

	// 1. Dev API search: GET api/dev/movies/?q=<kw>&category=&type=&year=&page=1&page_size=20
	if hasDev {
		yearStr := ""
		if q.Year > 0 {
			yearStr = fmt.Sprintf("%d", q.Year)
		}
		searchPath := fmt.Sprintf("api/dev/movies/?q=%s&category=&type=&year=%s&page=1&page_size=20", url.QueryEscape(kw), url.QueryEscape(yearStr))
		mRes, _, err := p.doJSON(ctx, client, base, cfg, http.MethodGet, searchPath, nil, true, "", "")
		if err != nil {
			firstErr = err
		} else {
			movies := extractObjectSlice(mRes, "results", "items", "data")
			maxMovies := len(movies)
			if maxMovies > 8 {
				maxMovies = 8
			}
			for _, mv := range movies[:maxMovies] {
				movieID := firstNonEmpty(stringifyAny(mv["id"]), stringifyAny(mv["movie_id"]))
				movieTitle := firstNonEmpty(stringifyAny(mv["title"]), stringifyAny(mv["name"]), kw)
				if movieID == "" {
					continue
				}
				rRes, _, rErr := p.doJSON(ctx, client, base, cfg, http.MethodGet, fmt.Sprintf("api/dev/movie/%s/resources/", url.PathEscape(movieID)), nil, true, "", "")
				if rErr != nil {
					continue
				}
				for idx, resItem := range extractObjectSlice(rRes, "results", "resources", "items", "data") {
					rawURL := firstNonEmpty(stringifyAny(resItem["url"]), stringifyAny(resItem["share_url"]), stringifyAny(resItem["link"]))
					if rawURL == "" {
						continue
					}
					pw := firstNonEmpty(stringifyAny(resItem["password"]), stringifyAny(resItem["code"]), stringifyAny(resItem["passcode"]))
					fullURL := attachPasswordQuery(rawURL, pw)
					lt, tr := classifyLinkType(fullURL)
					title := firstNonEmpty(stringifyAny(resItem["title"]), stringifyAny(resItem["name"]), movieTitle)
					sizeText := stringifyAny(resItem["size"])
					cand := Candidate{
						ID:           firstNonEmpty(stringifyAny(resItem["id"]), fmt.Sprintf("jy-dev-%s-%d", movieID, idx+1)),
						Provider:     p.Key(),
						Title:        title,
						LinkType:     lt,
						URL:          fullURL,
						SizeText:     sizeText,
						SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
						UseCount:     toIntAny(resItem["use_count"]),
						Transferable: tr,
					}
					switch lt {
					case "115":
						cand.ShareURL = fullURL
						cand.Passcode = pw
					case "magnet":
						cand.Magnet = fullURL
					case "ed2k":
						cand.ED2K = fullURL
					}
					candidates = append(candidates, cand)
				}
			}
		}
	}

	// 2. App API pansou search: GET api/app/pansou/search/?q=<kw>&cloud_types=&source=
	if hasApp {
		tok, tErr := p.ensureAppToken(ctx, client, base, cfg)
		if tErr == nil {
			pRes, _, pErr := p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/app/pansou/search/?q="+url.QueryEscape(kw)+"&cloud_types=&source=", nil, false, tok, "")
			if pErr == nil {
				for idx, item := range extractObjectSlice(pRes, "results", "items", "list", "data") {
					rawURL := firstNonEmpty(stringifyAny(item["url"]), stringifyAny(item["share_url"]), stringifyAny(item["link"]))
					if rawURL == "" {
						continue
					}
					pw := firstNonEmpty(stringifyAny(item["password"]), stringifyAny(item["code"]))
					fullURL := attachPasswordQuery(rawURL, pw)
					lt, tr := classifyLinkType(fullURL)
					title := firstNonEmpty(stringifyAny(item["title"]), stringifyAny(item["name"]), kw)
					cand := Candidate{
						ID:           firstNonEmpty(stringifyAny(item["id"]), fmt.Sprintf("jy-app-%d", idx+1)),
						Provider:     p.Key(),
						Title:        title,
						LinkType:     lt,
						URL:          fullURL,
						SizeText:     stringifyAny(item["size"]),
						SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(stringifyAny(item["size"]), title)),
						Transferable: tr,
					}
					switch lt {
					case "115":
						cand.ShareURL = fullURL
						cand.Passcode = pw
					case "magnet":
						cand.Magnet = fullURL
					case "ed2k":
						cand.ED2K = fullURL
					}
					candidates = append(candidates, cand)
				}
			} else if firstErr == nil {
				firstErr = pErr
			}
		} else if firstErr == nil {
			firstErr = tErr
		}
	}

	if len(candidates) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return &SearchResult{Provider: p.Key(), Candidates: candidates}, nil
}

func extractObjectSlice(root map[string]any, keys ...string) []map[string]any {
	if root == nil {
		return nil
	}
	for _, k := range keys {
		switch v := root[k].(type) {
		case []any:
			out := make([]map[string]any, 0, len(v))
			for _, el := range v {
				if m, ok := el.(map[string]any); ok {
					out = append(out, m)
				}
			}
			return out
		case map[string]any:
			for _, sk := range []string{"results", "items", "list", "resources"} {
				if arr, ok := v[sk].([]any); ok {
					out := make([]map[string]any, 0, len(arr))
					for _, el := range arr {
						if m, ok := el.(map[string]any); ok {
							out = append(out, m)
						}
					}
					return out
				}
			}
		}
	}
	return nil
}
