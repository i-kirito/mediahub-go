package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/tmdb"
)

// CMSHDHiveAdapter implements plugins.HDHiveClient on top of the CMS-owned
// HDHive credential gateway (/api/hdhive/proxy). MediaHub never stores the
// OAuth token itself — CMS stays the sole owner of the credential.
//
// The CMS gateway only accepts tmdb_id searches, so keyword queries are first
// resolved to TMDB candidates (ResolveQuery) before hitting the gateway.
type CMSHDHiveAdapter struct {
	cms  cms.Client
	tmdb *tmdb.HTTPClient
}

// NewCMSHDHiveAdapter wires the CMS HDHive gateway with the TMDB search client.
func NewCMSHDHiveAdapter(cmsClient cms.Client, tmdbClient *tmdb.HTTPClient) *CMSHDHiveAdapter {
	return &CMSHDHiveAdapter{cms: cmsClient, tmdb: tmdbClient}
}

func (a *CMSHDHiveAdapter) Configured() bool {
	return a != nil && a.cms != nil && a.cms.Configured()
}

// ResolveQuery turns a free-text title into TMDB movie/tv candidates.
func (a *CMSHDHiveAdapter) ResolveQuery(ctx context.Context, query string) ([]plugins.HDHiveSearchCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if a.tmdb == nil || !a.tmdb.Configured() {
		return nil, fmt.Errorf("tmdb client is not configured")
	}
	resp, err := a.tmdb.SearchMulti(ctx, q, 1)
	if err != nil {
		return nil, err
	}
	out := make([]plugins.HDHiveSearchCandidate, 0, 6)
	for _, it := range resp.Results {
		mt := strings.ToLower(strings.TrimSpace(it.MediaType))
		if mt != "movie" && mt != "tv" {
			continue
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = strings.TrimSpace(it.Name)
		}
		date := strings.TrimSpace(it.ReleaseDate)
		if mt == "tv" {
			date = strings.TrimSpace(it.FirstAirDate)
		}
		year := ""
		if len(date) >= 4 {
			year = date[:4]
		}
		out = append(out, plugins.HDHiveSearchCandidate{
			ID:           it.ID,
			Type:         mt,
			Title:        title,
			Year:         year,
			Overview:     it.Overview,
			PosterPath:   it.PosterPath,
			BackdropPath: it.BackdropPath,
		})
		if len(out) >= 8 {
			break
		}
	}
	return out, nil
}

// Search queries HDHive resources for a TMDB id through the CMS gateway.
func (a *CMSHDHiveAdapter) Search(ctx context.Context, req plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	if !a.Configured() {
		return nil, cms.ErrNotConfigured
	}
	tmdbID := strings.TrimSpace(req.TMDBID)
	if tmdbID == "" {
		return []plugins.HDHiveSearchItem{}, nil
	}
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mediaType != "tv" && mediaType != "movie" {
		mediaType = "movie"
	}
	resp, err := a.cms.HDHiveProxy(ctx, "resources", map[string]any{
		"resource_type": mediaType,
		"tmdb_id":       tmdbID,
	})
	if err != nil {
		return nil, err
	}
	return hdhiveItemsFromProxy(resp, mediaType, tmdbID), nil
}

