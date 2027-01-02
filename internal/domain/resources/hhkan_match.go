package resources

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// HHKanMatchTarget describes the subscription/request media item being matched.
type HHKanMatchTarget struct {
	Title         string
	OriginalTitle string
	Aliases       []string
	MediaType     string // "movie" | "tv"
	TMDBID        int64
	Year          int
	Season        int
	PremiereDate  string // optional YYYY-MM-DD or RFC3339
	Now           time.Time
}

// HHKanMatchCandidate describes an hhkan search card and/or BT release candidate.
type HHKanMatchCandidate struct {
	CardTitle      string
	CardType       string
	CardSourceType string
	CardYear       string
	CardEpisodes   string
	CardTexts      []string
	Title          string
	Filename       string
	Remark         string
	Tags           []string
	Year           string
}

// HHKanMatchResult reports the outcome and human-readable reason for strict hhkan matching.
type HHKanMatchResult struct {
	Matched bool
	Reason  string
}

var (
	hhkanMatchBracketRe       = regexp.MustCompile(`\[[^\]]*\]|【[^】]*】`)
	hhkanMatchCornerBracketRe = regexp.MustCompile(`『([^』]*)』|「([^」]*)」`)
	hhkanMatchExtRe           = regexp.MustCompile(`(?i)\.(?:mkv|mp4|avi|ts|m2ts|iso|rmvb|mov)$`)
	hhkanMatchBannerContentRe = regexp.MustCompile(`(?i)(?:发布|字幕组|https?://|www\.|\.(?:com|net|org|cn|cc|tv|me|vip|top|xyz|club)\b|连载分集|全集打包|全集|分集|短剧|微短剧|ai\s*漫剧|杜比视界|无字片源|简繁|国语|粤语|中字|双语|多音轨|2160p|1080[pi]|720p|480p|4k|web-?dl|bluray|第\s*\d+\s*集)`)

	// Strict TV/episodic indicators (never match movie part markers like 第1幕 or 第二部).
	hhkanMatchTVCNRe = regexp.MustCompile(`(?:连载分集|全集打包|\[全集\]|【全集】|全集|全季|整季|\[分集\]|【分集】|全\s*\d+\s*[集话話期]|共\s*\d+\s*[集话話期]|更新至\s*第?\s*\d+|已完结|完结|第\s*\d{1,3}(?:\s*[-–—~～/、,，]\s*(?:第\s*)?\d{1,3})*\s*[集期]|第\s*(?:\d{1,2}|[一二三四五六七八九十]{1,3})\s*季)`)
	hhkanMatchTVENRe = regexp.MustCompile(`(?i)(?:s\d{1,2}(?:\s*[-–—~～]\s*s?\d{1,2})?(?:[ ._-]*e\d{1,3}(?:\s*[-–—~～]\s*e?\d{1,3})*)?|season[ ._-]*\d{1,2}|ep\.?[ ._-]*\d{1,3}(?:\s*[-–—~～]\s*(?:ep\.?)?\d{1,3})?|e\d{1,3}\s*[-–—~～]\s*e?\d{1,3}|episode[ ._-]*\d{1,3}|complete[ ._-]*(?:season|series))`)

	// Short drama tags per owner policy ("短剧只禁无tmdb的").
	hhkanMatchShortDramaTagRe = regexp.MustCompile(`(?i)(?:微短剧|ai\s*漫剧|[\[【(（]\s*短剧\s*[\]】)）])`)

	// Release-metadata cut boundaries applied AFTER stripping brackets/banners.
	hhkanMatchReleaseCutENRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（/])(?:s\d{1,2}(?:\s*[-–—~～]\s*s?\d{1,2})?(?:e\d{1,4}(?:\s*[-–—~～]\s*e?\d{1,4})*)?|season[ ._-]*\d{1,2}|ep\.?[ ._-]*\d{1,4}|(?:19[2-9]\d|20[0-3]\d)|2160p|1080[pi]|720p|480p|4k|uhd|hdr10\+?|hdr|sdr|dovi|dv|web-?dl|webdl|webrip|bluray|blu-?ray|bdrip|bdmv|remux|hdtv|hevc|x265|h\.?265|x264|h\.?264|av1|aac|ddp|dts|atmos|truehd|flac|10bit|8bit|complete)(?:$|[\s._\-\]\)】）/])`)
	hhkanMatchReleaseCutCNRe = regexp.MustCompile(`(?:第\s*\d{1,3}(?:\s*[-–—~～/、,，]\s*(?:第\s*)?\d{1,3})*\s*[集期]|全\s*\d*\s*[集期]|共\s*\d+\s*[集期]|年番\s*\d{1,2}|全集|连载分集|全集打包|杜比视界版本?|无字片源|60帧率版本?)`)
	hhkanMatchTVSeasonRe     = regexp.MustCompile(`(?i)(?:(?:^|[\s._\-\(（])(?:s\d{1,2}|season[ ._-]*\d{1,2})(?:$|[\s._\-\)）])|第\s*(?:\d{1,2}|[一二三四五六七八九十]{1,3})\s*季)`)
	hhkanMatchCJKGlueCutRe   = regexp.MustCompile(`[\p{Han}\p{Hiragana}\p{Katakana}\p{Hangul}]((?i:s\d{1,2}(?:e\d{1,4})?|ep?\d{1,4}|2160p|1080[pi]|720p|4k))(?:$|[\s._\-\]\)】）/])`)

	// Explicit sequel / installment extractors.
	hhkanMatchCNPartRe     = regexp.MustCompile(`第\s*(\d{1,2}|[一二三四五六七八九十]{1,2})\s*[幕部话話篇]`)
	hhkanMatchENPartRe     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:part|chapter|vol\.?|volume|bölüm|bolum)[ ._-]*(\d{1,2}|two|three|four|five|six|seven|eight|nine|ten|ii|iii|iv|v|vi|vii|viii|ix|x)(?:$|[^a-z0-9])`)
	hhkanMatchRomanTrailRe = regexp.MustCompile(`(?:^|[\s._\-:：])(II|III|IV|V|VI|VII|VIII|IX|X)(?:$|[\s._\-:：])`)
	hhkanMatchPureRomanRe  = regexp.MustCompile(`^(?:I|II|III|IV|V|VI|VII|VIII|IX|X)$`)
	hhkanMatchPartOnlyRe   = regexp.MustCompile(`(?i)^(?:part|vol\.?|volume|chapter)\s*\d+$`)

	// Four-digit release years (1920..2039).
	hhkanMatchYearRe = regexp.MustCompile(`(?:19[2-9]\d|20[0-3]\d)`)

	// Tech / codec / audio tokens stripped before extracting sequel integers.
	hhkanMatchTechNoiseRe = regexp.MustCompile(`(?i)(?:2160p|1080[pi]|720p|480p|4k|uhd|h\.?26[45]|x26[45]|av1|hdr10\+?|ddp\s*\d(?:\.\d)?|dts(?:-?hd)?(?:\s*ma)?\s*\d(?:\.\d)?|aac\s*\d(?:\.\d)?|ac3|atmos|truehd|flac|\d+\s*bit|\d+\s*fps|s\d{1,2}(?:e\d{1,3})?|ep?\d{1,3}|season\s*\d{1,2}|年番\s*\d{1,2}|第\s*\d{1,3}(?:\s*[-–—~～/]\s*\d{1,3})*\s*[集期]|全\s*\d*\s*[集期]|第\s*(?:\d{1,2}|[一二三四五六七八九十]{1,3})\s*季|\d+(?:\.\d)?\s*(?:gb|mb|tb|kb))`)

	// Trailing colon-prefix check (must end in an explicit sequel number >= 2).
	hhkanMatchSeqDigitsRe = regexp.MustCompile(`\d+`)
	hhkanMatchCNSeasonRe  = regexp.MustCompile(`第\s*(\d{1,2}|[一二三四五六七八九十]{1,3})\s*季`)
	hhkanMatchSSeasonRe   = regexp.MustCompile(`(?i)(?:s(\d{1,2})|season[ ._-]*(\d{1,2}))`)
)

