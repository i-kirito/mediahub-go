package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type fbzSyncFixture struct {
	requests       []emby.FBZRequest
	calls          []string
	busy           chan struct{}
	inLibrary      bool
	listError      error
	inventoryError error
	mutationError  error
	inventory      func(context.Context, emby.FBZRequest) ([]int, error)
}

func (f *fbzSyncFixture) ListFBZRequests(ctx context.Context, status string) ([]emby.FBZRequest, error) {
	f.calls = append(f.calls, "list")
	if f.busy != nil {
		close(f.busy)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.listError != nil {
		return nil, f.listError
	}
	return f.requests, nil
}

func (f *fbzSyncFixture) FBZRequestMissingSeasons(ctx context.Context, req emby.FBZRequest) ([]int, error) {
	f.calls = append(f.calls, "inventory "+req.ID)
	if f.inventory != nil {
		return f.inventory(ctx, req)
	}
	if f.inventoryError != nil || f.inLibrary {
		return nil, f.inventoryError
	}
	if len(req.SeasonNumbers) > 0 {
		return req.SeasonNumbers, nil
	}
	return []int{0}, nil
}

func (f *fbzSyncFixture) setStatus(id, action, status string) error {
	f.calls = append(f.calls, action+" "+id)
	if f.mutationError != nil {
		return f.mutationError
	}
	for i := range f.requests {
		if f.requests[i].ID == id {
			f.requests[i].Status = status
		}
	}
	return nil
}

func (f *fbzSyncFixture) ApproveFBZRequest(_ context.Context, id, _ string) error {
	return f.setStatus(id, "approve", "approved")
}
func (f *fbzSyncFixture) MarkFBZRequestProcessing(_ context.Context, id, _ string) error {
	return f.setStatus(id, "processing", "processing")
}
func (f *fbzSyncFixture) RejectFBZRequest(_ context.Context, id, _ string) error {
	return f.setStatus(id, "reject", "rejected")
}
func (f *fbzSyncFixture) FulfillFBZRequest(_ context.Context, id, _ string) error {
	return f.setStatus(id, "fulfill", "fulfilled")
}

func newFBZSyncFixture(t *testing.T) (*Service, *fbzSyncFixture, *time.Time) {
	t.Helper()
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{DataDir: t.TempDir(), MediaHubMigrations: migrations.MediaHubFS(), TelemetryMigrations: migrations.TelemetryFS()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	s.nowFn = func() time.Time { return now }
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.fbzConfig(ctx)
	if err != nil || cfg.Enabled || !cfg.AutoProcessApproved || cfg.IntervalMinutes != 2 || cfg.MaxRequestsPerRun != 5 ||
		cfg.WaitingCooldownHours != 6 || cfg.NoResourceBackoffHours != 12 || cfg.MaxRetries != 2 || !cfg.NotifyEnabled {
		t.Fatalf("default config=%+v err=%v", cfg, err)
	}
	cfg.Enabled = true
	if err := s.setKVJSON(ctx, fbzSyncConfigKey, cfg); err != nil {
		t.Fatal(err)
	}
	f := &fbzSyncFixture{}
	s.AttachFBZRequestSync(f, nil, nil, nil, nil)
	t.Cleanup(s.StopFBZRequestSync)
	return s, f, &now
}

func fbzState(t *testing.T, s *Service, id string) fbzRequestState {
	t.Helper()
	states, err := s.readFBZRequests(context.Background(), "WHERE fbz_request_id=?", id)
	if err != nil || len(states) != 1 {
		t.Fatalf("states=%+v err=%v", states, err)
	}
	return states[0]
}

func runFBZFixture(t *testing.T, s *Service, dry bool) fbzSyncRun {
	t.Helper()
	run, err := s.runFBZSync(context.Background(), dry, "manual", fbzLibraryArrival{})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func fbzMovie(id, status string, tmdb int64) emby.FBZRequest {
	return emby.FBZRequest{ID: id, MediaType: "movie", TMDBID: tmdb, Status: status, Title: "Fixture",
		Year: 2026, RequesterUsername: "<tester>", PosterURL: "https://image.tmdb.org/t/p/w200/fixture.png"}
}

func TestFBZApprovalBridgesOnceAndSuppressesLegacyTransfer(t *testing.T) {
	ctx := context.Background()
	svc, fixture, _ := newFBZSyncFixture(t)
	subscriptions := subscription.NewService(subscription.WithDB(svc.store.reader, svc.store.writer))
	if err := subscriptions.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	svc.AttachSubscriptionRequests(subscriptions)
	fixture.requests = []emby.FBZRequest{fbzMovie("synthetic-native", "approved", 8642)}
	svc.AttachResourceRouter(&resources.MultiSourceRouter{
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			t.Fatal("legacy FBZ search ran for a bridged approval")
			return nil, nil
		},
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			t.Fatal("legacy FBZ search ran for a bridged approval")
			return nil, nil
		},
	}, nil)
	for range 2 {
		runFBZFixture(t, svc, false)
	}
	rows, err := subscriptions.ListContents(ctx, subscription.ContentFilter{SourceTag: "request"})
	if err != nil || rows.Total != 1 || rows.Items[0].ExternalRef != "fbz:synthetic-native" {
		t.Fatalf("unexpected subscription bridge result: %+v, %v", rows, err)
	}
	sub := rows.Items[0]
	if err := svc.MarkSubscriptionRequestTransferred(ctx, sub, subscription.TransferOutcome{Provider: "sidhub", TargetCID: "43"}); err != nil {
		t.Fatal(err)
	}
	if st := fbzState(t, svc, "synthetic-native"); st.FBZStatus != "processing" || st.LocalStatus != "waiting_library" {
		t.Fatalf("FBZ processing was not mirrored: %+v", st)
	}
	if err := svc.FulfillSubscriptionRequest(ctx, sub.ExternalRef); err != nil {
		t.Fatal(err)
	}
	req, err := svc.store.getRequestByTarget(ctx, 8642, 0, "")
	if err != nil || req.Status != RequestStatusCompleted || fixture.requests[0].Status != "fulfilled" {
		t.Fatalf("FBZ completion was not mirrored to the hall ticket: %+v, %v, %+v", req, err, fixture.requests)
	}
}

func TestSubscriptionBridgeIsolatesManualAndConflictingRequests(t *testing.T) {
	ctx := context.Background()
	s, f, _ := newFBZSyncFixture(t)
	subscriptions := subscription.NewService(subscription.WithDB(s.store.reader, s.store.writer))
	if err := subscriptions.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	s.AttachSubscriptionRequests(subscriptions)
	exec := func(query string) {
		t.Helper()
		if _, err := s.store.writer.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO media_requests(tmdb_id, title, media_type, status) VALUES
		(81, 'Source conflict', 'movie', 4), (82, 'Manual portal', 'movie', 4),
		(84, 'Approved portal', 'movie', 1)`)
	f.requests = []emby.FBZRequest{fbzMovie("conflict", "approved", 81), fbzMovie("approved-native", "approved", 83)}
	runFBZFixture(t, s, false)
	if st := fbzState(t, s, "conflict"); st.MediaHubRequestID != 0 || st.LocalStatus != "manual_required" {
		t.Fatalf("missing persisted FBZ source conflict: %+v", st)
	}
	if !reflect.DeepEqual(f.calls, []string{"list"}) {
		t.Fatalf("legacy FBZ dispatch inspected a managed or isolated request: %v", f.calls)
	}
	if err := s.BridgeExistingSubscriptionRequests(ctx); err != nil {
		t.Fatal(err)
	}
	for _, first := range []int64{81, 82} {
		if s.subscriptionOwnsRequest(ctx, first, "movie", 0) {
			t.Fatalf("isolated request %d was bridged", first)
		}
	}
	list, err := subscriptions.ListContents(ctx, subscription.ContentFilter{SourceTag: "request"})
	if err != nil || list.Total != 2 {
		t.Fatalf("invalid startup cards: %+v, %v", list, err)
	}
	for _, item := range list.Items {
		id := fmt.Sprintf("%d:0", item.TMDBID)
		if _, err := s.adminUpdateRequestStatus(ctx, id, UpdateRequestStatusInput{Status: 4}); err != nil {
			t.Fatal(err)
		}
		if s.subscriptionOwnsRequest(ctx, item.TMDBID, "movie", 0) {
			t.Fatalf("manual action retained ownership for %s", id)
		}
		if err := s.MarkSubscriptionRequestTransferred(ctx, item, subscription.TransferOutcome{Provider: "sidhub"}); err != nil {
			t.Fatal(err)
		}
		req, err := s.store.getRequestByTarget(ctx, item.TMDBID, 0, "")
		if err != nil || req.Status != 4 {
			t.Fatalf("late transfer changed manual status: %+v, %v", req, err)
		}
		if _, queued, err := s.enqueueAutoDispatchRequest(ctx, *req, "fixture", "", false); err != nil || queued {
			t.Fatalf("manual request was enqueued: %v, %v", queued, err)
		}
	}
	// Emulate a stale link written by the previous version before startup.
	if err := subscriptions.BridgeRequestSubscriptions(ctx, []subscription.RequestSubscription{
		{ExternalRef: "fbz:conflict", Title: "Conflict", MediaType: "movie", TMDBID: 81},
		{ExternalRef: "fbz:approved-native", Title: "Manual native", MediaType: "movie", TMDBID: 83},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.BridgeExistingSubscriptionRequests(ctx); err != nil {
		t.Fatal(err)
	}
	runFBZFixture(t, s, false)
	for id := int64(81); id <= 84; id++ {
		if s.subscriptionOwnsRequest(ctx, id, "movie", 0) {
			t.Fatalf("isolated request %d retained or recovered a link", id)
		}
	}
}

func TestPortalRequestBridgeNormalizesMediaIdentity(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newFBZSyncFixture(t)
	subscriptions := subscription.NewService(subscription.WithDB(s.store.reader, s.store.writer))
	if err := subscriptions.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	s.AttachSubscriptionRequests(subscriptions)
	for i, tc := range []struct {
		raw    string
		season int
		want   string
	}{
		{"TV", 1, "tv"}, {"Movie", 0, "movie"}, {"series", 1, "tv"},
		{"", 0, "movie"}, {"", 1, "tv"}, {" show ", 0, "tv"}, {"Episode", 1, "tv"},
	} {
		id := int64(850 + i)
		if _, err := s.store.writer.ExecContext(ctx, "INSERT INTO media_requests(tmdb_id, title, media_type, season) VALUES (?, 'Fixture', ?, ?)", id, tc.raw, tc.season); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%d:%d", id, tc.season)
		if _, err := s.UpdateRequestStatus(ctx, key, UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
			t.Fatal(err)
		}
		if !s.subscriptionOwnsRequest(ctx, id, tc.raw, tc.season) || !s.subscriptionOwnsRequest(ctx, id, tc.want, tc.season) {
			t.Fatalf("raw or canonical identity lost ownership for %q season %d", tc.raw, tc.season)
		}
		if _, err := s.UpdateRequestStatus(ctx, key, UpdateRequestStatusInput{Status: RequestStatusRejected}); err != nil {
			t.Fatal(err)
		}
		if s.subscriptionOwnsRequest(ctx, id, tc.raw, tc.season) || s.subscriptionOwnsRequest(ctx, id, tc.want, tc.season) {
			t.Fatalf("cancelled identity retained ownership for %q season %d", tc.raw, tc.season)
		}
	}
}

func waitForFBZArrivals(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.fbzSync.mu.Lock()
		remaining := len(s.fbzSync.pendingArrivals)
		s.fbzSync.mu.Unlock()
		if remaining == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("FBZ arrival worker did not finish")
}

func TestFBZArrivalWebhookReturnsWhileInventoryIsBlocked(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	req := fbzMovie("arrival", "processing", 42)
	req.MediaType, req.SeasonNumbers = "tv", []int{1}
	f.requests = []emby.FBZRequest{req}
	runFBZFixture(t, s, false)
	entered, canceled := make(chan struct{}), make(chan struct{})
	f.inventory = func(ctx context.Context, req emby.FBZRequest) ([]int, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}
	s.StartFBZRequestSync(context.Background())
	notifyEnabled := false
	notifySvc := notify.NewEngine(notify.Config{EnableLibraryNotify: &notifyEnabled}, notify.Dependencies{})
	t.Cleanup(func() { _ = notifySvc.Close(context.Background()) })
	notifySvc.AttachFBZRequestLibraryAdded(s.FBZRequestLibraryAdded)
	body := `{"specVersion":"1.0","event":"media.library.digest","metadata":{"kind":"episodes_digest",
		"tmdbId":42,"seriesTitle":"Fixture","seasonNumber":1,
		"dedupeKeys":["ep:tmdb:42:s1e1","ep:tmdb:42:s1e2"],"itemIds":["item1","item2"]}}`
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(body)).WithContext(ctx)
	httpReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	responded := make(chan struct{})
	go func() {
		notifySvc.Routes().ServeHTTP(rec, httpReq)
		close(responded)
	}()
	select {
	case <-responded:
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected webhook status %d: %s", rec.Code, rec.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("webhook blocked on FBZ inventory")
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("background reconciliation did not start")
	}

	select {
	case <-canceled:
		t.Fatal("reconciliation was canceled by the webhook request")
	default:
	}
	worker := &s.fbzSync
	worker.mu.Lock()
	pending := len(worker.pendingArrivals)
	worker.mu.Unlock()
	if pending != 1 {
		t.Fatalf("one digest should produce one in-flight arrival, got %d", pending)
	}
	s.FBZRequestLibraryAdded("tv", 42, "同一部剧")
	s.FBZRequestLibraryAdded("movie", 42, "另一个媒体类型")
	for id := int64(100); id < 300; id++ {
		s.FBZRequestLibraryAdded("tv", id, "")
	}
	worker.mu.Lock()
	pending, buffered := len(worker.pendingArrivals), len(worker.arrivals)
	_, containsMovie := worker.pendingArrivals[fbzLibraryArrival{mediaType: "movie", tmdbID: 42}]
	worker.mu.Unlock()
	if pending != fbzArrivalCapacity || buffered != fbzArrivalCapacity-1 || !containsMovie {
		t.Fatalf("queue bounds or media identity failed: pending=%d buffered=%d movie=%t", pending, buffered, containsMovie)
	}

	stopped := make(chan struct{})
	go func() {
		s.StopFBZRequestSync()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not cancel and join the FBZ arrival worker")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("FBZ inventory was not canceled at shutdown")
	}
	s.FBZRequestLibraryAdded("tv", 42, "")
	waitForFBZArrivals(t, s)
}

func TestFBZSyncIsolatesExistingAndPreviouslyLinkedPortalTickets(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("old-link", "pending", 1)}
	runFBZFixture(t, s, false)
	// Simulate a persisted link from the affected version and a normal quick-import ticket.
	if _, err := s.store.writer.ExecContext(ctx, `UPDATE media_requests SET fbz_native=0, status=4, title='Quick import' WHERE tmdb_id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.writer.ExecContext(ctx, `INSERT INTO media_requests(tmdb_id,title,status) VALUES (2,'Portal',4)`); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	for _, rawID := range []string{"1:0", strconv.FormatInt(fbzState(t, s, "old-link").MediaHubRequestID, 10)} {
		if _, err := s.adminUpdateRequestStatus(ctx, rawID, UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("ordinary portal approval wrote to FBZ: %v", f.calls)
	}
	if _, err := s.UpdateRequestStatus(ctx, "1:0", UpdateRequestStatusInput{Status: 4}); err != nil {
		t.Fatal(err)
	}
	f.requests[0].Status = "cancelled"
	f.requests = append(f.requests, fbzMovie("new-conflict", "processing", 2))
	f.inLibrary = true
	if run := runFBZFixture(t, s, false); run.Errors != 2 || !reflect.DeepEqual(f.calls, []string{"list"}) {
		t.Fatalf("conflicting ticket had side effects: run=%+v calls=%v", run, f.calls)
	}
	for i, title := range []string{"Quick import", "Portal"} {
		st := fbzState(t, s, f.requests[i].ID)
		ticket, err := s.store.getRequestByTarget(ctx, int64(i+1), 0, "")
		if err != nil || ticket.Status != 4 || ticket.Title != title || st.MediaHubRequestID != 0 || st.LastError != fbzTicketSourceConflict {
			t.Fatalf("ticket=%+v state=%+v err=%v", ticket, st, err)
		}
	}
}

func TestFBZSyncPreservesManualAdminStatusUntilTerminal(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("manual", "pending", 1)}
	runFBZFixture(t, s, false)
	router := chi.NewRouter()
	s.MountAdminRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/manage/requests/batch",
		strings.NewReader(`{"ids":["1:0"],"action":"manual"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("manual action status=%d body=%s", rec.Code, rec.Body)
	}
	s.AttachResourceRouter(&resources.MultiSourceRouter{Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
		t.Fatal("auto search ran after manual takeover")
		return nil, nil
	}}, nil)
	f.inLibrary = true
	for _, status := range []string{"pending", "approved", "processing", "fulfilled"} {
		f.requests[0].Status = status
		runFBZFixture(t, s, false)
		want := 4
		if status == "fulfilled" {
			want = RequestStatusCompleted
		}
		ticket, err := s.store.getRequestByTarget(ctx, 1, 0, "")
		if err != nil || ticket.Status != want {
			t.Fatalf("FBZ %s: ticket=%+v err=%v want status=%d", status, ticket, err, want)
		}
	}
	if !reflect.DeepEqual(f.calls, []string{"list", "list", "list", "list", "list"}) {
		t.Fatalf("manual takeover reached upstream automation: %v", f.calls)
	}
}

func TestFBZRequestSyncLifecycleAndWebhook(t *testing.T) {
	s, f, now := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("pending", "pending", 1), fbzMovie("approved", "approved", 2)}
	var searched, notices []string
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			searched = append(searched, "aiying")
			if q.MediaType != "movie" || q.TMDBID != 2 || q.Title != "Fixture" {
				t.Fatalf("unexpected search query %+v", q)
			}
			return nil, resources.NoMatch
		},
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			searched = append(searched, "hdhive")
			return []map[string]any{{"slug": "hive_fixture"}}, nil
		},
	}, nil)
	s.AttachFBZRequestSync(f, func(_ context.Context, item map[string]any) (map[string]any, error) {
		if item["slug"] != "hive_fixture" {
			t.Fatalf("wrong resource %v", item)
		}
		return map[string]any{"transferred": true, "target_cid": "42"}, nil
	}, nil, nil, func(_ context.Context, msg string) error { notices = append(notices, msg); return nil })

	run := runFBZFixture(t, s, false)
	if run.Synced != 2 || run.Transferred != 1 || !reflect.DeepEqual(searched, []string{"aiying", "hdhive"}) ||
		!reflect.DeepEqual(f.calls, []string{"list", "inventory approved", "processing approved"}) {
		t.Fatalf("run=%+v searches=%v FBZ calls=%v", run, searched, f.calls)
	}
	st := fbzState(t, s, "approved")
	stPending := fbzState(t, s, "pending")
	if stPending.LocalStatus != "synced" || stPending.Request.RequesterUsername != "<tester>" || stPending.ticketStatus() != 0 ||
		st.FBZStatus != "processing" || st.LocalStatus != "waiting_library" || st.MatchedProvider != "hdhive" ||
		st.TransferTarget != "42" || st.CooldownUntil != formatSQLiteTime(now.Add(6*time.Hour)) {
		t.Fatalf("pending=%+v approved=%+v", stPending, st)
	}
	ticket, err := s.store.getRequestByTarget(ctx, 2, 0, "")
	if err != nil || ticket.ID != st.MediaHubRequestID || ticket.Status != 7 || ticket.RequestedByName != "<tester>" ||
		ticket.Year != "2026" || ticket.PosterPath != st.Request.PosterURL {
		t.Fatalf("ticket=%+v err=%v", ticket, err)
	}

	runFBZFixture(t, s, false)
	if len(searched) != 2 || len(notices) != 1 {
		t.Fatalf("repeated during cooldown: search=%v notify=%v", searched, notices)
	}
	f.inLibrary = true
	s.StartFBZRequestSync(ctx)
	s.FBZRequestLibraryAdded("movie", 2, "Fixture")
	waitForFBZArrivals(t, s)
	if got := fbzState(t, s, "approved"); got.LocalStatus != "fulfilled" || got.FBZStatus != "fulfilled" ||
		len(searched) != 2 || len(notices) != 2 || !strings.HasPrefix(notices[1], "求片已入库：") {
		t.Fatalf("state=%+v searches=%v notices=%v", got, searched, notices)
	}
	f.requests[0].Status = "cancelled"
	runFBZFixture(t, s, false)
	if got := fbzState(t, s, "pending"); got.LocalStatus != "cancelled" || got.MediaHubRequestID != stPending.MediaHubRequestID {
		t.Fatalf("terminal convergence=%+v", got)
	}
}

func TestFBZRequestSyncRetriesAndInventoryFailClosed(t *testing.T) {
	s, f, now := newFBZSyncFixture(t)
	f.requests = []emby.FBZRequest{fbzMovie("tv", "approved", 7)}
	f.requests[0].MediaType, f.requests[0].SeasonNumbers = "tv", []int{3, 1, 3}
	var searches []int
	transfers := 0
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if q.MediaType != "tv" || !q.AllowPack {
				t.Fatalf("unexpected TV query: %+v", q)
			}
			searches = append(searches, q.Season)
			return []map[string]any{{"slug": "aiying:fixture"}}, nil
		},
	}, func(context.Context, string, bool) (map[string]any, error) {
		transfers++
		return map[string]any{"submitted": true}, nil
	})
	f.inventoryError = errors.New("secret token")
	if run := runFBZFixture(t, s, false); run.Errors != 1 || transfers != 0 {
		t.Fatalf("run=%+v transfers=%d", run, transfers)
	}
	if strings.Contains(fbzState(t, s, "tv").LastError, "secret") {
		t.Fatal("upstream error leaked")
	}
	f.inventoryError = nil
	runFBZFixture(t, s, false)
	*now = now.Add(7 * time.Hour)
	runFBZFixture(t, s, false)
	*now = now.Add(7 * time.Hour)
	run := runFBZFixture(t, s, false)
	st := fbzState(t, s, "tv")
	if !reflect.DeepEqual(searches, []int{1, 3, 1, 3}) || st.Attempts != 2 || st.LocalStatus != "manual_required" || run.Manual != 1 {
		t.Fatalf("run=%+v state=%+v searches=%v", run, st, searches)
	}
}

func TestFBZRequestSyncAlreadyInLibraryUsesNoSearch(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	f.requests = []emby.FBZRequest{fbzMovie("present", "approved", 7)}
	f.inLibrary = true
	s.AttachResourceRouter(&resources.MultiSourceRouter{Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
		t.Fatal("search called for an already available title")
		return nil, nil
	}}, nil)
	run := runFBZFixture(t, s, false)
	if run.Fulfilled != 1 || !reflect.DeepEqual(f.calls, []string{"list", "inventory present", "list", "fulfill present"}) {
		t.Fatalf("run=%+v calls=%v", run, f.calls)
	}
}

func TestFBZRequestSyncProviderLimitsAndDryRun(t *testing.T) {
	for _, reason := range []resources.Code{resources.QuotaExhausted, resources.MonthlyQuotaExhausted, resources.RateLimited, resources.Disabled, resources.NoMatch} {
		t.Run(string(reason), func(t *testing.T) {
			s, f, _ := newFBZSyncFixture(t)
			f.requests = []emby.FBZRequest{fbzMovie("a", "approved", 1), fbzMovie("b", "approved", 2)}
			searches := 0
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return "aiying_then_hdhive" },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					searches++
					return nil, reason
				},
				HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
					return nil, resources.Unauthorized
				},
			}, func(context.Context, string, bool) (map[string]any, error) {
				t.Fatal("unexpected transfer")
				return nil, nil
			})
			if run := runFBZFixture(t, s, true); !run.DryRun || run.Synced != 0 || searches != 0 || len(f.calls) != 0 {
				t.Fatalf("dry run had side effects: run=%+v searches=%d calls=%v", run, searches, f.calls)
			}
			if history, err := s.readFBZHistory(context.Background()); err != nil || len(history) != 0 {
				t.Fatalf("dry run persisted history: %v %v", history, err)
			}
			s.fbzSync.cloudDryRun = func(context.Context) bool { return true }
			if run := runFBZFixture(t, s, false); !run.DryRun || len(f.calls) != 0 {
				t.Fatalf("plugin dry run had side effects: run=%+v calls=%v", run, f.calls)
			}
			s.fbzSync.cloudDryRun = nil
			run := runFBZFixture(t, s, false)
			st := fbzState(t, s, "a")
			switch reason {
			case resources.QuotaExhausted, resources.MonthlyQuotaExhausted, resources.RateLimited:
				if run.Limit != string(reason) || searches != 1 || st.CooldownUntil != "" {
					t.Fatalf("run=%+v searches=%d state=%+v", run, searches, st)
				}
			case resources.Disabled:
				if run.NoResource != 0 || st.LocalStatus != "synced" || st.CooldownUntil != "" {
					t.Fatalf("disabled providers wrote cooldown: %+v %+v", run, st)
				}
			case resources.NoMatch:
				if run.NoResource != 2 || st.LocalStatus != "no_resource" || st.CooldownUntil == "" {
					t.Fatalf("missing backoff: %+v %+v", run, st)
				}
				runFBZFixture(t, s, false)
				if searches != 2 {
					t.Fatalf("searched again during no-resource cooldown: %d", searches)
				}
			}
		})
	}
}

func TestFBZRequestSyncFallsBackAndReconcilesDespiteLimits(t *testing.T) {
	for _, reason := range []resources.Code{resources.QuotaExhausted, resources.RateLimited, resources.Failed} {
		t.Run(string(reason), func(t *testing.T) {
			s, f, _ := newFBZSyncFixture(t)
			f.requests = []emby.FBZRequest{fbzMovie("a", "approved", 1), fbzMovie("b", "approved", 2)}
			var hiveLimit, arrived bool
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return "aiying_then_hdhive" },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					return nil, reason
				},
				HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
					if hiveLimit {
						return nil, resources.RateLimited
					}
					return []map[string]any{{"slug": "hive_fixture", "pan_type": "115"}}, nil
				},
			}, nil)
			s.AttachFBZRequestSync(f, func(context.Context, map[string]any) (map[string]any, error) {
				return map[string]any{"transferred": true}, nil
			}, nil, nil, nil)
			f.inventory = func(_ context.Context, req emby.FBZRequest) ([]int, error) {
				if req.ID == "b" && arrived {
					return nil, nil
				}
				return []int{0}, nil
			}
			if run := runFBZFixture(t, s, false); run.Limit != "" || run.Transferred != 2 {
				t.Fatal(run)
			}
			if st := fbzState(t, s, "b"); st.LocalStatus != "waiting_library" || st.MatchedProvider != resources.HDHive {
				t.Fatal(st)
			}
			// A new request hits limits before the existing waiting request's inventory check.
			f.requests[0] = fbzMovie("new", "approved", 3)
			hiveLimit, arrived = true, true
			if run := runFBZFixture(t, s, false); (run.Limit != "") != reason.IsThrottle() || run.Transferred != 0 || run.Fulfilled != 1 {
				t.Fatal(run)
			}
			if st := fbzState(t, s, "b"); st.LocalStatus != "fulfilled" {
				t.Fatal(st)
			}
		})
	}
}

func TestFBZRequestSyncPartialSearchCooldownMakesRoomForLaterRequests(t *testing.T) {
	for _, reason := range []resources.Code{resources.QuotaExhausted, resources.MonthlyQuotaExhausted, resources.Failed} {
		t.Run(string(reason), func(t *testing.T) {
			s, f, now := newFBZSyncFixture(t)
			ctx := context.Background()
			cfg, err := s.fbzConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cfg.MaxRequestsPerRun = 1
			if err := s.setKVJSON(ctx, fbzSyncConfigKey, cfg); err != nil {
				t.Fatal(err)
			}
			f.requests = []emby.FBZRequest{fbzMovie("first", "approved", 1), fbzMovie("later", "approved", 2)}
			var searched []int
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return "aiying_then_hdhive" },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					return nil, reason
				},
				HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
					searched = append(searched, q.TMDBID)
					if q.TMDBID == 1 {
						return nil, resources.NoMatch
					}
					return []map[string]any{{"slug": "hive_fixture", "pan_type": "115"}}, nil
				},
			}, nil)
			s.AttachFBZRequestSync(f, func(context.Context, map[string]any) (map[string]any, error) {
				return map[string]any{"transferred": true}, nil
			}, nil, nil, nil)

			deadline := now.Add(20 * time.Minute)
			if run := runFBZFixture(t, s, false); run.Eligible != 1 || run.Limit != "" || run.NoResource != 0 || !reflect.DeepEqual(searched, []int{1}) {
				t.Fatalf("first run=%+v searches=%v", run, searched)
			}
			if st := fbzState(t, s, "first"); st.CooldownUntil != formatSQLiteTime(deadline) || st.LocalStatus != "synced" || st.Attempts != 0 {
				t.Fatalf("partial search state=%+v", st)
			}

			*now = now.Add(2 * time.Minute)
			if run := runFBZFixture(t, s, false); run.Transferred != 1 || !reflect.DeepEqual(searched, []int{1, 2}) {
				t.Fatalf("second run=%+v searches=%v", run, searched)
			}
			if st := fbzState(t, s, "later"); st.LocalStatus != "waiting_library" || st.MatchedProvider != resources.HDHive {
				t.Fatalf("later request state=%+v", st)
			}

			*now = deadline.Add(-time.Second)
			if run := runFBZFixture(t, s, false); run.Eligible != 0 || len(searched) != 2 {
				t.Fatalf("searched during cooldown: run=%+v searches=%v", run, searched)
			}
			*now = deadline
			if run := runFBZFixture(t, s, false); run.Eligible != 1 || !reflect.DeepEqual(searched, []int{1, 2, 1}) {
				t.Fatalf("did not retry after cooldown: run=%+v searches=%v", run, searched)
			}
		})
	}
}

func TestFBZRequestSyncManualAdminAndFailedWrite(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	f.requests = []emby.FBZRequest{fbzMovie("one", "pending", 1), fbzMovie("two", "pending", 2)}
	runFBZFixture(t, s, false)
	s.principalResolver = func(*http.Request) (*auth.Principal, bool) {
		return &auth.Principal{UserID: "admin", Role: "admin"}, true
	}
	router := chi.NewRouter()
	s.MountAdminRoutes(router)
	batch := func(body string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/manage/requests/batch", strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("batch %s: status=%d body=%s", body, rec.Code, rec.Body)
		}
	}
	batch(`{"ids":["1:0"],"action":"approve"}`, http.StatusOK)
	batch(`{"ids":["2:0"],"action":"reject","reject_reason":"reason"}`, http.StatusOK)
	batch(`{"ids":["1:0"],"action":"finish"}`, http.StatusOK)
	if !reflect.DeepEqual(f.calls, []string{"list", "list", "approve one", "list", "reject two", "list", "fulfill one"}) ||
		fbzState(t, s, "one").LocalStatus != "fulfilled" || fbzState(t, s, "two").LocalStatus != "rejected" {
		t.Fatalf("admin actions not mirrored: %v", f.calls)
	}
	f.requests = append(f.requests, fbzMovie("three", "pending", 3))
	runFBZFixture(t, s, false)
	f.mutationError = &emby.APIError{StatusCode: 404, Message: "secret-token"}
	batch(`{"ids":["3:0"],"action":"approve"}`, http.StatusConflict)
	got := fbzState(t, s, "three")
	if got.FBZStatus != "pending" || !strings.Contains(got.LastError, "404") || strings.Contains(got.LastError, "secret") {
		t.Fatalf("bad error record: %+v", got)
	}
	f.requests[2].Status = "approved"
	batch(`{"ids":["3:0"],"action":"reject","reject_reason":"reason"}`, http.StatusConflict)
	f.inLibrary = true
	if run := runFBZFixture(t, s, false); run.Fulfilled != 0 || run.Eligible != 0 {
		t.Fatalf("automation ran despite a pending admin rejection: %+v", run)
	}
	if got := fbzState(t, s, "three"); got.AdminIntent != "rejected" || got.ticketStatus() != RequestStatusApproved {
		t.Fatalf("did not retain manual intent: %+v", got)
	}
}

func TestFBZRequestSyncTryLockAndStop(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	f.busy = make(chan struct{})
	ctx := context.Background()
	s.StartFBZRequestSync(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := s.runFBZSync(ctx, false, "manual", fbzLibraryArrival{})
		done <- err
	}()
	select {
	case <-f.busy:
	case <-time.After(5 * time.Second):
		t.Fatal("sync did not enter fake FBZ list")
	}
	if _, err := s.runFBZSync(ctx, true, "manual", fbzLibraryArrival{}); !errors.Is(err, errFBZSyncBusy) {
		t.Fatalf("reentrant run err=%v", err)
	}
	stopped := make(chan struct{})
	go func() {
		s.StopFBZRequestSync()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("sync did not cancel and stop")
	}
	if err := <-done; err == nil {
		t.Fatal("stopped run reported success")
	}
	if _, err := s.runFBZSync(ctx, false, "manual", fbzLibraryArrival{}); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("run after stop err=%v", err)
	}
}

func TestFBZRequestSyncDoesNotResubmitAfterUncertainTransferOrWriteback(t *testing.T) {
	for _, writebackFailure := range []bool{true, false} {
		name := "uncertain transfer"
		if writebackFailure {
			name = "failed processing writeback"
		}
		t.Run(name, func(t *testing.T) {
			s, f, _ := newFBZSyncFixture(t)
			f.requests = []emby.FBZRequest{fbzMovie("receipt", "approved", 1)}
			searches := 0
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return "aiying_only" },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					searches++
					return []map[string]any{{"slug": "aiying:fixture"}}, nil
				},
			}, func(context.Context, string, bool) (map[string]any, error) {
				if writebackFailure {
					return map[string]any{"transferred": true, "target_cid": "123"}, nil
				}
				return nil, errors.New("lost response")
			})
			if writebackFailure {
				f.mutationError = errors.New("writeback failed")
			}
			runFBZFixture(t, s, false)
			f.mutationError = nil
			runFBZFixture(t, s, false)
			st := fbzState(t, s, "receipt")
			if searches != 1 {
				t.Fatalf("resubmitted after ambiguous outcome: searches=%d state=%+v", searches, st)
			}
			if writebackFailure && (st.FBZStatus != "processing" || st.LocalStatus != "waiting_library" || st.TransferTarget != "123") {
				t.Fatalf("failed to retry the state write independently: %+v", st)
			}
			if !writebackFailure && (st.LocalStatus != "manual_required" || st.FBZStatus != "approved") {
				t.Fatalf("failed to hold ambiguous transfer: %+v", st)
			}
		})
	}
}

func TestFBZRequestSyncHistoryIsBounded(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()
	for i := range 105 {
		if err := s.appendFBZHistory(ctx, fbzSyncRun{Started: now.Add(time.Duration(i) * time.Minute), Synced: i}); err != nil {
			t.Fatal(err)
		}
	}
	history, err := s.readFBZHistory(ctx)
	if err != nil || len(history) != 100 || history[0].Synced != 104 || history[99].Synced != 5 {
		t.Fatalf("unexpected retained history length=%d err=%v", len(history), err)
	}
}

func TestFBZAdminCompletionFailureKeepsWorkVisibleAndRetryable(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("finish", "processing", 1)}
	runFBZFixture(t, s, false)
	f.mutationError = errors.New("upstream unavailable")
	input := UpdateRequestStatusInput{Status: RequestStatusCompleted}
	if _, err := s.adminUpdateRequestStatus(ctx, "1:0", input); !errors.Is(err, errFBZMirror) {
		t.Fatalf("expected retryable failure, got %v", err)
	}
	runFBZFixture(t, s, false)
	ticket, err := s.store.getRequestByTarget(ctx, 1, 0, "")
	if err != nil || ticket.Status != 7 {
		t.Fatalf("unconfirmed completion hid active ticket: ticket=%+v err=%v", ticket, err)
	}
	items := []MediaRequest{*ticket}
	s.annotateFBZRequests(ctx, items)
	if badges := items[0].FBZRequests; len(badges) != 1 || badges[0].AdminIntent != "fulfilled" {
		t.Fatalf("missing retry action: %+v", badges)
	}
	f.mutationError = nil
	updated, err := s.adminUpdateRequestStatus(ctx, "1:0", input)
	if err != nil || updated.Status != RequestStatusCompleted || fbzState(t, s, "finish").AdminIntent != "" {
		t.Fatalf("retry failed: updated=%+v err=%v", updated, err)
	}
}

func TestFBZSyncStatusBoundsItemsAndKeepsTotal(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	for i := 1; i <= 205; i++ {
		f.requests = append(f.requests, fbzMovie(strconv.Itoa(i), "pending", int64(i)))
	}
	runFBZFixture(t, s, false)
	rec := httptest.NewRecorder()
	s.handleFBZSyncStatus(rec, httptest.NewRequest(http.MethodGet, "/api/manage/requests/fbz-sync/status", nil))
	var response struct {
		Total int
		Items []fbzRequestState
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil ||
		response.Total != 205 || len(response.Items) != 200 {
		t.Fatalf("status=%d total=%d count=%d", rec.Code, response.Total, len(response.Items))
	}
}

func TestFBZManualApproveMirrorsWhenSyncDisabledAndEnqueuesAutoDispatch(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("minotaur", "pending", 1316375)}
	runFBZFixture(t, s, false)

	// Turn off periodic background FBZ sync to reproduce production state.
	cfg, err := s.fbzConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = false
	if err := s.setKVJSON(ctx, fbzSyncConfigKey, cfg); err != nil {
		t.Fatal(err)
	}

	s.principalResolver = func(*http.Request) (*auth.Principal, bool) {
		return &auth.Principal{UserID: "admin", Role: "admin"}, true
	}
	router := chi.NewRouter()
	s.MountAdminRoutes(router)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/manage/requests/batch",
		strings.NewReader(`{"items":[{"tmdb_id":1316375,"season":0}],"action":"approve"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	if !reflect.DeepEqual(f.calls, []string{"list", "list", "approve minotaur"}) {
		t.Fatalf("expected FBZ approve mirror even when periodic sync is disabled, got calls=%v", f.calls)
	}
	st := fbzState(t, s, "minotaur")
	if st.FBZStatus != "approved" || st.LocalStatus != "synced" {
		t.Fatalf("expected fbz_status=approved local_status=synced, got %+v", st)
	}
	job, found := s.findLatestAutoJob(ctx, 1316375, 0)
	if !found || job.Status != "queued" {
		t.Fatalf("expected queued auto-dispatch job after manual FBZ approve, found=%v job=%+v", found, job)
	}
	if anyToString(job.Details["source"]) != "admin_approve" || anyToString(job.Details["mode"]) != "" {
		t.Fatalf("expected source=admin_approve and default cloud-first mode, got details=%+v", job.Details)
	}
}

func TestFBZAdminUpdateSkipsFulfillWhenLiveStatusAlreadyFulfilled(t *testing.T) {
	s, f, now := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{
		fbzMovie("leon", "processing", 101),
		fbzMovie("still-active", "approved", 102),
		fbzMovie("already-done-reject", "pending", 103),
	}
	runFBZFixture(t, s, false)

	// Mark stale local fields to verify convergence clears them cleanly.
	if _, err := s.store.writer.ExecContext(ctx,
		`UPDATE fbz_request_sync_state SET admin_intent='fulfilled', cooldown_until=?, last_error='stale' WHERE fbz_request_id='leon'`,
		formatSQLiteTime(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	// Simulate FBZ native fulfill_hook.rs auto-fulfilling "leon" and "already-done-reject"
	// while MediaHub local cache still holds processing/pending.
	f.requests[0].Status = "fulfilled"
	f.requests[0].AdminNote = "媒体已入库，系统自动完成"
	f.requests[2].Status = "fulfilled"
	f.calls = nil

	// 1. RequestStatusCompleted on already-fulfilled FBZ ticket must NOT call FulfillFBZRequest.
	updated, err := s.adminUpdateRequestStatus(ctx, "101:0", UpdateRequestStatusInput{Status: RequestStatusCompleted})
	if err != nil || updated == nil || updated.Status != RequestStatusCompleted {
		t.Fatalf("expected converged completed ticket, updated=%+v err=%v", updated, err)
	}
	stLeon := fbzState(t, s, "leon")
	if stLeon.FBZStatus != "fulfilled" || stLeon.LocalStatus != "fulfilled" ||
		stLeon.AdminIntent != "" || stLeon.CooldownUntil != "" || stLeon.LastError != "" {
		t.Fatalf("leon did not converge cleanly: %+v", stLeon)
	}
	if !reflect.DeepEqual(f.calls, []string{"list"}) {
		t.Fatalf("expected only live status check without FulfillFBZRequest, got calls=%v", f.calls)
	}

	// 2. RequestStatusRejected / RequestStatusApproved must NOT overwrite an already-fulfilled FBZ ticket.
	f.calls = nil
	updated3, err := s.adminUpdateRequestStatus(ctx, "103:0", UpdateRequestStatusInput{Status: RequestStatusRejected, RejectReason: "dup"})
	if err != nil || updated3 == nil || updated3.Status != RequestStatusCompleted {
		t.Fatalf("expected ticket 103 to converge to completed, updated=%+v err=%v", updated3, err)
	}
	if st3 := fbzState(t, s, "already-done-reject"); st3.FBZStatus != "fulfilled" || st3.LocalStatus != "fulfilled" {
		t.Fatalf("ticket 103 did not converge to fulfilled: %+v", st3)
	}
	if !reflect.DeepEqual(f.calls, []string{"list"}) {
		t.Fatalf("expected no reject call on fulfilled FBZ ticket, got calls=%v", f.calls)
	}

	// 3. RequestStatusCompleted on still-active FBZ ticket MUST still call FulfillFBZRequest.
	f.calls = nil
	updated2, err := s.adminUpdateRequestStatus(ctx, "102:0", UpdateRequestStatusInput{Status: RequestStatusCompleted})
	if err != nil || updated2 == nil || updated2.Status != RequestStatusCompleted {
		t.Fatalf("expected active ticket to fulfill, updated=%+v err=%v", updated2, err)
	}
	if !reflect.DeepEqual(f.calls, []string{"list", "fulfill still-active"}) {
		t.Fatalf("expected list + fulfill for active ticket, got calls=%v", f.calls)
	}
}

func TestFBZAdminUpdateFailsClosedWhenLiveStatusLookupFails(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("fail-closed", "processing", 201)}
	runFBZFixture(t, s, false)

	f.calls = nil
	f.listError = errors.New("fbz timeout")
	if _, err := s.adminUpdateRequestStatus(ctx, "201:0", UpdateRequestStatusInput{Status: RequestStatusCompleted}); !errors.Is(err, errFBZMirror) {
		t.Fatalf("expected errFBZMirror when live status check fails, got %v", err)
	}
	if !reflect.DeepEqual(f.calls, []string{"list"}) {
		t.Fatalf("expected fail-closed without calling FulfillFBZRequest, got calls=%v", f.calls)
	}
	if st := fbzState(t, s, "fail-closed"); st.FBZStatus != "processing" || st.LastError == "" {
		t.Fatalf("expected error recorded and status preserved, got %+v", st)
	}
}

func TestFBZWebhookAndPeriodicFulfillSkipWhenLiveStatusAlreadyFulfilled(t *testing.T) {
	t.Run("webhook arrival skips duplicate fulfill and notice", func(t *testing.T) {
		s, f, _ := newFBZSyncFixture(t)
		ctx := context.Background()
		var notices []string
		s.AttachFBZRequestSync(f, nil, nil, nil, func(_ context.Context, msg string) error {
			notices = append(notices, msg)
			return nil
		})
		f.requests = []emby.FBZRequest{
			fbzMovie("wh-auto-done", "processing", 301),
			fbzMovie("wh-auto-done-2", "processing", 301),
		}
		runFBZFixture(t, s, false)

		// FBZ native fulfill_hook already marked both tickets fulfilled before webhook arrived.
		f.requests[0].Status = "fulfilled"
		f.requests[1].Status = "fulfilled"
		f.inLibrary = true
		f.calls = nil

		run, err := s.runFBZSync(ctx, false, "webhook", fbzLibraryArrival{mediaType: "movie", tmdbID: 301})
		if err != nil {
			t.Fatalf("webhook run failed: %v", err)
		}
		if run.Fulfilled != 0 || run.Synced != 2 || run.Errors != 0 {
			t.Fatalf("unexpected webhook run stats: %+v", run)
		}
		if len(notices) != 0 {
			t.Fatalf("unexpected duplicate MediaHub notice when FBZ already fulfilled: %v", notices)
		}
		// Only one shared ListFBZRequests call for both tickets in the same webhook run, zero FulfillFBZRequest.
		if !reflect.DeepEqual(f.calls, []string{"inventory wh-auto-done", "list", "inventory wh-auto-done-2"}) {
			t.Fatalf("unexpected FBZ calls: %v", f.calls)
		}
		for _, id := range []string{"wh-auto-done", "wh-auto-done-2"} {
			st := fbzState(t, s, id)
			if st.FBZStatus != "fulfilled" || st.LocalStatus != "fulfilled" || st.CooldownUntil != "" || st.LastError != "" {
				t.Fatalf("ticket %s did not converge: %+v", id, st)
			}
		}
		ticket, err := s.store.getRequestByTarget(ctx, 301, 0, "")
		if err != nil || ticket.Status != RequestStatusCompleted {
			t.Fatalf("media_requests ticket did not converge: ticket=%+v err=%v", ticket, err)
		}
	})

	t.Run("periodic sync race skips duplicate fulfill when FBZ auto-fulfills before fulfillFBZ", func(t *testing.T) {
		s, f, _ := newFBZSyncFixture(t)
		var notices []string
		s.AttachFBZRequestSync(f, nil, nil, nil, func(_ context.Context, msg string) error {
			notices = append(notices, msg)
			return nil
		})
		f.requests = []emby.FBZRequest{fbzMovie("race", "processing", 302)}
		// Simulate the exact race window: initial ListFBZRequests saw "processing",
		// then FBZ ingests the movie & auto-fulfills before FBZRequestMissingSeasons returns empty.
		f.inventory = func(_ context.Context, _ emby.FBZRequest) ([]int, error) {
			f.requests[0].Status = "fulfilled"
			return nil, nil
		}

		run := runFBZFixture(t, s, false)
		if run.Fulfilled != 0 || run.Errors != 0 {
			t.Fatalf("expected race to converge without duplicate fulfill: %+v", run)
		}
		if len(notices) != 0 {
			t.Fatalf("unexpected notice for already-fulfilled race ticket: %v", notices)
		}
		if !reflect.DeepEqual(f.calls, []string{"list", "inventory race", "list"}) {
			t.Fatalf("expected second live check without FulfillFBZRequest, got calls=%v", f.calls)
		}
		if st := fbzState(t, s, "race"); st.FBZStatus != "fulfilled" || st.LocalStatus != "fulfilled" {
			t.Fatalf("race ticket did not converge: %+v", st)
		}
	})

	t.Run("webhook library reconcile path skips duplicate FulfillFBZRequest", func(t *testing.T) {
		s, f, _ := newFBZSyncFixture(t)
		ctx := context.Background()
		s.emby = &stubLibraryEmby{
			found: map[int64]LibraryLink{
				303: {TMDBID: 303, MediaType: "movie", ItemID: "item-303", Title: "Fixture", Exists: true},
			},
		}
		f.requests = []emby.FBZRequest{fbzMovie("leon-e2e", "processing", 303)}
		runFBZFixture(t, s, false)

		// FBZ native fulfill_hook already marked it fulfilled; now arrival webhook hits MediaHub.
		f.requests[0].Status = "fulfilled"
		f.inLibrary = true
		f.calls = nil

		s.StartFBZRequestSync(ctx)
		s.FBZRequestLibraryAdded("movie", 303, "Fixture")
		waitForFBZArrivals(t, s)

		if !reflect.DeepEqual(f.calls, []string{"list"}) {
			t.Fatalf("expected single live status check without FulfillFBZRequest or extra webhook check, got calls=%v", f.calls)
		}
		st := fbzState(t, s, "leon-e2e")
		if st.FBZStatus != "fulfilled" || st.LocalStatus != "fulfilled" {
			t.Fatalf("e2e arrival ticket did not converge: %+v", st)
		}
	})
}

func TestFBZRequestSyncInsufficientPointsSkipsPaidAllowsFreeAndAvoidsManual(t *testing.T) {
	s, f, now := newFBZSyncFixture(t)
	f.requests = []emby.FBZRequest{
		fbzMovie("paid-then-free", "approved", 101),
		fbzMovie("paid-only", "approved", 102),
	}
	var attempted []string
	var notices []string
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if q.TMDBID == 101 {
				return []map[string]any{
					{"slug": "paid-1", "pan_type": "115", "unlock_points": 4, "unlock_points_known": true},
					{"slug": "paid-2", "pan_type": "115", "unlock_points": 8, "unlock_points_known": true},
					{"slug": "unknown-1", "pan_type": "115", "unlock_points": 0, "unlock_points_known": false},
					{"slug": "free-1", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
				}, nil
			}
			return []map[string]any{
				{"slug": "paid-3", "pan_type": "115", "unlock_points": 5, "unlock_points_known": true},
			}, nil
		},
	}, nil)
	allowRetry := false
	s.AttachFBZRequestSync(f, func(_ context.Context, item map[string]any) (map[string]any, error) {
		slug, _ := item["slug"].(string)
		attempted = append(attempted, slug)
		if slug == "paid-1" || (allowRetry && slug == "paid-3") {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		if slug == "free-1" {
			return map[string]any{"transferred": true, "target_cid": "42"}, nil
		}
		t.Fatalf("unexpected paid transfer attempt for %q", slug)
		return nil, nil
	}, nil, nil, func(_ context.Context, msg string) error {
		notices = append(notices, msg)
		return nil
	})

	run := runFBZFixture(t, s, false)
	if run.Transferred != 1 || run.Manual != 0 || run.Limit != "" ||
		run.ProviderIssues[resources.HDHive] != resources.InsufficientPoints {
		t.Fatalf("unexpected run=%+v", run)
	}
	if !reflect.DeepEqual(attempted, []string{"paid-1", "free-1"}) {
		t.Fatalf("attempted=%v want [paid-1 free-1]", attempted)
	}
	stFree := fbzState(t, s, "paid-then-free")
	if stFree.LocalStatus != "waiting_library" || stFree.MatchedProvider != resources.HDHive {
		t.Fatalf("paid-then-free state=%+v", stFree)
	}
	stPaid := fbzState(t, s, "paid-only")
	if stPaid.LocalStatus == "manual_required" || stPaid.LocalStatus == "processing" ||
		stPaid.LastError != "影巢积分不足，已跳过付费资源" ||
		stPaid.CooldownUntil != formatSQLiteTime(now.Add(4*time.Hour)) {
		t.Fatalf("paid-only state=%+v", stPaid)
	}
	for _, msg := range notices {
		if strings.Contains(msg, "需人工处理") {
			t.Fatalf("insufficient points triggered manual-required notice: %q", msg)
		}
	}

	// During the 4h cooldown, paid-only must not be re-searched.
	*now = now.Add(2 * time.Hour)
	run2 := runFBZFixture(t, s, false)
	if run2.Eligible != 0 || run2.Manual != 0 {
		t.Fatalf("paid-only was retried during cooldown: %+v", run2)
	}
	// After 4h cooldown expires, paid-only becomes eligible again and still avoids manual_required.
	allowRetry = true
	*now = now.Add(2*time.Hour + time.Minute)
	run3 := runFBZFixture(t, s, false)
	if run3.Eligible != 1 || run3.Manual != 0 || !reflect.DeepEqual(attempted, []string{"paid-1", "free-1", "paid-3"}) {
		t.Fatalf("paid-only did not cleanly retry after cooldown: run=%+v attempted=%v", run3, attempted)
	}
}

func TestFBZRequestSyncFreeCandidateTransientFailureUsesShortCooldown(t *testing.T) {
	t.Run("free candidate rate limited keeps 20m retry cooldown", func(t *testing.T) {
		s, f, now := newFBZSyncFixture(t)
		f.requests = []emby.FBZRequest{fbzMovie("free-ratelimited", "approved", 201)}
		freeRateLimited := true
		var attempted []string
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "hdhive_then_aiying" },
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{
					{"slug": "paid-1", "pan_type": "115", "unlock_points": 4, "unlock_points_known": true},
					{"slug": "free-1", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
				}, nil
			},
			Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.NoMatch
			},
		}, nil)
		s.AttachFBZRequestSync(f, func(_ context.Context, item map[string]any) (map[string]any, error) {
			slug, _ := item["slug"].(string)
			attempted = append(attempted, slug)
			if slug == "paid-1" {
				return nil, resources.ErrHDHiveInsufficientPoints
			}
			if freeRateLimited {
				return nil, resources.RateLimited
			}
			return map[string]any{"transferred": true, "target_cid": "42"}, nil
		}, nil, nil, nil)

		run := runFBZFixture(t, s, false)
		if run.Transferred != 0 || run.Manual != 0 || run.Limit != "" ||
			run.ProviderIssues[resources.HDHive] != resources.RateLimited {
			t.Fatalf("unexpected run=%+v", run)
		}
		st := fbzState(t, s, "free-ratelimited")
		wantDeadline := formatSQLiteTime(now.Add(fbzPartialSearchCooldown))
		if st.LocalStatus == "manual_required" || st.CooldownUntil != wantDeadline || st.LastError != "部分资源源暂不可用，稍后重试" {
			t.Fatalf("expected 20m short cooldown (%s), got state=%+v", wantDeadline, st)
		}

		// After 20m short cooldown expires, retry succeeds on free-1 without waiting 4 hours.
		freeRateLimited = false
		*now = now.Add(fbzPartialSearchCooldown)
		run2 := runFBZFixture(t, s, false)
		if run2.Transferred != 1 || run2.Manual != 0 {
			t.Fatalf("expected transfer after 20m short cooldown, got run=%+v", run2)
		}
		if st2 := fbzState(t, s, "free-ratelimited"); st2.LocalStatus != "waiting_library" {
			t.Fatalf("expected waiting_library after retry, got %+v", st2)
		}
	})

	t.Run("free candidate not started keeps 20m retry cooldown", func(t *testing.T) {
		s, f, now := newFBZSyncFixture(t)
		f.requests = []emby.FBZRequest{fbzMovie("free-not-started", "approved", 202)}
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "hdhive_only" },
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{
					{"slug": "paid-1", "pan_type": "115", "unlock_points": 4, "unlock_points_known": true},
					{"slug": "free-1", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
				}, nil
			},
		}, nil)
		s.AttachFBZRequestSync(f, func(_ context.Context, item map[string]any) (map[string]any, error) {
			if item["slug"] == "paid-1" {
				return nil, resources.ErrHDHiveInsufficientPoints
			}
			return nil, resources.ErrTransferNotStarted
		}, nil, nil, nil)

		run := runFBZFixture(t, s, false)
		if run.Transferred != 0 || run.Manual != 0 || run.Limit != "" {
			t.Fatalf("unexpected run=%+v", run)
		}
		st := fbzState(t, s, "free-not-started")
		wantDeadline := formatSQLiteTime(now.Add(fbzPartialSearchCooldown))
		if st.LocalStatus == "manual_required" || st.CooldownUntil != wantDeadline || st.LastError != "部分资源源暂不可用，稍后重试" {
			t.Fatalf("expected 20m short cooldown (%s), got state=%+v", wantDeadline, st)
		}
	})

	for _, tc := range []struct {
		name  string
		order string
	}{
		{"hdhive_only free candidate rate limited sets 20m cooldown", "hdhive_only"},
		{"aiying monthly locked + hdhive free rate limited sets 20m cooldown", "hdhive_then_aiying"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, now := newFBZSyncFixture(t)
			f.requests = []emby.FBZRequest{fbzMovie("free-rl-locked", "approved", 203)}
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return tc.order },
				HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
					return []map[string]any{
						{"slug": "paid-1", "pan_type": "115", "unlock_points": 4, "unlock_points_known": true},
						{"slug": "free-1", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
					}, nil
				},
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					return nil, resources.MonthlyQuotaExhausted
				},
			}, nil)
			s.AttachFBZRequestSync(f, func(_ context.Context, item map[string]any) (map[string]any, error) {
				if item["slug"] == "paid-1" {
					return nil, resources.ErrHDHiveInsufficientPoints
				}
				return nil, resources.RateLimited
			}, nil, nil, nil)

			run := runFBZFixture(t, s, false)
			if run.Manual != 0 || run.Limit != string(resources.RateLimited) {
				t.Fatalf("unexpected run=%+v", run)
			}
			st := fbzState(t, s, "free-rl-locked")
			wantDeadline := formatSQLiteTime(now.Add(fbzPartialSearchCooldown))
			if st.LocalStatus == "manual_required" || st.CooldownUntil != wantDeadline {
				t.Fatalf("expected 20m short cooldown (%s), got state=%+v", wantDeadline, st)
			}
		})
	}

	t.Run("untyped post-submission error mentioning insufficient points keeps manual_required", func(t *testing.T) {
		s, f, _ := newFBZSyncFixture(t)
		f.requests = []emby.FBZRequest{fbzMovie("post-submit-err", "approved", 204)}
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "hdhive_only" },
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{{"slug": "free-1", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true}}, nil
			},
		}, nil)
		s.AttachFBZRequestSync(f, func(context.Context, map[string]any) (map[string]any, error) {
			return nil, errors.New("115 转存回执异常：余额不足 HTTP 402")
		}, nil, nil, nil)

		run := runFBZFixture(t, s, false)
		if run.Manual != 1 {
			t.Fatalf("untyped post-submission error must flag manual_required, got run=%+v", run)
		}
		if st := fbzState(t, s, "post-submit-err"); st.LocalStatus != "manual_required" {
			t.Fatalf("expected manual_required, got state=%+v", st)
		}
	})
}

