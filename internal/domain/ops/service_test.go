package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/migrations"
)

var sqliteTSPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)

type fakeEmbyUsers struct {
	users []EmbyUserSummary
	err   error
}

func (f *fakeEmbyUsers) ListUsers(_ context.Context) ([]EmbyUserSummary, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.users, nil
}

func (f *fakeEmbyUsers) GetUser(_ context.Context, userID string) (*EmbyUserSummary, error) {
	if f.err != nil {
		return nil, f.err
	}
	for i := range f.users {
		if f.users[i].ID == userID {
			cp := f.users[i]
			return &cp, nil
		}
	}
	return nil, nil
}

type fakeCalendarProvider struct {
	calls   atomic.Int32
	delay   time.Duration
	entries []CalendarEntry
	err     error
}

func (f *fakeCalendarProvider) GetWeeklyCalendar(ctx context.Context, _, _ string) ([]CalendarEntry, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.entries, nil
}

type fakeSearchProvider struct {
	items []SearchResultItem
	err   error
}

func (f *fakeSearchProvider) SearchMedia(_ context.Context, _ SearchQuery) ([]SearchResultItem, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.items, nil
}

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func TestEnsureSchemaIdempotentAndTimestamps(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 6, 0, 0, 987654321, time.UTC)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("first EnsureSchema: %v", err)
	}
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}

	_, err := svc.SetUserExempt(context.Background(), "u-alice", true, "vip", "admin-1")
	if err != nil {
		t.Fatalf("SetUserExempt: %v", err)
	}
	var updatedAt, exemptAt string
	if err := mgr.MediaHub.Reader.QueryRow(
		`SELECT updated_at, exempt_at FROM cloud115_user_bindings WHERE user_id = ?`, "u-alice",
	).Scan(&updatedAt, &exemptAt); err != nil {
		t.Fatalf("query cloud115_user_bindings: %v", err)
	}
	if !sqliteTSPattern.MatchString(updatedAt) || !sqliteTSPattern.MatchString(exemptAt) {
		t.Fatalf("expected fixed-width UTC timestamps, got updatedAt=%q exemptAt=%q", updatedAt, exemptAt)
	}
}

