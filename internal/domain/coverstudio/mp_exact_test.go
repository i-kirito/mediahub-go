package coverstudio

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func doMPReq(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd bytes.Reader
	var req *http.Request
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = *bytes.NewReader(raw)
		req = httptest.NewRequest(method, path, &rd)
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMPExactCatalogFontsAndPresets(t *testing.T) {
	t.Parallel()

	styles := FBZStyles()
	if len(styles) != 8 {
		t.Fatalf("expected 8 MP styles, got %d", len(styles))
	}
	wantNames := []string{"序幕", "巨幕", "404", "预告", "环幕", "景深", "详情", "扇面"}
	for i, want := range wantNames {
		if styles[i].Index != i+1 || styles[i].Name != want {
			t.Fatalf("style[%d] = (%d, %q), want (%d, %q)", i, styles[i].Index, styles[i].Name, i+1, want)
		}
	}

	presets := TypographyPresets()
	if len(presets) != 9 {
		t.Fatalf("expected 9 typography presets, got %d", len(presets))
	}
	if presets[0].Key != "auto" || !presets[0].Recommended {
		t.Fatalf("expected first typography preset to be recommended auto, got %+v", presets[0])
	}

	fonts := MPFontSpecs()
	if len(fonts) != 23 {
		t.Fatalf("expected 23 MP font specs, got %d", len(fonts))
	}
	if fonts[0].Value != "auto" || fonts[0].Title != "跟随风格" {
		t.Fatalf("unexpected first font spec: %+v", fonts[0])
	}
	if fonts[9].Value != "interbold" || fonts[9].Title != "Inter Bold（仅英文）" {
		t.Fatalf("expected non-CJK font to append （仅英文）, got %+v", fonts[9])
	}
	if fonts[22].Value != "LilitaOne" || fonts[22].Title != "LilitaOne（仅英文）" {
		t.Fatalf("unexpected last font spec: %+v", fonts[22])
	}
}

func TestMPAll9TypographyPreviewsAndAllowlist(t *testing.T) {
	t.Parallel()
	svc, _ := openTestService(t, newFakeGateway(true))
	r := svc.Routes()

	for _, preset := range TypographyPresets() {
		rec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/typography-previews/"+preset.Key, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET typography-previews/%s status=%d body=%s", preset.Key, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
			t.Fatalf("typography-previews/%s content-type=%q, want image/png", preset.Key, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
			t.Fatalf("typography-previews/%s missing private Cache-Control: %q", preset.Key, cc)
		}
		if _, err := png.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil {
			t.Fatalf("typography-previews/%s invalid PNG: %v", preset.Key, err)
		}
	}

	// Reject unknown keys and path traversal attempts.
	for _, bad := range []string{"unknown_preset", "..", "foo..bar"} {
		rec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/typography-previews/"+bad, nil)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("bad typography key %q expected 4xx, got %d", bad, rec.Code)
		}
	}
}

func TestMPAll8StylePreviewsStaticAndAnimated(t *testing.T) {
	t.Parallel()
	svc, _ := openTestService(t, newFakeGateway(true))
	r := svc.Routes()

	for _, st := range FBZStyles() {
		style := st
		t.Run(style.ID, func(t *testing.T) {
			t.Parallel()
			// Static JPEG preview
			sRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/fbz-previews/"+style.ID+"?variant=static", nil)
			if sRec.Code != http.StatusOK {
				t.Fatalf("static preview %s status=%d", style.ID, sRec.Code)
			}
			if sRec.Header().Get("Content-Type") != "image/jpeg" {
				t.Fatalf("static preview %s ct=%q", style.ID, sRec.Header().Get("Content-Type"))
			}
			if !strings.Contains(sRec.Header().Get("Cache-Control"), "private") {
				t.Fatalf("static preview %s Cache-Control=%q", style.ID, sRec.Header().Get("Cache-Control"))
			}
			if _, err := jpeg.Decode(bytes.NewReader(sRec.Body.Bytes())); err != nil {
				t.Fatalf("static preview %s invalid JPEG: %v", style.ID, err)
			}

			// Animated GIF preview
			aRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/fbz-previews/"+style.ID+"?variant=animated", nil)
			if aRec.Code != http.StatusOK {
				t.Fatalf("animated preview %s status=%d", style.ID, aRec.Code)
			}
			if aRec.Header().Get("Content-Type") != "image/gif" {
				t.Fatalf("animated preview %s ct=%q", style.ID, aRec.Header().Get("Content-Type"))
			}
			if g, err := gif.DecodeAll(bytes.NewReader(aRec.Body.Bytes())); err != nil || len(g.Image) < 2 {
				t.Fatalf("animated preview %s invalid GIF: err=%v frames=%d", style.ID, err, len(g.Image))
			}
		})
	}

	badRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/fbz-previews/poster-wall?variant=static", nil)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("SubX style ID must be rejected with 400, got %d", badRec.Code)
	}
}

