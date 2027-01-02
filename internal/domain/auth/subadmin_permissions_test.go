package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSubAdminRoutePermissionMapping(t *testing.T) {
	cases := []struct {
		method string
		path   string
		ok     bool
		pages  []string
		action string
	}{
		// Dashboard / analytics
		{http.MethodGet, "/api/dashboard/init", true, []string{"dashboard"}, "view"},
		{http.MethodGet, "/api/stats/dashboard", true, []string{"dashboard", "content", "details"}, "view"},
		{http.MethodGet, "/api/stats/top_movies", true, []string{"content", "dashboard"}, "view"},
		{http.MethodGet, "/api/system/monitor", true, []string{"dashboard", "settings"}, "view"},
		{http.MethodGet, "/api/system/weather", true, []string{"dashboard", "settings"}, "view"},
		{http.MethodGet, "/api/settings/weather_greeting", true, []string{"dashboard", "settings"}, "view"},
		{http.MethodGet, "/api/system/logs", false, nil, ""},
		{http.MethodGet, "/api/system/network_check", false, nil, ""},
		{http.MethodPost, "/api/system/restart", false, nil, ""},
		{http.MethodGet, "/api/system/version_check", true, []string{"*"}, "view"},
		{http.MethodGet, "/api/system/transfer-settings", true, []string{"refine", "insight", "settings"}, "view"},
		{http.MethodPost, "/api/system/transfer-settings", false, nil, ""},

		// Settings / users: only the owning page permission is delegated.
		{http.MethodGet, "/api/settings", true, []string{"settings"}, "view"},
		{http.MethodGet, "/api/settings/ai-llm", true, []string{"settings"}, "view"},
		{http.MethodPost, "/api/settings", true, []string{"settings"}, "edit"},
		{http.MethodGet, "/api/settings/public", true, []string{"*"}, "view"},
		{http.MethodGet, "/api/users", true, []string{"users", "users:view"}, "view"},
		{http.MethodGet, "/api/users/all", true, []string{"users", "users:view"}, "view"},
		{http.MethodGet, "/api/users/42", true, []string{"users", "users:view"}, "view"},
		{http.MethodGet, "/api/users/directory", true, []string{"*"}, "view"},
		{http.MethodPost, "/api/users", false, nil, ""},
		{http.MethodGet, "/api/manage/users", true, []string{"users", "users:view"}, "view"},
		{http.MethodPost, "/api/manage/users", false, nil, ""},
		{http.MethodGet, "/api/manage/libraries", true, []string{"users", "users:view", "content", "details"}, "view"},
		{http.MethodPost, "/api/manage/libraries", false, nil, ""},

		// Gaps / refine / requests / FBZ native sync
		{http.MethodPost, "/api/gaps/ignore", true, []string{"gaps"}, "edit"},
		{http.MethodPost, "/api/gaps/download_hdhive", true, []string{"gaps", "requests_admin", "requests_approve"}, "edit"},
		{http.MethodGet, "/api/gaps/auto-fill/config", true, []string{"gaps"}, "view"},
		{http.MethodGet, "/api/refiner/search/hdhive", true, []string{"refine", "insight", "requests_admin", "requests_approve"}, "view"},
		{http.MethodGet, "/api/refiner/scan/items", true, []string{"refine", "insight"}, "view"},
		{http.MethodPost, "/api/refiner/config", true, []string{"refine"}, "edit"},
		{http.MethodGet, "/api/insight/quality", true, []string{"refine", "insight", "dashboard"}, "view"},
		{http.MethodPost, "/api/insight/ignore_batch", true, []string{"refine", "insight"}, "edit"},
		{http.MethodGet, "/api/manage/requests", true, []string{"requests_admin", "requests_approve"}, "view"},
		{http.MethodPost, "/api/manage/requests/resources/search", true, []string{"requests_admin", "requests_approve"}, "edit"},
		{http.MethodPost, "/api/manage/requests/ai/approvals/1/approve", true, []string{"requests_approve"}, "edit"},
		{http.MethodGet, "/api/manage/requests/fbz-sync/config", true, []string{"requests_admin", "requests_approve"}, "view"},
		{http.MethodPost, "/api/manage/requests/fbz-sync/config", false, nil, ""},
		{http.MethodPost, "/api/manage/requests/fbz-sync/run", true, []string{"requests_approve"}, "edit"},
		{http.MethodGet, "/api/manage/requests/fbz-sync/status", true, []string{"requests_admin", "requests_approve"}, "view"},
		{http.MethodGet, "/api/manage/requests/fbz-organizer/config", false, nil, ""},
		{http.MethodPost, "/api/manage/requests/fbz-organizer/config", false, nil, ""},
		{http.MethodGet, "/api/manage/requests/fbz-organizer/mappings", false, nil, ""},
		{http.MethodPost, "/api/manage/requests/fbz-organizer/scan", false, nil, ""},
		{http.MethodPost, "/api/manage/feedback/action", true, []string{"requests_admin", "requests_approve"}, "edit"},

		// Plugins: resource search/transfer surfaces are shared with gaps, the
		// rest of the plugin center stays behind "plugins".
		{http.MethodGet, "/api/plugins", true, []string{"plugins"}, "view"},
		{http.MethodGet, "/api/plugins/aiying/status", false, nil, ""},
		{http.MethodPost, "/api/plugins/aiying/search", false, nil, ""},
		{http.MethodGet, "/api/plugins/hdhive/unlock/jobs", true, []string{"plugins", "requests_admin", "requests_approve", "refine", "gaps"}, "view"},
		{http.MethodGet, "/api/plugins/hdhive/search", true, []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}, "view"},
		{http.MethodPost, "/api/plugins/hdhive/transfer", true, []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}, "edit"},
		{http.MethodPost, "/api/plugins/hdhive/transfer-folder", true, []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}, "edit"},
		{http.MethodGet, "/api/plugins/hhkan/search_bt", true, []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}, "view"},
		{http.MethodPost, "/api/plugins/hhkan/offline", true, []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}, "edit"},
		{http.MethodGet, "/api/plugins/cloud115/config", true, []string{"plugins"}, "view"},

		// Admin-only surfaces.
		{http.MethodGet, "/api/audit/logs", true, []string{"audit"}, "view"},
		{http.MethodGet, "/api/risk/status", true, []string{"risk"}, "view"},
		{http.MethodGet, "/api/db/health", false, nil, ""},
		{http.MethodGet, "/api/auth/local-users", false, nil, ""},
		{http.MethodPost, "/api/auth/local-users", false, nil, ""},
		{http.MethodGet, "/api/download-center/clients", true, []string{"downloads"}, "view"},
		{http.MethodPost, "/api/download-center/clients", false, nil, ""},
		{http.MethodGet, "/api/release-notes", true, []string{"*"}, "view"},
		{http.MethodGet, "/api/notifications", true, []string{"*"}, "view"},
		{http.MethodDelete, "/api/notifications/clear", true, []string{"*"}, "delete"},
		{http.MethodGet, "/api/unknown/thing", false, nil, ""},
	}
	for _, tc := range cases {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		if ok != tc.ok {
			t.Fatalf("%s %s: ok=%v want %v (pages=%v action=%q)", tc.method, tc.path, ok, tc.ok, pages, action)
		}
		if !ok {
			continue
		}
		if action != tc.action {
			t.Fatalf("%s %s: action=%q want %q", tc.method, tc.path, action, tc.action)
		}
		if len(pages) != len(tc.pages) {
			t.Fatalf("%s %s: pages=%v want %v", tc.method, tc.path, pages, tc.pages)
		}
		for i := range pages {
			if pages[i] != tc.pages[i] {
				t.Fatalf("%s %s: pages=%v want %v", tc.method, tc.path, pages, tc.pages)
			}
		}
	}
}

