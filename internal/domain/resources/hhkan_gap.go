package resources

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const HHKanSubmissionPending Code = "submission_pending"

const (
	hhkanMaxOfflineLinkBytes  = 4096
	hhkanMaxED2KFilenameBytes = 512
)

type HHKanGapSearch func(context.Context, string, int) (HHKanGapCatalog, error)

type HHKanGapCatalog struct {
	Releases  []HHKanGapRelease
	ProbeMax  int
	AllowPack bool
}

type HHKanGapRelease struct {
	MagnetID string
	Season   int
	Episodes []int
	Year     int
	Resolve  func(context.Context) (name, link string, err error)
}

var (
	hhkanMagnetStart  = regexp.MustCompile(`(?i)^magnet:\?xt=urn:btih:[a-z0-9]+(?:&|$)`)
	hhkanED2K         = regexp.MustCompile(`^ed2k://\|file\|([^|]+)\|([0-9]+)\|([a-fA-F0-9]{32})\|/$`)
	hhkanCardSeason   = regexp.MustCompile(`(?i)(?:[ ._\-]+S([0-9]{1,2})|\s*第\s*([0-9]{1,2})\s*季)$`)
	hhkanYear         = regexp.MustCompile(`(?:[ ._\-]+((?:19|20)[0-9]{2})|\s*[(（\[【]((?:19|20)[0-9]{2})[)）\]】])$`)
	hhkanEpisode      = regexp.MustCompile(`(?i)S([0-9]{1,2})[ ._\-]*E([0-9]{1,3})(?:\s*[-–—~～]\s*E?([0-9]{1,3}))?|第\s*([0-9]{1,2})\s*季\s*第\s*([0-9]{1,3})(?:\s*[-–—~～]\s*(?:第\s*)?([0-9]{1,3}))?\s*集`)
	hhkanExtra        = regexp.MustCompile(`(?i)预告|花絮|幕后|彩蛋|特辑|电影|剧场版|(?:^|[^0-9a-z])(?:teaser|trailer|sample|featurette|extras?|movie|specials?)(?:$|[^0-9a-z])`)
	hhkanTail         = regexp.MustCompile(`(?i)^(?:$|[\s._(\[（【-])`)
	hhkanMoreEpisodes = regexp.MustCompile(`(?i)^\s*[-–—~～+&,，/、]|(?:^|[^0-9a-z])[SE][0-9]+(?:$|[^0-9a-z])|第\s*[0-9]+\s*[季集]|全\s*[0-9]*\s*集|全集|合集|(?:^|[^0-9a-z])complete(?:$|[^0-9a-z])`)
)

// HHKanOfflineKey validates the entire URI and canonicalizes hex and base32 BTIH to the same key.
func HHKanOfflineKey(link string) string {
	if len(link) > hhkanMaxOfflineLinkBytes {
		return ""
	}
	if m := hhkanED2K.FindStringSubmatch(link); len(m) > 0 {
		size, err := strconv.ParseUint(m[2], 10, 64)
		if err == nil && size > 0 && len(m[1]) <= hhkanMaxED2KFilenameBytes && !strings.ContainsFunc(m[1], unicode.IsControl) {
			return HHKan + ":ed2k:" + strings.ToLower(m[3])
		}
		return ""
	}
	if !hhkanMagnetStart.MatchString(link) || strings.ContainsAny(link, "#") ||
		strings.ContainsFunc(link, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "magnet" {
		return ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query["xt"]) != 1 || !strings.HasPrefix(strings.ToLower(query.Get("xt")), "urn:btih:") {
		return ""
	}
	hash := query.Get("xt")[len("urn:btih:"):]
	var raw []byte
	switch len(hash) {
	case 40:
		raw, err = hex.DecodeString(hash)
	case 32:
		raw, err = base32.StdEncoding.DecodeString(strings.ToUpper(hash))
	}
	if err != nil || len(raw) != 20 {
		return ""
	}
	return HHKan + ":" + hex.EncodeToString(raw)
}

func HHKanTitleKey(title string) string {
	title = strings.NewReplacer("（", "(", "）", ")", "　", " ").Replace(title)
	base, _, _, _ := hhkanTitleMetadata(title)
	return TGTitleKey(base)
}

func hhkanTitleMetadata(title string) (string, int, int, bool) {
	title = strings.TrimSpace(title)
	var year, season int
	var hasSeason bool
	for {
		switch {
		case !hasSeason && hhkanCardSeason.MatchString(title):
			m := hhkanCardSeason.FindStringSubmatchIndex(title)
			season = hhkanNumber(title, m[2:4], m[4:6])
			title, hasSeason = title[:m[0]], true
		case year == 0 && hhkanYear.MatchString(title):
			m := hhkanYear.FindStringSubmatchIndex(title)
			year = hhkanNumber(title, m[2:4], m[4:6])
			title = title[:m[0]]
		default:
			return strings.Trim(title, " ._-"), year, season, hasSeason
		}
	}
}

func hhkanNumber(text string, slots ...[]int) int {
	for _, slot := range slots {
		if slot[0] >= 0 {
			num, _ := strconv.Atoi(text[slot[0]:slot[1]])
			return num
		}
	}
	return 0
}

func HHKanCardMatches(title, card, mediaType, cardYear string, year int) bool {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "剧集", "电视剧", "动漫", "动画", "短剧", "纪录片", "综艺纪录", "综艺", "tv", "series", "anime":
	default:
		return false
	}
	base, yearInTitle, _, _ := hhkanTitleMetadata(card)
	_, queryYear, _, _ := hhkanTitleMetadata(title)
	y, err := strconv.Atoi(strings.TrimSpace(cardYear))
	return (cardYear == "" || (err == nil && y >= 1900 && y <= 2099)) &&
		hhkanYearsAgree(year, queryYear, yearInTitle, y) && !hhkanExtra.MatchString(card) &&
		HHKanTitleKey(title) != "" && HHKanTitleKey(title) == TGTitleKey(base)
}

