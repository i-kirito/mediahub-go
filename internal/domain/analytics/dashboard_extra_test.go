package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestAggregateLatestMediaItemsMergesSeriesAndEpisodes(t *testing.T) {
	items := []RecentMediaItem{
		{
			ID:       "2189627",
			Name:     "蛇女传说",
			Type:     "Series",
			Year:     2026,
			ImageTag: "series-poster-tag-1",
		},
		{
			ID:                    "2189665",
			Name:                  "第 9 集",
			Type:                  "Episode",
			SeriesID:              "2189600",
			SeriesName:            "独一无二的浪漫",
			SeasonIndex:           1,
			EpisodeIndex:          9,
			ImageTag:              "ep-thumb-9",
			SeriesPrimaryImageTag: "series-poster-tag-2",
		},
		{
			ID:                    "2189666",
			Name:                  "第 8 集",
			Type:                  "Episode",
			SeriesID:              "2189600",
			SeriesName:            "独一无二的浪漫",
			SeasonIndex:           1,
			EpisodeIndex:          8,
			ImageTag:              "ep-thumb-8",
			SeriesPrimaryImageTag: "series-poster-tag-2",
		},
		{
			ID:                    "2189667",
			Name:                  "第 1 集",
			Type:                  "Episode",
			SeriesID:              "2189600",
			SeriesName:            "独一无二的浪漫",
			SeasonIndex:           1,
			EpisodeIndex:          1,
			ImageTag:              "ep-thumb-1",
			SeriesPrimaryImageTag: "series-poster-tag-2",
		},
		{
			ID:                    "2189628",
			Name:                  "第 2 集",
			Type:                  "Episode",
			SeriesID:              "2189627",
			SeriesName:            "蛇女传说",
			SeasonIndex:           1,
			EpisodeIndex:          2,
			ImageTag:              "ep-thumb-snake-2",
			SeriesPrimaryImageTag: "series-poster-tag-1",
		},
		{
			ID:       "m-999",
			Name:     "沙丘",
			Type:     "Movie",
			Year:     2021,
			ImageTag: "movie-poster-tag",
			TmdbID:   "438631",
		},
	}

	got := aggregateLatestMediaItems(items, 10)
	if len(got) != 3 {
		t.Fatalf("expected 3 deduplicated items, got %d: %+v", len(got), got)
	}

	// 1. 蛇女传说: Series + Episode merged into single Series card with poster tag
	if got[0].ID != "2189627" || got[0].Type != "Series" || got[0].Name != "蛇女传说" || got[0].ImageTag != "series-poster-tag-1" {
		t.Errorf("unexpected item[0]: %+v", got[0])
	}
	if got[0].SeasonIndex == nil || *got[0].SeasonIndex != 1 || got[0].EpisodeCount != 1 || got[0].EpisodeMin == nil || *got[0].EpisodeMin != 2 {
		t.Errorf("expected S01E02 aggregated onto item[0], got %+v", got[0])
	}

	// 2. 独一无二的浪漫: 3 episodes merged into 1 Series card using SeriesID & SeriesPrimaryImageTag (NOT ep-thumb-*)
	if got[1].ID != "2189600" || got[1].Type != "Series" || got[1].Name != "独一无二的浪漫" || got[1].ImageTag != "series-poster-tag-2" {
		t.Errorf("unexpected item[1]: %+v", got[1])
	}
	if got[1].SeasonIndex == nil || *got[1].SeasonIndex != 1 || got[1].EpisodeCount != 3 ||
		got[1].EpisodeMin == nil || *got[1].EpisodeMin != 1 || got[1].EpisodeMax == nil || *got[1].EpisodeMax != 9 {
		t.Errorf("expected S01E01-E09 (+3) on item[1], got %+v", got[1])
	}

	// 3. Movie preserved as Movie
	if got[2].ID != "m-999" || got[2].Type != "Movie" || got[2].Name != "沙丘" || got[2].ImageTag != "movie-poster-tag" {
		t.Errorf("unexpected item[2]: %+v", got[2])
	}
}

type fakeFastLibrariesEmby struct {
	mu                sync.Mutex
	libs              []LibraryInfo
	libsErr           error
	getLibrariesCalls atomic.Int32
	getCountsCalls    atomic.Int32
	getRecentCalls    atomic.Int32
	getSessionsCalls  atomic.Int32
	getUsersCalls     atomic.Int32
	pingCalls         atomic.Int32
}

