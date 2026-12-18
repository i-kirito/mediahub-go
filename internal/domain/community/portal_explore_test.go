package community_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/community"
)

type fakePortalExplore struct {
	latest []community.PortalLatestMediaItem
	rated  []community.PortalRatedItem
	genres []community.PortalGenreStat
	top    map[string][]community.PortalPlayedItem
}

func (f *fakePortalExplore) LatestMedia(_ context.Context, limit int) ([]community.PortalLatestMediaItem, error) {
	if limit > 0 && len(f.latest) > limit {
		return f.latest[:limit], nil
	}
	return f.latest, nil
}

func (f *fakePortalExplore) TopRated(context.Context) ([]community.PortalRatedItem, error) {
	return f.rated, nil
}

func (f *fakePortalExplore) Genres(context.Context) ([]community.PortalGenreStat, error) {
	return f.genres, nil
}

func (f *fakePortalExplore) TopPlayed(_ context.Context, category string, limit int) ([]community.PortalPlayedItem, error) {
	items := f.top[category]
	if limit > 0 && len(items) > limit {
		return items[:limit], nil
	}
	return items, nil
}

type trendingTMDB struct {
	*mockTMDB
	pages map[int][]community.TMDBSearchItem
	calls []int
}

func (m *trendingTMDB) Trending(_ context.Context, _, _ string, page int) ([]community.TMDBSearchItem, error) {
	m.calls = append(m.calls, page)
	return m.pages[page], nil
}

func TestPortalExploreEndpointsUseLibraryData(t *testing.T) {
	mgr := openTestDB(t)
	explore := &fakePortalExplore{
		latest: []community.PortalLatestMediaItem{
			{ID: "series-1", Name: "测试剧集", Type: "Series", SeasonIndex: intPtr(1), EpisodeCount: 2, EpisodeMin: intPtr(5), EpisodeMax: intPtr(6)},
		},
		rated: []community.PortalRatedItem{
			{ID: "movie-9", Name: "高分电影", Type: "Movie", CommunityRating: 9.1},
		},
		genres: []community.PortalGenreStat{
			{Name: "剧情", Count: 20, Pct: 40},
		},
		top: map[string][]community.PortalPlayedItem{
			"movie":   {{ItemID: "movie-9", ItemName: "高分电影", PlayCount: 12, PosterID: "movie-9"}},
			"episode": {{ItemID: "ep-1", ItemName: "测试剧集 - S01E05", PlayCount: 30, PosterID: "series-1"}},
		},
	}
	tmdb := &trendingTMDB{
		mockTMDB: &mockTMDB{items: []community.TMDBSearchItem{
			{TMDBID: 603, MediaType: "movie", Title: "The Matrix", Year: "1999", PosterPath: "https://image.tmdb.org/t/p/w500/matrix.jpg"},
		}},
		pages: map[int][]community.TMDBSearchItem{
			1: {
				{TMDBID: 100, MediaType: "movie", Title: "热门电影", PosterPath: "https://image.tmdb.org/t/p/w500/a.jpg"},
				{TMDBID: 100, MediaType: "movie", Title: "热门电影", PosterPath: "https://image.tmdb.org/t/p/w500/a.jpg"},
				{TMDBID: 101, MediaType: "tv", Title: "Trending", PosterPath: "https://image.tmdb.org/t/p/w500/b.jpg"},
				{TMDBID: 102, MediaType: "tv", Title: "无图剧集", PosterPath: ""},
				{TMDBID: 103, MediaType: "person", Title: "人物", PosterPath: "https://image.tmdb.org/t/p/w500/c.jpg"},
			},
			2: {
				{TMDBID: 104, MediaType: "tv", Title: "热门剧集", PosterPath: "/d.jpg"},
			},
		},
	}
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithTMDBSearcher(tmdb),
		community.WithPortalExploreProvider(explore),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{603: {TMDBID: 603, Exists: true}}}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	hub := assertSuccessStatus(t, "hub_data", doJSONReq(t, router, http.MethodGet, "/api/requests/hub_data", nil, nil))
	hubData := hub["data"].(map[string]any)
	topRated := hubData["top_rated"].([]any)
	if len(topRated) != 1 {
		t.Fatalf("expected 1 top rated item, got %v", topRated)
	}
	firstRated := topRated[0].(map[string]any)
	if firstRated["Id"] != "movie-9" || firstRated["CommunityRating"].(float64) != 9.1 {
		t.Fatalf("unexpected top rated item: %v", firstRated)
	}
	genres := hubData["genres"].([]any)
	if len(genres) != 1 || genres[0].(map[string]any)["name"] != "剧情" {
		t.Fatalf("unexpected genre stats: %v", genres)
	}

	latest := assertSuccessStatus(t, "safe_latest", doJSONReq(t, router, http.MethodGet, "/api/requests/safe_latest?limit=10", nil, nil))
	latestItems := latest["data"].([]any)
	if len(latestItems) != 1 || latestItems[0].(map[string]any)["Id"] != "series-1" {
		t.Fatalf("unexpected safe_latest: %v", latest)
	}

	topMovies := assertSuccessStatus(t, "safe_top", doJSONReq(t, router, http.MethodGet, "/api/requests/safe_top?category=Movie", nil, nil))
	movieItems := topMovies["data"].([]any)
	if len(movieItems) != 1 || movieItems[0].(map[string]any)["ItemId"] != "movie-9" {
		t.Fatalf("unexpected safe_top movie: %v", topMovies)
	}

	trending := assertSuccessStatus(t, "trending", doJSONReq(t, router, http.MethodGet, "/api/requests/trending", nil, nil))
	trendItems := trending["data"].([]any)
	if len(trendItems) != 2 {
		t.Fatalf("expected 2 valid deduped trending items, got %v", trendItems)
	}
	gotYearItem := trendItems[1].(map[string]any)
	if gotYearItem["tmdb_id"].(float64) != 104 || gotYearItem["poster_path"] != "https://image.tmdb.org/t/p/w500/d.jpg" {
		t.Fatalf("expected relative poster normalized, got %v", gotYearItem)
	}

	search := assertSuccessStatus(t, "requests/search", doJSONReq(t, router, http.MethodGet, "/api/requests/search?query=Matrix", nil, nil))
	searchData, ok := search["data"].([]any)
	if !ok || len(searchData) != 1 {
		t.Fatalf("expected search data array, got %v", search)
	}
	if searchData[0].(map[string]any)["local_status"].(float64) != 1 {
		t.Fatalf("expected local_status=1 for in-library result, got %v", searchData[0])
	}
}

func intPtr(v int) *int { return &v }
