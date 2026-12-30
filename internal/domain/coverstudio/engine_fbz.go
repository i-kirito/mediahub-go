package coverstudio

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"math/rand"
	"runtime"
	"sort"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
)

var (
	mpGhostWhite = color.NRGBA{R: 248, G: 248, B: 255, A: 255}
	mpSilver     = color.NRGBA{R: 198, G: 203, B: 210, A: 255}
	mpInk        = color.NRGBA{R: 15, G: 15, B: 17, A: 255}
	mpCard       = color.NRGBA{R: 27, G: 27, B: 29, A: 255}
	mpMint       = color.NRGBA{R: 88, G: 221, B: 163, A: 255}
)

// ---------------------------------------------------------------- Timeline & Easing (1:1 MoviePilot covers.py)

func mpEase(v float64) float64 {
	v = clampFloat(v, 0, 1)
	return 0.5 - 0.5*math.Cos(math.Pi*v)
}

func mpEaseInOut(v float64) float64 {
	v = clampFloat(v, 0, 1)
	if v < 0.5 {
		return 4.0 * v * v * v
	}
	u := -2.0*v + 2.0
	return 1.0 - (u*u*u)/2.0
}

func mpEaseOut(v float64) float64 {
	v = clampFloat(v, 0, 1)
	u := 1.0 - v
	return 1.0 - u*u*u
}

func mpEaseBack(v, overshoot float64) float64 {
	v = clampFloat(v, 0, 1) - 1.0
	return 1.0 + (overshoot+1.0)*v*v*v + overshoot*v*v
}

func mpSmooth(v float64) float64 {
	v = clampFloat(v, 0, 1)
	return v * v * (3.0 - 2.0*v)
}

func mpMod1(v float64) float64 {
	r := math.Mod(v, 1.0)
	if r < 0 {
		r += 1.0
	}
	return r
}

func mpBeats(phase float64, count int, hold float64, curve func(float64) float64) (int, int, float64) {
	if count < 1 {
		count = 1
	}
	pos := mpMod1(phase) * float64(count)
	cur := int(math.Floor(pos)) % count
	local := pos - math.Floor(pos)
	prog := 0.0
	if local > hold && hold < 1.0 {
		raw := (local - hold) / (1.0 - hold)
		if curve != nil {
			prog = curve(raw)
		} else {
			prog = raw
		}
	}
	return cur, (cur + 1) % count, prog
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func fbzStyleBeatsAndHold(styleID string) (int, float64) {
	switch styleID {
	case "fbz_prologue":
		return 6, 0.60
	case "fbz_imax":
		return 4, 0.58
	case "fbz_404":
		return 4, 0.38
	case "fbz_trailer":
		return 4, 0.56
	case "fbz_surround":
		return 6, 0.66
	case "fbz_depth":
		return 5, 0.62
	case "fbz_detail":
		return 6, 0.60
	case "fbz_fan":
		return 8, 0.66
	default:
		return 4, 0.58
	}
}

func fbzReduceColorsCap(reduce string, cardPreview bool) int {
	if cardPreview {
		return 160
	}
	switch strings.ToLower(strings.TrimSpace(reduce)) {
	case "off":
		return 256
	case "strong":
		return 96
	default:
		return 192
	}
}

// planFBZTimeline computes deduplicated (phases, delaysCS) aligned 1:1 with
// MoviePilot's hold-then-transition beat rhythm so GIFs hold crisp still frames
// with long delays and animate smoothly only during transitions.
func planFBZTimeline(spec FBZStyleSpec, d DesignSchema, fastPreview bool) ([]float64, []int) {
	return planFBZTimelineMode(spec, d, fastPreview, false, spec.Slots)
}

func planFBZTimelineMode(spec FBZStyleSpec, d DesignSchema, fastPreview bool, cardPreview bool, posterCount int) ([]float64, []int) {
	transSteps := clampInt(int(math.Round(float64(d.Frames)*0.45)), 2, 10)
	if cardPreview {
		transSteps = clampInt(transSteps, 2, 4)
	} else if fastPreview && transSteps > 5 {
		transSteps = 5
	}
	stepCS := clampInt(int(math.Round(100.0/float64(max(d.FPS, 4)))), 6, 12)
	durSec := d.AnimDuration
	if durSec <= 0 {
		durSec = 12
	}
	durScale := clampFloat(float64(durSec)/12.0, 0.35, 1.75)

	if spec.ID == "fbz_404" {
		const (
			holdEnd = 0.38
			outSpan = 0.20
			inStart = 0.88
			inSpan  = 0.12
		)
		beats := max(1, min(4, posterCount))
		if posterCount <= 0 {
			beats = 4
		}
		baseHold404 := clampInt(int(math.Round(float64(transSteps*stepCS)*1.45)), 85, 145)
		hold404CS := clampInt(int(math.Round(float64(baseHold404)*durScale)), 50, 220)
		holdFullCS := clampInt(int(math.Round(float64(hold404CS)*0.80)), 40, 180)
		outSteps := max(transSteps/2, 2)
		inSteps := max(transSteps/3, 2)

		total := beats * (2 + outSteps + inSteps)
		phases := make([]float64, 0, total)
		delays := make([]int, 0, total)
		for b := 0; b < beats; b++ {
			bf := float64(b)
			// 1. Static 404 cutout hold.
			phases = append(phases, bf/float64(beats))
			delays = append(delays, hold404CS)
			// 2. Glitch OUT (0.38..0.58).
			for k := 1; k <= outSteps; k++ {
				local := holdEnd + (float64(k)/float64(outSteps+1))*outSpan
				phases = append(phases, (bf+local)/float64(beats))
				delays = append(delays, stepCS)
			}
			// 3. Static FULL clean artwork hold (local=0.65).
			phases = append(phases, (bf+0.65)/float64(beats))
			delays = append(delays, holdFullCS)
			// 4. Glitch IN (0.88..1.00) to next beat's 404.
			for k := 1; k <= inSteps; k++ {
				local := inStart + (float64(k)/float64(inSteps+1))*inSpan
				phases = append(phases, (bf+local)/float64(beats))
				delays = append(delays, stepCS)
			}
		}
		return phases, delays
	}

	beats, hold := fbzStyleBeatsAndHold(spec.ID)
	if spec.ID != "fbz_prologue" && posterCount > 0 {
		beats = posterCount
	}
	baseHold := clampInt(int(math.Round(float64(transSteps*stepCS)*hold/(1.0-hold))), 80, 180)
	holdCS := clampInt(int(math.Round(float64(baseHold)*durScale)), 50, 260)

	total := beats * (1 + transSteps)
	phases := make([]float64, 0, total)
	delays := make([]int, 0, total)
	for b := 0; b < beats; b++ {
		bf := float64(b)
		phases = append(phases, bf/float64(beats))
		delays = append(delays, holdCS)
		for k := 1; k <= transSteps; k++ {
			local := hold + (float64(k)/float64(transSteps+1))*(1.0-hold)
			phases = append(phases, (bf+local)/float64(beats))
			delays = append(delays, stepCS)
		}
	}
	return phases, delays
}

// ---------------------------------------------------------------- Entry Points

// RenderFBZ renders one of the 8 FBZ dynamic/static compositions.
func RenderFBZ(fm *FontManager, req RenderRequest) (*RenderResult, error) {
	return RenderFBZContext(context.Background(), fm, req)
}

// RenderFBZContext renders one of the 8 FBZ compositions while honoring ctx cancellation.
func RenderFBZContext(ctx context.Context, fm *FontManager, req RenderRequest) (*RenderResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d := NormalizeDesign(req.Design)
	spec, ok := NormalizeFBZStyle(d.FBZStyle)
	if !ok {
		spec = FBZStyles()[1] // fbz_imax
	}

	modeTrim := strings.ToLower(strings.TrimSpace(req.PreviewMode))
	cardPreview := modeTrim == "card"
	fastPreview := modeTrim == "fast" || cardPreview
	isAnim := d.Animated || d.Format == "gif"
	var w, h int
	if isAnim {
		if cardPreview {
			w, h = 320, 180
		} else {
			w, h = AnimResolutionDims(d.AnimResolution)
		}
	} else {
		if cardPreview {
			w, h = 480, 270
		} else if d.Width > 0 && d.Height > 0 {
			w, h = d.Width, d.Height
		} else {
			w, h = StaticResolutionDims(d.Resolution)
		}
		if fastPreview && !cardPreview && w > 1280 {
			h = max(int(math.Round(float64(h)*1280.0/float64(w))), 180)
			w = 1280
		}
	}

	title := strings.TrimSpace(d.Title.Text)
	if title == "" {
		title = strings.TrimSpace(req.LibraryName)
	}
	if title == "" {
		title = spec.Name
	}
	subtitle := strings.TrimSpace(d.Subtitle.Text)
	badgeText := resolveBadgeText(d.Badge, req.ItemCount)

	var bgImg *image.RGBA
	if len(req.BgBytes) > 0 {
		if dec, _, err := DecodeImage(req.BgBytes); err == nil {
			bgImg = SmartCrop(dec, w, h, !isAnim && !fastPreview)
			if d.Background.Blur > 0 {
				bgImg = FastBlur(bgImg, d.Background.Blur)
			}
			AdjustBrightness(bgImg, d.Background.Brightness)
		}
	}

	slots := spec.Slots
	if isAnim && d.AnimImageCount > slots && len(req.PosterBytes) > slots {
		slots = min(d.AnimImageCount, len(req.PosterBytes))
	}
	posters := decodeOrFallbackPostersForStyle(fm, req.PosterBytes, slots, title, spec.PreferPoster)

	var phases []float64
	var delaysCS []int
	if isAnim {
		phases, delaysCS = planFBZTimelineMode(spec, d, fastPreview, cardPreview, len(posters))
	} else {
		phases = []float64{0.0}
		delaysCS = []int{10}
	}
	frameCount := len(phases)

	cache := newFBZFrameCache(spec, d, w, h, posters, frameCount, bgImg != nil)
	cache.ensureLayers(fm, spec, d, w, h, title, subtitle, badgeText, bgImg, posters)

	frames := make([]*image.RGBA, frameCount)
	if frameCount <= 1 {
		frames[0] = renderFBZFrame(fm, spec, d, w, h, phases[0], title, subtitle, badgeText, bgImg, posters, cache)
	} else {
		workers := min(runtime.NumCPU(), 8)
		sem := make(chan struct{}, max(workers, 1))
		var wg sync.WaitGroup
		for f := 0; f < frameCount; f++ {
			if err := ctx.Err(); err != nil {
				wg.Wait()
				return nil, err
			}
			idx := f
			t := phases[idx]
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				if ctx.Err() != nil {
					return
				}
				frames[idx] = renderFBZFrame(fm, spec, d, w, h, t, title, subtitle, badgeText, bgImg, posters, cache)
			}()
		}
		wg.Wait()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if isAnim {
		maxColors := fbzReduceColorsCap(d.ReduceColors, cardPreview)
		data, outW, outH, outFrames, downgraded, err := EncodeGIFVariableDelayWithOptions(frames, delaysCS, MaxCoverBytes, maxColors)
		if err != nil {
			return nil, err
		}
		return &RenderResult{
			Data:       data,
			MimeType:   "image/gif",
			Format:     "gif",
			Width:      outW,
			Height:     outH,
			Frames:     outFrames,
			Downgraded: downgraded,
		}, nil
	}

	data, mime, err := EncodeStatic(frames[0], d.Format)
	if err != nil {
		return nil, err
	}
	return &RenderResult{
		Data:     data,
		MimeType: mime,
		Format:   d.Format,
		Width:    w,
		Height:   h,
		Frames:   1,
	}, nil
}

func decodeOrFallbackPosters(fm *FontManager, rawList [][]byte, slots int, label string) []*image.RGBA {
	return decodeOrFallbackPostersForStyle(fm, rawList, slots, label, false)
}

func decodeOrFallbackPostersForStyle(fm *FontManager, rawList [][]byte, slots int, label string, preferPoster bool) []*image.RGBA {
	if slots < 1 {
		slots = 4
	}
	var decoded []*image.RGBA
	for _, raw := range rawList {
		if len(raw) == 0 {
			continue
		}
		if img, _, err := DecodeImage(raw); err == nil {
			decoded = append(decoded, img)
		}
	}
	if len(decoded) == 0 {
		pw, ph := 640, 360
		if preferPoster {
			pw, ph = 420, 630
		}
		out := make([]*image.RGBA, slots)
		for i := 0; i < slots; i++ {
			out[i] = GeneratePlaceholderPoster(fm, pw, ph, i+1, label)
		}
		return out
	}
	out := make([]*image.RGBA, slots)
	for i := 0; i < slots; i++ {
		out[i] = decoded[i%len(decoded)]
	}
	return out
}

func resolveBadgeText(b BadgeConfig, itemCount int) string {
	if b.Visible != nil && !*b.Visible {
		return ""
	}
	txt := strings.TrimSpace(b.Text)
	if b.AutoCount && itemCount > 0 {
		countStr := fmt.Sprintf("%d 部作品", itemCount)
		if txt == "" || strings.EqualFold(txt, "MEDIAHUB") {
			return countStr
		}
		return txt + " · " + countStr
	}
	return txt
}

func paintFBZBase(dst *image.RGBA, d DesignSchema, bgImg *image.RGBA) {
	if bgImg != nil {
		draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		return
	}
	c1 := ParseHexColor(d.Background.Color, color.NRGBA{15, 23, 42, 255})
	c2 := ParseHexColor(d.Background.Color2, color.NRGBA{30, 27, 75, 255})
	FillGradient(dst, c1, c2, d.Background.Direction)
	if math.Abs(d.Background.Brightness-1.0) > 0.02 {
		AdjustBrightness(dst, d.Background.Brightness)
	}
}

// ---------------------------------------------------------------- Color & Typography Helpers

func resolveMPBaseColor(tint color.NRGBA, ratio float64) color.NRGBA {
	return lerpColor(mpInk, tint, 0.05*ratio)
}

func resolveMPTitleColor(d DesignSchema) color.NRGBA {
	if strings.TrimSpace(d.Title.Color) == "" || strings.EqualFold(strings.TrimSpace(d.Title.Color), "#FFFFFF") {
		return mpGhostWhite
	}
	return ParseHexColor(d.Title.Color, mpGhostWhite)
}

func resolveMPSubColor(d DesignSchema, fallback color.NRGBA) color.NRGBA {
	def := DefaultDesign().Subtitle.Color
	if strings.TrimSpace(d.Subtitle.Color) == "" || strings.EqualFold(strings.TrimSpace(d.Subtitle.Color), def) {
		return fallback
	}
	return ParseHexColor(d.Subtitle.Color, fallback)
}

func resolveMPTitleFont(styleID string, d DesignSchema, text string) string {
	f := strings.TrimSpace(d.Title.Font)
	if f != "" && !strings.EqualFold(f, "auto") {
		return f
	}
	if st, ok := NormalizeFBZStyle(styleID); ok {
		if !isCJKString(text) && st.Type.MainFontLatin != "" {
			return st.Type.MainFontLatin
		}
		if st.Type.MainFont != "" {
			return st.Type.MainFont
		}
	}
	return "auto"
}

func resolveMPSubFont(styleID string, d DesignSchema) string {
	f := strings.TrimSpace(d.Subtitle.Font)
	if f != "" && !strings.EqualFold(f, "auto") {
		return f
	}
	if st, ok := NormalizeFBZStyle(styleID); ok && st.Type.SubFont != "" {
		return st.Type.SubFont
	}
	return "intersemi"
}

// mpAppliedTypeSpec applies MP settings overrides onto the style's 1080p TypeSpec (catalog.py apply_overrides).
func mpAppliedTypeSpec(styleID string, d DesignSchema, s float64) (mainSize, subSize, gap, subLineGap, mainTrackRatio, mainTrackLatinRatio, subTrackRatio float64) {
	st, ok := NormalizeFBZStyle(styleID)
	if !ok {
		st = StyleInfoByIndex(1)
	}
	ts := st.Type
	scale := d.TitleScale
	if scale <= 0 {
		scale = 1.0
	}
	mBase := ts.MainSize
	if d.ZhFontSize != nil && *d.ZhFontSize > 0 {
		mBase = *d.ZhFontSize
	} else if def := DefaultDesign(); d.Title.Size > 0 && d.Title.Size != def.Title.Size {
		mBase = ts.MainSize * clampFloat(float64(d.Title.Size)/float64(max(def.Title.Size, 1)), 0.45, 1.8)
	}
	sBase := ts.SubSize
	if d.EnFontSize != nil && *d.EnFontSize > 0 {
		sBase = *d.EnFontSize
	} else if def := DefaultDesign(); d.Subtitle.Size > 0 && d.Subtitle.Size != def.Subtitle.Size {
		sBase = ts.SubSize * clampFloat(float64(d.Subtitle.Size)/float64(max(def.Subtitle.Size, 1)), 0.50, 1.8)
	}
	spBase := ts.Spacing
	if d.TitleSpacing != nil && *d.TitleSpacing >= 0 {
		spBase = *d.TitleSpacing
	}
	lineGapBase := ts.SubLineGap
	if d.EnLineSpacing != nil && *d.EnLineSpacing >= 0 {
		lineGapBase = *d.EnLineSpacing
	}
	mTrack := ts.MainTracking
	mTrackLatin := ts.MainTrackingLatin
	if d.ZhLetterSpacing != nil {
		r := *d.ZhLetterSpacing / 100.0
		mTrack = r
		mTrackLatin = r
	}
	sTrack := ts.SubTracking
	if d.EnLetterSpacing != nil {
		sTrack = *d.EnLetterSpacing / 100.0
	}
	return mBase * scale * s, sBase * scale * s, spBase * scale * s, lineGapBase * scale * s, mTrack, mTrackLatin, sTrack
}

func mpMainSubSizes(styleID string, d DesignSchema, s float64) (float64, float64, float64) {
	m, sb, g, _, _, _, _ := mpAppliedTypeSpec(styleID, d, s)
	return m, sb, g
}

func scaleMPRadius(mpRad float64, userPosterRadius int) int {
	defRad := float64(DefaultDesign().Posters.Radius) // 20
	if defRad <= 0 {
		defRad = 20
	}
	ratio := clampFloat(float64(userPosterRadius)/defRad, 0.0, 2.5)
	return max(int(math.Round(mpRad*ratio)), 0)
}

func makeScrimLayer(w, h int, col color.NRGBA, alphaFn func(nx, ny float64) float64) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	fw := float64(max(w-1, 1))
	fh := float64(max(h-1, 1))
	for y := 0; y < h; y++ {
		ny := float64(y) / fh
		row := y * out.Stride
		for x := 0; x < w; x++ {
			a := clampFloat(alphaFn(float64(x)/fw, ny), 0, 1)
			if a <= 0.002 {
				continue
			}
			o := row + x*4
			out.Pix[o+0] = clampUint8(float64(col.R) * a)
			out.Pix[o+1] = clampUint8(float64(col.G) * a)
			out.Pix[o+2] = clampUint8(float64(col.B) * a)
			out.Pix[o+3] = clampUint8(255.0 * a)
		}
	}
	return out
}

