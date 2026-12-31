package resourcehub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"mediahub-go/internal/domain/subscription"
)

const (
	defaultQuanyibaoBaseURL = "https://www.quanyibao.com"
	maxNuxtResolveSteps     = 100_000
)

type quanyibaoProvider struct {
	rt providerRuntime
}

func newQuanyibaoProvider(rt providerRuntime) *quanyibaoProvider {
	return &quanyibaoProvider{rt: rt}
}

func (p *quanyibaoProvider) Key() string         { return "quanyibao" }
func (p *quanyibaoProvider) DisplayName() string { return "权益宝 (Quanyibao)" }
func (p *quanyibaoProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:        true,
		Ping:          true,
		Checkin:       true,
		Unlock:        true,
		RequiresTMDB:  true,
		SupportsLogin: true,
		Supports115:   true,
	}
}

func (p *quanyibaoProvider) resolveBase(cfg ProviderConfig) (*url.URL, error) {
	raw := firstNonEmpty(cfg.BaseURL, defaultQuanyibaoBaseURL)
	u, err := ValidateExternalURL(raw, p.rt.allowPrivate)
	if err != nil {
		return nil, err
	}
	if !p.rt.allowPrivate {
		defURL, _ := url.Parse(defaultQuanyibaoBaseURL)
		if !sameOriginURL(defURL, u) {
			return nil, fmt.Errorf("%w: 权益宝仅允许同源地址 %s", ErrInvalidArgument, defaultQuanyibaoBaseURL)
		}
	}
	return u, nil
}

func checkQuanyibaoRegion(body string) error {
	if strings.Contains(body, "当前地区暂未提供服务") {
		return ErrRegionBlocked
	}
	return nil
}

