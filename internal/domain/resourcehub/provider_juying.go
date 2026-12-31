package resourcehub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/subscription"
)

const (
	defaultJuyingBaseURL = "https://www.jying.top/"
	legacyJuyingHost     = "share.huamucang.top"
)

type juyingAuthMode int

const (
	juyingAuthApp juyingAuthMode = iota
	juyingAuthDev
	juyingAuthPersonalKey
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

// juyingAuthFlags classifies user-supplied credentials with ZERO hardcoded defaults.
func juyingAuthFlags(cfg ProviderConfig) (hasDev, hasPersonalKey, hasApp bool) {
	apiID := strings.TrimSpace(cfg.APIID)
	apiKey := strings.TrimSpace(cfg.APIKey)
	hasDev = apiID != "" && apiKey != ""
	hasPersonalKey = apiKey != "" && apiID == ""
	hasApp = strings.TrimSpace(cfg.AppToken) != "" || (strings.TrimSpace(cfg.Username) != "" && strings.TrimSpace(cfg.Password) != "")
	return hasDev, hasPersonalKey, hasApp
}

func juyingAuthRequiredErr() error {
	return fmt.Errorf("%w: 聚影需填写个人 API Key（免 AppID 即可查片与签到），或配置账号密码/App Token，系统不内置任何默认凭据", ErrAuthRequired)
}

func juyingSecrets(cfg ProviderConfig, extra ...string) []string {
	out := make([]string, 0, 5+len(extra))
	out = append(out, cfg.APIID, cfg.APIKey, cfg.AppToken, cfg.Password, cfg.Cookie)
	for _, s := range extra {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func shouldPersistJuyingRefreshedToken(authMode juyingAuthMode, base *url.URL, resp *http.Response) bool {
	if authMode != juyingAuthApp || resp == nil {
		return false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	return resp.Request != nil && resp.Request.URL != nil && sameOriginURL(base, resp.Request.URL)
}

func sanitizeJuyingJSONTextFields(out map[string]any, secrets ...string) {
	if out == nil {
		return
	}
	sanitizeObj := func(obj map[string]any) {
		if obj == nil {
			return
		}
		for _, key := range []string{"message", "detail", "error"} {
			v, exists := obj[key]
			if !exists || v == nil {
				continue
			}
			var text string
			if s, ok := v.(string); ok {
				text = s
			} else {
				text = stringifyAny(v)
			}
			if text != "" {
				obj[key] = redactSecretsText(text, secrets...)
			}
		}
	}
	sanitizeObj(out)
	sanitizeObj(nestedMap(out, "data"))
}

func (p *juyingProvider) doJSON(
	ctx context.Context,
	client *http.Client,
	base *url.URL,
	cfg ProviderConfig,
	method string,
	relPath string,
	bodyObj any,
	authMode juyingAuthMode,
	sendCookie bool,
	appToken string,
	csrfToken string,
	extraSecrets ...string,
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
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	if bodyObj != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	switch authMode {
	case juyingAuthPersonalKey:
		req.Header.Set("X-API-Key", strings.TrimSpace(cfg.APIKey))
	case juyingAuthDev:
		req.Header.Set("X-App-Id", strings.TrimSpace(cfg.APIID))
		req.Header.Set("X-App-Key", strings.TrimSpace(cfg.APIKey))
		if sendCookie {
			applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
		}
	case juyingAuthApp:
		if strings.TrimSpace(appToken) != "" {
			req.Header.Set("x-app-user-token", strings.TrimSpace(appToken))
		}
		if strings.TrimSpace(csrfToken) != "" {
			req.Header.Set("X-CSRFToken", strings.TrimSpace(csrfToken))
		}
		if sendCookie {
			applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
		}
	}

	execClient := client
	if isMutating {
		clonedClient := *client
		clonedClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
		execClient = &clonedClient
	}

	preExtra := make([]string, 0, 2+len(extraSecrets))
	preExtra = append(preExtra, appToken, csrfToken)
	preExtra = append(preExtra, extraSecrets...)
	preSecrets := juyingSecrets(cfg, preExtra...)
	resp, err := execClient.Do(req)
	if err != nil {
		if isMutating {
			return nil, appToken, fmt.Errorf("%w: 聚影写请求传输异常，禁止自动重试 (%s)", ErrOutcomeUncertain, redactSecretsText(err.Error(), preSecrets...))
		}
		return nil, appToken, redactError(err, preSecrets...)
	}
	raw, _, err := readBodyCapped(resp.Body, defaultMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		if isMutating {
			return nil, appToken, fmt.Errorf("%w: 聚影写请求响应读取中断，禁止自动重试", ErrOutcomeUncertain)
		}
		return nil, appToken, redactError(err, preSecrets...)
	}

	// Token rotation via x-refreshed-token: ONLY for App API, 2xx responses, and strict same-origin final request.
	nextToken := appToken
	rawRefreshed := strings.TrimSpace(resp.Header.Get("x-refreshed-token"))
	if shouldPersistJuyingRefreshedToken(authMode, base, resp) && rawRefreshed != "" && rawRefreshed != appToken {
		nextToken = rawRefreshed
		if p.rt.onTokenRefreshed != nil {
			p.rt.onTokenRefreshed(p.Key(), rawRefreshed)
		}
	}
	allExtra := make([]string, 0, 4+len(extraSecrets))
	allExtra = append(allExtra, appToken, nextToken, rawRefreshed, csrfToken)
	allExtra = append(allExtra, extraSecrets...)
	allSecrets := juyingSecrets(cfg, allExtra...)

	if isMutating && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, nextToken, redactError(fmt.Errorf("聚影写请求收到重定向 HTTP %d，已拒绝跟随重定向以防重发或凭据泄露", resp.StatusCode), allSecrets...)
	}

	if resp.StatusCode >= 500 {
		if isMutating {
			return nil, nextToken, redactError(fmt.Errorf("%w: 聚影写请求返回 HTTP %d，结果未知且严禁自动重试", ErrOutcomeUncertain, resp.StatusCode), allSecrets...)
		}
		return nil, nextToken, redactError(fmt.Errorf("聚影接口返回 HTTP %d", resp.StatusCode), allSecrets...)
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, string(raw)); err != nil {
		return nil, nextToken, redactError(err, allSecrets...)
	}
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, nextToken, redactError(fmt.Errorf("聚影 JSON 响应解析失败: %w", err), allSecrets...)
		}
	}
	sanitizeJuyingJSONTextFields(out, allSecrets...)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		msg := firstNonEmpty(stringifyAny(out["detail"]), stringifyAny(out["message"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		msg = redactSecretsText(msg, allSecrets...)
		return out, nextToken, redactError(fmt.Errorf("%w: 聚影鉴权失败 (%s)", ErrAuthRequired, msg), allSecrets...)
	}
	if resp.StatusCode >= 400 {
		msg := firstNonEmpty(stringifyAny(out["detail"]), stringifyAny(out["message"]), stringifyAny(out["error"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		msg = redactSecretsText(msg, allSecrets...)
		return out, nextToken, redactError(fmt.Errorf("聚影请求失败 (%d): %s", resp.StatusCode, msg), allSecrets...)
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
	}, juyingAuthApp, true, "", "")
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
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	if appToken != "" {
		req.Header.Set("x-app-user-token", appToken)
	}
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return "", redactError(err, juyingSecrets(cfg, appToken)...)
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
	hasDev, hasPersonalKey, hasApp := juyingAuthFlags(cfg)

	switch {
	case hasDev:
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
		if err != nil {
			return nil, err
		}
		_, _, err = p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/dev/movies/?page_size=1", nil, juyingAuthDev, true, "", "")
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

	case hasPersonalKey:
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
		if err != nil {
			return nil, err
		}
		_, _, err = p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/read/v1/movies/?page=1&page_size=1", nil, juyingAuthPersonalKey, false, "", "")
		if err != nil {
			return &PingResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        true,
			Status:    "ok",
			Username:  cfg.Username,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   "聚影个人 API Key 连通正常（免 AppID 模式）",
		}, nil

	case hasApp:
		client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
		if err != nil {
			return nil, err
		}
		tok, err := p.ensureAppToken(ctx, client, base, cfg)
		if err != nil {
			return &PingResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
		}
		_, _, err = p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/app/checkin/stats/", nil, juyingAuthApp, true, tok, "")
		if err != nil {
			return &PingResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        true,
			Status:    "ok",
			Username:  cfg.Username,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   "聚影 App API 连通正常（盘搜与签到可用，查片建议填个人 API Key）",
		}, nil

	default:
		authErr := juyingAuthRequiredErr()
		return &PingResult{
			Provider:  p.Key(),
			OK:        false,
			Status:    "auth_required",
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   authErr.Error(),
		}, authErr
	}
}

func (p *juyingProvider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	hasDev, hasPersonalKey, hasApp := juyingAuthFlags(cfg)

	switch {
	case hasPersonalKey:
		return p.checkinWithKeyAuth(ctx, base, cfg, juyingAuthPersonalKey, "api/key/v1/checkin/stats/", "api/key/v1/checkin/do/")
	case hasDev:
		return p.checkinWithKeyAuth(ctx, base, cfg, juyingAuthDev, "api/dev/checkin/stats/", "api/dev/checkin/do/")
	case hasApp:
		return p.checkinWithAppAuth(ctx, base, cfg)
	default:
		authErr := juyingAuthRequiredErr()
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "auth_required", Message: authErr.Error()}, authErr
	}
}

func (p *juyingProvider) checkinWithKeyAuth(
	ctx context.Context,
	base *url.URL,
	cfg ProviderConfig,
	authMode juyingAuthMode,
	statsPath string,
	doPath string,
) (*CheckinResult, error) {
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, false)
	if err != nil {
		return nil, err
	}

	stats, _, statsErr := p.doJSON(ctx, client, base, cfg, http.MethodGet, statsPath, nil, authMode, false, "", "")
	if statsErr != nil {
		if errors.Is(statsErr, ErrAuthRequired) || errors.Is(statsErr, ErrBlocked) {
			return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(statsErr), Message: statsErr.Error()}, statsErr
		}
	} else if isJuyingCheckedToday(stats) {
		cont, total, pts := extractJuyingCheckinNumbers(stats)
		alreadyMsg := redactSecretsText(firstNonEmpty(stringifyAny(stats["message"]), stringifyAny(nestedMap(stats, "data")["message"]), "聚影今日已签到"), juyingSecrets(cfg)...)
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             true,
			AlreadyChecked: true,
			Status:         "already_checked",
			ContinuousDays: cont,
			TotalDays:      total,
			Points:         pts,
			Message:        alreadyMsg,
		}, nil
	}

	res, _, err := p.doJSON(ctx, client, base, cfg, http.MethodPost, doPath, map[string]any{}, authMode, false, "", "")
	if err != nil {
		if errors.Is(err, ErrOutcomeUncertain) {
			return &CheckinResult{
				Provider:       p.Key(),
				OK:             false,
				OutcomeUnknown: true,
				Status:         "uncertain",
				Message:        err.Error(),
			}, err
		}
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}
	cont, total, pts := extractJuyingCheckinNumbers(res)
	msg := redactSecretsText(firstNonEmpty(stringifyAny(res["message"]), stringifyAny(nestedMap(res, "data")["message"]), "聚影签到成功"), juyingSecrets(cfg)...)
	return &CheckinResult{
		Provider:       p.Key(),
		OK:             true,
		Status:         "ok",
		ContinuousDays: cont,
		TotalDays:      total,
		Points:         pts,
		Message:        msg,
	}, nil
}

func (p *juyingProvider) checkinWithAppAuth(ctx context.Context, base *url.URL, cfg ProviderConfig) (*CheckinResult, error) {
	client, err := p.rt.buildClient(cfg, []*url.URL{base}, 15*time.Second, true)
	if err != nil {
		return nil, err
	}
	origTok, err := p.ensureAppToken(ctx, client, base, cfg)
	if err != nil {
		err = redactError(err, juyingSecrets(cfg, origTok)...)
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	// 1. Check stats first
	stats, tok, statsErr := p.doJSON(ctx, client, base, cfg, http.MethodGet, "api/app/checkin/stats/", nil, juyingAuthApp, true, origTok, "", origTok)
	statsSecrets := juyingSecrets(cfg, origTok, tok)
	if statsErr != nil {
		if errors.Is(statsErr, ErrAuthRequired) || errors.Is(statsErr, ErrBlocked) {
			statsErr = redactError(statsErr, statsSecrets...)
			return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(statsErr), Message: statsErr.Error(), RefreshedToken: tok}, statsErr
		}
	} else if isJuyingCheckedToday(stats) {
		cont, total, pts := extractJuyingCheckinNumbers(stats)
		alreadyMsg := redactSecretsText(firstNonEmpty(stringifyAny(stats["message"]), stringifyAny(nestedMap(stats, "data")["message"]), "聚影今日已签到"), statsSecrets...)
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             true,
			AlreadyChecked: true,
			Status:         "already_checked",
			ContinuousDays: cont,
			TotalDays:      total,
			Points:         pts,
			Message:        alreadyMsg,
			RefreshedToken: tok,
		}, nil
	}

	// 2. Acquire CSRF token before mutating POST api/app/checkin/do/
	csrf, _ := p.fetchCSRFToken(ctx, client, base, cfg, tok)
	res, nextTok, err := p.doJSON(ctx, client, base, cfg, http.MethodPost, "api/app/checkin/do/", map[string]any{}, juyingAuthApp, true, tok, csrf, origTok, tok, csrf)
	allSecrets := juyingSecrets(cfg, origTok, tok, nextTok, csrf)
	if err != nil {
		err = redactError(err, allSecrets...)
		if errors.Is(err, ErrOutcomeUncertain) {
			return &CheckinResult{
				Provider:       p.Key(),
				OK:             false,
				OutcomeUnknown: true,
				Status:         "uncertain",
				Message:        err.Error(),
				RefreshedToken: nextTok,
			}, err
		}
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error(), RefreshedToken: nextTok}, err
	}
	cont, total, pts := extractJuyingCheckinNumbers(res)
	msg := redactSecretsText(firstNonEmpty(stringifyAny(res["message"]), stringifyAny(nestedMap(res, "data")["message"]), "聚影签到成功"), allSecrets...)
	return &CheckinResult{
		Provider:       p.Key(),
		OK:             true,
		Status:         "ok",
		ContinuousDays: cont,
		TotalDays:      total,
		Points:         pts,
		Message:        msg,
		RefreshedToken: nextTok,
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
	if kw == "" && q.TMDBID <= 0 {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	base, err := p.resolveBase(cfg)
	if err != nil {
		return nil, err
	}
	hasDev, hasPersonalKey, hasApp := juyingAuthFlags(cfg)
	if !hasDev && !hasPersonalKey && !hasApp {
		return nil, juyingAuthRequiredErr()
	}
	if kw == "" && !hasDev && !hasPersonalKey {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}

	var candidates []Candidate
	var firstErr error
	anyLegOK := false

	// 1. Movie catalog + resources search (Dev API or Personal API Key)
	if hasDev || hasPersonalKey {
		var (
			authMode              juyingAuthMode
			sendCookie            bool
			useJar                bool
			moviesPrefix          string
			resPattern            string
			idPrefix              string
			includeLegacyKwParams bool
		)
		if hasDev {
			authMode = juyingAuthDev
			sendCookie = true
			useJar = true
			moviesPrefix = "api/dev/movies/"
			resPattern = "api/dev/movie/%s/resources/"
			idPrefix = "jy-dev"
			includeLegacyKwParams = true
		} else {
			authMode = juyingAuthPersonalKey
			sendCookie = false
			useJar = false
			moviesPrefix = "api/read/v1/movies/"
			resPattern = "api/read/v1/movie/%s/resources/"
			idPrefix = "jy-read"
			includeLegacyKwParams = false
		}

		client, cErr := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, useJar)
		if cErr != nil {
			return nil, cErr
		}

		legCands, legOK, legErr := p.searchJuyingMovies(
			ctx, client, base, cfg, q, kw,
			authMode, sendCookie, moviesPrefix, resPattern, idPrefix, includeLegacyKwParams,
		)
		if legOK {
			anyLegOK = true
		}
		if len(legCands) > 0 {
			candidates = append(candidates, legCands...)
		}
		if legErr != nil && firstErr == nil {
			firstErr = legErr
		}
	}

	// 2. App API pansou search: GET api/app/pansou/search/?q=<kw>&cloud_types=&source=
	if hasApp && kw != "" {
		appClient, cErr := p.rt.buildClient(cfg, []*url.URL{base}, 20*time.Second, true)
		if cErr != nil {
			return nil, cErr
		}
		tok, tErr := p.ensureAppToken(ctx, appClient, base, cfg)
		if tErr == nil {
			pRes, _, pErr := p.doJSON(ctx, appClient, base, cfg, http.MethodGet, "api/app/pansou/search/?q="+url.QueryEscape(kw)+"&cloud_types=&source=", nil, juyingAuthApp, true, tok, "")
			if pErr == nil {
				anyLegOK = true
				for idx, item := range extractObjectSlice(pRes, "results", "items", "list", "data") {
					rawURL := firstNonEmpty(stringifyAny(item["url"]), stringifyAny(item["share_url"]), stringifyAny(item["link"]))
					if rawURL == "" {
						continue
					}
					pw := firstNonEmpty(stringifyAny(item["password"]), stringifyAny(item["code"]), stringifyAny(item["passcode"]))
					fullURL := attachPasswordQuery(rawURL, pw)
					lt, tr := classifyLinkType(fullURL)
					title := firstNonEmpty(stringifyAny(item["title"]), stringifyAny(item["name"]), kw)
					sizeText := stringifyAny(item["size"])
					cand := Candidate{
						ID:           firstNonEmpty(stringifyAny(item["id"]), fmt.Sprintf("jy-app-%d", idx+1)),
						Provider:     p.Key(),
						Title:        title,
						LinkType:     lt,
						URL:          fullURL,
						SizeText:     sizeText,
						SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
						UseCount:     toIntAny(item["use_count"]),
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

	if !anyLegOK && len(candidates) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return &SearchResult{Provider: p.Key(), Candidates: candidates}, nil
}

func (p *juyingProvider) searchJuyingMovies(
	ctx context.Context,
	client *http.Client,
	base *url.URL,
	cfg ProviderConfig,
	q SearchQuery,
	kw string,
	authMode juyingAuthMode,
	sendCookie bool,
	moviesPrefix string,
	resPattern string,
	idPrefix string,
	includeLegacyKwParams bool,
) ([]Candidate, bool, error) {
	var (
		mRes          map[string]any
		movies        []map[string]any
		mErr          error
		usedTMDBExact bool
		listOK        bool
	)

	if q.TMDBID > 0 {
		usedTMDBExact = true
		tmdbPath := buildJuyingTMDBSearchPath(moviesPrefix, q.TMDBID, q.MediaType)
		mRes, _, mErr = p.doJSON(ctx, client, base, cfg, http.MethodGet, tmdbPath, nil, authMode, sendCookie, "", "")
		if mErr == nil {
			listOK = true
			movies = extractObjectSlice(mRes, "results", "items", "data")
		}
	}

	if mErr == nil && len(movies) == 0 && kw != "" {
		usedTMDBExact = false
		kwPath := buildJuyingKeywordSearchPath(moviesPrefix, kw, q.Year, includeLegacyKwParams)
		fbRes, _, fbErr := p.doJSON(ctx, client, base, cfg, http.MethodGet, kwPath, nil, authMode, sendCookie, "", "")
		if fbErr != nil {
			return nil, false, fbErr
		}
		listOK = true
		mRes = fbRes
		movies = extractObjectSlice(mRes, "results", "items", "data")
	}

	if mErr != nil {
		return nil, false, mErr
	}
	if len(movies) == 0 {
		return nil, listOK, nil
	}

	ordered := prioritizeJuyingMovies(mRes, movies)
	maxMovies := len(ordered)
	limit := 8
	if usedTMDBExact {
		limit = 4
	}
	if maxMovies > limit {
		maxMovies = limit
	}

	var candidates []Candidate
	var firstResErr error
	resFetchOK := false

	// Strictly sequential per JuYing ordinary_concurrency=1 policy; never retry 429.
	for _, mv := range ordered[:maxMovies] {
		movieID := firstNonEmpty(stringifyAny(mv["id"]), stringifyAny(mv["movie_id"]))
		movieTitle := firstNonEmpty(stringifyAny(mv["title"]), stringifyAny(mv["name"]), kw)
		if movieID == "" {
			continue
		}
		rRes, _, rErr := p.doJSON(ctx, client, base, cfg, http.MethodGet, fmt.Sprintf(resPattern, url.PathEscape(movieID)), nil, authMode, sendCookie, "", "")
		if rErr != nil {
			if firstResErr == nil {
				firstResErr = rErr
			}
			if errors.Is(rErr, ErrBlocked) || errors.Is(rErr, ErrAuthRequired) {
				break
			}
			continue
		}
		resFetchOK = true
		candidates = append(candidates, parseJuyingMovieResources(p.Key(), idPrefix, movieID, movieTitle, rRes)...)
	}

	if !resFetchOK && len(candidates) == 0 && firstResErr != nil {
		return nil, false, firstResErr
	}
	return candidates, resFetchOK || listOK, firstResErr
}

func buildJuyingTMDBSearchPath(moviesPrefix string, tmdbID int64, mediaType string) string {
	mt := normalizeJuyingMediaType(mediaType)
	if mt != "" {
		return fmt.Sprintf("%s?tmdb_id=%d&media_type=%s&page=1&page_size=20", moviesPrefix, tmdbID, url.QueryEscape(mt))
	}
	return fmt.Sprintf("%s?tmdb_id=%d&page=1&page_size=20", moviesPrefix, tmdbID)
}

func buildJuyingKeywordSearchPath(moviesPrefix, kw string, year int, includeLegacyParams bool) string {
	yearStr := ""
	if year > 0 {
		yearStr = fmt.Sprintf("%d", year)
	}
	if includeLegacyParams {
		return fmt.Sprintf("%s?q=%s&category=&type=&year=%s&page=1&page_size=20", moviesPrefix, url.QueryEscape(kw), url.QueryEscape(yearStr))
	}
	return fmt.Sprintf("%s?q=%s&year=%s&page=1&page_size=20", moviesPrefix, url.QueryEscape(kw), url.QueryEscape(yearStr))
}

func normalizeJuyingMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "film", "电影":
		return "movie"
	case "tv", "series", "show", "drama", "anime", "剧集", "电视剧":
		return "tv"
	default:
		return ""
	}
}

func prioritizeJuyingMovies(root map[string]any, movies []map[string]any) []map[string]any {
	out := make([]map[string]any, len(movies))
	copy(out, movies)
	primaryID := firstNonEmpty(stringifyAny(root["primary_movie_id"]), stringifyAny(nestedMap(root, "data")["primary_movie_id"]))
	isPrimary := func(mv map[string]any) bool {
		if b, ok := boolFromAny(mv["is_primary_match"]); ok && b {
			return true
		}
		if primaryID != "" {
			movieID := firstNonEmpty(stringifyAny(mv["id"]), stringifyAny(mv["movie_id"]))
			if movieID == primaryID {
				return true
			}
		}
		return false
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi := isPrimary(out[i])
		pj := isPrimary(out[j])
		return pi && !pj
	})
	return out
}

func parseJuyingMovieResources(providerKey, idPrefix, movieID, movieTitle string, rRes map[string]any) []Candidate {
	items := extractObjectSlice(rRes, "results", "resources", "items", "data")
	out := make([]Candidate, 0, len(items))
	for idx, resItem := range items {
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
			ID:           firstNonEmpty(stringifyAny(resItem["id"]), fmt.Sprintf("%s-%s-%d", idPrefix, movieID, idx+1)),
			Provider:     providerKey,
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
		out = append(out, cand)
	}
	return out
}

func boolFromAny(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes":
			return true, true
		case "false", "0", "no":
			return false, true
		}
	case float64:
		return x != 0, true
	case int:
		return x != 0, true
	}
	return false, false
}

