package sysops

import (
	"fmt"
	"net/http"
	"testing"
)

// TestManageUsersListNoTruncation guards the users page contract: the frontend
// (static/js/users.js) renders pagination and filtering client-side and only
// trusts server pagination when the response sets server_managed=true, so the
// Go list endpoints must return the complete user roster. A 200-cap truncation
// would silently hide users on large instances.
func TestManageUsersListNoTruncation(t *testing.T) {
	svc, emby, _ := setupCompatTestService(t, false)
	const bulk = 250 // beyond the historical 200 maxPageLimit cap
	for i := 0; i < bulk; i++ {
		id := fmt.Sprintf("bulk-%03d", i)
		emby.users[id] = EmbyUser{ID: id, Name: fmt.Sprintf("user%03d", i)}
	}
	h := svc.Routes()

	for _, path := range []string{"/api/manage/users", "/api/users"} {
		rr := doReq(t, h, http.MethodGet, path, nil)
		m := assertStatusSuccess(t, rr, path)
		items, _ := m["data"].([]any)
		if items == nil {
			items, _ = m["items"].([]any)
		}
		if len(items) < bulk {
			t.Fatalf("%s returned %d users, want >= %d (truncation regression)", path, len(items), bulk)
		}
		if int(m["total"].(float64)) < bulk {
			t.Fatalf("%s total=%v want >= %d", path, m["total"], bulk)
		}
	}
}