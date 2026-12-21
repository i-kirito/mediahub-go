package resources

import (
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	insufficientPointsHTTPRe = regexp.MustCompile(`(?i)\b(?:http|status)\s*402\b`)
	cloud115SharePathRe      = regexp.MustCompile(`^/s/[a-zA-Z0-9_-]+/?$`)
)

// HDHive115Slug accepts only a 115 resource page on an HDHive origin.
func HDHive115Slug(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Port() != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "re0.me", "hdhive.com":
	default:
		return ""
	}
	slug, ok := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), "/resource/115/")
	if !ok || len(slug) != 32 {
		return ""
	}
	for _, ch := range slug {
		if !strings.ContainsRune("0123456789abcdefABCDEF", ch) {
			return ""
		}
	}
	return slug
}

// HDHive115Resource finds a 115 resource page in a search row. When expectedSlug
// is set, the returned page must match the candidate selected for transfer.
func HDHive115Resource(row map[string]any, expectedSlug string) (resourceURL, slug string) {
	for _, key := range []string{"url", "full_url", "share_url"} {
		raw, _ := row[key].(string)
		if id := HDHive115Slug(raw); id != "" && (expectedSlug == "" || id == expectedSlug) {
			return strings.TrimSpace(raw), id
		}
	}
	return "", ""
}

// IsInsufficientPointsText reports whether an upstream error or response text
// indicates that HDHive points balance is insufficient to unlock a paid item.
func IsInsufficientPointsText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "insufficient_points") ||
		strings.Contains(lower, "insufficient points") ||
		strings.Contains(lower, "积分不足") ||
		strings.Contains(lower, "余额不足") ||
		insufficientPointsHTTPRe.MatchString(lower)
}

// IsInsufficientPointsValue recursively inspects a decoded JSON payload for
// insufficient-points markers.
func IsInsufficientPointsValue(value any) bool {
	return isInsufficientPointsValueDepth(value, 0)
}

func isInsufficientPointsValueDepth(value any, depth int) bool {
	if value == nil || depth > 8 {
		return false
	}
	switch v := value.(type) {
	case string:
		return IsInsufficientPointsText(v)
	case map[string]any:
		for key, child := range v {
			if isInsufficientPointsStatusKey(key) && isHTTP402Value(child) {
				return true
			}
			if isInsufficientPointsValueDepth(child, depth+1) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if isInsufficientPointsValueDepth(child, depth+1) {
				return true
			}
		}
	}
	return false
}

func isInsufficientPointsStatusKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "code", "status", "status_code", "http_status", "http_code":
		return true
	default:
		return false
	}
}

func isHTTP402Value(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == "402"
	case float64:
		return val == 402
	case int:
		return val == 402
	case int64:
		return val == 402
	case json.Number:
		return strings.TrimSpace(val.String()) == "402"
	default:
		return false
	}
}

// IsInsufficientPointsError reports whether err represents an HDHive
// insufficient-points failure.
func IsInsufficientPointsError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrHDHiveInsufficientPoints) ||
		errors.Is(err, InsufficientPoints) ||
		IsInsufficientPointsText(err.Error())
}

// HDHiveCandidateFreeOrDirect reports whether an HDHive candidate row is safe
// to attempt without spending points: either it already carries a direct 115
// share link, is already unlocked, or has a confirmed unlock cost of 0 points.
func HDHiveCandidateFreeOrDirect(row map[string]any) bool {
	if len(row) == 0 {
		return false
	}
	for _, key := range []string{"share_url", "full_url", "url"} {
		raw, _ := row[key].(string)
		if isDirect115ShareURL(raw) {
			return true
		}
	}
	if row["is_unlocked"] == true {
		return true
	}
	if row["unlock_points_known"] == false {
		return false
	}
	for _, key := range []string{"unlock_points", "points_cost", "points", "score", "cost"} {
		val, exists := row[key]
		if !exists || val == nil {
			continue
		}
		points, ok := parseNonNegativeInt(val)
		return ok && points == 0
	}
	return false
}

func isDirect115ShareURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") || !cloud115SharePathRe.MatchString(u.Path) {
		return false
	}
	switch strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") {
	case "115.com", "115cdn.com", "anxia.com":
		return true
	default:
		return false
	}
}

func parseNonNegativeInt(value any) (int, bool) {
	switch n := value.(type) {
	case int:
		return n, n >= 0
	case int64:
		return int(n), n >= 0 && n <= math.MaxInt32
	case float64:
		if n < 0 || n > math.MaxInt32 || math.Trunc(n) != n {
			return 0, false
		}
		return int(n), true
	case json.Number:
		v, err := n.Int64()
		return int(v), err == nil && v >= 0 && v <= math.MaxInt32
	case string:
		v, err := strconv.Atoi(strings.TrimSpace(n))
		return v, err == nil && v >= 0
	default:
		return 0, false
	}
}
