package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
)

type stubFBZRankingsClient struct {
	mu           sync.Mutex
	configured   bool
	charts       []FBZRankingChart
	chartKinds   map[string]string
	itemsByChart map[string][]FBZRankingItem
	listErr      error
	fetchErr     error
	syncErr      error
	syncResult   *FBZRankingSyncResult
	listCalls    int
	fetchCalls   int
	syncCalls    int
	lastLimit    int
}

func (c *stubFBZRankingsClient) Configured() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.configured
}

func (c *stubFBZRankingsClient) ListExternalRankingCharts(_ context.Context) ([]FBZRankingChart, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listCalls++
	if c.listErr != nil {
		return nil, c.listErr
	}
	return append([]FBZRankingChart(nil), c.charts...), nil
}

func (c *stubFBZRankingsClient) FetchExternalRankingChart(_ context.Context, chartKey string, limit int) (string, []FBZRankingItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fetchCalls++
	c.lastLimit = limit
	if c.fetchErr != nil {
		return "", nil, c.fetchErr
	}
	kind := ""
	if c.chartKinds != nil {
		kind = c.chartKinds[chartKey]
	}
	return kind, append([]FBZRankingItem(nil), c.itemsByChart[chartKey]...), nil
}

func (c *stubFBZRankingsClient) SyncExternalRankingCharts(_ context.Context) (*FBZRankingSyncResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.syncCalls++
	if c.syncErr != nil {
		return nil, c.syncErr
	}
	if c.syncResult != nil {
		return c.syncResult, nil
	}
	return &FBZRankingSyncResult{ChartsUpdated: len(c.charts), EntriesWritten: 100}, nil
}

// embyBackedFBZRankingsClient exercises the real emby.HTTPClient over httptest end-to-end.
type embyBackedFBZRankingsClient struct {
	client *emby.HTTPClient
}

func (a *embyBackedFBZRankingsClient) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *embyBackedFBZRankingsClient) ListExternalRankingCharts(ctx context.Context) ([]FBZRankingChart, error) {
	raw, err := a.client.ListExternalRankingCharts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]FBZRankingChart, 0, len(raw))
	for _, ch := range raw {
		out = append(out, FBZRankingChart{
			ChartKey:     ch.ChartKey,
			Name:         ch.Name,
			SourcePlugin: ch.SourcePlugin,
			Description:  ch.Description,
			Kind:         ch.Kind,
			Icon:         ch.Icon,
			ItemCount:    ch.ItemCount,
			SyncedAt:     ch.SyncedAt,
		})
	}
	return out, nil
}

func (a *embyBackedFBZRankingsClient) FetchExternalRankingChart(ctx context.Context, chartKey string, limit int) (string, []FBZRankingItem, error) {
	resp, err := a.client.FetchExternalRankings(ctx, chartKey, limit)
	if err != nil {
		return "", nil, err
	}
	chartKind := ""
	for _, ch := range resp.AvailableCharts {
		if strings.EqualFold(strings.TrimSpace(ch.ChartKey), strings.TrimSpace(chartKey)) {
			chartKind = ch.Kind
			break
		}
	}
	items := make([]FBZRankingItem, 0, len(resp.Items))
	for _, it := range resp.Items {
		items = append(items, FBZRankingItem{
			Rank:          it.Rank,
			ChartRank:     it.ChartRank,
			ID:            string(it.ID),
			LibraryID:     string(it.LibraryID),
			ItemType:      it.ItemType,
			DetailType:    it.DetailType,
			Title:         it.Title,
			OriginalTitle: it.OriginalTitle,
			Year:          int(it.Year),
			Rating:        float64(it.Rating),
			Poster:        it.Poster,
			IsAdult:       it.IsAdult,
			InLibrary:     it.InLibrary,
			TMDBID:        it.ParsedTMDBID(),
			DoubanID:      string(it.DoubanID),
		})
	}
	return chartKind, items, nil
}

func (a *embyBackedFBZRankingsClient) SyncExternalRankingCharts(ctx context.Context) (*FBZRankingSyncResult, error) {
	res, err := a.client.SyncExternalRankingCharts(ctx)
	if err != nil {
		return nil, err
	}
	return &FBZRankingSyncResult{
		ChartsUpdated:  res.ChartsUpdated,
		EntriesWritten: res.EntriesWritten,
	}, nil
}

type countingLibraryChecker struct {
	calls    atomic.Int32
	existing map[int64]string
}

func (c *countingLibraryChecker) IsInLibrary(_ context.Context, _ string, tmdbID int64, _ int) (bool, string, error) {
	c.calls.Add(1)
	title, ok := c.existing[tmdbID]
	return ok, title, nil
}

