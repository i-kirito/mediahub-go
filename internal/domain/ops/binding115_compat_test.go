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

func TestManage115OverviewDualTrackMetadataAndUUIDNormalization(t *testing.T) {
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyUsers(&fakeEmbyUsersWith115{
			fakeEmbyUsers: &fakeEmbyUsers{users: []EmbyUserSummary{
				{ID: "e1fb3f0adc6b486a9eead6e0cc47d8c4", Name: "MaMba"},
				{ID: "11112222333344445555666677778888", Name: "PendingUser"},
				{ID: "aaaa222233334444555566667777bbbb", Name: "ExpiredUser"},
			}},
			bindings: map[string]User115Binding{
				// Dashed UUID must match 32-hex Emby user ID
				"e1fb3f0a-dc6b-486a-9eea-d6e0cc47d8c4": {
					UserID:              "e1fb3f0a-dc6b-486a-9eea-d6e0cc47d8c4",
					Username:            "MaMba",
					Bound:               true,
					UID115:              "37496456",
					RequirePersonal115:  true,
					BindingMode:         "both",
					AccountStatus:       "ready",
					PersonalAccountName: "mamba个人",
					AssignedAccountName: "mamba小号",
					AuthMode:            "cookie",
				},
				"11112222-3333-4444-5555-666677778888": {
					UserID:             "11112222-3333-4444-5555-666677778888",
					Username:           "PendingUser",
					Bound:              false,
					RequirePersonal115: true,
					AccountStatus:      "pending",
				},
				"aaaa2222-3333-4444-5555-66667777bbbb": {
					UserID:              "aaaa2222-3333-4444-5555-66667777bbbb",
					Username:            "ExpiredUser",
					Bound:               false,
					AccountStatus:       "expired",
					AssignedAccountName: "expired-acct",
				},
			},
		}),
	)

	resp, err := svc.GetManage115Overview(context.Background())
	if err != nil {
		t.Fatalf("GetManage115Overview: %v", err)
	}
	if resp.Summary.Total != 3 || resp.Summary.Bound != 1 || resp.Summary.Unbound != 2 {
		t.Fatalf("unexpected summary: %+v", resp.Summary)
	}

	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal overview: %v", err)
	}
	var decoded struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}

	byUser := map[string]Binding115OverviewRow{}
	for _, r := range resp.Data {
		byUser[r.Username] = r
	}

	mamba := byUser["MaMba"]
	if !mamba.Bound || mamba.BindingMode != "both" || !mamba.RequirePersonal115 || mamba.AccountStatus != "bound" || mamba.AccountOK == nil || !*mamba.AccountOK {
		t.Fatalf("unexpected MaMba row: %+v", mamba)
	}
	if mamba.PersonalAccountName == nil || *mamba.PersonalAccountName != "mamba个人" ||
		mamba.AssignedAccountName == nil || *mamba.AssignedAccountName != "mamba小号" ||
		mamba.AuthMode == nil || *mamba.AuthMode != "cookie" {
		t.Fatalf("expected personal/assigned/auth_mode populated for MaMba: %+v", mamba)
	}

	pend := byUser["PendingUser"]
	if pend.Bound || pend.AccountStatus != "pending" || pend.AccountOK == nil || *pend.AccountOK || !pend.RequirePersonal115 {
		t.Fatalf("unexpected PendingUser row: %+v", pend)
	}

	exp := byUser["ExpiredUser"]
	if exp.Bound || exp.AccountStatus != "expired" || exp.AccountOK == nil || *exp.AccountOK {
		t.Fatalf("unexpected ExpiredUser row: %+v", exp)
	}
	if exp.AssignedAccountName == nil || *exp.AssignedAccountName != "expired-acct" {
		t.Fatalf("expected assigned_account_name on expired row: %+v", exp)
	}

	// Ensure all legacy JSON keys remain present
	for _, key := range []string{"emby_id", "user_id", "username", "bound", "115_user_name", "cid", "sid", "has_cid", "has_sid", "client_label", "account_status", "account_ok", "is_placeholder", "exempt", "gate_state", "binding_mode", "require_personal_115", "personal_account_name", "assigned_account_name", "auth_mode"} {
		if _, ok := decoded.Data[0][key]; !ok {
			t.Fatalf("missing expected JSON key %q in row: %+v", key, decoded.Data[0])
		}
	}
}

