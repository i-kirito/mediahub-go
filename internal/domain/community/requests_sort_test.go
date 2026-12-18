package community_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
)

// TestManageRequestsSortOptions guards the requests_admin.html sort dropdown
// contract: the list endpoint must honour sort=time_desc|time_asc|status_asc|
// hot_desc (status_asc is the page default, 未处理优先).
func TestManageRequestsSortOptions(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	seed := func(id int64, tmdb int64, status int, votes int, createdAt string) {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, vote_count, created_at, updated_at)
			VALUES (?, 'movie', ?, ?, 0, '', 'new', '', ?, ?, ?)`, tmdb, titleOf(tmdb), status, votes, createdAt, createdAt); err != nil {
			t.Fatalf("seed %d: %v", id, err)
		}
	}
	seed(1, 4001, 2, 1, "2030-01-01 10:00:00") // completed, old
	seed(2, 4002, 0, 5, "2030-01-02 10:00:00") // pending, most votes
	seed(3, 4003, 1, 0, "2030-01-03 10:00:00") // approved (in-flight)
	seed(4, 4004, 0, 2, "2030-01-04 10:00:00") // pending, newest
	seed(5, 4005, 3, 9, "2030-01-05 10:00:00") // rejected

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	order := func(sortParam string) []int64 {
		t.Helper()
		url := "/api/manage/requests?page=1&page_size=50"
		if sortParam != "" {
			url += "&sort=" + sortParam
		}
		rec := doJSONReq(t, router, http.MethodGet, url, nil, adm)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", url, rec.Code, rec.Body.String())
		}
		m := assertSuccessStatus(t, "sort "+sortParam, rec)
		out := make([]int64, 0, 5)
		for _, raw := range m["items"].([]any) {
			out = append(out, int64(raw.(map[string]any)["tmdb_id"].(float64)))
		}
		return out
	}
	eq := func(got []int64, want ...int64) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}

	// Default (no sort param) and time_desc: newest first.
	if got := order(""); !eq(got, 4005, 4004, 4003, 4002, 4001) {
		t.Fatalf("default order = %v, want newest-first", got)
	}
	if got := order("time_desc"); !eq(got, 4005, 4004, 4003, 4002, 4001) {
		t.Fatalf("time_desc = %v", got)
	}
	if got := order("time_asc"); !eq(got, 4001, 4002, 4003, 4004, 4005) {
		t.Fatalf("time_asc = %v", got)
	}
	// status_asc: pending (4002, 4004 newest-first within rank) -> in-flight
	// (4003) -> completed/rejected (4005 rejected newest, then 4001 completed).
	if got := order("status_asc"); !eq(got, 4004, 4002, 4003, 4005, 4001) {
		t.Fatalf("status_asc = %v, want pending-first grouping", got)
	}
	// hot_desc: 4005(9) > 4002(5) > 4004(2) > 4001(1) > 4003(0).
	if got := order("hot_desc"); !eq(got, 4005, 4002, 4004, 4001, 4003) {
		t.Fatalf("hot_desc = %v, want vote_count desc", got)
	}
	// Unknown sort values must not error and keep newest-first.
	if got := order("banana"); !eq(got, 4005, 4004, 4003, 4002, 4001) {
		t.Fatalf("unknown sort = %v, want fallback newest-first", got)
	}
}

func titleOf(tmdb int64) string {
	switch tmdb {
	case 4001:
		return "Alpha"
	case 4002:
		return "Bravo"
	case 4003:
		return "Charlie"
	case 4004:
		return "Delta"
	default:
		return "Echo"
	}
}
