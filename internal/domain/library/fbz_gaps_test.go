package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"

	"mediahub-go/internal/gateway/emby"
)

func TestFBZGapsPaginationCacheMarksAndFailure(t *testing.T) {
	const base = "/api/admin/missing-episodes"
	var summaryCalls, pageCalls, scanCalls atomic.Int32
	var unsupported, loop atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "fixture-key" {
			t.Error("native request missing header")
		}
		if unsupported.Load() {
			http.Error(w, "fixture-key", http.StatusNotFound)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base+"/scan":
			scanCalls.Add(1)
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"status":"started"}`)
		case r.Method == http.MethodGet && r.URL.Path == base+"/summary":
			summaryCalls.Add(1)
			fmt.Fprint(w, `{"totalMissing":2,"totalUnaired":1,"totalIgnored":1,"affectedSeriesCount":1,"libraries":[{"id":"L1","name":"TV"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == base:
			pageCalls.Add(1)
			if r.URL.Query().Get("limit") != "200" {
				t.Error("incorrect limit")
			}
			if r.URL.Query().Get("status") != "missing" {
				t.Errorf("expected status=missing, got %q", r.URL.Query().Get("status"))
			}
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprint(w, `{"items":[
					{"seriesId":"S1","seriesTitle":"DemoShowA","seriesPosterTag":"rev1","seasonNumber":2,"episodeNumber":3,"episodeName":"Pilot Three","status":"missing","airDate":"2025-01-29","libraryId":"L1","tmdbId":42},
					{"seriesId":"S1","seasonNumber":2,"episodeNumber":4,"status":"unaired"},
					{"seriesId":"S2","seasonNumber":1,"episodeNumber":1,"status":"ignored"}
				],"nextCursor":"v/+=1"}`)
			case "v/+=1":
				fmt.Fprint(w, `{"items":[
					{"seriesId":"S1","seriesTitle":"DemoShowA","seasonNumber":2,"episodeNumber":3,"status":"missing"},
					{"seriesId":"S1","seriesTitle":"DemoShowA","seasonNumber":2,"episodeNumber":5,"episodeTitle":"Legacy Five","status":"missing","libraryId":"L1"}
				]`)
				if loop.Load() {
					fmt.Fprint(w, `,"nextCursor":"v/+=1"}`)
				} else {
					fmt.Fprint(w, "}")
				}
			default:
				t.Error("cursor escaped incorrectly")
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithFBZMissingClient(emby.NewClient(server.URL+"/emby", "fixture-key", 0)))
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	router := svc.Routes()
	request := func(method, path, payload string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(payload)))
		return rec
	}
	// Configured FBZ client without explicit self_scan defaults to fbz_native.
	if rec := request("GET", "/api/gaps/config", ""); !strings.Contains(rec.Body.String(), `"gap_data_source":"fbz_native"`) || !strings.Contains(rec.Body.String(), `"fbz_native_available":true`) {
		t.Fatal(rec.Body.String())
	}
	// Explicit switch to self_scan is respected.
	if rec := request("POST", "/api/gaps/config", `{"gap_data_source":"self_scan"}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if rec := request("GET", "/api/gaps/auto-fill", ""); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	} else {
		var resp struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data["gap_data_source"] != "self_scan" || resp.Data["resource_source_order"] != "hdhive_then_aiying" {
			t.Fatalf("unexpected auto-fill config: %+v", resp.Data)
		}
	}
	if rec := request("POST", "/api/gaps/config", `{"gap_data_source":"fbz_native","resource_source_order":"aiying_only"}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if order := svc.ResourceSourceOrder(ctx); order != "aiying_only" {
		t.Fatalf("persisted order=%s", order)
	}
	if rec := request("POST", "/api/gaps/config", `{"resource_source_order":"invalid"}`); rec.Code != 400 {
		t.Fatal(rec.Body.String())
	}
	if rec := request("POST", "/api/gaps/auto-fill/toggle", `{"series_id":"S1","enabled":true}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	} else {
		var resp struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data["S1"] != true || resp.Data["enabled"] != false {
			t.Fatalf("unexpected toggle response: %+v", resp.Data)
		}
	}
	if rec := request("POST", "/api/gaps/auto-fill/toggle-all", `{"enabled":false}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	} else {
		var resp struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data["enabled"] != false || resp.Data["S1"] != true {
			t.Fatalf("unexpected toggle-all response: %+v", resp.Data)
		}
	}
	if rec := request("POST", "/api/gaps/auto-fill/config", `{"enabled":true}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if rec := request("GET", "/api/gaps/auto-fill", ""); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	} else {
		var resp struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data["enabled"] != false || resp.Data["gap_data_source"] != "fbz_native" || resp.Data["resource_source_order"] != "aiying_only" {
			t.Fatalf("unexpected auto-fill payload: %+v", resp.Data)
		}
	}
	if _, err := svc.CreateTransferMark(ctx, CreateTransferMarkRequest{
		ResourceKey: "mark-1", SeriesID: "S1", SeasonNumber: 2, EpisodeNumbers: []int{3}, Status: "transferred",
	}); err != nil {
		t.Fatal(err)
	}
	rec := request("GET", "/api/gaps/scan/progress", "")
	var out struct {
		Data struct {
			GapDataSource string `json:"gap_data_source"`
			Results       []struct {
				SeriesName  string `json:"series_name"`
				LibraryName string `json:"library_name"`
				Poster      string `json:"poster"`
				AutoFill    bool   `json:"auto_fill"`
				Gaps        []struct {
					Episode, Status int
					Title, Date     string
				}
			}
		}
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Data.Results) != 1 {
		t.Fatal(rec.Body.String())
	}
	if out.Data.GapDataSource != "fbz_native" {
		t.Fatalf("gap_data_source = %q want fbz_native", out.Data.GapDataSource)
	}
	if out.Data.Results[0].Poster != "/api/gaps/poster/S1?name=DemoShowA&tag=rev1" {
		t.Fatal(out.Data.Results[0].Poster)
	}

	series := out.Data.Results[0]
	if series.SeriesName != "DemoShowA" || series.LibraryName != "TV" || !series.AutoFill || len(series.Gaps) != 2 ||
		series.Gaps[0].Episode != 3 || series.Gaps[0].Status != 1 || series.Gaps[0].Date != "2025-01-29" ||
		series.Gaps[0].Title != "Pilot Three" || series.Gaps[1].Episode != 5 || series.Gaps[1].Title != "Legacy Five" {
		t.Fatal(rec.Body.String())
	}
	request("GET", "/api/gaps/scan/progress", "")
	if summaryCalls.Load() != 1 || pageCalls.Load() != 2 {
		t.Fatal("snapshot cache was bypassed")
	}
	// Explicit scan triggers POST /api/admin/missing-episodes/scan + clears cache + re-fetches.
	if rec = request("POST", "/api/gaps/scan/start", ""); rec.Code != 200 || scanCalls.Load() != 1 || summaryCalls.Load() != 2 || pageCalls.Load() != 4 {
		t.Fatalf("scan/start code=%d scans=%d summaries=%d pages=%d body=%s", rec.Code, scanCalls.Load(), summaryCalls.Load(), pageCalls.Load(), rec.Body.String())
	}
	// refresh_only clears cache and re-fetches without triggering upstream /scan.
	if rec = request("POST", "/api/gaps/scan/start", `{"refresh_only":true}`); rec.Code != 200 || scanCalls.Load() != 1 || summaryCalls.Load() != 3 || pageCalls.Load() != 6 {
		t.Fatalf("refresh_only code=%d scans=%d summaries=%d pages=%d body=%s", rec.Code, scanCalls.Load(), summaryCalls.Load(), pageCalls.Load(), rec.Body.String())
	}
	loop.Store(true)
	if rec = request("GET", "/api/gaps/scan/progress?refresh=1", ""); rec.Code != 502 || !strings.Contains(rec.Body.String(), "游标") {
		t.Fatal(rec.Body.String())
	}
	unsupported.Store(true)
	if rec = request("POST", "/api/gaps/scan/start", ""); rec.Code != 502 || !strings.Contains(rec.Body.String(), "未提供") ||
		strings.Contains(rec.Body.String(), "fixture-key") {
		t.Fatal(rec.Body.String())
	}
}

type hugeFBZClient struct {
	pages int
	per   int
}

func (c hugeFBZClient) FBZMissingSummary(context.Context) (emby.FBZMissingSummary, error) {
	return emby.FBZMissingSummary{}, nil
}

func (c hugeFBZClient) FBZMissingPage(_ context.Context, cursor string) (emby.FBZMissingPage, error) {
	pageIdx := 0
	if cursor != "" {
		_, _ = fmt.Sscanf(cursor, "p%d", &pageIdx)
	}
	items := make([]emby.FBZMissingEpisode, 0, c.per)
	for i := 0; i < c.per; i++ {
		items = append(items, emby.FBZMissingEpisode{
			SeriesID: "S1", SeriesTitle: "Huge", Season: pageIdx + 1, Episode: i + 1, Status: "missing",
		})
	}
	next := ""
	if pageIdx+1 < c.pages {
		next = fmt.Sprintf("p%d", pageIdx+1)
	}
	return emby.FBZMissingPage{Items: items, NextCursor: next}, nil
}

func TestFBZGapsOverlayLocalIgnoresAndMaxItemsCap(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	const base = "/api/admin/missing-episodes"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base + "/summary":
			fmt.Fprint(w, `{"totalMissing":4,"affectedSeriesCount":3,"libraries":[{"id":"L1","name":"TV"}]}`)
		case base:
			fmt.Fprint(w, `{"items":[
				{"seriesId":"S1","seriesTitle":"Show1","seasonNumber":1,"episodeNumber":1,"status":"missing","libraryId":"L1"},
				{"seriesId":"S1","seriesTitle":"Show1","seasonNumber":1,"episodeNumber":2,"status":"missing","libraryId":"L1"},
				{"seriesId":"S2","seriesTitle":"IgnoredSeries","seasonNumber":1,"episodeNumber":1,"status":"missing","libraryId":"L1"},
				{"seriesId":"S3","seriesTitle":"PerfectSeries","seasonNumber":1,"episodeNumber":1,"status":"missing","libraryId":"L1"}
			]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithFBZMissingClient(emby.NewClient(server.URL+"/emby", "k", 0)))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.ensureGapsCompatSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// Ignore single episode S1 S01E01, whole series S2, and perfect series S3.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at) VALUES
		 ('S1', 'Show1', 1, 1, 1, ''),
		 ('S2', 'IgnoredSeries', -1, -1, 1, '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO gap_perfect_series (series_id, tmdb_id, series_name) VALUES ('S3', '300', 'PerfectSeries')`); err != nil {
		t.Fatal(err)
	}

	rows, _, _, err := svc.fbzGaps(ctx, true)
	if err != nil {
		t.Fatalf("fbzGaps: %v", err)
	}
	if len(rows) != 1 || rows[0].SeriesID != "S1" || rows[0].EpisodeNumber != 2 {
		t.Fatalf("expected only S1 E2 remaining after ignore overlay, got %+v", rows)
	}

	// Verify 20000 total items cap in fetchFBZGaps.
	if _, _, err := fetchFBZGaps(ctx, hugeFBZClient{pages: 41, per: 500}); err == nil || !strings.Contains(err.Error(), "安全上限") {
		t.Fatalf("expected safety limit error above 20000 items, got %v", err)
	}
}

func TestFBZSeriesTMDBLookupAndPosterURL(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/Items" || r.URL.Query().Get("Ids") != "abc" || r.URL.Query().Get("Fields") != "ProviderIds" {
			t.Error(r.URL)
		}
		fmt.Fprint(w, `{"Items":[{"Id":"wrong","ProviderIds":{"Tmdb":"111"}},{"Id":"abc","ProviderIds":{"Tmdb":"207347"}}]}`)
	}))
	defer server.Close()
	ctx := context.Background()
	mgr := openTestDB(t)
	now := time.Now()
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithFBZMissingClient(emby.NewClient(server.URL, "fixture", 0)), WithClock(func() time.Time { return now }))
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.saveGapSettings(ctx, map[string]any{"gap_data_source": fbzNative}); err != nil {
		t.Fatal(err)
	}
	var tmdb int
	s.AttachResourceRouter(&resources.MultiSourceRouter{HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
		tmdb = q.TMDBID
		return nil, nil
	}}, nil)
	router := s.Routes()
	for i := range 3 {
		if i == 2 {
			now = now.Add(7 * time.Hour)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("POST", "/api/gaps/search_hdhive", strings.NewReader(`{"series_id":"abc","title":"遮天","tmdb_id":0}`)))
		if rec.Code != 200 || tmdb != 207347 {
			t.Fatal(rec.Code, rec.Body.String(), tmdb)
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	grouped := groupGapRecordsForFrontend([]GapRecord{{SeriesID: "abc", SeriesName: "A&B", SeriesPosterTag: "tag1"}})
	if grouped[0]["poster"] != "/api/gaps/poster/abc?name=A%26B&tag=tag1" {
		t.Fatal(grouped)
	}
}

func TestFBZTMDBCacheRefreshAtCapacityKeepsOtherEntries(t *testing.T) {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	fbz := &workerFBZ{}
	s := NewService(WithFBZMissingClient(fbz), WithClock(func() time.Time { return now }))
	s.fbzTMDB = make(map[string]fbzSeriesTMDBEntry, fbzTMDBCacheCapacity)
	const target = "series-0"
	for i := range fbzTMDBCacheCapacity {
		s.fbzTMDB[fmt.Sprintf("series-%d", i)] = fbzSeriesTMDBEntry{id: 42, expires: now.Add(time.Hour)}
	}
	s.fbzTMDB[target] = fbzSeriesTMDBEntry{id: 1, expires: now.Add(-time.Minute)}
	const oldest = "series-1"
	s.fbzTMDB[oldest] = fbzSeriesTMDBEntry{id: 2, expires: now.Add(-2 * time.Minute)}

	if got := s.fbzSeriesTMDBID(context.Background(), target); got != 207347 || fbz.requests != 1 {
		t.Fatalf("refreshed id=%d requests=%d", got, fbz.requests)
	}
	if len(s.fbzTMDB) != fbzTMDBCacheCapacity || s.fbzTMDB[oldest].id != 2 {
		t.Fatalf("refresh evicted another key, cache size=%d", len(s.fbzTMDB))
	}
	if got := s.fbzSeriesTMDBID(context.Background(), "series-2"); got != 42 || fbz.requests != 1 {
		t.Fatalf("unexpired entry was lost, id=%d requests=%d", got, fbz.requests)
	}
	if got := s.fbzSeriesTMDBID(context.Background(), "new-series"); got != 207347 || len(s.fbzTMDB) != fbzTMDBCacheCapacity {
		t.Fatalf("new key insertion: id=%d cache size=%d", got, len(s.fbzTMDB))
	}
	if _, exists := s.fbzTMDB[oldest]; exists {
		t.Fatal("new key did not evict the oldest entry")
	}
}

func TestGapAutoFillToggleFailsClosedOnWriteOrReadError(t *testing.T) {
	ctx := context.Background()

	// Missing dbWriter must return 503 on both toggle endpoints.
	noDB := NewService()
	noDBRouter := noDB.Routes()
	for _, tc := range []struct{ path, body string }{
		{"/api/gaps/auto-fill/toggle", `{"series_id":"S1","enabled":true}`},
		{"/api/gaps/auto-fill/toggle-all", `{"enabled":true}`},
	} {
		rec := httptest.NewRecorder()
		noDBRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s without dbWriter: status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}

	// Corrupted kv_state JSON must fail with 503 and preserve the stored row instead of overwriting.
	svc, _, _ := gapWorkerFixture(t, gapFixtureRecord("S1", 1, ""))
	if _, err := svc.dbWriter.ExecContext(ctx,
		`INSERT INTO kv_state (key, value_json, updated_at) VALUES ('gaps_auto_fill', '{corrupt', '2026-12-20T00:00:00Z')
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`,
	); err != nil {
		t.Fatal(err)
	}
	router := svc.Routes()
	for _, tc := range []struct{ path, body string }{
		{"/api/gaps/auto-fill/toggle", `{"series_id":"S1","enabled":true}`},
		{"/api/gaps/auto-fill/toggle-all", `{"enabled":false}`},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s with corrupt kv_state: status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}
	var raw string
	if err := svc.dbReader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = 'gaps_auto_fill'`).Scan(&raw); err != nil || raw != "{corrupt" {
		t.Fatalf("corrupt kv_state was unexpectedly modified: raw=%q err=%v", raw, err)
	}
}

func TestResolveGapSeriesMetadataRespectsActiveModeAndFiltersIgnored(t *testing.T) {
	ctx := context.Background()

	// 1. fbz_native mode: local ignored gap_records row (S01E01 status=1) MUST NOT shadow FBZ active S02E03 gap;
	// whole-series ignore, completed gap_autofill_state, and expired FBZ cache TTL MUST be respected via fbzGaps.
	var fbzRemoved atomic.Bool
	fbzServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/admin/missing-episodes/summary":
			fmt.Fprint(w, `{"totalMissing":2,"affectedSeriesCount":2,"libraries":[{"id":"L1","name":"TV"}]}`)
		case "/api/admin/missing-episodes":
			if fbzRemoved.Load() {
				fmt.Fprint(w, `{"items":[]}`)
				return
			}
			fmt.Fprint(w, `{"items":[
				{"seriesId":"S-FBZ","seriesTitle":"Severance","seasonNumber":2,"episodeNumber":3,"status":"missing","tmdbId":95396},
				{"seriesId":"S-FBZ-DONE","seriesTitle":"DoneFBZ","seasonNumber":1,"episodeNumber":2,"status":"missing","tmdbId":95398},
				{"seriesId":"S-FBZ-IGN","seriesTitle":"IgnoredFBZ","seasonNumber":1,"episodeNumber":1,"status":"missing","tmdbId":95397}
			]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fbzServer.Close()

	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	mgr := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
		WithFBZMissingClient(emby.NewClient(fbzServer.URL+"/emby", "fixture-key", 0)),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.saveGapSettings(ctx, map[string]any{"gap_data_source": "fbz_native"}); err != nil {
		t.Fatal(err)
	}
	// Seed a local ignored episode row for S-FBZ (S01E01 status=1), a whole-series ignore for S-FBZ-IGN,
	// and a completed autofill state for S-FBZ-DONE S01E02.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at)
		VALUES
			('S-FBZ', 'StaleLocalName', '111', 1, 1, 1, '2026-12-29T00:00:00Z'),
			('S-FBZ-IGN', 'IgnoredFBZ', '95397', -1, -1, 1, '2026-12-29T00:00:00Z');
		INSERT INTO gap_autofill_state (series_id, season_number, episode_number, status, updated_at)
		VALUES ('S-FBZ-DONE', 1, 2, 'completed', 1798500000);
	`); err != nil {
		t.Fatal(err)
	}

	meta, err := svc.ResolveGapSeriesMetadata(ctx, "S-FBZ", 0)
	if err != nil {
		t.Fatalf("fbz_native ResolveGapSeriesMetadata(S-FBZ) failed: %v", err)
	}
	if meta.Title != "Severance" || meta.TMDBID != 95396 || !slices.Equal(meta.MissingSeasons, []int{2}) {
		t.Fatalf("expected FBZ active season [2] unshadowed by local ignored row, got %+v", meta)
	}
	if _, err := svc.ResolveGapSeriesMetadata(ctx, "S-FBZ-IGN", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fbz_native whole-series ignored must return ErrNotFound, got %v", err)
	}
	if _, err := svc.ResolveGapSeriesMetadata(ctx, "S-FBZ-DONE", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fbz_native completed autofill episode must return ErrNotFound, got %v", err)
	}
	// Advance clock past fbzCacheTTL after FBZ clears gaps -> expired cache MUST refresh and return ErrNotFound.
	fbzRemoved.Store(true)
	now = now.Add(fbzCacheTTL + time.Second)
	if _, err := svc.ResolveGapSeriesMetadata(ctx, "S-FBZ", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired FBZ cache must refresh and return ErrNotFound once gaps are gone, got %v", err)
	}

	// 2. self_scan mode: ignored (status=1), completed (status=2), whole-series ignored, and gap_perfect_series
	// MUST ALL return ErrNotFound; only active unfiltered status=0 seasons remain promotable.
	if err := svc.saveGapSettings(ctx, map[string]any{"gap_data_source": "self_scan"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at)
		VALUES
			('S-DONE', 'CompletedShow', '301', 1, 1, 2, '2026-12-29T00:00:00Z'),
			('S-PERF', 'PerfectShow', '302', 1, 2, 0, '2026-12-29T00:00:00Z'),
			('S-ACTIVE', 'ActiveShow', '303', 1, 4, 1, '2026-12-29T00:00:00Z'),
			('S-ACTIVE', 'ActiveShow', '303', 3, 2, 0, '2026-12-29T00:00:00Z');
		INSERT INTO gap_perfect_series (series_id, series_name) VALUES ('S-PERF', 'PerfectShow');
	`); err != nil {
		t.Fatal(err)
	}
	for _, blockedID := range []string{"S-FBZ", "S-DONE", "S-PERF"} {
		if _, err := svc.ResolveGapSeriesMetadata(ctx, blockedID, 0); !errors.Is(err, ErrNotFound) {
			t.Fatalf("self_scan blocked series %s must return ErrNotFound, got %v", blockedID, err)
		}
	}
	activeMeta, err := svc.ResolveGapSeriesMetadata(ctx, "S-ACTIVE", 0)
	if err != nil || !slices.Equal(activeMeta.MissingSeasons, []int{3}) {
		t.Fatalf("self_scan S-ACTIVE should only include active season [3], got meta=%+v err=%v", activeMeta, err)
	}

	// 3. P2: self_scan MUST fail-closed if gap_autofill_state query fails (never silently skip completed filter).
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `DROP TABLE gap_autofill_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolveGapSeriesMetadata(ctx, "S-ACTIVE", 0); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("self_scan must fail-closed with DB error when gap_autofill_state query fails, got %v", err)
	}
}

func TestFBZNativeDefaultFallbackContractExcludedUUIDsAndSeasonIgnore(t *testing.T) {
	const (
		libTVA   = "11111111-2222-3333-4444-555555555555"
		libTVB   = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		libMovie = "99999999-8888-7777-6666-555555555555"
		legacyHex = "abcdef0123456789abcdef0123456789"
	)
	var scanCalls atomic.Int32
	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/missing-episodes/scan":
			scanCalls.Add(1)
			fmt.Fprint(w, `{"ok":true}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/missing-episodes/summary":
			fmt.Fprintf(w, `{
				"totalMissing": 4,
				"totalUnaired": 2,
				"totalIgnored": 1,
				"totalGrace": 3,
				"totalPending": 1,
				"totalMissingSeason": 1,
				"affectedSeriesCount": 3,
				"libraries": [
					{
						"libraryId": %q,
						"libraryName": "Synthetic Drama Library",
						"libraryType": "tvshows",
						"missingCount": 3,
						"unairedCount": 1,
						"ignoredCount": 0,
						"graceCount": 2,
						"pendingCount": 1,
						"missingSeasonCount": 0,
						"affectedSeriesCount": 2,
						"totalSeriesCount": 42,
						"lastDetectedAt": "2026-12-29T08:00:00Z"
					},
					{
						"libraryId": %q,
						"libraryName": "Synthetic Anime Library",
						"libraryType": "tvshows",
						"missingCount": 1,
						"unairedCount": 1,
						"ignoredCount": 1,
						"graceCount": 1,
						"pendingCount": 0,
						"missingSeasonCount": 1,
						"affectedSeriesCount": 1,
						"totalSeriesCount": 18,
						"lastDetectedAt": "2026-12-29T08:00:00Z"
					},
					{
						"libraryId": %q,
						"libraryName": "Synthetic Movie Library",
						"libraryType": "movies",
						"missingCount": 0,
						"totalSeriesCount": 0
					}
				]
			}`, libTVA, libTVB, libMovie)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/missing-episodes":
			if r.URL.Query().Get("status") != "missing" {
				t.Errorf("expected status=missing query, got %q", r.URL.Query().Get("status"))
			}
			fmt.Fprintf(w, `{
				"items": [
					{
						"id": "ep-101",
						"seriesId": "ser-alpha",
						"seriesTitle": "Alpha Chronicle",
						"seriesPosterTag": "tag-a",
						"seasonNumber": 1,
						"episodeNumber": 2,
						"episodeName": "Episode Two",
						"airDate": "2026-01-10",
						"libraryId": %q,
						"libraryName": "Synthetic Drama Library",
						"tmdbId": "50123",
						"status": "missing",
						"detectedAt": "2026-12-29T08:00:00Z",
						"ignoredAt": "",
						"detectionMode": "tmdb"
					},
					{
						"id": "ep-102",
						"seriesId": "ser-alpha",
						"seriesTitle": "Alpha Chronicle",
						"seriesPosterTag": "tag-a",
						"seasonNumber": 2,
						"episodeNumber": 1,
						"episodeName": "Season Two Opener",
						"airDate": "2026-06-10",
						"libraryId": %q,
						"libraryName": "Synthetic Drama Library",
						"tmdbId": "50123",
						"status": "missing",
						"detectedAt": "2026-12-29T08:00:00Z",
						"detectionMode": "tmdb"
					},
					{
						"id": "ep-103",
						"seriesId": "ser-alpha",
						"seriesTitle": "Alpha Chronicle",
						"seriesPosterTag": "tag-a",
						"seasonNumber": 2,
						"episodeNumber": 2,
						"episodeName": "Season Two Second",
						"airDate": "2026-06-17",
						"libraryId": %q,
						"libraryName": "Synthetic Drama Library",
						"tmdbId": 50123,
						"status": "missing"
					},
					{
						"id": "ep-201",
						"seriesId": "ser-beta",
						"seriesTitle": "Beta Quest",
						"seasonNumber": 1,
						"episodeNumber": 4,
						"episodeName": "Episode Four",
						"airDate": "2026-02-14",
						"libraryId": %q,
						"libraryName": "Synthetic Anime Library",
						"tmdbId": 60456,
						"status": "missing"
					}
				],
				"nextCursor": ""
			}`, libTVA, libTVA, libTVA, libTVB)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fbzSrv.Close()

	ctx := context.Background()
	mgr := openTestDB(t)

	// 1. Default mode matrix: FBZ server defaults to fbz_native; Emby server defaults to self_scan;
	// unconfigured/nil FBZ client gracefully falls back to self_scan even if gap_config asks for fbz_native.
	embyStyledSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithFBZMissingClient(emby.NewClient(fbzSrv.URL+"/emby", "test-key", 0)),
		WithMediaServerStyle("emby"),
	)
	if embyStyledSvc.nativeGaps(ctx) {
		t.Fatal("emby media server style must default to self_scan when gap_config is unset")
	}
	noClientSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithMediaServerStyle("fbz"),
	)
	if noClientSvc.nativeGaps(ctx) {
		t.Fatal("missing FBZMissingClient must gracefully fall back to self_scan")
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithFBZMissingClient(emby.NewClient(fbzSrv.URL+"/emby", "test-key", 0)),
		WithMediaServerStyle("fbz"),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if !svc.nativeGaps(ctx) {
		t.Fatal("FBZ server with configured FBZMissingClient must default to fbz_native")
	}

	router := svc.Routes()
	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	// 2. /api/gaps/libraries lists real FBZ TV libraries (excluding empty movie library) with series_count.
	libsRec := doReq(http.MethodGet, "/api/gaps/libraries", "")
	if libsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/libraries = %d: %s", libsRec.Code, libsRec.Body.String())
	}
	var libsResp struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			SeriesCount int    `json:"series_count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(libsRec.Body.Bytes(), &libsResp); err != nil {
		t.Fatal(err)
	}
	if len(libsResp.Data) != 2 || libsResp.Data[0].ID != libTVA || libsResp.Data[0].SeriesCount != 42 || libsResp.Data[1].ID != libTVB {
		t.Fatalf("unexpected FBZ libraries list: %+v", libsResp.Data)
	}

	// 3. Full live summary & string/int tmdbId parsing + CachedGapSummary alignment.
	progRec := doReq(http.MethodGet, "/api/gaps/scan/progress", "")
	if progRec.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/scan/progress = %d: %s", progRec.Code, progRec.Body.String())
	}
	var progResp struct {
		Data struct {
			GapDataSource string `json:"gap_data_source"`
			Summary       struct {
				SeriesCount  int                    `json:"series_count"`
				GapCount     int                    `json:"gap_count"`
				LibraryCount int                    `json:"library_count"`
				FBZNative    emby.FBZMissingSummary `json:"fbz_native"`
			} `json:"summary"`
			Results []struct {
				SeriesID string `json:"series_id"`
				TMDBID   string `json:"tmdb_id"`
				Gaps     []struct {
					Season  int    `json:"season"`
					Episode int    `json:"episode"`
					Title   string `json:"title"`
				} `json:"gaps"`
			} `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(progRec.Body.Bytes(), &progResp); err != nil {
		t.Fatal(err)
	}
	if progResp.Data.GapDataSource != fbzNative ||
		progResp.Data.Summary.SeriesCount != 2 ||
		progResp.Data.Summary.GapCount != 4 ||
		progResp.Data.Summary.FBZNative.TotalGrace != 3 ||
		progResp.Data.Summary.FBZNative.TotalPending != 1 ||
		progResp.Data.Summary.FBZNative.TotalMissingSeason != 1 {
		t.Fatalf("unexpected FBZ progress payload: %+v", progResp.Data)
	}
	if progResp.Data.Results[0].TMDBID != "50123" || progResp.Data.Results[1].TMDBID != "60456" {
		t.Fatalf("expected string & int tmdbId parsed accurately, got %+v", progResp.Data.Results)
	}

	// 4. excluded_libraries with legacy hex ID + numeric ID + FBZ UUID:
	// legacy hex/numeric IDs are ignored (never harm libTVA); UUID libTVB is accurately filtered out.
	cfgBody := fmt.Sprintf(`{"excluded_libraries":[%q,"42",%q]}`, legacyHex, strings.ToUpper(libTVB))
	if rec := doReq(http.MethodPost, "/api/gaps/config", cfgBody); rec.Code != http.StatusOK {
		t.Fatalf("save excluded_libraries = %d: %s", rec.Code, rec.Body.String())
	}
	sumAfterExcl, err := svc.CachedGapSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sumAfterExcl.SeriesCount != 1 || sumAfterExcl.MissingEpisodes != 3 {
		t.Fatalf("CachedGapSummary with excluded UUID want 1 series / 3 eps, got %+v", sumAfterExcl)
	}

	// 5. Single-episode ignore & whole-season ignore + unignore in fbz_native mode (no lost state).
	// Ignore single episode ser-alpha S01E02:
	if rec := doReq(http.MethodPost, "/api/gaps/ignore", `{"series_id":"ser-alpha","series_name":"Alpha Chronicle","season_number":1,"episode_number":2}`); rec.Code != http.StatusOK {
		t.Fatalf("ignore single episode = %d: %s", rec.Code, rec.Body.String())
	}
	// Ignore whole season ser-alpha S02 (episode_number: 0):
	if rec := doReq(http.MethodPost, "/api/gaps/ignore", `{"series_id":"ser-alpha","series_name":"Alpha Chronicle","season_number":2,"episode_number":0}`); rec.Code != http.StatusOK {
		t.Fatalf("ignore whole season = %d: %s", rec.Code, rec.Body.String())
	}
	// Both S01E02 and S02E01/E02 should now be filtered out in fbzGaps & CachedGapSummary!
	sumAllIgnored, err := svc.CachedGapSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sumAllIgnored.SeriesCount != 0 || sumAllIgnored.MissingEpisodes != 0 {
		t.Fatalf("expected 0 open gaps after single-ep + whole-season ignore, got %+v", sumAllIgnored)
	}
	// List ignores should include both S01E02 and S02 整季.
	igRec := doReq(http.MethodGet, "/api/gaps/ignores", "")
	if igRec.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/ignores = %d: %s", igRec.Code, igRec.Body.String())
	}
	var igResp struct {
		Data []struct {
			ID     int64  `json:"id"`
			Target string `json:"target"`
			Type   string `json:"type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(igRec.Body.Bytes(), &igResp); err != nil {
		t.Fatal(err)
	}
	var epIgnoreID, seasonIgnoreID int64
	for _, it := range igResp.Data {
		switch it.Target {
		case "S01E02":
			epIgnoreID = it.ID
		case "S02 整季":
			seasonIgnoreID = it.ID
		}
	}
	if epIgnoreID == 0 || seasonIgnoreID == 0 {
		t.Fatalf("expected both S01E02 and S02 整季 in ignores list, got %+v", igResp.Data)
	}
	// Unignore whole season S02 -> S02E01 & S02E02 immediately return, while S01E02 stays ignored!
	if rec := doReq(http.MethodPost, "/api/gaps/unignore", fmt.Sprintf(`{"id":%d,"type":"record"}`, seasonIgnoreID)); rec.Code != http.StatusOK {
		t.Fatalf("unignore season = %d: %s", rec.Code, rec.Body.String())
	}
	sumSeasonRestored, err := svc.CachedGapSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sumSeasonRestored.SeriesCount != 1 || sumSeasonRestored.MissingEpisodes != 2 {
		t.Fatalf("expected 1 series / 2 eps after restoring S02 while S01E02 stays ignored, got %+v", sumSeasonRestored)
	}
	// Batch unignore via legacy `ids` payload restores S01E02 -> all 3 episodes of ser-alpha return.
	if rec := doReq(http.MethodPost, "/api/gaps/unignore/batch", fmt.Sprintf(`{"ids":[%d]}`, epIgnoreID)); rec.Code != http.StatusOK {
		t.Fatalf("batch unignore by ids = %d: %s", rec.Code, rec.Body.String())
	}
	sumAllRestored, err := svc.CachedGapSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sumAllRestored.SeriesCount != 1 || sumAllRestored.MissingEpisodes != 3 {
		t.Fatalf("expected 1 series / 3 eps after restoring S01E02, got %+v", sumAllRestored)
	}

	// 6. Explicit scan triggers upstream POST /api/admin/missing-episodes/scan.
	if rec := doReq(http.MethodPost, "/api/gaps/scan/start", `{}`); rec.Code != http.StatusOK || scanCalls.Load() != 1 {
		t.Fatalf("explicit FBZ scan failed: code=%d scanCalls=%d body=%s", rec.Code, scanCalls.Load(), rec.Body.String())
	}

	// 7. Switching explicitly to self_scan switches CachedGapSummary to local SQLite gap_records.
	if rec := doReq(http.MethodPost, "/api/gaps/config", `{"gap_data_source":"self_scan"}`); rec.Code != http.StatusOK {
		t.Fatalf("switch to self_scan = %d: %s", rec.Code, rec.Body.String())
	}
	if svc.nativeGaps(ctx) {
		t.Fatal("explicit gap_data_source=self_scan must disable nativeGaps")
	}
	sumSelf, err := svc.CachedGapSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sumSelf.SeriesCount != 0 || sumSelf.MissingEpisodes != 0 {
		t.Fatalf("self_scan CachedGapSummary on empty local gap_records want 0/0, got %+v", sumSelf)
	}
}

func TestGapIgnoreBatchAndDeleteAvoidCrossTableDeletionAndDoubleCount(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.ensureGapsCompatSchema(ctx); err != nil {
		t.Fatal(err)
	}

	// Seed colliding numeric IDs across gap_records.id and gap_perfect_series.series_id,
	// plus a gap_records row whose series_id numerically matches another row's id.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (id, series_id, series_name, season_number, episode_number, status, created_at) VALUES
			(42, 'S-REC-42', 'Show 42', 1, 2, 1, '2026-12-29T00:00:00Z'),
			(123, 'S-REC-123', 'Show 123', 2, 1, 1, '2026-12-29T00:00:00Z'),
			(200, 'S-WHOLE', 'Whole Show', -1, -1, 1, '2026-12-29T00:00:00Z'),
			(999, '200', 'Numeric Series 200', 1, 5, 1, '2026-12-29T00:00:00Z');
		INSERT INTO gap_perfect_series (series_id, tmdb_id, series_name, marked_at) VALUES
			('42', '4200', 'Perfect Series 42', '2026-12-29T00:00:00Z'),
			('123', '12300', 'Perfect Series 123', '2026-12-29T00:00:00Z');
	`); err != nil {
		t.Fatal(err)
	}

	router := svc.Routes()
	doReq := func(path, payload string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload)))
		return rec
	}
	countRecord := func(id int64) int {
		var n int
		if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_records WHERE id = ? AND status = 1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	countPerfect := func(seriesID string) int {
		var n int
		if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_perfect_series WHERE series_id = ?`, seriesID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. POST /api/gaps/unignore/batch with both items and ids MUST process only items:
	// affected == len(items), and colliding gap_perfect_series('42', '123') & gap_records(123) remain intact.
	rec := doReq("/api/gaps/unignore/batch", `{"items":[{"id":42,"type":"record"}],"ids":[42,"123"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unignore/batch = %d: %s", rec.Code, rec.Body.String())
	}
	var batchResp struct {
		Status   string `json:"status"`
		Affected int    `json:"affected"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &batchResp); err != nil {
		t.Fatal(err)
	}
	if batchResp.Affected != 1 {
		t.Fatalf("unignore/batch affected = %d want 1 (body=%s)", batchResp.Affected, rec.Body.String())
	}
	if countRecord(42) != 0 || countRecord(123) != 1 || countPerfect("42") != 1 || countPerfect("123") != 1 {
		t.Fatalf("unignore/batch cross-table corruption: rec42=%d rec123=%d perf42=%d perf123=%d",
			countRecord(42), countRecord(123), countPerfect("42"), countPerfect("123"))
	}

	// 2. POST /api/gaps/ignore/delete for type=perfect deletes only gap_perfect_series('123'), leaving gap_records(123) intact.
	if rec := doReq("/api/gaps/ignore/delete", `{"id":"123","type":"perfect","target":"已完结/无缺集"}`); rec.Code != http.StatusOK {
		t.Fatalf("ignore/delete perfect = %d: %s", rec.Code, rec.Body.String())
	}
	if countPerfect("123") != 0 || countRecord(123) != 1 {
		t.Fatalf("ignore/delete perfect corrupted gap_records: perf123=%d rec123=%d", countPerfect("123"), countRecord(123))
	}

	// 3. POST /api/gaps/ignore/delete for type=record target=全剧集 deletes id=200 without also deleting series_id='200' (id=999).
	if rec := doReq("/api/gaps/ignore/delete", `{"id":200,"type":"record","target":"全剧集"}`); rec.Code != http.StatusOK {
		t.Fatalf("ignore/delete record = %d: %s", rec.Code, rec.Body.String())
	}
	if countRecord(200) != 0 || countRecord(999) != 1 {
		t.Fatalf("ignore/delete record target=全剧集 corrupted numeric series_id='200': rec200=%d rec999=%d", countRecord(200), countRecord(999))
	}

	// 4. POST /api/gaps/ignore/batch_delete with both items (perfect + record) and ids MUST process only items without double-counting or cross-table deletion.
	rec = doReq("/api/gaps/ignore/batch_delete", `{"items":[{"id":"42","type":"perfect","target":"已完结/无缺集"},{"id":123,"type":"record","target":"S02E01"}],"ids":["42",123,999]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("ignore/batch_delete = %d: %s", rec.Code, rec.Body.String())
	}
	batchResp.Affected = 0
	if err := json.Unmarshal(rec.Body.Bytes(), &batchResp); err != nil {
		t.Fatal(err)
	}
	if batchResp.Affected != 2 {
		t.Fatalf("ignore/batch_delete affected = %d want 2 (body=%s)", batchResp.Affected, rec.Body.String())
	}
	if countPerfect("42") != 0 || countRecord(123) != 0 || countRecord(999) != 1 {
		t.Fatalf("ignore/batch_delete mismatch: perf42=%d rec123=%d rec999=%d", countPerfect("42"), countRecord(123), countRecord(999))
	}

	// 5. deleteIgnoredRecordByID must tolerate nil dbReader without panicking.
	writerOnlySvc := NewService(WithDB(nil, mgr.MediaHub.Writer))
	if !writerOnlySvc.deleteIgnoredRecordByID(ctx, 999) {
		t.Fatal("deleteIgnoredRecordByID with nil dbReader should report true when row is deleted")
	}
	if countRecord(999) != 0 {
		t.Fatalf("expected record 999 deleted by writerOnlySvc, count=%d", countRecord(999))
	}
}

func TestFBZIgnoreSeasonForwardingAndSmooth404Downgrade(t *testing.T) {
	var ignoreCalls atomic.Int32
	var gotSeason atomic.Int32
	var return404 atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/missing-episodes/series/S-77/ignore-season":
			ignoreCalls.Add(1)
			if return404.Load() {
				http.NotFound(w, r)
				return
			}
			var body struct {
				SeasonNumber int `json:"seasonNumber"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotSeason.Store(int32(body.SeasonNumber))
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"ok":true}`)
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
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	router := svc.Routes()

	doIgnore := func(payload string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/gaps/ignore", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 1. Whole-season ignore (episode_number == 0) forwards to FBZ ignore-season.
	code, body := doIgnore(`{"series_id":"S-77","series_name":"DemoShow","season_number":2,"episode_number":0}`)
	if code != http.StatusOK || body["status"] != "success" || body["fbz_synced"] != true {
		t.Fatalf("expected fbz_synced=true, got code=%d body=%+v", code, body)
	}
	if ignoreCalls.Load() != 1 || gotSeason.Load() != 2 {
		t.Fatalf("expected 1 FBZ ignore-season call for season 2, got calls=%d season=%d", ignoreCalls.Load(), gotSeason.Load())
	}

	// 2. Single-episode ignore (episode_number > 0) does NOT call ignore-season.
	code, body = doIgnore(`{"series_id":"S-77","series_name":"DemoShow","season_number":2,"episode_number":4}`)
	if code != http.StatusOK || ignoreCalls.Load() != 1 {
		t.Fatalf("single episode ignore should not call ignore-season: code=%d calls=%d", code, ignoreCalls.Load())
	}

	// 3. Older FBZ returning 404 smoothly downgrades to local-only ignore without failing.
	return404.Store(true)
	code, body = doIgnore(`{"series_id":"S-77","series_name":"DemoShow","season_number":3,"episode_number":0}`)
	if code != http.StatusOK || body["status"] != "success" || body["fbz_synced"] != false || ignoreCalls.Load() != 2 {
		t.Fatalf("expected smooth 404 downgrade, got code=%d body=%+v calls=%d", code, body, ignoreCalls.Load())
	}
}
