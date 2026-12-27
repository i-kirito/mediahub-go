package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// EpisodeCoverage summarizes parsed episode coverage and pack indicators from
// a candidate release title or metadata string.
type EpisodeCoverage struct {
	Episodes           []int
	MaxEpisode         int
	ExplicitCount      int
	IsFullSeason       bool
	IsPartialIndicator bool
	HasOtherSeasonOnly bool
}

const maxParsedEpisode = 500

var (
	// Season-qualified episode expressions (boundary-checked around full match):
	// S01E23-E24, S01E23-24, S01.E01-E04, S01E23E24, S01E01-S01E04, S01E23
	covSeasonEpRangeRe = regexp.MustCompile(`(?i)s0?(\d{1,2})[ ._-]*e0*(\d{1,3})(?:\s*(?:[-–—~～]|至|到)\s*(?:s0?(\d{1,2})[ ._-]*)?e?0*(\d{1,3})|((?:e0*\d{1,3})+))?`)
	// Chinese season + episode range/single: 第1季第01-04集, 第1季第23集
	covCNSeasonEpRe = regexp.MustCompile(`第\s*0?(\d{1,2})\s*季\s*第\s*0*(\d{1,3})(?:\s*(?:[-–—~～]|至|到)\s*(?:第\s*)?0*(\d{1,3}))?\s*[集期话話]`)
	// Chained single E tokens inside S01E23E24
	covChainedERe = regexp.MustCompile(`(?i)e0*(\d{1,3})`)

	// Standalone season expressions (checked before season-less episode/full-season parsing):
	// S01, S01-S02, S01-02, Season 2, Season 1-2, 第2季, 第1-2季, 第一季..第二十季
	covSeasonRangeSRe       = regexp.MustCompile(`(?i)s0?(\d{1,2})\s*[-–—~～]\s*s?0?(\d{1,2})`)
	covSeasonSingleSRe      = regexp.MustCompile(`(?i)s0?(\d{1,2})`)
	covSeasonWordRangeRe    = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})\s*(?:[-–—~～]|to)\s*(?:season[ ._-]*)?0?(\d{1,2})`)
	covSeasonWordSingleRe   = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})`)
	covCNSeasonRangeRe      = regexp.MustCompile(`第\s*0?(\d{1,2})\s*(?:[-–—~～]|至|到)\s*(?:第\s*)?0?(\d{1,2})\s*季`)
	covCNSeasonSingleRe     = regexp.MustCompile(`第\s*0?(\d{1,2})\s*季`)
	covCNSeasonWordRangeRe  = regexp.MustCompile(`第\s*([一二三四五六七八九十]{1,3})\s*(?:[-–—~～]|至|到)\s*(?:第\s*)?([一二三四五六七八九十]{1,3})\s*季`)
	covCNSeasonWordSingleRe = regexp.MustCompile(`第\s*([一二三四五六七八九十]{1,3})\s*季`)

	// Up-to / total-count expressions implying episodes 1..N:
	// 全24集, 共24集, 总共24集, 24集全, 24集完结
	covTotalPrefixRe = regexp.MustCompile(`(?:全|共|总共)\s*0*(\d{1,3})\s*[集期话話]`)
	covTotalSuffixRe = regexp.MustCompile(`0*(\d{1,3})\s*[集期话話]\s*(?:全|完结|全集)`)
	// 更至第24集, 更新至24集, 更新到第24集, 连载至24集, 更至E24, 更新至EP24
	covUpdatedToCNRe   = regexp.MustCompile(`(?:(?:已)?更新(?:至|到)|更至|连载至|连载到)\s*(?:第\s*)?0*(\d{1,3})\s*[集期话話]`)
	covUpdatedNoToCNRe = regexp.MustCompile(`(?:已)?更新\s*(?:第\s*)?0*(\d{1,3})\s*[集期话話]`)
	covUpdatedShortRe  = regexp.MustCompile(`更\s*0*(\d{1,3})\s*[集期话話]`)
	covBareToCNRe      = regexp.MustCompile(`至\s*(?:第\s*)?0*(\d{1,3})\s*[集期话話]`)
	covUpdatedToENRe   = regexp.MustCompile(`(?i)(?:(?:已)?更新(?:至|到)?|更至|连载至)\s*(?:ep\.?|e)\s*0*(\d{1,3})`)

	// Chinese episode ranges:
	// 第 01-04 集, 第01-第04集, 第23集至第24集, 第23集-第24集, 第 05至10 集, 01-04集, 23集-24集, 05至10集
	covCNRangePrefixRe = regexp.MustCompile(`第\s*0*(\d{1,3})\s*[集期话話]?\s*(?:[-–—~～]|至|到)\s*(?:第\s*)?0*(\d{1,3})\s*[集期话話]`)
	covCNRangeBareRe   = regexp.MustCompile(`0*(\d{1,3})\s*[集期话話]?\s*(?:[-–—~～]|至|到)\s*(?:第\s*)?0*(\d{1,3})\s*[集期话話]`)
	// Chinese discrete list: 第23、24集, 第23, 24集, 第23/24集, 第23和24集, 第23&24集
	covCNListRe = regexp.MustCompile(`第\s*0*(\d{1,3})(?:\s*[,，、/&+和]\s*(?:第\s*)?0*(\d{1,3}))+\s*[集期话話]`)
	covDigitsRe = regexp.MustCompile(`\d{1,3}`)
	// Chinese single episode: 第23集, 第 23 集
	covCNSingleRe = regexp.MustCompile(`第\s*0*(\d{1,3})\s*[集期话話]`)

	// English season-less episode ranges / lists / singles (boundary-checked):
	// EP01-04, EP01-EP04, Ep.01-04, E01-E04, E23-E24, E23-24, E23~E24
	covENRangeRe  = regexp.MustCompile(`(?i)(?:ep\.?|episode|e)\s*0*(\d{1,3})\s*(?:[-–—~～]|至|到)\s*(?:ep\.?|e)?\s*0*(\d{1,3})`)
	covENListRe   = regexp.MustCompile(`(?i)(?:ep\.?|e)\s*0*(\d{1,3})(?:\s*[,，、/&+]\s*(?:ep\.?|e)\s*0*(\d{1,3}))+`)
	covENSingleRe = regexp.MustCompile(`(?i)(?:ep\.?|episode|e)\s*0*(\d{1,3})`)

	// Pack indicators
	covPartialRe = regexp.MustCompile(`(?i)(?:连载分集|连载中|更新中|\[分集\]|【分集】)`)
	covFullCNRe  = regexp.MustCompile(`(?:全集|整季|全季|已完结|完结)`)
	covFullENRe  = regexp.MustCompile(`(?i)(?:complete|full[ ._-]*season)`)

	// Resolution height patterns (boundary-checked)
	covRes2160Re = regexp.MustCompile(`(?i)(?:2160p?|4k|uhd)`)
	covRes1080Re = regexp.MustCompile(`(?i)(?:1080[pi]?|fhd)`)
	covRes720Re  = regexp.MustCompile(`(?i)720p?`)
	covRes480Re  = regexp.MustCompile(`(?i)480p?`)
)