func TestFBZPopularRankingsEndToEndPitfallsAndSafetyGuards(t *testing.T) {
	const secretToken = "fbz-secret-test-token-2026"
	var gotChartLimits []string
	var doubanEndpointHit atomic.Bool

	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != secretToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.RawQuery, secretToken) || strings.Contains(r.URL.RawQuery, "api_key") {
			t.Errorf("secret leaked into query: %s", r.URL.RawQuery)
		}
		if strings.Contains(r.URL.Path, "douban") {
			doubanEndpointHit.Store(true)
		}

		if r.Method == http.MethodGet && r.URL.Path == "/api/rankings" {
			chart := r.URL.Query().Get("chart")
			available := []map[string]any{
				{
					"chartKey":     "tmdb_movies_hot",
					"name":         "TMDB 热门电影",
					"sourcePlugin": "tmdb",
					"description":  "近期热门影片",
					"kind":         "movie",
					"itemCount":    40,
					"syncedAt":     "2026-12-29T08:00:00Z",
				},
				{
					"chartKey":     "bangumi_today",
					"name":         "Bangumi 今日放送",
					"sourcePlugin": "bangumi",
					"description":  "每日新番更新",
					"kind":         "series",
					"itemCount":    18,
					"syncedAt":     "2026-12-29T08:00:00Z",
				},
			}
			if chart == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tab":             "external",
					"availableCharts": available,
					"items":           []any{},
				})
				return
			}
			gotChartLimits = append(gotChartLimits, chart+":"+r.URL.Query().Get("limit"))
			switch chart {
			case "tmdb_movies_hot":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tab":             "external",
					"chartKey":        chart,
					"availableCharts": available,
					"items": []map[string]any{
						// 1. String tmdbId + movie
						{
							"rank":       1,
							"itemType":   "movie",
							"detailType": "movie",
							"title":      "合成科幻电影A",
							"year":       2026,
							"rating":     8.5,
							"poster":     "/synthPosterA1.jpg",
							"isAdult":    false,
							"inLibrary":  false,
							"tmdbId":     "1457866",
						},
						// 2. Movie chart containing a series item (must become "tv", NOT forced to "movie")
						{
							"rank":       2,
							"itemType":   "series",
							"detailType": "",
							"title":      "混入电影榜的剧集B",
							"year":       2026,
							"rating":     8.7,
							"poster":     "/synthPosterB2.jpg",
							"isAdult":    false,
							"inLibrary":  false,
							"tmdbId":     "2457866",
						},
						// 3. InLibrary=true from FBZ -> directly skipped without calling libraryChecker
						{
							"rank":       3,
							"id":         "fbz-lib-item-3",
							"itemType":   "movie",
							"detailType": "movie",
							"title":      "FBZ库内已有影片C",
							"year":       2025,
							"rating":     8.9,
							"poster":     "/Items/fbz-lib-item-3/Images/Primary",
							"isAdult":    false,
							"inLibrary":  true,
							"tmdbId":     "3457866",
						},
						// 4. R18 / isAdult=true -> MUST be skipped and never created
						{
							"rank":       4,
							"itemType":   "movie",
							"detailType": "movie",
							"title":      "R18内容拦截测试D",
							"year":       2026,
							"rating":     9.5,
							"isAdult":    true,
							"inLibrary":  false,
							"tmdbId":     "4457866",
						},
						// 5. inLibrary=false from FBZ, caught by MediaHub libraryChecker fallback
						{
							"rank":       5,
							"itemType":   "movie",
							"detailType": "movie",
							"title":      "兜底查重命中影片E",
							"year":       2025,
							"rating":     8.2,
							"isAdult":    false,
							"inLibrary":  false,
							"tmdbId":     "5457866",
						},
					},
				})
			case "bangumi_today":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tab":             "external",
					"chartKey":        chart,
					"availableCharts": available,
					"items": []map[string]any{
						// bangumi_today stores Bangumi subject ID ("513878") in doubanId and empty tmdbId!
						// Must NOT treat doubanId as Douban; must resolve via TMDB title+year and upgrade http://lain.bgm.tv poster.
						{
							"rank":       1,
							"itemType":   "",
							"detailType": "",
							"title":      "合成新番测试F",
							"year":       2026,
							"rating":     8.8,
							"poster":     "http://lain.bgm.tv/pic/cover/l/aa/bb/513878_synth.jpg",
							"isAdult":    false,
							"inLibrary":  false,
							"tmdbId":     "",
							"doubanId":   "513878",
						},
					},
				})
			}
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/rankings/charts/sync" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"chartsUpdated":  2,
				"entriesWritten": 58,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fbzSrv.Close()

	embyClient := emby.NewClient(fbzSrv.URL, secretToken, 5*time.Second)
	libChecker := &countingLibraryChecker{
		existing: map[int64]string{5457866: "兜底查重命中影片E"},
	}
	resolver := &stubTMDBResolver{
		matches: map[string]*TMDBMetadataMatch{
			"合成新番测试F": {
				TMDBID:    6457866,
				MediaType: "tv",
				Title:     "合成新番测试F",
				Year:      2026,
			},
		},
	}

	svc, r, _ := newTestService(t,
		WithFBZRankingsClient(&embyBackedFBZRankingsClient{client: embyClient}),
		WithLibraryChecker(libChecker),
		WithTMDBResolver(resolver),
	)
	ctx := context.Background()

	// Verify brand-new DB starts with ZERO hardcoded default sources.
	initCfg, err := svc.GetPopularConfig(ctx)
	if err != nil {
		t.Fatalf("GetPopularConfig: %v", err)
	}
	if len(initCfg.Sources) != 0 {
		t.Fatalf("expected zero default sources on fresh DB, got %+v", initCfg.Sources)
	}

	// Enable both charts via HTTP toggle endpoint with limit > 100 (must clamp to 100!).
	overLimit := 250
	recToggle := doSubReq(t, r, http.MethodPost, "/api/subscription-center/popular/charts/toggle", PopularChartToggleRequest{
		ChartKey: "tmdb_movies_hot",
		Enabled:  true,
		MaxItems: &overLimit,
	})
	if recToggle.Code != http.StatusOK {
		t.Fatalf("toggle tmdb_movies_hot = %d: %s", recToggle.Code, recToggle.Body.String())
	}
	var toggleResp struct {
		Data PopularChartToggleResponse `json:"data"`
	}
	_ = json.Unmarshal(recToggle.Body.Bytes(), &toggleResp)
	if !toggleResp.Data.AutoEnabledScheduler || !toggleResp.Data.Config.Enabled {
		t.Fatalf("enabling first chart must auto-enable global scheduler, got %+v", toggleResp.Data)
	}
	if toggleResp.Data.Source.MaxItems != PopularMaxFetchLimit {
		t.Fatalf("expected max_items clamped to %d, got %d", PopularMaxFetchLimit, toggleResp.Data.Source.MaxItems)
	}

	recToggle2 := doSubReq(t, r, http.MethodPost, "/api/subscription-center/popular/charts/toggle", PopularChartToggleRequest{
		ChartKey: "bangumi_today",
		Enabled:  true,
	})
	if recToggle2.Code != http.StatusOK {
		t.Fatalf("toggle bangumi_today = %d: %s", recToggle2.Code, recToggle2.Body.String())
	}

	// Execute real run
	realRun := false
	run, err := svc.RunPopularOnce(ctx, PopularRunRequest{DryRun: &realRun})
	if err != nil {
		t.Fatalf("RunPopularOnce: %v", err)
	}
	if doubanEndpointHit.Load() {
		t.Fatal("must never query Douban for bangumi_today doubanId")
	}

	// Verify limit=100 was passed for tmdb_movies_hot
	foundClamped := false
	for _, entry := range gotChartLimits {
		if entry == "tmdb_movies_hot:100" {
			foundClamped = true
		}
	}
	if !foundClamped {
		t.Fatalf("expected tmdb_movies_hot requested with limit=100, got %v", gotChartLimits)
	}

	// Expected results:
	// - 合成科幻电影A: added (movie, tmdb=1457866)
	// - 混入电影榜的剧集B: added (tv, tmdb=2457866, season=1)
	// - FBZ库内已有影片C: skipped_in_library (directly via FBZ inLibrary=true)
	// - R18内容拦截测试D: filtered (R18 intercept)
	// - 兜底查重命中影片E: skipped_in_library (fallback libraryChecker)
	// - 合成新番测试F: added (tv via chartKind fallback + TMDB title fallback, tmdb=6457866, https://lain.bgm.tv poster)
	if run.AddedCount != 3 || run.SkippedLibraryCount != 2 || run.FilteredCount != 1 {
		t.Fatalf("unexpected run counts: %+v items=%+v", run, run.Items)
	}

	byTitle := map[string]PopularItem{}
	for _, it := range run.Items {
		byTitle[it.Title] = it
	}
	if byTitle["R18内容拦截测试D"].Decision != "filtered" || !strings.Contains(byTitle["R18内容拦截测试D"].Reason, "R18") {
		t.Fatalf("R18 item must be filtered with R18 reason, got %+v", byTitle["R18内容拦截测试D"])
	}
	if byTitle["FBZ库内已有影片C"].Decision != "skipped_in_library" || !strings.Contains(byTitle["FBZ库内已有影片C"].Reason, "FBZ") {
		t.Fatalf("FBZ inLibrary item must be skipped directly, got %+v", byTitle["FBZ库内已有影片C"])
	}

	listed, err := svc.ListContents(ctx, ContentFilter{PageSize: 20})
	if err != nil {
		t.Fatalf("ListContents: %v", err)
	}
	subsByTitle := map[string]ContentSubscription{}
	for _, sub := range listed.Items {
		subsByTitle[sub.Title] = sub
	}
	if sub := subsByTitle["合成科幻电影A"]; sub.MediaType != "movie" || sub.TMDBID != 1457866 || sub.Season != 0 {
		t.Fatalf("unexpected movie sub: %+v", sub)
	}
	if sub := subsByTitle["混入电影榜的剧集B"]; sub.MediaType != "tv" || sub.TMDBID != 2457866 || sub.Season != 1 {
		t.Fatalf("series item inside movie chart must normalize to tv S01: %+v", sub)
	}
	if sub := subsByTitle["合成新番测试F"]; sub.MediaType != "tv" || sub.TMDBID != 6457866 || sub.Season != 1 || sub.PosterPath != "https://lain.bgm.tv/pic/cover/l/aa/bb/513878_synth.jpg" {
		t.Fatalf("bangumi_today item must resolve via TMDB and normalize https poster: %+v", sub)
	}
	if _, exists := subsByTitle["R18内容拦截测试D"]; exists {
		t.Fatal("R18 item must NEVER be inserted into content_subscriptions")
	}
}