func TestSubAdminPermissionEvaluation(t *testing.T) {
	perms := []string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"}
	cases := []struct {
		name   string
		perms  []string
		pages  []string
		action string
		want   bool
	}{
		{"plain page grants view", perms, []string{"gaps"}, "view", true},
		{"plain page grants edit", perms, []string{"gaps"}, "edit", true},
		{"plain page denies delete", perms, []string{"gaps"}, "delete", false},
		{"explicit delete grants delete", []string{"gaps:delete"}, []string{"gaps"}, "delete", true},
		{"view only denies edit", []string{"gaps:view"}, []string{"gaps"}, "edit", false},
		{"edit implies view", []string{"gaps:edit"}, []string{"gaps"}, "view", true},
		{"delete implies view", []string{"gaps:delete"}, []string{"gaps"}, "view", true},
		{"all wildcard", []string{"all"}, []string{"settings"}, "delete", true},
		{"any-of pages", []string{"requests_approve"}, []string{"requests_admin", "requests_approve"}, "edit", true},
		{"missing page", perms, []string{"dedupe"}, "view", false},
		{"users view literal", []string{"users:view"}, []string{"users", "users:view"}, "view", true},
		{"users view literal denies edit", []string{"users:view"}, []string{"users", "users:view"}, "edit", false},
		{"case and space normalised", []string{" Gaps "}, []string{"gaps"}, "view", true},
	}
	for _, tc := range cases {
		if got := subAdminAllows(tc.perms, tc.pages, tc.action); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	// Verify bidirectional compatibility between legacy "insight" and unified "refine" grants:
	// 1. Legacy sub-admin holding ONLY "insight" keeps read-only access on /api/refiner/* and /api/insight/*,
	//    and MUST NOT escalate to /api/refiner/* or /api/plugins/* write/delete endpoints.
	insightOnly := []string{"insight"}
	for _, tc := range []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodGet, "/api/refiner/scan/items", true},
		{http.MethodGet, "/api/refiner/scan/status", true},
		{http.MethodGet, "/api/refiner/config", true},
		{http.MethodGet, "/api/refiner/ignores", true},
		{http.MethodGet, "/api/insight/quality", true},
		{http.MethodGet, "/api/insight/ignores", true},
		{http.MethodGet, "/api/insight/summary", true},
		{http.MethodPost, "/api/refiner/config", false},
		{http.MethodPost, "/api/refiner/scan/start", false},
		{http.MethodPost, "/api/refiner/download/transfer", false},
		{http.MethodPost, "/api/refiner/plans/1/execute", false},
		{http.MethodPost, "/api/refiner/ignore_batch", false},
		{http.MethodDelete, "/api/refiner/subscribe/rules/1", false},
		{http.MethodPost, "/api/plugins/hdhive/transfer", false},
		{http.MethodPost, "/api/plugins/hhkan/offline", false},
	} {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		got := ok && subAdminAllows(insightOnly, pages, action)
		if got != tc.want {
			t.Fatalf("insight-only %s %s: allowed=%v want %v (pages=%v action=%q)", tc.method, tc.path, got, tc.want, pages, action)
		}
	}

	// 2. Unified "refine" sub-admin accesses both /api/refiner/* and /api/insight/* (while DELETE still requires refine:delete).
	refineOnly := []string{"refine"}
	for _, tc := range []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodGet, "/api/refiner/scan/items", true},
		{http.MethodPost, "/api/refiner/ignore_batch", true},
		{http.MethodPost, "/api/refiner/unignore_batch", true},
		{http.MethodGet, "/api/insight/quality", true},
		{http.MethodGet, "/api/insight/ignores", true},
		{http.MethodGet, "/api/insight/summary", true},
		{http.MethodPost, "/api/insight/ignore_batch", true},
		{http.MethodPost, "/api/insight/unignore_batch", true},
		{http.MethodDelete, "/api/refiner/subscribe/rules/1", false},
	} {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		got := ok && subAdminAllows(refineOnly, pages, action)
		if got != tc.want {
			t.Fatalf("refine-only %s %s: allowed=%v want %v (pages=%v action=%q)", tc.method, tc.path, got, tc.want, pages, action)
		}
	}
}

