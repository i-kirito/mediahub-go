package community_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
)

// TestManageRequestsOverdueUsesInjectedClock guards against a regression where the
// SQL overdue filter/count compared SLA due dates against SQLite's wall clock
// (datetime('now')) while the per-row overdue flag used the service clock.
// When the service clock is pinned relative to the fixture (not the real wall
// clock), the list filter, the counts map and the per-row flag must agree.
func TestManageRequestsOverdueUsesInjectedClock(t *testing.T) {
	mgr := openTestDB(t)
	// Pin "now" far in the future so the request created 8h earlier with a
	// 24h SLA is NOT overdue under the injected clock, regardless of wall time.
	now := time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
		community.WithClock(func() time.Time { return now }),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	created := now.Add(-8 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	// pending request: created 8h ago, SLA 24h -> not overdue
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, created_at, updated_at, sla_due_at)
		VALUES (2001, 'tv', 'Fresh Show', 0, 1, '', 'new', '', ?, ?, '')`, created, created); err != nil {
		t.Fatalf("seed fresh request: %v", err)
	}
	// pending request: created 30h ago -> overdue under injected clock
	old := now.Add(-30 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, created_at, updated_at, sla_due_at)
		VALUES (2002, 'tv', 'Stale Show', 0, 1, '', 'new', '', ?, ?, '')`, old, old); err != nil {
		t.Fatalf("seed stale request: %v", err)
	}

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	rec := doJSONReq(t, router, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET manage/requests = %d: %s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "manage/requests overdue clock", rec)
	if got := int(m["counts"].(map[string]any)["overdue"].(float64)); got != 1 {
		t.Fatalf("counts[overdue] = %d, want 1 (must use injected clock)", got)
	}
	for _, raw := range m["items"].([]any) {
		it := raw.(map[string]any)
		overdue := it["overdue"] == true
		createdStr, _ := it["created_at"].(string)
		createdAt, err := time.Parse("2006-01-02 15:04:05", createdStr)
		if err != nil {
			t.Fatalf("unparsable created_at %q: %v", createdStr, err)
		}
		wantOverdue := now.Sub(createdAt) > 24*time.Hour
		if overdue != wantOverdue {
			t.Fatalf("tmdb %v overdue=%v want %v (created_at=%s)", it["tmdb_id"], overdue, wantOverdue, createdStr)
		}
	}

	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests?status_filter=overdue&page=1&page_size=50", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET overdue filter = %d: %s", rec.Code, rec.Body.String())
	}
	filtered := assertSuccessStatus(t, "manage/requests overdue filter", rec)
	items := filtered["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("overdue filter returned %d items, want 1", len(items))
	}
	if int(items[0].(map[string]any)["tmdb_id"].(float64)) != 2002 {
		t.Fatalf("overdue filter returned wrong request: %v", items[0])
	}
	if int(filtered["total"].(float64)) != 1 {
		t.Fatalf("overdue total = %v, want 1", filtered["total"])
	}
}

// TestManageRequestsOverdueSameDayBoundaries guards the SQLite string-comparison
// hazard in the overdue clause: datetime() output ("YYYY-MM-DD HH:MM:SS") sorts
// before any ISO layout ("...THH:MM:SS...Z") on the same calendar date because
// the space byte (0x20) precedes 'T' (0x54). Binding the reference time in the
// canonical datetime() layout and normalizing the due expression through
// datetime() makes same-day due times compare chronologically.
func TestManageRequestsOverdueSameDayBoundaries(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
		community.WithClock(func() time.Time { return now }),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	seed := func(tmdbID int64, createdAt, slaDueAt string) {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, created_at, updated_at, sla_due_at)
			VALUES (?, 'movie', ?, 0, 0, '', 'new', '', ?, ?, ?)`,
			tmdbID, fmt.Sprintf("Show %d", tmdbID), createdAt, createdAt, slaDueAt); err != nil {
			t.Fatalf("seed %d: %v", tmdbID, err)
		}
	}
	// Due later the same day (23:00 > 12:00): NOT overdue. Old code said overdue.
	seed(3001, "2030-01-10 11:00:00", "2030-01-10 23:00:00")
	// Due earlier the same day (06:00 < 12:00): overdue.
	seed(3002, "2030-01-09 06:00:00", "2030-01-10 06:00:00")
	// Same but stored in ISO layout with T/Z/nanos: datetime() must normalize it.
	seed(3003, "2030-01-09T06:00:00.000000000Z", "2030-01-10T06:00:00.000000000Z")
	// No sla_due_at: due = created + 24h = tomorrow -> NOT overdue.
	seed(3004, "2030-01-10 10:00:00", "")

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	rec := doJSONReq(t, router, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET manage/requests = %d: %s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "manage/requests same-day boundaries", rec)
	if got := int(m["counts"].(map[string]any)["overdue"].(float64)); got != 2 {
		t.Fatalf("counts[overdue] = %d, want 2 (3002 + 3003; 3001 due later today must not count)", got)
	}
	byTMDB := map[int64]bool{}
	for _, raw := range m["items"].([]any) {
		it := raw.(map[string]any)
		byTMDB[int64(it["tmdb_id"].(float64))] = it["overdue"] == true
	}
	for tmdbID, want := range map[int64]bool{3001: false, 3002: true, 3003: true, 3004: false} {
		if byTMDB[tmdbID] != want {
			t.Fatalf("tmdb %d overdue=%v want %v", tmdbID, byTMDB[tmdbID], want)
		}
	}

	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests?status_filter=overdue&page=1&page_size=50", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET overdue filter = %d: %s", rec.Code, rec.Body.String())
	}
	filtered := assertSuccessStatus(t, "overdue filter same-day", rec)
	if int(filtered["total"].(float64)) != 2 {
		t.Fatalf("overdue filter total = %v, want 2", filtered["total"])
	}
	gotIDs := map[int64]bool{}
	for _, raw := range filtered["items"].([]any) {
		gotIDs[int64(raw.(map[string]any)["tmdb_id"].(float64))] = true
	}
	if !gotIDs[3002] || !gotIDs[3003] || gotIDs[3001] || gotIDs[3004] {
		t.Fatalf("overdue filter returned wrong set: %v", gotIDs)
	}
}
