package coverstudio

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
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
	"golang.org/x/image/font/opentype"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/emby"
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
	onUpload     func(ctx context.Context, libraryID string, data []byte, mimeType string) error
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
func (f *fakeMediaGateway) UploadLibraryCover(ctx context.Context, libraryID string, data []byte, mimeType string) (string, error) {
	f.mu.Lock()
	hook := f.onUpload
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, libraryID, data, mimeType); err != nil {
			return "", err
		}
	}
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
	t.Parallel()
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

		// 3. Animated GIF (verify full 540p export path on fbz_imax & fbz_surround,
		//    and fast 360p preview path on the remaining styles to keep -race CI < 60s).
		dGIF := dPNG
		dGIF.Format = "gif"
		dGIF.Animated = true
		dGIF.Resolution = "540p"
		dGIF.Frames = 4
		dGIF.FPS = 8
		gifPreviewMode := "fast"
		if spec.ID == "fbz_imax" || spec.ID == "fbz_surround" {
			gifPreviewMode = ""
		}
		resGIF, err := RenderFBZ(fm, RenderRequest{Design: dGIF, PosterBytes: [][]byte{poster}, PreviewMode: gifPreviewMode})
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
	t.Parallel()
	fm := NewFontManager("")

	layouts := SubXLayouts()
	if len(layouts) != 8 {
		t.Fatalf("expected 8 SubX layouts, got %d", len(layouts))
	}
	for _, l := range layouts {
		d := DefaultDesign()
		d.Mode = "subx"
		d.Animated = false
		d.Format = "png"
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

	// Build simple TrueType glyph outline with per-glyph geometric variation so
	// different characters of identical length render distinct pixels even without
	// host OS CJK fonts.
	makeRectGlyph := func(gid int) []byte {
		xMin := int16(80 + (gid%5)*25)
		xMax := int16(860 - ((gid/2)%4)*30)
		yMin := int16(90 + ((gid/3)%4)*25)
		yMax := int16(820 - (gid%4)*30)
		w := xMax - xMin
		h := yMax - yMin

		var g bytes.Buffer
		_ = binary.Write(&g, binary.BigEndian, int16(1)) // numberOfContours
		_ = binary.Write(&g, binary.BigEndian, xMin)
		_ = binary.Write(&g, binary.BigEndian, yMin)
		_ = binary.Write(&g, binary.BigEndian, xMax)
		_ = binary.Write(&g, binary.BigEndian, yMax)
		_ = binary.Write(&g, binary.BigEndian, uint16(3)) // endPtsOfContours[0] = 3 (4 points)
		_ = binary.Write(&g, binary.BigEndian, uint16(0)) // instructionLength = 0
		// Flags: bit 0 = on-curve (0x01); 16-bit signed deltas for X and Y.
		g.Write([]byte{0x01, 0x01, 0x01, 0x01})
		for _, dx := range []int16{xMin, 0, w, 0} {
			_ = binary.Write(&g, binary.BigEndian, dx)
		}
		for _, dy := range []int16{yMin, h, 0, -h} {
			_ = binary.Write(&g, binary.BigEndian, dy)
		}
		for g.Len()%4 != 0 {
			g.WriteByte(0)
		}
		return g.Bytes()
	}

	// glyf + loca (indexToLocFormat = 1 -> 32-bit offsets)
	var glyfBuf, locaBuf bytes.Buffer
	for gid := 0; gid < numGlyphs; gid++ {
		_ = binary.Write(&locaBuf, binary.BigEndian, uint32(glyfBuf.Len()))
		glyfBuf.Write(makeRectGlyph(gid))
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
	binary.BigEndian.PutUint16(hhea[4:6], uint16(880)) // ascent
	descent := int16(-120)
	binary.BigEndian.PutUint16(hhea[6:8], uint16(descent))     // descent
	binary.BigEndian.PutUint16(hhea[10:12], 1000)              // advanceWidthMax
	binary.BigEndian.PutUint16(hhea[34:36], uint16(numGlyphs)) // numberOfHMetrics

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
	binary.BigEndian.PutUint16(maxp[6:8], 4)  // maxPoints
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
	dFBZ.Animated = false
	dFBZ.Format = "png"
	dFBZ.Width = 320
	dFBZ.Height = 180
	dFBZ.Title.Text = "封面工坊"
	if res, err := RenderFBZ(fmEmpty, RenderRequest{Design: dFBZ}); err != nil || len(res.Data) == 0 {
		t.Fatalf("RenderFBZ with zero fonts failed: err=%v", err)
	}
	dSubX := DefaultDesign()
	dSubX.Mode = "subx"
	dSubX.Animated = false
	dSubX.Format = "png"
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
	d.Animated = false
	d.Format = "png"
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

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("simulated read error")
}

func makeMinimalPNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, width)
	_ = binary.Write(&ihdr, binary.BigEndian, height)
	ihdr.Write([]byte{8, 2, 0, 0, 0}) // 8-bit RGB
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
	return buf.Bytes()
}

