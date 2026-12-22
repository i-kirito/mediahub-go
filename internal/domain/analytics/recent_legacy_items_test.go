package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// legacyResolverFake is an EmbyProvider that also resolves legacy playback item
// IDs and recent posters, mirroring the production EmbyAnalyticsAdapter.
type legacyResolverFake struct {
	fakeEmbyProvider
	resolutions map[string]LegacyItemResolution
	posters     map[string]ItemPosterInfo
	resolveErr  error
}

func (f *legacyResolverFake) ResolveLegacyItems(_ context.Context, rows []LegacyItemRow) (map[string]LegacyItemResolution, error) {
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	out := make(map[string]LegacyItemResolution, len(rows))
	for _, row := range rows {
		if res, ok := f.resolutions[row.ItemID]; ok {
			out[row.ItemID] = res
		}
	}
	return out, nil
}

func (f *legacyResolverFake) ResolveRecentPosters(_ context.Context, itemIDs []string) (map[string]ItemPosterInfo, error) {
	out := make(map[string]ItemPosterInfo, len(itemIDs))
	for _, id := range itemIDs {
		if info, ok := f.posters[id]; ok {
			out[id] = info
		}
	}
	return out, nil
}

type fakeItemLinker struct {
	calls int
}

func (f *fakeItemLinker) BuildItemURL(itemID, itemType string) string {
	f.calls++
	if itemID == "" {
		return ""
	}
	if itemType == "Series" || itemType == "Episode" {
		return "https://fbz.example.net/tv/" + itemID
	}
	return "https://fbz.example.net/movie/" + itemID
}

// TestRecentActivityResolvesLegacyItemIDsAndLinks verifies the FBZ-switch
// compatibility of GET /api/stats/recent:
//   - legacy (pre-FBZ) numeric item IDs are mapped to current FBZ UUIDs, so
//     ItemId/PosterItemId/SeriesId/ItemUrl all key off the same current ID;
//   - unmappable rows keep their legacy ID but get no ItemUrl (no dead link);
//   - user names resolve through the (merged) user directory.
func TestRecentActivityResolvesLegacyItemIDsAndLinks(t *testing.T) {
	seriesUUID := "03b9d094-07f6-4545-b680-8d217bff2e08"
	movieUUID := "febb0119-d6b1-491e-b490-3c3a2cc6333a"

	emby := &legacyResolverFake{
		fakeEmbyProvider: fakeEmbyProvider{
			users: []EmbyUserBrief{
				{ID: "d0b7859e-f964-4022-8a35-04934a98c91c", Name: "ikirito"},
				{ID: "d7cd3674abea439aaf2e5f9870e47dbd", Name: "ikirito-legacy"},
			},
		},
		resolutions: map[string]LegacyItemResolution{
			"2188663": {
				LegacyID: "2188663", ItemID: seriesUUID, ItemType: "Series",
				SeriesID: seriesUUID, SeriesName: "你好，我是警察", Mapped: true,
			},
			"1884409": {
				LegacyID: "1884409", ItemID: movieUUID, ItemType: "Movie", Mapped: true,
			},
			// "9999999" deliberately unmapped.
		},
		posters: map[string]ItemPosterInfo{
			seriesUUID: {PosterItemID: seriesUUID, ImageTag: "tag-series"},
			movieUUID:  {PosterItemID: movieUUID, ImageTag: "tag-movie"},
		},
	}
	playback := &fakePlaybackReader{
		history: []PlaybackHistoryItem{
			{DateCreated: "2026-12-17 10:23:14", UserID: "d7cd3674abea439aaf2e5f9870e47dbd", ItemID: "2188663", ItemName: "你好，我是警察 - s01e07 - 第 7 集", ItemType: "Episode", PlayDuration: 778},
			{DateCreated: "2026-12-17 10:21:29", UserID: "d7cd3674abea439aaf2e5f9870e47dbd", ItemID: "1884409", ItemName: "老江湖", ItemType: "Movie", PlayDuration: 98},
			{DateCreated: "2026-12-17 09:00:00", UserID: "d0b7859e-f964-4022-8a35-04934a98c91c", ItemID: "ffeed4d7-f186-43b9-8219-e58966edb9d3", ItemName: "捉迷藏：0秒前的女友", ItemType: "Series", PlayDuration: 60},
			{DateCreated: "2026-12-17 08:00:00", UserID: "d0b7859e-f964-4022-8a35-04934a98c91c", ItemID: "9999999", ItemName: "已删除的片子", ItemType: "Movie", PlayDuration: 30},
		},
	}
	linker := &fakeItemLinker{}
	svc := NewService(
		WithEmbyProvider(emby),
		WithPlaybackReader(playback),
		WithItemLinkBuilder(linker),
		WithClock(func() time.Time { return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) }),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all&limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string                     `json:"status"`
		Data   []LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Status != "success" || len(payload.Data) != 4 {
		t.Fatalf("unexpected payload: %s", rec.Body.String())
	}
	byItem := map[string]LegacyRecentActivityItem{}
	for _, row := range payload.Data {
		byItem[row.ItemID] = row
	}

	// Mapped episode → series UUID everywhere.
	ep := byItem[seriesUUID]
	if ep.ItemID != seriesUUID {
		t.Fatalf("episode row must carry the resolved series ID: %+v", payload.Data)
	}
	if ep.SeriesID != seriesUUID || ep.SeriesName != "你好，我是警察" {
		t.Fatalf("series identity missing: %+v", ep)
	}
	if ep.ItemUrl != "https://fbz.example.net/tv/"+seriesUUID {
		t.Fatalf("episode ItemUrl = %q", ep.ItemUrl)
	}
	if ep.PosterItemID != seriesUUID || ep.ImageTag != "tag-series" {
		t.Fatalf("episode poster = %+v", ep)
	}
	if ep.UserName != "ikirito-legacy" {
		t.Fatalf("legacy user name must resolve: %+v", ep)
	}

	// Mapped movie → movie UUID + movie URL.
	mov := byItem[movieUUID]
	if mov.ItemUrl != "https://fbz.example.net/movie/"+movieUUID {
		t.Fatalf("movie ItemUrl = %q", mov.ItemUrl)
	}
	if mov.PosterItemID != movieUUID {
		t.Fatalf("movie poster = %+v", mov)
	}

	// Current-server UUID row passes through untouched and gets a URL.
	uuidRow := byItem["ffeed4d7-f186-43b9-8219-e58966edb9d3"]
	if uuidRow.ItemUrl == "" {
		t.Fatalf("uuid row must get an ItemUrl: %+v", uuidRow)
	}
	if uuidRow.UserName != "ikirito" {
		t.Fatalf("fbz user name = %+v", uuidRow)
	}

	// Unmapped legacy row keeps its ID but must NOT carry a dead link.
	missing := byItem["9999999"]
	if missing.ItemID != "9999999" {
		t.Fatalf("unmapped row must keep legacy ID: %+v", missing)
	}
	if missing.ItemUrl != "" {
		t.Fatalf("unmapped row must not carry ItemUrl: %+v", missing)
	}
	if missing.PosterItemID != "" {
		t.Fatalf("unmapped row must not carry a poster: %+v", missing)
	}
}

