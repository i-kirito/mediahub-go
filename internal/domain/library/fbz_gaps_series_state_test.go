package library

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
)

func TestFBZGapsSeriesStatusExposureFilteringAndLegacyCacheCompat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/admin/missing-episodes/summary":
			fmt.Fprint(w, `{"totalMissing":3,"affectedSeriesCount":3,"libraries":[{"libraryId":"lib-1","libraryName":"国漫","missingCount":3}]}`)
		case "/api/admin/missing-episodes":
			fmt.Fprint(w, `{
				"items": [
					{
						"id": 1, "seriesId": "S-ENDED", "seriesTitle": "完结剧", "seriesStatus": "Ended",
						"seasonNumber": 1, "episodeNumber": 4, "airDate": "2023-12-08", "status": "missing",
						"tmdbId": "241007", "libraryId": "lib-1", "libraryName": "国漫"
					},
					{
						"id": 2, "seriesId": "S-ONGOING", "seriesTitle": "连载剧", "seriesStatus": "Returning Series",
						"seasonNumber": 1, "episodeNumber": 8, "airDate": "2026-12-28", "status": "missing",
						"tmdbId": "241008", "libraryId": "lib-1", "libraryName": "国漫"
					},
					{
						"id": 3, "seriesId": "S-LEGACY", "seriesTitle": "无状态旧剧",
						"seasonNumber": 1, "episodeNumber": 2, "airDate": "2025-01-01", "status": "missing",
						"tmdbId": "241009", "libraryId": "lib-1", "libraryName": "国漫"
					}
				],
				"nextCursor": ""
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithFBZMissingClient(emby.NewClient(srv.URL+"/emby", "fixture-key", 0)),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	router := svc.Routes()

	// 1. /api/gaps/scan/progress exposes series_status & series_state and keeps legacy items omit-clean.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/scan/progress", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("progress status=%d body=%s", rec.Code, rec.Body.String())
	}
	var progResp struct {
		Status string `json:"status"`
		Data   struct {
			Results []map[string]any `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &progResp); err != nil {
		t.Fatal(err)
	}
	if len(progResp.Data.Results) != 3 {
		t.Fatalf("expected 3 series cards, got %d", len(progResp.Data.Results))
	}
	byID := map[string]map[string]any{}
	for _, card := range progResp.Data.Results {
		byID[fmt.Sprint(card["series_id"])] = card
	}
	if byID["S-ENDED"]["series_status"] != "Ended" || byID["S-ENDED"]["series_state"] != "ended" {
		t.Fatalf("unexpected ended card: %+v", byID["S-ENDED"])
	}
	if byID["S-ONGOING"]["series_status"] != "Returning Series" || byID["S-ONGOING"]["series_state"] != "ongoing" {
		t.Fatalf("unexpected ongoing card: %+v", byID["S-ONGOING"])
	}
	if _, hasStatus := byID["S-LEGACY"]["series_status"]; hasStatus {
		t.Fatalf("legacy card without seriesStatus should omit series_status: %+v", byID["S-LEGACY"])
	}
	if _, hasState := byID["S-LEGACY"]["series_state"]; hasState {
		t.Fatalf("legacy card without seriesStatus should omit series_state: %+v", byID["S-LEGACY"])
	}

	// 2. /api/gaps/scan/progress?series_state=ended & ongoing & all & invalid.
	for _, tc := range []struct {
		query    string
		wantCode int
		wantIDs  []string
	}{
		{"?series_state=all", http.StatusOK, []string{"S-ENDED", "S-ONGOING", "S-LEGACY"}},
		{"?series_state=ended", http.StatusOK, []string{"S-ENDED"}},
		{"?series_state=ongoing", http.StatusOK, []string{"S-ONGOING"}},
		{"?series_state=invalid", http.StatusBadRequest, nil},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/gaps/scan/progress"+tc.query, nil))
		if w.Code != tc.wantCode {
			t.Fatalf("progress%s status=%d want %d body=%s", tc.query, w.Code, tc.wantCode, w.Body.String())
		}
		if tc.wantCode != http.StatusOK {
			continue
		}
		var out struct {
			Data struct {
				Results []map[string]any `json:"results"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Data.Results) != len(tc.wantIDs) {
			t.Fatalf("progress%s got %d results want %d", tc.query, len(out.Data.Results), len(tc.wantIDs))
		}
		for i, id := range tc.wantIDs {
			if out.Data.Results[i]["series_id"] != id {
				t.Fatalf("progress%s result[%d]=%v want %s", tc.query, i, out.Data.Results[i]["series_id"], id)
			}
		}
	}

	// 3. /api/gaps/list?series_state=ended / ongoing / all / invalid.
	for _, tc := range []struct {
		query    string
		wantCode int
		wantCnt  int
		wantID   string
	}{
		{"?series_state=all", http.StatusOK, 3, ""},
		{"?series_state=ended", http.StatusOK, 1, "S-ENDED"},
		{"?series_state=ongoing", http.StatusOK, 1, "S-ONGOING"},
		{"?series_state=unknown", http.StatusBadRequest, 0, ""},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/gaps/list"+tc.query, nil))
		if w.Code != tc.wantCode {
			t.Fatalf("list%s status=%d want %d body=%s", tc.query, w.Code, tc.wantCode, w.Body.String())
		}
		if tc.wantCode != http.StatusOK {
			continue
		}
		var out GapListResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Total != tc.wantCnt || len(out.Items) != tc.wantCnt {
			t.Fatalf("list%s total=%d len=%d want %d", tc.query, out.Total, len(out.Items), tc.wantCnt)
		}
		if tc.wantID != "" && out.Items[0].SeriesID != tc.wantID {
			t.Fatalf("list%s item[0]=%s want %s", tc.query, out.Items[0].SeriesID, tc.wantID)
		}
	}

	// 4. Legacy gap_scan_cache normalization: cards without series_status/series_state stay valid,
	// while cards with only raw series_status derive series_state.
	normalised := normaliseGapCacheResults([]map[string]any{
		{
			"series_id":   "old-cache-1",
			"series_name": "老缓存剧",
			"gaps":        []any{map[string]any{"season": 1, "episode": 2, "title": "E02"}},
		},
		{
			"series_id":     "status-only-2",
			"series_name":   "有状态缓存剧",
			"series_status": "连载中",
			"gaps":          []any{map[string]any{"season": 1, "episode": 5, "title": "E05"}},
		},
	})
	if len(normalised) != 2 {
		t.Fatalf("expected 2 normalised cards, got %d", len(normalised))
	}
	if _, exists := normalised[0]["series_state"]; exists {
		t.Fatalf("legacy card without status should not invent series_state: %+v", normalised[0])
	}
	if normalised[1]["series_state"] != "ongoing" || normalised[1]["series_status"] != "连载中" {
		t.Fatalf("expected derived ongoing state on status-only card, got %+v", normalised[1])
	}
}

func TestGapSeriesBackoffHoursAndAutoFillPriority(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := defaultGapAutoFillConfig() // Airing=12h, Ended=72h
	recentAir := now.AddDate(0, 0, -2)
	oldAir := now.AddDate(0, 0, -60)

	// 1. Direct unit checks on gapSeriesBackoffHours priority + fallback.
	if got := gapSeriesBackoffHours(cfg, []GapRecord{{SeriesState: "ended", SeriesStatus: "Ended"}}, recentAir, now); got != cfg.EndedBackoffHours {
		t.Fatalf("ended series with recent air date should use ended backoff %d, got %d", cfg.EndedBackoffHours, got)
	}
	if got := gapSeriesBackoffHours(cfg, []GapRecord{{SeriesStatus: "已完结"}}, recentAir, now); got != cfg.EndedBackoffHours {
		t.Fatalf("series_status=已完结 should use ended backoff %d, got %d", cfg.EndedBackoffHours, got)
	}
	if got := gapSeriesBackoffHours(cfg, []GapRecord{{SeriesState: "ongoing", SeriesStatus: "Returning Series"}}, oldAir, now); got != cfg.AiringBackoffHours {
		t.Fatalf("ongoing series with old air date should use airing backoff %d, got %d", cfg.AiringBackoffHours, got)
	}
	if got := gapSeriesBackoffHours(cfg, []GapRecord{{SeriesStatus: "连载中"}}, time.Time{}, now); got != cfg.AiringBackoffHours {
		t.Fatalf("ongoing series without air date should use airing backoff %d, got %d", cfg.AiringBackoffHours, got)
	}
	// Fallback when neither series_state nor series_status is present.
	if got := gapSeriesBackoffHours(cfg, []GapRecord{{}}, recentAir, now); got != cfg.AiringBackoffHours {
		t.Fatalf("unknown state with recent air date should fall back to airing backoff %d, got %d", cfg.AiringBackoffHours, got)
	}
	if got := gapSeriesBackoffHours(cfg, []GapRecord{{}}, oldAir, now); got != cfg.EndedBackoffHours {
		t.Fatalf("unknown state with old air date should fall back to ended backoff %d, got %d", cfg.EndedBackoffHours, got)
	}

	// 2. End-to-end worker execution verifying gap_autofill_state.cooldown_until honors FBZ seriesStatus.
	ctx := context.Background()
	s, _, _ := gapWorkerFixture(t)
	s.nowFn = func() time.Time { return now }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/admin/missing-episodes/summary":
			fmt.Fprint(w, `{"totalMissing":3,"affectedSeriesCount":3,"libraries":[]}`)
		case "/api/admin/missing-episodes":
			// s1: Ended + aired 2 days ago -> must get 72h (EndedBackoffHours)
			// s2: Returning Series + aired 60 days ago -> must get 12h (AiringBackoffHours)
			// s3: no seriesStatus + aired 2 days ago -> fallback 12h (AiringBackoffHours)
			fmt.Fprintf(w, `{
				"items": [
					{"id":1,"seriesId":"s1","seriesTitle":"ShowEnded","seriesStatus":"Ended","seasonNumber":1,"episodeNumber":1,"airDate":"%s","status":"missing","tmdbId":"101"},
					{"id":2,"seriesId":"s2","seriesTitle":"ShowOngoing","seriesStatus":"Returning Series","seasonNumber":1,"episodeNumber":1,"airDate":"%s","status":"missing","tmdbId":"102"},
					{"id":3,"seriesId":"s3","seriesTitle":"ShowLegacy","seasonNumber":1,"episodeNumber":1,"airDate":"%s","status":"missing","tmdbId":"103"}
				],
				"nextCursor": ""
			}`, recentAir.Format(time.DateOnly), oldAir.Format(time.DateOnly), recentAir.Format(time.DateOnly))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	s.fbz = emby.NewClient(srv.URL+"/emby", "fixture-key", 0)
	if err := s.saveGapSettings(ctx, map[string]any{"gap_data_source": fbzNative}); err != nil {
		t.Fatal(err)
	}
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, nil // No resource -> triggers backoff calculation
		},
	}, nil)
	s.AttachGapAutoFill(
		func(context.Context, map[string]any) (map[string]any, error) { return nil, nil },
		func(resources.Query, map[string]any) ([]int, bool) { return nil, false },
		nil, nil, nil,
	)

	cfgAll := cfg
	cfgAll.EndedOnly = false
	run := s.executeGapAutoFill(ctx, cfgAll, false)
	if run.NoResource != 3 {
		t.Fatalf("expected 3 no-resource episodes, got %+v", run)
	}

	states, err := s.gapAutoFillStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantEndedUntil := now.Add(time.Duration(cfg.EndedBackoffHours) * time.Hour).Unix()
	wantAiringUntil := now.Add(time.Duration(cfg.AiringBackoffHours) * time.Hour).Unix()

	if got := states[gapEpisodeKey{"s1", 1, 1}].until; got != wantEndedUntil {
		t.Fatalf("s1 (ended, recent air) cooldown_until=%d, want ended backoff %d", got, wantEndedUntil)
	}
	if got := states[gapEpisodeKey{"s2", 1, 1}].until; got != wantAiringUntil {
		t.Fatalf("s2 (ongoing, old air) cooldown_until=%d, want airing backoff %d", got, wantAiringUntil)
	}
	if got := states[gapEpisodeKey{"s3", 1, 1}].until; got != wantAiringUntil {
		t.Fatalf("s3 (legacy empty status, recent air) cooldown_until=%d, want fallback airing backoff %d", got, wantAiringUntil)
	}
}
