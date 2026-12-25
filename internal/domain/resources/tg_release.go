package resources

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"mediahub-go/internal/gateway/cloud115"
)

const TG = "tg"
const TGShareInvalid Code = "tg_share_invalid"

type TGGapStatus string

const (
	TGGapMatched     TGGapStatus = "matched"
	TGGapTransferred TGGapStatus = "transferred"
	TGGapPending     TGGapStatus = "transfer_pending"
	TGGapDeferred    TGGapStatus = "transfer_deferred"
	TGGapFailed      TGGapStatus = "transfer_failed"
)

// TGRelease identifies one explicitly labelled episode in a public channel post.
type TGRelease struct {
	Title, ShareURL string
	Season, Episode int
}

var (
	// tgEpisode matches explicit full season+episode labels: S01E05 or 第01季第05集 / 第01季.第05集 / 第01季第05话.
	// Surrounding ASCII alphanumeric boundaries for SxxEyy are checked explicitly so separators are never consumed.
	tgEpisode        = regexp.MustCompile(`(?i)S([0-9]{1,2})[ ._-]*E([0-9]{1,3})|第\s*([0-9]{1,2})\s*季[ \t._-]*第\s*([0-9]{1,3})\s*[集话話]`)
	tgTitleLabel     = regexp.MustCompile(`^(?:名称|标题|剧名|资源名称)\s*[:：]\s*`)
	tgPackAfterMatch = regexp.MustCompile(`^\s*[-–—~～+&,，/、]`)
	tgPackOrRange    = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`合集`,
		`全集`,
		`(?:全|共)\s*[0-9]+\s*[集话話期]`,
		`(?:更新至|更至|更新到|更到)\s*(?:第\s*)?(?:EP|E)?\s*[0-9]+(?:\s*[集话話期])?`,
		`(?:^|[^A-Za-z0-9])(?:S[0-9]{1,2}[ ._-]*)?(?:EP|E)[0-9]{1,3}\s*[-–—~～+&,，/、至到]\s*(?:S[0-9]{1,2}[ ._-]*)?(?:EP|E)?[0-9]{1,3}(?:$|[^A-Za-z0-9])`,
		`(?:^|[^A-Za-z0-9])(?:S[0-9]{1,2}[ ._-]*)?(?:EP|E)[0-9]{1,3}(?:S[0-9]{1,2}|(?:EP|E)[0-9]{1,3})(?:$|[^A-Za-z0-9])`,
		`(?:^|[^A-Za-z0-9])S[0-9]{1,2}\s*[-–—~～+&,，/、至到]\s*S?[0-9]{1,2}(?:$|[^A-Za-z0-9])`,
		`第\s*[0-9]{1,3}(?:\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?[0-9]{1,3})+\s*[集话話期]`,
		`第\s*[0-9]{1,3}\s*[集话話期]\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?[0-9]{1,3}\s*[集话話期]?`,
		`(?:^|[^0-9])[0-9]{1,3}\s*[-–—~～+&,，/、至到]\s*[0-9]{1,3}\s*[集话話期]`,
		`第\s*[0-9]{1,2}(?:\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?[0-9]{1,2})+\s*季`,
		`第\s*[0-9]{1,2}\s*季\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?[0-9]{1,2}\s*季`,
	}, "|"))
	tgSecondarySeason   = regexp.MustCompile(`(?i)(?:S|Season[ ._-]*)([0-9]+)|第\s*([0-9]+)\s*季`)
	tgSecondaryEpisode  = regexp.MustCompile(`(?i)(?:EP|E)([0-9]+)|第\s*([0-9]+)\s*[集话話期]|([0-9]+)\s*[集话話期]`)
	tgTrailingPrefixTag = regexp.MustCompile(`(?i)(?:[\s._\-:：]*[\(（\[【]\s*(?:第\s*[0-9]+\s*季|第?\s*[0-9]+\s*[集话話期]|(?:EP|E)[0-9]+|(?:S|Season[ ._-]*)[0-9]+)\s*[\)）\]】]|(?:^|[\s._\-:：]+)(?:(?:EP|E)[0-9]+|(?:S|Season[ ._-]*)[0-9]+|[0-9]+\s*[集话話期])|[\s._\-:：]*第\s*[0-9]+\s*(?:季|[集话話期]))[\s._\-:：]*$`)
)

func isTGASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isTGASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

type tgEpisodeMatch struct {
	start, end      int
	season, episode int
}