func applyRoundedMaskToPremulLayer(layer *image.RGBA, radius int) {
	if layer == nil || radius <= 0 {
		return
	}
	w, h := layer.Bounds().Dx(), layer.Bounds().Dy()
	r := float64(min(radius, min(w/2, h/2)))
	cx, cy := float64(w)/2.0, float64(h)/2.0
	hw, hh := float64(w)/2.0-r, float64(h)/2.0-r
	for y := 0; y < h; y++ {
		dy := math.Abs(float64(y)+0.5-cy) - hh
		row := y * layer.Stride
		for x := 0; x < w; x++ {
			dx := math.Abs(float64(x)+0.5-cx) - hw
			sdf := math.Hypot(math.Max(dx, 0), math.Max(dy, 0)) + math.Min(math.Max(dx, dy), 0) - r
			cov := clampFloat(0.5-sdf, 0, 1)
			if cov >= 0.999 {
				continue
			}
			o := row + x*4
			if cov <= 0 {
				layer.Pix[o+0] = 0
				layer.Pix[o+1] = 0
				layer.Pix[o+2] = 0
				layer.Pix[o+3] = 0
				continue
			}
			layer.Pix[o+0] = clampUint8(float64(layer.Pix[o+0]) * cov)
			layer.Pix[o+1] = clampUint8(float64(layer.Pix[o+1]) * cov)
			layer.Pix[o+2] = clampUint8(float64(layer.Pix[o+2]) * cov)
			layer.Pix[o+3] = clampUint8(float64(layer.Pix[o+3]) * cov)
		}
	}
}

type mpTitleBlockOpts struct {
	StyleID     string
	MaxWidth    float64
	SubStyle    string // "tag", "text", "none"
	Button      bool
	MainFill    color.NRGBA
	SubFill     color.NRGBA
	Align       string // "left", "center"
	ShadowAlpha float64
}

func isCJKString(text string) bool {
	for _, r := range text {
		if r >= 0x2E80 {
			return true
		}
	}
	return false
}

// splitTitleLines ports mp_ref/typography.py split_title: splits on balanced
// word boundaries when spaces exist, or at midpoint rune index for CJK strings.
func splitTitleLines(text string) []string {
	words := strings.Fields(text)
	if len(words) > 1 {
		bestA, bestB := words[0], strings.Join(words[1:], " ")
		bestGap := absInt(len([]rune(bestA)) - len([]rune(bestB)))
		for i := 2; i < len(words); i++ {
			a := strings.Join(words[:i], " ")
			b := strings.Join(words[i:], " ")
			gap := absInt(len([]rune(a)) - len([]rune(b)))
			if gap < bestGap {
				bestA, bestB, bestGap = a, b, gap
			}
		}
		return []string{bestA, bestB}
	}
	runes := []rune(text)
	if len(runes) <= 1 {
		return []string{text}
	}
	mid := (len(runes) + 1) / 2
	return []string{string(runes[:mid]), string(runes[mid:])}
}

// fitMainTitleLines ports mp_ref/typography.py TitleLayout._fit_main: shrinks
// single-line title down to MAIN_MIN_SCALE (0.56) first, then wraps into 2
// balanced lines at 0.80x and shrinks if needed so titles never clip or overflow.
func fitMainTitleLines(fm *FontManager, text, fontKey string, baseSize, maxWidth float64, weight int, spacing float64) ([]string, float64, float64) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, baseSize, spacing
	}
	if fm == nil || maxWidth <= 40 {
		return []string{text}, baseSize, spacing
	}
	const minScale = 0.56
	measure := func(lines []string, sz, sp float64) float64 {
		widest := 0.0
		for _, ln := range lines {
			w := fm.MeasureTextWidth(ln, textDrawOptions{
				FontKey:       fontKey,
				Size:          sz,
				Weight:        weight,
				LetterSpacing: sp,
			})
			if w > widest {
				widest = w
			}
		}
		return widest
	}

	cur := baseSize
	for cur > baseSize*minScale {
		prog := (baseSize - cur) / (baseSize * (1.0 - minScale))
		sp := spacing
		if sp > 0 {
			sp = spacing * (1.0 - 0.8*prog)
		}
		if measure([]string{text}, cur, sp) <= maxWidth {
			return []string{text}, cur, sp
		}
		cur *= 0.95
	}

	// Single non-CJK word cannot be broken across lines: keep shrinking.
	if !strings.Contains(text, " ") && !isCJKString(text) {
		for cur > 8 {
			if measure([]string{text}, cur, spacing) <= maxWidth {
				return []string{text}, cur, spacing
			}
			cur *= 0.95
		}
		return []string{text}, math.Max(cur, 8), spacing
	}

	lines := splitTitleLines(text)
	cur = baseSize * 0.80
	for cur > 8 {
		if measure(lines, cur, spacing) <= maxWidth {
			return lines, cur, spacing
		}
		cur *= 0.95
	}
	return lines, math.Max(cur, 8), spacing
}

