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

// TransferRefinerResource unlocks an 影巢 resource and transfers it to 115 (or
// fulfills directly through FBZ's native HDHive plugin when available).
func (a *RefinerResourceAdapter) TransferRefinerResource(ctx context.Context, resourceID, planID string) (library.RefinerTransferResult, error) {
	_ = planID
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return library.RefinerTransferResult{}, fmt.Errorf("缺少资源标识")
	}
	if a == nil || a.hdhive == nil || !a.hdhive.Configured() {
		return library.RefinerTransferResult{}, fmt.Errorf("影巢未配置，请先在插件中心启用影巢插件")
	}
	targetCID := a.targetCID
	if a.targetProvider != nil {
		if v := strings.TrimSpace(a.targetProvider()); v != "" {
			targetCID = v
		}
	}
	if fulfiller, ok := a.hdhive.(plugins.HDHiveFBZFulfiller); ok {
		outcome, err := fulfiller.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      resourceID,
			TargetCID: targetCID,
		})
		if err != nil {
			return library.RefinerTransferResult{}, fmt.Errorf("FBZ 影巢解锁入库失败: %w", err)
		}
		msg := "已通过 FBZ 影巢插件解锁并入库"
		if outcome != nil && strings.TrimSpace(outcome.Summary) != "" {
			msg = strings.TrimSpace(outcome.Summary)
		}
		return library.RefinerTransferResult{
			Provider:  "hdhive",
			TargetCID: targetCID,
			Message:   msg,
		}, nil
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
		Message:   "已通过 115 原生转存，等待媒体库入库",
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

// NewRefinerTMDBResolver returns a keyword -> TMDB resolver using the existing
// HDHive/TMDB query resolver so 4-source refiner search can query TMDB-indexed
// providers (影巢 / 爱影 / 好好看 / TG) accurately.
func NewRefinerTMDBResolver(resolver plugins.HDHiveQueryResolver) func(ctx context.Context, keyword string) (int, string, string, string, error) {
	return func(ctx context.Context, keyword string) (int, string, string, string, error) {
		if resolver == nil {
			return 0, "", "", "", fmt.Errorf("tmdb resolver not configured")
		}
		cands, err := resolver.ResolveQuery(ctx, strings.TrimSpace(keyword))
		if err != nil || len(cands) == 0 {
			return 0, "", "", "", err
		}
		best := pickRefinerCandidate(keyword, cands)
		return best.ID, best.Type, best.Title, best.Year, nil
	}
}