func TestUser115StatusAndPlaybackGuardOverlayLiveBindingsPreservingExempt(t *testing.T) {
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	enabled := true
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyUsers(&fakeEmbyUsersWith115{
			fakeEmbyUsers: &fakeEmbyUsers{users: []EmbyUserSummary{
				{ID: "a1b2c3d4111122223333444455556666", Name: "Alice"},
				{ID: "b1b2c3d4111122223333444455556666", Name: "Bob"},
			}},
			bindings: map[string]User115Binding{
				"a1b2c3d4-1111-2222-3333-444455556666": {
					UserID:        "a1b2c3d4-1111-2222-3333-444455556666",
					Username:      "Alice",
					Bound:         true,
					UID115:        "88776655",
					BindingMode:   "personal",
					AccountStatus: "ready",
				},
				"b1b2c3d4-1111-2222-3333-444455556666": {
					UserID:        "b1b2c3d4-1111-2222-3333-444455556666",
					Username:      "Bob",
					Bound:         false,
					AccountStatus: "unbound",
				},
			},
		}),
	)
	if _, err := svc.UpdateBindingGateConfig(context.Background(), BindingGateConfigUpdate{Enabled: &enabled}, "admin"); err != nil {
		t.Fatalf("enable gate: %v", err)
	}
	// Mark Bob as locally exempt even though FBZ reports unbound
	if _, err := svc.SetUserExempt(context.Background(), "b1b2c3d4111122223333444455556666", true, "vip-exempt", "admin"); err != nil {
		t.Fatalf("set exempt: %v", err)
	}

	// 1. Alice (32-hex ID) gets live bound=true from dashed FBZ binding
	alicePrincipal := &auth.Principal{UserID: "a1b2c3d4111122223333444455556666", Username: "Alice", Role: "user"}
	stAlice, err := svc.GetUser115Status(context.Background(), alicePrincipal)
	if err != nil {
		t.Fatalf("GetUser115Status(Alice): %v", err)
	}
	if !stAlice.Bound || !stAlice.Allowed || stAlice.Blocked || stAlice.UID115 != "88776655" {
		t.Fatalf("expected Alice bound via live overlay, got %+v", stAlice)
	}
	remAlice, err := svc.GetUserLoginReminder(context.Background(), alicePrincipal)
	if err != nil {
		t.Fatalf("GetUserLoginReminder(Alice): %v", err)
	}
	if remAlice.ShowReminder || !remAlice.Bound {
		t.Fatalf("bound user must not see login reminder: %+v", remAlice)
	}
	guardAlice, err := svc.EvaluatePlaybackGuard(context.Background(), "a1b2c3d4111122223333444455556666", false)
	if err != nil {
		t.Fatalf("EvaluatePlaybackGuard(Alice): %v", err)
	}
	if !guardAlice.Bound || !guardAlice.Allowed || guardAlice.Blocked {
		t.Fatalf("expected Alice playback guard allowed via live binding: %+v", guardAlice)
	}

	// 2. Bob preserves local Exempt=true even when live FBZ says Bound=false
	bobPrincipal := &auth.Principal{UserID: "b1b2c3d4111122223333444455556666", Username: "Bob", Role: "user"}
	stBob, err := svc.GetUser115Status(context.Background(), bobPrincipal)
	if err != nil {
		t.Fatalf("GetUser115Status(Bob): %v", err)
	}
	if stBob.Bound || !stBob.Exempt || !stBob.Allowed || stBob.Blocked {
		t.Fatalf("expected Bob exempt preserved over live unbound: %+v", stBob)
	}
	guardBob, err := svc.EvaluatePlaybackGuard(context.Background(), "b1b2c3d4111122223333444455556666", false)
	if err != nil {
		t.Fatalf("EvaluatePlaybackGuard(Bob): %v", err)
	}
	if guardBob.Bound || !guardBob.Exempt || !guardBob.Allowed || guardBob.Blocked {
		t.Fatalf("expected Bob guard exempt preserved: %+v", guardBob)
	}
}
