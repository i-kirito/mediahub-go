package cloud115

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var publicSharePath = regexp.MustCompile(`^/s/[A-Za-z0-9_-]+/?$`)
var publicSharePasscode = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// ParsePublicShareURL cleans URLs extracted from text and validates the whole
// share address before using it for an unattended lookup or transfer.
func ParsePublicShareURL(raw string) (clean, code, passcode string) {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Han, r) || (r > unicode.MaxASCII && unicode.IsPunct(r))
	}); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.TrimRight(raw, ".,);]}")
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") ||
		(u.Scheme != "http" && u.Scheme != "https") || !publicSharePath.MatchString(u.EscapedPath()) {
		return "", "", ""
	}
	switch strings.ToLower(u.Host) {
	case "115.com", "www.115.com", "115cdn.com", "www.115cdn.com", "anxia.com", "www.anxia.com":
	default:
		return "", "", ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", "", ""
	}
	for _, key := range []string{"password", "pwd", "receive_code"} {
		for _, v := range query[key] {
			if !publicSharePasscode.MatchString(v) || (passcode != "" && v != passcode) {
				return "", "", ""
			}
			passcode = v
		}
	}
	u.RawQuery, u.ForceQuery = "", false
	if passcode != "" {
		u.RawQuery = "password=" + passcode
	}
	return u.String(), strings.Trim(strings.TrimPrefix(u.Path, "/s/"), "/"), passcode
}
