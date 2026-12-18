package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
)

type stubPlaybackReader struct{}

func (stubPlaybackReader) GetPlaybackTotals(context.Context, time.Time) (analytics.PlaybackTotals, error) {
	return analytics.PlaybackTotals{}, nil
}
func (stubPlaybackReader) GetPlaybackTrend(context.Context, int) ([]analytics.TrendPoint, error) {
	return nil, nil
}
func (stubPlaybackReader) GetTopMovies(context.Context, int, int) ([]analytics.TopItemStat, error) {
	return []analytics.TopItemStat{
		{ItemID: "ep-1", ItemName: "测试剧集 - S01E05", ItemType: "Episode", PlayCount: 30},
		{ItemID: "movie-9", ItemName: "高分电影", ItemType: "Movie", PlayCount: 12},
	}, nil
}
func (stubPlaybackReader) GetTopUsers(context.Context, int, int) ([]analytics.TopUserStat, error) {
	return nil, nil
}
func (stubPlaybackReader) GetClientStats(context.Context, int, int) ([]analytics.ClientStat, error) {
	return nil, nil
}
func (stubPlaybackReader) GetRecentHistory(context.Context, int, int, string, string) ([]analytics.PlaybackHistoryItem, int, error) {
	return nil, 0, nil
}

func TestPortalExploreAdapterUsesEmbySortAndSeriesPoster(t *testing.T) {
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/Items" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.Query().Get("SortBy") {
		case "CommunityRating":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
				{"Id": "m1", "Name": "高分电影", "Type": "Movie", "CommunityRating": 9.1},
				{"Id": "m2", "Name": "低分电影", "Type": "Movie", "CommunityRating": 6.0},
				{"Id": "m3", "Name": "八分剧", "Type": "Series", "CommunityRating": 8.4},
			}})
		case "DateCreated":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
				{"Id": "1", "Genres": []string{"剧情", "科幻"}},
				{"Id": "2", "Genres": []string{"剧情"}},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
				{"Id": "ep-1", "Type": "Episode", "SeriesId": "series-1"},
				{"Id": "movie-9", "Type": "Movie"},
			}})
		}
	}))
	defer embySrv.Close()

	embyClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL:    embySrv.URL,
		APIKey:     "test-emby-key",
		HTTPClient: embySrv.Client(),
	})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}
	analyticsSvc := analytics.NewService(analytics.WithPlaybackReader(stubPlaybackReader{}))
	adapter := NewPortalExploreAdapter(analyticsSvc, embyClient)
	ctx := context.Background()

	rated, err := adapter.TopRated(ctx)
	if err != nil {
		t.Fatalf("TopRated: %v", err)
	}
	if len(rated) != 2 {
		t.Fatalf("expected two 8-9.8 rated candidates, got %+v", rated)
	}
	for _, it := range rated {
		if it.CommunityRating < 8.0 || it.CommunityRating > 9.8 {
			t.Fatalf("rating filter leaked %+v", it)
		}
	}
	genres, err := adapter.Genres(ctx)
	if err != nil {
		t.Fatalf("Genres: %v", err)
	}
	if len(genres) != 2 || genres[0].Name != "剧情" || genres[0].Pct != 100 {
		t.Fatalf("unexpected genres: %+v", genres)
	}

	episodes, err := adapter.TopPlayed(ctx, "episode", 10)
	if err != nil {
		t.Fatalf("TopPlayed episode: %v", err)
	}
	if len(episodes) != 1 || episodes[0].PosterID != "series-1" || episodes[0].SmartPoster == "" {
		t.Fatalf("expected episode poster resolved to series, got %+v", episodes)
	}
	movies, err := adapter.TopPlayed(ctx, "movie", 10)
	if err != nil {
		t.Fatalf("TopPlayed movie: %v", err)
	}
	if len(movies) != 1 || movies[0].ItemID != "movie-9" || movies[0].PosterID != "movie-9" {
		t.Fatalf("unexpected movie top played: %+v", movies)
	}
}
