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

// newUserResolvingEmby returns a fakeEmbyProvider that also exposes an Emby
// user directory (EmbyUsersProvider) so analytics can resolve raw playback user IDs.
func newUserResolvingEmby(users ...EmbyUserBrief) *fakeEmbyProvider {
	return &fakeEmbyProvider{users: users}
}

// TestRecentActivityResolvesRawUserIDs covers the dashboard 「全站最近播放」 widget:
// /api/stats/recent must render the Emby display name, not the raw 32-hex user ID
// that PlaybackActivity falls back to when its UserName column is empty.
func TestRecentActivityResolvesRawUserIDs(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	// Production condition: PlaybackActivity.UserName is blank for every row.
	if _, err := pdb.Exec(`UPDATE PlaybackActivity SET UserName = ''`); err != nil {
		t.Fatalf("blank usernames: %v", err)
	}
	pr := NewSQLitePlaybackReader(pdb)
	pr.now = func() time.Time { return fixedNow }
	emby := newUserResolvingEmby(
		EmbyUserBrief{ID: "u1", Name: "ikirito"},
		EmbyUserBrief{ID: "u2", Name: "MaMba"},
	)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(emby),
		WithPlaybackReader(pr),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string                     `json:"status"`
		Data   []LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Status != "success" || len(payload.Data) == 0 {
		t.Fatalf("unexpected payload: %s", rec.Body.String())
	}
	for _, it := range payload.Data {
		if it.UserName == "" || it.UserName == it.UserID {
			t.Errorf("recent activity still shows raw user id: %+v", it)
		}
		if it.User != it.UserName {
			t.Errorf("legacy User field mismatch: %+v", it)
		}
	}
	if payload.Data[0].UserName != "MaMba" {
		t.Errorf("newest row user = %q, want MaMba", payload.Data[0].UserName)
	}
}

// TestRecentActivityFallsBackToNeutralLabel ensures an unresolvable user ID is
// never echoed back as the display name.
func TestRecentActivityFallsBackToNeutralLabel(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	if _, err := pdb.Exec(`UPDATE PlaybackActivity SET UserName = ''`); err != nil {
		t.Fatalf("blank usernames: %v", err)
	}
	pr := NewSQLitePlaybackReader(pdb)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(&fakeEmbyProvider{}),
		WithPlaybackReader(pr),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all", nil))
	var payload struct {
		Data []LegacyRecentActivityItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) == 0 {
		t.Fatalf("expected recent items")
	}
	for _, it := range payload.Data {
		if it.UserName == it.UserID || it.UserName == "" {
			t.Errorf("unresolved user id leaked as label: %+v", it)
		}
		if it.UserName != "未知用户" {
			t.Errorf("expected neutral fallback label, got %q", it.UserName)
		}
	}
}

// TestHistoryRecentResolvesRawUserIDs covers /api/history/recent (and list),
// which the history page renders directly from item.UserName.
func TestHistoryRecentResolvesRawUserIDs(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	if _, err := pdb.Exec(`UPDATE PlaybackActivity SET UserName = ''`); err != nil {
		t.Fatalf("blank usernames: %v", err)
	}
	pr := NewSQLitePlaybackReader(pdb)
	emby := newUserResolvingEmby(
		EmbyUserBrief{ID: "u1", Name: "ikirito"},
		EmbyUserBrief{ID: "u2", Name: "MaMba"},
	)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(emby),
		WithPlaybackReader(pr),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/history/recent?limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Items) == 0 {
		t.Fatalf("expected history items")
	}
	for _, it := range resp.Items {
		if it.UserName == "" || it.UserName == it.UserID {
			t.Errorf("history still shows raw user id: %+v", it)
		}
	}
}

// TestUserDetailsLogsResolveRawUserIDs covers /api/stats/user_details logs.
func TestUserDetailsLogsResolveRawUserIDs(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	if _, err := pdb.Exec(`UPDATE PlaybackActivity SET UserName = '' WHERE UserId = 'u1'`); err != nil {
		t.Fatalf("blank usernames: %v", err)
	}
	pr := NewSQLitePlaybackReader(pdb)
	emby := newUserResolvingEmby(EmbyUserBrief{ID: "u1", Name: "ikirito"})
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(emby),
		WithPlaybackReader(pr),
	)
	r := chi.NewRouter()
	svc.MountPortalUserStatsRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data UserDetailsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data.Logs) == 0 {
		t.Fatalf("expected logs")
	}
	for _, log := range payload.Data.Logs {
		if log.UserName == "" || log.UserName == log.UserID {
			t.Errorf("user_details log shows raw user id: %+v", log)
		}
	}
}

