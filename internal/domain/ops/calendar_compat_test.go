package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestWeeklyCalendarLegacyFieldsFromCache(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
		WithCalendarCacheTTL(2*time.Minute),
	)
	if err := svc.EnsureSchema(t.Context()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	rows := []struct {
		id, seriesID, airDate, status, dataJSON string
		season, episode                         int
	}{
		{
			id: "s1_1_5", seriesID: "s1", airDate: "2026-12-16", status: "today", season: 1, episode: 5,
			dataJSON: `{"series_name":"Test Anime","series_id":"s1","tmdb_id":"100","ep_name":"第 5 集","season":1,"episode":5,"air_date":"2026-12-16","status":"today","poster_path":"/poster5.jpg","overview":"","series_overview":"Series overview"}`,
		},
		{
			id: "s1_1_6", seriesID: "s1", airDate: "2026-12-17", status: "upcoming", season: 1, episode: 6,
			dataJSON: `{"series_name":"Test Anime","series_id":"s1","tmdb_id":"100","ep_name":"第 6 集","season":1,"episode":6,"air_date":"2026-12-17","status":"upcoming","poster_path":"/poster6.jpg"}`,
		},
		{
			id: "emby-dup", seriesID: "s1", airDate: "2026-12-16", status: "in_library", season: 1, episode: 5,
			dataJSON: `{"series_name":"Test Anime","series_id":"s1","season":1,"episode":5,"air_date":"2026-12-16","status":"in_library","in_library":true}`,
		},
	}
	for _, row := range rows {
		if _, err := mgr.MediaHub.Writer.Exec(
			`INSERT INTO tv_calendar_cache (id, series_id, season, episode, air_date, status, data_json) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			row.id, row.seriesID, row.season, row.episode, row.airDate, row.status, row.dataJSON,
		); err != nil {
			t.Fatalf("seed calendar cache %s: %v", row.id, err)
		}
	}

	r := chi.NewRouter()
	svc.MountUserRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendar/weekly = %d: %s", rec.Code, rec.Body.String())
	}
	var resp WeeklyCalendarResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode calendar response: %v", err)
	}
	if resp.DateRange != "12/14 - 12/20" || resp.CurrentTTL != 120 || resp.Total != 2 {
		t.Fatalf("unexpected top-level calendar fields: range=%q ttl=%d total=%d", resp.DateRange, resp.CurrentTTL, resp.Total)
	}
	if len(resp.Days) != 7 {
		t.Fatalf("expected 7 days, got %d", len(resp.Days))
	}
	var wed *CalendarDay
	for i := range resp.Days {
		if resp.Days[i].Date == "2026-12-16" {
			wed = &resp.Days[i]
		}
	}
	if wed == nil {
		t.Fatalf("missing wednesday day in response: %+v", resp.Days)
	}
	if wed.WeekdayCN != "周三" || !wed.IsToday {
		t.Fatalf("unexpected wednesday metadata: %+v", wed)
	}
	if len(wed.Items) != 1 || len(wed.Episodes) != 1 {
		t.Fatalf("expected deduped single episode item, items=%d episodes=%d", len(wed.Items), len(wed.Episodes))
	}
	item := wed.Items[0]
	if item.SeriesName != "Test Anime" || item.Episode != 5 || item.PosterPath != "/poster5.jpg" || item.SeriesOverview != "Series overview" || item.Status != "today" {
		t.Fatalf("unexpected calendar item mapping: %+v", item)
	}
	if len(item.CalendarEpisodes) != 1 || item.CalendarEpisodes[0] != 5 {
		t.Fatalf("expected calendar_episodes [5], got %v", item.CalendarEpisodes)
	}

	compactRec := httptest.NewRecorder()
	r.ServeHTTP(compactRec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly?compact=1", nil))
	if compactRec.Code != http.StatusOK {
		t.Fatalf("GET compact /api/calendar/weekly = %d: %s", compactRec.Code, compactRec.Body.String())
	}
	var compact WeeklyCalendarCompactResponse
	if err := json.Unmarshal(compactRec.Body.Bytes(), &compact); err != nil {
		t.Fatalf("decode compact calendar response: %v", err)
	}
	if compact.Status != "success" || len(compact.Days) != 1 || !compact.Days[0].IsToday || compact.Total != 1 {
		t.Fatalf("unexpected compact calendar response: %+v", compact)
	}
	if got := compact.Days[0].Items[0]; got.SeriesName != "Test Anime" || got.Season != 1 || got.Episode != 5 || got.Status != "today" || got.PosterPath != "/poster5.jpg" {
		t.Fatalf("unexpected compact calendar item: %+v", got)
	}
	if compactRec.Body.Len() >= rec.Body.Len() {
		t.Fatalf("compact calendar should be smaller than full response: compact=%d full=%d", compactRec.Body.Len(), rec.Body.Len())
	}
	compactBody := compactRec.Body.String()
	if strings.Contains(compactBody, "series_overview") || strings.Contains(compactBody, `"overview"`) {
		t.Fatalf("compact calendar leaked oversized overview fields: %s", compactBody)
	}
}

func TestWeeklyCalendarLegacyQueryParams(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cal := &fakeCalendarProvider{
		entries: []CalendarEntry{{
			ID: "ep-1", SeriesID: "ser-1", SeriesName: "Test", Season: 1, Episode: 1,
			AirDate: "2026-12-23", Status: "upcoming",
		}},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithCalendarProvider(cal),
		WithClock(func() time.Time { return now }),
		WithCalendarCacheTTL(2*time.Minute),
	)
	if err := svc.EnsureSchema(t.Context()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := chi.NewRouter()
	svc.MountUserRoutes(r)
	get := func(path string) WeeklyCalendarResponse {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		var resp WeeklyCalendarResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return resp
	}
	if resp := get("/api/calendar/weekly"); resp.WeekStart != "2026-12-14" || resp.DateRange != "12/14 - 12/20" || cal.calls.Load() != 1 {
		t.Fatalf("default week mismatch: %+v calls=%d", resp, cal.calls.Load())
	}
	_ = get("/api/calendar/weekly")
	if cal.calls.Load() != 1 {
		t.Fatalf("expected TTL cache hit, calls=%d", cal.calls.Load())
	}
	_ = get("/api/calendar/weekly?force_refresh=true")
	if cal.calls.Load() != 2 {
		t.Fatalf("force_refresh did not bypass cache, calls=%d", cal.calls.Load())
	}
	next := get("/api/calendar/weekly?week_offset=1")
	if next.WeekStart != "2026-12-21" || next.DateRange != "12/21 - 12/27" || next.Total != 1 {
		t.Fatalf("week_offset=1 mismatch: %+v", next)
	}
	prev := get("/api/calendar/weekly?offset=-1&refresh=1")
	if prev.WeekStart != "2026-12-07" || prev.DateRange != "12/07 - 12/13" || prev.Total != 0 {
		t.Fatalf("offset=-1 mismatch: %+v", prev)
	}
	if cal.calls.Load() != 4 {
		t.Fatalf("expected 4 provider calls, got %d", cal.calls.Load())
	}
}

func TestCalendarStatusMapping(t *testing.T) {
	cases := []struct {
		name  string
		entry CalendarEntry
		want  string
	}{
		{"in_library", CalendarEntry{Status: "in_library", InLibrary: true, AirDate: "2026-12-10"}, "ready"},
		{"legacy_ready", CalendarEntry{Status: "ready", AirDate: "2026-12-10"}, "ready"},
		{"today", CalendarEntry{AirDate: "2026-12-16"}, "today"},
		{"past_missing", CalendarEntry{AirDate: "2026-12-10"}, "missing"},
		{"future_upcoming", CalendarEntry{AirDate: "2026-12-20"}, "upcoming"},
		{"aired", CalendarEntry{Status: "aired", AirDate: "2026-12-10"}, "missing"},
	}
	for _, tc := range cases {
		e := tc.entry
		normalizeCalendarEntry(&e, "2026-12-16")
		if e.Status != tc.want {
			t.Fatalf("%s: status=%q want %q", tc.name, e.Status, tc.want)
		}
	}
}

func TestWeeklyCalendarMergesLegacyCacheWithFBZLiveBySeriesName(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	fbzUUID1 := "11111111-2222-3333-4444-555555555555"
	fbzUUID2 := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	cal := &fakeCalendarProvider{
		entries: []CalendarEntry{
			// Same show & episode from live FBZ (UUID series_id, no TMDB ID, no poster_path).
			{
				ID:         "ep-fbz-1",
				SeriesID:   fbzUUID1,
				SeriesName: "Demo Show",
				Season:     1,
				Episode:    5,
				AirDate:    "2026-12-16",
				Status:     "in_library",
				InLibrary:  true,
			},
			// Same show, new episode not in cache (should still inherit poster_path from metaByName).
			{
				ID:         "ep-fbz-2",
				SeriesID:   fbzUUID1,
				SeriesName: "Demo Show",
				Season:     1,
				Episode:    6,
				AirDate:    "2026-12-17",
				Status:     "in_library",
				InLibrary:  true,
			},
			// Brand-new FBZ show absent from cache (retains UUID for proxy fallback).
			{
				ID:         "ep-fbz-3",
				SeriesID:   fbzUUID2,
				SeriesName: "Brand New FBZ Show",
				Season:     1,
				Episode:    1,
				AirDate:    "2026-12-16",
				Status:     "in_library",
				InLibrary:  true,
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
		WithCalendarProvider(cal),
	)
	if err := svc.EnsureSchema(t.Context()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Legacy Emby numeric series_id row in tv_calendar_cache with TMDB poster_path & overview.
	if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(), `INSERT INTO tv_calendar_cache (id, series_id, season, episode, air_date, status, data_json) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"1767258_1_5", "1767258", 1, 5, "2026-12-16", "upcoming",
		`{"series_name":"Demo Show","series_id":"1767258","tmdb_id":"300001","ep_name":"Ep 5","season":1,"episode":5,"air_date":"2026-12-16","status":"upcoming","poster_path":"/demo_poster.jpg","series_overview":"Demo overview"}`,
	); err != nil {
		t.Fatalf("seed legacy cache: %v", err)
	}

	resp, err := svc.GetWeeklyCalendar(t.Context(), "2026-12-14", true)
	if err != nil {
		t.Fatalf("GetWeeklyCalendar: %v", err)
	}
	if resp.Total != 3 {
		t.Fatalf("expected 3 merged entries (no duplicate for Demo Show S01E05), got %d: %+v", resp.Total, resp.Items)
	}

	byEp := make(map[string]CalendarEntry, len(resp.Items))
	for _, it := range resp.Items {
		byEp[it.SeriesName+"#"+it.AirDate] = it
	}
	ep5 := byEp["Demo Show#2026-12-16"]
	if ep5.Status != "ready" || !ep5.InLibrary || ep5.PosterPath != "/demo_poster.jpg" || ep5.TMDBID != "300001" || ep5.SeriesID != fbzUUID1 {
		t.Fatalf("unexpected merged ep5: %+v", ep5)
	}
	ep6 := byEp["Demo Show#2026-12-17"]
	if ep6.Status != "ready" || ep6.PosterPath != "/demo_poster.jpg" || ep6.TMDBID != "300001" || ep6.SeriesOverview != "Demo overview" {
		t.Fatalf("expected ep6 to inherit metadata by series name: %+v", ep6)
	}
	brandNew := byEp["Brand New FBZ Show#2026-12-16"]
	if brandNew.Status != "ready" || brandNew.SeriesID != fbzUUID2 || brandNew.PosterPath != "" {
		t.Fatalf("unexpected brand new FBZ entry: %+v", brandNew)
	}
	if brandNew.PosterURL != "/api/proxy/image/"+fbzUUID2+"/primary" {
		t.Fatalf("expected brandNew.PosterURL to point at FBZ proxy image, got %q", brandNew.PosterURL)
	}
}

func TestWeeklyCalendarPosterURLAndBackfill(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	// Create content_subscriptions & media_requests tables to verify batched local backfill (zero N+1).
	if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(), `
		CREATE TABLE IF NOT EXISTS content_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			original_title TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT 'tv',
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			poster_path TEXT NOT NULL DEFAULT '',
			overview TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS media_requests (
			tmdb_id INTEGER,
			media_type TEXT,
			title TEXT,
			poster_path TEXT,
			series_id TEXT DEFAULT '',
			updated_at TEXT DEFAULT ''
		);
	`); err != nil {
		t.Fatalf("create backfill tables: %v", err)
	}

	fbzUUIDA := "11111111-2222-3333-4444-555555555551"
	embyIDB := "42001"
	cal := &fakeCalendarProvider{
		entries: []CalendarEntry{
			// In-library FBZ UUID show with empty poster_path; subscription has TMDB poster_path.
			{
				ID:         "ep-synth-a",
				SeriesID:   fbzUUIDA,
				SeriesName: "Synthetic Show A",
				Season:     1,
				Episode:    3,
				AirDate:    "2026-12-16",
				Status:     "in_library",
				InLibrary:  true,
			},
			// In-library Emby numeric ID show; historical cache (prior week) has TMDB poster_path.
			{
				ID:         "ep-synth-b",
				SeriesID:   embyIDB,
				SeriesName: "Synthetic Show B",
				Season:     2,
				Episode:    4,
				AirDate:    "2026-12-17",
				Status:     "in_library",
				InLibrary:  true,
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
		WithCalendarProvider(cal),
	)
	if err := svc.EnsureSchema(t.Context()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Seed backfill sources & current-week non-in-library entries.
	if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(),
		`INSERT INTO content_subscriptions (title, original_title, media_type, tmdb_id, poster_path, overview, updated_at)
		 VALUES (?, ?, 'tv', 90001, '/synthPosterA1.jpg', 'Synthetic A overview', '2026-12-16T00:00:00Z')`,
		"Synthetic Show A", "Synthetic A Orig",
	); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	// Prior-week tv_calendar_cache row (outside 2026-12-14..2026-12-20) for Synthetic Show B.
	if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(),
		`INSERT INTO tv_calendar_cache (id, series_id, season, episode, air_date, status, data_json) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"emby_b_prev", embyIDB, 2, 3, "2026-12-09", "ready",
		`{"series_name":"Synthetic Show B","series_id":"42001","tmdb_id":"90002","season":2,"episode":3,"air_date":"2026-12-09","status":"ready","poster_path":"/synthPosterB2.jpg","series_overview":"Synthetic B overview"}`,
	); err != nil {
		t.Fatalf("seed prior-week cache: %v", err)
	}

	// Current-week un-ingested shows: TMDB, Bangumi HTTP, Douban HTTPS, and already-proxied FBZ path.
	seedRows := []struct {
		id, sid, airDate, status, data string
		ep                             int
	}{
		{
			id: "tmdb_missing_1", sid: "", airDate: "2026-12-15", status: "missing", ep: 1,
			data: `{"series_name":"Synthetic Show C","tmdb_id":"90003","season":1,"episode":1,"air_date":"2026-12-15","status":"missing","poster_path":"/synthPosterC3.jpg"}`,
		},
		{
			id: "bgm_upcoming_1", sid: "", airDate: "2026-12-18", status: "upcoming", ep: 2,
			data: `{"series_name":"Synthetic Show D","tmdb_id":"90004","season":1,"episode":2,"air_date":"2026-12-18","status":"upcoming","poster_path":"http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg"}`,
		},
		{
			id: "douban_upcoming_1", sid: "", airDate: "2026-12-18", status: "upcoming", ep: 3,
			data: `{"series_name":"Synthetic Show E","tmdb_id":"90005","season":1,"episode":3,"air_date":"2026-12-18","status":"upcoming","poster_path":"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg"}`,
		},
		{
			id: "proxy_pass_1", sid: "", airDate: "2026-12-19", status: "upcoming", ep: 1,
			data: `{"series_name":"Synthetic Show F","tmdb_id":"90006","season":1,"episode":1,"air_date":"2026-12-19","status":"upcoming","poster_path":"/api/proxy/image/fbz-item-9/primary"}`,
		},
	}
	for _, row := range seedRows {
		if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(),
			`INSERT INTO tv_calendar_cache (id, series_id, season, episode, air_date, status, data_json) VALUES (?, ?, 1, ?, ?, ?, ?)`,
			row.id, row.sid, row.ep, row.airDate, row.status, row.data,
		); err != nil {
			t.Fatalf("seed row %s: %v", row.id, err)
		}
	}

	r := chi.NewRouter()
	svc.MountUserRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/calendar/weekly = %d: %s", rec.Code, rec.Body.String())
	}
	var resp WeeklyCalendarResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode weekly response: %v", err)
	}
	byName := make(map[string]CalendarEntry, len(resp.Items))
	for _, it := range resp.Items {
		byName[it.SeriesName] = it
	}

	// 1. In-library FBZ UUID show: primary PosterURL uses FBZ image proxy, TMDB poster_path backfilled from content_subscriptions.
	showA := byName["Synthetic Show A"]
	if showA.PosterURL != "/api/proxy/image/"+fbzUUIDA+"/primary" {
		t.Fatalf("Synthetic Show A PosterURL = %q, want FBZ proxy", showA.PosterURL)
	}
	if showA.PosterPath != "/synthPosterA1.jpg" || showA.TMDBID != "90001" {
		t.Fatalf("Synthetic Show A backfill failed: poster_path=%q tmdb_id=%q", showA.PosterPath, showA.TMDBID)
	}

	// 2. In-library Emby numeric ID show: primary PosterURL uses Emby image proxy, TMDB poster_path backfilled from prior-week cache.
	showB := byName["Synthetic Show B"]
	if showB.PosterURL != "/api/proxy/image/42001/primary" || showB.PosterPath != "/synthPosterB2.jpg" {
		t.Fatalf("Synthetic Show B mismatch: poster_url=%q poster_path=%q", showB.PosterURL, showB.PosterPath)
	}

	// 3. Un-ingested missing TMDB show: PosterURL routes through /api/proxy/tmdb_poster.
	showC := byName["Synthetic Show C"]
	if showC.PosterURL != "/api/proxy/tmdb_poster?path=%2FsynthPosterC3.jpg&size=w185" {
		t.Fatalf("Synthetic Show C PosterURL = %q, want tmdb_poster proxy", showC.PosterURL)
	}

	// 4. Bangumi http:// upgraded to https:// and routed through /api/proxy/external_poster.
	showD := byName["Synthetic Show D"]
	if showD.PosterPath != "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg" {
		t.Fatalf("Synthetic Show D PosterPath not upgraded to https: %q", showD.PosterPath)
	}
	if !strings.HasPrefix(showD.PosterURL, "/api/proxy/external_poster?url=https%3A%2F%2Flain.bgm.tv%2F") {
		t.Fatalf("Synthetic Show D PosterURL = %q, want external_poster proxy", showD.PosterURL)
	}

	// 5. Douban https:// routed through /api/proxy/external_poster.
	showE := byName["Synthetic Show E"]
	if !strings.HasPrefix(showE.PosterURL, "/api/proxy/external_poster?url=https%3A%2F%2Fimg3.doubanio.com%2F") {
		t.Fatalf("Synthetic Show E PosterURL = %q, want external_poster proxy", showE.PosterURL)
	}

	// 6. Existing /api/proxy/image/... path passes through untouched and is never wrapped in tmdb_poster.
	showF := byName["Synthetic Show F"]
	if showF.PosterURL != "/api/proxy/image/fbz-item-9/primary" {
		t.Fatalf("Synthetic Show F PosterURL = %q, want passthrough proxy path", showF.PosterURL)
	}

	// 7. Compact today response includes PosterURL & InLibrary for Synthetic Show A.
	compactRec := httptest.NewRecorder()
	r.ServeHTTP(compactRec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly?compact=1", nil))
	if compactRec.Code != http.StatusOK {
		t.Fatalf("GET compact = %d: %s", compactRec.Code, compactRec.Body.String())
	}
	var compact WeeklyCalendarCompactResponse
	if err := json.Unmarshal(compactRec.Body.Bytes(), &compact); err != nil {
		t.Fatalf("decode compact: %v", err)
	}
	if len(compact.Days) != 1 || len(compact.Days[0].Items) != 1 {
		t.Fatalf("expected 1 today compact item, got %+v", compact.Days)
	}
	gotToday := compact.Days[0].Items[0]
	if !gotToday.InLibrary || gotToday.PosterURL != "/api/proxy/image/"+fbzUUIDA+"/primary" || gotToday.PosterPath != "/synthPosterA1.jpg" {
		t.Fatalf("unexpected compact today poster fields: %+v", gotToday)
	}
}

func TestSanitizeCalendarPosterPathStrictWhitelistAndTraversalRejection(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		// Rejected traversal, invalid IDs, arbitrary proxy paths, and short TMDB paths
		{"/Items/../Images/Primary", ""},
		{"/Items/./Images/Primary", ""},
		{"/Items/0/Images/Primary", ""},
		{"/Items/foo..bar/Images/Primary", ""},
		{"https://emby.local/Items/../Images/Primary", ""},
		{"https://emby.local/Items/0/Images/Primary", ""},
		{"/api/proxy/image/../primary", ""},
		{"/api/proxy/image/./primary", ""},
		{"/api/proxy/image/0/primary", ""},
		{"/api/proxy/image/foo..bar/primary", ""},
		{"/api/proxy/image/%2e%2e/primary", ""},
		{"/api/proxy/image/fbz-item-9/primary?evil=1", ""},
		{"/api/proxy/clear_cache", ""},
		{"/api/proxy/external_poster?url=http://evil.example/x.jpg", ""},
		{"/api/proxy/tmdb_poster?path=%2Fa.jpg&size=w342", ""},
		{"/static/img/../secret.png", ""},
		{"/static/img/%2e%2e/secret.png", ""},
		{"/static/js/app.js", ""},
		{"/a.jpg", ""},
		{"http://evil.example/bad.jpg", ""},

		// Allowed strict internal paths and normalized external URLs
		{"/api/proxy/image/fbz-item-9/primary", "/api/proxy/image/fbz-item-9/primary"},
		{"/api/proxy/image/fbz-item-9/primary?v=tag1", "/api/proxy/image/fbz-item-9/primary?v=tag1"},
		{"/api/proxy/tmdb_poster?path=%2Fabcde.jpg&size=w342", "/api/proxy/tmdb_poster?path=%2Fabcde.jpg&size=w342"},
		{"/api/proxy/tmdb_poster?path=%2Fabcde.jpg&size=original", "/api/proxy/tmdb_poster?path=%2Fabcde.jpg&size=w185"},
		{
			"/api/proxy/external_poster?url=http%3A%2F%2Flain.bgm.tv%2Fpic%2Fcover%2Fl%2F8f%2F2a%2F123456_AbCdE.jpg",
			"/api/proxy/external_poster?url=https%3A%2F%2Flain.bgm.tv%2Fpic%2Fcover%2Fl%2F8f%2F2a%2F123456_AbCdE.jpg",
		},
		{"/static/img/demo.png", "/static/img/demo.png"},
		{"/abcde.jpg", "/abcde.jpg"},
	}

	for _, tc := range cases {
		if got := sanitizeCalendarPosterPath(tc.raw); got != tc.want {
			t.Fatalf("sanitizeCalendarPosterPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if got := calendarSeriesProxyURL(".."); got != "" {
		t.Fatalf("calendarSeriesProxyURL(..) = %q, want empty", got)
	}
	if got := calendarSeriesProxyURL("."); got != "" {
		t.Fatalf("calendarSeriesProxyURL(.) = %q, want empty", got)
	}
	if got := calendarSeriesProxyURL("foo..bar"); got != "" {
		t.Fatalf("calendarSeriesProxyURL(foo..bar) = %q, want empty", got)
	}
}

func TestWeeklyCalendarSanitizesDirtyPosterPathBeforeBackfill(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(), `
		CREATE TABLE IF NOT EXISTS content_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			original_title TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT 'tv',
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			poster_path TEXT NOT NULL DEFAULT '',
			overview TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS media_requests (
			tmdb_id INTEGER,
			media_type TEXT,
			title TEXT,
			poster_path TEXT,
			series_id TEXT DEFAULT '',
			updated_at TEXT DEFAULT ''
		);
	`); err != nil {
		t.Fatalf("create backfill tables: %v", err)
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(t.Context()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Seed real posters in content_subscriptions for backfill recovery.
	if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(),
		`INSERT INTO content_subscriptions (title, media_type, tmdb_id, poster_path, updated_at) VALUES
		 ('Dirty External Show', 'tv', 91001, '/recoveredExt01.jpg', '2026-12-16T00:00:00Z'),
		 ('Dirty Short Show', 'tv', 91002, '/recoveredShort02.jpg', '2026-12-16T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed subscriptions: %v", err)
	}

	// Seed current-week cache entries with dirty poster_path values.
	dirtyRows := []struct {
		id, airDate, data string
		ep                int
	}{
		{
			id: "dirty_ext_1", airDate: "2026-12-16", ep: 1,
			data: `{"series_name":"Dirty External Show","tmdb_id":"91001","season":1,"episode":1,"air_date":"2026-12-16","status":"today","poster_path":"http://evil.example/bad.jpg"}`,
		},
		{
			id: "dirty_short_2", airDate: "2026-12-17", ep: 2,
			data: `{"series_name":"Dirty Short Show","tmdb_id":"91002","season":1,"episode":2,"air_date":"2026-12-17","status":"upcoming","poster_path":"/a.jpg"}`,
		},
	}
	for _, row := range dirtyRows {
		if _, err := mgr.MediaHub.Writer.ExecContext(t.Context(),
			`INSERT INTO tv_calendar_cache (id, series_id, season, episode, air_date, status, data_json) VALUES (?, '', 1, ?, ?, 'upcoming', ?)`,
			row.id, row.ep, row.airDate, row.data,
		); err != nil {
			t.Fatalf("seed dirty row %s: %v", row.id, err)
		}
	}

	resp, err := svc.GetWeeklyCalendar(t.Context(), "2026-12-14", true)
	if err != nil {
		t.Fatalf("GetWeeklyCalendar: %v", err)
	}
	byName := make(map[string]CalendarEntry, len(resp.Items))
	for _, it := range resp.Items {
		byName[it.SeriesName] = it
	}

	gotExt := byName["Dirty External Show"]
	if gotExt.PosterPath != "/recoveredExt01.jpg" || gotExt.PosterURL != "/api/proxy/tmdb_poster?path=%2FrecoveredExt01.jpg&size=w185" {
		t.Fatalf("Dirty External Show was not cleaned and backfilled: %+v", gotExt)
	}
	gotShort := byName["Dirty Short Show"]
	if gotShort.PosterPath != "/recoveredShort02.jpg" || gotShort.PosterURL != "/api/proxy/tmdb_poster?path=%2FrecoveredShort02.jpg&size=w185" {
		t.Fatalf("Dirty Short Show was not cleaned and backfilled: %+v", gotShort)
	}
}