// IsUnreleasedFutureMovie reports whether target is a movie whose release year
// or premiere date lies strictly in the future relative to target.Now (or time.Now()).
func IsUnreleasedFutureMovie(target HHKanMatchTarget) bool {
	if !strings.EqualFold(strings.TrimSpace(target.MediaType), "movie") {
		return false
	}
	now := target.Now
	if now.IsZero() {
		now = time.Now()
	}
	if pd := strings.TrimSpace(target.PremiereDate); pd != "" {
		if ts, err := time.Parse(time.RFC3339, pd); err == nil {
			if ts.After(now) {
				return true
			}
		} else if d, err := time.ParseInLocation(time.DateOnly, pd, now.Location()); err == nil {
			today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			if d.After(today) {
				return true
			}
		}
	}
	return target.Year > 0 && target.Year > now.Year()
}

// HasShortDramaSignal reports whether any provided text/label/tag marks a short drama
// (短剧 / 微短剧 / AI漫剧).
func HasShortDramaSignal(texts ...string) bool {
	for _, raw := range texts {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if s == "短剧" || s == "微短剧" || strings.EqualFold(s, "ai漫剧") {
			return true
		}
		if hhkanMatchShortDramaTagRe.MatchString(s) {
			return true
		}
	}
	return false
}

// HasTVEpisodicSignal reports whether text contains explicit TV series, season,
// or episodic release signals. Movie installment markers like 第1幕 or 第二部 return false.
func HasTVEpisodicSignal(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if hhkanMatchTVCNRe.MatchString(s) {
		return true
	}
	for _, loc := range hhkanMatchTVENRe.FindAllStringIndex(s, -1) {
		if hasAlphaNumBoundaries(s, loc[0], loc[1]) {
			return true
		}
	}
	return false
}

