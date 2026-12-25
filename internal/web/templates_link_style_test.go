package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/platform/config"
)

func TestTemplateEngineEmbyLinkStyleGlobal(t *testing.T) {
	tplDir := t.TempDir()
	tpl := `<html><body>style={{ emby_link_style() }} base={{ ep_emby_link_base() }}</body></html>`
	if err := os.WriteFile(filepath.Join(tplDir, "page.html"), []byte(tpl), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		configured string
		want       string
	}{
		{"fbz", "fbz"},
		{"emby", "emby"},
		{"", "emby"},      // auto degrades to emby when nothing else is known
		{"auto", "emby"},  // explicit auto behaves the same at render time
		{"weird", "emby"}, // unknown values degrade safely
	}
	for _, tc := range cases {
		eng := NewTemplateEngine(TemplateEngineOptions{
			TemplateDirs:  []string{tplDir},
			EmbyLinkBase:  "https://fbz.example.net",
			EmbyLinkStyle: tc.configured,
		})
		w := httptest.NewRecorder()
		eng.RenderPage(w, httptest.NewRequest("GET", "/", nil), "page.html", nil)
		body := w.Body.String()
		if want := "style=" + tc.want; !strings.Contains(body, want) {
			t.Fatalf("configured %q: body = %q, want substring %q", tc.configured, body, want)
		}
		if !strings.Contains(body, "base=https://fbz.example.net") {
			t.Fatalf("configured %q: base missing from %q", tc.configured, body)
		}
	}
}

func TestEmbyLinkStyleValueNormalizesAuto(t *testing.T) {
	eng := NewTemplateEngine(TemplateEngineOptions{EmbyLinkStyle: "auto"})
	if got := eng.EmbyLinkStyleValue(); got != EmbyLinkStyleEmby {
		t.Fatalf("auto = %q, want emby", got)
	}
	eng2 := NewTemplateEngine(TemplateEngineOptions{EmbyLinkStyle: "FBZ"})
	if got := eng2.EmbyLinkStyleValue(); got != EmbyLinkStyleFBZ {
		t.Fatalf("FBZ = %q, want fbz", got)
	}
	var nilEng *TemplateEngine
	if got := nilEng.EmbyLinkStyleValue(); got != EmbyLinkStyleEmby {
		t.Fatalf("nil engine = %q, want emby", got)
	}
}

func TestItemURLBuilder(t *testing.T) {
	b := NewItemURLBuilder(EmbyLinkStyleFBZ, "https://fbz.example.net/")
	if got := b.BuildItemURL("abc-123", "Series"); got != "https://fbz.example.net/tv/abc-123" {
		t.Fatalf("fbz series = %q", got)
	}
	if got := b.BuildItemURL("abc-123", "Movie"); got != "https://fbz.example.net/movie/abc-123" {
		t.Fatalf("fbz movie = %q", got)
	}
	if got := b.BuildLibraryURL("lib-1"); got != "https://fbz.example.net/library/lib-1" {
		t.Fatalf("fbz library = %q", got)
	}
	e := NewItemURLBuilder(EmbyLinkStyleEmby, "https://emby.example.com")
	if got := e.BuildItemURL("abc-123", "Movie"); got != "https://emby.example.com/web/index.html#!/item?id=abc-123" {
		t.Fatalf("emby item = %q", got)
	}
	if got := e.BuildLibraryURL("lib-1"); got != "https://emby.example.com/web/index.html#!/videos?parentId=lib-1" {
		t.Fatalf("emby library = %q", got)
	}
	var nilB *ItemURLBuilder
	if nilB.BuildItemURL("x", "Movie") != "" || nilB.BuildLibraryURL("x") != "" {
		t.Fatal("nil builder must yield empty urls")
	}
}

func TestResolveDefaultMediaServerType(t *testing.T) {
	cases := []struct {
		name        string
		configured  string
		serverName  string
		productName string
		linkStyle   EmbyLinkStyle
		want        string
	}{
		{name: "explicit fbz", configured: "fbz", serverName: "Jellyfin", productName: "Jellyfin Server", linkStyle: EmbyLinkStyleEmby, want: "fbz"},
		{name: "explicit fzb typo alias", configured: " FZB ", serverName: "", productName: "", linkStyle: EmbyLinkStyleEmby, want: "fbz"},
		{name: "explicit jellyfin", configured: "jellyfin", serverName: "FBZ", productName: "FBZ", linkStyle: EmbyLinkStyleFBZ, want: "jellyfin"},
		{name: "explicit emby", configured: "EMBY", serverName: "FBZ", productName: "Jellyfin Server", linkStyle: EmbyLinkStyleFBZ, want: "emby"},
		{name: "auto detect fbz serverName", configured: "", serverName: "FBZ Media", productName: "Emby Server", linkStyle: EmbyLinkStyleEmby, want: "fbz"},
		{name: "auto detect jellyfin productName", configured: "auto", serverName: "Home NAS", productName: "Jellyfin Server", linkStyle: EmbyLinkStyleEmby, want: "jellyfin"},
		{name: "auto detect emby productName", configured: "", serverName: "Home NAS", productName: "Emby Server", linkStyle: EmbyLinkStyleEmby, want: "emby"},
		{name: "linkStyle fbz fallback", configured: "", serverName: "Home NAS", productName: "", linkStyle: EmbyLinkStyleFBZ, want: "fbz"},
		{name: "invalid string falls back to emby", configured: "<script>alert(1)</script>", serverName: "", productName: "", linkStyle: EmbyLinkStyleEmby, want: "emby"},
		{name: "invalid string still honors linkStyle fbz", configured: "invalid-flavor", serverName: "", productName: "", linkStyle: EmbyLinkStyleFBZ, want: "fbz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveDefaultMediaServerType(tc.configured, tc.serverName, tc.productName, tc.linkStyle); got != tc.want {
				t.Fatalf("ResolveDefaultMediaServerType(%q, %q, %q, %q) = %q, want %q",
					tc.configured, tc.serverName, tc.productName, tc.linkStyle, got, tc.want)
			}
		})
	}
}

func TestHandleGetSettingsDefaultServerTypeConsistency(t *testing.T) {
	// Case 1: Explicit jellyfin in Config.EmbyLinkStyle without kv_state override.
	h1 := newSettingsCompatHandler(Dependencies{
		Config:    &config.Config{EmbyLinkStyle: "jellyfin"},
		Templates: NewTemplateEngine(TemplateEngineOptions{EmbyLinkStyle: "emby"}),
	})
	rec1 := httptest.NewRecorder()
	h1.handleGetSettings(rec1, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	var resp1 struct {
		Status string         `json:"status"`
		Data   map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal resp1: %v", err)
	}
	if resp1.Data["server_type"] != "jellyfin" {
		t.Fatalf("case 1 server_type = %v, want jellyfin", resp1.Data["server_type"])
	}

	// Case 2: Detected Jellyfin Server via ProductName without explicit config or kv_state override.
	h2 := newSettingsCompatHandler(Dependencies{
		Config: &config.Config{},
		Templates: NewTemplateEngine(TemplateEngineOptions{
			EmbyLinkStyle:    "emby",
			MediaServerName:  "My Home Server",
			MediaProductName: "Jellyfin Server",
		}),
	})
	rec2 := httptest.NewRecorder()
	h2.handleGetSettings(rec2, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	var resp2 struct {
		Status string         `json:"status"`
		Data   map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal resp2: %v", err)
	}
	if resp2.Data["server_type"] != "jellyfin" {
		t.Fatalf("case 2 server_type = %v, want jellyfin", resp2.Data["server_type"])
	}
}
