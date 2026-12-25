package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
)

// recentAdapterPlaybackStub implements analytics.PlaybackReader with synthetic rows for /api/stats/recent integration test.
type recentAdapterPlaybackStub struct {
	analytics.PlaybackReader
	history []analytics.PlaybackHistoryItem
}

func (s *recentAdapterPlaybackStub) GetRecentHistory(_ context.Context, limit, _ int, _, _ string) ([]analytics.PlaybackHistoryItem, int, error) {
	if limit > 0 && limit < len(s.history) {
		return s.history[:limit], len(s.history), nil
	}
	return s.history, len(s.history), nil
}

func TestEmbyAnalyticsAdapterResolveRecentPostersIncludesSeriesIdentity(t *testing.T) {
	epUUID1 := "11111111-1111-4111-8111-000000000010"
	epUUID2 := "11111111-1111-4111-8111-000000000009"
	seriesUUID := "22222222-2222-4222-8222-000000000001"
	movieUUID := "33333333-3333-4333-8333-000000000001"

	byID := map[string]emby.MediaItem{
		epUUID1: {
			ID:                    epUUID1,
			Name:                  "Episode 10",
			Type:                  "Episode",
			SeriesID:              seriesUUID,
			SeriesName:            "Demo Show",
			SeriesPrimaryImageTag: "series-tag-1",
			ImageTags:             map[string]string{"Primary": "ep-still-10"},
		},
		epUUID2: {
			ID:         epUUID2,
			Name:       "Episode 9 Without Series Tag",
			Type:       "Episode",
			SeriesID:   seriesUUID,
			SeriesName: "Demo Show",
		},
		movieUUID: {
			ID:        movieUUID,
			Name:      "MovieX",
			Type:      "Movie",
			ImageTags: map[string]string{"Primary": "movie-tag-1"},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items":
			rawIDs := strings.Split(r.URL.Query().Get("Ids"), ",")
			items := make([]emby.MediaItem, 0, len(rawIDs))
			for _, id := range rawIDs {
				id = strings.TrimSpace(id)
				if item, ok := byID[id]; ok {
					items = append(items, item)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items":            items,
				"TotalRecordCount": len(items),
			})
		case "/Users":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]emby.User{
				{ID: "u-alice", Name: "alice"},
				{ID: "u-bob", Name: "bob"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))
	multi := NewMultiEmbyAnalyticsAdapter(adapter)

	got, err := multi.ResolveRecentPosters(context.Background(), []string{epUUID1, epUUID2, movieUUID})
	if err != nil {
		t.Fatalf("ResolveRecentPosters: %v", err)
	}

	p1 := got[epUUID1]
	if p1.PosterItemID != seriesUUID || p1.ImageTag != "series-tag-1" || p1.SeriesID != seriesUUID || p1.SeriesName != "Demo Show" || p1.ItemType != "Episode" {
		t.Fatalf("epUUID1 poster info = %+v", p1)
	}
	p2 := got[epUUID2]
	if p2.PosterItemID != seriesUUID || p2.SeriesID != seriesUUID || p2.SeriesName != "Demo Show" || p2.ItemType != "Episode" {
		t.Fatalf("epUUID2 poster info = %+v", p2)
	}
	pm := got[movieUUID]
	if pm.PosterItemID != movieUUID || pm.ImageTag != "movie-tag-1" || pm.SeriesID != "" || pm.SeriesName != "" || pm.ItemType != "Movie" {
		t.Fatalf("movieUUID poster info = %+v", pm)
	}

	// Verify end-to-end with analytics.Service + ItemURLBuilder in FBZ mode.
	playback := &recentAdapterPlaybackStub{
		history: []analytics.PlaybackHistoryItem{
			{DateCreated: "2026-12-24 21:10:00", UserID: "u-alice", UserName: "alice", ItemID: epUUID1, ItemName: "Episode 10", ItemType: "Episode"},
			{DateCreated: "2026-12-24 21:00:00", UserID: "u-bob", UserName: "bob", ItemID: movieUUID, ItemName: "MovieX", ItemType: "Movie"},
		},
	}
	svc := analytics.NewService(
		analytics.WithEmbyProvider(multi),
		analytics.WithPlaybackReader(playback),
		analytics.WithItemLinkBuilder(NewItemURLBuilder(EmbyLinkStyleFBZ, "https://fbz.example.com")),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all&limit=100", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/stats/recent status = %d body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string                               `json:"status"`
		Data   []analytics.LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) != 2 {
		t.Fatalf("len(data) = %d, want 2", len(payload.Data))
	}
	if payload.Data[0].ItemID != epUUID1 || payload.Data[0].SeriesID != seriesUUID || payload.Data[0].SeriesName != "Demo Show" {
		t.Fatalf("FBZ episode row missing series metadata: %+v", payload.Data[0])
	}
	if payload.Data[0].ItemUrl != "https://fbz.example.com/tv/"+seriesUUID {
		t.Fatalf("FBZ episode ItemUrl = %q, want series /tv/ route", payload.Data[0].ItemUrl)
	}
	if payload.Data[1].ItemID != movieUUID || payload.Data[1].SeriesID != "" || payload.Data[1].ItemUrl != "https://fbz.example.com/movie/"+movieUUID {
		t.Fatalf("FBZ movie row mismatch: %+v", payload.Data[1])
	}
}

func TestFrontendRecentPlayCollapseNodeSuite(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH")
	}
	testScript := filepath.Join("..", "..", "frontend", "tests", "recent_play_collapse.test.cjs")
	cmd := exec.Command(nodeBin, "--test", testScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("frontend recent_play_collapse.test.cjs failed: %v\n%s", err, string(out))
	}
}
