package resources

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const TG = "tg"

type TGGapStatus string

const (
	TGGapMatched     TGGapStatus = "matched"
	TGGapTransferred TGGapStatus = "transferred"
	TGGapPending     TGGapStatus = "transfer_pending"
	TGGapDeferred    TGGapStatus = "transfer_deferred"
)

// TGRelease identifies one explicitly labelled episode in a public channel post.
type TGRelease struct {
	Title, ShareURL string
	Season, Episode int
}

var (
	tg115Path      = regexp.MustCompile(`^/s/[A-Za-z0-9_-]+/?$`)
	tgEpisode      = regexp.MustCompile(`(?i)S([0-9]{1,2})[ ._-]*E([0-9]{1,3})\b|第\s*([0-9]{1,2})\s*季\s*第\s*([0-9]{1,3})\s*集`)
	tgTitleLabel   = regexp.MustCompile(`^(?:名称|标题|剧名|资源名称)\s*[:：]\s*`)
	tgPack         = regexp.MustCompile(`(?i)^\s*(?:[-–—~～+&,，/、]|E[0-9]|第\s*[0-9]+\s*集|全[0-9]*集|合集|全集)`)
	tgOtherEpisode = regexp.MustCompile(`(?i)\b[SE][0-9]+\b|第\s*[0-9]+\s*[季集]`)
)

// TG115ShareCode validates the entire URL before it reaches a transfer client.
func TG115ShareCode(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Port() != "" || u.Fragment != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || !tg115Path.MatchString(u.EscapedPath()) {
		return ""
	}
	switch strings.ToLower(u.Host) {
	case "115.com", "www.115.com", "115cdn.com", "www.115cdn.com", "anxia.com", "www.anxia.com":
		return strings.Trim(strings.TrimPrefix(u.Path, "/s/"), "/")
	}
	return ""
}

func ParseTGRelease(text string, links []string) (TGRelease, bool) {
	var release TGRelease
	for _, raw := range links {
		code := TG115ShareCode(raw)
		if code == "" {
			continue
		}
		if release.ShareURL != "" && code != TG115ShareCode(release.ShareURL) {
			return TGRelease{}, false
		}
		if len(raw) > len(release.ShareURL) {
			release.ShareURL = strings.TrimSpace(raw)
		}
	}
	if release.ShareURL == "" {
		return TGRelease{}, false
	}
	matches := tgEpisode.FindAllStringSubmatchIndex(text, 2)
	if len(matches) != 1 {
		return TGRelease{}, false
	}
	m := matches[0]
	if tgPack.MatchString(text[m[1]:]) || tgOtherEpisode.MatchString(text[:m[0]]+" "+text[m[1]:]) {
		return TGRelease{}, false
	}
	prefix := strings.TrimSpace(text[:m[0]])
	if strings.Contains(prefix, "\n") {
		return TGRelease{}, false
	}
	release.Title = strings.Trim(tgTitleLabel.ReplaceAllString(prefix, ""), " #._-:：()（）【】")
	season, episode := m[2:4], m[4:6]
	if season[0] < 0 {
		season, episode = m[6:8], m[8:10]
	}
	release.Season, _ = strconv.Atoi(text[season[0]:season[1]])
	release.Episode, _ = strconv.Atoi(text[episode[0]:episode[1]])
	return release, TGTitleKey(release.Title) != "" && release.Episode > 0
}

func (r TGRelease) Matches(title string, season, episode int) bool {
	return r.Season == season && r.Episode == episode && TGTitleKey(r.Title) != "" &&
		TGTitleKey(r.Title) == TGTitleKey(title)
}

func (r TGRelease) MatchesVideo(name string) bool {
	ext := path.Ext(name)
	switch strings.ToLower(ext) {
	case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".ts", ".wmv", ".webm":
	default:
		return false
	}
	file, ok := ParseTGRelease(strings.TrimSuffix(name, ext), []string{r.ShareURL})
	return ok && r.Matches(file.Title, file.Season, file.Episode)
}

func TGTitleKey(title string) string {
	return strings.ToLower(strings.Join(strings.FieldsFunc(title, func(r rune) bool {
		return unicode.IsSpace(r) || r == '_' || r == '.'
	}), " "))
}
