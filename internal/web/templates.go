package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	webassets "mediahub-go/web"
)

var (
	registerFiltersOnce sync.Once
	changelogHeadingRe  = regexp.MustCompile(`^##\s+(?:\[)?[vV]?([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][0-9A-Za-z.-]+)?)(?:\])?(?:\s*(?:[-–—|]\s*)?[\(（]\s*(\d{4}-\d{2}-\d{2})\s*[\)）]|\s*[-–—|]\s*(\d{4}-\d{2}-\d{2}))?(?:\s*[-–—:|]?\s*(.*))?$`)
)

// Stage1PageRoute maps an HTTP path to its Jinja2 template and default active_page identifier.
type Stage1PageRoute struct {
	Path       string
	Template   string
	ActivePage string
	// Permissions lists the page permission keys that may open this page. A
	// local sub-admin needs at least one of them; administrators always pass.
	Permissions []string
	// AdminOnly marks pages that must never render for non-administrators, even by direct URL.
	// The nav already hides them via the "no-permission" class; this closes the direct-link hole.
	AdminOnly bool
	Title     string
}

// Stage1PageRoutes defines the Stage 1 HTML SSR routes rendered by TemplateEngine.
var Stage1PageRoutes = []Stage1PageRoute{
	{Path: "/", Template: "index.html", ActivePage: "dashboard", Permissions: []string{"dashboard"}, Title: "仪表盘"},
	{Path: "/login", Template: "login.html", ActivePage: "login", Title: "登录"},
	{Path: "/details", Template: "details.html", ActivePage: "details", Permissions: []string{"details"}, Title: "媒体详情"},
	{Path: "/history", Template: "history.html", ActivePage: "history", Permissions: []string{"history"}, Title: "观看历史"},
	// /about is informational (changelog/support) and open to every signed-in user.
	{Path: "/about", Template: "about.html", ActivePage: "about", Title: "关于"},
	{Path: "/settings", Template: "settings.html", ActivePage: "settings", Permissions: []string{"settings"}, Title: "系统设置"},
}

// PortalPageRoutes defines the user-safe HTML SSR routes mounted on the isolated :10308 User Portal.
var PortalPageRoutes = []Stage1PageRoute{
	{Path: "/request", Template: "request.html", ActivePage: "request", Title: "求片中心"},
	{Path: "/request_login", Template: "request_login.html", ActivePage: "request_login", Title: "用户登录"},
	{Path: "/invite", Template: "register.html", ActivePage: "invite", Title: "邀请注册"},
	{Path: "/invite/{code}", Template: "register.html", ActivePage: "invite", Title: "邀请注册"},
}

// Stage23PageRoutes defines the Stage 2 & Stage 3 admin HTML SSR routes mounted on the Main listener.
var Stage23PageRoutes = []Stage1PageRoute{
	{Path: "/gaps", Template: "gaps.html", ActivePage: "gaps", Permissions: []string{"gaps"}, Title: "缺集管理"},
	{Path: "/dedupe", Template: "dedupe.html", ActivePage: "dedupe", Permissions: []string{"dedupe"}, Title: "去重治理"},
	{Path: "/refine", Template: "refine_items.html", ActivePage: "refine", Permissions: []string{"refine", "insight"}, Title: "画质与洗版"},
	{Path: "/refiner", Template: "refine_items.html", ActivePage: "refine", Permissions: []string{"refine", "insight"}, Title: "画质与洗版"},
	{Path: "/downloads", Template: "downloads.html", ActivePage: "downloads", Permissions: []string{"downloads"}, Title: "下载中心"},
	{Path: "/calendar", Template: "calendar.html", ActivePage: "calendar", Permissions: []string{"calendar"}, Title: "追剧日历"},
	{Path: "/subscriptions", Template: "subscriptions.html", ActivePage: "subscriptions", Permissions: []string{"subscriptions", "gaps"}, Title: "订阅中心"},
	{Path: "/plugins", Template: "plugins.html", ActivePage: "plugins", Permissions: []string{"plugins"}, Title: "插件中心", AdminOnly: true},
	{Path: "/requests_admin", Template: "requests_admin.html", ActivePage: "requests_admin", Permissions: []string{"requests_admin", "requests_approve"}, Title: "求片管理"},
	{Path: "/points", Template: "points.html", ActivePage: "points", Permissions: []string{"points"}, Title: "积分中心"},
	{Path: "/audit", Template: "audit.html", ActivePage: "audit", Permissions: []string{"audit"}, Title: "审计日志"},
	{Path: "/users", Template: "users.html", ActivePage: "users", Permissions: []string{"users"}, Title: "用户管理"},
	{Path: "/users_manage", Template: "users.html", ActivePage: "users", Permissions: []string{"users"}, Title: "用户管理"},
	{Path: "/system", Template: "settings.html", ActivePage: "settings", Permissions: []string{"settings"}, Title: "系统设置"},
	{Path: "/notify", Template: "notify_admin.html", ActivePage: "notify", Permissions: []string{"settings", "requests_admin", "requests_approve"}, Title: "通知中心"},
	{Path: "/content", Template: "content.html", ActivePage: "content", Permissions: []string{"content"}, Title: "内容库"},
	{Path: "/clients", Template: "clients.html", ActivePage: "clients", Permissions: []string{"clients"}, Title: "客户端"},
	{Path: "/bot", Template: "bot.html", ActivePage: "bot", Permissions: []string{"bot"}, Title: "机器人"},
}

