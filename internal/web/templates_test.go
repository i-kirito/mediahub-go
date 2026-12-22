package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
)

func TestTemplateEngineJinja2LayoutMacroToJSONAndEmbyBase(t *testing.T) {
	tplDir := t.TempDir()
	changelogPath := filepath.Join(t.TempDir(), "CHANGELOG.md")

	changelogMD := `# Changelog

## [v2.1.3] - 2026-12-15 - Stage 1C Native SSR
- 新增 Pongo2 Jinja2 兼容渲染引擎
- 同步侧边栏版本与更新公告弹窗

## [v2.0.0] - 2026-12-10
- 初始化 Go 骨架
`
	if err := os.WriteFile(changelogPath, []byte(changelogMD), 0o644); err != nil {
		t.Fatal(err)
	}

	layoutHTML := `<!doctype html>
<html lang="zh-CN">
<head>
  <title>{% block title %}MediaHub{% endblock %}</title>
  <link rel="stylesheet" href="/static/app.css?v={{ asset_version }}">
  {% block head %}{% endblock %}
</head>
<body data-active="{{ active_page }}" data-emby="{{ ep_emby_link_base() }}">
  <aside id="sidebar">
    <span class="version">v{{ app_version }}</span>
    <a class="nav-settings {{ nav_permission_class("settings") }}" href="/settings">设置</a>
    <a class="nav-audit {{ nav_permission_class("audit") }}" href="/audit">审计</a>
  </aside>
  <div id="changelog-modal">
    {% for entry in changelog_entries %}
      <section data-ver="{{ entry.Version }}" data-date="{{ entry.Date }}">
        {% for item in entry.Items %}<li>{{ item }}</li>{% endfor %}
      </section>
    {% endfor %}
  </div>
  <main>{% block content %}{% endblock %}</main>
  {% block scripts %}{% endblock %}
</body>
</html>`

	indexHTML := `{% extends "layout.html" %}
{% block title %}仪表盘 - MediaHub{% endblock %}
{% block content %}
{% macro status_badge(label, tone="ok") %}<span class="badge badge-{{ tone }}">{{ label }}</span>{% endmacro %}
{% set greeting = "欢迎回到 MediaHub" %}
<h1>{{ greeting }}</h1>
<div class="badges">{{ status_badge("在线", "emerald") }}</div>
<div class="emby-link"><a href="{{ ep_emby_link_base() }}/web/index.html#!/home">Emby</a></div>
<div class="raw-slot">{{ raw_banner|safe }}</div>
<script>window.__INIT__ = {{ init_data|tojson }};</script>
{% endblock %}`

	if err := os.WriteFile(filepath.Join(tplDir, "layout.html"), []byte(layoutHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "index.html"), []byte(indexHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs:   []string{tplDir},
		EmbyLinkBase:   "https://emby.example.com/web/index.html",
		AppVersion:     "1.0.0-fallback",
		ChangelogPaths: []string{changelogPath},
	})

	if eng.AppVersion() != "2.1.3" {
		t.Fatalf("expected app_version synced from CHANGELOG.md to 2.1.3, got %q", eng.AppVersion())
	}
	if eng.EmbyLinkBase() != "https://emby.example.com" {
		t.Fatalf("expected normalized emby base https://emby.example.com, got %q", eng.EmbyLinkBase())
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	eng.RenderPage(w, req, "index.html", map[string]any{
		"user_permissions": []string{"settings"},
		"raw_banner":       `<strong class="ok">SAFE_HTML</strong>`,
		"init_data": map[string]any{
			"title": "</script><img src=x>&'ok'",
			"cols":  4,
		},
	})

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("expected text/html content-type, got %q", ct)
	}

	body := w.Body.String()
	expectedSubstrings := []string{
		`<title>仪表盘 - MediaHub</title>`,
		`/static/app.css?v=2.1.3`,
		`data-active="dashboard"`,
		`data-emby="https://emby.example.com"`,
		`<span class="version">v2.1.3</span>`,
		`data-ver="2.1.3"`,
		`新增 Pongo2 Jinja2 兼容渲染引擎`,
		`<a class="nav-settings " href="/settings">`,
		`<a class="nav-audit hidden" href="/audit">`,
		`<h1>欢迎回到 MediaHub</h1>`,
		`<span class="badge badge-emerald">在线</span>`,
		`href="https://emby.example.com/web/index.html#!/home"`,
		`<strong class="ok">SAFE_HTML</strong>`,
		`\u003c/script\u003e\u003cimg src=x\u003e\u0026\u0027ok\u0027`,
	}
	for _, want := range expectedSubstrings {
		if !strings.Contains(body, want) {
			t.Errorf("rendered HTML missing %q\nfull output:\n%s", want, body)
		}
	}
	if strings.Contains(body, `</script><img`) {
		t.Fatalf("tojson failed to escape closing script tag in HTML: %s", body)
	}
}

