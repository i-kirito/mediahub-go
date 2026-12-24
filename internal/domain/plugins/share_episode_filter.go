package plugins

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

// ErrShareMissingTargetEpisodes indicates a 115 share snapshot was cleanly parsed
// into episode video files, and none of the requested missing episodes exist in it.
// Wrapping resources.ErrTransferNotStarted allows Gap Autofill / Ongoing Follow /
// FBZ Request Sync to cleanly skip stale cumulative packs and try the next candidate.
var ErrShareMissingTargetEpisodes = fmt.Errorf("%w: share does not contain requested target episodes", resources.ErrTransferNotStarted)

const (
	shareFilterPageLimit   = 100
	shareFilterMaxDepth    = 5
	shareFilterMaxRequests = 40
	shareFilterMaxFiles    = 2000
	shareFilterMaxEpSpan   = 60
)

var (
	shareVideoExts = map[string]struct{}{
		".mkv": {}, ".mp4": {}, ".ts": {}, ".m2ts": {}, ".avi": {}, ".mov": {},
		".wmv": {}, ".flv": {}, ".webm": {}, ".mpg": {}, ".mpeg": {}, ".rmvb": {},
		".strm": {}, ".iso": {}, ".vob": {},
	}
	shareSubtitleExts = map[string]struct{}{
		".srt": {}, ".ass": {}, ".ssa": {}, ".sup": {}, ".vtt": {}, ".sub": {}, ".idx": {},
	}

	reShareTMDBTag   = regexp.MustCompile(`(?i)[\{\[\(]\s*tmdb(?:id)?[-=:_ ]*\d+\s*[\}\]\)]`)
	reShareParenYear = regexp.MustCompile(`[\(\[（【]\s*(?:19|20)\d{2}\s*[\)\]）】]`)
	reShareCRC32     = regexp.MustCompile(`\[[0-9a-fA-F]{8}\]`)

	reShareDirSeasonSpanS    = regexp.MustCompile(`(?i)s0?(\d{1,2})\s*[-~～至到]\s*s?0?(\d{1,2})`)
	reShareDirSeasonSpanWord = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})\s*[-~～至到]\s*(?:season[ ._-]*)?0?(\d{1,2})`)
	reShareDirSeasonS        = regexp.MustCompile(`(?i)s0?(\d{1,2})`)
	reShareDirSeasonWord     = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})`)
	reShareDirCNSeasonSpan   = regexp.MustCompile(`第\s*(\d{1,2})\s*[-~～至到]\s*(\d{1,2})\s*季`)
	reShareDirCNSeasonDigit  = regexp.MustCompile(`第\s*0*(\d{1,2})\s*季`)
	reShareDirCNSeasonWord   = regexp.MustCompile(`第\s*([零〇一二两三四五六七八九十]{1,3})\s*季`)
	reShareSpecialsDir       = regexp.MustCompile(`(?i)^(?:specials?|sp|extras?|featurettes?|trailers?|ova|oad|花絮|特典|预告(?:片)?)$`)

	reShareExtraToken = regexp.MustCompile(`(?i)(?:^|[ ._\-\[\(])(?:ncop\d*|nced\d*|pv\d*|cm\d*|menu|trailer|teaser|sample)(?:$|[ ._\-\]\)])`)
	reShareExtraCJK   = regexp.MustCompile(`(?:花絮|预告片|特典映像|片头曲|片尾曲)`)

	// Explicit SxxEyy and multi-episode forms: S01E13, S01E13-E14, S01E13-14, S01E13E14, S01E13~S01E14.
	reShareSxxEyy = regexp.MustCompile(`(?i)s0?(\d{1,2})[ ._-]*e0?(\d{1,4})(?:\s*[-~～至到]\s*(?:s0?\d{1,2}[ ._-]*)?(?:ep|e)?0?(\d{1,4})|e0?(\d{1,4}))?`)
	// Explicit EPxx / Exx forms: EP13, Ep.13, EP13-EP14, EP13-14, E13, E13-E14, E13-14.
	reShareEPorE = regexp.MustCompile(`(?i)(?:ep[ ._-]?0*(\d{1,4})|e0*(\d{1,4}))(?:\s*[-~～至到]\s*(?:ep[ ._-]?|e)?0*(\d{1,4}))?`)
	// Chinese episode forms: 第13集, 第013话, 第13-14集, 第十三集, 13集 (excluding 全14集 / 共14集 / 更新至14集).
	reShareCJKEpDigit = regexp.MustCompile(`第\s*0*(\d{1,4})(?:\s*[-~～至到]\s*0*(\d{1,4}))?\s*[集期话話回]`)
	reShareCJKEpWord  = regexp.MustCompile(`第\s*([零〇一二两三四五六七八九十百]{1,5})\s*[集期话話回]`)
	reShareBareCJKEp  = regexp.MustCompile(`0*(\d{1,4})\s*[集期话話]`)
	reSharePackTotal  = regexp.MustCompile(`(?:全|共|更新至|更至|完结)\s*0*\d{1,4}\s*[集期话話]`)
	// Anime / flat episode forms: " - 13 ", "[13]", or pure numeric stem "13".
	reSharePureDigits   = regexp.MustCompile(`^0*(\d{1,3})(?:v\d)?$`)
	reShareDashEpisode  = regexp.MustCompile(`(?i)[ ][-–—][ ]0*(\d{1,3})(?:v\d)?(?:[ \[\(\._-]|$)`)
	reShareBrackEpisode = regexp.MustCompile(`(?i)\[0*(\d{1,3})(?:v\d)?\]`)
)

