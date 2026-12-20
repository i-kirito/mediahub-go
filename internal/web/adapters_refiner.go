package web

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
)

// RefinerResourceAdapter connects the quality-wash (洗版) page to the 影巢
// (HDHive) resource centre: it resolves a title to TMDB, lists resources, and
// unlocks + transfers a chosen resource into the 115 library.
type RefinerResourceAdapter struct {
	hdhive         plugins.HDHiveClient
	resolver       plugins.HDHiveQueryResolver
	cloud115       plugins.Cloud115Client
	targetCID      string
	targetProvider func() string
}

// NewRefinerResourceAdapter builds the adapter. resolver may be nil when the
// HDHive client cannot resolve keywords on its own.
func NewRefinerResourceAdapter(hdhive plugins.HDHiveClient, resolver plugins.HDHiveQueryResolver, cloud115 plugins.Cloud115Client, targetCID string) *RefinerResourceAdapter {
	return &RefinerResourceAdapter{
		hdhive:    hdhive,
		resolver:  resolver,
		cloud115:  cloud115,
		targetCID: strings.TrimSpace(targetCID),
	}
}

// SetTargetCIDProvider lets the caller resolve the destination folder lazily
// (the 115 plugin config is only available after the plugin service is built).
func (a *RefinerResourceAdapter) SetTargetCIDProvider(fn func() string) {
	if a != nil {
		a.targetProvider = fn
	}
}

// SearchRefinerResources resolves keyword -> TMDB -> 影巢 resources.
func (a *RefinerResourceAdapter) SearchRefinerResources(ctx context.Context, keyword string) ([]library.RefinerResource, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, fmt.Errorf("请输入搜索关键词")
	}
	if a == nil || a.hdhive == nil || !a.hdhive.Configured() {
		return nil, fmt.Errorf("影巢未配置，请先在插件中心启用影巢插件")
	}

	tmdbID := ""
	mediaType := ""
	if a.resolver != nil {
		resolved, err := a.resolver.ResolveQuery(ctx, keyword)
		if err != nil {
			return nil, err
		}
		if len(resolved) == 0 {
			return nil, fmt.Errorf("没有找到「%s」的 TMDB 条目", keyword)
		}
		// TMDB often returns several entries (sequels/spin-offs). Pick the closest
		// title match instead of failing the whole wash flow; the operator still
		// chooses one concrete resource from the returned list.
		best := pickRefinerCandidate(keyword, resolved)
		tmdbID = strconv.Itoa(best.ID)
		mediaType = best.Type
	} else {
		return nil, fmt.Errorf("影巢搜索缺少 TMDB 解析能力")
	}

	items, err := a.hdhive.Search(ctx, plugins.HDHiveSearchRequest{
		TMDBID:    tmdbID,
		MediaType: mediaType,
	})
	if err != nil {
		return nil, err
	}
	out := make([]library.RefinerResource, 0, len(items))
	for _, item := range items {
		raw := item.Raw
		res := library.RefinerResource{
			Title:        firstNonEmptyStr(item.Title, keyword),
			Size:         firstNonEmptyStr(hdhiveRawStr(raw, "share_size"), item.Size),
			Seeders:      0,
			Remark:       firstNonEmptyStr(hdhiveRawStr(raw, "remark"), item.SourceGroup),
			IsUnlocked:   item.Unlocked,
			UnlockPoints: item.PointsCost,
			PanType:      firstNonEmptyStr(hdhiveRawStr(raw, "website"), hdhiveRawStr(raw, "pan_type"), hdhiveRawStr(raw, "drive_type"), hdhiveRawStr(raw, "cloud_type")),
			Slug:         item.Slug,
			ResourceURL:  item.Slug,
			PageURL:      firstNonEmptyStr(hdhiveRawStr(raw, "media_url"), hdhiveRawStr(raw, "page_url")),
			MediaType:    firstNonEmptyStr(item.MediaType, mediaType),
			TMDBID:       firstNonEmptyStr(item.TMDBID, tmdbID),
			Resolution:   hdhiveRawStr(raw, "video_resolution"),
			Source:       hdhiveRawStrings(raw, "source", "video_resolution"),
		}
		if v, ok := raw["video_resolution"].([]any); ok {
			labels := make([]string, 0, len(v))
			for _, entry := range v {
				if s, ok := entry.(string); ok && strings.TrimSpace(s) != "" {
					labels = append(labels, strings.TrimSpace(s))
				}
			}
			res.VideoResolution = labels
		}
		out = append(out, res)
	}
	return out, nil
}