func TestMPYAMLTitleConfigAndConfigColorMode(t *testing.T) {
	parsed, err := ParseTitleConfig(TitleExample)
	if err != nil {
		t.Fatalf("ParseTitleConfig(TitleExample): %v", err)
	}
	if parsed["电影"].Title != "电影" || parsed["电影"].Subtitle != "MOVIES" || parsed["电影"].AccentColor != "#B5845C" {
		t.Fatalf("unexpected parsed 电影 entry: %+v", parsed["电影"])
	}
	if parsed["电视剧"].Subtitle != "TV SHOWS" || parsed["电视剧"].AccentColor != "" {
		t.Fatalf("unexpected parsed 电视剧 entry: %+v", parsed["电视剧"])
	}

	if _, err := ParseTitleConfig(":::not-valid-yaml:\n  - ["); err == nil {
		t.Fatalf("expected invalid YAML to fail ParseTitleConfig")
	}

	// Verify config color mode extracts #B5845C from title_config 3rd entry.
	cfg := DefaultMPSettings()
	cfg.BgColorMode = "config"
	cfg.TitleConfig = TitleExample
	cfg.CoverStyleVariant = "static"
	cfg.Resolution = "480p"
	d := MPSettingsToDesign(cfg, "电影", nil, parsed)
	if d.ColorMode != "config" || d.ConfigAccentColor != "#B5845C" {
		t.Fatalf("expected config accent #B5845C, got mode=%q color=%q", d.ColorMode, d.ConfigAccentColor)
	}
	acc, _ := ExtractDominantTintAndAccentWithConfig(nil, mpMint, "config", "", d.ConfigAccentColor)
	if acc.R != 0xB5 || acc.G != 0x84 || acc.B != 0x5C {
		t.Fatalf("expected RGB(0xB5,0x84,0x5C), got %+v", acc)
	}
	// Verify rgb(...) and named colors in ParseMPColor.
	if c, ok := ParseMPColor("rgb(10, 20, 30)"); !ok || c.R != 10 || c.G != 20 || c.B != 30 {
		t.Fatalf("ParseMPColor rgb failed: %+v ok=%v", c, ok)
	}
	if c, ok := ParseMPColor("teal"); !ok || c.G != 128 || c.B != 128 {
		t.Fatalf("ParseMPColor named color failed: %+v ok=%v", c, ok)
	}
}

func TestMPPerLibraryStyleOverrideAndClear(t *testing.T) {
	t.Parallel()
	svc, _ := openTestService(t, newFakeGateway(true))
	r := svc.Routes()

	// Default style -> index 2, variant static
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/select-style", map[string]any{"index": 2}); rec.Code != http.StatusOK {
		t.Fatalf("select-style default: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/set-variant", map[string]any{"variant": "static"}); rec.Code != http.StatusOK {
		t.Fatalf("set-variant default: %d %s", rec.Code, rec.Body.String())
	}

	// Override lib-synth-movies -> index 8, animated
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/select-style", map[string]any{"index": 8, "library_id": "lib-synth-movies"}); rec.Code != http.StatusOK {
		t.Fatalf("select-style lib: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/set-variant", map[string]any{"variant": "animated", "library_id": "lib-synth-movies"}); rec.Code != http.StatusOK {
		t.Fatalf("set-variant lib: %d %s", rec.Code, rec.Body.String())
	}

	state := svc.GetPageState(context.Background())
	if state["style_index"] != 2 || state["style_variant"] != "static" {
		t.Fatalf("unexpected default style: %v %v", state["style_index"], state["style_variant"])
	}
	libs := state["libraries"].([]map[string]any)
	foundOverride := false
	for _, l := range libs {
		if l["id"] == "lib-synth-movies" {
			if l["own_style"] != true || l["own_index"] != 8 || l["own_variant"] != "animated" {
				t.Fatalf("expected lib override (8, animated), got %+v", l)
			}
			foundOverride = true
		}
	}
	if !foundOverride {
		t.Fatalf("lib-synth-movies missing from page-state")
	}

	// Clear override
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/clear-library-style", map[string]any{"library_id": "lib-synth-movies"}); rec.Code != http.StatusOK {
		t.Fatalf("clear-library-style: %d %s", rec.Code, rec.Body.String())
	}
	state2 := svc.GetPageState(context.Background())
	for _, l := range state2["libraries"].([]map[string]any) {
		if l["id"] == "lib-synth-movies" && l["own_style"] == true {
			t.Fatalf("expected own_style cleared, got %+v", l)
		}
	}
}