func TestFBZMultiSeasonPreservesWaitingCooldownWhenLaterSeasonRateLimited(t *testing.T) {
	s, f, now := newFBZSyncFixture(t)
	req := emby.FBZRequest{
		ID:        "multi-season-rl",
		Status:    "approved",
		MediaType: "tv",
		Title:     "MultiShow",
		TMDBID:    9988,
	}
	f.requests = []emby.FBZRequest{req}
	f.inventory = func(context.Context, emby.FBZRequest) ([]int, error) {
		return []int{1, 2}, nil
	}
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if q.Season == 1 {
				return []map[string]any{{"slug": "s1-free", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true}}, nil
			}
			return []map[string]any{
				{"slug": "s2-paid", "pan_type": "115", "unlock_points": 5, "unlock_points_known": true},
				{"slug": "s2-free", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
			}, nil
		},
	}, nil)
	s.AttachFBZRequestSync(f, func(_ context.Context, item map[string]any) (map[string]any, error) {
		switch item["slug"] {
		case "s1-free":
			return map[string]any{"transferred": true}, nil
		case "s2-paid":
			return nil, resources.ErrHDHiveInsufficientPoints
		default:
			return nil, resources.RateLimited
		}
	}, nil, nil, nil)

	run := runFBZFixture(t, s, false)
	if run.Transferred != 1 || run.Limit != string(resources.RateLimited) {
		t.Fatalf("unexpected run=%+v", run)
	}
	st := fbzState(t, s, "multi-season-rl")
	cfg, err := s.fbzConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantWaitDeadline := formatSQLiteTime(now.Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour))
	if st.LocalStatus != "waiting_library" || st.CooldownUntil != wantWaitDeadline {
		t.Fatalf("expected waiting_library with full WaitingCooldownHours (%s), got state=%+v", wantWaitDeadline, st)
	}
}

