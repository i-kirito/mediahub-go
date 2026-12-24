package community

import (
	"context"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/resources"
)

// AutoStatusItem is one requested item sent by requests_admin.html to
// POST /api/manage/requests/auto-status. It mirrors the legacy
// _normalise_items() output: media_type must be movie|tv, tmdb_id > 0, and
// season is only meaningful for tv.
type AutoStatusItem struct {
	Key       string `json:"-"`
	TMDBID    int64  `json:"tmdb_id"`
	Season    int    `json:"season"`
	MediaType string `json:"media_type"`
	Title     string `json:"title"`
	Episodes  []int  `json:"episodes"`
}

// AutoStatusState is the per-item {mp, hdhive, checked_at} payload consumed by
// the "自动接单状态" card in requests_admin.html.
type AutoStatusState struct {
	MP              map[string]any    `json:"mp"`
	HDHive          map[string]any    `json:"hdhive"`
	Resources       *resources.Result `json:"resources,omitempty"`
	MatchedProvider string            `json:"matched_provider,omitempty"`
	Aiying          []map[string]any  `json:"aiying,omitempty"`
	CheckedAt       int64             `json:"checked_at"`
}

// AutoStatusProvider supplies MoviePilot / HDHive availability state for the
// admin request cards. When no provider is wired (or an upstream call fails)
// the handler degrades to the legacy placeholder statuses ("MP 未找到订阅" /
// "影巢检查失败") instead of returning a shape error.
type AutoStatusProvider interface {
	MoviePilotStatuses(ctx context.Context) (map[string]map[string]any, error)
	HDHiveResults(ctx context.Context, item AutoStatusItem) ([]map[string]any, error)
}

// AutoCapabilityProvider is an optional extension to AutoStatusProvider that
// reports whether each auto-order backend is ready. The admin auto-order modal
// renders these flags ("已就绪" / "未授权") instead of guessing from config.
type AutoCapabilityProvider interface {
	AutoCapabilities(ctx context.Context) map[string]bool
}

// normalizeAutoStatusItems mirrors legacy _normalise_items(): dedupe by
// "media_type:tmdb_id:season", cap at 30 items, and drop invalid entries.
func normalizeAutoStatusItems(raw []AutoStatusItem) []AutoStatusItem {
	const maxItems = 30
	out := make([]AutoStatusItem, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if len(out) >= maxItems {
			break
		}
		mediaType := strings.ToLower(strings.TrimSpace(item.MediaType))
		if mediaType != "movie" && mediaType != "tv" {
			continue
		}
		if item.TMDBID <= 0 {
			continue
		}
		season := item.Season
		if mediaType == "movie" || season < 0 {
			season = 0
		}
		key := mediaType + ":" + strconv.FormatInt(item.TMDBID, 10) + ":" + strconv.Itoa(season)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		item.MediaType = mediaType
		item.Season = season
		item.Key = key
		out = append(out, item)
	}
	return out
}