// CardHasTVSignal reports whether an hhkan search card carries unambiguous TV/series/short-drama signals.
// Labels like "动漫"/"动画" alone are NOT treated as TV so anime movies are not misclassified.
func CardHasTVSignal(cand HHKanMatchCandidate) bool {
	for _, raw := range []string{cand.CardType, cand.CardSourceType} {
		label := strings.ToLower(strings.TrimSpace(raw))
		if isUnambiguousTVCardType(label) {
			return true
		}
	}
	ep := strings.TrimSpace(cand.CardEpisodes)
	if ep != "" && (hhkanEpisodicLabel(strings.ToLower(ep)) || HasTVEpisodicSignal(ep)) {
		return true
	}
	for _, t := range cand.CardTexts {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt == "" {
			continue
		}
		if isUnambiguousTVCardType(lt) || hhkanEpisodicLabel(lt) || HasTVEpisodicSignal(t) {
			return true
		}
	}
	if HasTVEpisodicSignal(cand.CardTitle) {
		return true
	}
	return false
}

// CardHasMovieSignal reports whether an hhkan search card carries movie/film signals
// without overriding episodic evidence.
func CardHasMovieSignal(cand HHKanMatchCandidate) bool {
	for _, raw := range []string{cand.CardType, cand.CardSourceType} {
		label := strings.ToLower(strings.TrimSpace(raw))
		if hhkanFilmLabel(label) {
			return true
		}
	}
	meta := HHKanCardMetadata{
		Title:      cand.CardTitle,
		Type:       cand.CardType,
		SourceType: cand.CardSourceType,
		Year:       cand.CardYear,
		Episodes:   cand.CardEpisodes,
		Texts:      cand.CardTexts,
	}
	return !meta.allowsEpisodicMatch()
}

func isUnambiguousTVCardType(label string) bool {
	switch label {
	case "剧集", "电视剧", "连续剧", "国产剧", "美剧", "欧美剧", "港剧", "台剧", "日剧", "韩剧", "泰剧", "海外剧",
		"短剧", "微短剧", "ai漫剧", "综艺", "综艺纪录", "tv", "series":
		return true
	default:
		return false
	}
}

// TargetHasForeignAlias reports whether target carries an OriginalTitle or Alias
// written in a different script than Title (e.g. "夜行杀机" + "Nocturne").
func TargetHasForeignAlias(target HHKanMatchTarget) bool {
	baseScript := titleScript(target.Title)
	if baseScript == scriptNone {
		return false
	}
	check := func(s string) bool {
		sc := titleScript(s)
		return sc != scriptNone && sc != baseScript
	}
	if check(target.OriginalTitle) {
		return true
	}
	for _, a := range target.Aliases {
		if check(a) {
			return true
		}
	}
	return false
}

// ValidateHHKanCard checks whether an hhkan search result card is eligible to be probed
// for target. It returns (ok, titleMatched, reason). When TargetHasForeignAlias(target)
// is true, callers may still probe ok && !titleMatched cards so bilingual BT filenames
// can match target.OriginalTitle (e.g. 夜曲 -> Nocturne).
func ValidateHHKanCard(target HHKanMatchTarget, cand HHKanMatchCandidate) (ok bool, titleMatched bool, reason string) {
	mt := normalizeHHKanMediaType(target.MediaType)

	if IsUnreleasedFutureMovie(target) {
		return false, false, fmt.Sprintf("未上映未来年份电影 (%d)，暂缓匹配", target.Year)
	}

	if HasShortDramaSignal(append([]string{cand.CardType, cand.CardSourceType, cand.CardTitle, cand.CardEpisodes}, cand.CardTexts...)...) {
		if mt == "movie" {
			return false, false, "电影订阅禁止匹配短剧卡片"
		}
		if target.TMDBID <= 0 {
			return false, false, "无 TMDB 条目禁止匹配短剧"
		}
	}

	switch mt {
	case "movie":
		if CardHasTVSignal(cand) {
			return false, false, "电影订阅跳过剧集/短剧/综艺卡片"
		}
	case "tv":
		if CardHasMovieSignal(cand) {
			return false, false, "剧集订阅跳过电影卡片"
		}
		if target.Season > 0 {
			if okSeason, sReason := checkCardSeasonCompatibility(target, cand.CardTitle); !okSeason {
				return false, false, sReason
			}
		}
	}

	if target.Year > 0 {
		ignoreYears := collectYearsInTargets(target)
		years := collectHHKanYears(cand.CardYear, ignoreYears)
		if len(years) == 0 {
			years = ExtractCandidateYears(cand.CardTitle, ignoreYears)
		}
		if !yearsMatchTarget(mt, target.Year, target.Season, years) {
			return false, false, fmt.Sprintf("卡片年份与目标不符 (target=%d, cand=%v)", target.Year, years)
		}
	}

	matchedTitle, _ := matchTitleAgainstTarget(target, []string{cand.CardTitle}, mt == "tv")
	return true, matchedTitle, ""
}