func TestBatchGenerateUsesRealLibraryNamesForDefaultAndSharedTemplate(t *testing.T) {
	t.Parallel()
	gw := newFakeGateway(true)
	svc, _ := openTestService(t, gw)
	ctx := context.Background()

	// Deterministically inject a synthesized CJK TrueType font without scanning host
	// system fonts so same-length Chinese titles ("合成剧集库" vs "模板旧标题")
	// never collapse to identical .notdef boxes on minimal Linux CI runners.
	fontDir := filepath.Join(t.TempDir(), "fonts")
	if err := os.MkdirAll(fontDir, 0o755); err != nil {
		t.Fatalf("mkdir fontDir: %v", err)
	}
	cjkTTF := buildMinimalCJKTestTTF([]rune{
		'影', '剧', '中', '文', '封', '面', '工', '坊',
		'合', '成', '电', '库', '集', '精', '选', '模', '板', '旧', '标', '题',
	})
	if err := os.WriteFile(filepath.Join(fontDir, "batch-test-cjk.ttf"), cjkTTF, 0o644); err != nil {
		t.Fatalf("write batch-test-cjk.ttf: %v", err)
	}
	svc.fonts = newFontManagerWithoutSystemFonts(fontDir)
	if !svc.fonts.HasCJKFont() {
		t.Fatalf("expected injected synthetic CJK font to be active without host fonts")
	}

	// 1. Batch generate without saved projects must use each library's real name, not "精选影库".
	job, err := svc.StartGenerateJob(ctx, GenerateRequest{
		LibraryIDs:    []string{"lib-synth-movies", "lib-synth-tv"},
		ApplyToServer: true,
	}, "batch")
	if err != nil {
		t.Fatalf("StartGenerateJob default: %v", err)
	}
	svc.jobsWG.Wait()
	gotJob, err := svc.GetJob(ctx, job.ID)
	if err != nil || gotJob.Status != "succeeded" {
		t.Fatalf("expected succeeded default batch job, got %+v err=%v", gotJob, err)
	}

	wantMovieDesign := DefaultDesign()
	wantMovieDesign.Title.Text = "合成电影库"
	wantMovie, err := svc.RenderPreview(ctx, RenderRequest{
		LibraryID:   "lib-synth-movies",
		LibraryName: "合成电影库",
		ItemCount:   128,
		Design:      wantMovieDesign,
	})
	if err != nil {
		t.Fatalf("RenderPreview movie: %v", err)
	}
	wrongDefaultDesign := DefaultDesign()
	wrongMovie, err := svc.RenderPreview(ctx, RenderRequest{
		LibraryID:   "lib-synth-movies",
		LibraryName: "合成电影库",
		ItemCount:   128,
		Design:      wrongDefaultDesign,
	})
	if err != nil {
		t.Fatalf("RenderPreview default title: %v", err)
	}
	if !bytes.Equal(gw.lastUploaded["lib-synth-movies"], wantMovie.Data) {
		t.Fatalf("expected default batch job to render real library name for lib-synth-movies")
	}
	if bytes.Equal(gw.lastUploaded["lib-synth-movies"], wrongMovie.Data) {
		t.Fatalf("default batch job must not keep hardcoded title '精选影库'")
	}

	// 2. Multi-library shared template must override template title with each library's real name.
	tplDesign := DefaultDesign()
	tplDesign.Mode = "subx"
	tplDesign.Animated = false
	tplDesign.Format = "png"
	tplDesign.Width = 480
	tplDesign.Height = 270
	tplDesign.Title.Text = "模板旧标题"
	tpl, err := svc.CreateTemplate(ctx, Template{
		Name:   "批量共享模板",
		Design: tplDesign,
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	tplJob, err := svc.StartGenerateJob(ctx, GenerateRequest{
		LibraryIDs:    []string{"lib-synth-movies", "lib-synth-tv"},
		TemplateID:    tpl.ID,
		ApplyToServer: true,
	}, "batch")
	if err != nil {
		t.Fatalf("StartGenerateJob template: %v", err)
	}
	svc.jobsWG.Wait()
	gotTplJob, err := svc.GetJob(ctx, tplJob.ID)
	if err != nil || gotTplJob.Status != "succeeded" {
		t.Fatalf("expected succeeded template batch job, got %+v err=%v", gotTplJob, err)
	}

	wantTVDesign := tplDesign
	wantTVDesign.Title.Text = "合成剧集库"
	wantTV, err := svc.RenderPreview(ctx, RenderRequest{
		LibraryID:   "lib-synth-tv",
		LibraryName: "合成剧集库",
		ItemCount:   64,
		Design:      wantTVDesign,
	})
	if err != nil {
		t.Fatalf("RenderPreview tv: %v", err)
	}
	staleTV, err := svc.RenderPreview(ctx, RenderRequest{
		LibraryID:   "lib-synth-tv",
		LibraryName: "合成剧集库",
		ItemCount:   64,
		Design:      tplDesign,
	})
	if err != nil {
		t.Fatalf("RenderPreview stale template tv: %v", err)
	}
	if !bytes.Equal(gw.lastUploaded["lib-synth-tv"], wantTV.Data) {
		t.Fatalf("expected shared template batch job to render real library name for lib-synth-tv")
	}
	if bytes.Equal(gw.lastUploaded["lib-synth-tv"], staleTV.Data) {
		t.Fatalf("shared template batch job must not keep template hardcoded title")
	}
}

func TestRestoreBackupTranscodesWebPToPNG(t *testing.T) {
	// Minimal valid 1x1 VP8 WebP image.
	webpBytes, err := base64.StdEncoding.DecodeString("UklGRiQAAABXRUJQVlA4IBgAAAAwAQCdASoBAAEAAwA0JaQAA3AA/vuUAAA=")
	if err != nil {
		t.Fatalf("decode webp fixture: %v", err)
	}
	if got := emby.DetectImageMIME(webpBytes); got != "image/webp" {
		t.Fatalf("fixture mime=%q, want image/webp", got)
	}

	gw := newFakeGateway(true)
	gw.covers["lib-synth-movies"] = webpBytes
	gw.coverMIMEs["lib-synth-movies"] = "image/webp"
	svc, _ := openTestService(t, gw)
	ctx := context.Background()

	// Persist backup via normal overwrite flow.
	d := DefaultDesign()
	d.Mode = "subx"
	d.Animated = false
	d.Format = "png"
	d.Width = 320
	d.Height = 180
	if _, err := svc.StartGenerateJob(ctx, GenerateRequest{
		LibraryID:     "lib-synth-movies",
		LibraryName:   "合成电影库",
		Design:        &d,
		ApplyToServer: true,
	}, "single"); err != nil {
		t.Fatalf("StartGenerateJob: %v", err)
	}
	svc.jobsWG.Wait()

	backups, err := svc.ListBackups(ctx)
	if err != nil || len(backups) != 1 || backups[0].MimeType != "image/webp" {
		t.Fatalf("expected 1 webp backup, got %+v err=%v", backups, err)
	}

	// Enforce NormalizeCoverMIME inside fake upload just like real emby.HTTPClient.
	gw.onUpload = func(_ context.Context, _ string, _ []byte, mimeType string) error {
		_, err := emby.NormalizeCoverMIME(mimeType)
		return err
	}

	restored, target, err := svc.RestoreBackup(ctx, backups[0].ID)
	if err != nil {
		t.Fatalf("RestoreBackup(webp): %v", err)
	}
	if target != "fbz" || restored.RestoredAt == "" {
		t.Fatalf("unexpected restore result: target=%q restored=%+v", target, restored)
	}
	if gw.coverMIMEs["lib-synth-movies"] != "image/png" {
		t.Fatalf("expected transcoded mime image/png, got %q", gw.coverMIMEs["lib-synth-movies"])
	}
	if _, err := png.Decode(bytes.NewReader(gw.lastUploaded["lib-synth-movies"])); err != nil {
		t.Fatalf("restored bytes are not valid PNG: %v", err)
	}
}

func TestEmbyMediaGatewayNormalizesUUIDForAdminCounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Library/VirtualFolders":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Name":"4K 电影","ItemId":"0123456789abcdef0123456789abcdef","CollectionType":"movies"}]`))
		case "/api/admin/libraries":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"libraries":[{"id":"01234567-89ab-cdef-0123-456789abcdef","name":"4K 电影","itemCount":321}]}`))
		case "/Users":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"TotalRecordCount":0,"Items":[]}`))
		}
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "synthetic-key", 5*time.Second)
	gw := NewEmbyMediaGateway(client, func(context.Context) string { return "fbz" })
	libs, err := gw.ListLibraries(context.Background())
	if err != nil {
		t.Fatalf("ListLibraries: %v", err)
	}
	if len(libs) != 1 || libs[0].ItemCount != 321 {
		t.Fatalf("expected normalized adminCounts match (321), got %+v", libs)
	}
}

func TestCancelJobPreservesCancelledStatusAndHonorsContext(t *testing.T) {
	gw := newFakeGateway(true)
	startedCh := make(chan struct{}, 1)
	gw.onUpload = func(ctx context.Context, _ string, _ []byte, _ string) error {
		select {
		case startedCh <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}

	svc, _ := openTestService(t, gw)
	ctx := context.Background()

	d := DefaultDesign()
	d.Mode = "subx"
	d.Animated = false
	d.Format = "png"
	d.Width = 320
	d.Height = 180
	job, err := svc.StartGenerateJob(ctx, GenerateRequest{
		LibraryID:     "lib-synth-movies",
		LibraryName:   "合成电影库",
		Design:        &d,
		ApplyToServer: true,
	}, "single")
	if err != nil {
		t.Fatalf("StartGenerateJob: %v", err)
	}

	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for job upload to start")
	}

	cancelled, err := svc.CancelJob(ctx, job.ID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("CancelJob: job=%+v err=%v", cancelled, err)
	}
	svc.jobsWG.Wait()

	finalJob, err := svc.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if finalJob.Status != "cancelled" || finalJob.FailedCount != 0 {
		t.Fatalf("expected cancelled with 0 failures, got %+v", finalJob)
	}

	// Verify SaveJob SQL + in-memory fallback never overwrite cancelled status or non-empty finished_at.
	origFinished := finalJob.FinishedAt
	finalJob.Status = "succeeded"
	finalJob.FinishedAt = "2099-01-01 00:00:00"
	if _, err := svc.store.SaveJob(ctx, *finalJob); err != nil {
		t.Fatalf("SaveJob SQL after cancel: %v", err)
	}
	reloaded, err := svc.GetJob(ctx, job.ID)
	if err != nil || reloaded.Status != "cancelled" || reloaded.FinishedAt != origFinished {
		t.Fatalf("SQL SaveJob overwrote cancelled job: %+v (want finished_at=%q)", reloaded, origFinished)
	}

	memStore := NewStore(nil, nil, "", nil)
	_, _ = memStore.SaveJob(ctx, Job{ID: "mem-1", Status: "cancelled", FinishedAt: "2026-01-01 00:00:00"})
	_, _ = memStore.SaveJob(ctx, Job{ID: "mem-1", Status: "running", FinishedAt: ""})
	memGot, err := memStore.GetJob(ctx, "mem-1")
	if err != nil || memGot.Status != "cancelled" || memGot.FinishedAt != "2026-01-01 00:00:00" {
		t.Fatalf("memory SaveJob overwrote cancelled job: %+v", memGot)
	}

	// Verify RenderFBZContext & RenderSubXContext honor cancelled contexts.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RenderFBZContext(canceledCtx, svc.fonts, RenderRequest{Design: DefaultDesign()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("RenderFBZContext expected context.Canceled, got %v", err)
	}
	if _, err := RenderSubXContext(canceledCtx, svc.fonts, RenderRequest{Design: DefaultDesign()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("RenderSubXContext expected context.Canceled, got %v", err)
	}
}

func TestDecodeImageRejectsOversizedDimensionsBeforeDecode(t *testing.T) {
	bomb := makeMinimalPNGHeader(50000, 50000)
	if _, _, err := DecodeImage(bomb); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge for 50000x50000 PNG header, got %v", err)
	}
	pixelBomb := makeMinimalPNGHeader(8192, 8192)
	if _, _, err := DecodeImage(pixelBomb); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge for 8192x8192 (>32M pixels) PNG header, got %v", err)
	}
}

func TestExecuteScheduleDoesNotResurrectOrOverwriteConcurrentChanges(t *testing.T) {
	svc, _ := openTestService(t, newFakeGateway(true))
	ctx := context.Background()

	// Seed lightweight static PNG projects so this concurrency/DB test focuses on
	// schedule state integrity rather than multi-frame 720p GIF encoding under -race.
	lightDesign := DefaultDesign()
	lightDesign.Animated = false
	lightDesign.Format = "png"
	lightDesign.Width = 320
	lightDesign.Height = 180
	for _, lib := range []struct{ id, name string }{{"lib-synth-movies", "合成电影库"}, {"lib-synth-tv", "合成剧集库"}} {
		if _, err := svc.SaveProject(ctx, Project{LibraryID: lib.id, LibraryName: lib.name, Design: lightDesign}); err != nil {
			t.Fatalf("SaveProject(%s): %v", lib.id, err)
		}
	}

	// 1. Deleted schedule must not be resurrected by stale snapshot in executeSchedule.
	scDel, err := svc.SaveSchedule(ctx, Schedule{
		Name:     "即将删除任务",
		CronExpr: "0 4 * * *",
		Enabled:  true,
	})
	if err != nil {
		t.Fatalf("SaveSchedule(del): %v", err)
	}
	if err := svc.DeleteSchedule(ctx, scDel.ID); err != nil {
		t.Fatalf("DeleteSchedule: %v", err)
	}
	svc.executeSchedule(scDel)
	svc.jobsWG.Wait()

	list, err := svc.ListSchedules(ctx)
	if err != nil {
		t.Fatalf("ListSchedules: %v", err)
	}
	for _, it := range list {
		if it.ID == scDel.ID {
			t.Fatalf("deleted schedule %q was resurrected by executeSchedule", scDel.ID)
		}
	}

	// 2. Concurrent update to name/cron/enabled must not be overwritten by stale snapshot.
	scEdit, err := svc.SaveSchedule(ctx, Schedule{
		Name:     "旧名称",
		CronExpr: "0 4 * * *",
		Enabled:  true,
	})
	if err != nil {
		t.Fatalf("SaveSchedule(edit): %v", err)
	}
	updated := scEdit
	updated.Name = "新名称"
	updated.CronExpr = "30 5 * * *"
	updated.Enabled = false
	if _, err := svc.SaveSchedule(ctx, updated); err != nil {
		t.Fatalf("SaveSchedule(update): %v", err)
	}

	svc.executeSchedule(scEdit)
	svc.jobsWG.Wait()

	list, err = svc.ListSchedules(ctx)
	if err != nil {
		t.Fatalf("ListSchedules after update: %v", err)
	}
	var found *Schedule
	for i := range list {
		if list[i].ID == scEdit.ID {
			found = &list[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("updated schedule missing")
	}
	if found.Name != "新名称" || found.CronExpr != "30 5 * * *" || found.Enabled {
		t.Fatalf("executeSchedule overwrote concurrent schedule config: %+v", found)
	}
	if found.LastRunAt == "" || !strings.HasPrefix(found.LastStatus, "triggered:") {
		t.Fatalf("expected run status updated, got %+v", found)
	}
}

func TestHeaderFilenameSanitizationAndUploadErrorCodes(t *testing.T) {
	if got := sanitizeHeaderFilename("bad\";filename=evil\r\n.json", "fallback"); strings.ContainsAny(got, "\";\r\n") || got != "badfilenameevil.json" {
		t.Fatalf("sanitizeHeaderFilename injection got %q", got)
	}
	if got := sanitizeHeaderFilename("../../../..", "fallback"); got != "fallback" {
		t.Fatalf("sanitizeHeaderFilename dots got %q, want fallback", got)
	}
	if got := sanitizeHeaderFilename(strings.Repeat("a", 80), "fallback"); len(got) != 64 {
		t.Fatalf("sanitizeHeaderFilename length=%d, want 64", len(got))
	}

	svc, _ := openTestService(t, newFakeGateway(true))
	r := svc.Routes()

	// handleImportTemplate: >512 KiB -> 413, read error -> 400.
	oversizedTpl := httptest.NewRecorder()
	r.ServeHTTP(oversizedTpl, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/templates/import", bytes.NewReader(bytes.Repeat([]byte("a"), (512<<10)+16))))
	if oversizedTpl.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized template import status=%d, want 413", oversizedTpl.Code)
	}
	errReadTpl := httptest.NewRecorder()
	r.ServeHTTP(errReadTpl, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/templates/import", failingReader{}))
	if errReadTpl.Code != http.StatusBadRequest {
		t.Fatalf("read-error template import status=%d, want 400", errReadTpl.Code)
	}

	// handleUploadAsset & handleUploadFont: non-multipart -> 400, oversized -> 413.
	for _, endpoint := range []string{"/api/plugins/cover_studio/assets", "/api/plugins/cover_studio/fonts"} {
		badReq := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader("not-multipart"))
		badReq.Header.Set("Content-Type", "text/plain")
		badRec := httptest.NewRecorder()
		r.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("%s non-multipart status=%d, want 400", endpoint, badRec.Code)
		}
	}

	// Oversized multipart body on /assets -> 413.
	var bigBuf bytes.Buffer
	mw := multipart.NewWriter(&bigBuf)
	fw, _ := mw.CreateFormFile("file", "huge.png")
	_, _ = fw.Write(bytes.Repeat([]byte("x"), MaxAssetUploadBytes+(600<<10)))
	_ = mw.Close()
	bigReq := httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/assets", &bigBuf)
	bigReq.Header.Set("Content-Type", mw.FormDataContentType())
	bigRec := httptest.NewRecorder()
	r.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized asset upload status=%d, want 413", bigRec.Code)
	}
	_ = io.EOF
}

func TestFBZImaxRespectsCustomFontSelection(t *testing.T) {
	fm := NewFontManager("")
	poster := makeSyntheticPNG(200, 300, color.RGBA{50, 90, 180, 255})

	base := DefaultDesign()
	base.Mode = "fbz"
	base.Animated = false
	base.Format = "png"
	base.FBZStyle = "fbz_imax"
	base.Width = 480
	base.Height = 270
	base.Title.Text = "IMAX FONT CHECK"
	base.Title.Font = "auto"

	resAuto, err := RenderFBZ(fm, RenderRequest{Design: base, PosterBytes: [][]byte{poster}})
	if err != nil {
		t.Fatalf("RenderFBZ(auto): %v", err)
	}
	heavyDesign := base
	heavyDesign.Title.Font = "heavy"
	resHeavy, err := RenderFBZ(fm, RenderRequest{Design: heavyDesign, PosterBytes: [][]byte{poster}})
	if err != nil {
		t.Fatalf("RenderFBZ(heavy): %v", err)
	}
	if !bytes.Equal(resAuto.Data, resHeavy.Data) {
		t.Fatalf("expected fbz_imax 'auto' font to match default 'heavy' preset")
	}

	// Pick a distinct system font (e.g. serif or any font different from heavy's primary) and register as custom font.
	heavyPrimary, _, _, _ := fm.resolveFontChain("heavy")
	var altFont *loadedFont
	fm.mu.RLock()
	for _, lf := range fm.systemFonts {
		if lf.Parsed != nil && lf.Parsed != heavyPrimary {
			altFont = lf
			break
		}
	}
	fm.mu.RUnlock()
	if altFont == nil {
		t.Skip("host only has one system font; skipping distinct-font pixel diff check")
	}
	fm.RegisterUserFont(FontRecord{ID: "custom-alt-font", Name: "AltFont", Format: altFont.Record.Format}, altFont.Parsed)

	customDesign := base
	customDesign.Title.Font = "custom-alt-font"
	resCustom, err := RenderFBZ(fm, RenderRequest{Design: customDesign, PosterBytes: [][]byte{poster}})
	if err != nil {
		t.Fatalf("RenderFBZ(custom): %v", err)
	}
	if bytes.Equal(resHeavy.Data, resCustom.Data) {
		t.Fatalf("expected fbz_imax to respect non-auto font selection instead of hardcoding 'heavy'")
	}
}

func TestUserFontDedupAndCleanupAfterDiscoverAndDelete(t *testing.T) {
	fontDir := filepath.Join(t.TempDir(), "fonts")
	if err := os.MkdirAll(fontDir, 0o755); err != nil {
		t.Fatalf("mkdir fontDir: %v", err)
	}
	ttfBytes := buildMinimalCJKTestTTF([]rune{'影', '剧', '中', '文', '封', '面', '工', '坊'})
	const fileName = "file-uuid-1234.ttf"
	if err := os.WriteFile(filepath.Join(fontDir, fileName), ttfBytes, 0o644); err != nil {
		t.Fatalf("write font: %v", err)
	}

	// 1. Discover pre-scans userDir under "user:<file_stem>".
	fm := newFontManagerWithoutSystemFonts(fontDir)
	if !fm.HasCJKFont() {
		t.Fatalf("expected pre-scanned CJK font to be available")
	}
	fm.mu.RLock()
	preCount := len(fm.userFonts)
	_, hasPreScan := fm.userFonts["user:file-uuid-1234"]
	fm.mu.RUnlock()
	if preCount != 1 || !hasPreScan {
		t.Fatalf("expected 1 pre-scanned user: entry, got count=%d hasPreScan=%v", preCount, hasPreScan)
	}

	// 2. EnsureSchema hydrates DB record via RegisterUserFont -> must replace "user:*" entry, not duplicate it.
	_, hasCJK, parsed, err := ValidateFontBytes(ttfBytes)
	if err != nil || !hasCJK || parsed == nil {
		t.Fatalf("ValidateFontBytes: hasCJK=%v err=%v", hasCJK, err)
	}
	fm.RegisterUserFont(FontRecord{
		ID:       "db-record-uuid-9999",
		Name:     "CustomCJK.ttf",
		Format:   "ttf",
		HasCJK:   hasCJK,
		Filename: fileName,
	}, parsed)

	fm.mu.RLock()
	afterRegCount := len(fm.userFonts)
	_, stillHasPreScan := fm.userFonts["user:file-uuid-1234"]
	_, hasDBEntry := fm.userFonts["db-record-uuid-9999"]
	fm.mu.RUnlock()
	if afterRegCount != 1 || stillHasPreScan || !hasDBEntry {
		t.Fatalf("expected deduped userFonts with only DB ID, got count=%d preScan=%v dbEntry=%v", afterRegCount, stillHasPreScan, hasDBEntry)
	}

	// 3. Re-running Discover must not re-add the duplicate "user:*" entry.
	fm.Discover()
	fm.mu.RLock()
	afterRediscoverCount := len(fm.userFonts)
	fm.mu.RUnlock()
	if afterRediscoverCount != 1 {
		t.Fatalf("expected Discover not to duplicate registered user font, got count=%d", afterRediscoverCount)
	}

	// 4. Removing by ID + filename clears both cache and fallback chain completely.
	fm.RemoveUserFontByFilename("db-record-uuid-9999", fileName)
	fm.mu.RLock()
	afterDelCount := len(fm.userFonts)
	cjkSansNil := fm.cjkSans == nil
	cjkSerifNil := fm.cjkSerif == nil
	fm.mu.RUnlock()
	if afterDelCount != 0 || fm.HasCJKFont() || !cjkSansNil || !cjkSerifNil {
		t.Fatalf("expected deleted user font fully purged: count=%d hasCJK=%v cjkSansNil=%v cjkSerifNil=%v",
			afterDelCount, fm.HasCJKFont(), cjkSansNil, cjkSerifNil)
	}

	// 5. Even if Delete happens directly against a pre-scanned "user:*" entry, RemoveUserFontByFilename purges it.
	fm2 := newFontManagerWithoutSystemFonts(fontDir)
	if !fm2.HasCJKFont() {
		t.Fatalf("expected fm2 pre-scanned CJK font")
	}
	fm2.RemoveUserFontByFilename("db-record-uuid-9999", fileName)
	if fm2.HasCJKFont() {
		t.Fatalf("expected RemoveUserFontByFilename to purge pre-scanned user: entry")
	}
}

// buildUnalignedTestTTC wraps a valid minimal CJK TTF into a TTC collection whose
// table offsets are deliberately unaligned (offset % 4 == 1), reproducing the
// exact structure of Alpine's font-wqy-zenhei / wqy-zenhei.ttc that causes
// golang.org/x/image/font/sfnt to return "sfnt: invalid table offset".
func buildUnalignedTestTTC(ttf []byte) []byte {
	numTables := int(binary.BigEndian.Uint16(ttf[4:6]))
	ttcHeaderSize := 16 // ttcf(4) + ver(4) + numFonts(4) + offset[0](4)
	subfontOff := ttcHeaderSize
	tableDirSize := 12 + numTables*16
	// Shift table payload by +1 byte so every table offset is mod 4 == 1.
	payloadStart := subfontOff + tableDirSize + 1

	var out bytes.Buffer
	out.WriteString("ttcf")
	_ = binary.Write(&out, binary.BigEndian, uint32(0x00010000))
	_ = binary.Write(&out, binary.BigEndian, uint32(1))
	_ = binary.Write(&out, binary.BigEndian, uint32(subfontOff))

	// Copy SFNT header (12 bytes).
	out.Write(ttf[0:12])

	// Recompute table directory pointing into unaligned payload area.
	var payload bytes.Buffer
	for i := 0; i < numTables; i++ {
		recOff := 12 + i*16
		origOff := int(binary.BigEndian.Uint32(ttf[recOff+8 : recOff+12]))
		origLen := int(binary.BigEndian.Uint32(ttf[recOff+12 : recOff+16]))
		newOff := payloadStart + payload.Len()
		out.Write(ttf[recOff : recOff+8]) // tag + checksum
		_ = binary.Write(&out, binary.BigEndian, uint32(newOff))
		_ = binary.Write(&out, binary.BigEndian, uint32(origLen))
		payload.Write(ttf[origOff : origOff+origLen])
		// Intentionally pack tightly without 4-byte padding.
	}
	out.WriteByte(0) // 1-byte skew so payloadStart % 4 == 1
	out.Write(payload.Bytes())
	return out.Bytes()
}

func TestUnalignedTTCRepackFallbackParsesCJKLikeAlpineWQYZenHei(t *testing.T) {
	ttf := buildMinimalCJKTestTTF([]rune{'影', '剧', '中', '文', '封', '面', '工', '坊'})
	ttc := buildUnalignedTestTTC(ttf)

	format, hasCJK, parsed, err := ValidateFontBytes(ttc)
	if err != nil {
		t.Fatalf("ValidateFontBytes(unaligned TTC) failed: %v", err)
	}
	if format != "ttc" || !hasCJK || parsed == nil {
		t.Fatalf("expected ttc with CJK glyphs, got format=%q hasCJK=%v parsed=%v", format, hasCJK, parsed != nil)
	}
}

func TestPreviewURLDeliveryLibraryCoverBackupImageScheduleRunAndPosterCache(t *testing.T) {
	var posterFetches int
	gw := newFakeGateway(true)
	gw.libraries = []MediaLibrary{
		{ID: "lib-cinema", Name: "4K 影院", ItemCount: 64},
	}
	gw.covers["lib-cinema"] = makeSyntheticPNG(480, 270, color.RGBA{30, 80, 160, 255})
	gw.coverMIMEs["lib-cinema"] = "image/png"
	countingGW := &countingPosterGateway{fakeMediaGateway: gw, fetches: &posterFetches}
	svc, _ := openTestService(t, countingGW)
	r := svc.Routes()

	// 1. POST /preview?delivery=url returns JSON with same-origin preview_url and caches posters.
	reqBody := `{"library_id":"lib-cinema","library_name":"4K 影院","preview_mode":"fast","design":{"mode":"fbz","fbz_style":"fbz_imax","title":{"text":"4K 影院"}}}`
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/preview?delivery=url", strings.NewReader(reqBody)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("POST /preview?delivery=url: code=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var env struct {
		Status string `json:"status"`
		Data   struct {
			PreviewURL   string `json:"preview_url"`
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			PosterSource string `json:"poster_source"`
			PosterCount  int    `json:"poster_count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode preview url envelope: %v", err)
	}
	if !strings.HasPrefix(env.Data.PreviewURL, "/api/plugins/cover_studio/preview/") {
		t.Fatalf("unexpected preview_url=%q", env.Data.PreviewURL)
	}
	if env.Data.Width != 1280 || env.Data.Height != 720 {
		t.Fatalf("fast preview expected 1280x720, got %dx%d", env.Data.Width, env.Data.Height)
	}
	if env.Data.PosterSource != "media" || env.Data.PosterCount != 4 {
		t.Fatalf("expected media poster_source with 4 posters, got %q (%d)", env.Data.PosterSource, env.Data.PosterCount)
	}
	if posterFetches != 4 {
		t.Fatalf("expected 4 initial poster fetches, got %d", posterFetches)
	}

	// 2. GET /preview/{token} returns valid PNG image; ?download=1 adds Content-Disposition.
	imgRec := httptest.NewRecorder()
	r.ServeHTTP(imgRec, httptest.NewRequest(http.MethodGet, env.Data.PreviewURL, nil))
	if imgRec.Code != http.StatusOK || imgRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET preview artifact: code=%d ct=%q", imgRec.Code, imgRec.Header().Get("Content-Type"))
	}
	if _, _, err := DecodeImage(imgRec.Body.Bytes()); err != nil {
		t.Fatalf("decode preview artifact PNG: %v", err)
	}
	dlRec := httptest.NewRecorder()
	r.ServeHTTP(dlRec, httptest.NewRequest(http.MethodGet, env.Data.PreviewURL+"?download=1", nil))
	if dlRec.Code != http.StatusOK || !strings.Contains(dlRec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("GET preview download: code=%d cd=%q", dlRec.Code, dlRec.Header().Get("Content-Disposition"))
	}

	// 3. Second preview reuses cached posters (no additional gateway fetches); refresh_posters=true refreshes.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/preview?delivery=url", strings.NewReader(reqBody)))
	if rec2.Code != http.StatusOK || posterFetches != 4 {
		t.Fatalf("expected cached posters (fetches=4), got code=%d fetches=%d", rec2.Code, posterFetches)
	}
	refreshBody := `{"library_id":"lib-cinema","library_name":"4K 影院","preview_mode":"fast","refresh_posters":true,"design":{"mode":"fbz","fbz_style":"fbz_imax"}}`
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/preview?delivery=url", strings.NewReader(refreshBody)))
	if rec3.Code != http.StatusOK || posterFetches != 8 {
		t.Fatalf("expected refresh_posters to refetch (fetches=8), got code=%d fetches=%d", rec3.Code, posterFetches)
	}

	// 4. GET /libraries/{id}/cover serves current live cover.
	covRec := httptest.NewRecorder()
	r.ServeHTTP(covRec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/libraries/lib-cinema/cover", nil))
	if covRec.Code != http.StatusOK || covRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET library cover: code=%d ct=%q", covRec.Code, covRec.Header().Get("Content-Type"))
	}

	// 5. POST /schedules/{id}/run triggers immediate job and creates backup with GET /backups/{id}/image.
	// Save a lightweight static PNG design for lib-cinema so this test focuses on scheduler execution,
	// backup creation, and backup image serving rather than 16-frame 720p GIF encoding under -race.
	schedDesign := DefaultDesign()
	schedDesign.Animated = false
	schedDesign.Format = "png"
	schedDesign.Width = 480
	schedDesign.Height = 270
	if _, err := svc.SaveProject(context.Background(), Project{
		LibraryID:   "lib-cinema",
		LibraryName: "4K 影院",
		Design:      schedDesign,
	}); err != nil {
		t.Fatalf("SaveProject for schedule run: %v", err)
	}
	sc, err := svc.SaveSchedule(context.Background(), Schedule{
		Name:          "Immediate Test",
		CronExpr:      "0 4 * * *",
		LibraryIDs:    []string{"lib-cinema"},
		ApplyToServer: true,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveSchedule: %v", err)
	}
	runRec := httptest.NewRecorder()
	r.ServeHTTP(runRec, httptest.NewRequest(http.MethodPost, "/api/plugins/cover_studio/schedules/"+sc.ID+"/run", nil))
	if runRec.Code != http.StatusOK {
		t.Fatalf("POST /schedules/{id}/run: code=%d body=%s", runRec.Code, runRec.Body.String())
	}
	var runEnv struct {
		Data Job `json:"data"`
	}
	if err := json.Unmarshal(runRec.Body.Bytes(), &runEnv); err != nil || runEnv.Data.ID == "" {
		t.Fatalf("decode run schedule response: err=%v body=%s", err, runRec.Body.String())
	}
	deadline := time.Now().Add(30 * time.Second)
	completed := false
	for time.Now().Before(deadline) {
		j, jErr := svc.GetJob(context.Background(), runEnv.Data.ID)
		if jErr == nil && j != nil && (j.Status == "succeeded" || j.Status == "failed") {
			if j.Status != "succeeded" {
				t.Fatalf("schedule run job failed: %+v", j)
			}
			completed = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !completed {
		svc.StopScheduler()
		t.Fatalf("timed out waiting for schedule run job %s to complete", runEnv.Data.ID)
	}
	svc.StopScheduler()

	backups, err := svc.ListBackups(context.Background())
	if err != nil || len(backups) == 0 {
		t.Fatalf("expected backup created by schedule run, got %d (err=%v)", len(backups), err)
	}
	bkRec := httptest.NewRecorder()
	r.ServeHTTP(bkRec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/backups/"+backups[0].ID+"/image", nil))
	if bkRec.Code != http.StatusOK || !strings.HasPrefix(bkRec.Header().Get("Content-Type"), "image/") {
		t.Fatalf("GET backup image: code=%d ct=%q", bkRec.Code, bkRec.Header().Get("Content-Type"))
	}
}

type countingPosterGateway struct {
	*fakeMediaGateway
	mu      sync.Mutex
	fetches *int
}

func (c *countingPosterGateway) FetchItemImage(ctx context.Context, itemID, imagePath string, maxWidth int) ([]byte, string, error) {
	c.mu.Lock()
	*c.fetches++
	c.mu.Unlock()
	return c.fakeMediaGateway.FetchItemImage(ctx, itemID, imagePath, maxWidth)
}

func TestRepackSFNTRejectsAmplificationAndDeduplicatesTTCOffsets(t *testing.T) {
	// 1. Overlapping table offsets causing totalPayload > len(data) + numTables*4 must be rejected.
	const numTables = 8
	const payloadLen = 4096
	dirEnd := 12 + numTables*16
	malformedTTF := make([]byte, dirEnd+payloadLen)
	binary.BigEndian.PutUint32(malformedTTF[0:4], 0x00010000)
	binary.BigEndian.PutUint16(malformedTTF[4:6], numTables)
	for i := 0; i < numTables; i++ {
		recOff := 12 + i*16
		copy(malformedTTF[recOff:recOff+4], []byte{'t', '0', '0', byte('0' + i)})
		binary.BigEndian.PutUint32(malformedTTF[recOff+8:recOff+12], uint32(dirEnd))
		binary.BigEndian.PutUint32(malformedTTF[recOff+12:recOff+16], uint32(payloadLen))
	}
	if repacked, ok := repackSFNTAtOffset(malformedTTF, 0); ok || repacked != nil {
		t.Fatalf("expected overlapping-table TTF to be rejected, got ok=%v len=%d", ok, len(repacked))
	}
	if _, _, _, err := ValidateFontBytes(malformedTTF); err == nil {
		t.Fatalf("expected ValidateFontBytes to reject overlapping-table TTF")
	}

	// Wrap the same overlapping-table subfont inside a TTC header.
	malformedTTC := make([]byte, 16+len(malformedTTF))
	copy(malformedTTC[0:4], "ttcf")
	binary.BigEndian.PutUint32(malformedTTC[4:8], 0x00010000)
	binary.BigEndian.PutUint32(malformedTTC[8:12], 1)
	binary.BigEndian.PutUint32(malformedTTC[12:16], 16)
	copy(malformedTTC[16:], malformedTTF)
	for i := 0; i < numTables; i++ {
		recOff := 16 + 12 + i*16
		binary.BigEndian.PutUint32(malformedTTC[recOff+8:recOff+12], uint32(16+dirEnd))
	}
	if repacked, ok := repackSFNTAtOffset(malformedTTC, 16); ok || repacked != nil {
		t.Fatalf("expected overlapping-table TTC subfont to be rejected, got ok=%v len=%d", ok, len(repacked))
	}
	if _, _, _, err := ValidateFontBytes(malformedTTC); err == nil {
		t.Fatalf("expected ValidateFontBytes to reject overlapping-table TTC")
	}

	// 2. Duplicate table tags and out-of-bounds table records must be rejected.
	dupTagTTF := make([]byte, 12+2*16+16)
	binary.BigEndian.PutUint32(dupTagTTF[0:4], 0x00010000)
	binary.BigEndian.PutUint16(dupTagTTF[4:6], 2)
	copy(dupTagTTF[12:16], "head")
	binary.BigEndian.PutUint32(dupTagTTF[20:24], 44)
	binary.BigEndian.PutUint32(dupTagTTF[24:28], 8)
	copy(dupTagTTF[28:32], "head")
	binary.BigEndian.PutUint32(dupTagTTF[36:40], 52)
	binary.BigEndian.PutUint32(dupTagTTF[40:44], 8)
	if _, ok := repackSFNTAtOffset(dupTagTTF, 0); ok {
		t.Fatalf("expected duplicate table tag SFNT to be rejected")
	}

	oobTTF := make([]byte, 12+2*16+16)
	binary.BigEndian.PutUint32(oobTTF[0:4], 0x00010000)
	binary.BigEndian.PutUint16(oobTTF[4:6], 2)
	copy(oobTTF[12:16], "head")
	binary.BigEndian.PutUint32(oobTTF[20:24], 44)
	binary.BigEndian.PutUint32(oobTTF[24:28], 8)
	copy(oobTTF[28:32], "maxp")
	binary.BigEndian.PutUint32(oobTTF[36:40], 9999)
	binary.BigEndian.PutUint32(oobTTF[40:44], 8)
	if _, ok := repackSFNTAtOffset(oobTTF, 0); ok {
		t.Fatalf("expected out-of-bounds table SFNT to be rejected")
	}

	// 3. Duplicate subfont offsets in TTC must be deduplicated and capped at 32.
	dupOnlyTTC := make([]byte, 12+64*4+64)
	copy(dupOnlyTTC[0:4], "ttcf")
	binary.BigEndian.PutUint32(dupOnlyTTC[4:8], 0x00010000)
	binary.BigEndian.PutUint32(dupOnlyTTC[8:12], 64)
	for i := 0; i < 64; i++ {
		binary.BigEndian.PutUint32(dupOnlyTTC[12+i*4:16+i*4], 12+64*4)
	}
	gotDup := readTTCSubfontOffsets(dupOnlyTTC)
	if len(gotDup) != 1 || gotDup[0] != 12+64*4 {
		t.Fatalf("expected 1 deduplicated offset, got %v", gotDup)
	}

	manyUniqueTTC := make([]byte, 12+80*4+80*16)
	copy(manyUniqueTTC[0:4], "ttcf")
	binary.BigEndian.PutUint32(manyUniqueTTC[4:8], 0x00010000)
	binary.BigEndian.PutUint32(manyUniqueTTC[8:12], 80)
	baseOff := 12 + 80*4
	for i := 0; i < 80; i++ {
		off := baseOff + (i%50)*16
		binary.BigEndian.PutUint32(manyUniqueTTC[12+i*4:16+i*4], uint32(off))
	}
	gotCapped := readTTCSubfontOffsets(manyUniqueTTC)
	if len(gotCapped) != maxTTCRepackOffsets {
		t.Fatalf("expected capped %d unique offsets, got %d", maxTTCRepackOffsets, len(gotCapped))
	}
	seen := make(map[int]bool, len(gotCapped))
	for _, off := range gotCapped {
		if seen[off] {
			t.Fatalf("duplicate offset %d in %v", off, gotCapped)
		}
		seen[off] = true
	}
}

func TestRefreshPostersPrioritizesMediaServerOverLibraryAssets(t *testing.T) {
	var posterFetches int
	gw := newFakeGateway(true)
	gw.libraries = []MediaLibrary{
		{ID: "lib-cinema", Name: "4K 影院", ItemCount: 48},
	}
	countingGW := &countingPosterGateway{fakeMediaGateway: gw, fetches: &posterFetches}
	svc, _ := openTestService(t, countingGW)
	ctx := context.Background()

	// Seed a library-scoped poster asset.
	assetPNG := makeSyntheticPNG(200, 300, color.RGBA{180, 60, 90, 255})
	if _, err := svc.UploadAsset(ctx, "saved-poster.png", "poster", "lib-cinema", assetPNG); err != nil {
		t.Fatalf("UploadAsset: %v", err)
	}

	d := DefaultDesign()
	d.Mode = "fbz"
	d.FBZStyle = "fbz_imax"
	d.Width = 480
	d.Height = 270
	d.Animated = false
	d.Format = "png"

	// Without refresh_posters, existing library poster assets take precedence.
	resAssets, err := svc.RenderPreview(ctx, RenderRequest{
		LibraryID:      "lib-cinema",
		LibraryName:    "4K 影院",
		Design:         d,
		RefreshPosters: false,
	})
	if err != nil {
		t.Fatalf("RenderPreview(default): %v", err)
	}
	if resAssets.PosterSource != "assets" || posterFetches != 0 {
		t.Fatalf("expected saved assets without gateway fetch, got source=%q fetches=%d", resAssets.PosterSource, posterFetches)
	}

	// With refresh_posters=true, live media server posters are refreshed and returned.
	resRefresh, err := svc.RenderPreview(ctx, RenderRequest{
		LibraryID:      "lib-cinema",
		LibraryName:    "4K 影院",
		Design:         d,
		RefreshPosters: true,
	})
	if err != nil {
		t.Fatalf("RenderPreview(refresh_posters=true): %v", err)
	}
	if resRefresh.PosterSource != "media" || posterFetches != 4 {
		t.Fatalf("expected live media refresh (source=media, fetches=4), got source=%q fetches=%d", resRefresh.PosterSource, posterFetches)
	}
}

func TestFBZStaticAndCustomBackgroundCacheNoPanic(t *testing.T) {
	fm := NewFontManager("")
	posters := [][]byte{
		makeSyntheticPNG(200, 300, color.RGBA{40, 100, 200, 255}),
		makeSyntheticPNG(200, 300, color.RGBA{200, 80, 60, 255}),
		makeSyntheticPNG(200, 300, color.RGBA{60, 180, 110, 255}),
		makeSyntheticPNG(200, 300, color.RGBA{180, 140, 40, 255}),
	}
	customBg := makeSyntheticPNG(480, 270, color.RGBA{20, 30, 50, 255})

	for _, styleID := range []string{"fbz_imax", "fbz_detail", "fbz_404", "fbz_trailer"} {
		for _, withBg := range []bool{false, true} {
			d := DefaultDesign()
			d.Mode = "fbz"
			d.FBZStyle = styleID
			d.Width = 480
			d.Height = 270
			d.Animated = false
			d.Format = "png"
			d.Title.Text = "静态测试"

			req := RenderRequest{
				Design:      d,
				PosterBytes: posters,
			}
			if withBg {
				req.BgBytes = customBg
			}
			res, err := RenderFBZ(fm, req)
			if err != nil {
				t.Fatalf("RenderFBZ(%s, withBg=%v): %v", styleID, withBg, err)
			}
			if _, err := png.Decode(bytes.NewReader(res.Data)); err != nil {
				t.Fatalf("invalid PNG for %s (withBg=%v): %v", styleID, withBg, err)
			}
		}
	}

	// Verify frame cache skips unused backdrops in static/custom-bg mode.
	decoded := decodeOrFallbackPosters(fm, posters, 4, "测试")
	imaxSpec, _ := NormalizeFBZStyle("fbz_imax")
	imaxCacheBg := newFBZFrameCache(imaxSpec, DefaultDesign(), 480, 270, decoded, 1, true)
	if imaxCacheBg.fullHero != nil {
		t.Fatalf("expected fbz_imax with custom bg to skip fullHero allocation")
	}
	if imaxCacheBg.cardCrops[1] == nil || imaxCacheBg.cardCrops[0] != nil {
		t.Fatalf("expected fbz_imax static cache to only populate cardCrops[1%%n]")
	}

	detailSpec, _ := NormalizeFBZStyle("fbz_detail")
	detailCacheStatic := newFBZFrameCache(detailSpec, DefaultDesign(), 480, 270, decoded, 1, false)
	if detailCacheStatic.blurBackdrop[0] == nil || detailCacheStatic.blurBackdrop[1] != nil {
		t.Fatalf("expected fbz_detail static cache to only blur index 0")
	}
	if detailCacheStatic.cardCrops[0] == nil || detailCacheStatic.cardCrops[1] != nil {
		t.Fatalf("expected fbz_detail static cache to only crop main card index 0")
	}
	for i, th := range detailCacheStatic.thumbCrops {
		if th == nil {
			t.Fatalf("expected fbz_detail thumbCrops[%d] to be populated", i)
		}
	}
	detailCacheBg := newFBZFrameCache(detailSpec, DefaultDesign(), 480, 270, decoded, 1, true)
	if detailCacheBg.blurBackdrop != nil {
		t.Fatalf("expected fbz_detail with custom bg to skip blurBackdrop allocation")
	}
}

func gifFrameAvgDiff(a, b *image.Paletted) float64 {
	ba := a.Bounds()
	bb := b.Bounds()
	w := min(ba.Dx(), bb.Dx())
	h := min(ba.Dy(), bb.Dy())
	if w <= 0 || h <= 0 {
		return 0
	}
	var sum float64
	var count int
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 2 {
			r1, g1, b1, _ := a.At(ba.Min.X+x, ba.Min.Y+y).RGBA()
			r2, g2, b2, _ := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			dr := int(r1>>8) - int(r2>>8)
			dg := int(g1>>8) - int(g2>>8)
			db := int(b1>>8) - int(b2>>8)
			if dr < 0 {
				dr = -dr
			}
			if dg < 0 {
				dg = -dg
			}
			if db < 0 {
				db = -db
			}
			sum += float64(dr+dg+db) / 3.0
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

func TestAllFBZStylesProduceMovingGIF(t *testing.T) {
	t.Parallel()
	// 1. DefaultDesign() defaults to animated FBZ GIF.
	def := DefaultDesign()
	if def.Mode != "fbz" || !def.Animated || def.Format != "gif" || def.Resolution != "720p" || def.Frames != 16 || def.FPS != 10 {
		t.Fatalf("DefaultDesign() unexpected animation defaults: %+v", def)
	}

	// 2. NormalizeDesign() preserves explicitly saved static PNG / JPEG projects.
	for _, fmtName := range []string{"png", "jpeg"} {
		staticDesign := DefaultDesign()
		staticDesign.Animated = false
		staticDesign.Format = fmtName
		norm := NormalizeDesign(staticDesign)
		if norm.Animated || norm.Format != fmtName {
			t.Fatalf("NormalizeDesign must preserve static %s project, got animated=%v format=%q", fmtName, norm.Animated, norm.Format)
		}
	}

	fm := NewFontManager("")
	posters := [][]byte{
		makeSyntheticPNG(240, 360, color.RGBA{45, 95, 220, 255}),
		makeSyntheticPNG(240, 360, color.RGBA{220, 75, 55, 255}),
		makeSyntheticPNG(240, 360, color.RGBA{35, 185, 125, 255}),
		makeSyntheticPNG(240, 360, color.RGBA{215, 155, 35, 255}),
	}

	verifyMovingGIF := func(label string, res *RenderResult) {
		t.Helper()
		if res.MimeType != "image/gif" || res.Format != "gif" {
			t.Fatalf("%s: expected image/gif, got mime=%q format=%q", label, res.MimeType, res.Format)
		}
		if len(res.Data) == 0 || len(res.Data) > MaxCoverBytes {
			t.Fatalf("%s: invalid GIF size %d bytes (limit %d)", label, len(res.Data), MaxCoverBytes)
		}
		g, err := gif.DecodeAll(bytes.NewReader(res.Data))
		if err != nil {
			t.Fatalf("%s: gif.DecodeAll failed: %v", label, err)
		}
		if len(g.Image) < 8 {
			t.Fatalf("%s: expected >= 8 GIF frames, got %d", label, len(g.Image))
		}
		if g.LoopCount != 0 {
			t.Fatalf("%s: expected infinite LoopCount=0, got %d", label, g.LoopCount)
		}
		if strings.HasPrefix(label, "fbz/") {
			minD, maxD := g.Delay[0], g.Delay[0]
			for _, dv := range g.Delay[1:] {
				if dv < minD {
					minD = dv
				}
				if dv > maxD {
					maxD = dv
				}
			}
			if maxD <= minD || maxD < 40 {
				t.Fatalf("%s: expected variable delay (hold frame >> transition frame), got min=%d max=%d delays=%v", label, minD, maxD, g.Delay)
			}
		}
		pairs := len(g.Image) - 1
		movingPairs := 0
		for i := 0; i < pairs; i++ {
			if diff := gifFrameAvgDiff(g.Image[i], g.Image[i+1]); diff > 0.25 {
				movingPairs++
			}
		}
		minRequired := (pairs*3 + 3) / 4 // >= 75% of consecutive frame pairs
		if movingPairs < minRequired {
			t.Fatalf("%s: expected >= %d/%d moving consecutive frame pairs, got %d", label, minRequired, pairs, movingPairs)
		}
	}

	// 3. Verify all 8 FBZ styles render genuinely moving multi-frame GIFs.
	for _, spec := range FBZStyles() {
		d := DefaultDesign()
		d.Mode = "fbz"
		d.FBZStyle = spec.ID
		d.Frames = 4
		d.Title.Text = "动态测试 " + spec.Name
		res, err := RenderFBZContext(context.Background(), fm, RenderRequest{
			Design:      d,
			PosterBytes: posters,
			PreviewMode: "fast",
			ItemCount:   128,
		})
		if err != nil {
			t.Fatalf("RenderFBZContext(%s): %v", spec.ID, err)
		}
		verifyMovingGIF("fbz/"+spec.ID, res)
	}

	// 4. Verify animated SubX mode also renders genuinely moving multi-frame GIFs.
	for _, layout := range []string{"poster-wall", "spotlight"} {
		d := DefaultDesign()
		d.Mode = "subx"
		d.Layout = layout
		d.Animated = true
		d.Format = "gif"
		d.Frames = 8
		d.FPS = 10
		d.Title.Text = "SubX 动图 " + layout
		res, err := RenderSubXContext(context.Background(), fm, RenderRequest{
			Design:      d,
			PosterBytes: posters,
			PreviewMode: "fast",
			ItemCount:   64,
		})
		if err != nil {
			t.Fatalf("RenderSubXContext(%s): %v", layout, err)
		}
		verifyMovingGIF("subx/"+layout, res)
	}
}

func TestFBZDetailMarqueeFillsRightEdgeAndPrologueCacheHeightMatches(t *testing.T) {
	fm := NewFontManager("")
	brightPoster := makeSyntheticPNG(640, 360, color.RGBA{60, 120, 255, 255})
	altPoster := makeSyntheticPNG(640, 360, color.RGBA{240, 90, 45, 255})
	darkBg := makeSyntheticPNG(768, 432, color.RGBA{5, 5, 10, 255})
	posters := [][]byte{brightPoster, altPoster, brightPoster, altPoster, brightPoster, altPoster}
	decoded := decodeOrFallbackPosters(fm, posters, 6, "测试")

	// 1. MP Parity: fbz_prologue strips are full height H with expanded width 0.34*W.
	prologueSpec, ok := NormalizeFBZStyle("fbz_prologue")
	if !ok {
		t.Fatalf("missing fbz_prologue spec")
	}
	w, h := 768, 432
	prologueCache := newFBZFrameCache(prologueSpec, DefaultDesign(), w, h, decoded, 12, false)
	wantW := int(float64(w) * 0.34)
	for i, crop := range prologueCache.cardCrops {
		if crop == nil || crop.Bounds().Dx() != wantW || crop.Bounds().Dy() != h {
			gotW, gotH := 0, 0
			if crop != nil {
				gotW, gotH = crop.Bounds().Dx(), crop.Bounds().Dy()
			}
			t.Fatalf("fbz_prologue cache.cardCrops[%d] size=%dx%d, want %dx%d", i, gotW, gotH, wantW, h)
		}
	}

	// 2. MP Parity: fbz_detail top-left hero + 4 aligned bottom thumbnails + flying thumb transition.
	detailSpec, ok := NormalizeFBZStyle("fbz_detail")
	if !ok {
		t.Fatalf("missing fbz_detail spec")
	}
	d := DefaultDesign()
	d.Mode = "fbz"
	d.FBZStyle = detailSpec.ID
	bgImg, _, err := DecodeImage(darkBg)
	if err != nil {
		t.Fatalf("decode dark bg: %v", err)
	}
	detailCache := newFBZFrameCache(detailSpec, d, w, h, decoded, 12, true)
	if detailCache.detHeroW != int(float64(w)*0.50) || detailCache.detHeroH != int(float64(h)*0.585) {
		t.Fatalf("fbz_detail hero size=%dx%d, want %dx%d", detailCache.detHeroW, detailCache.detHeroH, int(float64(w)*0.50), int(float64(h)*0.585))
	}
	if detailCache.detThumbY != int(float64(h)*0.715) || detailCache.detThumbH != int(float64(h)*0.235) {
		t.Fatalf("fbz_detail thumb strip y=%d h=%d, want y=%d h=%d", detailCache.detThumbY, detailCache.detThumbH, int(float64(h)*0.715), int(float64(h)*0.235))
	}
	rightmostEdge := detailCache.detThumbX + 4*detailCache.detThumbW + 3*detailCache.detThumbGap
	if absInt(rightmostEdge-(w-detailCache.detHeroX)) > 6 {
		t.Fatalf("fbz_detail 4 bottom thumbs not aligned with hero margins: right=%d want ~%d", rightmostEdge, w-detailCache.detHeroX)
	}

	holdFrame := renderFBZFrame(fm, detailSpec, d, w, h, 0.0, "详情测试", "DETAIL", "", bgImg, decoded, detailCache)
	sampleY := detailCache.detThumbY + detailCache.detThumbH/2
	// Verify all 4 thumbnail slots are painted on hold frame.
	for sl := 0; sl < 4; sl++ {
		cx := detailCache.detThumbX + sl*(detailCache.detThumbW+detailCache.detThumbGap) + detailCache.detThumbW/2
		o := holdFrame.PixOffset(cx, sampleY)
		if holdFrame.Pix[o+0] < 30 && holdFrame.Pix[o+2] < 30 {
			t.Fatalf("fbz_detail hold frame slot %d appears blank at (%d,%d)", sl, cx, sampleY)
		}
	}
	// Verify mid-transition frame flies thumb 0 upward (visible diff vs hold frame in hero/flight corridor).
	midPhase := 0.80 / 6.0 // beat 0, local=0.80 (halfway through hold=0.60..1.00 transition)
	midFrame := renderFBZFrame(fm, detailSpec, d, w, h, midPhase, "详情测试", "DETAIL", "", bgImg, decoded, detailCache)
	diffPx := 0
	for y := detailCache.detHeroY; y < detailCache.detThumbY+detailCache.detThumbH; y += 3 {
		for x := detailCache.detHeroX; x < detailCache.detHeroX+detailCache.detHeroW; x += 3 {
			o1 := holdFrame.PixOffset(x, y)
			o2 := midFrame.PixOffset(x, y)
			if absInt(int(holdFrame.Pix[o1])-int(midFrame.Pix[o2]))+absInt(int(holdFrame.Pix[o1+2])-int(midFrame.Pix[o2+2])) > 30 {
				diffPx++
			}
		}
	}
	if diffPx < 200 {
		t.Fatalf("fbz_detail mid-transition flying card produced too little visual change: diffPx=%d", diffPx)
	}
}

func TestFBZ404CutoutVsFullScreenFrame(t *testing.T) {
	fm := NewFontManager("")
	vivid := makeSyntheticPNG(640, 360, color.RGBA{220, 120, 60, 255})
	decoded := decodeOrFallbackPosters(fm, [][]byte{vivid, vivid, vivid, vivid}, 4, "404")
	spec, _ := NormalizeFBZStyle("fbz_404")
	d := DefaultDesign()
	d.Mode = "fbz"
	d.FBZStyle = spec.ID
	w, h := 640, 360
	cache := newFBZFrameCache(spec, d, w, h, decoded, 24, false)

	cutoutFrame := renderFBZFrame(fm, spec, d, w, h, 0.0, "未找到", "NOT FOUND", "", nil, decoded, cache)
	fullFrame := renderFBZFrame(fm, spec, d, w, h, 0.65/4.0, "未找到", "NOT FOUND", "", nil, decoded, cache)

	// Cutout frame corners must be dark base color (< 40 luma), whereas FULL frame covers all 4 edges brightly.
	corners := [][2]int{{6, 6}, {w - 7, 6}, {6, h - 7}, {w - 7, h - 7}}
	for _, pt := range corners {
		co := cutoutFrame.PixOffset(pt[0], pt[1])
		fo := fullFrame.PixOffset(pt[0], pt[1])
		cutLum := int(cutoutFrame.Pix[co+0]) + int(cutoutFrame.Pix[co+1]) + int(cutoutFrame.Pix[co+2])
		fullLum := int(fullFrame.Pix[fo+0]) + int(fullFrame.Pix[fo+1]) + int(fullFrame.Pix[fo+2])
		if cutLum > 120 {
			t.Fatalf("fbz_404 cutout corner (%d,%d) should be dark base, got rgb=(%d,%d,%d)",
				pt[0], pt[1], cutoutFrame.Pix[co], cutoutFrame.Pix[co+1], cutoutFrame.Pix[co+2])
		}
		if fullLum < 240 {
			t.Fatalf("fbz_404 FULL frame corner (%d,%d) should be full-bleed bright art, got rgb=(%d,%d,%d)",
				pt[0], pt[1], fullFrame.Pix[fo], fullFrame.Pix[fo+1], fullFrame.Pix[fo+2])
		}
	}
}

func TestPerspectiveHomographyAndWarpQuadOnto(t *testing.T) {
	// Non-degenerate perspective trapezoid.
	quad := [4][2]float64{{40, 20}, {160, 40}, {150, 140}, {30, 160}}
	h, ok := SolvePerspectiveHomography(quad, 100, 100)
	if !ok {
		t.Fatalf("expected valid perspective homography for trapezoid")
	}
	// Verify all 4 destination corners map back to source corners accurately.
	wantSrc := [4][2]float64{{0, 0}, {100, 0}, {100, 100}, {0, 100}}
	for i, pt := range quad {
		den := h[6]*pt[0] + h[7]*pt[1] + 1.0
		u := (h[0]*pt[0] + h[1]*pt[1] + h[2]) / den
		v := (h[3]*pt[0] + h[4]*pt[1] + h[5]) / den
		if math.Abs(u-wantSrc[i][0]) > 1e-4 || math.Abs(v-wantSrc[i][1]) > 1e-4 {
			t.Fatalf("corner %d mapped to (%.4f,%.4f), want (%.1f,%.1f)", i, u, v, wantSrc[i][0], wantSrc[i][1])
		}
	}

	// Degenerate collinear quad must return false.
	degen := [4][2]float64{{10, 10}, {20, 10}, {30, 10}, {40, 10}}
	if _, ok := SolvePerspectiveHomography(degen, 100, 100); ok {
		t.Fatalf("expected degenerate collinear quad to return false")
	}

	// Warp a vivid card onto a black canvas and verify trapezoid interior is painted while exterior remains black.
	src := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i+0] = 200
		src.Pix[i+1] = 80
		src.Pix[i+2] = 240
		src.Pix[i+3] = 255
	}
	dst := image.NewRGBA(image.Rect(0, 0, 200, 180))
	WarpQuadOnto(dst, src, quad, 2)

	center := dst.RGBAAt(95, 90)
	if center.R < 180 || center.B < 200 {
		t.Fatalf("expected warped trapezoid interior to be painted, got %+v", center)
	}
	outside := dst.RGBAAt(5, 5)
	if outside.R != 0 || outside.G != 0 || outside.B != 0 {
		t.Fatalf("expected exterior pixel (5,5) untouched, got %+v", outside)
	}
}

type recordingPathGateway struct {
	*fakeMediaGateway
	mu           sync.Mutex
	refs         []MediaPosterRef
	failBackdrop bool
	reqPaths     []string
}

func (g *recordingPathGateway) ListLibraryPosterRefs(_ context.Context, _ string, limit int) ([]MediaPosterRef, error) {
	if limit > len(g.refs) {
		limit = len(g.refs)
	}
	return append([]MediaPosterRef(nil), g.refs[:limit]...), nil
}

func (g *recordingPathGateway) FetchItemImage(_ context.Context, itemID, imagePath string, _ int) ([]byte, string, error) {
	g.mu.Lock()
	g.reqPaths = append(g.reqPaths, itemID+":"+imagePath)
	failBD := g.failBackdrop
	g.mu.Unlock()
	if strings.HasPrefix(imagePath, "Backdrop") && failBD {
		return nil, "", ErrNotFound
	}
	return g.posterBytes, "image/png", nil
}

func TestBackdropPreferenceAndFallbackInAdapterAndService(t *testing.T) {
	// 1. Adapter ListLibraryPosterRefs populates BackdropImagePath when BackdropImageTags is present.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Items" {
			if !strings.Contains(r.URL.Query().Get("Fields"), "BackdropImageTags") {
				t.Errorf("expected BackdropImageTags in Fields query, got %q", r.URL.Query().Get("Fields"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Items":[
				{"Id":"item-1","Name":"WithBackdrop","Type":"Movie","ImageTags":{"Primary":"p1"},"BackdropImageTags":["bd1"]},
				{"Id":"item-2","Name":"OnlyPrimary","Type":"Movie","ImageTags":{"Primary":"p2"}}
			]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "synthetic-key", 5*time.Second)
	adapterGW := NewEmbyMediaGateway(client, func(context.Context) string { return "fbz" })
	refs, err := adapterGW.ListLibraryPosterRefs(context.Background(), "lib-1", 4)
	if err != nil || len(refs) != 2 {
		t.Fatalf("ListLibraryPosterRefs: refs=%+v err=%v", refs, err)
	}
	if refs[0].BackdropImagePath != "Backdrop/0" || refs[0].ImagePath != "Primary" {
		t.Fatalf("item-1 unexpected paths: %+v", refs[0])
	}
	if refs[1].BackdropImagePath != "" || refs[1].ImagePath != "Primary" {
		t.Fatalf("item-2 unexpected paths: %+v", refs[1])
	}

	// 2. Service.RenderPreview prefers Backdrop/0 for fbz_imax, Primary for fbz_fan, and falls back to Primary when Backdrop fails.
	recGW := &recordingPathGateway{
		fakeMediaGateway: newFakeGateway(true),
		refs: []MediaPosterRef{
			{ItemID: "m1", Name: "M1", ImagePath: "Primary", BackdropImagePath: "Backdrop/0"},
			{ItemID: "m2", Name: "M2", ImagePath: "Primary", BackdropImagePath: "Backdrop/0"},
		},
	}
	svc, _ := openTestService(t, recGW)
	ctx := context.Background()

	dImax := DefaultDesign()
	dImax.Mode = "fbz"
	dImax.FBZStyle = "fbz_imax"
	dImax.Animated = false
	dImax.Format = "png"
	dImax.Width = 320
	dImax.Height = 180
	if _, err := svc.RenderPreview(ctx, RenderRequest{LibraryID: "lib-synth-movies", Design: dImax}); err != nil {
		t.Fatalf("RenderPreview(fbz_imax): %v", err)
	}
	sawBackdrop := false
	for _, p := range recGW.reqPaths {
		if strings.HasSuffix(p, ":Backdrop/0") {
			sawBackdrop = true
		}
	}
	if !sawBackdrop {
		t.Fatalf("expected fbz_imax to fetch Backdrop/0, got %v", recGW.reqPaths)
	}

	recGW.reqPaths = nil
	dFan := dImax
	dFan.FBZStyle = "fbz_fan"
	if _, err := svc.RenderPreview(ctx, RenderRequest{LibraryID: "lib-synth-movies", Design: dFan}); err != nil {
		t.Fatalf("RenderPreview(fbz_fan): %v", err)
	}
	for _, p := range recGW.reqPaths {
		if !strings.HasSuffix(p, ":Primary") {
			t.Fatalf("expected fbz_fan to fetch Primary only, got %v", recGW.reqPaths)
		}
	}

	// Fallback to Primary when Backdrop/0 fails.
	recGW.reqPaths = nil
	recGW.failBackdrop = true
	if _, err := svc.RenderPreview(ctx, RenderRequest{LibraryID: "lib-synth-movies", RefreshPosters: true, Design: dImax}); err != nil {
		t.Fatalf("RenderPreview(fallback): %v", err)
	}
	sawFallbackPrimary := false
	for _, p := range recGW.reqPaths {
		if strings.HasSuffix(p, ":Primary") {
			sawFallbackPrimary = true
		}
	}
	if !sawFallbackPrimary {
		t.Fatalf("expected fallback to Primary when Backdrop/0 fails, got %v", recGW.reqPaths)
	}
}

func TestFBZStylePreviewsEndpointAndCaching(t *testing.T) {
	t.Parallel()
	svc, _ := openTestService(t, newFakeGateway(true))
	r := svc.Routes()

	// Invalid style -> 400.
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/fbz-previews/not_a_style", nil))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid style_id, got %d", badRec.Code)
	}

	// All 8 styles return valid looping variable-delay GIFs.
	var prologueBytes []byte
	for _, st := range FBZStyles() {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/fbz-previews/"+st.ID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("fbz-previews/%s status=%d body=%s", st.ID, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Type") != "image/gif" {
			t.Fatalf("fbz-previews/%s content-type=%q, want image/gif", st.ID, rec.Header().Get("Content-Type"))
		}
		cc := rec.Header().Get("Cache-Control")
		if !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=86400") || strings.Contains(cc, "public") {
			t.Fatalf("fbz-previews/%s unexpected Cache-Control=%q", st.ID, cc)
		}
		g, err := gif.DecodeAll(bytes.NewReader(rec.Body.Bytes()))
		if err != nil || len(g.Image) < 4 || g.LoopCount != 0 {
			t.Fatalf("fbz-previews/%s invalid GIF: err=%v frames=%d loop=%d", st.ID, err, len(g.Image), g.LoopCount)
		}
		minD, maxD := g.Delay[0], g.Delay[0]
		for _, dv := range g.Delay[1:] {
			if dv < minD {
				minD = dv
			}
			if dv > maxD {
				maxD = dv
			}
		}
		if maxD <= minD {
			t.Fatalf("fbz-previews/%s expected variable delay, got min=%d max=%d", st.ID, minD, maxD)
		}
		if st.ID == "fbz_prologue" {
			prologueBytes = append([]byte(nil), rec.Body.Bytes()...)
		}
	}

	// Alias animated_1 hits the cached fbz_prologue entry with identical bytes.
	aliasRec := httptest.NewRecorder()
	r.ServeHTTP(aliasRec, httptest.NewRequest(http.MethodGet, "/api/plugins/cover_studio/fbz-previews/animated_1", nil))
	if aliasRec.Code != http.StatusOK || !bytes.Equal(aliasRec.Body.Bytes(), prologueBytes) {
		t.Fatalf("animated_1 did not return cached fbz_prologue bytes (code=%d len=%d vs %d)", aliasRec.Code, aliasRec.Body.Len(), len(prologueBytes))
	}
}