// renderMPTitleBlock pre-renders a transparent premultiplied title + play-chip /
// outline-tag / subtitle block matching MoviePilot's Cover.title_block().
func renderMPTitleBlock(
	fm *FontManager,
	d DesignSchema,
	s float64,
	title, subtitle, badgeText string,
	opts mpTitleBlockOpts,
) (*image.RGBA, int, int, int) {
	margin := max(int(math.Round(60.0*s)), 12)
	titleVisible := d.Title.Visible == nil || *d.Title.Visible
	subVisible := (d.Subtitle.Visible == nil || *d.Subtitle.Visible) && strings.TrimSpace(subtitle) != ""
	badgeVisible := (d.Badge.Visible == nil || *d.Badge.Visible) && strings.TrimSpace(badgeText) != "" && !strings.EqualFold(strings.TrimSpace(badgeText), "MEDIAHUB")

	mainSize, subSize, gap, subLineGap, mainTrackRatio, mainTrackLatinRatio, subTrackRatio := mpAppliedTypeSpec(opts.StyleID, d, s)
	titleFont := resolveMPTitleFont(opts.StyleID, d, title)
	if customKey := fm.RegisterLocalFontPath(d.ZhFontCustom); customKey != "" {
		titleFont = customKey
	}
	subFont := resolveMPSubFont(opts.StyleID, d)
	if customKey := fm.RegisterLocalFontPath(d.EnFontCustom); customKey != "" {
		subFont = customKey
	}
	titleWeight := d.Title.Weight
	if titleWeight <= 0 {
		titleWeight = 800
	}
	shadowAlpha := opts.ShadowAlpha
	if d.Title.Shadow >= 0 && math.Abs(d.Title.Shadow-DefaultDesign().Title.Shadow) > 0.02 {
		shadowAlpha = d.Title.Shadow
	}

	// Auto-shrink then wrap main title up to 2 lines (typography.py).
	var mainLines []string
	effMainSize := mainSize
	trackRatio := mainTrackLatinRatio
	if isCJKString(title) {
		trackRatio = mainTrackRatio
		if trackRatio > 0 {
			nRunes := len([]rune(strings.ReplaceAll(title, " ", "")))
			if nRunes == 2 {
				trackRatio *= 1.5
			} else if nRunes == 3 {
				trackRatio *= 1.15
			}
		}
	}
	effMainSpacing := trackRatio * mainSize
	subTrackingPx := subTrackRatio * subSize
	mainH := 0.0
	lineStep := 0.0
	if titleVisible && strings.TrimSpace(title) != "" {
		mainLines, effMainSize, effMainSpacing = fitMainTitleLines(fm, title, titleFont, mainSize, opts.MaxWidth, titleWeight, effMainSpacing)
		lineStep = effMainSize * 1.08
		if len(mainLines) > 0 {
			mainH = effMainSize*0.92 + float64(len(mainLines)-1)*lineStep
		}
	}

	// Build secondary row items (play_chip + outline tag or plain subtitle text).
	tagText := ""
	if opts.SubStyle == "tag" {
		if subVisible {
			tagText = subtitle
		} else if badgeVisible {
			tagText = badgeText
		}
	}
	plainSub := ""
	if opts.SubStyle == "text" {
		if subVisible {
			plainSub = subtitle
		} else if badgeVisible {
			plainSub = badgeText
		}
	}

	chipH := max(int(math.Round(subSize*1.72)), 14)
	tagW, tagH := 0, 0
	padX, padY := subSize*0.52, subSize*0.36
	if tagText != "" {
		sw := float64(len([]rune(tagText))) * subSize * 0.6
		if fm != nil {
			sw = fm.MeasureTextWidth(tagText, textDrawOptions{
				FontKey:       subFont,
				Size:          subSize,
				Weight:        600,
				LetterSpacing: subTrackingPx,
			})
		}
		maxTagText := math.Max(opts.MaxWidth*0.72, 40)
		if sw > maxTagText {
			sw = maxTagText
		}
		tagW = max(int(math.Ceil(sw+padX*2)), 24)
		tagH = max(int(math.Ceil(subSize*0.95+padY*2)), 16)
		chipH = tagH
	}
	chipW := int(math.Round(float64(chipH) * 1.5))

	// Optional extra compact badge chip when both subtitle and real count/custom badge exist.
	extraBadge := ""
	if opts.SubStyle == "tag" && subVisible && badgeVisible {
		extraBadge = badgeText
	}
	badgeW, badgeH := 0, 0
	if extraBadge != "" {
		bw := float64(len([]rune(extraBadge))) * subSize * 0.55
		if fm != nil {
			bw = fm.MeasureTextWidth(extraBadge, textDrawOptions{
				FontKey: d.Badge.Font,
				Size:    subSize * 0.84,
				Weight:  700,
			})
		}
		badgeW = max(int(math.Ceil(bw+padX*1.6)), 20)
		badgeH = tagH
	}

	rowH := 0.0
	if opts.Button {
		rowH = math.Max(rowH, float64(chipH))
	}
	if tagH > 0 {
		rowH = math.Max(rowH, float64(tagH))
	}
	if plainSub != "" {
		rowH = math.Max(rowH, subSize*1.05)
	}

	inkH := mainH
	if rowH > 0 {
		if mainH > 0 {
			inkH += gap
		}
		inkH += rowH
	}

	layerW := max(int(math.Ceil(opts.MaxWidth))+margin*2, margin*2+64)
	layerH := max(int(math.Ceil(inkH))+margin*2+12, margin*2+24)
	layer := image.NewRGBA(image.Rect(0, 0, layerW, layerH))

	// Draw main title lines onto transparent RGBA.
	if len(mainLines) > 0 && fm != nil {
		tx := float64(margin)
		if opts.Align == "center" {
			tx = float64(layerW) / 2.0
		}
		firstBase := float64(margin) + effMainSize*0.82
		for li, line := range mainLines {
			fm.DrawText(layer, line, tx, firstBase+float64(li)*lineStep, textDrawOptions{
				FontKey:       titleFont,
				Size:          effMainSize,
				Color:         opts.MainFill,
				Weight:        titleWeight,
				LetterSpacing: effMainSpacing,
				ShadowAlpha:   shadowAlpha,
				Align:         opts.Align,
				MaxWidth:      opts.MaxWidth,
			})
		}
	}

	rowY := float64(margin) + mainH
	if mainH > 0 {
		rowY += gap
	}
	itemGap := math.Max(18.0*s, 6.0)

	if opts.Button || tagW > 0 {
		totalItemsW := 0.0
		nItems := 0
		if opts.Button {
			totalItemsW += float64(chipW)
			nItems++
		}
		if tagW > 0 {
			if nItems > 0 {
				totalItemsW += itemGap
			}
			totalItemsW += float64(tagW)
			nItems++
		}
		if badgeW > 0 && totalItemsW+itemGap+float64(badgeW) <= opts.MaxWidth {
			if nItems > 0 {
				totalItemsW += itemGap
			}
			totalItemsW += float64(badgeW)
			nItems++
		} else {
			badgeW = 0
		}

		cursor := float64(margin)
		if opts.Align == "center" {
			cursor = (float64(layerW) - totalItemsW) / 2.0
		}
		if opts.Button {
			cy := int(math.Round(rowY + (rowH-float64(chipH))/2.0))
			DrawPlayChip(layer, int(math.Round(cursor)), cy, chipW, chipH, mpGhostWhite, mpCard)
			cursor += float64(chipW) + itemGap
		}
		if tagW > 0 {
			ty := int(math.Round(rowY + (rowH-float64(tagH))/2.0))
			tx := int(math.Round(cursor))
			tagRad := max(int(math.Round(float64(tagH)*0.26)), 2)
			borderCol := opts.SubFill
			borderCol.A = 215
			bLayer := BorderLayer(tagW, tagH, tagRad, borderCol, math.Max(1.0, 3.0*s))
			CompositeOverAt(layer, bLayer, tx, ty, 1.0)
			if fm != nil {
				fm.DrawText(layer, tagText, float64(tx)+float64(tagW)/2.0, float64(ty)+float64(tagH)*0.68, textDrawOptions{
					FontKey:       subFont,
					Size:          subSize,
					Color:         opts.SubFill,
					Weight:        600,
					LetterSpacing: subTrackingPx,
					Align:         "center",
					MaxWidth:      float64(tagW) - padX*1.6,
				})
			}
			cursor += float64(tagW) + itemGap
		}
		if badgeW > 0 {
			by := int(math.Round(rowY + (rowH-float64(badgeH))/2.0))
			bx := int(math.Round(cursor))
			bRad := max(int(math.Round(float64(badgeH)*0.26)), 2)
			bgCol := ParseHexColor(d.Badge.BgColor, mpMint)
			bgCol.A = 200
			bLayer := BorderLayer(badgeW, badgeH, bRad, bgCol, math.Max(1.0, 2.4*s))
			CompositeOverAt(layer, bLayer, bx, by, 1.0)
			if fm != nil {
				fm.DrawText(layer, extraBadge, float64(bx)+float64(badgeW)/2.0, float64(by)+float64(badgeH)*0.67, textDrawOptions{
					FontKey:  d.Badge.Font,
					Size:     subSize * 0.84,
					Color:    mpGhostWhite,
					Weight:   700,
					Align:    "center",
					MaxWidth: float64(badgeW) - padX*1.2,
				})
			}
		}
	} else if plainSub != "" && fm != nil {
		tx := float64(margin)
		if opts.Align == "center" {
			tx = float64(layerW) / 2.0
		}
		subLines := []string{plainSub}
		if fm.MeasureTextWidth(plainSub, textDrawOptions{FontKey: subFont, Size: subSize, Weight: 600, LetterSpacing: subTrackingPx}) > opts.MaxWidth && strings.Contains(plainSub, " ") {
			subLines = splitTitleLines(plainSub)
		}
		subStep := subSize*1.06 + subLineGap
		for si, sl := range subLines {
			fm.DrawText(layer, sl, tx, rowY+subSize*0.85+float64(si)*subStep, textDrawOptions{
				FontKey:       subFont,
				Size:          subSize,
				Color:         opts.SubFill,
				Weight:        600,
				LetterSpacing: subTrackingPx,
				ShadowAlpha:   shadowAlpha * 0.8,
				Align:         opts.Align,
				MaxWidth:      opts.MaxWidth,
			})
		}
	}

	// Find rightmost non-empty ink column for clamping (used by Gallery).
	inkRight := margin + 1
	for y := 0; y < layerH; y++ {
		row := y * layer.Stride
		for x := layerW - 1; x >= inkRight; x-- {
			if layer.Pix[row+x*4+3] > 8 {
				inkRight = x + 1
				break
			}
		}
	}
	return layer, margin, int(math.Round(inkH)), inkRight
}

// ---------------------------------------------------------------- Frame Cache & Precomputation

type fbzFrameCache struct {
	// Exported/test-inspected crop slices (kept compatible with existing cache tests).
	fullHero     []*image.RGBA
	blurBackdrop []*image.RGBA
	cardCrops    []*image.RGBA
	thumbCrops   []*image.RGBA
	trailerHero  []*image.RGBA

	// Style-specific precomputed layers & geometry.
	layersOnce sync.Once
	tint       color.NRGBA
	baseColor  color.NRGBA
	accent     color.NRGBA
	colorRatio float64
	overlay    *image.RGBA
	shade      *image.RGBA

	// Style 1: Prologue (Gallery)
	prologueActiveW int
	prologueRestW   float64
	prologueDim     []*image.RGBA
	prologueFocusX  []float64
	titleBlock      *image.RGBA
	titleMargin     int
	titleInkH       int
	titleRight      int
	titleBlockY     int
	titlePad        int

	// Style 2: IMAX (Titan)
	imaxCardX   int
	imaxCardY   int
	imaxCardW   int
	imaxCardH   int
	imaxCardRad int

	// Style 3: 404 (NotFound)
	nfBeatCount int
	nfBox       image.Rectangle
	nfAlpha     []float32 // len = w*h, 0..1
	nfBase      *image.RGBA
	nfWhite     *image.RGBA
	nfFills     []*image.RGBA
	nfHolds     []*image.RGBA

	// Style 4: Trailer
	trWindowMask *image.Alpha
	trBarMask    *image.Alpha
	trBandMasks  []*image.Alpha
	trWindowAt   image.Point
	trBarAt      image.Point
	trSkewRatio  float64
	trBars       []*image.RGBA
	trBottom     int
	trTickLeft   float64
	trTickPad    float64
	trTickStep   float64
	trTickIdleW  float64
	trTickActW   float64
	trTickH      float64
	trTickIdleH  float64
	trCounters   []*image.RGBA
	trCounterAt  image.Point

	// Style 5: Surround
	surRadius float64
	surFocal  float64
	surStep   float64
	surGround *image.RGBA

	// Style 6: Depth
	depFrontW      int
	depFrontH      int
	depCenterX     float64
	depCenterY     float64
	depFrontShadow *image.RGBA

	// Style 7: Detail
	detHeroX    int
	detHeroY    int
	detHeroW    int
	detHeroH    int
	detHeroRad  int
	detBadge    *image.RGBA
	detBadgeX   int
	detBadgeY   int
	detThumbX   int
	detThumbY   int
	detThumbW   int
	detThumbH   int
	detThumbGap int
	detThumbRad int

	// Style 8: Fan
	fanPosterW int
	fanPosterH int
	fanOrbit   float64
	fanPivotX  float64
	fanPivotY  float64
	fanShadow  *image.RGBA
}