func TestMPLocalPreviewGenerateServeAndClear(t *testing.T) {
	t.Parallel()
	svc, _ := openTestService(t, newFakeGateway(true))
	r := svc.Routes()

	rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/generate-preview", map[string]any{"library_id": "lib-synth-movies"})
	if rec.Code != http.StatusOK {
		t.Fatalf("generate-preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	st := svc.GetPageState(context.Background())
	if st["local_preview"] == nil {
		t.Fatalf("expected local_preview set in page-state")
	}

	// Serve local static + animated preview for style 1
	sRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/fbz-previews/fbz_prologue?variant=static&local=1", nil)
	if sRec.Code != http.StatusOK || sRec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("local static preview failed: %d ct=%q", sRec.Code, sRec.Header().Get("Content-Type"))
	}
	aRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/fbz-previews/fbz_prologue?variant=animated&local=1", nil)
	if aRec.Code != http.StatusOK || aRec.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("local animated preview failed: %d ct=%q", aRec.Code, aRec.Header().Get("Content-Type"))
	}

	// Clear preview
	cRec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/clear-preview", map[string]any{})
	if cRec.Code != http.StatusOK {
		t.Fatalf("clear-preview status=%d", cRec.Code)
	}
	st2 := svc.GetPageState(context.Background())
	if lp, ok := st2["local_preview"].(*LocalPreviewState); ok && lp != nil {
		t.Fatalf("expected local_preview cleared, got %+v", lp)
	}
}

func TestMPGenerateHistoryRetentionDeleteAndStopTask(t *testing.T) {
	t.Parallel()
	gw := newFakeGateway(true)
	svc, _ := openTestService(t, gw)
	r := svc.Routes()
	ctx := context.Background()

	// Configure fast static 480p with per-library retention limit = 2.
	cfg := DefaultMPSettings()
	cfg.CoverStyleVariant = "static"
	cfg.Resolution = "480p"
	cfg.CoversHistoryLimitPerLibrary = 2
	if _, err := svc.SaveMPSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveMPSettings: %v", err)
	}

	// Run 3 generations for lib-synth-movies and wait for completion each time.
	for round := 0; round < 3; round++ {
		rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/generate-now", map[string]any{"library_id": "lib-synth-movies"})
		if rec.Code != http.StatusOK {
			t.Fatalf("round %d generate-now: %d %s", round, rec.Code, rec.Body.String())
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if snap := svc.mpTaskSnapshot(); snap["running"] == false {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		time.Sleep(15 * time.Millisecond)
	}

	hist, err := svc.store.ListHistory(ctx, 50)
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if len(hist) != 2 {
		t.Fatalf("expected per-library retention limit=2, got %d history items", len(hist))
	}

	// Fetch history image & delete one item.
	imgRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/history/"+hist[0].ID+"/image", nil)
	if imgRec.Code != http.StatusOK || imgRec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("GET history image: %d ct=%q", imgRec.Code, imgRec.Header().Get("Content-Type"))
	}
	delRec := doMPReq(t, r, http.MethodDelete, "/api/plugins/cover_studio/history/"+hist[0].ID, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE history: %d %s", delRec.Code, delRec.Body.String())
	}
	imgAfter := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/history/"+hist[0].ID+"/image", nil)
	if imgAfter.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after deleting history item, got %d", imgAfter.Code)
	}

	// Library thumb endpoint works and returns private Cache-Control.
	thRec := doMPReq(t, r, http.MethodGet, "/api/plugins/cover_studio/libraries/lib-synth-movies/thumb", nil)
	if thRec.Code != http.StatusOK || !strings.Contains(thRec.Header().Get("Cache-Control"), "private") {
		t.Fatalf("GET library thumb: %d cc=%q", thRec.Code, thRec.Header().Get("Cache-Control"))
	}

	// Verify task cancellation via /stop-task on a slow upload.
	started := make(chan struct{}, 1)
	gw.onUpload = func(uCtx context.Context, _ string, _ []byte, _ string) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-uCtx.Done()
		return uCtx.Err()
	}
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/generate-now", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("generate-now for cancel test: %d", rec.Code)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for task to reach upload")
	}
	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/stop-task", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("stop-task failed: %d", rec.Code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if svc.mpTaskSnapshot()["running"] == false {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if svc.mpTaskSnapshot()["running"] == true {
		t.Fatalf("expected task to stop after /stop-task")
	}
}

