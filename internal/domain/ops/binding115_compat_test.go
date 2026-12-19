package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
)

func TestManage115BindingOverview(t *testing.T) {
	fixedNow := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyUsers(&fakeEmbyUsers{
			users: []EmbyUserSummary{
				{ID: "u-bound", Name: "Alice", IsAdmin: false},
				{ID: "u-unbound", Name: "Bob", IsAdmin: false},
				{ID: "u-exempt", Name: "Carol", IsAdmin: true},
			},
		}),
	)

	// Seed a bound user and an exempt user in the store
	_, err := svc.store.UpsertUserBinding(context.Background(), User115Binding{
		UserID:    "u-bound",
		Username:  "Alice",
		Bound:     true,
		UID115:    "123456789",
		CID:       "cid-001",
		GateState: "bound",
	}, fixedNow)
	if err != nil {
		t.Fatalf("seed bound user: %v", err)
	}
	if _, err := svc.SetUserExempt(context.Background(), "u-exempt", true, "admin", "root"); err != nil {
		t.Fatalf("seed exempt user: %v", err)
	}

	// 1. MountAdminRoutes exposes /api/manage/115-binding/overview
	adminRouter := chi.NewRouter()
	svc.MountAdminRoutes(adminRouter)

	req := httptest.NewRequest(http.MethodGet, "/api/manage/115-binding/overview", nil)
	rec := httptest.NewRecorder()
	adminRouter.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}

	var resp Manage115OverviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if resp.Status != "success" || len(resp.Data) != 3 {
		t.Fatalf("unexpected overview response: %+v", resp)
	}
	if resp.Summary.Total != 3 || resp.Summary.Bound != 1 || resp.Summary.Unbound != 2 || resp.Summary.Exempt != 1 {
		t.Fatalf("unexpected overview summary: %+v", resp.Summary)
	}

	byID := map[string]Binding115OverviewRow{}
	for _, row := range resp.Data {
		byID[row.EmbyID] = row
	}
	boundRow := byID["u-bound"]
	if !boundRow.Bound || !boundRow.HasCID || boundRow.CID == nil || *boundRow.CID != "cid-001" || boundRow.UserName115 == nil || !strings.Contains(*boundRow.UserName115, "***") {
		t.Fatalf("unexpected bound row: %+v", boundRow)
	}
	unboundRow := byID["u-unbound"]
	if unboundRow.Bound || unboundRow.AccountStatus != "unbound" {
		t.Fatalf("unexpected unbound row: %+v", unboundRow)
	}
	exemptRow := byID["u-exempt"]
	if !exemptRow.Exempt || exemptRow.AccountStatus != "exempt" {
		t.Fatalf("unexpected exempt row: %+v", exemptRow)
	}

	// 2. Non-admin principal must receive 403 Forbidden
	nonAdminSvc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithPrincipalResolver(func(_ *http.Request) (*auth.Principal, bool) {
			return &auth.Principal{UserID: "u-unbound", Username: "Bob", Role: "user"}, true
		}),
	)
	rFull := chi.NewRouter()
	nonAdminSvc.MountRoutes(rFull)
	rec403 := httptest.NewRecorder()
	rFull.ServeHTTP(rec403, httptest.NewRequest(http.MethodGet, "/api/manage/115-binding/overview", nil))
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin on overview, got %d body=%s", rec403.Code, rec403.Body.String())
	}
}

func TestUser115BindingUIJS(t *testing.T) {
	svc := NewService()

	cases := []struct {
		name  string
		mount func(r chi.Router)
	}{
		{"MountUserBindingRoutes", svc.MountUserBindingRoutes},
		{"MountUserRoutes", svc.MountUserRoutes},
		{"MountRoutes", svc.MountRoutes},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := chi.NewRouter()
			tc.mount(r)

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/user/115-binding/ui.js", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", tc.name, rec.Code)
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.Contains(ct, "application/javascript") {
				t.Fatalf("%s: expected application/javascript content-type, got %q", tc.name, ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("%s: expected Cache-Control no-store, got %q", tc.name, cc)
			}
			body := rec.Body.String()
			for _, sym := range []string{"__ep115Open115Binding", "__ep115BindingOverviewReady", "__ep115IsUnboundUser", "/api/user/115-binding/status"} {
				if !strings.Contains(body, sym) {
					t.Fatalf("%s: expected ui.js to contain %q", tc.name, sym)
				}
			}
		})
	}

	// Ensure /api/manage/115-binding/overview is NOT exposed on MountUserRoutes (Portal 10308 isolation)
	portalRouter := chi.NewRouter()
	svc.MountUserRoutes(portalRouter)
	recPortal := httptest.NewRecorder()
	portalRouter.ServeHTTP(recPortal, httptest.NewRequest(http.MethodGet, "/api/manage/115-binding/overview", nil))
	if recPortal.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for admin overview on MountUserRoutes, got %d", recPortal.Code)
	}
}

type fakeEmbyUsersWith115 struct {
	*fakeEmbyUsers
	bindings map[string]User115Binding
	err      error
}

func (f *fakeEmbyUsersWith115) ListUser115Bindings(context.Context) (map[string]User115Binding, error) {
	return f.bindings, f.err
}

// The media server (FBZ) owns the real 115 binding: preferredCloud115AccountId
// must win over whatever the local cache table says.
func TestManage115OverviewPrefersMediaServerBindings(t *testing.T) {
	fixedNow := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyUsers(&fakeEmbyUsersWith115{
			fakeEmbyUsers: &fakeEmbyUsers{users: []EmbyUserSummary{
				{ID: "u-fbz-bound", Name: "Alice"},
				{ID: "u-stale-local", Name: "Bob"},
			}},
			bindings: map[string]User115Binding{
				"u-fbz-bound":   {UserID: "u-fbz-bound", Bound: true, UID115: "小号A", RequirePersonal115: true},
				"u-stale-local": {UserID: "u-stale-local", Bound: false},
			},
		}),
	)
	if _, err := svc.store.UpsertUserBinding(context.Background(), User115Binding{
		UserID: "u-stale-local", Username: "Bob", Bound: true, UID115: "old-local",
	}, fixedNow); err != nil {
		t.Fatalf("seed stale binding: %v", err)
	}

	resp, err := svc.GetManage115Overview(context.Background())
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if resp.Summary.Bound != 1 || resp.Summary.Unbound != 1 {
		t.Fatalf("summary = %+v, want 1 bound / 1 unbound", resp.Summary)
	}
	for _, row := range resp.Data {
		switch row.UserID {
		case "u-fbz-bound":
			if !row.Bound || row.UserName115 == nil || *row.UserName115 == "" {
				t.Fatalf("media-server binding not applied: %+v", row)
			}
		case "u-stale-local":
			if row.Bound {
				t.Fatalf("stale local binding must be overridden by the media server: %+v", row)
			}
		}
	}
}