func newFBZFrameCache(spec FBZStyleSpec, d DesignSchema, w, h int, posters []*image.RGBA, frameCount int, hasCustomBg bool) *fbzFrameCache {
	c := &fbzFrameCache{}
	s := float64(h) / float64(DefaultCanvasHeight)
	n := len(posters)
	if n == 0 {
		return c
	}
	styleAccent := ParseHexColor(spec.Accent, mpMint)
	accentMode := d.ColorMode
	customAccent := d.AccentColor
	configAccent := d.ConfigAccentColor
	c.accent, c.tint = ExtractDominantTintAndAccentWithConfig(posters[0], styleAccent, accentMode, customAccent, configAccent)
	c.colorRatio = 0.8
	if d.ColorRatio != nil {
		c.colorRatio = clampFloat(*d.ColorRatio, 0, 1)
	}
	c.baseColor = resolveMPBaseColor(c.tint, c.colorRatio)

	blurSetting := 50.0
	if d.BlurSize != nil {
		blurSetting = *d.BlurSize
	} else if d.Background.Blur > 0 {
		blurSetting = float64(d.Background.Blur)
	}
	blurRad := 0
	if blurSetting > 0 {
		blurRad = max(int(math.Round(blurSetting*0.9*s)), 1)
	}
	bgBright := clampFloat(d.Background.Brightness, 0.25, 1.8)

	switch spec.ID {
	case "fbz_prologue":
		const strips = 6
		activeW := max(int(float64(w)*0.34), 32)
		c.prologueActiveW = activeW
		c.prologueRestW = float64(w-activeW) / float64(strips-1)
		c.cardCrops = make([]*image.RGBA, strips)
		c.prologueDim = make([]*image.RGBA, strips)
		c.prologueFocusX = make([]float64, strips)
		for i := 0; i < strips; i++ {
			crop, fx := SmartFrameForBox(posters[i%n], activeW, h, true)
			AdjustContrast(crop, 1.04)
			c.cardCrops[i] = crop
			c.prologueFocusX[i] = fx * float64(activeW)
			dim := ToRGBA(crop)
			AdjustBrightness(dim, 0.84)
			c.prologueDim[i] = dim
		}

	case "fbz_imax":
		cardW := max(int(float64(w)*0.20), 24)
		cardH := max(int(float64(h)*0.235), 18)
		c.imaxCardW = cardW
		c.imaxCardH = cardH
		c.imaxCardX = w - int(float64(w)*0.036) - cardW
		c.imaxCardY = h - int(float64(h)*0.075) - cardH
		c.imaxCardRad = scaleMPRadius(32.0*s, d.Posters.Radius)
		if !hasCustomBg {
			c.fullHero = make([]*image.RGBA, n)
		}
		c.cardCrops = make([]*image.RGBA, n)
		buildCard := func(p *image.RGBA) *image.RGBA {
			card, _ := SmartFrameForBox(p, cardW, cardH, false)
			AdjustBrightness(card, 0.86)
			badgeD := float64(cardH) * 0.30
			inset := float64(cardH) * 0.07
			DrawPlayBadge(card, float64(cardW)-badgeD/2.0-inset, float64(cardH)-badgeD/2.0-inset, badgeD,
				color.NRGBA{255, 255, 255, 235}, color.NRGBA{255, 255, 255, 42})
			bLayer := BorderLayer(cardW, cardH, c.imaxCardRad, color.NRGBA{255, 255, 255, 80}, math.Max(1.0, 2.0*s))
			CompositeOverAt(card, bLayer, 0, 0, 1.0)
			return card
		}
		if frameCount <= 1 {
			if !hasCustomBg {
				hero, _ := SmartFrameForBoxAnchor(posters[0], w, h, 0.57, false)
				AdjustContrast(hero, 1.05)
				AdjustBrightness(hero, bgBright)
				c.fullHero[0] = hero
			}
			nextIdx := 1 % n
			c.cardCrops[nextIdx] = buildCard(posters[nextIdx])
		} else {
			for i, p := range posters {
				if !hasCustomBg {
					hero, _ := SmartFrameForBoxAnchor(p, w, h, 0.57, false)
					AdjustContrast(hero, 1.05)
					AdjustBrightness(hero, bgBright)
					c.fullHero[i] = hero
				}
				c.cardCrops[i] = buildCard(p)
			}
		}

	case "fbz_404":
		c.nfBeatCount = max(1, min(4, n))
		c.fullHero = make([]*image.RGBA, c.nfBeatCount)
		for i := 0; i < c.nfBeatCount; i++ {
			if frameCount <= 1 && i > 0 {
				continue
			}
			hero, _ := SmartFrameForBox(posters[i%n], w, h, true)
			AdjustContrast(hero, 1.05)
			c.fullHero[i] = hero
		}

	case "fbz_trailer":
		top := int(float64(h) * 0.075)
		bottom := int(float64(h) * 0.925)
		skew := float64(w) * 0.098
		left := float64(w) * 0.492
		right := float64(w) * 0.872
		barLeft := right + float64(w)*0.022
		barRight := right + float64(w)*0.060

		c.trBottom = bottom
		c.trSkewRatio = skew / float64(max(bottom-top, 1))
		c.trWindowAt = image.Pt(int(left-skew), top)
		winW := max(int(right-left+skew)+1, 16)
		winH := max(bottom-top, 16)
		c.trBarAt = image.Pt(int(barLeft-skew), top)
		barW := max(int(barRight-barLeft+skew)+1, 8)
		barH := winH

		c.trWindowMask = FillPolygonMask(w, h, [][2]float64{
			{left, float64(top)}, {right, float64(top)}, {right - skew, float64(bottom)}, {left - skew, float64(bottom)},
		}, 3)
		c.trBarMask = FillPolygonMask(w, h, [][2]float64{
			{barLeft, float64(top)}, {barRight, float64(top)}, {barRight - skew, float64(bottom)}, {barLeft - skew, float64(bottom)},
		}, 3)
		const bands = 5
		c.trBandMasks = make([]*image.Alpha, bands)
		for b := 0; b < bands; b++ {
			xA := left + (right-left)*float64(b)/float64(bands)
			xB := left + (right-left)*float64(b+1)/float64(bands)
			c.trBandMasks[b] = FillPolygonMask(w, h, [][2]float64{
				{xA, float64(top)}, {xB, float64(top)}, {xB - skew, float64(bottom)}, {xA - skew, float64(bottom)},
			}, 2)
		}

		c.trailerHero = make([]*image.RGBA, n)
		c.trBars = make([]*image.RGBA, n)
		if !hasCustomBg {
			c.blurBackdrop = make([]*image.RGBA, n)
		}
		for i, p := range posters {
			if frameCount <= 1 && i != 0 && i != (1%n) {
				continue
			}
			if frameCount > 1 || i == 0 {
				win, _ := SmartFrameForBox(p, winW, winH, true)
				AdjustContrast(win, 1.05)
				c.trailerHero[i] = win
				if !hasCustomBg {
					bg := FastBlur(SmartCrop(p, w, h, false), blurRad)
					AdjustBrightness(bg, 0.36*bgBright)
					c.blurBackdrop[i] = bg
				}
			}
			if frameCount > 1 || i == (1%n) {
				bar, _ := SmartFrameForBox(p, barW, barH, true)
				c.trBars[i] = bar
			}
		}

	case "fbz_surround":
		cardW := max(int(float64(w)*0.415), 32)
		cardH := max(int(float64(h)*0.87), 32)
		rad := scaleMPRadius(26.0*s, d.Posters.Radius)
		c.surRadius = float64(w) * 0.62
		c.surFocal = float64(w) * 0.98
		c.surStep = (float64(cardW) + float64(w)*0.022) / c.surRadius
		c.cardCrops = make([]*image.RGBA, n)
		for i, p := range posters {
			crop, _ := SmartFrameForBox(p, cardW, cardH, true)
			AdjustContrast(crop, 1.05)
			c.cardCrops[i] = RoundCardImage(crop, rad, 1.0)
		}
		gc := lerpColor(color.NRGBA{6, 6, 8, 255}, c.tint, 0.04*c.colorRatio)
		c.surGround = image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(c.surGround, c.surGround.Bounds(), image.NewUniform(gc), image.Point{}, draw.Src)

	case "fbz_depth":
		frontW := max(int(float64(w)*0.70), 48)
		frontH := max(int(float64(h)*0.72), 36)
		c.depFrontW = frontW
		c.depFrontH = frontH
		c.depCenterX = float64(w) / 2.0
		c.depCenterY = float64(h) * 0.595
		rad := scaleMPRadius(38.0*s, d.Posters.Radius)
		bLayer := BorderLayer(frontW, frontH, rad, color.NRGBA{255, 255, 255, 44}, math.Max(1.0, 2.0*s))
		c.cardCrops = make([]*image.RGBA, n)
		if !hasCustomBg {
			c.blurBackdrop = make([]*image.RGBA, n)
		}
		for i, p := range posters {
			crop, _ := SmartFrameForBox(p, frontW, frontH, false)
			AdjustContrast(crop, 1.05)
			CompositeOverAt(crop, bLayer, 0, 0, 1.0)
			c.cardCrops[i] = RoundCardImage(crop, rad, 1.0)
			if !hasCustomBg && (frameCount > 1 || i == 0) {
				bg := FastBlur(SmartCrop(p, w, h, false), blurRad)
				AdjustBrightness(bg, 0.34*bgBright)
				c.blurBackdrop[i] = bg
			}
		}

	case "fbz_detail":
		c.detHeroX = int(float64(w) * 0.046)
		c.detHeroY = int(float64(h) * 0.085)
		c.detHeroW = max(int(float64(w)*0.50), 48)
		c.detHeroH = max(int(float64(h)*0.585), 36)
		c.detHeroRad = scaleMPRadius(36.0*s, d.Posters.Radius)

		c.detThumbGap = max(int(float64(w)*0.0125), 4)
		c.detThumbW = max(int((float64(w)-float64(c.detHeroX)*2.0-float64(c.detThumbGap)*3.0)/4.0), 16)
		c.detThumbH = max(int(float64(h)*0.235), 16)
		c.detThumbY = int(float64(h) * 0.715)
		c.detThumbX = c.detHeroX
		c.detThumbRad = scaleMPRadius(22.0*s, d.Posters.Radius)

		if !hasCustomBg {
			c.blurBackdrop = make([]*image.RGBA, n)
		}
		c.cardCrops = make([]*image.RGBA, n)
		c.thumbCrops = make([]*image.RGBA, n)
		for i, p := range posters {
			th, _ := SmartFrameForBox(p, c.detThumbW, c.detThumbH, false)
			AdjustBrightness(th, 0.86)
			c.thumbCrops[i] = RoundCardImage(th, c.detThumbRad, 1.0)
			if frameCount <= 1 && i != 0 {
				continue
			}
			if !hasCustomBg {
				bg := FastBlur(SmartCrop(p, w, h, false), blurRad)
				AdjustBrightness(bg, 0.32*bgBright)
				c.blurBackdrop[i] = bg
			}
			hero, _ := SmartFrameForBox(p, c.detHeroW, c.detHeroH, false)
			AdjustContrast(hero, 1.05)
			c.cardCrops[i] = hero
		}

	default: // fbz_fan
		posterH := max(int(float64(h)*0.65), 40)
		posterW := max(int(float64(posterH)*0.68), 28)
		c.fanPosterW = posterW
		c.fanPosterH = posterH
		c.fanOrbit = float64(h) * 1.42
		c.fanPivotX = float64(w) / 2.0
		c.fanPivotY = float64(h)*0.65 + c.fanOrbit
		rad := scaleMPRadius(30.0*s, d.Posters.Radius)
		bLayer := BorderLayer(posterW, posterH, rad, color.NRGBA{255, 255, 255, 60}, math.Max(1.0, 2.5*s))
		c.cardCrops = make([]*image.RGBA, n)
		if !hasCustomBg {
			c.blurBackdrop = make([]*image.RGBA, n)
		}
		for i, p := range posters {
			crop := SmartCrop(p, posterW, posterH, false)
			AdjustContrast(crop, 1.05)
			CompositeOverAt(crop, bLayer, 0, 0, 1.0)
			c.cardCrops[i] = RoundCardImage(crop, rad, 1.0)
			if !hasCustomBg && (frameCount > 1 || i == 0) {
				bg := FastBlur(SmartCrop(p, w, h, false), blurRad)
				AdjustBrightness(bg, 0.30*bgBright)
				c.blurBackdrop[i] = bg
			}
		}
		if len(c.cardCrops) > 0 && c.cardCrops[0] != nil {
			sh := image.NewRGBA(c.cardCrops[0].Bounds())
			rp := c.cardCrops[0].Pix
			sp := sh.Pix
			for i := 0; i < len(rp); i += 4 {
				sp[i+3] = uint8((uint32(rp[i+3]) * 112) >> 8)
			}
			c.fanShadow = sh
		}
	}
	return c
}

