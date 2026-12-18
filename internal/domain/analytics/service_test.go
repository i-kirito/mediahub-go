package analytics

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type fakeEmbyProvider struct {
	delay       time.Duration
	pingErr     error
	libErr      error
	libCalls    atomic.Int32
	userCalls   atomic.Int32
	sessCalls   atomic.Int32
	recentCalls atomic.Int32
	counts      LibraryCounts
	userCount   int
	users       []EmbyUserBrief
	sessions    []ActiveSession
	recent      []RecentMediaItem
}

func (f *fakeEmbyProvider) GetLibraryCounts(ctx context.Context) (LibraryCounts, error) {
	f.libCalls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return LibraryCounts{}, ctx.Err()
		}
	}
	if f.libErr != nil {
		return LibraryCounts{}, f.libErr
	}
	return f.counts, nil
}

func (f *fakeEmbyProvider) GetUserCount(ctx context.Context) (int, error) {
	f.userCalls.Add(1)
	return f.userCount, nil
}

func (f *fakeEmbyProvider) GetUsers(ctx context.Context) ([]EmbyUserBrief, error) {
	return f.users, nil
}

func (f *fakeEmbyProvider) GetActiveSessions(ctx context.Context) ([]ActiveSession, error) {
	f.sessCalls.Add(1)
	return f.sessions, nil
}

func (f *fakeEmbyProvider) GetRecentlyAdded(ctx context.Context, limit int) ([]RecentMediaItem, error) {
	f.recentCalls.Add(1)
	if limit > 0 && len(f.recent) > limit {
		return f.recent[:limit], nil
	}
	return f.recent, nil
}

func (f *fakeEmbyProvider) Ping(ctx context.Context) error {
	return f.pingErr
}

type fakePlaybackReader struct {
	totals  PlaybackTotals
	trend   []TrendPoint
	movies  []TopItemStat
	users   []TopUserStat
	clients []ClientStat
	history []PlaybackHistoryItem
}

func (f *fakePlaybackReader) GetPlaybackTotals(_ context.Context, _ time.Time) (PlaybackTotals, error) {
	return f.totals, nil
}

func (f *fakePlaybackReader) GetPlaybackTrend(_ context.Context, _ int) ([]TrendPoint, error) {
	return f.trend, nil
}

func (f *fakePlaybackReader) GetTopMovies(_ context.Context, _, limit int) ([]TopItemStat, error) {
	if limit > 0 && len(f.movies) > limit {
		return f.movies[:limit], nil
	}
	return f.movies, nil
}

func (f *fakePlaybackReader) GetTopUsers(_ context.Context, _, limit int) ([]TopUserStat, error) {
	if limit > 0 && len(f.users) > limit {
		return f.users[:limit], nil
	}
	return f.users, nil
}

func (f *fakePlaybackReader) GetClientStats(_ context.Context, _, limit int) ([]ClientStat, error) {
	if limit > 0 && len(f.clients) > limit {
		return f.clients[:limit], nil
	}
	return f.clients, nil
}

