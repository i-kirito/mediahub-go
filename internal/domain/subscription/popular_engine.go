package subscription

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const defaultFBZChartsCacheTTL = 60 * time.Second

var legacyPopularChartNames = map[string]string{
	"tmdb_trending_movie": "TMDB 热门电影",
	"tmdb_trending_tv":    "TMDB 热门剧集",
	"douban_movie":        "豆瓣热门电影",
	"douban_tv":           "豆瓣热门剧集",
	"bangumi_calendar":    "Bangumi 每日放送",
}

var popularCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

func isTMDBPosterPath(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if safeTMDBSingleFileRe.MatchString(s) {
		return true
	}
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "https://image.tmdb.org/") || strings.HasPrefix(lower, "https://image.tmdb.org:443/")
}

// ValidatePopularCronExpr validates a standard 5-field cron expression for popular scheduling.
func ValidatePopularCronExpr(expr string) error {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil
	}
	if _, err := popularCronParser.Parse(trimmed); err != nil {
		return fmt.Errorf("%w: cron_expr 表达式无效 (%s): %v", ErrInvalidArgument, trimmed, err)
	}
	return nil
}

type popularSourceEntry struct {
	key string
	cfg PopularSourceConfig
}

func orderedPopularSources(s PopularSourcesConfig) []popularSourceEntry {
	if len(s) == 0 {
		return nil
	}
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]popularSourceEntry, 0, len(keys))
	for _, k := range keys {
		out = append(out, popularSourceEntry{key: k, cfg: s[k]})
	}
	return out
}

// ListPopularCharts loads the live FBZ external ranking chart catalog (with short TTL cache
// unless forceRefresh is true) and merges it with saved MediaHub per-chart settings.
// When FBZ is unconfigured or unreachable, it degrades gracefully without falling back to
// hardcoded default charts.
func (s *Service) ListPopularCharts(ctx context.Context, forceRefresh bool) (*PopularChartsCatalog, error) {
	cfg, err := s.store.GetPopularConfig(ctx)
	if err != nil {
		return nil, err
	}

	catalog := &PopularChartsCatalog{
		FBZConfigured: s.fbzRankings != nil && s.fbzRankings.Configured(),
		FBZAvailable:  false,
		LimitMax:      PopularMaxFetchLimit,
		Charts:        []PopularChartEntry{},
		Config:        cfg,
	}
	if !catalog.FBZConfigured {
		catalog.FBZError = ErrFBZNotConfigured.Error()
		return catalog, nil
	}

	ttl := s.fbzChartsCacheTTL
	if ttl <= 0 {
		ttl = defaultFBZChartsCacheTTL
	}
	now := s.nowFn().UTC()

	var rawCharts []FBZRankingChart
	var fetchedAt time.Time
	fromCache := false

	if !forceRefresh {
		s.fbzChartsCacheMu.Lock()
		if s.fbzChartsCacheLoaded && now.Sub(s.fbzChartsCacheAt) < ttl {
			rawCharts = append([]FBZRankingChart(nil), s.fbzChartsCache...)
			fetchedAt = s.fbzChartsCacheAt
			fromCache = true
		}
		s.fbzChartsCacheMu.Unlock()
	}

	if !fromCache {
		fetched, fErr := s.fbzRankings.ListExternalRankingCharts(ctx)
		if fErr != nil {
			cleanErr := redactChartError(fErr, "")
			catalog.FBZError = fmt.Sprintf("获取 FBZ 排行榜失败: %s", cleanErr.Error())
			return catalog, nil
		}
		rawCharts = make([]FBZRankingChart, 0, len(fetched))
		for _, ch := range fetched {
			key := strings.TrimSpace(ch.ChartKey)
			if key == "" {
				continue
			}
			ch.ChartKey = key
			ch.Name = firstNonEmpty(ch.Name, key)
			ch.RawKind = strings.TrimSpace(ch.Kind)
			ch.Kind = NormalizeFBZChartKind(ch.Kind)
			ch.SourcePlugin = strings.TrimSpace(ch.SourcePlugin)
			ch.Description = strings.TrimSpace(ch.Description)
			ch.Icon = strings.TrimSpace(ch.Icon)
			ch.SyncedAt = strings.TrimSpace(ch.SyncedAt)
			rawCharts = append(rawCharts, ch)
		}
		fetchedAt = s.nowFn().UTC()
		s.fbzChartsCacheMu.Lock()
		s.fbzChartsCache = append([]FBZRankingChart(nil), rawCharts...)
		s.fbzChartsCacheAt = fetchedAt
		s.fbzChartsCacheLoaded = true
		s.fbzChartsCacheMu.Unlock()
	}

	entries := make([]PopularChartEntry, 0, len(rawCharts))
	for _, ch := range rawCharts {
		srcCfg, exists := cfg.Sources[ch.ChartKey]
		if !exists {
			srcCfg = PopularSourceConfig{
				Enabled:   false,
				MinRating: 0,
				MinYear:   0,
				MaxItems:  DefaultPopularChartMaxItems,
			}
		} else {
			srcCfg = normalizeSinglePopularSource(srcCfg)
		}
		entries = append(entries, PopularChartEntry{
			FBZRankingChart: ch,
			Config:          srcCfg,
		})
	}

	catalog.FBZAvailable = true
	catalog.Cached = fromCache
	if !fetchedAt.IsZero() {
		catalog.FetchedAt = fetchedAt.UTC().Format(time.RFC3339)
	}
	catalog.Charts = entries
	return catalog, nil
}