func TestMountAdminAndUserRouteIsolation(t *testing.T) {
	svc := NewService()

	portalRouter := chi.NewRouter()
	svc.MountUserRoutes(portalRouter)

	// Portal router MUST serve user routes and weekly calendar, and MUST 404 admin routes.
	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/api/user/115-binding/status", http.StatusUnauthorized}, // requires Principal
		{http.MethodGet, "/api/user/115-binding/login-reminder", http.StatusUnauthorized},
		{http.MethodGet, "/api/calendar/weekly", http.StatusOK},
		{http.MethodGet, "/api/manage/115-binding/status", http.StatusNotFound},
		{http.MethodGet, "/api/manage/115-binding/users", http.StatusNotFound},
		{http.MethodPost, "/api/manage/115-binding/config", http.StatusNotFound},
		{http.MethodGet, "/api/115-playback-guard", http.StatusNotFound},
		{http.MethodGet, "/api/tasks", http.StatusNotFound},
		{http.MethodGet, "/api/search", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		portalRouter.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Fatalf("portal %s %s: got %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}

	adminRouter := chi.NewRouter()
	svc.MountAdminRoutes(adminRouter)

	// Admin router must NOT expose /api/user/115-binding/*
	for _, p := range []string{"/api/user/115-binding/status", "/api/user/115-binding/login-reminder"} {
		rec := httptest.NewRecorder()
		adminRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("admin router %s: got %d, want 404", p, rec.Code)
		}
	}
}

func Test115BindingGateAndPrincipalStrictBinding(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)

	emby := &fakeEmbyUsers{
		users: []EmbyUserSummary{
			{ID: "u-admin", Name: "admin", IsAdmin: true},
			{ID: "u-bob", Name: "bob", IsAdmin: false},
			{ID: "u-carol", Name: "carol", IsAdmin: false},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyUsers(emby),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Mark u-carol as bound (no secrets stored).
	if _, err := svc.UpsertUser115Binding(context.Background(), User115Binding{
		UserID:   "u-carol",
		Username: "carol",
		Bound:    true,
		UID115:   "115-9988",
		CID:      "cid-01",
	}); err != nil {
		t.Fatalf("UpsertUser115Binding: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRoutes(r)

	adminCtx := auth.WithPrincipal(context.Background(), &auth.Principal{UserID: "u-admin", Username: "admin", Role: "admin"})
	bobCtx := auth.WithPrincipal(context.Background(), &auth.Principal{UserID: "u-bob", Username: "bob", Role: "user"})
	carolCtx := auth.WithPrincipal(context.Background(), &auth.Principal{UserID: "u-carol", Username: "carol", Role: "user"})

	// 1. Enable gate via POST /api/manage/115-binding/config (admin required when Principal present)
	nonAdminReq := httptest.NewRequest(http.MethodPost, "/api/manage/115-binding/config", bytes.NewBufferString(`{"enabled":true}`)).WithContext(bobCtx)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, nonAdminReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin config update got %d, want 403", rec.Code)
	}

	cfgReq := httptest.NewRequest(http.MethodPost, "/api/manage/115-binding/config", bytes.NewBufferString(`{"enabled":true,"enforcement_mode":"block","exempt_admins":true,"login_reminder_enabled":true}`)).WithContext(adminCtx)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, cfgReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin config update got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Check /api/115-playback-guard for admin (exempt), bob (blocked), carol (allowed)
	for _, tc := range []struct {
		userID  string
		allowed bool
		blocked bool
	}{
		{"u-admin", true, false},
		{"u-bob", false, true},
		{"u-carol", true, false},
	} {
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/115-playback-guard?user_id="+tc.userID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("guard %s code = %d", tc.userID, rec.Code)
		}
		var guard PlaybackGuardResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &guard); err != nil {
			t.Fatalf("decode guard: %v", err)
		}
		if guard.Allowed != tc.allowed || guard.Blocked != tc.blocked {
			t.Fatalf("guard(%s) = %+v, want allowed=%v blocked=%v", tc.userID, guard, tc.allowed, tc.blocked)
		}
	}

	// 3. /api/user/115-binding/status & login-reminder MUST strictly bind to Principal.UserID (ignore ?user_id=u-carol)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/user/115-binding/status?user_id=u-carol", nil).WithContext(bobCtx))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob user status code = %d", rec.Code)
	}
	var bobStatus User115StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bobStatus); err != nil {
		t.Fatalf("decode bob status: %v", err)
	}
	if bobStatus.UserID != "u-bob" || bobStatus.Bound || !bobStatus.Blocked {
		t.Fatalf("expected strict Principal.UserID=u-bob unbound/blocked, got %+v", bobStatus)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/user/115-binding/login-reminder?user_id=u-carol", nil).WithContext(bobCtx))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob login-reminder code = %d", rec.Code)
	}
	var bobRem User115LoginReminderResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &bobRem)
	if !bobRem.ShowReminder || bobRem.UserID != "u-bob" {
		t.Fatalf("expected ShowReminder=true for u-bob, got %+v", bobRem)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/user/115-binding/login-reminder", nil).WithContext(carolCtx))
	var carolRem User115LoginReminderResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &carolRem)
	if carolRem.ShowReminder {
		t.Fatalf("expected ShowReminder=false for bound u-carol, got %+v", carolRem)
	}

	// 4. Exempt u-bob via POST /api/manage/115-binding/users/u-bob/exempt
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/manage/115-binding/users/u-bob/exempt", bytes.NewBufferString(`{"exempt":true,"reason":"vip_whitelist"}`)).WithContext(adminCtx))
	if rec.Code != http.StatusOK {
		t.Fatalf("exempt bob code = %d: %s", rec.Code, rec.Body.String())
	}

	// Verify u-bob is now allowed on guard and login-reminder disappears
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/115-playback-guard?user_id=u-bob", nil))
	var bobGuard PlaybackGuardResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &bobGuard)
	if !bobGuard.Allowed || bobGuard.Blocked || !bobGuard.Exempt {
		t.Fatalf("expected u-bob exempt & allowed, got %+v", bobGuard)
	}

	// 5. Manage status & users listing
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/manage/115-binding/status", nil).WithContext(adminCtx))
	if rec.Code != http.StatusOK {
		t.Fatalf("manage status code = %d", rec.Code)
	}
	var manageSt Manage115StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &manageSt)
	if manageSt.TotalUsers != 3 || manageSt.BoundUsers != 1 || manageSt.ExemptUsers != 2 || manageSt.BlockedUsers != 0 {
		t.Fatalf("unexpected manage status counts: %+v", manageSt)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/manage/115-binding/users?status=bound", nil).WithContext(adminCtx))
	var usersResp Manage115UsersResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &usersResp)
	if usersResp.Total != 1 || usersResp.Items[0].UserID != "u-carol" {
		t.Fatalf("unexpected filtered users: %+v", usersResp)
	}
}