func (f *fakePlaybackReader) GetRecentHistory(_ context.Context, limit, offset int, _, _ string) ([]PlaybackHistoryItem, int, error) {
	total := len(f.history)
	if offset >= total {
		return []PlaybackHistoryItem{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return f.history[offset:end], total, nil
}

func TestOverviewCacheHitTTLAndManualRefresh(t *testing.T) {
	var nowMu sync.Mutex
	cur := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		cur = cur.Add(d)
		nowMu.Unlock()
	}

	emby := &fakeEmbyProvider{
		counts: LibraryCounts{
			Movies:   120,
			Series:   45,
			Episodes: 980,
			Libraries: []LibraryInfo{
				{ID: "lib1", Name: "电影", Type: "movies", ItemCount: 120},
			},
		},
		userCount: 18,
		sessions: []ActiveSession{
			{SessionID: "s1", UserID: "u1", UserName: "alice", Client: "Infuse", DeviceName: "Apple TV"},
		},
		recent: []RecentMediaItem{
			{ID: "m1", Name: "Dune", Type: "Movie", Year: 2024, DateAdded: "2026-12-15T08:00:00Z"},
		},
	}
	pb := &fakePlaybackReader{
		totals: PlaybackTotals{PlayCount: 14, DurationSeconds: 7200, UniqueUsers: 5},
	}

	svc := NewService(
		WithEmbyProvider(emby),
		WithPlaybackReader(pb),
		WithCacheTTL(30*time.Second),
		WithClock(clock),
		WithVersion("2.0.0-test"),
	)

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. First request -> cache miss
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/api/stats/overview", nil))
	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w1.Code, w1.Body.String())
	}
	var resp1 OverviewResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if resp1.Cached {
		t.Fatal("expected first call to be cache miss")
	}
	if resp1.Library.Movies != 120 || resp1.Library.TotalItems != 1145 {
		t.Fatalf("unexpected library counts: %+v", resp1.Library)
	}
	if resp1.Operations.TotalUsers != 18 || resp1.Operations.ActiveSessionCount != 1 {
		t.Fatalf("unexpected operations: %+v", resp1.Operations)
	}
	if resp1.Operations.Today.DurationHours != 2 {
		t.Fatalf("expected 2h duration, got %v", resp1.Operations.Today.DurationHours)
	}
	if !resp1.System.EmbyHealthy || resp1.System.Status != "ok" {
		t.Fatalf("expected healthy system, got %+v", resp1.System)
	}
	if got := emby.libCalls.Load(); got != 1 {
		t.Fatalf("expected 1 emby call, got %d", got)
	}

	// 2. Second request via /api/dashboard/summary within TTL -> cache hit
	advance(10 * time.Second)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/dashboard/summary", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w2.Code)
	}
	var resp2 OverviewResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	if !resp2.Cached {
		t.Fatal("expected second call within TTL to be cache hit")
	}
	if got := emby.libCalls.Load(); got != 1 {
		t.Fatalf("expected emby still called once, got %d", got)
	}

	// 3. Force refresh=1 -> bypasses TTL cache
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/api/stats/overview?refresh=1", nil))
	if w3.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w3.Code)
	}
	var resp3 OverviewResponse
	if err := json.Unmarshal(w3.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("decode resp3: %v", err)
	}
	if resp3.Cached {
		t.Fatal("expected refresh=1 to bypass cache")
	}
	if got := emby.libCalls.Load(); got != 2 {
		t.Fatalf("expected 2 emby calls after refresh=1, got %d", got)
	}

	// 4. Advance past TTL -> cache miss again
	advance(31 * time.Second)
	w4 := httptest.NewRecorder()
	r.ServeHTTP(w4, httptest.NewRequest(http.MethodGet, "/api/stats/overview", nil))
	if w4.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w4.Code)
	}
	if got := emby.libCalls.Load(); got != 3 {
		t.Fatalf("expected 3 emby calls after TTL expiry, got %d", got)
	}
}

func TestSingleflightPreventsCacheStampede(t *testing.T) {
	emby := &fakeEmbyProvider{
		delay:  40 * time.Millisecond,
		counts: LibraryCounts{Movies: 50, Series: 10, Episodes: 200},
	}
	svc := NewService(
		WithEmbyProvider(emby),
		WithCacheTTL(30*time.Second),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	const concurrency = 32
	var wg sync.WaitGroup
	errCh := make(chan error, concurrency)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/stats/overview", nil))
			if w.Code != http.StatusOK {
				errCh <- errors.New("unexpected status code")
				return
			}
			var out OverviewResponse
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				errCh <- err
				return
			}
			if out.Library.Movies != 50 {
				errCh <- errors.New("unexpected movie count")
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent overview request failed: %v", err)
	}

	if calls := emby.libCalls.Load(); calls != 1 {
		t.Fatalf("expected singleflight to coalesce %d concurrent requests into 1 Emby call, got %d", concurrency, calls)
	}
}

