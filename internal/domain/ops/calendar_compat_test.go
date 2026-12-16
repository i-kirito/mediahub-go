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
			dataJSON: `{"series_name":"Test Anime","series_id":"s1","tmdb_id":"100","ep_name":"第 5 集","season":1,"episode":5,"air_date":"2026-12-16","status":"today","poster_path":"/p5.jpg","overview":"","series_overview":"Series overview"}`,
		},
		{
			id: "s1_1_6", seriesID: "s1", airDate: "2026-12-17", status: "upcoming", season: 1, episode: 6,
			dataJSON: `{"series_name":"Test Anime","series_id":"s1","tmdb_id":"100","ep_name":"第 6 集","season":1,"episode":6,"air_date":"2026-12-17","status":"upcoming","poster_path":"/p6.jpg"}`,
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
	if item.SeriesName != "Test Anime" || item.Episode != 5 || item.PosterPath != "/p5.jpg" || item.SeriesOverview != "Series overview" || item.Status != "today" {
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
	if got := compact.Days[0].Items[0]; got.SeriesName != "Test Anime" || got.Season != 1 || got.Episode != 5 || got.Status != "today" || got.PosterPath != "/p5.jpg" {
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