// InvalidateFBZChartsCache clears the short-TTL in-memory chart catalog cache.
func (s *Service) InvalidateFBZChartsCache() {
	s.fbzChartsCacheMu.Lock()
	s.fbzChartsCache = nil
	s.fbzChartsCacheAt = time.Time{}
	s.fbzChartsCacheLoaded = false
	s.fbzChartsCacheMu.Unlock()
}

func (s *Service) loadPopularChartNameMap(ctx context.Context) map[string]string {
	s.fbzChartsCacheMu.Lock()
	loaded := s.fbzChartsCacheLoaded
	charts := append([]FBZRankingChart(nil), s.fbzChartsCache...)
	s.fbzChartsCacheMu.Unlock()

	if !loaded && s.fbzRankings != nil && s.fbzRankings.Configured() && (ctx == nil || ctx.Err() == nil) {
		listCtx := ctx
		if listCtx == nil {
			listCtx = context.Background()
		}
		_, _ = s.ListPopularCharts(listCtx, false)
		s.fbzChartsCacheMu.Lock()
		charts = append([]FBZRankingChart(nil), s.fbzChartsCache...)
		s.fbzChartsCacheMu.Unlock()
	}

	chartMap := make(map[string]string, len(charts))
	for _, ch := range charts {
		k := strings.TrimSpace(ch.ChartKey)
		n := strings.TrimSpace(ch.Name)
		if k != "" && n != "" {
			chartMap[k] = n
		}
	}
	return chartMap
}