// ShareEpisodeSelection describes the selective file_id match result for a 115 share.
type ShareEpisodeSelection struct {
	FileIDs            []string
	MatchedEpisodes    []int
	ParsedVideoCount   int
	UnparsedVideoCount int
	NeedsSeasonFolder  bool
	FallbackWholeShare bool
	EmptyMatch         bool
}

type shareDirListing struct {
	seasonHint int
	items      []cloud115.ShareSnapItem
}

// SelectShareEpisodeFileIDs walks a 115 share directory tree with bounded depth and
// request budget, selecting only video (and matching subtitle) file_ids that match
// targetSeason and targetEpisodes.
func SelectShareEpisodeFileIDs(
	ctx context.Context,
	selector Cloud115ShareSelector,
	shareURL, passcode string,
	targetSeason int,
	targetEpisodes []int,
) (*ShareEpisodeSelection, error) {
	if selector == nil || targetSeason < 0 || len(targetEpisodes) == 0 {
		return &ShareEpisodeSelection{FallbackWholeShare: true}, nil
	}
	wantEps := make(map[int]struct{}, len(targetEpisodes))
	for _, ep := range targetEpisodes {
		if ep > 0 {
			wantEps[ep] = struct{}{}
		}
	}
	if len(wantEps) == 0 {
		return &ShareEpisodeSelection{FallbackWholeShare: true}, nil
	}

	shareCode, receiveCode := extractShareCodeAndPasscode(shareURL, passcode)
	if shareCode == "" {
		return &ShareEpisodeSelection{FallbackWholeShare: true}, nil
	}

	visited := make(map[string]struct{}, 16)
	var dirs []shareDirListing
	requestsUsed := 0
	filesSeen := 0

	var walk func(cid string, depth int, inheritedSeason int) error
	walk = func(cid string, depth int, inheritedSeason int) error {
		if depth > shareFilterMaxDepth {
			return errors.New("share depth limit exceeded")
		}
		if _, seen := visited[cid]; seen {
			return nil
		}
		visited[cid] = struct{}{}

		offset := 0
		var dirItems []cloud115.ShareSnapItem
		var subDirs []cloud115.ShareSnapItem
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if requestsUsed >= shareFilterMaxRequests {
				return errors.New("share snapshot request budget exceeded")
			}
			requestsUsed++
			page, err := selector.GetShareSnap(ctx, cloud115.ShareSnapRequest{
				ShareCode:   shareCode,
				ReceiveCode: receiveCode,
				CID:         cid,
				Offset:      offset,
				Limit:       shareFilterPageLimit,
			})
			if err != nil {
				return err
			}
			if page == nil || len(page.Items) == 0 {
				break
			}
			for _, it := range page.Items {
				name := strings.TrimSpace(it.Name)
				if name == "" {
					continue
				}
				if it.IsDir {
					subDirs = append(subDirs, it)
				} else {
					filesSeen++
					if filesSeen > shareFilterMaxFiles {
						return errors.New("share file count limit exceeded")
					}
					dirItems = append(dirItems, it)
				}
			}
			offset += len(page.Items)
			if page.Count <= 0 || offset >= page.Count {
				break
			}
		}

		if len(dirItems) > 0 {
			dirs = append(dirs, shareDirListing{seasonHint: inheritedSeason, items: dirItems})
		}

		for _, sd := range subDirs {
			childCID := strings.TrimSpace(sd.CID)
			if childCID == "" || childCID == "0" {
				continue
			}
			dirName := strings.TrimSpace(sd.Name)
			if targetSeason > 0 && reShareSpecialsDir.MatchString(dirName) {
				continue
			}
			dirSeasons := parseShareExplicitSeasons(dirName)
			childSeasonHint := inheritedSeason
			if len(dirSeasons) > 0 {
				// Prune directories explicitly belonging exclusively to other seasons (e.g. Season 2 when target is Season 1).
				if !slices.Contains(dirSeasons, targetSeason) {
					continue
				}
				if len(dirSeasons) == 1 {
					childSeasonHint = dirSeasons[0]
				}
			}
			if err := walk(childCID, depth+1, childSeasonHint); err != nil {
				return err
			}
		}
		return nil
	}

	if err := walk("0", 0, -1); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		// Safety fallback: transient snapshot error or huge directory falls back cleanly.
		return &ShareEpisodeSelection{FallbackWholeShare: true}, nil
	}

	sel := &ShareEpisodeSelection{}
	var selectedIDs []string
	seenID := make(map[string]struct{})
	matchedEpSet := make(map[int]struct{})

	addFileID := func(fid string) {
		fid = strings.TrimSpace(fid)
		if fid == "" {
			return
		}
		if _, exists := seenID[fid]; exists {
			return
		}
		seenID[fid] = struct{}{}
		selectedIDs = append(selectedIDs, fid)
	}

	for _, dir := range dirs {
		matchedVideoStems := make([]string, 0, len(wantEps))
		var pendingSubs []cloud115.ShareSnapItem

		for _, it := range dir.items {
			ext, stem := splitShareExtAndStem(it.Name)
			if _, isVideo := shareVideoExts[ext]; isVideo {
				season, eps, explicitSeason, ok := parseShareLeafSeasonEpisodes(stem, dir.seasonHint, targetSeason)
				if !ok || len(eps) == 0 {
					sel.UnparsedVideoCount++
					continue
				}
				sel.ParsedVideoCount++
				if season != targetSeason {
					continue
				}
				hit := false
				for _, ep := range eps {
					if _, want := wantEps[ep]; want {
						hit = true
						matchedEpSet[ep] = struct{}{}
					}
				}
				if hit && strings.TrimSpace(it.FileID) != "" {
					addFileID(it.FileID)
					matchedVideoStems = append(matchedVideoStems, strings.ToLower(stem))
					if targetSeason > 1 && !explicitSeason {
						sel.NeedsSeasonFolder = true
					}
				}
				continue
			}
			if _, isSub := shareSubtitleExts[ext]; isSub {
				pendingSubs = append(pendingSubs, it)
			}
		}

		// Match companion subtitles for the selected episodes in the same folder.
		if len(pendingSubs) > 0 {
			for _, sub := range pendingSubs {
				if strings.TrimSpace(sub.FileID) == "" {
					continue
				}
				_, subStem := splitShareExtAndStem(sub.Name)
				lowerSubStem := strings.ToLower(subStem)
				matchedByStem := false
				for _, vStem := range matchedVideoStems {
					if lowerSubStem == vStem ||
						strings.HasPrefix(lowerSubStem, vStem+".") ||
						strings.HasPrefix(lowerSubStem, vStem+"_") ||
						strings.HasPrefix(lowerSubStem, vStem+"-") {
						matchedByStem = true
						break
					}
				}
				if matchedByStem {
					addFileID(sub.FileID)
					continue
				}
				season, eps, _, ok := parseShareLeafSeasonEpisodes(subStem, dir.seasonHint, targetSeason)
				if ok && season == targetSeason {
					for _, ep := range eps {
						if _, want := wantEps[ep]; want {
							addFileID(sub.FileID)
							break
						}
					}
				}
			}
		}
	}

	if len(selectedIDs) > 0 {
		sel.FileIDs = selectedIDs
		sel.MatchedEpisodes = make([]int, 0, len(matchedEpSet))
		for ep := range matchedEpSet {
			sel.MatchedEpisodes = append(sel.MatchedEpisodes, ep)
		}
		slices.Sort(sel.MatchedEpisodes)
		return sel, nil
	}

	// Zero matched video files:
	// - If all video files in the share were positively parsed as other episodes/seasons
	//   (e.g. a cumulative S01E01..E12 share when we need [13, 14]), report EmptyMatch so
	//   the caller skips this stale share instead of dumping 12 duplicate episodes onto 115.
	// - If filenames were opaque/unparseable (UnparsedVideoCount > 0 or 0 videos), fall back
	//   cleanly to whole-share transfer so unusual layouts never break.
	if sel.ParsedVideoCount > 0 && sel.UnparsedVideoCount == 0 {
		sel.EmptyMatch = true
		return sel, nil
	}
	sel.FallbackWholeShare = true
	return sel, nil
}