// ChangelogEntry represents a parsed release section from CHANGELOG.md.
type ChangelogEntry struct {
	Version string   `json:"version"`
	Date    string   `json:"date"`
	Title   string   `json:"title,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Items   []string `json:"items"`
}

// TemplateEngineOptions configures the pongo2-based Jinja2-compatible TemplateEngine.
type TemplateEngineOptions struct {
	// TemplateDirs are external directories searched in priority order
	// (e.g., /workspace/templates, /app/templates).
	TemplateDirs []string
	// FallbackFS provides embedded fallback templates (defaults to webassets.TemplatesFS()).
	FallbackFS fs.FS
	// FallbackTemplate is rendered by RenderPage if the requested template is absent.
	// Defaults to "placeholder.html". Set "-" to disable fallback and return 404.
	FallbackTemplate string
	// HotReload enables development hot-reloading (re-parses templates and checks CHANGELOG.md).
	HotReload bool
	// EmbyLinkBase overrides EP_EMBY_LINK_BASE; falls back to env EP_EMBY_LINK_BASE then EmbyHost.
	EmbyLinkBase string
	// EmbyLinkStyle selects the media-server web UI that generated item/library
	// links target ("emby" hash router, "fbz" history-mode SPA, "auto" detect).
	// Exposed to templates as the emby_link_style global.
	EmbyLinkStyle string
	// EmbyHost is the fallback Emby URL when EP_EMBY_LINK_BASE is empty.
	EmbyHost string
	// MediaServerName is the display name reported by the media server (FBZ /
	// Emby /System/Info). It is exposed to templates as media_server_name so
	// portal copy never hardcodes a server nickname.
	MediaServerName string
	// MediaProductName is the product name reported by the media server
	// (/System/Info ProductName, e.g. "Jellyfin Server" / "Emby Server").
	MediaProductName string
	// AppVersion is the fallback version when CHANGELOG.md is absent or unversioned.
	AppVersion string
	// AssetVersion is appended to static asset URLs for cache busting (defaults to resolved AppVersion).
	AssetVersion string
	// ChangelogPaths are candidate paths to CHANGELOG.md (first readable file wins).
	ChangelogPaths []string
}

// TemplateEngine renders MediaHub Jinja2/Tailwind HTML templates using pongo2/v6
// with layered filesystem + embedded fallback loading.
type TemplateEngine struct {
	set              *pongo2.TemplateSet
	loader           *layeredTemplateLoader
	fallbackTemplate string
	hotReload        bool
	embyLinkBase     string
	embyLinkStyle    EmbyLinkStyle
	mediaServerName  string
	mediaProductName string
	baseAppVersion   string
	assetVersion     string
	changelogPaths   []string

	clMu             sync.RWMutex
	changelogEntries []ChangelogEntry
	resolvedVersion  string
	changelogModTime time.Time
	changelogFile    string
}

// NewTemplateEngine initializes a TemplateEngine and registers required Jinja2 filters/globals.
func NewTemplateEngine(opts TemplateEngineOptions) *TemplateEngine {
	ensureJinjaFiltersRegistered()

	fallbackFS := opts.FallbackFS
	if fallbackFS == nil {
		fallbackFS = webassets.TemplatesFS()
	}

	fallbackTpl := opts.FallbackTemplate
	if fallbackTpl == "" {
		fallbackTpl = "placeholder.html"
	} else if fallbackTpl == "-" {
		fallbackTpl = ""
	}

	embyBase := strings.TrimSpace(opts.EmbyLinkBase)
	if embyBase == "" {
		embyBase = strings.TrimSpace(os.Getenv("EP_EMBY_LINK_BASE"))
	}
	if embyBase == "" {
		embyBase = strings.TrimSpace(opts.EmbyHost)
	}
	embyBase = NormalizeEmbyLinkBase(embyBase)

	baseVersion := strings.TrimSpace(opts.AppVersion)
	if baseVersion == "" {
		baseVersion = "2.1.0"
	}

	loader := newLayeredTemplateLoader(opts.TemplateDirs, fallbackFS)
	set := pongo2.NewSet("mediahub", loader)
	set.Debug = opts.HotReload

	eng := &TemplateEngine{
		set:              set,
		loader:           loader,
		fallbackTemplate: fallbackTpl,
		hotReload:        opts.HotReload,
		embyLinkBase:     embyBase,
		embyLinkStyle:    NormalizeEmbyLinkStyle(opts.EmbyLinkStyle),
		mediaServerName:  strings.TrimSpace(opts.MediaServerName),
		mediaProductName: strings.TrimSpace(opts.MediaProductName),
		baseAppVersion:   baseVersion,
		assetVersion:     strings.TrimSpace(opts.AssetVersion),
		changelogPaths:   append([]string(nil), opts.ChangelogPaths...),
		resolvedVersion:  baseVersion,
		changelogEntries: []ChangelogEntry{},
	}

	eng.refreshChangelog(true)

	// Register required globals from frontend-assets-manifest.json on the TemplateSet.
	set.Globals["ep_emby_link_base"] = func() string {
		return eng.EmbyLinkBase()
	}
	// emby_link_style tells frontend link builders which media-server web UI the
	// generated URLs target ("emby" hash router vs "fbz" history-mode SPA).
	set.Globals["emby_link_style"] = func() string {
		return string(eng.EmbyLinkStyleValue())
	}
	// media_server_name is the live display name of the configured media server
	// (e.g. FBZ 小A猪崽); templates use it instead of hardcoding a nickname.
	set.Globals["media_server_name"] = func() string {
		return eng.MediaServerName()
	}
	set.Globals["nav_permission_class"] = navPermissionClassHelper
	set.Globals["nav_permission_class_any"] = navPermissionClassAnyHelper

	return eng
}

// EmbyLinkBase returns the normalized Emby base URL (without /web or /web/index.html).
func (e *TemplateEngine) EmbyLinkBase() string {
	return e.embyLinkBase
}

// MediaServerName returns the media server display name, with a neutral fallback.
func (e *TemplateEngine) MediaServerName() string {
	if e == nil || strings.TrimSpace(e.mediaServerName) == "" {
		return "媒体服务器"
	}
	return strings.TrimSpace(e.mediaServerName)
}

// MediaProductName returns the detected media server product name (if any).
func (e *TemplateEngine) MediaProductName() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.mediaProductName)
}

// EmbyLinkStyleValue returns the resolved media-server link style.
func (e *TemplateEngine) EmbyLinkStyleValue() EmbyLinkStyle {
	if e == nil || e.embyLinkStyle == "" || e.embyLinkStyle == EmbyLinkStyleAuto {
		return EmbyLinkStyleEmby
	}
	return e.embyLinkStyle
}

// AppVersion returns the active version, synchronized with the top entry of CHANGELOG.md when present.
func (e *TemplateEngine) AppVersion() string {
	if e.hotReload {
		e.refreshChangelog(false)
	}
	e.clMu.RLock()
	defer e.clMu.RUnlock()
	return e.resolvedVersion
}

// AssetVersion returns the asset cache-busting version string.
func (e *TemplateEngine) AssetVersion() string {
	if e.assetVersion != "" {
		return e.assetVersion
	}
	return e.AppVersion()
}

// ChangelogEntries returns a copy of parsed CHANGELOG.md entries.
func (e *TemplateEngine) ChangelogEntries() []ChangelogEntry {
	if e.hotReload {
		e.refreshChangelog(false)
	}
	e.clMu.RLock()
	defer e.clMu.RUnlock()
	out := make([]ChangelogEntry, len(e.changelogEntries))
	copy(out, e.changelogEntries)
	return out
}

// CleanCache clears compiled template cache entries.
func (e *TemplateEngine) CleanCache(filenames ...string) {
	e.set.CleanCache(filenames...)
}

// Render compiles (or fetches from cache) templateName and executes it with merged globals + extraCtx.
func (e *TemplateEngine) Render(templateName string, extraCtx map[string]any) (string, error) {
	cleanName, err := sanitizeTemplateName(templateName)
	if err != nil {
		return "", err
	}

	var tpl *pongo2.Template
	if e.hotReload {
		tpl, err = e.set.FromFile(cleanName)
	} else {
		tpl, err = e.set.FromCache(cleanName)
	}
	if err != nil {
		return "", err
	}

	ctx := e.buildContext(extraCtx)
	var buf bytes.Buffer
	if err := tpl.ExecuteWriter(ctx, &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// RenderPage renders templateName into w as text/html, automatically populating
// active_page, app_version, asset_version, changelog_entries, ep_emby_link_base,
// and nav_permission_class. If templateName is missing and FallbackTemplate is set,
// it falls back gracefully to the embedded placeholder template.
func (e *TemplateEngine) RenderPage(w http.ResponseWriter, r *http.Request, templateName string, extraCtx map[string]any) {
	merged := make(map[string]any, len(extraCtx)+10)
	for k, v := range extraCtx {
		merged[k] = v
	}
	if _, ok := merged["active_page"]; !ok && r != nil {
		merged["active_page"] = inferActivePage(r.URL.Path, templateName)
	}
	if r != nil {
		merged["request_path"] = r.URL.Path
		if p, ok := auth.PrincipalFromContext(r.Context()); ok && p != nil {
			isAdmin := p.IsAdmin()
			if _, exists := merged["is_admin"]; !exists {
				merged["is_admin"] = isAdmin
			}
			if _, exists := merged["user_id"]; !exists {
				merged["user_id"] = p.UserID
			}
			if _, exists := merged["user_name"]; !exists {
				merged["user_name"] = p.Username
			}
			if _, exists := merged["username"]; !exists {
				merged["username"] = p.Username
			}
			if _, exists := merged["user_role"]; !exists {
				merged["user_role"] = p.Role
			}
			if _, exists := merged["auth_type"]; !exists {
				merged["auth_type"] = p.AuthSource
			}
			if _, exists := merged["user_permissions"]; !exists {
				if isAdmin {
					merged["user_permissions"] = []string{"all"}
				} else if len(p.Permissions) > 0 {
					merged["user_permissions"] = append([]string(nil), p.Permissions...)
				} else {
					merged["user_permissions"] = []string{}
				}
			}
			if _, exists := merged["user_avatar"]; !exists && strings.TrimSpace(p.UserID) != "" {
				if strings.EqualFold(strings.TrimSpace(p.AuthSource), "emby") {
					merged["user_avatar"] = "/api/proxy/user_image/" + url.PathEscape(p.UserID)
				} else {
					merged["user_avatar"] = "/api/auth/avatar/" + url.PathEscape(p.UserID)
				}
			}
		}
	}

	html, err := e.Render(templateName, merged)
	if err != nil {
		if e.fallbackTemplate != "" && templateName != e.fallbackTemplate && isTemplateNotFound(err) {
			merged["requested_template"] = templateName
			fallbackHTML, fbErr := e.Render(e.fallbackTemplate, merged)
			if fbErr == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-MediaHub-Template-Fallback", e.fallbackTemplate)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, fallbackHTML)
				return
			}
		}
		status := http.StatusInternalServerError
		if isTemplateNotFound(err) {
			status = http.StatusNotFound
		}
		http.Error(w, fmt.Sprintf("template render error: %v", err), status)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, html)
}

func isLocalSubAdmin(p *auth.Principal) bool {
	if p == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(p.Role), "sub_admin") &&
		strings.EqualFold(strings.TrimSpace(p.AuthSource), "local")
}

func isBackendPrincipal(p *auth.Principal) bool {
	return p != nil && (p.IsAdmin() || isLocalSubAdmin(p))
}

// subAdminPageAllowed blocks direct URL access to pages outside a local
// sub-admin's persisted page permissions and fails closed for unknown
// non-administrator roles.
func subAdminPageAllowed(req *http.Request, rt Stage1PageRoute) bool {
	if len(rt.Permissions) == 0 {
		return true
	}
	p, ok := auth.PrincipalFromContext(req.Context())
	if !ok || p == nil || p.IsAdmin() {
		return true
	}
	if !isLocalSubAdmin(p) {
		return false
	}
	return auth.SubAdminHasPage(p, rt.Permissions...)
}

// MountStage1Pages registers the Stage 1 HTML SSR routes on a chi.Router without auth redirects.
func (e *TemplateEngine) MountStage1Pages(r chi.Router) {
	e.MountStage1PagesWithAuth(r, nil, nil)
}

// MountStage1PagesWithAuth registers Stage 1 HTML SSR routes on a chi.Router.
// When authMW and isAuthed are provided, unauthenticated requests to protected pages (such as GET /)
// redirect with HTTP 307 to /login (matching legacy Python views.py), while /login stays public.
func (e *TemplateEngine) MountStage1PagesWithAuth(
	r chi.Router,
	authMW func(http.Handler) http.Handler,
	isAuthed func(*http.Request) bool,
) {
	r.Get("/dashboard", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/", http.StatusTemporaryRedirect)
	})
	r.Get("/insight", redirectInsightToRefine)

	mountOne := func(target chi.Router, rt Stage1PageRoute, requireLogin bool) {
		target.Get(rt.Path, func(w http.ResponseWriter, req *http.Request) {
			if requireLogin {
				if isAuthed != nil && !isAuthed(req) {
					http.Redirect(w, req, "/login", http.StatusTemporaryRedirect)
					return
				}
				if p, ok := auth.PrincipalFromContext(req.Context()); ok && !isBackendPrincipal(p) {
					http.Redirect(w, req, "/login", http.StatusTemporaryRedirect)
					return
				}
			}
			if !subAdminPageAllowed(req, rt) {
				http.Error(w, "无此页面权限", http.StatusForbidden)
				return
			}
			e.RenderPage(w, req, rt.Template, map[string]any{
				"active_page": rt.ActivePage,
				"page_title":  rt.Title,
			})
		})
	}

	if authMW != nil && isAuthed != nil {
		r.Group(func(g chi.Router) {
			g.Use(authMW)
			for _, route := range Stage1PageRoutes {
				mountOne(g, route, route.Path != "/login")
			}
		})
		return
	}

	for _, route := range Stage1PageRoutes {
		mountOne(r, route, false)
	}
}

// MountPortalPages registers ONLY the user-safe HTML SSR pages (/request, /request_login, /invite)
// for the isolated :10308 User Portal listener.
func (e *TemplateEngine) MountPortalPages(r chi.Router) {
	for _, route := range PortalPageRoutes {
		rt := route
		r.Get(rt.Path, func(w http.ResponseWriter, req *http.Request) {
			extra := map[string]any{
				"active_page": rt.ActivePage,
				"page_title":  rt.Title,
			}
			if code := strings.TrimSpace(chi.URLParam(req, "code")); code != "" {
				extra["invite_code"] = code
			} else if qCode := strings.TrimSpace(req.URL.Query().Get("code")); qCode != "" {
				extra["invite_code"] = qCode
			}
			e.RenderPage(w, req, rt.Template, extra)
		})
	}
}

// MountStage23Pages registers Stage 2 & Stage 3 admin HTML SSR pages on the Main listener.
func (e *TemplateEngine) MountStage23Pages(r chi.Router) {
	e.MountStage23PagesWithAuth(r, nil, nil)
}

// MountStage23PagesWithAuth registers Stage 2 & Stage 3 admin HTML SSR pages, redirecting
// unauthenticated visitors to /login (HTTP 307) when authMW and isAuthed are configured.
func (e *TemplateEngine) MountStage23PagesWithAuth(
	r chi.Router,
	authMW func(http.Handler) http.Handler,
	isAuthed func(*http.Request) bool,
) {
	mountAll := func(target chi.Router, requireLogin bool) {
		for _, route := range Stage23PageRoutes {
			rt := route
			target.Get(rt.Path, func(w http.ResponseWriter, req *http.Request) {
				if requireLogin {
					if isAuthed != nil && !isAuthed(req) {
						http.Redirect(w, req, "/login", http.StatusTemporaryRedirect)
						return
					}
					if p, ok := auth.PrincipalFromContext(req.Context()); ok && !isBackendPrincipal(p) {
						http.Redirect(w, req, "/login", http.StatusTemporaryRedirect)
						return
					}
				}
				if rt.AdminOnly {
					p, ok := auth.PrincipalFromContext(req.Context())
					if !ok || p == nil || !p.IsAdmin() {
						if ok && p != nil && isLocalSubAdmin(p) {
							http.Error(w, "无此页面权限", http.StatusForbidden)
							return
						}
						http.Redirect(w, req, "/", http.StatusFound)
						return
					}
				}
				if rt.Path == "/subscriptions" && strings.EqualFold(strings.TrimSpace(req.URL.Query().Get("tab")), "requests") {
					if !subAdminPageAllowed(req, Stage1PageRoute{Path: "/requests_admin", Permissions: []string{"requests_admin", "requests_approve"}}) {
						http.Error(w, "无此页面权限", http.StatusForbidden)
						return
					}
					redirectSubscriptionsRequestsToStandalone(w, req)
					return
				}
				if !subAdminPageAllowed(req, rt) {
					http.Error(w, "无此页面权限", http.StatusForbidden)
					return
				}
				if rt.Path == "/subscriptions" {
					if p, ok := auth.PrincipalFromContext(req.Context()); ok && isLocalSubAdmin(p) {
						tab := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("tab")))
						hasGaps := auth.SubAdminHasPage(p, "gaps")
						switch tab {
						case "gaps":
							if !hasGaps {
								http.Error(w, "无此页面权限", http.StatusForbidden)
								return
							}
						case "":
							if hasGaps {
								redirectLegacyPageToSubscriptions(w, req, "gaps")
								return
							}
							http.Error(w, "无此页面权限", http.StatusForbidden)
							return
						default:
							http.Error(w, "无此页面权限", http.StatusForbidden)
							return
						}
					}
				}
				if rt.Path == "/gaps" && strings.TrimSpace(req.URL.Query().Get("legacy")) != "1" {
					redirectLegacyPageToSubscriptions(w, req, "gaps")
					return
				}
				e.RenderPage(w, req, rt.Template, map[string]any{
					"active_page": rt.ActivePage,
					"page_title":  rt.Title,
				})
			})
		}
	}
	if authMW != nil && isAuthed != nil {
		r.Group(func(g chi.Router) {
			g.Use(authMW)
			mountAll(g, true)
		})
		return
	}
	mountAll(r, false)
}

func (e *TemplateEngine) buildContext(extraCtx map[string]any) pongo2.Context {
	appVer := e.AppVersion()
	assetVer := e.AssetVersion()
	entries := e.ChangelogEntries()

	displayVer := strings.SplitN(appVer, "-", 2)[0]
	ctx := pongo2.Context{
		"app_version":       appVer,
		"version":           appVer,
		"display_version":   displayVer,
		"asset_version":     assetVer,
		"changelog_entries": entries,
		"active_page":       "",
		"is_admin":          false,
		"user_name":         "",
		"user_avatar":       "",
		"user_permissions":  []string{},
	}
	for k, v := range extraCtx {
		ctx[k] = v
	}
	return ctx
}

func (e *TemplateEngine) refreshChangelog(force bool) {
	if len(e.changelogPaths) == 0 {
		return
	}

	var foundPath string
	var modTime time.Time
	for _, p := range e.changelogPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if err == nil && !fi.IsDir() {
			foundPath = p
			modTime = fi.ModTime()
			break
		}
	}
	if foundPath == "" {
		return
	}

	if !force {
		e.clMu.RLock()
		unchanged := foundPath == e.changelogFile && modTime.Equal(e.changelogModTime)
		e.clMu.RUnlock()
		if unchanged {
			return
		}
	}

	raw, err := os.ReadFile(foundPath)
	if err != nil {
		return
	}
	entries := ParseChangelog(string(raw))

	e.clMu.Lock()
	e.changelogFile = foundPath
	e.changelogModTime = modTime
	e.changelogEntries = entries
	if len(entries) > 0 && entries[0].Version != "" {
		e.resolvedVersion = entries[0].Version
	} else {
		e.resolvedVersion = e.baseAppVersion
	}
	e.clMu.Unlock()
}

// ParseChangelog parses a Markdown CHANGELOG.md into ordered ChangelogEntry items.
// The first parsed version heading becomes the authoritative app_version so sidebar
// version badges and update announcement modals stay strictly in sync.
func ParseChangelog(markdown string) []ChangelogEntry {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	entries := make([]ChangelogEntry, 0, 8)
	var current *ChangelogEntry
	inCodeFence := false

	flush := func() {
		if current != nil {
			if current.Items == nil {
				current.Items = []string{}
			}
			entries = append(entries, *current)
			current = nil
		}
	}

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if matches := changelogHeadingRe.FindStringSubmatch(line); matches != nil {
			flush()
			inCodeFence = false
			date := strings.TrimSpace(matches[2])
			if date == "" {
				date = strings.TrimSpace(matches[3])
			}
			current = &ChangelogEntry{
				Version: strings.TrimSpace(matches[1]),
				Date:    date,
				Title:   strings.TrimSpace(matches[4]),
				Items:   []string{},
			}
			continue
		}
		if strings.HasPrefix(line, "## ") && !strings.HasPrefix(line, "###") {
			flush()
			inCodeFence = false
			continue
		}
		if strings.HasPrefix(line, "```") {
			inCodeFence = !inCodeFence
			continue
		}
		if current == nil || inCodeFence {
			continue
		}
		if strings.HasPrefix(line, ">") {
			quote := strings.TrimSpace(strings.TrimPrefix(line, ">"))
			if quote != "" {
				if current.Summary == "" {
					current.Summary = quote
				} else {
					current.Summary += " " + quote
				}
			}
			continue
		}
		if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
			item := strings.TrimSpace(line[2:])
			if item != "" {
				current.Items = append(current.Items, item)
			}
		} else if strings.HasPrefix(line, "### ") {
			sub := strings.TrimSpace(line[4:])
			if sub != "" {
				current.Items = append(current.Items, sub)
			}
		}
	}
	flush()
	return entries
}