func (p *quanyibaoProvider) doRPC(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig, action string, data any, isMutating bool) (map[string]any, error) {
	rpcURL, err := resolveURL(base, "/api/request")
	if err != nil {
		return nil, err
	}
	if !sameOriginURL(base, rpcURL) {
		return nil, fmt.Errorf("%w: RPC 地址越权跨源", ErrSSRFBlocked)
	}
	payloadBytes, err := json.Marshal(map[string]any{
		"action": action,
		"data":   data,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcURL.String(), bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", base.Scheme+"://"+base.Host)
	req.Header.Set("Referer", base.String())
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})

	resp, err := client.Do(req)
	if err != nil {
		if isMutating {
			return nil, fmt.Errorf("%w: %s", ErrOutcomeUncertain, redactSecretsText(err.Error(), cfg.Cookie, cfg.Password))
		}
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	raw, truncated, err := readBodyCapped(resp.Body, quanyibaoMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		if isMutating {
			return nil, fmt.Errorf("%w: 读取响应中断", ErrOutcomeUncertain)
		}
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("权益宝响应体超过 2 MiB 安全上限")
	}
	body := string(raw)
	if err := checkQuanyibaoRegion(body); err != nil {
		return nil, err
	}
	if resp.StatusCode >= 500 {
		if isMutating {
			return nil, fmt.Errorf("%w: 权益宝服务端返回 HTTP %d，严禁自动重试", ErrOutcomeUncertain, resp.StatusCode)
		}
		return nil, fmt.Errorf("权益宝接口返回 HTTP %d", resp.StatusCode)
	}
	if err := rejectUnexpectedHTML(resp.StatusCode, resp.Header, body); err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("权益宝 RPC(%s) JSON 解析失败: %w", action, err)
	}
	if resp.StatusCode >= 400 {
		msg := firstNonEmpty(stringifyAny(out["message"]), stringifyAny(out["error"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		return out, fmt.Errorf("权益宝 RPC(%s) 失败: %s", action, msg)
	}
	return out, nil
}

func (p *quanyibaoProvider) ensureLogin(ctx context.Context, client *http.Client, base *url.URL, cfg ProviderConfig) error {
	if strings.TrimSpace(cfg.Cookie) != "" {
		return nil
	}
	if strings.TrimSpace(cfg.Username) == "" || strings.TrimSpace(cfg.Password) == "" {
		return fmt.Errorf("%w: 权益宝需要有效 Cookie 或账号密码", ErrAuthRequired)
	}
	res, err := p.doRPC(ctx, client, base, cfg, "auth.login", map[string]any{
		"provider": "PASSWORD",
		"username": strings.TrimSpace(cfg.Username),
		"password": cfg.Password,
	}, false)
	if err != nil {
		return err
	}
	if errMsg := stringifyAny(res["error"]); errMsg != "" {
		return fmt.Errorf("%w: 权益宝登录失败 (%s)", ErrAuthRequired, errMsg)
	}
	return nil
}

// DecodeNuxtData parses <script id="__NUXT_DATA__"> JSON reference-pool payloads in pure Go
// without any JavaScript engine. Nuxt 3 encodes objects/arrays as flat arrays where integer
// values inside objects/arrays reference indices in the root pool.
func DecodeNuxtData(htmlBody string) (any, error) {
	doc := parseHTML(htmlBody)
	if doc == nil {
		return nil, fmt.Errorf("无法解析 HTML 文档")
	}
	script := findFirstNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && strings.EqualFold(n.Data, "script") && getAttr(n, "id") == "__NUXT_DATA__"
	})
	if script == nil {
		return nil, fmt.Errorf("未找到 <script id=\"__NUXT_DATA__\"> 节点")
	}
	raw := strings.TrimSpace(nodeText(script))
	if raw == "" {
		return nil, fmt.Errorf("__NUXT_DATA__ 内容为空")
	}
	return DecodeNuxtPayloadJSON([]byte(raw))
}

// DecodeNuxtPayloadJSON decodes a Nuxt 3 JSON reference-pool array into plain Go values.
// Uses memoization plus a strict shared resolution & logical-expansion budget (maxNuxtResolveSteps)
// so pathological exponential DAG payloads (e.g. [[1,1],[2,2],...,[30,30],"x"]) abort cleanly without OOM/hang.
func DecodeNuxtPayloadJSON(raw []byte) (any, error) {
	var pool []any
	if err := json.Unmarshal(raw, &pool); err != nil {
		return nil, fmt.Errorf("__NUXT_DATA__ JSON 解析失败: %w", err)
	}
	if len(pool) == 0 {
		return nil, fmt.Errorf("__NUXT_DATA__ 引用池为空")
	}
	const maxDepth = 32
	type memoEntry struct {
		val  any
		size int
	}
	visiting := map[int]bool{}
	memo := make(map[int]memoEntry, len(pool))
	steps := 0
	var budgetErr error

	var resolve func(idx int, depth int) (any, int)
	resolve = func(idx int, depth int) (any, int) {
		if budgetErr != nil {
			return nil, 0
		}
		steps++
		if steps > maxNuxtResolveSteps {
			budgetErr = fmt.Errorf("__NUXT_DATA__ 引用展开步数超过安全上限 (%d)", maxNuxtResolveSteps)
			return nil, 0
		}
		if idx < 0 || idx >= len(pool) || depth > maxDepth {
			return nil, 1
		}
		if visiting[idx] {
			return nil, 1
		}
		if cached, ok := memo[idx]; ok {
			return cached.val, cached.size
		}

		visiting[idx] = true
		defer delete(visiting, idx)

		entry := pool[idx]
		var (
			val      any
			treeSize = 1
		)
		switch v := entry.(type) {
		case []any:
			// Special Nuxt tagged wrappers like ["ShallowReactive", 1], ["Reactive", 2], ["Ref", 3], ["Set", 4]
			if len(v) == 2 {
				if tag, ok := v[0].(string); ok {
					switch tag {
					case "ShallowReactive", "Reactive", "Ref", "ShallowRef", "Set":
						if refIdx, ok := asPoolIndex(v[1], len(pool)); ok {
							val, treeSize = resolve(refIdx, depth+1)
							if budgetErr == nil {
								memo[idx] = memoEntry{val: val, size: treeSize}
							}
							return val, treeSize
						}
					case "Null", "Undefined":
						memo[idx] = memoEntry{val: nil, size: 1}
						return nil, 1
					}
				}
			}
			out := make([]any, len(v))
			for i, item := range v {
				if refIdx, ok := asPoolIndex(item, len(pool)); ok {
					childVal, childSize := resolve(refIdx, depth+1)
					if budgetErr != nil {
						return nil, 0
					}
					out[i] = childVal
					treeSize += childSize
				} else {
					out[i] = item
					treeSize++
				}
				if treeSize > maxNuxtResolveSteps {
					budgetErr = fmt.Errorf("__NUXT_DATA__ 展开规模超过安全上限 (%d)", maxNuxtResolveSteps)
					return nil, 0
				}
			}
			val = out
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, item := range v {
				if refIdx, ok := asPoolIndex(item, len(pool)); ok {
					childVal, childSize := resolve(refIdx, depth+1)
					if budgetErr != nil {
						return nil, 0
					}
					out[k] = childVal
					treeSize += childSize
				} else {
					out[k] = item
					treeSize++
				}
				if treeSize > maxNuxtResolveSteps {
					budgetErr = fmt.Errorf("__NUXT_DATA__ 展开规模超过安全上限 (%d)", maxNuxtResolveSteps)
					return nil, 0
				}
			}
			val = out
		default:
			val = v
		}
		if budgetErr == nil {
			memo[idx] = memoEntry{val: val, size: treeSize}
		}
		return val, treeSize
	}
	res, _ := resolve(0, 0)
	if budgetErr != nil {
		return nil, budgetErr
	}
	return res, nil
}

func asPoolIndex(v any, poolLen int) (int, bool) {
	f, ok := v.(float64)
	if !ok {
		return 0, false
	}
	idx := int(f)
	if float64(idx) != f || idx < 0 || idx >= poolLen {
		return 0, false
	}
	return idx, true
}

func extractPageDataArgsFromNuxt(decoded any) map[string]any {
	var found map[string]any
	steps := 0
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		steps++
		if found != nil || depth > 24 || v == nil || steps > maxNuxtResolveSteps {
			return
		}
		switch t := v.(type) {
		case map[string]any:
			if _, hasPath := t["path"]; hasPath {
				if _, hasRV := t["renderVersion"]; hasRV {
					found = map[string]any{
						"path":                 t["path"],
						"renderVersion":        t["renderVersion"],
						"args":                 t["args"],
						"reloadIds":            t["reloadIds"],
						"authContentModuleIds": t["authContentModuleIds"],
					}
					return
				}
			}
			for _, child := range t {
				walk(child, depth+1)
			}
		case []any:
			for _, child := range t {
				walk(child, depth+1)
			}
		}
	}
	walk(decoded, 0)
	return found
}