func extractShareCodeAndPasscode(rawURL, explicitPasscode string) (string, string) {
	_, code, pwd := cloud115.ParsePublicShareURL(rawURL)
	if code == "" {
		if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			for i, p := range parts {
				if p == "s" && i+1 < len(parts) {
					code = strings.TrimSpace(parts[i+1])
					break
				}
			}
			if pwd == "" {
				for _, k := range []string{"password", "pwd", "receive_code"} {
					if v := strings.TrimSpace(u.Query().Get(k)); v != "" {
						pwd = v
						break
					}
				}
			}
		}
	}
	if p := strings.TrimSpace(explicitPasscode); p != "" {
		pwd = p
	}
	return code, pwd
}

func splitShareExtAndStem(name string) (ext, stem string) {
	name = strings.TrimSpace(name)
	dot := strings.LastIndex(name, ".")
	if dot <= 0 || dot == len(name)-1 {
		return "", name
	}
	return strings.ToLower(name[dot:]), strings.TrimSpace(name[:dot])
}

func isShareASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isShareASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isShareASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func findShareBoundedSubmatches(text string, re *regexp.Regexp, blockPrevAlnum, blockPrevDigit, blockFollowDigit bool) [][]string {
	var out [][]string
	for _, loc := range re.FindAllStringSubmatchIndex(text, -1) {
		if loc[0] > 0 {
			prev := text[loc[0]-1]
			if (blockPrevAlnum && isShareASCIIAlnum(prev)) || (blockPrevDigit && isShareASCIIDigit(prev)) {
				continue
			}
		}
		if blockFollowDigit && loc[1] < len(text) && isShareASCIIDigit(text[loc[1]]) {
			continue
		}
		groups := make([]string, 0, (len(loc)-2)/2)
		for i := 2; i < len(loc); i += 2 {
			if loc[i] >= 0 {
				groups = append(groups, text[loc[i]:loc[i+1]])
			} else {
				groups = append(groups, "")
			}
		}
		out = append(out, groups)
	}
	return out
}

