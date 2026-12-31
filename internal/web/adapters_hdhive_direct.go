package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
)

const directHDHiveSnapshotTTL = time.Minute

type directHDHiveConfig struct {
	baseURL     string
	relayURL    string
	relayToken  string
	apiKey      string
	accessToken string
}

// DirectHDHiveAdapter owns no credentials. It resolves the plugin's encrypted
// settings when called and keeps a short-lived read-only account snapshot.
type DirectHDHiveAdapter struct {
	resolver       plugins.HDHiveQueryResolver
	settings       func(context.Context) (string, string, string)
	relayProvider  func(context.Context) (string, string)
	proxyProvider  func(context.Context) string
	tokenRefresher func(context.Context) (string, error)
	httpClient     *http.Client

	mu          sync.Mutex
	proxyURL    string
	proxyClient *http.Client
	refreshMu   sync.Mutex
	cacheConfig directHDHiveConfig
	snapshot    map[string]any
	expires     time.Time
	revision    uint64
}

func NewDirectHDHiveAdapter(settings func(context.Context) (string, string, string), resolver plugins.HDHiveQueryResolver) *DirectHDHiveAdapter {
	return &DirectHDHiveAdapter{
		resolver: resolver,
		settings: settings,
		httpClient: &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// SetRelayProvider supplies an optional self-hosted RE0 relay gateway URL & token.
func (a *DirectHDHiveAdapter) SetRelayProvider(fn func(context.Context) (string, string)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.relayProvider = fn
	a.mu.Unlock()
}

// SetProxyProvider supplies an optional runtime HTTP/HTTPS/SOCKS5 proxy URL.
func (a *DirectHDHiveAdapter) SetProxyProvider(fn func(context.Context) string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.proxyProvider = fn
	a.mu.Unlock()
}

// SetTokenRefresher supplies an optional OAuth refresh handler invoked once on HTTP 401.
func (a *DirectHDHiveAdapter) SetTokenRefresher(fn func(context.Context) (string, error)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.tokenRefresher = fn
	a.mu.Unlock()
}

func (a *DirectHDHiveAdapter) clientForRequest(ctx context.Context) (*http.Client, error) {
	a.mu.Lock()
	provider := a.proxyProvider
	a.mu.Unlock()
	if provider == nil {
		return a.httpClient, nil
	}
	rawProxy := strings.TrimSpace(provider(ctx))
	if rawProxy == "" {
		return a.httpClient, nil
	}
	a.mu.Lock()
	if a.proxyClient != nil && a.proxyURL == rawProxy {
		c := a.proxyClient
		a.mu.Unlock()
		return c, nil
	}
	a.mu.Unlock()

	c, err := plugins.BuildProxyHTTPClient(rawProxy, 15*time.Second)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.proxyURL = rawProxy
	a.proxyClient = c
	a.mu.Unlock()
	return c, nil
}

func (a *DirectHDHiveAdapter) ResolveQuery(ctx context.Context, query string) ([]plugins.HDHiveSearchCandidate, error) {
	if a == nil || a.resolver == nil {
		return nil, fmt.Errorf("%w: 影巢关键词搜索需要 TMDB 查询解析器", plugins.ErrDependencyNotConfigured)
	}
	return a.resolver.ResolveQuery(ctx, query)
}

func (a *DirectHDHiveAdapter) load(ctx context.Context) directHDHiveConfig {
	if a == nil || a.settings == nil {
		return directHDHiveConfig{}
	}
	baseURL, key, token := a.settings(ctx)
	baseURL = strings.TrimRight(baseURL, "/")
	if baseURL == "" {
		baseURL = "https://re0.me"
	}
	var relayURL, relayToken string
	a.mu.Lock()
	relayProvider := a.relayProvider
	a.mu.Unlock()
	if relayProvider != nil {
		relayURL, relayToken = relayProvider(ctx)
		relayURL = strings.TrimRight(strings.TrimSpace(relayURL), "/")
		relayToken = strings.TrimSpace(relayToken)
	}
	return directHDHiveConfig{
		baseURL:     baseURL,
		relayURL:    relayURL,
		relayToken:  relayToken,
		apiKey:      key,
		accessToken: token,
	}
}

func (c directHDHiveConfig) configured() bool {
	if c.accessToken == "" {
		return false
	}
	if c.relayURL != "" {
		u, err := url.Parse(c.relayURL)
		return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
			u.User == nil && u.RawQuery == "" && u.Fragment == ""
	}
	u, err := url.Parse(c.baseURL)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && u.Fragment == "" && c.apiKey != ""
}

func (a *DirectHDHiveAdapter) Configured() bool {
	return a.load(context.Background()).configured()
}

func (a *DirectHDHiveAdapter) request(ctx context.Context, cfg directHDHiveConfig, method, operation string, body map[string]any) (map[string]any, error) {
	return a.requestAttempt(ctx, cfg, method, operation, body, true)
}

func (a *DirectHDHiveAdapter) requestAttempt(ctx context.Context, cfg directHDHiveConfig, method, operation string, body map[string]any, allowRefresh bool) (map[string]any, error) {
	if !cfg.configured() {
		return nil, fmt.Errorf("%w: 请在影巢设置中配置 RE0 中转网关并完成 OAuth 授权，或填写 HTTPS 地址、Open API 应用 Secret 和用户 Access Token", plugins.ErrDependencyNotConfigured)
	}
	client, err := a.clientForRequest(ctx)
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	targetURL := cfg.baseURL + "/api/open" + operation
	if cfg.relayURL != "" {
		targetURL = cfg.relayURL + "/re0/api" + operation
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, reader)
	if err != nil {
		return nil, errors.New("影巢请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if cfg.relayURL != "" {
		if cfg.relayToken != "" {
			req.Header.Set("X-Relay-Token", cfg.relayToken)
		}
	} else {
		req.Header.Set("X-API-Key", cfg.apiKey)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.accessToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("影巢请求未获确认")
	}
	defer resp.Body.Close()
	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var out map[string]any
	decodeErr := readErr
	if decodeErr == nil {
		decodeErr = json.Unmarshal(rawBody, &out)
	}
	insufficient := resp.StatusCode == http.StatusPaymentRequired ||
		(decodeErr == nil && resources.IsInsufficientPointsValue(out)) ||
		(decodeErr != nil && resources.IsInsufficientPointsText(string(rawBody)))
	if resp.StatusCode == http.StatusPaymentRequired {
		return nil, resources.ErrHDHiveInsufficientPoints
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		if allowRefresh {
			if freshToken, ok := a.tryRefreshToken(ctx, cfg.accessToken); ok {
				cfg.accessToken = freshToken
				return a.requestAttempt(ctx, cfg, method, operation, body, false)
			}
		}
		return nil, errors.New("影巢凭据已失效或缺少该操作的 Open API 权限")
	case http.StatusForbidden:
		if insufficient {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		return nil, errors.New("影巢凭据已失效或缺少该操作的 Open API 权限")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if insufficient {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		return nil, fmt.Errorf("影巢 Open API 返回 HTTP %d", resp.StatusCode)
	}
	if decodeErr != nil {
		return nil, errors.New("影巢 Open API 返回了无效数据")
	}
	if out["success"] != true {
		if resources.IsInsufficientPointsValue(out) {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		return nil, errors.New("影巢 Open API 未确认操作成功")
	}
	return out, nil
}

func (a *DirectHDHiveAdapter) tryRefreshToken(ctx context.Context, failedToken string) (string, bool) {
	a.mu.Lock()
	refresher := a.tokenRefresher
	a.mu.Unlock()
	if refresher == nil {
		return "", false
	}
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	// Another goroutine may already have refreshed the token while we waited.
	if latest := a.load(ctx); latest.accessToken != "" && latest.accessToken != failedToken {
		return latest.accessToken, true
	}
	fresh, err := refresher(ctx)
	if err != nil || strings.TrimSpace(fresh) == "" {
		return "", false
	}
	a.invalidateAccount()
	return strings.TrimSpace(fresh), true
}

func (a *DirectHDHiveAdapter) AccountInfo(ctx context.Context) (map[string]any, error) {
	return a.accountInfo(ctx, false)
}

func (a *DirectHDHiveAdapter) RefreshAccountInfo(ctx context.Context) (map[string]any, error) {
	return a.accountInfo(ctx, true)
}

func (a *DirectHDHiveAdapter) accountInfo(ctx context.Context, refresh bool) (map[string]any, error) {
	cfg := a.load(ctx)
	a.mu.Lock()
	if !refresh && cfg == a.cacheConfig && time.Now().Before(a.expires) {
		info := maps.Clone(a.snapshot)
		a.mu.Unlock()
		return info, nil
	}
	if refresh || cfg != a.cacheConfig {
		a.revision++
		a.expires = time.Time{}
		a.snapshot = nil
		a.cacheConfig = cfg
	}
	revision := a.revision
	a.mu.Unlock()

	out, err := a.request(ctx, cfg, http.MethodGet, "/me", nil)
	if err != nil {
		return nil, err
	}
	data, _ := out["data"].(map[string]any)
	info, err := directHDHiveAccount(data)
	if err != nil {
		return nil, err
	}
	if info["weekly_free_quota_remaining"] == nil && (info["is_vip"] == true || info["is_forever_vip"] == true) {
		if result, err := a.request(ctx, cfg, http.MethodGet, "/vip/weekly-free-quota", nil); err == nil {
			quota, _ := result["data"].(map[string]any)
			for key, alias := range map[string]string{"limit": "weekly_free_quota", "remaining": "weekly_free_quota_remaining", "unlimited": "weekly_free_quota_unlimited"} {
				if info[alias] == nil {
					copyHDHiveScalar(info, alias, quota, key)
				}
			}
		}
	}
	fetched := time.Now()
	info["fetched_at"] = fetched.UTC().Format(time.RFC3339)
	a.mu.Lock()
	if revision == a.revision {
		a.snapshot = maps.Clone(info)
		a.expires = fetched.Add(directHDHiveSnapshotTTL)
	}
	a.mu.Unlock()
	return info, nil
}

func directHDHiveAccount(data map[string]any) (map[string]any, error) {
	if directFirstString(data, "id") == "" {
		return nil, errors.New("影巢 Open API 未返回有效账号")
	}
	info := map[string]any{"authorized": !directFirstBool(data, "is_blocked")}
	for _, key := range []string{"nickname", "username", "level", "points", "signin_days_total", "share_num",
		"is_vip", "is_forever_vip", "is_blocked", "checked_in_today", "vip_expiration_date",
		"weekly_free_quota", "weekly_free_quota_remaining", "weekly_free_quota_unlimited"} {
		copyHDHiveScalar(info, key, data, key)
	}
	meta, _ := data["user_meta"].(map[string]any)
	for _, key := range []string{"points", "signin_days_total", "share_num", "checked_in_today"} {
		copyHDHiveScalar(info, key, meta, key)
	}
	return info, nil
}

func directFirstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		switch v := m[key].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		case float64:
			return strconv.FormatInt(int64(v), 10)
		case int:
			return strconv.Itoa(v)
		case json.Number:
			return v.String()
		}
	}
	return ""
}

func directFirstInt(m map[string]any, keys ...string) int {
	for _, key := range keys {
		switch v := m[key].(type) {
		case float64:
			return int(v)
		case int:
			return v
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return int(n)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return 0
}

func directFirstBool(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		switch v := m[key].(type) {
		case bool:
			return v
		case float64:
			return v != 0
		case int:
			return v != 0
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "1", "true", "yes", "on":
				return true
			}
		}
	}
	return false
}

func copyHDHiveScalar(dst map[string]any, key string, src map[string]any, field string) {
	switch v := src[field].(type) {
	case string, bool, float64, json.Number, int:
		dst[key] = v
	}
}

func (a *DirectHDHiveAdapter) invalidateAccount() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revision++
	a.expires = time.Time{}
	a.snapshot = nil
}

func (a *DirectHDHiveAdapter) Search(ctx context.Context, req plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	if id, err := strconv.ParseUint(req.TMDBID, 10, 64); err != nil || id == 0 {
		return nil, fmt.Errorf("%w: 影巢搜索需要有效的 TMDB ID", plugins.ErrInvalidArgument)
	}
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mediaType != "tv" {
		mediaType = "movie"
	}
	out, err := a.request(ctx, a.load(ctx), http.MethodGet, "/resources/"+mediaType+"/"+req.TMDBID, nil)
	if err != nil {
		return nil, err
	}
	return hdhiveItemsFromDirectAPI(out, mediaType, req.TMDBID), nil
}

func hdhiveItemsFromDirectAPI(resp map[string]any, mediaType, tmdbID string) []plugins.HDHiveSearchItem {
	var data []any
	switch v := resp["data"].(type) {
	case []any:
		data = v
	case map[string]any:
		if list, ok := v["list"].([]any); ok {
			data = list
		}
	}
	items := make([]plugins.HDHiveSearchItem, 0, len(data))
	for _, entry := range data {
		raw, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		item := plugins.HDHiveSearchItem{
			Slug:        hdhiveStr(raw, "slug"),
			ResourceID:  hdhiveStr(raw, "resource_id", "id"),
			Title:       hdhiveStr(raw, "title"),
			MediaType:   mediaType,
			TMDBID:      tmdbID,
			Size:        hdhiveStr(raw, "share_size", "size"),
			PointsCost:  hdhiveInt(raw, "unlock_points"),
			Unlocked:    hdhiveBool(raw, "is_unlocked"),
			SourceGroup: hdhiveStr(raw, "source_group", "remark"),
			Raw:         raw,
		}
		if mt := hdhiveStr(raw, "media_type", "type"); mt != "" {
			item.MediaType = mt
		}
		items = append(items, item)
	}
	return items
}

func hdhiveStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func hdhiveInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case int:
			return v
		case int64:
			return int(v)
		case float64:
			if v > 0 && v < 1 {
				return 1
			}
			return int(v)
		}
	}
	return 0
}