// TestSubAdminMediahubPermissionMatrix pins the production mediahub account's
// permission matrix: pages granted to mediahub work, every other admin API is
// strictly denied.
func TestSubAdminMediahubPermissionMatrix(t *testing.T) {
	mediahub := []string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"}
	cases := []struct {
		method string
		path   string
		want   bool
	}{
		// Allowed: authorized pages and PR#3 surfaces.
		{http.MethodGet, "/api/dashboard/init", true},
		{http.MethodGet, "/api/stats/top_movies", true},
		{http.MethodGet, "/api/insight/summary", true},
		{http.MethodGet, "/api/gaps/summary", true},
		{http.MethodPost, "/api/gaps/search_hdhive", true},
		{http.MethodPost, "/api/gaps/download_hdhive", true},
		{http.MethodGet, "/api/gaps/auto-fill/config", true},
		{http.MethodPost, "/api/gaps/auto-fill/run", true},
		{http.MethodGet, "/api/refiner/items", true},
		{http.MethodGet, "/api/manage/requests/list", true},
		{http.MethodPost, "/api/manage/requests/resources/search", true},
		{http.MethodPost, "/api/manage/requests/{id}/status", true},
		{http.MethodGet, "/api/manage/requests/ai/approvals", true},
		{http.MethodPost, "/api/manage/requests/ai/approvals/1/approve", true},
		{http.MethodGet, "/api/manage/requests/fbz-sync/config", true},
		{http.MethodPost, "/api/manage/requests/fbz-sync/config", false},
		{http.MethodGet, "/api/manage/requests/fbz-sync/status", true},
		{http.MethodPost, "/api/manage/requests/fbz-sync/run", true},
		{http.MethodGet, "/api/manage/requests/fbz-organizer/config", false},
		{http.MethodPost, "/api/manage/requests/fbz-organizer/config", false},
		{http.MethodGet, "/api/manage/requests/fbz-organizer/mappings", false},
		{http.MethodPost, "/api/manage/requests/fbz-organizer/scan", false},
		{http.MethodGet, "/api/plugins/hdhive/search", true},
		{http.MethodPost, "/api/plugins/hdhive/transfer", true},
		{http.MethodGet, "/api/plugins/hdhive/unlock/jobs", true},
		{http.MethodGet, "/api/plugins/hhkan/search_bt", true},
		{http.MethodPost, "/api/plugins/hhkan/offline", true},
		{http.MethodGet, "/api/refiner/search/hdhive", true},
		{http.MethodGet, "/api/settings/public", true},
		{http.MethodGet, "/api/settings/weather_greeting", true},
		{http.MethodPost, "/api/settings/weather_greeting", true},
		{http.MethodGet, "/api/users/directory", true},
		{http.MethodGet, "/api/notify/rules", true},
		{http.MethodGet, "/api/tasks", true},
		{http.MethodGet, "/api/calendar/weekly", true},
		{http.MethodGet, "/api/system/monitor", true},
		{http.MethodGet, "/api/system/weather", true},
		{http.MethodPost, "/api/system/weather/refresh", true},
		{http.MethodGet, "/api/clients/data", true},
		{http.MethodGet, "/api/notifications", true},
		{http.MethodDelete, "/api/notifications/1", true},
		{http.MethodGet, "/api/release-notes", true},

		// Denied: settings/users/plugins/audit/risk and other admin surfaces.
		{http.MethodGet, "/api/settings", false},
		{http.MethodPost, "/api/settings", false},
		{http.MethodGet, "/api/settings/ai-llm", false},
		{http.MethodGet, "/api/users", false},
		{http.MethodGet, "/api/users/all", false},
		{http.MethodGet, "/api/users/list", false},
		{http.MethodGet, "/api/users/search", false},
		{http.MethodGet, "/api/users/1", false},
		{http.MethodPost, "/api/users", false},
		{http.MethodGet, "/api/manage/users", false},
		{http.MethodGet, "/api/manage/user/1", false},
		{http.MethodGet, "/api/plugins", false},
		{http.MethodGet, "/api/plugins/aiying/status", false},
		{http.MethodPost, "/api/plugins/aiying/search", false},
		{http.MethodGet, "/api/plugins/hdhive/settings", false},
		{http.MethodPost, "/api/plugins/hdhive/unlock", false},
		{http.MethodGet, "/api/audit/logs", false},
		{http.MethodGet, "/api/risk/status", false},
		{http.MethodGet, "/api/db/health", false},
		{http.MethodGet, "/api/routes", false},
		{http.MethodGet, "/api/bot/settings", false},
		{http.MethodGet, "/api/messages/conversations", false},
		{http.MethodGet, "/api/points/users", false},
		{http.MethodGet, "/api/system/logs", false},
		{http.MethodGet, "/api/system/network_check", false},
		{http.MethodPost, "/api/system/restart", false},
		{http.MethodPost, "/api/system/transfer-settings", false},
		{http.MethodGet, "/api/download-center/tasks", false},
		{http.MethodGet, "/api/115-playback-guard", false},
		{http.MethodGet, "/api/manage/115-binding/status", false},
		{http.MethodGet, "/api/manage/announcements", false},
	}
	for _, tc := range cases {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		got := ok && subAdminAllows(mediahub, pages, action)
		if got != tc.want {
			t.Fatalf("%s %s: allowed=%v want %v (mapped=%v pages=%v action=%q)", tc.method, tc.path, got, tc.want, ok, pages, action)
		}
	}
}

