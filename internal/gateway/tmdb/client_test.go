package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTMDBClientEndpointsAndPosterURL(t *testing.T) {
	const apiKey = "tmdb-secret-key-abc123"

	mux := http.NewServeMux()
	checkKey := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("api_key") != apiKey {
			http.Error(w, `{"status_code":7,"status_message":"Invalid API key: `+apiKey+`"}`, http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/search/multi", func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(SearchResponse{
			Page:         1,
			TotalPages:   1,
			TotalResults: 1,
			Results: []SearchItem{
				{ID: 27205, MediaType: "movie", Title: "盗梦空间", PosterPath: "/qmDpIHrmpJINaRKAfWQfftjCdyi.jpg"},
			},
		})
	})

	mux.HandleFunc("/search/movie", func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(w, r) {
			return
		}
		if r.URL.Query().Get("year") != "2010" {
			http.Error(w, "missing year", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(SearchResponse{
			Page:         1,
			TotalResults: 1,
			Results:      []SearchItem{{ID: 27205, Title: "Inception"}},
		})
	})

	mux.HandleFunc("/search/tv", func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(w, r) {
			return
		}
		if r.URL.Query().Get("first_air_date_year") != "2008" {
			http.Error(w, "missing first_air_date_year", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(SearchResponse{
			Page:         1,
			TotalResults: 1,
			Results:      []SearchItem{{ID: 1396, Name: "Breaking Bad"}},
		})
	})

	mux.HandleFunc("/movie/27205", func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(MovieDetail{
			ID:     27205,
			IMDbID: "tt1375666",
			Title:  "盗梦空间",
		})
	})

	mux.HandleFunc("/tv/1396", func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(TVDetail{
			ID:              1396,
			Name:            "绝命毒师",
			NumberOfSeasons: 5,
		})
	})

	mux.HandleFunc("/tv/1396/season/1", func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(TVSeasonDetail{
			ID:           3572,
			SeasonNumber: 1,
			Episodes: []Episode{
				{ID: 62085, SeasonNumber: 1, EpisodeNumber: 1, Name: "Pilot"},
			},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Verify Stage 0 NewClient compatibility.
	plain := NewClient("  " + apiKey + "  ")
	if !plain.Configured() {
		t.Fatal("expected NewClient to be configured")
	}

	client, err := NewClientWithOptions(Options{
		APIKey:       apiKey,
		BaseURL:      srv.URL,
		ImageBaseURL: "https://image.tmdb.org/t/p/",
		HTTPClient:   srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()

	multi, err := client.SearchMulti(ctx, "盗梦空间", 1)
	if err != nil || len(multi.Results) != 1 || multi.Results[0].DisplayTitle() != "盗梦空间" {
		t.Fatalf("SearchMulti failed: %+v, err=%v", multi, err)
	}

	movSearch, err := client.SearchMovie(ctx, "Inception", 1, WithYear(2010))
	if err != nil || len(movSearch.Results) != 1 || movSearch.Results[0].ID != 27205 {
		t.Fatalf("SearchMovie failed: %+v, err=%v", movSearch, err)
	}

	tvSearch, err := client.SearchTV(ctx, "Breaking Bad", 1, WithYear(2008))
	if err != nil || len(tvSearch.Results) != 1 || tvSearch.Results[0].ID != 1396 {
		t.Fatalf("SearchTV failed: %+v, err=%v", tvSearch, err)
	}

	mov, err := client.GetMovie(ctx, 27205)
	if err != nil || mov.IMDbID != "tt1375666" {
		t.Fatalf("GetMovie failed: %+v, err=%v", mov, err)
	}

	tv, err := client.GetTV(ctx, 1396)
	if err != nil || tv.NumberOfSeasons != 5 {
		t.Fatalf("GetTV failed: %+v, err=%v", tv, err)
	}

	season, err := client.GetTVSeason(ctx, 1396, 1)
	if err != nil || len(season.Episodes) != 1 || season.Episodes[0].EpisodeNumber != 1 {
		t.Fatalf("GetTVSeason failed: %+v, err=%v", season, err)
	}

	if got := client.PosterURL("/abc.jpg", ""); got != "https://image.tmdb.org/t/p/w500/abc.jpg" {
		t.Fatalf("PosterURL default size mismatch: %q", got)
	}
	if got := client.PosterURL("abc.jpg", "original"); got != "https://image.tmdb.org/t/p/original/abc.jpg" {
		t.Fatalf("PosterURL original mismatch: %q", got)
	}
	if got := client.PosterURL("https://cdn.example.com/p.jpg", "w300"); got != "https://cdn.example.com/p.jpg" {
		t.Fatalf("PosterURL full URL mismatch: %q", got)
	}
	if got := client.PosterURL("", "w500"); got != "" {
		t.Fatalf("expected empty PosterURL for empty path, got %q", got)
	}
}

func TestTMDBTrendingEndpoint(t *testing.T) {
	var gotPath, gotPage, gotLang string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotPage = r.URL.Query().Get("page")
		gotLang = r.URL.Query().Get("language")
		_ = json.NewEncoder(w).Encode(SearchResponse{
			Page:    2,
			Results: []SearchItem{{ID: 7, MediaType: "movie", Title: "热门", PosterPath: "/hot.jpg"}},
		})
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		APIKey:     "tmdb-trending-key",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	resp, err := client.Trending(context.Background(), "all", "week", 2)
	if err != nil || resp == nil || len(resp.Results) != 1 {
		t.Fatalf("Trending failed: %+v err=%v", resp, err)
	}
	if gotPath != "/trending/all/week" || gotPage != "2" || gotLang != "zh-CN" {
		t.Fatalf("unexpected trending request path=%q page=%q lang=%q", gotPath, gotPage, gotLang)
	}
}

func TestTMDBTTLCacheAndRateLimitingAndConcurrency(t *testing.T) {
	const apiKey = "tmdb-cache-rate-key"

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(MovieDetail{ID: 42, Title: "Cached Movie"})
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var sleepCalls atomic.Int32
	client, err := NewClientWithOptions(Options{
		APIKey:         apiKey,
		BaseURL:        srv.URL,
		HTTPClient:     srv.Client(),
		CacheTTL:       5 * time.Minute,
		RateLimitRPS:   2,
		RateLimitBurst: 1,
		NowFunc:        nowFn,
		SleepFunc: func(ctx context.Context, d time.Duration) error {
			sleepCalls.Add(1)
			advance(d)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()

	// Concurrent first fetch & cached reads under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := client.GetMovie(ctx, 42)
			if err != nil || m.Title != "Cached Movie" {
				t.Errorf("GetMovie concurrent: %+v, err=%v", m, err)
			}
		}()
	}
	wg.Wait()

	hitsBeforeTTL := hits.Load()
	// Subsequent cached read within TTL must not hit server.
	if _, err := client.GetMovie(ctx, 42); err != nil {
		t.Fatalf("GetMovie cached: %v", err)
	}
	if hits.Load() != hitsBeforeTTL {
		t.Fatalf("expected cache hit without HTTP call, hits=%d -> %d", hitsBeforeTTL, hits.Load())
	}

	// Expire cache and verify rate limiter throttles back-to-back cache misses.
	advance(6 * time.Minute)
	if _, err := client.GetMovie(ctx, 42); err != nil {
		t.Fatalf("GetMovie after TTL: %v", err)
	}
	if hits.Load() <= hitsBeforeTTL {
		t.Fatalf("expected cache refresh after TTL expiration")
	}

	// Exhaust burst (1) on uncached query and force rate limiter wait.
	client.ClearCache()
	_, _ = client.GetMovie(ctx, 42)
	client.ClearCache()
	_, _ = client.GetMovie(ctx, 42)
	if sleepCalls.Load() == 0 {
		t.Fatal("expected rate limiter SleepFunc to be invoked after burst exhaustion")
	}
}

func TestTMDBErrorRedactsAPIKeyAndInvalidProxy(t *testing.T) {
	const apiKey = "super-secret-tmdb-api-key-999"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"status_code":7,"status_message":"Invalid api_key=`+apiKey+`"}`, http.StatusUnauthorized)
	}))
	client := NewClient(apiKey)
	client.baseURL = srv.URL

	_, err := client.SearchMulti(context.Background(), "Matrix", 1)
	if err == nil {
		t.Fatal("expected 401 error")
	}
	if strings.Contains(err.Error(), apiKey) {
		t.Fatalf("APIError leaked api_key: %q", err.Error())
	}

	// Close server so http.Client.Do fails with *url.Error containing "?api_key=..."
	srv.Close()
	_, netErr := client.GetMovie(context.Background(), 603)
	if netErr == nil {
		t.Fatal("expected network error after server close")
	}
	if strings.Contains(netErr.Error(), apiKey) {
		t.Fatalf("network error leaked api_key: %q", netErr.Error())
	}

	if _, err := NewClientWithOptions(Options{
		APIKey:   apiKey,
		ProxyURL: "ftp://bad-scheme:8080",
	}); !errors.Is(err, ErrInvalidProxyURL) {
		t.Fatalf("expected ErrInvalidProxyURL, got %v", err)
	}
}
