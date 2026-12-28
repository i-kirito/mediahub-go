package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type spyPosterResolverEmby struct {
	*fakeEmbyProvider
	calls       [][]string
	hasDeadline []bool
	posters     map[string]ItemPosterInfo
}

func (s *spyPosterResolverEmby) ResolveRecentPosters(ctx context.Context, ids []string) (map[string]ItemPosterInfo, error) {
	cp := append([]string(nil), ids...)
	s.calls = append(s.calls, cp)
	dl, ok := ctx.Deadline()
	s.hasDeadline = append(s.hasDeadline, ok && time.Until(dl) <= 2500*time.Millisecond)
	out := make(map[string]ItemPosterInfo, len(ids))
	for _, id := range ids {
		if info, found := s.posters[id]; found {
			out[id] = info
		}
	}
	return out, nil
}

func TestHandleUserDetails_ResolvesAtMostOneTopFavPoster(t *testing.T) {
	history := make([]PlaybackHistoryItem, 0, 100)
	// Top favorite series played 10 times so it unambiguously wins top_fav.
	for i := 0; i < 10; i++ {
		history = append(history, PlaybackHistoryItem{
			ItemID:       fmt.Sprintf("fav-ep-%d", i),
			ItemName:     fmt.Sprintf("Top Show - s01e%02d", i+1),
			ItemType:     "Episode",
			UserID:       "u-perf",
			UserName:     "perf-user",
			DateCreated:  fmt.Sprintf("2026-12-20 10:%02d:00", i),
			PlayDuration: 1800,
			DeviceName:   "Apple TV",
			Client:       "Infuse",
		})
	}
	// 90 other distinct playback log rows that should NOT be passed to ResolveRecentPosters.
	for i := 0; i < 90; i++ {
		history = append(history, PlaybackHistoryItem{
			ItemID:       fmt.Sprintf("legacy-%d", 200000+i),
			ItemName:     fmt.Sprintf("Other Movie %d", i),
			ItemType:     "Movie",
			UserID:       "u-perf",
			UserName:     "perf-user",
			DateCreated:  fmt.Sprintf("2026-12-19 11:%02d:00", i%60),
			PlayDuration: 1200,
			DeviceName:   "Chrome",
			Client:       "Web",
		})
	}

	emby := &spyPosterResolverEmby{
		fakeEmbyProvider: &fakeEmbyProvider{},
		posters: map[string]ItemPosterInfo{
			"fav-ep-0": {
				PosterItemID: "series-top-show-uuid",
				ImageTag:     "tag-top-show",
			},
		},
	}

	svc := NewService(
		WithPlaybackReader(&fakePlaybackReader{history: history}),
		WithEmbyProvider(emby),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u-perf", nil))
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
	if len(payload.Data.Logs) != 100 {
		t.Fatalf("len(logs) = %d, want 100", len(payload.Data.Logs))
	}
	if payload.Data.TopFav == nil || payload.Data.TopFav.ItemID != "fav-ep-0" {
		t.Fatalf("unexpected top_fav: %+v", payload.Data.TopFav)
	}
	if payload.Data.TopFav.PosterID != "series-top-show-uuid" {
		t.Fatalf("top_fav.PosterId = %q, want series-top-show-uuid", payload.Data.TopFav.PosterID)
	}
	if len(emby.calls) != 1 {
		t.Fatalf("ResolveRecentPosters call count = %d, want 1", len(emby.calls))
	}
	if len(emby.calls[0]) > 1 || len(emby.calls[0]) != 1 || emby.calls[0][0] != "fav-ep-0" {
		t.Fatalf("ResolveRecentPosters ids = %v, want single topFav ID [fav-ep-0]", emby.calls[0])
	}
	if len(emby.hasDeadline) != 1 || !emby.hasDeadline[0] {
		t.Fatalf("expected ResolveRecentPosters context to carry <=2s child timeout")
	}
}
