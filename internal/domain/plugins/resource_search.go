package plugins

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/resources"
)

func (s *Service) SearchHDHiveResources(ctx context.Context, q resources.Query) ([]map[string]any, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, resources.Failed
	}
	if !def.Enabled {
		return nil, resources.Disabled
	}
	source := s.HDHiveSource(ctx)
	symedia := q.Automatic && source == "symedia"
	if q.Automatic {
		if s.HDHiveGapDryRun(ctx) {
			return nil, resources.Disabled
		}
		if !symedia {
			if err := s.checkGapUnlockRate(ctx); err != nil {
				return nil, err
			}
		}
	}
	client := s.hdhiveClientForSource(source)
	if client == nil || !client.Configured() {
		return nil, resources.Unauthorized
	}
	var account map[string]any
	if provider, ok := client.(HDHiveAccountProvider); ok {
		account, err = provider.AccountInfo(ctx)
		if err != nil {
			return nil, hdhiveSearchError(err)
		}
		if !hdhiveAccountAuthorized(account) {
			return nil, resources.Unauthorized
		}
	} else if provider, ok := client.(HDHiveAuthorizationProvider); ok && !provider.Authorized(ctx) {
		return nil, resources.Unauthorized
	}
	tmdbID := ""
	if q.TMDBID > 0 {
		tmdbID = strconv.Itoa(q.TMDBID)
	}
	mediaType := q.MediaType
	if mediaType == "" && q.Season > 0 {
		mediaType = "tv"
	}
	found, err := searchHDHive(ctx, client, HDHiveSearchRequest{Query: q.Title, TMDBID: tmdbID, MediaType: mediaType, Page: 1})
	if err != nil {
		return nil, hdhiveSearchError(err)
	}
	items, _ := found["items"].([]HDHiveSearchItem)
	_, canIngest := client.(HDHive115Ingester)
	rows := make([]map[string]any, 0, len(items))
	blocked := false
	insufficientBlocked := false
	paidBlocked := q.Automatic && s.hdhivePaidUnlockBlocked()
	balance, balanceKnown := hdhiveNumber(account["points"])
	for _, item := range items {
		if item.Slug == "" || (item.MediaType != "" && mediaType != "" && item.MediaType != mediaType) ||
			(item.TMDBID != "" && tmdbID != "" && item.TMDBID != tmdbID) {
			continue
		}
		data := cloneMap(item.Raw)
		if data == nil {
			data = map[string]any{}
		}
		var resourceURL string
		if symedia {
			resourceURL, _ = resources.HDHive115Resource(data, item.Slug)
		}
		if resourceURL != "" {
			// The resource page path gives the pan when the response omits it.
			switch NormalizeHDHivePanType(data) {
			case "re0.me", "hdhive.com":
				data["pan_type"] = "115"
			}
		}
		if q.Automatic {
			if !IsHDHive115Resource(data) {
				continue
			}
		} else {
			if !IsHDHiveSupportedPanResource(data) {
				continue
			}
		}
		validation, _ := data["validate_status"].(string)
		if validation != "" && !strings.EqualFold(validation, "valid") && validation != "有效" {
			continue
		}
		data["validate_status"] = "valid"
		if pan := NormalizeHDHivePanType(data); pan != "" {
			data["pan_type"] = pan
		} else {
			data["pan_type"] = "115"
		}
		data["title"], data["name"], data["slug"] = item.Title, item.Title, item.Slug
		hasDirect115 := symediaHDHive115Share(data) != nil
		rawPoints, rawPointsKnown, hasRawPoints := hdhiveRawPointsCost(data)
		known := false
		if hasRawPoints {
			item.PointsCost, known = rawPoints, rawPointsKnown
		} else if item.PointsCost > 0 {
			known = true
		}
		if symedia {
			if hasDirect115 {
				item.Unlocked, item.PointsCost, known = true, 0, true
			} else {
				if !canIngest || resourceURL == "" {
					continue
				}
				item.PointsCost, known = symediaHDHiveUnlockCost(data)
				item.Unlocked = false // Ingest decides whether to unlock the resource.
				if q.MaxUnlockPoints == nil && !s.symediaGapUnlockPointsAllowed(ctx, item.PointsCost, known) {
					blocked = true
					continue
				}
			}
		} else if q.Automatic && !hasDirect115 && q.MaxUnlockPoints == nil && !s.gapUnlockPointsAllowed(ctx, known, item.PointsCost) {
			blocked = true
			continue
		}
		if q.MaxUnlockPoints != nil && !hasDirect115 && (!item.Unlocked || q.Automatic) {
			if !known || item.PointsCost < 0 || item.PointsCost > *q.MaxUnlockPoints {
				blocked = true
				continue
			}
		}
		data["unlock_points_known"] = known
		data["unlock_points"], data["is_unlocked"] = item.PointsCost, item.Unlocked
		if q.Automatic {
			data["hdhive_account_source"] = source
		}
		if data["share_size"] == nil {
			data["share_size"] = item.Size
		}
		if data["remark"] == nil {
			data["remark"] = item.Quality
		}
		if data["description"] == nil {
			data["description"] = item.SourceGroup
		}
		if paidBlocked && !hasDirect115 && !(known && item.PointsCost == 0) {
			insufficientBlocked = true
			continue
		}
		if known && !hasDirect115 && (!item.Unlocked || q.Automatic) && item.PointsCost > 0 && ((balanceKnown && item.PointsCost > balance) ||
			(q.MaxUnlockPoints != nil && item.PointsCost > *q.MaxUnlockPoints)) {
			blocked = true
			continue
		}
		rows = append(rows, data)
	}
	if len(rows) == 0 {
		if insufficientBlocked {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		if blocked {
			return nil, resources.PointsExceeded
		}
	}
	if symedia {
		slices.SortStableFunc(rows, func(left, right map[string]any) int {
			leftDirect := left["is_unlocked"] == true
			rightDirect := right["is_unlocked"] == true
			if leftDirect != rightDirect {
				if leftDirect {
					return -1
				}
				return 1
			}
			leftPoints, leftKnown := symediaHDHiveUnlockCost(left)
			rightPoints, rightKnown := symediaHDHiveUnlockCost(right)
			if leftKnown != rightKnown {
				if leftKnown {
					return -1
				}
				return 1
			}
			return cmp.Compare(leftPoints, rightPoints)
		})
	}
	return rows, nil
}