// NormalizeEmbyLinkBase mirrors overlay/emby_links_patch.py: trims whitespace,
// strips trailing /web/index.html, /web, and trailing slashes.
func NormalizeEmbyLinkBase(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimRight(s, "/")
	lower := strings.ToLower(s)
	switch {
	case strings.HasSuffix(lower, "/web/index.html"):
		s = s[:len(s)-len("/web/index.html")]
	case strings.HasSuffix(lower, "/web"):
		s = s[:len(s)-len("/web")]
	}
	return strings.TrimRight(s, "/")
}

// ensureJinjaFiltersRegistered registers Jinja2-compatible filters once on pongo2.
func ensureJinjaFiltersRegistered() {
	registerFiltersOnce.Do(func() {
		if pongo2.FilterExists("tojson") {
			_ = pongo2.ReplaceFilter("tojson", filterToJSON)
		} else {
			_ = pongo2.RegisterFilter("tojson", filterToJSON)
		}
	})
}

// filterToJSON implements Jinja2's |tojson filter with HTML-safe escaping for <script> tags.
func filterToJSON(in *pongo2.Value, param *pongo2.Value) (*pongo2.Value, *pongo2.Error) {
	var raw []byte
	var err error
	if param != nil && param.IsInteger() && param.Integer() > 0 {
		indent := strings.Repeat(" ", param.Integer())
		raw, err = json.MarshalIndent(in.Interface(), "", indent)
	} else {
		raw, err = json.Marshal(in.Interface())
	}
	if err != nil {
		return nil, &pongo2.Error{
			Sender:    "filter:tojson",
			OrigError: err,
		}
	}
	// Escape HTML-sensitive characters identically to Jinja2's htmlsafe_json_dumps.
	safeStr := strings.NewReplacer(
		"<", `\u003c`,
		">", `\u003e`,
		"&", `\u0026`,
		"'", `\u0027`,
	).Replace(string(raw))
	return pongo2.AsSafeValue(safeStr), nil
}