func TestWeeklyCalendarTTLCacheAndSingleflight(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) // Wednesday; week is 2026-12-14..2026-12-20
	var mu sync.Mutex
	curNow := now
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curNow
	}

	cal := &fakeCalendarProvider{
		delay: 20 * time.Millisecond,
		entries: []CalendarEntry{
			{
				ID:           "ep-101",
				SeriesID:     "ser-1",
				SeriesName:   "Test Anime",
				Season:       1,
				Episode:      5,
				EpisodeTitle: "Episode 5",
				AirDate:      "2026-12-16",
				Status:       "upcoming",
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithCalendarProvider(cal),
		WithCalendarCacheTTL(2*time.Minute),
		WithClock(clock),
	)
	r := chi.NewRouter()
	svc.MountUserRoutes(r)

	// Concurrent burst hits singleflight (only 1 provider call)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("calendar code = %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if cal.calls.Load() != 1 {
		t.Fatalf("expected 1 singleflight provider call, got %d", cal.calls.Load())
	}

	// Second request within TTL returns cached=true without hitting provider
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly", nil))
	var resp WeeklyCalendarResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.Cached || resp.WeekStart != "2026-12-14" || resp.WeekEnd != "2026-12-20" || len(resp.Days) != 7 || resp.Total != 1 {
		t.Fatalf("unexpected cached calendar response: %+v", resp)
	}
	if cal.calls.Load() != 1 {
		t.Fatalf("expected cache hit without provider call, got %d", cal.calls.Load())
	}

	// ?refresh=true bypasses TTL cache
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly?refresh=true", nil))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Cached || cal.calls.Load() != 2 {
		t.Fatalf("expected refresh to reload provider, cached=%v calls=%d", resp.Cached, cal.calls.Load())
	}

	// Advance past TTL -> expires
	mu.Lock()
	curNow = curNow.Add(3 * time.Minute)
	mu.Unlock()
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/calendar/weekly", nil))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Cached || cal.calls.Load() != 3 {
		t.Fatalf("expected TTL expiry to reload provider, cached=%v calls=%d", resp.Cached, cal.calls.Load())
	}
}

func TestGlobalAndMediaSearchWithRedaction(t *testing.T) {
	svc := NewService(
		WithSearchProvider("emby", &fakeSearchProvider{
			items: []SearchResultItem{
				{ID: "e1", MediaType: "movie", Title: "Dune", InLibrary: true, Score: 95},
				{ID: "u1", MediaType: "user", Title: "DuneFan", Score: 50},
			},
		}),
		WithSearchProvider("tmdb", &fakeSearchProvider{
			err: errors.New("request https://api.themoviedb.org/3/search?api_key=SECRET_TMDB_KEY_999 failed"),
		}),
	)

	r := chi.NewRouter()
	svc.MountAdminRoutes(r)

	// /api/search returns all types and redacts api_key in warnings
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/search?q=Dune", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("search code = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "SECRET_TMDB_KEY_999") {
		t.Fatalf("search leaked api_key in response: %s", rec.Body.String())
	}
	var allResp SearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &allResp)
	if allResp.Total != 2 || len(allResp.Warnings) != 1 {
		t.Fatalf("unexpected search response: %+v", allResp)
	}

	// /api/search/media filters out non-media types like "user"
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/search/media?q=Dune", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("search/media code = %d", rec.Code)
	}
	var mediaResp SearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &mediaResp)
	if mediaResp.Total != 1 || mediaResp.Items[0].ID != "e1" {
		t.Fatalf("expected only movie item e1 on /api/search/media, got %+v", mediaResp)
	}
}