// NewRefinerNativeTransferer builds the unified native-115 wash transfer handler
// supporting all 4 providers (hdhive / aiying / hhkan / tg_monitor) with automatic
// "电影"/"剧集" categorization and "{Title} ({Year}) {tmdbid=X}" TMDB anchor folders.
func NewRefinerNativeTransferer(
	pluginsSvc *plugins.Service,
	librarySvc *library.Service,
	hhkanMagnetResolver func(ctx context.Context, magnetID string) (string, error),
) func(ctx context.Context, req library.RefinerNativeTransferRequest) (library.RefinerTransferResult, error) {
	return func(ctx context.Context, req library.RefinerNativeTransferRequest) (library.RefinerTransferResult, error) {
		if pluginsSvc == nil {
			return library.RefinerTransferResult{}, fmt.Errorf("插件服务未就绪")
		}
		provider := strings.ToLower(strings.TrimSpace(req.Provider))
		slug := strings.TrimSpace(firstNonEmptyStr(req.Slug, req.ResourceID))
		if provider == "" {
			switch {
			case strings.HasPrefix(slug, "aiying:"):
				provider = "aiying"
			case strings.HasPrefix(slug, "hhkan:") || strings.TrimSpace(req.Magnet) != "" || strings.TrimSpace(req.MagnetID) != "":
				provider = "hhkan"
			case strings.HasPrefix(slug, "tg:") || strings.TrimSpace(req.ShareURL) != "":
				provider = "tg_monitor"
			default:
				provider = "hdhive"
			}
		}

		// Helper to resolve base target CID + category ("电影"/"剧集") + TMDB anchor folder.
		resolveTarget := func(offline bool) (string, string, string, error) {
			cid := strings.TrimSpace(req.TargetCID)
			if cid == "" || cid == "0" {
				var err error
				cid, _, err = pluginsSvc.Cloud115CallbackTarget(ctx, offline)
				if err != nil || strings.TrimSpace(cid) == "" || cid == "0" {
					// Fall back to transfer target_cid if offline target is unset.
					if cfg, cErr := pluginsSvc.GetPluginConfig(ctx, "cloud115"); cErr == nil {
						if v, ok := cfg.Config["target_cid"].(string); ok && strings.TrimSpace(v) != "" {
							cid = strings.TrimSpace(v)
						}
					}
				}
			}
			if cid == "" || cid == "0" {
				return "", "", "", fmt.Errorf("未配置有效的 115 默认转存目录（target_cid）")
			}
			catLeaf := ""
			tmdbFolder := ""
			if !req.ExactTargetCID && req.MediaType != "" {
				cid, catLeaf = pluginsSvc.ResolveCloud115CategoryCID(ctx, cid, req.MediaType)
			}
			if req.TMDBID > 0 && strings.TrimSpace(req.Title) != "" {
				cid, tmdbFolder = pluginsSvc.ResolveCloud115TMDBFolderCID(ctx, cid, req.Title, req.Year, req.TMDBID)
			}
			return cid, catLeaf, tmdbFolder, nil
		}

		formatPathHint := func(catLeaf, tmdbFolder string) string {
			if catLeaf != "" && tmdbFolder != "" {
				return catLeaf + " / " + tmdbFolder
			}
			if tmdbFolder != "" {
				return tmdbFolder
			}
			return catLeaf
		}

		switch provider {
		case "aiying":
			if librarySvc == nil {
				return library.RefinerTransferResult{}, fmt.Errorf("爱影转存服务未就绪")
			}
			out, err := librarySvc.TransferAiyingResource(ctx, slug, req.DryRun)
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			msg, _ := out["message"].(string)
			dry, _ := out["dry_run"].(bool)
			return library.RefinerTransferResult{
				Provider: "aiying",
				DryRun:   dry,
				Message:  firstNonEmptyStr(msg, "爱影资源已提交 115 原生转存"),
			}, nil

		case "hhkan":
			link := strings.TrimSpace(req.Magnet)
			if link == "" && strings.TrimSpace(req.MagnetID) != "" && hhkanMagnetResolver != nil {
				resolved, err := hhkanMagnetResolver(ctx, strings.TrimSpace(req.MagnetID))
				if err != nil {
					return library.RefinerTransferResult{}, fmt.Errorf("解析好好看离线链接失败: %w", err)
				}
				link = strings.TrimSpace(resolved)
			}
			if link == "" && (strings.HasPrefix(strings.ToLower(slug), "magnet:") || strings.HasPrefix(strings.ToLower(slug), "ed2k:")) {
				link = slug
			}
			if link == "" {
				return library.RefinerTransferResult{}, fmt.Errorf("缺少好好看磁力/电驴链接")
			}
			cid, catLeaf, tmdbFolder, err := resolveTarget(true)
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			dryFlag := req.DryRun
			out, err := pluginsSvc.TransferCloud115Offline(ctx, plugins.Cloud115OfflineRequest{
				URL:       link,
				TargetCID: cid,
				MediaType: req.MediaType,
				Title:     req.Title,
				Year:      req.Year,
				TMDBID:    req.TMDBID,
				DryRun:    &dryFlag,
			})
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			dry, _ := out["dry_run"].(bool)
			relayed, _ := out["relayed"].(bool)
			pending, _ := out["pending"].(bool)
			hint := formatPathHint(catLeaf, tmdbFolder)
			tail := "完成后按 STRM 规则入库"
			if req.SkipSTRMRebuild {
				tail = "等待 FBZ 媒体库整理入库"
			}
			var msg string
			switch {
			case relayed && pending:
				msg = "主号离线配额不足，已提交至备用中转小号离线下载（进行中，暂未清理临时目录）"
			case relayed:
				msg = "主号离线配额不足，已通过备用中转小号离线并转存至 115，" + tail
				if hint != "" {
					msg = "主号离线配额不足，已通过备用中转小号离线并转存至 115（" + hint + "），" + tail
				}
			default:
				msg = "好好看资源已提交 115 原生离线下载，" + tail
				if hint != "" {
					msg = "好好看资源已提交 115 原生离线下载（" + hint + "），" + tail
				}
			}
			return library.RefinerTransferResult{
				Provider:     "hhkan",
				TargetCID:    cid,
				CategoryLeaf: catLeaf,
				TMDBFolder:   tmdbFolder,
				DryRun:       dry,
				Message:      msg,
			}, nil

		case "tg_monitor", "tg":
			shareURL := strings.TrimSpace(firstNonEmptyStr(req.ShareURL, req.ResourceID))
			if shareURL == "" {
				return library.RefinerTransferResult{}, fmt.Errorf("缺少 TG 分享链接")
			}
			cid, catLeaf, tmdbFolder, err := resolveTarget(false)
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			dryFlag := req.DryRun
			rebuildSTRM := !req.SkipSTRMRebuild
			out, err := pluginsSvc.TransferCloud115Link(ctx, plugins.Cloud115TransferRequest{
				ShareURL:    shareURL,
				Passcode:    strings.TrimSpace(req.Passcode),
				TargetCID:   cid,
				MediaType:   req.MediaType,
				Title:       req.Title,
				Year:        req.Year,
				TMDBID:      req.TMDBID,
				RebuildSTRM: &rebuildSTRM,
				DryRun:      &dryFlag,
			})
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			dry, _ := out["dry_run"].(bool)
			strmRebuilt, _ := out["strm_rebuilt"].(bool)
			hint := formatPathHint(catLeaf, tmdbFolder)
			tail := "等待 STRM 兜底重建入库"
			if !rebuildSTRM {
				tail = "等待 FBZ 媒体库整理入库"
			}
			msg := "TG 频道资源已通过 115 原生接口转存，" + tail
			if hint != "" {
				msg = "TG 频道资源已转存至 115（" + hint + "），" + tail
			}
			return library.RefinerTransferResult{
				Provider:     "tg_monitor",
				ShareURL:     shareURL,
				TargetCID:    cid,
				CategoryLeaf: catLeaf,
				TMDBFolder:   tmdbFolder,
				StrmRebuilt:  strmRebuilt,
				DryRun:       dry,
				Message:      msg,
			}, nil

		case "hdhive", "":
			rebuildSTRM := !req.SkipSTRMRebuild
			hdMediaType := req.MediaType
			if pluginsSvc.HDHiveSource(ctx) != "fbz" && req.ExactTargetCID && strings.TrimSpace(req.TargetCID) != "" {
				hdMediaType = ""
			}
			out, err := pluginsSvc.TransferHDHiveManualAnchored(
				ctx,
				slug,
				req.Title,
				req.Year,
				req.TargetCID,
				hdMediaType,
				req.TMDBID,
				rebuildSTRM,
				req.DryRun,
			)
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			msg, _ := out["message"].(string)
			dry, _ := out["dry_run"].(bool)
			cid, _ := out["target_cid"].(string)
			catLeaf, _ := out["category"].(string)
			tmdbFolder, _ := out["tmdb_folder"].(string)
			shareURL, _ := out["share_url"].(string)
			strmRebuilt, _ := out["strm_rebuilt"].(bool)
			return library.RefinerTransferResult{
				Provider:     "hdhive",
				ShareURL:     shareURL,
				TargetCID:    cid,
				CategoryLeaf: catLeaf,
				TMDBFolder:   tmdbFolder,
				StrmRebuilt:  strmRebuilt,
				DryRun:       dry,
				Message:      firstNonEmptyStr(msg, "影巢资源已解锁并转存至 115"),
			}, nil

		default: // All resourcehub site sources (sidhub, mikan, dian115, guanying, wn4k, framehdr, quanyibao, juying, gimy, ...)
			if librarySvc == nil {
				return library.RefinerTransferResult{}, fmt.Errorf("多源统一转存服务未就绪")
			}
			yearInt, _ := strconv.Atoi(strings.TrimSpace(req.Year))
			out, err := librarySvc.TransferUnifiedManual(ctx, library.UnifiedManualTransferRequest{
				Provider:        provider,
				Slug:            slug,
				Title:           req.Title,
				MediaType:       req.MediaType,
				TMDBID:          req.TMDBID,
				Year:            yearInt,
				ShareURL:        req.ShareURL,
				Passcode:        req.Passcode,
				Magnet:          req.Magnet,
				MagnetID:        req.MagnetID,
				PanType:         req.PanType,
				Locked:          req.Locked,
				UnlockPoints:    req.UnlockPoints,
				UnlockMeta:      req.UnlockMeta,
				DetailURL:       req.DetailURL,
				TargetCID:       req.TargetCID,
				ExactTargetCID:  req.ExactTargetCID,
				SkipSTRMRebuild: req.SkipSTRMRebuild,
				DryRun:          req.DryRun,
				SourceTag:       "refiner",
			})
			if err != nil {
				return library.RefinerTransferResult{}, err
			}
			msg, _ := out["message"].(string)
			dry, _ := out["dry_run"].(bool)
			cid, _ := out["target_cid"].(string)
			provLabel, _ := out["provider_label"].(string)
			return library.RefinerTransferResult{
				Provider:  provider,
				ShareURL:  req.ShareURL,
				TargetCID: cid,
				DryRun:    dry,
				Message:   firstNonEmptyStr(msg, fmt.Sprintf("%s资源已提交 115 原生洗版", firstNonEmptyStr(provLabel, provider))),
			}, nil
		}
	}
}
