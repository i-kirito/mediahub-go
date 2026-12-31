package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
)

var hdhiveSizeRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(TB|GB|MB|KB|TiB|GiB|MiB|KiB)`)

type resourceHubHDHiveBridge struct {
	svc *plugins.Service
}

// NewResourceHubHDHiveBridge adapts plugins.Service to resourcehub.HDHiveBridge so
// Subscription Center Tab 5 can synchronize HDHive enablement, ping, search, and unlock.
func NewResourceHubHDHiveBridge(svc *plugins.Service) resourcehub.HDHiveBridge {
	if svc == nil {
		return nil
	}
	return &resourceHubHDHiveBridge{svc: svc}
}

func (b *resourceHubHDHiveBridge) SyncEnabled(ctx context.Context, enabled bool) error {
	if b == nil || b.svc == nil {
		return errors.New("影巢插件服务未初始化")
	}
	if enabled {
		_, err := b.svc.EnablePlugin(ctx, "hdhive")
		return err
	}
	_, err := b.svc.DisablePlugin(ctx, "hdhive")
	return err
}

func (b *resourceHubHDHiveBridge) Ping(ctx context.Context) (string, string, bool) {
	if b == nil || b.svc == nil {
		return "error", "影巢插件服务未初始化", false
	}
	return b.svc.PingHDHive(ctx)
}

func (b *resourceHubHDHiveBridge) Search(ctx context.Context, q resourcehub.SearchQuery) ([]resourcehub.Candidate, string, error) {
	if b == nil || b.svc == nil {
		return nil, "", errors.New("影巢插件服务未初始化")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 30
	}
	rows, err := b.svc.SearchHDHiveResources(ctx, resources.Query{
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
			return nil, "", fmt.Errorf("%w: 影巢账号未授权或未配置凭据", resourcehub.ErrAuthRequired)
		case errors.Is(err, resources.Disabled):
			return nil, "", errors.New("影巢资源源已停用")
		case errors.Is(err, resources.RateLimited):
			return nil, "", errors.New("影巢请求触发限流，请稍后重试")
		case errors.Is(err, resources.PointsExceeded):
			return []resourcehub.Candidate{}, "候选资源均超出积分上限", nil
		case errors.Is(err, resources.ErrHDHiveInsufficientPoints):
			return nil, "", errors.New("影巢账户积分不足")
		default:
			return nil, "", err
		}
	}
	cands := make([]resourcehub.Candidate, 0, len(rows))
	for _, row := range rows {
		cands = append(cands, mapHDHiveRowToCandidate(row))
		if len(cands) >= limit {
			break
		}
	}
	return cands, "", nil
}

func (b *resourceHubHDHiveBridge) Unlock(ctx context.Context, req resourcehub.ProviderUnlockRequest) (*resourcehub.ProviderUnlockResult, error) {
	if b == nil || b.svc == nil {
		return nil, errors.New("影巢插件服务未初始化")
	}
	slug := strings.TrimSpace(req.LinkID)
	title := ""
	resourceID := ""
	if req.Meta != nil {
		if slug == "" {
			slug = hdhiveStrVal(req.Meta["slug"])
		}
		title = hdhiveStrVal(req.Meta["title"])
		resourceID = hdhiveStrVal(req.Meta["resource_id"])
	}
	if slug == "" {
		return nil, fmt.Errorf("%w: 缺少影巢资源 slug", resourcehub.ErrInvalidArgument)
	}
	expectedCost := req.ExpectedCost
	if expectedCost <= 0 && req.Meta != nil {
		expectedCost = hdhiveIntVal(req.Meta["points"])
		if expectedCost <= 0 {
			expectedCost = hdhiveIntVal(req.Meta["cost"])
		}
		if expectedCost <= 0 {
			expectedCost = hdhiveIntVal(req.Meta["unlock_points"])
		}
	}
	if req.MaxCredit > 0 && expectedCost > req.MaxCredit {
		return &resourcehub.ProviderUnlockResult{
			Provider: "hdhive",
			OK:       false,
			Status:   "credit_exceeded",
			Cost:     expectedCost,
			Message:  resourcehub.ErrCreditLimitExceeded.Error(),
		}, resourcehub.ErrCreditLimitExceeded
	}
	dryRun := false
	rec, out, err := b.svc.UnlockHDHiveDetail(ctx, plugins.HDHiveUnlockRequest{
		Slug:       slug,
		ResourceID: resourceID,
		Title:      title,
		DryRun:     &dryRun,
	})
	if err != nil {
		return &resourcehub.ProviderUnlockResult{
			Provider: "hdhive",
			OK:       false,
			Status:   "error",
			Message:  err.Error(),
		}, err
	}
	if out == nil {
		msg := "演练模式预览，未执行真实解锁"
		if rec.Detail != nil {
			if m := hdhiveStrVal(rec.Detail["message"]); m != "" {
				msg = m
			}
		}
		return &resourcehub.ProviderUnlockResult{
			Provider: "hdhive",
			OK:       false,
			Status:   "error",
			Message:  msg,
		}, errors.New(msg)
	}
	shareURL := strings.TrimSpace(out.ShareURL)
	if !out.Success || shareURL == "" {
		msg := firstNonEmptyWeb(out.Message, "影巢解锁未返回有效分享链接")
		if out.Success && shareURL == "" && strings.Contains(msg, "解锁成功") {
			msg = "影巢解锁未返回有效分享链接"
		}
		return &resourcehub.ProviderUnlockResult{
			Provider: "hdhive",
			OK:       false,
			Status:   "error",
			Cost:     out.PointsCost,
			Message:  msg,
		}, nil
	}
	return &resourcehub.ProviderUnlockResult{
		Provider: "hdhive",
		OK:       true,
		Status:   "ok",
		URL:      shareURL,
		ShareURL: shareURL,
		Passcode: strings.TrimSpace(out.AccessCode),
		Cost:     out.PointsCost,
		Message:  firstNonEmptyWeb(out.Message, "影巢资源解锁成功"),
	}, nil
}

func mapHDHiveRowToCandidate(row map[string]any) resourcehub.Candidate {
	slug := hdhiveStrVal(row["slug"])
	title := firstNonEmptyWeb(hdhiveStrVal(row["title"]), hdhiveStrVal(row["name"]), slug)
	resourceID := firstNonEmptyWeb(hdhiveStrVal(row["id"]), hdhiveStrVal(row["resource_id"]))
	panType := plugins.NormalizeHDHivePanType(row)
	rawURL := firstNonEmptyWeb(
		hdhiveStrVal(row["share_url"]),
		hdhiveStrVal(row["full_url"]),
		hdhiveStrVal(row["fullUrl"]),
		hdhiveStrVal(row["url"]),
		hdhiveStrVal(row["magnet"]),
		hdhiveStrVal(row["ed2k"]),
	)
	passcode := firstNonEmptyWeb(
		hdhiveStrVal(row["passcode"]),
		hdhiveStrVal(row["access_code"]),
		hdhiveStrVal(row["accessCode"]),
		hdhiveStrVal(row["pwd"]),
	)
	creditCost := hdhiveIntVal(row["unlock_points"])
	if creditCost == 0 {
		creditCost = hdhiveIntVal(row["points_cost"])
	}
	isUnlocked, _ := row["is_unlocked"].(bool)
	sizeText := firstNonEmptyWeb(hdhiveStrVal(row["share_size"]), hdhiveStrVal(row["size"]))
	sizeGB := parseHDHiveSizeGB(sizeText)

	cand := resourcehub.Candidate{
		ID:         slug,
		Provider:   "hdhive",
		Title:      title,
		SizeText:   sizeText,
		SizeGB:     sizeGB,
		CreditCost: creditCost,
		Subgroup:   firstNonEmptyWeb(hdhiveStrVal(row["description"]), hdhiveStrVal(row["source_group"])),
		UnlockMeta: map[string]any{
			"slug":        slug,
			"title":       title,
			"resource_id": resourceID,
			"pan_type":    panType,
			"points":      creditCost,
		},
	}

	if rem := hdhiveStrVal(row["remark"]); rem != "" {
		cand.Tags = append(cand.Tags, rem)
	}
	if panType != "" {
		cand.Tags = append(cand.Tags, panType)
	}

	if rawURL != "" {
		lt, transferable := resourcehub.ClassifyLinkType(rawURL)
		cand.LinkType = lt
		cand.URL = rawURL
		cand.Transferable = transferable
		switch lt {
		case "115":
			cand.ShareURL = rawURL
			cand.Passcode = passcode
		case "magnet":
			cand.Magnet = rawURL
		case "ed2k":
			cand.ED2K = rawURL
		}
		cand.Locked = false
	} else {
		cand.Locked = !isUnlocked || creditCost > 0 || rawURL == ""
		cand.LinkType = "locked"
		cand.Transferable = false
	}
	return cand
}

func hdhiveStrVal(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case json.Number:
		return strings.TrimSpace(val.String())
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return ""
	}
}

func hdhiveIntVal(v any) int {
	switch val := v.(type) {
	case int:
		return val
	case int64:
		return int(val)
	case float64:
		return int(val)
	case json.Number:
		n, _ := val.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(val))
		return n
	default:
		return 0
	}
}

func parseHDHiveSizeGB(raw string) float64 {
	m := hdhiveSizeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return 0
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0
	}
	switch strings.ToUpper(m[2]) {
	case "TB", "TIB":
		return val * 1024
	case "GB", "GIB":
		return val
	case "MB", "MIB":
		return val / 1024
	case "KB", "KIB":
		return val / (1024 * 1024)
	default:
		return 0
	}
}
