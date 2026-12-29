package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
)

func newPagePermissionEngine(t *testing.T) *TemplateEngine {
	t.Helper()
	tplDir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(tplDir, name), []byte(fmt.Sprintf(`<div data-template="%s">{{ active_page }}</div>`, name)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, rt := range Stage1PageRoutes {
		write(rt.Template)
	}
	for _, rt := range Stage23PageRoutes {
		write(rt.Template)
	}
	for _, rt := range PortalPageRoutes {
		write(rt.Template)
	}
	return NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{tplDir},
		HotReload:    false,
		AppVersion:   "2.0.0-test",
	})
}

func doPageRequest(h http.Handler, method, path string, p *auth.Principal) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://mediahub.local"+path, nil)
	if p != nil {
		req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSubAdminPagePermissionEnforcement(t *testing.T) {
	eng := newPagePermissionEngine(t)
	r := chi.NewRouter()
	authMW := func(next http.Handler) http.Handler { return next }
	isAuthed := func(req *http.Request) bool {
		_, ok := auth.PrincipalFromContext(req.Context())
		return ok
	}
	eng.MountStage1PagesWithAuth(r, authMW, isAuthed)
	eng.MountStage23PagesWithAuth(r, authMW, isAuthed)

	mediahub := &auth.Principal{
		UserID: "local:2", Username: "mediahub", Role: "sub_admin", AuthSource: "local",
		Permissions: []string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"},
	}
	admin := &auth.Principal{UserID: "local-admin", Username: "admin", Role: "admin", AuthSource: "local"}

	for _, path := range []string{"/", "/content", "/gaps?legacy=1", "/refine", "/refiner", "/requests_admin?legacy=1", "/about"} {
		if rec := doPageRequest(r, http.MethodGet, path, mediahub); rec.Code != http.StatusOK {
			t.Fatalf("mediahub GET %s = %d want 200", path, rec.Code)
		}
	}
	if rec := doPageRequest(r, http.MethodGet, "/gaps", mediahub); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/subscriptions?tab=gaps" {
		t.Fatalf("mediahub GET /gaps = %d Location=%q want 302 /subscriptions?tab=gaps", rec.Code, rec.Header().Get("Location"))
	}
	if rec := doPageRequest(r, http.MethodGet, "/requests_admin", mediahub); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/subscriptions?tab=requests" {
		t.Fatalf("mediahub GET /requests_admin = %d Location=%q want 302 /subscriptions?tab=requests", rec.Code, rec.Header().Get("Location"))
	}
	// Legacy /insight redirects 302 Found to /refine (including safe query pass-through and open-redirect defense).
	if rec := doPageRequest(r, http.MethodGet, "/insight", mediahub); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/refine" {
		t.Fatalf("mediahub GET /insight = %d Location=%q, want 302 /refine", rec.Code, rec.Header().Get("Location"))
	}
	if rec := doPageRequest(r, http.MethodGet, "/insight?search=Dune", mediahub); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/refine?search=Dune" {
		t.Fatalf("mediahub GET /insight?search=Dune = %d Location=%q, want 302 /refine?search=Dune", rec.Code, rec.Header().Get("Location"))
	}
	if rec := doPageRequest(r, http.MethodGet, "/insight?//evil.example=1&next=https://evil.example", mediahub); rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/refine?") {
		t.Fatalf("open-redirect defense failed: %d Location=%q", rec.Code, rec.Header().Get("Location"))
	}
	// A legacy sub-admin holding ONLY "insight" can still open /refine and /refiner.
	legacyInsightSub := &auth.Principal{UserID: "local:9", Username: "legacy_insight", Role: "sub_admin", AuthSource: "local", Permissions: []string{"insight"}}
	for _, path := range []string{"/refine", "/refiner"} {
		if rec := doPageRequest(r, http.MethodGet, path, legacyInsightSub); rec.Code != http.StatusOK {
			t.Fatalf("legacy insight sub_admin GET %s = %d want 200", path, rec.Code)
		}
	}
	for _, path := range []string{"/settings", "/system", "/users", "/users_manage", "/plugins", "/audit", "/bot", "/points", "/clients", "/calendar", "/downloads", "/dedupe", "/details", "/history"} {
		if rec := doPageRequest(r, http.MethodGet, path, mediahub); rec.Code != http.StatusForbidden {
			t.Fatalf("mediahub GET %s = %d want 403", path, rec.Code)
		}
	}
	if rec := doPageRequest(r, http.MethodGet, "/operations", admin); rec.Code != http.StatusNotFound {
		t.Fatalf("retired GET /operations = %d want 404", rec.Code)
	}
	// A sub-admin with only requests_approve can open the ticket hall (302 to subscriptions?tab=requests, or 200 with ?legacy=1).
	approver := &auth.Principal{UserID: "local:3", Username: "approver", Role: "sub_admin", AuthSource: "local", Permissions: []string{"requests_approve"}}
	if rec := doPageRequest(r, http.MethodGet, "/requests_admin", approver); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/subscriptions?tab=requests" {
		t.Fatalf("approver GET /requests_admin = %d Location=%q want 302 /subscriptions?tab=requests", rec.Code, rec.Header().Get("Location"))
	}
	if rec := doPageRequest(r, http.MethodGet, "/requests_admin?legacy=1", approver); rec.Code != http.StatusOK {
		t.Fatalf("approver GET /requests_admin?legacy=1 = %d want 200", rec.Code)
	}
	if rec := doPageRequest(r, http.MethodGet, "/gaps", approver); rec.Code != http.StatusForbidden {
		t.Fatalf("approver GET /gaps = %d want 403", rec.Code)
	}
	if rec := doPageRequest(r, http.MethodGet, "/gaps?legacy=1", approver); rec.Code != http.StatusForbidden {
		t.Fatalf("approver GET /gaps?legacy=1 = %d want 403", rec.Code)
	}
	// /plugins is AdminOnly and stays closed to non-admin accounts even with the
	// plugins permission (API scope is handled separately by subAdminRouteRules).
	pluginAdmin := &auth.Principal{UserID: "local:4", Username: "plug", Role: "sub_admin", AuthSource: "local", Permissions: []string{"plugins"}}
	if rec := doPageRequest(r, http.MethodGet, "/plugins", pluginAdmin); rec.Code != http.StatusForbidden {
		t.Fatalf("plugin sub_admin GET /plugins = %d want 403", rec.Code)
	}
	// Administrators keep full page access.
	for _, path := range []string{"/", "/settings", "/plugins", "/users", "/audit"} {
		if rec := doPageRequest(r, http.MethodGet, path, admin); rec.Code != http.StatusOK {
			t.Fatalf("admin GET %s = %d want 200", path, rec.Code)
		}
	}
	// Unauthenticated visitors are redirected to /login.
	if rec := doPageRequest(r, http.MethodGet, "/gaps", nil); rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("anonymous GET /gaps = %d want 307", rec.Code)
	}
}

