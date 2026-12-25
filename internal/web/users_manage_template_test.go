package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/auth"
)

func TestUsersManageTemplateRenderAndDOMContract(t *testing.T) {
	templatesDir := filepath.Join("..", "..", "frontend", "templates")
	changelogPath := filepath.Join("..", "..", "frontend", "CHANGELOG.md")

	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs:     []string{templatesDir},
		ChangelogPaths:   []string{changelogPath},
		EmbyLinkBase:     "https://emby.example.com",
		AppVersion:       "2.1.8",
		FallbackTemplate: "-",
	})

	req := httptest.NewRequest(http.MethodGet, "/users_manage", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{
		UserID:     "emby-admin-1",
		Username:   "admin-user",
		Role:       "admin",
		AuthSource: "emby",
	}))
	rec := httptest.NewRecorder()
	eng.RenderPage(rec, req, "users.html", nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 rendering users.html, got %d: %s", rec.Code, rec.Body.String())
	}
	if fallback := rec.Header().Get("X-MediaHub-Template-Fallback"); fallback != "" {
		t.Fatalf("unexpected template fallback %q when rendering users.html", fallback)
	}

	body := rec.Body.String()
	const expectedVersionSuffix = "20261225-bento5"
	cssAsset := "/static/css/users.css?v=" + eng.AppVersion() + "-" + expectedVersionSuffix
	jsAsset := "/static/js/users.js?v=" + eng.AppVersion() + "-" + expectedVersionSuffix

	requiredSubstrings := []string{
		"users-table-card",
		"users-table-scroll",
		`id="selectAll-desktop"`,
		`id="user-list-body-desktop"`,
		`id="selectAll-mobile"`,
		`id="user-list-body-mobile"`,
		`id="pagination-bar"`,
		"users-pagination-footer",
		`id="page-size-select-dropdown"`,
		`id="batch-action-bar"`,
		cssAsset,
		jsAsset,
	}
	for _, want := range requiredSubstrings {
		if !strings.Contains(body, want) {
			t.Errorf("rendered users.html missing required contract %q", want)
		}
	}
}

func TestUsersManageStaticAssetsRegressionContract(t *testing.T) {
	jsPath := filepath.Join("..", "..", "frontend", "static", "js", "users.js")
	cssPath := filepath.Join("..", "..", "frontend", "static", "css", "users.css")

	jsBytes, err := os.ReadFile(jsPath)
	if err != nil {
		t.Fatalf("read %s: %v", jsPath, err)
	}
	cssBytes, err := os.ReadFile(cssPath)
	if err != nil {
		t.Fatalf("read %s: %v", cssPath, err)
	}

	jsSrc := string(jsBytes)
	cssSrc := string(cssBytes)

	for _, want := range []string{
		"escapeJsArg",
		"normalizeUserDateOnly",
		".apple-card:not(.users-table-card)",
		"data-user-status-badge",
		"data-user-route-cell",
	} {
		if !strings.Contains(jsSrc, want) {
			t.Errorf("users.js missing regression guard %q", want)
		}
	}

	for _, want := range []string{
		"isolation: isolate",
		".users-table td:not([colspan]):nth-child(n+2):nth-child(-n+7)",
		".u-route-pill > span",
		".u-route-pill > i",
	} {
		if !strings.Contains(cssSrc, want) {
			t.Errorf("users.css missing regression guard %q", want)
		}
	}
}