func (p *quanyibaoProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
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
	res, err := p.doRPC(ctx, client, base, cfg, "auth.viewer", map[string]any{"editStatus": 0}, false)
	if err != nil {
		return &PingResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	viewer := nestedMap(res, "data", "viewer")
	if viewer == nil {
		viewer = nestedMap(res, "viewer")
	}
	dbID := stringifyAny(viewer["databaseId"])
	if dbID == "" || dbID == "0" {
		err := fmt.Errorf("%w: 权益宝未登录或 Cookie 已过期", ErrAuthRequired)
		return &PingResult{Provider: p.Key(), OK: false, Status: "auth_required", LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}, err
	}
	username := firstNonEmpty(stringifyAny(viewer["name"]), stringifyAny(viewer["username"]), "ID:"+dbID)
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		Username:  username,
		LatencyMS: time.Since(start).Milliseconds(),
		Message:   "权益宝登录态校验成功",
		Details:   map[string]any{"database_id": dbID},
	}, nil
}

func (p *quanyibaoProvider) Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error) {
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

	// 1. Check current status via checkin.getData
	stateRes, err := p.doRPC(ctx, client, base, cfg, "checkin.getData", map[string]any{}, false)
	if err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}
	stats := nestedMap(stateRes, "data", "first", "guaqi", "checkinData", "myStats")
	if stats == nil {
		stats = nestedMap(stateRes, "first", "guaqi", "checkinData", "myStats")
	}
	hasChecked, _ := stats["hasCheckedInToday"].(bool)
	contDays := toIntAny(stats["consecutiveDays"])
	totalDays := toIntAny(stats["totalDays"])
	points := toIntAny(stats["points"])
	if hasChecked {
		return &CheckinResult{
			Provider:       p.Key(),
			OK:             true,
			AlreadyChecked: true,
			Status:         "already_checked",
			ContinuousDays: contDays,
			TotalDays:      totalDays,
			Points:         points,
			Message:        "权益宝今日已签到",
		}, nil
	}

	// 2. Fetch /account/checkin and decode #__NUXT_DATA__ JSON reference pool
	checkinURL, _ := resolveURL(base, "/account/checkin")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checkinURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(req, cfg.Cookie, []*url.URL{base})
	resp, err := client.Do(req)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	raw, truncated, err := readBodyCapped(resp.Body, quanyibaoMaxBodyBytes)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("权益宝签到页面超过 2 MiB 安全上限")
	}
	body := string(raw)
	if err := checkQuanyibaoRegion(body); err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "region_blocked", Message: err.Error()}, err
	}
	if err := detectAntiBot(resp.StatusCode, resp.Header, body, checkinURL.String()); err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "blocked", Message: err.Error()}, err
	}

	decoded, err := DecodeNuxtData(body)
	if err != nil {
		return &CheckinResult{Provider: p.Key(), OK: false, Status: "error", Message: err.Error()}, err
	}
	pageArgs := extractPageDataArgsFromNuxt(decoded)
	if pageArgs == nil {
		pageArgs = map[string]any{"path": "/account/checkin"}
	}

	// 3. Submit auth.pageData RPC (mutating -> uncertain on timeout/5xx, never retry!)
	_, err = p.doRPC(ctx, client, base, cfg, "auth.pageData", pageArgs, true)
	if err != nil {
		if errors.Is(err, ErrOutcomeUncertain) {
			return &CheckinResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: err.Error()}, err
		}
		return &CheckinResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}
	return &CheckinResult{
		Provider:       p.Key(),
		OK:             true,
		Status:         "ok",
		ContinuousDays: contDays + 1,
		TotalDays:      totalDays + 1,
		Points:         points,
		Message:        "权益宝签到已提交",
	}, nil
}