func TestSmartFrameForBoxAndColorHelperAndMPDesignParams(t *testing.T) {
	// 1. SmartFrameForBox: portrait (200x360) into wide box (640x360) -> blurred side extension, not black or hard-cropped.
	portrait := image.NewRGBA(image.Rect(0, 0, 200, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 200; x++ {
			o := portrait.PixOffset(x, y)
			portrait.Pix[o+0] = 220
			portrait.Pix[o+1] = 100
			portrait.Pix[o+2] = 60
			portrait.Pix[o+3] = 255
		}
	}
	framed, focusX := SmartFrameForBox(portrait, 640, 360, false)
	if framed.Bounds().Dx() != 640 || framed.Bounds().Dy() != 360 {
		t.Fatalf("unexpected framed bounds: %v", framed.Bounds())
	}
	if focusX < 0.3 || focusX > 0.7 {
		t.Fatalf("unexpected portrait focusX=%.3f", focusX)
	}
	centerPx := framed.RGBAAt(320, 180)
	leftExt := framed.RGBAAt(8, 180)
	rightExt := framed.RGBAAt(631, 180)
	if leftExt.R < 30 || rightExt.R < 30 {
		t.Fatalf("expected blurred side extensions to be non-black, got left=%+v right=%+v", leftExt, rightExt)
	}
	if leftExt.R >= centerPx.R || rightExt.R >= centerPx.R {
		t.Fatalf("expected blurred side extensions darkened vs center portrait, got left=%+v center=%+v right=%+v", leftExt, centerPx, rightExt)
	}

	// Landscape into landscape returns valid focusXRatio.
	land := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			o := land.PixOffset(x, y)
			land.Pix[o+0] = 40
			land.Pix[o+1] = 140
			land.Pix[o+2] = 220
			land.Pix[o+3] = 255
		}
	}
	landFramed, landFocus := SmartFrameForBox(land, 320, 180, true)
	if landFramed.Bounds().Dx() != 320 || landFocus <= 0 || landFocus >= 1 {
		t.Fatalf("unexpected landscape frame bounds=%v focusX=%.3f", landFramed.Bounds(), landFocus)
	}

	// 2. ExtractDominantTintAndAccent: auto / image / custom modes.
	styleAcc := color.NRGBA{88, 221, 163, 255}
	accAuto, tintAuto := ExtractDominantTintAndAccent(portrait, styleAcc, "auto", "")
	if accAuto != styleAcc {
		t.Fatalf("auto mode accent=%+v, want %+v", accAuto, styleAcc)
	}
	if tintAuto.R <= tintAuto.B {
		t.Fatalf("expected warm red/orange dominant tint from portrait, got %+v", tintAuto)
	}
	accImg, _ := ExtractDominantTintAndAccent(portrait, styleAcc, "image", "")
	if accImg == styleAcc || accImg.R <= accImg.B {
		t.Fatalf("image mode expected warm HSV accent derived from image, got %+v", accImg)
	}
	accCustom, _ := ExtractDominantTintAndAccent(portrait, styleAcc, "custom", "#FF8800")
	if accCustom != (color.NRGBA{255, 136, 0, 255}) {
		t.Fatalf("custom mode expected #FF8800, got %+v", accCustom)
	}
	accBadCustom, _ := ExtractDominantTintAndAccent(portrait, styleAcc, "custom", "not-a-color")
	if accBadCustom != styleAcc {
		t.Fatalf("invalid custom color should fallback to styleAccent, got %+v", accBadCustom)
	}

	// 3. NormalizeDesign clamps MP native parameters & preserves explicit ColorRatio=0.0.
	zero := 0.0
	rawD := DesignSchema{
		Mode:         "fbz",
		AnimDuration: 99,
		ReduceColors: "STRONG",
		ColorMode:    "IMAGE",
		ColorRatio:   &zero,
		TitleOffsetY: -999,
	}
	norm := NormalizeDesign(rawD)
	if norm.AnimDuration != 20 || norm.ReduceColors != "strong" || norm.ColorMode != "image" || norm.TitleOffsetY != -160 {
		t.Fatalf("unexpected normalized MP params: %+v", norm)
	}
	if norm.ColorRatio == nil || *norm.ColorRatio != 0.0 {
		t.Fatalf("expected explicit ColorRatio=0.0 preserved, got %v", norm.ColorRatio)
	}
	normDef := NormalizeDesign(DesignSchema{Mode: "fbz", AnimDuration: 1, ReduceColors: "bogus", TitleOffsetY: 999})
	if normDef.AnimDuration != 4 || normDef.ReduceColors != "medium" || normDef.TitleOffsetY != 160 || normDef.ColorRatio == nil || *normDef.ColorRatio != 0.8 {
		t.Fatalf("unexpected default/clamped MP params: %+v", normDef)
	}

	// 4. Long title splits cleanly into 2 balanced lines.
	lines := splitTitleLines("星际穿越导演剪辑珍藏合集")
	if len(lines) != 2 || lines[0] == "" || lines[1] == "" {
		t.Fatalf("expected 2 balanced CJK lines, got %v", lines)
	}
}