// navPermissionClassHelper implements the nav_permission_class global helper.
// Returns "" when allowed, or "hidden" when the current user lacks the requested permission.
// Supports calling as:
//   - nav_permission_class("settings")
//   - nav_permission_class("settings", user_permissions)
func navPermissionClassHelper(ctx *pongo2.ExecutionContext, args ...*pongo2.Value) *pongo2.Value {
	if len(args) == 0 {
		return pongo2.AsValue("")
	}
	perm := strings.TrimSpace(args[0].String())
	if perm == "" {
		return pongo2.AsValue("")
	}

	// Admin users always see all navigation items.
	if ctx != nil && ctx.Public != nil {
		if role, ok := ctx.Public["user_role"].(string); ok && strings.EqualFold(role, "admin") {
			return pongo2.AsValue("")
		}
		if isAdmin, ok := ctx.Public["is_admin"].(bool); ok && isAdmin {
			return pongo2.AsValue("")
		}
	}

	// Explicit permissions list passed as second argument, or looked up from context.
	var permSource any
	if len(args) >= 2 && !args[1].IsNil() {
		permSource = args[1].Interface()
	} else if ctx != nil && ctx.Public != nil {
		if v, ok := ctx.Public["user_permissions"]; ok {
			permSource = v
		} else if v, ok := ctx.Public["permissions"]; ok {
			permSource = v
		}
	}

	// If no permission restrictions are configured in context, default to visible.
	if permSource == nil {
		return pongo2.AsValue("")
	}
	if hasPermission(permSource, perm) {
		return pongo2.AsValue("")
	}
	return pongo2.AsValue("hidden")
}