// TestRecentActivityWithoutResolverDegrates verifies that when no legacy
// resolver is wired (e.g. plain Emby server), rows pass through unchanged and
// no URLs are fabricated.
func TestRecentActivityWithoutResolverDegrates(t *testing.T) {
	emby := &fakeEmbyProvider{
		users: []EmbyUserBrief{{ID: "u-1", Name: "alice"}},
	}
	playback := &fakePlaybackReader{
		history: []PlaybackHistoryItem{
			{DateCreated: "2026-12-17 10:00:00", UserID: "u-1", ItemID: "2188663", ItemName: "老片", ItemType: "Movie"},
		},
	}
	svc := NewService(WithEmbyProvider(emby), WithPlaybackReader(playback))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var payload struct {
		Data []LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("payload = %s", rec.Body.String())
	}
	row := payload.Data[0]
	if row.ItemID != "2188663" || row.ItemUrl != "" {
		t.Fatalf("row must pass through without URL: %+v", row)
	}
}

// TestLiveSessionsCarryItemUrl verifies the live-session payload carries the
// ready-made jump URL for current-server item IDs.
func TestLiveSessionsCarryItemUrl(t *testing.T) {
	emby := &fakeEmbyProvider{
		sessions: []ActiveSession{
			{
				SessionID: "s-1", UserID: "u-1", UserName: "alice",
				ItemID: "febb0119-d6b1-491e-b490-3c3a2cc6333a", ItemName: "午夜规则",
				ItemType: "Series", PrimaryImageItemID: "febb0119-d6b1-491e-b490-3c3a2cc6333a",
			},
			{
				SessionID: "s-2", UserID: "u-1", UserName: "alice",
				ItemID: "2188663", ItemName: "旧片", ItemType: "Movie",
			},
		},
	}
	linker := &fakeItemLinker{}
	svc := NewService(WithEmbyProvider(emby), WithItemLinkBuilder(linker))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/live", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var payload struct {
		Data []LegacyLiveSession `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) != 2 {
		t.Fatalf("payload = %s", rec.Body.String())
	}
	if payload.Data[0].ItemUrl != "https://fbz.example.net/tv/febb0119-d6b1-491e-b490-3c3a2cc6333a" {
		t.Fatalf("live ItemUrl = %q", payload.Data[0].ItemUrl)
	}
	if payload.Data[1].ItemUrl != "" {
		t.Fatalf("legacy live row must not carry a URL: %+v", payload.Data[1])
	}
}