func TestRealLayoutNavPermissionsForMediahub(t *testing.T) {
	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{filepath.Join("..", "..", "frontend", "templates")},
		HotReload:    false,
		AppVersion:   "2.0.15",
	})
	mediahub := &auth.Principal{
		UserID: "local:2", Username: "mediahub", Role: "sub_admin", AuthSource: "local",
		Permissions: []string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"},
	}
	req := httptest.NewRequest(http.MethodGet, "http://mediahub.local/", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), mediahub))
	rec := httptest.NewRecorder()
	eng.RenderPage(rec, req, "index.html", map[string]any{"active_page": "dashboard", "page_title": "仪表盘"})
	if rec.Code != http.StatusOK {
		t.Fatalf("index render = %d: %s", rec.Code, rec.Body.String()[:min(500, rec.Body.Len())])
	}
	body := rec.Body.String()
	linkClass := func(href string) string {
		re := regexp.MustCompile(`<a href="` + regexp.QuoteMeta(href) + `" class="([^"]*)"`)
		m := re.FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("nav link %s not found", href)
		}
		return m[1]
	}
	if strings.Contains(body, `href="/requests_admin"`) {
		t.Fatalf("consolidated /requests_admin nav link must not appear in layout.html sidebar")
	}
	if strings.Contains(body, `href="/operations"`) {
		t.Fatalf("retired /operations nav link must not appear in layout.html")
	}
	if !strings.Contains(linkClass("/settings"), "hidden") {
		t.Fatalf("settings nav should be hidden for mediahub: %s", linkClass("/settings"))
	}
	if strings.Contains(body, `href="/gaps"`) {
		t.Fatalf("consolidated /gaps nav link must not appear in layout.html sidebar")
	}
	if !strings.Contains(body, `href="/subscriptions"`) {
		t.Fatalf("consolidated /subscriptions nav link must appear in layout.html")
	}
	if strings.Contains(linkClass("/subscriptions"), "hidden") {
		t.Fatalf("subscriptions nav unexpectedly hidden for mediahub (holds gaps/requests_admin): %s", linkClass("/subscriptions"))
	}
	if strings.Contains(linkClass("/refine"), "hidden") {
		t.Fatalf("refine nav unexpectedly hidden for mediahub: %s", linkClass("/refine"))
	}
	if strings.Contains(body, `href="/insight"`) {
		t.Fatalf("retired /insight nav link must not appear in layout.html")
	}
}