// navPermissionClassAnyHelper implements nav_permission_class_any(p1, p2, ...).
// Returns "" when the current user holds at least one of the listed page
// permissions, or "hidden" when none of them are granted.
func navPermissionClassAnyHelper(ctx *pongo2.ExecutionContext, args ...*pongo2.Value) *pongo2.Value {
	if len(args) == 0 {
		return pongo2.AsValue("")
	}
	if ctx != nil && ctx.Public != nil {
		if role, ok := ctx.Public["user_role"].(string); ok && strings.EqualFold(role, "admin") {
			return pongo2.AsValue("")
		}
		if isAdmin, ok := ctx.Public["is_admin"].(bool); ok && isAdmin {
			return pongo2.AsValue("")
		}
	}
	var permSource any
	if ctx != nil && ctx.Public != nil {
		if v, ok := ctx.Public["user_permissions"]; ok {
			permSource = v
		} else if v, ok := ctx.Public["permissions"]; ok {
			permSource = v
		}
	}
	if permSource == nil {
		return pongo2.AsValue("")
	}
	for _, arg := range args {
		perm := strings.TrimSpace(arg.String())
		if perm != "" && hasPermission(permSource, perm) {
			return pongo2.AsValue("")
		}
	}
	return pongo2.AsValue("hidden")
}

func hasPermission(source any, target string) bool {
	switch v := source.(type) {
	case []string:
		for _, item := range v {
			if item == "*" || item == "all" || item == target {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && (s == "*" || s == "all" || s == target) {
				return true
			}
		}
	case map[string]bool:
		return v["*"] || v[target]
	case map[string]any:
		if b, ok := v["*"].(bool); ok && b {
			return true
		}
		if b, ok := v[target].(bool); ok {
			return b
		}
	}
	return false
}

// layeredTemplateLoader resolves templates across external directories in priority order
// and falls back to an embedded fs.FS, while preventing path traversal.
type layeredTemplateLoader struct {
	dirs       []string
	fallbackFS fs.FS
}

func newLayeredTemplateLoader(dirs []string, fallbackFS fs.FS) *layeredTemplateLoader {
	cleaned := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if abs, err := filepath.Abs(d); err == nil {
			cleaned = append(cleaned, abs)
		}
	}
	return &layeredTemplateLoader{
		dirs:       cleaned,
		fallbackFS: fallbackFS,
	}
}

