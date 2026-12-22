package web

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