func TestTasksListRunConcurrencyAndErrorRedaction(t *testing.T) {
	mgr := openTestDB(t)
	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Format: "json"})

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithLogger(logger),
		WithDefaultTasks(false),
		WithTask(TaskDefinition{
			ID:          "sync_ok",
			Name:        "sync_ok",
			DisplayName: "Sync OK",
			Enabled:     true,
		}, func(_ context.Context) (TaskRunResult, error) {
			return TaskRunResult{Summary: "synced 12 items"}, nil
		}),
		WithTask(TaskDefinition{
			ID:          "sync_fail",
			Name:        "sync_fail",
			DisplayName: "Sync Fail",
			Enabled:     true,
		}, func(_ context.Context) (TaskRunResult, error) {
			return TaskRunResult{}, errors.New("failed auth token=SUPER_SECRET_TASK_TOKEN")
		}),
		WithTask(TaskDefinition{
			ID:          "sync_slow",
			Name:        "sync_slow",
			DisplayName: "Sync Slow",
			Enabled:     true,
		}, func(_ context.Context) (TaskRunResult, error) {
			close(startedCh)
			<-releaseCh
			return TaskRunResult{Summary: "done"}, nil
		}),
	)

	r := chi.NewRouter()
	svc.MountAdminRoutes(r)

	// 1. Unknown task -> 404
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/missing/run", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown task code = %d, want 404", rec.Code)
	}

	// 2. Run sync_ok
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/sync_ok/run", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("sync_ok code = %d, body = %s", rec.Code, rec.Body.String())
	}
	var runResp TaskRunResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &runResp)
	if runResp.Task.Status != "succeeded" || runResp.Task.RunCount != 1 {
		t.Fatalf("unexpected sync_ok task status: %+v", runResp.Task)
	}

	// 3. Run sync_fail -> redacts secret in response and logs
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/sync_fail/run", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("sync_fail code = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "SUPER_SECRET_TASK_TOKEN") || strings.Contains(logBuf.String(), "SUPER_SECRET_TASK_TOKEN") {
		t.Fatalf("task error leaked secret!")
	}

	// 4. Concurrent run of sync_slow returns 409 Conflict
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r1 := httptest.NewRecorder()
		r.ServeHTTP(r1, httptest.NewRequest(http.MethodPost, "/api/tasks/sync_slow/run", nil))
	}()
	<-startedCh
	recConflict := httptest.NewRecorder()
	r.ServeHTTP(recConflict, httptest.NewRequest(http.MethodPost, "/api/tasks/sync_slow/run", nil))
	close(releaseCh)
	wg.Wait()
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for concurrent task run, got %d", recConflict.Code)
	}

	// 5. GET /api/tasks reflects persisted run counts and SQLiteTimeLayout
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tasks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list tasks code = %d", rec.Code)
	}
	var listResp TasksListResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if listResp.Total != 3 {
		t.Fatalf("expected 3 tasks, got %d", listResp.Total)
	}
	var lastRunAt string
	if err := mgr.MediaHub.Reader.QueryRow(`SELECT last_run_at FROM ops_task_states WHERE task_id = 'sync_ok'`).Scan(&lastRunAt); err != nil {
		t.Fatalf("query ops_task_states: %v", err)
	}
	if !sqliteTSPattern.MatchString(lastRunAt) {
		t.Fatalf("expected SQLiteTimeLayout in ops_task_states, got %q", lastRunAt)
	}
}
