package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type flakyDashboardEmby struct {
	fail atomic.Bool
}

func (f *flakyDashboardEmby) Ping(context.Context) error { return nil }
func (f *flakyDashboardEmby) GetLibraryCounts(context.Context) (LibraryCounts, error) {
	if f.fail.Load() {
		return LibraryCounts{}, errors.New("emby library unavailable")
	}
	return LibraryCounts{
		Movies: 10, Series: 2, Episodes: 20, TotalItems: 32,
		Libraries: []LibraryInfo{{ID: "lib-1", Name: "Movies", Type: "movies", ItemCount: 10}},
	}, nil
}
func (f *flakyDashboardEmby) GetUserCount(context.Context) (int, error) {
	if f.fail.Load() {
		return 0, errors.New("emby user count unavailable")
	}
	return 5, nil
}
func (f *flakyDashboardEmby) GetActiveSessions(context.Context) ([]ActiveSession, error) {
	if f.fail.Load() {
		return nil, errors.New("emby sessions unavailable")
	}
	return []ActiveSession{}, nil
}
func (f *flakyDashboardEmby) GetRecentlyAdded(context.Context, int) ([]RecentMediaItem, error) {
	if f.fail.Load() {
		return nil, errors.New("emby recent unavailable")
	}
	return []RecentMediaItem{}, nil
}
func (f *flakyDashboardEmby) GetUsers(context.Context) ([]EmbyUserBrief, error) {
	if f.fail.Load() {
		return nil, errors.New("emby users unavailable")
	}
	return []EmbyUserBrief{{ID: "u1", Name: "Alice"}}, nil
}

type flakyDashboardPlayback struct {
	fail atomic.Bool
}

func (f *flakyDashboardPlayback) GetPlaybackTotals(context.Context, time.Time) (PlaybackTotals, error) {
	if f.fail.Load() {
		return PlaybackTotals{}, errors.New("snapshot query failed")
	}
	return PlaybackTotals{PlayCount: 42, DurationSeconds: 3600, UniqueUsers: 3}, nil
}
func (f *flakyDashboardPlayback) GetPlaybackTrend(context.Context, int) ([]TrendPoint, error) {
	if f.fail.Load() {
		return nil, errors.New("snapshot trend failed")
	}
	return []TrendPoint{{Date: "2026-12-15", PlayCount: 42, DurationSeconds: 3600, UniqueUsers: 3}}, nil
}
func (f *flakyDashboardPlayback) GetTopMovies(context.Context, int, int) ([]TopItemStat, error) {
	return []TopItemStat{}, nil
}
func (f *flakyDashboardPlayback) GetTopUsers(context.Context, int, int) ([]TopUserStat, error) {
	if f.fail.Load() {
		return nil, errors.New("snapshot top users failed")
	}
	return []TopUserStat{{UserID: "u1", UserName: "Alice", PlayCount: 42, DurationSeconds: 3600}}, nil
}
func (f *flakyDashboardPlayback) GetClientStats(context.Context, int, int) ([]ClientStat, error) {
	return []ClientStat{}, nil
}
func (f *flakyDashboardPlayback) GetRecentHistory(context.Context, int, int, string, string) ([]PlaybackHistoryItem, int, error) {
	return []PlaybackHistoryItem{}, 0, nil
}

func TestDashboardInitDoesNotCacheDegradedSnapshotAndPreservesGoodPayload(t *testing.T) {
	var mu sync.Mutex
	cur := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		mu.Lock()
		cur = cur.Add(d)
		mu.Unlock()
	}

	emby := &flakyDashboardEmby{}
	emby.fail.Store(true)
	playback := &flakyDashboardPlayback{}
	playback.fail.Store(true)

	svc := NewService(
		WithEmbyProvider(emby),
		WithPlaybackReader(playback),
		WithCacheTTL(30*time.Second),
		WithClock(clock),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	callInit := func(query string) map[string]any {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dashboard/init"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("dashboard/init%s = %d: %s", query, rec.Code, rec.Body.String())
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("decode init response: %v", err)
		}
		return m
	}
	dashboardOf := func(m map[string]any) map[string]any {
		data := m["data"].(map[string]any)
		return data["dashboard"].(map[string]any)
	}

	// 1. Transient outage: response may be degraded, but must not be cached for 5 minutes.
	m := callInit("")
	if dashboardOf(m)["total_plays"].(float64) != 0 {
		t.Fatalf("expected degraded zero payload during outage: %v", dashboardOf(m))
	}
	// Within the 5s degraded window, the short cache is used; after it expires, recovery happens.
	advance(3 * time.Second)
	m = callInit("")
	if m["cached"] != true {
		t.Fatalf("expected short degraded cache hit within 5s: %v", m)
	}
	advance(3 * time.Second)
	emby.fail.Store(false)
	playback.fail.Store(false)
	m = callInit("")
	if m["cached"] == true {
		t.Fatalf("expected degraded snapshot to expire after 5s, got cached response: %v", m)
	}
	dash := dashboardOf(m)
	if dash["total_plays"].(float64) != 42 || dash["active_users"].(float64) != 3 {
		t.Fatalf("expected recovered dashboard counts, got %v", dash)
	}
	if len(m["data"].(map[string]any)["users"].([]any)) != 1 {
		t.Fatalf("expected recovered emby users: %v", m["data"])
	}

	// 2. Later transient outage with a good snapshot: force refresh must preserve good data,
	// never overwrite the cache with all-zero values.
	emby.fail.Store(true)
	playback.fail.Store(true)
	m = callInit("?refresh=true")
	dash = dashboardOf(m)
	if dash["total_plays"].(float64) != 42 || dash["active_users"].(float64) != 3 {
		t.Fatalf("expected preserved good dashboard payload during outage, got %v", dash)
	}
	if m["stale"] != true {
		t.Fatalf("expected preserved payload marked stale: %v", m)
	}
	if len(m["data"].(map[string]any)["users"].([]any)) != 1 {
		t.Fatalf("expected preserved users list: %v", m["data"])
	}
	// Non-force request shortly after still returns the preserved good payload.
	advance(2 * time.Second)
	m = callInit("")
	if dash := dashboardOf(m); dash["total_plays"].(float64) != 42 {
		t.Fatalf("expected preserved good payload after outage backoff, got %v", dash)
	}

	// 3. Recovery after outage rebuilds a fresh good snapshot.
	emby.fail.Store(false)
	playback.fail.Store(false)
	advance(6 * time.Second)
	m = callInit("")
	if m["cached"] == true || dashboardOf(m)["total_plays"].(float64) != 42 {
		t.Fatalf("expected fresh recovered snapshot, got cached=%v data=%v", m["cached"], dashboardOf(m))
	}
}
