package analytics

import (
	"context"
	"encoding/json"
	"errors"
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

type fakeAdultItemFilter struct {
	blocked map[string]bool
	err     error
	calls   int
}

func (f *fakeAdultItemFilter) FilterAdultItems(_ context.Context, items []TopItemStat) (map[string]bool, error) {
	f.calls++
	out := make(map[string]bool, len(items))
	for _, it := range items {
		if f.blocked[it.ItemID] {
			out[it.ItemID] = true
		}
	}
	if f.err != nil {
		return out, f.err
	}
	return out, nil
}

type fakeEmbyWithAdultFilter struct {
	fakeEmbyProvider
	blocked map[string]bool
}

func (f *fakeEmbyWithAdultFilter) FilterAdultItems(_ context.Context, _ []TopItemStat) (map[string]bool, error) {
	out := make(map[string]bool, len(f.blocked))
	for k, v := range f.blocked {
		out[k] = v
	}
	return out, nil
}

func TestHandleTopMoviesExcludeR18OrthogonalAndCacheIsolation(t *testing.T) {
	pb := &fakeFilteredPlayback{
		fakePlaybackReader: fakePlaybackReader{
			movies: []TopItemStat{
				{ItemID: "item-uuid-r18-movie", ItemName: "Synthetic Vault Movie", ItemType: "Movie", PlayCount: 50, DurationSeconds: 3600, UniqueUsers: 4},
				{ItemID: "item-uuid-code-movie", ItemName: "SSIS-123 Synthetic Sample", ItemType: "Movie", PlayCount: 40, DurationSeconds: 3200, UniqueUsers: 3},
				{ItemID: "item-uuid-clean-movie", ItemName: "Synthetic Clean Movie", ItemType: "Movie", PlayCount: 30, DurationSeconds: 5400, UniqueUsers: 5},
				{ItemID: "item-uuid-r18-ep", ItemName: "Synthetic Vault Show - S01E01", ItemType: "Episode", PlayCount: 45, DurationSeconds: 1800, UniqueUsers: 2},
				{ItemID: "item-uuid-clean-ep", ItemName: "Synthetic Clean Show - S01E01", ItemType: "Episode", PlayCount: 25, DurationSeconds: 2400, UniqueUsers: 6},
			},
		},
	}
	adultFilter := &fakeAdultItemFilter{
		blocked: map[string]bool{
			"item-uuid-r18-movie": true,
			"item-uuid-r18-ep":    true,
		},
	}
	fixedNow := func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }

	// Order A: query exclude_r18=0 first, then exclude_r18=1 (must never leak cached R18 items).
	svc := NewService(
		WithPlaybackReader(pb),
		WithAdultItemFilter(adultFilter),
		WithClock(fixedNow),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	doGet := func(url string) TopMoviesResponse {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", url, w.Code, w.Body.String())
		}
		var resp TopMoviesResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", url, err)
		}
		return resp
	}

	unfiltered := doGet("/api/stats/top_movies?period=week&exclude_r18=0")
	if len(unfiltered.Data) != 5 {
		t.Fatalf("expected 5 items when exclude_r18=0, got %d: %+v", len(unfiltered.Data), unfiltered.Data)
	}

	filteredAll := doGet("/api/stats/top_movies?period=week&exclude_r18=1")
	if filteredAll.Cached {
		t.Fatalf("exclude_r18=1 must not hit exclude_r18=0 cache")
	}
	if len(filteredAll.Data) != 2 || filteredAll.Data[0].ItemID != "item-uuid-clean-movie" || filteredAll.Data[1].ItemID != "item-uuid-clean-ep" {
		t.Fatalf("unexpected filtered global items: %+v", filteredAll.Data)
	}

	// Re-querying exclude_r18=0 must hit its own cache and still contain all 5 rows.
	unfilteredCached := doGet("/api/stats/top_movies?period=week")
	if !unfilteredCached.Cached || len(unfilteredCached.Data) != 5 {
		t.Fatalf("exclude_r18=0 cache corrupted: cached=%v len=%d", unfilteredCached.Cached, len(unfilteredCached.Data))
	}

	// Order B (fresh service): query exclude_r18=1 first, then exclude_r18=0.
	svcReverse := NewService(
		WithPlaybackReader(pb),
		WithAdultItemFilter(adultFilter),
		WithClock(fixedNow),
	)
	rReverse := chi.NewRouter()
	svcReverse.MountRoutes(rReverse)

	wFirst := httptest.NewRecorder()
	rReverse.ServeHTTP(wFirst, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=month&exclude_r18=true", nil))
	var respFirst TopMoviesResponse
	if err := json.Unmarshal(wFirst.Body.Bytes(), &respFirst); err != nil {
		t.Fatal(err)
	}
	if len(respFirst.Data) != 2 {
		t.Fatalf("expected 2 clean items on first exclude_r18=true call, got %d", len(respFirst.Data))
	}

	wSecond := httptest.NewRecorder()
	rReverse.ServeHTTP(wSecond, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=month&exclude_r18=0", nil))
	var respSecond TopMoviesResponse
	if err := json.Unmarshal(wSecond.Body.Bytes(), &respSecond); err != nil {
		t.Fatal(err)
	}
	if respSecond.Cached || len(respSecond.Data) != 5 {
		t.Fatalf("exclude_r18=0 after exclude_r18=true must not share cache: cached=%v len=%d", respSecond.Cached, len(respSecond.Data))
	}

	// Orthogonal combinations: Movie + exclude_r18=1, Episode + exclude_r18=true, previous_* + exclude_r18=1.
	onlyMovies := doGet("/api/stats/top_movies?period=week&category=Movie&exclude_r18=1")
	if len(onlyMovies.Data) != 1 || onlyMovies.Data[0].ItemID != "item-uuid-clean-movie" {
		t.Fatalf("Movie + exclude_r18=1 mismatch: %+v", onlyMovies.Data)
	}

	onlyEpisodes := doGet("/api/stats/top_movies?period=week&category=Episode&exclude_r18=%20TRUE%20")
	if len(onlyEpisodes.Data) != 1 || onlyEpisodes.Data[0].ItemID != "item-uuid-clean-ep" {
		t.Fatalf("Episode + exclude_r18=TRUE mismatch: %+v", onlyEpisodes.Data)
	}

	prevWeek := doGet("/api/stats/top_movies?period=previous_week&category=all&exclude_r18=yes")
	if prevWeek.Period != "previous_week" || !pb.lastFilter.ExcludeR18 {
		t.Fatalf("previous_week + exclude_r18=yes not parsed: period=%q filter=%+v", prevWeek.Period, pb.lastFilter)
	}
	if pb.lastFilter.Start.Format(time.RFC3339) != "2026-12-07T00:00:00Z" || len(prevWeek.Data) != 2 {
		t.Fatalf("previous_week window or items wrong: filter=%+v data=%+v", pb.lastFilter, prevWeek.Data)
	}
}

func TestHandleTopMoviesExcludeR18OverFetchFillsRequestedLimit(t *testing.T) {
	rows := make([]TopItemStat, 0, 80)
	blocked := make(map[string]bool, 65)
	// Top 65 items are R18 (mix of R18 library items with normal titles and AV code titles).
	for i := 0; i < 65; i++ {
		id := "r18-item-" + time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format("150405")
		name := "Synthetic Vault Entry"
		if i%2 == 1 {
			name = "ABP-456 Synthetic Code Entry"
		} else {
			blocked[id] = true
		}
		rows = append(rows, TopItemStat{
			ItemID:          id,
			ItemName:        name,
			ItemType:        "Movie",
			PlayCount:       500 - i,
			DurationSeconds: 3600,
			UniqueUsers:     2,
		})
	}
	// Next 15 items are clean movies.
	for i := 0; i < 15; i++ {
		id := "clean-item-" + time.Date(2026, 1, 1, 0, 1, i, 0, time.UTC).Format("150405")
		rows = append(rows, TopItemStat{
			ItemID:          id,
			ItemName:        "Synthetic Clean Film",
			ItemType:        "Movie",
			PlayCount:       100 - i,
			DurationSeconds: 5400,
			UniqueUsers:     3,
		})
	}

	pb := &fakeFilteredPlayback{
		fakePlaybackReader: fakePlaybackReader{movies: rows},
	}
	embyProv := &fakeEmbyWithAdultFilter{blocked: blocked}
	// Verify automatic AdultItemFilter detection from EmbyProvider (without explicit WithAdultItemFilter).
	svc := NewService(
		WithPlaybackReader(pb),
		WithEmbyProvider(embyProv),
		WithClock(func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=month&exclude_r18=1&limit=10", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if pb.lastFilter.Limit < 100 {
		t.Fatalf("expected over-fetch limit >= 100 for exclude_r18=1&limit=10, got %d", pb.lastFilter.Limit)
	}
	var resp TopMoviesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 10 || len(resp.Items) != 10 {
		t.Fatalf("expected full 10 non-R18 items after over-fetch, got data=%d items=%d", len(resp.Data), len(resp.Items))
	}
	for i, it := range resp.Data {
		if it.PlayCount != 100-i || it.ItemName != "Synthetic Clean Film" {
			t.Fatalf("unexpected row[%d]: %+v", i, it)
		}
	}
}

func TestHandleTopMoviesExcludeR18TitleFallbackAndEmptySliceSafety(t *testing.T) {
	// No AdultItemFilter wired (offline / deleted items): must fall back to IsAdultTitleOrCode
	// and return non-null JSON arrays [] when every candidate is filtered out.
	pb := &fakeFilteredPlayback{
		fakePlaybackReader: fakePlaybackReader{
			movies: []TopItemStat{
				{ItemID: "deleted-uuid-1", ItemName: "FC2-PPV-1234567 Deleted Sample", ItemType: "Movie", PlayCount: 20, DurationSeconds: 600},
				{ItemID: "deleted-uuid-2", ItemName: "SSIS-888 Deleted Sample", ItemType: "Movie", PlayCount: 10, DurationSeconds: 300},
			},
		},
	}
	svc := NewService(
		WithPlaybackReader(pb),
		WithClock(func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=all&exclude_r18=on", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	dataSlice, okData := raw["data"].([]any)
	itemsSlice, okItems := raw["items"].([]any)
	if !okData || !okItems || len(dataSlice) != 0 || len(itemsSlice) != 0 {
		t.Fatalf("expected non-null empty arrays for data & items, got data=%#v items=%#v", raw["data"], raw["items"])
	}

	// Runtime SetAdultItemFilter injection also works after NewService.
	pb.movies = append(pb.movies,
		TopItemStat{ItemID: "vault-hidden-1", ItemName: "Innocent Vault Title", ItemType: "Movie", PlayCount: 30, DurationSeconds: 900},
		TopItemStat{ItemID: "normal-keep-1", ItemName: "Synthetic Family Adventure", ItemType: "Movie", PlayCount: 5, DurationSeconds: 1200},
	)
	svc.SetAdultItemFilter(&fakeAdultItemFilter{blocked: map[string]bool{"vault-hidden-1": true}})
	svc.InvalidateCache()

	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?exclude_r18=1&limit=10", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w2.Code, w2.Body.String())
	}
	var resp TopMoviesResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 1 || resp.Data[0].ItemID != "normal-keep-1" {
		t.Fatalf("expected only normal-keep-1 after SetAdultItemFilter + title fallback, got %+v", resp.Data)
	}
}

func TestHandleTopMoviesExcludeR18PartialDegradedResultBlockedAndNotCached(t *testing.T) {
	pb := &fakeFilteredPlayback{
		fakePlaybackReader: fakePlaybackReader{
			movies: []TopItemStat{
				{ItemID: "item-flag-r18", ItemName: "Synthetic Flagged Item", ItemType: "Movie", PlayCount: 50, DurationSeconds: 3600},
				{ItemID: "item-code-r18", ItemName: "SSIS-555 Synthetic Code Title", ItemType: "Movie", PlayCount: 40, DurationSeconds: 3000},
				{ItemID: "item-parent-r18", ItemName: "Synthetic Vault Parent Item", ItemType: "Movie", PlayCount: 30, DurationSeconds: 2400},
				{ItemID: "item-clean", ItemName: "Synthetic Clean Feature", ItemType: "Movie", PlayCount: 20, DurationSeconds: 1800},
			},
		},
	}
	// Simulate partial degradation: item-flag-r18 was classified via /Items IsAdult=true,
	// while VirtualFolders lookup failed (so err != nil and item-parent-r18 is not yet in blocked).
	adultFilter := &fakeAdultItemFilter{
		blocked: map[string]bool{
			"item-flag-r18": true,
		},
		err: errors.New("virtual folders upstream degraded"),
	}
	svc := NewService(
		WithPlaybackReader(pb),
		WithAdultItemFilter(adultFilter),
		WithClock(func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1) Degraded call: must return 200 OK, still block partial blocked map (item-flag-r18)
	// AND title-code fallback (item-code-r18), and must NOT store the degraded result in TTL cache.
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=week&exclude_r18=1", nil))
	if w1.Code != http.StatusOK {
		t.Fatalf("degraded status=%d body=%s", w1.Code, w1.Body.String())
	}
	var resp1 TopMoviesResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if len(resp1.Data) != 2 || resp1.Data[0].ItemID != "item-parent-r18" || resp1.Data[1].ItemID != "item-clean" {
		t.Fatalf("expected partial blocked + title fallback applied during degradation, got %+v", resp1.Data)
	}
	if adultFilter.calls != 1 {
		t.Fatalf("expected 1 filter call, got %d", adultFilter.calls)
	}

	// 2) Upstream recovers: next normal request (no refresh=1) must bypass cache,
	// invoke FilterAdultItems again, and return only item-clean.
	adultFilter.err = nil
	adultFilter.blocked["item-parent-r18"] = true

	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=week&exclude_r18=1", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("recovered status=%d body=%s", w2.Code, w2.Body.String())
	}
	var resp2 TopMoviesResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Cached {
		t.Fatalf("degraded response must not be cached")
	}
	if adultFilter.calls != 2 {
		t.Fatalf("expected filter to run again after degraded response, calls=%d", adultFilter.calls)
	}
	if len(resp2.Data) != 1 || resp2.Data[0].ItemID != "item-clean" {
		t.Fatalf("expected only item-clean after recovery, got %+v", resp2.Data)
	}

	// 3) Subsequent normal request after clean response hits TTL cache.
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?period=week&exclude_r18=1", nil))
	if w3.Code != http.StatusOK {
		t.Fatalf("cached status=%d body=%s", w3.Code, w3.Body.String())
	}
	var resp3 TopMoviesResponse
	if err := json.Unmarshal(w3.Body.Bytes(), &resp3); err != nil {
		t.Fatal(err)
	}
	if !resp3.Cached || adultFilter.calls != 2 || len(resp3.Data) != 1 || resp3.Data[0].ItemID != "item-clean" {
		t.Fatalf("expected clean cache hit on 3rd request, cached=%v calls=%d data=%+v", resp3.Cached, adultFilter.calls, resp3.Data)
	}
}
