package community

// quick_import_verify.go ports the read-only 115 share verification gate used
// by the quick-import worker:
//
//   - overlay/season_preview.py            (VIDEO/ARCHIVE sets, read_inventory, verify_inventory)
//   - overlay/refiner_engine/routers/gaps.py (_explicit_title_seasons, _season_episode_from_text)
//   - overlay/admin_quick_approval.py      (verify_approved_files)
//
// Everything here is pure (no network, no DB) so it is unit-testable and the
// worker stays a thin orchestrator.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// quickVideoExts mirrors season_preview.VIDEO.
var quickVideoExts = map[string]struct{}{
	".mkv": {}, ".mp4": {}, ".avi": {}, ".ts": {}, ".m2ts": {}, ".mov": {},
	".wmv": {}, ".mpg": {}, ".mpeg": {}, ".iso": {}, ".vob": {}, ".strm": {},
}

// quickArchiveExts mirrors season_preview.ARCHIVE.
var quickArchiveExts = map[string]struct{}{
	".zip": {}, ".rar": {}, ".7z": {}, ".tar": {}, ".gz": {},
}

// quickUnsupportedVideoContainers mirrors season_preview.UNSUPPORTED_VIDEO_CONTAINERS.
var quickUnsupportedVideoContainers = map[string]struct{}{
	".iso": {}, ".vob": {}, ".strm": {},
}

var quickAuxiliaryArchiveMarkers = []string{"刮削", "元数据", "metadata", "meta-data", "nfo"}

func pathSuffixLower(p string) string {
	// PurePosixPath(p).suffix equivalent over a forward-slash path.
	idx := strings.LastIndex(p, "/")
	base := p[idx+1:]
	dot := strings.LastIndex(base, ".")
	if dot < 0 {
		return ""
	}
	return strings.ToLower(base[dot:])
}

func pathBaseName(p string) string {
	idx := strings.LastIndex(p, "/")
	return p[idx+1:]
}

func isQuickAuxiliaryArchive(p string) bool {
	suffix := pathSuffixLower(p)
	if _, ok := quickArchiveExts[suffix]; !ok {
		return false
	}
	name := strings.ToLower(pathBaseName(p))
	for _, marker := range quickAuxiliaryArchiveMarkers {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

// quickUnsupportedEntries mirrors season_preview.unsupported_verification_entries.
func quickUnsupportedEntries(paths []string) []string {
	var out []string
	for _, p := range paths {
		suffix := pathSuffixLower(p)
		if _, ok := quickUnsupportedVideoContainers[suffix]; ok {
			out = append(out, p)
		} else if _, isArchive := quickArchiveExts[suffix]; isArchive && !isQuickAuxiliaryArchive(p) {
			out = append(out, p)
		}
	}
	return out
}

func quickVideoPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if _, ok := quickVideoExts[pathSuffixLower(p)]; ok {
			out = append(out, p)
		}
	}
	return out
}

// ---------------- title parsing (gaps.py ports) ----------------

// RE2 has no lookaround, so the legacy Python boundary assertions
// ((?<![a-z0-9]) / (?!\d) / (?<!\d)) are enforced by findBoundedGroups below.
var (
	reExplicitSeasonS    = regexp.MustCompile(`(?i)s0?(\d{1,2})`)
	reExplicitSeasonWord = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})`)
	reSeasonSpanS        = regexp.MustCompile(`(?i)s0?(\d{1,2})\s*(?:-|~|至|到|to)\s*s?0?(\d{1,2})`)
	reSeasonSpanWord     = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})\s*(?:-|~|至|到|to)\s*(?:season[ ._-]*)?0?(\d{1,2})`)
	reCNSeasonDigit      = regexp.MustCompile(`第\s*(\d{1,2})\s*季`)
	reCNSeasonSpan       = regexp.MustCompile(`第\s*(\d{1,2})\s*(?:-|~|至|到)\s*(\d{1,2})\s*季`)
	reCNSeasonWords      = regexp.MustCompile(`([零〇一二两三四五六七八九十]{2,})\s*季`)
	reSeasonEpisode      = regexp.MustCompile(`(?i)s0?(\d{1,2})[ ._-]*e0?(\d{1,4})`)
	reEpisodeOnly        = regexp.MustCompile(`(?i)e0?(\d{1,4})`)
	reCJKEpisode         = regexp.MustCompile(`第\s*0*(\d{1,4})\s*[集期话話]`)
	reBareCJKEpisode     = regexp.MustCompile(`0*(\d{1,4})\s*[集期话話]`)
	reMergedEpisodes     = regexp.MustCompile(`(?i)(?:e|ep)\d+\s*[-~至到]\s*(?:e|ep)?\d+`)
	reMergedCJK          = regexp.MustCompile(`第\s*\d+\s*[-~至到]\s*\d+\s*集`)
	reTMDBIDInPath       = regexp.MustCompile(`(?i)tmdb(?:id)?[-= ](\d+)`)
	reEpisodeTagOnly     = regexp.MustCompile(`(?i)(?:e|ep)(\d+)`)
	reEpisodeTagRange    = regexp.MustCompile(`(?i)(?:e|ep)\d+\s*[-~至到]\s*(?:e|ep)?\d+|第\s*\d+\s*[-~至到]\s*\d+\s*集`)
)

func isQuickASCIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isQuickASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// findBoundedGroups runs re over text and returns capture groups for matches
// whose boundaries satisfy the legacy lookaround assertions:
//   - blockPrevAlnum: the preceding byte must not be [A-Za-z0-9] ((?<![a-z0-9]))
//   - blockPrevDigit: the preceding byte must not be a digit ((?<!\d))
//   - blockFollowDigit: the following byte must not be a digit ((?!\d))
func findBoundedGroups(text string, re *regexp.Regexp, blockPrevAlnum, blockPrevDigit, blockFollowDigit bool) [][]string {
	var out [][]string
	for _, loc := range re.FindAllStringSubmatchIndex(text, -1) {
		if loc[0] <= 0 {
			// match at string start: lookbehind assertions trivially hold
		} else if (blockPrevAlnum && isQuickASCIAlnum(text[loc[0]-1])) ||
			(blockPrevDigit && isQuickASCIIDigit(text[loc[0]-1])) {
			continue
		}
		if blockFollowDigit && loc[1] < len(text) && isQuickASCIIDigit(text[loc[1]]) {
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

// normalizeQuickTitle mirrors gaps._normalise_title.
func normalizeQuickTitle(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(text)), " ")
}

func quickSafeInt(s string, fallback int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return v
	}
	return fallback
}

var quickCNDigits = map[rune]int{
	'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
	'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
}

// quickCNNumToInt mirrors gaps._chinese_num_to_int (single chars plus 十二/二十 forms).
func quickCNNumToInt(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	runes := []rune(text)
	if len(runes) == 1 {
		if runes[0] == '十' {
			return 10
		}
		return quickCNDigits[runes[0]]
	}
	if idx := strings.IndexRune(text, '十'); idx >= 0 {
		left := text[:idx]
		right := text[idx+1:]
		tens := 1
		if left != "" {
			tens = quickCNDigits[[]rune(left)[0]]
			if tens == 0 {
				return 0
			}
		}
		ones := 0
		if right != "" {
			ones = quickCNDigits[[]rune(right)[0]]
		}
		return tens*10 + ones
	}
	return 0
}

func quickSeasonSpan(left, right int) []int {
	if left <= 0 || right <= 0 {
		return nil
	}
	if left > right {
		left, right = right, left
	}
	out := make([]int, 0, right-left+1)
	for i := left; i <= right; i++ {
		out = append(out, i)
	}
	return out
}

