package community_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/platform/db"
)

func setupQuickCompat(t *testing.T) (*community.Service, *chi.Mux, *db.Manager) {
	t.Helper()
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	return svc, router, mgr
}

func seedQuickRequest(t *testing.T, mgr *db.Manager, tmdbID int64, season, status int, createdAt string) {
	t.Helper()
	ctx := context.Background()
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, requested_by, requested_by_name, created_at, updated_at)
		VALUES (?, 'tv', ?, ?, ?, '', 'new', '', 'u-1', 'Alice', ?, ?)`,
		tmdbID, titleFor(tmdbID), status, season, createdAt, createdAt); err != nil {
		t.Fatalf("seed %d: %v", tmdbID, err)
	}
}

func titleFor(tmdb int64) string {
	switch tmdb {
	case 5001:
		return "Severance"
	case 6001:
		return "Silo"
	default:
		return "Request"
	}
}

// TestRequestEventsTimelineContract verifies GET .../events returns the
// legacy timeline envelope ({status, data:[...]}) synthesized from the request
// record, newest first, with event types the frontend icon map knows.
func TestRequestEventsTimelineContract(t *testing.T) {
	_, router, mgr := setupQuickCompat(t)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}
	created := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05")
	accepted := time.Date(2030, 1, 2, 8, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05")
	seedQuickRequest(t, mgr, 5001, 1, 1, created)
	ctx := context.Background()
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`UPDATE media_requests SET accepted_at = ?, assignee_name = 'AdminBob', updated_at = ? WHERE tmdb_id = 5001`,
		accepted, accepted); err != nil {
		t.Fatalf("update: %v", err)
	}

	rec := doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5001/1/events", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("events status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "events", rec)
	events, _ := m["data"].([]any)
	if len(events) < 2 {
		t.Fatalf("expected submitted+approve events, got %v", m["data"])
	}
	first := events[0].(map[string]any)
	if first["event_type"] != "approve" {
		t.Fatalf("expected newest-first (approve first), got %v", first["event_type"])
	}
	types := map[string]bool{}
	for _, raw := range events {
		types[raw.(map[string]any)["event_type"].(string)] = true
	}
	if !types["submitted"] || !types["approve"] {
		t.Fatalf("missing event types: %v", types)
	}
	for _, key := range []string{"id", "event_label", "message", "created_at", "actor_name"} {
		if _, ok := first[key]; !ok {
			t.Fatalf("event missing field %q: %v", key, first)
		}
	}

	// A pending, long-overdue request must carry the sla_overdue marker.
	seedQuickRequest(t, mgr, 5002, 0, 0, "2020-01-01 00:00:00")
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5002/0/events", nil, adm)
	m = assertSuccessStatus(t, "events overdue", rec)
	found := false
	for _, raw := range m["data"].([]any) {
		if raw.(map[string]any)["event_type"] == "sla_overdue" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected sla_overdue event: %v", m["data"])
	}

	// Unknown ticket => 404, not 500.
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/9999/1/events", nil, adm)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown events status=%d want 404", rec.Code)
	}

	// Status 7 (waiting for media server import) reflects active server_type (Emby vs FBZ).
	seedQuickRequest(t, mgr, 5003, 4, 7, created)
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5003/4/events", nil, adm)
	m = assertSuccessStatus(t, "events status7 emby", rec)
	if msg := m["data"].([]any)[0].(map[string]any)["message"].(string); msg != "已转存，等待 Emby 入库" {
		t.Fatalf("default server_type message=%q want Emby", msg)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS kv_state (key TEXT PRIMARY KEY, value_json TEXT, updated_at TEXT);
		INSERT OR REPLACE INTO kv_state (key, value_json, updated_at) VALUES ('legacy_settings_v1', '{"server_type":"fbz"}', '2026-12-24 00:00:00');
	`); err != nil {
		t.Fatalf("seed kv_state: %v", err)
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5003/4/events", nil, adm)
	m = assertSuccessStatus(t, "events status7 fbz", rec)
	if msg := m["data"].([]any)[0].(map[string]any)["message"].(string); msg != "已转存，等待 FBZ 入库" {
		t.Fatalf("fbz server_type message=%q want FBZ", msg)
	}
}