func TestTemplateEngineHotReloadAndFallbackToEmbedded(t *testing.T) {
	dirPrimary := t.TempDir()
	dirSecondary := t.TempDir()
	changelogPath := filepath.Join(t.TempDir(), "CHANGELOG.md")

	if err := os.WriteFile(changelogPath, []byte("## [v2.0.1] - 2026-12-14\n- Initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirPrimary, "about.html"), []byte("PRIMARY_V1 {{ app_version }}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirSecondary, "about.html"), []byte("SECONDARY"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirSecondary, "login.html"), []byte("SECONDARY_LOGIN"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs:   []string{dirPrimary, dirSecondary},
		HotReload:      true,
		ChangelogPaths: []string{changelogPath},
	})

	// Primary dir wins over secondary dir.
	out, err := eng.Render("about.html", nil)
	if err != nil || out != "PRIMARY_V1 2.0.1" {
		t.Fatalf("expected PRIMARY_V1 2.0.1, got %q (err=%v)", out, err)
	}

	// Secondary dir serves template absent in primary.
	outLogin, err := eng.Render("login.html", nil)
	if err != nil || outLogin != "SECONDARY_LOGIN" {
		t.Fatalf("expected SECONDARY_LOGIN, got %q (err=%v)", outLogin, err)
	}

	// Hot-reload picks up updated template and updated CHANGELOG.md.
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(filepath.Join(dirPrimary, "about.html"), []byte("PRIMARY_V2 {{ app_version }}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(changelogPath, []byte("## [v2.0.2] - 2026-12-15\n- Hotfix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(changelogPath, future, future)

	out2, err := eng.Render("about.html", nil)
	if err != nil || out2 != "PRIMARY_V2 2.0.2" {
		t.Fatalf("expected hot-reloaded PRIMARY_V2 2.0.2, got %q (err=%v)", out2, err)
	}

	// Missing template falls back gracefully to embedded placeholder.html via RenderPage.
	w := httptest.NewRecorder()
	eng.RenderPage(w, httptest.NewRequest(http.MethodGet, "/settings", nil), "settings.html", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 fallback, got %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-MediaHub-Template-Fallback") != "placeholder.html" {
		t.Fatalf("expected fallback header placeholder.html, got %q", w.Header().Get("X-MediaHub-Template-Fallback"))
	}
	if !strings.Contains(w.Body.String(), "MediaHub-Go") {
		t.Fatalf("expected embedded placeholder content, got %s", w.Body.String())
	}
}

func TestMountStage1PagesAndConcurrentRenderRace(t *testing.T) {
	tplDir := t.TempDir()
	for _, rt := range Stage1PageRoutes {
		content := fmt.Sprintf(`<div data-page="{{ active_page }}" data-title="{{ page_title }}" data-ver="{{ app_version }}">%s</div>`, rt.Template)
		if err := os.WriteFile(filepath.Join(tplDir, rt.Template), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs: []string{tplDir},
		HotReload:    false,
		AppVersion:   "2.0.0-stage1",
	})
	r := chi.NewRouter()
	eng.MountStage1Pages(r)

	var wg sync.WaitGroup
	errCh := make(chan error, len(Stage1PageRoutes)*4)
	for round := 0; round < 4; round++ {
		for _, rt := range Stage1PageRoutes {
			rt := rt
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, rt.Path, nil))
				if w.Code != http.StatusOK {
					errCh <- fmt.Errorf("%s returned %d", rt.Path, w.Code)
					return
				}
				body := w.Body.String()
				if !strings.Contains(body, `data-page="`+rt.ActivePage+`"`) || !strings.Contains(body, rt.Template) {
					errCh <- fmt.Errorf("%s unexpected body: %s", rt.Path, body)
				}
			}()
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestStaticAssetsHandlerPriorityCacheAndTraversalProtection(t *testing.T) {
	root := t.TempDir()
	overlayDir := filepath.Join(root, "overlay_static")
	baseDir := filepath.Join(root, "static")
	secretFile := filepath.Join(root, "secret.txt")

	if err := os.MkdirAll(filepath.Join(overlayDir, "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(baseDir, "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlayDir, "css", "app.css"), []byte("/* overlay */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "css", "app.css"), []byte("/* base */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "sw.js"), []byte("// sw"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Create a symlink inside baseDir pointing to secretFile outside static root.
	symlinkEscape := filepath.Join(baseDir, "escape.txt")
	if err := os.Symlink(secretFile, symlinkEscape); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	handler := StaticAssetsHandler(overlayDir, baseDir)

	// 1. Overlay wins over baseDir + versioned immutable Cache-Control.
	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, httptest.NewRequest(http.MethodGet, "/css/app.css?v=2.1.3", nil))
	if w1.Code != http.StatusOK || strings.TrimSpace(w1.Body.String()) != "/* overlay */" {
		t.Fatalf("expected overlay css, got code=%d body=%q", w1.Code, w1.Body.String())
	}
	if cc := w1.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control for versioned asset, got %q", cc)
	}

	// 2. sw.js gets no-cache from baseDir.
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if w2.Code != http.StatusOK || !strings.Contains(w2.Header().Get("Cache-Control"), "no-cache") {
		t.Fatalf("expected sw.js no-cache, got code=%d cc=%q", w2.Code, w2.Header().Get("Cache-Control"))
	}

	// 3. Embedded web/static fallback serves robots.txt.
	w3 := httptest.NewRecorder()
	handler.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if w3.Code != http.StatusOK || len(w3.Body.Bytes()) == 0 {
		t.Fatalf("expected embedded robots.txt fallback, got code=%d body=%q", w3.Code, w3.Body.String())
	}

	// 4. Directory listing denied.
	wDir := httptest.NewRecorder()
	handler.ServeHTTP(wDir, httptest.NewRequest(http.MethodGet, "/css/", nil))
	if wDir.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for directory listing, got %d", wDir.Code)
	}

	// 5. Path traversal and symlink escape attempts strictly blocked with 403.
	attacks := []string{
		"/../secret.txt",
		"/css/../../secret.txt",
		"/..%2fsecret.txt",
		"/%2e%2e/secret.txt",
		"/..%5csecret.txt",
		"/css/..\\..\\secret.txt",
		"/css/app.css%00.png",
		"/escape.txt",
	}
	for _, target := range attacks {
		req := httptest.NewRequest(http.MethodGet, "http://example.local/placeholder", nil)
		req.URL.Path = target
		req.URL.RawPath = target
		req.RequestURI = target
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("traversal target %q: expected 403 Forbidden, got %d (body=%q)", target, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "TOP_SECRET") {
			t.Fatalf("CRITICAL: leaked secret file on %q", target)
		}
	}
}

func TestNormalizeEmbyLinkBase(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://emby.example.com/web/index.html", "https://emby.example.com"},
		{"https://emby.example.com/web/", "https://emby.example.com"},
		{"https://emby.example.com/web", "https://emby.example.com"},
		{"https://emby.example.com///", "https://emby.example.com"},
		{"  http://192.168.1.100:8096/WEB/INDEX.HTML  ", "http://192.168.1.100:8096"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeEmbyLinkBase(tc.in); got != tc.want {
			t.Errorf("NormalizeEmbyLinkBase(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPreprocessJinja2LiteralTupleForLoops(t *testing.T) {
	dir := t.TempDir()
	// Mimics both index.html's multiline 7-tuple loop and settings.html's nested tuple loops.
	tpl := `
{% for wid, wtitle, wicon in [
    ('widget-calendar', '今日追剧日历', 'fa-calendar'),
    ('widget-tasks', '后台任务', 'fa-list')
] %}
<div data-id="{{ wid }}" class="{% if wid == 'widget-calendar' %}cal{% endif %}">{{ wtitle }}:{{ wicon }}</div>
{% endfor %}
{% for page, label in [('gaps', '缺集管理'), ('dedupe', '去重管理')] %}
<section data-page="{{ page }}">{{ label }}:{% for action, text in [('view', '查看'), ('delete', '删除')] %}[{{ page }}:{{ action }}={{ text }}]{% endfor %}</section>
{% endfor %}
`
	if err := os.WriteFile(filepath.Join(dir, "loops.html"), []byte(tpl), 0o600); err != nil {
		t.Fatal(err)
	}
	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs:     []string{dir},
		FallbackTemplate: "-",
	})
	html, err := eng.Render("loops.html", nil)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	for _, want := range []string{
		`data-id="widget-calendar" class="cal">今日追剧日历:fa-calendar`,
		`data-id="widget-tasks" class="">后台任务:fa-list`,
		`data-page="gaps">缺集管理:[gaps:view=查看][gaps:delete=删除]`,
		`data-page="dedupe">去重管理:[dedupe:view=查看][dedupe:delete=删除]`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered HTML missing %q\nfull output:\n%s", want, html)
		}
	}
}

func TestRenderPageInjectsAuthenticatedPrincipalContext(t *testing.T) {
	dir := t.TempDir()
	tpl := `<div class="name">{{ user_name }}</div>
<div class="role">{% if is_admin %}管理员{% else %}子账号{% endif %}</div>
<div class="avatar">{{ user_avatar }}</div>
<div class="nav-settings">{{ nav_permission_class("settings") }}</div>
<div class="nav-audit">{{ nav_permission_class("audit") }}</div>
<script>var isAdmin = {{ is_admin | tojson | safe }}; var perms = {{ user_permissions | tojson | safe }};</script>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(tpl), 0o600); err != nil {
		t.Fatal(err)
	}
	eng := NewTemplateEngine(TemplateEngineOptions{
		TemplateDirs:     []string{dir},
		FallbackTemplate: "-",
	})

	// 1. Emby administrator principal
	reqAdmin := httptest.NewRequest(http.MethodGet, "/", nil)
	reqAdmin = reqAdmin.WithContext(auth.WithPrincipal(reqAdmin.Context(), &auth.Principal{
		UserID:     "emby-admin-1",
		Username:   "ikirito",
		Role:       "admin",
		AuthSource: "emby",
	}))
	recAdmin := httptest.NewRecorder()
	eng.RenderPage(recAdmin, reqAdmin, "index.html", nil)
	bodyAdmin := recAdmin.Body.String()
	for _, want := range []string{
		`<div class="name">ikirito</div>`,
		`<div class="role">管理员</div>`,
		`<div class="avatar">/api/proxy/user_image/emby-admin-1</div>`,
		`<div class="nav-settings"></div>`,
		`<div class="nav-audit"></div>`,
		`var isAdmin = true;`,
		`var perms = ["all"];`,
	} {
		if !strings.Contains(bodyAdmin, want) {
			t.Errorf("emby admin HTML missing %q\ngot:\n%s", want, bodyAdmin)
		}
	}

	// 2. Local sub-account principal
	reqSub := httptest.NewRequest(http.MethodGet, "/", nil)
	reqSub = reqSub.WithContext(auth.WithPrincipal(reqSub.Context(), &auth.Principal{
		UserID:      "local:2",
		Username:    "helper",
		Role:        "user",
		AuthSource:  "local",
		Permissions: []string{"settings"},
	}))
	recSub := httptest.NewRecorder()
	eng.RenderPage(recSub, reqSub, "index.html", nil)
	bodySub := recSub.Body.String()
	for _, want := range []string{
		`<div class="name">helper</div>`,
		`<div class="role">子账号</div>`,
		`<div class="avatar">/api/auth/avatar/local:2</div>`,
		`<div class="nav-settings"></div>`,
		`<div class="nav-audit">hidden</div>`,
		`var isAdmin = false;`,
		`var perms = ["settings"];`,
	} {
		if !strings.Contains(bodySub, want) {
			t.Errorf("local sub-account HTML missing %q\ngot:\n%s", want, bodySub)
		}
	}

	// 3. Unauthenticated request defaults cleanly to isAdmin=false (not null)
	recAnon := httptest.NewRecorder()
	eng.RenderPage(recAnon, httptest.NewRequest(http.MethodGet, "/login", nil), "index.html", nil)
	bodyAnon := recAnon.Body.String()
	if !strings.Contains(bodyAnon, `var isAdmin = false;`) {
		t.Errorf("anon HTML expected var isAdmin = false, got:\n%s", bodyAnon)
	}
}