func isJuyingCheckedToday(m map[string]any) bool {
	if m == nil {
		return false
	}
	checkMap := func(obj map[string]any) bool {
		if obj == nil {
			return false
		}
		if b, ok := boolFromAny(obj["checked_today"]); ok && b {
			return true
		}
		if b, ok := boolFromAny(obj["checked_in_today"]); ok && b {
			return true
		}
		return false
	}
	return checkMap(m) || checkMap(nestedMap(m, "data"))
}

func parseIntAny(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case int32:
		return int(t), true
	case float64:
		return int(t), true
	case float32:
		return int(t), true
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n), true
		}
		if f, err := t.Float64(); err == nil {
			return int(f), true
		}
		return 0, false
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func firstIntAny(m map[string]any, keys ...string) int {
	if m == nil {
		return 0
	}
	for _, k := range keys {
		if v, exists := m[k]; exists && v != nil {
			if n, ok := parseIntAny(v); ok {
				return n
			}
		}
	}
	if data := nestedMap(m, "data"); data != nil {
		for _, k := range keys {
			if v, exists := data[k]; exists && v != nil {
				if n, ok := parseIntAny(v); ok {
					return n
				}
			}
		}
	}
	return 0
}

func extractJuyingCheckinNumbers(m map[string]any) (continuousDays, totalDays, points int) {
	continuousDays = firstIntAny(m, "continuous_days", "my_continuous_days")
	totalDays = firstIntAny(m, "total_days", "my_total_days")
	points = firstIntAny(m, "points", "balance", "reward_points")
	return continuousDays, totalDays, points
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