var (
	seasonRangeRe   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s0?(\d{1,2})\s*(?:-|~|至|到|to)\s*s?0?(\d{1,2})(?:[^0-9]|$)`)
	seasonCnRangeRe = regexp.MustCompile(`(?:第\s*)?(\d{1,2})\s*(?:-|~|至|到)\s*(\d{1,2})\s*季`)
	seasonSingleRe  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s0?(\d{1,2})(?:[^0-9]|$)`)
	seasonWordRe    = regexp.MustCompile(`(?i)(?:season|第)\s*0?(\d{1,2})\s*季?`)
	seasonCJKSingle = regexp.MustCompile(`第\s*([零〇一二两三四五六七八九]{1,3})\s*季`)
	seasonCJKRange  = regexp.MustCompile(`第\s*([零〇一二两三四五六七八九]{1,3})\s*(?:-|~|至|到)\s*([零〇一二两三四五六七八九]{1,3})\s*季`)
	seasonCJKRun    = regexp.MustCompile(`([零〇一二两三四五六七八九]{2,})\s*季`)
	seasonAllCJK    = regexp.MustCompile(`(?:全|共|总共)?\s*(\d{1,2}|[零〇一二两三四五六七八九]{1,3})\s*季\s*(?:全|完整|全集|合集|完结|完)`)
	seasonAllNum    = regexp.MustCompile(`(?:全|共|总共)\s*(\d{1,2}|[零〇一二两三四五六七八九]{1,3})\s*季`)
	epRangeRe       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s0?(\d{1,2})[ ._-]*e0*(\d{1,4})(?:\s*(?:-|~|至|到)\s*(?:s0?\d{1,2}[ ._-]*)?e?0*(\d{1,4}))?(?:[^0-9]|$)`)
	epTotalRe       = regexp.MustCompile(`(?:全|共|总共)\s*0*(\d{1,4})\s*[集期话話]`)
	epFromOneRe     = regexp.MustCompile(`0*1\s*(?:-|~|至|到)\s*0*(\d{1,4})\s*[集期话話]`)
)

var chineseNumbers = map[rune]int{
	'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3,
	'四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
}

func chineseNumber(text string) int {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsRune(text, '十') {
		return 0
	}
	out := make([]rune, 0, len(text))
	for _, ch := range text {
		v, ok := chineseNumbers[ch]
		if !ok {
			return 0
		}
		out = append(out, rune('0'+v))
	}
	n, _ := strconv.Atoi(string(out))
	return n
}

// coverageText mirrors legacy _coverage_text(): concatenated title/name/remark/
// description/subtitle/resource_name/resource_title/share_name, lowercased.
func coverageText(item map[string]any) string {
	parts := make([]string, 0, 8)
	for _, key := range []string{"title", "name", "remark", "description", "subtitle", "resource_name", "resource_title", "share_name"} {
		switch v := item[key].(type) {
		case []any:
			for _, p := range v {
				if s := anyToString(p); s != "" {
					parts = append(parts, s)
				}
			}
		case []string:
			for _, p := range v {
				if p != "" {
					parts = append(parts, p)
				}
			}
		default:
			if s := anyToString(v); s != "" {
				parts = append(parts, s)
			}
		}
	}
	return strings.ToLower(strings.Join(parts, " "))
}

// coverageSeasons mirrors legacy _coverage_seasons(): returns (known, seasons).
func coverageSeasons(item map[string]any) (bool, map[int]struct{}) {
	text := coverageText(item)
	seasons := make(map[int]struct{})
	add := func(v int) {
		if v > 0 && v <= 99 {
			seasons[v] = struct{}{}
		}
	}
	addRange := func(a, b int) {
		if a > b {
			a, b = b, a
		}
		for s := a; s <= b && s <= 99; s++ {
			add(s)
		}
	}

	for _, m := range seasonRangeRe.FindAllStringSubmatch(text, -1) {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a > 0 && b > 0 {
			addRange(a, b)
		}
	}
	for _, m := range seasonCnRangeRe.FindAllStringSubmatch(text, -1) {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a > 0 && b > 0 {
			addRange(a, b)
		}
	}
	for _, m := range seasonCJKRange.FindAllStringSubmatch(text, -1) {
		a, b := chineseNumber(m[1]), chineseNumber(m[2])
		if a > 0 && b > 0 {
			addRange(a, b)
		}
	}
	for _, m := range seasonSingleRe.FindAllStringSubmatch(text, -1) {
		a, _ := strconv.Atoi(m[1])
		add(a)
	}
	for _, m := range seasonWordRe.FindAllStringSubmatch(text, -1) {
		a, _ := strconv.Atoi(m[1])
		add(a)
	}
	for _, m := range seasonCJKSingle.FindAllStringSubmatch(text, -1) {
		add(chineseNumber(m[1]))
	}
	for _, m := range seasonCJKRun.FindAllStringSubmatch(text, -1) {
		for _, ch := range m[1] {
			if v, ok := chineseNumbers[ch]; ok && v > 0 {
				add(v)
			}
		}
	}
	for _, m := range seasonAllCJK.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[1])
		if n == 0 {
			n = chineseNumber(m[1])
		}
		for s := 1; s <= n && s <= 99; s++ {
			add(s)
		}
	}
	for _, m := range seasonAllNum.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[1])
		if n == 0 {
			n = chineseNumber(m[1])
		}
		for s := 1; s <= n && s <= 99; s++ {
			add(s)
		}
	}
	if len(seasons) == 0 {
		return false, seasons
	}
	return true, seasons
}

// coverageEpisodes mirrors legacy _coverage_episodes().
func coverageEpisodes(item map[string]any, season int) map[int]struct{} {
	text := coverageText(item)
	episodes := make(map[int]struct{})
	add := func(v int) {
		if v > 0 && v <= 500 {
			episodes[v] = struct{}{}
		}
	}
	for _, m := range epRangeRe.FindAllStringSubmatch(text, -1) {
		itemSeason, _ := strconv.Atoi(m[1])
		if itemSeason != season {
			continue
		}
		start, _ := strconv.Atoi(m[2])
		end := start
		if m[3] != "" {
			end, _ = strconv.Atoi(m[3])
		}
		if start > end {
			start, end = end, start
		}
		if start > 0 {
			limit := end
			if end-start > 500 {
				limit = start + 500
			}
			for e := start; e <= limit; e++ {
				add(e)
			}
		}
	}
	for _, m := range epTotalRe.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[1])
		for e := 1; e <= n && e <= 500; e++ {
			add(e)
		}
	}
	for _, m := range epFromOneRe.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[1])
		for e := 1; e <= n && e <= 500; e++ {
			add(e)
		}
	}
	return episodes
}

// moviePilotStatus mirrors legacy _moviepilot_status().
func moviePilotStatus(sub map[string]any, serverName ...string) map[string]any {
	srv := "Emby"
	if len(serverName) > 0 && strings.TrimSpace(serverName[0]) != "" {
		srv = strings.TrimSpace(serverName[0])
	}
	if sub == nil {
		return map[string]any{
			"status": "missing",
			"label":  "MP 未找到订阅",
			"detail": "自动任务仍在重试",
		}
	}
	state := strings.ToUpper(strings.TrimSpace(anyToString(sub["state"])))
	total := maxIntCompat(anyToInt(sub["total_episode"], 0), 0)
	completed := maxIntCompat(anyToInt(sub["completed_episode"], 0), 0)
	lack := maxIntCompat(anyToInt(sub["lack_episode"], 0), 0)
	progress := ""
	if total > 0 {
		progress = strconv.Itoa(completed) + "/" + strconv.Itoa(total)
		if lack > 0 {
			progress += "，缺 " + strconv.Itoa(lack) + " 集"
		}
	}
	if total > 0 && completed >= total && lack == 0 {
		return map[string]any{
			"status":    "completed",
			"label":     "MP 已完成",
			"detail":    "等待 " + srv + " 入库",
			"completed": completed,
			"total":     total,
			"lack":      lack,
		}
	}
	status := "unknown"
	label := "MP 状态未知"
	switch state {
	case "R":
		status, label = "running", "MP 订阅中"
	case "P":
		status, label = "paused", "MP 已暂停"
	case "S":
		status, label = "stopped", "MP 已停止"
	}
	detail := progress
	if detail == "" {
		detail = "等待 MoviePilot 搜索下载"
	}
	return map[string]any{
		"status":    status,
		"label":     label,
		"detail":    detail,
		"completed": completed,
		"total":     total,
		"lack":      lack,
	}
}

func moviePilotStatusError() map[string]any {
	return map[string]any{
		"status": "error",
		"label":  "MP 状态读取失败",
		"detail": "稍后自动重试",
	}
}

// hdhiveCoverage mirrors legacy _hdhive_coverage().
func hdhiveCoverage(item map[string]any, season int) string {
	if season <= 0 {
		return "match"
	}
	known, seasons := coverageSeasons(item)
	if !known {
		return "unmarked"
	}
	if _, ok := seasons[season]; !ok {
		return "mismatch"
	}
	return "match"
}

// hdhiveStatus mirrors legacy _hdhive_status().
func hdhiveStatus(results []map[string]any, season int, episodes []int) map[string]any {
	rows := results
	if len(rows) == 0 {
		detail := "按目标 TMDB 精确查询"
		if season > 0 {
			detail = "按目标 TMDB 精确查询 S" + pad2(season)
		}
		return map[string]any{
			"status":         "empty",
			"label":          "影巢暂无资源",
			"detail":         detail,
			"count":          0,
			"valid_count":    0,
			"matched_count":  0,
			"mismatch_count": 0,
			"unmarked_count": 0,
		}
	}
	validRows := make([]map[string]any, 0, len(rows))
	for _, item := range rows {
		if vs := strings.ToLower(strings.TrimSpace(anyToString(item["validate_status"]))); vs == "valid" || vs == "有效" {
			validRows = append(validRows, item)
		}
	}
	validCount := len(validRows)
	if season > 0 {
		targetEpisodes := make(map[int]struct{}, len(episodes))
		for _, ep := range episodes {
			targetEpisodes[ep] = struct{}{}
		}
		matchedCount := 0
		mismatchCount := 0
		unmarkedCount := 0
		for _, item := range validRows {
			switch hdhiveResourceCoverage(item, season, targetEpisodes) {
			case "unmarked":
				unmarkedCount++
				continue
			case "mismatch":
				mismatchCount++
				continue
			}
			matchedCount++
		}
		if matchedCount > 0 {
			return map[string]any{
				"status":         "available",
				"label":          "影巢有 " + strconv.Itoa(matchedCount) + " 条 S" + pad2(season) + " 资源",
				"detail":         "共 " + strconv.Itoa(len(rows)) + " 条，" + strconv.Itoa(validCount) + " 条有效",
				"count":          len(rows),
				"valid_count":    validCount,
				"matched_count":  matchedCount,
				"mismatch_count": mismatchCount,
				"unmarked_count": unmarkedCount,
			}
		}
		if validCount == 0 {
			return map[string]any{
				"status":         "invalid",
				"label":          "影巢 " + strconv.Itoa(len(rows)) + " 条资源不可用",
				"detail":         "链接均未通过校验",
				"count":          len(rows),
				"valid_count":    0,
				"matched_count":  0,
				"mismatch_count": mismatchCount,
				"unmarked_count": unmarkedCount,
			}
		}
		if mismatchCount > 0 {
			details := []string{strconv.Itoa(mismatchCount) + " 条季数不符"}
			if unmarkedCount > 0 {
				details = append(details, strconv.Itoa(unmarkedCount)+" 条未标季")
			}
			return map[string]any{
				"status":         "season_mismatch",
				"label":          "影巢未发现 S" + pad2(season) + " 资源",
				"detail":         strconv.Itoa(len(rows)) + " 条中 " + strings.Join(details, "，"),
				"count":          len(rows),
				"valid_count":    validCount,
				"matched_count":  0,
				"mismatch_count": mismatchCount,
				"unmarked_count": unmarkedCount,
			}
		}
		return map[string]any{
			"status":         "unverified",
			"label":          "影巢 " + strconv.Itoa(len(rows)) + " 条未标 S" + pad2(season),
			"detail":         "需核对文件清单后再转存",
			"count":          len(rows),
			"valid_count":    validCount,
			"matched_count":  0,
			"mismatch_count": mismatchCount,
			"unmarked_count": unmarkedCount,
		}
	}
	detail := "等待人工确认资源状态"
	if validCount > 0 {
		detail = "其中 " + strconv.Itoa(validCount) + " 条有效"
	}
	status := "unverified"
	if validCount > 0 {
		status = "available"
	}
	return map[string]any{
		"status":         status,
		"label":          "影巢有 " + strconv.Itoa(len(rows)) + " 条资源",
		"detail":         detail,
		"count":          len(rows),
		"valid_count":    validCount,
		"matched_count":  validCount,
		"mismatch_count": 0,
		"unmarked_count": 0,
	}
}

func hdhiveStatusError() map[string]any {
	return map[string]any{
		"status":         "error",
		"label":          "影巢检查失败",
		"detail":         "稍后自动重试",
		"count":          0,
		"valid_count":    0,
		"matched_count":  0,
		"mismatch_count": 0,
		"unmarked_count": 0,
	}
}

func intersects(a, b map[int]struct{}) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for k := range a {
		if _, ok := b[k]; ok {
			return true
		}
	}
	return false
}

func pad2(v int) string {
	if v < 10 {
		return "0" + strconv.Itoa(v)
	}
	return strconv.Itoa(v)
}

func maxIntCompat(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func hdhiveResourceCoverage(item map[string]any, season int, episodes map[int]struct{}) string {
	coverage := hdhiveCoverage(item, season)
	if coverage != "match" || len(episodes) == 0 {
		return coverage
	}
	explicit := coverageEpisodes(item, season)
	if len(explicit) > 0 && !intersects(episodes, explicit) {
		return "mismatch"
	}
	return coverage
}

func HDHiveResourceMatches(q resources.Query, item map[string]any) bool {
	if q.Automatic {
		if !hdhive115Resource(item) {
			return false
		}
	} else {
		if !hdhiveSupportedPanResource(item) {
			return false
		}
	}
	if q.Season <= 0 {
		return true
	}
	episodes := make(map[int]struct{}, len(q.Episodes))
	for _, ep := range q.Episodes {
		episodes[ep] = struct{}{}
	}
	return hdhiveResourceCoverage(item, q.Season, episodes) == "match"
}

// HDHiveGapCoverage requires a single identifiable season and explicit episode or pack evidence.
func HDHiveGapCoverage(q resources.Query, item map[string]any) ([]int, bool) {
	known, seasons := coverageSeasons(item)
	if _, match := seasons[q.Season]; !known || !match || len(seasons) != 1 || q.Season <= 0 {
		return nil, false
	}
	if !hdhive115Resource(item) {
		return nil, false
	}
	episodes := coverageEpisodes(item, q.Season)
	out := make([]int, 0, len(episodes))
	for ep := range episodes {
		out = append(out, ep)
	}
	if len(out) > 0 {
		sort.Ints(out)
		return out, true
	}
	text := coverageText(item)
	return nil, strings.Contains(text, "全集") || strings.Contains(text, "整季") ||
		strings.Contains(text, "全季") || strings.Contains(text, "完结") || strings.Contains(text, "complete")
}

func normalizeHDHivePan(item map[string]any) string {
	if len(item) == 0 {
		return ""
	}
	for _, key := range []string{"website", "pan_type", "drive_type", "cloud_type", "pan"} {
		raw, ok := item[key]
		if !ok || raw == nil {
			continue
		}
		pan := ""
		if nested, isMap := raw.(map[string]any); isMap {
			for _, nk := range []string{"slug", "code", "name", "type", "id", "key"} {
				if v := strings.TrimSpace(anyToString(nested[nk])); v != "" {
					pan = v
					break
				}
			}
		} else {
			pan = strings.TrimSpace(anyToString(raw))
		}
		if pan == "" {
			continue
		}
		switch strings.ToLower(pan) {
		case "115", "115网盘", "115pan", "cloud115", "115.com", "115cdn.com", "anxia.com":
			return "115"
		case "quark", "夸克", "夸克网盘", "quarkpan", "pan.quark.cn", "quark.cn":
			return "quark"
		default:
			return strings.ToLower(pan)
		}
	}
	for _, key := range []string{"full_url", "url", "share_url"} {
		rawURL := strings.TrimSpace(anyToString(item[key]))
		if rawURL == "" {
			continue
		}
		if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
			host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
			switch host {
			case "115.com", "115cdn.com", "anxia.com":
				return "115"
			case "pan.quark.cn", "quark.cn":
				return "quark"
			default:
				return host
			}
		}
	}
	return ""
}

func hdhive115Resource(item map[string]any) bool {
	pan := normalizeHDHivePan(item)
	return pan == "" || pan == "115"
}

func hdhiveSupportedPanResource(item map[string]any) bool {
	pan := normalizeHDHivePan(item)
	return pan == "" || pan == "115" || pan == "quark"
}
