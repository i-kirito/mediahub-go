package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
)

var (
	strmPickCodeRe        = regexp.MustCompile(`(?i)(?:/d/|pick_?code=|pc=)([a-z0-9]{10,32})`)
	tmdbIDInTextRe        = regexp.MustCompile(`(?i)tmdbid\s*=\s*(\d+)`)
	yearInTextRe          = regexp.MustCompile(`[\(（]((?:19|20)\d{2})[\)）]`)
	yearTokenRe           = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)\d{2})(?:[^0-9]|$)`)
	seasonDisplaySuffixRe  = regexp.MustCompile(`(?i)\s*[·•\-–—]\s*(?:S\d{1,2}|第\s*(?:\d+|[零〇一二两三四五六七八九十]{1,3})\s*季|特别篇|Specials?)\s*$`)
	errStopRefinerEmbyPage = errors.New("stop refiner emby page")
	probeSeasonEpRe        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})\s*[.\-_ ]?\s*ep?\.?\s*(\d{1,4})(?:[^0-9]|$)`)
	probeSeasonOnlyRe      = regexp.MustCompile(`(?i)(?:(?:^|[^a-z0-9])(?:season\s*(\d{1,2})|s(\d{1,2})|(\d{1,2})\s*(?:st|nd|rd|th)\s+season)(?:[^a-z0-9]|$))|(?:第\s*(\d{1,2})\s*季)`)
	probeChineseSeasonRe   = regexp.MustCompile(`第\s*([零〇一二两三四五六七八九十]{1,3})\s*季`)
	probeEpOnlyRe          = regexp.MustCompile(`(?i)(?:(?:^|[^a-z0-9])(?:episode|ep?)\.?\s*(\d{1,4})(?:[^0-9]|$))|(?:第\s*(\d{1,4})\s*[集话期])`)
	probeSpecialRe         = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:s00e\d{1,4}|sp\d{1,3}|ova\d{0,3}|oad\d{0,3}|specials?)(?:[^a-z0-9]|$)|特别篇|特典映像|番外篇`)
	probeGenericStripRe    = regexp.MustCompile(`(?i)(?:\{[^}]*\}|\[\s*(?:tmdb(?:id)?|imdb(?:id)?|tvdb(?:id)?)\s*[=:\-]\s*[^\]]*\]|[\(（\[【]\s*(?:19|20)\d{2}\s*[\)）\]】]|s\d{1,2}\s*[.\-_ ]?\s*ep?\.?\s*\d{1,4}|season\s*\d{1,2}|\d{1,2}\s*(?:st|nd|rd|th)\s+season|(?:episode|ep?)\.?\s*\d{1,4}|第\s*(?:\d{1,4}|[零〇一二两三四五六七八九十]{1,3})\s*[集话期季]|(?:cd|disc|disk|dvd|part|pt)\.?\s*\d{1,2}|2160[pi]|1080[pi]|720p|576p|540p|480p|360p|4k|uhd|fhd|hd|sd|hevc|x265|h\.?265|h\.?264|x264|avc|av1|vp9|web[\-.\s]?dl|webrip|bluray|blu[\-.\s]?ray|remux|hdtv|hdr10\+?|hdr|dovi|dv|aac|ac3|eac3|ddp|dts(?:\-hd)?|truehd|flac|atmos|10bit|8bit|\d{2,3}\s*fps|(?:2\.0|5\.1|7\.1)(?:ch)?|sp\d*|ova\d*|oad\d*)`)
	probeStemBeforeEpRe    = regexp.MustCompile(`(?i)^(.*?)(?:[\s.\-_]+)?(?:s\d{1,2}\s*[.\-_ ]?\s*ep?\.?\s*\d{1,4}|第\s*\d{1,4}\s*[集话期])`)
	probeTrailingYearRe    = regexp.MustCompile(`(?:[\s.\-_]+)((?:19|20)\d{2})\s*$`)
	probeContiguousDigitRe = regexp.MustCompile(`\d+`)
	probeMediaExts         = map[string]bool{
		".mkv": true, ".mp4": true, ".m4v": true, ".ts": true, ".m2ts": true,
		".avi": true, ".mov": true, ".wmv": true, ".flv": true,
		".rmvb": true, ".webm": true, ".iso": true, ".mpg": true, ".mpeg": true,
	}
	probeSearchRoots     = []string{"/media", "/media/115/115影视", "/volume1/media", "/volume1/media/115/115影视"}
	defaultLocalMountDir = []string{"/cloud115", "/media", "/media/115", "/media/115/115影视", "/volume1/media", "/volume1/media/115/115影视"}
)

const (
	maxRefinerProbeBatchLimit      = 20000
	defaultRefinerProbePacingDelay = 450 * time.Millisecond
	refinerProbeConsecutiveFailCap = 5
)

type refinerProbeState struct {
	running          bool
	paused           bool
	pauseReason      string
	onlyAnomaly      bool
	forceReprobe     bool
	purgedDirtyCache int64
	startedAt        time.Time
	finishedAt       time.Time
	total            int
	processed        int
	updated          int
	skipped          int
	failed           int
	lastError        string
	lastItem         string
	cancel           context.CancelFunc
}

type refinerProbeItemResult struct {
	Item         RefinerItem `json:"item"`
	Probed       bool        `json:"probed"`
	CacheHit     bool        `json:"cache_hit,omitempty"`
	Source       string      `json:"source"` // "cache" | "115_video" | "115_header" | "local_header" | "115_search" | "emby_detail" | "filename"
	PickCode     string      `json:"pick_code,omitempty"`
	FileID       string      `json:"file_id,omitempty"`
	Message      string      `json:"message,omitempty"`
	RateLimit    bool        `json:"rate_limited,omitempty"`
	UsedCloud115 bool        `json:"-"`
}

// RefinerWebhookEvent carries media-server webhook change signals that
// invalidate cached probe metadata and keep refiner_items in sync.
type RefinerWebhookEvent struct {
	EventType   string
	ItemID      string
	ItemType    string
	LibraryID   string
	LibraryName string
	Path        string
	OldFiles    []string
	IsWash      bool
}

// vdiToResolution maps 115's native video definition index (vdi / definition)
// to standard resolution strings and tiers.
// 115 explicit transcode vdi codes: 1=480p, 2=720p, 3=1080p, 4=1080p(high), 5=2160p/4K.
// Note: vdi >= 100 means untranscoded "原画" (original stream of unknown dimensions)
// and must NOT be assumed to be 2160p/1080p; container header probing resolves exact pixels.
func vdiToResolution(vdi int) (string, int) {
	switch {
	case vdi >= 5 && vdi < 100:
		return "2160p", 4
	case vdi >= 3 && vdi < 5:
		return "1080p", 3
	case vdi == 2:
		return "720p", 2
	case vdi == 1:
		return "480p", 1
	default:
		return "", 0
	}
}

func extractPickCodeFromSTRMText(raw string) string {
	m := strmPickCodeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func (s *Service) readPickCodeFromLocalSTRM(filePath string) string {
	fp := normalizeSlashPath(filePath)
	if fp == "" || !isSTRMPath(fp) {
		return ""
	}
	var candidates []string
	if strings.HasPrefix(fp, "/") {
		candidates = append(candidates, fp)
	} else {
		for _, root := range probeSearchRoots {
			candidates = append(candidates, filepath.Join(root, filepath.FromSlash(fp)))
		}
	}
	for _, cand := range candidates {
		b, err := os.ReadFile(cand)
		if err != nil || len(b) == 0 {
			continue
		}
		if len(b) > 4096 {
			b = b[:4096]
		}
		if pc := extractPickCodeFromSTRMText(string(b)); pc != "" {
			return pc
		}
	}
	return ""
}

func stemFromMediaPath(filePath string) string {
	norm := normalizeSlashPath(filePath)
	base := strings.TrimSpace(path.Base(norm))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	ext := path.Ext(base)
	if ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	return strings.TrimSpace(base)
}

func isVideoFileEntry(e Cloud115File) bool {
	if e.IsDir {
		return false
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(e.Name)))
	if probeMediaExts[ext] {
		return true
	}
	return e.VideoDefinition > 0 || e.PlayLong > 0
}

func stripSeasonDisplaySuffix(title string) string {
	s := strings.TrimSpace(title)
	s = seasonDisplaySuffixRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func cleanMediaTitleText(raw string) string {
	s := stripSeasonDisplaySuffix(raw)
	s = stripMediaDirectoryMetaTags(s)
	return strings.TrimSpace(s)
}

// stripMediaTitlePunctuation replaces punctuation (!, ?, :, ·, etc.) with spaces
// and collapses runs of whitespace so punctuated titles (e.g. "NEW GAME!") produce
// 115-search-friendly keywords (e.g. "NEW GAME").
func stripMediaTitlePunctuation(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := true
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func isAllDigitsString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func isPlausibleReleaseYear4(digits string) bool {
	if len(digits) != 4 || !isAllDigitsString(digits) {
		return false
	}
	n, err := strconv.Atoi(digits)
	return err == nil && n >= 1900 && n <= 2099
}

func normalizeProbeMatchText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func compactProbeMatchText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}

func tokenSequenceMatch(haystackNorm, needleNorm string) bool {
	if haystackNorm == "" || needleNorm == "" {
		return false
	}
	return strings.Contains(" "+haystackNorm+" ", " "+needleNorm+" ")
}

func matchesTitleAlias(candNorm, candCompact, alias string) bool {
	aliasNorm := normalizeProbeMatchText(alias)
	aliasCompact := compactProbeMatchText(alias)
	if aliasCompact == "" {
		return false
	}
	if containsCJK(aliasCompact) {
		if len([]rune(aliasCompact)) < 2 {
			return candCompact == aliasCompact
		}
		return strings.Contains(candCompact, aliasCompact)
	}
	// Pure numeric alias (e.g. "940920"): require exact token boundary match so it
	// never substring-matches inside an unrelated multi-digit hash/ID.
	if isAllDigitsString(aliasCompact) {
		return tokenSequenceMatch(candNorm, aliasNorm)
	}
	// Pure Latin/alphanumeric alias: enforce word-boundary token sequence match so short
	// titles (e.g. "Her", "Up", "Saw") cannot match inside unrelated words.
	if tokenSequenceMatch(candNorm, aliasNorm) {
		return true
	}
	if len(aliasCompact) >= 4 && strings.Contains(candCompact, aliasCompact) {
		return true
	}
	return false
}

func parseChineseSeasonNumeral(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	digitMap := map[rune]int{
		'零': 0, '〇': 0,
		'一': 1,
		'二': 2, '两': 2,
		'三': 3,
		'四': 4,
		'五': 5,
		'六': 6,
		'七': 7,
		'八': 8,
		'九': 9,
	}
	runes := []rune(s)
	if len(runes) == 1 {
		if runes[0] == '十' {
			return 10, true
		}
		v, ok := digitMap[runes[0]]
		return v, ok
	}
	if len(runes) == 2 {
		if runes[0] == '十' {
			if ones, ok := digitMap[runes[1]]; ok {
				return 10 + ones, true
			}
		}
		if runes[1] == '十' {
			if tens, ok := digitMap[runes[0]]; ok && tens > 0 {
				return tens * 10, true
			}
		}
	}
	if len(runes) == 3 && runes[1] == '十' {
		tens, ok1 := digitMap[runes[0]]
		ones, ok2 := digitMap[runes[2]]
		if ok1 && ok2 && tens > 0 {
			return tens*10 + ones, true
		}
	}
	return 0, false
}

func parseSeasonEpisodeFromText(raw string) (season int, episode int, hasSeason bool, hasEpisode bool) {
	if m := probeSeasonEpRe.FindStringSubmatch(raw); len(m) >= 3 {
		if s, err := strconv.Atoi(m[1]); err == nil {
			season = s
			hasSeason = true
		}
		if e, err := strconv.Atoi(m[2]); err == nil && e >= 0 {
			episode = e
			hasEpisode = true
		}
		return
	}
	if m := probeSeasonOnlyRe.FindStringSubmatch(raw); len(m) >= 5 {
		for _, g := range m[1:5] {
			if g != "" {
				if s, err := strconv.Atoi(g); err == nil {
					season = s
					hasSeason = true
					break
				}
			}
		}
	}
	if !hasSeason {
		if cm := probeChineseSeasonRe.FindStringSubmatch(raw); len(cm) >= 2 {
			if s, ok := parseChineseSeasonNumeral(cm[1]); ok {
				season = s
				hasSeason = true
			}
		}
	}
	if m := probeEpOnlyRe.FindStringSubmatch(raw); len(m) >= 3 {
		for _, g := range m[1:3] {
			if g != "" {
				if e, err := strconv.Atoi(g); err == nil && e > 0 {
					episode = e
					hasEpisode = true
					break
				}
			}
		}
	}
	return
}

func extractYearFromMediaText(raw string) string {
	if y := parseYearFromText(raw); y != "" {
		return y
	}
	if m := yearTokenRe.FindStringSubmatch(raw); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func isGenericEpisodeStem(stem string) bool {
	return isGenericEpisodeStemWithHints(stem)
}

func isGenericEpisodeStemForItem(stem string, item RefinerItem) bool {
	var hints []string
	if t := cleanMediaTitleText(item.Title); t != "" {
		hints = append(hints, t)
	}
	for _, p := range []string{item.FilePath, item.DirPath} {
		if wt := extractWorkTitleFromPath(p); wt != "" {
			hints = append(hints, wt)
		}
	}
	return isGenericEpisodeStemWithHints(stem, hints...)
}

func isGenericEpisodeStemWithHints(stem string, validTitleHints ...string) bool {
	s := strings.TrimSpace(stem)
	if s == "" {
		return true
	}
	stripped := probeGenericStripRe.ReplaceAllString(s, " ")
	letterRunes := 0
	for _, r := range stripped {
		if unicode.IsLetter(r) {
			letterRunes++
		}
	}
	if letterRunes >= 2 {
		return false
	}

	hintSet := make(map[string]struct{}, len(validTitleHints))
	for _, h := range validTitleHints {
		if hc := compactProbeMatchText(h); len(hc) >= 4 && isAllDigitsString(hc) {
			hintSet[hc] = struct{}{}
		}
	}

	// Preserve pure-numeric titles >= 4 digits (e.g. "940920", or confirmed numeric title "1917")
	// while rejecting bare episode numbers ("01", "10", "105", "E10", "S01E10", "Episode 10", "CD1").
	for _, tok := range probeContiguousDigitRe.FindAllString(stripped, -1) {
		if len(tok) < 4 {
			continue
		}
		if !isPlausibleReleaseYear4(tok) {
			return false
		}
		if _, confirmed := hintSet[tok]; confirmed {
			return false
		}
	}
	return true
}

func isConfirmedNumericWorkTitle(digits string, item RefinerItem) bool {
	if len(digits) < 4 || !isAllDigitsString(digits) {
		return false
	}
	if !isPlausibleReleaseYear4(digits) {
		return true
	}
	// A 4-digit year-like title (e.g. "1917", "2012") is confirmed when both the cleaned
	// item title and work folder title agree on it after stripping "(YYYY)" release tags.
	tComp := compactProbeMatchText(cleanMediaTitleText(item.Title))
	if tComp != digits {
		return false
	}
	for _, p := range []string{item.FilePath, item.DirPath} {
		if fComp := compactProbeMatchText(extractWorkTitleFromPath(p)); fComp == digits {
			return true
		}
	}
	return false
}

func extractItemTitleAliases(item RefinerItem) []string {
	seenExact := make(map[string]struct{})
	out := make([]string, 0, 6)
	libCompact := compactProbeMatchText(item.LibraryName)

	addRaw := func(candidate string) {
		cleaned := strings.TrimSpace(candidate)
		if cleaned == "" {
			return
		}
		comp := compactProbeMatchText(cleaned)
		if comp == "" || comp == libCompact {
			return
		}
		if !containsCJK(comp) && len([]rune(comp)) < 2 {
			return
		}
		if isAllDigitsString(comp) && !isConfirmedNumericWorkTitle(comp, item) {
			return
		}
		key := strings.ToLower(cleaned)
		if _, dup := seenExact[key]; dup {
			return
		}
		seenExact[key] = struct{}{}
		out = append(out, cleaned)
	}

	addWithPunctClean := func(raw string) {
		cleaned := cleanMediaTitleText(raw)
		if cleaned == "" {
			return
		}
		addRaw(cleaned)
		if punctFree := stripMediaTitlePunctuation(cleaned); punctFree != "" && !strings.EqualFold(punctFree, cleaned) {
			addRaw(punctFree)
		}
	}

	addWithPunctClean(item.Title)

	// Extract work folder title from FilePath / DirPath (skipping Season X, Specials, BDMV, etc.).
	for _, p := range []string{item.FilePath, item.DirPath} {
		if folderTitle := extractWorkTitleFromPath(p); folderTitle != "" {
			addWithPunctClean(folderTitle)
		}
	}

	// If stem has a title prefix before SxxExx (e.g. "NEW GAME!.2016.S01E05" or "940920 - S01E10"),
	// extract both the prefix and year-stripped prefix.
	wantStem := stemFromMediaPath(item.FilePath)
	if wantStem != "" && !isGenericEpisodeStemForItem(wantStem, item) {
		if m := probeStemBeforeEpRe.FindStringSubmatch(wantStem); len(m) >= 2 {
			prefix := strings.TrimRight(strings.TrimSpace(m[1]), ".-_ ")
			if prefix != "" && !isGenericEpisodeStemForItem(prefix, item) {
				if strippedYear := strings.TrimSpace(probeTrailingYearRe.ReplaceAllString(prefix, "")); strippedYear != "" && !isGenericEpisodeStemForItem(strippedYear, item) {
					addWithPunctClean(strippedYear)
				}
				addWithPunctClean(prefix)
			}
		}
	}
	return out
}

func resolveWantSeasonAndEpisode(item RefinerItem) (season int, episode int, hasSeason bool, hasEpisode bool) {
	isTV := strings.EqualFold(item.MediaType, "Season") || strings.EqualFold(item.MediaType, "Episode")
	if !isTV {
		return 0, 0, false, false
	}
	stem := stemFromMediaPath(item.FilePath)
	sStem, eStem, hasSStem, hasEStem := parseSeasonEpisodeFromText(stem)
	if hasEStem {
		episode = eStem
		hasEpisode = true
	}
	if item.SeasonNumber > 0 {
		season = item.SeasonNumber
		hasSeason = true
		return
	}
	lowPath := strings.ToLower(normalizeSlashPath(item.FilePath + " " + item.DirPath))
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(item.ItemID)), "_s0") ||
		strings.Contains(item.Title, "特别篇") ||
		probeSpecialRe.MatchString(item.Title) ||
		strings.Contains(lowPath, "/specials/") ||
		strings.Contains(lowPath, "/season 0/") ||
		strings.Contains(lowPath, "/特别篇/") ||
		strings.Contains(lowPath, "/ova/") ||
		strings.Contains(lowPath, "/sp/") {
		season = 0
		hasSeason = true
		return
	}
	if hasSStem {
		season = sStem
		hasSeason = true
		return
	}
	sPath, _, hasSPath, _ := parseSeasonEpisodeFromText(item.FilePath + " " + item.DirPath + " " + item.Title)
	if hasSPath {
		season = sPath
		hasSeason = true
	}
	return
}

type probeDirMatchMode int

const (
	probeDirMatchNone           probeDirMatchMode = iota // Global search result
	probeDirMatchShowRoot                                // Verified show/movie folder (may have multiple seasons)
	probeDirMatchVerifiedSeason                          // Verified target season subfolder (e.g. Season 2 / Specials)
)

func hasExplicitSeasonConflict(item RefinerItem, e Cloud115File) bool {
	isTV := strings.EqualFold(item.MediaType, "Season") || strings.EqualFold(item.MediaType, "Episode")
	if !isTV {
		return false
	}
	wantSeason, _, wantHasSeason, _ := resolveWantSeasonAndEpisode(item)
	if !wantHasSeason {
		return false
	}
	candStem := stemFromMediaPath(e.Name)
	candSeason, _, candHasSeason, _ := parseSeasonEpisodeFromText(e.Name + " " + e.Path)
	if candHasSeason && candSeason != wantSeason {
		return true
	}
	if wantSeason > 0 && !candHasSeason && probeSpecialRe.MatchString(candStem) {
		return true
	}
	return false
}

func scoreCloud115VideoCandidate(item RefinerItem, e Cloud115File, inVerifiedDir bool) (nameScore int, qualityBonus int) {
	mode := probeDirMatchNone
	if inVerifiedDir {
		mode = probeDirMatchVerifiedSeason
	}
	return scoreCloud115VideoCandidateWithMode(item, e, mode)
}

func scoreCloud115VideoCandidateWithMode(item RefinerItem, e Cloud115File, dirMode probeDirMatchMode) (nameScore int, qualityBonus int) {
	if !isVideoFileEntry(e) {
		return 0, 0
	}
	if e.VideoDefinition > 0 && e.VideoDefinition < 100 {
		vdi := e.VideoDefinition
		if vdi > 10 {
			vdi = 10
		}
		qualityBonus += 10 + vdi
	}
	if e.SizeBytes > 0 {
		qualityBonus += 5
	}
	if e.PlayLong > 0 {
		qualityBonus += 2
	}

	candStem := stemFromMediaPath(e.Name)
	candNorm := normalizeProbeMatchText(candStem)
	candCompact := compactProbeMatchText(candStem)
	if candCompact == "" {
		return 0, 0
	}

	wantStem := stemFromMediaPath(item.FilePath)
	wantStemNorm := normalizeProbeMatchText(wantStem)
	wantStemCompact := compactProbeMatchText(wantStem)
	wantGenericStem := isGenericEpisodeStemForItem(wantStem, item)
	aliases := extractItemTitleAliases(item)
	isTV := strings.EqualFold(item.MediaType, "Season") || strings.EqualFold(item.MediaType, "Episode")
	wantSeason, wantEp, wantHasSeason, wantHasEp := resolveWantSeasonAndEpisode(item)
	wantYear := extractYearFromMediaText(item.FilePath + " " + item.Title)

	candSeason, candEp, candHasSeason, candHasEp := parseSeasonEpisodeFromText(e.Name + " " + e.Path)
	candIsSpecial := probeSpecialRe.MatchString(candStem)
	candYear := extractYearFromMediaText(candStem)

	exactStem := false
	prefixStem := false
	if wantStem != "" && !wantGenericStem {
		if strings.EqualFold(candStem, wantStem) || (wantStemNorm != "" && candNorm == wantStemNorm) {
			exactStem = true
		} else if wantStemNorm != "" && len([]rune(wantStemCompact)) >= 4 && tokenSequenceMatch(candNorm, wantStemNorm) {
			prefixStem = true
		}
	}

	titleHit := false
	for _, alias := range aliases {
		if matchesTitleAlias(candNorm, candCompact, alias) {
			titleHit = true
			break
		}
	}

	if isTV {
		// Hard season conflict rejection: never cross-match different seasons or Specials vs main seasons.
		if wantHasSeason {
			if candHasSeason && candSeason != wantSeason {
				return 0, 0
			}
			if wantSeason > 0 && !candHasSeason && candIsSpecial {
				return 0, 0
			}
		}

		switch dirMode {
		case probeDirMatchNone:
			if !exactStem && !prefixStem && !titleHit {
				return 0, 0
			}
			if !exactStem && !prefixStem {
				if wantHasSeason && wantSeason > 1 {
					if !candHasSeason || candSeason != wantSeason {
						return 0, 0
					}
				} else if wantHasSeason && wantSeason == 0 {
					// Specials (Season 0) outside a Specials directory must carry an explicit S00 / SP / OVA / Special marker.
					if !(candHasSeason && candSeason == 0) && !candIsSpecial {
						return 0, 0
					}
				} else {
					if !(candHasSeason && candSeason == 1) && !candHasEp {
						return 0, 0
					}
				}
			}
		case probeDirMatchShowRoot:
			// Inside a show root directory (not a verified season subfolder): prevent S02+ or S00
			// from hijacking un-seasoned Season 1 files or stray root trailers.
			if wantHasSeason && wantSeason > 1 {
				if !candHasSeason || candSeason != wantSeason {
					return 0, 0
				}
			} else if wantHasSeason && wantSeason == 0 {
				if !(candHasSeason && candSeason == 0) && !candIsSpecial {
					return 0, 0
				}
			} else if !(candHasSeason && candSeason == 1) && !candHasEp && !exactStem && !prefixStem {
				return 0, 0
			}
			nameScore += 25
		case probeDirMatchVerifiedSeason:
			nameScore += 30
		}

		if exactStem {
			nameScore += 120
		} else if prefixStem {
			nameScore += 80
		}
		if titleHit {
			nameScore += 50
		}
		if wantHasSeason && ((candHasSeason && candSeason == wantSeason) || (wantSeason == 0 && candIsSpecial)) {
			nameScore += 30
		}
		if wantHasEp && candHasEp && candEp == wantEp {
			nameScore += 25
		} else if candHasEp {
			nameScore += 10
		}
		if wantYear != "" && candYear != "" && wantYear == candYear {
			nameScore += 10
		}
	} else {
		// Movie validation: reject TV episodes/seasons unless exact filename stem matched.
		if !exactStem && (candHasSeason || (candHasEp && candIsSpecial)) {
			return 0, 0
		}
		if dirMode == probeDirMatchNone {
			if !exactStem && !prefixStem && !titleHit {
				return 0, 0
			}
		} else {
			nameScore += 30
		}
		if wantYear != "" && candYear != "" {
			wy, wErr := strconv.Atoi(wantYear)
			cy, cErr := strconv.Atoi(candYear)
			if wErr == nil && cErr == nil {
				diff := wy - cy
				if diff < 0 {
					diff = -diff
				}
				if diff == 0 {
					nameScore += 25
				} else if !exactStem && diff > 1 {
					return 0, 0
				}
			}
		}
		if exactStem {
			nameScore += 120
		} else if prefixStem {
			nameScore += 80
		}
		if titleHit {
			nameScore += 50
		}
	}

	if nameScore <= 0 {
		return 0, 0
	}
	return nameScore, qualityBonus
}

func pickBestCloud115FileMatch(item RefinerItem, entries []Cloud115File) *Cloud115File {
	return pickBestCloud115FileMatchWithMode(item, entries, probeDirMatchNone)
}

func pickBestCloud115FileMatchWithDirContext(item RefinerItem, entries []Cloud115File, inVerifiedDir bool) *Cloud115File {
	mode := probeDirMatchNone
	if inVerifiedDir {
		mode = probeDirMatchVerifiedSeason
	}
	return pickBestCloud115FileMatchWithMode(item, entries, mode)
}

func pickBestCloud115FileMatchWithMode(item RefinerItem, entries []Cloud115File, dirMode probeDirMatchMode) *Cloud115File {
	if len(entries) == 0 {
		return nil
	}
	var best *Cloud115File
	bestNameScore := 0
	bestQualityBonus := -1
	for i := range entries {
		e := entries[i]
		nameScore, qualityBonus := scoreCloud115VideoCandidateWithMode(item, e, dirMode)
		if nameScore <= 0 {
			continue
		}
		if nameScore > bestNameScore ||
			(nameScore == bestNameScore && qualityBonus > bestQualityBonus) ||
			(nameScore == bestNameScore && qualityBonus == bestQualityBonus && best != nil && e.SizeBytes > best.SizeBytes) {
			bestNameScore = nameScore
			bestQualityBonus = qualityBonus
			cp := e
			best = &cp
		}
	}
	return best
}

func pickBestCloud115DirMatch(item RefinerItem, entries []Cloud115File) *Cloud115File {
	if len(entries) == 0 {
		return nil
	}
	aliases := extractItemTitleAliases(item)
	if len(aliases) == 0 {
		return nil
	}
	wantTMDB := parseTMDBIDFromText(item.TMDBID)
	if wantTMDB == 0 {
		wantTMDB = parseTMDBIDFromText(item.FilePath + " " + item.DirPath)
	}
	wantYear := extractYearFromMediaText(item.FilePath + " " + item.Title)
	isTV := strings.EqualFold(item.MediaType, "Season") || strings.EqualFold(item.MediaType, "Episode")

	var best *Cloud115File
	bestScore := 0
	for i := range entries {
		e := entries[i]
		if !e.IsDir || strings.TrimSpace(e.CID) == "" {
			continue
		}
		candName := strings.TrimSpace(e.Name)
		candNorm := normalizeProbeMatchText(cleanMediaTitleText(candName))
		candCompact := compactProbeMatchText(cleanMediaTitleText(candName))
		if candCompact == "" {
			continue
		}
		candTMDB := parseTMDBIDFromText(candName)
		if wantTMDB > 0 && candTMDB > 0 && wantTMDB != candTMDB {
			continue
		}
		titleHit := false
		exactTitle := false
		for _, alias := range aliases {
			if matchesTitleAlias(candNorm, candCompact, alias) {
				titleHit = true
				if candCompact == compactProbeMatchText(alias) {
					exactTitle = true
				}
			}
		}
		if !titleHit && !(wantTMDB > 0 && candTMDB == wantTMDB) {
			continue
		}
		score := 0
		if exactTitle {
			score += 80
		} else if titleHit {
			score += 50
		}
		if wantTMDB > 0 && candTMDB == wantTMDB {
			score += 100
		}
		if !isTV && wantYear != "" {
			if candYear := extractYearFromMediaText(candName); candYear != "" {
				wy, wErr := strconv.Atoi(wantYear)
				cy, cErr := strconv.Atoi(candYear)
				if wErr == nil && cErr == nil {
					diff := wy - cy
					if diff < 0 {
						diff = -diff
					}
					if diff == 0 {
						score += 25
					} else if diff > 1 && !(wantTMDB > 0 && candTMDB == wantTMDB) {
						continue
					}
				}
			}
		}
		if score > bestScore {
			bestScore = score
			cp := e
			best = &cp
		}
	}
	return best
}

func pickMatchingSeasonSubdir(entries []Cloud115File, wantSeason int) *Cloud115File {
	for i := range entries {
		e := entries[i]
		if !e.IsDir || strings.TrimSpace(e.CID) == "" {
			continue
		}
		low := strings.ToLower(strings.TrimSpace(e.Name))
		if wantSeason == 0 {
			if low == "specials" || low == "special" || low == "season 0" || low == "season 00" || low == "s00" || low == "sp" || low == "ova" || strings.Contains(e.Name, "特别篇") || strings.Contains(e.Name, "第零季") {
				cp := e
				return &cp
			}
			continue
		}
		s, _, hasS, _ := parseSeasonEpisodeFromText(" " + e.Name + " ")
		if hasS && s == wantSeason {
			cp := e
			return &cp
		}
	}
	return nil
}

func dirHasSeasonSubdirsOrConflictingSeasonFiles(entries []Cloud115File, wantSeason int) bool {
	for _, e := range entries {
		if e.IsDir {
			low := strings.ToLower(strings.TrimSpace(e.Name))
			if low == "specials" || low == "season 0" || low == "season 00" || low == "s00" || strings.Contains(e.Name, "特别篇") {
				return true
			}
			if _, _, hasS, _ := parseSeasonEpisodeFromText(" " + e.Name + " "); hasS {
				return true
			}
			continue
		}
		if !isVideoFileEntry(e) {
			continue
		}
		if s, _, hasS, _ := parseSeasonEpisodeFromText(e.Name); hasS && s != wantSeason {
			return true
		}
	}
	return false
}

func buildCloud115ProbeSearchQueries(item RefinerItem) []string {
	const maxQueries = 6
	seen := make(map[string]struct{})
	out := make([]string, 0, maxQueries)
	add := func(q string) {
		if len(out) >= maxQueries {
			return
		}
		trimmed := strings.TrimSpace(q)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}

	stem := stemFromMediaPath(item.FilePath)
	isTV := strings.EqualFold(item.MediaType, "Season") || strings.EqualFold(item.MediaType, "Episode")
	aliases := extractItemTitleAliases(item)
	wantSeason, wantEp, wantHasSeason, wantHasEp := resolveWantSeasonAndEpisode(item)
	wantYear := extractYearFromMediaText(item.FilePath + " " + item.Title)

	// 1. Primary query: exact stem when it carries a real title (preserves single-call fast path).
	stemValid := stem != "" && !isGenericEpisodeStemForItem(stem, item)
	if stemValid {
		add(stem)
	}

	// 2. Prioritize work-directory aliases (especially foreign folder titles like "NEW GAME!" / "NEW GAME"
	// when item.Title is Chinese "新游戏") as well as item.Title aliases.
	coreTitle := cleanMediaTitleText(item.Title)
	coreTitleComp := compactProbeMatchText(coreTitle)

	folderTitles := make([]string, 0, 2)
	for _, p := range []string{item.FilePath, item.DirPath} {
		if ft := extractWorkTitleFromPath(p); ft != "" {
			folderTitles = append(folderTitles, ft)
		}
	}

	addTitleVariants := func(title string, primaryOnly bool) {
		t := strings.TrimSpace(title)
		if t == "" {
			return
		}
		comp := compactProbeMatchText(t)
		if comp == "" {
			return
		}
		if isAllDigitsString(comp) && !isConfirmedNumericWorkTitle(comp, item) {
			return
		}
		punctClean := stripMediaTitlePunctuation(t)
		// Prefer punctuation-cleaned keyword first for 115 search tokenization (e.g. "NEW GAME" before "NEW GAME!").
		candidates := make([]string, 0, 2)
		if punctClean != "" && !strings.EqualFold(punctClean, t) {
			if primaryOnly {
				candidates = append(candidates, punctClean)
			} else {
				candidates = append(candidates, punctClean, t)
			}
		} else {
			candidates = append(candidates, t)
		}
		for _, cand := range candidates {
			if isTV {
				if wantHasSeason && wantSeason > 0 && wantHasEp && wantEp > 0 {
					add(fmt.Sprintf("%s S%02dE%02d", cand, wantSeason, wantEp))
				} else if wantHasSeason && wantSeason > 0 {
					add(fmt.Sprintf("%s S%02d", cand, wantSeason))
				}
				add(cand)
			} else {
				if wantYear != "" {
					add(cand + " " + wantYear)
				}
				add(cand)
			}
		}
	}

	// If the work folder carries a distinct foreign/original title (e.g. "NEW GAME!" vs "新游戏"),
	// include its punctuation-cleaned search terms right after the primary stem, while preserving
	// room for the Chinese/core item title before adding secondary raw punctuated variants.
	for _, ft := range folderTitles {
		if ftComp := compactProbeMatchText(ft); ftComp != "" && ftComp != coreTitleComp {
			addTitleVariants(ft, true)
		}
	}
	if coreTitle != "" {
		addTitleVariants(coreTitle, true)
	}
	for _, ft := range folderTitles {
		addTitleVariants(ft, false)
	}
	if coreTitle != "" {
		addTitleVariants(coreTitle, false)
	}
	if stemValid {
		if cleanedStem := stripMediaTitlePunctuation(stem); cleanedStem != "" && !strings.EqualFold(cleanedStem, stem) {
			add(cleanedStem)
		}
	}
	for _, alias := range aliases {
		addTitleVariants(alias, false)
	}
	return out
}

// findCloud115FileForItem executes exact-stem search first, then falls back to
// cleaned title+season/episode search and verified directory listing while keeping
// 115 request count bounded and propagating rate-limit errors immediately.
func (s *Service) findCloud115FileForItem(ctx context.Context, item RefinerItem) (*Cloud115File, bool, error) {
	used115 := false
	isTV := strings.EqualFold(item.MediaType, "Season") || strings.EqualFold(item.MediaType, "Episode")
	wantSeason, _, wantHasSeason, _ := resolveWantSeasonAndEpisode(item)

	// Fast directory path if we already know the item's 115 folder CID.
	if cid := strings.TrimSpace(item.Cloud115CID); cid != "" && cid != "0" {
		used115 = true
		entries, err := s.cloud115.SearchFiles(ctx, "", cid)
		if err != nil {
			if isCloud115RiskErr(err) {
				return nil, used115, err
			}
		} else {
			if fid := strings.TrimSpace(item.Cloud115FileID); fid != "" {
				for i := range entries {
					if entries[i].FileID == fid && isVideoFileEntry(entries[i]) && !hasExplicitSeasonConflict(item, entries[i]) {
						cp := entries[i]
						return &cp, used115, nil
					}
				}
			}
			if isTV && wantHasSeason {
				if seasonSub := pickMatchingSeasonSubdir(entries, wantSeason); seasonSub != nil {
					subEntries, subErr := s.cloud115.SearchFiles(ctx, "", seasonSub.CID)
					if subErr != nil {
						if isCloud115RiskErr(subErr) {
							return nil, used115, subErr
						}
					} else if m := pickBestCloud115FileMatchWithMode(item, subEntries, probeDirMatchVerifiedSeason); m != nil {
						return m, used115, nil
					}
				}
			}
			mode := probeDirMatchVerifiedSeason
			if isTV && wantHasSeason && dirHasSeasonSubdirsOrConflictingSeasonFiles(entries, wantSeason) {
				mode = probeDirMatchShowRoot
			}
			if m := pickBestCloud115FileMatchWithMode(item, entries, mode); m != nil {
				return m, used115, nil
			}
		}
	}

	queries := buildCloud115ProbeSearchQueries(item)
	var candidateDir *Cloud115File
	for _, q := range queries {
		used115 = true
		entries, err := s.cloud115.SearchFiles(ctx, q, "0")
		if err != nil {
			if isCloud115RiskErr(err) {
				return nil, used115, err
			}
			continue
		}
		if m := pickBestCloud115FileMatch(item, entries); m != nil {
			return m, used115, nil
		}
		if candidateDir == nil {
			candidateDir = pickBestCloud115DirMatch(item, entries)
		}
	}

	// Directory-level fallback when search located the show/movie directory.
	if candidateDir != nil && strings.TrimSpace(candidateDir.CID) != "" {
		used115 = true
		dirEntries, err := s.cloud115.SearchFiles(ctx, "", candidateDir.CID)
		if err != nil {
			if isCloud115RiskErr(err) {
				return nil, used115, err
			}
			return nil, used115, nil
		}
		if isTV && wantHasSeason {
			if seasonSub := pickMatchingSeasonSubdir(dirEntries, wantSeason); seasonSub != nil {
				subEntries, subErr := s.cloud115.SearchFiles(ctx, "", seasonSub.CID)
				if subErr != nil {
					if isCloud115RiskErr(subErr) {
						return nil, used115, subErr
					}
				} else if m := pickBestCloud115FileMatchWithMode(item, subEntries, probeDirMatchVerifiedSeason); m != nil {
					return m, used115, nil
				}
			}
		}
		rootMode := probeDirMatchVerifiedSeason
		if isTV {
			rootMode = probeDirMatchShowRoot
		}
		if m := pickBestCloud115FileMatchWithMode(item, dirEntries, rootMode); m != nil {
			return m, used115, nil
		}
	}

	return nil, used115, nil
}

// probeSingleRefinerItem enriches one RefinerItem, reusing persisted probe cache
// whenever no webhook has invalidated the item.
func (s *Service) probeSingleRefinerItem(ctx context.Context, item RefinerItem, cfg RefinerConfig) (refinerProbeItemResult, error) {
	return s.probeSingleRefinerItemWithOptions(ctx, item, cfg, false)
}

func (s *Service) probeSingleRefinerItemWithOptions(ctx context.Context, item RefinerItem, cfg RefinerConfig, force bool) (refinerProbeItemResult, error) {
	res := refinerProbeItemResult{Item: item}
	targetTier := resolutionTier(cfg.TargetQuality)
	if targetTier == 0 {
		targetTier = 4
	}
	// Check persistent probe cache first (stays valid until a webhook changes this item).
	if !force {
		if cached, ok, _ := s.store.GetRefinerProbeCache(ctx, item.ItemID, item.FilePath); ok && cached != nil {
			if !isValidRefinerProbeCacheEntry(*cached) {
				// Auto-clean legacy dirty cache (unknown resolution or out-of-range score)
				// so it cannot permanently lock out probing.
				_, _ = s.store.InvalidateRefinerProbeCache(ctx, cached.ItemID, cached.FilePath)
			} else {
				changed := mergeProbeCacheIntoItem(&item, *cached, targetTier, cfg.MinScoreThreshold)
				if changed {
					if err := s.store.UpsertRefinerItems(ctx, []RefinerItem{item}); err != nil {
						return res, err
					}
				}
				res.Item = item
				res.Probed = changed
				res.CacheHit = true
				res.Source = "cache"
				res.PickCode = cached.PickCode
				res.FileID = cached.Cloud115FileID
				res.Message = fmt.Sprintf("已命中持久探测缓存（Webhook 未变更 · %s · %d 分）", firstNonEmpty(item.Resolution, "unknown"), clampQualityScore(item.Score))
				return res, nil
			}
		}
	}
	isSeason := strings.EqualFold(item.MediaType, "Season")
	origScore := item.Score
	origRes := item.Resolution
	origCodec := item.VideoCodec
	origAudioCodec := item.AudioCodec
	origSize := item.SizeBytes
	origBitrate := item.Bitrate
	origHDR := item.HasHDR
	origDoVi := item.HasDoVi
	origFID := item.Cloud115FileID
	origCID := item.Cloud115CID

	// Sanitize legacy rows where an audio codec (e.g. aac/eac3/ac3) was previously stored in video_codec.
	switch strings.ToLower(strings.TrimSpace(item.VideoCodec)) {
	case "aac", "eac3", "ac3", "dts", "flac", "truehd", "mp3", "opus", "pcm":
		if item.AudioCodec == "" {
			item.AudioCodec = strings.ToLower(strings.TrimSpace(item.VideoCodec))
		}
		item.VideoCodec = ""
	}

	// Step 1: Try live FBZ/Emby metadata first (zero 115 QPS cost, instant real MediaStreams).
	if s.emby != nil && s.emby.Configured() {
		if strings.EqualFold(item.MediaType, "Season") && strings.TrimSpace(item.SeriesID) != "" {
			wantSeriesID := strings.TrimSpace(item.SeriesID)
			_ = s.forEachEmbyItemPage(ctx, EmbyItemQuery{
				ParentID:     wantSeriesID,
				SeriesID:     wantSeriesID,
				IncludeTypes: []string{"Episode"},
				Recursive:    true,
			}, func(eps []EmbyMediaItem) error {
				for _, ep := range eps {
					if epSeries := strings.TrimSpace(ep.SeriesID); epSeries != "" && !strings.EqualFold(epSeries, wantSeriesID) {
						continue
					}
					qa := analyzeMediaQuality(ep, nil)
					if parseSeasonNumberFromItem(ep, qa.FilePath) != item.SeasonNumber {
						continue
					}
					if qa.Resolution != "" && qa.Resolution != "unknown" {
						item.Resolution = qa.Resolution
						item.CurrentQuality = qa.Resolution
						if qa.VideoCodec != "" {
							item.VideoCodec = qa.VideoCodec
						}
						if qa.AudioCodec != "" {
							item.AudioCodec = qa.AudioCodec
						}
						if qa.Bitrate > 0 {
							item.Bitrate = qa.Bitrate
						}
						if qa.HasHDR {
							item.HasHDR = true
						}
						if qa.HasDoVi {
							item.HasDoVi = true
							item.HasHDR = true
						}
						if qa.FilePath != "" {
							item.FilePath = qa.FilePath
							item.DirPath = qa.DirPath
							item.IsSTRM = qa.IsSTRM
						}
						res.Source = "emby_detail"
						return errStopRefinerEmbyPage
					}
				}
				return nil
			})
		} else if strings.TrimSpace(item.ItemID) != "" {
			if detail, err := s.emby.GetItemDetail(ctx, item.ItemID); err == nil && detail != nil {
				qa := analyzeMediaQuality(*detail, nil)
				if qa.Resolution != "" && qa.Resolution != "unknown" {
					item.Resolution = qa.Resolution
					item.CurrentQuality = qa.Resolution
				}
				if qa.VideoCodec != "" {
					item.VideoCodec = qa.VideoCodec
				}
				if qa.AudioCodec != "" {
					item.AudioCodec = qa.AudioCodec
				}
				if qa.SizeBytes > 0 && (!isSeason || item.SizeBytes <= 0) {
					item.SizeBytes = qa.SizeBytes
				}
				if qa.Bitrate > 0 {
					item.Bitrate = qa.Bitrate
				}
				if qa.HasHDR {
					item.HasHDR = true
				}
				if qa.HasDoVi {
					item.HasDoVi = true
					item.HasHDR = true
				}
				if qa.FilePath != "" {
					item.FilePath = qa.FilePath
					item.DirPath = qa.DirPath
					item.IsSTRM = qa.IsSTRM
					st := qa.Storage
					if !(s.isFBZServer(ctx) && cfg.FBZNativeTakeover) && strings.EqualFold(st, StorageCloud115Direct) {
						if qa.IsSTRM {
							st = StorageCloud115STRM
						} else {
							st = StorageLocal
						}
					}
					item.StorageType = st
				}
				if !refinerItemIsAnomaly(item) {
					res.Source = "emby_detail"
				}
			}
		}
	}

	// Record whether an authoritative resolution (from existing metadata or Step 1 Emby) is already known
	// before consulting Blu-ray disc markers, local container headers, or 115 probes.
	hasAuthRes := !refinerItemIsAnomaly(item)

	// Step 1b: Recognize Blu-ray ISO / BDMV discs immediately (general filename hints are deferred
	// until after authoritative local_header / 115_video / 115_header probes).
	if !hasAuthRes && isBlurayDiscHint(item.FilePath+" "+item.Title) {
		item.Resolution = "蓝光目录"
		item.CurrentQuality = "蓝光目录"
		hasAuthRes = true
		if res.Source == "" {
			res.Source = "filename"
		}
	}

	// Step 1c: Zero-QPS local mount container header fast path when the media file is
	// mounted inside the container (e.g. /cloud115 or configured MH_CLOUD115_MOUNT_DIR).
	if (!hasAuthRes || strings.TrimSpace(item.VideoCodec) == "") && item.Resolution != "蓝光目录" {
		if localHdr, localSize, ok := s.tryProbeLocalContainerHeader(ctx, item.FilePath); ok && localHdr != nil {
			applyContainerHeaderToItem(&item, localHdr, localSize, isSeason)
			if (localHdr.Width > 0 || localHdr.Height > 0) && !refinerItemIsAnomaly(item) {
				hasAuthRes = true
			}
			res.Source = "local_header"
		}
	}

	var vinfoFileName, matchedFileName, sessFileName string

	// Step 2: Native 115 probe when still missing authoritative resolution/codec/size/file_id.
	needHeaderCodec := strings.TrimSpace(item.VideoCodec) == "" && item.Resolution != "蓝光目录" && IsHeaderProbeSupportedFileName(item.FilePath)
	need115 := !hasAuthRes ||
		refinerItemIsAnomaly(item) ||
		(needHeaderCodec && res.Source != "local_header") ||
		item.SizeBytes <= 0 ||
		(item.Cloud115FileID == "" && res.Source != "local_header")
	if need115 && s.cloud115 != nil && s.cloud115.Configured() {
		pickCode := ""
		if item.IsSTRM || isSTRMPath(item.FilePath) {
			pickCode = s.readPickCodeFromLocalSTRM(item.FilePath)
		}
		var matchedFile *Cloud115File
		var knownPlayLong float64

		// Step 2a-0: If item already has cloud115_file_id without pick_code, try direct
		// 115 file info lookup first before falling back to directory/search queries.
		if pickCode == "" && strings.TrimSpace(item.Cloud115FileID) != "" {
			if fg, ok := s.cloud115.(Cloud115FileInfoGetter); ok {
				res.UsedCloud115 = true
				fInfo, fErr := fg.GetFileInfo(ctx, item.Cloud115FileID)
				if fErr != nil {
					if isCloud115RiskErr(fErr) {
						res.RateLimit = true
						res.Message = "触发 115 防风控冷却，请稍后重试"
						return res, fErr
					}
				} else if fInfo != nil && !fInfo.IsDir && isVideoFileEntry(*fInfo) {
					if hasExplicitSeasonConflict(item, *fInfo) {
						// Clear historically cross-season-polluted file_id so search finds the right season.
						item.Cloud115FileID = ""
					} else {
						matchedFile = fInfo
						matchedFileName = fInfo.Name
						res.FileID = fInfo.FileID
						if fInfo.ParentCID != "" {
							item.Cloud115CID = fInfo.ParentCID
						} else if fInfo.CID != "" {
							item.Cloud115CID = fInfo.CID
						}
						if fInfo.PickCode != "" {
							pickCode = fInfo.PickCode
						}
						if fInfo.SizeBytes > 0 && (!isSeason || item.SizeBytes <= 0) && item.SizeBytes <= 0 {
							item.SizeBytes = fInfo.SizeBytes
						}
						if fInfo.PlayLong > 0 {
							knownPlayLong = fInfo.PlayLong
							if item.Bitrate <= 0 && fInfo.SizeBytes > 0 {
								item.Bitrate = int64(float64(fInfo.SizeBytes*8) / fInfo.PlayLong)
							}
						}
						if !hasAuthRes {
							if rStr, _ := vdiToResolution(fInfo.VideoDefinition); rStr != "" {
								item.Resolution = rStr
								item.CurrentQuality = rStr
								hasAuthRes = true
							}
						}
					}
				}
			}
		}

		// Step 2a: Search 115 with strict name matching + cleaned-title / directory fallback.
		if pickCode == "" || item.Cloud115FileID == "" || (!isSeason && item.SizeBytes <= 0) {
			m, used115, err := s.findCloud115FileForItem(ctx, item)
			if used115 {
				res.UsedCloud115 = true
			}
			if err != nil {
				if isCloud115RiskErr(err) {
					res.RateLimit = true
					res.Message = "触发 115 防风控冷却，请稍后重试"
					return res, err
				}
			} else if m != nil {
				matchedFile = m
				matchedFileName = m.Name
				if m.FileID != "" {
					item.Cloud115FileID = m.FileID
					res.FileID = m.FileID
				}
				if m.ParentCID != "" {
					item.Cloud115CID = m.ParentCID
				} else if m.CID != "" {
					item.Cloud115CID = m.CID
				}
				if m.PickCode != "" && pickCode == "" {
					pickCode = m.PickCode
				}
				// Preserve whole-season aggregate SizeBytes when already positive.
				if m.SizeBytes > 0 && (!isSeason || item.SizeBytes <= 0) && item.SizeBytes <= 0 {
					item.SizeBytes = m.SizeBytes
				}
				// For Season items, always compute single-episode bitrate from the probed episode's size,
				// never from whole-season aggregate SizeBytes.
				if m.PlayLong > 0 {
					knownPlayLong = m.PlayLong
					if item.Bitrate <= 0 {
						bitrateSize := m.SizeBytes
						if bitrateSize <= 0 && !isSeason {
							bitrateSize = item.SizeBytes
						}
						if bitrateSize > 0 {
							item.Bitrate = int64(float64(bitrateSize*8) / m.PlayLong)
						}
					}
				}
				if !hasAuthRes {
					if rStr, _ := vdiToResolution(m.VideoDefinition); rStr != "" {
						item.Resolution = rStr
						item.CurrentQuality = rStr
						hasAuthRes = true
					}
				}
				if res.Source == "" {
					res.Source = "115_search"
				}
			}
		}

		// Step 2b: Call native 115 /files/video?pickcode=... for authoritative width/height/duration/vdi.
		if pickCode != "" {
			res.PickCode = pickCode
			if prober, ok := s.cloud115.(Cloud115VideoProber); ok {
				res.UsedCloud115 = true
				if vinfo, err := prober.GetVideoPlayInfo(ctx, pickCode); err != nil {
					if isCloud115RiskErr(err) {
						res.RateLimit = true
						res.Message = "触发 115 防风控冷却，请稍后重试"
						return res, err
					}
				} else if vinfo != nil {
					vinfoFileName = vinfo.FileName
					// Preserve whole-season total SizeBytes when Season already has positive aggregate size.
					if vinfo.FileSize > 0 && (!isSeason || item.SizeBytes <= 0) {
						item.SizeBytes = vinfo.FileSize
					}
					if vinfo.Width > 0 || vinfo.Height > 0 {
						if rStr, _ := detectResolution(vinfo.Width, vinfo.Height, ""); rStr != "" && rStr != "unknown" {
							item.Resolution = rStr
							item.CurrentQuality = rStr
							hasAuthRes = true
						}
					} else if !hasAuthRes {
						if rStr, _ := vdiToResolution(vinfo.VideoDefinition); rStr != "" {
							item.Resolution = rStr
							item.CurrentQuality = rStr
							hasAuthRes = true
						}
					}
					if vinfo.VideoCodec != "" && item.VideoCodec == "" {
						item.VideoCodec = vinfo.VideoCodec
					}
					if vinfo.HasDoVi {
						item.HasDoVi = true
						item.HasHDR = true
					} else if vinfo.HasHDR {
						item.HasHDR = true
					}
					if vinfo.PlayLong > 0 {
						knownPlayLong = vinfo.PlayLong
						// Always compute bitrate from single-episode FileSize for Season items.
						bitrateSize := vinfo.FileSize
						if bitrateSize <= 0 && matchedFile != nil {
							bitrateSize = matchedFile.SizeBytes
						}
						if bitrateSize <= 0 && !isSeason {
							bitrateSize = item.SizeBytes
						}
						if bitrateSize > 0 {
							item.Bitrate = int64(float64(bitrateSize*8) / vinfo.PlayLong)
						}
					}
					if res.Source != "local_header" {
						res.Source = "115_video"
					}
				}
			}

			// Step 2c: Pure-Go MKV/MP4 container header probe over bounded 115 HTTP Range
			// whenever /files/video returned untranscoded 0x0 ("原画") or missing video_codec.
			headerHintName := firstNonEmpty(vinfoFileName, matchedFileName, item.FilePath)
			if (!hasAuthRes || refinerItemIsAnomaly(item) || strings.TrimSpace(item.VideoCodec) == "") &&
				item.Resolution != "蓝光目录" &&
				res.Source != "local_header" &&
				IsHeaderProbeSupportedFileName(headerHintName) {
				if rp, ok := s.cloud115.(Cloud115RangeProber); ok {
					res.UsedCloud115 = true
					sess, rErr := rp.OpenRangeSession(ctx, pickCode)
					if rErr != nil {
						if isCloud115RiskErr(rErr) {
							res.RateLimit = true
							res.Message = "触发 115 防风控冷却，请稍后重试"
							return res, rErr
						}
					} else if sess != nil {
						sessFileName = sess.FileName()
						hdr, hErr := ProbeContainerHeader(ctx, sess, firstNonEmpty(sessFileName, headerHintName))
						if hErr != nil {
							if isCloud115RiskErr(hErr) {
								res.RateLimit = true
								res.Message = "触发 115 防风控冷却，请稍后重试"
								return res, hErr
							}
						} else if hdr != nil && (hdr.Width > 0 || hdr.Height > 0 || hdr.VideoCodec != "") {
							applyContainerHeaderToItem(&item, hdr, sess.FileSize(), isSeason)
							if (hdr.Width > 0 || hdr.Height > 0) && !refinerItemIsAnomaly(item) {
								hasAuthRes = true
							}
							if item.Bitrate <= 0 && knownPlayLong > 0 && sess.FileSize() > 0 {
								item.Bitrate = int64(float64(sess.FileSize()*8) / knownPlayLong)
							}
							res.Source = "115_header"
						}
					}
				}
			}
		}
	}

	// Final fallback: apply filename hints only after all authoritative channels
	// (Emby / local_header / 115_video / 115_header) have run.
	beforeFallbackRes := item.Resolution
	for _, hintText := range []string{vinfoFileName, matchedFileName, sessFileName, item.FilePath + " " + item.Title} {
		if strings.TrimSpace(hintText) != "" {
			applyMediaHintsFromText(&item, hintText)
		}
	}
	if res.Source == "" && item.Resolution != beforeFallbackRes && !refinerItemIsAnomaly(item) {
		res.Source = "filename"
	} else if res.Source == "" && (item.Resolution != origRes || item.VideoCodec != origCodec) {
		res.Source = "filename"
	}

	// Recompute quality score (clamped to [0, 100]) & upgrade_candidate flag.
	tier := resolutionTier(item.Resolution)
	if tier == 0 {
		tier = 1
	}
	item.Score = scoreMediaQuality(tier, item.VideoCodec, item.AudioCodec, item.HasHDR, item.HasDoVi, false, false, item.Bitrate)
	if item.CurrentQuality == "" || item.CurrentQuality == "unknown" {
		item.CurrentQuality = item.Resolution
	}
	item.UpgradeCandidate = isRefinerUpgradeCandidate(tier, targetTier, item.Score, cfg.MinScoreThreshold)

	changed := item.Score != origScore ||
		item.Resolution != origRes ||
		item.VideoCodec != origCodec ||
		item.AudioCodec != origAudioCodec ||
		item.SizeBytes != origSize ||
		item.Bitrate != origBitrate ||
		item.HasHDR != origHDR ||
		item.HasDoVi != origDoVi ||
		item.Cloud115FileID != origFID ||
		item.Cloud115CID != origCID

	if changed {
		if err := s.store.UpsertRefinerItems(ctx, []RefinerItem{item}); err != nil {
			return res, err
		}
		res.Probed = true
		res.Message = fmt.Sprintf("已通过 %s 补全画质（%s · %d 分）", probeSourceLabel(res.Source), firstNonEmpty(item.Resolution, "unknown"), item.Score)
	} else {
		res.Message = "未获取到更详细的画质信息"
	}
	// Only persist to refiner_probe_cache when a valid resolution was resolved;
	// never permanently lock unresolved/unknown items in cache.
	if !refinerItemIsAnomaly(item) {
		_ = s.store.SaveRefinerProbeCache(ctx, RefinerProbeCacheEntry{
			ItemID:         item.ItemID,
			FilePath:       item.FilePath,
			Cloud115FileID: item.Cloud115FileID,
			Cloud115CID:    item.Cloud115CID,
			PickCode:       res.PickCode,
			Resolution:     item.Resolution,
			VideoCodec:     item.VideoCodec,
			AudioCodec:     item.AudioCodec,
			Bitrate:        item.Bitrate,
			SizeBytes:      item.SizeBytes,
			HasHDR:         item.HasHDR,
			HasDoVi:        item.HasDoVi,
			Score:          clampQualityScore(item.Score),
			ProbeSource:    firstNonEmpty(res.Source, "probed"),
		})
	}
	res.Item = item
	return res, nil
}

func isBlurayDiscHint(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, ".iso") || strings.Contains(lower, "/bdmv/") || strings.Contains(lower, "bdmv")
}

func applyMediaHintsFromText(item *RefinerItem, text string) {
	if item == nil || strings.TrimSpace(text) == "" {
		return
	}
	lower := strings.ToLower(text)
	if item.Resolution == "" || item.Resolution == "unknown" {
		if r, _ := detectResolution(0, 0, text); r != "" && r != "unknown" {
			item.Resolution = r
			item.CurrentQuality = r
		}
	}
	if item.VideoCodec == "" {
		switch {
		case strings.Contains(lower, "av1"):
			item.VideoCodec = "av1"
		case strings.Contains(lower, "hevc") || strings.Contains(lower, "x265") || strings.Contains(lower, "h265") || strings.Contains(lower, "h.265"):
			item.VideoCodec = "hevc"
		case strings.Contains(lower, "h264") || strings.Contains(lower, "x264") || strings.Contains(lower, "h.264") || strings.Contains(lower, "avc"):
			item.VideoCodec = "h264"
		}
	}
	if !item.HasDoVi && (strings.Contains(lower, "dovi") || strings.Contains(lower, ".dv.") || strings.Contains(lower, "dolby vision") || strings.Contains(lower, "dolby.vision")) {
		item.HasDoVi = true
		item.HasHDR = true
	}
	if !item.HasHDR && strings.Contains(lower, "hdr") {
		item.HasHDR = true
	}
}

func isCloud115RiskErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "risk") || strings.Contains(low, "429") || strings.Contains(low, "风控") || strings.Contains(low, "cooldown") || strings.Contains(low, "rate")
}

func applyContainerHeaderToItem(item *RefinerItem, hdr *ContainerHeaderInfo, singleFileSize int64, isSeason bool) {
	if item == nil || hdr == nil {
		return
	}
	if singleFileSize > 0 && (!isSeason || item.SizeBytes <= 0) && item.SizeBytes <= 0 {
		item.SizeBytes = singleFileSize
	}
	if hdr.Width > 0 || hdr.Height > 0 {
		if rStr, _ := detectResolution(hdr.Width, hdr.Height, ""); rStr != "" && rStr != "unknown" {
			item.Resolution = rStr
			item.CurrentQuality = rStr
		}
	}
	if hdr.VideoCodec != "" {
		item.VideoCodec = hdr.VideoCodec
	}
	if hdr.AudioCodec != "" && item.AudioCodec == "" {
		item.AudioCodec = hdr.AudioCodec
	}
	if hdr.HasDoVi {
		item.HasDoVi = true
		item.HasHDR = true
	} else if hdr.HasHDR {
		item.HasHDR = true
	}
}

func (s *Service) effectiveLocalProbeRoots() []string {
	if s != nil && len(s.localProbeRoots) > 0 {
		return s.localProbeRoots
	}
	roots := make([]string, 0, len(defaultLocalMountDir)+4)
	for _, envKey := range []string{"MH_CLOUD115_MOUNT_DIR", "MH_LOCAL_MEDIA_ROOTS"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ':' || r == ',' }) {
				if p := strings.TrimSpace(part); p != "" {
					roots = append(roots, p)
				}
			}
		}
	}
	roots = append(roots, defaultLocalMountDir...)
	return roots
}

// resolveSafeLocalProbeFile safely maps filePath onto an existing mounted local
// directory, enforcing filepath.Clean + symlink-resolved prefix containment,
// exact base filename equality, regular-file verification, and zero path traversal.
func (s *Service) resolveSafeLocalProbeFile(filePath string) string {
	raw := strings.TrimSpace(filePath)
	if raw == "" || isSTRMPath(raw) {
		return ""
	}
	norm := normalizeSlashPath(raw)
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return ""
		}
	}
	wantBase := strings.TrimSpace(path.Base(norm))
	if wantBase == "" || wantBase == "." || wantBase == ".." || wantBase == "/" {
		return ""
	}
	ext := strings.ToLower(path.Ext(wantBase))
	if !headerProbeContainerExts[ext] {
		return ""
	}
	rel := strings.TrimLeft(norm, "/")

	for _, root := range s.effectiveLocalProbeRoots() {
		trimmedRoot := strings.TrimSpace(root)
		if trimmedRoot == "" || !filepath.IsAbs(trimmedRoot) {
			continue
		}
		cleanRoot := filepath.Clean(trimmedRoot)
		rootInfo, err := os.Stat(cleanRoot)
		if err != nil || !rootInfo.IsDir() {
			continue
		}
		realRoot, err := filepath.EvalSymlinks(cleanRoot)
		if err != nil {
			continue
		}
		realRoot = filepath.Clean(realRoot)

		candidates := make([]string, 0, 2)
		if rel != "" {
			candidates = append(candidates, filepath.Join(cleanRoot, filepath.FromSlash(rel)))
		}
		if strings.HasPrefix(norm, "/") {
			candidates = append(candidates, filepath.Clean(filepath.FromSlash(norm)))
		}

		rootPrefix := cleanRoot
		if !strings.HasSuffix(rootPrefix, string(filepath.Separator)) {
			rootPrefix += string(filepath.Separator)
		}
		realRootPrefix := realRoot
		if !strings.HasSuffix(realRootPrefix, string(filepath.Separator)) {
			realRootPrefix += string(filepath.Separator)
		}

		for _, cand := range candidates {
			cleanCand := filepath.Clean(cand)
			if !strings.HasPrefix(cleanCand, rootPrefix) || filepath.Base(cleanCand) != wantBase {
				continue
			}
			realCand, err := filepath.EvalSymlinks(cleanCand)
			if err != nil {
				continue
			}
			realCand = filepath.Clean(realCand)
			if !strings.HasPrefix(realCand, realRootPrefix) || filepath.Base(realCand) != wantBase {
				continue
			}
			fi, err := os.Stat(realCand)
			if err != nil || !fi.Mode().IsRegular() || fi.Size() < 16 {
				continue
			}
			return realCand
		}
	}
	return ""
}

func (s *Service) tryProbeLocalContainerHeader(ctx context.Context, filePath string) (*ContainerHeaderInfo, int64, bool) {
	safePath := s.resolveSafeLocalProbeFile(filePath)
	if safePath == "" {
		return nil, 0, false
	}
	hdr, size, err := ProbeLocalMediaContainerHeader(ctx, safePath)
	if err != nil || hdr == nil || (hdr.Width <= 0 && hdr.Height <= 0 && hdr.VideoCodec == "") {
		return nil, 0, false
	}
	return hdr, size, true
}

func probeSourceLabel(src string) string {
	switch src {
	case "cache":
		return "持久探测缓存"
	case "115_video":
		return "115 原生视频接口"
	case "115_header":
		return "115 容器头精准探测"
	case "local_header":
		return "本地挂载容器头探测"
	case "115_search":
		return "115 原生文件检索"
	case "emby_detail":
		return "FBZ/Emby 媒体库详情"
	case "filename":
		return "文件名解析"
	default:
		return "原生探测"
	}
}

// ---------------- HTTP Handlers for 115 Native Probe ----------------

func (s *Service) handleRefinerProbeItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeGapIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的媒体 ID"})
		return
	}
	item, err := s.store.GetRefinerItem(r.Context(), itemID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	_ = decodeOptionalJSON(r, &body)
	force := body.Force || strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("force")), "true") || r.URL.Query().Get("force") == "1"

	cfg, _ := s.GetRefinerConfig(r.Context())
	out, err := s.probeSingleRefinerItemWithOptions(r.Context(), item, cfg, force)
	if err != nil {
		status := http.StatusBadGateway
		if out.RateLimit {
			status = http.StatusTooManyRequests
		}
		writeJSON(w, status, map[string]any{"status": "error", "message": err.Error(), "data": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": out.Message,
		"data": map[string]any{
			"probed":        out.Probed,
			"cache_hit":     out.CacheHit,
			"source":        out.Source,
			"source_label":  probeSourceLabel(out.Source),
			"pick_code":     out.PickCode,
			"file_id":       out.FileID,
			"emby_id":       out.Item.ItemID,
			"resolution":    out.Item.Resolution,
			"video_codec":   out.Item.VideoCodec,
			"video_range":   refinerVideoRangeLabel(out.Item),
			"size_bytes":    out.Item.SizeBytes,
			"bitrate":       out.Item.Bitrate,
			"quality_score": clampQualityScore(out.Item.Score),
			"is_anomaly":    refinerItemIsAnomaly(out.Item),
		},
	})
}

func (s *Service) handleRefinerProbeStatus(w http.ResponseWriter, r *http.Request) {
	s.refinerProbeMu.Lock()
	st := s.refinerProbe
	s.refinerProbeMu.Unlock()

	elapsed := 0
	if !st.startedAt.IsZero() {
		end := s.nowFn()
		if !st.running && !st.finishedAt.IsZero() {
			end = st.finishedAt
		}
		if secs := int(end.Sub(st.startedAt).Seconds()); secs > 0 {
			elapsed = secs
		}
	}
	progress := 0
	if st.total > 0 {
		progress = st.processed * 100 / st.total
		if progress > 100 {
			progress = 100
		}
	} else if !st.running && st.processed > 0 {
		progress = 100
	}
	remaining := st.total - st.processed
	if remaining < 0 {
		remaining = 0
	}
	invalidCache, crossMatchedCache := s.store.CountDirtyRefinerProbeCache(r.Context())

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"is_probing":          st.running,
			"paused":              st.paused,
			"pause_reason":        st.pauseReason,
			"only_anomaly":        st.onlyAnomaly,
			"force_reprobe":       st.forceReprobe,
			"purged_dirty_cache":  st.purgedDirtyCache,
			"progress":            progress,
			"total":               st.total,
			"processed":           st.processed,
			"remaining":           remaining,
			"updated":             st.updated,
			"skipped":             st.skipped,
			"failed":              st.failed,
			"elapsed_seconds":     elapsed,
			"last_item":           st.lastItem,
			"last_error":          st.lastError,
			"cached_count":        s.store.CountRefinerProbeCache(r.Context()),
			"invalid_cache_count": invalidCache,
			"cross_matched_count": crossMatchedCache,
			"dirty_cache_count":   invalidCache + crossMatchedCache,
			"cloud115_ready":      s.cloud115 != nil && s.cloud115.Configured(),
		},
	})
}

func (s *Service) handleRefinerProbeStop(w http.ResponseWriter, r *http.Request) {
	s.refinerProbeMu.Lock()
	cancel := s.refinerProbe.cancel
	running := s.refinerProbe.running
	s.refinerProbeMu.Unlock()
	if running && cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已发送停止 115 原生探测信号",
	})
}

func (s *Service) handleRefinerProbeCacheClean(w http.ResponseWriter, r *http.Request) {
	s.refinerProbeMu.Lock()
	running := s.refinerProbe.running
	s.refinerProbeMu.Unlock()
	if running {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "115 原生探测正在进行中，请先停止探测再清理缓存",
		})
		return
	}

	var req RefinerProbeCacheCleanRequest
	_ = decodeOptionalJSON(r, &req)
	res, err := s.store.CleanRefinerProbeCache(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	msg := fmt.Sprintf(
		"已安全清理 %d 条错误/错配探测缓存（无效缓存 %d · 疑似串片 %d · 异常缓存 %d），修正越界评分 %d 条，重置串片条目 %d 条，保留 %d 条有效缓存",
		res.RemovedTotal, res.RemovedInvalid, res.RemovedCrossMatched, res.RemovedAnomalyCache,
		res.ClampedItemScores, res.ResetCrossMatchedItems, res.RemainingCache,
	)
	if res.Scope == "items" {
		msg = fmt.Sprintf("已清理指定条目的 %d 条探测缓存，保留 %d 条有效缓存", res.RemovedItems, res.RemainingCache)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": msg,
		"data":    res,
	})
}

func (s *Service) handleRefinerProbeStart(w http.ResponseWriter, r *http.Request) {
	if (s.cloud115 == nil || !s.cloud115.Configured()) && (s.emby == nil || !s.emby.Configured()) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "115 网盘与媒体服务器均未配置，无法执行原生探测",
		})
		return
	}

	var body struct {
		Limit           int   `json:"limit"`
		All             *bool `json:"all"`
		OnlyAnomaly     *bool `json:"only_anomaly"`
		Force           bool  `json:"force"`
		ForceReprobe    bool  `json:"force_reprobe"`
		CleanDirtyCache *bool `json:"clean_dirty_cache"`
	}
	_ = decodeOptionalJSON(r, &body)

	// Default behavior covers ALL uncached anomaly entries (limit <= 0 or all=true)
	// up to maxRefinerProbeBatchLimit so 703+ anomalies can be cleared smoothly in one run.
	probeAll := (body.All != nil && *body.All) || body.Limit <= 0
	limit := body.Limit
	if probeAll {
		limit = maxRefinerProbeBatchLimit
	} else if limit > maxRefinerProbeBatchLimit {
		limit = maxRefinerProbeBatchLimit
	}
	onlyAnomaly := true
	if body.OnlyAnomaly != nil {
		onlyAnomaly = *body.OnlyAnomaly
	}
	forceReprobe := body.Force || body.ForceReprobe
	cleanDirty := true
	if body.CleanDirtyCache != nil {
		cleanDirty = *body.CleanDirtyCache
	}

	s.refinerProbeMu.Lock()
	if s.refinerProbe.running {
		s.refinerProbeMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "115 原生探测正在进行中，请等待当前批次完成",
		})
		return
	}
	// Mark running before releasing the mutex so concurrent start requests are
	// rejected while status/stop endpoints never block on Emby/SQLite I/O.
	s.refinerProbe = refinerProbeState{
		running:      true,
		onlyAnomaly:  onlyAnomaly,
		forceReprobe: forceReprobe,
		startedAt:    s.nowFn().UTC(),
	}
	s.refinerProbeMu.Unlock()

	resetProbeState := func() {
		s.refinerProbeMu.Lock()
		s.refinerProbe.running = false
		s.refinerProbe.finishedAt = s.nowFn().UTC()
		s.refinerProbe.cancel = nil
		s.refinerProbeMu.Unlock()
	}

	// Auto-purge historical invalid/unknown/illegal-score/cross-matched cache entries
	// so previously locked anomaly rows can be probed immediately.
	var purgedDirty int64
	if cleanDirty {
		if cleanRes, cErr := s.store.PurgeInvalidRefinerProbeCache(r.Context()); cErr == nil {
			purgedDirty = cleanRes.RemovedTotal
		}
	}

	cfg, _ := s.GetRefinerConfig(r.Context())
	excludedTokens := s.resolveExcludedLibraryTokens(r.Context(), cfg.ExcludedLibraries)
	var cacheByID map[string]RefinerProbeCacheEntry
	var cacheByPath map[string]RefinerProbeCacheEntry
	if !forceReprobe {
		cacheByID, cacheByPath, _ = s.store.LoadRefinerProbeCacheMap(r.Context())
	}

	// Stream across paginated refiner_items to collect all matching items up to `limit`.
	initCap := limit
	if initCap > 1024 {
		initCap = 1024
	}
	items := make([]RefinerItem, 0, initCap)
	const pageChunk = 250
	anomalyFilter := ""
	if onlyAnomaly {
		anomalyFilter = "yes"
	}
	for offset := 0; len(items) < limit && offset < 50000; offset += pageChunk {
		pageItems, _, err := s.store.ListRefinerScanItems(r.Context(), RefinerScanQuery{
			Anomaly:           anomalyFilter,
			MaxScore:          1 << 30,
			Limit:             pageChunk,
			Offset:            offset,
			ExcludedLibraries: excludedTokens,
		})
		if err != nil {
			resetProbeState()
			writeDomainError(w, err)
			return
		}
		if len(pageItems) == 0 {
			break
		}
		for _, it := range pageItems {
			if !forceReprobe {
				if cached, ok := cacheByID[strings.TrimSpace(it.ItemID)]; ok && isValidRefinerProbeCacheEntry(cached) {
					continue
				}
				if pk := normalizeProbePathKey(it.FilePath); pk != "" {
					if cached, ok := cacheByPath[pk]; ok && isValidRefinerProbeCacheEntry(cached) {
						continue
					}
				}
			}
			items = append(items, it)
			if len(items) >= limit {
				break
			}
		}
		if len(pageItems) < pageChunk {
			break
		}
	}
	if len(items) == 0 {
		resetProbeState()
		msg := "没有需要探测的异常条目"
		if !onlyAnomaly {
			msg = "所有条目均已命中有效探测缓存（可开启强制重探刷新）"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": msg,
			"data": map[string]any{
				"is_probing":         false,
				"total":              0,
				"purged_dirty_cache": purgedDirty,
			},
		})
		return
	}

	batchTimeout := time.Duration(len(items)) * 5 * time.Second
	if batchTimeout < 20*time.Minute {
		batchTimeout = 20 * time.Minute
	}
	if batchTimeout > 2*time.Hour {
		batchTimeout = 2 * time.Hour
	}
	probeCtx, cancel := context.WithTimeout(s.autoRescanBaseContext(), batchTimeout)
	s.refinerProbeMu.Lock()
	s.refinerProbe.total = len(items)
	s.refinerProbe.purgedDirtyCache = purgedDirty
	s.refinerProbe.cancel = cancel
	s.refinerProbeMu.Unlock()

	pacingDelay := s.refinerProbeDelay
	if pacingDelay <= 0 {
		pacingDelay = defaultRefinerProbePacingDelay
	}

	go func(batch []RefinerItem, batchCfg RefinerConfig, forceBatch bool, delay time.Duration) {
		defer cancel()
		consecutiveFailures := 0
	probeLoop:
		for idx, it := range batch {
			if probeCtx.Err() != nil {
				break
			}
			s.refinerProbeMu.Lock()
			s.refinerProbe.lastItem = it.Title
			s.refinerProbeMu.Unlock()

			out, pErr := s.probeSingleRefinerItemWithOptions(probeCtx, it, batchCfg, forceBatch)
			s.refinerProbeMu.Lock()
			s.refinerProbe.processed = idx + 1
			if pErr != nil {
				s.refinerProbe.failed++
				s.refinerProbe.lastError = pErr.Error()
				consecutiveFailures++
				if out.RateLimit {
					remaining := len(batch) - (idx + 1)
					reason := fmt.Sprintf("触发 115 防风控限流，已自动暂停探测（剩余 %d 条可稍后继续）: %s", remaining, pErr.Error())
					s.refinerProbe.paused = true
					s.refinerProbe.pauseReason = reason
					s.refinerProbe.lastError = reason
					s.refinerProbeMu.Unlock()
					break
				}
				if consecutiveFailures >= refinerProbeConsecutiveFailCap {
					remaining := len(batch) - (idx + 1)
					reason := fmt.Sprintf("连续 %d 次 115 探测异常，已触发熔断保护自动暂停（剩余 %d 条可稍后继续）: %s", consecutiveFailures, remaining, pErr.Error())
					s.refinerProbe.paused = true
					s.refinerProbe.pauseReason = reason
					s.refinerProbe.lastError = reason
					s.refinerProbeMu.Unlock()
					break
				}
			} else {
				consecutiveFailures = 0
				if out.Probed {
					s.refinerProbe.updated++
				} else {
					s.refinerProbe.skipped++
				}
			}
			s.refinerProbeMu.Unlock()

			// Gentle pacing after every 115 request (both hits and misses) to respect anti-risk limits.
			if idx+1 < len(batch) && (out.UsedCloud115 || out.Source == "115_video" || out.Source == "115_header" || out.Source == "115_search") {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-probeCtx.Done():
					timer.Stop()
					break probeLoop
				}
			}
		}
		resetProbeState()
	}(items, cfg, forceReprobe, pacingDelay)

	modeNote := "异常条目"
	if !onlyAnomaly {
		modeNote = "全部未缓存条目"
	}
	if forceReprobe {
		modeNote += "（强制重探）"
	}
	msg := fmt.Sprintf("已启动 115 原生探测（%s共 %d 条）", modeNote, len(items))
	if purgedDirty > 0 {
		msg = fmt.Sprintf("已自动清理 %d 条脏缓存并启动 115 原生探测（%s共 %d 条）", purgedDirty, modeNote, len(items))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": msg,
		"data": map[string]any{
			"is_probing":         true,
			"total":              len(items),
			"only_anomaly":       onlyAnomaly,
			"force_reprobe":      forceReprobe,
			"purged_dirty_cache": purgedDirty,
		},
	})
}

func parseTMDBIDFromText(raw string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return n
	}
	if m := tmdbIDInTextRe.FindStringSubmatch(raw); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func parseYearFromText(raw string) string {
	if m := yearInTextRe.FindStringSubmatch(raw); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func parseRefinerTransferBody(r *http.Request) (map[string]any, error) {
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}