func TestRequireAdminOrPermissionMiddleware(t *testing.T) {
	enabled := true
	svc, _, mgr, _ := newTestAuthEnv(t, ServiceConfig{
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-pass-123",
	})
	ctx := context.Background()
	perms, _ := json.Marshal([]string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"})
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (2, 'mediahub', 'x', 'sub_admin', 1, ?)`,
		string(perms)); err != nil {
		t.Fatalf("seed local_users: %v", err)
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := svc.RequireAdminOrPermission()(next)

	do := func(p *Principal, method, path string) int {
		req := httptest.NewRequest(method, "http://mediahub.local"+path, nil)
		if p != nil {
			req = req.WithContext(WithPrincipal(req.Context(), p))
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	admin := &Principal{UserID: "local-admin", Username: "admin", Role: "admin", AuthSource: "local"}
	sub := &Principal{UserID: "local:2", Username: "mediahub", Role: "sub_admin", AuthSource: "local", Permissions: []string{"stale"}}
	embySub := &Principal{UserID: "local:2", Username: "mediahub", Role: "sub_admin", AuthSource: "emby"}

	if code := do(admin, http.MethodGet, "/api/settings"); code != http.StatusOK {
		t.Fatalf("admin /api/settings = %d want 200", code)
	}
	for _, path := range []string{"/api/dashboard/init", "/api/gaps/summary", "/api/manage/requests/list", "/api/manage/requests/fbz-sync/config", "/api/plugins/hdhive/search", "/api/settings/public", "/api/users/directory", "/api/manage/requests/ai/approvals"} {
		if code := do(sub, http.MethodGet, path); code != http.StatusOK {
			t.Fatalf("mediahub GET %s = %d want 200", path, code)
		}
	}
	if code := do(sub, http.MethodPost, "/api/manage/requests/fbz-sync/run"); code != http.StatusOK {
		t.Fatalf("mediahub POST fbz-sync/run = %d want 200", code)
	}
	if code := do(sub, http.MethodPost, "/api/plugins/hdhive/transfer"); code != http.StatusOK {
		t.Fatalf("mediahub POST hdhive/transfer = %d want 200", code)
	}
	// A sub-admin with the plugins page permission reaches the plugin center but
	// never the Aiying MTProto endpoints (admin-only).
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (3, 'pluginadmin', 'x', 'sub_admin', 1, '["plugins"]')`); err != nil {
		t.Fatalf("seed plugins sub_admin: %v", err)
	}
	pluginsSub := &Principal{UserID: "local:3", Username: "pluginadmin", Role: "sub_admin", AuthSource: "local", Permissions: []string{"plugins"}}
	if code := do(pluginsSub, http.MethodGet, "/api/plugins"); code != http.StatusOK {
		t.Fatalf("plugins sub_admin GET /api/plugins = %d want 200", code)
	}
	if code := do(pluginsSub, http.MethodGet, "/api/plugins/aiying/status"); code != http.StatusForbidden {
		t.Fatalf("plugins sub_admin GET /api/plugins/aiying/status = %d want 403", code)
	}
	if code := do(pluginsSub, http.MethodPost, "/api/plugins/aiying/send_code"); code != http.StatusForbidden {
		t.Fatalf("plugins sub_admin POST /api/plugins/aiying/send_code = %d want 403", code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/settings"},
		{http.MethodPost, "/api/settings"},
		{http.MethodGet, "/api/users"},
		{http.MethodGet, "/api/users/all"},
		{http.MethodGet, "/api/plugins"},
		{http.MethodGet, "/api/plugins/aiying/status"},
		{http.MethodGet, "/api/audit/logs"},
		{http.MethodGet, "/api/risk/status"},
		{http.MethodGet, "/api/db/health"},
		{http.MethodGet, "/api/system/logs"},
		{http.MethodPost, "/api/auth/local-users"},
	} {
		if code := do(sub, tc.method, tc.path); code != http.StatusForbidden {
			t.Fatalf("mediahub %s %s = %d want 403", tc.method, tc.path, code)
		}
	}
	if code := do(nil, http.MethodGet, "/api/gaps/summary"); code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d want 401", code)
	}
	if code := do(embySub, http.MethodGet, "/api/gaps/summary"); code != http.StatusForbidden {
		t.Fatalf("non-local sub_admin = %d want 403", code)
	}

	// Revoking permissions in the database takes effect immediately.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET permissions = '["dashboard"]' WHERE id = 2`); err != nil {
		t.Fatalf("update permissions: %v", err)
	}
	if code := do(sub, http.MethodGet, "/api/gaps/summary"); code != http.StatusForbidden {
		t.Fatalf("revoked gaps = %d want 403", code)
	}
	if code := do(sub, http.MethodGet, "/api/dashboard/init"); code != http.StatusOK {
		t.Fatalf("retained dashboard = %d want 200", code)
	}

	// Disabling the account rejects every request even with an active session.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET is_enabled = 0 WHERE id = 2`); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if code := do(sub, http.MethodGet, "/api/dashboard/init"); code != http.StatusForbidden {
		t.Fatalf("disabled sub_admin = %d want 403", code)
	}
}