func (p *quanyibaoProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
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

	// 1. GET /api/film/catalog and match identityKey == "tmdb:<media_type>:<tmdb_id>"
	catURL, _ := resolveURL(base, "/api/film/catalog")
	catReq, err := http.NewRequestWithContext(ctx, http.MethodGet, catURL.String(), nil)
	if err != nil {
		return nil, err
	}
	catReq.Header.Set("Accept", "application/json")
	catReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(catReq, cfg.Cookie, []*url.URL{base})

	catResp, err := client.Do(catReq)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	catRaw, truncated, err := readBodyCapped(catResp.Body, quanyibaoMaxBodyBytes)
	catResp.Body.Close()
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("权益宝目录响应超过 2 MiB 安全上限")
	}
	catBody := string(catRaw)
	if err := checkQuanyibaoRegion(catBody); err != nil {
		return nil, err
	}
	if err := rejectUnexpectedHTML(catResp.StatusCode, catResp.Header, catBody); err != nil {
		return nil, err
	}

	postID := matchQuanyibaoCatalogPostID(catRaw, q)
	if postID == "" {
		msg := "权益宝目录未找到匹配影片"
		if q.TMDBID <= 0 {
			msg = "权益宝按 TMDB ID 索引，请绑定含 TMDB ID 的订阅或输入 TMDB ID 后再查"
		}
		return &SearchResult{Provider: p.Key(), Candidates: []Candidate{}, Message: msg}, nil
	}

	// 2. GET /api/film/title/<postId>?language=zh-CN
	titleURL, _ := resolveURL(base, fmt.Sprintf("/api/film/title/%s?language=zh-CN", url.PathEscape(postID)))
	tReq, err := http.NewRequestWithContext(ctx, http.MethodGet, titleURL.String(), nil)
	if err != nil {
		return nil, err
	}
	tReq.Header.Set("Accept", "application/json")
	tReq.Header.Set("User-Agent", effectiveUserAgent(cfg))
	applyScopedCookie(tReq, cfg.Cookie, []*url.URL{base})

	tResp, err := client.Do(tReq)
	if err != nil {
		return nil, redactError(err, cfg.Cookie, cfg.Password)
	}
	tRaw, truncated, err := readBodyCapped(tResp.Body, quanyibaoMaxBodyBytes)
	tResp.Body.Close()
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("权益宝影片详情响应超过 2 MiB 安全上限")
	}
	if err := checkQuanyibaoRegion(string(tRaw)); err != nil {
		return nil, err
	}
	if err := rejectUnexpectedHTML(tResp.StatusCode, tResp.Header, string(tRaw)); err != nil {
		return nil, err
	}

	var parsed map[string]any
	if err := json.Unmarshal(tRaw, &parsed); err != nil {
		return nil, fmt.Errorf("权益宝影片详情 JSON 解析失败: %w", err)
	}
	candidates := parseQuanyibaoTitleResources(parsed, postID, p.Key())
	return &SearchResult{Provider: p.Key(), Candidates: candidates}, nil
}

