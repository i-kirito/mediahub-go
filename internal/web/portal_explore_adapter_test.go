package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

type customPlaybackReader struct {
	topMovies []analytics.TopItemStat
}

func (c customPlaybackReader) GetPlaybackTotals(context.Context, time.Time) (analytics.PlaybackTotals, error) {
	return analytics.PlaybackTotals{}, nil
}
func (c customPlaybackReader) GetPlaybackTrend(context.Context, int) ([]analytics.TrendPoint, error) {
	return nil, nil
}
func (c customPlaybackReader) GetTopMovies(context.Context, int, int) ([]analytics.TopItemStat, error) {
	return c.topMovies, nil
}
func (c customPlaybackReader) GetTopUsers(context.Context, int, int) ([]analytics.TopUserStat, error) {
	return nil, nil
}
func (c customPlaybackReader) GetClientStats(context.Context, int, int) ([]analytics.ClientStat, error) {
	return nil, nil
}
func (c customPlaybackReader) GetRecentHistory(context.Context, int, int, string, string) ([]analytics.PlaybackHistoryItem, int, error) {
	return nil, 0, nil
}

type stubRecentEmbyProvider struct {
	recent []analytics.RecentMediaItem
}

func (s stubRecentEmbyProvider) GetLibraryCounts(context.Context) (analytics.LibraryCounts, error) {
	return analytics.LibraryCounts{}, nil
}
func (s stubRecentEmbyProvider) GetUserCount(context.Context) (int, error) { return 0, nil }
func (s stubRecentEmbyProvider) GetActiveSessions(context.Context) ([]analytics.ActiveSession, error) {
	return nil, nil
}
func (s stubRecentEmbyProvider) GetRecentlyAdded(context.Context, int) ([]analytics.RecentMediaItem, error) {
	return s.recent, nil
}
func (s stubRecentEmbyProvider) Ping(context.Context) error { return nil }