func (l *layeredTemplateLoader) Abs(base, name string) string {
	name = strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	if strings.HasPrefix(name, "/") {
		return path.Clean(strings.TrimPrefix(name, "/"))
	}
	if base != "" && strings.HasPrefix(name, "./") {
		return path.Clean(path.Join(path.Dir(base), name))
	}
	return path.Clean(name)
}

func (l *layeredTemplateLoader) Get(tplPath string) (io.Reader, error) {
	cleanRel, err := sanitizeTemplateName(tplPath)
	if err != nil {
		return nil, err
	}

	for _, dir := range l.dirs {
		candidate, ok := safeJoinDir(dir, cleanRel)
		if !ok {
			continue
		}
		data, readErr := os.ReadFile(candidate)
		if readErr == nil {
			return strings.NewReader(preprocessJinja2ForPongo2(string(data))), nil
		}
	}

	if l.fallbackFS != nil {
		data, readErr := fs.ReadFile(l.fallbackFS, cleanRel)
		if readErr == nil {
			return strings.NewReader(preprocessJinja2ForPongo2(string(data))), nil
		}
	}

	return nil, fmt.Errorf("template %q: %w", cleanRel, os.ErrNotExist)
}

var (
	reJinjaNavMacro     = regexp.MustCompile(`(?s)\{%-?\s*macro\s+nav_permission_class(?:_any)?\([^)]*\)\s*-?%\}.*?\{%-?\s*endmacro\s*-?%\}`)
	reJinjaSetDispVer   = regexp.MustCompile(`\{%-?\s*set\s+display_version\s*=\s*version\.split\([^\n%]*%\}`)
	reJinjaSetUserPerms = regexp.MustCompile(`\{%-?\s*set\s+_user_permissions\s*=\s*user_permissions\s+or\s+\[\]\s*-?%\}`)
	reJinjaInlineIf     = regexp.MustCompile(`\{\{\s*([^}]+?)\s+if\s+([^}]+?)\s+else\s+([^}]+?)\s*\}\}`)
	reJinjaDefaultCall  = regexp.MustCompile(`\|\s*default\s*\(\s*([^,)]+?)(?:\s*,\s*[^)]*)?\s*\)`)
	reJinjaMacroArgs    = regexp.MustCompile(`\{%\s*macro\s+([A-Za-z0-9_]+)\s*\(([^)]*)\)\s*%\}`)
	reJinjaConcatExpr   = regexp.MustCompile(`^([A-Za-z0-9_.]+)\s*~\s*'([^']*)'$`)
)

// preprocessJinja2ForPongo2 translates the narrow set of Jinja2-only syntax constructs
// present in legacy MediaHub HTML templates (whitespace trim tags, inline ternary expressions,
// |default(...) filter calls, macro default args, and layout.html version/permission prelude)
// into pongo2/v6-compatible syntax without modifying the read-only template files on disk.
func preprocessJinja2ForPongo2(raw string) string {
	s := raw
	// 1. Remove layout.html's Jinja2 macro nav_permission_class (backed by native Go global helper).
	s = reJinjaNavMacro.ReplaceAllString(s, "")
	// 2. Remove layout.html's Jinja2 ternary display_version (already injected in buildContext).
	s = reJinjaSetDispVer.ReplaceAllString(s, "")
	// 3. Simplify Jinja2 "(user_permissions or [])" / "user_permissions or []" list literal fallbacks.
	s = reJinjaSetUserPerms.ReplaceAllString(s, "{% set _user_permissions = user_permissions %}")
	s = strings.ReplaceAll(s, "(user_permissions or [])", "user_permissions")
	s = strings.ReplaceAll(s, "user_permissions or []", "user_permissions")
	// 4. Normalize Jinja2 whitespace-control delimiters {%- / -%}.
	s = strings.ReplaceAll(s, "{%-", "{%")
	s = strings.ReplaceAll(s, "-%}", "%}")
	// 5. Rewrite Jinja2 "| default(arg)" filter syntax to pongo2's "|default:arg".
	s = reJinjaDefaultCall.ReplaceAllString(s, "|default:$1")
	// 6. Rewrite Jinja2 inline ternary "{{ A if COND else B }}" -> "{% if COND %}{{ A }}{% else %}{{ B }}{% endif %}".
	s = reJinjaInlineIf.ReplaceAllStringFunc(s, func(match string) string {
		sub := reJinjaInlineIf.FindStringSubmatch(match)
		if len(sub) != 4 {
			return match
		}
		trueExpr := renderJinjaExpr(strings.TrimSpace(sub[1]))
		condExpr := strings.TrimSpace(sub[2])
		falseExpr := renderJinjaExpr(strings.TrimSpace(sub[3]))
		return "{% if " + condExpr + " %}" + trueExpr + "{% else %}" + falseExpr + "{% endif %}"
	})
	// 7. Strip Python default values in {% macro foo(a, b=false) %} for pongo2 compatibility.
	s = reJinjaMacroArgs.ReplaceAllStringFunc(s, func(match string) string {
		sub := reJinjaMacroArgs.FindStringSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		parts := strings.Split(sub[2], ",")
		cleaned := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if eq := strings.IndexByte(p, '='); eq > 0 {
				p = strings.TrimSpace(p[:eq])
			}
			if p != "" {
				cleaned = append(cleaned, p)
			}
		}
		return "{% macro " + sub[1] + "(" + strings.Join(cleaned, ", ") + ") %}"
	})
	// 8. Unroll Jinja2 static literal {% for ... in [ (...), (...) ] %} loops (including multiline and nested)
	// into pongo2-compatible {% with ... %} blocks.
	s = unrollJinjaLiteralForLoops(s)
	return s
}

var reJinjaForOpen = regexp.MustCompile(`(?s)\{%\s*for\s+([A-Za-z_][A-Za-z0-9_]*(?:\s*,\s*[A-Za-z_][A-Za-z0-9_]*)*)\s+in\s+(\[.*?\])\s*%\}`)
var reAnyForTag = regexp.MustCompile(`\{%\s*(for\b|endfor\b)`)