// ValidateHHKanCandidate enforces strict media-type, short-drama policy, unreleased future movie,
// year, season, sequel-number, and title identity validation on an hhkan candidate.
func ValidateHHKanCandidate(target HHKanMatchTarget, cand HHKanMatchCandidate) HHKanMatchResult {
	mt := normalizeHHKanMediaType(target.MediaType)

	// 1. Unreleased future movie guard.
	if IsUnreleasedFutureMovie(target) {
		return HHKanMatchResult{Matched: false, Reason: fmt.Sprintf("未上映未来年份电影 (%d)，禁止自动匹配", target.Year)}
	}

	// 2. Short-drama policy: block short dramas when movie OR when target lacks TMDB ID.
	sdTexts := make([]string, 0, 7+len(cand.CardTexts)+len(cand.Tags))
	sdTexts = append(sdTexts, cand.CardType, cand.CardSourceType, cand.CardTitle, cand.CardEpisodes, cand.Title, cand.Filename, cand.Remark)
	sdTexts = append(sdTexts, cand.CardTexts...)
	sdTexts = append(sdTexts, cand.Tags...)
	if HasShortDramaSignal(sdTexts...) {
		if mt == "movie" {
			return HHKanMatchResult{Matched: false, Reason: "电影订阅禁止匹配短剧资源"}
		}
		if target.TMDBID <= 0 {
			return HHKanMatchResult{Matched: false, Reason: "无 TMDB 条目禁止匹配短剧"}
		}
	}

	// 3. Strict media-type guard.
	switch mt {
	case "movie":
		if CardHasTVSignal(cand) || HasTVEpisodicSignal(cand.Title) || HasTVEpisodicSignal(cand.Filename) {
			return HHKanMatchResult{Matched: false, Reason: "电影订阅禁止匹配剧集/分集/全集资源"}
		}
	case "tv":
		if CardHasMovieSignal(cand) {
			return HHKanMatchResult{Matched: false, Reason: "剧集订阅禁止匹配电影卡片"}
		}
		hasTV := HasTVEpisodicSignal(cand.Title) || HasTVEpisodicSignal(cand.Filename) || HasTVEpisodicSignal(cand.Remark) || CardHasTVSignal(cand)
		if !hasTV {
			return HHKanMatchResult{Matched: false, Reason: "剧集订阅禁止匹配无剧集/分集标识的纯电影资源"}
		}
		if target.Season > 0 {
			if okSeason, sReason := checkReleaseSeasonCompatibility(target, cand); !okSeason {
				return HHKanMatchResult{Matched: false, Reason: sReason}
			}
		}
	}

	// 4. Strict year guard.
	if target.Year > 0 {
		ignoreYears := collectYearsInTargets(target)
		var years []int
		years = append(years, collectHHKanYears(cand.CardYear, ignoreYears)...)
		years = append(years, collectHHKanYears(cand.Year, ignoreYears)...)
		years = append(years, ExtractCandidateYears(cand.Title, ignoreYears)...)
		years = append(years, ExtractCandidateYears(cand.Filename, ignoreYears)...)
		years = append(years, ExtractCandidateYears(cand.CardTitle, ignoreYears)...)
		if !yearsMatchTarget(mt, target.Year, target.Season, years) {
			return HHKanMatchResult{Matched: false, Reason: fmt.Sprintf("候选年份与目标不符 (target=%d, cand=%v)", target.Year, compactInts(years))}
		}
	}

	// 5. Strict title & sequel-number identity guard.
	stripTVSeason := mt == "tv"
	hasCardAndFile := strings.TrimSpace(cand.CardTitle) != "" && strings.TrimSpace(cand.Filename) != ""
	if hasCardAndFile {
		fileVariants := ExtractHHKanTitleVariants(cand.Filename, stripTVSeason)
		if ok, reason := matchTitleAgainstTarget(target, fileVariants, stripTVSeason); ok {
			return HHKanMatchResult{Matched: true}
		} else {
			cardVariants := ExtractHHKanTitleVariants(cand.CardTitle, stripTVSeason)
			cardOK, _ := matchTitleAgainstTarget(target, cardVariants, stripTVSeason)
			if cardOK && filenameIsForeignScriptWithoutTargetMatch(target, fileVariants) && !hasConflictingSequel(target, fileVariants) {
				return HHKanMatchResult{Matched: true}
			}
			if reason == "" {
				reason = "候选标题与目标不严格匹配"
			}
			return HHKanMatchResult{Matched: false, Reason: reason}
		}
	}

	rawTexts := make([]string, 0, 3)
	if strings.TrimSpace(cand.Filename) != "" {
		rawTexts = append(rawTexts, cand.Filename)
	}
	if strings.TrimSpace(cand.Title) != "" {
		rawTexts = append(rawTexts, cand.Title)
	}
	if len(rawTexts) == 0 && strings.TrimSpace(cand.CardTitle) != "" {
		rawTexts = append(rawTexts, cand.CardTitle)
	}
	var allVariants []string
	for _, rt := range rawTexts {
		allVariants = append(allVariants, ExtractHHKanTitleVariants(rt, stripTVSeason)...)
	}
	ok, reason := matchTitleAgainstTarget(target, allVariants, stripTVSeason)
	if !ok {
		if reason == "" {
			reason = "候选标题与目标不严格匹配"
		}
		return HHKanMatchResult{Matched: false, Reason: reason}
	}
	return HHKanMatchResult{Matched: true}
}

