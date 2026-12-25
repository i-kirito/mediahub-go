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

const (
	tgCNNumPattern   = `[零〇一二两三四五六七八九十百]{1,6}`
	tgNumOrCNPattern = `(?:[0-9]+|` + tgCNNumPattern + `)`
	tgShortNumOrCN   = `(?:[0-9]{1,4}|` + tgCNNumPattern + `)`
)

var (
	tgChineseDigits = map[rune]int{
		'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	tgNoiseURL      = regexp.MustCompile(`(?i)https?://[A-Za-z0-9._~:/?#@!$&'*+,;=%-]+`)
	tgNoiseBTIH     = regexp.MustCompile(`(?i)\burn:btih:[A-Za-z0-9]{32,40}\b`)
	tgNoiseED2KHash = regexp.MustCompile(`(?i)\|[0-9a-f]{32}\|`)
	tgNoisePasscode = regexp.MustCompile(`(?i)(?:提取码|访问码|密码|receive[_-]?code|pwd|password)[ \t]*[:：=][ \t]*[A-Za-z0-9_-]{1,32}`)
	tgNoiseCRC32    = regexp.MustCompile(`\[[0-9a-fA-F]{8}\]`)

	// tgEpisode matches explicit full season+episode labels: S01E05 / S01EP05 / S2025E01 / S01E1005
	// or 第01季第05集 / 第一季第五集 / 第01季.第05集 / 第01季第05话 / 第01季第05期.
	// Surrounding ASCII alphanumeric boundaries for SxxEyy are checked explicitly so separators are never consumed.
	tgEpisode        = regexp.MustCompile(`(?i)S([0-9]{1,4})[ ._-]*(?:EP|E)([0-9]{1,4})|第\s*([0-9]{1,4}|[零〇一二两三四五六七八九十百]{1,5})\s*季[ \t._-]*第\s*([0-9]{1,4}|[零〇一二两三四五六七八九十百]{1,6})\s*[集话話期]`)
	tgTitleLabel     = regexp.MustCompile(`^(?:名称|标题|剧名|资源名称)\s*[:：]\s*`)
	tgPackAfterMatch = regexp.MustCompile(`^\s*[-–—~～+&,，/、]`)
	tgPackOrRange    = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`合集`,
		`全集`,
		`(?:全|共)\s*` + tgNumOrCNPattern + `\s*[集话話期]`,
		`(?:更新至|更至|更新到|更到)\s*(?:第\s*)?(?:(?:EP|E)\s*[0-9]+|` + tgNumOrCNPattern + `)(?:\s*[集话話期])?`,
		`(?:^|[^A-Za-z0-9])(?:S[0-9]{1,4}[ ._-]*)?(?:EP|E)[0-9]{1,4}(?:\s*[-–—~～+&,，/、至到]\s*(?:S[0-9]{1,4}[ ._-]*)?(?:EP|E)?[0-9]{1,4})+(?:$|[^A-Za-z0-9])`,
		`(?:^|[^A-Za-z0-9])(?:S[0-9]{1,4}[ ._-]*)?(?:EP|E)[0-9]{1,4}(?:S[0-9]{1,4}[ ._-]*(?:EP|E)[0-9]{1,4}|(?:EP|E)[0-9]{1,4}|S[0-9]{1,4})+(?:$|[^A-Za-z0-9])`,
		`(?:^|[^A-Za-z0-9])S[0-9]{1,4}(?:\s*[-–—~～+&,，/、至到]\s*S?[0-9]{1,4})+(?:$|[^A-Za-z0-9])`,
		`第\s*` + tgShortNumOrCN + `(?:\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?` + tgShortNumOrCN + `)+\s*[集话話期]`,
		`第\s*` + tgShortNumOrCN + `\s*[集话話期]\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?` + tgShortNumOrCN + `\s*[集话話期]`,
		`第\s*` + tgShortNumOrCN + `\s*[集话話期]\s*[-–—~～至到]\s*[0-9]{1,3}(?:$|\.[A-Za-z]|[^A-Za-z0-9.季集话話期])`,
		`(?:^|[^0-9])[0-9]{1,4}(?:\s*[-–—~～+&,，/、至到]\s*[0-9]{1,4})+\s*[集话話期]`,
		`第\s*` + tgShortNumOrCN + `(?:\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?` + tgShortNumOrCN + `)+\s*季`,
		`第\s*` + tgShortNumOrCN + `\s*季\s*[-–—~～+&,，/、至到]\s*(?:第\s*)?` + tgShortNumOrCN + `\s*季`,
	}, "|"))
	tgSecondaryComposite = regexp.MustCompile(`(?i)S([0-9]+)[ ._-]*(?:EP|E)([0-9]+)`)
	tgSecondarySeason    = regexp.MustCompile(`(?i)(?:S|Season[ ._-]*)([0-9]+)|第\s*(` + tgNumOrCNPattern + `)\s*季`)
	tgSecondaryEpisode   = regexp.MustCompile(`(?i)(?:EP|E)([0-9]+)|第\s*(` + tgNumOrCNPattern + `)\s*[集话話期]|([0-9]+)\s*[集话話期]`)
	tgTrailingPrefixTag  = regexp.MustCompile(
		`(?i)(?:` +
			`[ \t._\-:：]*[\(（\[【][ \t]*(?:第\s*` + tgNumOrCNPattern + `\s*季(?:[ \t._\-:：]*(?:第\s*` + tgNumOrCNPattern + `\s*[集话話期]|[0-9]+\s*[集话話期]|(?:EP|E)[0-9]+))?|第\s*` + tgNumOrCNPattern + `\s*[集话話期]|[0-9]+\s*[集话話期]|(?:EP|E)[0-9]+|(?:S|Season[ ._-]*)[0-9]+)[ \t]*[\)）\]】]` +
			`|(?:^|[ \t._\-:：]+|(季|[\(（\[【]))(?:(?:EP|E)[0-9]+|(?:S|Season[ ._-]*)[0-9]+|[0-9]+\s*[集话話期])` +
			`|[ \t._\-:：]*第\s*` + tgNumOrCNPattern + `\s*(?:季|[集话話期])` +
			`)[ \t._\-:：]*$`,
	)
	tgLeadingSuffixASCIITag = regexp.MustCompile(
		`(?i)^(?:` +
			`S[0-9]{1,4}[ ._-]*(?:EP|E)[0-9]{1,4}` +
			`|第\s*` + tgNumOrCNPattern + `\s*季[ \t._\-:：]*(?:EP|E)[0-9]+` +
			`|(?:EP|E)[0-9]+` +
			`|(?:S|Season[ ._-]*)[0-9]+` +
			`)`,
	)
	tgLeadingSuffixNonASCIITag = regexp.MustCompile(
		`(?i)^(?:` +
			`[\(（\[【][ \t]*(?:S[0-9]{1,4}[ ._-]*(?:EP|E)[0-9]{1,4}|第\s*` + tgNumOrCNPattern + `\s*季(?:[ \t._\-:：]*(?:第\s*` + tgNumOrCNPattern + `\s*[集话話期]|[0-9]+\s*[集话話期]|(?:EP|E)[0-9]+))?|第\s*` + tgNumOrCNPattern + `\s*[集话話期]|[0-9]+\s*[集话話期]|(?:EP|E)[0-9]+|(?:S|Season[ ._-]*)[0-9]+)[ \t]*[\)）\]】]` +
			`|第\s*` + tgNumOrCNPattern + `\s*季(?:[ \t._\-:：]*(?:第\s*` + tgNumOrCNPattern + `\s*[集话話期]|[0-9]+\s*[集话話期]))?` +
			`|第\s*` + tgNumOrCNPattern + `\s*[集话話期]` +
			`|[0-9]+\s*[集话話期]` +
			`)`,
	)
)

func isTGASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isTGASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func parseTGNumber(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	allDigits := true
	for i := 0; i < len(raw); i++ {
		if !isTGASCIIDigit(raw[i]) {
			allDigits = false
			break
		}
	}
	if allDigits {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	total := 0
	current := 0
	for _, r := range raw {
		switch r {
		case '百':
			if current == 0 {
				current = 1
			}
			total += current * 100
			current = 0
		case '十':
			if current == 0 {
				current = 1
			}
			total += current * 10
			current = 0
		default:
			d, ok := tgChineseDigits[r]
			if !ok {
				return 0, false
			}
			current = current*10 + d
		}
	}
	return total + current, true
}

func maskTGNoise(text string) string {
	text = tgNoiseURL.ReplaceAllString(text, ".")
	text = tgNoiseBTIH.ReplaceAllString(text, ".")
	text = tgNoiseED2KHash.ReplaceAllString(text, "|.|")
	text = tgNoisePasscode.ReplaceAllString(text, ".")
	text = tgNoiseCRC32.ReplaceAllString(text, ".")
	return text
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
		season, okS := parseTGNumber(seasonStr)
		episode, okE := parseTGNumber(episodeStr)
		if !okS || !okE || episode <= 0 {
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
	for _, loc := range tgSecondaryComposite.FindAllStringSubmatchIndex(remainder, -1) {
		if (loc[0] > 0 && isTGASCIIAlnum(remainder[loc[0]-1])) || (loc[1] < len(remainder) && isTGASCIIAlnum(remainder[loc[1]])) {
			continue
		}
		s, okS := parseTGNumber(remainder[loc[2]:loc[3]])
		e, okE := parseTGNumber(remainder[loc[4]:loc[5]])
		if !okS || !okE || s != season || e != episode {
			return false
		}
	}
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
		n, ok := parseTGNumber(raw)
		if !ok || n != season {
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
		n, ok := parseTGNumber(raw)
		if !ok || n != episode {
			return false
		}
	}
	return true
}

func stripLeadingTGSuffixTags(suffix string) string {
	for {
		trimmed := strings.TrimLeft(suffix, " \t._:：")
		if loc := tgLeadingSuffixASCIITag.FindStringIndex(trimmed); loc != nil {
			if loc[1] == len(trimmed) || !isTGASCIIAlnum(trimmed[loc[1]]) {
				suffix = trimmed[loc[1]:]
				continue
			}
		}
		if loc := tgLeadingSuffixNonASCIITag.FindStringIndex(trimmed); loc != nil {
			suffix = trimmed[loc[1]:]
			continue
		}
		return suffix
	}
}

func stripMatchingOpenBracket(prefix, suffix string) (string, string) {
	trimmedSuffix := strings.TrimLeft(suffix, " \t._:：")
	if prefix == "" || trimmedSuffix == "" {
		return prefix, suffix
	}
	pairs := [][2]string{
		{"(", ")"},
		{"（", "）"},
		{"[", "]"},
		{"【", "】"},
	}
	for {
		stripped := false
		for _, pair := range pairs {
			if strings.HasSuffix(prefix, pair[0]) && strings.HasPrefix(trimmedSuffix, pair[1]) {
				prefix = strings.TrimRight(strings.TrimSuffix(prefix, pair[0]), " \t")
				suffix = strings.TrimPrefix(trimmedSuffix, pair[1])
				trimmedSuffix = strings.TrimLeft(suffix, " \t._:：")
				stripped = true
				break
			}
		}
		if !stripped {
			return prefix, suffix
		}
	}
}

func stripTrailingTGPrefixTags(prefix string) string {
	for {
		next := tgTrailingPrefixTag.ReplaceAllString(prefix, "$1")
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
	text = maskTGNoise(text)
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
	suffix := text[first.end:]
	for {
		prevPrefix := prefix
		prefix = stripTrailingTGPrefixTags(prefix)
		suffix = stripLeadingTGSuffixTags(suffix)
		prefix, suffix = stripMatchingOpenBracket(prefix, suffix)
		if prefix == prevPrefix {
			break
		}
	}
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