// ensureLayers precomputes typography, scrims, shadows, and masks once per render
// so concurrent renderFBZFrame goroutines stay 100% read-only and race-free.
func (c *fbzFrameCache) ensureLayers(
	fm *FontManager,
	spec FBZStyleSpec,
	d DesignSchema,
	w, h int,
	title, subtitle, badgeText string,
	bgImg *image.RGBA,
	posters []*image.RGBA,
) {
	c.layersOnce.Do(func() {
		s := float64(h) / float64(DefaultCanvasHeight)
		offsetYPx := int(math.Round(float64(d.TitleOffsetY) * s))
		titleCol := resolveMPTitleColor(d)
		subWhite := resolveMPSubColor(d, mpGhostWhite)
		subSilver := resolveMPSubColor(d, mpSilver)
		subAccent := resolveMPSubColor(d, c.accent)
		scrimStrength := 0.72 + 0.35*c.colorRatio
		if math.Abs(d.Overlay.Opacity-DefaultDesign().Overlay.Opacity) > 0.02 {
			scrimStrength = clampFloat(d.Overlay.Opacity/math.Max(DefaultDesign().Overlay.Opacity, 0.1), 0.15, 1.5)
		}

		switch spec.ID {
		case "fbz_prologue":
			c.overlay = makeScrimLayer(w, h, color.NRGBA{4, 4, 6, 255}, func(_, ny float64) float64 {
				return mpSmooth((ny-0.40)/0.60) * 0.98 * scrimStrength
			})
			c.titleBlock, c.titleMargin, c.titleInkH, c.titleRight = renderMPTitleBlock(
				fm, d, s, title, subtitle, badgeText,
				mpTitleBlockOpts{
					StyleID: spec.ID, MaxWidth: float64(w) * 0.62, SubStyle: "tag",
					Button: true, MainFill: titleCol, SubFill: subWhite, Align: "left", ShadowAlpha: 0.45,
				},
			)
			c.titleBlockY = int(math.Round(float64(h)*0.925)) - c.titleInkH - c.titleMargin + offsetYPx
			c.titlePad = int(math.Round(float64(w) * 0.024))

		case "fbz_imax":
			c.overlay = makeScrimLayer(w, h, color.NRGBA{6, 6, 8, 255}, func(nx, ny float64) float64 {
				side := mpSmooth((0.62-nx)/0.62) * 0.72
				bottom := mpSmooth((ny-0.38)/0.62) * 0.92
				a := 1.0 - (1.0-side)*(1.0-bottom)
				return a * scrimStrength
			})
			ShadowLayerBox(c.overlay, c.imaxCardX, c.imaxCardY, c.imaxCardW, c.imaxCardH, c.imaxCardRad,
				26.0*s, 0.55, int(math.Round(10.0*s)))
			block, margin, inkH, _ := renderMPTitleBlock(
				fm, d, s, title, subtitle, badgeText,
				mpTitleBlockOpts{
					StyleID: spec.ID, MaxWidth: float64(w) * 0.68, SubStyle: "tag",
					Button: true, MainFill: titleCol, SubFill: subWhite, Align: "left", ShadowAlpha: 0.62,
				},
			)
			CompositeOverAt(c.overlay, block, int(math.Round(float64(w)*0.046))-margin,
				int(math.Round(float64(h)*0.915))-inkH-margin+offsetYPx, 1.0)

		case "fbz_404":
			c.prepareNotFoundLayers(fm, d, w, h, s, title, subtitle, badgeText, titleCol, subSilver, bgImg, posters)

		case "fbz_trailer":
			c.prepareTrailerLayers(fm, d, w, h, s, title, subtitle, badgeText, titleCol, scrimStrength, len(posters))

		case "fbz_surround":
			c.overlay = makeScrimLayer(w, h, color.NRGBA{4, 4, 6, 255}, func(_, ny float64) float64 {
				return mpSmooth((ny-0.46)/0.54) * 0.95 * scrimStrength
			})
			block, margin, inkH, _ := renderMPTitleBlock(
				fm, d, s, title, subtitle, badgeText,
				mpTitleBlockOpts{
					StyleID: spec.ID, MaxWidth: float64(w) * 0.74, SubStyle: "tag",
					Button: false, MainFill: titleCol, SubFill: subWhite, Align: "center", ShadowAlpha: 0.62,
				},
			)
			CompositeOverAt(c.overlay, block, int(math.Round(float64(w)*0.13))-margin,
				int(math.Round(float64(h)*0.925))-inkH-margin+offsetYPx, 1.0)

		case "fbz_depth":
			left := int(math.Round(c.depCenterX - float64(c.depFrontW)/2.0))
			top := int(math.Round(c.depCenterY - float64(c.depFrontH)/2.0))
			rad := scaleMPRadius(38.0*s, d.Posters.Radius)
			c.depFrontShadow = image.NewRGBA(image.Rect(0, 0, w, h))
			ShadowLayerBox(c.depFrontShadow, left, top, c.depFrontW, c.depFrontH, rad,
				30.0*s, 0.60, int(math.Round(12.0*s)))

			c.overlay = image.NewRGBA(image.Rect(0, 0, w, h))
			scrim := makeScrimLayer(c.depFrontW, c.depFrontH, color.NRGBA{4, 4, 6, 255}, func(_, ny float64) float64 {
				return mpSmooth((ny-0.30)/0.70) * 0.94 * scrimStrength
			})
			applyRoundedMaskToPremulLayer(scrim, rad)
			CompositeOverAt(c.overlay, scrim, left, top, 1.0)

			block, margin, inkH, _ := renderMPTitleBlock(
				fm, d, s, title, subtitle, badgeText,
				mpTitleBlockOpts{
					StyleID: spec.ID, MaxWidth: float64(c.depFrontW) * 0.86, SubStyle: "tag",
					Button: true, MainFill: titleCol, SubFill: subWhite, Align: "left", ShadowAlpha: 0.55,
				},
			)
			pad := float64(c.depFrontW) * 0.05
			CompositeOverAt(c.overlay, block, left+int(math.Round(pad))-margin,
				top+int(math.Round(float64(c.depFrontH)*0.92))-inkH-margin+offsetYPx, 1.0)

		case "fbz_detail":
			c.shade = makeScrimLayer(w, h, c.baseColor, func(_, ny float64) float64 {
				return (0.62 + mpSmooth((ny-0.45)/0.45)*0.36) * scrimStrength
			})
			c.overlay = image.NewRGBA(image.Rect(0, 0, w, h))
			ShadowLayerBox(c.overlay, c.detHeroX, c.detHeroY, c.detHeroW, c.detHeroH, c.detHeroRad,
				30.0*s, 0.55, int(math.Round(12.0*s)))

			badgeD := float64(c.detHeroH) * 0.17
			badgeSize := max(int(math.Ceil(badgeD))+4, 14)
			c.detBadge = image.NewRGBA(image.Rect(0, 0, badgeSize, badgeSize))
			DrawPlayBadge(c.detBadge, float64(badgeSize)/2.0, float64(badgeSize)/2.0, badgeD,
				color.NRGBA{255, 255, 255, 235}, color.NRGBA{0, 0, 0, 90})
			inset := int(math.Round(float64(c.detHeroH) * 0.05))
			c.detBadgeX = c.detHeroX + c.detHeroW - badgeSize - inset
			c.detBadgeY = c.detHeroY + c.detHeroH - badgeSize - inset

			textX := float64(w) * 0.588
			_, subSize, _ := mpMainSubSizes(spec.ID, d, s)
			block, margin, inkH, _ := renderMPTitleBlock(
				fm, d, s, title, subtitle, badgeText,
				mpTitleBlockOpts{
					StyleID: spec.ID, MaxWidth: float64(w) * 0.37, SubStyle: "text",
					Button: false, MainFill: titleCol, SubFill: subSilver, Align: "left", ShadowAlpha: 0.50,
				},
			)
			chipH := max(int(math.Round(subSize*1.72)), 18)
			chipW := max(int(math.Round(subSize*3.0)), 32)
			gapChip := int(math.Round(44.0 * s))
			totalH := inkH + gapChip + chipH
			top := float64(c.detHeroY) + (float64(c.detHeroH)-float64(totalH))/2.0 + float64(offsetYPx)
			CompositeOverAt(c.overlay, block, int(math.Round(textX))-margin, int(math.Round(top))-margin, 1.0)
			DrawPlayChip(c.overlay, int(math.Round(textX)), int(math.Round(top))+inkH+gapChip, chipW, chipH, mpGhostWhite, mpCard)

		default: // fbz_fan
			c.shade = makeScrimLayer(w, h, c.baseColor, func(_, ny float64) float64 {
				return (0.86 - ny*0.50) * scrimStrength
			})
			c.overlay = image.NewRGBA(image.Rect(0, 0, w, h))
			block, margin, _, _ := renderMPTitleBlock(
				fm, d, s, title, subtitle, badgeText,
				mpTitleBlockOpts{
					StyleID: spec.ID, MaxWidth: float64(w) * 0.80, SubStyle: "text",
					Button: false, MainFill: titleCol, SubFill: subAccent, Align: "center", ShadowAlpha: 0.62,
				},
			)
			CompositeOverAt(c.overlay, block, int(math.Round(float64(w)*0.10))-margin,
				int(math.Round(float64(h)*0.05))-margin+offsetYPx, 1.0)
		}
	})
}

func (c *fbzFrameCache) prepareNotFoundLayers(
	fm *FontManager,
	d DesignSchema,
	w, h int,
	s float64,
	title, subtitle, badgeText string,
	titleCol, subCol color.NRGBA,
	bgImg *image.RGBA,
	posters []*image.RGBA,
) {
	block, margin, inkH, _ := renderMPTitleBlock(
		fm, d, s, title, subtitle, badgeText,
		mpTitleBlockOpts{
			StyleID: "fbz_404", MaxWidth: float64(w) * 0.84, SubStyle: "text",
			Button: false, MainFill: titleCol, SubFill: subCol, Align: "center", ShadowAlpha: 0.0,
		},
	)

	// Render giant "404" glyph mask and scale to exact MP DIGIT_HEIGHT = 0.50*H (max width 0.86*W).
	rawW, rawH := max(w, 640), max(h, 360)
	var rawMask *image.RGBA
	if fm != nil {
		rawMask = fm.DrawTextMask(rawW, rawH, "404", float64(rawW)*0.5, float64(rawH)*0.76, textDrawOptions{
			FontKey:       "heavy",
			Size:          float64(rawH) * 0.62,
			Weight:        900,
			LetterSpacing: -float64(rawH) * 0.015,
			Align:         "center",
		})
	} else {
		rawMask = image.NewRGBA(image.Rect(0, 0, rawW, rawH))
	}
	minX, minY, maxX, maxY := rawW, rawH, 0, 0
	for y := 0; y < rawH; y++ {
		row := y * rawMask.Stride
		for x := 0; x < rawW; x++ {
			if rawMask.Pix[row+x*4+3] > 8 {
				if x < minX {
					minX = x
				}
				if x+1 > maxX {
					maxX = x + 1
				}
				if y < minY {
					minY = y
				}
				if y+1 > maxY {
					maxY = y + 1
				}
			}
		}
	}
	var tightDigits *image.RGBA
	if maxX > minX && maxY > minY {
		tightW := maxX - minX
		tightH := maxY - minY
		targetH := float64(h) * 0.50
		scale := targetH / float64(tightH)
		if float64(tightW)*scale > float64(w)*0.86 {
			scale = (float64(w) * 0.86) / float64(tightW)
		}
		dstW := max(int(math.Round(float64(tightW)*scale)), 32)
		dstH := max(int(math.Round(float64(tightH)*scale)), 24)
		tightDigits = image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		xdraw.BiLinear.Scale(tightDigits, tightDigits.Bounds(), rawMask, image.Rect(minX, minY, maxX, maxY), draw.Src, nil)
	} else {
		// Fallback solid block if font renderer produced empty mask.
		tightDigits = image.NewRGBA(image.Rect(0, 0, int(float64(w)*0.56), int(float64(h)*0.50)))
		draw.Draw(tightDigits, tightDigits.Bounds(), image.NewUniform(color.RGBA{255, 255, 255, 255}), image.Point{}, draw.Src)
	}

	digitW, digitH := tightDigits.Bounds().Dx(), tightDigits.Bounds().Dy()
	gap := float64(h) * 0.05
	top := (float64(h)-float64(digitH)-gap-float64(inkH))/2.0 + float64(d.TitleOffsetY)*s
	if top < float64(h)*0.04 {
		top = float64(h) * 0.04
	}
	x0 := int(math.Round((float64(w) - float64(digitW)) / 2.0))
	y0 := int(math.Round(top))
	c.nfBox = image.Rect(x0, y0, x0+digitW, y0+digitH)

	// Base image: baseColor (or darkened custom bgImg) + fixed centered title/subtitle.
	base := image.NewRGBA(image.Rect(0, 0, w, h))
	if bgImg != nil {
		draw.Draw(base, base.Bounds(), bgImg, image.Point{}, draw.Src)
		ApplyOverlayScrim(base, OverlayConfig{Color: "#09090C", Opacity: 0.72, Direction: "full", Vignette: 0.35})
	} else {
		draw.Draw(base, base.Bounds(), image.NewUniform(c.baseColor), image.Point{}, draw.Src)
	}
	CompositeOverAt(base, block, int(math.Round(float64(w)*0.08))-margin,
		int(math.Round(top+float64(digitH)+gap))-margin, 1.0)
	c.nfBase = base

	// Full-canvas float32 alpha mask for "404".
	c.nfAlpha = make([]float32, w*h)
	for dy := 0; dy < digitH; dy++ {
		py := y0 + dy
		if py < 0 || py >= h {
			continue
		}
		for dx := 0; dx < digitW; dx++ {
			px := x0 + dx
			if px < 0 || px >= w {
				continue
			}
			a := tightDigits.Pix[dy*tightDigits.Stride+dx*4+3]
			if a > 0 {
				c.nfAlpha[py*w+px] = float32(a) / 255.0
			}
		}
	}

	// Solid GhostWhite fill layer.
	c.nfWhite = image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(c.nfWhite, c.nfWhite.Bounds(), image.NewUniform(mpGhostWhite), image.Point{}, draw.Src)

	// Elliptical soft wash inside digit box (WASH_X=0.92, WASH_Y=1.50).
	wash := make([]float64, digitW*digitH)
	for dy := 0; dy < digitH; dy++ {
		ry := -1.0 + 2.0*float64(dy)/float64(max(digitH-1, 1))
		for dx := 0; dx < digitW; dx++ {
			rx := -1.0 + 2.0*float64(dx)/float64(max(digitW-1, 1))
			dist := math.Hypot(rx/0.92, ry/1.50)
			wash[dy*digitW+dx] = 1.0 - mpSmooth((dist-0.56)/0.44)
		}
	}

	n := len(posters)
	c.nfFills = make([]*image.RGBA, c.nfBeatCount)
	c.nfHolds = make([]*image.RGBA, c.nfBeatCount)
	for i := 0; i < c.nfBeatCount; i++ {
		if c.fullHero[i] == nil {
			continue
		}
		art := LuminousEnhance(SmartCrop(posters[i%n], digitW, digitH, false), 150.0, 46.0, 1.3)
		fill := ToRGBA(c.nfWhite)
		for dy := 0; dy < digitH; dy++ {
			py := y0 + dy
			if py < 0 || py >= h {
				continue
			}
			for dx := 0; dx < digitW; dx++ {
				px := x0 + dx
				if px < 0 || px >= w {
					continue
				}
				wv := wash[dy*digitW+dx]
				ao := art.PixOffset(dx, dy)
				fo := fill.PixOffset(px, py)
				fill.Pix[fo+0] = clampUint8(float64(mpGhostWhite.R) + (float64(art.Pix[ao+0])-float64(mpGhostWhite.R))*wv)
				fill.Pix[fo+1] = clampUint8(float64(mpGhostWhite.G) + (float64(art.Pix[ao+1])-float64(mpGhostWhite.G))*wv)
				fill.Pix[fo+2] = clampUint8(float64(mpGhostWhite.B) + (float64(art.Pix[ao+2])-float64(mpGhostWhite.B))*wv)
				fill.Pix[fo+3] = 255
			}
		}
		c.nfFills[i] = fill

		hold := ToRGBA(c.nfBase)
		for y := 0; y < h; y++ {
			row := y * w
			for x := 0; x < w; x++ {
				a := float64(c.nfAlpha[row+x])
				if a <= 0.001 {
					continue
				}
				fo := fill.PixOffset(x, y)
				ho := hold.PixOffset(x, y)
				inv := 1.0 - a
				hold.Pix[ho+0] = clampUint8(float64(hold.Pix[ho+0])*inv + float64(fill.Pix[fo+0])*a)
				hold.Pix[ho+1] = clampUint8(float64(hold.Pix[ho+1])*inv + float64(fill.Pix[fo+1])*a)
				hold.Pix[ho+2] = clampUint8(float64(hold.Pix[ho+2])*inv + float64(fill.Pix[fo+2])*a)
			}
		}
		c.nfHolds[i] = hold
	}
}