var (
	_ EmbyProvider        = (*fakeFastLibrariesEmby)(nil)
	_ LibraryListProvider = (*fakeFastLibrariesEmby)(nil)
)

func (f *fakeFastLibrariesEmby) GetLibraries(ctx context.Context) ([]LibraryInfo, error) {
	f.getLibrariesCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.libsErr != nil {
		return nil, f.libsErr
	}
	cp := make([]LibraryInfo, len(f.libs))
	copy(cp, f.libs)
	return cp, nil
}

func (f *fakeFastLibrariesEmby) GetLibraryCounts(ctx context.Context) (LibraryCounts, error) {
	f.getCountsCalls.Add(1)
	return LibraryCounts{}, nil
}

func (f *fakeFastLibrariesEmby) GetUserCount(ctx context.Context) (int, error) {
	f.getUsersCalls.Add(1)
	return 0, nil
}

func (f *fakeFastLibrariesEmby) GetActiveSessions(ctx context.Context) ([]ActiveSession, error) {
	f.getSessionsCalls.Add(1)
	return nil, nil
}

func (f *fakeFastLibrariesEmby) GetRecentlyAdded(ctx context.Context, limit int) ([]RecentMediaItem, error) {
	f.getRecentCalls.Add(1)
	return nil, nil
}

func (f *fakeFastLibrariesEmby) Ping(ctx context.Context) error {
	f.pingCalls.Add(1)
	return nil
}

type fakeLegacyEmbyOnly struct {
	countsCalls atomic.Int32
	libs        []LibraryInfo
}

var _ EmbyProvider = (*fakeLegacyEmbyOnly)(nil)

func (f *fakeLegacyEmbyOnly) GetLibraryCounts(ctx context.Context) (LibraryCounts, error) {
	f.countsCalls.Add(1)
	return LibraryCounts{
		Movies:    10,
		Libraries: f.libs,
	}, nil
}

func (f *fakeLegacyEmbyOnly) GetUserCount(ctx context.Context) (int, error) { return 2, nil }
func (f *fakeLegacyEmbyOnly) GetActiveSessions(ctx context.Context) ([]ActiveSession, error) {
	return []ActiveSession{}, nil
}
func (f *fakeLegacyEmbyOnly) GetRecentlyAdded(ctx context.Context, limit int) ([]RecentMediaItem, error) {
	return []RecentMediaItem{}, nil
}
func (f *fakeLegacyEmbyOnly) Ping(ctx context.Context) error { return nil }

