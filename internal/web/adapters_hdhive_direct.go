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
	apiKey      string
	accessToken string
}

// DirectHDHiveAdapter owns no credentials. It resolves the plugin's encrypted
// settings when called and keeps a short-lived read-only account snapshot.
type DirectHDHiveAdapter struct {
	resolver   plugins.HDHiveQueryResolver
	settings   func(context.Context) (string, string, string)
	httpClient *http.Client

	mu          sync.Mutex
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
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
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
	return directHDHiveConfig{baseURL, key, token}
}

func (c directHDHiveConfig) configured() bool {
	u, err := url.Parse(c.baseURL)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && u.Fragment == "" && c.apiKey != "" && c.accessToken != ""
}

func (a *DirectHDHiveAdapter) Configured() bool {
	return a.load(context.Background()).configured()
}

func (a *DirectHDHiveAdapter) request(ctx context.Context, cfg directHDHiveConfig, method, operation string, body map[string]any) (map[string]any, error) {
	if !cfg.configured() {
		return nil, fmt.Errorf("%w: 请在影巢设置中填写 HTTPS 地址、Open API 应用 Secret 和用户 Access Token", plugins.ErrDependencyNotConfigured)
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.baseURL+"/api/open"+operation, reader)
	if err != nil {
		return nil, errors.New("影巢请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", cfg.apiKey)
	req.Header.Set("Authorization", "Bearer "+cfg.accessToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.httpClient.Do(req)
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
	if symediaFirstString(data, "id") == "" {
		return nil, errors.New("影巢 Open API 未返回有效账号")
	}
	info := map[string]any{"authorized": !symediaFirstBool(data, "is_blocked")}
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
	return hdhiveItemsFromProxy(out, mediaType, req.TMDBID), nil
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
	message := "签到成功"
	if data["already_checked_in"] == true {
		message = "今日已签到"
	}
	return &plugins.HDHiveCheckinOutcome{
		Success: true, PointsEarned: symediaFirstInt(data, "points_earned", "points", "point", "integral", "earned"), Message: message,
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
		Success: true, ShareURL: share.String(), PointsCost: symediaFirstInt(data, "points_cost", "points_spent", "actual_unlock_points"), Message: "解锁成功",
	}, nil
}
