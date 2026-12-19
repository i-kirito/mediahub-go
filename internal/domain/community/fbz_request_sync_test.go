package community

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type fbzSyncFixture struct {
	requests       []emby.FBZRequest
	calls          []string
	busy           chan struct{}
	inLibrary      bool
	inventoryError error
	mutationError  error
}

func (f *fbzSyncFixture) ListFBZRequests(ctx context.Context, status string) ([]emby.FBZRequest, error) {
	f.calls = append(f.calls, "list")
	if f.busy != nil {
		close(f.busy)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.requests, nil
}

func (f *fbzSyncFixture) FBZRequestMissingSeasons(_ context.Context, req emby.FBZRequest) ([]int, error) {
	f.calls = append(f.calls, "inventory "+req.ID)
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
	run, err := s.runFBZSync(context.Background(), dry, "manual", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func fbzMovie(id, status string, tmdb int64) emby.FBZRequest {
	return emby.FBZRequest{ID: id, MediaType: "movie", TMDBID: tmdb, Status: status, Title: "Fixture",
		Year: 2026, RequesterUsername: "<tester>", PosterURL: "https://image.tmdb.org/t/p/w200/fixture.png"}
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
	s.FBZRequestLibraryAdded(ctx, 2, "Fixture")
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
	if run.Fulfilled != 1 || !reflect.DeepEqual(f.calls, []string{"list", "inventory present", "fulfill present"}) {
		t.Fatalf("run=%+v calls=%v", run, f.calls)
	}
}

func TestFBZRequestSyncProviderLimitsAndDryRun(t *testing.T) {
	for _, reason := range []resources.Code{resources.QuotaExhausted, resources.RateLimited, resources.Disabled, resources.NoMatch} {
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
			case resources.QuotaExhausted, resources.RateLimited:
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
	if !reflect.DeepEqual(f.calls, []string{"list", "approve one", "reject two", "fulfill one"}) ||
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
	if got := fbzState(t, s, "three"); got.AdminIntent != "rejected" || got.ticketStatus() != RequestStatusRejected {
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
		_, err := s.runFBZSync(ctx, false, "manual", 0, "")
		done <- err
	}()
	select {
	case <-f.busy:
	case <-time.After(5 * time.Second):
		t.Fatal("sync did not enter fake FBZ list")
	}
	if _, err := s.runFBZSync(ctx, true, "manual", 0, ""); !errors.Is(err, errFBZSyncBusy) {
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
	if _, err := s.runFBZSync(ctx, false, "manual", 0, ""); !errors.Is(err, ErrServiceUnavailable) {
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
