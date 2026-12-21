package resources

import (
	"net/url"
	"strings"
)

// HDHive115Slug accepts only a 115 resource page on an HDHive origin.
func HDHive115Slug(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Port() != "" {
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