func matchQuanyibaoCatalogPostID(raw []byte, q SearchQuery) string {
	var items []map[string]any
	var envelope map[string]any
	if json.Unmarshal(raw, &items) != nil {
		if json.Unmarshal(raw, &envelope) == nil {
			for _, k := range []string{"items", "list", "catalog", "data"} {
				if arr, ok := envelope[k].([]any); ok {
					for _, el := range arr {
						if m, ok := el.(map[string]any); ok {
							items = append(items, m)
						}
					}
					break
				}
				if sub, ok := envelope[k].(map[string]any); ok {
					for _, sk := range []string{"items", "list", "catalog"} {
						if arr, ok := sub[sk].([]any); ok {
							for _, el := range arr {
								if m, ok := el.(map[string]any); ok {
									items = append(items, m)
								}
							}
							break
						}
					}
				}
			}
		}
	}
	mt := strings.ToLower(strings.TrimSpace(q.MediaType))
	if mt == "" {
		mt = "movie"
	}
	wantKey := ""
	if q.TMDBID > 0 {
		wantKey = fmt.Sprintf("tmdb:%s:%d", mt, q.TMDBID)
	}
	kwLower := strings.ToLower(strings.TrimSpace(q.Keyword))

	for _, it := range items {
		pid := firstNonEmpty(stringifyAny(it["postId"]), stringifyAny(it["databaseId"]), stringifyAny(it["id"]))
		if pid == "" {
			continue
		}
		if wantKey != "" {
			idKey := strings.ToLower(stringifyAny(it["identityKey"]))
			if idKey == wantKey {
				return pid
			}
			tID := toIntAny(it["tmdbId"])
			itemMT := strings.ToLower(stringifyAny(it["mediaType"]))
			if int64(tID) == q.TMDBID && (itemMT == "" || itemMT == mt) {
				return pid
			}
		}
	}
	if kwLower != "" && q.TMDBID <= 0 {
		for _, it := range items {
			pid := firstNonEmpty(stringifyAny(it["postId"]), stringifyAny(it["databaseId"]), stringifyAny(it["id"]))
			title := strings.ToLower(firstNonEmpty(stringifyAny(it["title"]), stringifyAny(it["name"])))
			if pid != "" && title != "" && (title == kwLower || strings.Contains(title, kwLower)) {
				return pid
			}
		}
	}
	return ""
}

