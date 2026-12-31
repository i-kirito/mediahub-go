package emby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFBZRankingsAuthLimitClampStringTMDBIDAndSync(t *testing.T) {
	const apiKey = "fbz-ranking-secret-key-9988"

	var gotCatalogQuery, gotChartQuery string
	var gotSyncCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != apiKey {
			t.Errorf("missing or wrong X-Emby-Token header: got %q", r.Header.Get("X-Emby-Token"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Never leak api_key into URL query string
		if strings.Contains(r.URL.RawQuery, "api_key") || strings.Contains(r.URL.RawQuery, apiKey) {
			t.Errorf("api_key leaked into query string: %s", r.URL.RawQuery)
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == fbzRankingsPath:
			chart := r.URL.Query().Get("chart")
			if chart == "" {
				gotCatalogQuery = r.URL.RawQuery
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tab":          "external",
					"totalCount":   0,
					"matchedCount": 0,
					"missingCount": 0,
					"availableCharts": []map[string]any{
						{
							"chartKey":     "tmdb_popular_movies",
							"name":         "TMDB 热门电影",
							"sourcePlugin": "tmdb",
							"description":  "近期热门电影",
							"kind":         "movie",
							"icon":         "film",
							"itemCount":    50,
							"syncedAt":     "2026-12-29T10:00:00Z",
						},
						{
							"chartKey":     "bangumi_today",
							"name":         "Bangumi 今日放送",
							"sourcePlugin": "bangumi",
							"description":  "今日新番",
							"kind":         "series",
							"icon":         "tv",
							"itemCount":    25,
							"syncedAt":     "2026-12-29T10:00:00Z",
						},
					},
					"items": []any{},
				})
				return
			}
			gotChartQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tab":             "external",
				"chartKey":        chart,
				"chartName":       "TMDB 热门电影",
				"availableCharts": []any{},
				"items": []map[string]any{
					{
						"rank":          1,
						"chartRank":     1,
						"id":            "item-uuid-1",
						"itemType":      "movie",
						"detailType":    "movie",
						"title":         "测试电影 A",
						"originalTitle": "Test Movie A",
						"year":          "2026",
						"rating":        "8.6",
						"poster":        "/Items/item-uuid-1/Images/Primary",
						"isAdult":       false,
						"inLibrary":     true,
						"tmdbId":        "1457866",
						"doubanId":      "",
					},
					{
						"rank":       2,
						"chartRank":  2,
						"itemType":   "series",
						"detailType": "tv",
						"title":      "测试剧集 B",
						"year":       2025,
						"rating":     9.1,
						"poster":     "http://lain.bgm.tv/pic/cover/l/aa/bb/12345_test.jpg",
						"isAdult":    true,
						"inLibrary":  false,
						"tmdbId":     "",
						"doubanId":   "513878",
					},
				},
			})
			return
		case r.Method == http.MethodPost && r.URL.Path == fbzRankingsSyncPath:
			gotSyncCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"chartsUpdated":  36,
				"entriesWritten": 1280,
			})
			return
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Note: client configured with /emby suffix must strip it for FBZ native /api/rankings.
	client := NewClient(srv.URL+"/emby", apiKey, 5*time.Second)
	ctx := context.Background()

	charts, err := client.ListExternalRankingCharts(ctx)
	if err != nil {
		t.Fatalf("ListExternalRankingCharts: %v", err)
	}
	if len(charts) != 2 || charts[0].ChartKey != "tmdb_popular_movies" || charts[1].ChartKey != "bangumi_today" {
		t.Fatalf("unexpected charts: %+v", charts)
	}
	if !strings.Contains(gotCatalogQuery, "tab=external") || !strings.Contains(gotCatalogQuery, "limit=1") {
		t.Fatalf("unexpected catalog query: %s", gotCatalogQuery)
	}

	// Request limit > 100 MUST be clamped to 100.
	resp, err := client.FetchExternalRankings(ctx, "tmdb_popular_movies", 250)
	if err != nil {
		t.Fatalf("FetchExternalRankings: %v", err)
	}
	if !strings.Contains(gotChartQuery, "limit=100") {
		t.Fatalf("expected limit clamped to 100, got query: %s", gotChartQuery)
	}
	if !strings.Contains(gotChartQuery, "chart=tmdb_popular_movies") {
		t.Fatalf("expected chart param in query, got: %s", gotChartQuery)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(resp.Items))
	}
	if resp.Items[0].ParsedTMDBID() != 1457866 || int(resp.Items[0].Year) != 2026 || float64(resp.Items[0].Rating) != 8.6 || !resp.Items[0].InLibrary {
		t.Fatalf("unexpected item[0]: %+v", resp.Items[0])
	}
	if resp.Items[1].ParsedTMDBID() != 0 || !resp.Items[1].IsAdult || string(resp.Items[1].DoubanID) != "513878" {
		t.Fatalf("unexpected item[1]: %+v", resp.Items[1])
	}

	syncRes, err := client.SyncExternalRankingCharts(ctx)
	if err != nil {
		t.Fatalf("SyncExternalRankingCharts: %v", err)
	}
	if gotSyncCalls != 1 || syncRes.ChartsUpdated != 36 || syncRes.EntriesWritten != 1280 {
		t.Fatalf("unexpected sync result: %+v (calls=%d)", syncRes, gotSyncCalls)
	}
}

