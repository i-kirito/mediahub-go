package coverstudio

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type fakeMediaGateway struct {
	mu           sync.Mutex
	configured   bool
	isFBZ        bool
	libraries    []MediaLibrary
	covers       map[string][]byte
	coverMIMEs   map[string]string
	posterBytes  []byte
	uploadCount  int
	lastUploaded map[string][]byte
}

func newFakeGateway(isFBZ bool) *fakeMediaGateway {
	return &fakeMediaGateway{
		configured: true,
		isFBZ:      isFBZ,
		libraries: []MediaLibrary{
			{ID: "lib-synth-movies", Name: "合成电影库", CollectionType: "movies", ItemCount: 128},
			{ID: "lib-synth-tv", Name: "合成剧集库", CollectionType: "tvshows", ItemCount: 64},
		},
		covers:       make(map[string][]byte),
		coverMIMEs:   make(map[string]string),
		posterBytes:  makeSyntheticPNG(240, 360, color.RGBA{45, 90, 210, 255}),
		lastUploaded: make(map[string][]byte),
	}
}

func (f *fakeMediaGateway) Configured() bool { return f.configured }
func (f *fakeMediaGateway) IsFBZ(context.Context) bool {
	return f.isFBZ
}
func (f *fakeMediaGateway) ListLibraries(context.Context) ([]MediaLibrary, error) {
	return append([]MediaLibrary(nil), f.libraries...), nil
}
func (f *fakeMediaGateway) GetLibraryItemCount(_ context.Context, libraryID string) (int, error) {
	for _, l := range f.libraries {
		if l.ID == libraryID {
			return l.ItemCount, nil
		}
	}
	return 0, nil
}
func (f *fakeMediaGateway) ListLibraryPosterRefs(_ context.Context, _ string, limit int) ([]MediaPosterRef, error) {
	out := make([]MediaPosterRef, 0, limit)
	for i := 0; i < min(limit, 4); i++ {
		out = append(out, MediaPosterRef{
			ItemID:    "item-synth-" + string(rune('a'+i)),
			Name:      "合成海报",
			ImagePath: "Primary",
		})
	}
	return out, nil
}
func (f *fakeMediaGateway) FetchItemImage(context.Context, string, string, int) ([]byte, string, error) {
	return f.posterBytes, "image/png", nil
}
func (f *fakeMediaGateway) FetchLibraryCover(_ context.Context, libraryID string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.covers[libraryID]; ok {
		return append([]byte(nil), b...), f.coverMIMEs[libraryID], nil
	}
	return nil, "", nil
}
func (f *fakeMediaGateway) UploadLibraryCover(_ context.Context, libraryID string, data []byte, mimeType string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploadCount++
	f.covers[libraryID] = append([]byte(nil), data...)
	f.coverMIMEs[libraryID] = mimeType
	f.lastUploaded[libraryID] = append([]byte(nil), data...)
	if f.isFBZ {
		return "fbz", nil
	}
	return "emby", nil
}