func TestHandleLibrariesUsesLibraryListProviderCachingRefreshAndStaleFallback(t *testing.T) {
	var nowMu sync.Mutex
	currentTime := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return currentTime
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		currentTime = currentTime.Add(d)
		nowMu.Unlock()
	}

	fake := &fakeFastLibrariesEmby{
		libs: []LibraryInfo{
			{ID: "lib-1", Name: "电影", Type: "movies"},
			{ID: "lib-2", Name: "杂项", Type: ""},
		},
	}

	svc := NewService(
		WithEmbyProvider(fake),
		WithClock(clock),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	doGet := func(target string) (string, []LegacyLibraryBrief) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", target, rec.Code, rec.Body.String())
		}
		var payload struct {
			Status string               `json:"status"`
			Data   []LegacyLibraryBrief `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
		}
		return payload.Status, payload.Data
	}

	// 1. Cold load uses LibraryListProvider exclusively; zero heavy overview calls.
	status, libs := doGet("/api/stats/libraries")
	if status != "success" {
		t.Fatalf("status=%q, want success", status)
	}
	if len(libs) != 2 || libs[0].ID != "lib-1" || libs[0].Name != "电影" || libs[0].CollectionType != "movies" {
		t.Fatalf("unexpected libraries payload: %+v", libs)
	}
	if libs[1].ID != "lib-2" || libs[1].CollectionType != "unknown" {
		t.Fatalf("expected empty CollectionType normalized to unknown, got %+v", libs[1])
	}
	if got := fake.getLibrariesCalls.Load(); got != 1 {
		t.Fatalf("GetLibraries calls=%d, want 1", got)
	}
	if fake.getCountsCalls.Load() != 0 || fake.getRecentCalls.Load() != 0 ||
		fake.getSessionsCalls.Load() != 0 || fake.getUsersCalls.Load() != 0 || fake.pingCalls.Load() != 0 {
		t.Fatalf("unexpected heavy Emby calls: counts=%d recent=%d sessions=%d users=%d ping=%d",
			fake.getCountsCalls.Load(), fake.getRecentCalls.Load(),
			fake.getSessionsCalls.Load(), fake.getUsersCalls.Load(), fake.pingCalls.Load())
	}

	// 2. Subsequent requests within 10 minutes (including past 30s defaultCacheTTL) hit cache.
	_, _ = doGet("/api/stats/libraries")
	advance(45 * time.Second)
	_, _ = doGet("/api/stats/libraries")
	advance(9 * time.Minute)
	status, libs = doGet("/api/stats/libraries")
	if status != "success" || len(libs) != 2 {
		t.Fatalf("cached response invalid: status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 1 {
		t.Fatalf("expected 10m cache hit (calls=1), got %d", got)
	}

	// 3. ?refresh=1 forces bypass and updates cached snapshot.
	fake.mu.Lock()
	fake.libs = []LibraryInfo{
		{ID: "lib-1", Name: "电影", Type: "movies"},
		{ID: "lib-2", Name: "剧集", Type: "tvshows"},
		{ID: "lib-3", Name: "动漫", Type: "tvshows"},
	}
	fake.mu.Unlock()

	status, libs = doGet("/api/stats/libraries?refresh=1")
	if status != "success" || len(libs) != 3 || libs[2].ID != "lib-3" {
		t.Fatalf("refresh response invalid: status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 2 {
		t.Fatalf("expected refresh to invoke upstream (calls=2), got %d", got)
	}

	// 4. After 10m TTL expires, transient upstream error falls back to stale cache.
	advance(10*time.Minute + time.Second)
	fake.mu.Lock()
	fake.libsErr = errors.New("upstream timeout")
	fake.mu.Unlock()

	status, libs = doGet("/api/stats/libraries")
	if status != "success" || len(libs) != 3 || libs[2].ID != "lib-3" {
		t.Fatalf("expected stale cache fallback on error, got status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 3 {
		t.Fatalf("expected expired request to attempt upstream (calls=3), got %d", got)
	}

	// Heavy overview methods must still have 0 calls throughout.
	if fake.getCountsCalls.Load() != 0 || fake.getRecentCalls.Load() != 0 ||
		fake.getSessionsCalls.Load() != 0 || fake.getUsersCalls.Load() != 0 {
		t.Fatalf("heavy methods were unexpectedly invoked")
	}
}

func TestHandleLibrariesFallbackToOverviewWhenProviderDoesNotImplementLibraryList(t *testing.T) {
	legacy := &fakeLegacyEmbyOnly{
		libs: []LibraryInfo{
			{ID: "old-1", Name: "经典电影", Type: "movies", ItemCount: 10},
		},
	}
	svc := NewService(WithEmbyProvider(legacy))
	router := chi.NewRouter()
	svc.MountRoutes(router)

	req := httptest.NewRequest(http.MethodGet, "/api/stats/libraries", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string               `json:"status"`
		Data   []LegacyLibraryBrief `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Status != "success" || len(payload.Data) != 1 || payload.Data[0].ID != "old-1" || payload.Data[0].Name != "经典电影" {
		t.Fatalf("unexpected fallback payload: %+v", payload)
	}
	if legacy.countsCalls.Load() != 1 {
		t.Fatalf("expected legacy fallback to call GetLibraryCounts once, got %d", legacy.countsCalls.Load())
	}
}