func TestLegacyPopularConfigMigrationCleansHardcodedDefaultsAndPreservesGlobalSettings(t *testing.T) {
	svc, _, dbMgr := newTestService(t)
	ctx := context.Background()

	// Simulate an upgraded v2.1.33 database: delete the new migration marker and write
	// legacy hardcoded sources + customized global config.
	if _, err := dbMgr.MediaHub.Writer.ExecContext(ctx, `DELETE FROM subscription_migrations WHERE name = ?`, migrationPopularSourcesToFBZ); err != nil {
		t.Fatalf("reset migration marker: %v", err)
	}
	legacyJSON := `{"tmdb_trending_movie":{"enabled":true,"min_rating":7.0,"min_year":2020,"max_items":10},"douban_movie":{"enabled":true,"min_rating":7.2,"min_year":2020,"max_items":10},"bangumi_calendar":{"enabled":true,"min_rating":7.0,"min_year":2022,"max_items":10}}`
	if _, err := dbMgr.MediaHub.Writer.ExecContext(ctx, `
		UPDATE popular_subscription_configs
		SET enabled = 1, cron_expr = '0 */4 * * *', interval_minutes = 240, max_add_per_run = 18,
			skip_in_library = 0, skip_existing_subscription = 1, sources_json = ?
		WHERE id = 1
	`, legacyJSON); err != nil {
		t.Fatalf("seed legacy config: %v", err)
	}

	// Re-run EnsureSchema to execute the idempotent migration.
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema migration: %v", err)
	}

	migrated, err := svc.GetPopularConfig(ctx)
	if err != nil {
		t.Fatalf("GetPopularConfig after migration: %v", err)
	}
	if !migrated.Enabled || migrated.CronExpr != "0 */4 * * *" || migrated.IntervalMinutes != 240 || migrated.MaxAddPerRun != 18 || migrated.SkipInLibrary || !migrated.SkipExistingSubscription {
		t.Fatalf("global settings must be preserved across migration, got %+v", migrated)
	}
	if len(migrated.Sources) != 0 {
		t.Fatalf("legacy hardcoded sources must be cleared, got %+v", migrated.Sources)
	}

	// After migration, user-enabled FBZ chart (even if named douban_movie or fbz_custom) MUST survive subsequent EnsureSchema calls.
	if _, err := svc.TogglePopularChart(ctx, PopularChartToggleRequest{ChartKey: "douban_movie", Enabled: true}); err != nil {
		t.Fatalf("TogglePopularChart post-migration: %v", err)
	}
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema second run: %v", err)
	}
	afterRestart, err := svc.GetPopularConfig(ctx)
	if err != nil {
		t.Fatalf("GetPopularConfig post-restart: %v", err)
	}
	if !afterRestart.Sources["douban_movie"].Enabled {
		t.Fatalf("user-enabled FBZ chart must NOT be wiped on subsequent restarts, got %+v", afterRestart.Sources)
	}
}

