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