func TestInsightsEndpointsAndSQLitePlaybackReader(t *testing.T) {
	ctx := context.Background()
	pbPath := filepath.Join(t.TempDir(), "playback.db")
	pbDB, err := sql.Open("sqlite", pbPath)
	if err != nil {
		t.Fatalf("open playback sqlite: %v", err)
	}
	defer pbDB.Close()

	_, err = pbDB.ExecContext(ctx, `
		CREATE TABLE PlaybackActivity (
			Id INTEGER PRIMARY KEY AUTOINCREMENT,
			DateCreated DATETIME NOT NULL,
			UserId TEXT,
			UserName TEXT,
			ItemId TEXT,
			ItemName TEXT,
			ItemType TEXT,
			Client TEXT,
			DeviceName TEXT,
			PlayDuration INTEGER,
			RemoteEndPoint TEXT
		);
		INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemName, ItemType, Client, DeviceName, PlayDuration, RemoteEndPoint) VALUES
			('2026-12-15 08:00:00', 'u1', 'Alice', 'm1', 'Interstellar', 'Movie', 'Infuse', 'Apple TV', 5400, '10.0.0.1'),
			('2026-12-15 09:00:00', 'u2', 'Bob',   'm1', 'Interstellar', 'Movie', 'Emby Web', 'Chrome', 3600, '10.0.0.2'),
			('2026-12-13 12:00:00', 'u1', 'Alice', 'm2', 'Inception',    'Movie', 'Infuse', 'iPad',   1800, '10.0.0.1');
	`)
	if err != nil {
		t.Fatalf("seed playback db: %v", err)
	}

	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reader := NewSQLitePlaybackReader(pbDB)
	reader.now = func() time.Time { return fixedNow }

	svc := NewService(
		WithPlaybackReader(reader),
		WithClock(func() time.Time { return fixedNow }),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	// Trend (7 days contiguous)
	wTrend := httptest.NewRecorder()
	r.ServeHTTP(wTrend, httptest.NewRequest(http.MethodGet, "/api/stats/trend?days=7", nil))
	if wTrend.Code != http.StatusOK {
		t.Fatalf("trend status=%d body=%s", wTrend.Code, wTrend.Body.String())
	}
	var trend TrendResponse
	if err := json.Unmarshal(wTrend.Body.Bytes(), &trend); err != nil {
		t.Fatal(err)
	}
	if len(trend.Points) != 7 {
		t.Fatalf("expected 7 contiguous trend points, got %d", len(trend.Points))
	}
	lastPt := trend.Points[6]
	if lastPt.Date != "2026-12-15" || lastPt.PlayCount != 2 || lastPt.DurationSeconds != 9000 {
		t.Fatalf("unexpected last trend point: %+v", lastPt)
	}

	// Top movies
	wMovies := httptest.NewRecorder()
	r.ServeHTTP(wMovies, httptest.NewRequest(http.MethodGet, "/api/stats/top_movies?days=30&limit=5", nil))
	var movies TopMoviesResponse
	if err := json.Unmarshal(wMovies.Body.Bytes(), &movies); err != nil {
		t.Fatal(err)
	}
	if len(movies.Items) != 2 || movies.Items[0].ItemName != "Interstellar" || movies.Items[0].PlayCount != 2 {
		t.Fatalf("unexpected top movies: %+v", movies.Items)
	}

	// Top users
	wUsers := httptest.NewRecorder()
	r.ServeHTTP(wUsers, httptest.NewRequest(http.MethodGet, "/api/stats/top_users?days=30&limit=5", nil))
	var users TopUsersResponse
	if err := json.Unmarshal(wUsers.Body.Bytes(), &users); err != nil {
		t.Fatal(err)
	}
	if len(users.Users) != 2 || users.Users[0].UserName != "Alice" || users.Users[0].DurationSeconds != 7200 {
		t.Fatalf("unexpected top users: %+v", users.Users)
	}

	// Clients with share percentages
	wClients := httptest.NewRecorder()
	r.ServeHTTP(wClients, httptest.NewRequest(http.MethodGet, "/api/stats/clients?days=30", nil))
	var clients ClientsResponse
	if err := json.Unmarshal(wClients.Body.Bytes(), &clients); err != nil {
		t.Fatal(err)
	}
	if len(clients.Clients) != 2 || clients.Clients[0].Client != "Infuse" || clients.Clients[0].SharePercent < 66 {
		t.Fatalf("unexpected clients: %+v", clients.Clients)
	}

	// Recent history with search filter
	wHist := httptest.NewRecorder()
	r.ServeHTTP(wHist, httptest.NewRequest(http.MethodGet, "/api/history/recent?limit=10&q=Interstellar", nil))
	var hist HistoryResponse
	if err := json.Unmarshal(wHist.Body.Bytes(), &hist); err != nil {
		t.Fatal(err)
	}
	if hist.Total != 2 || len(hist.Items) != 2 {
		t.Fatalf("unexpected history response: %+v", hist)
	}
}

func TestDashboardLayoutDefaultAndPersistence(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. Default layout is 4-column zero-gap 2x2 compact cards.
	wGet := httptest.NewRecorder()
	r.ServeHTTP(wGet, httptest.NewRequest(http.MethodGet, "/api/dashboard/layout?user_id=admin", nil))
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET layout status=%d body=%s", wGet.Code, wGet.Body.String())
	}
	var getResp struct {
		Status string          `json:"status"`
		Layout DashboardLayout `json:"layout"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	if getResp.Layout.Columns != 4 || !getResp.Layout.Compact || !getResp.Layout.ZeroGap {
		t.Fatalf("expected 4-col compact zero-gap default layout, got %+v", getResp.Layout)
	}
	if len(getResp.Layout.Cards) != 4 {
		t.Fatalf("expected 4 default cards, got %d", len(getResp.Layout.Cards))
	}
	for _, c := range getResp.Layout.Cards {
		if c.W != 2 || c.H != 2 {
			t.Fatalf("expected default card %q to be 2x2, got %dx%d", c.ID, c.W, c.H)
		}
	}

	// 2. Save custom layout and reload from SQLite
	custom := DashboardLayout{
		Columns: 4,
		Compact: true,
		ZeroGap: true,
		Cards: []LayoutCard{
			{ID: "library_overview", Title: "库概览", X: 0, Y: 0, W: 2, H: 2, Visible: true},
			{ID: "top_movies", Title: "热门影片", X: 2, Y: 0, W: 2, H: 2, Visible: true},
		},
	}
	body, _ := json.Marshal(custom)
	wPost := httptest.NewRecorder()
	r.ServeHTTP(wPost, httptest.NewRequest(http.MethodPost, "/api/dashboard/layout?user_id=admin", bytes.NewReader(body)))
	if wPost.Code != http.StatusOK {
		t.Fatalf("POST layout status=%d body=%s", wPost.Code, wPost.Body.String())
	}

	wGet2 := httptest.NewRecorder()
	r.ServeHTTP(wGet2, httptest.NewRequest(http.MethodGet, "/api/dashboard/layout?user_id=admin", nil))
	var getResp2 struct {
		Status string          `json:"status"`
		Layout DashboardLayout `json:"layout"`
	}
	if err := json.Unmarshal(wGet2.Body.Bytes(), &getResp2); err != nil {
		t.Fatal(err)
	}
	if len(getResp2.Layout.Cards) != 2 || getResp2.Layout.Cards[1].ID != "top_movies" {
		t.Fatalf("expected persisted layout, got %+v", getResp2.Layout)
	}

	// 3. Invalid layout rejected with 400
	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, httptest.NewRequest(http.MethodPost, "/api/dashboard/layout", bytes.NewBufferString(`{"columns":4,"cards":[{"id":"a","w":6,"h":2}]}`)))
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for width > columns, got %d", wBad.Code)
	}
}

func TestEmptyAndDegradedBoundaries(t *testing.T) {
	// Completely empty Service (nil providers, empty DB)
	emptySvc := NewService()
	r := chi.NewRouter()
	emptySvc.MountRoutes(r)

	for _, path := range []string{
		"/api/stats/overview",
		"/api/stats/trend",
		"/api/stats/top_movies",
		"/api/stats/top_users",
		"/api/stats/clients",
		"/api/history/recent",
		"/api/dashboard/layout",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("empty service %s returned %d: %s", path, w.Code, w.Body.String())
		}
		if bytes.Contains(w.Body.Bytes(), []byte(":null")) {
			t.Fatalf("expected non-null arrays in %s response, got: %s", path, w.Body.String())
		}
	}

	// Degraded Emby provider reports warnings without failing HTTP 200
	degraded := NewService(WithEmbyProvider(&fakeEmbyProvider{
		pingErr: errors.New("connection refused"),
		libErr:  errors.New("timeout"),
	}))
	resp, err := degraded.GetOverview(context.Background(), true)
	if err != nil {
		t.Fatalf("expected degraded overview without error, got %v", err)
	}
	if resp.System.Status != "degraded" || resp.System.EmbyHealthy || len(resp.System.Warnings) < 2 {
		t.Fatalf("expected degraded health with warnings, got %+v", resp.System)
	}

	// Empty SQLite database without PlaybackActivity table degrades safely
	emptyDB, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer emptyDB.Close()
	pbReader := NewSQLitePlaybackReader(emptyDB)
	items, total, err := pbReader.GetRecentHistory(context.Background(), 10, 0, "", "")
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("expected empty history without error, got items=%v total=%d err=%v", items, total, err)
	}
}

func TestGetTopUsersResolvesEmbyDisplayNames(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(&fakeEmbyProvider{
			users: []EmbyUserBrief{{ID: "u1", Name: "ikirito"}},
		}),
		WithPlaybackReader(&fakePlaybackReader{
			users: []TopUserStat{{
				UserID:          "u1",
				UserName:        "u1",
				PlayCount:       3,
				DurationSeconds: 3600,
			}},
		}),
	)

	resp, err := svc.GetTopUsers(context.Background(), 30, 10, true)
	if err != nil {
		t.Fatalf("GetTopUsers: %v", err)
	}
	if len(resp.Data) != 1 || resp.Data[0].UserName != "ikirito" {
		t.Fatalf("expected Emby display name in legacy data, got %+v", resp.Data)
	}
	if len(resp.Users) != 1 || resp.Users[0].UserName != "ikirito" {
		t.Fatalf("expected Emby display name in users, got %+v", resp.Users)
	}
}