func TestRealLayoutNavPermissionsHiddenClassTokenSeparation(t *testing.T) {
	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{filepath.Join("..", "..", "frontend", "templates")},
		HotReload:    false,
		AppVersion:   "2.0.15",
	})
	approver := &auth.Principal{
		UserID:      "local:3",
		Username:    "approver",
		Role:        "sub_admin",
		AuthSource:  "local",
		Permissions: []string{"requests_approve"},
	}
	req := httptest.NewRequest(http.MethodGet, "http://mediahub.local/requests_admin", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), approver))
	rec := httptest.NewRecorder()
	eng.RenderPage(rec, req, "index.html", map[string]any{"active_page": "requests_admin", "page_title": "工单大厅"})
	if rec.Code != http.StatusOK {
		t.Fatalf("index render = %d: %s", rec.Code, rec.Body.String()[:min(500, rec.Body.Len())])
	}
	body := rec.Body.String()

	hasExactToken := func(tokens []string, want string) bool {
		for _, tok := range tokens {
			if tok == want {
				return true
			}
		}
		return false
	}

	// Both desktop sidebar and mobile drawer /refine links must contain standalone "hidden" token without class gluing.
	reRefine := regexp.MustCompile(`<a href="/refine" class="([^"]*)"`)
	matches := reRefine.FindAllStringSubmatch(body, -1)
	if len(matches) != 2 {
		t.Fatalf("expected 2 /refine nav links (desktop + mobile), found %d", len(matches))
	}
	for i, m := range matches {
		classAttr := m[1]
		tokens := strings.Fields(classAttr)
		if !hasExactToken(tokens, "hidden") {
			t.Fatalf("/refine link #%d missing standalone hidden class token: %q", i, classAttr)
		}
		for _, tok := range tokens {
			if tok != "hidden" && strings.HasSuffix(tok, "hidden") {
				t.Fatalf("/refine link #%d has glued hidden class token %q in %q", i, tok, classAttr)
			}
		}
	}

	// Ensure no nav link in layout.html has glued "...hidden" class tokens.
	reNavLink := regexp.MustCompile(`<a href="[^"]*" class="([^"]*nav-item[^"]*)"`)
	for _, m := range reNavLink.FindAllStringSubmatch(body, -1) {
		for _, tok := range strings.Fields(m[1]) {
			if tok != "hidden" && strings.HasSuffix(tok, "hidden") && !strings.HasPrefix(tok, "md:") && !strings.HasPrefix(tok, "sm:") && !strings.HasPrefix(tok, "lg:") && !strings.HasPrefix(tok, "overflow-") {
				t.Fatalf("nav link has glued hidden token %q in class=%q", tok, m[1])
			}
		}
	}
}

