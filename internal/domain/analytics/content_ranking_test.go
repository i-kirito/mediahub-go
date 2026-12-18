package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// fakeFilteredPlayback implements PlaybackReader plus the optional
// FilteredTopItemsProvider used by the content-ranking endpoint, capturing the
// filter it receives and applying a minimal version of the SQL semantics.
type fakeFilteredPlayback struct {
	fakePlaybackReader
	lastFilter    TopItemsFilter
	filteredCalls int
}

func (f *fakeFilteredPlayback) GetTopItemsFiltered(_ context.Context, fl TopItemsFilter) ([]TopItemStat, error) {
	f.filteredCalls++
	f.lastFilter = fl
	allow := map[string]bool{}
	for _, t := range fl.ItemTypes {
		allow[lowerStr(t)] = true
	}
	deny := map[string]bool{}
	for _, t := range fl.ExcludeTypes {
		deny[lowerStr(t)] = true
	}
	out := make([]TopItemStat, 0, len(f.movies))
	for _, it := range f.movies {
		lt := lowerStr(it.ItemType)
		if len(allow) > 0 && !allow[lt] {
			continue
		}
		if len(deny) > 0 && deny[lt] {
			continue
		}
		if fl.UserID != "" && it.UniqueUsers <= 0 {
			// fake rows without user attribution can't match a user filter
			continue
		}
		out = append(out, it)
	}
	if fl.SortByTime {
		sortTopItemsByTime(out)
	}
	if fl.Limit > 0 && len(out) > fl.Limit {
		out = out[:fl.Limit]
	}
	return out, nil
}

func lowerStr(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 32
		}
	}
	return string(b)
}

func sortTopItemsByTime(items []TopItemStat) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j-1].DurationSeconds < items[j].DurationSeconds; j-- {
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}

func TestResolveRankingPeriod(t *testing.T) {
	// Deterministic clock: UTC so local==UTC in the test process.
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) // Thursday
	cases := []struct {
		period             string
		wantStart, wantEnd string
		wantDays           int
		wantOK             bool
	}{
		{"", "", "", 0, false},
		{"all", "", "", 0, false},
		{"banana", "", "", 0, false},
		{"today", "2026-12-17T00:00:00Z", "2026-12-18T00:00:00Z", 1, true},
		{"week", "2026-12-14T00:00:00Z", "2026-12-21T00:00:00Z", 7, true}, // Monday-start
		{"month", "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z", 30, true},
		{"quarter", "2026-10-01T00:00:00Z", "2027-01-01T00:00:00Z", 90, true}, // Q4
		{"year", "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z", 365, true},
		{"previous_today", "2026-12-16T00:00:00Z", "2026-12-17T00:00:00Z", 1, true},
		{"previous_week", "2026-12-07T00:00:00Z", "2026-12-14T00:00:00Z", 7, true},
		{"previous_month", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z", 30, true},
		{"previous_year", "2025-01-01T00:00:00Z", "2026-01-01T00:00:00Z", 365, true},
	}
	for _, c := range cases {
		start, end, days, ok := resolveRankingPeriod(c.period, now)
		if ok != c.wantOK {
			t.Fatalf("period %q ok=%v want %v", c.period, ok, c.wantOK)
		}
		if !ok {
			continue
		}
		if got := start.UTC().Format(time.RFC3339); got != c.wantStart {
			t.Errorf("period %q start=%s want %s", c.period, got, c.wantStart)
		}
		if got := end.UTC().Format(time.RFC3339); got != c.wantEnd {
			t.Errorf("period %q end=%s want %s", c.period, got, c.wantEnd)
		}
		if days != c.wantDays {
			t.Errorf("period %q days=%d want %d", c.period, days, c.wantDays)
		}
	}
}