func TestFBZRequestWebhookTriggersImmediateSyncWithoutPeriodicPolling(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	// Explicitly disable legacy periodic polling flag to verify webhook works without it.
	cfg, err := s.fbzConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = false
	if err := s.setKVJSON(ctx, fbzSyncConfigKey, cfg); err != nil {
		t.Fatal(err)
	}
	f.requests = []emby.FBZRequest{fbzMovie("webhook-req-1", "pending", 279405)}

	notifyEnabled := false
	notifySvc := notify.NewEngine(notify.Config{EnableLibraryNotify: &notifyEnabled}, notify.Dependencies{})
	notifySvc.AttachFBZRequestEvent(s.FBZRequestWebhookEvent)

	s.StartFBZRequestSync(ctx)
	defer s.StopFBZRequestSync()

	body := `{"event":"hosting.request.created","title":"新求片工单","metadata":{"tmdbId":279405,"title":"心诉"}}`
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(body))
	httpReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r := chi.NewRouter()
	notifySvc.MountWebhookRoute(r)
	r.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		states, _ := s.readFBZRequests(ctx, "WHERE fbz_request_id='webhook-req-1'")
		if len(states) == 1 && states[0].MediaHubRequestID > 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for hosting.request.created webhook to import FBZ request into MediaHub")
}

