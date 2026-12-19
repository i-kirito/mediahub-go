package auth

import (
	"net/http"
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
		{http.MethodGet, "/api/dashboard/init", true, []string{"dashboard"}, "view"},
		{http.MethodGet, "/api/stats/dashboard", true, []string{"dashboard", "content", "details"}, "view"},
		{http.MethodGet, "/api/stats/top_movies", true, []string{"content", "dashboard"}, "view"},
		{http.MethodPost, "/api/gaps/ignore", true, []string{"gaps"}, "edit"},
		{http.MethodGet, "/api/manage/requests", true, []string{"requests_admin", "requests_approve"}, "view"},
		{http.MethodPost, "/api/manage/requests/ai/approvals/1/approve", true, []string{"requests_approve"}, "edit"},
		{http.MethodPost, "/api/dedupe/delete", true, []string{"dedupe"}, "delete"},
		{http.MethodGet, "/api/manage/users", true, []string{"users", "users:view"}, "view"},
		{http.MethodPost, "/api/manage/users", false, nil, ""},
		{http.MethodGet, "/api/settings", true, []string{"dashboard", "settings", "requests_admin", "requests_approve"}, "view"},
		{http.MethodGet, "/api/settings/ai-llm", false, nil, ""},
		{http.MethodPost, "/api/settings", false, nil, ""},
		{http.MethodGet, "/api/db/health", false, nil, ""},
		{http.MethodGet, "/api/system/transfer-settings", false, nil, ""},
		{http.MethodGet, "/api/release-notes", true, []string{"*"}, "view"},
		{http.MethodGet, "/api/plugins/hdhive/unlock/jobs", true, []string{"plugins", "requests_admin", "refine"}, "view"},
		{http.MethodGet, "/api/plugins/cloud115/config", true, []string{"plugins"}, "view"},
		{http.MethodGet, "/api/unknown/thing", false, nil, ""},
	}
	for _, tc := range cases {
		pages, action, ok := subAdminRoutePermission(tc.method, tc.path)
		if ok != tc.ok {
			t.Fatalf("%s %s: ok=%v want %v", tc.method, tc.path, ok, tc.ok)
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
	}
	for _, tc := range cases {
		if got := subAdminAllows(tc.perms, tc.pages, tc.action); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
