package web

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	wecomLinkPattern   = regexp.MustCompile(`(?i)(?:https?://[a-z0-9./?%#&=+_~:@!,;\-$]+|(?:magnet:\?|ed2k://)[^\s"'<>()\[\]，。；、！【】]+)`)
	wecomSharePath     = regexp.MustCompile(`^/s/([a-zA-Z0-9_-]{3,64})/?$`)
	wecomPasscode      = regexp.MustCompile(`^[a-zA-Z0-9]{4}$`)
	wecomFollowingCode = regexp.MustCompile(`^[\s，。；、！【】,;:：]*[（(]?(?:提取码|访问码|密码)\s*[:：]?\s*([a-zA-Z0-9]{4})(?:[^a-zA-Z0-9]|$)`)
)

type wecom115Link struct {
	url      string
	key      string
	passcode string
	offline  bool
}

func extractWeCom115Links(content string) []wecom115Link {
	matches := wecomLinkPattern.FindAllStringIndex(content, -1)
	links := make([]wecom115Link, 0, len(matches))
	seen := make(map[string]int, len(matches))
	for i, m := range matches {
		raw := strings.TrimRight(content[m[0]:m[1]], ".,;!）")
		next := len(content)
		if i+1 < len(matches) {
			next = matches[i+1][0]
		}
		link, ok := parseWeCom115Link(raw, content[m[1]:next])
		if !ok {
			continue
		}
		if index, duplicate := seen[link.key]; duplicate {
			if links[index].passcode == "" {
				links[index].passcode = link.passcode
			}
			continue
		}
		seen[link.key] = len(links)
		links = append(links, link)
	}
	return links
}

func parseWeCom115Link(raw, after string) (wecom115Link, bool) {
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "magnet:?"):
		u, err := url.Parse(raw)
		if err != nil {
			return wecom115Link{}, false
		}
		xt := strings.ToLower(u.Query().Get("xt"))
		if xt == "" {
			return wecom115Link{}, false
		}
		return wecom115Link{url: raw, key: "magnet:" + xt, offline: true}, true
	case strings.HasPrefix(lower, "ed2k://"):
		parts := strings.Split(raw, "|")
		if len(parts) < 6 || !strings.EqualFold(parts[1], "file") || parts[4] == "" {
			return wecom115Link{}, false
		}
		return wecom115Link{url: raw, key: "ed2k:" + strings.ToLower(parts[4]), offline: true}, true
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Port() != "" {
		return wecom115Link{}, false
	}
	switch strings.TrimPrefix(strings.ToLower(u.Host), "www.") {
	case "115.com", "115cdn.com", "anxia.com":
	default:
		return wecom115Link{}, false
	}
	match := wecomSharePath.FindStringSubmatch(u.Path)
	if len(match) != 2 {
		return wecom115Link{}, false
	}
	passcode := ""
	for _, candidate := range []string{u.Query().Get("password"), u.Query().Get("receive_code"), u.Fragment} {
		if wecomPasscode.MatchString(candidate) {
			passcode = candidate
			break
		}
	}
	if passcode == "" {
		if m := wecomFollowingCode.FindStringSubmatch(after); len(m) == 2 {
			passcode = m[1]
		}
	}
	return wecom115Link{
		url:      "https://115.com/s/" + match[1],
		key:      "share:" + match[1],
		passcode: passcode,
	}, true
}