func TestFBZRequestWebhookSuppressesSelfEcho(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()
	f.requests = []emby.FBZRequest{fbzMovie("echo-req-1", "fulfilled", 7777)}

	s.StartFBZRequestSync(ctx)
	defer s.StopFBZRequestSync()

	// Record a self-initiated fulfill mutation; matching webhook echo must be suppressed.
	s.recordFBZSelfMutation("echo-req-1", "fulfilled")
	f.calls = nil
	s.FBZRequestWebhookEvent("hosting.request.fulfilled", "echo-req-1", 7777, "EchoTest")
	time.Sleep(80 * time.Millisecond)
	if len(f.calls) != 0 {
		t.Fatalf("expected self-echo webhook to be suppressed, got FBZ calls=%v", f.calls)
	}
}

func TestFBZRequestSyncHandsOffOrCoolsDownWhenPrimaryProviderUnavailable(t *testing.T) {
	t.Run("hands off to multi-source auto-dispatcher when HDHive fails and Aiying disabled", func(t *testing.T) {
		s, f, _ := newFBZSyncFixture(t)
		ctx := context.Background()
		f.requests = []emby.FBZRequest{fbzMovie("cms-down-handoff", "approved", 279405)}
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "hdhive_then_aiying" },
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.Failed
			},
			Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.Disabled
			},
		}, nil)
		s.AttachAutoDispatcher(AutoDispatchDeps{
			PushMoviePilot: func(context.Context, string, int64, string, string, int) (string, error) {
				return "mp ok", nil
			},
		})

		run := runFBZFixture(t, s, false)
		if run.Errors != 0 {
			t.Fatalf("unexpected run errors: %+v", run)
		}
		st := fbzState(t, s, "cms-down-handoff")
		if st.CooldownUntil == "" || !strings.Contains(st.LastError, "已转交多源自动接单") {
			t.Fatalf("expected handoff to auto-dispatch with cooldown, got state=%+v", st)
		}
		job, found := s.findLatestAutoJob(ctx, 279405, 0)
		if !found || job.Status != "queued" {
			t.Fatalf("expected queued auto-dispatch job, found=%v job=%+v", found, job)
		}
	})

	t.Run("sets short retry cooldown when auto-dispatcher is not wired", func(t *testing.T) {
		s, f, now := newFBZSyncFixture(t)
		f.requests = []emby.FBZRequest{fbzMovie("cms-down-cooldown", "approved", 279406)}
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "hdhive_then_aiying" },
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.Failed
			},
			Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.Disabled
			},
		}, nil)

		_ = runFBZFixture(t, s, false)
		st := fbzState(t, s, "cms-down-cooldown")
		wantDeadline := formatSQLiteTime(now.Add(fbzPartialSearchCooldown))
		if st.CooldownUntil != wantDeadline || st.LastError != "部分资源源暂不可用，稍后重试" {
			t.Fatalf("expected 20m retry cooldown (%s), got state=%+v", wantDeadline, st)
		}
	})
}