func TestBlendZoomedIntoEdgeSizes(t *testing.T) {
	t.Parallel()

	// 1x1 destination and sources must not panic.
	dst1 := image.NewRGBA(image.Rect(0, 0, 1, 1))
	a1 := image.NewRGBA(image.Rect(0, 0, 1, 1))
	b1 := image.NewRGBA(image.Rect(0, 0, 1, 1))
	a1.SetRGBA(0, 0, color.RGBA{200, 100, 50, 255})
	b1.SetRGBA(0, 0, color.RGBA{40, 200, 150, 255})
	BlendZoomedInto(dst1, a1, b1, 1.0, 1.09, 0.5)
	if dst1.RGBAAt(0, 0).A == 0 {
		t.Fatalf("expected non-transparent blended 1x1 pixel, got %+v", dst1.RGBAAt(0, 0))
	}

	// Source smaller than destination (mismatched bounds) must fall back safely without panicking.
	dstLarge := image.NewRGBA(image.Rect(0, 0, 64, 36))
	smallA := image.NewRGBA(image.Rect(0, 0, 16, 16))
	smallB := image.NewRGBA(image.Rect(0, 0, 32, 20))
	smallA.SetRGBA(2, 2, color.RGBA{180, 60, 40, 255})
	smallB.SetRGBA(2, 2, color.RGBA{20, 140, 220, 255})
	BlendZoomedInto(dstLarge, smallA, smallB, 1.05, 1.02, 0.5)
	if px := dstLarge.RGBAAt(2, 2); px.A == 0 {
		t.Fatalf("expected blended pixel at (2,2), got %+v", px)
	}
}

