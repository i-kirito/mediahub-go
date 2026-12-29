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
	want := map[string]int{"all": 8, "new": 7, "update": 1, "0": 3, "1": 1, "2": 1, "3": 1, "4": 1, "7": 1, "8": 0, "overdue": 2}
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

func TestManageRequestsTypeCountsMatchFiltersAcrossAllStatusesAndEdgeValues(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
		community.WithClock(func() time.Time { return now }),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Simulate a production table with zero pending (status=0) rows, mixed statuses
	// (1, 2, 3, 4, 7, 8), and edge request_type values (new, update, empty, uppercase,
	// padded, and legacy NULL via a nullable column migration).
	created := "2026-12-29 10:00:00"
	overdueDue := "2026-12-28 00:00:00"
	seed := []struct {
		tmdbID int64
		status int
		typ    string
		title  string
		due    string
	}{
		{2001, 1, "new", "测试剧集A", overdueDue},
		{2002, 2, "new", "测试电影B", ""},
		{2003, 2, "", "测试历史空值C", ""},
		{2004, 3, "new", "测试拒绝D", ""},
		{2005, 4, "update", "测试追新手动E", overdueDue},
		{2006, 2, "update", "测试追新入库F", ""},
		{2007, 7, "UPDATE", "测试追新大写G", ""},
		{2008, 8, " update ", "测试追新追更H", ""},
		{2009, 8, "   ", "测试空白类型I", ""},
	}
	for _, r := range seed {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, requested_by, requested_by_name, created_at, updated_at, sla_due_at)
			VALUES (?, 'tv', ?, ?, 1, '', ?, '', 'u-demo', 'demo_user', ?, ?, ?)`,
			r.tmdbID, r.title, r.status, r.typ, created, created, r.due); err != nil {
			t.Fatalf("seed media_requests %d: %v", r.tmdbID, err)
		}
	}

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "demo_admin", Role: "admin"}

	rec := doJSONReq(t, router, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET manage/requests = %d: %s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "zero-pending counts", rec)
	counts := m["counts"].(map[string]any)
	// status=0 is 0, yet new=5 (2001,2002,2003,2004,2009) and update=4 (2005,2006,2007,2008).
	want := map[string]int{
		"all": 9, "new": 5, "update": 4,
		"0": 0, "1": 1, "2": 3, "3": 1, "4": 1, "7": 1, "8": 2,
		"overdue": 2, "pending": 0,
	}
	for key, expected := range want {
		if got, _ := counts[key].(float64); int(got) != expected {
			t.Fatalf("counts[%s] = %v, want %d (all counts=%v)", key, counts[key], expected, counts)
		}
	}
	if int(counts["new"].(float64))+int(counts["update"].(float64)) != int(counts["all"].(float64)) {
		t.Fatalf("counts[new]+counts[update] != counts[all]: %+v", counts)
	}

	// Verify EVERY filter bucket total strictly equals counts[filter].
	for _, filter := range []string{"all", "new", "update", "0", "1", "2", "3", "4", "7", "8", "overdue"} {
		resp := assertSuccessStatus(t, "filter "+filter, doJSONReq(t, router, http.MethodGet, "/api/manage/requests?status_filter="+filter+"&page=1&page_size=50", nil, adm))
		gotTotal := int(resp["total"].(float64))
		wantCount := int(counts[filter].(float64))
		if gotTotal != wantCount {
			t.Fatalf("status_filter=%s total=%d != counts[%s]=%d", filter, gotTotal, filter, wantCount)
		}
	}

	// Verify normalized request_type on returned items for update filter.
	updResp := assertSuccessStatus(t, "filter update items", doJSONReq(t, router, http.MethodGet, "/api/manage/requests?status_filter=update&page=1&page_size=50", nil, adm))
	for _, raw := range updResp["data"].([]any) {
		it := raw.(map[string]any)
		if it["request_type"] != "update" || it["is_update"] != true {
			t.Fatalf("expected normalized request_type=update and is_update=true, got %+v", it)
		}
	}
}

func TestManageRequestsTypeCountsLegacyNullableColumns(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	// Recreate media_requests with legacy nullable status & request_type columns.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `DROP TABLE IF EXISTS media_requests`); err != nil {
		t.Fatalf("drop media_requests: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		CREATE TABLE media_requests (
			tmdb_id INTEGER NOT NULL,
			media_type TEXT NOT NULL DEFAULT 'movie',
			title TEXT NOT NULL DEFAULT '',
			year TEXT NOT NULL DEFAULT '',
			poster_path TEXT NOT NULL DEFAULT '',
			overview TEXT NOT NULL DEFAULT '',
			status INTEGER,
			season INTEGER NOT NULL DEFAULT 0,
			episodes TEXT NOT NULL DEFAULT '',
			request_type TEXT,
			series_id TEXT NOT NULL DEFAULT '',
			reject_reason TEXT NOT NULL DEFAULT '',
			vote_count INTEGER NOT NULL DEFAULT 1,
			requested_by TEXT NOT NULL DEFAULT '',
			requested_by_name TEXT NOT NULL DEFAULT '',
			assignee_id TEXT NOT NULL DEFAULT '',
			assignee_name TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			accepted_at TEXT NOT NULL DEFAULT '',
			sla_due_at TEXT NOT NULL DEFAULT '',
			sla_reminded_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tmdb_id, season)
		)`); err != nil {
		t.Fatalf("create legacy media_requests: %v", err)
	}
	created := "2026-12-29 10:00:00"
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, status, season, request_type, created_at, updated_at) VALUES
		(3001, 'movie', '测试空类型A', 2, 0, NULL, ?, ?),
		(3002, 'tv', '测试空状态B', NULL, 1, NULL, ?, ?),
		(3003, 'tv', '测试追新C', 2, 1, 'update', ?, ?)`,
		created, created, created, created, created, created); err != nil {
		t.Fatalf("seed legacy rows: %v", err)
	}

	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithClock(func() time.Time { return now }),
	)
	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "demo_admin", Role: "admin"}

	m := assertSuccessStatus(t, "legacy nullable counts", doJSONReq(t, router, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm))
	counts := m["counts"].(map[string]any)
	want := map[string]int{"all": 3, "new": 2, "update": 1, "0": 1, "2": 2}
	for k, v := range want {
		if got, _ := counts[k].(float64); int(got) != v {
			t.Fatalf("legacy counts[%s] = %v, want %d (all=%v)", k, counts[k], v, counts)
		}
	}
	for _, filter := range []string{"new", "update", "0", "2"} {
		resp := assertSuccessStatus(t, "legacy filter "+filter, doJSONReq(t, router, http.MethodGet, "/api/manage/requests?status_filter="+filter+"&page=1&page_size=50", nil, adm))
		if int(resp["total"].(float64)) != int(counts[filter].(float64)) {
			t.Fatalf("legacy status_filter=%s total=%v != counts[%s]=%v", filter, resp["total"], filter, counts[filter])
		}
	}
}

func TestManageRequestsTypeCountsInMemoryParity(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	svc := community.NewService(community.WithClock(func() time.Time { return now }))
	ctx := context.Background()

	req1, _, err := svc.SubmitRequest(ctx, community.SubmitRequestInput{
		TMDBID: 4001, MediaType: "movie", Title: "测试内存求片A", RequestType: "new",
	}, "u1", "demo_user")
	if err != nil {
		t.Fatalf("SubmitRequest 4001: %v", err)
	}
	req2, _, err := svc.SubmitRequest(ctx, community.SubmitRequestInput{
		TMDBID: 4002, MediaType: "tv", Title: "测试内存追新B", Season: 1, RequestType: "update",
	}, "u1", "demo_user")
	if err != nil {
		t.Fatalf("SubmitRequest 4002: %v", err)
	}
	req3, _, err := svc.SubmitRequest(ctx, community.SubmitRequestInput{
		TMDBID: 4003, MediaType: "tv", Title: "测试内存默认类型C", Season: 1, RequestType: "",
	}, "u1", "demo_user")
	if err != nil {
		t.Fatalf("SubmitRequest 4003: %v", err)
	}
	// Move all three out of pending (status=0 -> 2/1/8) so status=0 has 0 rows.
	for _, item := range []struct {
		tmdbID int64
		season int
		status int
	}{
		{req1.TMDBID, req1.Season, 2},
		{req2.TMDBID, req2.Season, 1},
		{req3.TMDBID, req3.Season, 8},
	} {
		id := fmt.Sprintf("%d:%d", item.tmdbID, item.season)
		if _, err := svc.UpdateRequestStatus(ctx, id, community.UpdateRequestStatusInput{Status: item.status}); err != nil {
			t.Fatalf("UpdateRequestStatus %s -> %d: %v", id, item.status, err)
		}
	}

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "demo_admin", Role: "admin"}

	m := assertSuccessStatus(t, "in-memory counts", doJSONReq(t, router, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm))
	counts := m["counts"].(map[string]any)
	want := map[string]int{"all": 3, "new": 2, "update": 1, "0": 0, "1": 1, "2": 1, "8": 1}
	for k, v := range want {
		if got, _ := counts[k].(float64); int(got) != v {
			t.Fatalf("in-memory counts[%s] = %v, want %d (all=%v)", k, counts[k], v, counts)
		}
	}
	for _, filter := range []string{"new", "update", "0", "1", "2", "8"} {
		resp := assertSuccessStatus(t, "in-memory filter "+filter, doJSONReq(t, router, http.MethodGet, "/api/manage/requests?status_filter="+filter+"&page=1&page_size=50", nil, adm))
		if int(resp["total"].(float64)) != int(counts[filter].(float64)) {
			t.Fatalf("in-memory status_filter=%s total=%v != counts[%s]=%v", filter, resp["total"], filter, counts[filter])
		}
	}
}
