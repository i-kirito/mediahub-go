package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
)

// newLegacySearchServer builds a fake FBZ that answers /Items title searches
// from a fixed catalog and counts search requests.
func newLegacySearchServer(t *testing.T, catalog map[string][]emby.MediaItem) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Items" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		term := strings.TrimSpace(r.URL.Query().Get("SearchTerm"))
		items := catalog[strings.ToLower(term)]
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            items,
			"TotalRecordCount": len(items),
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func newLegacyTestClient(t *testing.T, srv *httptest.Server) *emby.HTTPClient {
	t.Helper()
	client, err := emby.NewClientWithOptions(emby.Options{
		BaseURL:    srv.URL,
		APIKey:     "test-key",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}
	return client
}

func TestResolveLegacyItemsMapsEpisodesToSeries(t *testing.T) {
	seriesUUID := "03b9d094-07f6-4545-b680-8d217bff2e08"
	catalog := map[string][]emby.MediaItem{
		"黑袍纠察队": {{ID: seriesUUID, Name: "黑袍纠察队", Type: "Series"}},
		"老江湖":   {{ID: "movie-1", Name: "老江湖", Type: "Movie"}},
	}
	srv, calls := newLegacySearchServer(t, catalog)
	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))

	rows := []analytics.LegacyItemRow{
		{ItemID: "2188663", ItemName: "黑袍纠察队 - s05e07 - 第 7 集", ItemType: "Episode"},
		{ItemID: "1884409", ItemName: "老江湖", ItemType: "Movie"},
		{ItemID: "9999999", ItemName: "不存在的片子", ItemType: "Movie"},
	}
	got, err := adapter.ResolveLegacyItems(context.Background(), rows)
	if err != nil {
		t.Fatalf("ResolveLegacyItems: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("resolutions = %d, want 3", len(got))
	}

	ep := got["2188663"]
	if !ep.Mapped || ep.ItemID != seriesUUID {
		t.Fatalf("episode resolution = %+v", ep)
	}
	if ep.ItemType != "Series" || ep.SeriesID != seriesUUID || ep.SeriesName != "黑袍纠察队" {
		t.Fatalf("episode series identity = %+v", ep)
	}

	movie := got["1884409"]
	if !movie.Mapped || movie.ItemID != "movie-1" || movie.ItemType != "Movie" {
		t.Fatalf("movie resolution = %+v", movie)
	}
	if movie.SeriesID != "" {
		t.Fatalf("movie must not carry a series ID: %+v", movie)
	}

	missing := got["9999999"]
	if missing.Mapped || missing.ItemID != "" {
		t.Fatalf("unmappable row must degrade: %+v", missing)
	}
	if missing.LegacyID != "9999999" {
		t.Fatalf("resolution must keep the legacy ID: %+v", missing)
	}

	// Caching: a second identical call must not re-search FBZ.
	before := calls.Load()
	if _, err := adapter.ResolveLegacyItems(context.Background(), rows); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if calls.Load() != before {
		t.Fatalf("resolver cache missed: search calls %d -> %d", before, calls.Load())
	}
}

func TestResolveLegacyItemsTitleFallbackLadder(t *testing.T) {
	// The full legacy name does not match; the "before underscore" prefix does.
	catalog := map[string][]emby.MediaItem{
		"jinricp 2024-02-19 01": {{ID: "jin-1", Name: "Jinricp20240219 01", Type: "Movie"}},
	}
	srv, _ := newLegacySearchServer(t, catalog)
	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))

	rows := []analytics.LegacyItemRow{
		{ItemID: "777", ItemName: "Jinricp 2024-02-19 01_第一季剪辑1080P60帧", ItemType: "Movie"},
	}
	got, err := adapter.ResolveLegacyItems(context.Background(), rows)
	if err != nil {
		t.Fatalf("ResolveLegacyItems: %v", err)
	}
	res := got["777"]
	if !res.Mapped || res.ItemID != "jin-1" {
		t.Fatalf("fallback ladder resolution = %+v", res)
	}
}

func TestResolveLegacyItemsPrefersExactMatch(t *testing.T) {
	catalog := map[string][]emby.MediaItem{
		"九门": {
			{ID: "old9", Name: "老九门", Type: "Series"}, // first result, not exact
			{ID: "nine", Name: "九门", Type: "Series"},  // exact match, second
		},
	}
	srv, _ := newLegacySearchServer(t, catalog)
	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))

	rows := []analytics.LegacyItemRow{{ItemID: "1", ItemName: "九门 - s01e01 - x", ItemType: "Episode"}}
	got, err := adapter.ResolveLegacyItems(context.Background(), rows)
	if err != nil {
		t.Fatalf("ResolveLegacyItems: %v", err)
	}
	if got["1"].ItemID != "nine" {
		t.Fatalf("exact match must win, got %+v", got["1"])
	}
}