// TestQuickApprovalStatusContract verifies the polling endpoint degrades to a
// terminal "failed" state when no approval record exists, and maps stored
// request_quick_approvals statuses onto the frontend status set.
func TestQuickApprovalStatusContract(t *testing.T) {
	_, router, _ := setupQuickCompat(t)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	rec := doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5001/1/quick-approval-status?event_id=42", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	m := assertSuccessStatus(t, "quick-approval-status empty", rec)
	qa := m["quick_approval"].(map[string]any)
	if qa["status"] != "failed" {
		t.Fatalf("expected terminal failed for unknown event, got %v", qa["status"])
	}

	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/ai/approvals", map[string]any{
		"source":   "test:5001",
		"event_id": 42,
		"tmdb_id":  5001,
		"season":   1,
		"title":    "Severance",
	}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("approval create status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5001/1/quick-approval-status?event_id=42", nil, adm)
	m = assertSuccessStatus(t, "quick-approval-status pending", rec)
	qa = m["quick_approval"].(map[string]any)
	if qa["status"] != "queued" {
		t.Fatalf("pending should map to queued, got %v", qa)
	}

	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5001/1/quick-approval-status", nil, adm)
	m = assertSuccessStatus(t, "quick-approval-status by key", rec)
	qa = m["quick_approval"].(map[string]any)
	if qa["status"] != "queued" {
		t.Fatalf("tmdb+season lookup failed: %v", qa)
	}
}

