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

// IsInsufficientPointsValue inspects explicit error/status fields of a decoded
// JSON payload for insufficient-points markers without scanning unrelated text
// fields such as media titles or folder names.
func IsInsufficientPointsValue(value any) bool {
	return isInsufficientPointsValueDepth(value, 0, false)
}

func isInsufficientPointsValueDepth(value any, depth int, inErrorField bool) bool {
	if value == nil || depth > 8 {
		return false
	}
	switch v := value.(type) {
	case string:
		return inErrorField && IsInsufficientPointsText(v)
	case map[string]any:
		for key, child := range v {
			if isInsufficientPointsStatusKey(key) {
				if isHTTP402Value(child) {
					return true
				}
				if s, ok := child.(string); ok && IsInsufficientPointsText(s) {
					return true
				}
				continue
			}
			if isInsufficientPointsMessageKey(key) {
				if s, ok := child.(string); ok && IsInsufficientPointsText(s) {
					return true
				}
				if isInsufficientPointsValueDepth(child, depth+1, true) {
					return true
				}
				continue
			}
			if isInsufficientPointsContainerKey(key) {
				if isInsufficientPointsValueDepth(child, depth+1, inErrorField) {
					return true
				}
			}
		}
	case []any:
		for _, child := range v {
			if isInsufficientPointsValueDepth(child, depth+1, inErrorField) {
				return true
			}
		}
	}
	return false
}

func isInsufficientPointsStatusKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "code", "error_code", "err_code", "status", "status_code", "http_status", "http_code":
		return true
	default:
		return false
	}
}

func isInsufficientPointsMessageKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "error", "err", "message", "msg", "detail", "details", "summary", "reason", "error_message", "err_msg":
		return true
	default:
		return false
	}
}

func isInsufficientPointsContainerKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "data", "raw_result", "result", "results", "errors":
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
// insufficient-points failure. When the error text embeds a JSON payload,
// only structured error/status fields of that JSON are inspected so unrelated
// fields (such as media titles) cannot cause false positives.
func IsInsufficientPointsError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrHDHiveInsufficientPoints) || errors.Is(err, InsufficientPoints) {
		return true
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return false
	}
	if idx := strings.IndexAny(msg, "{["); idx >= 0 {
		prefix := strings.TrimSpace(msg[:idx])
		if IsInsufficientPointsText(prefix) {
			return true
		}
		jsonPart := strings.TrimSpace(msg[idx:])
		var parsed any
		if json.Unmarshal([]byte(jsonPart), &parsed) == nil {
			return IsInsufficientPointsValue(parsed)
		}
		// Malformed/truncated JSON payload: do not fall back to broad text scan.
		return false
	}
	return IsInsufficientPointsText(msg)
}

// HDHiveCandidateFreeOrDirect reports whether an HDHive candidate row is safe
// to attempt without spending points: either it already carries a direct 115
// share link, or it has a confirmed non-fractional unlock cost of 0 points.
// An unverified is_unlocked flag without a direct 115 link is not sufficient.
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
	if row["unlock_points_known"] == false {
		return false
	}
	foundPoints := false
	for _, key := range []string{"unlock_points", "points_cost", "points", "score", "cost"} {
		val, exists := row[key]
		if !exists || val == nil {
			continue
		}
		points, ok := parseNonNegativeInt(val)
		if !ok || points != 0 {
			return false
		}
		foundPoints = true
	}
	return foundPoints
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