func TestLegacyTitleParsing(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"黑袍纠察队 - s05e07 - 第 7 集", "黑袍纠察队"},
		{"黑袍纠察队 - S5, Ep6 - 第 6 集", "黑袍纠察队"},
		{"大主宰 - s01e36 - 山巅之战", "大主宰"},
		{"有兽焉 - s01e35 - 有兽焉 - S01E35 - 1080p", "有兽焉"},
		{"老江湖", "老江湖"},
		{"0001-EnaNishino", "0001-EnaNishino"},
		{"Jinricp 2024-02-19 01_第一季剪辑1080P60帧", "Jinricp 2024-02-19 01_第一季剪辑1080P60帧"},
		{"  ", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := legacyTitleFromItemName(tc.raw); got != tc.want {
			t.Fatalf("legacyTitleFromItemName(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestLegacyTitleAlternatives(t *testing.T) {
	got := legacyTitleAlternatives("Jinricp 2024-02-19 01_第一季剪辑1080P60帧")
	if len(got) == 0 || got[0] != "Jinricp 2024-02-19 01" {
		t.Fatalf("alternatives = %+v", got)
	}
	// A clean title yields no alternatives (nothing to truncate).
	if alt := legacyTitleAlternatives("老江湖"); len(alt) != 0 {
		t.Fatalf("clean title alternatives = %+v", alt)
	}
	// No duplicates and no self-reference.
	alt := legacyTitleAlternatives("A - B_C D E F")
	seen := map[string]bool{}
	for _, v := range alt {
		if v == "A - B_C D E F" || seen[v] {
			t.Fatalf("bad alternative %q in %+v", v, alt)
		}
		seen[v] = true
	}
}

func TestPickBestLegacyMatch(t *testing.T) {
	items := []emby.MediaItem{
		{ID: "1", Name: "  黑袍纠察队：劣迹 "},
		{ID: "2", Name: "黑袍纠察队"},
	}
	if hit := pickBestLegacyMatch(items, "黑袍纠察队"); hit == nil || hit.ID != "2" {
		t.Fatalf("exact match = %+v", hit)
	}
	// Unrelated fuzzy results must be rejected, not blindly accepted.
	if hit := pickBestLegacyMatch(items, "完全不相关的标题"); hit != nil {
		t.Fatalf("unrelated fuzzy result must be rejected, got %+v", hit)
	}
	// Containment in either direction is accepted (closest length wins).
	only := []emby.MediaItem{{ID: "x", Name: "黑袍纠察队：劣迹"}}
	if hit := pickBestLegacyMatch(only, "黑袍纠察队"); hit == nil || hit.ID != "x" {
		t.Fatalf("containment match = %+v", hit)
	}
	rev := []emby.MediaItem{{ID: "y", Name: "Jinricp20240219 01"}}
	if hit := pickBestLegacyMatch(rev, "Jinricp 2024-02-19 01"); hit == nil || hit.ID != "y" {
		t.Fatalf("separator-insensitive match = %+v", hit)
	}
	if hit := pickBestLegacyMatch(nil, "x"); hit != nil {
		t.Fatalf("empty catalog = %+v", hit)
	}
	if hit := pickBestLegacyMatch(items, "   "); hit != nil {
		t.Fatalf("empty title = %+v", hit)
	}
}

func TestEmbyAnalyticsAdapterGetUsersMergesLegacyDirectory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users" {
			_ = json.NewEncoder(w).Encode([]emby.User{
				{ID: "d0b7859e-f964-4022-8a35-04934a98c91c", Name: "ikirito"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{})
	}))
	defer srv.Close()

	dir := t.TempDir()
	usersDB := dir + "/users.db"
	writeLegacyUsersDB(t, usersDB,
		struct{ id, name string }{id: "d7cd3674abea439aaf2e5f9870e47dbd", name: "ikirito-legacy"},
		struct{ id, name string }{id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", name: "olduser"},
	)
	adapter := NewEmbyAnalyticsAdapter(newLegacyTestClient(t, srv))
	adapter.SetLegacyUserDirectory(NewLegacyEmbyUserDirectory(usersDB))

	users, err := adapter.GetUsers(context.Background())
	if err != nil {
		t.Fatalf("GetUsers: %v", err)
	}
	byID := map[string]string{}
	for _, u := range users {
		byID[u.ID] = u.Name
	}
	if byID["d0b7859e-f964-4022-8a35-04934a98c91c"] != "ikirito" {
		t.Fatalf("FBZ user missing: %+v", byID)
	}
	if byID["d7cd3674abea439aaf2e5f9870e47dbd"] != "ikirito-legacy" {
		t.Fatalf("legacy user missing: %+v", byID)
	}
	if byID["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"] != "olduser" {
		t.Fatalf("legacy user 2 missing: %+v", byID)
	}
	if len(users) != 3 {
		t.Fatalf("users = %+v", users)
	}
}