// TestQuickImportApproveContract verifies the manual approve action now performs
// the real atomic reservation (round-3 port of admin_quick_approval.approve):
// a valid submission event queues the approval and moves every target season
// to status 4 with an event trail; re-approval is idempotent; invalid state
// changes surface as 409 with the legacy message; unknown tickets stay 404.
func TestQuickImportApproveContract(t *testing.T) {
	_, router, mgr := setupQuickCompat(t)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}
	ctx := context.Background()

	// Ticket + durable user submission event (as the portal quick-transfer writes).
	seedQuickRequest(t, mgr, 5001, 1, 0, "2030-01-01 08:00:00")
	svc := serviceForTest(t, mgr)
	source := "user_quick_import:test-source-1"
	ok := svc.RecordRequestEvent(ctx, community.RequestEvent{
		TMDBID: 5001, Season: 1, EventType: "quick_import_requested",
		Source: source, ActorID: "u-1", ActorName: "Alice",
		Message: "用户提供 115 分享",
		Details: map[string]any{
			"share_url": "https://115.com/s/abc123XYZ", "receive_code": "",
			"scope": "season", "seasons": []int{1}, "episodes": []int{},
		},
	})
	if !ok {
		t.Fatalf("RecordRequestEvent failed")
	}
	events, err := svc.GetRequestEvents(ctx, 5001, 1, 10)
	if err != nil || len(events) == 0 {
		t.Fatalf("GetRequestEvents: %v %v", events, err)
	}
	eventID := events[0].ID

	// Approve with a bogus event id => 409.
	rec := doJSONReq(t, router, http.MethodPost, "/api/manage/requests/5001/1/quick-import-approve", map[string]any{"event_id": 999}, adm)
	if rec.Code != http.StatusConflict {
		t.Fatalf("bogus event_id status=%d want 409 body=%s", rec.Code, rec.Body.String())
	}

	// Real approval => success + queued.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/5001/1/quick-import-approve", map[string]any{"event_id": eventID}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "approve", rec)
	if m["approval_status"] != "queued" || m["created"] != true {
		t.Fatalf("unexpected approve result: %v", m)
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "115 转存队列") {
		t.Fatalf("unexpected message: %v", m["message"])
	}

	// Ticket reserved to status 4 and admin_approved event recorded.
	var status int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM media_requests WHERE tmdb_id=5001 AND season=1`).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	if status != 4 {
		t.Fatalf("expected reserved status 4, got %d", status)
	}
	events, _ = svc.GetRequestEvents(ctx, 5001, 1, 10)
	foundApproved := false
	for _, ev := range events {
		if ev.EventType == "quick_import_admin_approved" {
			foundApproved = true
		}
	}
	if !foundApproved {
		t.Fatalf("expected quick_import_admin_approved event: %+v", events)
	}

	// Re-approve while queued => idempotent (created=false, same job).
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/5001/1/quick-import-approve", map[string]any{"event_id": eventID}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-approve status=%d body=%s", rec.Code, rec.Body.String())
	}
	m = assertSuccessStatus(t, "re-approve", rec)
	if m["created"] != false || m["approval_status"] != "queued" {
		t.Fatalf("expected idempotent queued result, got %v", m)
	}

	// Approval status polling reflects the queue.
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/5001/1/quick-approval-status?event_id="+strconv.FormatInt(eventID, 10), nil, adm)
	m = assertSuccessStatus(t, "approval-status", rec)
	qa := m["quick_approval"].(map[string]any)
	if qa["status"] != "queued" {
		t.Fatalf("expected queued approval status, got %v", qa)
	}

	// Unknown ticket => 404.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/9999/1/quick-import-approve", map[string]any{"event_id": eventID}, adm)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown ticket status=%d want 404 body=%s", rec.Code, rec.Body.String())
	}
}

// serviceForTest builds a bare community service over the test database for
// direct store-level assertions in quick-import tests.
func serviceForTest(t *testing.T, mgr *db.Manager) *community.Service {
	t.Helper()
	svc := community.NewService(community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc
}

// TestAutoRetryCancelLifecycle exercises the auto job bookkeeping behind
// auto-retry / auto-cancel: retry creates or re-queues a job, cancel stops
// active jobs idempotently.
func TestAutoRetryCancelLifecycle(t *testing.T) {
	_, router, mgr := setupQuickCompat(t)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}
	seedQuickRequest(t, mgr, 6001, 0, 0, "2030-01-01 08:00:00")

	// Retry with no job and no request => 404.
	rec := doJSONReq(t, router, http.MethodPost, "/api/manage/requests/7777/0/auto-retry", nil, adm)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("auto-retry unknown status=%d want 404 body=%s", rec.Code, rec.Body.String())
	}

	// Retry on an existing request creates a queued job.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/6001/0/auto-retry", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("auto-retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "auto-retry create", rec)
	if m["message"] != "已重新加入自动接单队列" {
		t.Fatalf("unexpected message: %v", m["message"])
	}

	// The job must show up in the auto jobs list as queued.
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/auto/jobs", nil, adm)
	m = assertSuccessStatus(t, "auto jobs", rec)
	jobs := m["jobs"].([]any)
	var found map[string]any
	for _, raw := range jobs {
		j := raw.(map[string]any)
		if int64(j["tmdb_id"].(float64)) == 6001 {
			found = j
		}
	}
	if found == nil || found["status"] != "queued" {
		t.Fatalf("expected queued job for 6001, got %v", found)
	}

	// Cancel stops it.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/6001/0/auto-cancel", nil, adm)
	m = assertSuccessStatus(t, "auto-cancel", rec)
	if int(m["cancelled"].(float64)) != 1 {
		t.Fatalf("expected cancelled=1, got %v", m)
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/auto/jobs", nil, adm)
	m = assertSuccessStatus(t, "auto jobs after cancel", rec)
	for _, raw := range m["jobs"].([]any) {
		j := raw.(map[string]any)
		if int64(j["tmdb_id"].(float64)) == 6001 && j["status"] != "cancelled" {
			t.Fatalf("job not cancelled: %v", j)
		}
	}

	// Cancel again is idempotent success with cancelled=0.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/6001/0/auto-cancel", nil, adm)
	m = assertSuccessStatus(t, "auto-cancel idempotent", rec)
	if int(m["cancelled"].(float64)) != 0 {
		t.Fatalf("expected cancelled=0 on second cancel, got %v", m)
	}

	// Retry re-queues the cancelled job.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/6001/0/auto-retry", nil, adm)
	m = assertSuccessStatus(t, "auto-retry requeue", rec)
	if m["message"] != "已重新加入自动接单队列" {
		t.Fatalf("requeue message: %v", m["message"])
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/manage/requests/auto/jobs", nil, adm)
	m = assertSuccessStatus(t, "auto jobs after requeue", rec)
	requeued := false
	for _, raw := range m["jobs"].([]any) {
		j := raw.(map[string]any)
		if int64(j["tmdb_id"].(float64)) == 6001 && j["status"] == "queued" {
			requeued = true
		}
	}
	if !requeued {
		t.Fatalf("expected requeued job: %v", m["jobs"])
	}
}
