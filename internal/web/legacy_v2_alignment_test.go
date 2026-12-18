package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/config"
)

func TestLegacyPageAliasRoutes(t *testing.T) {
	tplDir := t.TempDir()
	for _, name := range []string{"settings.html", "users.html"} {
		if err := os.WriteFile(filepath.Join(tplDir, name), []byte("{{ active_page }}|{{ page_title }}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	eng := NewTemplateEngine(TemplateEngineOptions{TemplateDirs: []string{tplDir}, FallbackTemplate: "-"})
	r := chi.NewRouter()
	eng.MountStage23Pages(r)

	cases := map[string]string{
		"/system":       "settings|系统设置",
		"/users_manage": "users|用户管理",
	}
	for path, want := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Fatalf("GET %s body = %q, want %q", path, got, want)
		}
	}
}

func TestLegacyStaticAssetSubdirectoryRoutes(t *testing.T) {
	dir := t.TempDir()
	refinerDir := filepath.Join(dir, "refiner-static")
	if err := os.MkdirAll(refinerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refinerDir, "dashboard.js"), []byte("console.log('refiner-ok');"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refinerDir, "plans.css"), []byte(".plans{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("TOP_SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	mountLegacyStaticAssets(r, []string{dir})

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	if rec := get("/refiner-static/dashboard.js"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "refiner-ok") {
		t.Fatalf("refiner-static dashboard.js failed: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := get("/refiner-static/plans.css"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ".plans") {
		t.Fatalf("refiner-static plans.css failed: code=%d body=%q", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/refiner-static/../secret.txt", "/refiner-static/%2e%2e%2fsecret.txt"} {
		rec := get(p)
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "TOP_SECRET") {
			t.Fatalf("path traversal not blocked for %s: code=%d body=%q", p, rec.Code, rec.Body.String())
		}
	}
	if rec := get("/refiner-static/missing.js"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing refiner asset = %d, want 404", rec.Code)
	}
}

func TestProxyUserImageFallbackAndSmartImageSearchFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/u1/Images/Primary":
			http.NotFound(w, r)
		case "/Items":
			if strings.TrimSpace(r.URL.Query().Get("SearchTerm")) == "" {
				_, _ = w.Write([]byte(`{"Items":[]}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "series-1", "Name": "Test Show", "Type": "Series"},
				},
			})
		case "/Items/series-1/Images/Primary":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(tinyTestPNG)
		default:
			if strings.HasPrefix(r.URL.Path, "/Items/") && strings.Contains(r.URL.Path, "/Images/") {
				http.NotFound(w, r)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := &config.Config{EmbyHost: server.URL, EmbyAPIKey: "test-api-key"}
	deps := Dependencies{
		Config: cfg,
		Emby:   emby.NewClient(server.URL, "test-api-key", 2*time.Second),
	}
	h := newProxyPWAHandler(deps)
	r := chi.NewRouter()
	h.mountPublicRoutes(r)

	// Missing Emby avatar -> 302 legacy default avatar.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/u1", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != defaultUserAvatarURL {
		t.Fatalf("user_image fallback = %d location=%q, want 302 %s", rec.Code, rec.Header().Get("Location"), defaultUserAvatarURL)
	}

	// Smart image for stale item ID resolves by title through Emby search.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/smart_image?item_id=missing-id&name=Test+Show&type=Primary", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("smart_image search fallback failed: code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// Without a resolvable title, smart_image keeps legacy 404.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/smart_image?item_id=missing-id-2&type=Primary", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("smart_image missing without name = %d, want 404", rec.Code)
	}
}

// TestYingjiWorkshopReportRouteRemoved guards the removal of the 「映迹工坊」
// (Yingji Workshop) poster studio page: the /report route must no longer be
// registered and no page route may point at report.html.
func TestYingjiWorkshopReportRouteRemoved(t *testing.T) {
	for _, list := range [][]Stage1PageRoute{Stage1PageRoutes, Stage23PageRoutes, PortalPageRoutes} {
		for _, rt := range list {
			if rt.Path == "/report" || rt.Template == "report.html" || rt.ActivePage == "report" {
				t.Fatalf("映迹工坊 /report page route is still registered: %+v", rt)
			}
		}
	}

	eng := NewTemplateEngine(TemplateEngineOptions{TemplateDirs: []string{t.TempDir()}, FallbackTemplate: "-"})
	r := chi.NewRouter()
	eng.MountStage23Pages(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/report", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /report = %d, want 404 after 映迹工坊 removal", rec.Code)
	}
}