// ExtractHHKanTitleVariants cleans site banners, release tags, brackets, separators,
// and codec/quality suffixes and emits candidate title variants for strict matching.
func ExtractHHKanTitleVariants(raw string, stripTVSeason bool) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	s = hhkanMatchExtRe.ReplaceAllString(s, "")
	// Split on spaced middle dot " · " while preserving in-name dots like "埃什夫·泰克".
	segments := strings.Split(s, " · ")
	seen := make(map[string]struct{}, 8)
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(strings.Trim(v, " ._-[([【（:/|—–-"))
		if v == "" {
			return
		}
		if _, dup := seen[v]; dup {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}

	for _, seg := range segments {
		cleaned := cleanHHKanSegment(seg, stripTVSeason)
		if cleaned == "" {
			continue
		}
		add(cleaned)
		for _, sep := range []string{" / ", " | "} {
			if strings.Contains(cleaned, sep) {
				for _, part := range strings.Split(cleaned, sep) {
					add(part)
				}
			}
		}
		for _, part := range splitBilingualCJKASCII(cleaned) {
			add(part)
		}
	}
	return out
}

func cleanHHKanSegment(seg string, stripTVSeason bool) string {
	s := strings.TrimSpace(seg)
	if s == "" {
		return ""
	}
	// Strip corner brackets containing site banners/metadata; keep title text inside 『title』/「title」.
	s = hhkanMatchCornerBracketRe.ReplaceAllStringFunc(s, func(m string) string {
		inner := ""
		if sub := hhkanMatchCornerBracketRe.FindStringSubmatch(m); len(sub) >= 3 {
			if sub[1] != "" {
				inner = sub[1]
			} else {
				inner = sub[2]
			}
		}
		inner = strings.TrimSpace(inner)
		if inner == "" || hhkanMatchBannerContentRe.MatchString(inner) {
			return " "
		}
		return " " + inner + " "
	})
	// Strip square/lenticular metadata brackets (banners, [全集打包], [连载分集], [短剧], [杜比视界版本], etc.).
	s = hhkanMatchBracketRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	// Truncate at earliest release/quality/year/episode boundary (> 0 so titles starting with year/number survive).
	cut := len(s)
	if loc := hhkanMatchReleaseCutENRe.FindStringIndex(s); loc != nil && loc[0] > 0 && loc[0] < cut {
		cut = loc[0]
	}
	if loc := hhkanMatchReleaseCutCNRe.FindStringIndex(s); loc != nil && loc[0] > 0 && loc[0] < cut {
		cut = loc[0]
	}
	if stripTVSeason {
		if loc := hhkanMatchTVSeasonRe.FindStringIndex(s); loc != nil && loc[0] > 0 && loc[0] < cut {
			cut = loc[0]
		}
	}
	if loc := hhkanMatchCJKGlueCutRe.FindStringSubmatchIndex(s); loc != nil && len(loc) >= 4 && loc[2] > 0 && loc[2] < cut {
		cut = loc[2]
	}
	base := strings.TrimSpace(s[:cut])
	base = strings.Trim(base, " ._-[([【（:/|—–-")
	// Collapse redundant internal spacing left by stripped inline brackets (e.g. "夜曲  .Nocturne").
	base = collapseSpacesAndDots(base)
	return base
}