func TestMPMaintenanceCleanupSafetyAndPathTraversal(t *testing.T) {
	t.Parallel()
	gw := newFakeGateway(true)
	svc, _ := openTestService(t, gw)
	r := svc.Routes()
	ctx := context.Background()

	// Seed an unrelated file outside plugin data dir to prove clean-images never touches it.
	outsideDir := t.TempDir()
	keepFile := filepath.Join(outsideDir, "user_important.jpg")
	if err := os.WriteFile(keepFile, []byte("keep-me"), 0o644); err != nil {
		t.Fatalf("write keepFile: %v", err)
	}
	pluginFile := filepath.Join(outsideDir, "mcg_movies_20261230.jpg")
	if err := os.WriteFile(pluginFile, []byte("plugin-gen"), 0o644); err != nil {
		t.Fatalf("write pluginFile: %v", err)
	}

	cfg := DefaultMPSettings()
	cfg.CoversOutput = outsideDir
	if _, err := svc.SaveMPSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveMPSettings: %v", err)
	}

	// Upload an asset + a user font, then run clean-images & clean-fonts.
	if _, err := svc.UploadAsset(ctx, "p.png", "poster", "lib-synth-movies", makeSyntheticPNG(64, 64, color.RGBA{10, 20, 30, 255})); err != nil {
		t.Fatalf("UploadAsset: %v", err)
	}
	sysBefore := len(svc.fonts.SystemFonts())

	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/clean-images", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("clean-images failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("clean-images must NEVER delete unrelated user files: %v", err)
	}
	if _, err := os.Stat(pluginFile); !os.IsNotExist(err) {
		t.Fatalf("clean-images should delete plugin-generated mcg_* file in covers_output")
	}

	if rec := doMPReq(t, r, http.MethodPost, "/api/plugins/cover_studio/clean-fonts", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("clean-fonts failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(svc.fonts.SystemFonts()) != sysBefore {
		t.Fatalf("clean-fonts must NEVER touch system fonts: before=%d after=%d", sysBefore, len(svc.fonts.SystemFonts()))
	}

	// Verify path traversal rejection on library thumb, history delete, and select-style.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/plugins/cover_studio/libraries/..%2Fetc%2Fpasswd/thumb", nil},
		{http.MethodDelete, "/api/plugins/cover_studio/history/..%2Fetc", nil},
		{http.MethodPost, "/api/plugins/cover_studio/select-style", map[string]any{"index": 1, "library_id": "../escape"}},
		{http.MethodPost, "/api/plugins/cover_studio/clear-library-style", map[string]any{"library_id": "../escape"}},
		{http.MethodPost, "/api/plugins/cover_studio/generate-preview", map[string]any{"library_id": "../escape"}},
	} {
		rec := doMPReq(t, r, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("traversal %s %s expected 4xx, got %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Verify covers_input traversal in library name is ignored safely.
	if got := loadCustomFolderPosters(outsideDir, "../etc", 4); len(got) != 0 {
		t.Fatalf("expected traversal library name to load 0 files, got %d", len(got))
	}
}

func TestMPLegacySubXDBFallbackCompatibility(t *testing.T) {
	t.Parallel()
	svc, mgr := openTestService(t, newFakeGateway(true))
	ctx := context.Background()

	// Seed legacy SubX rows directly into SQLite (mode="subx", layout="poster-wall", theme_id="curated:cinema-gold", no fbz_style).
	legacyJSON := `{"version":1,"mode":"subx","layout":"poster-wall","theme_id":"curated:cinema-gold","animated":false,"format":"png","title":{"text":"旧版电影库"}}`
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO cover_studio_projects (library_id, library_name, design_json, updated_at) VALUES (?, ?, ?, ?)`,
		"lib-legacy", "旧版电影库", legacyJSON, svc.nowFn().UTC().Format(SQLiteTimeLayout),
	); err != nil {
		t.Fatalf("seed legacy project: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO cover_studio_templates (id, name, description, mode, tags_json, design_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"tpl-legacy", "旧版模板", "legacy", "subx", "[]", legacyJSON, svc.nowFn().UTC().Format(SQLiteTimeLayout), svc.nowFn().UTC().Format(SQLiteTimeLayout),
	); err != nil {
		t.Fatalf("seed legacy template: %v", err)
	}

	projects, err := svc.ListProjects(ctx)
	if err != nil || len(projects) != 1 {
		t.Fatalf("ListProjects legacy failed: err=%v len=%d", err, len(projects))
	}
	if projects[0].Design.Mode != "fbz" || projects[0].Design.FBZStyle != "fbz_imax" {
		t.Fatalf("expected legacy SubX project upgraded to (fbz, fbz_imax), got (%q, %q)", projects[0].Design.Mode, projects[0].Design.FBZStyle)
	}

	templates, err := svc.ListTemplates(ctx)
	if err != nil || len(templates) != 1 {
		t.Fatalf("ListTemplates legacy failed: err=%v len=%d", err, len(templates))
	}
	if templates[0].Design.Mode != "fbz" || templates[0].Design.FBZStyle != "fbz_imax" {
		t.Fatalf("expected legacy SubX template upgraded to (fbz, fbz_imax), got (%q, %q)", templates[0].Design.Mode, templates[0].Design.FBZStyle)
	}
}