func makeSyntheticPNG(w, h int, c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := img.PixOffset(x, y)
			img.Pix[o+0] = uint8((int(c.R) + x/3) % 256)
			img.Pix[o+1] = uint8((int(c.G) + y/3) % 256)
			img.Pix[o+2] = c.B
			img.Pix[o+3] = 255
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func openTestService(t *testing.T, gw MediaGateway) (*Service, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		DataDir:             dir,
		MediaHubDBPath:      dir + "/mediahub.db",
		TelemetryDBPath:     dir + "/telemetry.db",
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithDataDir(dir),
		WithMediaGateway(gw),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc, mgr
}

func TestAll8FBZStylesStaticAndAnimatedGIFAndSizeCap(t *testing.T) {
	fm := NewFontManager("")
	poster := makeSyntheticPNG(200, 300, color.RGBA{60, 120, 220, 255})

	// Verify all 8 styles + animated_1..animated_8 aliases.
	for i, spec := range FBZStyles() {
		alias := "animated_" + string(rune('1'+i))
		resolved, ok := NormalizeFBZStyle(alias)
		if !ok || resolved.ID != spec.ID {
			t.Fatalf("alias %q resolved to %+v (ok=%v), want %s", alias, resolved, ok, spec.ID)
		}

		// 1. Static PNG
		dPNG := DefaultDesign()
		dPNG.Mode = "fbz"
		dPNG.FBZStyle = alias
		dPNG.Width = 640
		dPNG.Height = 360
		dPNG.Format = "png"
		dPNG.Animated = false
		dPNG.Title.Text = "合成" + spec.Name
		resPNG, err := RenderFBZ(fm, RenderRequest{Design: dPNG, PosterBytes: [][]byte{poster}, ItemCount: 42})
		if err != nil {
			t.Fatalf("RenderFBZ PNG %s: %v", spec.ID, err)
		}
		if resPNG.MimeType != "image/png" {
			t.Fatalf("unexpected mime %q", resPNG.MimeType)
		}
		if _, err := png.Decode(bytes.NewReader(resPNG.Data)); err != nil {
			t.Fatalf("invalid PNG output for %s: %v", spec.ID, err)
		}

		// 2. Static JPEG
		dJPG := dPNG
		dJPG.Format = "jpeg"
		resJPG, err := RenderFBZ(fm, RenderRequest{Design: dJPG, PosterBytes: [][]byte{poster}})
		if err != nil {
			t.Fatalf("RenderFBZ JPEG %s: %v", spec.ID, err)
		}
		if resJPG.MimeType != "image/jpeg" {
			t.Fatalf("unexpected mime %q", resJPG.MimeType)
		}
		if _, err := jpeg.Decode(bytes.NewReader(resJPG.Data)); err != nil {
			t.Fatalf("invalid JPEG output for %s: %v", spec.ID, err)
		}

		// 3. Animated GIF
		dGIF := dPNG
		dGIF.Format = "gif"
		dGIF.Animated = true
		dGIF.Resolution = "540p"
		dGIF.Frames = 6
		dGIF.FPS = 8
		resGIF, err := RenderFBZ(fm, RenderRequest{Design: dGIF, PosterBytes: [][]byte{poster}})
		if err != nil {
			t.Fatalf("RenderFBZ GIF %s: %v", spec.ID, err)
		}
		if resGIF.MimeType != "image/gif" || len(resGIF.Data) > MaxCoverBytes {
			t.Fatalf("GIF %s invalid mime=%q bytes=%d", spec.ID, resGIF.MimeType, len(resGIF.Data))
		}
		decodedGIF, err := gif.DecodeAll(bytes.NewReader(resGIF.Data))
		if err != nil || len(decodedGIF.Image) < 2 {
			t.Fatalf("GIF %s decode failed or too few frames: err=%v frames=%d", spec.ID, err, len(decodedGIF.Image))
		}
	}

	// Verify graceful GIF downgrade under tight size cap.
	var noisyFrames []*image.RGBA
	for f := 0; f < 8; f++ {
		img := image.NewRGBA(image.Rect(0, 0, 480, 270))
		for y := 0; y < 270; y++ {
			for x := 0; x < 480; x++ {
				o := img.PixOffset(x, y)
				v := int((x*37 + y*19 + f*53) % 256)
				img.Pix[o+0] = uint8(v)
				img.Pix[o+1] = uint8((v * 3) % 256)
				img.Pix[o+2] = uint8((v * 7) % 256)
				img.Pix[o+3] = 255
			}
		}
		noisyFrames = append(noisyFrames, img)
	}
	smallCap := 160 * 1024 // 160 KiB forces multi-step downgrade
	data, _, _, _, downgraded, err := EncodeGIFWithSizeCap(noisyFrames, 10, smallCap)
	if err != nil {
		t.Fatalf("EncodeGIFWithSizeCap: %v", err)
	}
	if !downgraded {
		t.Fatalf("expected graceful downgrade under tight size cap, len=%d", len(data))
	}
	if _, err := gif.DecodeAll(bytes.NewReader(data)); err != nil {
		t.Fatalf("downgraded GIF invalid: %v", err)
	}
}

func TestAll8SubXLayoutsAnd16CuratedThemes(t *testing.T) {
	fm := NewFontManager("")

	layouts := SubXLayouts()
	if len(layouts) != 8 {
		t.Fatalf("expected 8 SubX layouts, got %d", len(layouts))
	}
	for _, l := range layouts {
		d := DefaultDesign()
		d.Mode = "subx"
		d.Layout = l.ID
		d.Width = 640
		d.Height = 360
		d.Title.Text = "封面测试 " + l.Name
		res, err := RenderSubX(fm, RenderRequest{Design: d, ItemCount: 99})
		if err != nil {
			t.Fatalf("RenderSubX layout %s: %v", l.ID, err)
		}
		if _, err := png.Decode(bytes.NewReader(res.Data)); err != nil {
			t.Fatalf("invalid PNG for SubX layout %s: %v", l.ID, err)
		}
	}

	themes := CuratedThemes()
	if len(themes) != 16 {
		t.Fatalf("expected 16 curated themes, got %d", len(themes))
	}
	for _, th := range themes {
		d := th.Design
		d.Width = 480
		d.Height = 270
		d.Title.Text = th.Name
		res, err := RenderSubX(fm, RenderRequest{Design: d, ItemCount: 24})
		if err != nil {
			t.Fatalf("RenderSubX theme %s: %v", th.ID, err)
		}
		if _, err := png.Decode(bytes.NewReader(res.Data)); err != nil {
			t.Fatalf("invalid PNG for theme %s: %v", th.ID, err)
		}
	}
}

func TestCJKTextRendersNonBlankPixels(t *testing.T) {
	fm := NewFontManager("")
	if !fm.HasCJKFont() {
		t.Fatalf("expected at least one discovered system CJK font")
	}
	bg := color.RGBA{12, 16, 28, 255}
	canvas := image.NewRGBA(image.Rect(0, 0, 520, 140))
	for y := 0; y < 140; y++ {
		for x := 0; x < 520; x++ {
			canvas.SetRGBA(x, y, bg)
		}
	}
	fm.DrawText(canvas, "封面工坊中文渲染验证", 260, 88, textDrawOptions{
		FontKey: "auto",
		Size:    44,
		Color:   color.NRGBA{255, 255, 255, 255},
		Weight:  700,
		Align:   "center",
	})
	nonBg := 0
	for y := 0; y < 140; y++ {
		for x := 0; x < 520; x++ {
			c := canvas.RGBAAt(x, y)
			if c.R > 80 || c.G > 80 || c.B > 80 {
				nonBg++
			}
		}
	}
	if nonBg < 400 {
		t.Fatalf("expected Chinese glyphs to paint >400 bright pixels, got %d", nonBg)
	}
}

func TestBackupBeforeOverwriteAndRestoreFlow(t *testing.T) {
	gw := newFakeGateway(true)
	oldCover := makeSyntheticPNG(120, 68, color.RGBA{220, 40, 40, 255})
	gw.covers["lib-synth-movies"] = oldCover
	gw.coverMIMEs["lib-synth-movies"] = "image/png"

	svc, _ := openTestService(t, gw)
	ctx := context.Background()

	d := DefaultDesign()
	d.Mode = "subx"
	d.Width = 480
	d.Height = 270
	d.Title.Text = "新电影库封面"

	job, err := svc.StartGenerateJob(ctx, GenerateRequest{
		LibraryID:     "lib-synth-movies",
		LibraryName:   "合成电影库",
		Design:        &d,
		ApplyToServer: true,
	}, "single")
	if err != nil {
		t.Fatalf("StartGenerateJob: %v", err)
	}

	// Wait for async job completion.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := svc.GetJob(ctx, job.ID)
		if err == nil && (cur.Status == "succeeded" || cur.Status == "failed") {
			if cur.Status != "succeeded" {
				t.Fatalf("job failed: %+v", cur)
			}
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Verify old cover was backed up before overwrite.
	backups, err := svc.ListBackups(ctx)
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup, got %d err=%v", len(backups), err)
	}
	if bytes.Equal(gw.covers["lib-synth-movies"], oldCover) {
		t.Fatalf("expected new cover to overwrite old cover")
	}

	// One-click restore writes old cover back to media server.
	restored, target, err := svc.RestoreBackup(ctx, backups[0].ID)
	if err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if target != "fbz" || restored.RestoredAt == "" {
		t.Fatalf("unexpected restore result: target=%q backup=%+v", target, restored)
	}
	if !bytes.Equal(gw.covers["lib-synth-movies"], oldCover) {
		t.Fatalf("restored cover bytes do not match original backup")
	}
}

func TestTemplatesImportExportMagicBytesPathTraversalAndCron(t *testing.T) {
	svc, _ := openTestService(t, newFakeGateway(true))
	ctx := context.Background()
	r := svc.Routes()

	// 1. Template create, export, import, and invalid rejection.
	tpl, err := svc.CreateTemplate(ctx, Template{
		Name:        "测试模板",
		Description: "合成测试",
		Design:      DefaultDesign(),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	expRec := httptest.NewRecorder()
	r.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/templates/"+tpl.ID+"/export", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("export template status=%d body=%s", expRec.Code, expRec.Body.String())
	}
	impRec := httptest.NewRecorder()
	r.ServeHTTP(impRec, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/templates/import", bytes.NewReader(expRec.Body.Bytes())))
	if impRec.Code != http.StatusOK {
		t.Fatalf("import template status=%d body=%s", impRec.Code, impRec.Body.String())
	}
	badImp := httptest.NewRecorder()
	r.ServeHTTP(badImp, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/templates/import", strings.NewReader(`{"schema":"evil.schema","name":"bad"}`)))
	if badImp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad template schema, got %d", badImp.Code)
	}

	// 2. Magic-byte rejection for bogus asset and bogus font uploads.
	uploadMultipart := func(path, field, filename string, content []byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile(field, filename)
		_, _ = fw.Write(content)
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, path, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := uploadMultipart("/api/plugins/cover_studio/assets", "file", "evil.png", []byte("<script>alert(1)</script>")); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for spoofed image upload, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := uploadMultipart("/api/plugins/cover_studio/fonts", "file", "evil.ttf", []byte("not-a-font-file-payload")); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for spoofed font upload, got %d body=%s", rec.Code, rec.Body.String())
	}
	validPNG := makeSyntheticPNG(64, 64, color.RGBA{10, 120, 200, 255})
	if rec := uploadMultipart("/api/plugins/cover_studio/assets", "file", "../../escape.png", validPNG); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid PNG (sanitized name), got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Direct path traversal check in Store.SafePath.
	for _, bad := range []string{"../secret.png", "../../etc/passwd", "sub/file.png", `a\b.png`, "not-a-uuid.png"} {
		if _, err := svc.store.SafePath("assets", bad); err == nil {
			t.Fatalf("expected path traversal rejection for %q", bad)
		}
	}

	// 4. Cron validation (5-field Asia/Shanghai).
	if _, err := svc.ValidateCron("0 4 * * *"); err != nil {
		t.Fatalf("expected valid 5-field cron, got %v", err)
	}
	for _, badCron := range []string{"", "0 0 4 * * *", "99 99 * * *", "invalid cron"} {
		if _, err := svc.ValidateCron(badCron); err == nil {
			t.Fatalf("expected error for invalid cron %q", badCron)
		}
	}
}

func TestRBACAndCSRFProtection(t *testing.T) {
	svc, mgr := openTestService(t, newFakeGateway(true))
	ctx := context.Background()
	localEnabled := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "synthetic-cover-studio-jwt-secret-key-32b",
		LocalAuthEnabled:   &localEnabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "AdminPassword123!",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	r := chi.NewRouter()
	r.Group(func(admin chi.Router) {
		admin.Use(authSvc.CSRFMiddleware())
		admin.Use(authSvc.AuthMiddleware())
		admin.Use(authSvc.RequireAdmin())
		svc.MountRoutes(admin)
	})

	// 1. Unauthenticated request -> 401 fail-closed.
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/status", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated request, got %d", unauthRec.Code)
	}

	// 2. Authenticate as admin to get valid session cookie.
	loginRes, err := authSvc.Login(ctx, auth.LoginRequest{
		Username: "admin",
		Password: "AdminPassword123!",
	})
	if err != nil || loginRes == nil || loginRes.Session == nil || loginRes.Session.ID == "" {
		t.Fatalf("admin login failed: %v", err)
	}
	sessToken := loginRes.Session.ID

	// 3. Authenticated admin GET -> 200.
	okReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10307/api/plugins/cover_studio/status", nil)
	okReq.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: sessToken})
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated admin GET, got %d body=%s", okRec.Code, okRec.Body.String())
	}

	// 4. Cross-origin CSRF write attempt -> 403 rejected.
	csrfReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10307/api/plugins/cover_studio/templates", strings.NewReader(`{"name":"csrf"}`))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Origin", "https://evil.example.com")
	csrfReq.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: sessToken})
	csrfRec := httptest.NewRecorder()
	r.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin CSRF POST, got %d body=%s", csrfRec.Code, csrfRec.Body.String())
	}

	// 5. Same-origin authenticated admin POST -> 200.
	goodPost := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10307/api/plugins/cover_studio/templates", strings.NewReader(`{"name":"ok-tpl","design":{"mode":"fbz","fbz_style":"fbz_imax"}}`))
	goodPost.Header.Set("Content-Type", "application/json")
	goodPost.Header.Set("Origin", "http://127.0.0.1:10307")
	goodPost.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: sessToken})
	goodRec := httptest.NewRecorder()
	r.ServeHTTP(goodRec, goodPost)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin admin POST, got %d body=%s", goodRec.Code, goodRec.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(goodRec.Body.Bytes(), &env); err != nil || env["status"] != "success" {
		t.Fatalf("unexpected response envelope: %s", goodRec.Body.String())
	}

	// Ensure scheduler starts and stops cleanly without leaks.
	svc.StartScheduler(ctx)
	svc.StopScheduler()
	_ = os.ErrNotExist
}