// Unlock unlocks one HDHive resource through the CMS gateway.
func (a *CMSHDHiveAdapter) Unlock(ctx context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	if !a.Configured() {
		return nil, cms.ErrNotConfigured
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		return nil, fmt.Errorf("%w: slug is required", plugins.ErrInvalidArgument)
	}
	resp, err := a.cms.HDHiveProxy(ctx, "unlock", map[string]any{"slug": slug})
	if err != nil {
		if isCMSInsufficientPointsErr(err) {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		var apiErr *cms.APIError
		if errors.As(err, &apiErr) {
			return nil, fmt.Errorf("CMS 影巢代理返回 HTTP %d", apiErr.StatusCode)
		}
		return nil, err
	}
	if err := validateCMSUnlockResponse(resp); err != nil {
		return nil, err
	}
	out := &plugins.HDHiveUnlockOutcome{Success: true, Message: hdhiveStr(resp, "message")}
	if data, ok := resp["data"].(map[string]any); ok {
		out.ShareURL = hdhiveStr(data, "url")
		if out.ShareURL == "" {
			out.ShareURL = hdhiveStr(data, "full_url")
		}
		// Share URLs sometimes arrive with a trailing "#" fragment; strip it so the
		// access code lands in the query string, and never duplicate an existing
		// password parameter.
		if i := strings.Index(out.ShareURL, "#"); i >= 0 {
			out.ShareURL = out.ShareURL[:i]
		}
		if ac := hdhiveStr(data, "access_code"); ac != "" && out.ShareURL != "" && !strings.Contains(out.ShareURL, "password=") {
			sep := "?"
			if strings.Contains(out.ShareURL, "?") {
				sep = "&"
			}
			out.ShareURL += sep + "password=" + ac
		}
	}
	return out, nil
}

// AccountInfo returns the CMS-owned RE0 account snapshot. It implements the
// optional plugins.HDHiveAccountProvider extension used by the plugin dashboard.
func (a *CMSHDHiveAdapter) AccountInfo(ctx context.Context) (map[string]any, error) {
	if !a.Configured() {
		return nil, cms.ErrNotConfigured
	}
	return a.cms.HDHiveInfo(ctx)
}

// Checkin is intentionally unsupported: the CMS gateway exposes no checkin op.
func (a *CMSHDHiveAdapter) Checkin(ctx context.Context, accountID, mode string) (*plugins.HDHiveCheckinOutcome, error) {
	if !a.Configured() {
		return nil, cms.ErrNotConfigured
	}
	resp, err := a.cms.HDHiveProxy(ctx, "checkin", map[string]any{
		"is_gambler": strings.EqualFold(strings.TrimSpace(mode), "gambler"),
	})
	if err != nil {
		return nil, err
	}
	out := &plugins.HDHiveCheckinOutcome{Success: true}
	out.Message = hdhiveStr(resp, "message", "msg")
	if data, ok := resp["data"].(map[string]any); ok {
		out.PointsEarned = hdhiveInt(data, "points_earned", "points", "point", "integral", "earned")
		if out.Message == "" {
			out.Message = hdhiveStr(data, "message", "msg", "summary")
		}
	}
	if strings.TrimSpace(out.Message) == "" {
		out.Message = "签到成功"
	}
	return out, nil
}

// hdhiveItemsFromProxy maps the CMS gateway's resource list into typed items,
// keeping the raw object so the UI can render its richer fields.
func hdhiveItemsFromProxy(resp map[string]any, mediaType, tmdbID string) []plugins.HDHiveSearchItem {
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

func validateCMSUnlockResponse(resp map[string]any) error {
	if resp == nil {
		return errors.New("CMS 影巢代理未返回有效数据")
	}
	failed := false
	if v, exists := resp["success"].(bool); exists && !v {
		failed = true
	}
	if v, exists := resp["ok"].(bool); exists && !v {
		failed = true
	}
	if data, ok := resp["data"].(map[string]any); ok {
		if v, exists := data["success"].(bool); exists && !v {
			failed = true
		}
		if v, exists := data["ok"].(bool); exists && !v {
			failed = true
		}
		if errStr, ok := data["error"].(string); ok && strings.TrimSpace(errStr) != "" {
			failed = true
		}
		if errMap, ok := data["error"].(map[string]any); ok && len(errMap) > 0 {
			failed = true
		}
		if resources.IsInsufficientPointsValue(data) {
			return resources.ErrHDHiveInsufficientPoints
		}
	}
	if resources.IsInsufficientPointsValue(resp) {
		return resources.ErrHDHiveInsufficientPoints
	}
	if failed {
		return errors.New("CMS 影巢代理未确认解锁成功")
	}
	return nil
}

func isCMSInsufficientPointsErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, cms.ErrInsufficientPoints) || errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints) {
		return true
	}
	var apiErr *cms.APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusPaymentRequired {
			return true
		}
		trimmed := strings.TrimSpace(apiErr.Message)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			var parsed any
			if json.Unmarshal([]byte(trimmed), &parsed) == nil {
				return resources.IsInsufficientPointsValue(parsed)
			}
			// Malformed or truncated JSON: do not fall back to broad full-text scan.
			return false
		}
		return resources.IsInsufficientPointsText(trimmed)
	}
	return resources.IsInsufficientPointsError(err)
}