func unrollJinjaLiteralForLoops(s string) string {
	// Expand innermost-first up to 64 iterations to avoid any runaway loop.
	for iter := 0; iter < 64; iter++ {
		matches := reJinjaForOpen.FindAllStringSubmatchIndex(s, -1)
		if len(matches) == 0 {
			return s
		}
		replaced := false
		// Scan from last match backward so inner loops are expanded before outer loops.
		for i := len(matches) - 1; i >= 0; i-- {
			m := matches[i]
			openStart, openEnd := m[0], m[1]
			varsRaw := s[m[2]:m[3]]
			listRaw := s[m[4]:m[5]]

			endStart, endEnd, ok := findMatchingEndFor(s, openEnd)
			if !ok {
				continue
			}
			body := s[openEnd:endStart]
			// If body still has an unexpanded literal for-loop, skip for now; inner pass handles it.
			if reJinjaForOpen.MatchString(body) {
				continue
			}

			varNames := splitCommaIdentifiers(varsRaw)
			rows, parsed := parseJinjaLiteralRows(listRaw, len(varNames))
			if !parsed || len(varNames) == 0 {
				continue
			}

			var b strings.Builder
			for _, row := range rows {
				if len(row) != len(varNames) {
					parsed = false
					break
				}
				for idx, name := range varNames {
					b.WriteString("{% with ")
					b.WriteString(name)
					b.WriteString("=")
					b.WriteString(pongoQuoteString(row[idx]))
					b.WriteString(" %}")
				}
				b.WriteString(body)
				for range varNames {
					b.WriteString("{% endwith %}")
				}
			}
			if !parsed {
				continue
			}
			s = s[:openStart] + b.String() + s[endEnd:]
			replaced = true
			break
		}
		if !replaced {
			return s
		}
	}
	return s
}

func findMatchingEndFor(s string, afterOpen int) (int, int, bool) {
	depth := 1
	pos := afterOpen
	for pos < len(s) {
		loc := reAnyForTag.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			return 0, 0, false
		}
		tagStart := pos + loc[0]
		kw := s[pos+loc[2] : pos+loc[3]]
		closeIdx := strings.Index(s[tagStart:], "%}")
		if closeIdx < 0 {
			return 0, 0, false
		}
		tagEnd := tagStart + closeIdx + 2
		if kw == "for" {
			depth++
		} else {
			depth--
			if depth == 0 {
				return tagStart, tagEnd, true
			}
		}
		pos = tagEnd
	}
	return 0, 0, false
}

func splitCommaIdentifiers(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseJinjaLiteralRows(raw string, expectedCols int) ([][]string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return nil, false
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return [][]string{}, true
	}

	var rows [][]string
	i := 0
	for i < len(inner) {
		for i < len(inner) && (inner[i] == ' ' || inner[i] == '\t' || inner[i] == '\n' || inner[i] == '\r' || inner[i] == ',') {
			i++
		}
		if i >= len(inner) {
			break
		}
		if expectedCols == 1 && (inner[i] == '\'' || inner[i] == '"') {
			val, next, ok := parseQuotedLiteral(inner, i)
			if !ok {
				return nil, false
			}
			rows = append(rows, []string{val})
			i = next
			continue
		}
		if inner[i] != '(' {
			return nil, false
		}
		i++ // consume '('
		var tuple []string
		for i < len(inner) {
			for i < len(inner) && (inner[i] == ' ' || inner[i] == '\t' || inner[i] == '\n' || inner[i] == '\r') {
				i++
			}
			if i < len(inner) && inner[i] == ')' {
				i++
				break
			}
			if i >= len(inner) || (inner[i] != '\'' && inner[i] != '"') {
				return nil, false
			}
			val, next, ok := parseQuotedLiteral(inner, i)
			if !ok {
				return nil, false
			}
			tuple = append(tuple, val)
			i = next
			for i < len(inner) && (inner[i] == ' ' || inner[i] == '\t' || inner[i] == '\n' || inner[i] == '\r') {
				i++
			}
			if i < len(inner) && inner[i] == ',' {
				i++
			} else if i < len(inner) && inner[i] == ')' {
				i++
				break
			} else {
				return nil, false
			}
		}
		if len(tuple) != expectedCols {
			return nil, false
		}
		rows = append(rows, tuple)
	}
	return rows, true
}

func parseQuotedLiteral(s string, start int) (string, int, bool) {
	if start >= len(s) || (s[start] != '\'' && s[start] != '"') {
		return "", start, false
	}
	quote := s[start]
	var b strings.Builder
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		if c == quote {
			return b.String(), i + 1, true
		}
		b.WriteByte(c)
	}
	return "", start, false
}

func pongoQuoteString(val string) string {
	escaped := strings.ReplaceAll(val, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	return "\"" + escaped + "\""
}

func renderJinjaExpr(expr string) string {
	if sub := reJinjaConcatExpr.FindStringSubmatch(expr); len(sub) == 3 {
		return "{{ " + sub[1] + " }}" + sub[2]
	}
	return "{{ " + expr + " }}"
}

func sanitizeTemplateName(name string) (string, error) {
	if strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") {
		return "", errors.New("invalid template path")
	}
	cleaned := path.Clean("/" + strings.TrimSpace(name))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") || strings.Contains(cleaned, "/../") {
		return "", errors.New("invalid template path")
	}
	if strings.Contains(name, "..") {
		return "", errors.New("path traversal not allowed in template name")
	}
	return cleaned, nil
}

func isTemplateNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, fs.ErrNotExist) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unable to resolve template") || strings.Contains(msg, "no such file")
}

// redirectInsightToRefine issues a safe in-site 302 redirect from the retired
// /insight page to the unified /refine workbench, preserving parsed query parameters
// while strictly anchoring the destination path to "/refine" to prevent open redirects.
func redirectInsightToRefine(w http.ResponseWriter, req *http.Request) {
	u := url.URL{Path: "/refine"}
	if req != nil && req.URL != nil && req.URL.RawQuery != "" {
		if q, err := url.ParseQuery(req.URL.RawQuery); err == nil && len(q) > 0 {
			u.RawQuery = q.Encode()
		}
	}
	target := u.RequestURI()
	if !strings.HasPrefix(target, "/refine") || strings.HasPrefix(target, "//") {
		target = "/refine"
	}
	http.Redirect(w, req, target, http.StatusFound)
}