// TestItemDetailResolvesRawUserIDs covers /api/stats/item_detail TopUsers/RecentPlays.
func TestItemDetailResolvesRawUserIDs(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	if _, err := pdb.Exec(`UPDATE PlaybackActivity SET UserName = ''`); err != nil {
		t.Fatalf("blank usernames: %v", err)
	}
	pr := NewSQLitePlaybackReader(pdb)
	emby := newUserResolvingEmby(
		EmbyUserBrief{ID: "u1", Name: "ikirito"},
		EmbyUserBrief{ID: "u2", Name: "MaMba"},
	)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(emby),
		WithPlaybackReader(pr),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/item_detail?item_id=m1&item_name=Dune%3A%20Part%20Two", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data ItemDetailData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data.TopUsers) == 0 || len(payload.Data.RecentPlays) == 0 {
		t.Fatalf("expected item detail users, got %+v", payload.Data)
	}
	for _, u := range payload.Data.TopUsers {
		if u.UserName == "" || u.UserName == u.UserID {
			t.Errorf("item_detail TopUsers shows raw user id: %+v", u)
		}
	}
	for _, p := range payload.Data.RecentPlays {
		if p.UserName == "" || p.UserName == "u1" || p.UserName == "u2" {
			t.Errorf("item_detail RecentPlays shows raw user id: %+v", p)
		}
	}
}

// TestLiveSessionsResolveRawUserIDs covers /api/stats/live when Emby omits UserName.
func TestLiveSessionsResolveRawUserIDs(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	emby := &fakeEmbyProvider{
		users: []EmbyUserBrief{{ID: "u1", Name: "ikirito"}},
		sessions: []ActiveSession{
			{SessionID: "s1", UserID: "u1", UserName: "", Client: "Infuse", DeviceName: "Apple TV", ItemID: "m1", ItemName: "Dune", ItemType: "Movie"},
		},
	}
	svc := NewService(WithClock(func() time.Time { return fixedNow }), WithEmbyProvider(emby))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/live", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []LegacyLiveSession `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("expected 1 live session, got %+v", payload.Data)
	}
	if payload.Data[0].UserName != "ikirito" {
		t.Errorf("live session user = %q, want ikirito", payload.Data[0].UserName)
	}
}

// TestDisplayUserNameHelper exercises the pure label selection rules.
func TestDisplayUserNameHelper(t *testing.T) {
	dir := map[string]string{"u1": "ikirito"}
	cases := []struct {
		name, uid, current, fallback, want string
	}{
		{"real name kept", "u1", "Alice", "未知用户", "Alice"},
		{"raw id resolved", "u1", "u1", "未知用户", "ikirito"},
		{"empty resolved", "u1", "", "未知用户", "ikirito"},
		{"unresolved neutral", "u2", "u2", "未知用户", "未知用户"},
		{"unresolved no fallback keeps label", "u2", "u2", "", "u2"},
		{"empty everything", "", "", "未知用户", "未知用户"},
	}
	for _, tc := range cases {
		if got := displayUserName(tc.uid, tc.current, dir, tc.fallback); got != tc.want {
			t.Errorf("%s: displayUserName(%q,%q)=%q want %q", tc.name, tc.uid, tc.current, got, tc.want)
		}
	}
}

// TestEmbyUserDirectoryCached ensures the directory lookup is cached and
// degrades to an empty map when Emby is unavailable.
func TestEmbyUserDirectoryCached(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	emby := &fakeEmbyProvider{users: []EmbyUserBrief{{ID: "u1", Name: "ikirito"}}}
	svc := NewService(WithClock(func() time.Time { return fixedNow }), WithEmbyProvider(emby))
	ctx := context.Background()
	if got := svc.embyUserDirectory(ctx); got["u1"] != "ikirito" {
		t.Fatalf("directory = %+v", got)
	}
	if got := svc.embyUserDirectory(ctx); got["u1"] != "ikirito" {
		t.Fatalf("directory second call = %+v", got)
	}

	noEmby := NewService(WithClock(func() time.Time { return fixedNow }))
	if got := noEmby.embyUserDirectory(ctx); len(got) != 0 {
		t.Fatalf("expected empty directory without Emby, got %+v", got)
	}
}