func collapseSpacesAndDots(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func splitBilingualCJKASCII(base string) []string {
	runes := []rune(base)
	for i := 0; i < len(runes)-1; i++ {
		if !isCJKRune(runes[i]) {
			continue
		}
		j := i + 1
		hasSep := false
		for j < len(runes) && (unicode.IsSpace(runes[j]) || runes[j] == '.' || runes[j] == '_') {
			hasSep = true
			j++
		}
		if !hasSep || j >= len(runes) || !isASCIILetter(runes[j]) {
			continue
		}
		rest := string(runes[j:])
		if containsCJKRune(rest) {
			continue
		}
		trimmedRight := strings.Trim(rest, " ._-")
		if asciiLetterCount(trimmedRight) < 2 {
			continue
		}
		if hhkanMatchPureRomanRe.MatchString(trimmedRight) || hhkanMatchPartOnlyRe.MatchString(trimmedRight) {
			continue
		}
		left := strings.TrimSpace(strings.TrimRight(string(runes[:i+1]), " ._-"))
		if left != "" && trimmedRight != "" {
			return []string{left, trimmedRight}
		}
	}
	return nil
}

// ExtractSequelNumber extracts the primary explicit sequel/installment number (1..20)
// from a cleaned title, ignoring 4-digit years, tech codecs, audio channels, and TV seasons.
func ExtractSequelNumber(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	s = hhkanMatchBracketRe.ReplaceAllString(s, " ")
	s = hhkanMatchTechNoiseRe.ReplaceAllString(s, " ")
	s = hhkanMatchYearRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}

	// 1. Explicit Chinese installment markers: 第1幕, 第4话, 第二部, 影三界篇 (only numeric/CN digit after 第).
	if m := hhkanMatchCNPartRe.FindStringSubmatch(s); len(m) >= 2 {
		if n := parseSmallNumberToken(m[1]); n >= 1 && n <= 20 {
			return n, true
		}
	}

	// 2. Explicit Latin/Turkish installment keywords: Part Two, Chapter 3, Bölüm 1.
	if m := hhkanMatchENPartRe.FindStringSubmatch(s); len(m) >= 2 {
		if n := parseSmallNumberToken(m[1]); n >= 1 && n <= 20 {
			return n, true
		}
	}

	// 3. Arabic integer 1..20 appearing after >= 2 non-digit title runes (ignores leading digits like "3 Idiots").
	for _, loc := range hhkanMatchSeqDigitsRe.FindAllStringIndex(s, -1) {
		start, end := loc[0], loc[1]
		digits := s[start:end]
		if len(digits) > 2 {
			continue
		}
		// Skip decimals like 5.1 / 2.0.
		if (start > 0 && s[start-1] == '.') || (end < len(s) && s[end] == '.') {
			continue
		}
		// Skip ASCII-letter-glued identifiers like x265 / H264 / V2 / MP4.
		if start > 0 && isASCIILetter(rune(s[start-1])) {
			continue
		}
		if end < len(s) && isASCIILetter(rune(s[end])) {
			continue
		}
		prefixRunes := countNonDigitLetterRunes(s[:start])
		if prefixRunes < 2 {
			continue
		}
		n, err := strconv.Atoi(digits)
		if err == nil && n >= 1 && n <= 20 {
			return n, true
		}
	}

	// 4. Case-sensitive uppercase Roman numerals II..X at token boundaries.
	if m := hhkanMatchRomanTrailRe.FindStringSubmatch(s); len(m) >= 2 {
		if n := parseRomanNumeral(m[1]); n >= 2 && n <= 10 {
			return n, true
		}
	}

	return 0, false
}

// ExtractCandidateYears extracts 4-digit release years (1920..2039) with non-digit boundaries,
// excluding any years present in ignoreYears.
func ExtractCandidateYears(raw string, ignoreYears map[int]bool) []int {
	if raw == "" {
		return nil
	}
	var out []int
	for _, loc := range hhkanMatchYearRe.FindAllStringIndex(raw, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && raw[start-1] >= '0' && raw[start-1] <= '9' {
			continue
		}
		if end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
			continue
		}
		y, err := strconv.Atoi(raw[start:end])
		if err != nil || ignoreYears[y] {
			continue
		}
		out = append(out, y)
	}
	return compactInts(out)
}

func collectHHKanYears(raw string, ignoreYears map[int]bool) []int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if y, err := strconv.Atoi(trimmed); err == nil && y >= 1920 && y <= 2039 && !ignoreYears[y] {
		return []int{y}
	}
	return ExtractCandidateYears(trimmed, ignoreYears)
}

func collectYearsInTargets(target HHKanMatchTarget) map[int]bool {
	var ignore map[int]bool
	scan := func(s string) {
		for _, loc := range hhkanMatchYearRe.FindAllStringIndex(s, -1) {
			start, end := loc[0], loc[1]
			if start > 0 && s[start-1] >= '0' && s[start-1] <= '9' {
				continue
			}
			if end < len(s) && s[end] >= '0' && s[end] <= '9' {
				continue
			}
			if y, err := strconv.Atoi(s[start:end]); err == nil {
				if ignore == nil {
					ignore = make(map[int]bool)
				}
				ignore[y] = true
			}
		}
	}
	scan(target.Title)
	scan(target.OriginalTitle)
	for _, a := range target.Aliases {
		scan(a)
	}
	return ignore
}

func yearsMatchTarget(mediaType string, targetYear, targetSeason int, candYears []int) bool {
	if targetYear <= 0 || len(candYears) == 0 {
		return true
	}
	for _, y := range candYears {
		if mediaType == "tv" && targetSeason > 1 {
			if y < targetYear-1 {
				return false
			}
			continue
		}
		diff := y - targetYear
		if diff < 0 {
			diff = -diff
		}
		if diff > 1 {
			return false
		}
	}
	return true
}