func TestHyphenatedFontFilenamesMatchPresetFonts(t *testing.T) {
	t.Parallel()

	fm := &FontManager{
		disableSystemScan: true,
		userFonts:         make(map[string]*loadedFont),
	}
	interParsed := new(opentype.Font)
	notoParsed := new(opentype.Font)
	fm.systemFonts = []*loadedFont{
		{Record: FontRecord{ID: "sys:inter", Name: "Inter-SemiBold.ttf", HasCJK: false}, Parsed: interParsed},
		{Record: FontRecord{ID: "sys:noto", Name: "NotoSansCJKsc-Regular.otf", HasCJK: true}, Parsed: notoParsed},
	}
	fm.rebuildFallbackChainLocked()

	if fm.presetFonts["intersemi"] == nil || fm.presetFonts["intersemi"].Parsed != interParsed {
		t.Fatalf("expected Inter-SemiBold.ttf to match presetFonts[intersemi], got %v", fm.presetFonts["intersemi"])
	}
	if fm.presetFonts["notosanscjkscregular"] == nil || fm.presetFonts["notosanscjkscregular"].Parsed != notoParsed {
		t.Fatalf("expected NotoSansCJKsc-Regular.otf to match presetFonts[notosanscjkscregular], got %v", fm.presetFonts["notosanscjkscregular"])
	}
	primary, _, latinFB, _ := fm.resolveFontChain("wide")
	if primary != notoParsed {
		t.Fatalf("expected wide preset primary to resolve NotoSansCJKsc-Regular.otf")
	}
	if latinFB != interParsed {
		t.Fatalf("expected wide preset latinFB to resolve Inter-SemiBold.ttf")
	}
}