func parseQuanyibaoTitleResources(parsed map[string]any, postID, providerKey string) []Candidate {
	data := nestedMap(parsed, "data")
	if data == nil {
		data = parsed
	}
	dailyFreeRemaining := toIntAny(nestedMap(data, "filmDailyFreeUnlockQuota")["remaining"])
	resourceVersion := stringifyAny(data["resourceVersion"])

	var rawResources []map[string]any
	if list, ok := nestedMap(data, "gqMetas")["list"].([]any); ok {
		for _, el := range list {
			if m, ok := el.(map[string]any); ok {
				rawResources = append(rawResources, m)
			}
		}
	}
	if manifest, ok := data["filmResourceManifest"].([]any); ok {
		for _, el := range manifest {
			if m, ok := el.(map[string]any); ok {
				rawResources = append(rawResources, m)
			}
		}
	}
	if manifestMap, ok := data["filmResourceManifest"].(map[string]any); ok {
		if items, ok := manifestMap["resources"].([]any); ok {
			for _, el := range items {
				if m, ok := el.(map[string]any); ok {
					rawResources = append(rawResources, m)
				}
			}
		}
		if v := stringifyAny(manifestMap["version"]); v != "" {
			resourceVersion = v
		}
	}

	var out []Candidate
	for rIdx, res := range rawResources {
		status := strings.ToLower(firstNonEmpty(stringifyAny(res["filmResourceStatus"]), stringifyAny(res["status"]), "published"))
		if status != "published" {
			continue
		}
		title := firstNonEmpty(stringifyAny(res["title"]), stringifyAny(res["name"]), fmt.Sprintf("权益宝资源 #%d", rIdx+1))
		sizeText := stringifyAny(res["size"])
		cost := toIntAny(res["cost"])
		roleIndex := 0
		if rb, ok := res["roleBest"].(map[string]any); ok {
			if c := toIntAny(rb["cost"]); c > 0 || cost == 0 {
				cost = c
			}
			roleIndex = toIntAny(rb["roleIndex"])
		} else if roles, ok := res["roles"].([]any); ok && len(roles) > 0 {
			if r0, ok := roles[0].(map[string]any); ok {
				if c := toIntAny(r0["cost"]); c > 0 && cost == 0 {
					cost = c
				}
				roleIndex = toIntAny(r0["roleIndex"])
			}
		}
		unlocked, _ := res["unlocked"].(bool)
		if paid, ok := res["isPurchased"].(bool); ok && paid {
			unlocked = true
		}

		urls, _ := res["urls"].([]any)
		if len(urls) == 0 {
			out = append(out, Candidate{
				ID:           fmt.Sprintf("qyb-%s-%d", postID, rIdx),
				Provider:     providerKey,
				Title:        title,
				LinkType:     "locked",
				SizeText:     sizeText,
				SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
				Locked:       !unlocked,
				CreditCost:   cost,
				Transferable: false,
				UnlockMeta: map[string]any{
					"post_id":              postID,
					"resource_index":       rIdx,
					"url_index":            0,
					"role_index":           roleIndex,
					"cost":                 cost,
					"daily_free_remaining": dailyFreeRemaining,
					"resource_version":     resourceVersion,
					"already_unlocked":     unlocked,
				},
			})
			continue
		}
		for uIdx, rawU := range urls {
			var linkURL, code string
			switch uVal := rawU.(type) {
			case string:
				linkURL = strings.TrimSpace(uVal)
			case map[string]any:
				linkURL = firstNonEmpty(stringifyAny(uVal["url"]), stringifyAny(uVal["link"]))
				code = firstNonEmpty(stringifyAny(uVal["code"]), stringifyAny(uVal["password"]))
			}
			if linkURL != "" && (unlocked || cost == 0) {
				fullURL := attachPasswordQuery(linkURL, code)
				lt, tr := classifyLinkType(fullURL)
				cand := Candidate{
					ID:           fmt.Sprintf("qyb-%s-%d-%d", postID, rIdx, uIdx),
					Provider:     providerKey,
					Title:        title,
					LinkType:     lt,
					URL:          fullURL,
					SizeText:     sizeText,
					SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
					Locked:       false,
					Transferable: tr,
				}
				switch lt {
				case "115":
					cand.ShareURL = fullURL
					cand.Passcode = code
				case "magnet":
					cand.Magnet = fullURL
				case "ed2k":
					cand.ED2K = fullURL
				}
				out = append(out, cand)
			} else {
				out = append(out, Candidate{
					ID:           fmt.Sprintf("qyb-%s-%d-%d", postID, rIdx, uIdx),
					Provider:     providerKey,
					Title:        title,
					LinkType:     "locked",
					SizeText:     sizeText,
					SizeGB:       subscription.ParseSizeToGB(firstNonEmpty(sizeText, title)),
					Locked:       true,
					CreditCost:   cost,
					Transferable: false,
					UnlockMeta: map[string]any{
						"post_id":              postID,
						"resource_index":       rIdx,
						"url_index":            uIdx,
						"role_index":           roleIndex,
						"cost":                 cost,
						"daily_free_remaining": dailyFreeRemaining,
						"resource_version":     resourceVersion,
						"already_unlocked":     unlocked,
					},
				})
			}
		}
	}
	return out
}