func resolvePopularSourceNamesWithMap(keys []string, chartMap map[string]string) []string {
	cleaned := dedupeNonEmptyStrings(keys)
	if len(cleaned) == 0 {
		return nil
	}
	out := make([]string, 0, len(cleaned))
	seen := make(map[string]struct{}, len(cleaned))
	for _, key := range cleaned {
		name := ""
		if chartMap != nil {
			name = strings.TrimSpace(chartMap[key])
		}
		if name == "" {
			name = legacyPopularChartNames[key]
		}
		if name == "" {
			name = key
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Service) resolvePopularSourceNames(ctx context.Context, keys []string) []string {
	cleaned := dedupeNonEmptyStrings(keys)
	if len(cleaned) == 0 {
		return nil
	}
	chartMap := s.loadPopularChartNameMap(ctx)
	return resolvePopularSourceNamesWithMap(cleaned, chartMap)
}

// TogglePopularChart atomically persists a single FBZ chart's enabled switch (and optional thresholds).
// When enabling a chart while the global popular scheduler is disabled (and auto_enable_scheduler is not false),
// it automatically enables the global scheduler and triggers a live scheduler reload.
func (s *Service) TogglePopularChart(ctx context.Context, req PopularChartToggleRequest) (*PopularChartToggleResponse, error) {
	key := strings.TrimSpace(req.ChartKey)
	if key == "" {
		return nil, fmt.Errorf("%w: chart_key 不能为空", ErrInvalidArgument)
	}

	s.popularCfgMu.Lock()
	defer s.popularCfgMu.Unlock()

	cfg, err := s.store.GetPopularConfig(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.Sources == nil {
		cfg.Sources = make(PopularSourcesConfig)
	}

	srcCfg, exists := cfg.Sources[key]
	if !exists {
		srcCfg = PopularSourceConfig{
			Enabled:   false,
			MinRating: 0,
			MinYear:   0,
			MaxItems:  DefaultPopularChartMaxItems,
		}
	}
	srcCfg.Enabled = req.Enabled
	if req.MinRating != nil {
		srcCfg.MinRating = *req.MinRating
	}
	if req.MinYear != nil {
		srcCfg.MinYear = *req.MinYear
	}
	if req.MaxItems != nil {
		srcCfg.MaxItems = *req.MaxItems
	}
	srcCfg = normalizeSinglePopularSource(srcCfg)
	cfg.Sources[key] = srcCfg

	autoEnabled := false
	shouldAutoEnable := req.AutoEnableScheduler == nil || *req.AutoEnableScheduler
	if req.Enabled && shouldAutoEnable && !cfg.Enabled {
		cfg.Enabled = true
		autoEnabled = true
	}

	saved, err := s.store.SavePopularConfig(ctx, *cfg)
	if err != nil {
		return nil, err
	}
	s.ReloadPopularScheduler()

	return &PopularChartToggleResponse{
		ChartKey:             key,
		Source:               saved.Sources[key],
		Config:               saved,
		AutoEnabledScheduler: autoEnabled,
	}, nil
}

// SyncFBZPopularCharts triggers upstream FBZ POST /api/rankings/charts/sync,
// invalidates the catalog cache, and returns fresh sync stats + catalog.
func (s *Service) SyncFBZPopularCharts(ctx context.Context) (*PopularChartsSyncResponse, error) {
	if s.fbzRankings == nil || !s.fbzRankings.Configured() {
		return nil, ErrFBZNotConfigured
	}
	syncRes, err := s.fbzRankings.SyncExternalRankingCharts(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrFBZUnavailable, redactChartError(err, "").Error())
	}
	s.InvalidateFBZChartsCache()
	catalog, err := s.ListPopularCharts(ctx, true)
	if err != nil {
		return nil, err
	}
	return &PopularChartsSyncResponse{
		Sync:    syncRes,
		Catalog: catalog,
	}, nil
}

// RunPopularOnce executes one popular-chart evaluation cycle under an in-process single-flight lock.
func (s *Service) RunPopularOnce(ctx context.Context, req PopularRunRequest) (*PopularRun, error) {
	if !s.popularRunning.CompareAndSwap(false, true) {
		return nil, ErrPopularRunInProgress
	}
	defer s.popularRunning.Store(false)

	cfg, err := s.store.GetPopularConfig(ctx)
	if err != nil {
		return nil, err
	}

	dryRun := false
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	triggerMode := strings.TrimSpace(req.TriggerMode)
	if triggerMode == "" {
		triggerMode = "manual"
	}

	runID, startedAt, err := s.store.CreatePopularRun(ctx, triggerMode, dryRun)
	if err != nil {
		return nil, err
	}

	run := PopularRun{
		ID:          runID,
		TriggerMode: triggerMode,
		DryRun:      dryRun,
		Status:      "completed",
		StartedAt:   startedAt,
		Warnings:    []string{},
	}
	items := make([]PopularItem, 0)
	seenInRun := make(map[string]struct{})
	quotaCount := 0
	maxAdd := cfg.MaxAddPerRun
	if maxAdd <= 0 {
		maxAdd = 10
	}

	enabledSources := 0
	failedSources := 0

	for _, entry := range orderedPopularSources(cfg.Sources) {
		if !entry.cfg.Enabled {
			continue
		}
		run.SourceKeys = append(run.SourceKeys, entry.key)
		if ctxErr := ctx.Err(); ctxErr != nil {
			run.Warnings = append(run.Warnings, fmt.Sprintf("执行被取消或超时: %v", ctxErr))
			break
		}
		enabledSources++
		prov := s.findChartProvider(entry.key)
		if prov == nil {
			failedSources++
			run.Warnings = append(run.Warnings, fmt.Sprintf("%s: FBZ 排行榜未配置，无法抓取", entry.key))
			continue
		}
		fetchLimit := clampPopularMaxItems(entry.cfg.MaxItems)
		fetched, fErr := prov.Fetch(ctx, entry.key, fetchLimit)
		if fErr != nil {
			failedSources++
			warn := fmt.Sprintf("%s: %s", entry.key, redactChartError(fErr, "").Error())
			run.Warnings = append(run.Warnings, warn)
			if s.logger != nil {
				s.logger.Warn("popular chart fetch warning", "source", entry.key, "error", redactChartError(fErr, "").Error())
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}

		for _, ci := range fetched {
			if ctxErr := ctx.Err(); ctxErr != nil {
				run.Warnings = append(run.Warnings, fmt.Sprintf("执行被取消或超时: %v", ctxErr))
				break
			}
			run.FetchedCount++
			mt := normalizeMediaType(ci.MediaType)
			season := ci.Season
			if mt == "movie" {
				season = 0
			} else if season <= 0 {
				season = 1
			}

			// 0. R18 / adult safety guard: always skip adult entries before any enrichment or insert.
			if ci.IsAdult {
				pi := PopularItem{
					RunID:     runID,
					Source:    entry.key,
					MediaType: mt,
					TMDBID:    ci.TMDBID,
					Title:     strings.TrimSpace(ci.Title),
					Year:      ci.Year,
					Rating:    ci.Rating,
					Season:    season,
					Decision:  "filtered",
					Reason:    "已拦截 R18 / 成人内容",
					CreatedAt: s.nowFn().UTC().Format(time.RFC3339Nano),
				}
				run.FilteredCount++
				items = append(items, pi)
				continue
			}

			// Optional TMDB enrichment for FBZ items lacking TMDBID (e.g. douban_* / bangumi_today).
			needTMDBEnrich := ci.TMDBID <= 0 && s.tmdbResolver != nil && !(ci.InLibrary && cfg.SkipInLibrary && (entry.cfg.MinYear == 0 || ci.Year > 0))
			if needTMDBEnrich {
				match, mErr := s.tmdbResolver.ResolveByTitle(ctx, ci.Title, mt, ci.Year)
				if (mErr != nil || match == nil || match.TMDBID <= 0) && strings.TrimSpace(ci.OriginalTitle) != "" && !strings.EqualFold(strings.TrimSpace(ci.OriginalTitle), strings.TrimSpace(ci.Title)) {
					match, mErr = s.tmdbResolver.ResolveByTitle(ctx, ci.OriginalTitle, mt, ci.Year)
				}
				if mErr == nil && match != nil && match.TMDBID > 0 {
					ci.TMDBID = match.TMDBID
					if match.MediaType != "" {
						mt = normalizeMediaType(match.MediaType)
						if mt == "movie" {
							season = 0
						} else if season <= 0 {
							season = 1
						}
					}
					if ci.Year == 0 && match.Year > 0 {
						ci.Year = match.Year
					}
					if mp := strings.TrimSpace(match.PosterPath); mp != "" && (strings.TrimSpace(ci.PosterPath) == "" || !isTMDBPosterPath(ci.PosterPath)) {
						ci.PosterPath = mp
					}
					if ci.Overview == "" {
						ci.Overview = match.Overview
					}
				}
			}

			pi := PopularItem{
				RunID:     runID,
				Source:    entry.key,
				MediaType: mt,
				TMDBID:    ci.TMDBID,
				Title:     strings.TrimSpace(ci.Title),
				Year:      ci.Year,
				Rating:    ci.Rating,
				Season:    season,
				CreatedAt: s.nowFn().UTC().Format(time.RFC3339Nano),
			}

			// 1. Threshold filtering (rating / year).
			if entry.cfg.MinRating > 0 && ci.Rating > 0 && ci.Rating < entry.cfg.MinRating {
				pi.Decision = "filtered"
				pi.Reason = fmt.Sprintf("评分 %.1f 低于阈值 %.1f", ci.Rating, entry.cfg.MinRating)
				run.FilteredCount++
				items = append(items, pi)
				continue
			}
			if entry.cfg.MinYear > 0 {
				if ci.Year <= 0 {
					pi.Decision = "filtered"
					pi.Reason = fmt.Sprintf("年份未知，无法满足最早年份阈值 %d", entry.cfg.MinYear)
					run.FilteredCount++
					items = append(items, pi)
					continue
				}
				if ci.Year < entry.cfg.MinYear {
					pi.Decision = "filtered"
					pi.Reason = fmt.Sprintf("年份 %d 早于阈值 %d", ci.Year, entry.cfg.MinYear)
					run.FilteredCount++
					items = append(items, pi)
					continue
				}
			}

			// 2. Intra-run deduplication across multiple charts.
			dedupeKey := chartDedupeKey(mt, ci.TMDBID, season, ci.Title, ci.Year)
			if _, dup := seenInRun[dedupeKey]; dup {
				pi.Decision = "skipped_existing"
				pi.Reason = "本轮其他榜单已收录相同条目"
				run.SkippedExistingCount++
				items = append(items, pi)
				continue
			}
			seenInRun[dedupeKey] = struct{}{}

			// 3. Existing subscription deduplication.
			if cfg.SkipExistingSubscription {
				if dup, dErr := s.store.FindDuplicateContent(ctx, mt, ci.TMDBID, season, ci.Title, ci.Year, 0); dErr == nil && dup != nil {
					pi.Decision = "skipped_existing"
					pi.Reason = fmt.Sprintf("已存在订阅 #%d (%s)", dup.ID, dup.Title)
					subID := dup.ID
					pi.SubscriptionID = &subID
					run.SkippedExistingCount++
					items = append(items, pi)
					continue
				}
			}

			// 4. Emby / FBZ in-library deduplication.
			// Trust FBZ inLibrary=true directly first, and keep MediaHub libraryChecker as fallback.
			if cfg.SkipInLibrary {
				if ci.InLibrary {
					pi.Decision = "skipped_in_library"
					pi.Reason = "FBZ 媒体库已存在该条目"
					run.SkippedLibraryCount++
					items = append(items, pi)
					continue
				}
				if s.libraryChecker != nil && ci.TMDBID > 0 {
					inLib, libTitle, lErr := s.libraryChecker.IsInLibrary(ctx, mt, ci.TMDBID, season)
					if lErr != nil {
						run.Warnings = append(run.Warnings, fmt.Sprintf("库内查重异常 (%s): %s", ci.Title, lErr.Error()))
					} else if inLib {
						pi.Decision = "skipped_in_library"
						if libTitle != "" {
							pi.Reason = fmt.Sprintf("媒体库已存在: %s", libTitle)
						} else {
							pi.Reason = "媒体库已存在该条目"
						}
						run.SkippedLibraryCount++
						items = append(items, pi)
						continue
					}
				}
			}

			// 5. Max-add-per-run quota.
			if quotaCount >= maxAdd {
				pi.Decision = "filtered"
				pi.Reason = fmt.Sprintf("已达单次最大新增上限 (%d)", maxAdd)
				run.FilteredCount++
				items = append(items, pi)
				continue
			}

			// 6. Dry-Run vs Real Insert.
			if dryRun {
				quotaCount++
				pi.Decision = "would_add"
				pi.Reason = "Dry-Run 预演命中，满足自动订阅条件"
				run.WouldAddCount++
				items = append(items, pi)
				continue
			}

			var tplID *int64
			if mt == "tv" {
				tplID = cfg.DefaultTVTemplateID
			} else {
				tplID = cfg.DefaultMovieTemplateID
			}
			created, cErr := s.store.CreateContent(ctx, ContentSubscription{
				Title:              strings.TrimSpace(ci.Title),
				OriginalTitle:      strings.TrimSpace(ci.OriginalTitle),
				MediaType:          mt,
				TMDBID:             ci.TMDBID,
				Year:               ci.Year,
				PosterPath:         strings.TrimSpace(ci.PosterPath),
				Overview:           strings.TrimSpace(ci.Overview),
				Season:             season,
				DownloadedEpisodes: []int{},
				RuleTemplateID:     tplID,
				SourceTag:          "popular",
				Enabled:            true,
				Status:             "active",
			})
			if cErr != nil {
				pi.Decision = "failed"
				pi.Reason = cErr.Error()
				run.FailedCount++
				items = append(items, pi)
				continue
			}

			quotaCount++
			subID := created.ID
			pi.Decision = "added"
			pi.Reason = fmt.Sprintf("已自动创建订阅 #%d", created.ID)
			pi.SubscriptionID = &subID
			run.AddedCount++
			items = append(items, pi)
		}
	}

	if ctx.Err() != nil {
		if run.AddedCount == 0 && run.WouldAddCount == 0 {
			run.Status = "failed"
		} else {
			run.Status = "partial"
		}
		if len(run.Warnings) == 0 {
			run.Warnings = append(run.Warnings, fmt.Sprintf("执行被取消或超时: %v", ctx.Err()))
		}
		run.ErrorMessage = strings.Join(run.Warnings, "; ")
	} else if len(run.Warnings) > 0 {
		run.ErrorMessage = strings.Join(run.Warnings, "; ")
		if enabledSources > 0 && failedSources == enabledSources && run.FetchedCount == 0 {
			run.Status = "failed"
		} else {
			run.Status = "partial"
		}
	}

	// Always finalize the run using a detached live context so cancellation/timeout
	// never leaves a popular_subscription_runs row stuck in "running".
	finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelFinish()
	run.SourceKeys = dedupeNonEmptyStrings(run.SourceKeys)
	run.SourceNames = s.resolvePopularSourceNames(finishCtx, run.SourceKeys)
	if err := s.store.FinishPopularRun(finishCtx, run, items); err != nil {
		return nil, err
	}
	saved, err := s.store.GetPopularRun(finishCtx, runID)
	if err != nil {
		return nil, err
	}
	if len(saved.SourceKeys) == 0 && len(run.SourceKeys) > 0 {
		saved.SourceKeys = append([]string(nil), run.SourceKeys...)
	}
	if len(saved.SourceNames) == 0 && len(run.SourceNames) > 0 {
		saved.SourceNames = append([]string(nil), run.SourceNames...)
	}
	saved.Warnings = run.Warnings
	return saved, nil
}

func (s *Service) findChartProvider(sourceKey string) ChartProvider {
	for _, prov := range s.chartProviders {
		if prov != nil && prov.Supports(sourceKey) {
			return prov
		}
	}
	if s.fbzRankings != nil {
		return &FBZChartProvider{Client: s.fbzRankings}
	}
	return nil
}

func chartDedupeKey(mediaType string, tmdbID int64, season int, title string, year int) string {
	if tmdbID > 0 {
		return fmt.Sprintf("tmdb:%s:%d:%d", mediaType, tmdbID, season)
	}
	return fmt.Sprintf("title:%s:%s:%d:%d", mediaType, NormalizeTitleKey(title), year, season)
}

// ReloadPopularScheduler notifies the running popular-subscription scheduler loop
// to immediately pick up configuration changes without races.
func (s *Service) ReloadPopularScheduler() {
	if s == nil {
		return
	}
	s.schedReloadCount.Add(1)
	if s.schedReloadCh != nil {
		select {
		case s.schedReloadCh <- struct{}{}:
		default:
		}
	}
}

// PopularSchedulerReloadCount returns how many times ReloadPopularScheduler has been triggered.
func (s *Service) PopularSchedulerReloadCount() int64 {
	if s == nil {
		return 0
	}
	return s.schedReloadCount.Load()
}

func shouldResetPopularLastRun(prevEnabled bool, prevCron string, next *PopularConfig) bool {
	if next == nil {
		return false
	}
	return next.CronExpr != prevCron || (next.Enabled && !prevEnabled)
}

func applyPopularSchedulerReload(cfg *PopularConfig, lastRunAt *time.Time, lastEnabled *bool, lastCronExpr *string) bool {
	if cfg == nil {
		return false
	}
	reset := shouldResetPopularLastRun(*lastEnabled, *lastCronExpr, cfg)
	if reset && lastRunAt != nil {
		*lastRunAt = time.Time{}
	}
	*lastCronExpr = cfg.CronExpr
	*lastEnabled = cfg.Enabled
	return reset
}

// StartScheduler starts the background popular-subscription scheduler loop.
// When popular_subscription_configs.enabled is false (the default), it performs no runs.
func (s *Service) StartScheduler(ctx context.Context) {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.schedCancel != nil {
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.schedCancel = cancel
	s.schedDone = make(chan struct{})
	go func() {
		defer close(s.schedDone)
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		var lastRunAt time.Time
		var lastCronExpr string
		var lastEnabled bool
		if initCfg, err := s.store.GetPopularConfig(runCtx); err == nil && initCfg != nil {
			lastCronExpr = initCfg.CronExpr
			lastEnabled = initCfg.Enabled
		}
		for {
			select {
			case <-runCtx.Done():
				return
			case <-s.schedReloadCh:
				cfg, err := s.store.GetPopularConfig(runCtx)
				if err == nil && cfg != nil {
					applyPopularSchedulerReload(cfg, &lastRunAt, &lastEnabled, &lastCronExpr)
					if s.logger != nil {
						s.logger.Info("popular subscription scheduler reloaded",
							"enabled", cfg.Enabled,
							"cron_expr", cfg.CronExpr,
							"interval_minutes", cfg.IntervalMinutes,
						)
					}
				}
			case now := <-ticker.C:
				cfg, err := s.store.GetPopularConfig(runCtx)
				if err == nil && cfg != nil {
					applyPopularSchedulerReload(cfg, &lastRunAt, &lastEnabled, &lastCronExpr)
					s.tickPopularSchedulerWithConfig(runCtx, now.In(time.Local), cfg, &lastRunAt)
				}
			}
		}
	}()
}

// StopScheduler gracefully stops the background popular-subscription scheduler.
func (s *Service) StopScheduler() {
	s.schedMu.Lock()
	cancel := s.schedCancel
	done := s.schedDone
	s.schedCancel = nil
	s.schedDone = nil
	s.schedMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Service) tickPopularScheduler(ctx context.Context, now time.Time, lastRunAt *time.Time) {
	cfg, err := s.store.GetPopularConfig(ctx)
	if err != nil || cfg == nil {
		return
	}
	s.tickPopularSchedulerWithConfig(ctx, now, cfg, lastRunAt)
}

func hasEnabledPopularSource(sources map[string]PopularSourceConfig) bool {
	for _, cfg := range sources {
		if cfg.Enabled {
			return true
		}
	}
	return false
}

func (s *Service) tickPopularSchedulerWithConfig(ctx context.Context, now time.Time, cfg *PopularConfig, lastRunAt *time.Time) {
	if cfg == nil || !cfg.Enabled || !hasEnabledPopularSource(cfg.Sources) {
		return
	}
	interval := time.Duration(cfg.IntervalMinutes) * time.Minute
	if interval <= 0 {
		interval = 6 * time.Hour
	}

	due := false
	cronValid := false
	if expr := strings.TrimSpace(cfg.CronExpr); expr != "" {
		if sched, pErr := popularCronParser.Parse(expr); pErr == nil {
			cronValid = true
			base := *lastRunAt
			if base.IsZero() {
				base = now.Add(-2 * time.Minute)
			}
			next := sched.Next(base)
			if !next.After(now) {
				due = true
			}
		}
	}
	if !due && !cronValid {
		if lastRunAt.IsZero() || now.Sub(*lastRunAt) >= interval {
			due = true
		}
	}
	if !due {
		return
	}

	*lastRunAt = now
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := s.RunPopularOnce(runCtx, PopularRunRequest{TriggerMode: "scheduled"}); err != nil && s.logger != nil {
		s.logger.Warn("scheduled popular subscription run failed", "error", err.Error())
	}
}