func (c *fbzFrameCache) prepareTrailerLayers(
	fm *FontManager,
	d DesignSchema,
	w, h int,
	s float64,
	title, subtitle, badgeText string,
	titleCol color.NRGBA,
	scrimStrength float64,
	count int,
) {
	c.shade = makeScrimLayer(w, h, c.baseColor, func(nx, _ float64) float64 {
		return clampFloat(mpSmooth((0.62-nx)/0.50)*0.92+0.10, 0, 1) * scrimStrength
	})
	c.overlay = image.NewRGBA(image.Rect(0, 0, w, h))

	marginX := float64(w) * 0.05
	_, subSize, _, _, _, _, subTrackRatio := mpAppliedTypeSpec("fbz_trailer", d, s)
	subFont := resolveMPSubFont("fbz_trailer", d)
	if customKey := fm.RegisterLocalFontPath(d.EnFontCustom); customKey != "" {
		subFont = customKey
	}
	subTrackPx := subTrackRatio * subSize

	// Top-left slanted mint ribbon.
	ribbonY := float64(h) * 0.085
	ribbonBottom := ribbonY
	subVisible := (d.Subtitle.Visible == nil || *d.Subtitle.Visible) && strings.TrimSpace(subtitle) != ""
	ribbonText := ""
	if subVisible {
		ribbonText = subtitle
	} else if (d.Badge.Visible == nil || *d.Badge.Visible) && strings.TrimSpace(badgeText) != "" && !strings.EqualFold(badgeText, "MEDIAHUB") {
		ribbonText = badgeText
	}
	if ribbonText != "" {
		padY := subSize * 0.42
		rH := math.Max(subSize*0.95+padY*2, 18)
		sw := float64(len([]rune(ribbonText))) * subSize * 0.6
		if fm != nil {
			sw = fm.MeasureTextWidth(ribbonText, textDrawOptions{
				FontKey: subFont, Size: subSize, Weight: 700, LetterSpacing: subTrackPx,
			})
		}
		sw = math.Min(sw, float64(w)*0.33)
		endX := marginX + sw + float64(w)*0.018
		slant := rH * 0.62
		DrawPolygon(c.overlay, [][2]float64{
			{0, ribbonY}, {endX + slant, ribbonY}, {endX, ribbonY + rH}, {0, ribbonY + rH},
		}, c.accent, 3)
		if fm != nil {
			fm.DrawText(c.overlay, ribbonText, marginX, ribbonY+padY+subSize*0.80, textDrawOptions{
				FontKey: subFont, Size: subSize, Color: mpCard,
				Weight: 700, LetterSpacing: subTrackPx, Align: "left", MaxWidth: float64(w) * 0.33,
			})
		}
		ribbonBottom = ribbonY + rH
	}

	// Bottom-left slanted ticks geometry & pre-rendered counters.
	tickH := math.Max(15.0, float64(h)*0.085)
	c.trTickH = tickH
	c.trTickIdleH = tickH * 0.68
	c.trTickIdleW = math.Max(2.4, float64(w)*0.0034)
	c.trTickActW = math.Max(4.6, float64(w)*0.0085)
	span := float64(max(count-1, 1))
	c.trTickStep = math.Max(c.trTickIdleW*2.0, math.Min(float64(w)*0.032, float64(w)*0.16/span))
	c.trTickPad = (c.trTickActW - c.trTickIdleW) / 2.0
	c.trTickLeft = marginX
	ticksWidth := c.trTickStep*span + c.trTickActW + tickH*c.trSkewRatio
	ticksTop := float64(c.trBottom) - tickH

	// Pre-render counters "01 / 04".
	counterH := math.Max(10.0, float64(h)*0.052)
	cW := max(int(float64(w)*0.18), 72)
	cH := max(int(counterH*1.5), 22)
	c.trCounterAt = image.Pt(int(math.Round(marginX+ticksWidth+float64(w)*0.016)), int(math.Round(float64(c.trBottom)-float64(cH)*0.86)))
	c.trCounters = make([]*image.RGBA, max(count, 1))
	for i := 0; i < max(count, 1); i++ {
		layer := image.NewRGBA(image.Rect(0, 0, cW, cH))
		if fm != nil {
			curStr := fmt.Sprintf("%02d", i+1)
			totStr := fmt.Sprintf(" / %02d", max(count, 1))
			baseY := float64(cH) * 0.82
			fm.DrawText(layer, curStr, 0, baseY, textDrawOptions{
				FontKey: "stream", Size: counterH, Color: mpGhostWhite, Weight: 700, Align: "left",
			})
			curW := fm.MeasureTextWidth(curStr, textDrawOptions{FontKey: "stream", Size: counterH, Weight: 700})
			fm.DrawText(layer, totStr, curW+counterH*0.18, baseY, textDrawOptions{
				FontKey: "stream", Size: counterH * 0.72, Color: color.NRGBA{mpSilver.R, mpSilver.G, mpSilver.B, 215}, Weight: 600, Align: "left",
			})
		}
		c.trCounters[i] = layer
	}

	// Main title vertically centered between ribbon and ticks.
	block, margin, inkH, _ := renderMPTitleBlock(
		fm, d, s, title, "", "",
		mpTitleBlockOpts{
			StyleID: "fbz_trailer", MaxWidth: float64(w) * 0.345, SubStyle: "none",
			Button: false, MainFill: titleCol, SubFill: mpSilver, Align: "left", ShadowAlpha: 0.45,
		},
	)
	centerY := (ribbonBottom+ticksTop)/2.0 + float64(d.TitleOffsetY)*s
	CompositeOverAt(c.overlay, block, int(math.Round(marginX))-margin, int(math.Round(centerY-float64(inkH)/2.0))-margin, 1.0)

	// Circular play badge tucked into bottom-right corner of the main parallelogram.
	right := float64(w) * 0.872
	skew := float64(w) * 0.098
	badgeD := float64(h) * 0.135
	inset := float64(h) * 0.035
	DrawPlayBadge(c.overlay, right-skew-badgeD/2.0-inset, float64(c.trBottom)-badgeD/2.0-inset, badgeD,
		color.NRGBA{255, 255, 255, 235}, color.NRGBA{0, 0, 0, 96})
}

// ---------------------------------------------------------------- Per-Frame Renderer

