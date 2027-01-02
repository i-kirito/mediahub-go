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

type HHKanGapSearch func(context.Context, HHKanGapQuery) (HHKanGapCatalog, error)

type HHKanGapQuery struct {
	Title, OriginalTitle string
	TMDBID, Year, Season int
}

// HHKanGapCard holds the season and year verified against the requested series.
type HHKanGapCard struct {
	query  HHKanGapQuery
	Season int
	year   int
}

// HHKanCardMetadata contains the search fields used to validate a VOD card.
type HHKanCardMetadata struct {
	Title, Type, SourceType, Year, Episodes string
	Texts                                   []string
}

type HHKanCardMatch uint8

const (
	HHKanCardMatched HHKanCardMatch = iota
	HHKanCardSkippedType
	HHKanCardSkippedTitle
	HHKanCardSkippedSeason
	HHKanCardSkippedYear
)

type HHKanGapCatalog struct {
	Releases  []HHKanGapRelease
	ProbeMax  int
	AllowPack bool
	Searched  bool
	Cards     HHKanGapCardCounts
}

type HHKanGapCardCounts struct {
	Matched, SkippedType, SkippedTitle, SkippedSeason, SkippedYear int
}

type HHKanGapRelease struct {
	MagnetID   string
	Name       string
	cardSeason int
	Season     int
	Episodes   []int
	Year       int
	Resolve    func(context.Context) (name, link string, err error)
}

