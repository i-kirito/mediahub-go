package coverstudio

import (
	"bytes"
	"context"
	"encoding/binary"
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
	"path/filepath"
	"sort"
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

// buildMinimalCJKTestTTF deterministically synthesizes a minimal valid TrueType
// (.ttf) font containing real vector outlines for the given BMP runes so CJK
// rendering tests do not depend on host OS system fonts (e.g. GitHub Actions ubuntu-latest).
func buildMinimalCJKTestTTF(runes []rune) []byte {
	sorted := append([]rune(nil), runes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	// Deduplicate BMP runes.
	uniq := make([]uint16, 0, len(sorted))
	for _, r := range sorted {
		if r <= 0 || r > 0xFFFF {
			continue
		}
		u := uint16(r)
		if len(uniq) == 0 || uniq[len(uniq)-1] != u {
			uniq = append(uniq, u)
		}
	}
	numGlyphs := len(uniq) + 1 // gid 0 = .notdef, gids 1..N = runes

	// Build simple TrueType glyph outline: solid 700x700 rectangle (clockwise outer contour).
	// Points: (120,100) -> (120,800) -> (820,800) -> (820,100)
	makeRectGlyph := func() []byte {
		var g bytes.Buffer
		_ = binary.Write(&g, binary.BigEndian, int16(1))   // numberOfContours
		_ = binary.Write(&g, binary.BigEndian, int16(120)) // xMin
		_ = binary.Write(&g, binary.BigEndian, int16(100)) // yMin
		_ = binary.Write(&g, binary.BigEndian, int16(820)) // xMax
		_ = binary.Write(&g, binary.BigEndian, int16(800)) // yMax
		_ = binary.Write(&g, binary.BigEndian, uint16(3))  // endPtsOfContours[0] = 3 (4 points)
		_ = binary.Write(&g, binary.BigEndian, uint16(0))  // instructionLength = 0
		// Flags: bit 0 = on-curve (0x01); 16-bit signed deltas for X and Y.
		g.Write([]byte{0x01, 0x01, 0x01, 0x01})
		// xCoordinates deltas: +120, 0, +700, 0
		for _, dx := range []int16{120, 0, 700, 0} {
			_ = binary.Write(&g, binary.BigEndian, dx)
		}
		// yCoordinates deltas: +100, +700, 0, -700
		for _, dy := range []int16{100, 700, 0, -700} {
			_ = binary.Write(&g, binary.BigEndian, dy)
		}
		for g.Len()%4 != 0 {
			g.WriteByte(0)
		}
		return g.Bytes()
	}

	// glyf + loca (indexToLocFormat = 1 -> 32-bit offsets)
	var glyfBuf, locaBuf bytes.Buffer
	glyphData := makeRectGlyph()
	for gid := 0; gid < numGlyphs; gid++ {
		_ = binary.Write(&locaBuf, binary.BigEndian, uint32(glyfBuf.Len()))
		glyfBuf.Write(glyphData)
	}
	_ = binary.Write(&locaBuf, binary.BigEndian, uint32(glyfBuf.Len()))

	// cmap (Format 4, platformID=3 encodingID=1 Unicode BMP)
	segCount := len(uniq) + 1 // one segment per rune + 0xFFFF terminator
	segCountX2 := uint16(segCount * 2)
	searchRange := uint16(2)
	entrySelector := uint16(0)
	for searchRange*2 <= segCountX2 {
		searchRange *= 2
		entrySelector++
	}
	rangeShift := segCountX2 - searchRange

	var fmt4 bytes.Buffer
	fmt4Len := uint16(16 + segCount*8)
	_ = binary.Write(&fmt4, binary.BigEndian, uint16(4)) // format
	_ = binary.Write(&fmt4, binary.BigEndian, fmt4Len)   // length
	_ = binary.Write(&fmt4, binary.BigEndian, uint16(0)) // language
	_ = binary.Write(&fmt4, binary.BigEndian, segCountX2)
	_ = binary.Write(&fmt4, binary.BigEndian, searchRange)
	_ = binary.Write(&fmt4, binary.BigEndian, entrySelector)
	_ = binary.Write(&fmt4, binary.BigEndian, rangeShift)
	for _, u := range uniq {
		_ = binary.Write(&fmt4, binary.BigEndian, u) // endCode
	}
	_ = binary.Write(&fmt4, binary.BigEndian, uint16(0xFFFF))
	_ = binary.Write(&fmt4, binary.BigEndian, uint16(0)) // reservedPad
	for _, u := range uniq {
		_ = binary.Write(&fmt4, binary.BigEndian, u) // startCode
	}
	_ = binary.Write(&fmt4, binary.BigEndian, uint16(0xFFFF))
	for i, u := range uniq {
		gid := uint16(i + 1)
		delta := int16(gid - u)
		_ = binary.Write(&fmt4, binary.BigEndian, delta) // idDelta
	}
	_ = binary.Write(&fmt4, binary.BigEndian, int16(1)) // 0xFFFF + 1 == 0
	for range segCount {
		_ = binary.Write(&fmt4, binary.BigEndian, uint16(0)) // idRangeOffset
	}

	var cmapBuf bytes.Buffer
	_ = binary.Write(&cmapBuf, binary.BigEndian, uint16(0))  // version
	_ = binary.Write(&cmapBuf, binary.BigEndian, uint16(1))  // numTables
	_ = binary.Write(&cmapBuf, binary.BigEndian, uint16(3))  // platformID (Windows)
	_ = binary.Write(&cmapBuf, binary.BigEndian, uint16(1))  // encodingID (Unicode BMP)
	_ = binary.Write(&cmapBuf, binary.BigEndian, uint32(12)) // subtable offset
	cmapBuf.Write(fmt4.Bytes())

	// head (54 bytes)
	head := make([]byte, 54)
	binary.BigEndian.PutUint32(head[0:4], 0x00010000)   // major.minor
	binary.BigEndian.PutUint32(head[4:8], 0x00010000)   // fontRevision
	binary.BigEndian.PutUint32(head[12:16], 0x5F0F3CF5) // magicNumber
	binary.BigEndian.PutUint16(head[16:18], 0x000B)     // flags
	binary.BigEndian.PutUint16(head[18:20], 1000)       // unitsPerEm
	binary.BigEndian.PutUint16(head[36:38], 0)          // xMin
	binary.BigEndian.PutUint16(head[38:40], 0)          // yMin
	binary.BigEndian.PutUint16(head[40:42], 900)        // xMax
	binary.BigEndian.PutUint16(head[42:44], 900)        // yMax
	binary.BigEndian.PutUint16(head[46:48], 8)          // lowestRecPPEM
	binary.BigEndian.PutUint16(head[48:50], 2)          // fontDirectionHint
	binary.BigEndian.PutUint16(head[50:52], 1)          // indexToLocFormat (long 32-bit)

	// hhea (36 bytes)
	hhea := make([]byte, 36)
	binary.BigEndian.PutUint32(hhea[0:4], 0x00010000)
	binary.BigEndian.PutUint16(hhea[4:6], uint16(880))           // ascent
	descent := int16(-120)
	binary.BigEndian.PutUint16(hhea[6:8], uint16(descent)) // descent
	binary.BigEndian.PutUint16(hhea[10:12], 1000)                // advanceWidthMax
	binary.BigEndian.PutUint16(hhea[34:36], uint16(numGlyphs))   // numberOfHMetrics

	// hmtx
	var hmtxBuf bytes.Buffer
	for range numGlyphs {
		_ = binary.Write(&hmtxBuf, binary.BigEndian, uint16(1000)) // advanceWidth
		_ = binary.Write(&hmtxBuf, binary.BigEndian, int16(120))   // lsb
	}

	// maxp (32 bytes, version 1.0)
	maxp := make([]byte, 32)
	binary.BigEndian.PutUint32(maxp[0:4], 0x00010000)
	binary.BigEndian.PutUint16(maxp[4:6], uint16(numGlyphs))
	binary.BigEndian.PutUint16(maxp[6:8], 4) // maxPoints
	binary.BigEndian.PutUint16(maxp[8:10], 1) // maxContours

	// name (minimal empty table)
	name := make([]byte, 6)
	binary.BigEndian.PutUint16(name[4:6], 6)

	// post (version 3.0, 32 bytes)
	post := make([]byte, 32)
	binary.BigEndian.PutUint32(post[0:4], 0x00030000)

	type sfntTable struct {
		tag  string
		data []byte
	}
	tables := []sfntTable{
		{"cmap", cmapBuf.Bytes()},
		{"glyf", glyfBuf.Bytes()},
		{"head", head},
		{"hhea", hhea},
		{"hmtx", hmtxBuf.Bytes()},
		{"loca", locaBuf.Bytes()},
		{"maxp", maxp},
		{"name", name},
		{"post", post},
	}
	sort.Slice(tables, func(i, j int) bool { return tables[i].tag < tables[j].tag })

	checksum := func(b []byte) uint32 {
		var sum uint32
		for i := 0; i < len(b); i += 4 {
			var chunk [4]byte
			copy(chunk[:], b[i:])
			sum += binary.BigEndian.Uint32(chunk[:])
		}
		return sum
	}

	numTables := uint16(len(tables))
	sr := uint16(16)
	es := uint16(0)
	for sr*2 <= numTables*16 {
		sr *= 2
		es++
	}
	rs := numTables*16 - sr

	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, uint32(0x00010000)) // sfntVersion (TrueType)
	_ = binary.Write(&out, binary.BigEndian, numTables)
	_ = binary.Write(&out, binary.BigEndian, sr)
	_ = binary.Write(&out, binary.BigEndian, es)
	_ = binary.Write(&out, binary.BigEndian, rs)

	offset := uint32(12 + len(tables)*16)
	for _, tbl := range tables {
		out.WriteString(tbl.tag)
		_ = binary.Write(&out, binary.BigEndian, checksum(tbl.data))
		_ = binary.Write(&out, binary.BigEndian, offset)
		_ = binary.Write(&out, binary.BigEndian, uint32(len(tbl.data)))
		paddedLen := uint32((len(tbl.data) + 3) &^ 3)
		offset += paddedLen
	}
	for _, tbl := range tables {
		out.Write(tbl.data)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
	}
	return out.Bytes()
}

func countBrightCJKPixels(fm *FontManager, text string) int {
	bg := color.RGBA{12, 16, 28, 255}
	canvas := image.NewRGBA(image.Rect(0, 0, 520, 140))
	for y := 0; y < 140; y++ {
		for x := 0; x < 520; x++ {
			canvas.SetRGBA(x, y, bg)
		}
	}
	fm.DrawText(canvas, text, 260, 88, textDrawOptions{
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
	return nonBg
}

func TestCJKTextRendersNonBlankPixels(t *testing.T) {
	// 1. Deterministic zero-system-CJK-font path (mirrors minimal Linux CI runners such as ubuntu-latest):
	//    write a synthesized valid TrueType font with CJK outlines into a temporary custom fonts dir.
	fontDir := filepath.Join(t.TempDir(), "fonts")
	if err := os.MkdirAll(fontDir, 0o755); err != nil {
		t.Fatalf("mkdir fontDir: %v", err)
	}
	ttfBytes := buildMinimalCJKTestTTF([]rune{'影', '剧', '中', '文', '封', '面', '工', '坊'})
	format, hasCJK, _, err := ValidateFontBytes(ttfBytes)
	if err != nil || format != "ttf" || !hasCJK {
		t.Fatalf("synthesized CJK TTF validation failed: format=%q hasCJK=%v err=%v", format, hasCJK, err)
	}
	if err := os.WriteFile(filepath.Join(fontDir, "synthetic-cjk.ttf"), ttfBytes, 0o644); err != nil {
		t.Fatalf("write synthetic-cjk.ttf: %v", err)
	}

	fmCustomOnly := newFontManagerWithoutSystemFonts(fontDir)
	if !fmCustomOnly.HasCJKFont() {
		t.Fatalf("expected FontManager to discover custom CJK font from %s without system fonts", fontDir)
	}
	if got := countBrightCJKPixels(fmCustomOnly, "封面工坊中文"); got < 400 {
		t.Fatalf("expected custom CJK font to paint >400 bright pixels without system fonts, got %d", got)
	}

	// 2. Complete no-font resilience: when neither system nor custom CJK fonts exist,
	//    DrawText, RenderFBZ, and RenderSubX must degrade gracefully without panicking or erroring.
	fmEmpty := newFontManagerWithoutSystemFonts("")
	_ = countBrightCJKPixels(fmEmpty, "封面工坊中文")
	dFBZ := DefaultDesign()
	dFBZ.Mode = "fbz"
	dFBZ.Width = 320
	dFBZ.Height = 180
	dFBZ.Title.Text = "封面工坊"
	if res, err := RenderFBZ(fmEmpty, RenderRequest{Design: dFBZ}); err != nil || len(res.Data) == 0 {
		t.Fatalf("RenderFBZ with zero fonts failed: err=%v", err)
	}
	dSubX := DefaultDesign()
	dSubX.Mode = "subx"
	dSubX.Width = 320
	dSubX.Height = 180
	dSubX.Title.Text = "封面工坊"
	if res, err := RenderSubX(fmEmpty, RenderRequest{Design: dSubX}); err != nil || len(res.Data) == 0 {
		t.Fatalf("RenderSubX with zero fonts failed: err=%v", err)
	}

	// 3. When the host OS provides system CJK fonts (macOS / Alpine Docker image), also verify
	//    system font discovery and CJK pixel rendering.
	fmSystem := NewFontManager("")
	if fmSystem.HasCJKFont() {
		if got := countBrightCJKPixels(fmSystem, "封面工坊中文渲染验证"); got < 400 {
			t.Fatalf("expected discovered system CJK font to paint >400 bright pixels, got %d", got)
		}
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
