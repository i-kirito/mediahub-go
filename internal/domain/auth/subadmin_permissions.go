package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// routePermissionRule maps an API path prefix to the page permissions that may
// access it. The first matching rule wins, so more specific prefixes must come
// before broader ones.
type routePermissionRule struct {
	prefix      string
	pages       []string
	adminOnly   bool
	anySubAdmin bool
	methods     []string // empty means all methods
	action      string   // empty means derive from HTTP method
}

var subAdminRouteRules = []routePermissionRule{
	// Credentials and destructive system operations stay administrator-only.
	{prefix: "/api/db", adminOnly: true},
	{prefix: "/api/system/transfer-settings", adminOnly: true},
	{prefix: "/api/download-center/clients", adminOnly: true},
	{prefix: "/api/auth/local-users", adminOnly: true},
	{prefix: "/api/auth/settings", adminOnly: true},

	// Any authenticated sub-admin may read release notes and report frontend events.
	{prefix: "/api/release-notes", methods: []string{"GET"}, anySubAdmin: true},
	{prefix: "/api/operations/frontend-events", anySubAdmin: true},
	{prefix: "/api/notifications", methods: []string{"GET", "POST"}, anySubAdmin: true},

	// Dashboard and analytics.
	{prefix: "/api/dashboard/", pages: []string{"dashboard"}},
	{prefix: "/api/dashboard", pages: []string{"dashboard"}},
	{prefix: "/api/stats/dashboard", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/libraries", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/library_details", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/latest", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/recent", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/live", pages: []string{"dashboard"}},
	{prefix: "/api/stats/overview", pages: []string{"dashboard"}},
	{prefix: "/api/stats/top_users", pages: []string{"dashboard", "details"}},
	{prefix: "/api/stats/top_movies", pages: []string{"content", "dashboard"}},
	{prefix: "/api/stats/item_detail", pages: []string{"content", "dashboard", "details"}},
	{prefix: "/api/stats/poster_data", pages: []string{"dashboard", "details", "insight"}},
	{prefix: "/api/stats/clients", pages: []string{"dashboard", "clients"}},
	{prefix: "/api/stats/trend", pages: []string{"dashboard", "details"}},
	{prefix: "/api/stats/badges", pages: []string{"details", "dashboard"}},
	{prefix: "/api/stats/user_details", pages: []string{"details"}},
	{prefix: "/api/stats/monthly_stats", pages: []string{"details"}},
	{prefix: "/api/live", pages: []string{"dashboard"}},
	{prefix: "/api/clients/data", pages: []string{"dashboard", "clients"}},
	{prefix: "/api/clients/", pages: []string{"clients"}},
	{prefix: "/api/insight/quality", pages: []string{"insight", "dashboard"}},
	{prefix: "/api/insight/ignores", pages: []string{"insight", "dashboard"}},
	{prefix: "/api/insight/", pages: []string{"insight"}},
	{prefix: "/api/system/monitor", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/system/network_summary", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/system/weather", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/settings/weather_greeting", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/settings/", adminOnly: true},
	{prefix: "/api/settings", methods: []string{"GET"}, pages: []string{"dashboard", "settings", "requests_admin", "requests_approve"}},
	{prefix: "/api/settings", adminOnly: true},
	{prefix: "/api/tasks", methods: []string{"GET"}, pages: []string{"dashboard", "settings", "operations"}},
	{prefix: "/api/tasks", pages: []string{"operations", "settings"}},
	{prefix: "/api/calendar/weekly", methods: []string{"GET"}, pages: []string{"dashboard", "calendar"}},
	{prefix: "/api/calendar/", pages: []string{"calendar"}},
	{prefix: "/api/calendar", pages: []string{"calendar"}},
	{prefix: "/api/requests/search", pages: []string{"content", "requests_admin", "requests_approve"}},
	{prefix: "/api/proxy/clear_cache", pages: []string{"dashboard"}},
	{prefix: "/api/search", pages: []string{"content", "gaps", "requests_admin", "dashboard"}},
	{prefix: "/api/library/search", pages: []string{"content", "gaps"}},
	{prefix: "/api/global-search", pages: []string{"content", "gaps", "dashboard"}},
	{prefix: "/api/history/", methods: []string{"GET"}, pages: []string{"history", "details", "dashboard"}},
	{prefix: "/api/history", methods: []string{"GET"}, pages: []string{"history", "details", "dashboard"}},
	{prefix: "/api/history", adminOnly: true},

	// User management is read-only for sub-admins; writes stay administrator-only.
	{prefix: "/api/manage/users", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/users", adminOnly: true},
	{prefix: "/api/manage/user/", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/user/", adminOnly: true},
	{prefix: "/api/manage/libraries", methods: []string{"GET"}, pages: []string{"users", "users:view", "content", "details"}},
	{prefix: "/api/manage/libraries", adminOnly: true},
	{prefix: "/api/manage/tags", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/tags", adminOnly: true},
	{prefix: "/api/manage/template/", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/template/", adminOnly: true},
	{prefix: "/api/manage/invites", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/invites", adminOnly: true},
	{prefix: "/api/manage/115-binding", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/115-binding", adminOnly: true},
	{prefix: "/api/invites", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/invites", adminOnly: true},
	{prefix: "/api/routes", methods: []string{"GET"}, pages: []string{"users", "users:view", "bot", "settings"}},
	{prefix: "/api/users", methods: []string{"GET"}, pages: []string{"users", "users:view", "content", "details", "dashboard", "requests_admin", "requests_approve", "gaps", "history"}},
	{prefix: "/api/users", adminOnly: true},

	// Requests and feedback.
	{prefix: "/api/manage/requests/ai/approvals", pages: []string{"requests_approve"}},
	{prefix: "/api/manage/requests", pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/manage/feedback", pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/manage/announcements", pages: []string{"messages"}},

	// Media library maintenance.
	{prefix: "/api/gaps/download_hdhive", pages: []string{"gaps", "requests_admin", "requests_approve"}},
	{prefix: "/api/gaps/", pages: []string{"gaps"}},
	{prefix: "/api/dedupe/delete", pages: []string{"dedupe"}, action: "delete"},
	{prefix: "/api/dedupe/execute", pages: []string{"dedupe"}, action: "delete"},
	{prefix: "/api/dedupe/", pages: []string{"dedupe"}},
	{prefix: "/api/refiner/search/hdhive", pages: []string{"refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/refiner/", pages: []string{"refine"}},
	{prefix: "/api/download-center/", pages: []string{"downloads"}},

	// Operations, audit, risk, bot and plugins.
	{prefix: "/api/operations/", pages: []string{"operations", "settings"}},
	{prefix: "/api/operations", pages: []string{"operations", "settings"}},
	{prefix: "/api/audit", pages: []string{"audit"}},
	{prefix: "/api/risk", pages: []string{"risk"}},
	{prefix: "/api/bot/", pages: []string{"bot"}},
	{prefix: "/api/plugins/hdhive/unlock/jobs", pages: []string{"plugins", "requests_admin", "refine"}},
	{prefix: "/api/plugins/", pages: []string{"plugins"}},
	{prefix: "/api/plugin-center/", pages: []string{"plugins"}},
	{prefix: "/api/notify/rules", pages: []string{"settings", "requests_admin", "requests_approve"}},
	{prefix: "/api/notify", pages: []string{"settings"}},
}

// subAdminRoutePermission resolves the page permissions and action required for
// one API request.
func subAdminRoutePermission(method, path string) ([]string, string, bool) {
	m := strings.ToUpper(strings.TrimSpace(method))
	p := strings.TrimSpace(path)
	if p == "" {
		return nil, "", false
	}
	for _, rule := range subAdminRouteRules {
		if !strings.HasPrefix(p, rule.prefix) {
			continue
		}
		if len(rule.methods) > 0 && !containsStringFold(rule.methods, m) {
			continue
		}
		if rule.adminOnly {
			return nil, "", false
		}
		if rule.anySubAdmin {
			return []string{"*"}, "view", true
		}
		action := rule.action
		if action == "" {
			switch m {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				action = "view"
			case http.MethodDelete:
				action = "delete"
			default:
				action = "edit"
			}
		}
		return rule.pages, action, true
	}
	return nil, "", false
}

func containsStringFold(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}

// subAdminAllows evaluates persisted permissions against required pages/action.
func subAdminAllows(perms []string, pages []string, action string) bool {
	for _, p := range perms {
		if strings.EqualFold(strings.TrimSpace(p), "all") {
			return true
		}
	}
	for _, page := range pages {
		page = strings.TrimSpace(page)
		if page == "" {
			continue
		}
		if page == "*" {
			return true
		}
		if strings.Contains(page, ":") {
			if action == "view" && hasExactPerm(perms, page) {
				return true
			}
			continue
		}
		if hasExactPerm(perms, page) {
			// Legacy page grants keep view + edit; destructive deletes need an
			// explicit page:delete grant.
			if action != "delete" {
				return true
			}
		}
		if hasExactPerm(perms, page+":"+action) {
			return true
		}
		if action == "view" && (hasExactPerm(perms, page+":edit") || hasExactPerm(perms, page+":delete")) {
			return true
		}
	}
	return false
}

func hasExactPerm(perms []string, target string) bool {
	for _, p := range perms {
		if strings.EqualFold(strings.TrimSpace(p), target) {
			return true
		}
	}
	return false
}

// persistedSubAdminPermissions re-reads the local account on every request so
// permission changes and account disabling take effect immediately.
func (s *Service) persistedSubAdminPermissions(ctx context.Context, p *Principal) ([]string, bool) {
	if s == nil || s.reader == nil || p == nil {
		return nil, false
	}
	id, ok := parseLocalUserID(p.UserID)
	if !ok {
		return nil, false
	}
	var isEnabled int
	var role, permsRaw string
	if err := s.reader.QueryRowContext(ctx,
		`SELECT COALESCE(is_enabled, 1), COALESCE(role, ''), COALESCE(permissions, '[]')
		 FROM local_users WHERE id = ?`, id).Scan(&isEnabled, &role, &permsRaw); err != nil {
		return nil, false
	}
	if isEnabled == 0 || !strings.EqualFold(strings.TrimSpace(role), "sub_admin") {
		return nil, false
	}
	var perms []string
	if err := json.Unmarshal([]byte(permsRaw), &perms); err != nil {
		return nil, false
	}
	return perms, true
}

// RequireAdminOrPermission allows administrators and active local sub-admins
// whose persisted permissions cover the requested route.
func (s *Service) RequireAdminOrPermission() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return s.RequireAuth()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := PrincipalFromContext(r.Context())
			if p != nil && p.IsAdmin() {
				next.ServeHTTP(w, r)
				return
			}
			if p == nil || !strings.EqualFold(strings.TrimSpace(p.Role), "sub_admin") || !strings.EqualFold(strings.TrimSpace(p.AuthSource), "local") {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "forbidden",
					"message": "administrator role required",
				})
				return
			}
			perms, ok := s.persistedSubAdminPermissions(r.Context(), p)
			if !ok {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "forbidden",
					"message": "账号不可用或角色已变更，请重新登录",
				})
				return
			}
			p.Permissions = append([]string(nil), perms...)
			r = r.WithContext(WithPrincipal(r.Context(), p))
			pages, action, mapped := subAdminRoutePermission(r.Method, r.URL.Path)
			if !mapped || !subAdminAllows(perms, pages, action) {
				writeAuthJSON(w, http.StatusForbidden, map[string]any{
					"error":   "forbidden",
					"message": "无此页面权限",
				})
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

// SubAdminCanAccessRequest reports whether p may access r under the persisted
// sub-admin permission rules. It is used by handlers that also keep an inline
// administrator check for defense in depth.
func SubAdminCanAccessRequest(r *http.Request, p *Principal) bool {
	if p == nil {
		return false
	}
	if p.IsAdmin() {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(p.Role), "sub_admin") || !strings.EqualFold(strings.TrimSpace(p.AuthSource), "local") {
		return false
	}
	pages, action, ok := subAdminRoutePermission(r.Method, r.URL.Path)
	if !ok {
		return false
	}
	return subAdminAllows(p.Permissions, pages, action)
}