func TestHandleTopMoviesContentRankingContract(t *testing.T) {
	pb := &fakeFilteredPlayback{
		fakePlaybackReader: fakePlaybackReader{
			movies: []TopItemStat{
				{ItemID: "i1", ItemName: "Interstellar", ItemType: "Movie", PlayCount: 5, DurationSeconds: 100, UniqueUsers: 2},
				{ItemID: "i2", ItemName: "Severance", ItemType: "Episode", PlayCount: 9, DurationSeconds: 900, UniqueUsers: 3},
				{ItemID: "i3", ItemName: "Some Trailer", ItemType: "Trailer", PlayCount: 99, DurationSeconds: 9999, UniqueUsers: 1},
			},
		},
	}
	svc := NewService(WithPlaybackReader(pb), WithClock(func() time.Time {
		return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	}))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	// Content page request: period + user + category + sort + exclusions.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/api/stats/top_movies?user_id=u1&category=Movie&period=today&sort_by=count&exclude_types=Trailer,Photo", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp TopMoviesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "success" || resp.Period != "today" {
		t.Fatalf("unexpected envelope: %+v", resp)
	}
	if pb.filteredCalls != 1 {
		t.Fatalf("expected filtered provider path, calls=%d", pb.filteredCalls)
	}
	f := pb.lastFilter
	if f.UserID != "u1" || len(f.ItemTypes) != 1 || f.ItemTypes[0] != "Movie" || f.SortByTime {
		t.Fatalf("filter not forwarded: %+v", f)
	}
	if len(f.ExcludeTypes) != 2 || f.Limit != contentRankingLimit {
		t.Fatalf("exclude/limit wrong: %+v", f)
	}
	if f.Start.IsZero() || f.End.IsZero() {
		t.Fatalf("period window not set: %+v", f)
	}
	for _, it := range resp.Items {
		if lowerStr(it.ItemType) == "trailer" || lowerStr(it.ItemType) == "photo" {
			t.Fatalf("excluded type leaked: %+v", it)
		}
		if lowerStr(it.ItemType) != "movie" {
			t.Fatalf("category filter leaked: %+v", it)
		}
	}

	// The raw JSON must expose the legacy top-level "data" array with
	// PascalCase fields the content page reads (json.data[].ItemName/PlayCount/TotalTime).
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	dataArr, ok := raw["data"].([]any)
	if !ok || len(dataArr) == 0 {
		t.Fatalf("missing legacy data array: %v", raw["data"])
	}
	row := dataArr[0].(map[string]any)
	for _, key := range []string{"ItemId", "ItemName", "ItemType", "PlayCount", "TotalTime"} {
		if _, ok := row[key]; !ok {
			t.Fatalf("legacy row missing %q: %v", key, row)
		}
	}

	// previous_* windows shift the window backwards.
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=previous_today", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("previous status=%d", w2.Code)
	}
	if pb.lastFilter.Start.Format(time.RFC3339) != "2026-12-16T00:00:00Z" {
		t.Fatalf("previous_today window wrong: %+v", pb.lastFilter)
	}

	// sort_by=time must request duration ordering.
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=month&sort_by=time", nil))
	if w3.Code != http.StatusOK || !pb.lastFilter.SortByTime {
		t.Fatalf("sort_by=time not forwarded: code=%d filter=%+v", w3.Code, pb.lastFilter)
	}

	// user_id=all means no user filter.
	w4 := httptest.NewRecorder()
	r.ServeHTTP(w4, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=week&user_id=all", nil))
	if w4.Code != http.StatusOK || pb.lastFilter.UserID != "" {
		t.Fatalf("user_id=all should clear filter: code=%d user=%q", w4.Code, pb.lastFilter.UserID)
	}
}

func TestHandleTopMoviesDegradesWithoutFilteredProvider(t *testing.T) {
	// Plain reader without FilteredTopItemsProvider: period requests must
	// still succeed via the rolling-window approximation.
	pb := &fakePlaybackReader{
		movies: []TopItemStat{
			{ItemID: "i1", ItemName: "Interstellar", ItemType: "Movie", PlayCount: 2, DurationSeconds: 100},
		},
	}
	svc := NewService(WithPlaybackReader(pb), WithClock(func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=month&category=Movie&exclude_types=Trailer", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("degraded status=%d body=%s", w.Code, w.Body.String())
	}
	var resp TopMoviesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "success" || len(resp.Data) != 1 || resp.Data[0].ItemName != "Interstellar" {
		t.Fatalf("degraded response wrong: %+v", resp)
	}

	// Legacy days-based path keeps working and now also carries "data".
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?days=30&limit=5", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("legacy status=%d", w2.Code)
	}
	var resp2 TopMoviesResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if len(resp2.Items) != 1 || len(resp2.Data) != 1 || resp2.Data[0].ItemID != "i1" {
		t.Fatalf("legacy path regression: %+v", resp2)
	}
}

// TestHandleTopMoviesTodayWindowUsesServerLocalDay is the round-3 regression
// for the production timezone check: at 02:00 Asia/Shanghai the UTC clock
// still shows the previous day, so a UTC-pinned "today" window would rank the
// wrong calendar day. The window must follow the server-local calendar (the
// frame the playback source data is stored in).
func TestHandleTopMoviesTodayWindowUsesServerLocalDay(t *testing.T) {
	pb := &fakeFilteredPlayback{
		fakePlaybackReader: fakePlaybackReader{
			movies: []TopItemStat{
				{ItemID: "i1", ItemName: "Severance", ItemType: "Episode", PlayCount: 5, DurationSeconds: 100, UniqueUsers: 1},
			},
		},
	}
	loc := time.FixedZone("CST", 8*3600)
	svc := NewService(WithPlaybackReader(pb), WithClock(func() time.Time {
		// 2030-06-15 02:00 +08 == 2030-06-14 18:00 UTC (previous UTC day).
		return time.Date(2030, 6, 15, 2, 0, 0, 0, loc)
	}))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=today", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if pb.filteredCalls != 1 {
		t.Fatalf("expected filtered provider path, calls=%d", pb.filteredCalls)
	}
	f := pb.lastFilter
	wantStart := time.Date(2030, 6, 15, 0, 0, 0, 0, loc)
	wantEnd := time.Date(2030, 6, 16, 0, 0, 0, 0, loc)
	if !f.Start.Equal(wantStart) || !f.End.Equal(wantEnd) {
		t.Fatalf("today window must be the +8 calendar day: start=%s end=%s (want %s .. %s)",
			f.Start.UTC().Format(time.RFC3339), f.End.UTC().Format(time.RFC3339),
			wantStart.UTC().Format(time.RFC3339), wantEnd.UTC().Format(time.RFC3339))
	}
}