func TestLocalSubAdminPrincipalSyncedFromDatabase(t *testing.T) {
	enabled := true
	svc, _, mgr, _ := newTestAuthEnv(t, ServiceConfig{
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-pass-123",
	})
	ctx := context.Background()
	perms, _ := json.Marshal([]string{"dashboard", "gaps"})
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (2, 'mediahub', 'x', 'sub_admin', 1, ?)`,
		string(perms)); err != nil {
		t.Fatalf("seed local_users: %v", err)
	}
	// Session payload intentionally carries stale permissions.
	sess, err := svc.CreateSession(ctx, SessionData{
		UserID:      "local:2",
		Username:    "mediahub",
		Role:        "sub_admin",
		AuthSource:  "local",
		Permissions: []string{"dashboard"},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: sess.ID})
	p, err := svc.AuthenticateRequest(req)
	if err != nil {
		t.Fatalf("AuthenticateRequest: %v", err)
	}
	if !hasExactPerm(p.Permissions, "gaps") {
		t.Fatalf("expected persisted gaps permission, got %v", p.Permissions)
	}
	// Changing permissions in DB is reflected on the next request.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET permissions = '["content"]' WHERE id = 2`); err != nil {
		t.Fatalf("update permissions: %v", err)
	}
	p, err = svc.AuthenticateRequest(req)
	if err != nil {
		t.Fatalf("AuthenticateRequest after update: %v", err)
	}
	if len(p.Permissions) != 1 || p.Permissions[0] != "content" {
		t.Fatalf("expected refreshed permissions [content], got %v", p.Permissions)
	}
	// Disabled accounts are rejected even though the session row still exists.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE local_users SET is_enabled = 0 WHERE id = 2`); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if _, err := svc.AuthenticateRequest(req); err == nil {
		t.Fatalf("expected disabled local user session to be rejected")
	}
}