func renderFBZFrame(
	fm *FontManager,
	spec FBZStyleSpec,
	d DesignSchema,
	w, h int,
	t float64,
	title, subtitle, badgeText string,
	bgImg *image.RGBA,
	posters []*image.RGBA,
	cache *fbzFrameCache,
) *image.RGBA {
	cache.ensureLayers(fm, spec, d, w, h, title, subtitle, badgeText, bgImg, posters)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	s := float64(h) / float64(DefaultCanvasHeight)
	cardOp := clampFloat(d.Posters.Opacity, 0.2, 1.0)
	n := len(posters)
	if n == 0 {
		paintFBZBase(dst, d, bgImg)
		return dst
	}

	switch spec.ID {
	case "fbz_prologue":
		// 1. 序幕 (Gallery): 6 seamless full-height vertical strips, active=0.34*W, others share remaining width.
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		}
		const strips = 6
		const start = 2
		cur, next, progress := mpBeats(t, strips, 0.60, mpEaseInOut)
		active := (start + cur) % strips
		upcoming := (start + next) % strips

		cursor := 0.0
		for i := 0; i < strips; i++ {
			amount := 0.0
			if i == active {
				amount += 1.0 - progress
			}
			if i == upcoming {
				amount += progress
			}
			width := cache.prologueRestW + (float64(cache.prologueActiveW)-cache.prologueRestW)*amount
			x0 := int(math.Round(cursor))
			x1 := int(math.Round(cursor + width))
			cursor += width
			if x1 > w {
				x1 = w
			}
			shown := max(1, x1-x0)
			if shown > cache.prologueActiveW {
				shown = cache.prologueActiveW
			}
			left := int(math.Round(clampFloat(cache.prologueFocusX[i]-float64(shown)/2.0, 0, float64(cache.prologueActiveW-shown))))
			brightImg := cache.cardCrops[i]
			dimImg := cache.prologueDim[i]
			if (cardOp >= 0.99 || bgImg == nil) && x0 >= 0 && x0+shown <= w && (amount <= 0.001 || amount >= 0.999) {
				srcImg := dimImg
				if amount >= 0.999 {
					srcImg = brightImg
				}
				rowBytes := shown * 4
				for y := 0; y < h; y++ {
					sOff := y*srcImg.Stride + left*4
					dOff := y*dst.Stride + x0*4
					copy(dst.Pix[dOff:dOff+rowBytes], srcImg.Pix[sOff:sOff+rowBytes])
				}
				continue
			}
			amtInt := uint32(math.Round(amount * 256.0))
			invAmt := 256 - amtInt
			opInt := uint32(math.Round(cardOp * 256.0))
			invOp := 256 - opInt
			useBlendBg := cardOp < 0.99 && bgImg != nil
			for y := 0; y < h; y++ {
				bRow := y * brightImg.Stride
				dRow := y * dimImg.Stride
				outRow := y * dst.Stride
				for dx := 0; dx < shown; dx++ {
					px := x0 + dx
					if px < 0 || px >= w {
						continue
					}
					so := (left + dx) * 4
					r := (uint32(dimImg.Pix[dRow+so+0])*invAmt + uint32(brightImg.Pix[bRow+so+0])*amtInt + 128) >> 8
					g := (uint32(dimImg.Pix[dRow+so+1])*invAmt + uint32(brightImg.Pix[bRow+so+1])*amtInt + 128) >> 8
					bl := (uint32(dimImg.Pix[dRow+so+2])*invAmt + uint32(brightImg.Pix[bRow+so+2])*amtInt + 128) >> 8
					do := outRow + px*4
					if !useBlendBg {
						dst.Pix[do+0] = uint8(r)
						dst.Pix[do+1] = uint8(g)
						dst.Pix[do+2] = uint8(bl)
						dst.Pix[do+3] = 255
					} else {
						dst.Pix[do+0] = uint8((uint32(dst.Pix[do+0])*invOp + r*opInt + 128) >> 8)
						dst.Pix[do+1] = uint8((uint32(dst.Pix[do+1])*invOp + g*opInt + 128) >> 8)
						dst.Pix[do+2] = uint8((uint32(dst.Pix[do+2])*invOp + bl*opInt + 128) >> 8)
						dst.Pix[do+3] = 255
					}
				}
			}
		}
		CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)

		// Title fades out during progress < 0.42, hides in [0.42..0.58], fades in + rises 34*s in upcoming strip.
		var alpha, rise float64
		strip := active
		if progress < 0.42 {
			alpha = 1.0 - progress/0.42
			strip = active
			rise = 0.0
		} else if progress > 0.58 {
			alpha = (progress - 0.58) / 0.42
			strip = upcoming
			rise = (1.0 - alpha) * 34.0 * s
		} else {
			return dst
		}
		panelLeft := float64(strip) * cache.prologueRestW
		limit := float64(w) - float64(cache.titleRight) - float64(w)*0.024
		bx := math.Min(panelLeft+float64(cache.titlePad)-float64(cache.titleMargin), limit)
		CompositeOverAt(dst, cache.titleBlock, int(math.Round(bx)), int(math.Round(float64(cache.titleBlockY)+rise)), alpha)

	case "fbz_imax":
		// 2. 巨幕 (Titan): full-bleed hero zoom crossfade + bottom-right glass card vertical slide-up.
		cur, next, progress := mpBeats(t, n, 0.58, mpEaseInOut)
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			heroCur := cache.fullHero[cur]
			if heroCur == nil {
				heroCur = cache.fullHero[0]
			}
			if progress <= 0.0005 || cache.fullHero[next] == nil {
				copy(dst.Pix, heroCur.Pix)
			} else {
				BlendZoomedInto(dst, heroCur, cache.fullHero[next], 1.0+0.09*progress, 1.09-0.09*progress, progress)
			}
		}
		CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)

		cardNow := cache.cardCrops[next]
		if cardNow == nil {
			cardNow = cache.cardCrops[1%n]
		}
		cardNext := cache.cardCrops[(next+1)%n]
		if cardNext == nil {
			cardNext = cardNow
		}
		var cardImg *image.RGBA
		if progress <= 0.0005 || cardNow == cardNext {
			cardImg = cardNow
		} else {
			shift := int(math.Round(float64(cache.imaxCardH) * progress))
			slide := image.NewRGBA(image.Rect(0, 0, cache.imaxCardW, cache.imaxCardH))
			draw.Draw(slide, image.Rect(0, -shift, cache.imaxCardW, cache.imaxCardH-shift), cardNow, image.Point{}, draw.Src)
			draw.Draw(slide, image.Rect(0, cache.imaxCardH-shift, cache.imaxCardW, cache.imaxCardH*2-shift), cardNext, image.Point{}, draw.Src)
			cardImg = slide
		}
		if cardImg != nil {
			rounded := RoundCardImage(cardImg, cache.imaxCardRad, cardOp)
			CompositeOverAt(dst, rounded, cache.imaxCardX, cache.imaxCardY, 1.0)
		}

	case "fbz_404":
		// 3. 404 (NotFound): 4-stage beat (HOLD 0.38 -> glitch OUT 0.20 -> clean FULL 0.30 -> glitch IN 0.12).
		return renderNotFoundFrame(cache, w, h, t)

	case "fbz_trailer":
		// 4. 预告 (Trailer): blurred backdrop + left mint ribbon/ticks/counter + right 5-band staggered parallelogram.
		pos := mpMod1(t) * float64(n)
		cur := int(math.Floor(pos)) % n
		next := (cur + 1) % n
		local := pos - math.Floor(pos)
		const hold = 0.56
		raw := 0.0
		if local > hold {
			raw = (local - hold) / (1.0 - hold)
		}
		progress := mpEase(raw)

		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			gCur := cache.blurBackdrop[cur]
			if gCur == nil {
				gCur = cache.blurBackdrop[0]
			}
			gNext := cache.blurBackdrop[next]
			if raw > 0.0005 && gNext != nil {
				draw.Draw(dst, dst.Bounds(), BlendRGBA(gCur, gNext, progress), image.Point{}, draw.Src)
			} else if gCur != nil {
				draw.Draw(dst, dst.Bounds(), gCur, image.Point{}, draw.Src)
			}
		}
		CompositeOverAt(dst, cache.shade, 0, 0, 1.0)

		// Right main parallelogram window with 5 alternating staggered slanted bands.
		winCur := cache.trailerHero[cur]
		if winCur == nil {
			winCur = cache.trailerHero[0]
		}
		winLayer := image.NewRGBA(image.Rect(0, 0, w, h))
		if winCur != nil {
			draw.Draw(winLayer, winCur.Bounds().Add(cache.trWindowAt), winCur, image.Point{}, draw.Src)
		}
		if raw > 0.0005 && cache.trailerHero[next] != nil {
			incoming := cache.trailerHero[next]
			const bands = 5
			for b := 0; b < bands; b++ {
				start := float64(b) * 0.10
				amount := mpEaseOut((raw - start) / (1.0 - 0.10*float64(bands-1)))
				if amount <= 0.001 {
					continue
				}
				dir := -1.0
				if b%2 == 1 {
					dir = 1.0
				}
				offY := int(math.Round((1.0 - amount) * float64(h) * dir))
				offX := int(math.Round(-float64(offY) * cache.trSkewRatio))
				mask := cache.trBandMasks[b]
				ib := incoming.Bounds()
				iw, ih := ib.Dx(), ib.Dy()
				baseX := cache.trWindowAt.X + offX
				baseY := cache.trWindowAt.Y + offY
				for y := 0; y < h; y++ {
					iy := y - baseY
					if iy < 0 || iy >= ih {
						continue
					}
					mRow := y * mask.Stride
					wRow := y * winLayer.Stride
					iRow := iy * incoming.Stride
					for x := 0; x < w; x++ {
						ma := mask.Pix[mRow+x]
						if ma == 0 {
							continue
						}
						ix := x - baseX
						if ix < 0 || ix >= iw {
							continue
						}
						a := float64(ma) / 255.0
						io := iRow + ix*4
						wo := wRow + x*4
						if a >= 0.996 {
							winLayer.Pix[wo+0] = incoming.Pix[io+0]
							winLayer.Pix[wo+1] = incoming.Pix[io+1]
							winLayer.Pix[wo+2] = incoming.Pix[io+2]
							winLayer.Pix[wo+3] = 255
						} else {
							inv := 1.0 - a
							winLayer.Pix[wo+0] = clampUint8(float64(winLayer.Pix[wo+0])*inv + float64(incoming.Pix[io+0])*a)
							winLayer.Pix[wo+1] = clampUint8(float64(winLayer.Pix[wo+1])*inv + float64(incoming.Pix[io+1])*a)
							winLayer.Pix[wo+2] = clampUint8(float64(winLayer.Pix[wo+2])*inv + float64(incoming.Pix[io+2])*a)
							winLayer.Pix[wo+3] = 255
						}
					}
				}
			}
		}
		pasteAlphaMasked(dst, winLayer, cache.trWindowMask, cardOp)

		// Thin slanted side bar.
		barCur := cache.trBars[next]
		if barCur == nil {
			barCur = cache.trBars[1%n]
		}
		barNext := cache.trBars[(next+1)%n]
		if raw > 0.0005 && barCur != nil && barNext != nil {
			barCur = BlendRGBA(barCur, barNext, progress)
		}
		if barCur != nil {
			barLayer := image.NewRGBA(image.Rect(0, 0, w, h))
			draw.Draw(barLayer, barCur.Bounds().Add(cache.trBarAt), barCur, image.Point{}, draw.Src)
			pasteAlphaMasked(dst, barLayer, cache.trBarMask, cardOp)
		}

		CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)

		// Bottom-left slanted ticks & counter.
		for idx := 0; idx < n; idx++ {
			amount := 0.0
			if idx == cur {
				amount += 1.0 - progress
			}
			if idx == next {
				amount += progress
			}
			stroke := cache.trTickIdleW + (cache.trTickActW-cache.trTickIdleW)*amount
			th := cache.trTickIdleH + (cache.trTickH-cache.trTickIdleH)*amount
			slant := th * cache.trSkewRatio
			xPos := cache.trTickLeft + float64(idx)*cache.trTickStep + (cache.trTickIdleW-stroke)/2.0
			botY := float64(cache.trBottom)
			topY := botY - th
			col := lerpColor(color.NRGBA{255, 255, 255, 255}, cache.accent, amount)
			col.A = clampUint8(190.0 + (255.0-190.0)*amount)
			DrawPolygon(dst, [][2]float64{
				{xPos + slant, topY},
				{xPos + slant + stroke, topY},
				{xPos + stroke, botY},
				{xPos, botY},
			}, col, 3)
		}
		counterIdx := cur
		if progress >= 0.5 {
			counterIdx = next
		}
		if counterIdx < len(cache.trCounters) && cache.trCounters[counterIdx] != nil {
			CompositeOverAt(dst, cache.trCounters[counterIdx], cache.trCounterAt.X, cache.trCounterAt.Y, 1.0)
		}

	case "fbz_surround":
		// 5. 环幕 (Surround): concave cylindrical perspective ring with true 2D homography warping.
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			draw.Draw(dst, dst.Bounds(), cache.surGround, image.Point{}, draw.Src)
		}
		cur, _, progress := mpBeats(t, n, 0.66, mpEaseInOut)
		type surSlot struct {
			dist  float64
			slot  int
			angle float64
		}
		slots := make([]surSlot, 0, 6)
		maxAngle := 84.0 * math.Pi / 180.0
		for sl := -2; sl <= 3; sl++ {
			pos := float64(sl) - progress
			angle := pos * cache.surStep
			if math.Abs(angle) < maxAngle {
				slots = append(slots, surSlot{dist: math.Abs(pos), slot: sl, angle: angle})
			}
		}
		sort.SliceStable(slots, func(i, j int) bool { return slots[i].dist > slots[j].dist })

		halfW := float64(cache.cardCrops[0].Bounds().Dx()) / 2.0
		halfH := float64(cache.cardCrops[0].Bounds().Dy()) / 2.0
		localCorners := [4][2]float64{{-halfW, -halfH}, {halfW, -halfH}, {halfW, halfH}, {-halfW, halfH}}

		for _, sl := range slots {
			idx := ((cur+sl.slot)%n + n) % n
			shade := 1.0 - math.Min(0.50, sl.dist*0.36)
			cosA, sinA := math.Cos(sl.angle), math.Sin(sl.angle)
			cx := cache.surRadius * sinA
			cz := -cache.surRadius * (1.0 - cosA)
			var quad [4][2]float64
			for k, lc := range localCorners {
				wx := cx + lc[0]*cosA
				wz := cz - lc[0]*sinA
				sc := cache.surFocal / math.Max(cache.surFocal*0.25, cache.surFocal+wz)
				quad[k] = [2]float64{float64(w)/2.0 + wx*sc, float64(h)/2.0 + lc[1]*sc}
			}
			warpQuadOntoShaded(dst, cache.cardCrops[idx], quad, 2, shade, cardOp)
		}
		CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)

	case "fbz_depth":
		// 6. 景深 (Depth): centered receding stacked cards; front card flies forward in front of fixed title.
		cur, next, progress := mpBeats(t, n, 0.62, mpEaseInOut)
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			gCur := cache.blurBackdrop[cur]
			if gCur == nil {
				gCur = cache.blurBackdrop[0]
			}
			gNext := cache.blurBackdrop[next]
			if progress > 0.0005 && gNext != nil {
				draw.Draw(dst, dst.Bounds(), BlendRGBA(gCur, gNext, progress), image.Point{}, draw.Src)
			} else if gCur != nil {
				draw.Draw(dst, dst.Bounds(), gCur, image.Point{}, draw.Src)
			}
		}

		const levels = 3
		drawDepth := func(card *image.RGBA, level float64) {
			var scale, rise, shade, fade float64
			if level >= 0 {
				scale = 1.0 - 0.105*level
				rise = level * float64(h) * 0.098
				shade = 1.0 - 0.24*level
				if level <= float64(levels-1) {
					fade = 1.0
				} else {
					fade = math.Max(0.0, float64(levels)-level)
				}
			} else {
				scale = 1.0 - level*0.34
				rise = level * float64(h) * 0.05
				shade = 1.0
				fade = math.Max(0.0, 1.0+level*1.15)
			}
			if fade <= 0.005 || scale <= 0.05 {
				return
			}
			sw := max(int(math.Round(float64(cache.depFrontW)*scale)), 2)
			sh := max(int(math.Round(float64(cache.depFrontH)*scale)), 2)
			var layer *image.RGBA
			if sw == cache.depFrontW && sh == cache.depFrontH {
				layer = card
			} else {
				resized := image.NewRGBA(image.Rect(0, 0, sw, sh))
				xdraw.BiLinear.Scale(resized, resized.Bounds(), card, card.Bounds(), draw.Src, nil)
				layer = resized
			}
			effShade := math.Max(0.2, shade)
			if effShade < 0.995 {
				shaded := image.NewRGBA(layer.Bounds())
				sp, dp := layer.Pix, shaded.Pix
				for i := 0; i < len(sp); i += 4 {
					if sp[i+3] == 0 {
						continue
					}
					dp[i+0] = clampUint8(float64(sp[i+0]) * effShade)
					dp[i+1] = clampUint8(float64(sp[i+1]) * effShade)
					dp[i+2] = clampUint8(float64(sp[i+2]) * effShade)
					dp[i+3] = sp[i+3]
				}
				layer = shaded
			}
			px := int(math.Round(cache.depCenterX - float64(sw)/2.0))
			py := int(math.Round(cache.depCenterY - rise - float64(sh)/2.0))
			CompositeOverAt(dst, layer, px, py, fade*cardOp)
		}

		for depth := levels; depth >= 2; depth-- {
			drawDepth(cache.cardCrops[(cur+depth)%n], float64(depth)-progress)
		}
		if progress <= 0.0005 {
			drawDepth(cache.cardCrops[(cur+1)%n], 1.0)
			CompositeOverAt(dst, cache.depFrontShadow, 0, 0, 1.0)
			drawDepth(cache.cardCrops[cur], 0.0)
			CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)
		} else {
			CompositeOverAt(dst, cache.depFrontShadow, 0, 0, 1.0)
			drawDepth(cache.cardCrops[(cur+1)%n], 1.0-progress)
			CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)
			// Front card flies forward IN FRONT OF the fixed title & scrim!
			drawDepth(cache.cardCrops[cur], -progress)
		}

	case "fbz_detail":
		// 7. 详情 (Detail): top-left hero + right title/white play chip + 4 aligned bottom thumbs; thumb 0 flies up into hero!
		cur, next, progress := mpBeats(t, n, 0.60, mpEaseInOut)
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			gCur := cache.blurBackdrop[cur]
			if gCur == nil {
				gCur = cache.blurBackdrop[0]
			}
			gNext := cache.blurBackdrop[next]
			if progress > 0.0005 && gNext != nil {
				draw.Draw(dst, dst.Bounds(), BlendRGBA(gCur, gNext, progress), image.Point{}, draw.Src)
			} else if gCur != nil {
				draw.Draw(dst, dst.Bounds(), gCur, image.Point{}, draw.Src)
			}
		}
		CompositeOverAt(dst, cache.shade, 0, 0, 1.0)
		CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)

		heroSrc := cache.cardCrops[cur]
		if heroSrc == nil {
			heroSrc = cache.cardCrops[0]
		}
		if heroSrc != nil {
			heroDraw := heroSrc
			if progress > 0.0005 {
				dimHero := ToRGBA(heroSrc)
				AdjustBrightness(dimHero, 1.0-0.45*progress)
				heroDraw = dimHero
			}
			roundedHero := RoundCardImage(heroDraw, cache.detHeroRad, cardOp)
			CompositeOverAt(dst, roundedHero, cache.detHeroX, cache.detHeroY, 1.0)
		}
		if progress <= 0.0005 {
			CompositeOverAt(dst, cache.detBadge, cache.detBadgeX, cache.detBadgeY, 1.0)
		}

		// Bottom 4 aligned thumbnails (during transition, thumbs 1..4 shift left by 1 slot).
		step := float64(cache.detThumbW + cache.detThumbGap)
		startSlot, endSlot := 0, 4
		if progress > 0.0005 {
			startSlot, endSlot = 1, 5
		}
		for sl := startSlot; sl < endSlot; sl++ {
			xPos := int(math.Round(float64(cache.detThumbX) + (float64(sl)-progress)*step))
			th := cache.thumbCrops[(cur+1+sl)%n]
			CompositeOverAt(dst, th, xPos, cache.detThumbY, cardOp)
		}

		if progress > 0.0005 {
			grow := mpEaseOut(progress)
			fw := max(int(math.Round(float64(cache.detThumbW)+float64(cache.detHeroW-cache.detThumbW)*grow)), 4)
			fh := max(int(math.Round(float64(cache.detThumbH)+float64(cache.detHeroH-cache.detThumbH)*grow)), 4)
			fx := int(math.Round(float64(cache.detThumbX) + float64(cache.detHeroX-cache.detThumbX)*grow))
			fy := int(math.Round(float64(cache.detThumbY) + float64(cache.detHeroY-cache.detThumbY)*grow))
			fRad := scaleMPRadius((22.0+14.0*grow)*s, d.Posters.Radius)

			nextHero := cache.cardCrops[next]
			if nextHero == nil {
				nextHero = cache.cardCrops[0]
			}
			if nextHero != nil {
				ShadowLayerBox(dst, fx, fy, fw, fh, fRad, 24.0*s, 0.55, int(math.Round(10.0*s)))
				flying := image.NewRGBA(image.Rect(0, 0, fw, fh))
				xdraw.BiLinear.Scale(flying, flying.Bounds(), nextHero, nextHero.Bounds(), draw.Src, nil)
				roundedFly := RoundCardImage(flying, fRad, cardOp)
				CompositeOverAt(dst, roundedFly, fx, fy, 1.0)
			}
			if progress > 0.80 {
				CompositeOverAt(dst, cache.detBadge, cache.detBadgeX, cache.detBadgeY, (progress-0.80)/0.20)
			}
		}

	default: // "fbz_fan"
		// 8. 扇面 (Fan): top-centered title + mint subtitle + bottom grand arc of 8 vertical posters rotating with easeBack(1.1).
		cur, next, progress := mpBeats(t, n, 0.66, func(v float64) float64 { return mpEaseBack(v, 1.1) })
		blend := clampFloat(progress, 0, 1)
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			gCur := cache.blurBackdrop[cur]
			if gCur == nil {
				gCur = cache.blurBackdrop[0]
			}
			gNext := cache.blurBackdrop[next]
			if blend > 0.0005 && gNext != nil {
				draw.Draw(dst, dst.Bounds(), BlendRGBA(gCur, gNext, blend), image.Point{}, draw.Src)
			} else if gCur != nil {
				draw.Draw(dst, dst.Bounds(), gCur, image.Point{}, draw.Src)
			}
		}
		CompositeOverAt(dst, cache.shade, 0, 0, 1.0)

		type fanSlot struct {
			dist float64
			slot int
			pos  float64
		}
		slots := make([]fanSlot, 0, 10)
		for sl := -4; sl <= 5; sl++ {
			pos := float64(sl) - progress
			if math.Abs(pos) <= 4.6 {
				slots = append(slots, fanSlot{dist: math.Abs(pos), slot: sl, pos: pos})
			}
		}
		sort.SliceStable(slots, func(i, j int) bool { return slots[i].dist > slots[j].dist })

		const stepDeg = 17.0
		const stepRad = stepDeg * math.Pi / 180.0
		for _, sl := range slots {
			idx := ((cur+sl.slot)%n + n) % n
			angleRad := sl.pos * stepRad
			cx := cache.fanPivotX + math.Sin(angleRad)*cache.fanOrbit
			cy := cache.fanPivotY - math.Cos(angleRad)*cache.fanOrbit
			shade := 1.0 - math.Min(0.52, sl.dist*0.20)
			CompositeCardShadedWithShadow(dst, cache.cardCrops[idx], cache.fanShadow, cx, cy, sl.pos*stepDeg, 1.0, shade, cardOp)
		}
		CompositeOverAt(dst, cache.overlay, 0, 0, 1.0)
	}

	return dst
}

