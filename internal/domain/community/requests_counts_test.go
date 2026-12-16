package community_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
)

func TestManageRequestsCountsFiltersAndLegacyEnrichment(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
		community.WithClock(func() time.Time { return now }),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	created := "2026-12-15 08:00:00"
	rows := []struct {
		tmdbID int64
		status int
		typ    string
		due    string
	}{
		{1001, 0, "new", ""},
		{1002, 0, "new", ""},
		{1003, 0, "update", ""},
		{1004, 1, "new", "2020-01-01 00:00:00"},
		{1005, 2, "new", ""},
		{1006, 3, "new", ""},
		{1007, 4, "new", ""},
	}
	for _, r := range rows {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, created_at, updated_at, sla_due_at)
			VALUES (?, 'tv', ?, ?, 1, '', ?, '', ?, ?, ?)`,
			r.tmdbID, "Show", r.status, r.typ, created, created, r.due); err != nil {
			t.Fatalf("seed media_requests %d: %v", r.tmdbID, err)
		}
	}
	// A status=7 request (待入库) with two requesting users and an overdue SLA.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, created_at, updated_at, sla_due_at)
		VALUES (1008, 'tv', 'Waiting Show', 7, 1, '', 'new', '', ?, ?, '2020-01-02 00:00:00')`, created, created); err != nil {
		t.Fatalf("seed status 7 request: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS request_users (tmdb_id INTEGER, season INTEGER, user_id TEXT, username TEXT)`); err != nil {
		t.Fatalf("create request_users: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO request_users (tmdb_id, season, user_id, username) VALUES (1008, 1, 'u1', 'alice'), (1008, 1, 'u2', 'bob')`); err != nil {
		t.Fatalf("seed request_users: %v", err)
	}

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	rec := doJSONReq(t, router, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET manage/requests = %d: %s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "manage/requests counts", rec)
	counts := m["counts"].(map[string]any)
	want := map[string]int{"all": 8, "new": 2, "update": 1, "0": 3, "1": 1, "2": 1, "3": 1, "4": 1, "7": 1, "overdue": 2}
	for key, expected := range want {
		if got, _ := counts[key].(float64); int(got) != expected {
			t.Fatalf("counts[%s] = %v, want %d (all counts=%v)", key, counts[key], expected, counts)
		}
	}
	items := m["items"].([]any)
	if len(items) != 8 {
		t.Fatalf("expected 8 request items, got %d", len(items))
	}
	var waiting map[string]any
	for _, raw := range items {
		it := raw.(map[string]any)
		if int(it["tmdb_id"].(float64)) == 1008 {
			waiting = it
		}
	}
	if waiting == nil {
		t.Fatalf("seeded status=7 request missing: %v", items)
	}
	if waiting["requested_by"] != "alice, bob" && waiting["requested_by"] != "bob, alice" {
		t.Fatalf("expected requester names from request_users, got %v", waiting["requested_by"])
	}
	if int(waiting["request_count"].(float64)) != 2 || int(waiting["sla_hours"].(float64)) != 24 || waiting["overdue"] != true || waiting["wait_seconds"].(float64) <= 0 {
		t.Fatalf("expected legacy SLA/overdue enrichment, got %v", waiting)
	}
	if waiting["episodes"] != "" {
		t.Fatalf("episodes field must be present as empty string, got %#v", waiting["episodes"])
	}

	for path, expected := range map[string]int{
		"/api/manage/requests?status_filter=new&page=1&page_size=50":     7,
		"/api/manage/requests?status_filter=update&page=1&page_size=50":  1,
		"/api/manage/requests?status_filter=overdue&page=1&page_size=50": 2,
		"/api/manage/requests?status_filter=7&page=1&page_size=50":       1,
	} {
		resp := assertSuccessStatus(t, "filter "+path, doJSONReq(t, router, http.MethodGet, path, nil, adm))
		if int(resp["total"].(float64)) != expected {
			t.Fatalf("%s total = %v, want %d", path, resp["total"], expected)
		}
	}
}