func TestLegacySessionsRejectedAndCleaned(t *testing.T) {
	enabled := true
	svc, _, mgr, clk := newTestAuthEnv(t, ServiceConfig{LocalAuthEnabled: &enabled})
	ctx := context.Background()
	now := clk.Now().UTC()
	nowUnix := float64(now.UnixNano()) / 1e9
	// Legacy Python-shaped row: blank user_id + `{}` data.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO sessions (session_id, data, created_at, expires_at, signature, user_id) VALUES ('legacy-blank', '{}', ?, ?, '', '')`,
		nowUnix, nowUnix+3600); err != nil {
		t.Fatalf("seed blank session: %v", err)
	}
	// Legacy nested user payload without top-level user_id/auth_source.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO sessions (session_id, data, created_at, expires_at, signature, user_id) VALUES ('legacy-python', '{"user":{"id":1,"role":"admin"}}', ?, ?, '', '1')`,
		nowUnix, nowUnix+3600); err != nil {
		t.Fatalf("seed python session: %v", err)
	}
	if _, err := svc.GetSession(ctx, "legacy-blank"); err == nil {
		t.Fatalf("expected blank legacy session to be rejected")
	}
	if _, err := svc.GetSession(ctx, "legacy-python"); err == nil {
		t.Fatalf("expected python-shaped session to be rejected")
	}
	var remaining int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE session_id IN ('legacy-blank','legacy-python')`).Scan(&remaining); err != nil {
		t.Fatalf("count legacy sessions: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected invalid legacy sessions deleted, %d remain", remaining)
	}
	// Valid Go session survives cleanup.
	valid, err := svc.CreateSession(ctx, SessionData{UserID: "u-1", Username: "u1", Role: "user", AuthSource: "local"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO sessions (session_id, data, created_at, expires_at, signature, user_id) VALUES ('legacy-expired', '{}', ?, ?, '', '')`,
		nowUnix-7200, nowUnix-3600); err != nil {
		t.Fatalf("seed expired session: %v", err)
	}
	cleaned, err := svc.CleanupStaleSessions(ctx)
	if err != nil {
		t.Fatalf("CleanupStaleSessions: %v", err)
	}
	if cleaned < 1 {
		t.Fatalf("expected cleanup to remove stale rows, cleaned=%d", cleaned)
	}
	if _, err := svc.GetSession(ctx, valid.ID); err != nil {
		t.Fatalf("valid session should survive cleanup: %v", err)
	}
	// A stale row with a leftover cookie must not authenticate.
	req := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: "legacy-blank"})
	if _, err := svc.AuthenticateRequest(req); err == nil || !strings.Contains(err.Error(), "session") {
		t.Fatalf("expected stale cookie rejected, got %v", err)
	}
}