// ---------------------------------------------------------------- Style 3 (NotFound / 404) Glitch Engine

func renderNotFoundFrame(c *fbzFrameCache, w, h int, phase float64) *image.RGBA {
	const (
		hold = 0.38
		out  = 0.20
		full = 0.30
	)
	beats := max(c.nfBeatCount, 1)
	pos := mpMod1(phase) * float64(beats)
	cur := int(math.Floor(pos)) % beats
	next := (cur + 1) % beats
	local := pos - math.Floor(pos)

	getHold := func(idx int) *image.RGBA {
		if idx < len(c.nfHolds) && c.nfHolds[idx] != nil {
			return ToRGBA(c.nfHolds[idx])
		}
		return ToRGBA(c.nfHolds[0])
	}
	getFill := func(idx int) *image.RGBA {
		if idx < len(c.nfFills) && c.nfFills[idx] != nil {
			return c.nfFills[idx]
		}
		return c.nfFills[0]
	}
	getFull := func(idx int) *image.RGBA {
		if idx < len(c.fullHero) && c.fullHero[idx] != nil {
			return c.fullHero[idx]
		}
		return c.fullHero[0]
	}

	if local < hold {
		return getHold(cur)
	}
	if local >= hold+out && local < hold+out+full {
		return ToRGBA(getFull(cur))
	}

	rng := rand.New(rand.NewSource(int64(cur*100000 + int(local*90000))))
	roll := rng.Float64()

	if local < hold+out {
		amount := (local - hold) / out
		if amount < 0.35 {
			fill := getFill(cur)
			if roll >= 0.70 {
				fill = nfMakeSnow(w, h, rng)
			} else if roll >= 0.45 {
				fill = c.nfWhite
			}
			dim := 1.0
			if roll > 0.90 {
				dim = 0.4
			}
			return nfGlitchDigits(c, w, h, fill, 0.55+amount, rng, dim)
		}
		if amount < 0.70 {
			if roll < 0.55 {
				return nfGlitchScreen(getFull(cur), w, h, 0.9, rng)
			}
			fill := c.nfWhite
			if roll < 0.80 {
				fill = nfMakeSnow(w, h, rng)
			}
			return nfGlitchDigits(c, w, h, fill, 0.9, rng, 1.0)
		}
		return nfGlitchScreen(getFull(cur), w, h, 0.05+(1.0-amount)/0.30*0.65, rng)
	}

	// Return transition (IN): FULL -> glitch -> next beat's 404.
	amount := (local - hold - out - full) / (1.0 - hold - out - full)
	if amount < 0.40 {
		return nfGlitchScreen(getFull(cur), w, h, 0.5+amount, rng)
	}
	if amount < 0.70 {
		fill := getFill(next)
		if roll >= 0.70 {
			fill = nfMakeSnow(w, h, rng)
		}
		return nfGlitchDigits(c, w, h, fill, 0.8, rng, 1.0)
	}
	return nfGlitchDigits(c, w, h, getFill(next), (1.0-amount)/0.30*0.45+0.02, rng, 1.0)
}

func nfMakeSnow(w, h int, rng *rand.Rand) *image.RGBA {
	grain := max(2, h/90)
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for gy := 0; gy < h; gy += grain {
		for gx := 0; gx < w; gx += grain {
			v := uint8(rng.Intn(256))
			yEnd := min(gy+grain, h)
			xEnd := min(gx+grain, w)
			for y := gy; y < yEnd; y++ {
				row := y * out.Stride
				for x := gx; x < xEnd; x++ {
					o := row + x*4
					out.Pix[o+0] = v
					out.Pix[o+1] = v
					out.Pix[o+2] = v
					out.Pix[o+3] = 255
				}
			}
		}
	}
	return out
}

func nfRowShifts(h, w, top, bottom int, strength float64, rng *rand.Rand) []int {
	shifts := make([]int, h)
	count := int(2.0 + 5.0*strength)
	if bottom <= top {
		bottom = top + 1
	}
	minBH := max(1, h/90)
	maxBH := max(minBH+1, h/11)
	for i := 0; i < count; i++ {
		start := top + rng.Intn(max(bottom-top, 1))
		bh := minBH + rng.Intn(maxBH-minBH)
		shift := int(math.Round((rng.Float64()*2.0 - 1.0) * float64(w) * 0.07 * strength))
		end := min(h, start+bh)
		for y := start; y < end; y++ {
			shifts[y] += shift
		}
	}
	return shifts
}

func nfGlitchDigits(c *fbzFrameCache, w, h int, fill *image.RGBA, strength float64, rng *rand.Rand, dim float64) *image.RGBA {
	jump := int(math.Round(float64(rng.Intn(3)-1) * float64(h) * 0.012 * strength))
	shifts := nfRowShifts(h, w, max(0, c.nfBox.Min.Y), min(h, c.nfBox.Max.Y), strength, rng)
	scanlines := rng.Float64() < 0.5*strength
	scanStep := max(2, h/60)
	split := int(math.Round(float64(w) * 0.011 * strength))

	out := image.NewRGBA(image.Rect(0, 0, w, h))
	base := c.nfBase
	for y := 0; y < h; y++ {
		srcY := ((y-jump)%h + h) % h
		rowShift := shifts[y]
		scanMul := dim
		if scanlines && y%scanStep == 0 {
			scanMul *= 0.35
		}
		bRow := y * base.Stride
		oRow := y * out.Stride
		fRow := srcY * fill.Stride
		aRow := srcY * w
		for x := 0; x < w; x++ {
			sx := ((x-rowShift)%w + w) % w
			sxR := ((sx-split)%w + w) % w
			sxB := ((sx+split)%w + w) % w

			aR := float64(c.nfAlpha[aRow+sxR]) * scanMul
			aG := float64(c.nfAlpha[aRow+sx]) * scanMul
			aB := float64(c.nfAlpha[aRow+sxB]) * scanMul

			bo := bRow + x*4
			fo := fRow + sx*4
			oo := oRow + x*4
			out.Pix[oo+0] = clampUint8(float64(base.Pix[bo+0]) + (float64(fill.Pix[fo+0])-float64(base.Pix[bo+0]))*aR)
			out.Pix[oo+1] = clampUint8(float64(base.Pix[bo+1]) + (float64(fill.Pix[fo+1])-float64(base.Pix[bo+1]))*aG)
			out.Pix[oo+2] = clampUint8(float64(base.Pix[bo+2]) + (float64(fill.Pix[fo+2])-float64(base.Pix[bo+2]))*aB)
			out.Pix[oo+3] = 255
		}
	}
	return out
}

func nfGlitchScreen(picture *image.RGBA, w, h int, strength float64, rng *rand.Rand) *image.RGBA {
	jump := int(math.Round(float64(rng.Intn(3)-1) * float64(h) * 0.02 * strength))
	shifts := nfRowShifts(h, w, 0, h, strength, rng)
	split := int(math.Round(float64(w) * 0.012 * strength))
	scanlines := rng.Float64() < 0.6*strength
	scanStep := max(2, h/60)

	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		srcY := ((y-jump)%h + h) % h
		rowShift := shifts[y]
		scanMul := 1.0
		if scanlines && y%scanStep == 0 {
			scanMul = 0.45
		}
		pRow := srcY * picture.Stride
		oRow := y * out.Stride
		for x := 0; x < w; x++ {
			sx := ((x-rowShift)%w + w) % w
			sxR := ((sx-split)%w + w) % w
			sxB := ((sx+split)%w + w) % w
			oo := oRow + x*4
			out.Pix[oo+0] = clampUint8(float64(picture.Pix[pRow+sxR*4+0]) * scanMul)
			out.Pix[oo+1] = clampUint8(float64(picture.Pix[pRow+sx*4+1]) * scanMul)
			out.Pix[oo+2] = clampUint8(float64(picture.Pix[pRow+sxB*4+2]) * scanMul)
			out.Pix[oo+3] = 255
		}
	}
	return out
}

func pasteAlphaMasked(dst, src *image.RGBA, mask *image.Alpha, opacity float64) {
	if dst == nil || src == nil || mask == nil || opacity <= 0.002 {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	for y := 0; y < h; y++ {
		mRow := y * mask.Stride
		sRow := y * src.Stride
		dRow := y * dst.Stride
		for x := 0; x < w; x++ {
			ma := mask.Pix[mRow+x]
			if ma == 0 {
				continue
			}
			a := (float64(ma) / 255.0) * opacity
			so := sRow + x*4
			do := dRow + x*4
			if a >= 0.996 {
				dst.Pix[do+0] = src.Pix[so+0]
				dst.Pix[do+1] = src.Pix[so+1]
				dst.Pix[do+2] = src.Pix[so+2]
				dst.Pix[do+3] = 255
			} else {
				inv := 1.0 - a
				dst.Pix[do+0] = clampUint8(float64(dst.Pix[do+0])*inv + float64(src.Pix[so+0])*a)
				dst.Pix[do+1] = clampUint8(float64(dst.Pix[do+1])*inv + float64(src.Pix[so+1])*a)
				dst.Pix[do+2] = clampUint8(float64(dst.Pix[do+2])*inv + float64(src.Pix[so+2])*a)
				dst.Pix[do+3] = 255
			}
		}
	}
}

func drawBadgePill(fm *FontManager, dst *image.RGBA, text string, x, y float64, cfg BadgeConfig, scaleY float64, align string) {
	if fm == nil || strings.TrimSpace(text) == "" {
		return
	}
	fontSize := float64(cfg.Size) * scaleY
	if fontSize < 12 {
		fontSize = 12
	}
	tw := fm.MeasureTextWidth(text, textDrawOptions{FontKey: cfg.Font, Size: fontSize, Weight: 700, LetterSpacing: 1.5 * scaleY})
	padX := fontSize * 0.9
	padY := fontSize * 0.42
	pillW := int(math.Ceil(tw + padX*2))
	pillH := int(math.Ceil(fontSize + padY*2))

	px := int(x)
	if align == "center" {
		px = int(x) - pillW/2
	} else if align == "right" {
		px = int(x) - pillW
	}
	py := int(y) - pillH/2

	bg := ParseHexColor(cfg.BgColor, color.NRGBA{99, 102, 241, 255})
	fg := ParseHexColor(cfg.Color, color.NRGBA{255, 255, 255, 255})
	rad := cfg.Radius
	if rad > pillH/2 {
		rad = pillH / 2
	}
	FillRoundedRect(dst, px, py, pillW, pillH, rad, bg, color.NRGBA{255, 255, 255, 45}, 1)
	fm.DrawText(dst, text, float64(px)+float64(pillW)/2, float64(py)+float64(pillH)*0.68, textDrawOptions{
		FontKey:       cfg.Font,
		Size:          fontSize,
		Color:         fg,
		Weight:        700,
		LetterSpacing: 1.5 * scaleY,
		Align:         "center",
	})
}
