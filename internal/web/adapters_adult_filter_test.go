package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
)

func TestEmbyAnalyticsAdapterFilterAdultItemsMoviesAndDirBoundary(t *testing.T) {
	var vfCalls atomic.Int64
	var itemCalls atomic.Int64

	catalog := map[string]emby.MediaItem{
		"movie-r18-lib": {
			ID:       "movie-r18-lib",
			Name:     "Synthetic Vault Drama",
			Type:     "Movie",
			ParentID: "lib-r18-vault",
		},
		"movie-r18-loc": {
			ID:   "movie-r18-loc",
			Name: "Synthetic Location Film",
			Type: "Movie",
			Path: "/media/av/sub/feature.mkv",
		},
		"movie-r18-winloc": {
			ID:   "movie-r18-winloc",
			Name: "Synthetic Backslash Film",
			Type: "Movie",
			Path: `\Media\R18_Vault\clip\sample.mp4`,
		},
		"movie-r18-flag": {
			ID:      "movie-r18-flag",
			Name:    "Synthetic Flagged Film",
			Type:    "Movie",
			ParentID: "lib-normal-movies",
			IsAdult: true,
		},
		"movie-r18-tag": {
			ID:       "movie-r18-tag",
			Name:     "Synthetic Tagged Film",
			Type:     "Movie",
			ParentID: "lib-normal-movies",
			Tags:     []string{"Drama", "R18"},
		},
		// Directory boundary guard: /media/av MUST NOT falsely match /media/avatar or /media/av2!
		"movie-clean-avatar": {
			ID:       "movie-clean-avatar",
			Name:     "Avatar Odyssey",
			Type:     "Movie",
			ParentID: "lib-normal-movies",
			Path:     "/media/avatar/Avatar Odyssey (2009).mkv",
		},
		"movie-clean-av2": {
			ID:       "movie-clean-av2",
			Name:     "Aviation Documentary",
			Type:     "Movie",
			ParentID: "lib-normal-movies",
			Path:     "/media/av2/Aviation.mkv",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Library/VirtualFolders":
			vfCalls.Add(1)
			_ = json.NewEncoder(w).Encode([]emby.VirtualFolder{
				{
					Name:      "AdultVault",
					ItemID:    "lib-r18-vault",
					Locations: []string{"/media/av/", `\media\r18_vault\`},
					IsAdult:   true,
				},
				{
					Name:      "NormalMovies",
					ItemID:    "lib-normal-movies",
					Locations: []string{"/media/avatar", "/media/normal_movies"},
					IsAdult:   false,
				},
			})
		case "/Items":
			itemCalls.Add(1)
			ids := strings.Split(r.URL.Query().Get("Ids"), ",")
			found := make([]emby.MediaItem, 0, len(ids))
			for _, id := range ids {
				if it, ok := catalog[strings.TrimSpace(id)]; ok {
					found = append(found, it)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": found})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	adapter.adultNowFn = func() time.Time { return now }

	candidates := []analytics.TopItemStat{
		{ItemID: "movie-r18-lib", ItemName: "Synthetic Vault Drama", ItemType: "Movie"},
		{ItemID: "movie-r18-loc", ItemName: "Synthetic Location Film", ItemType: "Movie"},
		{ItemID: "movie-r18-winloc", ItemName: "Synthetic Backslash Film", ItemType: "Movie"},
		{ItemID: "movie-r18-flag", ItemName: "Synthetic Flagged Film", ItemType: "Movie"},
		{ItemID: "movie-r18-tag", ItemName: "Synthetic Tagged Film", ItemType: "Movie"},
		{ItemID: "movie-r18-deleted-code", ItemName: "SSIS-999 Synthetic Deleted", ItemType: "Movie"},
		{ItemID: "movie-clean-avatar", ItemName: "Avatar Odyssey", ItemType: "Movie"},
		{ItemID: "movie-clean-av2", ItemName: "Aviation Documentary", ItemType: "Movie"},
	}

	blocked, err := adapter.FilterAdultItems(context.Background(), candidates)
	if err != nil {
		t.Fatalf("FilterAdultItems: %v", err)
	}

	wantBlocked := []string{
		"movie-r18-lib",
		"movie-r18-loc",
		"movie-r18-winloc",
		"movie-r18-flag",
		"movie-r18-tag",
		"movie-r18-deleted-code",
	}
	for _, id := range wantBlocked {
		if !blocked[id] {
			t.Errorf("expected %q to be blocked, got false (map=%v)", id, blocked)
		}
	}
	for _, cleanID := range []string{"movie-clean-avatar", "movie-clean-av2"} {
		if blocked[cleanID] {
			t.Errorf("expected %q NOT to be blocked (directory boundary guard), got true", cleanID)
		}
	}

	// Only 1 VirtualFolders call and 1 batched /Items call (no upward hops needed for top-level movies).
	if got := vfCalls.Load(); got != 1 {
		t.Fatalf("VirtualFolders calls = %d, want 1", got)
	}
	if got := itemCalls.Load(); got != 1 {
		t.Fatalf("/Items batch calls = %d, want 1", got)
	}

	// Calling again within the 5-minute TTL must reuse the cached VirtualFolders snapshot.
	now = now.Add(2 * time.Minute)
	if _, err := adapter.FilterAdultItems(context.Background(), candidates); err != nil {
		t.Fatalf("second FilterAdultItems: %v", err)
	}
	if got := vfCalls.Load(); got != 1 {
		t.Fatalf("VirtualFolders must stay cached within TTL, calls = %d, want 1", got)
	}
}

func TestEmbyAnalyticsAdapterFilterAdultItemsEpisodeParentPenetrationZeroNPlusOne(t *testing.T) {
	var vfCalls atomic.Int64
	var itemCalls atomic.Int64

	catalog := map[string]emby.MediaItem{
		// Series 1: Series.ParentID points to R18 library; Episodes have empty Path and ParentID = SeasonID.
		"series-r18-lib": {
			ID:       "series-r18-lib",
			Name:     "Synthetic Vault Anime",
			Type:     "Series",
			ParentID: "lib-r18-anime",
		},
		"season-r18-lib": {
			ID:       "season-r18-lib",
			Name:     "Season 1",
			Type:     "Season",
			SeriesID: "series-r18-lib",
			ParentID: "series-r18-lib",
		},
		// Series 2: Series.IsAdult == true (even without known library ParentID).
		"series-r18-flag": {
			ID:      "series-r18-flag",
			Name:    "Synthetic Adult OVA",
			Type:    "Series",
			IsAdult: true,
		},
		"season-r18-flag": {
			ID:       "season-r18-flag",
			Name:     "Season 1",
			Type:     "Season",
			SeriesID: "series-r18-flag",
			ParentID: "series-r18-flag",
		},
		// Series 3: 2-hop chain where Episode omits SeriesID and only sets ParentID = SeasonID,
		// Season.ParentID = SeriesID, and Series.Path is inside the R18 library root.
		"series-twohop-r18": {
			ID:   "series-twohop-r18",
			Name: "Synthetic TwoHop Show",
			Type: "Series",
			Path: "/media/r18_anime/Synthetic TwoHop Show",
		},
		"season-twohop-r18": {
			ID:       "season-twohop-r18",
			Name:     "Season 1",
			Type:     "Season",
			ParentID: "series-twohop-r18",
		},
		// Series 4: Clean normal TV series.
		"series-clean": {
			ID:       "series-clean",
			Name:     "Synthetic SciFi Series",
			Type:     "Series",
			ParentID: "lib-normal-tv",
			Path:     "/media/normal_tv/Synthetic SciFi Series",
		},
		"season-clean": {
			ID:       "season-clean",
			Name:     "Season 1",
			Type:     "Season",
			SeriesID: "series-clean",
			ParentID: "series-clean",
		},
	}

	var candidates []analytics.TopItemStat
	// Add 8 cloud/virtual episodes (Path == "") for each series to verify zero N+1 batching.
	for i := 1; i <= 8; i++ {
		suffix := string(rune('0' + i))
		epLib := "ep-r18-lib-" + suffix
		catalog[epLib] = emby.MediaItem{
			ID:       epLib,
			Name:     "Episode " + suffix,
			Type:     "Episode",
			ParentID: "season-r18-lib",
			SeriesID: "series-r18-lib",
			Path:     "", // empty cloud/virtual path
		}
		candidates = append(candidates, analytics.TopItemStat{ItemID: epLib, ItemName: "Synthetic Vault Anime - S01E0" + suffix, ItemType: "Episode", PlayCount: 40 - i})

		epFlag := "ep-r18-flag-" + suffix
		catalog[epFlag] = emby.MediaItem{
			ID:       epFlag,
			Name:     "OVA Part " + suffix,
			Type:     "Episode",
			ParentID: "season-r18-flag",
			SeriesID: "series-r18-flag",
			Path:     "",
		}
		candidates = append(candidates, analytics.TopItemStat{ItemID: epFlag, ItemName: "Synthetic Adult OVA - S01E0" + suffix, ItemType: "Episode", PlayCount: 30 - i})

		epTwoHop := "ep-twohop-" + suffix
		catalog[epTwoHop] = emby.MediaItem{
			ID:       epTwoHop,
			Name:     "Chapter " + suffix,
			Type:     "Episode",
			ParentID: "season-twohop-r18",
			SeriesID: "", // omitted SeriesID forces Episode -> Season -> Series 2-hop lookup
			Path:     "",
		}
		candidates = append(candidates, analytics.TopItemStat{ItemID: epTwoHop, ItemName: "Synthetic TwoHop Show - S01E0" + suffix, ItemType: "Episode", PlayCount: 20 - i})

		epClean := "ep-clean-" + suffix
		catalog[epClean] = emby.MediaItem{
			ID:       epClean,
			Name:     "Clean Episode " + suffix,
			Type:     "Episode",
			ParentID: "season-clean",
			SeriesID: "series-clean",
			Path:     "",
		}
		candidates = append(candidates, analytics.TopItemStat{ItemID: epClean, ItemName: "Synthetic SciFi Series - S01E0" + suffix, ItemType: "Episode", PlayCount: 10 - i})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Library/VirtualFolders":
			vfCalls.Add(1)
			_ = json.NewEncoder(w).Encode([]emby.VirtualFolder{
				{
					Name:      "AdultAnimeVault",
					ItemID:    "lib-r18-anime",
					Locations: []string{"/media/r18_anime"},
					IsAdult:   true,
				},
				{
					Name:      "NormalShows",
					ItemID:    "lib-normal-tv",
					Locations: []string{"/media/normal_tv"},
					IsAdult:   false,
				},
			})
		case "/Items":
			itemCalls.Add(1)
			ids := strings.Split(r.URL.Query().Get("Ids"), ",")
			found := make([]emby.MediaItem, 0, len(ids))
			for _, id := range ids {
				if it, ok := catalog[strings.TrimSpace(id)]; ok {
					found = append(found, it)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": found})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	primary := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))
	multi := NewMultiEmbyAnalyticsAdapter(primary)

	blocked, err := multi.FilterAdultItems(context.Background(), candidates)
	if err != nil {
		t.Fatalf("MultiEmbyAnalyticsAdapter.FilterAdultItems: %v", err)
	}

	for i := 1; i <= 8; i++ {
		suffix := string(rune('0' + i))
		for _, r18ID := range []string{"ep-r18-lib-" + suffix, "ep-r18-flag-" + suffix, "ep-twohop-" + suffix} {
			if !blocked[r18ID] {
				t.Errorf("expected R18 episode %q to be blocked via upward penetration", r18ID)
			}
		}
		cleanID := "ep-clean-" + suffix
		if blocked[cleanID] {
			t.Errorf("expected clean episode %q NOT to be blocked", cleanID)
		}
	}

	// 32 episodes across 4 shows must use strictly O(1) batched requests:
	// 1 GetVirtualFolders + 3 batched GetItemsByIDs (hop 0 episodes, hop 1 seasons/series, hop 2 two-hop series).
	if got := vfCalls.Load(); got != 1 {
		t.Fatalf("VirtualFolders calls = %d, want 1", got)
	}
	if got := itemCalls.Load(); got > 3 {
		t.Fatalf("detected N+1 /Items requests: got %d calls for 32 episodes, want <= 3", got)
	}
}

type stubFilteredPlaybackForWeb struct {
	items []analytics.TopItemStat
}

func (s *stubFilteredPlaybackForWeb) GetPlaybackTotals(context.Context, time.Time) (analytics.PlaybackTotals, error) {
	return analytics.PlaybackTotals{}, nil
}
func (s *stubFilteredPlaybackForWeb) GetPlaybackTrend(context.Context, int) ([]analytics.TrendPoint, error) {
	return nil, nil
}
func (s *stubFilteredPlaybackForWeb) GetTopMovies(context.Context, int, int) ([]analytics.TopItemStat, error) {
	return s.items, nil
}
func (s *stubFilteredPlaybackForWeb) GetTopItemsFiltered(_ context.Context, f analytics.TopItemsFilter) ([]analytics.TopItemStat, error) {
	out := append([]analytics.TopItemStat(nil), s.items...)
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}
func (s *stubFilteredPlaybackForWeb) GetTopUsers(context.Context, int, int) ([]analytics.TopUserStat, error) {
	return nil, nil
}
func (s *stubFilteredPlaybackForWeb) GetClientStats(context.Context, int, int) ([]analytics.ClientStat, error) {
	return nil, nil
}
func (s *stubFilteredPlaybackForWeb) GetRecentHistory(context.Context, int, int, string, string) ([]analytics.PlaybackHistoryItem, int, error) {
	return nil, 0, nil
}

func TestEmbyAnalyticsAdapterTransientVirtualFolderFailureNotCached(t *testing.T) {
	var failVF atomic.Bool
	failVF.Store(true)
	var vfCalls atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Library/VirtualFolders":
			vfCalls.Add(1)
			if failVF.Load() {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"upstream unavailable"}`))
				return
			}
			_ = json.NewEncoder(w).Encode([]emby.VirtualFolder{
				{Name: "AdultVault", ItemID: "lib-r18-vault", IsAdult: true},
			})
		case "/Items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []emby.MediaItem{
					{ID: "item-r18-parent", Name: "Synthetic Vault Item", Type: "Movie", ParentID: "lib-r18-vault"},
					{ID: "item-r18-flag", Name: "Synthetic Direct Flag", Type: "Movie", IsAdult: true},
					{ID: "item-clean", Name: "Synthetic Clean Item", Type: "Movie", ParentID: "lib-clean"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))
	pb := &stubFilteredPlaybackForWeb{
		items: []analytics.TopItemStat{
			{ItemID: "item-r18-parent", ItemName: "Synthetic Vault Item", ItemType: "Movie", PlayCount: 10},
			{ItemID: "item-r18-flag", ItemName: "Synthetic Direct Flag", ItemType: "Movie", PlayCount: 9},
			{ItemID: "item-clean", ItemName: "Synthetic Clean Item", ItemType: "Movie", PlayCount: 8},
		},
	}
	svc := analytics.NewService(
		analytics.WithEmbyProvider(NewMultiEmbyAnalyticsAdapter(adapter)),
		analytics.WithPlaybackReader(pb),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 1) While VirtualFolders fails transiently, endpoint still returns 200 OK (no 500)
	// and still blocks item-level IsAdult == true.
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=week&exclude_r18=1", nil))
	if w1.Code != http.StatusOK {
		t.Fatalf("degraded status=%d body=%s", w1.Code, w1.Body.String())
	}

	// 2) Upstream recovers: because the transient VirtualFolders error was NOT cached
	// for 5 minutes, the next refresh immediately loads AdultVault and blocks item-r18-parent.
	failVF.Store(false)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=week&exclude_r18=1&refresh=1", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("recovered status=%d body=%s", w2.Code, w2.Body.String())
	}
	var resp analytics.TopMoviesResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 1 || resp.Data[0].ItemID != "item-clean" {
		t.Fatalf("expected item-r18-parent blocked immediately after VirtualFolders recovery, got %+v", resp.Data)
	}
	if vfCalls.Load() < 2 {
		t.Fatalf("expected VirtualFolders to be retried after transient failure, calls=%d", vfCalls.Load())
	}
}

func TestEmbyAnalyticsAdapterFilterAdultItemsBridgesLegacyNumericIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]emby.VirtualFolder{
				{Name: "AdultVault", ItemID: "lib-r18-vault", IsAdult: true},
				{Name: "NormalShows", ItemID: "lib-normal-tv", IsAdult: false},
			})
		case "/Items":
			q := r.URL.Query()
			if term := strings.TrimSpace(q.Get("SearchTerm")); term != "" {
				switch strings.ToLower(term) {
				case "synthetic vault series":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"Items": []emby.MediaItem{
							{ID: "fbz-series-r18", Name: "Synthetic Vault Series", Type: "Series", ParentID: "lib-r18-vault"},
						},
					})
				case "synthetic clean series":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"Items": []emby.MediaItem{
							{ID: "fbz-series-clean", Name: "Synthetic Clean Series", Type: "Series", ParentID: "lib-normal-tv"},
						},
					})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"Items": []emby.MediaItem{}})
				}
				return
			}
			ids := strings.Split(q.Get("Ids"), ",")
			byID := map[string]emby.MediaItem{
				"fbz-series-r18":   {ID: "fbz-series-r18", Name: "Synthetic Vault Series", Type: "Series", ParentID: "lib-r18-vault"},
				"fbz-series-clean": {ID: "fbz-series-clean", Name: "Synthetic Clean Series", Type: "Series", ParentID: "lib-normal-tv"},
			}
			var found []emby.MediaItem
			for _, id := range ids {
				if it, ok := byID[strings.TrimSpace(id)]; ok {
					found = append(found, it)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": found})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))
	blocked, err := adapter.FilterAdultItems(context.Background(), []analytics.TopItemStat{
		{ItemID: "1002001", ItemName: "Synthetic Vault Series - S01E02 - Part 2", ItemType: "Episode"},
		{ItemID: "1002002", ItemName: "Synthetic Clean Series - S01E01 - Pilot", ItemType: "Episode"},
	})
	if err != nil {
		t.Fatalf("FilterAdultItems: %v", err)
	}
	if !blocked["1002001"] {
		t.Fatalf("expected legacy numeric R18 episode 1002001 to be blocked via ResolveLegacyItems bridge: %v", blocked)
	}
	if blocked["1002002"] {
		t.Fatalf("expected legacy numeric clean episode 1002002 NOT to be blocked: %v", blocked)
	}
}

