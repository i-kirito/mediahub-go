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
	var summaryCalls, pageCalls atomic.Int32
	var unsupported, loop atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "fixture-key" {
			t.Error("native request missing header")
		}
		if unsupported.Load() {
			http.Error(w, "fixture-key", http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case base + "/summary":
			summaryCalls.Add(1)
			fmt.Fprint(w, `{"totalMissing":2,"totalUnaired":1,"totalIgnored":1,"affectedSeriesCount":1,"libraries":[{"id":"L1","name":"TV"}]}`)
		case base:
			pageCalls.Add(1)
			if r.URL.Query().Get("limit") != "200" {
				t.Error("incorrect limit")
			}
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprint(w, `{"items":[
					{"seriesId":"S1","seriesTitle":"Severance","seriesPosterTag":"rev1","seasonNumber":2,"episodeNumber":3,"status":"missing","airDate":"2025-01-29","libraryId":"L1","tmdbId":42},
					{"seriesId":"S1","seasonNumber":2,"episodeNumber":4,"status":"unaired"},
					{"seriesId":"S2","seasonNumber":1,"episodeNumber":1,"status":"ignored"}
				],"nextCursor":"v/+=1"}`)
			case "v/+=1":
				fmt.Fprint(w, `{"items":[
					{"seriesId":"S1","seriesTitle":"Severance","seasonNumber":2,"episodeNumber":3,"status":"missing"},
					{"seriesId":"S1","seriesTitle":"Severance","seasonNumber":2,"episodeNumber":5,"status":"missing","libraryId":"L1"}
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
			t.Errorf("unexpected path %s", r.URL.Path)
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
	if rec := request("GET", "/api/gaps/config", ""); !strings.Contains(rec.Body.String(), `"gap_data_source":"self_scan"`) {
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
			Results []struct {
				SeriesName  string `json:"series_name"`
				LibraryName string `json:"library_name"`
				Poster      string `json:"poster"`
				AutoFill    bool   `json:"auto_fill"`
				Gaps        []struct {
					Episode, Status int
					Date            string
				}
			}
		}
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Data.Results) != 1 {
		t.Fatal(rec.Body.String())
	}
	if out.Data.Results[0].Poster != "/api/gaps/poster/S1?name=Severance&tag=rev1" {
		t.Fatal(out.Data.Results[0].Poster)
	}

	series := out.Data.Results[0]
	if series.SeriesName != "Severance" || series.LibraryName != "TV" || !series.AutoFill || len(series.Gaps) != 2 ||
		series.Gaps[0].Episode != 3 || series.Gaps[0].Status != 1 || series.Gaps[0].Date != "2025-01-29" || series.Gaps[1].Episode != 5 {
		t.Fatal(rec.Body.String())
	}
	request("GET", "/api/gaps/scan/progress", "")
	if summaryCalls.Load() != 1 || pageCalls.Load() != 2 {
		t.Fatal("snapshot cache was bypassed")
	}
	if rec = request("POST", "/api/gaps/scan/start", ""); rec.Code != 200 || summaryCalls.Load() != 2 || pageCalls.Load() != 4 {
		t.Fatal(rec.Body.String())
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