func (p *quanyibaoProvider) Unlock(ctx context.Context, cfg ProviderConfig, req UnlockRequest) (*UnlockResult, error) {
	postID := strings.TrimSpace(req.PostID)
	resIdx := req.ResourceIndex
	urlIdx := req.URLIndex
	roleIdx := req.RoleIndex
	expectedCost := req.ExpectedCost
	alreadyUnlocked := false
	if req.Meta != nil {
		if postID == "" {
			postID = stringifyAny(req.Meta["post_id"])
		}
		if resIdx == 0 {
			resIdx = toIntAny(req.Meta["resource_index"])
		}
		if urlIdx == 0 {
			urlIdx = toIntAny(req.Meta["url_index"])
		}
		if roleIdx == 0 {
			roleIdx = toIntAny(req.Meta["role_index"])
		}
		if expectedCost <= 0 {
			expectedCost = toIntAny(req.Meta["cost"])
			if expectedCost <= 0 {
				expectedCost = toIntAny(req.Meta["points"])
			}
		}
		if v, ok := req.Meta["already_unlocked"].(bool); ok {
			alreadyUnlocked = v
		}
	}
	if postID == "" {
		return nil, fmt.Errorf("%w: 权益宝解锁缺少 post_id", ErrInvalidArgument)
	}

	maxCredit := effectiveMaxCredit(cfg, req)
	if !alreadyUnlocked && !req.UseDailyFree && expectedCost > 0 && expectedCost > maxCredit {
		return &UnlockResult{
			Provider: p.Key(),
			OK:       false,
			Status:   "credit_exceeded",
			Cost:     expectedCost,
			Message:  fmt.Sprintf("%s（消耗 %d > max_credit %d）", ErrCreditLimitExceeded.Error(), expectedCost, maxCredit),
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

	// Paid unlock: mutates.pay (strict max_credit guard + NO auto-replay on timeout/5xx!)
	if !alreadyUnlocked && (expectedCost > 0 || req.UseDailyFree) {
		argsJSON, _ := json.Marshal(map[string]any{
			"index":               resIdx,
			"roleIndex":           roleIdx,
			"filmDailyFreeUnlock": req.UseDailyFree,
		})
		payRes, err := p.doRPC(ctx, client, base, cfg, "mutates.pay", map[string]any{
			"postId":  postID,
			"type":    "resource",
			"payment": "film_credit",
			"args":    string(argsJSON),
		}, true)
		if err != nil {
			if errors.Is(err, ErrOutcomeUncertain) {
				return &UnlockResult{
					Provider:       p.Key(),
					OK:             false,
					OutcomeUnknown: true,
					Status:         "uncertain",
					Cost:           expectedCost,
					Message:        err.Error(),
				}, err
			}
			return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
		}
		if errMsg := stringifyAny(payRes["error"]); errMsg != "" {
			return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Message: errMsg}, fmt.Errorf("权益宝支付解锁失败: %s", errMsg)
		}
	}

	// Claim link via mutates.resourceDownload
	dlRes, err := p.doRPC(ctx, client, base, cfg, "mutates.resourceDownload", map[string]any{
		"postId":        postID,
		"resourceIndex": resIdx,
		"urlIndex":      urlIdx,
	}, true)
	if err != nil {
		if errors.Is(err, ErrOutcomeUncertain) {
			return &UnlockResult{Provider: p.Key(), OK: false, OutcomeUnknown: true, Status: "uncertain", Message: err.Error()}, err
		}
		return &UnlockResult{Provider: p.Key(), OK: false, Status: statusFromErr(err), Message: err.Error()}, err
	}

	dl := nestedMap(dlRes, "data", "gqResourceDownload")
	if dl == nil {
		dl = nestedMap(dlRes, "gqResourceDownload")
	}
	rawLink := firstNonEmpty(stringifyAny(dl["url"]), stringifyAny(dlRes["url"]))
	code := firstNonEmpty(stringifyAny(dl["code"]), stringifyAny(dlRes["code"]))
	if rawLink == "" {
		return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Message: "权益宝未返回有效资源链接"}, fmt.Errorf("权益宝未返回有效资源链接")
	}
	fullURL := attachPasswordQuery(rawLink, code)
	return &UnlockResult{
		Provider: p.Key(),
		OK:       true,
		Status:   "ok",
		URL:      fullURL,
		ShareURL: fullURL,
		Passcode: code,
		Cost:     expectedCost,
		Message:  "权益宝资源已获取",
	}, nil
}

func nestedMap(root map[string]any, keys ...string) map[string]any {
	cur := root
	for _, k := range keys {
		if cur == nil {
			return nil
		}
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

func toIntAny(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

func effectiveMaxCredit(cfg ProviderConfig, req UnlockRequest) int {
	if cfg.MaxCredit <= 0 {
		return 0
	}
	if req.MaxCredit > 0 && req.MaxCredit < cfg.MaxCredit {
		return req.MaxCredit
	}
	return cfg.MaxCredit
}