func checkCardSeasonCompatibility(target HHKanMatchTarget, cardTitle string) (bool, string) {
	if target.Season <= 0 || strings.TrimSpace(cardTitle) == "" {
		return true, ""
	}
	cardSeasons := extractAllSeasonNumbers(cardTitle)
	if len(cardSeasons) == 0 {
		return true, ""
	}
	allowed := allowedTargetSeasons(target)
	for _, s := range cardSeasons {
		if allowed[s] {
			return true, ""
		}
	}
	return false, fmt.Sprintf("卡片季号与目标不符 (target=S%02d, cand=%v)", target.Season, cardSeasons)
}

func checkReleaseSeasonCompatibility(target HHKanMatchTarget, cand HHKanMatchCandidate) (bool, string) {
	if target.Season <= 0 {
		return true, ""
	}
	allowed := allowedTargetSeasons(target)
	for _, field := range []string{cand.CardTitle, cand.Filename, cand.Title} {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		cov := ParseEpisodeCoverage(field, target.Season)
		if cov.HasOtherSeasonOnly {
			// Check whether target title itself carries a season marker (e.g. "小鲨鱼去郊游 第二季" with Season=1).
			seasons := extractAllSeasonNumbers(field)
			ok := false
			for _, s := range seasons {
				if allowed[s] {
					ok = true
					break
				}
			}
			if !ok {
				return false, fmt.Sprintf("候选季号与订阅季号不符 (target=S%02d)", target.Season)
			}
		}
	}
	return true, ""
}

func allowedTargetSeasons(target HHKanMatchTarget) map[int]bool {
	allowed := map[int]bool{}
	if target.Season > 0 {
		allowed[target.Season] = true
	}
	for _, s := range extractAllSeasonNumbers(target.Title) {
		allowed[s] = true
	}
	return allowed
}

func extractAllSeasonNumbers(raw string) []int {
	if raw == "" {
		return nil
	}
	var out []int
	for _, m := range hhkanMatchCNSeasonRe.FindAllStringSubmatch(raw, -1) {
		if n := parseSmallNumberToken(m[1]); n >= 1 && n <= 99 {
			out = append(out, n)
		}
	}
	for _, loc := range hhkanMatchSSeasonRe.FindAllStringSubmatchIndex(raw, -1) {
		if !hasAlphaNumBoundaries(raw, loc[0], loc[1]) {
			continue
		}
		n := hhkanNumber(raw, loc[2:4], loc[4:6])
		if n >= 1 && n <= 99 {
			out = append(out, n)
		}
	}
	return compactInts(out)
}