// ExplicitTitleSeasons mirrors gaps._explicit_title_seasons: seasons
// explicitly declared in a resource title/filename (S01, Season 01, 第1季,
// ranges, and 一二季 style Chinese sequences).
func ExplicitTitleSeasons(title string) []int {
	text := normalizeQuickTitle(title)
	set := map[int]struct{}{}
	add := func(values []int) {
		for _, v := range values {
			if v > 0 && v <= 100 {
				set[v] = struct{}{}
			}
		}
	}
	for _, m := range findBoundedGroups(text, reExplicitSeasonS, true, false, true) {
		add([]int{quickSafeInt(m[0], 0)})
	}
	for _, m := range findBoundedGroups(text, reExplicitSeasonWord, true, false, true) {
		add([]int{quickSafeInt(m[0], 0)})
	}
	for _, m := range reCNSeasonDigit.FindAllStringSubmatch(text, -1) {
		add([]int{quickSafeInt(m[1], 0)})
	}
	for _, m := range findBoundedGroups(text, reSeasonSpanS, true, false, true) {
		add(quickSeasonSpan(quickSafeInt(m[0], -1), quickSafeInt(m[1], -1)))
	}
	for _, m := range findBoundedGroups(text, reSeasonSpanWord, true, false, true) {
		add(quickSeasonSpan(quickSafeInt(m[0], -1), quickSafeInt(m[1], -1)))
	}
	for _, m := range reCNSeasonSpan.FindAllStringSubmatch(text, -1) {
		start, end := quickSafeInt(m[1], 0), quickSafeInt(m[2], 0)
		if start > 0 && end > 0 {
			if start > end {
				start, end = end, start
			}
			span := make([]int, 0, end-start+1)
			for i := start; i <= end; i++ {
				span = append(span, i)
			}
			add(span)
		}
	}
	// 连续中文季号（如「一二季全」）按每个数字字面展开；含「十」的复杂序列跳过。
	for _, m := range reCNSeasonWords.FindAllString(text, -1) {
		runes := []rune(strings.TrimSpace(m))
		var seasons []int
		valid := true
		for _, ch := range runes {
			if ch == '季' || ch == '全' {
				continue
			}
			if ch == '十' {
				valid = false
				break
			}
			v := quickCNDigits[ch]
			if v <= 0 {
				valid = false
				break
			}
			seasons = append(seasons, v)
		}
		if valid && len(seasons) > 0 {
			add(seasons)
		}
	}
	out := make([]int, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sortInts(out)
	return out
}

// SeasonEpisodeFromText mirrors gaps._season_episode_from_text.
func SeasonEpisodeFromText(text string, fallbackSeason int) (int, int) {
	if ms := findBoundedGroups(text, reSeasonEpisode, true, false, true); len(ms) > 0 {
		return quickSafeInt(ms[0][0], -1), quickSafeInt(ms[0][1], -1)
	}
	if fallbackSeason >= 0 {
		if ms := findBoundedGroups(text, reEpisodeOnly, true, false, true); len(ms) > 0 {
			return fallbackSeason, quickSafeInt(ms[0][0], -1)
		}
		if m := reCJKEpisode.FindStringSubmatch(text); len(m) == 2 {
			return fallbackSeason, quickSafeInt(m[1], -1)
		}
		if ms := findBoundedGroups(text, reBareCJKEpisode, false, true, false); len(ms) > 0 {
			return fallbackSeason, quickSafeInt(ms[0][0], -1)
		}
	}
	return fallbackSeason, -1
}

// ---------------- share inventory walk (season_preview.read_inventory port) ----------------

// QuickSharePage is one decoded share snapshot page (worker-facing shape).
type QuickSharePage struct {
	Items  []QuickShareItem
	Count  int
	Offset int
}

// QuickShareItem is one file/folder inside a 115 share.
type QuickShareItem struct {
	Name   string
	FileID string
	CID    string
	IsDir  bool
	Size   int64
}

// QuickShareReader lists a 115 share page by page (implemented by the worker
// adapter over cloud115.GetShareSnap).
type QuickShareReader interface {
	SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (QuickSharePage, error)
}

const (
	quickSharePageLimit = 100
	quickShareMaxCount  = 5000
	quickShareMaxFiles  = 10000
	quickShareMaxDepth  = 12
)

// QuickShareRetryDelays is the legacy SHARE_SNAPSHOT_RETRY_DELAYS backoff for
// transient share-snapshot failures (0.5s..15s). Tests shorten it via the
// retryDelays parameter of ReadQuickShareInventory.
var QuickShareRetryDelays = []time.Duration{
	500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second,
	6 * time.Second, 10 * time.Second, 15 * time.Second,
}

var quickDefinitiveShareErrors = []string{
	"密码错误", "提取码错误", "访问码错误", "分享失效", "分享不存在",
	"请输入访问码", "需要访问码", "已取消", "违规", "封禁",
	"invalid password", "not found",
}

func quickShareErrorIsDefinitive(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range quickDefinitiveShareErrors {
		if strings.Contains(msg, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}

// ReadQuickShareInventory walks a 115 share recursively and returns every file
// path (legacy season_preview.read_inventory), with the same guards: depth
// limit, cycle detection, count limits, and definitive-error short circuit.
// retryDelays controls the backoff between transient snapshot failures (legacy
// _read_share_snapshot); pass nil to disable retrying.
func ReadQuickShareInventory(ctx context.Context, reader QuickShareReader, shareCode, receiveCode string, retryDelays []time.Duration) ([]string, error) {
	paths := make([]string, 0, 64)
	visited := map[string]struct{}{}
	fileCount := 0

	readPage := func(cid string, offset int) (QuickSharePage, error) {
		var lastErr error
		maxAttempts := len(retryDelays) + 1
		for attempt := 0; attempt < maxAttempts; attempt++ {
			page, err := reader.SharePage(ctx, shareCode, receiveCode, cid, offset, quickSharePageLimit)
			if err == nil {
				return page, nil
			}
			lastErr = err
			if quickShareErrorIsDefinitive(err) {
				break
			}
			if attempt < len(retryDelays) {
				select {
				case <-ctx.Done():
					return QuickSharePage{}, ctx.Err()
				case <-time.After(retryDelays[attempt]):
				}
			}
		}
		return QuickSharePage{}, fmt.Errorf("文件预览读取失败: %w", lastErr)
	}

	var walk func(cid, prefix string, depth int) error
	walk = func(cid, prefix string, depth int) error {
		if depth > quickShareMaxDepth {
			return fmt.Errorf("目录过深或目录循环")
		}
		if _, seen := visited[cid]; seen {
			return fmt.Errorf("目录过深或目录循环")
		}
		visited[cid] = struct{}{}
		offset := 0
		for {
			page, err := readPage(cid, offset)
			if err != nil {
				return err
			}
			if page.Count > quickShareMaxCount || (len(page.Items) == 0 && offset < page.Count) {
				return fmt.Errorf("文件列表不完整或超出上限")
			}
			for _, item := range page.Items {
				name := strings.TrimSpace(item.Name)
				if name == "" || strings.Contains(name, "/") || name == "." || name == ".." {
					return fmt.Errorf("文件名无法核验")
				}
				path := prefix + "/" + name
				if item.IsDir {
					child := strings.TrimSpace(item.CID)
					if child == "" {
						return fmt.Errorf("目录标识缺失")
					}
					if err := walk(child, path, depth+1); err != nil {
						return err
					}
				} else {
					paths = append(paths, path)
					fileCount++
					if fileCount > quickShareMaxFiles {
						return fmt.Errorf("文件数量超出上限")
					}
				}
			}
			offset += len(page.Items)
			if offset >= page.Count {
				break
			}
			if len(page.Items) == 0 {
				break
			}
		}
		return nil
	}

	if err := walk("0", "", 0); err != nil {
		return nil, err
	}
	return paths, nil
}

// ---------------- verification (admin_quick_approval.verify_approved_files port) ----------------

// QuickFileVerifier checks a share inventory against a submission. It is a
// function type so tests can inject expectations without network access.
type QuickFileVerifier func(paths []string, sub QuickSubmission) (string, error)

// foreignQuickTMDBIDs extracts TMDB ids declared in file paths that differ
// from the ticket's own id.
func foreignQuickTMDBIDs(paths []string, tmdbID int64) []int {
	set := map[int]struct{}{}
	for _, p := range paths {
		for _, m := range reTMDBIDInPath.FindAllStringSubmatch(p, -1) {
			v := quickSafeInt(m[1], 0)
			if v > 0 && int64(v) != tmdbID {
				set[v] = struct{}{}
			}
		}
	}
	out := make([]int, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sortInts(out)
	return out
}

// VerifyApprovedQuickFiles is the Go port of admin_quick_approval.verify_approved_files
// (admin approval path): movie single-file, season coverage, episode-scope
// single-file checks, and foreign TMDB id detection. Returns the human-readable
// verification reason.
//
// Deviation from legacy: the "分季续作" (sequel listed as its own TMDB show)
// auto-mapping is NOT ported — foreign TMDB ids fail closed to manual review
// with an explicit message instead of transferring into another show's folder.
func VerifyApprovedQuickFiles(paths []string, sub QuickSubmission) (string, error) {
	videos := quickVideoPaths(paths)
	if len(videos) == 0 || len(quickUnsupportedEntries(paths)) > 0 {
		return "", fmt.Errorf("分享没有可核验的视频或包含无法确认的压缩包、光盘、链接文件")
	}
	foreign := foreignQuickTMDBIDs(videos, sub.TMDBID)
	if len(foreign) > 0 {
		return "", fmt.Errorf("文件影视编号与工单不一致（检测到 tmdb %d），请人工核验", foreign[0])
	}

	switch sub.Scope {
	case "movie":
		if len(videos) != 1 || len(ExplicitTitleSeasons(videos[0])) > 0 {
			return "", fmt.Errorf("电影分享包含多部影片或剧集，请核验范围")
		}
		return "管理员审核通过，电影文件核验通过", nil
	case "episode":
		if len(sub.Seasons) != 1 || len(sub.Episodes) != 1 {
			return "", fmt.Errorf("单集申请范围无效")
		}
		season, episode := sub.Seasons[0], sub.Episodes[0]
		if len(videos) != 1 {
			return "", fmt.Errorf("单集分享含其他视频或合并集，请核验范围")
		}
		name := pathBaseName(videos[0])
		tagSet := map[string]struct{}{}
		for _, m := range reEpisodeTagOnly.FindAllStringSubmatch(strings.ToLower(name), -1) {
			tagSet[m[1]] = struct{}{}
		}
		if len(tagSet) > 1 || reEpisodeTagRange.MatchString(name) {
			return "", fmt.Errorf("单集分享含其他视频或合并集，请核验范围")
		}
		fs, fe := SeasonEpisodeFromText(name, season)
		if fs != season || fe != episode {
			return "", fmt.Errorf("分享文件与所选单集不一致")
		}
		return fmt.Sprintf("管理员审核通过，单集 S%02dE%02d 文件核验通过", season, episode), nil
	default: // season
		seasonSet := map[int]struct{}{}
		for _, s := range sub.Seasons {
			seasonSet[s] = struct{}{}
		}
		covered := map[int]struct{}{}
		for _, p := range videos {
			parsed := ExplicitTitleSeasons(p)
			if len(parsed) == 0 {
				return "", fmt.Errorf("分享包含其他季或季号无法确认")
			}
			for _, s := range parsed {
				covered[s] = struct{}{}
			}
		}
		// Season scope tolerates extra seasons in the share (legacy
		// allow_extra_seasons): they are transferred but only the selected
		// seasons stay registered. Episode scope rejects foreign seasons.
		if sub.Scope != "season" {
			for s := range covered {
				if _, ok := seasonSet[s]; !ok {
					return "", fmt.Errorf("分享包含其他季或季号无法确认")
				}
			}
		}
		var missing []int
		for s := range seasonSet {
			if _, ok := covered[s]; !ok {
				missing = append(missing, s)
			}
		}
		if len(missing) > 0 {
			sortInts(missing)
			labels := make([]string, 0, len(missing))
			for _, s := range missing {
				labels = append(labels, fmt.Sprintf("S%02d", s))
			}
			return "", fmt.Errorf("分享没有覆盖所选季：%s", strings.Join(labels, "、"))
		}
		var extras []string
		for s := range covered {
			if _, ok := seasonSet[s]; !ok {
				extras = append(extras, fmt.Sprintf("S%02d", s))
			}
		}
		if len(extras) > 0 {
			sortStrings(extras)
			return fmt.Sprintf("管理员审核通过，所选季文件核验通过；分享同时含 %s，整包转存后仅登记所选季", strings.Join(extras, "、")), nil
		}
		return "管理员审核通过，所选季的文件范围已核验（不再执行自动画质门槛）", nil
	}
}

func sortStrings(xs []string) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}

// VerifyQuickInventoryCompleteness is the season_preview.verify_inventory port
// used by the automatic (auto-job) path: every video must declare exactly the
// target season, merged-episode files stay manual, and the episode set must
// cover 1..expected exactly.
func VerifyQuickInventoryCompleteness(paths []string, season, expected int) (bool, string) {
	if expected <= 0 || expected > 1000 {
		return false, "目标季总集数未知，不能自动确认整季"
	}
	episodes := map[int]struct{}{}
	for _, p := range paths {
		suffix := pathSuffixLower(p)
		if _, ok := quickArchiveExts[suffix]; ok {
			if isQuickAuxiliaryArchive(p) {
				continue
			}
			return false, "包含无法核验集数的压缩包"
		}
		if _, ok := quickVideoExts[suffix]; !ok {
			continue
		}
		seasons := ExplicitTitleSeasons(p)
		if len(seasons) != 1 || seasons[0] != season {
			return false, "视频包含其他季或季号无法确认"
		}
		if _, unsupported := quickUnsupportedVideoContainers[suffix]; unsupported {
			return false, "视频封装或链接不能逐集确认"
		}
		if reMergedEpisodes.MatchString(p) || reMergedCJK.MatchString(p) {
			return false, "合并集文件需要人工核验"
		}
		fileSeason, episode := SeasonEpisodeFromText(pathBaseName(p), season)
		if fileSeason != season || episode <= 0 {
			return false, "视频集号无法确认"
		}
		episodes[episode] = struct{}{}
	}
	if len(episodes) != expected {
		return false, fmt.Sprintf("文件集号未完整覆盖目标季 1–%d 集", expected)
	}
	for i := 1; i <= expected; i++ {
		if _, ok := episodes[i]; !ok {
			return false, fmt.Sprintf("文件集号未完整覆盖目标季 1–%d 集", expected)
		}
	}
	return true, fmt.Sprintf("文件预览已验证 S%02d 完整 %d 集，且仅含该季", season, expected)
}

// ---------------- transfer visibility (transfer_verify.verify_hdhive_transfer_visible, simplified) ----------------

func quickMatchText(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r >= 0x4e00 && r <= 0x9fff {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func quickBaseMediaName(value string) string {
	text := reBraces.ReplaceAllString(value, " ")
	text = reParenYear.ReplaceAllString(text, " ")
	return strings.Trim(strings.Join(strings.Fields(text), " "), " .-_—")
}

var (
	reBraces    = regexp.MustCompile(`\{[^{}]*\}`)
	reParenYear = regexp.MustCompile(`[\(（]\s*(?:19|20)\d{2}\s*[\)）]`)
)

// quickNamesMatch mirrors transfer_verify._names_match: alphanumeric/CJK
// normalized containment with a 4-rune minimum.
func quickNamesMatch(targets, candidates []string) bool {
	for _, t := range targets {
		tm := quickMatchText(t)
		if tm == "" {
			continue
		}
		for _, c := range candidates {
			cm := quickMatchText(c)
			if len([]rune(cm)) >= 4 && (strings.Contains(tm, cm) || strings.Contains(cm, tm)) {
				return true
			}
		}
	}
	return false
}

// QuickTransferVisible confirms a transferred title appears in the destination
// folder listing (simplified port of transfer_verify._names_match: the legacy
// account-search fallback and timestamp heuristics are not ported). Titles and
// candidate names are normalized before containment matching.
func QuickTransferVisible(titles, candidateNames []string) bool {
	targets := make([]string, 0, len(titles)*2)
	for _, t := range titles {
		t = strings.TrimSpace(t)
		if t == "" || strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
			continue
		}
		targets = append(targets, t)
		if base := quickBaseMediaName(t); base != "" && base != t {
			targets = append(targets, base)
		}
	}
	candidates := make([]string, 0, len(candidateNames)*2)
	for _, c := range candidateNames {
		c = strings.TrimSpace(c)
		if c == "" || strings.HasPrefix(c, "http://") || strings.HasPrefix(c, "https://") {
			continue
		}
		candidates = append(candidates, c)
		if base := quickBaseMediaName(c); base != "" && base != c {
			candidates = append(candidates, base)
		}
	}
	return quickNamesMatch(targets, candidates)
}