// TransferRefinerResource unlocks an 影巢 resource and transfers it to 115.
func (a *RefinerResourceAdapter) TransferRefinerResource(ctx context.Context, resourceID, planID string) (library.RefinerTransferResult, error) {
	_ = planID
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return library.RefinerTransferResult{}, fmt.Errorf("缺少资源标识")
	}
	if a == nil || a.hdhive == nil || !a.hdhive.Configured() {
		return library.RefinerTransferResult{}, fmt.Errorf("影巢未配置，请先在插件中心启用影巢插件")
	}
	if a.cloud115 == nil || !a.cloud115.Configured() {
		return library.RefinerTransferResult{}, fmt.Errorf("115 网盘未配置，无法转存")
	}

	unlocked, err := a.hdhive.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: resourceID})
	if err != nil {
		return library.RefinerTransferResult{}, fmt.Errorf("影巢解锁失败: %w", err)
	}
	if unlocked == nil || strings.TrimSpace(unlocked.ShareURL) == "" {
		return library.RefinerTransferResult{}, fmt.Errorf("影巢解锁未返回分享链接")
	}

	targetCID := a.targetCID
	if a.targetProvider != nil {
		if v := strings.TrimSpace(a.targetProvider()); v != "" {
			targetCID = v
		}
	}
	if targetCID == "" {
		targetCID = "0"
	}
	transferred, err := a.cloud115.TransferShare(ctx, unlocked.ShareURL, "", targetCID)
	if err != nil {
		return library.RefinerTransferResult{}, fmt.Errorf("115 转存失败: %w", err)
	}
	res := library.RefinerTransferResult{
		ShareURL:  unlocked.ShareURL,
		TargetCID: targetCID,
		Message:   "已转存到 115，请在缺失管理/缺口页触发 STRM 重建入库",
	}
	if transferred != nil {
		if strings.TrimSpace(transferred.FileID) != "" {
			res.FileIDs = append(res.FileIDs, strings.TrimSpace(transferred.FileID))
		}
		if strings.TrimSpace(transferred.PickCode) != "" && res.Message == "" {
			res.Message = "已转存到 115（提取码 " + transferred.PickCode + "）"
		}
	}
	return res, nil
}

// pickRefinerCandidate prefers an exact (normalised) title match, then falls back
// to TMDB's popularity ordering.
func pickRefinerCandidate(keyword string, candidates []plugins.HDHiveSearchCandidate) plugins.HDHiveSearchCandidate {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		repl := strings.NewReplacer(" ", "", "：", ":", "·", "", "-", "", "_", "")
		return repl.Replace(s)
	}
	want := norm(keyword)
	for _, c := range candidates {
		if norm(c.Title) == want {
			return c
		}
	}
	for _, c := range candidates {
		if strings.Contains(norm(c.Title), want) || strings.Contains(want, norm(c.Title)) {
			return c
		}
	}
	return candidates[0]
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func hdhiveRawStr(raw map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := raw[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func hdhiveRawStrings(raw map[string]any, keys ...string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		switch typed := raw[k].(type) {
		case []any:
			for _, entry := range typed {
				if s, ok := entry.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
				}
			}
		case string:
			if strings.TrimSpace(typed) != "" {
				out = append(out, strings.TrimSpace(typed))
			}
		}
	}
	return out
}