// parseShareExplicitSeasons extracts explicit season declarations from a directory or title stem.
func parseShareExplicitSeasons(text string) []int {
	clean := reShareTMDBTag.ReplaceAllString(text, " ")
	set := make(map[int]struct{})
	addRange := func(a, b int) {
		if a < 0 || b < 0 || a > 100 || b > 100 {
			return
		}
		if a > b {
			a, b = b, a
		}
		if b-a > 30 {
			return
		}
		for i := a; i <= b; i++ {
			set[i] = struct{}{}
		}
	}

	// Note: S01E01-E14 must parse as Season 1, NOT Season 1..14!
	for _, loc := range reShareSxxEyy.FindAllStringSubmatchIndex(clean, -1) {
		if loc[0] > 0 && isShareASCIIAlnum(clean[loc[0]-1]) {
			continue
		}
		if s, err := strconv.Atoi(clean[loc[2]:loc[3]]); err == nil && s >= 0 && s <= 100 {
			set[s] = struct{}{}
		}
	}
	cleanedNoSxxEyy := reShareSxxEyy.ReplaceAllString(clean, " ")

	for _, m := range findShareBoundedSubmatches(cleanedNoSxxEyy, reShareDirSeasonSpanS, true, false, true) {
		s1, e1 := strconv.Atoi(m[0])
		s2, e2 := strconv.Atoi(m[1])
		if e1 == nil && e2 == nil {
			addRange(s1, s2)
		}
	}
	for _, m := range findShareBoundedSubmatches(cleanedNoSxxEyy, reShareDirSeasonSpanWord, true, false, true) {
		s1, e1 := strconv.Atoi(m[0])
		s2, e2 := strconv.Atoi(m[1])
		if e1 == nil && e2 == nil {
			addRange(s1, s2)
		}
	}
	for _, loc := range reShareDirSeasonS.FindAllStringSubmatchIndex(cleanedNoSxxEyy, -1) {
		if loc[0] > 0 && isShareASCIIAlnum(cleanedNoSxxEyy[loc[0]-1]) {
			continue
		}
		// Must not be followed immediately by another digit or ASCII letter other than E/e.
		if loc[1] < len(cleanedNoSxxEyy) {
			next := cleanedNoSxxEyy[loc[1]]
			if isShareASCIIDigit(next) || (isShareASCIILetter(next) && next != 'e' && next != 'E') {
				continue
			}
		}
		if s, err := strconv.Atoi(cleanedNoSxxEyy[loc[2]:loc[3]]); err == nil && s >= 0 && s <= 100 {
			set[s] = struct{}{}
		}
	}
	for _, m := range findShareBoundedSubmatches(cleanedNoSxxEyy, reShareDirSeasonWord, true, false, true) {
		if s, err := strconv.Atoi(m[0]); err == nil && s >= 0 && s <= 100 {
			set[s] = struct{}{}
		}
	}
	for _, m := range reShareDirCNSeasonSpan.FindAllStringSubmatch(clean, -1) {
		s1, e1 := strconv.Atoi(m[1])
		s2, e2 := strconv.Atoi(m[2])
		if e1 == nil && e2 == nil {
			addRange(s1, s2)
		}
	}
	for _, m := range reShareDirCNSeasonDigit.FindAllStringSubmatch(clean, -1) {
		if s, err := strconv.Atoi(m[1]); err == nil && s >= 0 && s <= 100 {
			set[s] = struct{}{}
		}
	}
	for _, m := range reShareDirCNSeasonWord.FindAllStringSubmatch(clean, -1) {
		if s := parseChineseNumber(m[1]); s > 0 && s <= 100 {
			set[s] = struct{}{}
		}
	}

	if len(set) == 0 {
		return nil
	}
	out := make([]int, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// parseShareLeafSeasonEpisodes parses season and episode numbers strictly from a leaf file stem.
func parseShareLeafSeasonEpisodes(stem string, dirSeasonHint, targetSeason int) (season int, episodes []int, explicitSeason bool, ok bool) {
	trimmed := strings.TrimSpace(stem)
	if trimmed == "" {
		return 0, nil, false, false
	}

	clean := reShareTMDBTag.ReplaceAllString(trimmed, " ")
	clean = reShareCRC32.ReplaceAllString(clean, " ")

	// 1. Explicit SxxEyy (highest confidence, overrides extra heuristics).
	if ms := findShareBoundedSubmatches(clean, reShareSxxEyy, true, false, true); len(ms) > 0 {
		var eps []int
		firstSeason := -1
		for _, m := range ms {
			s, errS := strconv.Atoi(m[0])
			e1, errE := strconv.Atoi(m[1])
			if errS != nil || errE != nil || s < 0 || e1 <= 0 {
				continue
			}
			if firstSeason < 0 {
				firstSeason = s
			} else if s != firstSeason {
				continue
			}
			e2 := e1
			if m[2] != "" {
				if parsed, err := strconv.Atoi(m[2]); err == nil && parsed >= e1 && parsed-e1 <= shareFilterMaxEpSpan {
					e2 = parsed
				}
			} else if m[3] != "" {
				if parsed, err := strconv.Atoi(m[3]); err == nil && parsed >= e1 && parsed-e1 <= shareFilterMaxEpSpan {
					e2 = parsed
				}
			}
			for ep := e1; ep <= e2; ep++ {
				eps = append(eps, ep)
			}
		}
		if firstSeason >= 0 && len(eps) > 0 {
			return firstSeason, compactSortedInts(eps), true, true
		}
	}

	// Skip non-episode extras/OP/ED/PV when no SxxEyy tag is present.
	if targetSeason > 0 && (reShareExtraToken.MatchString(clean) || reShareExtraCJK.MatchString(clean)) {
		return 0, nil, false, false
	}

	// Resolve effective season from leaf explicit season -> parent folder hint -> targetSeason.
	effSeason := targetSeason
	if dirSeasonHint >= 0 {
		effSeason = dirSeasonHint
	}
	if leafSeasons := parseShareExplicitSeasons(clean); len(leafSeasons) > 0 {
		explicitSeason = true
		if len(leafSeasons) == 1 {
			effSeason = leafSeasons[0]
		} else if slices.Contains(leafSeasons, targetSeason) {
			effSeason = targetSeason
		} else {
			effSeason = leafSeasons[0]
		}
	}

	// 2. Explicit EPxx / Exx (e.g. EP13, Ep.13, E13, E13-E14, EP13-14).
	if ms := findShareBoundedSubmatches(clean, reShareEPorE, true, false, true); len(ms) > 0 {
		var eps []int
		for _, m := range ms {
			rawStart := m[0]
			if rawStart == "" {
				rawStart = m[1]
			}
			e1, err := strconv.Atoi(rawStart)
			if err != nil || e1 <= 0 || e1 > 4000 {
				continue
			}
			e2 := e1
			if m[2] != "" {
				if parsed, err2 := strconv.Atoi(m[2]); err2 == nil && parsed >= e1 && parsed-e1 <= shareFilterMaxEpSpan {
					e2 = parsed
				}
			}
			for ep := e1; ep <= e2; ep++ {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			return effSeason, compactSortedInts(eps), explicitSeason, true
		}
	}

	// 3. Chinese episode tags: 第13集, 第13-14集, 第十三集, or bare 13集 (not 全14集).
	if ms := reShareCJKEpDigit.FindAllStringSubmatch(clean, -1); len(ms) > 0 {
		var eps []int
		for _, m := range ms {
			e1, err := strconv.Atoi(m[1])
			if err != nil || e1 <= 0 || e1 > 4000 {
				continue
			}
			e2 := e1
			if m[2] != "" {
				if parsed, err2 := strconv.Atoi(m[2]); err2 == nil && parsed >= e1 && parsed-e1 <= shareFilterMaxEpSpan {
					e2 = parsed
				}
			}
			for ep := e1; ep <= e2; ep++ {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			return effSeason, compactSortedInts(eps), explicitSeason, true
		}
	}
	if ms := reShareCJKEpWord.FindAllStringSubmatch(clean, -1); len(ms) > 0 {
		var eps []int
		for _, m := range ms {
			if ep := parseChineseNumber(m[1]); ep > 0 && ep <= 2000 {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			return effSeason, compactSortedInts(eps), explicitSeason, true
		}
	}
	withoutPackTotals := reSharePackTotal.ReplaceAllString(clean, " ")
	if ms := findShareBoundedSubmatches(withoutPackTotals, reShareBareCJKEp, false, true, false); len(ms) > 0 {
		var eps []int
		for _, m := range ms {
			if ep, err := strconv.Atoi(m[0]); err == nil && ep > 0 && ep <= 4000 {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			return effSeason, compactSortedInts(eps), explicitSeason, true
		}
	}

	// 4. Pure numeric stem (e.g. "01.mkv", "13.mkv") or anime bracket/dash "[13]" / " - 13 ".
	if m := reSharePureDigits.FindStringSubmatch(trimmed); len(m) == 2 {
		if ep, err := strconv.Atoi(m[1]); err == nil && ep > 0 && ep <= 999 && !isCommonVideoTechNumber(ep) {
			return effSeason, []int{ep}, explicitSeason, true
		}
	}
	noYear := reShareParenYear.ReplaceAllString(clean, " ")
	if m := reShareDashEpisode.FindStringSubmatch(noYear); len(m) == 2 {
		if ep, err := strconv.Atoi(m[1]); err == nil && ep > 0 && ep <= 999 && !isCommonVideoTechNumber(ep) {
			return effSeason, []int{ep}, explicitSeason, true
		}
	}
	for _, m := range reShareBrackEpisode.FindAllStringSubmatch(noYear, -1) {
		if ep, err := strconv.Atoi(m[1]); err == nil && ep > 0 && ep <= 999 && !isCommonVideoTechNumber(ep) {
			return effSeason, []int{ep}, explicitSeason, true
		}
	}

	return 0, nil, false, false
}

func isCommonVideoTechNumber(n int) bool {
	switch n {
	case 264, 265, 480, 576, 720, 1080, 1440, 2160, 4320:
		return true
	default:
		return false
	}
}

func compactSortedInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

var shareChineseDigits = map[rune]int{
	'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
	'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
}

func parseChineseNumber(raw string) int {
	runes := []rune(strings.TrimSpace(raw))
	if len(runes) == 0 {
		return 0
	}
	total := 0
	current := 0
	for _, r := range runes {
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
			d, ok := shareChineseDigits[r]
			if !ok {
				return 0
			}
			current = current*10 + d
		}
	}
	return total + current
}