func TestRealTemplatesRenderForAllPages(t *testing.T) {
	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{filepath.Join("..", "..", "frontend", "templates")},
		HotReload:    false,
		AppVersion:   "2.0.15",
	})
	r := chi.NewRouter()
	authMW := func(next http.Handler) http.Handler { return next }
	isAuthed := func(req *http.Request) bool {
		_, ok := auth.PrincipalFromContext(req.Context())
		return ok
	}
	eng.MountStage1PagesWithAuth(r, authMW, isAuthed)
	eng.MountStage23PagesWithAuth(r, authMW, isAuthed)

	admin := &auth.Principal{UserID: "local-admin", Username: "admin", Role: "admin", AuthSource: "local"}
	mediahub := &auth.Principal{
		UserID: "local:2", Username: "mediahub", Role: "sub_admin", AuthSource: "local",
		Permissions: []string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"},
	}
	routes := append(append([]Stage1PageRoute{}, Stage1PageRoutes...), Stage23PageRoutes...)
	for _, rt := range routes {
		if rt.Path == "/login" {
			continue
		}
		targetPath := rt.Path
		if rt.Path == "/gaps" || rt.Path == "/requests_admin" {
			targetPath = rt.Path + "?legacy=1"
		}
		rec := doPageRequest(r, http.MethodGet, targetPath, admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin render %s = %d: %s", targetPath, rec.Code, rec.Body.String())
		}
		want := http.StatusForbidden
		if rt.Path == "/subscriptions" {
			want = http.StatusFound
		} else if len(rt.Permissions) == 0 || (!rt.AdminOnly && auth.SubAdminHasPage(mediahub, rt.Permissions...)) {
			want = http.StatusOK
		}
		rec = doPageRequest(r, http.MethodGet, targetPath, mediahub)
		if rec.Code != want {
			t.Fatalf("mediahub render %s = %d want %d: %s", targetPath, rec.Code, want, rec.Body.String())
		}
		if rt.Path == "/subscriptions" {
			for _, allowedTab := range []string{"/subscriptions?tab=gaps", "/subscriptions?tab=requests"} {
				tabRec := doPageRequest(r, http.MethodGet, allowedTab, mediahub)
				if tabRec.Code != http.StatusOK {
					t.Fatalf("mediahub render %s = %d want 200", allowedTab, tabRec.Code)
				}
			}
			for _, deniedTab := range []string{"/subscriptions?tab=contents", "/subscriptions?tab=providers"} {
				tabRec := doPageRequest(r, http.MethodGet, deniedTab, mediahub)
				if tabRec.Code != http.StatusForbidden {
					t.Fatalf("mediahub render %s = %d want 403", deniedTab, tabRec.Code)
				}
			}
		}
		if rt.Path == "/refine" {
			body := rec.Body.String()
			for _, needle := range []string{"画质与洗版", "qualityMatrixPanel", "btnQualityMatrixToggle", "refineRecycleModal", "refineIgnoredCountBadge"} {
				if !strings.Contains(body, needle) {
					t.Fatalf("unified /refine template missing %q", needle)
				}
			}
		}
	}
}

func TestPortalUserBlockedFromAllBackendSSRPages(t *testing.T) {
	eng := newPagePermissionEngine(t)
	r := chi.NewRouter()
	authMW := func(next http.Handler) http.Handler { return next }
	isAuthed := func(req *http.Request) bool {
		_, ok := auth.PrincipalFromContext(req.Context())
		return ok
	}
	eng.MountStage1PagesWithAuth(r, authMW, isAuthed)
	r.Group(func(portal chi.Router) {
		portal.Use(authMW)
		eng.MountPortalPages(portal)
	})
	eng.MountStage23PagesWithAuth(r, authMW, isAuthed)

	portalViewer := &auth.Principal{
		UserID:     "fbz-member-1",
		Username:   "viewer",
		Role:       "user",
		AuthSource: "emby",
	}
	nonLocalSubAdmin := &auth.Principal{
		UserID:     "emby-sub-1",
		Username:   "emby_sub",
		Role:       "sub_admin",
		AuthSource: "emby",
	}

	allBackendRoutes := append(append([]Stage1PageRoute{}, Stage1PageRoutes...), Stage23PageRoutes...)
	for _, rt := range allBackendRoutes {
		if rt.Path == "/login" {
			continue
		}
		for _, principal := range []*auth.Principal{portalViewer, nonLocalSubAdmin} {
			rec := doPageRequest(r, http.MethodGet, rt.Path, principal)
			if rec.Code != http.StatusTemporaryRedirect {
				t.Fatalf("role=%s source=%s GET %s = %d want 307 (body=%q)", principal.Role, principal.AuthSource, rt.Path, rec.Code, rec.Body.String())
			}
			if loc := rec.Header().Get("Location"); loc != "/login" {
				t.Fatalf("role=%s source=%s GET %s Location = %q want /login", principal.Role, principal.AuthSource, rt.Path, loc)
			}
			if strings.Contains(rec.Body.String(), "data-template=") {
				t.Fatalf("role=%s source=%s GET %s leaked backend template HTML: %s", principal.Role, principal.AuthSource, rt.Path, rec.Body.String())
			}
		}
	}

	// Portal user can still open /login to switch to an admin account, and /request portal page.
	if rec := doPageRequest(r, http.MethodGet, "/login", portalViewer); rec.Code != http.StatusOK {
		t.Fatalf("portal user GET /login = %d want 200", rec.Code)
	}
	if rec := doPageRequest(r, http.MethodGet, "/request", portalViewer); rec.Code != http.StatusOK {
		t.Fatalf("portal user GET /request = %d want 200", rec.Code)
	}

	// Direct unit check: subAdminPageAllowed fails closed for unknown non-admin roles.
	req := httptest.NewRequest(http.MethodGet, "http://mediahub.local/settings", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), portalViewer))
	if subAdminPageAllowed(req, Stage1PageRoute{Path: "/settings", Permissions: []string{"settings"}}) {
		t.Fatal("expected subAdminPageAllowed to return false for portal role=user")
	}
}