// redirectLegacyPageToSubscriptions issues a safe in-site 302 redirect from legacy
// /gaps to /subscriptions?tab=<tab>, preserving safe query
// parameters while strictly anchoring the destination path to "/subscriptions".
func redirectLegacyPageToSubscriptions(w http.ResponseWriter, req *http.Request, tab string) {
	q := url.Values{}
	if req != nil && req.URL != nil && req.URL.RawQuery != "" {
		if parsed, err := url.ParseQuery(req.URL.RawQuery); err == nil {
			for k, vals := range parsed {
				if k == "legacy" || k == "tab" {
					continue
				}
				for _, v := range vals {
					q.Add(k, v)
				}
			}
		}
	}
	q.Set("tab", tab)
	u := url.URL{Path: "/subscriptions", RawQuery: q.Encode()}
	target := u.RequestURI()
	if !strings.HasPrefix(target, "/subscriptions?") || strings.HasPrefix(target, "//") {
		target = "/subscriptions?tab=" + url.QueryEscape(tab)
	}
	http.Redirect(w, req, target, http.StatusFound)
}

// redirectSubscriptionsRequestsToStandalone issues a safe in-site 302 redirect from
// /subscriptions?tab=requests bookmarks to the standalone /requests_admin page,
// preserving safe query parameters while strictly anchoring the destination path.
func redirectSubscriptionsRequestsToStandalone(w http.ResponseWriter, req *http.Request) {
	q := url.Values{}
	if req != nil && req.URL != nil && req.URL.RawQuery != "" {
		if parsed, err := url.ParseQuery(req.URL.RawQuery); err == nil {
			for k, vals := range parsed {
				if strings.EqualFold(k, "tab") {
					continue
				}
				for _, v := range vals {
					q.Add(k, v)
				}
			}
		}
	}
	u := url.URL{Path: "/requests_admin", RawQuery: q.Encode()}
	target := u.RequestURI()
	if !strings.HasPrefix(target, "/requests_admin") || strings.HasPrefix(target, "//") {
		target = "/requests_admin"
	}
	http.Redirect(w, req, target, http.StatusFound)
}

func inferActivePage(reqPath, templateName string) string {
	for _, rt := range Stage1PageRoutes {
		if rt.Path == reqPath || rt.Template == templateName {
			return rt.ActivePage
		}
	}
	for _, rt := range Stage23PageRoutes {
		if rt.Path == reqPath || rt.Template == templateName {
			return rt.ActivePage
		}
	}
	if reqPath == "/insight" {
		return "refine"
	}
	base := strings.TrimSuffix(path.Base(templateName), path.Ext(templateName))
	if base == "index" {
		return "dashboard"
	}
	return base
}

// StaticAssetsHandler serves static files with strict priority lookup:
// external staticDirs (e.g., overlay/static -> static) followed by embedded web/static.
// Includes path traversal blocking, symlink escape prevention, directory listing denial,
// and Cache-Control headers.
func StaticAssetsHandler(staticDirs ...string) http.Handler {
	return StaticAssetsHandlerWithFallback(webassets.StaticFS(), staticDirs...)
}

// StaticAssetsHandlerWithFallback constructs a StaticAssetsHandler with a custom fallback fs.FS.
func StaticAssetsHandlerWithFallback(fallbackFS fs.FS, staticDirs ...string) http.Handler {
	cleanDirs := make([]string, 0, len(staticDirs))
	for _, d := range staticDirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if abs, err := filepath.Abs(d); err == nil {
			cleanDirs = append(cleanDirs, abs)
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		relPath, blocked := validateStaticRequestPath(r)
		if blocked {
			http.Error(w, "forbidden: invalid asset path", http.StatusForbidden)
			return
		}
		if relPath == "" {
			http.NotFound(w, r)
			return
		}

		for _, dir := range cleanDirs {
			fullPath, ok := safeJoinDir(dir, relPath)
			if !ok {
				http.Error(w, "forbidden: path escapes static root", http.StatusForbidden)
				return
			}
			fi, err := os.Stat(fullPath)
			if err != nil {
				continue
			}
			if fi.IsDir() {
				http.NotFound(w, r)
				return
			}
			// Verify resolved symlinks remain inside static root.
			if !symlinkWithinRoot(dir, fullPath) {
				http.Error(w, "forbidden: symlink escapes static root", http.StatusForbidden)
				return
			}
			f, err := os.Open(fullPath)
			if err != nil {
				continue
			}
			defer f.Close()
			setStaticHeaders(w, r, relPath)
			http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
			return
		}

		if fallbackFS != nil {
			data, err := fs.ReadFile(fallbackFS, relPath)
			if err == nil {
				setStaticHeaders(w, r, relPath)
				http.ServeContent(w, r, path.Base(relPath), time.Time{}, bytes.NewReader(data))
				return
			}
		}

		http.NotFound(w, r)
	})
}

func validateStaticRequestPath(r *http.Request) (string, bool) {
	rawCandidates := []string{r.URL.Path}
	if r.URL.RawPath != "" {
		rawCandidates = append(rawCandidates, r.URL.RawPath)
	}
	if r.RequestURI != "" {
		rawURI := r.RequestURI
		if qIdx := strings.IndexByte(rawURI, '?'); qIdx >= 0 {
			rawURI = rawURI[:qIdx]
		}
		rawCandidates = append(rawCandidates, rawURI)
	}

	for _, cand := range rawCandidates {
		if hasTraversalSignature(cand) {
			return "", true
		}
		if unescaped, err := url.PathUnescape(cand); err == nil {
			if hasTraversalSignature(unescaped) {
				return "", true
			}
		}
	}

	cleaned := path.Clean("/" + r.URL.Path)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return "", false
	}
	if strings.HasPrefix(cleaned, "..") || strings.Contains(cleaned, "/../") {
		return "", true
	}
	return cleaned, false
}

func hasTraversalSignature(s string) bool {
	if strings.ContainsRune(s, '\x00') || strings.Contains(s, "\\") {
		return true
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "%2e") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return true
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func safeJoinDir(rootDir, relPosix string) (string, bool) {
	rootClean := filepath.Clean(rootDir)
	joined := filepath.Join(rootClean, filepath.FromSlash(relPosix))
	rel, err := filepath.Rel(rootClean, joined)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return joined, true
}

func symlinkWithinRoot(rootDir, targetPath string) bool {
	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return false
	}
	realTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func setStaticHeaders(w http.ResponseWriter, r *http.Request, relPath string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")

	base := strings.ToLower(path.Base(relPath))
	ext := strings.ToLower(path.Ext(relPath))

	switch {
	case base == "sw.js" || base == "manifest.json" || ext == ".html":
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	case r.URL.Query().Get("v") != "" || ext == ".woff2" || ext == ".woff" || ext == ".ttf":
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	case ext == ".js" || ext == ".css" || ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".svg" || ext == ".ico":
		w.Header().Set("Cache-Control", "public, max-age=86400")
	default:
		w.Header().Set("Cache-Control", "public, max-age=3600")
	}
}
