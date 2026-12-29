package ptsub

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/subscription"
)

var (
	sizeRangeValidRe = regexp.MustCompile(`^\d+(?:\.\d+)?(?:-\d+(?:\.\d+)?)?$`)
	yearSeasonRe     = regexp.MustCompile(`(?i)S((?:19|20)\d{2})(?:[\s._-]*E(\d{1,3})(?:\s*[-~]\s*E?(\d{1,3}))?)?`)
	multiSpaceRe     = regexp.MustCompile(`\s+`)
	releaseCutRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(（])(?:2160p|1080p|1080i|720p|576p|480p|4k|uhd|blu-?ray|remux|web-?dl|webrip|hdtv|dvdrip|hevc|avc|h\.?26[45]|x26[45]|s\d{1,4}(?:e\d{1,3})?|ep?\d{1,3}|complete|第\s*\d+\s*[季集话話])`)
	bracketPrefixRe  = regexp.MustCompile(`^\s*(?:[\[【\(（][^\]】\)）]{1,40}[\]】\)）]\s*)+`)
	cnTitleHintRe    = regexp.MustCompile(`[\p{Han}]{2,}[^\s\[\]\|/]*`)
	tvSeasonOnlyRe    = regexp.MustCompile(`(?i)S(\d{1,2})`)
	cnSeasonOnlyRe    = regexp.MustCompile(`第\s*(\d{1,2})\s*季`)
	explicitTMDBURLRe = regexp.MustCompile(`(?i)themoviedb\.org/(movie|tv)/(\d+)`)
)

// ---------------- Task CRUD & Validation ----------------

func (s *Service) ListCustomRSSTaskViews(ctx context.Context) ([]CustomRSSTaskView, error) {
	tasks, err := s.store.ListCustomRSSTasks(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := s.store.GetCustomRSSTaskCounts(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]CustomRSSTaskView, 0, len(tasks))
	for _, t := range tasks {
		c := counts[t.ID]
		views = append(views, t.ToView(c[0], c[1], c[2]))
	}
	return views, nil
}

func (s *Service) GetCustomRSSTaskView(ctx context.Context, id int64) (*CustomRSSTaskView, error) {
	task, err := s.store.GetCustomRSSTask(ctx, id)
	if err != nil {
		return nil, err
	}
	counts, err := s.store.GetCustomRSSTaskCounts(ctx)
	if err != nil {
		return nil, err
	}
	c := counts[task.ID]
	v := task.ToView(c[0], c[1], c[2])
	return &v, nil
}

func (s *Service) CreateCustomRSSTask(ctx context.Context, req CustomRSSTaskUpsertRequest) (*CustomRSSTaskView, error) {
	task, err := buildCustomRSSTaskFromRequest(req, nil)
	if err != nil {
		return nil, err
	}
	created, err := s.store.CreateCustomRSSTask(ctx, task)
	if err != nil {
		return nil, err
	}
	v := created.ToView(0, 0, 0)
	return &v, nil
}

func (s *Service) UpdateCustomRSSTask(ctx context.Context, id int64, req CustomRSSTaskUpsertRequest) (*CustomRSSTaskView, error) {
	existing, err := s.store.GetCustomRSSTask(ctx, id)
	if err != nil {
		return nil, err
	}
	task, err := buildCustomRSSTaskFromRequest(req, existing)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.UpdateCustomRSSTask(ctx, id, task)
	if err != nil {
		return nil, err
	}
	if updated.Mode == CustomRSSModeQualityWash && !updated.Policy.WaitNextHit {
		_ = s.store.ClearPendingRecordsForTask(ctx, id)
	}
	return s.GetCustomRSSTaskView(ctx, id)
}

func (s *Service) DeleteCustomRSSTask(ctx context.Context, id int64) error {
	return s.store.DeleteCustomRSSTask(ctx, id)
}

func buildCustomRSSTaskFromRequest(req CustomRSSTaskUpsertRequest, existing *CustomRSSTask) (CustomRSSTask, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" && existing != nil {
		name = existing.Name
	}
	if name == "" {
		return CustomRSSTask{}, fmt.Errorf("%w: 任务名称不能为空", ErrInvalidArgument)
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" && existing != nil {
		mode = existing.Mode
	}
	if mode == "" {
		mode = CustomRSSModeQualityWash
	}
	if mode != CustomRSSModeQualityWash && mode != CustomRSSModeCustomSubscribe {
		return CustomRSSTask{}, fmt.Errorf("%w: mode 仅支持 quality_wash 或 custom_subscribe", ErrInvalidArgument)
	}

	cronExpr := DefaultCustomRSSCron
	if existing != nil && strings.TrimSpace(existing.CronExpr) != "" {
		cronExpr = existing.CronExpr
	}
	if req.CronExpr != nil {
		c := strings.TrimSpace(*req.CronExpr)
		if c == "" {
			cronExpr = DefaultCustomRSSCron
		} else {
			cronExpr = c
		}
	}
	if _, err := ParseCronExpr(cronExpr); err != nil {
		return CustomRSSTask{}, err
	}

	action := CustomRSSActionDownload
	if existing != nil && existing.Action != "" {
		action = existing.Action
	}
	if req.Action != nil && strings.TrimSpace(*req.Action) != "" {
		action = strings.ToLower(strings.TrimSpace(*req.Action))
	}
	if mode == CustomRSSModeQualityWash {
		action = CustomRSSActionDownload
	}
	if action != CustomRSSActionDownload && action != CustomRSSActionSubscribe {
		return CustomRSSTask{}, fmt.Errorf("%w: action 仅支持 download 或 subscribe", ErrInvalidArgument)
	}

	includeRegex := ""
	excludeRegex := ""
	sizeRange := ""
	savePath := ""
	category := ""
	enabled := false
	useProxy := false
	notifyEnabled := true
	useFilter := true
	policy := DefaultQualityWashPolicy()
	var siteID, clientID *int64
	var rssURLs []string
	var rawRSSURLsEnc, rssURLsMasked string
	rssURLCount := 0

	if existing != nil {
		includeRegex = existing.IncludeRegex
		excludeRegex = existing.ExcludeRegex
		sizeRange = existing.SizeRange
		savePath = existing.SavePath
		category = existing.Category
		enabled = existing.Enabled
		useProxy = existing.UseProxy
		notifyEnabled = existing.NotifyEnabled
		useFilter = existing.UseFilter
		policy = existing.Policy
		siteID = existing.SiteID
		clientID = existing.ClientID
		rssURLs = append([]string(nil), existing.RSSURLs...)
		rawRSSURLsEnc = existing.rawRSSURLsEnc
		rssURLsMasked = existing.RSSURLsMasked
		rssURLCount = existing.RSSURLCount
	}

	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.SiteID.Set {
		siteID = req.SiteID.Value
	}
	if req.ClientID.Set {
		clientID = req.ClientID.Value
	}
	if req.IncludeRegex != nil {
		includeRegex = strings.TrimSpace(*req.IncludeRegex)
	}
	if req.ExcludeRegex != nil {
		excludeRegex = strings.TrimSpace(*req.ExcludeRegex)
	}
	if includeRegex != "" {
		if _, err := regexp.Compile("(?i)" + includeRegex); err != nil {
			return CustomRSSTask{}, fmt.Errorf("%w: 包含正则语法无效: %v", ErrInvalidArgument, err)
		}
	}
	if excludeRegex != "" {
		if _, err := regexp.Compile("(?i)" + excludeRegex); err != nil {
			return CustomRSSTask{}, fmt.Errorf("%w: 排除正则语法无效: %v", ErrInvalidArgument, err)
		}
	}
	if req.SizeRange != nil {
		sizeRange = strings.TrimSpace(*req.SizeRange)
	}
	if sizeRange != "" && !sizeRangeValidRe.MatchString(sizeRange) {
		return CustomRSSTask{}, fmt.Errorf("%w: 种子大小范围格式无效（示例：5 或 5-50）", ErrInvalidArgument)
	}
	if req.UseProxy != nil {
		useProxy = *req.UseProxy
	}
	if req.NotifyEnabled != nil {
		notifyEnabled = *req.NotifyEnabled
	}
	if req.UseFilter != nil {
		useFilter = *req.UseFilter
	}
	if req.SavePath != nil {
		savePath = strings.TrimSpace(*req.SavePath)
	}
	if req.Category != nil {
		category = strings.TrimSpace(*req.Category)
	}
	if req.Policy != nil {
		policy = req.Policy.Normalized()
	} else {
		policy = policy.Normalized()
	}

	if req.ClearRSSURLs {
		rssURLs = nil
		rawRSSURLsEnc = ""
		rssURLsMasked = ""
		rssURLCount = 0
	} else if req.RSSURLs != nil {
		rawIn := strings.TrimSpace(*req.RSSURLs)
		// On update, blank or masked placeholder preserves stored encrypted RSS URLs.
		if rawIn != "" && !isPlaceholderMultiURL(rawIn, rssURLsMasked) {
			parsed := splitAndCleanRSSURLs(rawIn)
			for _, u := range parsed {
				if _, err := validateHTTPURL(u); err != nil {
					return CustomRSSTask{}, fmt.Errorf("%w: 无效的 RSS 地址 (%s): %v", ErrInvalidArgument, maskRSSURL(u), err)
				}
			}
			rssURLs = parsed
			rawRSSURLsEnc = ""
			rssURLCount = len(parsed)
			rssURLsMasked = maskMultiRSSURLs(parsed)
		}
	}

	return CustomRSSTask{
		Name:          name,
		Mode:          mode,
		Enabled:       enabled,
		CronExpr:      cronExpr,
		RSSURLs:       rssURLs,
		RSSURLCount:   rssURLCount,
		RSSURLsMasked: rssURLsMasked,
		SiteID:        siteID,
		IncludeRegex:  includeRegex,
		ExcludeRegex:  excludeRegex,
		SizeRange:     sizeRange,
		UseProxy:      useProxy,
		NotifyEnabled: notifyEnabled,
		UseFilter:     useFilter,
		Action:        action,
		ClientID:      clientID,
		SavePath:      savePath,
		Category:      category,
		Policy:        policy,
		rawRSSURLsEnc: rawRSSURLsEnc,
	}, nil
}

func isPlaceholderMultiURL(incoming, existingMasked string) bool {
	trimmed := strings.TrimSpace(incoming)
	if trimmed == "" {
		return true
	}
	if existingMasked != "" && trimmed == strings.TrimSpace(existingMasked) {
		return true
	}
	if isPlaceholderSecret(trimmed, "") {
		return true
	}
	return false
}

// ---------------- Scheduler Tick ----------------

func (s *Service) collectDueCustomRSSTasks(ctx context.Context, now time.Time) []CustomRSSTask {
	if s == nil || s.store == nil {
		return nil
	}
	tasks, err := s.store.ListCustomRSSTasks(ctx)
	if err != nil || len(tasks) == 0 {
		return nil
	}
	minKey := CronMinuteKey(now)
	due := make([]CustomRSSTask, 0)
	for _, task := range tasks {
		if !task.Enabled || len(task.RSSURLs) == 0 {
			continue
		}
		expr := strings.TrimSpace(task.CronExpr)
		if expr == "" {
			expr = DefaultCustomRSSCron
		}
		sched, err := ParseCronExpr(expr)
		if err != nil || !sched.Matches(now) {
			continue
		}
		if !s.claimCustomTaskMinute(task.ID, minKey) {
			continue
		}
		due = append(due, task)
	}
	return due
}

// TickCustomRSSScheduler checks all enabled custom RSS tasks against Asia/Shanghai 5-field cron,
// enforcing minute-level deduplication and per-task reentrancy locks.
func (s *Service) TickCustomRSSScheduler(ctx context.Context, now time.Time) {
	for _, task := range s.collectDueCustomRSSTasks(ctx, now) {
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		dry := false
		if _, err := s.RunCustomRSSTask(runCtx, task.ID, CustomRSSRunRequest{
			DryRun:      &dry,
			TriggerMode: "scheduled",
		}); err != nil && !errors.Is(err, ErrRSSRunInProgress) && s.logger != nil {
			s.logger.Warn("scheduled custom RSS task failed", "task_id", task.ID, "name", task.Name, "error", err.Error())
		}
		cancel()
	}
}

func (s *Service) claimCustomTaskMinute(taskID int64, minKey string) bool {
	s.customTaskMu.Lock()
	defer s.customTaskMu.Unlock()
	if s.customTaskLastMin == nil {
		s.customTaskLastMin = make(map[int64]string)
	}
	if s.customTaskLastMin[taskID] == minKey {
		return false
	}
	s.customTaskLastMin[taskID] = minKey
	return true
}

func (s *Service) acquireCustomTaskLock(taskID int64) bool {
	s.customTaskMu.Lock()
	defer s.customTaskMu.Unlock()
	if s.customTaskRunning == nil {
		s.customTaskRunning = make(map[int64]bool)
	}
	if s.customTaskRunning[taskID] {
		return false
	}
	s.customTaskRunning[taskID] = true
	return true
}

func (s *Service) releaseCustomTaskLock(taskID int64) {
	s.customTaskMu.Lock()
	defer s.customTaskMu.Unlock()
	if s.customTaskRunning != nil {
		delete(s.customTaskRunning, taskID)
	}
}

// ---------------- Task Execution Entrypoint ----------------

// RunCustomRSSTask executes one custom RSS task (either quality_wash or custom_subscribe).
func (s *Service) RunCustomRSSTask(ctx context.Context, taskID int64, req CustomRSSRunRequest) (*CustomRSSRunResult, error) {
	task, err := s.store.GetCustomRSSTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !s.acquireCustomTaskLock(taskID) {
		return nil, ErrRSSRunInProgress
	}
	defer s.releaseCustomTaskLock(taskID)

	dryRun := false
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	trigger := strings.TrimSpace(req.TriggerMode)
	if trigger == "" {
		trigger = "manual"
	}

	if len(task.RSSURLs) == 0 {
		return nil, fmt.Errorf("%w: 任务 %s 未配置 RSS 订阅地址", ErrInvalidArgument, task.Name)
	}

	startedAt := s.nowFn().UTC().Format(time.RFC3339Nano)
	var res *CustomRSSRunResult
	switch task.Mode {
	case CustomRSSModeCustomSubscribe:
		res, err = s.runCustomSubscribeTask(ctx, *task, dryRun, trigger, startedAt)
	default:
		res, err = s.runQualityWashTask(ctx, *task, dryRun, trigger, startedAt)
	}
	if err != nil {
		clean := redactSecretsText(err.Error(), task.RSSURLs...)
		if !dryRun {
			_ = s.store.UpdateCustomRSSTaskRunStats(ctx, task.ID, "error", clean, 0, 0, 0)
		}
		return nil, errors.New(clean)
	}
	res.FinishedAt = s.nowFn().UTC().Format(time.RFC3339Nano)

	if dryRun {
		_ = s.store.PruneCustomRSSDryRunHistory(ctx, task.ID, 100)
	} else {
		status := "ok"
		if len(res.FeedErrors) > 0 && res.ItemsFetched == 0 {
			status = "error"
		}
		summary := fmt.Sprintf("下载 %d · 订阅 %d · 挂起 %d · 跳过 %d · 媒体组 %d",
			res.DownloadedCount, res.SubscribedCount, res.DeferredCount, res.SkippedCount, res.MediaGroups)
		if len(res.FeedErrors) > 0 {
			summary = summary + " · 源错误: " + strings.Join(res.FeedErrors, "; ")
		}
		_ = s.store.UpdateCustomRSSTaskRunStats(ctx, task.ID, status, summary, res.DownloadedCount+res.SubscribedCount, res.SkippedCount, res.MediaGroups)
	}
	return res, nil
}

// ---------------- Release Metadata & Helper Functions ----------------

type ReleaseMeta struct {
	RawTitle          string
	QueryTitle        string
	AltTitle          string
	Year              int
	MediaType         string // "movie" | "tv"
	BeginSeason       int
	EndSeason         int
	Episodes          []int
	RawYearSeason     int
	ExplicitTMDBID    int64
	ExplicitMediaType string // "movie" | "tv" | ""
}

// ParseReleaseMeta extracts normalized media name, year, type, season, and episode list from a torrent title/description.
func ParseReleaseMeta(title, description string) ReleaseMeta {
	meta := ReleaseMeta{
		RawTitle:  strings.TrimSpace(title),
		MediaType: "movie",
	}
	if meta.RawTitle == "" {
		return meta
	}

	// Extract explicit TMDB URL from RSS description (or title) first to avoid ambiguous title mismatches.
	if m := explicitTMDBURLRe.FindStringSubmatch(description); len(m) == 3 {
		if id, err := strconv.ParseInt(m[2], 10, 64); err == nil && id > 0 {
			meta.ExplicitTMDBID = id
			meta.ExplicitMediaType = strings.ToLower(m[1])
		}
	} else if m := explicitTMDBURLRe.FindStringSubmatch(meta.RawTitle); len(m) == 3 {
		if id, err := strconv.ParseInt(m[2], 10, 64); err == nil && id > 0 {
			meta.ExplicitTMDBID = id
			meta.ExplicitMediaType = strings.ToLower(m[1])
		}
	}

	// Detect explicit 4-digit year-season marker like S2025 or S2025E03 before standard parsing.
	ys, ysEpStart, ysEpEnd := extractUniqueYearSeasonEpisode(meta.RawTitle)
	if ys > 0 {
		meta.RawYearSeason = ys
		meta.MediaType = "tv"
		meta.BeginSeason = ys
	}

	season, epStart, epEnd := ParseSeasonEpisode(meta.RawTitle)
	if season == 0 && epStart == 0 && description != "" {
		season, epStart, epEnd = ParseExplicitSeasonEpisode(description)
	}
	if ys > 0 && ysEpStart > 0 {
		epStart = ysEpStart
		epEnd = ysEpEnd
	}
	if season > 0 {
		meta.MediaType = "tv"
		if meta.BeginSeason == 0 {
			meta.BeginSeason = season
		}
	} else if m := cnSeasonOnlyRe.FindStringSubmatch(meta.RawTitle + " " + description); len(m) == 2 {
		if sn, err := strconv.Atoi(m[1]); err == nil && sn > 0 {
			meta.MediaType = "tv"
			meta.BeginSeason = sn
		}
	} else if m := findAlphaNumBoundedSubmatch(tvSeasonOnlyRe, meta.RawTitle); len(m) == 2 {
		if sn, err := strconv.Atoi(m[1]); err == nil && sn > 0 {
			meta.MediaType = "tv"
			if meta.BeginSeason == 0 {
				meta.BeginSeason = sn
			}
		}
	}

	if epStart > 0 {
		meta.MediaType = "tv"
		if meta.BeginSeason == 0 {
			meta.BeginSeason = 1
		}
		if epEnd > epStart && epEnd-epStart <= 200 {
			for e := epStart; e <= epEnd; e++ {
				meta.Episodes = append(meta.Episodes, e)
			}
		} else {
			meta.Episodes = []int{epStart}
		}
	}

	// Extract 4-digit release year (avoiding S2025 if that's the only year marker).
	// Prefer the last non-year-season candidate so titles starting with a year (e.g. "2001 A Space Odyssey 1968", "2012 2009") pick the release year.
	years := extractCandidateYears(meta.RawTitle)
	for i := len(years) - 1; i >= 0; i-- {
		y := years[i]
		if meta.RawYearSeason > 0 && y == meta.RawYearSeason {
			continue
		}
		meta.Year = y
		break
	}
	if meta.Year == 0 && meta.RawYearSeason > 0 {
		meta.Year = meta.RawYearSeason
	}
	if meta.Year == 0 && description != "" {
		if dy := extractCandidateYears(description); len(dy) > 0 {
			meta.Year = dy[0]
		}
	}

	// Clean query title: strip leading brackets, cut at year or resolution/season markers.
	cleaned := bracketPrefixRe.ReplaceAllString(meta.RawTitle, "")
	cleaned = strings.NewReplacer(".", " ", "_", " ").Replace(cleaned)
	if meta.Year > 0 {
		yearStr := strconv.Itoa(meta.Year)
		if idx := strings.LastIndex(cleaned, yearStr); idx > 0 {
			cleaned = cleaned[:idx]
		}
	}
	if loc := releaseCutRe.FindStringIndex(cleaned); loc != nil && loc[0] > 0 {
		cleaned = cleaned[:loc[0]]
	}
	cleaned = strings.Trim(cleaned, " -_[]()（）【】|/")
	cleaned = multiSpaceRe.ReplaceAllString(cleaned, " ")
	if cleaned == "" {
		cleaned = meta.RawTitle
	}
	meta.QueryTitle = strings.TrimSpace(cleaned)

	// Extract optional Chinese title hint from description if query title is ASCII.
	if description != "" {
		if m := cnTitleHintRe.FindString(description); m != "" {
			meta.AltTitle = strings.TrimSpace(m)
		}
	}
	// Explicit TMDB media type takes precedence over heuristic movie/tv inference.
	if meta.ExplicitTMDBID > 0 && meta.ExplicitMediaType != "" {
		meta.MediaType = meta.ExplicitMediaType
	}
	return meta
}

func extractUniqueYearSeason(title string) int {
	ys, _, _ := extractUniqueYearSeasonEpisode(title)
	return ys
}

func extractUniqueYearSeasonEpisode(title string) (yearSeason, epStart, epEnd int) {
	spans := yearSeasonRe.FindAllStringSubmatchIndex(title, -1)
	if len(spans) == 0 {
		return 0, 0, 0
	}
	unique := make([]int, 0, len(spans))
	seen := make(map[int]struct{})
	for _, idx := range spans {
		fullStart, fullEnd := idx[0], idx[1]
		if fullStart > 0 && isASCIIAlphaNum(title[fullStart-1]) {
			continue
		}
		if fullEnd < len(title) && isASCIIDigit(title[fullEnd]) {
			continue
		}
		y, err := strconv.Atoi(title[idx[2]:idx[3]])
		if err != nil {
			continue
		}
		if _, ok := seen[y]; !ok {
			seen[y] = struct{}{}
			unique = append(unique, y)
		}
		if epStart == 0 && len(idx) >= 6 && idx[4] >= 0 && idx[5] >= 0 {
			if s, err := strconv.Atoi(title[idx[4]:idx[5]]); err == nil && s > 0 {
				epStart = s
				if len(idx) >= 8 && idx[6] >= 0 && idx[7] >= 0 {
					if e, err := strconv.Atoi(title[idx[6]:idx[7]]); err == nil && e > s {
						epEnd = e
					}
				}
			}
		}
	}
	if len(unique) != 1 {
		return 0, 0, 0
	}
	return unique[0], epStart, epEnd
}

// NormalizeYearSeason mirrors RssQualitySubscribe.__normalize_year_season:
// corrects 4-digit year-seasons like S2025 (or truncated S202) using TMDB season metadata.
func NormalizeYearSeason(title string, meta *ReleaseMeta, rec *RecognizedMedia) {
	if meta == nil || rec == nil || rec.MediaType != "tv" || meta.BeginSeason <= 0 {
		return
	}
	if meta.EndSeason > 0 && meta.EndSeason != meta.BeginSeason {
		return
	}
	matchedYear := extractUniqueYearSeason(title)
	if matchedYear <= 0 {
		return
	}
	if meta.BeginSeason != matchedYear/10 && meta.BeginSeason != matchedYear {
		return
	}

	validSeasons := make(map[int]struct{})
	airYearSeasons := make(map[int]struct{})
	nameYearSeasons := make(map[int]struct{})
	yearStr := strconv.Itoa(matchedYear)
	for _, sn := range rec.Seasons {
		if sn.SeasonNumber <= 0 {
			continue
		}
		validSeasons[sn.SeasonNumber] = struct{}{}
		if strings.HasPrefix(strings.TrimSpace(sn.AirDate), yearStr) {
			airYearSeasons[sn.SeasonNumber] = struct{}{}
		}
		if strings.Contains(sn.Name, yearStr) {
			nameYearSeasons[sn.SeasonNumber] = struct{}{}
		}
	}
	if _, ok := validSeasons[meta.BeginSeason]; ok {
		return
	}

	resolved := 0
	if _, ok := validSeasons[matchedYear]; ok {
		resolved = matchedYear
	} else if len(airYearSeasons) == 1 {
		for k := range airYearSeasons {
			resolved = k
		}
	} else if len(nameYearSeasons) == 1 {
		for k := range nameYearSeasons {
			resolved = k
		}
	} else if (len(validSeasons) == 1 && hasIntKey(validSeasons, 1)) || (len(validSeasons) == 0 && rec.NumberOfSeasons == 1) {
		resolved = 1
	} else if rec.Year == matchedYear && hasIntKey(validSeasons, 1) {
		resolved = 1
	} else if len(validSeasons) == 1 {
		for k := range validSeasons {
			resolved = k
		}
	}
	if resolved > 0 && resolved != meta.BeginSeason {
		meta.BeginSeason = resolved
		meta.EndSeason = 0
	}
}

func hasIntKey(m map[int]struct{}, k int) bool {
	_, ok := m[k]
	return ok
}

func matchSizeRange(sizeRange string, sizeBytes int64) bool {
	trimmed := strings.TrimSpace(sizeRange)
	if trimmed == "" {
		return true
	}
	parts := strings.Split(trimmed, "-")
	vals := make([]float64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		f, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return false
		}
		vals = append(vals, f*math.Pow(1024, 3))
	}
	if len(vals) == 0 {
		return true
	}
	sz := float64(sizeBytes)
	if len(vals) == 1 {
		return sz >= vals[0]
	}
	return sz >= vals[0] && sz <= vals[1]
}

func computeItemKey(title, enclosure, link string) string {
	raw := fmt.Sprintf("%s|%s|%s", strings.TrimSpace(title), strings.TrimSpace(enclosure), strings.TrimSpace(link))
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func normalizeReleaseTitle(title string) string {
	return strings.ToLower(strings.TrimSpace(multiSpaceRe.ReplaceAllString(title, " ")))
}

// ComputeReleaseKey identifies the same release regardless of rotating passkey/token query params.
func ComputeReleaseKey(title string, sizeBytes int64, enclosure, link string) string {
	normTitle := normalizeReleaseTitle(title)
	var raw string
	if normTitle != "" {
		raw = fmt.Sprintf("%s|%d", normTitle, sizeBytes)
	} else {
		target := strings.TrimSpace(enclosure)
		if target == "" {
			target = strings.TrimSpace(link)
		}
		u, _ := url.Parse(target)
		host, p := "", ""
		if u != nil {
			host = strings.ToLower(u.Host)
			p = strings.ToLower(u.Path)
		}
		raw = fmt.Sprintf("%s|%s|%d", host, p, sizeBytes)
	}
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func buildCustomMediaKey(mediaType string, tmdbID int64, fallbackTitle string, season int, episodes []int, dualVersion bool, slot string) string {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	idPart := ""
	if tmdbID > 0 {
		idPart = fmt.Sprintf("tmdb:%d", tmdbID)
	} else {
		norm := normalizeMatchKey(fallbackTitle)
		if norm == "" {
			norm = "unknown"
		}
		idPart = "title:" + norm
	}

	if mt == "tv" {
		if season <= 0 {
			season = 1
		}
		epPart := "ALL"
		if len(episodes) == 1 {
			epPart = fmt.Sprintf("E%02d", episodes[0])
		} else if len(episodes) > 1 {
			sorted := append([]int(nil), episodes...)
			sort.Ints(sorted)
			epPart = fmt.Sprintf("E%02d-E%02d", sorted[0], sorted[len(sorted)-1])
		}
		return fmt.Sprintf("tv:%s:S%02d:%s", idPart, season, epPart)
	}

	if dualVersion && (slot == "4k" || slot == "1080p") {
		return fmt.Sprintf("movie:%s:%s", idPart, slot)
	}
	return fmt.Sprintf("movie:%s", idPart)
}

func splitMovieSlotKey(mediaKey string) (baseKey string, slot string, ok bool) {
	if strings.HasSuffix(mediaKey, ":4k") {
		return strings.TrimSuffix(mediaKey, ":4k"), "4k", true
	}
	if strings.HasSuffix(mediaKey, ":1080p") {
		return strings.TrimSuffix(mediaKey, ":1080p"), "1080p", true
	}
	return "", "", false
}

func inferRecordSlot(rec CustomRSSRecord) string {
	s := strings.ToLower(strings.TrimSpace(rec.Slot))
	if s == "4k" || s == "1080p" {
		return s
	}
	titles := []string{rec.BestTorrentTitle}
	if rec.Pending != nil {
		for _, c := range rec.Pending.Candidates {
			if c.TorrentTitle != "" {
				titles = append(titles, c.TorrentTitle)
			}
		}
	}
	if rec.Extra != nil {
		if lt, ok := rec.Extra["last_hit_title"].(string); ok && lt != "" {
			titles = append(titles, lt)
		}
	}
	for _, t := range titles {
		if strings.TrimSpace(t) == "" {
			continue
		}
		slot := AnalyzeQuality(t, 0).ResolutionSlot
		if slot == "4k" || slot == "1080p" {
			return slot
		}
	}
	return ""
}

func recordHasSuccessfulDownload(rec CustomRSSRecord) bool {
	if rec.DownloadCount > 0 {
		return true
	}
	return rec.LastAction == CustomActionFirstDownload ||
		rec.LastAction == CustomActionDownload ||
		rec.LastAction == CustomActionUpgrade
}

// ---------------- Quality Wash Candidate & Ranking ----------------

type washCandidate struct {
	ItemKey                string
	ReleaseKey             string
	MediaKey               string
	ResolutionSlot         string
	QualityScoreVersion    int
	Profile                QualityProfile
	DisplayTitle           string
	TorrentTitle           string
	Description            string
	Enclosure              string
	Link                   string
	MagnetURL              string
	GUID                   string
	InfoHash               string
	SizeBytes              int64
	PubDate                string
	Priority               int
	UpgradePriority        int
	FilterMatched          bool
	UpgradeOverride        bool
	Seeders                int
	MediaType              string
	Year                   int
	TMDBID                 int64
	Season                 int
	Episodes               []int
	SiteID                 int64
	SiteName               string
	Exists                 bool
	LibraryPriority        *int
	LibraryUpgradePriority *int
	LibraryBestTitle       string
	LibraryBestSize        int64
	LibraryHasRemux        bool
	LibraryBestProfile     *QualityProfile
	PriorSeasonBlocked     bool
	PriorSeasonReason      string
}

func compareRankTuple(aUp, aPri, aSeed int, aSize int64, bUp, bPri, bSeed int, bSize int64) int {
	if aUp != bUp {
		if aUp > bUp {
			return 1
		}
		return -1
	}
	if aPri != bPri {
		if aPri > bPri {
			return 1
		}
		return -1
	}
	if aSeed != bSeed {
		if aSeed > bSeed {
			return 1
		}
		return -1
	}
	if aSize != bSize {
		if aSize > bSize {
			return 1
		}
		return -1
	}
	return 0
}

func pickBestWashCandidate(cands []*washCandidate) *washCandidate {
	if len(cands) == 0 {
		return nil
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if compareRankTuple(c.UpgradePriority, c.Priority, c.Seeders, c.SizeBytes,
			best.UpgradePriority, best.Priority, best.Seeders, best.SizeBytes) > 0 {
			best = c
		}
	}
	return best
}

func pickBestSnapshot(snaps []PendingCandidateSnapshot) *PendingCandidateSnapshot {
	if len(snaps) == 0 {
		return nil
	}
	bestIdx := 0
	for i := 1; i < len(snaps); i++ {
		a, b := snaps[i], snaps[bestIdx]
		if compareRankTuple(a.UpgradePriority, a.Priority, a.Seeders, a.SizeBytes,
			b.UpgradePriority, b.Priority, b.Seeders, b.SizeBytes) > 0 {
			bestIdx = i
		}
	}
	cp := snaps[bestIdx]
	return &cp
}

func dedupeWashCandidatesByRelease(cands []*washCandidate) []*washCandidate {
	byRel := make(map[string]*washCandidate, len(cands))
	order := make([]string, 0, len(cands))
	for _, c := range cands {
		prev, ok := byRel[c.ReleaseKey]
		if !ok {
			byRel[c.ReleaseKey] = c
			order = append(order, c.ReleaseKey)
			continue
		}
		if compareRankTuple(c.UpgradePriority, c.Priority, c.Seeders, c.SizeBytes,
			prev.UpgradePriority, prev.Priority, prev.Seeders, prev.SizeBytes) > 0 {
			byRel[c.ReleaseKey] = c
		}
	}
	out := make([]*washCandidate, 0, len(order))
	for _, k := range order {
		out = append(out, byRel[k])
	}
	return out
}

func mergeItemKeys(existing []string, extra []string, maxLen int) []string {
	if maxLen <= 0 {
		maxLen = DefaultPendingMaxItemKeys
	}
	out := make([]string, 0, len(existing)+len(extra))
	seen := make(map[string]struct{}, len(existing)+len(extra))
	for _, list := range [][]string{existing, extra} {
		for _, k := range list {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	if len(out) > maxLen {
		out = out[len(out)-maxLen:]
	}
	return out
}

func canonicalSnapshotReleaseKey(snap PendingCandidateSnapshot) string {
	if strings.TrimSpace(snap.TorrentTitle) != "" {
		return ComputeReleaseKey(snap.TorrentTitle, snap.SizeBytes, snap.Enclosure, snap.Link)
	}
	return strings.TrimSpace(snap.ReleaseKey)
}

func earliestNonEmptyTimestamp(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a < b {
		return a
	}
	return b
}

func normalizeImportedPendingPool(pool *PendingPool, mediaKey string, maxItemKeys int) *PendingPool {
	if pool == nil || len(pool.Candidates) == 0 {
		return nil
	}
	if maxItemKeys <= 0 {
		maxItemKeys = DefaultPendingMaxItemKeys
	}
	cp := *pool
	if mediaKey != "" {
		cp.MediaKey = mediaKey
	}
	seenKeys := append([]string(nil), cp.SeenItemKeys...)
	byRel := make(map[string]PendingCandidateSnapshot, len(cp.Candidates))
	order := make([]string, 0, len(cp.Candidates))
	origInitRK := strings.TrimSpace(pool.InitialReleaseKey)
	mappedInitRK := ""
	for _, snap := range cp.Candidates {
		if oldIK := strings.TrimSpace(snap.ItemKey); oldIK != "" {
			seenKeys = append(seenKeys, oldIK)
		}
		origRK := strings.TrimSpace(snap.ReleaseKey)
		newRK := ComputeReleaseKey(snap.TorrentTitle, snap.SizeBytes, snap.Enclosure, snap.Link)
		newIK := computeItemKey(snap.TorrentTitle, snap.Enclosure, snap.Link)
		if origInitRK != "" && origRK == origInitRK {
			mappedInitRK = newRK
		}
		snap.ReleaseKey = newRK
		snap.ItemKey = newIK
		seenKeys = append(seenKeys, newIK)
		if prev, exists := byRel[newRK]; exists {
			earliestFirstSeen := earliestNonEmptyTimestamp(prev.FirstSeen, snap.FirstSeen)
			winner := snap
			if compareRankTuple(prev.UpgradePriority, prev.Priority, prev.Seeders, prev.SizeBytes,
				snap.UpgradePriority, snap.Priority, snap.Seeders, snap.SizeBytes) > 0 {
				winner = prev
			}
			winner.FirstSeen = earliestFirstSeen
			byRel[newRK] = winner
		} else {
			byRel[newRK] = snap
			order = append(order, newRK)
		}
	}
	normalizedCands := make([]PendingCandidateSnapshot, 0, len(order))
	for _, rk := range order {
		normalizedCands = append(normalizedCands, byRel[rk])
	}
	cp.Candidates = normalizedCands
	if mappedInitRK != "" {
		cp.InitialReleaseKey = mappedInitRK
	} else if len(cp.Candidates) > 0 {
		cp.InitialReleaseKey = cp.Candidates[0].ReleaseKey
	}
	cp.SeenItemKeys = mergeItemKeys(nil, seenKeys, maxItemKeys)
	if cp.State != "waiting" && cp.State != "ready" {
		if len(cp.Candidates) >= 2 {
			cp.State = "ready"
		} else {
			cp.State = "waiting"
		}
	}
	if len(pool.Candidates) >= 2 && len(cp.Candidates) < 2 {
		cp.State = "waiting"
	}
	return &cp
}

func (s *Service) mergePendingPool(existing *PendingPool, cands []*washCandidate, mediaKey string, policy QualityWashPolicy) *PendingPool {
	now := s.nowFn().UTC().Format(time.RFC3339Nano)
	pool := &PendingPool{
		SchemaVersion: PendingSchemaVersion,
		MediaKey:      mediaKey,
		State:         "waiting",
		Missed:        0,
		FirstSeen:     now,
		UpdatedAt:     now,
	}
	if existing != nil {
		pool.State = existing.State
		if pool.State != "waiting" && pool.State != "ready" {
			pool.State = "waiting"
		}
		pool.Missed = existing.Missed
		if pool.Missed < 0 {
			pool.Missed = 0
		}
		pool.InitialReleaseKey = existing.InitialReleaseKey
		if existing.FirstSeen != "" {
			pool.FirstSeen = existing.FirstSeen
		}
		pool.SeenItemKeys = append([]string(nil), existing.SeenItemKeys...)
	}

	byRel := make(map[string]PendingCandidateSnapshot)
	titleToZeroSizeKey := make(map[string]string)
	if existing != nil {
		for _, snap := range existing.Candidates {
			origRK := strings.TrimSpace(snap.ReleaseKey)
			rk := canonicalSnapshotReleaseKey(snap)
			if rk == "" {
				rk = ComputeReleaseKey(snap.TorrentTitle, snap.SizeBytes, snap.Enclosure, snap.Link)
			}
			if origRK != "" && pool.InitialReleaseKey == origRK {
				pool.InitialReleaseKey = rk
			}
			snap.ReleaseKey = rk
			if prev, exists := byRel[rk]; exists {
				earliestFirstSeen := earliestNonEmptyTimestamp(prev.FirstSeen, snap.FirstSeen)
				winner := snap
				if compareRankTuple(prev.UpgradePriority, prev.Priority, prev.Seeders, prev.SizeBytes,
					snap.UpgradePriority, snap.Priority, snap.Seeders, snap.SizeBytes) > 0 {
					winner = prev
				}
				winner.FirstSeen = earliestFirstSeen
				snap = winner
			}
			byRel[rk] = snap
			if snap.SizeBytes == 0 {
				if nt := normalizeReleaseTitle(snap.TorrentTitle); nt != "" {
					titleToZeroSizeKey[nt] = rk
				}
			}
		}
	}
	extraKeys := make([]string, 0, len(cands))
	for _, c := range cands {
		if c.ItemKey != "" {
			extraKeys = append(extraKeys, c.ItemKey)
		}
		snap := PendingCandidateSnapshot{
			ItemKey:             c.ItemKey,
			ReleaseKey:          c.ReleaseKey,
			TorrentTitle:        c.TorrentTitle,
			Description:         c.Description,
			Enclosure:           firstNonEmpty(c.Enclosure, c.MagnetURL),
			Link:                c.Link,
			Priority:            c.Priority,
			UpgradePriority:     c.UpgradePriority,
			QualityScoreVersion: c.QualityScoreVersion,
			SizeBytes:           c.SizeBytes,
			PubDate:             c.PubDate,
			Seeders:             c.Seeders,
			FilterMatched:       c.FilterMatched,
			UpgradeOverride:     c.UpgradeOverride,
			FirstSeen:           now,
			LastSeen:            now,
		}
		if prev, ok := byRel[c.ReleaseKey]; ok && prev.FirstSeen != "" {
			snap.FirstSeen = prev.FirstSeen
		} else if c.SizeBytes > 0 {
			// Also reconcile legacy MP snapshot whose SizeBytes was 0 against the same release title.
			if nt := normalizeReleaseTitle(c.TorrentTitle); nt != "" {
				if oldRK, hasZero := titleToZeroSizeKey[nt]; hasZero && oldRK != c.ReleaseKey {
					if prev, ok := byRel[oldRK]; ok {
						if prev.FirstSeen != "" {
							snap.FirstSeen = prev.FirstSeen
						}
						delete(byRel, oldRK)
						if pool.InitialReleaseKey == oldRK {
							pool.InitialReleaseKey = c.ReleaseKey
						}
					}
					delete(titleToZeroSizeKey, nt)
				}
			}
		}
		byRel[c.ReleaseKey] = snap
		if pool.InitialReleaseKey == "" {
			pool.InitialReleaseKey = c.ReleaseKey
		}
	}

	snaps := make([]PendingCandidateSnapshot, 0, len(byRel))
	for _, snap := range byRel {
		snaps = append(snaps, snap)
	}
	sort.SliceStable(snaps, func(i, j int) bool {
		a, b := snaps[i], snaps[j]
		return compareRankTuple(a.UpgradePriority, a.Priority, a.Seeders, a.SizeBytes,
			b.UpgradePriority, b.Priority, b.Seeders, b.SizeBytes) > 0
	})
	maxCands := policy.PendingMaxCandidates
	if maxCands <= 0 {
		maxCands = DefaultPendingMaxCands
	}
	if len(snaps) > maxCands {
		snaps = snaps[:maxCands]
	}
	pool.Candidates = snaps
	pool.SeenItemKeys = mergeItemKeys(pool.SeenItemKeys, extraKeys, policy.PendingMaxItemKeys)
	if len(pool.Candidates) >= 2 {
		pool.State = "ready"
	} else if existing != nil && len(existing.Candidates) >= 2 && pool.State == "ready" {
		pool.State = "waiting"
	}
	pool.UpdatedAt = now
	return pool
}

func pendingCoveredByLibrary(
	policy QualityWashPolicy,
	pool *PendingPool,
	libPriority *int,
	libUpgradePriority *int,
	baselineProfile *QualityProfile,
	baselineHasRemux bool,
) bool {
	if pool == nil {
		return false
	}
	best := pickBestSnapshot(pool.Candidates)
	if best == nil {
		return false
	}
	delta := policy.MinUpgradeDelta
	if delta < 1 {
		delta = 1
	}
	pendingUp := best.UpgradePriority
	if best.TorrentTitle != "" && best.QualityScoreVersion != QualityScoreVersion {
		pendingUp = QualityPriority(best.TorrentTitle, best.SizeBytes)
	}
	if baselineProfile != nil || baselineHasRemux {
		pProf := AnalyzeQuality(best.TorrentTitle, best.SizeBytes)
		effUp := -1
		if libUpgradePriority != nil {
			effUp = *libUpgradePriority
		}
		if reason := WashPolicyBlockReason(policy, pProf, pendingUp, baselineProfile, baselineHasRemux, effUp); reason != "" {
			return true
		}
	}
	comparisons := 0
	covered := 0
	if libPriority != nil {
		comparisons++
		if best.Priority < *libPriority+delta {
			covered++
		}
	}
	if libUpgradePriority != nil {
		comparisons++
		if pendingUp < *libUpgradePriority+delta {
			covered++
		}
	}
	return comparisons > 0 && covered == comparisons
}

// ---------------- Library Baseline Inspection ----------------

type libraryState struct {
	Exists          bool
	Priority        *int
	UpgradePriority *int
	BestTitle       string
	BestSize        int64
	HasRemux        bool
	BestProfile     *QualityProfile
	SeasonCounts    map[int]int
	SeasonEpisodes  map[int]map[int]struct{}
}

// hasReadableQualityBaseline reports whether a library file's quality profile carries at least one
// genuine quality signal (resolution, source, REMUX/disc, or HDR) rather than an unprobed bare filename.
func hasReadableQualityBaseline(prof QualityProfile) bool {
	return prof.Score > 0 && (prof.ResolutionTier > 0 || prof.SourceRank > 0 || prof.IsRemuxOrDisc || prof.HDRTier > 0)
}

func (s *Service) inspectLibraryState(
	ctx context.Context,
	mediaType string,
	tmdbID int64,
	season int,
	episodes []int,
	targetSlot string,
	policy QualityWashPolicy,
	compiledRule *subscription.CompiledRule,
	useFilter bool,
	invCache map[string]*LibraryInventory,
	stateCache map[string]*libraryState,
	mediaKey string,
) *libraryState {
	if st, ok := stateCache[mediaKey]; ok && st != nil {
		cp := *st
		return &cp
	}

	st := &libraryState{
		SeasonCounts:   make(map[int]int),
		SeasonEpisodes: make(map[int]map[int]struct{}),
	}
	if tmdbID <= 0 {
		stateCache[mediaKey] = st
		return st
	}

	invKey := fmt.Sprintf("%s:%d", mediaType, tmdbID)
	inv, cached := invCache[invKey]
	if !cached {
		if s.libraryInspector != nil {
			if loaded, err := s.libraryInspector.InspectLibraryMedia(ctx, mediaType, tmdbID); err == nil {
				inv = loaded
			}
		}
		invCache[invKey] = inv
	}

	type scoredFile struct {
		title   string
		size    int64
		pri     *int
		upPri   int
		profile QualityProfile
		season  int
		eps     []int
	}

	scoreFile := func(f LibraryMediaFile) scoredFile {
		label := strings.TrimSpace(f.Label)
		if label == "" {
			label = strings.TrimSpace(f.Name)
		}
		if label == "" && f.Path != "" {
			label = path.Base(f.Path)
		}
		sz := f.SizeBytes
		if f.IsSTRM {
			sz = 0
		}
		prof := AnalyzeQuality(label, sz)
		sf := scoredFile{
			title:   label,
			size:    sz,
			upPri:   prof.Score,
			profile: prof,
			season:  f.Season,
		}
		if f.Episode > 0 {
			sf.eps = []int{f.Episode}
		} else if mediaType == "tv" {
			pm := ParseReleaseMeta(label, "")
			if sf.season <= 0 {
				sf.season = pm.BeginSeason
			}
			sf.eps = pm.Episodes
		}
		if hasReadableQualityBaseline(prof) {
			if useFilter && compiledRule != nil {
				ev := compiledRule.Evaluate(subscription.RuleTestSample{
					Title:     label,
					Filename:  label,
					SizeBytes: sz,
					SizeGB:    float64(sz) / math.Pow(1024, 3),
				})
				if ev.Matched {
					sc := ev.Score
					sf.pri = &sc
				}
			} else {
				fp := FallbackPriority(label, "", 0)
				sf.pri = &fp
			}
		}
		return sf
	}

	if inv != nil {
		for sn, eps := range inv.SeasonEpisodes {
			if sn <= 0 {
				continue
			}
			set := st.SeasonEpisodes[sn]
			if set == nil {
				set = make(map[int]struct{})
				st.SeasonEpisodes[sn] = set
			}
			for _, ep := range eps {
				if ep > 0 {
					set[ep] = struct{}{}
				}
			}
			if len(set) > 0 {
				st.SeasonCounts[sn] = len(set)
			} else {
				st.SeasonCounts[sn] = 1
			}
		}

		scored := make([]scoredFile, 0, len(inv.Files))
		for _, f := range inv.Files {
			sf := scoreFile(f)
			if mediaType == "tv" && sf.season > 0 {
				set := st.SeasonEpisodes[sf.season]
				if set == nil {
					set = make(map[int]struct{})
					st.SeasonEpisodes[sf.season] = set
				}
				for _, ep := range sf.eps {
					if ep > 0 {
						set[ep] = struct{}{}
					}
				}
				if len(set) > 0 {
					st.SeasonCounts[sf.season] = len(set)
				} else if st.SeasonCounts[sf.season] == 0 {
					st.SeasonCounts[sf.season] = 1
				}
			}
			scored = append(scored, sf)
		}

		if mediaType == "tv" {
			targetSeason := season
			if targetSeason <= 0 {
				targetSeason = 1
			}
			targetEpSet := make(map[int]struct{}, len(episodes))
			for _, ep := range episodes {
				if ep > 0 {
					targetEpSet[ep] = struct{}{}
				}
			}
			byEpQual := make(map[int]scoredFile)
			byEpRule := make(map[int]scoredFile)
			sameSeason := make([]scoredFile, 0)
			for _, sf := range scored {
				sn := sf.season
				if sn <= 0 {
					sn = 1
				}
				if sn != targetSeason {
					continue
				}
				sameSeason = append(sameSeason, sf)
				for _, ep := range sf.eps {
					if len(targetEpSet) > 0 {
						if _, want := targetEpSet[ep]; !want {
							continue
						}
					}
					if prev, ok := byEpQual[ep]; !ok || sf.upPri > prev.upPri {
						byEpQual[ep] = sf
					}
					if sf.pri != nil {
						if prev, ok := byEpRule[ep]; !ok || prev.pri == nil || *sf.pri > *prev.pri {
							byEpRule[ep] = sf
						}
					}
				}
			}
			if len(targetEpSet) > 0 {
				allFound := true
				for ep := range targetEpSet {
					if _, ok := byEpQual[ep]; !ok {
						allFound = false
						break
					}
				}
				st.Exists = allFound
				if allFound {
					first := true
					allRemux := true
					allReadable := true
					var minQual scoredFile
					allRuleMatched := true
					var minRule *int
					for ep := range targetEpSet {
						q := byEpQual[ep]
						if !hasReadableQualityBaseline(q.profile) {
							allReadable = false
						}
						if first || q.upPri < minQual.upPri {
							minQual = q
							first = false
						}
						if !q.profile.IsRemuxOrDisc {
							allRemux = false
						}
						if r, ok := byEpRule[ep]; ok && r.pri != nil {
							if allRuleMatched && (minRule == nil || *r.pri < *minRule) {
								v := *r.pri
								minRule = &v
							}
						} else {
							allRuleMatched = false
						}
					}
					if allReadable && hasReadableQualityBaseline(minQual.profile) {
						up := minQual.upPri
						pCopy := minQual.profile
						st.UpgradePriority = &up
						st.BestTitle = minQual.title
						st.BestSize = minQual.size
						st.BestProfile = &pCopy
						st.HasRemux = allRemux
						if allRuleMatched && minRule != nil {
							rp := *minRule
							st.Priority = &rp
						}
					}
				} else if eps, ok := st.SeasonEpisodes[targetSeason]; ok && len(eps) > 0 {
					allInSeason := true
					for ep := range targetEpSet {
						if _, ok := eps[ep]; !ok {
							allInSeason = false
							break
						}
					}
					st.Exists = allInSeason
				}
			} else if len(sameSeason) > 0 {
				st.Exists = true
				minQual := sameSeason[0]
				allRemux := true
				allReadable := true
				var minRule *int
				for _, sf := range sameSeason {
					if !hasReadableQualityBaseline(sf.profile) {
						allReadable = false
					}
					if sf.upPri < minQual.upPri {
						minQual = sf
					}
					if !sf.profile.IsRemuxOrDisc {
						allRemux = false
					}
					if sf.pri != nil && (minRule == nil || *sf.pri < *minRule) {
						v := *sf.pri
						minRule = &v
					}
				}
				if allReadable && hasReadableQualityBaseline(minQual.profile) {
					up := minQual.upPri
					pCopy := minQual.profile
					st.UpgradePriority = &up
					st.BestTitle = minQual.title
					st.BestSize = minQual.size
					st.BestProfile = &pCopy
					st.HasRemux = allRemux
					st.Priority = minRule
				}
			} else if eps, ok := st.SeasonEpisodes[targetSeason]; ok && len(eps) > 0 {
				st.Exists = true
			}
		} else {
			// Movie
			relevant := make([]scoredFile, 0, len(scored))
			hasAnyResolution := false
			for _, sf := range scored {
				if sf.profile.ResolutionTier > 0 {
					hasAnyResolution = true
				}
				if policy.MovieDualVersion && (targetSlot == "4k" || targetSlot == "1080p") {
					if sf.profile.ResolutionSlot != targetSlot {
						continue
					}
				}
				relevant = append(relevant, sf)
			}
			if len(relevant) > 0 {
				st.Exists = true
				readable := make([]scoredFile, 0, len(relevant))
				for _, sf := range relevant {
					if hasReadableQualityBaseline(sf.profile) {
						readable = append(readable, sf)
					}
				}
				if len(readable) > 0 {
					bestQ := readable[0]
					var bestR *scoredFile
					for i := range readable {
						sf := readable[i]
						if sf.profile.IsRemuxOrDisc {
							st.HasRemux = true
						}
						if sf.upPri > bestQ.upPri {
							bestQ = sf
						}
						if sf.pri != nil && (bestR == nil || *sf.pri > *bestR.pri) {
							cp := sf
							bestR = &cp
						}
					}
					up := bestQ.upPri
					pCopy := bestQ.profile
					st.UpgradePriority = &up
					st.BestTitle = bestQ.title
					st.BestSize = bestQ.size
					st.BestProfile = &pCopy
					if bestR != nil {
						rp := *bestR.pri
						st.Priority = &rp
					}
				}
			} else if inv.Exists && (len(scored) == 0 || !hasAnyResolution) {
				// Movie exists in library but no file has a known resolution (unknown resolution slot).
				st.Exists = true
			}
		}
	}

	// Fallback to simple LibraryChecker when inspector is absent or returned no files.
	if !st.Exists && inv == nil && s.libraryChecker != nil {
		checkSeason := 0
		if mediaType == "tv" {
			checkSeason = season
			if checkSeason <= 0 {
				checkSeason = 1
			}
		}
		if exists, libTitle, err := s.libraryChecker.IsInLibrary(ctx, mediaType, tmdbID, checkSeason); err == nil && exists {
			st.Exists = true
			st.BestTitle = libTitle
			if mediaType == "tv" && checkSeason > 0 {
				st.SeasonCounts[checkSeason] = 1
			}
		}
		if mediaType == "tv" && checkSeason > 1 && st.SeasonCounts[1] == 0 {
			if hasS1, _, err := s.libraryChecker.IsInLibrary(ctx, "tv", tmdbID, 1); err == nil && hasS1 {
				st.SeasonCounts[1] = 1
			}
		}
	}

	stateCache[mediaKey] = st
	cp := *st
	return &cp
}

func checkPriorSeasonGate(policy QualityWashPolicy, st *libraryState, mediaType string, season int) (bool, string) {
	if !policy.PriorSeasonGate || mediaType != "tv" || season <= 1 {
		return true, ""
	}
	if st != nil && st.SeasonCounts[1] > 0 {
		return true, ""
	}
	return false, fmt.Sprintf("媒体库缺少第 1 季，目标第 %d 季暂不入库", season)
}

// ---------------- Core Mode 1: quality_wash (RssQualitySubscribe v1.2.0) ----------------

func (s *Service) runQualityWashTask(
	ctx context.Context,
	task CustomRSSTask,
	dryRun bool,
	triggerMode string,
	startedAt string,
) (*CustomRSSRunResult, error) {
	policy := task.Policy.Normalized()
	res := &CustomRSSRunResult{
		TaskID:      task.ID,
		TaskName:    task.Name,
		Mode:        task.Mode,
		TriggerMode: triggerMode,
		DryRun:      dryRun,
		Decisions:   []CustomRSSDecision{},
	}
	res.StartedAt = startedAt

	if !dryRun && !policy.WaitNextHit {
		_ = s.store.ClearPendingRecordsForTask(ctx, task.ID)
	}

	records, err := s.store.LoadAllCustomRSSRecordsMap(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	historyRows, err := s.store.LoadNonDryRunHistory(ctx, task.ID)
	if err != nil {
		return nil, err
	}

	skipRecheckItems := make(map[string]struct{})
	seenItems := make(map[string]struct{})
	seenReleaseTitles := make(map[string]struct{})
	for _, h := range historyRows {
		if h.Action == "download_failed" {
			continue
		}
		if h.Action == CustomActionSkipExists || h.Action == CustomActionSkipPriorSeason {
			if h.ItemKey != "" {
				skipRecheckItems[h.ItemKey] = struct{}{}
			}
			continue
		}
		if h.Action == CustomActionDeferred {
			continue
		}
		if h.ItemKey != "" {
			seenItems[h.ItemKey] = struct{}{}
		}
		if nt := normalizeReleaseTitle(h.TorrentTitle); nt != "" {
			seenReleaseTitles[nt] = struct{}{}
		}
	}

	var incRe, excRe *regexp.Regexp
	if task.IncludeRegex != "" {
		incRe, _ = regexp.Compile("(?i)" + task.IncludeRegex)
	}
	if task.ExcludeRegex != "" {
		excRe, _ = regexp.Compile("(?i)" + task.ExcludeRegex)
	}

	movieRule, tvRule := s.loadDefaultCompiledRules(ctx, task.UseFilter)
	allSites, _ := s.store.ListSites(ctx)
	boundSite := resolveTaskBoundSite(task.SiteID, allSites)
	engCfg, _ := s.store.GetConfig(ctx)
	if engCfg == nil {
		engCfg = &EngineConfig{DefaultSavePath: DefaultSavePath, DefaultCategory: DefaultCategory}
	}

	invCache := make(map[string]*LibraryInventory)
	stateCache := make(map[string]*libraryState)
	recogCache := make(map[string]*RecognizedMedia)
	grouped := make(map[string][]*washCandidate)
	groupOrder := make([]string, 0)
	addGroup := func(mk string) {
		if _, ok := grouped[mk]; !ok {
			grouped[mk] = nil
			groupOrder = append(groupOrder, mk)
		}
	}

	type policySkipEntry struct {
		itemKey      string
		releaseKey   string
		torrentTitle string
		sizeBytes    int64
		message      string
	}
	policySkips := make([]policySkipEntry, 0)

	buildCand := func(cand TorrentCandidate, checkSeen bool) *washCandidate {
		title := strings.TrimSpace(cand.Title)
		desc := strings.TrimSpace(cand.Subtitle)
		if title == "" {
			return nil
		}
		itemKey := computeItemKey(title, cand.DownloadURL, cand.GUID)
		if checkSeen {
			if _, ok := seenItems[itemKey]; ok {
				return nil
			}
		}
		combined := strings.TrimSpace(title + " " + desc)
		if incRe != nil && !incRe.MatchString(combined) {
			return nil
		}
		if excRe != nil && excRe.MatchString(combined) {
			return nil
		}
		if task.SizeRange != "" && !matchSizeRange(task.SizeRange, cand.SizeBytes) {
			return nil
		}

		// Hard gate before recognition/pooling
		if hgReason := HardGateCheck(policy, title, desc); hgReason != "" {
			if checkSeen {
				policySkips = append(policySkips, policySkipEntry{
					itemKey:      itemKey,
					releaseKey:   ComputeReleaseKey(title, cand.SizeBytes, cand.DownloadURL, cand.GUID),
					torrentTitle: title,
					sizeBytes:    cand.SizeBytes,
					message:      hgReason,
				})
			}
			return nil
		}

		meta := ParseReleaseMeta(title, desc)
		if meta.QueryTitle == "" {
			return nil
		}

		rec := s.recognizeMediaCached(ctx, meta, recogCache)
		mediaType := meta.MediaType
		var tmdbID int64
		displayBase := meta.QueryTitle
		year := meta.Year
		if rec != nil {
			if rec.MediaType != "" {
				mediaType = rec.MediaType
			}
			tmdbID = rec.TMDBID
			if strings.TrimSpace(rec.Title) != "" {
				displayBase = strings.TrimSpace(rec.Title)
			}
			if rec.Year > 0 {
				year = rec.Year
			}
			NormalizeYearSeason(title, &meta, rec)
		}
		if mediaType == "tv" && meta.BeginSeason <= 0 {
			meta.BeginSeason = 1
		}

		profile := AnalyzeQuality(title, cand.SizeBytes)
		upgradePriority := profile.Score
		targetSlot := ""
		if mediaType == "movie" && policy.MovieDualVersion && (profile.ResolutionSlot == "4k" || profile.ResolutionSlot == "1080p") {
			targetSlot = profile.ResolutionSlot
		}
		mediaKey := buildCustomMediaKey(mediaType, tmdbID, displayBase, meta.BeginSeason, meta.Episodes, policy.MovieDualVersion, targetSlot)

		rule := movieRule
		if mediaType == "tv" {
			rule = tvRule
		}

		var libState *libraryState
		priority := 0
		filterMatched := !task.UseFilter
		upgradeOverride := false

		if task.UseFilter && rule != nil {
			ev := rule.Evaluate(subscription.RuleTestSample{
				Title:     combined,
				Filename:  title,
				SizeBytes: cand.SizeBytes,
				SizeGB:    cand.SizeGB,
			})
			if !ev.Matched {
				// Global hard exclusion check (never bypass disc fragments/gambling spam)
				if isBlockedByGlobalHardRules(title, desc) {
					return nil
				}
				libState = s.inspectLibraryState(ctx, mediaType, tmdbID, meta.BeginSeason, meta.Episodes, targetSlot, policy, rule, task.UseFilter, invCache, stateCache, mediaKey)
				if !libState.Exists || libState.UpgradePriority == nil {
					return nil
				}
				if block := WashPolicyBlockReason(policy, profile, upgradePriority, libState.BestProfile, libState.HasRemux, *libState.UpgradePriority); block != "" {
					return nil
				}
				delta := policy.MinUpgradeDelta
				if delta < 1 {
					delta = 1
				}
				if upgradePriority < *libState.UpgradePriority+delta {
					return nil
				}
				priority = upgradePriority
				upgradeOverride = true
			} else {
				priority = ev.Score
				filterMatched = true
			}
		} else {
			priority = FallbackPriority(title, desc, cand.Seeders)
		}

		if libState == nil {
			libState = s.inspectLibraryState(ctx, mediaType, tmdbID, meta.BeginSeason, meta.Episodes, targetSlot, policy, rule, task.UseFilter, invCache, stateCache, mediaKey)
		}
		priorOK, priorReason := checkPriorSeasonGate(policy, libState, mediaType, meta.BeginSeason)

		displayTitle := displayBase
		if year > 0 {
			displayTitle = fmt.Sprintf("%s (%d)", displayTitle, year)
		}
		if mediaType == "tv" && meta.BeginSeason > 0 {
			if len(meta.Episodes) == 1 {
				displayTitle = fmt.Sprintf("%s S%02dE%02d", displayTitle, meta.BeginSeason, meta.Episodes[0])
			} else if len(meta.Episodes) > 1 {
				displayTitle = fmt.Sprintf("%s S%02dE%02d-E%02d", displayTitle, meta.BeginSeason, meta.Episodes[0], meta.Episodes[len(meta.Episodes)-1])
			} else {
				displayTitle = fmt.Sprintf("%s S%02d", displayTitle, meta.BeginSeason)
			}
		}
		if targetSlot == "4k" {
			displayTitle += " [4K]"
		} else if targetSlot == "1080p" {
			displayTitle += " [1080p]"
		}

		rk := ComputeReleaseKey(title, cand.SizeBytes, cand.DownloadURL, cand.GUID)
		return &washCandidate{
			ItemKey:                itemKey,
			ReleaseKey:             rk,
			MediaKey:               mediaKey,
			ResolutionSlot:         targetSlot,
			QualityScoreVersion:    QualityScoreVersion,
			Profile:                profile,
			DisplayTitle:           displayTitle,
			TorrentTitle:           title,
			Description:            desc,
			Enclosure:              cand.DownloadURL,
			Link:                   cand.GUID,
			MagnetURL:              cand.MagnetURL,
			GUID:                   cand.GUID,
			InfoHash:               cand.InfoHash,
			SizeBytes:              cand.SizeBytes,
			PubDate:                cand.PubDate,
			Priority:               priority,
			UpgradePriority:        upgradePriority,
			FilterMatched:          filterMatched,
			UpgradeOverride:        upgradeOverride,
			Seeders:                cand.Seeders,
			MediaType:              mediaType,
			Year:                   year,
			TMDBID:                 tmdbID,
			Season:                 meta.BeginSeason,
			Episodes:               meta.Episodes,
			SiteID:                 cand.SiteID,
			SiteName:               cand.SiteName,
			Exists:                 libState.Exists,
			LibraryPriority:        libState.Priority,
			LibraryUpgradePriority: libState.UpgradePriority,
			LibraryBestTitle:       libState.BestTitle,
			LibraryBestSize:        libState.BestSize,
			LibraryHasRemux:        libState.HasRemux,
			LibraryBestProfile:     libState.BestProfile,
			PriorSeasonBlocked:     !priorOK,
			PriorSeasonReason:      priorReason,
		}
	}

	for _, rawURL := range task.RSSURLs {
		res.FeedsPolled++
		fetchSite := buildFeedFetchSite(rawURL, task.UseProxy, boundSite, allSites)
		items, fErr := s.FetchSiteRSS(ctx, fetchSite)
		if fErr != nil {
			clean := redactSecretsText(fErr.Error(), rawURL, fetchSite.Cookie, fetchSite.APIKey)
			res.FeedErrors = append(res.FeedErrors, fmt.Sprintf("%s: %s", maskRSSURL(rawURL), clean))
			continue
		}
		res.ItemsFetched += len(items)
		for _, item := range items {
			wc := buildCand(item, true)
			if wc == nil {
				continue
			}
			if nt := normalizeReleaseTitle(wc.TorrentTitle); nt != "" {
				if _, ok := seenReleaseTitles[nt]; ok {
					continue
				}
			}
			addGroup(wc.MediaKey)
			grouped[wc.MediaKey] = append(grouped[wc.MediaKey], wc)
		}
	}

	if policy.WaitNextHit {
		for mk, rec := range records {
			if rec.Pending != nil && len(rec.Pending.Candidates) > 0 {
				addGroup(mk)
			}
		}
	}

	// Emit hard-gate policy_skips
	for _, skip := range policySkips {
		if _, ok := seenItems[skip.itemKey]; ok {
			continue
		}
		nt := normalizeReleaseTitle(skip.torrentTitle)
		if nt != "" {
			if _, ok := seenReleaseTitles[nt]; ok {
				continue
			}
		}
		res.SkippedCount++
		res.Decisions = append(res.Decisions, CustomRSSDecision{
			TorrentTitle: skip.torrentTitle,
			Title:        skip.torrentTitle,
			Action:       CustomActionSkipPolicy,
			Message:      skip.message,
			DryRun:       dryRun,
		})
		_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
			TaskID:       task.ID,
			ItemKey:      skip.itemKey,
			Title:        skip.torrentTitle,
			TorrentTitle: skip.torrentTitle,
			Action:       CustomActionSkipPolicy,
			Message:      skip.message,
			DryRun:       dryRun,
		})
		seenItems[skip.itemKey] = struct{}{}
		if nt != "" {
			seenReleaseTitles[nt] = struct{}{}
		}
	}

	res.MediaGroups = len(groupOrder)
	nowStr := s.nowFn().UTC().Format(time.RFC3339Nano)

	for _, mediaKey := range groupOrder {
		// Migrate legacy single-slot movie records smoothly if dual version is enabled.
		if policy.MovieDualVersion {
			if baseKey, targetSlot, ok := splitMovieSlotKey(mediaKey); ok {
				if _, exists := records[mediaKey]; !exists {
					if legacy, hasLegacy := records[baseKey]; hasLegacy && inferRecordSlot(legacy) == targetSlot {
						migrated := legacy
						migrated.MediaKey = mediaKey
						migrated.Slot = targetSlot
						if migrated.Pending != nil {
							pCopy := *migrated.Pending
							pCopy.MediaKey = mediaKey
							migrated.Pending = &pCopy
						}
						records[mediaKey] = migrated
						delete(records, baseKey)
						if !dryRun {
							_ = s.store.UpsertCustomRSSRecord(ctx, migrated)
							_ = s.store.DeleteCustomRSSRecord(ctx, task.ID, baseKey)
						}
					}
				}
			}
		}

		rssCands := grouped[mediaKey]
		currentCands := dedupeWashCandidatesByRelease(rssCands)

		originalRec, hasOrig := records[mediaKey]
		if !hasOrig && !policy.MovieDualVersion {
			// Fallback to slotted movie record if dual version was turned off.
			if fb, ok := lookupFallbackMovieRecord(records, mediaKey); ok {
				originalRec = fb
				hasOrig = true
			}
		}
		record := originalRec
		if record.TaskID == 0 {
			record.TaskID = task.ID
			record.MediaKey = mediaKey
			record.BestPriority = -1
			record.BestUpgradePriority = -1
			record.QualityScoreVersion = QualityScoreVersion
		}

		pending := record.Pending
		pendingWasPresent := pending != nil && len(pending.Candidates) > 0
		deferActive := policy.WaitNextHit && !recordHasSuccessfulDownload(record)
		if pending != nil && !deferActive {
			record.Pending = nil
			pending = nil
		}

		pendingPoolReady := false
		pendingFallbackReady := false
		pendingPoolSize := 0
		pendingPoolErr := ""
		var best *washCandidate

		rebuildFromPending := func(pool *PendingPool) (*washCandidate, string) {
			if pool == nil || len(pool.Candidates) == 0 {
				return nil, "候选池为空"
			}
			snaps := append([]PendingCandidateSnapshot(nil), pool.Candidates...)
			sort.SliceStable(snaps, func(i, j int) bool {
				a, b := snaps[i], snaps[j]
				return compareRankTuple(a.UpgradePriority, a.Priority, a.Seeders, a.SizeBytes,
					b.UpgradePriority, b.Priority, b.Seeders, b.SizeBytes) > 0
			})
			errs := make([]string, 0, 3)
			for idx, snap := range snaps {
				if strings.TrimSpace(snap.TorrentTitle) == "" {
					errs = append(errs, "候选缺少标题")
					continue
				}
				if strings.TrimSpace(snap.Enclosure) == "" && strings.TrimSpace(snap.Link) == "" {
					errs = append(errs, snap.TorrentTitle+" 缺少下载地址")
					continue
				}
				rawEnc := strings.TrimSpace(snap.Enclosure)
				dlURL, magnetURL := rawEnc, ""
				if strings.HasPrefix(strings.ToLower(rawEnc), "magnet:") {
					dlURL = ""
					magnetURL = rawEnc
				}
				rebuilt := buildCand(TorrentCandidate{
					Title:       snap.TorrentTitle,
					Subtitle:    snap.Description,
					DownloadURL: dlURL,
					MagnetURL:   magnetURL,
					GUID:        snap.Link,
					SizeBytes:   snap.SizeBytes,
					PubDate:     snap.PubDate,
					Seeders:     snap.Seeders,
				}, false)
				if rebuilt == nil {
					errs = append(errs, snap.TorrentTitle+" 未通过当前校验")
					continue
				}
				if rebuilt.MediaKey != mediaKey {
					errs = append(errs, snap.TorrentTitle+" 重新识别后媒体键变化")
					continue
				}
				if idx > 0 {
					return rebuilt, "累计更高候选不可用，改选当前可重建的最高候选"
				}
				return rebuilt, ""
			}
			if len(errs) > 3 {
				errs = errs[:3]
			}
			if len(errs) == 0 {
				return nil, "累计候选均无法重建"
			}
			return nil, strings.Join(errs, "；")
		}

		if deferActive && pending != nil && len(pending.Candidates) > 0 {
			knownRelKeys := make(map[string]struct{}, len(pending.Candidates)*2)
			knownZeroSizeTitles := make(map[string]struct{})
			for _, c := range pending.Candidates {
				if c.ReleaseKey != "" {
					knownRelKeys[c.ReleaseKey] = struct{}{}
				}
				if strings.TrimSpace(c.TorrentTitle) != "" {
					knownRelKeys[ComputeReleaseKey(c.TorrentTitle, c.SizeBytes, c.Enclosure, c.Link)] = struct{}{}
					if c.SizeBytes == 0 {
						if nt := normalizeReleaseTitle(c.TorrentTitle); nt != "" {
							knownZeroSizeTitles[nt] = struct{}{}
						}
					}
				}
			}
			hasNewRel := false
			repeatsPendingRel := false
			for _, c := range rssCands {
				_, known := knownRelKeys[c.ReleaseKey]
				if !known && len(knownZeroSizeTitles) > 0 {
					if nt := normalizeReleaseTitle(c.TorrentTitle); nt != "" {
						_, known = knownZeroSizeTitles[nt]
					}
				}
				if known {
					repeatsPendingRel = true
				} else {
					hasNewRel = true
				}
			}
			wasLegacyPending := pending.SchemaVersion < PendingSchemaVersion
			pending = s.mergePendingPool(pending, currentCands, mediaKey, policy)

			if policy.SameReleaseFallback {
				if wasLegacyPending && pending.State == "waiting" && len(pending.Candidates) == 1 && record.HitCount > 1 {
					inferred := record.HitCount - 1
					if inferred > policy.PendingFallbackRounds-1 {
						inferred = policy.PendingFallbackRounds - 1
					}
					if inferred > pending.Missed {
						pending.Missed = inferred
					}
				}
			} else {
				pending.Missed = 0
			}

			if hasNewRel {
				pending.Missed = 0
			} else if policy.SameReleaseFallback && repeatsPendingRel {
				pending.Missed++
				if pending.Missed > policy.PendingFallbackRounds-1 {
					pending.Missed = policy.PendingFallbackRounds - 1
				}
			}

			pendingPoolSize = len(pending.Candidates)
			if !policy.SameReleaseFallback && pendingPoolSize < 2 && pending.State == "ready" {
				pending.State = "waiting"
			}
			pendingPoolReady = pending.State == "ready"
			pendingFallbackReady = policy.SameReleaseFallback && !pendingPoolReady && pending.Missed >= policy.PendingFallbackRounds-1
			record.Pending = pending

			if pendingPoolReady {
				poolBest := pickBestSnapshot(pending.Candidates)
				if poolBest != nil {
					poolBestCanon := canonicalSnapshotReleaseKey(*poolBest)
					for _, c := range currentCands {
						if c.ReleaseKey == poolBest.ReleaseKey || (poolBestCanon != "" && c.ReleaseKey == poolBestCanon) {
							best = c
							break
						}
					}
				}
				if best == nil {
					best, pendingPoolErr = rebuildFromPending(pending)
				}
			} else if pendingFallbackReady {
				best = pickBestWashCandidate(currentCands)
				if best == nil {
					best, pendingPoolErr = rebuildFromPending(pending)
				}
			} else {
				best = pickBestWashCandidate(currentCands)
			}
		} else {
			best = pickBestWashCandidate(currentCands)
		}

		if best == nil {
			if pending != nil && !dryRun {
				records[mediaKey] = record
				_ = s.store.UpsertCustomRSSRecord(ctx, record)
			}
			continue
		}

		// Compute effective baselines (rescoring v1 records with v2 & isolating skip_exists)
		currentBest := record.BestPriority
		currentUpgradeBest := record.BestUpgradePriority
		if record.BestTorrentTitle != "" && (currentUpgradeBest < 0 || record.QualityScoreVersion != QualityScoreVersion) {
			currentUpgradeBest = QualityPriority(record.BestTorrentTitle, record.BestSizeBytes)
		}
		if record.LastAction == CustomActionSkipExists {
			if best.LibraryPriority != nil {
				currentBest = *best.LibraryPriority
			} else {
				currentBest = -1
			}
			if best.LibraryUpgradePriority != nil {
				currentUpgradeBest = *best.LibraryUpgradePriority
			} else {
				currentUpgradeBest = -1
			}
		}

		effectiveBest := currentBest
		if best.LibraryPriority != nil && *best.LibraryPriority > effectiveBest {
			effectiveBest = *best.LibraryPriority
		}
		effectiveUpgradeBest := currentUpgradeBest
		if best.LibraryUpgradePriority != nil && *best.LibraryUpgradePriority > effectiveUpgradeBest {
			effectiveUpgradeBest = *best.LibraryUpgradePriority
		}

		hasLibraryScored := best.LibraryPriority != nil || best.LibraryUpgradePriority != nil
		hasRecordBaseline := recordHasSuccessfulDownload(record) ||
			(record.LastAction != CustomActionSkipExists &&
				record.LastAction != CustomActionDeferred &&
				record.LastAction != CustomActionSkipPolicy &&
				record.LastAction != CustomActionSkipPriorSeason &&
				record.BestTorrentTitle != "" &&
				(currentBest >= 0 || currentUpgradeBest >= 0))

		var libProf *QualityProfile
		var libTitle string
		var libSize int64
		libRemux := false
		if hasLibraryScored {
			libProf = best.LibraryBestProfile
			libTitle = best.LibraryBestTitle
			libSize = best.LibraryBestSize
			libRemux = best.LibraryHasRemux
		}
		recTitle := ""
		var recSize int64
		if hasRecordBaseline {
			recTitle = record.BestTorrentTitle
			recSize = record.BestSizeBytes
		}
		baselineProfile, baselineHasRemux := EffectiveBaselineProfile(libProf, libTitle, libSize, libRemux, recTitle, recSize)
		hasExistingBaseline := hasLibraryScored || hasRecordBaseline

		washBlockReason := ""
		if hasExistingBaseline {
			washBlockReason = WashPolicyBlockReason(policy, best.Profile, best.UpgradePriority, baselineProfile, baselineHasRemux, effectiveUpgradeBest)
		}

		record.Title = best.DisplayTitle
		record.TMDBID = best.TMDBID
		record.MediaType = best.MediaType
		record.Season = best.Season
		if best.ResolutionSlot != "" {
			record.Slot = best.ResolutionSlot
		}
		record.HitCount += len(currentCands)
		record.UpdatedAt = nowStr
		if record.Extra == nil {
			record.Extra = make(map[string]any)
		}
		record.Extra["last_hit_title"] = best.TorrentTitle
		record.Extra["last_hit_priority"] = best.Priority

		delta := policy.MinUpgradeDelta
		if delta < 1 {
			delta = 1
		}

		shouldDownload := false
		action := CustomActionHit
		reason := ""

		bestFilterMatched, hasBFM := record.Extra["best_filter_matched"].(bool)

		if hgReason := HardGateCheck(policy, best.TorrentTitle, best.Description); hgReason != "" {
			action = CustomActionSkipPolicy
			reason = hgReason
		} else if best.PriorSeasonBlocked {
			action = CustomActionSkipPriorSeason
			reason = best.PriorSeasonReason
			if reason == "" {
				reason = "媒体库缺少第 1 季，目标季暂不入库"
			}
		} else if washBlockReason != "" && (policy.SkipExists || hasRecordBaseline) {
			action = CustomActionSkipLower
			reason = washBlockReason
		} else if best.UpgradeOverride {
			if best.UpgradePriority >= effectiveUpgradeBest+delta {
				shouldDownload = true
				action = CustomActionUpgrade
				reason = fmt.Sprintf("独立画质提升 %d -> %d", effectiveUpgradeBest, best.UpgradePriority)
			} else {
				action = CustomActionSkipLower
				reason = fmt.Sprintf("独立画质未超过当前最优 %d", effectiveUpgradeBest)
			}
		} else if currentBest < 0 {
			if best.LibraryPriority != nil {
				if best.Priority >= *best.LibraryPriority+delta {
					shouldDownload = true
					action = CustomActionUpgrade
					reason = fmt.Sprintf("媒体库质量 %d -> %d", *best.LibraryPriority, best.Priority)
				} else if policy.StrictNoDowngrade && effectiveUpgradeBest >= 0 && best.UpgradePriority >= effectiveUpgradeBest+delta {
					shouldDownload = true
					action = CustomActionUpgrade
					reason = fmt.Sprintf("统一画质提升 %d -> %d", effectiveUpgradeBest, best.UpgradePriority)
				} else if policy.SkipExists {
					action = CustomActionSkipExists
					reason = fmt.Sprintf("媒体库已存在且未超过当前质量 %d", *best.LibraryPriority)
				} else {
					shouldDownload = true
					action = CustomActionFirstDownload
					reason = "首次命中（未启用存在跳过）"
				}
			} else if best.Exists && best.LibraryUpgradePriority != nil {
				if best.UpgradePriority >= effectiveUpgradeBest+delta {
					shouldDownload = true
					action = CustomActionUpgrade
					reason = fmt.Sprintf("独立画质提升 %d -> %d", effectiveUpgradeBest, best.UpgradePriority)
				} else if policy.SkipExists {
					action = CustomActionSkipLower
					reason = fmt.Sprintf("独立画质未超过媒体库 %d（新=%d）", effectiveUpgradeBest, best.UpgradePriority)
				} else {
					shouldDownload = true
					action = CustomActionFirstDownload
					reason = "首次命中（未启用存在跳过）"
				}
			} else if policy.SkipExists && best.Exists {
				action = CustomActionSkipExists
				reason = "媒体库已存在，质量基线不可读，跳过首下"
			} else {
				shouldDownload = true
				action = CustomActionFirstDownload
				reason = "首次命中"
			}
		} else if hasBFM && !bestFilterMatched && currentUpgradeBest >= 0 {
			if best.UpgradePriority >= effectiveUpgradeBest+delta {
				shouldDownload = true
				action = CustomActionUpgrade
				reason = fmt.Sprintf("独立画质提升 %d -> %d", effectiveUpgradeBest, best.UpgradePriority)
			} else {
				action = CustomActionSkipLower
				reason = fmt.Sprintf("独立画质未超过当前最优 %d", effectiveUpgradeBest)
			}
		} else if best.Priority >= effectiveBest+delta {
			shouldDownload = true
			action = CustomActionUpgrade
			reason = fmt.Sprintf("质量提升 %d -> %d", effectiveBest, best.Priority)
		} else if policy.StrictNoDowngrade && effectiveUpgradeBest >= 0 && best.UpgradePriority >= effectiveUpgradeBest+delta {
			shouldDownload = true
			action = CustomActionUpgrade
			reason = fmt.Sprintf("统一画质提升 %d -> %d", effectiveUpgradeBest, best.UpgradePriority)
		} else {
			action = CustomActionSkipLower
			reason = fmt.Sprintf("未超过当前最优 %d（新=%d）", effectiveBest, best.Priority)
		}

		// First-hit wait pool & 3rd-round fallback
		notifyDeferred := false
		deferQuiet := false
		pendingCovered := deferActive && pending != nil && pendingCoveredByLibrary(
			policy, pending, best.LibraryPriority, best.LibraryUpgradePriority,
			func() *QualityProfile {
				if hasLibraryScored {
					return baselineProfile
				}
				return nil
			}(),
			hasLibraryScored && best.LibraryHasRemux,
		)

		if action == CustomActionSkipPolicy {
			// Never defer hard-gate rejected items
		} else if !shouldDownload && (action == CustomActionSkipExists || action == CustomActionSkipLower || action == CustomActionSkipPriorSeason) {
			// Never turn explicit skip decisions back into deferred.
			// Clear stale pending pool when library already exists or covers the pending candidate.
			if action == CustomActionSkipExists || pendingCovered {
				record.Pending = nil
				pending = nil
			}
		} else if pendingCovered {
			record.Pending = nil
			pending = nil
		} else if deferActive && pending != nil {
			if (pendingPoolReady || pendingFallbackReady) && shouldDownload {
				if pendingPoolReady {
					pending.State = "ready"
					reason = fmt.Sprintf("累计 %d 个不同发布，择优下载最高画质；%s", pendingPoolSize, reason)
				} else {
					reason = fmt.Sprintf("同一发布累计命中第 %d 轮，达到 %d 轮上限，直接下载挂起资源；%s",
						pending.Missed+1, policy.PendingFallbackRounds, reason)
				}
				if pendingPoolErr != "" {
					reason = fmt.Sprintf("%s（%s）", reason, pendingPoolErr)
				}
				record.Pending = pending
			} else {
				shouldDownload = false
				action = CustomActionDeferred
				if pendingPoolReady {
					reason = "累计候选当前不可下载，保留候选池等待重试"
					if pendingPoolErr != "" {
						reason = fmt.Sprintf("%s（%s）", reason, pendingPoolErr)
					}
				} else {
					waitTarget := "等待第二个不同发布"
					if policy.SameReleaseFallback {
						waitTarget = fmt.Sprintf("等待第二个不同发布或同一发布第 %d 轮命中", policy.PendingFallbackRounds)
					}
					sz := pendingPoolSize
					if sz == 0 {
						sz = 1
					}
					reason = fmt.Sprintf("已挂起 %d 个发布，%s", sz, waitTarget)
				}
				deferQuiet = pendingWasPresent
			}
		} else if deferActive && pending == nil && shouldDownload {
			relSet := make(map[string]struct{}, len(currentCands))
			for _, c := range currentCands {
				relSet[c.ReleaseKey] = struct{}{}
			}
			if len(relSet) >= 2 {
				reason = fmt.Sprintf("同轮命中 %d 个不同发布，择优下载最高画质；%s", len(relSet), reason)
			} else {
				seedCands := currentCands
				if len(seedCands) == 0 {
					seedCands = []*washCandidate{best}
				}
				pending = s.mergePendingPool(nil, seedCands, mediaKey, policy)
				record.Pending = pending
				pendingPoolSize = len(pending.Candidates)
				shouldDownload = false
				action = CustomActionDeferred
				waitTarget := "等待第二个不同发布"
				if policy.SameReleaseFallback {
					waitTarget = fmt.Sprintf("等待第二个不同发布或同一发布第 %d 轮命中", policy.PendingFallbackRounds)
				}
				reason = fmt.Sprintf("首次命中，已挂起 %d 个发布，%s（当前画质分 %d）", pendingPoolSize, waitTarget, best.UpgradePriority)
				notifyDeferred = true
			}
		}

		deferHold := false
		if shouldDownload {
			if dryRun {
				res.DownloadedCount++
				res.Decisions = append(res.Decisions, CustomRSSDecision{
					MediaKey:        mediaKey,
					Title:           best.DisplayTitle,
					TorrentTitle:    best.TorrentTitle,
					Action:          action,
					Priority:        best.Priority,
					UpgradePriority: best.UpgradePriority,
					ShortQuality:    ShortQualityLabel(best.TorrentTitle, best.SizeBytes),
					Message:         "[演练] " + reason,
					Downloaded:      false,
					DryRun:          true,
				})
				_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
					TaskID:       task.ID,
					ItemKey:      best.ItemKey,
					MediaKey:     mediaKey,
					Title:        best.DisplayTitle,
					TorrentTitle: best.TorrentTitle,
					MediaType:    best.MediaType,
					Year:         best.Year,
					Season:       best.Season,
					TMDBID:       best.TMDBID,
					Action:       action,
					Priority:     best.Priority,
					Message:      "[演练] " + reason,
					DryRun:       true,
				})
				continue
			}

			pushOK, pushErr := s.pushCustomRSSCandidate(ctx, task, engCfg, allSites, boundSite, best)
			if !pushOK {
				// Download failed: do NOT write history, do NOT mark seen, do NOT raise baseline!
				res.FailedCount++
				res.SkippedCount++
				failMsg := "下载失败"
				if pushErr != nil {
					failMsg = redactSecretsText(pushErr.Error(), best.Enclosure, best.MagnetURL, best.Link)
				}
				res.Decisions = append(res.Decisions, CustomRSSDecision{
					MediaKey:        mediaKey,
					Title:           best.DisplayTitle,
					TorrentTitle:    best.TorrentTitle,
					Action:          "download_failed",
					Priority:        best.Priority,
					UpgradePriority: best.UpgradePriority,
					ShortQuality:    ShortQualityLabel(best.TorrentTitle, best.SizeBytes),
					Message:         failMsg,
					Downloaded:      false,
					DryRun:          false,
				})
				if pending != nil {
					pending.State = "ready"
					record.Pending = pending
					record.LastAction = CustomActionDeferred
					record.LastReason = "累计最优下载未成功，保留候选池等待重试"
					records[mediaKey] = record
					_ = s.store.UpsertCustomRSSRecord(ctx, record)
				} else if hasOrig {
					records[mediaKey] = originalRec
				}
				continue
			}

			res.DownloadedCount++
			record.BestPriority = best.Priority
			record.BestUpgradePriority = best.UpgradePriority
			record.BestTorrentTitle = best.TorrentTitle
			record.BestSizeBytes = best.SizeBytes
			record.QualityScoreVersion = QualityScoreVersion
			if best.ResolutionSlot != "" {
				record.Slot = best.ResolutionSlot
			}
			record.DownloadCount++
			record.LastAction = action
			record.LastReason = reason
			record.Extra["best_filter_matched"] = best.FilterMatched

			_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
				TaskID:       task.ID,
				ItemKey:      best.ItemKey,
				MediaKey:     mediaKey,
				Title:        best.DisplayTitle,
				TorrentTitle: best.TorrentTitle,
				MediaType:    best.MediaType,
				Year:         best.Year,
				Season:       best.Season,
				TMDBID:       best.TMDBID,
				Action:       action,
				Priority:     best.Priority,
				Message:      reason,
				DryRun:       false,
			})
			for _, c := range currentCands {
				if c.ItemKey == best.ItemKey {
					continue
				}
				_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
					TaskID:       task.ID,
					ItemKey:      c.ItemKey,
					MediaKey:     mediaKey,
					Title:        c.DisplayTitle,
					TorrentTitle: c.TorrentTitle,
					MediaType:    c.MediaType,
					Year:         c.Year,
					Season:       c.Season,
					TMDBID:       c.TMDBID,
					Action:       CustomActionHitGrouped,
					Priority:     c.Priority,
					Message:      fmt.Sprintf("同轮次优/低质，已择优为：%s", best.TorrentTitle),
					DryRun:       false,
				})
				seenItems[c.ItemKey] = struct{}{}
			}
			if pending != nil {
				curKeys := make(map[string]struct{}, len(currentCands))
				for _, c := range currentCands {
					curKeys[c.ItemKey] = struct{}{}
				}
				for _, snap := range pending.Candidates {
					if compareRankTuple(snap.UpgradePriority, snap.Priority, snap.Seeders, snap.SizeBytes,
						best.UpgradePriority, best.Priority, best.Seeders, best.SizeBytes) > 0 {
						continue
					}
					if snap.ItemKey == "" {
						continue
					}
					seenItems[snap.ItemKey] = struct{}{}
					if snap.ItemKey != best.ItemKey {
						if _, inCur := curKeys[snap.ItemKey]; !inCur {
							_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
								TaskID:       task.ID,
								ItemKey:      snap.ItemKey,
								MediaKey:     mediaKey,
								Title:        record.Title,
								TorrentTitle: snap.TorrentTitle,
								MediaType:    record.MediaType,
								Season:       record.Season,
								TMDBID:       record.TMDBID,
								Action:       CustomActionHitGrouped,
								Priority:     snap.Priority,
								Message:      fmt.Sprintf("累计次优/低质，已择优为：%s", best.TorrentTitle),
								DryRun:       false,
							})
						}
					}
				}
			}
			record.Pending = nil
			seenItems[best.ItemKey] = struct{}{}
			records[mediaKey] = record
			_ = s.store.UpsertCustomRSSRecord(ctx, record)

			res.Decisions = append(res.Decisions, CustomRSSDecision{
				MediaKey:        mediaKey,
				Title:           best.DisplayTitle,
				TorrentTitle:    best.TorrentTitle,
				Action:          action,
				Priority:        best.Priority,
				UpgradePriority: best.UpgradePriority,
				ShortQuality:    ShortQualityLabel(best.TorrentTitle, best.SizeBytes),
				Message:         reason,
				Downloaded:      true,
				DryRun:          false,
			})
			s.notifyCustomRSSHit(ctx, task, policy.Label, best, action, reason, true)
			continue
		}

		// Not downloading
		if action == CustomActionDeferred {
			res.DeferredCount++
		} else {
			res.SkippedCount++
		}
		res.Decisions = append(res.Decisions, CustomRSSDecision{
			MediaKey:        mediaKey,
			Title:           best.DisplayTitle,
			TorrentTitle:    best.TorrentTitle,
			Action:          action,
			Priority:        best.Priority,
			UpgradePriority: best.UpgradePriority,
			ShortQuality:    ShortQualityLabel(best.TorrentTitle, best.SizeBytes),
			Message:         reason,
			Downloaded:      false,
			DryRun:          dryRun,
		})

		if dryRun {
			_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
				TaskID:       task.ID,
				ItemKey:      best.ItemKey,
				MediaKey:     mediaKey,
				Title:        best.DisplayTitle,
				TorrentTitle: best.TorrentTitle,
				MediaType:    best.MediaType,
				Year:         best.Year,
				Season:       best.Season,
				TMDBID:       best.TMDBID,
				Action:       action,
				Priority:     best.Priority,
				Message:      "[演练] " + reason,
				DryRun:       true,
			})
			continue
		}

		if action == CustomActionSkipPolicy {
			_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
				TaskID:       task.ID,
				ItemKey:      best.ItemKey,
				MediaKey:     mediaKey,
				Title:        best.DisplayTitle,
				TorrentTitle: best.TorrentTitle,
				MediaType:    best.MediaType,
				Year:         best.Year,
				Season:       best.Season,
				TMDBID:       best.TMDBID,
				Action:       CustomActionSkipPolicy,
				Priority:     best.Priority,
				Message:      reason,
				DryRun:       false,
			})
			seenItems[best.ItemKey] = struct{}{}
			continue
		}

		record.LastAction = action
		record.LastReason = reason
		_, repeatUnscored := skipRecheckItems[best.ItemKey]
		repeatUnscored = repeatUnscored && (action == CustomActionSkipExists || action == CustomActionSkipPriorSeason)

		// Only persist genuine library quality into baseline; never pollute baseline with skipped RSS candidate.
		if best.LibraryPriority != nil && (currentBest < 0 || *best.LibraryPriority > currentBest) {
			record.BestPriority = *best.LibraryPriority
			if best.LibraryBestTitle != "" {
				record.BestTorrentTitle = best.LibraryBestTitle
			} else if record.BestTorrentTitle == "" {
				record.BestTorrentTitle = "媒体库现有文件"
			}
			record.BestSizeBytes = best.LibraryBestSize
			if best.LibraryUpgradePriority != nil {
				record.BestUpgradePriority = *best.LibraryUpgradePriority
			}
			record.QualityScoreVersion = QualityScoreVersion
			record.Extra["best_filter_matched"] = true
		} else if best.LibraryUpgradePriority != nil && (currentUpgradeBest < 0 || *best.LibraryUpgradePriority > currentUpgradeBest) {
			record.BestUpgradePriority = *best.LibraryUpgradePriority
			if best.LibraryBestTitle != "" {
				record.BestTorrentTitle = best.LibraryBestTitle
				record.BestSizeBytes = best.LibraryBestSize
			}
			record.QualityScoreVersion = QualityScoreVersion
			record.Extra["best_filter_matched"] = best.LibraryPriority != nil
		}

		if !repeatUnscored && !deferQuiet {
			_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
				TaskID:       task.ID,
				ItemKey:      best.ItemKey,
				MediaKey:     mediaKey,
				Title:        best.DisplayTitle,
				TorrentTitle: best.TorrentTitle,
				MediaType:    best.MediaType,
				Year:         best.Year,
				Season:       best.Season,
				TMDBID:       best.TMDBID,
				Action:       action,
				Priority:     best.Priority,
				Message:      reason,
				DryRun:       false,
			})
		}

		if ((action == CustomActionSkipExists || action == CustomActionSkipLower || action == CustomActionSkipPriorSeason) && !repeatUnscored) || notifyDeferred {
			s.notifyCustomRSSHit(ctx, task, policy.Label, best, action, reason, false)
		}

		deferHold = deferActive && pending != nil && action == CustomActionDeferred
		if !deferHold {
			seenItems[best.ItemKey] = struct{}{}
			for _, c := range currentCands {
				if c.ItemKey == best.ItemKey {
					continue
				}
				_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
					TaskID:       task.ID,
					ItemKey:      c.ItemKey,
					MediaKey:     mediaKey,
					Title:        c.DisplayTitle,
					TorrentTitle: c.TorrentTitle,
					MediaType:    c.MediaType,
					Year:         c.Year,
					Season:       c.Season,
					TMDBID:       c.TMDBID,
					Action:       CustomActionHitGrouped,
					Priority:     c.Priority,
					Message:      fmt.Sprintf("同轮次优/低质，已择优为：%s", best.TorrentTitle),
					DryRun:       false,
				})
				seenItems[c.ItemKey] = struct{}{}
			}
		}
		records[mediaKey] = record
		_ = s.store.UpsertCustomRSSRecord(ctx, record)
	}

	if !dryRun {
		_ = s.store.PruneCustomRSSHistory(ctx, task.ID, policy.HistoryLimit)
	}
	return res, nil
}

func lookupFallbackMovieRecord(records map[string]CustomRSSRecord, mediaKey string) (CustomRSSRecord, bool) {
	if _, ok := records[mediaKey]; ok {
		return CustomRSSRecord{}, false
	}
	var best CustomRSSRecord
	found := false
	for _, slot := range []string{"4k", "1080p"} {
		rec, ok := records[mediaKey+":"+slot]
		if !ok {
			continue
		}
		up := rec.BestUpgradePriority
		if rec.BestTorrentTitle != "" {
			up = QualityPriority(rec.BestTorrentTitle, rec.BestSizeBytes)
		}
		if !found {
			best = rec
			found = true
			continue
		}
		bestUp := best.BestUpgradePriority
		if best.BestTorrentTitle != "" {
			bestUp = QualityPriority(best.BestTorrentTitle, best.BestSizeBytes)
		}
		if up > bestUp || (up == bestUp && rec.BestPriority > best.BestPriority) {
			best = rec
		}
	}
	return best, found
}

// ---------------- Core Mode 2: custom_subscribe (RssSubscribe v2.1) ----------------

func (s *Service) runCustomSubscribeTask(
	ctx context.Context,
	task CustomRSSTask,
	dryRun bool,
	triggerMode string,
	startedAt string,
) (*CustomRSSRunResult, error) {
	res := &CustomRSSRunResult{
		TaskID:      task.ID,
		TaskName:    task.Name,
		Mode:        task.Mode,
		TriggerMode: triggerMode,
		DryRun:      dryRun,
		Decisions:   []CustomRSSDecision{},
		StartedAt:   startedAt,
	}

	var incRe, excRe *regexp.Regexp
	if task.IncludeRegex != "" {
		incRe, _ = regexp.Compile("(?i)" + task.IncludeRegex)
	}
	if task.ExcludeRegex != "" {
		excRe, _ = regexp.Compile("(?i)" + task.ExcludeRegex)
	}

	movieRule, tvRule := s.loadDefaultCompiledRules(ctx, task.UseFilter)
	allSites, _ := s.store.ListSites(ctx)
	boundSite := resolveTaskBoundSite(task.SiteID, allSites)
	engCfg, _ := s.store.GetConfig(ctx)
	if engCfg == nil {
		engCfg = &EngineConfig{DefaultSavePath: DefaultSavePath, DefaultCategory: DefaultCategory}
	}

	invCache := make(map[string]*LibraryInventory)
	stateCache := make(map[string]*libraryState)
	recogCache := make(map[string]*RecognizedMedia)
	seenThisRun := make(map[string]struct{})
	var existingSubs []subscription.ContentSubscription
	if task.Action == CustomRSSActionSubscribe && s.subSvc != nil {
		if list, err := s.subSvc.ListActiveContents(ctx); err == nil {
			existingSubs = list
		}
	}

	for _, rawURL := range task.RSSURLs {
		res.FeedsPolled++
		fetchSite := buildFeedFetchSite(rawURL, task.UseProxy, boundSite, allSites)
		items, fErr := s.FetchSiteRSS(ctx, fetchSite)
		if fErr != nil {
			clean := redactSecretsText(fErr.Error(), rawURL, fetchSite.Cookie, fetchSite.APIKey)
			res.FeedErrors = append(res.FeedErrors, fmt.Sprintf("%s: %s", maskRSSURL(rawURL), clean))
			continue
		}
		res.ItemsFetched += len(items)

		for _, item := range items {
			title := strings.TrimSpace(item.Title)
			desc := strings.TrimSpace(item.Subtitle)
			if title == "" {
				continue
			}

			// Stable dedupe key for custom_subscribe: normalized title (matching MP RssSubscribe key=title)
			// plus fallback to GUID/infohash when title is ambiguous.
			itemKey := strings.TrimSpace(title)
			if _, dupRun := seenThisRun[itemKey]; dupRun {
				continue
			}
			if seenDB, err := s.store.HasCustomRSSHistoryItemKey(ctx, task.ID, itemKey); err == nil && seenDB {
				continue
			}

			combined := strings.TrimSpace(title + " " + desc)
			if incRe != nil && !incRe.MatchString(combined) {
				res.SkippedCount++
				continue
			}
			if excRe != nil && excRe.MatchString(combined) {
				res.SkippedCount++
				continue
			}
			if task.SizeRange != "" && !matchSizeRange(task.SizeRange, item.SizeBytes) {
				res.SkippedCount++
				continue
			}

			meta := ParseReleaseMeta(title, desc)
			if meta.QueryTitle == "" {
				res.SkippedCount++
				continue
			}
			rec := s.recognizeMediaCached(ctx, meta, recogCache)
			mediaType := meta.MediaType
			var tmdbID int64
			displayTitle := meta.QueryTitle
			origTitle := ""
			posterPath := ""
			overview := ""
			year := meta.Year
			if rec != nil {
				if rec.MediaType != "" {
					mediaType = rec.MediaType
				}
				tmdbID = rec.TMDBID
				if rec.Title != "" {
					displayTitle = rec.Title
				}
				origTitle = rec.OriginalTitle
				posterPath = rec.PosterPath
				overview = rec.Overview
				if rec.Year > 0 {
					year = rec.Year
				}
				NormalizeYearSeason(title, &meta, rec)
			}
			if mediaType == "tv" && meta.BeginSeason <= 0 {
				meta.BeginSeason = 1
			}

			rule := movieRule
			if mediaType == "tv" {
				rule = tvRule
			}
			ruleScore := 0
			if task.UseFilter && rule != nil {
				ev := rule.Evaluate(subscription.RuleTestSample{
					Title:     combined,
					Filename:  title,
					SizeBytes: item.SizeBytes,
					SizeGB:    item.SizeGB,
				})
				if !ev.Matched {
					res.SkippedCount++
					res.Decisions = append(res.Decisions, CustomRSSDecision{
						Title:        displayTitle,
						TorrentTitle: title,
						Action:       CustomActionSkipPolicy,
						Message:      "不匹配订阅优先级规则: " + ev.RejectReason,
						DryRun:       dryRun,
					})
					continue
				}
				ruleScore = ev.Score
			}

			mediaKey := buildCustomMediaKey(mediaType, tmdbID, displayTitle, meta.BeginSeason, meta.Episodes, false, "")
			res.MediaGroups++

			// Media library existence check (1:1 RssSubscribe v2.1)
			libState := s.inspectLibraryState(ctx, mediaType, tmdbID, meta.BeginSeason, meta.Episodes, "", DefaultQualityWashPolicy(), rule, task.UseFilter, invCache, stateCache, mediaKey)
			if libState.Exists {
				res.SkippedCount++
				msg := fmt.Sprintf("%s 已存在于媒体库，跳过", displayTitle)
				res.Decisions = append(res.Decisions, CustomRSSDecision{
					MediaKey:     mediaKey,
					Title:        displayTitle,
					TorrentTitle: title,
					Action:       CustomActionSkipExists,
					Message:      msg,
					DryRun:       dryRun,
				})
				if dryRun {
					_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
						TaskID:       task.ID,
						ItemKey:      itemKey,
						MediaKey:     mediaKey,
						Title:        displayTitle,
						TorrentTitle: title,
						MediaType:    mediaType,
						Year:         year,
						Season:       meta.BeginSeason,
						TMDBID:       tmdbID,
						Action:       CustomActionSkipExists,
						Message:      "[演练] " + msg,
						DryRun:       true,
					})
				}
				continue
			}

			if task.Action == CustomRSSActionSubscribe {
				if isAlreadySubscribed(existingSubs, mediaType, tmdbID, displayTitle, meta.BeginSeason) {
					res.SkippedCount++
					msg := fmt.Sprintf("%s 正在订阅中，跳过", displayTitle)
					res.Decisions = append(res.Decisions, CustomRSSDecision{
						MediaKey:     mediaKey,
						Title:        displayTitle,
						TorrentTitle: title,
						Action:       CustomActionSkipDuplicate,
						Message:      msg,
						DryRun:       dryRun,
					})
					continue
				}
				if dryRun {
					res.SubscribedCount++
					seenThisRun[itemKey] = struct{}{}
					msg := fmt.Sprintf("[演练] 将添加内容订阅：%s", displayTitle)
					res.Decisions = append(res.Decisions, CustomRSSDecision{
						MediaKey:     mediaKey,
						Title:        displayTitle,
						TorrentTitle: title,
						Action:       CustomActionSubscribe,
						Priority:     ruleScore,
						Message:      msg,
						Subscribed:   false,
						DryRun:       true,
					})
					_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
						TaskID:       task.ID,
						ItemKey:      itemKey,
						MediaKey:     mediaKey,
						Title:        displayTitle,
						TorrentTitle: title,
						MediaType:    mediaType,
						Year:         year,
						Season:       meta.BeginSeason,
						TMDBID:       tmdbID,
						Action:       CustomActionSubscribe,
						Priority:     ruleScore,
						Message:      msg,
						DryRun:       true,
					})
					continue
				}
				if s.subSvc == nil {
					res.FailedCount++
					continue
				}
				enabled := true
				createdSub, cErr := s.subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
					Title:         displayTitle,
					OriginalTitle: origTitle,
					PosterPath:    posterPath,
					Overview:      overview,
					MediaType:     mediaType,
					TMDBID:        subscription.FlexInt(tmdbID),
					Season:        subscription.FlexInt(meta.BeginSeason),
					Year:          subscription.FlexInt(year),
					SourceTag:     "manual",
					Enabled:       &enabled,
					Status:        "active",
				})
				if cErr != nil {
					if errors.Is(cErr, subscription.ErrDuplicate) {
						res.SkippedCount++
						continue
					}
					res.FailedCount++
					res.Decisions = append(res.Decisions, CustomRSSDecision{
						MediaKey:     mediaKey,
						Title:        displayTitle,
						TorrentTitle: title,
						Action:       "subscribe_failed",
						Message:      cErr.Error(),
						DryRun:       false,
					})
					continue
				}
				if createdSub != nil {
					existingSubs = append(existingSubs, *createdSub)
				}
				res.SubscribedCount++
				seenThisRun[itemKey] = struct{}{}
				msg := fmt.Sprintf("已添加订阅：%s", displayTitle)
				_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
					TaskID:       task.ID,
					ItemKey:      itemKey,
					MediaKey:     mediaKey,
					Title:        displayTitle,
					TorrentTitle: title,
					MediaType:    mediaType,
					Year:         year,
					Season:       meta.BeginSeason,
					TMDBID:       tmdbID,
					Action:       CustomActionSubscribe,
					Priority:     ruleScore,
					Message:      msg,
					DryRun:       false,
				})
				res.Decisions = append(res.Decisions, CustomRSSDecision{
					MediaKey:     mediaKey,
					Title:        displayTitle,
					TorrentTitle: title,
					Action:       CustomActionSubscribe,
					Priority:     ruleScore,
					Message:      msg,
					Subscribed:   true,
					DryRun:       false,
				})
				if task.NotifyEnabled && s.customRSSNotifier != nil {
					_ = s.customRSSNotifier.SendCustomRSSNotice(ctx, fmt.Sprintf("【自定义订阅】%s", displayTitle), fmt.Sprintf("任务：%s\n动作：自动添加订阅\n种子：%s", task.Name, title), false)
				}
				continue
			}

			// action == "download"
			wc := &washCandidate{
				ItemKey:         itemKey,
				MediaKey:        mediaKey,
				DisplayTitle:    displayTitle,
				TorrentTitle:    title,
				Description:     desc,
				Enclosure:       item.DownloadURL,
				Link:            item.GUID,
				MagnetURL:       item.MagnetURL,
				GUID:            item.GUID,
				InfoHash:        item.InfoHash,
				SizeBytes:       item.SizeBytes,
				Priority:        ruleScore,
				UpgradePriority: QualityPriority(title, item.SizeBytes),
				MediaType:       mediaType,
				Year:            year,
				TMDBID:          tmdbID,
				Season:          meta.BeginSeason,
				Episodes:        meta.Episodes,
				SiteID:          item.SiteID,
				SiteName:        item.SiteName,
			}
			if dryRun {
				res.DownloadedCount++
				seenThisRun[itemKey] = struct{}{}
				msg := fmt.Sprintf("[演练] 将推送下载：%s", title)
				res.Decisions = append(res.Decisions, CustomRSSDecision{
					MediaKey:        mediaKey,
					Title:           displayTitle,
					TorrentTitle:    title,
					Action:          CustomActionDownload,
					Priority:        ruleScore,
					UpgradePriority: wc.UpgradePriority,
					ShortQuality:    ShortQualityLabel(title, item.SizeBytes),
					Message:         msg,
					Downloaded:      false,
					DryRun:          true,
				})
				_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
					TaskID:       task.ID,
					ItemKey:      itemKey,
					MediaKey:     mediaKey,
					Title:        displayTitle,
					TorrentTitle: title,
					MediaType:    mediaType,
					Year:         year,
					Season:       meta.BeginSeason,
					TMDBID:       tmdbID,
					Action:       CustomActionDownload,
					Priority:     ruleScore,
					Message:      msg,
					DryRun:       true,
				})
				continue
			}

			ok, pErr := s.pushCustomRSSCandidate(ctx, task, engCfg, allSites, boundSite, wc)
			if !ok {
				res.FailedCount++
				failMsg := "下载失败"
				if pErr != nil {
					failMsg = redactSecretsText(pErr.Error(), item.DownloadURL, item.MagnetURL, item.GUID)
				}
				res.Decisions = append(res.Decisions, CustomRSSDecision{
					MediaKey:     mediaKey,
					Title:        displayTitle,
					TorrentTitle: title,
					Action:       "download_failed",
					Message:      failMsg,
					DryRun:       false,
				})
				continue
			}

			res.DownloadedCount++
			seenThisRun[itemKey] = struct{}{}
			msg := fmt.Sprintf("已推送下载：%s", displayTitle)
			_, _ = s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
				TaskID:       task.ID,
				ItemKey:      itemKey,
				MediaKey:     mediaKey,
				Title:        displayTitle,
				TorrentTitle: title,
				MediaType:    mediaType,
				Year:         year,
				Season:       meta.BeginSeason,
				TMDBID:       tmdbID,
				Action:       CustomActionDownload,
				Priority:     ruleScore,
				Message:      msg,
				DryRun:       false,
			})
			res.Decisions = append(res.Decisions, CustomRSSDecision{
				MediaKey:        mediaKey,
				Title:           displayTitle,
				TorrentTitle:    title,
				Action:          CustomActionDownload,
				Priority:        ruleScore,
				UpgradePriority: wc.UpgradePriority,
				ShortQuality:    ShortQualityLabel(title, item.SizeBytes),
				Message:         msg,
				Downloaded:      true,
				DryRun:          false,
			})
			s.notifyCustomRSSHit(ctx, task, task.Name, wc, CustomActionDownload, msg, true)
		}
	}
	if !dryRun {
		keep := task.Policy.Normalized().HistoryLimit
		if keep < 2000 {
			keep = 2000
		}
		_ = s.store.PruneCustomRSSHistory(ctx, task.ID, keep)
	}
	return res, nil
}

// ---------------- MP State Import (plugindata JSON) ----------------

// ImportCustomRSSMPState idempotently imports MoviePilot RssQualitySubscribe/RssSubscribe
// plugindata (records map + history list), preserving pending pools & quality baselines.
func (s *Service) ImportCustomRSSMPState(ctx context.Context, taskID int64, req CustomRSSImportMPStateRequest) (*CustomRSSImportMPStateResult, error) {
	task, err := s.store.GetCustomRSSTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	maxItemKeys := task.Policy.Normalized().PendingMaxItemKeys
	res := &CustomRSSImportMPStateResult{TaskID: taskID}

	existingRecs, err := s.store.LoadAllCustomRSSRecordsMap(ctx, taskID)
	if err != nil {
		return nil, err
	}

	for rawKey, rawVal := range req.Records {
		var obj map[string]any
		if err := json.Unmarshal(rawVal, &obj); err != nil || obj == nil {
			res.RecordsSkipped++
			continue
		}
		if s, ok := obj["last_action"].(string); ok && s == "download_failed" {
			res.RecordsSkipped++
			continue
		}

		origKey := strings.TrimSpace(rawKey)
		if mk, ok := obj["media_key"].(string); ok && strings.TrimSpace(mk) != "" {
			origKey = strings.TrimSpace(mk)
		}
		canonicalKey, mt, tmdbID, season, slot := canonicalizeMPMediaKey(origKey, obj)
		if canonicalKey == "" {
			res.RecordsSkipped++
			continue
		}

		rec := CustomRSSRecord{
			TaskID:              taskID,
			MediaKey:            canonicalKey,
			Title:               strVal(obj["title"]),
			TMDBID:              tmdbID,
			MediaType:           mt,
			Season:              season,
			Slot:                slot,
			QualityScoreVersion: anyToInt(obj["quality_score_version"], 1),
			BestPriority:        priorityVal(obj["best_priority"], -1),
			BestUpgradePriority: priorityVal(obj["best_upgrade_priority"], -1),
			BestTorrentTitle:    strVal(obj["best_torrent_title"]),
			BestSizeBytes:       anyToInt64(obj["best_size"], 0),
			LastAction:          strVal(obj["last_action"]),
			HitCount:            anyToInt(obj["hit_count"], 0),
			DownloadCount:       anyToInt(obj["download_count"], 0),
			LastReason:          strVal(obj["last_reason"]),
			UpdatedAt:           strVal(obj["updated_at"]),
			Extra:               make(map[string]any),
		}
		if rec.BestSizeBytes == 0 {
			rec.BestSizeBytes = anyToInt64(obj["best_size_bytes"], 0)
		}
		if rec.Title == "" {
			rec.Title = canonicalKey
		}
		if origKey != canonicalKey {
			rec.Extra["mp_media_key"] = origKey
		}
		for k, v := range obj {
			if k == "pending" || k == "best_enclosure" {
				continue
			}
			rec.Extra[k] = v
		}
		rec.Extra = sanitizeRecordExtra(rec.Extra)
		if rawPending, ok := obj["pending"]; ok && rawPending != nil {
			if b, mErr := json.Marshal(rawPending); mErr == nil {
				rec.Pending = normalizeImportedPendingPool(parseMPPending(b, canonicalKey), canonicalKey, maxItemKeys)
			}
		}

		// Idempotent merge: skip if identical record already exists with same normalized pending keys.
		if prev, exists := existingRecs[canonicalKey]; exists {
			if prev.BestTorrentTitle == rec.BestTorrentTitle &&
				prev.BestUpgradePriority == rec.BestUpgradePriority &&
				prev.LastAction == rec.LastAction &&
				pendingPoolsEquivalent(prev.Pending, rec.Pending) {
				res.RecordsSkipped++
				continue
			}
		}

		if err := s.store.UpsertCustomRSSRecord(ctx, rec); err != nil {
			return nil, err
		}
		existingRecs[canonicalKey] = rec
		res.RecordsImported++
	}

	// Import history idempotently by (item_key, action, torrent_title)
	existingHist, err := s.store.LoadNonDryRunHistory(ctx, taskID)
	if err != nil {
		return nil, err
	}
	seenHist := make(map[string]struct{}, len(existingHist))
	for _, h := range existingHist {
		seenHist[h.ItemKey+"|"+h.Action+"|"+h.TorrentTitle] = struct{}{}
	}

	for _, rawItem := range req.History {
		var obj map[string]any
		if err := json.Unmarshal(rawItem, &obj); err != nil || obj == nil {
			res.HistorySkipped++
			continue
		}
		action := strVal(obj["action"])
		if action == "download_failed" {
			res.HistorySkipped++
			continue
		}
		if action == "" {
			action = CustomActionHit
		}
		torrentTitle := strVal(obj["torrent_title"])
		title := strVal(obj["title"])
		itemKey := strVal(obj["item_key"])
		if itemKey == "" {
			itemKey = strVal(obj["key"])
		}
		if itemKey == "" {
			itemKey = torrentTitle
		}
		if itemKey == "" {
			itemKey = title
		}
		if itemKey == "" {
			res.HistorySkipped++
			continue
		}
		dedupeKey := itemKey + "|" + action + "|" + torrentTitle
		if _, dup := seenHist[dedupeKey]; dup {
			res.HistorySkipped++
			continue
		}

		mkRaw := strVal(obj["media_key"])
		canonicalMK, mt, tmdbID, season, _ := canonicalizeMPMediaKey(mkRaw, obj)
		if tmdbID == 0 {
			tmdbID = anyToInt64(obj["tmdbid"], anyToInt64(obj["tmdb_id"], 0))
		}
		if mt == "" {
			mt = normalizeMPMediaType(strVal(obj["type"]))
		}
		createdAt := strVal(obj["time"])
		if createdAt == "" {
			createdAt = strVal(obj["created_at"])
		}

		if _, err := s.store.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
			TaskID:       taskID,
			ItemKey:      itemKey,
			MediaKey:     canonicalMK,
			Title:        title,
			TorrentTitle: torrentTitle,
			MediaType:    mt,
			Year:         anyToInt(obj["year"], 0),
			Season:       season,
			TMDBID:       tmdbID,
			Action:       action,
			Priority:     anyToInt(obj["priority"], 0),
			Message:      strVal(obj["message"]),
			DryRun:       false,
			CreatedAt:    createdAt,
		}); err != nil {
			return nil, err
		}
		seenHist[dedupeKey] = struct{}{}
		res.HistoryImported++
	}

	return res, nil
}

func canonicalizeMPMediaKey(rawKey string, obj map[string]any) (mediaKey, mediaType string, tmdbID int64, season int, slot string) {
	k := strings.TrimSpace(rawKey)
	if k == "" {
		return "", "", 0, 0, ""
	}
	tmdbID = anyToInt64(obj["tmdbid"], anyToInt64(obj["tmdb_id"], 0))
	mediaType = normalizeMPMediaType(strVal(obj["type"]))
	slot = strings.ToLower(strings.TrimSpace(strVal(obj["resolution_slot"])))

	// Already canonical (movie:tmdb:... or tv:tmdb:...)
	if strings.HasPrefix(k, "movie:") || strings.HasPrefix(k, "tv:") {
		parts := strings.Split(k, ":")
		if mediaType == "" {
			mediaType = parts[0]
		}
		if len(parts) >= 3 && parts[1] == "tmdb" && tmdbID == 0 {
			tmdbID, _ = strconv.ParseInt(parts[2], 10, 64)
		}
		if strings.HasSuffix(k, ":4k") {
			slot = "4k"
		} else if strings.HasSuffix(k, ":1080p") {
			slot = "1080p"
		}
		for _, p := range parts {
			if strings.HasPrefix(strings.ToUpper(p), "S") {
				if n, err := strconv.Atoi(p[1:]); err == nil && n > 0 {
					season = n
				}
			}
		}
		return k, mediaType, tmdbID, season, slot
	}

	// MoviePilot format: "电影:123:4k", "电影:123", "电视剧:456:S01:E02", "电视剧:456:S01:ALL"
	parts := strings.Split(k, ":")
	if len(parts) >= 2 {
		mt := normalizeMPMediaType(parts[0])
		if mt != "" {
			mediaType = mt
		}
		if id, err := strconv.ParseInt(parts[1], 10, 64); err == nil && id > 0 {
			tmdbID = id
		}
		if mediaType == "movie" && tmdbID > 0 {
			if len(parts) >= 3 && (parts[2] == "4k" || parts[2] == "1080p") {
				slot = parts[2]
				return fmt.Sprintf("movie:tmdb:%d:%s", tmdbID, slot), "movie", tmdbID, 0, slot
			}
			return fmt.Sprintf("movie:tmdb:%d", tmdbID), "movie", tmdbID, 0, slot
		}
		if mediaType == "tv" && tmdbID > 0 {
			seasonPart := "S01"
			epPart := "ALL"
			if len(parts) >= 3 && strings.HasPrefix(strings.ToUpper(parts[2]), "S") {
				seasonPart = strings.ToUpper(parts[2])
				if n, err := strconv.Atoi(seasonPart[1:]); err == nil && n > 0 {
					season = n
				}
			}
			if len(parts) >= 4 && parts[3] != "" {
				epPart = strings.ToUpper(parts[3])
			}
			return fmt.Sprintf("tv:tmdb:%d:%s:%s", tmdbID, seasonPart, epPart), "tv", tmdbID, season, ""
		}
	}
	return k, mediaType, tmdbID, season, slot
}

func normalizeMPMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影":
		return "movie"
	case "tv", "series", "电视剧", "剧集":
		return "tv"
	default:
		return ""
	}
}

func parseMPPending(raw []byte, mediaKey string) *PendingPool {
	var p PendingPool
	if err := json.Unmarshal(raw, &p); err == nil && len(p.Candidates) > 0 {
		if p.SchemaVersion == 0 {
			p.SchemaVersion = PendingSchemaVersion
		}
		if p.MediaKey == "" {
			p.MediaKey = mediaKey
		}
		if p.State != "waiting" && p.State != "ready" {
			if len(p.Candidates) >= 2 {
				p.State = "ready"
			} else {
				p.State = "waiting"
			}
		}
		return &p
	}
	// Legacy v1.1.0 single-candidate pending object
	var snap PendingCandidateSnapshot
	if err := json.Unmarshal(raw, &snap); err == nil && (snap.TorrentTitle != "" || snap.ItemKey != "") {
		if snap.ReleaseKey == "" {
			snap.ReleaseKey = ComputeReleaseKey(snap.TorrentTitle, snap.SizeBytes, snap.Enclosure, snap.Link)
		}
		return &PendingPool{
			SchemaVersion:     1,
			MediaKey:          mediaKey,
			State:             "waiting",
			InitialReleaseKey: snap.ReleaseKey,
			Candidates:        []PendingCandidateSnapshot{snap},
		}
	}
	return nil
}

// ---------------- Internal Support Helpers ----------------

func pendingPoolsEquivalent(a, b *PendingPool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.InitialReleaseKey != b.InitialReleaseKey || len(a.Candidates) != len(b.Candidates) {
		return false
	}
	for i := range a.Candidates {
		if a.Candidates[i].ReleaseKey != b.Candidates[i].ReleaseKey ||
			a.Candidates[i].ItemKey != b.Candidates[i].ItemKey {
			return false
		}
	}
	return true
}

func (s *Service) recognizeMediaCached(ctx context.Context, meta ReleaseMeta, cache map[string]*RecognizedMedia) *RecognizedMedia {
	if meta.ExplicitTMDBID > 0 {
		mt := meta.ExplicitMediaType
		if mt == "" {
			mt = meta.MediaType
		}
		cacheKey := fmt.Sprintf("id:%s:%d", mt, meta.ExplicitTMDBID)
		if cached, ok := cache[cacheKey]; ok {
			return cached
		}
		var rec *RecognizedMedia
		if idRec, ok := s.mediaRecognizer.(MediaIDRecognizer); ok && idRec != nil {
			if loaded, err := idRec.RecognizeMediaByID(ctx, mt, meta.ExplicitTMDBID); err == nil && loaded != nil {
				cp := *loaded
				cp.TMDBID = meta.ExplicitTMDBID
				cp.MediaType = mt
				rec = &cp
			}
		}
		if rec == nil {
			// Lock explicit TMDB ID & media type; never fall back to fuzzy title search.
			rec = &RecognizedMedia{
				TMDBID:    meta.ExplicitTMDBID,
				MediaType: mt,
				Year:      meta.Year,
			}
		}
		cache[cacheKey] = rec
		return rec
	}
	if s.mediaRecognizer == nil {
		return nil
	}
	cacheKey := fmt.Sprintf("%s|%s|%d", strings.ToLower(meta.QueryTitle), meta.MediaType, meta.Year)
	if cached, ok := cache[cacheKey]; ok {
		return cached
	}
	rec, err := s.mediaRecognizer.RecognizeMedia(ctx, meta.QueryTitle, meta.MediaType, meta.Year)
	if (err != nil || rec == nil) && meta.AltTitle != "" && meta.AltTitle != meta.QueryTitle {
		rec, _ = s.mediaRecognizer.RecognizeMedia(ctx, meta.AltTitle, meta.MediaType, meta.Year)
	}
	cache[cacheKey] = rec
	return rec
}

func (s *Service) loadDefaultCompiledRules(ctx context.Context, useFilter bool) (movieRule, tvRule *subscription.CompiledRule) {
	if !useFilter || s.subSvc == nil {
		return nil, nil
	}
	tpls, err := s.subSvc.ListRuleTemplates(ctx)
	if err != nil || len(tpls) == 0 {
		return nil, nil
	}
	pick := func(mt string) *subscription.CompiledRule {
		var chosen *subscription.RuleTemplate
		for i := range tpls {
			t := &tpls[i]
			if t.IsDefault && strings.EqualFold(t.MediaType, mt) {
				chosen = t
				break
			}
		}
		if chosen == nil {
			for i := range tpls {
				t := &tpls[i]
				if t.IsDefault && strings.EqualFold(t.MediaType, "all") {
					chosen = t
					break
				}
			}
		}
		if chosen == nil {
			chosen = &tpls[0]
		}
		id := chosen.ID
		cr, err := s.subSvc.CompileRuleRequest(ctx, subscription.RuleCompileRequest{TemplateID: &id})
		if err != nil {
			return nil
		}
		return cr
	}
	return pick("movie"), pick("tv")
}

func isBlockedByGlobalHardRules(title, description string) bool {
	combined := title + " " + description
	if qJunkGamblingRe.MatchString(combined) {
		return true
	}
	lower := strings.ToLower(combined)
	if strings.Contains(lower, "/bdmv/") || strings.Contains(lower, "/video_ts/") || strings.Contains(lower, ".m2ts") {
		return true
	}
	return false
}

func resolveTaskBoundSite(siteID *int64, sites []PTSite) *PTSite {
	if siteID == nil || *siteID <= 0 {
		return nil
	}
	for i := range sites {
		if sites[i].ID == *siteID {
			cp := sites[i]
			return &cp
		}
	}
	return nil
}

func matchSiteByURL(rawURL string, sites []PTSite) *PTSite {
	dom := NormalizeDomain(rawURL)
	if dom == "" {
		return nil
	}
	bareDom := strings.TrimPrefix(dom, "www.")
	for i := range sites {
		sd := NormalizeDomain(sites[i].Domain)
		if sd == "" {
			continue
		}
		if dom == sd || bareDom == sd || strings.HasSuffix(dom, "."+sd) {
			cp := sites[i]
			return &cp
		}
	}
	return nil
}

func buildFeedFetchSite(rawURL string, useProxy bool, boundSite *PTSite, allSites []PTSite) PTSite {
	var base PTSite
	if boundSite != nil {
		base = *boundSite
	} else if matched := matchSiteByURL(rawURL, allSites); matched != nil {
		base = *matched
	} else {
		base = PTSite{
			Name:        NormalizeDomain(rawURL),
			Domain:      NormalizeDomain(rawURL),
			AdapterType: AdapterRSSGeneric,
		}
	}
	base.RSSURL = rawURL
	base.ProxyEnabled = useProxy || base.ProxyEnabled
	return base
}

func (s *Service) pushCustomRSSCandidate(
	ctx context.Context,
	task CustomRSSTask,
	engCfg *EngineConfig,
	allSites []PTSite,
	boundSite *PTSite,
	cand *washCandidate,
) (bool, error) {
	if cand == nil {
		return false, errors.New("空候选")
	}
	var targetSite *PTSite
	if boundSite != nil {
		targetSite = boundSite
	} else if m := matchSiteByURL(cand.Enclosure, allSites); m != nil {
		targetSite = m
	} else if m := matchSiteByURL(cand.Link, allSites); m != nil {
		targetSite = m
	}
	var siteCopy PTSite
	if targetSite != nil {
		siteCopy = *targetSite
		siteCopy.ProxyEnabled = task.UseProxy || siteCopy.ProxyEnabled
		targetSite = &siteCopy
	} else if task.UseProxy {
		siteCopy = PTSite{
			Domain:       NormalizeDomain(firstNonEmpty(cand.Enclosure, cand.Link)),
			ProxyEnabled: true,
		}
		targetSite = &siteCopy
	}

	savePath := strings.TrimSpace(task.SavePath)
	if savePath == "" {
		savePath = engCfg.DefaultSavePath
	}
	if savePath == "" {
		savePath = DefaultSavePath
	}
	category := strings.TrimSpace(task.Category)
	if category == "" {
		category = engCfg.DefaultCategory
	}
	if category == "" {
		category = DefaultCategory
	}

	ep := 0
	if len(cand.Episodes) > 0 {
		ep = cand.Episodes[0]
	}
	dry := false
	pushRes, err := s.dispatchCandidate(ctx, engCfg, targetSite, PushRequest{
		SiteID:      cand.SiteID,
		Title:       cand.TorrentTitle,
		DownloadURL: cand.Enclosure,
		MagnetURL:   cand.MagnetURL,
		GUID:        cand.GUID,
		InfoHash:    cand.InfoHash,
		SizeBytes:   cand.SizeBytes,
		Season:      cand.Season,
		Episode:     ep,
		RuleScore:   cand.Priority,
		ClientID:    task.ClientID,
		SavePath:    savePath,
		Category:    category,
		DryRun:      &dry,
	})
	if err != nil {
		return false, err
	}
	if pushRes == nil || (pushRes.Status != StatusPushed && pushRes.Status != StatusSkippedDuplicate) {
		msg := "下载失败"
		if pushRes != nil && pushRes.Message != "" {
			msg = pushRes.Message
		}
		return false, errors.New(msg)
	}
	return true, nil
}

func (s *Service) notifyCustomRSSHit(ctx context.Context, task CustomRSSTask, label string, cand *washCandidate, action, reason string, downloaded bool) {
	if !task.NotifyEnabled || s.customRSSNotifier == nil || cand == nil {
		return
	}
	actionText := map[string]string{
		CustomActionFirstDownload:   "首次命中并下载",
		CustomActionDownload:        "命中并下载",
		CustomActionDeferred:        "首次命中已挂起，等待下次命中择优",
		CustomActionUpgrade:         "质量提升洗版下载",
		CustomActionSkipExists:      "命中但媒体库已存在",
		CustomActionSkipLower:       "命中但未超过当前最优",
		CustomActionSkipPolicy:      "不符合洗版策略已拦截",
		CustomActionSkipPriorSeason: "命中但媒体库缺少第 1 季，暂不入库",
	}[action]
	if actionText == "" {
		actionText = action
	}
	statusText := "仅记录命中"
	if downloaded {
		statusText = "已发送下载"
	}
	siteName := cand.SiteName
	if siteName == "" {
		siteName = NormalizeDomain(firstNonEmpty(cand.Enclosure, cand.Link))
	}
	if siteName == "" {
		siteName = "未知站点"
	}
	if label == "" {
		label = task.Name
	}
	title := fmt.Sprintf("【%s】%s", label, cand.DisplayTitle)
	body := strings.Join([]string{
		"媒体：" + cand.DisplayTitle,
		"动作：" + actionText,
		"状态：" + statusText,
		"质量：" + ShortQualityLabel(cand.TorrentTitle, cand.SizeBytes),
		fmt.Sprintf("优先级：%d (画质分 %d)", cand.Priority, cand.UpgradePriority),
		"站点：" + siteName,
		"原因：" + reason,
		"种子：" + cand.TorrentTitle,
	}, "\n")
	_ = s.customRSSNotifier.SendCustomRSSNotice(ctx, title, body, downloaded)
}

func isAlreadySubscribed(subs []subscription.ContentSubscription, mediaType string, tmdbID int64, title string, season int) bool {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	normTitle := normalizeMatchKey(title)
	for _, sub := range subs {
		if strings.ToLower(strings.TrimSpace(sub.MediaType)) != mt {
			continue
		}
		if mt == "tv" && season > 0 && sub.Season > 0 && sub.Season != season {
			continue
		}
		if tmdbID > 0 && sub.TMDBID == tmdbID {
			return true
		}
		if normTitle != "" && (normalizeMatchKey(sub.Title) == normTitle || normalizeMatchKey(sub.OriginalTitle) == normTitle) {
			return true
		}
	}
	return false
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	default:
		return ""
	}
}

func anyToInt64(v any, def int64) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
			return i
		}
	}
	return def
}

func priorityVal(v any, def int) int {
	if v == nil {
		return def
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return def
	}
	return anyToInt(v, def)
}