func TestFBZRankingsErrorsRedirectsAndUnconfigured(t *testing.T) {
	ctx := context.Background()

	// Unconfigured client returns ErrNotConfigured.
	unconfigured := NewClient("", "", time.Second)
	if _, err := unconfigured.ListExternalRankingCharts(ctx); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}
	if _, err := unconfigured.SyncExternalRankingCharts(ctx); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured on sync, got %v", err)
	}

	// Redirect must NOT be followed (prevents X-Emby-Token leakage).
	var redirectTargetHit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", http.StatusTemporaryRedirect, ""},
		{"html_login", http.StatusOK, "<html><body>login</body></html>"},
		{"unrelated_json", http.StatusOK, `{"hello":"world"}`},
		{"upstream_502", http.StatusBadGateway, "bad gateway"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", target.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := NewClient(srv.URL, "secret-token", time.Second)
			if _, err := c.ListExternalRankingCharts(ctx); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
	if redirectTargetHit {
		t.Fatal("redirect target must never be contacted")
	}
}

func TestFBZRankingsTimeoutNotTruncatedByClientDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == fbzRankingsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tab":             "external",
				"chartKey":        "slow_chart",
				"availableCharts": []any{},
				"items": []map[string]any{
					{
						"rank":       1,
						"itemType":   "movie",
						"detailType": "movie",
						"title":      "慢查询测试影片",
						"year":       2026,
						"rating":     8.4,
						"tmdbId":     "123456",
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == fbzRankingsSyncPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"chartsUpdated":  12,
				"entriesWritten": 420,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Default HTTPClient timeout (50ms) is shorter than server latency (120ms);
	// fbzRankingsCall must rely on its own 15s/30s context timeout instead.
	client := NewClient(srv.URL, "secret", 50*time.Millisecond)
	ctx := context.Background()

	resp, err := client.FetchExternalRankings(ctx, "slow_chart", 10)
	if err != nil {
		t.Fatalf("FetchExternalRankings must not be truncated by 50ms client timeout: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].Title != "慢查询测试影片" {
		t.Fatalf("unexpected rankings response: %+v", resp)
	}

	syncRes, err := client.SyncExternalRankingCharts(ctx)
	if err != nil {
		t.Fatalf("SyncExternalRankingCharts must not be truncated by 50ms client timeout: %v", err)
	}
	if syncRes.ChartsUpdated != 12 || syncRes.EntriesWritten != 420 {
		t.Fatalf("unexpected sync result: %+v", syncRes)
	}
}

func TestFBZRankingsRejectsMismatchedUpstreamChartKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tab":             "external",
			"chartKey":        "other_chart",
			"availableCharts": []any{},
			"items":           []any{},
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "secret", 2*time.Second)
	_, err := client.FetchExternalRankings(context.Background(), "deleted_chart", 10)
	if err == nil {
		t.Fatal("expected error when upstream silently falls back to a different chartKey")
	}
	if !strings.Contains(err.Error(), "deleted_chart") || !strings.Contains(err.Error(), "other_chart") {
		t.Fatalf("expected error to mention requested and returned chart keys, got: %v", err)
	}
}