func TestPortalExploreAdapterAdultGuard(t *testing.T) {
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/Library/VirtualFolders" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Name": "小姐姐", "ItemId": "5d4d3bbb-c001-43df-ae40-a778a58f51ce", "Locations": []string{"/media/links/小姐姐"}, "IsAdult": true},
				{"Name": "电影", "ItemId": "lib-movies", "Locations": []string{"/media/movies"}},
			})
			return
		}
		if r.URL.Path != "/Items" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		if ids := q.Get("Ids"); ids != "" {
			// Only UUID-keyed items exist in FBZ; legacy numeric IDs are absent.
			all := map[string]map[string]any{
				"uuid-adult-flag":   {"Id": "uuid-adult-flag", "Name": "隐藏成人影片", "Type": "Movie", "IsAdult": true},
				"uuid-rating-r18":   {"Id": "uuid-rating-r18", "Name": "R18电影", "Type": "Movie", "OfficialRating": "R18+"},
				"uuid-rating-iii":   {"Id": "uuid-rating-iii", "Name": "香港旧片", "Type": "Movie", "OfficialRating": "III"},
				"uuid-rating-nc17":  {"Id": "uuid-rating-nc17", "Name": "NC17电影", "Type": "Movie", "OfficialRating": "NC-17"},
				"uuid-path-adult":   {"Id": "uuid-path-adult", "Name": "普通名字但成人路径", "Type": "Movie", "Path": "/media/links/小姐姐/demo.mp4"},
				"uuid-parent-adult": {"Id": "uuid-parent-adult", "Name": "普通名字但成人库", "Type": "Movie", "ParentId": "5d4d3bbb-c001-43df-ae40-a778a58f51ce"},
				"uuid-genre-adult":  {"Id": "uuid-genre-adult", "Name": "普通名字但情色流派", "Type": "Movie", "Genres": []string{"情色"}},
				"uuid-clean-movie":  {"Id": "uuid-clean-movie", "Name": "正常院线片", "Type": "Movie", "OfficialRating": "PG-13", "Path": "/media/movies/clean.mkv"},
				"latest-clean":      {"Id": "latest-clean", "Name": "正常新片", "Type": "Movie", "Path": "/media/movies/new.mkv"},
				"latest-hidden-r18": {"Id": "latest-hidden-r18", "Name": "伪装新片", "Type": "Movie", "OfficialRating": "III"},
			}
			var found []map[string]any
			for _, id := range strings.Split(ids, ",") {
				if it, ok := all[strings.TrimSpace(id)]; ok {
					found = append(found, it)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": found})
			return
		}
		if term := q.Get("SearchTerm"); term != "" {
			switch term {
			case "老江湖":
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
					{"Id": "fbz-uuid-laojianghu", "Name": "老江湖", "Type": "Movie", "Path": "/media/movies/老江湖.mkv"},
				}})
			case "F1：狂飙飞车":
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
					{"Id": "fbz-uuid-f1", "Name": "F1: 狂飙飞车", "Type": "Movie", "Path": "/media/movies/F1.mkv"},
				}})
			case "纯数字旧ID成人片":
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
					{"Id": "fbz-uuid-r18-only", "Name": "纯数字旧ID成人片", "Type": "Movie", "OfficialRating": "III"},
				}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{}})
			}
			return
		}
		switch q.Get("SortBy") {
		case "CommunityRating":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
				{"Id": "rated-clean", "Name": "老江湖", "Type": "Movie", "CommunityRating": 8.9, "Path": "/media/movies/a.mkv"},
				{"Id": "rated-r18", "Name": "某片", "Type": "Movie", "CommunityRating": 9.2, "OfficialRating": "R18+"},
				{"Id": "rated-iii", "Name": "某三级片", "Type": "Movie", "CommunityRating": 9.0, "OfficialRating": "III"},
				{"Id": "rated-nc17", "Name": "某NC17", "Type": "Movie", "CommunityRating": 8.8, "OfficialRating": "NC-17"},
				{"Id": "rated-isadult", "Name": "某成人", "Type": "Movie", "CommunityRating": 8.7, "IsAdult": true},
			}})
		case "DateCreated":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{
				{"Id": "g-clean", "Name": "正常片", "Genres": []string{"剧情", "科幻", "情色"}},
				{"Id": "g-adult", "Name": "成人片", "IsAdult": true, "Genres": []string{"成人", "剧情"}},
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

	playback := customPlaybackReader{
		topMovies: []analytics.TopItemStat{
			{ItemID: "2181468", ItemName: "Jinricp 2024-02-19 01_第一季剪辑1080P60帧", ItemType: "Movie", PlayCount: 40},
			{ItemID: "1748496", ItemName: "老江湖", ItemType: "Movie", PlayCount: 24},
			{ItemID: "547259", ItemName: "F1：狂飙飞车", ItemType: "Movie", PlayCount: 17},
			{ItemID: "1118168", ItemName: "SOE-988 秘密捜査官の女 巨乳スパイを呑み込む淫虐の罠", ItemType: "Movie", PlayCount: 17},
			{ItemID: "uuid-adult-flag", ItemName: "隐藏成人影片", ItemType: "Movie", PlayCount: 16},
			{ItemID: "uuid-rating-r18", ItemName: "R18电影", ItemType: "Movie", PlayCount: 15},
			{ItemID: "uuid-rating-iii", ItemName: "香港旧片", ItemType: "Movie", PlayCount: 14},
			{ItemID: "uuid-rating-nc17", ItemName: "NC17电影", ItemType: "Movie", PlayCount: 13},
			{ItemID: "uuid-path-adult", ItemName: "普通名字但成人路径", ItemType: "Movie", PlayCount: 12},
			{ItemID: "uuid-parent-adult", ItemName: "普通名字但成人库", ItemType: "Movie", PlayCount: 11},
			{ItemID: "uuid-genre-adult", ItemName: "普通名字但情色流派", ItemType: "Movie", PlayCount: 10},
			{ItemID: "9990001", ItemName: "纯数字旧ID成人片", ItemType: "Movie", PlayCount: 9},
			{ItemID: "uuid-clean-movie", ItemName: "正常院线片", ItemType: "Movie", PlayCount: 8},
		},
	}
	recentProvider := stubRecentEmbyProvider{
		recent: []analytics.RecentMediaItem{
			{ID: "latest-code", Name: "SOE-988 测试", Type: "Movie"},
			{ID: "latest-meta-adult", Name: "伪装路径", Type: "Movie", Path: "/media/里番/ep1.mkv"},
			{ID: "latest-hidden-r18", Name: "伪装新片", Type: "Movie"},
			{ID: "latest-clean", Name: "正常新片", Type: "Movie", Path: "/media/movies/new.mkv"},
		},
	}
	analyticsSvc := analytics.NewService(
		analytics.WithPlaybackReader(playback),
		analytics.WithEmbyProvider(recentProvider),
	)
	adapter := NewPortalExploreAdapter(analyticsSvc, embyClient)
	ctx := context.Background()

	movies, err := adapter.TopPlayed(ctx, "movie", 10)
	if err != nil {
		t.Fatalf("TopPlayed movie: %v", err)
	}
	if len(movies) != 3 {
		t.Fatalf("expected 3 clean movies, got %d: %+v", len(movies), movies)
	}
	if movies[0].ItemName != "老江湖" || movies[0].PosterID != "fbz-uuid-laojianghu" {
		t.Fatalf("expected 老江湖 aligned to FBZ UUID poster, got %+v", movies[0])
	}
	if movies[1].ItemName != "F1：狂飙飞车" || movies[1].PosterID != "fbz-uuid-f1" {
		t.Fatalf("expected F1 aligned to FBZ UUID poster, got %+v", movies[1])
	}
	if movies[2].ItemName != "正常院线片" || movies[2].PosterID != "uuid-clean-movie" {
		t.Fatalf("expected 正常院线片, got %+v", movies[2])
	}

	latest, err := adapter.LatestMedia(ctx, 10)
	if err != nil {
		t.Fatalf("LatestMedia: %v", err)
	}
	if len(latest) != 1 || latest[0].ID != "latest-clean" {
		t.Fatalf("expected only latest-clean, got %+v", latest)
	}

	rated, err := adapter.TopRated(ctx)
	if err != nil {
		t.Fatalf("TopRated: %v", err)
	}
	if len(rated) != 1 || rated[0].ID != "rated-clean" {
		t.Fatalf("expected only rated-clean, got %+v", rated)
	}

	genres, err := adapter.Genres(ctx)
	if err != nil {
		t.Fatalf("Genres: %v", err)
	}
	for _, g := range genres {
		if g.Name == "情色" || g.Name == "成人" {
			t.Fatalf("adult genre leaked into hub_data: %+v", genres)
		}
	}
}

func TestProxySmartImageRejectsAdultTitle(t *testing.T) {
	h := newProxyPWAHandler(Dependencies{})
	for _, query := range []string{
		"/api/proxy/smart_image?item_id=2181468&type=Primary&name=Jinricp+2024-02-19+01",
		"/api/proxy/smart_image?item_id=1118168&type=Primary&name=SOE-988+test",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, query, nil)
		h.handleProxySmartImage(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("query=%s status=%d, want 404", query, rec.Code)
		}
	}
}