func hhkanYearsAgree(years ...int) bool {
	var year int
	for _, next := range years {
		if next == 0 {
			continue
		}
		if year != 0 && next != year {
			return false
		}
		year = next
	}
	return true
}

// ParseHHKanGapRelease requires explicit episode bounds, including for season packs.
func ParseHHKanGapRelease(title, card, cardYear, name string, year int) (HHKanGapRelease, bool) {
	m := hhkanEpisode.FindAllStringSubmatchIndex(name, 2)
	if len(m) != 1 || hhkanExtra.MatchString(name) {
		return HHKanGapRelease{}, false
	}
	p := m[0]
	prefix, suffix := strings.Trim(name[:p[0]], " ._-"), name[p[1]:]
	base, yearInName, _, embeddedSeason := hhkanTitleMetadata(prefix)
	_, yearInTitle, cardSeason, hasCardSeason := hhkanTitleMetadata(card)
	cardDate, _ := strconv.Atoi(strings.TrimSpace(cardYear))
	_, queryYear, _, _ := hhkanTitleMetadata(title)
	if embeddedSeason || !hhkanYearsAgree(year, queryYear, yearInTitle, cardDate, yearInName) ||
		TGTitleKey(base) != HHKanTitleKey(title) || !hhkanTail.MatchString(suffix) ||
		hhkanMoreEpisodes.MatchString(suffix) {
		return HHKanGapRelease{}, false
	}
	season := hhkanNumber(name, p[2:4], p[8:10])
	first := hhkanNumber(name, p[4:6], p[10:12])
	last := hhkanNumber(name, p[6:8], p[12:14])
	if last == 0 {
		last = first
	}
	if season < 1 || (hasCardSeason && cardSeason != season) || first < 1 || last < first || last-first >= 100 {
		return HHKanGapRelease{}, false
	}
	episodes := make([]int, 0, last-first+1)
	for ep := first; ep <= last; ep++ {
		episodes = append(episodes, ep)
	}
	return HHKanGapRelease{Season: season, Episodes: episodes, Year: max(year, queryYear, yearInTitle, cardDate, yearInName)}, true
}

func (r HHKanGapRelease) MatchesDetail(title, name string) bool {
	detail, ok := ParseHHKanGapRelease(title, "", "", name, r.Year)
	return ok && detail.Season == r.Season && slices.Equal(detail.Episodes, r.Episodes)
}

// An ED2K file advertises a single filename. A magnet can omit its display name.
func (r HHKanGapRelease) MatchesLinkName(title, link string) bool {
	if m := hhkanED2K.FindStringSubmatch(link); len(m) > 0 {
		name, err := url.PathUnescape(m[1])
		return err == nil && len(r.Episodes) == 1 && r.MatchesDetail(title, name)
	}
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	names := u.Query()["dn"]
	return len(names) == 0 || (len(names) == 1 && (names[0] == "" || r.MatchesDetail(title, names[0])))
}