func collectTargetTitles(target HHKanMatchTarget, stripTVSeason bool) []string {
	var rawTargets []string
	addRaw := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		rawTargets = append(rawTargets, s)
		for _, sep := range []string{" / ", " | "} {
			if strings.Contains(s, sep) {
				for _, part := range strings.Split(s, sep) {
					if pt := strings.TrimSpace(part); pt != "" {
						rawTargets = append(rawTargets, pt)
					}
				}
			}
		}
	}
	addRaw(target.Title)
	addRaw(target.OriginalTitle)
	for _, a := range target.Aliases {
		addRaw(a)
	}
	seen := make(map[string]struct{}, len(rawTargets)*2)
	var out []string
	for _, rt := range rawTargets {
		for _, v := range ExtractHHKanTitleVariants(rt, stripTVSeason) {
			if _, dup := seen[v]; !dup {
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
	}
	return out
}

func matchTitleAgainstTarget(target HHKanMatchTarget, candVariants []string, stripTVSeason bool) (bool, string) {
	targetTitles := collectTargetTitles(target, stripTVSeason)
	if len(targetTitles) == 0 || len(candVariants) == 0 {
		return false, "目标或候选标题为空"
	}
	lastReason := "候选标题与目标不严格匹配"
	for _, tv := range targetTitles {
		for _, cv := range candVariants {
			ok, reason := strictTitleVariantMatches(tv, cv)
			if ok {
				return true, ""
			}
			if reason != "" {
				lastReason = reason
			}
		}
	}
	return false, lastReason
}

func strictTitleVariantMatches(targetTitle, candTitle string) (bool, string) {
	tTokens := tokenizeTitleCanonical(targetTitle)
	cTokens := tokenizeTitleCanonical(candTitle)
	if len(tTokens) == 0 || len(cTokens) == 0 {
		return false, ""
	}
	tCompact := strings.Join(tTokens, "")
	cCompact := strings.Join(cTokens, "")

	tSeq, tHasSeq := ExtractSequelNumber(targetTitle)
	cSeq, cHasSeq := ExtractSequelNumber(candTitle)
	if tHasSeq && (!cHasSeq || cSeq != tSeq) {
		return false, fmt.Sprintf("续集/部号不匹配 (target=%d, cand=%d)", tSeq, cSeq)
	}
	if !tHasSeq && cHasSeq && cSeq >= 2 {
		return false, fmt.Sprintf("续集/部号不匹配 (目标非续集, cand=%d)", cSeq)
	}

	if isPureASCIIString(tCompact) && isPureASCIIString(cCompact) {
		if slices.Equal(tTokens, cTokens) || tCompact == cCompact {
			return true, ""
		}
		return false, ""
	}
	if tCompact == cCompact {
		return true, ""
	}
	// Allow colon-prefix match ONLY when the prefix itself ends with an explicit sequel number >= 2
	// (e.g. "勇敢者游戏3：失控世界" matches "勇敢者游戏3", never "三星堆：未来往事" -> "三星堆").
	if prefix, _, hasColon := cutTitleColon(targetTitle); hasColon {
		pSeq, pHasSeq := ExtractSequelNumber(prefix)
		if pHasSeq && pSeq >= 2 {
			pCompact := strings.Join(tokenizeTitleCanonical(prefix), "")
			if pCompact != "" && pCompact == cCompact {
				return true, ""
			}
		}
	}
	return false, ""
}

func filenameIsForeignScriptWithoutTargetMatch(target HHKanMatchTarget, fileVariants []string) bool {
	if len(fileVariants) == 0 {
		return false
	}
	targetScripts := make(map[titleScriptKind]bool)
	for _, s := range collectTargetTitles(target, normalizeHHKanMediaType(target.MediaType) == "tv") {
		if sc := titleScript(s); sc != scriptNone {
			targetScripts[sc] = true
		}
	}
	if len(targetScripts) == 0 {
		return false
	}
	for _, fv := range fileVariants {
		sc := titleScript(fv)
		if sc == scriptNone || targetScripts[sc] {
			return false
		}
	}
	return true
}

func hasConflictingSequel(target HHKanMatchTarget, candVariants []string) bool {
	tSeq, tHasSeq := ExtractSequelNumber(target.Title)
	for _, cv := range candVariants {
		cSeq, cHasSeq := ExtractSequelNumber(cv)
		if tHasSeq && cHasSeq && cSeq != tSeq {
			return true
		}
		if !tHasSeq && cHasSeq && cSeq >= 2 {
			return true
		}
	}
	return false
}

func cutTitleColon(s string) (string, string, bool) {
	if idx := strings.IndexAny(s, "：:"); idx > 0 {
		return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+utf8LenAt(s, idx):]), true
	}
	return s, "", false
}

func utf8LenAt(s string, idx int) int {
	_, size := utf8.DecodeRuneInString(s[idx:])
	return size
}

func tokenizeTitleCanonical(s string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else if unicode.In(r, unicode.Mn) {
			// Skip combining marks (e.g. from Turkish 'İ' -> 'i' + U+0307).
			continue
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

type titleScriptKind uint8

const (
	scriptNone titleScriptKind = iota
	scriptCJK
	scriptLatin
	scriptMixed
)

func titleScript(s string) titleScriptKind {
	hasCJK := false
	hasLatin := false
	for _, r := range s {
		if isCJKRune(r) {
			hasCJK = true
		} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasLatin = true
		}
	}
	switch {
	case hasCJK && hasLatin:
		return scriptMixed
	case hasCJK:
		return scriptCJK
	case hasLatin:
		return scriptLatin
	default:
		return scriptNone
	}
}

func normalizeHHKanMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "film":
		return "movie"
	case "tv", "series", "show", "episode":
		return "tv"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func isCJKRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func containsCJKRune(s string) bool {
	for _, r := range s {
		if isCJKRune(r) {
			return true
		}
	}
	return false
}

func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isPureASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func asciiLetterCount(s string) int {
	n := 0
	for _, r := range s {
		if isASCIILetter(r) {
			n++
		}
	}
	return n
}

func countNonDigitLetterRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

func parseSmallNumberToken(tok string) int {
	tok = strings.TrimSpace(tok)
	if n, err := strconv.Atoi(tok); err == nil {
		return n
	}
	if n := hhkanChineseSeason(tok); n > 0 {
		return n
	}
	switch strings.ToLower(tok) {
	case "one", "i":
		return 1
	case "two", "ii":
		return 2
	case "three", "iii":
		return 3
	case "four", "iv":
		return 4
	case "five", "v":
		return 5
	case "six", "vi":
		return 6
	case "seven", "vii":
		return 7
	case "eight", "viii":
		return 8
	case "nine", "ix":
		return 9
	case "ten", "x":
		return 10
	default:
		return 0
	}
}

func parseRomanNumeral(tok string) int {
	switch tok {
	case "II":
		return 2
	case "III":
		return 3
	case "IV":
		return 4
	case "V":
		return 5
	case "VI":
		return 6
	case "VII":
		return 7
	case "VIII":
		return 8
	case "IX":
		return 9
	case "X":
		return 10
	default:
		return 0
	}
}

func compactInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}