func TestFBZ0270HDHiveRoutesStayStrictlyAdminOnly(t *testing.T) {
	pluginsPerm := []string{"plugins", "requests_admin", "requests_approve", "gaps"}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/plugins/hdhive/fbz-slots"},
		{http.MethodPost, "/api/plugins/hdhive/fbz-slots"},
		{http.MethodPatch, "/api/plugins/hdhive/fbz-slots/slot-1"},
		{http.MethodDelete, "/api/plugins/hdhive/fbz-slots/slot-1"},
		{http.MethodPost, "/api/plugins/hdhive/fbz-slots/checkin-all"},
		{http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/auth/start"},
		{http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/auth/poll"},
		{http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/auth/revoke"},
		{http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/checkin"},
		{http.MethodGet, "/api/plugins/hdhive/storage-routing"},
		{http.MethodPut, "/api/plugins/hdhive/storage-routing"},
		{http.MethodGet, "/api/plugins/hdhive/accounts"},
		{http.MethodGet, "/api/plugins/hdhive/account-dirs"},
		{http.MethodPost, "/api/plugins/hdhive/preview-files"},
	} {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		if ok && subAdminAllows(pluginsPerm, pages, action) {
			t.Fatalf("expected %s %s to be strictly admin-only, but sub-admin was allowed (pages=%v action=%q)", tc.method, tc.path, pages, action)
		}
	}
}

func TestSubscriptionAssistantPluginRoutesStayStrictlyAdminOnly(t *testing.T) {
	pluginsPerm := []string{"plugins", "requests_admin", "requests_approve", "gaps"}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/plugins/subscription_assistant"},
		{http.MethodGet, "/api/plugins/subscription_assistant/status"},
		{http.MethodGet, "/api/plugins/subscription_assistant/config"},
		{http.MethodPut, "/api/plugins/subscription_assistant/config"},
		{http.MethodPost, "/api/plugins/subscription_assistant/config"},
		{http.MethodDelete, "/api/plugins/subscription_assistant/logs"},
		{http.MethodGet, "/api/plugin-center/panels/subscription_assistant"},
	} {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		if ok && subAdminAllows(pluginsPerm, pages, action) {
			t.Fatalf("expected %s %s to be strictly admin-only, but sub-admin was allowed (pages=%v action=%q)", tc.method, tc.path, pages, action)
		}
	}

	// Verify HTTP middleware denies sub-admin (403) and allows superadmin (200).
	enabled := true
	svc, _, mgr, _ := newTestAuthEnv(t, ServiceConfig{LocalAuthEnabled: &enabled})
	ctx := context.Background()
	subHash, err := HashPassword("SubAdminPass123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, permissions, is_enabled, created_at) VALUES (99, 'sub_sae', ?, 'sub_admin', '["plugins","gaps"]', 1, '2026-12-01T00:00:00Z')`,
		subHash); err != nil {
		t.Fatalf("seed subadmin: %v", err)
	}
	subSess, err := svc.CreateSession(ctx, SessionData{UserID: "local:99", Username: "sub_sae", Role: "sub_admin", AuthSource: "local"})
	if err != nil {
		t.Fatalf("create subadmin session: %v", err)
	}
	adminSess, err := svc.CreateSession(ctx, SessionData{UserID: "emby-admin-1", Username: "admin", Role: "admin", AuthSource: "emby"})
	if err != nil {
		t.Fatalf("create admin session: %v", err)
	}

	handler := svc.RequireAdminOrPermission()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	// Sanity-check that sub-admin really does pass an allowed generic /api/plugins/ route.
	okReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/plugins/view_report/status", nil)
	okReq.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: subSess.ID})
	okRR := httptest.NewRecorder()
	handler.ServeHTTP(okRR, okReq)
	if okRR.Code != http.StatusOK {
		t.Fatalf("expected subadmin GET /api/plugins/view_report/status => 200, got %d (body=%s)", okRR.Code, okRR.Body.String())
	}
	for _, path := range []string{
		"/api/plugins/subscription_assistant/status",
		"/api/plugins/subscription_assistant/config",
		"/api/plugin-center/panels/subscription_assistant",
	} {
		subReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local"+path, nil)
		subReq.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: subSess.ID})
		subRR := httptest.NewRecorder()
		handler.ServeHTTP(subRR, subReq)
		if subRR.Code != http.StatusForbidden {
			t.Fatalf("expected subadmin GET %s => 403, got %d (body=%s)", path, subRR.Code, subRR.Body.String())
		}

		adminReq := httptest.NewRequest(http.MethodGet, "http://mediahub.local"+path, nil)
		adminReq.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: adminSess.ID})
		adminRR := httptest.NewRecorder()
		handler.ServeHTTP(adminRR, adminReq)
		if adminRR.Code != http.StatusOK {
			t.Fatalf("expected admin GET %s => 200, got %d (body=%s)", path, adminRR.Code, adminRR.Body.String())
		}
	}
}