func TestFBZ0270SimplifiedDomesticChartNames(t *testing.T) {
	chartsFixture := []map[string]any{
		{
			"chartKey":     "lighthouse_tv_play",
			"name":         "国内剧集播放榜",
			"sourcePlugin": "lighthouse",
			"description":  "FBZ v0.2.70 精简国内剧集播放榜",
			"kind":         "series",
			"itemCount":    30,
			"syncedAt":     "2026-12-31T00:00:00Z",
		},
		{
			"chartKey":     "lighthouse_tv_tencent",
			"name":         "国内腾讯热度榜",
			"sourcePlugin": "lighthouse",
			"description":  "FBZ v0.2.70 精简国内腾讯热度榜",
			"kind":         "series",
			"itemCount":    25,
			"syncedAt":     "2026-12-31T00:00:00Z",
		},
		{
			"chartKey":     "lighthouse_movie_now",
			"name":         "国内院线票房榜",
			"sourcePlugin": "lighthouse",
			"description":  "FBZ v0.2.70 精简国内院线票房榜",
			"kind":         "movie",
			"itemCount":    20,
			"syncedAt":     "2026-12-31T00:00:00Z",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == fbzRankingsPath:
			chart := r.URL.Query().Get("chart")
			if chart == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tab":             "external",
					"availableCharts": chartsFixture,
					"items":           []any{},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tab":             "external",
				"chartKey":        chart,
				"chartName":       "国内剧集播放榜",
				"availableCharts": chartsFixture,
				"items": []map[string]any{
					{
						"rank":       1,
						"chartRank":  1,
						"itemType":   "series",
						"detailType": "tv",
						"title":      "国内热剧示例",
						"year":       "2026",
						"rating":     "8.4",
						"tmdbId":     "246810",
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL+"/emby", "secret-0270", 5*time.Second)
	ctx := context.Background()

	charts, err := client.ListExternalRankingCharts(ctx)
	if err != nil {
		t.Fatalf("ListExternalRankingCharts: %v", err)
	}
	wantNames := map[string]string{
		"lighthouse_tv_play":    "国内剧集播放榜",
		"lighthouse_tv_tencent": "国内腾讯热度榜",
		"lighthouse_movie_now":  "国内院线票房榜",
	}
	if len(charts) != len(wantNames) {
		t.Fatalf("expected %d charts, got %d", len(wantNames), len(charts))
	}
	for _, ch := range charts {
		if want := wantNames[ch.ChartKey]; ch.Name != want {
			t.Fatalf("chart %s name=%q, want %q", ch.ChartKey, ch.Name, want)
		}
	}

	resp, err := client.FetchExternalRankings(ctx, "lighthouse_tv_play", 20)
	if err != nil {
		t.Fatalf("FetchExternalRankings(lighthouse_tv_play): %v", err)
	}
	if resp.ChartKey != "lighthouse_tv_play" || resp.ChartName != "国内剧集播放榜" || len(resp.Items) != 1 || resp.Items[0].ParsedTMDBID() != 246810 {
		t.Fatalf("unexpected lighthouse_tv_play response: %+v", resp)
	}
}