func findTGEpisodeMatches(text string) ([]tgEpisodeMatch, bool) {
	raw := tgEpisode.FindAllStringSubmatchIndex(text, -1)
	if len(raw) == 0 {
		return nil, false
	}
	var out []tgEpisodeMatch
	for _, loc := range raw {
		var seasonStr, episodeStr string
		if loc[2] >= 0 {
			if (loc[0] > 0 && isTGASCIIAlnum(text[loc[0]-1])) || (loc[1] < len(text) && isTGASCIIAlnum(text[loc[1]])) {
				continue
			}
			seasonStr = text[loc[2]:loc[3]]
			episodeStr = text[loc[4]:loc[5]]
		} else {
			seasonStr = text[loc[6]:loc[7]]
			episodeStr = text[loc[8]:loc[9]]
		}
		season, errS := strconv.Atoi(seasonStr)
		episode, errE := strconv.Atoi(episodeStr)
		if errS != nil || errE != nil || episode <= 0 {
			return nil, false
		}
		out = append(out, tgEpisodeMatch{
			start:   loc[0],
			end:     loc[1],
			season:  season,
			episode: episode,
		})
	}
	return out, len(out) > 0
}

func maskTGMatchSpans(text string, matches []tgEpisodeMatch) string {
	var b strings.Builder
	b.Grow(len(text))
	pos := 0
	for _, m := range matches {
		if m.start > pos {
			b.WriteString(text[pos:m.start])
		}
		b.WriteByte(' ')
		pos = m.end
	}
	if pos < len(text) {
		b.WriteString(text[pos:])
	}
	return b.String()
}

func validateTGSecondaryTags(remainder string, season, episode int) bool {
	for _, loc := range tgSecondarySeason.FindAllStringSubmatchIndex(remainder, -1) {
		var raw string
		if loc[2] >= 0 {
			if (loc[0] > 0 && isTGASCIIAlnum(remainder[loc[0]-1])) || (loc[1] < len(remainder) && isTGASCIIAlnum(remainder[loc[1]])) {
				continue
			}
			raw = remainder[loc[2]:loc[3]]
		} else {
			raw = remainder[loc[4]:loc[5]]
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n != season {
			return false
		}
	}
	for _, loc := range tgSecondaryEpisode.FindAllStringSubmatchIndex(remainder, -1) {
		var raw string
		switch {
		case loc[2] >= 0:
			if (loc[0] > 0 && isTGASCIIAlnum(remainder[loc[0]-1])) || (loc[1] < len(remainder) && isTGASCIIAlnum(remainder[loc[1]])) {
				continue
			}
			raw = remainder[loc[2]:loc[3]]
		case loc[4] >= 0:
			raw = remainder[loc[4]:loc[5]]
		default:
			if loc[0] > 0 && isTGASCIIDigit(remainder[loc[0]-1]) {
				continue
			}
			raw = remainder[loc[6]:loc[7]]
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n != episode {
			return false
		}
	}
	return true
}

func stripTrailingTGPrefixTags(prefix string) string {
	for {
		next := tgTrailingPrefixTag.ReplaceAllString(prefix, "")
		if next == prefix {
			return prefix
		}
		prefix = next
	}
}

// TG115ShareCode validates the entire URL before it reaches a transfer client.
func TG115ShareCode(raw string) string {
	_, code, _ := cloud115.ParsePublicShareURL(raw)
	return code
}

func ParseTGRelease(text string, links []string) (TGRelease, bool) {
	var release TGRelease
	var shareCode, password string
	for _, raw := range links {
		clean, code, pass := cloud115.ParsePublicShareURL(raw)
		if code == "" {
			continue
		}
		if shareCode != "" && code != shareCode {
			return TGRelease{}, false
		}
		if shareCode == "" || (password == "" && pass != "") {
			release.ShareURL, shareCode, password = clean, code, pass
		}
	}
	if release.ShareURL == "" {
		return TGRelease{}, false
	}
	if tgPackOrRange.MatchString(text) {
		return TGRelease{}, false
	}
	matches, ok := findTGEpisodeMatches(text)
	if !ok {
		return TGRelease{}, false
	}
	first := matches[0]
	release.Season, release.Episode = first.season, first.episode
	for _, m := range matches {
		if m.season != release.Season || m.episode != release.Episode {
			return TGRelease{}, false
		}
		if tgPackAfterMatch.MatchString(text[m.end:]) {
			return TGRelease{}, false
		}
	}
	remainder := maskTGMatchSpans(text, matches)
	if !validateTGSecondaryTags(remainder, release.Season, release.Episode) {
		return TGRelease{}, false
	}
	prefix := strings.TrimSpace(text[:first.start])
	if strings.Contains(prefix, "\n") {
		return TGRelease{}, false
	}
	prefix = stripTrailingTGPrefixTags(prefix)
	release.Title = strings.Trim(tgTitleLabel.ReplaceAllString(prefix, ""), " #._-:：()（）【】")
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
