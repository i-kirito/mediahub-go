package web

import (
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

	for _, path := range []string{"/", "/content", "/gaps", "/refine", "/refiner", "/requests_admin", "/about"} {
		if rec := doPageRequest(r, http.MethodGet, path, mediahub); rec.Code != http.StatusOK {
			t.Fatalf("mediahub GET %s = %d want 200", path, rec.Code)
		}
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
	for _, path := range []string{"/settings", "/system", "/users", "/users_manage", "/plugins", "/audit", "/operations", "/bot", "/points", "/clients", "/calendar", "/downloads", "/dedupe", "/details", "/history"} {
		if rec := doPageRequest(r, http.MethodGet, path, mediahub); rec.Code != http.StatusForbidden {
			t.Fatalf("mediahub GET %s = %d want 403", path, rec.Code)
		}
	}
	// A sub-admin with only requests_approve can still open the ticket hall.
	approver := &auth.Principal{UserID: "local:3", Username: "approver", Role: "sub_admin", AuthSource: "local", Permissions: []string{"requests_approve"}}
	if rec := doPageRequest(r, http.MethodGet, "/requests_admin", approver); rec.Code != http.StatusOK {
		t.Fatalf("approver GET /requests_admin = %d want 200", rec.Code)
	}
	if rec := doPageRequest(r, http.MethodGet, "/gaps", approver); rec.Code != http.StatusForbidden {
		t.Fatalf("approver GET /gaps = %d want 403", rec.Code)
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
	if strings.Contains(linkClass("/requests_admin"), "hidden") {
		t.Fatalf("requests_admin nav unexpectedly hidden for mediahub: %s", linkClass("/requests_admin"))
	}
	if !strings.Contains(linkClass("/operations"), "hidden") {
		t.Fatalf("operations nav should be hidden for mediahub: %s", linkClass("/operations"))
	}
	if !strings.Contains(linkClass("/settings"), "hidden") {
		t.Fatalf("settings nav should be hidden for mediahub: %s", linkClass("/settings"))
	}
	if strings.Contains(linkClass("/gaps"), "hidden") {
		t.Fatalf("gaps nav unexpectedly hidden for mediahub: %s", linkClass("/gaps"))
	}
	if strings.Contains(linkClass("/refine"), "hidden") {
		t.Fatalf("refine nav unexpectedly hidden for mediahub: %s", linkClass("/refine"))
	}
	if strings.Contains(body, `href="/insight"`) {
		t.Fatalf("retired /insight nav link must not appear in layout.html")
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
		rec := doPageRequest(r, http.MethodGet, rt.Path, admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin render %s = %d: %s", rt.Path, rec.Code, rec.Body.String())
		}
		want := http.StatusForbidden
		if len(rt.Permissions) == 0 || (!rt.AdminOnly && auth.SubAdminHasPage(mediahub, rt.Permissions...)) {
			want = http.StatusOK
		}
		rec = doPageRequest(r, http.MethodGet, rt.Path, mediahub)
		if rec.Code != want {
			t.Fatalf("mediahub render %s = %d want %d: %s", rt.Path, rec.Code, want, rec.Body.String())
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