func TestP1_3_RequestResetDeleteCompleteRollbackAndOrphanCleanup(t *testing.T) {
	ctx := context.Background()
	s, f, _ := newFBZSyncFixture(t)
	subscriptions := subscription.NewService(subscription.WithDB(s.store.reader, s.store.writer))
	if err := subscriptions.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	s.AttachSubscriptionRequests(subscriptions)

	// Helper to assert subscription is unlinked & paused.
	assertUnlinked := func(t *testing.T, tmdbID int64, mediaType string, season int, ref string) {
		t.Helper()
		if s.subscriptionOwnsRequest(ctx, tmdbID, mediaType, season) {
			t.Fatalf("expected request %d (%s S%d) unlinked from subscription center", tmdbID, mediaType, season)
		}
		var linkCount int
		if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM subscription_request_links WHERE external_ref = ?`, ref).Scan(&linkCount); err != nil || linkCount != 0 {
			t.Fatalf("expected 0 links for %s, got %d err=%v", ref, linkCount, err)
		}
		var status string
		var enabled int
		if err := s.store.reader.QueryRowContext(ctx, `SELECT status, enabled FROM content_subscriptions WHERE tmdb_id = ? AND media_type = ? AND season = ?`, tmdbID, mediaType, season).Scan(&status, &enabled); err != nil {
			t.Fatalf("query content_subscriptions for %d: %v", tmdbID, err)
		}
		if status != "paused" || enabled != 0 {
			t.Fatalf("expected paused/disabled subscription for %d, got status=%q enabled=%d", tmdbID, status, enabled)
		}
	}

	// 1. Resetting portal request to status=0 (pending) unlinks/cancels subscription management
	//    and markRequestWaitingLibrary(..., false) never rewrites status=0 to status=7.
	reqReset, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9101, MediaType: "movie", Title: "Reset Portal"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRequestStatus(ctx, "9101:0", UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
		t.Fatal(err)
	}
	if !s.subscriptionOwnsRequest(ctx, 9101, "movie", 0) {
		t.Fatal("expected approved portal request to be owned by subscription center")
	}
	if _, err := s.adminUpdateRequestStatus(ctx, "9101:0", UpdateRequestStatusInput{Status: RequestStatusPending}); err != nil {
		t.Fatal(err)
	}
	assertUnlinked(t, 9101, "movie", 0, fmt.Sprintf("portal:%d", reqReset.ID))
	// Defense-in-depth: markRequestWaitingLibrary(..., false) must NEVER rewrite status=0 -> 7.
	if err := s.markRequestWaitingLibrary(ctx, 9101, 0, false); err != nil {
		t.Fatal(err)
	}
	gotReset, err := s.store.getRequestByTarget(ctx, 9101, 0, "")
	if err != nil || gotReset.Status != RequestStatusPending {
		t.Fatalf("markRequestWaitingLibrary rewrote status=0 request: %+v err=%v", gotReset, err)
	}

	// 2. Deleting request via deleteRequestCompat (both tmdb:season and numeric id) unlinks/cancels subscription management.
	reqDelA, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9102, MediaType: "movie", Title: "Delete By Key"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRequestStatus(ctx, "9102:0", UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteRequestCompat(ctx, "9102:0"); err != nil {
		t.Fatal(err)
	}
	assertUnlinked(t, 9102, "movie", 0, fmt.Sprintf("portal:%d", reqDelA.ID))

	reqDelB, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9103, MediaType: "movie", Title: "Delete By ID"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRequestStatus(ctx, strconv.FormatInt(reqDelB.ID, 10), UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteRequestCompat(ctx, strconv.FormatInt(reqDelB.ID, 10)); err != nil {
		t.Fatal(err)
	}
	assertUnlinked(t, 9103, "movie", 0, fmt.Sprintf("portal:%d", reqDelB.ID))

	// 3. Admin manually setting status=2 (completed) on portal request unlinks/cancels subscription management,
	//    while FulfillSubscriptionRequest keeps the subscription_request_links row intact for fulfillment bookkeeping.
	reqManualDone, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9104, MediaType: "movie", Title: "Manual Complete Portal"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRequestStatus(ctx, "9104:0", UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.adminUpdateRequestStatus(ctx, "9104:0", UpdateRequestStatusInput{Status: RequestStatusCompleted}); err != nil {
		t.Fatal(err)
	}
	assertUnlinked(t, 9104, "movie", 0, fmt.Sprintf("portal:%d", reqManualDone.ID))

	reqFulfill, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9105, MediaType: "movie", Title: "Library Fulfilled Portal"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRequestStatus(ctx, "9105:0", UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
		t.Fatal(err)
	}
	fulfillRef := fmt.Sprintf("portal:%d", reqFulfill.ID)
	if err := s.FulfillSubscriptionRequest(ctx, fulfillRef); err != nil {
		t.Fatal(err)
	}
	var keptLinks int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM subscription_request_links WHERE external_ref = ?`, fulfillRef).Scan(&keptLinks); err != nil || keptLinks != 1 {
		t.Fatalf("FulfillSubscriptionRequest must preserve link for reportCompletedRequests, got %d err=%v", keptLinks, err)
	}
	if _, err := s.store.writer.ExecContext(ctx, `UPDATE content_subscriptions SET status = 'completed', enabled = 0 WHERE tmdb_id = 9105 AND media_type = 'movie' AND season = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.writer.ExecContext(ctx, `UPDATE subscription_request_links SET fulfilled = 1 WHERE external_ref = ?`, fulfillRef); err != nil {
		t.Fatal(err)
	}

	// 4. FBZ rollback to pending & admin manual completion of FBZ request unlink/cancel subscription management.
	f.requests = []emby.FBZRequest{
		fbzMovie("fbz-rollback", "approved", 9106),
		fbzMovie("fbz-manual-done", "approved", 9107),
	}
	runFBZFixture(t, s, false)
	if !s.subscriptionOwnsRequest(ctx, 9106, "movie", 0) || !s.subscriptionOwnsRequest(ctx, 9107, "movie", 0) {
		t.Fatal("expected approved FBZ requests to be bridged")
	}
	// Roll back fbz-rollback to pending on FBZ side and sync.
	f.requests[0].Status = "pending"
	runFBZFixture(t, s, false)
	assertUnlinked(t, 9106, "movie", 0, "fbz:fbz-rollback")

	// Admin manually completes fbz-manual-done.
	if _, err := s.adminUpdateRequestStatus(ctx, "9107:0", UpdateRequestStatusInput{Status: RequestStatusCompleted}); err != nil {
		t.Fatal(err)
	}
	assertUnlinked(t, 9107, "movie", 0, "fbz:fbz-manual-done")

	// 5. cancelIsolatedSubscriptionLinks cleans orphan portal:* and fbz:* links and non-(1,7,8)/pending/rejected/cancelled rows,
	//    while preserving active (status=1) and fulfilled=1 links.
	reqActive, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9108, MediaType: "movie", Title: "Still Active"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRequestStatus(ctx, "9108:0", UpdateRequestStatusInput{Status: RequestStatusApproved}); err != nil {
		t.Fatal(err)
	}
	reqStalePending, _, err := s.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 9109, MediaType: "movie", Title: "Stale Pending"}, "u1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Seed stale/orphan unfulfilled links directly (simulating pre-fix persisted state).
	if err := subscriptions.BridgeRequestSubscriptions(ctx, []subscription.RequestSubscription{
		{ExternalRef: "portal:999999", Title: "Orphan Portal", MediaType: "movie", TMDBID: 9110},
		{ExternalRef: fmt.Sprintf("portal:%d", reqStalePending.ID), Title: "Stale Pending", MediaType: "movie", TMDBID: 9109},
		{ExternalRef: "fbz:orphan-missing", Title: "Orphan FBZ", MediaType: "movie", TMDBID: 9111},
		{ExternalRef: "fbz:fbz-rollback", Title: "Pending FBZ", MediaType: "movie", TMDBID: 9106},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.cancelIsolatedSubscriptionLinks(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tmdb int64
		ref  string
	}{
		{9110, "portal:999999"},
		{9109, fmt.Sprintf("portal:%d", reqStalePending.ID)},
		{9111, "fbz:orphan-missing"},
		{9106, "fbz:fbz-rollback"},
	} {
		assertUnlinked(t, tc.tmdb, "movie", 0, tc.ref)
	}
	// Active portal:reqActive and fulfilled=1 portal:reqFulfill remain untouched.
	if !s.subscriptionOwnsRequest(ctx, 9108, "movie", 0) {
		t.Fatalf("active portal request %d must remain owned", reqActive.ID)
	}
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM subscription_request_links WHERE external_ref = ? AND fulfilled = 1`, fulfillRef).Scan(&keptLinks); err != nil || keptLinks != 1 {
		t.Fatalf("fulfilled=1 link must not be removed by cleanup, got %d err=%v", keptLinks, err)
	}

	// 6. Auto-scheduler must NOT search or transfer unlinked requests, while still processing the active linked request.
	var searchedTMDBs []int
	var transferredTMDBs []int64
	activeDone := make(chan struct{}, 1)
	subscriptions.AttachUnifiedResourcePipeline(subscription.UnifiedResourcePipeline{
		Search: func(_ context.Context, q resources.Query) resources.Result {
			searchedTMDBs = append(searchedTMDBs, q.TMDBID)
			return resources.Result{
				AttemptedProviders: []string{"tg_monitor"},
				Items: []map[string]any{{
					"provider":         "tg_monitor",
					"slug":             fmt.Sprintf("tg:%d", q.TMDBID),
					"title":            q.Title + " 1080p",
					"share_url":        fmt.Sprintf("https://115.com/s/sw%d", q.TMDBID),
					"check_115_status": "valid",
				}},
			}
		},
		Transfer: func(_ context.Context, req subscription.TransferRequest) (*subscription.TransferOutcome, error) {
			transferredTMDBs = append(transferredTMDBs, req.Subscription.TMDBID)
			select {
			case activeDone <- struct{}{}:
			default:
			}
			return &subscription.TransferOutcome{Triggered: true, Success: true, Provider: "tg_monitor", Candidate: req.Candidate.Title, TargetCID: "42"}, nil
		},
	})
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	subscriptions.StartContentAutoScheduler(runCtx, subscription.AutoRunnerHandlers{
		MovieInLibrary: func(context.Context, int64) (bool, error) { return false, nil },
	})
	defer subscriptions.StopContentAutoScheduler()
	subscriptions.WakeRequestSubscriptions()

	select {
	case <-activeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("auto-scheduler did not transfer active linked request 9108")
	}
	subscriptions.StopContentAutoScheduler()

	if len(transferredTMDBs) != 1 || transferredTMDBs[0] != 9108 {
		t.Fatalf("auto-scheduler must transfer ONLY active linked request 9108, got transferred=%v searched=%v", transferredTMDBs, searchedTMDBs)
	}
}