var (
	hhkanMagnetStart    = regexp.MustCompile(`(?i)^magnet:\?xt=urn:btih:[a-z0-9]+(?:&|$)`)
	hhkanED2K           = regexp.MustCompile(`^ed2k://\|file\|([^|]+)\|([0-9]+)\|([a-fA-F0-9]{32})\|/$`)
	hhkanCardSeason     = regexp.MustCompile(`(?i)(?:[ ._\-]+S([0-9]{1,2})|[ ._\-]*Season[ ._\-]+([0-9]{1,2})|\s*第\s*([0-9]{1,2}|[一二三四五六七八九十]{1,3})\s*季)$`)
	hhkanYear           = regexp.MustCompile(`(?:[ ._\-]+((?:19|20)[0-9]{2})|\s*[(（\[【]((?:19|20)[0-9]{2})[)）\]】])$`)
	hhkanEpisode        = regexp.MustCompile(`(?i)S([0-9]{1,2})[ ._\-]*E([0-9]{1,3})(?:\s*[-–—~～]\s*E?([0-9]{1,3}))?|第\s*([0-9]{1,2})\s*季\s*第\s*([0-9]{1,3})(?:\s*[-–—~～]\s*(?:第\s*)?([0-9]{1,3}))?\s*集`)
	hhkanExtra          = regexp.MustCompile(`(?i)预告|样片|花絮|幕后|彩蛋|特辑|电影|剧场版|番外|(?:^|[^0-9a-z])(?:teaser|trailer|sample|featurette|extras?|movie|specials?)(?:$|[^0-9a-z])`)
	hhkanTail           = regexp.MustCompile(`(?i)^(?:$|[\s._(\[（【-])`)
	hhkanMoreEpisodes   = regexp.MustCompile(`(?i)^\s*[-–—~～+&,，/、]|(?:^|[^0-9a-z])[SE][0-9]+(?:$|[^0-9a-z])|第\s*(?:[0-9]+|[一二三四五六七八九十]+)\s*[季集]|(?:^|[^0-9a-z])season[ ._\-]+[0-9]+(?:$|[^0-9a-z])|全\s*[0-9]*\s*集|全集|合集|(?:^|[^0-9a-z])complete(?:$|[^0-9a-z])`)
	hhkanChineseEpisode = regexp.MustCompile(`第\s*([0-9]{1,3})(?:\s*[-–—~～]\s*(?:第\s*)?([0-9]{1,3}))?\s*集`)
	hhkanDisplayPrefix  = regexp.MustCompile(`^\[(?:连载分集|全集|第\s*[0-9]{1,3}(?:\s*[-–—~～]\s*[0-9]{1,3})?\s*集)\]\s*·\s*`)
	hhkanPublisherHost  = regexp.MustCompile(`(?i)^www\.(?:[a-z0-9]+(?:-[a-z0-9]+)*\.)+[a-z]{2,16}$`)
	hhkanPublisherLabel = regexp.MustCompile(`(?i)^[\p{L}\p{N}][\p{L}\p{N}_-]*(?:发布|字幕组)(?:[\s:：]+(?:https?://)?(?:[a-z0-9]+(?:-[a-z0-9]+)*\.)+[a-z]{2,16}/?)?$`)
	hhkanReleaseEdition = regexp.MustCompile(`(?:[ ._\-]+年番[0-9]{1,2}|\s*\[60帧率版本\])$`)
	hhkanSeasonToken    = regexp.MustCompile(`(?i)S[0-9]+`)
	hhkanYearToken      = regexp.MustCompile(`(?:19|20)[0-9]{2}`)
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

var hhkanTitleReplacer = strings.NewReplacer("（", "(", "）", ")", "　", " ")

var hhkanEpisodeStatus = regexp.MustCompile(`^(?:(?:已)?更新(?:至|到)?|连载至|全)?\s*第?\s*[0-9]+\s*[集期](?:\s*(?:已)?完结)?$`)

func HHKanTitleKey(title string) string {
	base, _, _, _ := hhkanTitleMetadata(title)
	return TGTitleKey(base)
}

func hhkanTitleMetadata(title string) (string, int, int, bool) {
	title = strings.TrimSpace(hhkanTitleReplacer.Replace(title))
	var year, season int
	var hasSeason bool
	for {
		switch {
		case !hasSeason && hhkanCardSeason.MatchString(title):
			m := hhkanCardSeason.FindStringSubmatchIndex(title)
			season = hhkanNumber(title, m[2:4], m[4:6], m[6:8])
			if season == 0 && m[6] >= 0 {
				season = hhkanChineseSeason(title[m[6]:m[7]])
			}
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

func hhkanChineseSeason(value string) int {
	for i, name := range []string{
		"一", "二", "三", "四", "五", "六", "七", "八", "九", "十",
		"十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八", "十九", "二十",
	} {
		if value == name {
			return i + 1
		}
	}
	return 0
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

func (meta HHKanCardMetadata) allowsEpisodicMatch() bool {
	mediaType := strings.ToLower(strings.TrimSpace(meta.Type))
	sourceType := strings.ToLower(strings.TrimSpace(meta.SourceType))
	if (mediaType != "" && !hhkanEpisodicType(mediaType)) ||
		(sourceType != "" && !hhkanEpisodicType(sourceType)) {
		return false
	}
	episodes := strings.TrimSpace(meta.Episodes)
	if hhkanFilmLabel(strings.ToLower(episodes)) {
		return false
	}
	// The gateway can derive Type from genre labels, which can also describe films.
	hasEpisodicEvidence := hhkanSeriesType(mediaType) || hhkanSeriesType(sourceType) || hhkanEpisodicLabel(episodes)
	hasFilmStatus := hhkanFilmStatus(episodes)
	for _, text := range meta.Texts {
		label := strings.ToLower(strings.TrimSpace(text))
		if hhkanFilmLabel(label) {
			return false
		}
		hasEpisodicEvidence = hasEpisodicEvidence || hhkanEpisodicLabel(label)
		hasFilmStatus = hasFilmStatus || label == "正片" ||
			(strings.HasPrefix(label, "更新至") && hhkanFilmStatus(label))
	}
	// Native cards often omit Type, including cards with no status label at all.
	return !hasFilmStatus || hasEpisodicEvidence
}

func hhkanEpisodicLabel(label string) bool {
	return hhkanSeriesType(label) || label == "已完结" || label == "完结" || hhkanEpisodeStatus.MatchString(label)
}

func hhkanEpisodicType(label string) bool {
	switch label {
	case "动漫", "动画", "综艺纪录", "综艺", "anime":
		return true
	default:
		return hhkanSeriesType(label)
	}
}

func hhkanSeriesType(label string) bool {
	switch label {
	case "剧集", "电视剧", "连续剧", "国产剧", "美剧", "欧美剧", "港剧", "台剧", "日剧", "韩剧", "泰剧", "海外剧", "短剧",
		"tv", "series":
		return true
	default:
		return false
	}
}

func hhkanFilmLabel(label string) bool {
	switch label {
	case "电影", "movie", "film", "动作片", "剧情片", "喜剧片", "科幻片", "恐怖片", "爱情片", "战争片",
		"悬疑片", "惊悚片", "犯罪片", "奇幻片", "冒险片", "动画片", "纪录片", "微电影", "短片", "福利", "伦理":
		return true
	default:
		return false
	}
}

func hhkanFilmStatus(label string) bool {
	label = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(label, "更新至")))
	switch label {
	case "正片", "高清", "超清", "标清", "蓝光", "hd", "bd", "4k", "1080p", "720p":
		return true
	default:
		return false
	}
}

func (q HHKanGapQuery) MatchCard(meta HHKanCardMetadata) (HHKanGapCard, HHKanCardMatch) {
	if !meta.allowsEpisodicMatch() {
		return HHKanGapCard{}, HHKanCardSkippedType
	}
	base, yearInTitle, season, hasSeason := hhkanTitleMetadata(meta.Title)
	queryBase, queryYear, querySeason, hasQuerySeason := hhkanTitleMetadata(q.Title)
	if (hasQuerySeason && (querySeason < 1 || querySeason != q.Season)) ||
		(hasSeason && (season < 1 || season != q.Season)) {
		return HHKanGapCard{}, HHKanCardSkippedSeason
	}
	queryKey := TGTitleKey(queryBase)
	if hhkanExtra.MatchString(meta.Title) || hhkanMoreEpisodes.MatchString(base) ||
		queryKey == "" || queryKey != TGTitleKey(base) {
		return HHKanGapCard{}, HHKanCardSkippedTitle
	}
	y, err := strconv.Atoi(strings.TrimSpace(meta.Year))
	if (meta.Year != "" && (err != nil || y < 1900 || y > 2099)) ||
		!hhkanYearsAgree(y, yearInTitle) || !hhkanYearsAgree(q.Year, queryYear) {
		return HHKanGapCard{}, HHKanCardSkippedYear
	}
	cardDate, seriesYear := max(y, yearInTitle), max(q.Year, queryYear)
	if season > 1 {
		if cardDate != 0 && cardDate < seriesYear {
			return HHKanGapCard{}, HHKanCardSkippedYear
		}
	} else if !hhkanYearsAgree(cardDate, seriesYear) {
		return HHKanGapCard{}, HHKanCardSkippedYear
	}
	return HHKanGapCard{query: q, Season: season, year: max(cardDate, seriesYear)}, HHKanCardMatched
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

// ParseRelease requires explicit episode bounds, including for season packs.
// The only inferred season comes from a VOD card already matched to the target season.
func (c HHKanGapCard) ParseRelease(name string) (HHKanGapRelease, bool) {
	name = stripHHKanPublisherPrefix(name)
	prefix := hhkanDisplayPrefix.FindString(name)
	name = strings.TrimPrefix(name, prefix)
	// A whole-series display label conflicts with a bounded episode file.
	if strings.HasPrefix(prefix, "[全集]") || hhkanExtra.MatchString(name) {
		return HHKanGapRelease{}, false
	}
	combined := hhkanEpisode.FindAllStringSubmatchIndex(name, 2)
	if len(combined) > 1 {
		return HHKanGapRelease{}, false
	}
	var marker []int
	var season, first, last int
	var hasRange bool
	if len(combined) == 1 {
		marker = combined[0]
		season = hhkanNumber(name, marker[2:4], marker[8:10])
		first = hhkanNumber(name, marker[4:6], marker[10:12])
		last = hhkanNumber(name, marker[6:8], marker[12:14])
		hasRange = marker[6] >= 0 || marker[12] >= 0
	} else {
		marker = hhkanChineseEpisode.FindStringSubmatchIndex(name)
		if marker == nil {
			return HHKanGapRelease{}, false
		}
		first = hhkanNumber(name, marker[2:4])
		last = hhkanNumber(name, marker[4:6])
		hasRange = marker[4] >= 0
	}
	if !hasRange {
		last = first
	}
	if ranges := hhkanChineseEpisode.FindStringSubmatchIndex(prefix); ranges != nil {
		labelFirst := hhkanNumber(prefix, ranges[2:4])
		labelLast := labelFirst
		if ranges[4] >= 0 {
			labelLast = hhkanNumber(prefix, ranges[4:6])
		}
		if first != labelFirst || last != labelLast {
			return HHKanGapRelease{}, false
		}
	}

	before, after := name[:marker[0]], name[marker[1]:]
	if strings.HasSuffix(before, "[") && strings.HasPrefix(after, "]") {
		before, after = strings.TrimSuffix(before, "["), strings.TrimPrefix(after, "]")
	}
	if !hhkanTail.MatchString(after) {
		return HHKanGapRelease{}, false
	}
	base, titleYear, titleSeason, explicitTitleSeason := hhkanTitleMetadata(strings.Trim(before, " ._-"))
	suffixSeasons := hhkanTokens(after, hhkanSeasonToken)
	if len(suffixSeasons) > 1 || (len(suffixSeasons) == 1 && (len(combined) != 0 || explicitTitleSeason)) ||
		(explicitTitleSeason && (len(combined) != 0 || titleSeason < 1)) {
		return HHKanGapRelease{}, false
	}
	if len(suffixSeasons) == 1 {
		t := suffixSeasons[0]
		season, _ = strconv.Atoi(after[t[0]+1 : t[1]])
		if season < 1 {
			return HHKanGapRelease{}, false
		}
		after = after[:t[0]] + " " + after[t[1]:]
	}
	if explicitTitleSeason {
		season = titleSeason
	}
	if season == 0 && len(combined) == 0 {
		season = c.Season
	}
	if season < 1 || season != c.query.Season || (c.Season != 0 && c.Season != season) ||
		first < 1 || last < first || last-first >= 100 || hhkanMoreEpisodes.MatchString(base) ||
		hhkanMoreEpisodes.MatchString(after) {
		return HHKanGapRelease{}, false
	}

	// Year tokens may appear on either side of the standalone season in the suffix.
	releaseYear := titleYear
	for _, token := range hhkanTokens(after, hhkanYearToken) {
		y, _ := strconv.Atoi(after[token[0]:token[1]])
		if !hhkanYearsAgree(releaseYear, y) {
			return HHKanGapRelease{}, false
		}
		releaseYear = y
	}
	if !hhkanYearsAgree(c.year, releaseYear) || !c.query.matchesReleaseTitle(base) {
		return HHKanGapRelease{}, false
	}
	episodes := make([]int, 0, last-first+1)
	for ep := first; ep <= last; ep++ {
		episodes = append(episodes, ep)
	}
	return HHKanGapRelease{Season: season, Episodes: episodes, Year: max(c.year, releaseYear), cardSeason: c.Season}, true
}

func stripHHKanPublisherPrefix(name string) string {
	prefix, suffix := "[", "]"
	switch {
	case strings.HasPrefix(name, "【"):
		prefix, suffix = "【", "】"
	case !strings.HasPrefix(name, "["):
		return name
	}
	label, rest, ok := strings.Cut(strings.TrimPrefix(name, prefix), suffix)
	if !ok || label == "" || len(label) > 160 || hhkanExtra.MatchString(label) ||
		hhkanMoreEpisodes.MatchString(label) || hhkanEpisode.MatchString(label) ||
		(!hhkanPublisherHost.MatchString(label) && !hhkanPublisherLabel.MatchString(label)) {
		return name
	}
	return strings.TrimSpace(rest)
}

func (q HHKanGapQuery) matchesReleaseTitle(base string) bool {
	queryBase, _, querySeason, hasQuerySeason := hhkanTitleMetadata(q.Title)
	if hasQuerySeason && (querySeason < 1 || querySeason != q.Season) {
		return false
	}
	queryKey := TGTitleKey(queryBase)
	key := TGTitleKey(base)
	if key != "" && (key == queryKey || key == TGTitleKey(q.OriginalTitle)) {
		return true
	}
	// Only known edition labels may follow the exact series name.
	for {
		p := hhkanReleaseEdition.FindStringIndex(base)
		if p == nil {
			return false
		}
		base = strings.TrimSpace(base[:p[0]])
		if key := TGTitleKey(base); key != "" && key == queryKey {
			return true
		}
	}
}

// Find token boundaries without consuming shared separators between adjacent tokens.
func hhkanTokens(text string, pattern *regexp.Regexp) [][]int {
	return slices.DeleteFunc(pattern.FindAllStringIndex(text, -1), func(p []int) bool {
		return (p[0] > 0 && hhkanAlphaNum(text[p[0]-1])) || (p[1] < len(text) && hhkanAlphaNum(text[p[1]]))
	})
}

func hhkanAlphaNum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func (r HHKanGapRelease) MatchesDetail(query HHKanGapQuery, name string) bool {
	card := HHKanGapCard{query: query, Season: r.cardSeason, year: r.Year}
	detail, ok := card.ParseRelease(name)
	return ok && detail.Season == r.Season && slices.Equal(detail.Episodes, r.Episodes)
}

// An ED2K file advertises a single filename. A magnet can omit its display name.
func (r HHKanGapRelease) MatchesLinkName(query HHKanGapQuery, link string) bool {
	if HHKanOfflineKey(link) == "" {
		return false
	}
	if m := hhkanED2K.FindStringSubmatch(link); len(m) > 0 {
		name, err := url.PathUnescape(m[1])
		return err == nil && len(r.Episodes) == 1 && r.MatchesDetail(query, name)
	}
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	names := u.Query()["dn"]
	return len(names) == 0 || (len(names) == 1 && (names[0] == "" || r.MatchesDetail(query, names[0])))
}
