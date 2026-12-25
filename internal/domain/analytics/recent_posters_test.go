package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

type posterResolvingEmby struct {
	*fakeEmbyProvider
	posters map[string]ItemPosterInfo
}

func (p *posterResolvingEmby) ResolveRecentPosters(_ context.Context, ids []string) (map[string]ItemPosterInfo, error) {
	out := make(map[string]ItemPosterInfo, len(ids))
	for _, id := range ids {
		if info, ok := p.posters[id]; ok {
			out[id] = info
		}
	}
	return out, nil
}

func TestRecentActivityUsesSeriesPosterForEpisodes(t *testing.T) {
	playback := &fakePlaybackReader{history: []PlaybackHistoryItem{
		{ItemID: "ep-1", ItemName: "师兄啊师兄 - s01e67 - 第 67 集", ItemType: "Episode", UserID: "u1", UserName: "alice", DateCreated: "2026-12-17 00:00:00"},
		{ItemID: "movie-1", ItemName: "夜王", ItemType: "Movie", UserID: "u1", UserName: "alice", DateCreated: "2026-12-16 23:00:00"},
	}}
	emby := &posterResolvingEmby{
		fakeEmbyProvider: &fakeEmbyProvider{},
		posters: map[string]ItemPosterInfo{
			"ep-1":    {PosterItemID: "series-1", ImageTag: "series-poster-tag"},
			"movie-1": {PosterItemID: "movie-1", ImageTag: "movie-poster-tag"},
		},
	}
	svc := NewService(WithPlaybackReader(playback), WithEmbyProvider(emby))
	r := chi.NewRouter()
	svc.MountRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string                     `json:"status"`
		Data   []LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) != 2 {
		t.Fatalf("expected 2 items, got %+v", payload.Data)
	}
	if payload.Data[0].ItemID != "ep-1" || payload.Data[0].PosterItemID != "series-1" || payload.Data[0].ImageTag != "series-poster-tag" {
		t.Errorf("unexpected episode item: %+v", payload.Data[0])
	}
	if payload.Data[1].ItemID != "movie-1" || payload.Data[1].PosterItemID != "movie-1" || payload.Data[1].ImageTag != "movie-poster-tag" {
		t.Errorf("unexpected movie item: %+v", payload.Data[1])
	}
}

func TestUserDetailsTopFavAndLogsUseSeriesPoster(t *testing.T) {
	playback := &fakePlaybackReader{history: []PlaybackHistoryItem{
		{ItemID: "ep-1", ItemName: "师兄啊师兄 - s01e67 - 第 67 集", ItemType: "Episode", UserID: "u1", UserName: "alice", DateCreated: "2026-12-17 00:00:00", PlayDuration: 1200},
		{ItemID: "ep-2", ItemName: "师兄啊师兄 - s01e66 - 第 66 集", ItemType: "Episode", UserID: "u1", UserName: "alice", DateCreated: "2026-12-17 00:10:00", PlayDuration: 1300},
	}}
	emby := &posterResolvingEmby{
		fakeEmbyProvider: &fakeEmbyProvider{},
		posters: map[string]ItemPosterInfo{
			"ep-1": {PosterItemID: "series-1", ImageTag: "series-poster-tag"},
			"ep-2": {PosterItemID: "series-1", ImageTag: "series-poster-tag"},
		},
	}
	svc := NewService(WithPlaybackReader(playback), WithEmbyProvider(emby))
	r := chi.NewRouter()
	svc.MountRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string          `json:"status"`
		Data   UserDetailsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Data.TopFav == nil || payload.Data.TopFav.PosterID != "series-1" {
		t.Fatalf("top_fav poster = %+v, want series-1", payload.Data.TopFav)
	}
	if len(payload.Data.Logs) != 2 {
		t.Fatalf("logs = %+v", payload.Data.Logs)
	}
	for _, log := range payload.Data.Logs {
		if log.PosterID != "series-1" {
			t.Errorf("log poster = %q, want series-1", log.PosterID)
		}
		if !strings.Contains(log.SmartPoster, "series-1") {
			t.Errorf("smart_poster = %q, want series-1", log.SmartPoster)
		}
	}
}