func hdhiveBool(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k].(bool); ok {
			return v
		}
	}
	return false
}

func (a *DirectHDHiveAdapter) Checkin(ctx context.Context, _ string, mode string) (*plugins.HDHiveCheckinOutcome, error) {
	out, err := a.request(ctx, a.load(ctx), http.MethodPost, "/checkin", map[string]any{"is_gambler": strings.EqualFold(mode, "gambler")})
	a.invalidateAccount()
	if err != nil {
		return nil, err
	}
	data, _ := out["data"].(map[string]any)
	if data["checked_in"] != true && data["already_checked_in"] != true {
		return nil, errors.New("影巢未确认签到结果")
	}
	already := data["already_checked_in"] == true
	message := "签到成功"
	if already {
		message = "今日已签到"
	}
	return &plugins.HDHiveCheckinOutcome{
		Success:          true,
		AlreadyCheckedIn: already,
		PointsEarned:     directFirstInt(data, "points_earned", "points", "point", "integral", "earned"),
		Message:          message,
	}, nil
}

func (a *DirectHDHiveAdapter) Unlock(ctx context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	out, err := a.request(ctx, a.load(ctx), http.MethodPost, "/resources/unlock", map[string]any{"slug": req.Slug})
	a.invalidateAccount()
	if err != nil {
		return nil, err
	}
	data, _ := out["data"].(map[string]any)
	share, err := url.Parse(hdhiveStr(data, "full_url", "url"))
	if err != nil || (share.Scheme != "https" && share.Scheme != "http") || share.Host == "" || share.User != nil {
		return nil, errors.New("影巢未返回有效的解锁链接")
	}
	if code := hdhiveStr(data, "access_code"); code != "" {
		query := share.Query()
		if query.Get("password") == "" {
			query.Set("password", code)
			share.RawQuery = query.Encode()
		}
	}
	return &plugins.HDHiveUnlockOutcome{
		Success: true, ShareURL: share.String(), PointsCost: directFirstInt(data, "points_cost", "points_spent", "actual_unlock_points"), Message: "解锁成功",
	}, nil
}