type portalSSRStubEmbyAuth struct {
	users map[string]struct {
		password string
		res      *emby.AuthResult
	}
}

func (m *portalSSRStubEmbyAuth) AuthenticateByName(_ context.Context, username, password string) (*emby.AuthResult, error) {
	u, ok := m.users[username]
	if !ok || u.password != password {
		return nil, fmt.Errorf("invalid credentials")
	}
	cp := *u.res
	return &cp, nil
}

func TestMainHandlerPortalCookieBlockedFromAdminSSRPagesEndToEnd(t *testing.T) {
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:  filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath: filepath.Join(dir, "telemetry.db"),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	authSvc, err := auth.NewService(context.Background(), auth.ServiceConfig{
		DB: mgr.MediaHub,
		Emby: &portalSSRStubEmbyAuth{
			users: map[string]struct {
				password string
				res      *emby.AuthResult
			}{
				"viewer": {
					password: "synth-viewer-pass",
					res: &emby.AuthResult{
						User:        emby.User{ID: "fbz-member-1", Name: "viewer", Policy: emby.UserPolicy{IsAdministrator: false}},
						AccessToken: "synth-portal-token",
					},
				},
			},
		},
		JWTSecret: "e2e-portal-ssr-test-secret-0123456789",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	h := NewMainHandler(Dependencies{
		DB:        mgr,
		Auth:      authSvc,
		Templates: newPagePermissionEngine(t),
	})

	// 1. Portal login via /api/requests/auth mints a Role="user" session_id cookie.
	bodyBytes, _ := json.Marshal(map[string]string{"username": "viewer", "password": "synth-viewer-pass"})
	loginReq := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/requests/auth", bytes.NewReader(bodyBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("POST /api/requests/auth = %d: %s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatal("expected session_id cookie from /api/requests/auth")
	}

	// 2. Using that portal cookie against admin SSR pages MUST redirect 307 to /login without rendering backend HTML.
	for _, path := range []string{"/", "/about", "/settings", "/history", "/users_manage", "/refine", "/plugins"} {
		req := httptest.NewRequest(http.MethodGet, "http://mediahub.local"+path, nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusTemporaryRedirect {
			t.Fatalf("portal cookie GET %s = %d want 307 (body=%q)", path, rec.Code, rec.Body.String())
		}
		if loc := rec.Header().Get("Location"); loc != "/login" {
			t.Fatalf("portal cookie GET %s Location = %q want /login", path, loc)
		}
		if strings.Contains(rec.Body.String(), "data-template=") {
			t.Fatalf("portal cookie GET %s leaked backend HTML: %s", path, rec.Body.String())
		}
	}

	// 3. Portal page /request and /login remain 200 OK with the portal cookie.
	for _, path := range []string{"/request", "/login"} {
		req := httptest.NewRequest(http.MethodGet, "http://mediahub.local"+path, nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("portal cookie GET %s = %d want 200", path, rec.Code)
		}
	}
}