func TestRecentActivityPopulatesSeriesIdentityForNativeFBZEpisodes(t *testing.T) {
	epUUID10 := "11111111-1111-4111-8111-000000000010"
	epUUID09 := "11111111-1111-4111-8111-000000000009"
	seriesUUID := "22222222-2222-4222-8222-000000000001"
	movieUUID := "33333333-3333-4333-8333-000000000001"

	var legacyCalledWith []string
	emby := &trackingLegacyAndPosterFake{
		legacyResolverFake: legacyResolverFake{
			fakeEmbyProvider: fakeEmbyProvider{
				users: []EmbyUserBrief{
					{ID: "u-alice", Name: "alice"},
					{ID: "u-bob", Name: "bob"},
				},
			},
			resolutions: map[string]LegacyItemResolution{
				"2000008": {
					LegacyID:   "2000008",
					ItemID:     seriesUUID,
					ItemType:   "Series",
					SeriesID:   seriesUUID,
					SeriesName: "Demo Show",
					Mapped:     true,
				},
			},
			posters: map[string]ItemPosterInfo{
				epUUID10: {
					PosterItemID: seriesUUID,
					ImageTag:     "tag-demo-series",
					SeriesID:     seriesUUID,
					SeriesName:   "Demo Show",
					ItemType:     "Episode",
				},
				epUUID09: {
					PosterItemID: seriesUUID,
					ImageTag:     "tag-demo-series",
					SeriesID:     seriesUUID,
					SeriesName:   "Demo Show",
					ItemType:     "Episode",
				},
				seriesUUID: {
					PosterItemID: seriesUUID,
					ImageTag:     "tag-demo-series",
					ItemType:     "Series",
				},
				movieUUID: {
					PosterItemID: movieUUID,
					ImageTag:     "tag-moviex",
					ItemType:     "Movie",
				},
			},
		},
		onResolveLegacy: func(rows []LegacyItemRow) {
			for _, row := range rows {
				legacyCalledWith = append(legacyCalledWith, row.ItemID)
			}
		},
	}

	playback := &fakePlaybackReader{
		history: []PlaybackHistoryItem{
			{DateCreated: "2026-12-24 21:30:00", UserID: "u-alice", UserName: "alice", ItemID: epUUID10, ItemName: "Demo Show - S01E10", ItemType: "Episode", PlayDuration: 1200},
			// Episode title without "- SxxExx" suffix and initially mis-inferred as Movie before poster lookup.
			{DateCreated: "2026-12-24 21:00:00", UserID: "u-alice", UserName: "alice", ItemID: epUUID09, ItemName: "终局前夜", ItemType: "Movie", PlayDuration: 1180},
			{DateCreated: "2026-12-24 20:30:00", UserID: "u-alice", UserName: "alice", ItemID: "2000008", ItemName: "Demo Show - S01E08", ItemType: "Episode", PlayDuration: 1150},
			{DateCreated: "2026-12-24 20:00:00", UserID: "u-bob", UserName: "bob", ItemID: movieUUID, ItemName: "MovieX", ItemType: "Movie", PlayDuration: 3600},
		},
	}

	linker := &fakeItemLinker{}
	svc := NewService(
		WithPlaybackReader(playback),
		WithEmbyProvider(emby),
		WithItemLinkBuilder(linker),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all&limit=100", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Status string                     `json:"status"`
		Data   []LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Status != "success" || len(payload.Data) != 4 {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	// Native FBZ UUIDs must NOT be sent to ResolveLegacyItems; only numeric legacy ID "2000008" is.
	if len(legacyCalledWith) != 1 || legacyCalledWith[0] != "2000008" {
		t.Fatalf("ResolveLegacyItems called with %v, want only [2000008]", legacyCalledWith)
	}

	// Row 0: Native FBZ episode keeps its episode ItemId while receiving SeriesId/SeriesName and series ItemUrl.
	r0 := payload.Data[0]
	if r0.ItemID != epUUID10 || r0.PosterItemID != seriesUUID || r0.SeriesID != seriesUUID || r0.SeriesName != "Demo Show" {
		t.Fatalf("native FBZ episode S01E10 mismatch: %+v", r0)
	}
	if r0.ItemUrl != "https://fbz.example.net/tv/"+seriesUUID {
		t.Fatalf("native FBZ episode ItemUrl = %q, want series tv URL", r0.ItemUrl)
	}

	// Row 1: Native FBZ episode without SxxExx in title also gets SeriesId, SeriesName, corrected ItemType, and series ItemUrl.
	r1 := payload.Data[1]
	if r1.ItemID != epUUID09 || r1.SeriesID != seriesUUID || r1.SeriesName != "Demo Show" || r1.ItemType != "Episode" {
		t.Fatalf("native FBZ suffix-less episode mismatch: %+v", r1)
	}
	if r1.ItemUrl != "https://fbz.example.net/tv/"+seriesUUID {
		t.Fatalf("native FBZ suffix-less episode ItemUrl = %q, want series tv URL", r1.ItemUrl)
	}

	// Row 2: Legacy numeric episode remains compatible with ResolveLegacyItems.
	r2 := payload.Data[2]
	if r2.ItemID != seriesUUID || r2.SeriesID != seriesUUID || r2.SeriesName != "Demo Show" || r2.ItemType != "Episode" {
		t.Fatalf("legacy mapped episode mismatch: %+v", r2)
	}

	// Row 3: Movie stays unaffected with empty SeriesId/SeriesName.
	r3 := payload.Data[3]
	if r3.ItemID != movieUUID || r3.SeriesID != "" || r3.SeriesName != "" || r3.ItemType != "Movie" {
		t.Fatalf("movie row mismatch: %+v", r3)
	}
	if r3.ItemUrl != "https://fbz.example.net/movie/"+movieUUID {
		t.Fatalf("movie ItemUrl = %q", r3.ItemUrl)
	}
}

type trackingLegacyAndPosterFake struct {
	legacyResolverFake
	onResolveLegacy func([]LegacyItemRow)
}

func (f *trackingLegacyAndPosterFake) ResolveLegacyItems(ctx context.Context, rows []LegacyItemRow) (map[string]LegacyItemResolution, error) {
	if f.onResolveLegacy != nil {
		f.onResolveLegacy(rows)
	}
	return f.legacyResolverFake.ResolveLegacyItems(ctx, rows)
}