func TestPopularChartsCatalogCacheRefreshSyncAndGracefulDegradation(t *testing.T) {
	// 1. Unconfigured FBZ degrades gracefully with empty charts and saved config intact.
	_, rNoFBZ, _ := newTestService(t)
	recNoFBZ := doSubReq(t, rNoFBZ, http.MethodGet, "/api/subscription-center/popular/charts", nil)
	if recNoFBZ.Code != http.StatusOK {
		t.Fatalf("unconfigured /popular/charts = %d want 200: %s", recNoFBZ.Code, recNoFBZ.Body.String())
	}
	var noFBZResp struct {
		Data PopularChartsCatalog `json:"data"`
	}
	_ = json.Unmarshal(recNoFBZ.Body.Bytes(), &noFBZResp)
	if noFBZResp.Data.FBZConfigured || noFBZResp.Data.FBZAvailable || len(noFBZResp.Data.Charts) != 0 || noFBZResp.Data.Config == nil {
		t.Fatalf("unexpected unconfigured catalog response: %+v", noFBZResp.Data)
	}

	// 2. Reachable FBZ: cache hit + ?refresh=1 bypass + sync endpoint + error fallback
	stub := &stubFBZRankingsClient{
		configured: true,
		charts: []FBZRankingChart{
			{ChartKey: "chart_a", Name: "榜单 A", SourcePlugin: "tmdb", Kind: "movie", ItemCount: 50, SyncedAt: "2026-12-29T09:00:00Z"},
			{ChartKey: "chart_b", Name: "榜单 B", SourcePlugin: "bangumi", Kind: "series", ItemCount: 25, SyncedAt: "2026-12-29T09:00:00Z"},
		},
		syncResult: &FBZRankingSyncResult{ChartsUpdated: 36, EntriesWritten: 1400},
	}
	_, r, _ := newTestService(t, WithFBZRankingsClient(stub), WithFBZChartsCacheTTL(5*time.Minute))

	// First call populates cache
	rec1 := doSubReq(t, r, http.MethodGet, "/api/subscription-center/popular/charts", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first /popular/charts = %d: %s", rec1.Code, rec1.Body.String())
	}
	// Second call hits cache
	rec2 := doSubReq(t, r, http.MethodGet, "/api/subscription-center/popular/charts", nil)
	var c2 struct {
		Data PopularChartsCatalog `json:"data"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &c2)
	if !c2.Data.Cached || !c2.Data.FBZAvailable || len(c2.Data.Charts) != 2 || c2.Data.Charts[1].Kind != "tv" {
		t.Fatalf("expected cached 2 charts with series->tv kind normalization, got %+v", c2.Data)
	}
	if stub.listCalls != 1 {
		t.Fatalf("expected 1 upstream list call due to cache, got %d", stub.listCalls)
	}

	// Third call with ?refresh=1 bypasses cache
	rec3 := doSubReq(t, r, http.MethodGet, "/api/subscription-center/popular/charts?refresh=1", nil)
	var c3 struct {
		Data PopularChartsCatalog `json:"data"`
	}
	_ = json.Unmarshal(rec3.Body.Bytes(), &c3)
	if c3.Data.Cached || stub.listCalls != 2 {
		t.Fatalf("expected refresh=1 to bypass cache (listCalls=%d, cached=%v)", stub.listCalls, c3.Data.Cached)
	}

	// Sync endpoint triggers POST /api/rankings/charts/sync and refreshes catalog
	recSync := doSubReq(t, r, http.MethodPost, "/api/subscription-center/popular/charts/sync", map[string]any{})
	if recSync.Code != http.StatusOK {
		t.Fatalf("POST /popular/charts/sync = %d: %s", recSync.Code, recSync.Body.String())
	}
	var syncResp struct {
		Data PopularChartsSyncResponse `json:"data"`
	}
	_ = json.Unmarshal(recSync.Body.Bytes(), &syncResp)
	if syncResp.Data.Sync == nil || syncResp.Data.Sync.ChartsUpdated != 36 || syncResp.Data.Sync.EntriesWritten != 1400 || stub.syncCalls != 1 {
		t.Fatalf("unexpected sync response: %+v", syncResp.Data)
	}

	// Simulate FBZ temporary outage: returns 200 with fbz_available=false and empty charts (never hardcoded fallback)
	stub.mu.Lock()
	stub.listErr = errors.New("connection refused to fbz")
	stub.mu.Unlock()
	recErr := doSubReq(t, r, http.MethodGet, "/api/subscription-center/popular/charts?refresh=1", nil)
	if recErr.Code != http.StatusOK {
		t.Fatalf("outage /popular/charts = %d want 200", recErr.Code)
	}
	var errResp struct {
		Data PopularChartsCatalog `json:"data"`
	}
	_ = json.Unmarshal(recErr.Body.Bytes(), &errResp)
	if errResp.Data.FBZAvailable || len(errResp.Data.Charts) != 0 || errResp.Data.FBZError == "" {
		t.Fatalf("expected graceful degradation on FBZ outage, got %+v", errResp.Data)
	}
}

func TestPopularChartToggleAutoEnablesAndReloadsSchedulerRaceFree(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	svc.StartScheduler(ctx)
	defer svc.StopScheduler()

	beforeReloads := svc.PopularSchedulerReloadCount()

	// Concurrently toggle 6 different charts to verify race-free serialization and scheduler reload.
	var wg sync.WaitGroup
	chartKeys := []string{"c1", "c2", "c3", "c4", "c5", "c6"}
	for _, key := range chartKeys {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			if _, err := svc.TogglePopularChart(ctx, PopularChartToggleRequest{
				ChartKey: k,
				Enabled:  true,
			}); err != nil {
				t.Errorf("TogglePopularChart(%s): %v", k, err)
			}
		}(key)
	}
	wg.Wait()

	cfg, err := svc.GetPopularConfig(ctx)
	if err != nil {
		t.Fatalf("GetPopularConfig: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("expected global scheduler enabled after toggling charts ON")
	}
	for _, key := range chartKeys {
		if !cfg.Sources[key].Enabled {
			t.Fatalf("lost update detected: chart %s not enabled in %+v", key, cfg.Sources)
		}
	}
	if svc.PopularSchedulerReloadCount() < beforeReloads+int64(len(chartKeys)) {
		t.Fatalf("expected scheduler reload count incremented, before=%d after=%d", beforeReloads, svc.PopularSchedulerReloadCount())
	}

	// Disabling one chart keeps global scheduler enabled and other charts intact.
	resOff, err := svc.TogglePopularChart(ctx, PopularChartToggleRequest{ChartKey: "c1", Enabled: false})
	if err != nil {
		t.Fatalf("TogglePopularChart OFF: %v", err)
	}
	if resOff.AutoEnabledScheduler || !resOff.Config.Enabled || resOff.Config.Sources["c1"].Enabled || !resOff.Config.Sources["c2"].Enabled {
		t.Fatalf("unexpected state after disabling c1: %+v", resOff)
	}
}

func TestPopularSchedulerReloadLastRunResetPolicy(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	// Seed scheduler as already enabled with a fixed cron expression.
	initCfg, err := svc.UpdatePopularConfig(ctx, PopularConfig{
		Enabled:         true,
		CronExpr:        "0 */6 * * *",
		IntervalMinutes: 360,
		MaxAddPerRun:    10,
		Sources: PopularSourcesConfig{
			"chart_a": {Enabled: true, MaxItems: 20},
		},
	})
	if err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}

	lastEnabled := initCfg.Enabled
	lastCron := initCfg.CronExpr
	originalRunAt := time.Date(2026, 12, 29, 6, 0, 0, 0, time.Local)
	lastRunAt := originalRunAt

	// 1. Toggling a single chart while already enabled and keeping cron_expr unchanged must NOT reset lastRunAt.
	toggled, err := svc.TogglePopularChart(ctx, PopularChartToggleRequest{
		ChartKey: "chart_b",
		Enabled:  true,
	})
	if err != nil {
		t.Fatalf("TogglePopularChart: %v", err)
	}
	if shouldResetPopularLastRun(lastEnabled, lastCron, toggled.Config) {
		t.Fatal("shouldResetPopularLastRun must return false when enabled and cron_expr are unchanged")
	}
	if reset := applyPopularSchedulerReload(toggled.Config, &lastRunAt, &lastEnabled, &lastCron); reset || !lastRunAt.Equal(originalRunAt) {
		t.Fatalf("toggling single chart must preserve lastRunAt=%v, got reset=%v lastRunAt=%v", originalRunAt, reset, lastRunAt)
	}

	// 2. Changing cron_expr MUST reset lastRunAt.
	nextCronCfg := *toggled.Config
	nextCronCfg.CronExpr = "0 */4 * * *"
	if !shouldResetPopularLastRun(lastEnabled, lastCron, &nextCronCfg) {
		t.Fatal("shouldResetPopularLastRun must return true when cron_expr changes")
	}
	if reset := applyPopularSchedulerReload(&nextCronCfg, &lastRunAt, &lastEnabled, &lastCron); !reset || !lastRunAt.IsZero() {
		t.Fatalf("changing cron_expr must reset lastRunAt, got reset=%v lastRunAt=%v", reset, lastRunAt)
	}
	if lastCron != "0 */4 * * *" {
		t.Fatalf("expected lastCron updated to 0 */4 * * *, got %q", lastCron)
	}

	// 3. Disabling does not reset lastRunAt; re-enabling (false -> true) MUST reset lastRunAt.
	lastRunAt = originalRunAt
	disabledCfg := nextCronCfg
	disabledCfg.Enabled = false
	if reset := applyPopularSchedulerReload(&disabledCfg, &lastRunAt, &lastEnabled, &lastCron); reset || !lastRunAt.Equal(originalRunAt) || lastEnabled {
		t.Fatalf("disabling scheduler should keep lastRunAt and mark lastEnabled=false, got reset=%v lastRunAt=%v lastEnabled=%v", reset, lastRunAt, lastEnabled)
	}

	reenabledCfg := disabledCfg
	reenabledCfg.Enabled = true
	if !shouldResetPopularLastRun(lastEnabled, lastCron, &reenabledCfg) {
		t.Fatal("shouldResetPopularLastRun must return true on enabled false -> true transition")
	}
	if reset := applyPopularSchedulerReload(&reenabledCfg, &lastRunAt, &lastEnabled, &lastCron); !reset || !lastRunAt.IsZero() || !lastEnabled {
		t.Fatalf("re-enabling scheduler must reset lastRunAt and mark lastEnabled=true, got reset=%v lastRunAt=%v lastEnabled=%v", reset, lastRunAt, lastEnabled)
	}
}

func TestFBZ0270SimplifiedDomesticChartSubscriptionSync(t *testing.T) {
	charts := []map[string]any{
		{
			"chartKey":     "lighthouse_tv_play",
			"name":         "国内剧集播放榜",
			"sourcePlugin": "lighthouse",
			"description":  "灯塔剧集播放热度",
			"kind":         "series",
			"itemCount":    20,
			"syncedAt":     "2026-12-31T00:00:00Z",
		},
		{
			"chartKey":     "lighthouse_tv_tencent",
			"name":         "国内腾讯热度榜",
			"sourcePlugin": "lighthouse",
			"description":  "腾讯视频热度",
			"kind":         "series",
			"itemCount":    20,
			"syncedAt":     "2026-12-31T00:00:00Z",
		},
		{
			"chartKey":     "lighthouse_movie_now",
			"name":         "国内院线票房榜",
			"sourcePlugin": "lighthouse",
			"description":  "国内院线实时票房",
			"kind":         "movie",
			"itemCount":    15,
			"syncedAt":     "2026-12-31T00:00:00Z",
		},
	}

	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/rankings":
			chart := r.URL.Query().Get("chart")
			if chart == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tab":             "external",
					"availableCharts": charts,
					"items":           []any{},
				})
				return
			}
			var items []map[string]any
			switch chart {
			case "lighthouse_tv_play":
				items = []map[string]any{
					{"rank": 1, "itemType": "series", "detailType": "tv", "title": "精简榜测试剧集", "year": 2026, "rating": 8.5, "tmdbId": "310001"},
				}
			case "lighthouse_movie_now":
				items = []map[string]any{
					{"rank": 1, "itemType": "movie", "detailType": "movie", "title": "精简榜测试院线片", "year": 2026, "rating": 8.1, "tmdbId": "310002"},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tab":             "external",
				"chartKey":        chart,
				"availableCharts": charts,
				"items":           items,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/rankings/sync":
			_ = json.NewEncoder(w).Encode(map[string]any{"chartsUpdated": 3, "entriesWritten": 55})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fbzSrv.Close()

	fbzClient := &embyBackedFBZRankingsClient{client: emby.NewClient(fbzSrv.URL+"/emby", "secret-0270", 5*time.Second)}
	svc, _, _ := newTestService(t, WithFBZRankingsClient(fbzClient))
	ctx := context.Background()

	catalog, err := svc.ListPopularCharts(ctx, true)
	if err != nil {
		t.Fatalf("ListPopularCharts: %v", err)
	}
	byKey := map[string]string{}
	for _, ch := range catalog.Charts {
		byKey[ch.ChartKey] = ch.Name
	}
	for key, wantName := range map[string]string{
		"lighthouse_tv_play":    "国内剧集播放榜",
		"lighthouse_tv_tencent": "国内腾讯热度榜",
		"lighthouse_movie_now":  "国内院线票房榜",
	} {
		gotName, ok := byKey[key]
		if !ok || gotName != wantName {
			t.Fatalf("catalog chart %s: got %q (ok=%v), want name %q", key, gotName, ok, wantName)
		}
	}

	// Enable both simplified charts and run popular subscription collection.
	if _, err := svc.UpdatePopularConfig(ctx, PopularConfig{
		Enabled:      true,
		MaxAddPerRun: 10,
		Sources: PopularSourcesConfig{
			"lighthouse_tv_play":   {Enabled: true, MaxItems: 5},
			"lighthouse_movie_now": {Enabled: true, MaxItems: 5},
		},
	}); err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}
	dryRunFalse := false
	runRes, err := svc.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dryRunFalse})
	if err != nil {
		t.Fatalf("RunPopularOnce: %v", err)
	}
	if runRes.AddedCount != 2 {
		t.Fatalf("expected 2 subscriptions added from FBZ v0.2.70 simplified charts, got %+v", runRes)
	}
}

func TestHasEnabledPopularSourceAndSchedulerSkipsEmptySources(t *testing.T) {
	if hasEnabledPopularSource(nil) {
		t.Fatal("hasEnabledPopularSource(nil) should be false")
	}
	if hasEnabledPopularSource(PopularSourcesConfig{}) {
		t.Fatal("hasEnabledPopularSource(empty) should be false")
	}
	if hasEnabledPopularSource(PopularSourcesConfig{
		"chart_a": {Enabled: false, MaxItems: 20},
		"chart_b": {Enabled: false, MaxItems: 10},
	}) {
		t.Fatal("hasEnabledPopularSource(all disabled) should be false")
	}
	if !hasEnabledPopularSource(PopularSourcesConfig{
		"chart_a": {Enabled: false, MaxItems: 20},
		"chart_b": {Enabled: true, MaxItems: 10},
	}) {
		t.Fatal("hasEnabledPopularSource(one enabled) should be true")
	}

	ctx := context.Background()
	fbzClient := &stubFBZRankingsClient{
		configured: true,
		itemsByChart: map[string][]FBZRankingItem{
			"tmdb_movies_hot": {
				{Title: "有效榜单电影", DetailType: "movie", Year: 2026, Rating: 8.5, TMDBID: 991001},
			},
		},
	}
	svc, _, _ := newTestService(t, WithFBZRankingsClient(fbzClient))
	now := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)

	// 1. cfg.Enabled=true with empty Sources -> scheduler tick MUST NOT write any run row
	var lastRunAt time.Time
	svc.tickPopularSchedulerWithConfig(ctx, now, &PopularConfig{
		Enabled:         true,
		IntervalMinutes: 60,
		Sources:         PopularSourcesConfig{},
	}, &lastRunAt)
	if !lastRunAt.IsZero() {
		t.Fatalf("expected lastRunAt unchanged when Sources empty, got %v", lastRunAt)
	}
	runs, err := svc.ListPopularRuns(ctx, 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("expected 0 runs when Sources empty, got len=%d err=%v", len(runs), err)
	}

	// 2. cfg.Enabled=true with all Sources disabled -> scheduler tick MUST NOT write any run row
	svc.tickPopularSchedulerWithConfig(ctx, now, &PopularConfig{
		Enabled:         true,
		IntervalMinutes: 60,
		Sources: PopularSourcesConfig{
			"tmdb_movies_hot": {Enabled: false, MaxItems: 10},
		},
	}, &lastRunAt)
	if !lastRunAt.IsZero() {
		t.Fatalf("expected lastRunAt unchanged when all sources disabled, got %v", lastRunAt)
	}
	runs, err = svc.ListPopularRuns(ctx, 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("expected 0 runs when all sources disabled, got len=%d err=%v", len(runs), err)
	}

	// 3. Enabling at least 1 source -> scheduler tick executes normally and writes 1 run row
	if _, err := svc.UpdatePopularConfig(ctx, PopularConfig{
		Enabled:         true,
		IntervalMinutes: 60,
		MaxAddPerRun:    10,
		Sources: PopularSourcesConfig{
			"tmdb_movies_hot": {Enabled: true, MaxItems: 10},
		},
	}); err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}
	svc.tickPopularScheduler(ctx, now, &lastRunAt)
	if lastRunAt.IsZero() {
		t.Fatal("expected lastRunAt updated when an enabled source exists")
	}
	runs, err = svc.ListPopularRuns(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 run when an enabled source exists, got len=%d err=%v", len(runs), err)
	}
	if runs[0].FetchedCount != 1 || runs[0].AddedCount != 1 {
		t.Fatalf("expected fetched=1 added=1, got %+v", runs[0])
	}
}