func hdhiveRawPointsCost(data map[string]any) (points int, known bool, present bool) {
	if data == nil {
		return 0, false, false
	}
	if data["unlock_points_known"] == false {
		return 0, false, true
	}
	for _, key := range []string{"unlock_points", "points_cost", "points", "score", "cost"} {
		val, exists := data[key]
		if !exists || val == nil {
			continue
		}
		n, ok := hdhiveNumber(val)
		if !ok || n < 0 {
			return 0, false, true
		}
		if !present || n > points {
			points = n
		}
		present = true
	}
	if !present {
		return 0, false, false
	}
	return points, true, true
}

func hdhiveNumber(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, number >= 0
	case int64:
		if number < 0 || number > math.MaxInt32 {
			return 0, false
		}
		return int(number), true
	case float64:
		if math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || number > math.MaxInt32 || math.Trunc(number) != number {
			return 0, false
		}
		return int(number), true
	case json.Number:
		n, err := number.Int64()
		if err != nil || n < 0 || n > math.MaxInt32 {
			return 0, false
		}
		return int(n), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(number))
		return n, err == nil && n >= 0
	}
	return 0, false
}

func hdhiveSearchError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	message := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, ErrPluginDisabled):
		return resources.Disabled
	case errors.Is(err, ErrDependencyNotConfigured), strings.Contains(message, "unauthorized"), strings.Contains(message, "http 401"), strings.Contains(message, "http 403"), strings.Contains(message, "未授权"):
		return resources.Unauthorized
	case resources.IsInsufficientPointsError(err):
		return resources.ErrHDHiveInsufficientPoints
	case strings.Contains(message, "积分超"):
		return resources.PointsExceeded
	case isRateLimitErr(err), strings.Contains(message, "限流"):
		return resources.RateLimited
	default:
		return resources.Failed
	}
}

// NormalizeHDHivePanType extracts a canonical pan type ("115", "quark", "ed2k",
// "magnet", or another lowercased pan identifier) from a raw HDHive search entry.
// Returns "" when no pan metadata or URL is present.
func NormalizeHDHivePanType(data map[string]any) string {
	if len(data) == 0 {
		return ""
	}
	for _, key := range []string{"website", "pan_type", "panType", "drive_type", "cloud_type", "pan"} {
		pan := strings.ToLower(extractHDHivePanToken(data[key]))
		if pan == "" {
			continue
		}
		switch pan {
		case "115", "115网盘", "115pan", "cloud115", "115.com", "115cdn.com", "anxia.com":
			return "115"
		case "quark", "夸克", "夸克网盘", "quarkpan", "pan.quark.cn", "quark.cn":
			return "quark"
		case "ed2k", "电驴":
			return "ed2k"
		case "magnet", "磁力", "磁力链接":
			return "magnet"
		case "123", "123pan", "123云盘":
			return "123"
		case "guangya", "光鸭", "光鸭云盘":
			return "guangya"
		default:
			return pan
		}
	}
	for _, key := range []string{"full_url", "fullUrl", "url", "share_url"} {
		rawURL, ok := data[key].(string)
		if !ok {
			continue
		}
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			continue
		}
		lower := strings.ToLower(rawURL)
		if strings.HasPrefix(lower, "magnet:") {
			return "magnet"
		}
		if strings.HasPrefix(lower, "ed2k:") {
			return "ed2k"
		}
		if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
			host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
			switch host {
			case "115.com", "115cdn.com", "anxia.com":
				return "115"
			case "pan.quark.cn", "quark.cn":
				return "quark"
			default:
				return host
			}
		}
	}
	return ""
}

// IsHDHive115Resource reports whether a raw HDHive search entry belongs to 115
// cloud storage (or omits pan metadata in minimal fixtures).
func IsHDHive115Resource(data map[string]any) bool {
	pan := NormalizeHDHivePanType(data)
	return pan == "" || pan == "115"
}

// IsHDHiveSupportedPanResource reports whether a raw HDHive search entry can be
// transferred via built-in plugins (115 direct transfer, quark115 plugin, or
// 115 offline download for magnet/ed2k).
func IsHDHiveSupportedPanResource(data map[string]any) bool {
	pan := NormalizeHDHivePanType(data)
	return pan == "" || pan == "115" || pan == "quark" || pan == "ed2k" || pan == "magnet"
}

func extractHDHivePanToken(raw any) string {
	switch v := raw.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return ""
	case json.Number:
		return strings.TrimSpace(v.String())
	case map[string]any:
		for _, nk := range []string{"slug", "code", "name", "type", "id", "key"} {
			if tok := extractHDHivePanToken(v[nk]); tok != "" {
				return tok
			}
		}
	}
	return ""
}