// ParseEpisodeCoverage extracts explicit episode coverage and full/partial pack
// indicators from a release title or metadata text for targetSeason (0 = any season).
func ParseEpisodeCoverage(text string, targetSeason int) EpisodeCoverage {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return EpisodeCoverage{}
	}

	var cov EpisodeCoverage
	cov.IsPartialIndicator = covPartialRe.MatchString(raw)

	epSet := make(map[int]struct{})
	addEp := func(ep int) {
		if ep >= 1 && ep <= maxParsedEpisode {
			epSet[ep] = struct{}{}
		}
	}
	addRange := func(start, end int) {
		if start < 1 || end < start || end > maxParsedEpisode || end-start > maxParsedEpisode {
			return
		}
		for ep := start; ep <= end; ep++ {
			epSet[ep] = struct{}{}
		}
	}

	matchedTargetSeason := false
	matchedOtherSeason := false

	// Mask matched spans with spaces so season-qualified expressions (e.g. S02E23)
	// never leak into season-less parsers below.
	masked := []byte(raw)
	blankSpan := func(start, end int) {
		for i := start; i < end && i < len(masked); i++ {
			masked[i] = ' '
		}
	}

	// 1. Season-qualified English SxxEyy expressions.
	for _, loc := range covSeasonEpRangeRe.FindAllStringSubmatchIndex(raw, -1) {
		if !hasAlphaNumBoundaries(raw, loc[0], loc[1]) {
			continue
		}
		s1 := submatchInt(raw, loc[2], loc[3])
		e1 := submatchInt(raw, loc[4], loc[5])
		s2 := submatchInt(raw, loc[6], loc[7])
		e2 := submatchInt(raw, loc[8], loc[9])
		chained := submatchStr(raw, loc[10], loc[11])
		blankSpan(loc[0], loc[1])

		if targetSeason > 0 && s1 != targetSeason {
			matchedOtherSeason = true
			continue
		}
		if s2 > 0 && s2 != s1 {
			if targetSeason == 0 || s1 == targetSeason {
				matchedTargetSeason = true
				addEp(e1)
			}
			continue
		}
		matchedTargetSeason = true
		if e2 > 0 {
			addRange(e1, e2)
		} else {
			addEp(e1)
			if chained != "" {
				for _, cm := range covChainedERe.FindAllStringSubmatch(chained, -1) {
					if n, err := strconv.Atoi(cm[1]); err == nil {
						addEp(n)
					}
				}
			}
		}
	}

	// 2. Season-qualified Chinese 第X季第Y-Z集 expressions.
	work := string(masked)
	for _, loc := range covCNSeasonEpRe.FindAllStringSubmatchIndex(work, -1) {
		s1 := submatchInt(work, loc[2], loc[3])
		e1 := submatchInt(work, loc[4], loc[5])
		e2 := submatchInt(work, loc[6], loc[7])
		blankSpan(loc[0], loc[1])

		if targetSeason > 0 && s1 != targetSeason {
			matchedOtherSeason = true
			continue
		}
		matchedTargetSeason = true
		if e2 > 0 {
			addRange(e1, e2)
		} else {
			addEp(e1)
		}
	}

	// 2.5. Scan standalone explicit season markers before season-less parsing so
	// titles like "Sentencing.S02.2026.EP23-24" or "心诉 第二季 全24集" never leak
	// into a different targetSeason.
	if targetSeason > 0 {
		seasonMasked := slices.Clone(masked)
		blankSeasonSpan := func(start, end int) {
			for i := start; i < end && i < len(seasonMasked); i++ {
				seasonMasked[i] = ' '
			}
		}
		recordSeason := func(s int) {
			if s <= 0 {
				return
			}
			if s == targetSeason {
				matchedTargetSeason = true
			} else {
				matchedOtherSeason = true
			}
		}
		recordSeasonRange := func(s1, s2 int) {
			if s1 <= 0 || s2 < s1 || s2 > 99 {
				return
			}
			for s := s1; s <= s2; s++ {
				recordSeason(s)
			}
		}

		sWork := string(seasonMasked)
		for _, loc := range covSeasonWordRangeRe.FindAllStringSubmatchIndex(sWork, -1) {
			if !hasAlphaNumBoundaries(sWork, loc[0], loc[1]) {
				continue
			}
			s1 := submatchInt(sWork, loc[2], loc[3])
			s2 := submatchInt(sWork, loc[4], loc[5])
			if s1 >= 1 && s2 >= s1 {
				recordSeasonRange(s1, s2)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covSeasonWordSingleRe.FindAllStringSubmatchIndex(sWork, -1) {
			if !hasAlphaNumBoundaries(sWork, loc[0], loc[1]) {
				continue
			}
			if s := submatchInt(sWork, loc[2], loc[3]); s >= 1 {
				recordSeason(s)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covSeasonRangeSRe.FindAllStringSubmatchIndex(sWork, -1) {
			if !hasAlphaNumBoundaries(sWork, loc[0], loc[1]) {
				continue
			}
			s1 := submatchInt(sWork, loc[2], loc[3])
			s2 := submatchInt(sWork, loc[4], loc[5])
			if s1 >= 1 && s2 >= s1 {
				recordSeasonRange(s1, s2)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covSeasonSingleSRe.FindAllStringSubmatchIndex(sWork, -1) {
			if !hasAlphaNumBoundaries(sWork, loc[0], loc[1]) {
				continue
			}
			if s := submatchInt(sWork, loc[2], loc[3]); s >= 1 {
				recordSeason(s)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covCNSeasonRangeRe.FindAllStringSubmatchIndex(sWork, -1) {
			s1 := submatchInt(sWork, loc[2], loc[3])
			s2 := submatchInt(sWork, loc[4], loc[5])
			if s1 >= 1 && s2 >= s1 {
				recordSeasonRange(s1, s2)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covCNSeasonSingleRe.FindAllStringSubmatchIndex(sWork, -1) {
			if s := submatchInt(sWork, loc[2], loc[3]); s >= 1 {
				recordSeason(s)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covCNSeasonWordRangeRe.FindAllStringSubmatchIndex(sWork, -1) {
			s1 := hhkanChineseSeason(submatchStr(sWork, loc[2], loc[3]))
			s2 := hhkanChineseSeason(submatchStr(sWork, loc[4], loc[5]))
			if s1 >= 1 && s2 >= s1 {
				recordSeasonRange(s1, s2)
				blankSeasonSpan(loc[0], loc[1])
			}
		}
		sWork = string(seasonMasked)
		for _, loc := range covCNSeasonWordSingleRe.FindAllStringSubmatchIndex(sWork, -1) {
			if s := hhkanChineseSeason(submatchStr(sWork, loc[2], loc[3])); s >= 1 {
				recordSeason(s)
				blankSeasonSpan(loc[0], loc[1])
			}
		}

		if matchedOtherSeason && !matchedTargetSeason {
			return EpisodeCoverage{
				IsPartialIndicator: cov.IsPartialIndicator,
				HasOtherSeasonOnly: true,
			}
		}
	}

	// 3. Total-count / updated-to expressions (1..N).
	work = string(masked)
	for _, loc := range covTotalPrefixRe.FindAllStringSubmatchIndex(work, -1) {
		n := submatchInt(work, loc[2], loc[3])
		if n >= 1 && n <= maxParsedEpisode {
			addRange(1, n)
			if n > cov.ExplicitCount {
				cov.ExplicitCount = n
			}
			cov.IsFullSeason = true
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, loc := range covTotalSuffixRe.FindAllStringSubmatchIndex(work, -1) {
		if loc[0] > 0 && isASCIIDigit(work[loc[0]-1]) {
			continue
		}
		n := submatchInt(work, loc[2], loc[3])
		if n >= 1 && n <= maxParsedEpisode {
			addRange(1, n)
			if n > cov.ExplicitCount {
				cov.ExplicitCount = n
			}
			cov.IsFullSeason = true
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, loc := range covUpdatedToCNRe.FindAllStringSubmatchIndex(work, -1) {
		n := submatchInt(work, loc[2], loc[3])
		if n >= 1 && n <= maxParsedEpisode {
			addRange(1, n)
			if n > cov.ExplicitCount {
				cov.ExplicitCount = n
			}
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, re := range []*regexp.Regexp{covUpdatedNoToCNRe, covUpdatedShortRe} {
		for _, loc := range re.FindAllStringSubmatchIndex(work, -1) {
			if loc[0] > 0 {
				if prev, _ := utf8.DecodeLastRuneInString(work[:loc[0]]); isCadenceUpdatePrefixRune(prev) {
					continue
				}
			}
			n := submatchInt(work, loc[2], loc[3])
			if n >= 1 && n <= maxParsedEpisode {
				addRange(1, n)
				if n > cov.ExplicitCount {
					cov.ExplicitCount = n
				}
				blankSpan(loc[0], loc[1])
			}
		}
		work = string(masked)
	}
	for _, loc := range covUpdatedToENRe.FindAllStringSubmatchIndex(work, -1) {
		if loc[1] < len(work) && hhkanAlphaNum(work[loc[1]]) {
			continue
		}
		n := submatchInt(work, loc[2], loc[3])
		if n >= 1 && n <= maxParsedEpisode {
			addRange(1, n)
			if n > cov.ExplicitCount {
				cov.ExplicitCount = n
			}
			blankSpan(loc[0], loc[1])
		}
	}

	// 4. Chinese ranges (第 01-04 集 / 01-04集), bare 至N集, discrete lists (第23、24集), singles (第23集).
	work = string(masked)
	for _, loc := range covCNRangePrefixRe.FindAllStringSubmatchIndex(work, -1) {
		e1 := submatchInt(work, loc[2], loc[3])
		e2 := submatchInt(work, loc[4], loc[5])
		if e1 >= 1 && e2 >= e1 && e2 <= maxParsedEpisode {
			addRange(e1, e2)
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, loc := range covCNRangeBareRe.FindAllStringSubmatchIndex(work, -1) {
		if loc[0] > 0 && (isASCIIDigit(work[loc[0]-1]) || work[loc[0]-1] == '-') {
			continue
		}
		e1 := submatchInt(work, loc[2], loc[3])
		e2 := submatchInt(work, loc[4], loc[5])
		if e1 >= 1 && e2 >= e1 && e2 <= maxParsedEpisode {
			addRange(e1, e2)
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, loc := range covBareToCNRe.FindAllStringSubmatchIndex(work, -1) {
		if loc[0] > 0 {
			prev, _ := utf8.DecodeLastRuneInString(work[:loc[0]])
			if !isBareToAllowedPrevRune(prev) {
				continue
			}
		}
		n := submatchInt(work, loc[2], loc[3])
		if n >= 1 && n <= maxParsedEpisode {
			addRange(1, n)
			if n > cov.ExplicitCount {
				cov.ExplicitCount = n
			}
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, loc := range covCNListRe.FindAllStringSubmatchIndex(work, -1) {
		seg := work[loc[0]:loc[1]]
		for _, ds := range covDigitsRe.FindAllString(seg, -1) {
			if n, err := strconv.Atoi(ds); err == nil {
				addEp(n)
			}
		}
		blankSpan(loc[0], loc[1])
	}
	work = string(masked)
	for _, loc := range covCNSingleRe.FindAllStringSubmatchIndex(work, -1) {
		addEp(submatchInt(work, loc[2], loc[3]))
		blankSpan(loc[0], loc[1])
	}

	// 5. English season-less ranges (EP01-04, E23-E24), lists (E23,E24), singles (EP23, E23).
	work = string(masked)
	for _, loc := range covENRangeRe.FindAllStringSubmatchIndex(work, -1) {
		if !hasAlphaNumBoundaries(work, loc[0], loc[1]) {
			continue
		}
		e1 := submatchInt(work, loc[2], loc[3])
		e2 := submatchInt(work, loc[4], loc[5])
		if e1 >= 1 && e2 >= e1 && e2 <= maxParsedEpisode {
			addRange(e1, e2)
			blankSpan(loc[0], loc[1])
		}
	}
	work = string(masked)
	for _, loc := range covENListRe.FindAllStringSubmatchIndex(work, -1) {
		if !hasAlphaNumBoundaries(work, loc[0], loc[1]) {
			continue
		}
		seg := work[loc[0]:loc[1]]
		for _, ds := range covDigitsRe.FindAllString(seg, -1) {
			if n, err := strconv.Atoi(ds); err == nil {
				addEp(n)
			}
		}
		blankSpan(loc[0], loc[1])
	}
	work = string(masked)
	for _, loc := range covENSingleRe.FindAllStringSubmatchIndex(work, -1) {
		if !hasAlphaNumBoundaries(work, loc[0], loc[1]) {
			continue
		}
		addEp(submatchInt(work, loc[2], loc[3]))
		blankSpan(loc[0], loc[1])
	}

	if len(epSet) > 0 {
		cov.Episodes = make([]int, 0, len(epSet))
		for ep := range epSet {
			cov.Episodes = append(cov.Episodes, ep)
		}
		slices.Sort(cov.Episodes)
		cov.MaxEpisode = cov.Episodes[len(cov.Episodes)-1]
	} else {
		cov.HasOtherSeasonOnly = matchedOtherSeason && !matchedTargetSeason
		if !cov.HasOtherSeasonOnly && !cov.IsPartialIndicator && (covFullCNRe.MatchString(raw) || hasBoundedMatch(raw, covFullENRe)) {
			cov.IsFullSeason = true
		}
	}

	return cov
}

// MatchedEpisodes returns the sorted, deduplicated intersection of explicit
// coverage episodes with targets.
func (c EpisodeCoverage) MatchedEpisodes(targets []int) []int {
	if len(c.Episodes) == 0 || len(targets) == 0 {
		return nil
	}
	set := make(map[int]struct{}, len(c.Episodes))
	for _, ep := range c.Episodes {
		set[ep] = struct{}{}
	}
	out := make([]int, 0, len(targets))
	for _, ep := range targets {
		if _, ok := set[ep]; ok {
			out = append(out, ep)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// OverlappingEpisodes returns already-present episodes that this candidate pack
// also contains.
func (c EpisodeCoverage) OverlappingEpisodes(present []int) []int {
	if len(present) == 0 {
		return nil
	}
	if len(c.Episodes) > 0 {
		return c.MatchedEpisodes(present)
	}
	if c.IsFullSeason && !c.IsPartialIndicator {
		out := slices.Clone(present)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return nil
}

// EvaluateFollowCoverage enforces the ongoing_follow episode-coverage hard gate:
//   - When explicit episodes are parsed, candidate MUST cover at least one target episode.
//   - Ambiguous partial packs (e.g. [连载分集]) or unmarked packs without coverage proof
//     are strictly rejected.
//   - Generic full-season markers (全集/Complete) without an explicit episode count are
//     only accepted when the series is ended or no episodes are present yet.
func (c EpisodeCoverage) EvaluateFollowCoverage(targets []int, presentCount int, seriesEnded bool) ([]int, bool) {
	cleanTargets := compactPositiveInts(targets)
	if len(cleanTargets) == 0 {
		return nil, false
	}
	if len(c.Episodes) > 0 {
		matched := c.MatchedEpisodes(cleanTargets)
		return matched, len(matched) > 0
	}
	if c.HasOtherSeasonOnly || c.IsPartialIndicator {
		return nil, false
	}
	if c.IsFullSeason && (presentCount == 0 || seriesEnded) {
		return cleanTargets, true
	}
	return nil, false
}

// HHKanStableSlug builds a deterministic, non-empty, non-zero dedupe key for an
// HHKan BT resource, avoiding ephemeral index slugs like "hhkan:0:0".
func HHKanStableSlug(vodID, magnetID, magnet, title, btName string) string {
	if key := HHKanOfflineKey(strings.TrimSpace(magnet)); key != "" {
		return key
	}
	if mid := strings.TrimSpace(magnetID); mid != "" && mid != "0" {
		return HHKan + ":mid:" + mid
	}
	vod := strings.TrimSpace(vodID)
	if vod == "0" {
		vod = ""
	}
	seed := strings.ToLower(strings.TrimSpace(title)) + "|" +
		strings.ToLower(strings.TrimSpace(btName)) + "|" +
		strings.TrimSpace(magnet)
	sum := sha256.Sum256([]byte(seed))
	shortHash := hex.EncodeToString(sum[:8])
	if vod != "" {
		return HHKan + ":vod:" + vod + ":" + shortHash
	}
	return HHKan + ":hash:" + shortHash
}

// IsInvalidHHKanSlug reports whether slug is empty or the broken placeholder "hhkan:0:0".
func IsInvalidHHKanSlug(slug string) bool {
	s := strings.TrimSpace(slug)
	return s == "" || s == "hhkan:0:0"
}

// ParseResolutionHeight parses common video resolution markers from a title or path.
func ParseResolutionHeight(text string) int {
	switch {
	case hasBoundedMatch(text, covRes2160Re):
		return 2160
	case hasBoundedMatch(text, covRes1080Re):
		return 1080
	case hasBoundedMatch(text, covRes720Re):
		return 720
	case hasBoundedMatch(text, covRes480Re):
		return 480
	default:
		return 0
	}
}

// WouldDowngradePresentEpisodes returns true when a candidate pack with known
// resolution candHeight overlaps already-present episodes that have strictly
// higher resolution in the library.
func WouldDowngradePresentEpisodes(cov EpisodeCoverage, candHeight int, presentEpisodes []int, presentHeights map[int]int) bool {
	if candHeight <= 0 || len(presentHeights) == 0 || len(presentEpisodes) == 0 {
		return false
	}
	overlap := cov.OverlappingEpisodes(presentEpisodes)
	for _, ep := range overlap {
		if h := presentHeights[ep]; h > candHeight {
			return true
		}
	}
	return false
}

func hasAlphaNumBoundaries(s string, start, end int) bool {
	if start > 0 && hhkanAlphaNum(s[start-1]) {
		return false
	}
	if end < len(s) && hhkanAlphaNum(s[end]) {
		return false
	}
	return true
}

func hasBoundedMatch(s string, re *regexp.Regexp) bool {
	for _, loc := range re.FindAllStringIndex(s, -1) {
		if hasAlphaNumBoundaries(s, loc[0], loc[1]) {
			return true
		}
	}
	return false
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isCadenceUpdatePrefixRune(r rune) bool {
	switch r {
	case '日', '周', '天', '晚', '次', '连', '首', '加', '多', '单', '双', '每', '再', '今', '明', '停', '断', '追':
		return true
	default:
		return false
	}
}

func isBareToAllowedPrevRune(r rune) bool {
	if (r >= '0' && r <= '9') || r == '集' || r == '期' || r == '话' || r == '話' || r == '第' {
		return false
	}
	return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func submatchStr(s string, start, end int) string {
	if start < 0 || end < 0 || end > len(s) || start >= end {
		return ""
	}
	return s[start:end]
}

func submatchInt(s string, start, end int) int {
	raw := submatchStr(s, start, end)
	if raw == "" {
		return 0
	}
	n, _ := strconv.Atoi(raw)
	return n
}

func compactPositiveInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := make([]int, 0, len(in))
	for _, v := range in {
		if v > 0 {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
