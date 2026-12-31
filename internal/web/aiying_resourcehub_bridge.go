package web

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
)

type resourceHubAiyingBridge struct {
	svc *plugins.Service
}

// NewResourceHubAiyingBridge adapts plugins.Service to resourcehub.AiyingBridge so
// Subscription Center Tab 5 can synchronize Aiying enablement, zero-cost ping, and search.
func NewResourceHubAiyingBridge(svc *plugins.Service) resourcehub.AiyingBridge {
	if svc == nil {
		return nil
	}
	return &resourceHubAiyingBridge{svc: svc}
}

func (b *resourceHubAiyingBridge) SyncEnabled(ctx context.Context, enabled bool) error {
	if b == nil || b.svc == nil {
		return errors.New("爱影插件服务未初始化")
	}
	if enabled {
		_, err := b.svc.EnablePlugin(ctx, "aiying")
		return err
	}
	_, err := b.svc.DisablePlugin(ctx, "aiying")
	return err
}

func (b *resourceHubAiyingBridge) Ping(ctx context.Context) (string, string, bool) {
	if b == nil || b.svc == nil {
		return "error", "爱影插件服务未初始化", false
	}
	return b.svc.PingAiying(ctx)
}

func (b *resourceHubAiyingBridge) Search(ctx context.Context, q resourcehub.SearchQuery) ([]resourcehub.Candidate, string, error) {
	if b == nil || b.svc == nil {
		return nil, "", errors.New("爱影插件服务未初始化")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 30
	}
	rows, err := b.svc.SearchAiying(ctx, resources.Query{
		Title:     strings.TrimSpace(q.Keyword),
		TMDBID:    int(q.TMDBID),
		MediaType: strings.TrimSpace(q.MediaType),
		Season:    q.Season,
		Limit:     limit,
	})
	if err != nil {
		switch {
		case errors.Is(err, resources.NoMatch):
			return []resourcehub.Candidate{}, "未找到匹配资源", nil
		case errors.Is(err, resources.Unauthorized):
			return nil, "", fmt.Errorf("%w: 爱影 Telegram 会话未授权或已失效", resourcehub.ErrAuthRequired)
		case errors.Is(err, resources.Disabled):
			return nil, "", errors.New("爱影资源源已停用")
		case errors.Is(err, resources.RateLimited):
			return nil, "", errors.New("爱影搜索触发限流退避，请稍后重试")
		case errors.Is(err, resources.QuotaExhausted):
			return nil, "", errors.New("爱影今日搜索额度已耗尽，暂缓检索")
		case errors.Is(err, resources.MonthlyQuotaExhausted):
			return nil, "", errors.New("爱影本月搜索额度已耗尽，下月恢复")
		case errors.Is(err, resources.Timeout):
			return nil, "", errors.New("爱影机器人搜索超时，请稍后重试")
		default:
			return nil, "", err
		}
	}
	cands := make([]resourcehub.Candidate, 0, len(rows))
	for _, row := range rows {
		slug := hdhiveStrVal(row["slug"])
		hit, hasHit := b.svc.AiyingCandidate(slug)
		cands = append(cands, mapAiyingRowToCandidate(row, hit, hasHit))
		if len(cands) >= limit {
			break
		}
	}
	return cands, "", nil
}

func mapAiyingRowToCandidate(row map[string]any, hit resources.TransferCandidate, hasHit bool) resourcehub.Candidate {
	slug := hdhiveStrVal(row["slug"])
	title := firstNonEmptyWeb(hdhiveStrVal(row["title"]), hdhiveStrVal(row["name"]), hit.Title, slug)
	kind := strings.ToLower(strings.TrimSpace(firstNonEmptyWeb(hit.Kind, hdhiveStrVal(row["resource_kind"]))))
	sizeText := firstNonEmptyWeb(hdhiveStrVal(row["share_size"]), hdhiveStrVal(row["size"]))
	sizeGB := parseHDHiveSizeGB(sizeText)

	unlockMeta := map[string]any{
		"slug":          slug,
		"title":         title,
		"resource_kind": kind,
	}
	if hit.Season > 0 {
		unlockMeta["season"] = hit.Season
	}
	if len(hit.Episodes) > 0 {
		unlockMeta["episodes"] = append([]int(nil), hit.Episodes...)
	}

	cand := resourcehub.Candidate{
		ID:         slug,
		Provider:   "aiying",
		Title:      title,
		SizeText:   sizeText,
		SizeGB:     sizeGB,
		UnlockMeta: unlockMeta,
	}

	if rem := hdhiveStrVal(row["remark"]); rem != "" {
		cand.Tags = append(cand.Tags, rem)
	}
	if resList, ok := row["video_resolution"].([]string); ok {
		for _, r := range resList {
			if t := strings.TrimSpace(r); t != "" {
				cand.Tags = append(cand.Tags, t)
			}
		}
	}
	if kind != "" {
		cand.Tags = append(cand.Tags, kind)
	}

	rawURL := ""
	passcode := ""
	if hasHit {
		rawURL = strings.TrimSpace(hit.URL)
		passcode = strings.TrimSpace(hit.Password)
	}
	if rawURL != "" {
		lt, transferable := resourcehub.ClassifyLinkType(rawURL)
		cand.URL = rawURL
		switch {
		case kind == "115" || lt == "115":
			cand.LinkType = "115"
			cand.ShareURL = rawURL
			cand.Passcode = passcode
			cand.Transferable = true
		case kind == "ed2k" || lt == "ed2k":
			cand.LinkType = "ed2k"
			cand.ED2K = rawURL
			cand.Transferable = true
		case lt == "magnet":
			cand.LinkType = "magnet"
			cand.Magnet = rawURL
			cand.Transferable = true
		default:
			cand.LinkType = lt
			cand.Transferable = transferable
		}
	} else {
		cand.LinkType = firstNonEmptyWeb(kind, "other")
		cand.Transferable = false
	}
	return cand
}
