package resources

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
	tgRangePunct   = `[-－–—~～〜+&,，/、]`
	tgRangeWords   = `[至到和与及]`
	tgRangeJoin    = `(?:` + tgRangePunct + `|` + tgRangeWords + `)`
	tgEpisodeCount = `[0-9]+\s*[集话期]`
	tgTitleYear    = `\s*(?:18|19|20)[0-9]{2}\s*`
)

var (
	tgEpisode     = regexp.MustCompile(`(?i)S([0-9]{1,2})[ ._-]*E([0-9]{1,3})(?:\b|_)|第\s*([0-9]{1,2})\s*季\s*第\s*([0-9]{1,3})\s*集`)
	tgTitlePrefix = regexp.MustCompile(`^(?:[\s\p{Z}\p{S}\x{FE0E}\x{FE0F}\x{200D}._:：-]+|` +
		`(?:名称|标题|剧名|片名|资源名称)\s*[:：]|【新剧更新】|#国剧(?:[\s\p{Z}._-]+|$)|#)+`)
	tgTitleYearSuffix = regexp.MustCompile(`(?:\(` + tgTitleYear + `\)|（` + tgTitleYear + `）|\[` + tgTitleYear + `\]|【` + tgTitleYear +
		`】|[\s\p{Z}._]+` + tgTitleYear + `)$`)
	tgPack = regexp.MustCompile(`(?i)^\s*(?:` + tgRangePunct + `|` + tgRangeWords + `\s*(?:第\s*)?[0-9])|` +
		`全\s*(?:[0-9]+\s*[季集话期]|[季集])|共\s*` + tgEpisodeCount + `|` + tgEpisodeCount + `\s*全|更新至\s*第?\s*[0-9]+|合集|(?:^|[^a-z0-9])complete(?:$|[^a-z0-9])`)
	tgRange = regexp.MustCompile(`第\s*[0-9]+\s*[集话期]?\s*` + tgRangeJoin + `\s*(?:第\s*)?[0-9]+|` +
		`[0-9]+\s*` + tgRangeJoin + `\s*(?:第\s*)?` + tgEpisodeCount)
	tgOtherEpisode   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:S|EP?)[0-9]+(?:$|[^a-z0-9])|第\s*[0-9]+\s*季`)
	tgChineseEpisode = regexp.MustCompile(`第\s*([0-9]+)\s*[集话期]`)
	tgBareEpisode    = regexp.MustCompile(tgEpisodeCount)
	tgExtra          = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:sample|trailer|pv|specials?|sp|ova)[0-9]*(?:$|[^a-z0-9])|样片|预告|花絮|片花|番外|特典`)
)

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
	var matches [][]int
	for _, m := range tgEpisode.FindAllStringSubmatchIndex(text, -1) {
		if m[2] >= 0 && m[0] > 0 && isTGASCIIAlnum(text[m[0]-1]) {
			continue
		}
		matches = append(matches, m)
	}
	if len(matches) != 1 {
		return TGRelease{}, false
	}
	m := matches[0]
	prefix := strings.TrimSpace(text[:m[0]])
	release.Title = tgCleanReleaseTitle(prefix)
	if strings.Contains(release.Title, "\n") || tgOtherEpisode.MatchString(prefix) || tgChineseEpisode.MatchString(prefix) {
		return TGRelease{}, false
	}
	season, episode := m[2:4], m[4:6]
	end := m[5]
	if season[0] < 0 {
		season, episode = m[6:8], m[8:10]
		end = m[1]
	}
	release.Season, _ = strconv.Atoi(text[season[0]:season[1]])
	release.Episode, _ = strconv.Atoi(text[episode[0]:episode[1]])
	lineSuffix := text[end:]
	if nl := strings.IndexAny(lineSuffix, "\r\n"); nl >= 0 {
		lineSuffix = lineSuffix[:nl]
	}
	if !tgSingleEpisodeSuffix(lineSuffix, release.Episode) {
		return TGRelease{}, false
	}
	return release, TGTitleKey(release.Title) != "" && release.Episode > 0
}

func isTGASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func tgCleanReleaseTitle(prefix string) string {
	trimSuffix := func(title string) string {
		return strings.TrimRightFunc(title, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune("#._-:：", r)
		})
	}
	title := trimSuffix(tgTitlePrefix.ReplaceAllString(prefix, ""))
	if year := tgTitleYearSuffix.FindStringIndex(title); year != nil {
		// A numeric title can itself look like a year.
		base := trimSuffix(title[:year[0]])
		last, _ := utf8.DecodeLastRuneInString(base)
		if base != "" && !unicode.Is(unicode.Ps, last) {
			title = base
		}
	}
	for _, pair := range [...]struct{ open, close string }{{"(", ")"}, {"（", "）"}, {"【", "】"}, {"[", "]"}} {
		if rest, ok := strings.CutPrefix(title, pair.open); ok {
			if inner, ok := strings.CutSuffix(rest, pair.close); ok && !strings.ContainsAny(inner, pair.open+pair.close) {
				return strings.TrimSpace(inner)
			}
		}
	}
	return title
}

func tgSingleEpisodeSuffix(suffix string, episode int) bool {
	if tgPack.MatchString(suffix) || tgRange.MatchString(suffix) ||
		tgOtherEpisode.MatchString(suffix) || tgExtra.MatchString(suffix) {
		return false
	}
	// Validate each label in place so ranges and adjoining markers stay visible.
	labelEnd := 0
	for _, m := range tgChineseEpisode.FindAllStringSubmatchIndex(suffix, -1) {
		if tgBareEpisode.MatchString(suffix[labelEnd:m[0]]) {
			return false
		}
		before, _ := utf8.DecodeLastRuneInString(suffix[:m[0]])
		after, _ := utf8.DecodeRuneInString(suffix[m[1]:])
		n, err := strconv.Atoi(suffix[m[2]:m[3]])
		if err != nil || n != episode || m[0] == 0 || !tgLabelSeparator(before) ||
			(m[1] < len(suffix) && !tgLabelSeparator(after)) {
			return false
		}
		labelEnd = m[1]
	}
	return !tgBareEpisode.MatchString(suffix[labelEnd:])
}

func tgLabelSeparator(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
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