func TestHandleLibrariesEmptyRefreshRespectsEmptyTTLAndRecovers(t *testing.T) {
	var nowMu sync.Mutex
	currentTime := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return currentTime
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		currentTime = currentTime.Add(d)
		nowMu.Unlock()
	}

	fake := &fakeFastLibrariesEmby{
		libs: []LibraryInfo{
			{ID: "lib-1", Name: "电影", Type: "movies"},
		},
	}

	svc := NewService(
		WithEmbyProvider(fake),
		WithClock(clock),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	doGet := func(target string) (string, []LegacyLibraryBrief) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", target, rec.Code, rec.Body.String())
		}
		var payload struct {
			Status string               `json:"status"`
			Data   []LegacyLibraryBrief `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
		}
		return payload.Status, payload.Data
	}

	// 1. Warm cache with non-empty libraries.
	status, libs := doGet("/api/stats/libraries")
	if status != "success" || len(libs) != 1 || libs[0].ID != "lib-1" {
		t.Fatalf("warm load failed: status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 1 {
		t.Fatalf("warm load calls=%d, want 1", got)
	}

	// 2. Upstream starts returning empty slice; ?refresh=1 must return empty list.
	fake.mu.Lock()
	fake.libs = []LibraryInfo{}
	fake.mu.Unlock()

	status, libs = doGet("/api/stats/libraries?refresh=1")
	if status != "success" || len(libs) != 0 {
		t.Fatalf("empty refresh response invalid: status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 2 {
		t.Fatalf("empty refresh calls=%d, want 2", got)
	}

	// 3. Within librariesEmptyTTL (5s), non-refresh request must serve cached empty list
	// without shadowing by stale libsCached or hitting upstream again.
	advance(1 * time.Second)
	status, libs = doGet("/api/stats/libraries")
	if status != "success" || len(libs) != 0 {
		t.Fatalf("cached empty response invalid: status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 2 {
		t.Fatalf("expected empty TTL cache hit (calls=2), got %d", got)
	}

	// 4. After librariesEmptyTTL expires (cumulative 6s > 5s), upstream is retried and recovers.
	advance(5 * time.Second)
	fake.mu.Lock()
	fake.libs = []LibraryInfo{
		{ID: "lib-new", Name: "新剧集", Type: "tvshows"},
	}
	fake.mu.Unlock()

	status, libs = doGet("/api/stats/libraries")
	if status != "success" || len(libs) != 1 || libs[0].ID != "lib-new" || libs[0].Name != "新剧集" {
		t.Fatalf("recovered response invalid: status=%q libs=%+v", status, libs)
	}
	if got := fake.getLibrariesCalls.Load(); got != 3 {
		t.Fatalf("expected upstream retry after empty TTL expiry (calls=3), got %d", got)
	}
}

type countingPlaybackReader struct {
	totalsCalls  atomic.Int32
	trendCalls   atomic.Int32
	moviesCalls  atomic.Int32
	usersCalls   atomic.Int32
	clientsCalls atomic.Int32
	historyCalls atomic.Int32
}

var _ PlaybackReader = (*countingPlaybackReader)(nil)

func (c *countingPlaybackReader) GetPlaybackTotals(ctx context.Context, since time.Time) (PlaybackTotals, error) {
	c.totalsCalls.Add(1)
	return PlaybackTotals{}, nil
}

func (c *countingPlaybackReader) GetPlaybackTrend(ctx context.Context, days int) ([]TrendPoint, error) {
	c.trendCalls.Add(1)
	return nil, nil
}

func (c *countingPlaybackReader) GetTopMovies(ctx context.Context, days int, limit int) ([]TopItemStat, error) {
	c.moviesCalls.Add(1)
	return nil, nil
}

func (c *countingPlaybackReader) GetTopUsers(ctx context.Context, days int, limit int) ([]TopUserStat, error) {
	c.usersCalls.Add(1)
	return nil, nil
}

func (c *countingPlaybackReader) GetClientStats(ctx context.Context, days int, limit int) ([]ClientStat, error) {
	c.clientsCalls.Add(1)
	return nil, nil
}

func (c *countingPlaybackReader) GetRecentHistory(ctx context.Context, limit int, offset int, userID string, search string) ([]PlaybackHistoryItem, int, error) {
	c.historyCalls.Add(1)
	return nil, 0, nil
}

func TestHandleLibrariesNilEmbyShortCircuitsWithoutOverview(t *testing.T) {
	playback := &countingPlaybackReader{}
	svc := NewService(WithPlaybackReader(playback))
	router := chi.NewRouter()
	svc.MountRoutes(router)

	req := httptest.NewRequest(http.MethodGet, "/api/stats/libraries", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string               `json:"status"`
		Data   []LegacyLibraryBrief `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
	}
	if payload.Status != "success" || len(payload.Data) != 0 {
		t.Fatalf("unexpected response for nil emby: status=%q data=%+v", payload.Status, payload.Data)
	}
	if playback.totalsCalls.Load() != 0 ||
		playback.trendCalls.Load() != 0 ||
		playback.moviesCalls.Load() != 0 ||
		playback.usersCalls.Load() != 0 ||
		playback.clientsCalls.Load() != 0 ||
		playback.historyCalls.Load() != 0 {
		t.Fatalf("expected zero PlaybackReader calls when emby is nil, got totals=%d trend=%d movies=%d users=%d clients=%d history=%d",
			playback.totalsCalls.Load(), playback.trendCalls.Load(), playback.moviesCalls.Load(),
			playback.usersCalls.Load(), playback.clientsCalls.Load(), playback.historyCalls.Load())
	}
}
