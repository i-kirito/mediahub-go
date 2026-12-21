package resources

import (
	"net/url"
	"strings"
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
