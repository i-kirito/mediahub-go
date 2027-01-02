package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

// routePermissionRule maps an API path prefix to the page permissions that may
// access it. The first matching rule wins, so more specific prefixes must come
// before broader ones. A rule with a non-empty methods list only matches those
// HTTP methods; any other method falls through to the next rule.
type routePermissionRule struct {
	prefix      string
	pages       []string
	adminOnly   bool
	anySubAdmin bool
	methods     []string // empty means all methods
	action      string   // empty means derive from HTTP method
}

// subAdminRouteRules is the single source of truth for sub-admin API access.
//
// An API path that matches no rule is denied (default-deny). Anything that is
// not explicitly delegated to a page permission stays administrator-only, so
// new admin endpoints are safe by default.
//
// Rules that delegate access MUST come before any broader admin-only prefix
// they would otherwise be swallowed by.
var subAdminRouteRules = []routePermissionRule{
	// ---- Explicit sub-admin delegations (most specific first) ----

	// Public-safe settings subset used by the dashboard and ticket pages. The
	// full /api/settings surface stays behind the "settings" page permission.
	{prefix: "/api/settings/public", methods: []string{"GET"}, anySubAdmin: true},
	{prefix: "/api/settings/weather_greeting", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/settings", pages: []string{"settings"}},

	// Minimal user directory (id + display name + avatar tag) for page user
	// pickers. The management API /api/users stays behind "users".
	{prefix: "/api/users/directory", methods: []string{"GET"}, anySubAdmin: true},

	// Release notes and the shared notification inbox are available to every
	// authenticated sub-admin.
	{prefix: "/api/release-notes", methods: []string{"GET"}, anySubAdmin: true},
	{prefix: "/api/library/open/", methods: []string{"GET"}, anySubAdmin: true},
	{prefix: "/api/notifications", anySubAdmin: true},
	{prefix: "/api/system/version_check", methods: []string{"GET"}, anySubAdmin: true},

	// Dashboard widgets.
	{prefix: "/api/system/weather", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/system/network_summary", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/system/monitor", pages: []string{"dashboard", "settings"}},
	{prefix: "/api/dashboard/", pages: []string{"dashboard"}},
	{prefix: "/api/dashboard", pages: []string{"dashboard"}},
	{prefix: "/api/stats/dashboard", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/libraries", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/library_details", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/latest", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/recent", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/recent_added", pages: []string{"dashboard", "content", "details"}},
	{prefix: "/api/stats/live", pages: []string{"dashboard"}},
	{prefix: "/api/stats/overview", pages: []string{"dashboard"}},
	{prefix: "/api/stats/top_users", pages: []string{"dashboard", "details"}},
	{prefix: "/api/stats/top_users_list", pages: []string{"dashboard", "details"}},
	{prefix: "/api/stats/top_movies", pages: []string{"content", "dashboard"}},
	{prefix: "/api/stats/item_detail", pages: []string{"content", "dashboard", "details"}},
	{prefix: "/api/stats/poster_data", pages: []string{"dashboard", "details", "refine", "insight"}},
	{prefix: "/api/stats/clients", pages: []string{"dashboard", "clients"}},
	{prefix: "/api/stats/trend", pages: []string{"dashboard", "details"}},
	{prefix: "/api/stats/badges", pages: []string{"details", "dashboard"}},
	{prefix: "/api/stats/user_details", pages: []string{"details"}},
	{prefix: "/api/stats/monthly_stats", pages: []string{"details"}},
	{prefix: "/api/live", pages: []string{"dashboard"}},
	{prefix: "/api/clients/data", pages: []string{"dashboard", "clients"}},
	{prefix: "/api/clients/", pages: []string{"clients"}},
	{prefix: "/api/insight/quality", pages: []string{"refine", "insight", "dashboard"}},
	{prefix: "/api/insight/ignores", pages: []string{"refine", "insight", "dashboard"}},
	{prefix: "/api/insight/", pages: []string{"refine", "insight"}},
	{prefix: "/api/insight", pages: []string{"refine", "insight"}},
	{prefix: "/api/tasks", methods: []string{"GET"}, pages: []string{"dashboard", "settings"}},
	{prefix: "/api/tasks", pages: []string{"settings"}},
	{prefix: "/api/calendar/weekly", methods: []string{"GET"}, pages: []string{"dashboard", "calendar"}},
	{prefix: "/api/calendar/", pages: []string{"calendar"}},
	{prefix: "/api/calendar", pages: []string{"calendar"}},
	{prefix: "/api/search", pages: []string{"content", "gaps", "requests_admin", "dashboard"}},
	{prefix: "/api/library/search", pages: []string{"content", "gaps"}},
	{prefix: "/api/global-search", pages: []string{"content", "gaps", "dashboard"}},
	{prefix: "/api/requests/search", pages: []string{"content", "requests_admin", "requests_approve"}},
	{prefix: "/api/history/", methods: []string{"GET"}, pages: []string{"history", "details", "dashboard"}},
	{prefix: "/api/history", methods: []string{"GET"}, pages: []string{"history", "details", "dashboard"}},

	// User / library read surfaces for the users page.
	{prefix: "/api/routes", methods: []string{"GET"}, pages: []string{"users", "users:view", "bot", "settings"}},
	{prefix: "/api/manage/users", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/user/", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/libraries", methods: []string{"GET"}, pages: []string{"users", "users:view", "content", "details"}},
	{prefix: "/api/manage/tags", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/template/", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/invites", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/manage/115-binding", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/invites", methods: []string{"GET"}, pages: []string{"users", "users:view"}},
	{prefix: "/api/users", methods: []string{"GET"}, pages: []string{"users", "users:view"}},

	// Request tickets, feedback, FBZ native sync and approvals.
	{prefix: "/api/manage/requests/ai/approvals", pages: []string{"requests_approve"}},
	// FBZ native request sync: GET status/config is visible to both ticket roles,
	// config writes belong to requests_admin and manual runs to requests_approve.
	{prefix: "/api/manage/requests/fbz-sync/config", methods: []string{"GET"}, pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/manage/requests/fbz-sync/config", adminOnly: true},
	{prefix: "/api/manage/requests/fbz-sync/run", pages: []string{"requests_approve"}},
	{prefix: "/api/manage/requests/fbz-sync/status", pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/manage/requests/fbz-organizer", adminOnly: true},
	{prefix: "/api/manage/requests/auto/settings", methods: []string{"GET"}, pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/manage/requests/auto/settings", adminOnly: true},
	{prefix: "/api/manage/requests/auto/enqueue-pending", pages: []string{"requests_approve"}},
	{prefix: "/api/manage/requests", pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/manage/feedback", pages: []string{"requests_admin", "requests_approve"}},
	{prefix: "/api/notify/rules", pages: []string{"settings", "requests_admin", "requests_approve", "users", "users:view"}},

	// Notify mute management (settings page / tools menu).
	{prefix: "/api/notify_rules", pages: []string{"settings"}},
	{prefix: "/api/notify/", pages: []string{"settings"}},
	{prefix: "/api/notify", pages: []string{"settings"}},
	{prefix: "/api/pwa", pages: []string{"settings"}},

	// Messages and announcements.
	{prefix: "/api/manage/announcements", pages: []string{"messages"}},
	{prefix: "/api/announcements", pages: []string{"messages"}},
	{prefix: "/api/messages", pages: []string{"messages"}},
	{prefix: "/api/points", pages: []string{"points"}},

	// Media library maintenance.
	{prefix: "/api/gaps/download_hdhive", pages: []string{"gaps", "requests_admin", "requests_approve"}},
	{prefix: "/api/gaps/", pages: []string{"gaps"}},
	{prefix: "/api/gaps", pages: []string{"gaps"}},
	{prefix: "/api/dedupe/delete", pages: []string{"dedupe"}, action: "delete"},
	{prefix: "/api/dedupe/execute", pages: []string{"dedupe"}, action: "delete"},
	{prefix: "/api/dedupe/", pages: []string{"dedupe"}},
	{prefix: "/api/refiner/search/hdhive", methods: []string{"GET"}, pages: []string{"refine", "insight", "requests_admin", "requests_approve"}},
	{prefix: "/api/refiner/search/hdhive", pages: []string{"refine", "requests_admin", "requests_approve"}},
	// Legacy sub-admins holding only "insight" may read /api/refiner/* after /insight -> /refine merge,
	// while all refiner write/delete endpoints remain strictly restricted to "refine" (and "refine:delete" for DELETE).
	{prefix: "/api/refiner/", methods: []string{"GET"}, pages: []string{"refine", "insight"}},
	{prefix: "/api/refiner/", pages: []string{"refine"}},
	{prefix: "/api/download-center/clients", methods: []string{"GET"}, pages: []string{"downloads"}},
	{prefix: "/api/download-center/clients", adminOnly: true},
	{prefix: "/api/download-center/", pages: []string{"downloads"}},
	{prefix: "/api/proxy/clear_cache", pages: []string{"dashboard"}},

	// Audit, risk, bot.
	{prefix: "/api/audit", pages: []string{"audit"}},
	{prefix: "/api/risk", pages: []string{"risk"}},
	{prefix: "/api/bot/", pages: []string{"bot"}},
	{prefix: "/api/bot", pages: []string{"bot"}},

	// Plugin resource search / transfer surfaces shared with gaps, refine and
	// ticket pages (gaps / gaps:view / gaps:edit / requests_admin /
	// requests_approve / refine / plugins all map through these page keys).
	{prefix: "/api/plugins/hdhive/unlock/jobs", pages: []string{"plugins", "requests_admin", "requests_approve", "refine", "gaps"}},
	{prefix: "/api/plugins/hdhive/status", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hdhive/search", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hdhive/transfer", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hhkan/status", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hhkan/search", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hhkan/search_bt", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hhkan/bt", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hhkan/magnet", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},
	{prefix: "/api/plugins/hhkan/offline", pages: []string{"plugins", "gaps", "refine", "requests_admin", "requests_approve"}},

	// Aiying holds MTProto credentials/session import and must never be delegated
	// to a page permission; keep it ahead of the /api/plugins/ fallback below.
	{prefix: "/api/plugins/aiying", adminOnly: true},
	// FBZ v0.2.70+ HDHive multi-slot management, storage routing, account browsing
	// and 0-point file preview endpoints stay strictly admin-only.
	{prefix: "/api/plugins/hdhive/fbz-slots", adminOnly: true},
	{prefix: "/api/plugins/hdhive/fbz/", adminOnly: true},
	{prefix: "/api/plugins/hdhive/storage-routing", adminOnly: true},
	{prefix: "/api/plugins/hdhive/accounts", methods: []string{"GET"}, adminOnly: true},
	{prefix: "/api/plugins/hdhive/account-dirs", adminOnly: true},
	{prefix: "/api/plugins/hdhive/preview-files", adminOnly: true},
	// Subscription Assistant Enhanced controls subscription lifecycle automation,
	// download cleanup, and management policies; keep it strictly admin-only.
	{prefix: "/api/plugins/subscription_assistant", adminOnly: true},
	{prefix: "/api/plugin-center/panels/subscription_assistant", adminOnly: true},
	{prefix: "/api/plugins/", pages: []string{"plugins"}},
	{prefix: "/api/plugins", pages: []string{"plugins"}},
	{prefix: "/api/plugin-center/", pages: []string{"plugins"}},

	// ---- Administrator-only surfaces ----
	{prefix: "/api/db", adminOnly: true},
	{prefix: "/api/auth/local-users", adminOnly: true},
	{prefix: "/api/auth/settings", adminOnly: true},
	{prefix: "/api/system/transfer-settings", methods: []string{"GET"}, pages: []string{"refine", "insight", "settings"}},
	{prefix: "/api/system/transfer-settings", adminOnly: true},
	{prefix: "/api/system/", adminOnly: true},
	{prefix: "/api/system", adminOnly: true},
	{prefix: "/api/settings/", adminOnly: true},
	{prefix: "/api/settings", adminOnly: true},
	{prefix: "/api/routes", adminOnly: true},
	{prefix: "/api/users", adminOnly: true},
	{prefix: "/api/stats", adminOnly: true},
	{prefix: "/api/history", adminOnly: true},
	{prefix: "/api/download-center/clients", adminOnly: true},
	{prefix: "/api/manage/announcements", adminOnly: true},
	{prefix: "/api/manage/tags", adminOnly: true},
	{prefix: "/api/manage/template", adminOnly: true},
	{prefix: "/api/manage/invites", adminOnly: true},
	{prefix: "/api/manage/invite", adminOnly: true},
	{prefix: "/api/manage/115-binding", adminOnly: true},
	{prefix: "/api/manage/audit_logs", adminOnly: true},
	{prefix: "/api/manage/users", adminOnly: true},
	{prefix: "/api/manage/user", adminOnly: true},
	{prefix: "/api/manage/requests/fbz-sync", adminOnly: true},
	{prefix: "/api/manage/libraries", adminOnly: true},
	{prefix: "/api/invites", adminOnly: true},
	{prefix: "/api/notify_rules", adminOnly: true},
	{prefix: "/api/notify", adminOnly: true},
	{prefix: "/api/announcements", adminOnly: true},
	{prefix: "/api/messages", adminOnly: true},
	{prefix: "/api/points", adminOnly: true},
	{prefix: "/api/lottery", adminOnly: true},
	{prefix: "/api/wheel", adminOnly: true},
	{prefix: "/api/scratch", adminOnly: true},
	{prefix: "/api/slot", adminOnly: true},
	{prefix: "/api/guess", adminOnly: true},
	{prefix: "/api/plugins/emby_restart", adminOnly: true},
	{prefix: "/api/plugins/notify_template", adminOnly: true},
	{prefix: "/api/plugins/smart_collections", adminOnly: true},
	{prefix: "/api/plugins/user_backup", adminOnly: true},
	{prefix: "/api/plugins/view_report", adminOnly: true},
	{prefix: "/api/plugins/tg_channel_monitor", adminOnly: true},
	{prefix: "/api/plugins/quark115", adminOnly: true},
	{prefix: "/api/plugins/cloud115", adminOnly: true},
	{prefix: "/api/plugins/hdhive/checkin", adminOnly: true},
	{prefix: "/api/plugins/hdhive/auto-checkin", adminOnly: true},
	{prefix: "/api/plugins/hdhive/checkins", adminOnly: true},
	{prefix: "/api/plugins/hdhive/unlock-history", adminOnly: true},
	{prefix: "/api/plugins/hdhive/unlock", adminOnly: true},
	{prefix: "/api/plugins/hdhive/accounts", adminOnly: true},
	{prefix: "/api/plugins/hdhive/dashboard", adminOnly: true},
	{prefix: "/api/plugins/hdhive/oauth", adminOnly: true},
	{prefix: "/api/plugins/hdhive/settings", adminOnly: true},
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
		if rule.anySubAdmin {
			return []string{"*"}, action, true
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
	return normalizePermissionList(perms), true
}

// normalizePermissionList trims, lower-cases and de-duplicates stored
// permission keys so grants such as "Gaps" or " gaps " still match.
func normalizePermissionList(perms []string) []string {
	out := make([]string, 0, len(perms))
	seen := make(map[string]struct{}, len(perms))
	for _, p := range perms {
		key := strings.ToLower(strings.TrimSpace(p))
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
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

// SubAdminHasPage reports whether p holds at least one of the given page
// permissions. Administrators always hold every page.
func SubAdminHasPage(p *Principal, pages ...string) bool {
	if p == nil {
		return false
	}
	if p.IsAdmin() {
		return true
	}
	return subAdminAllows(p.Permissions, pages, "view")
}
