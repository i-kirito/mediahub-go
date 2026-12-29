package coverstudio

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"runtime"
	"strings"
	"sync"
)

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

	fastPreview := strings.EqualFold(strings.TrimSpace(req.PreviewMode), "fast")
	w, h := d.Width, d.Height
	if d.Animated || d.Format == "gif" {
		if fastPreview {
			w, h = 768, 432
		} else if d.Resolution == "540p" {
			w, h = 960, 540
		} else {
			w, h = 1280, 720
		}
	} else if fastPreview && w > 1280 {
		h = max(int(math.Round(float64(h)*1280.0/float64(w))), 180)
		w = 1280
	}

	title := strings.TrimSpace(d.Title.Text)
	if title == "" {
		title = strings.TrimSpace(req.LibraryName)
	}
	if title == "" {
		title = spec.Name
	}
	subtitle := strings.TrimSpace(d.Subtitle.Text)
	if subtitle == "" {
		subtitle = strings.ToUpper(spec.ID)
	}
	badgeText := resolveBadgeText(d.Badge, req.ItemCount)

	// Prepare custom background if provided.
	var bgImg *image.RGBA
	if len(req.BgBytes) > 0 {
		if dec, _, err := DecodeImage(req.BgBytes); err == nil {
			bgImg = SmartCrop(dec, w, h, !d.Animated && !fastPreview)
			if d.Background.Blur > 0 {
				bgImg = FastBlur(bgImg, d.Background.Blur)
			}
			AdjustBrightness(bgImg, d.Background.Brightness)
		}
	}

	// Decode user/library posters or generate attractive geometric fallback posters.
	posters := decodeOrFallbackPosters(fm, req.PosterBytes, spec.Slots, title)

	frameCount := 1
	if d.Animated || d.Format == "gif" {
		frameCount = d.Frames
		if fastPreview && frameCount > 12 {
			frameCount = 12
		}
		if frameCount < 4 {
			frameCount = 4
		}
	}

	// Precompute per-frame-invariant poster crops/blurs so multi-frame GIF rendering
	// avoids redundant Sobel saliency crops and blurs on every single frame.
	cache := newFBZFrameCache(spec, d, w, h, posters, frameCount, bgImg != nil)

	frames := make([]*image.RGBA, frameCount)
	if frameCount <= 1 {
		frames[0] = renderFBZFrame(fm, spec, d, w, h, 0, title, subtitle, badgeText, bgImg, posters, cache)
	} else {
		workers := min(runtime.NumCPU(), 4)
		sem := make(chan struct{}, max(workers, 1))
		var wg sync.WaitGroup
		for f := 0; f < frameCount; f++ {
			if err := ctx.Err(); err != nil {
				wg.Wait()
				return nil, err
			}
			idx := f
			t := float64(idx) / float64(frameCount)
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

	if d.Animated || d.Format == "gif" {
		delayCS := max(int(math.Round(100.0/float64(max(d.FPS, 4)))), 5)
		data, outW, outH, outFrames, downgraded, err := EncodeGIFWithSizeCap(frames, delayCS, MaxCoverBytes)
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
		out := make([]*image.RGBA, slots)
		for i := 0; i < slots; i++ {
			out[i] = GeneratePlaceholderPoster(fm, 420, 630, i+1, label)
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

type fbzFrameCache struct {
	fullHero     []*image.RGBA
	blurBackdrop []*image.RGBA
	cardCrops    []*image.RGBA
	thumbCrops   []*image.RGBA
	trailerHero  []*image.RGBA
}

func newFBZFrameCache(spec FBZStyleSpec, d DesignSchema, w, h int, posters []*image.RGBA, frameCount int, hasCustomBg bool) *fbzFrameCache {
	c := &fbzFrameCache{}
	scaleY := float64(h) / float64(DefaultCanvasHeight)
	n := len(posters)
	if n == 0 {
		return c
	}
	switch spec.ID {
	case "fbz_prologue":
		cols := 6
		gap := max(int(14*scaleY), 6)
		stripW := (w - gap*(cols+1)) / cols
		cardH := int(float64(h) * 0.84)
		c.cardCrops = make([]*image.RGBA, n)
		for i, p := range posters {
			c.cardCrops[i] = SmartCrop(p, stripW, cardH, false)
		}
	case "fbz_imax":
		cardW := int(float64(w) * 0.24)
		cardH := int(float64(cardW) * 1.44)
		if !hasCustomBg {
			c.fullHero = make([]*image.RGBA, n)
		}
		c.cardCrops = make([]*image.RGBA, n)
		bright := 0.82 * clampFloat(d.Background.Brightness, 0.3, 1.8)
		if frameCount <= 1 {
			if !hasCustomBg {
				hero := SmartCrop(posters[0], w, h, false)
				AdjustBrightness(hero, bright)
				c.fullHero[0] = hero
			}
			nextIdx := 1 % n
			c.cardCrops[nextIdx] = SmartCrop(posters[nextIdx], cardW, cardH, false)
		} else {
			for i, p := range posters {
				if !hasCustomBg {
					hero := SmartCrop(p, w, h, false)
					AdjustBrightness(hero, bright)
					c.fullHero[i] = hero
				}
				c.cardCrops[i] = SmartCrop(p, cardW, cardH, false)
			}
		}
	case "fbz_404":
		c.fullHero = make([]*image.RGBA, n)
		if frameCount <= 1 {
			c.fullHero[0] = SmartCrop(posters[0], w, h, false)
		} else {
			for i, p := range posters {
				c.fullHero[i] = SmartCrop(p, w, h, false)
			}
		}
	case "fbz_trailer":
		tw := int(float64(w) * 0.66)
		c.trailerHero = make([]*image.RGBA, n)
		if frameCount <= 1 {
			c.trailerHero[0] = SmartCrop(posters[0], tw, h, false)
		} else {
			for i, p := range posters {
				c.trailerHero[i] = SmartCrop(p, tw, h, false)
			}
		}
	case "fbz_surround":
		cardW := int(float64(w) * 0.19)
		cardH := int(float64(cardW) * 1.48)
		c.cardCrops = make([]*image.RGBA, n)
		for i, p := range posters {
			c.cardCrops[i] = SmartCrop(p, cardW, cardH, false)
		}
	case "fbz_depth":
		cardW := int(float64(w) * 0.25)
		cardH := int(float64(cardW) * 1.46)
		c.cardCrops = make([]*image.RGBA, n)
		for i, p := range posters {
			c.cardCrops[i] = SmartCrop(p, cardW, cardH, false)
		}
	case "fbz_detail":
		mainW := int(float64(w) * 0.20)
		mainH := int(float64(mainW) * 1.46)
		thumbW := int(float64(w) * 0.145)
		thumbH := int(float64(thumbW) * 0.62)
		blurRad := d.Background.Blur
		if blurRad <= 0 {
			blurRad = 14
		}
		if !hasCustomBg {
			c.blurBackdrop = make([]*image.RGBA, n)
		}
		c.cardCrops = make([]*image.RGBA, n)
		c.thumbCrops = make([]*image.RGBA, n)
		bright := 0.44 * clampFloat(d.Background.Brightness, 0.3, 1.8)
		for i, p := range posters {
			c.thumbCrops[i] = SmartCrop(p, thumbW, thumbH, false)
			if frameCount <= 1 && i != 0 {
				continue
			}
			if !hasCustomBg {
				bg := FastBlur(SmartCrop(p, w, h, false), blurRad)
				AdjustBrightness(bg, bright)
				c.blurBackdrop[i] = bg
			}
			c.cardCrops[i] = SmartCrop(p, mainW, mainH, false)
		}
	default: // fbz_fan
		cardW := int(float64(w) * 0.17)
		cardH := int(float64(cardW) * 1.48)
		c.cardCrops = make([]*image.RGBA, n)
		for i, p := range posters {
			c.cardCrops[i] = SmartCrop(p, cardW, cardH, false)
		}
	}
	return c
}

func resolveFBZOverlay(d OverlayConfig, defColor string, defOpacity float64, defDir string, defVignette float64) OverlayConfig {
	def := DefaultDesign().Overlay
	out := OverlayConfig{
		Color:     defColor,
		Opacity:   defOpacity,
		Direction: defDir,
		Vignette:  defVignette,
	}
	if strings.TrimSpace(d.Color) != "" && !strings.EqualFold(strings.TrimSpace(d.Color), def.Color) {
		out.Color = d.Color
	}
	if math.Abs(d.Opacity-def.Opacity) > 0.01 {
		out.Opacity = d.Opacity
	}
	if strings.TrimSpace(d.Direction) != "" && !strings.EqualFold(strings.TrimSpace(d.Direction), def.Direction) {
		out.Direction = d.Direction
	}
	if math.Abs(d.Vignette-def.Vignette) > 0.01 {
		out.Vignette = d.Vignette
	}
	return out
}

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
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	accent := ParseHexColor(spec.Accent, color.NRGBA{99, 102, 241, 255})
	titleCol := ParseHexColor(d.Title.Color, color.NRGBA{255, 255, 255, 255})
	subCol := ParseHexColor(d.Subtitle.Color, color.NRGBA{203, 213, 225, 255})
	scaleY := float64(h) / float64(DefaultCanvasHeight)
	titleVisible := d.Title.Visible == nil || *d.Title.Visible
	subVisible := (d.Subtitle.Visible == nil || *d.Subtitle.Visible) && subtitle != ""
	titleWeight := d.Title.Weight
	if titleWeight <= 0 {
		titleWeight = 800
	}
	titleShadow := d.Title.Shadow
	if titleShadow <= 0 {
		titleShadow = 0.85
	}
	cardRad := max(int(float64(d.Posters.Radius)*scaleY), 6)
	cardOp := clampFloat(d.Posters.Opacity, 0.2, 1.0)

	switch spec.ID {
	case "fbz_prologue":
		// 1. 序幕: 6-slot full-screen vertical gallery unfolding + wave glide + title fade-in
		paintFBZBase(dst, d, bgImg)
		cols := 6
		gap := max(int(14*scaleY), 6)
		stripW := (w - gap*(cols+1)) / cols
		shift := t * float64(cols)
		activeGlowPos := math.Mod(t*float64(cols), float64(cols))
		for i := 0; i < cols; i++ {
			idx := (i + int(math.Floor(shift))) % len(posters)
			x := gap + i*(stripW+gap)
			// Continuous alternating wave + subtle horizontal breathing sway.
			phase := 2 * math.Pi * (t + float64(i)*0.18)
			wave := math.Sin(phase) * float64(h) * 0.075
			cardH := int(float64(h) * 0.84)
			y := (h-cardH)/2 + int(wave)
			crop := cache.cardCrops[idx]
			distToBeam := math.Abs(float64(i) - activeGlowPos)
			if distToBeam > float64(cols)/2 {
				distToBeam = float64(cols) - distToBeam
			}
			if distToBeam < 1.2 {
				clone := ToRGBA(crop)
				AdjustBrightness(clone, 1.0+0.18*(1.0-distToBeam/1.2))
				crop = clone
			}
			rounded := RoundCardImage(crop, cardRad, 0.95*cardOp)
			draw.Draw(dst, image.Rect(x, y, x+stripW, y+cardH), rounded, image.Point{}, draw.Over)
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#060812", 0.62, "bottom", 0.52))
		// Animated luminous accent bar sweeping beneath the gallery.
		beamW := max(int(float64(w)*0.22), 96)
		beamX := int((float64(w)+float64(beamW))*t) - beamW
		FillRoundedRect(dst, beamX, int(float64(h)*0.96), beamW, max(int(6*scaleY), 3), 3, accent, color.NRGBA{}, 0)
		fade := 0.76 + 0.24*math.Sin(t*2*math.Pi)
		tCol := titleCol
		tCol.A = clampUint8(float64(tCol.A) * fade)
		drawBadgePill(fm, dst, badgeText, float64(w)*0.5, float64(h)*0.68, d.Badge, scaleY, "center")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.5, float64(h)*0.81, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * scaleY, Color: tCol,
				Weight: titleWeight, LetterSpacing: math.Max(d.Title.LetterSpacing, 2) * scaleY, ShadowAlpha: titleShadow, Align: "center", MaxWidth: float64(w) * 0.86,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.5, float64(h)*0.89, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 5 * scaleY, ShadowAlpha: 0.6, Align: "center", MaxWidth: float64(w) * 0.8,
			})
		}

	case "fbz_imax":
		// 2. 巨幕: 4-slot full-bleed hero backdrop + bold title + floating glass spotlight poster card
		heroIdx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		nextIdx := (heroIdx + 1) % len(posters)
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			hero := cache.fullHero[heroIdx]
			// Smooth cinematic parallax pan on backdrop so every frame glides smoothly.
			panX := int(math.Sin(t*2*math.Pi) * float64(w) * 0.025)
			panY := int(math.Cos(t*2*math.Pi) * float64(h) * 0.015)
			for y := 0; y < h; y++ {
				sy := min(max(y+panY, 0), h-1)
				for x := 0; x < w; x++ {
					sx := min(max(x+panX, 0), w-1)
					so := hero.PixOffset(sx, sy)
					do := dst.PixOffset(x, y)
					dst.Pix[do+0] = hero.Pix[so+0]
					dst.Pix[do+1] = hero.Pix[so+1]
					dst.Pix[do+2] = hero.Pix[so+2]
					dst.Pix[do+3] = 255
				}
			}
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#070912", 0.74, "left", 0.55))

		// Continuous luminous spotlight & glass poster card glide + tilt.
		localT := math.Mod(t*float64(len(posters)), 1.0)
		slide := math.Sin(localT * math.Pi)
		wave := math.Sin(t * 2 * math.Pi)
		waveCos := math.Cos(t * 2 * math.Pi)
		cardW := int(float64(w) * 0.24)
		cardH := int(float64(cardW) * 1.44)
		cx := float64(w)*0.73 - 10 + waveCos*float64(w)*0.022
		cy := float64(h)*0.50 + (1-slide)*float64(h)*0.085 + wave*float64(h)*0.025
		cardAngle := -4.5 + wave*3.2
		cardScale := 0.96 + 0.07*slide

		// Subtle travelling diagonal cinema light beam across right half.
		beamCenter := float64(w) * (0.28 + 0.72*t)
		beamSpan := float64(w) * 0.14
		for y := 0; y < h; y += 2 {
			slant := float64(y) * 0.35
			minX := max(int(beamCenter-beamSpan-slant), 0)
			maxX := min(int(beamCenter+beamSpan-slant), w)
			for x := minX; x < maxX; x++ {
				dist := math.Abs(float64(x) + slant - beamCenter)
				k := 1.0 - dist/beamSpan
				if k > 0 {
					a := 0.11 * k * k
					blendPixel(dst, x, y, accent.R, accent.G, accent.B, a)
					if y+1 < h {
						blendPixel(dst, x, y+1, accent.R, accent.G, accent.B, a)
					}
				}
			}
		}

		// Render aligned luminous backing card with identical angle/scale as the poster card.
		pad := max(int(12*scaleY), 6)
		frame := image.NewRGBA(image.Rect(0, 0, cardW+pad*2, cardH+pad*2))
		FillRoundedRect(frame, 0, 0, cardW+pad*2, cardH+pad*2, cardRad+pad/2,
			color.NRGBA{255, 255, 255, 28}, color.NRGBA{255, 255, 255, 112}, 2)
		CompositeCard(dst, frame, cx, cy, cardAngle, cardScale, 0.94, cardRad+pad/2)
		CompositeCard(dst, cache.cardCrops[nextIdx], cx, cy, cardAngle, cardScale, 0.98*cardOp, cardRad)

		// Bold left typography + animated pulsing IMAX accent bar.
		accentW := max(int((76+34*(0.5+0.5*wave))*scaleY), 32)
		FillRoundedRect(dst, int(float64(w)*0.07), int(float64(h)*0.33), accentW, max(int(8*scaleY), 4), 4, accent, color.NRGBA{}, 0)
		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.27, d.Badge, scaleY, "left")
		titleFont := strings.TrimSpace(d.Title.Font)
		if titleFont == "" || titleFont == "auto" {
			titleFont = "heavy"
		}
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.50, textDrawOptions{
				FontKey: titleFont, Size: float64(d.Title.Size) * 1.08 * scaleY, Color: titleCol,
				Weight: max(titleWeight, 800), LetterSpacing: d.Title.LetterSpacing * scaleY, ShadowAlpha: titleShadow, Align: "left", MaxWidth: float64(w) * 0.52,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.072, float64(h)*0.61, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 5 * scaleY, ShadowAlpha: 0.65, Align: "left", MaxWidth: float64(w) * 0.5,
			})
		}

	case "fbz_404":
		// 3. 404: pure black (or custom bg) backdrop, giant "404" cutout with flowing poster + signal glitch flash
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
			ApplyOverlayScrim(dst, OverlayConfig{Color: "#050509", Opacity: 0.72, Direction: "full", Vignette: 0.5})
		} else {
			draw.Draw(dst, dst.Bounds(), image.NewUniform(color.RGBA{8, 8, 12, 255}), image.Point{}, draw.Src)
		}
		idx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		hero := cache.fullHero[idx]
		flashWindow := math.Mod(t*4.0, 1.0)
		if flashWindow > 0.78 {
			// Signal glitch flash revealing full hero with animated horizontal scanlines & RGB shift.
			shiftPx := int(math.Sin(t*12*math.Pi) * float64(w) * 0.025)
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					sx := (x + shiftPx + w) % w
					ho := hero.PixOffset(sx, y)
					do := dst.PixOffset(x, y)
					dst.Pix[do+0] = hero.Pix[ho+0]
					dst.Pix[do+1] = hero.Pix[ho+1]
					dst.Pix[do+2] = hero.Pix[ho+2]
					dst.Pix[do+3] = 255
				}
			}
			scanPhase := int(t*24) % 6
			for y := scanPhase; y < h; y += 6 {
				for x := 0; x < w; x++ {
					blendPixel(dst, x, y, 255, 60, 80, 0.22)
				}
			}
		} else {
			// Cutout giant "404" showing continuously scrolling artwork inside the glyph silhouette.
			mask := fm.DrawTextMask(w, h, "404", float64(w)*0.5, float64(h)*0.66, textDrawOptions{
				FontKey: "heavy", Size: float64(h) * 0.56, Weight: 900, LetterSpacing: 16 * scaleY, Align: "center",
			})
			scrollX := int(t * float64(w) * 0.85)
			scrollY := int(math.Sin(t*2*math.Pi) * float64(h) * 0.12)
			glitchOff := 0
			if flashWindow > 0.55 {
				glitchOff = int(18 * scaleY * math.Sin(t*16*math.Pi))
			}
			for y := 0; y < h; y++ {
				sy := (y + scrollY + h) % h
				for x := 0; x < w; x++ {
					mo := mask.PixOffset(x, y)
					a := float64(mask.Pix[mo+3]) / 255.0
					if a <= 0.02 {
						continue
					}
					sx := (x + scrollX + glitchOff + w*2) % w
					ho := hero.PixOffset(sx, sy)
					blendPixel(dst, x, y, hero.Pix[ho+0], hero.Pix[ho+1], hero.Pix[ho+2], a)
				}
			}
			// Dual animated RGB glitch scan bars moving smoothly across frame.
			barY1 := int(float64(h) * math.Mod(t*2.0+0.15, 1.0))
			barY2 := int(float64(h) * math.Mod(1.0-t*1.5+0.6, 1.0))
			FillRoundedRect(dst, 0, barY1, w, max(int(6*scaleY), 3), 0, color.NRGBA{239, 68, 68, 145}, color.NRGBA{}, 0)
			FillRoundedRect(dst, 0, barY2, w, max(int(4*scaleY), 2), 0, color.NRGBA{56, 189, 248, 115}, color.NRGBA{}, 0)
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#000000", 0.32, "bottom", 0.4))
		drawBadgePill(fm, dst, badgeText, float64(w)*0.5, float64(h)*0.14, d.Badge, scaleY, "center")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.5, float64(h)*0.84, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.72 * scaleY, Color: titleCol,
				Weight: titleWeight, LetterSpacing: math.Max(d.Title.LetterSpacing, 3) * scaleY, ShadowAlpha: titleShadow, Align: "center", MaxWidth: float64(w) * 0.84,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.5, float64(h)*0.91, textDrawOptions{
				FontKey: "wide", Size: float64(d.Subtitle.Size) * 0.85 * scaleY, Color: accent,
				Weight: 700, LetterSpacing: 5 * scaleY, Align: "center", MaxWidth: float64(w) * 0.75,
			})
		}

	case "fbz_trailer":
		// 4. 预告: right parallelogram hero with continuous kinetic pan + neon sweep divider + sequentially lit slanted ticks
		paintFBZBase(dst, d, bgImg)
		idx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		hero := cache.trailerHero[idx]
		// Continuous subtle breathing of the diagonal split and smooth horizontal pan inside hero.
		skew := float64(h) * 0.16
		splitDrift := math.Sin(t*2*math.Pi) * float64(w) * 0.022
		leftTop := float64(w)*0.44 + splitDrift
		heroPanX := int(math.Sin(t*2*math.Pi)*float64(w)*0.045) + int(t*float64(hero.Bounds().Dx())*0.18)
		heroPanY := int(math.Cos(t*2*math.Pi) * float64(h) * 0.02)
		hw := hero.Bounds().Dx()
		for y := 0; y < h; y++ {
			ny := float64(y) / float64(max(h-1, 1))
			edgeX := leftTop - ny*skew
			sy := min(max(y+heroPanY, 0), h-1)
			for x := int(edgeX) - 2; x < w; x++ {
				if x < 0 {
					continue
				}
				cov := clampFloat(float64(x)-edgeX, 0, 1)
				if cov <= 0 {
					continue
				}
				sx := (x - int(leftTop-skew) + heroPanX + hw*2) % hw
				ho := hero.PixOffset(sx, sy)
				blendPixel(dst, x, y, hero.Pix[ho+0], hero.Pix[ho+1], hero.Pix[ho+2], cov)
			}
		}
		// Diagonal neon divider line with animated bright energy pulse travelling down the edge.
		pulseY := t * float64(h)
		pulseSpan := float64(h) * 0.22
		for y := 0; y < h; y++ {
			ny := float64(y) / float64(max(h-1, 1))
			ex := int(leftTop - ny*skew)
			dyPulse := math.Abs(float64(y) - pulseY)
			if dyPulse > float64(h)/2 {
				dyPulse = float64(h) - dyPulse
			}
			boost := clampFloat(1.0-dyPulse/pulseSpan, 0, 1)
			rCol := clampUint8(float64(accent.R) + (255-float64(accent.R))*boost*0.75)
			gCol := clampUint8(float64(accent.G) + (255-float64(accent.G))*boost*0.75)
			bCol := clampUint8(float64(accent.B) + (255-float64(accent.B))*boost*0.75)
			halfW := 3 + int(boost*3)
			for dx := -halfW; dx <= halfW; dx++ {
				px := ex + dx
				if px >= 0 && px < w {
					blendPixel(dst, px, y, rCol, gCol, bCol, 0.94)
				}
			}
		}

		// Bottom-left slanted indicator ticks lighting up with continuous smooth progress.
		tickCount := max(len(posters), 4)
		continuousTick := t * float64(tickCount)
		for i := 0; i < tickCount; i++ {
			tx := int(float64(w)*0.07) + i*int(44*scaleY)
			ty := int(float64(h) * 0.78)
			fillFrac := clampFloat(continuousTick-float64(i)+0.35, 0, 1)
			col := color.NRGBA{
				R: clampUint8(255*(1-fillFrac) + float64(accent.R)*fillFrac),
				G: clampUint8(255*(1-fillFrac) + float64(accent.G)*fillFrac),
				B: clampUint8(255*(1-fillFrac) + float64(accent.B)*fillFrac),
				A: clampUint8(60 + 195*fillFrac),
			}
			tickH := int((32 + 10*fillFrac) * scaleY)
			for dy := 0; dy < tickH; dy++ {
				sx := tx - dy/3
				for dx := 0; dx < max(int(12*scaleY), 5); dx++ {
					if sx+dx >= 0 && sx+dx < w && ty+dy >= 0 && ty+dy < h {
						blendPixel(dst, sx+dx, ty+dy, col.R, col.G, col.B, float64(col.A)/255.0)
					}
				}
			}
		}

		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.27, d.Badge, scaleY, "left")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.48, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.92 * scaleY, Color: titleCol,
				Weight: titleWeight, LetterSpacing: d.Title.LetterSpacing * scaleY, ShadowAlpha: titleShadow, Align: "left", MaxWidth: float64(w) * 0.34,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.07, float64(h)*0.58, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.9 * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 4 * scaleY, Align: "left", MaxWidth: float64(w) * 0.34,
			})
		}

	case "fbz_surround":
		// 5. 环幕: 6-slot curved panoramic arc rotating smoothly + centered title
		paintFBZBase(dst, d, bgImg)
		n := len(posters)
		type item struct {
			idx   int
			z     float64
			x, y  float64
			angle float64
			scale float64
		}
		items := make([]item, 0, n)
		for i := 0; i < n; i++ {
			theta := (float64(i)/float64(n) + t) * 2 * math.Pi
			z := math.Cos(theta) // -1 back .. +1 front
			x := float64(w)*0.5 + math.Sin(theta)*float64(w)*0.43
			y := float64(h)*0.45 - z*float64(h)*0.075
			sc := 0.70 + 0.40*(z+1)/2
			ang := math.Sin(theta) * 11.0
			items = append(items, item{idx: i, z: z, x: x, y: y, angle: ang, scale: sc})
		}
		// Painter's algorithm: draw farthest first.
		for pass := 0; pass < len(items); pass++ {
			for j := pass + 1; j < len(items); j++ {
				if items[j].z < items[pass].z {
					items[pass], items[j] = items[j], items[pass]
				}
			}
		}
		for _, it := range items {
			op := (0.55 + 0.45*(it.z+1)/2) * cardOp
			CompositeCard(dst, cache.cardCrops[it.idx], it.x, it.y, it.angle, it.scale, op, cardRad)
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#060812", 0.55, "bottom", 0.48))
		drawBadgePill(fm, dst, badgeText, float64(w)*0.5, float64(h)*0.72, d.Badge, scaleY, "center")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.5, float64(h)*0.84, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.92 * scaleY, Color: titleCol,
				Weight: titleWeight, LetterSpacing: math.Max(d.Title.LetterSpacing, 2) * scaleY, ShadowAlpha: titleShadow, Align: "center", MaxWidth: float64(w) * 0.82,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.5, float64(h)*0.91, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.85 * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 5 * scaleY, Align: "center", MaxWidth: float64(w) * 0.78,
			})
		}

	case "fbz_depth":
		// 6. 景深: 5-slot receding stacked cards, front card flying smoothly toward camera
		paintFBZBase(dst, d, bgImg)
		n := len(posters)
		cycle := t * float64(n)
		baseIdx := int(math.Floor(cycle)) % n
		prog := cycle - math.Floor(cycle)

		// Draw receding depth layers from back (depth=n-1) to front (depth=0).
		for depth := n - 1; depth >= 0; depth-- {
			idx := (baseIdx + depth) % n
			effDepth := float64(depth) - prog
			sc := 1.0 - effDepth*0.13
			if effDepth < 0 {
				// Front card zooms smoothly toward viewer and fades out.
				sc = 1.0 + (-effDepth)*0.52
			}
			cx := float64(w)*0.68 - effDepth*float64(w)*0.06
			cy := float64(h)*0.52 - effDepth*float64(h)*0.03
			op := clampFloat(1.0-effDepth*0.15, 0.25, 1.0) * cardOp
			if effDepth < 0 {
				op = clampFloat(1.0-(-effDepth)*1.15, 0, 1) * cardOp
			}
			CompositeCard(dst, cache.cardCrops[idx], cx, cy, -6+effDepth*2.8, sc, op, cardRad)
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#080A16", 0.58, "left", 0.4))
		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.30, d.Badge, scaleY, "left")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.50, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.95 * scaleY, Color: titleCol,
				Weight: titleWeight, LetterSpacing: d.Title.LetterSpacing * scaleY, ShadowAlpha: titleShadow, Align: "left", MaxWidth: float64(w) * 0.42,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.07, float64(h)*0.60, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.9 * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 4 * scaleY, Align: "left", MaxWidth: float64(w) * 0.42,
			})
		}

	case "fbz_detail":
		// 7. 详情: blurred backdrop + floating featured poster card + right title & pulsing play button + bottom thumbnail strip shifting left
		idx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		if bgImg != nil {
			draw.Draw(dst, dst.Bounds(), bgImg, image.Point{}, draw.Src)
		} else {
			draw.Draw(dst, dst.Bounds(), cache.blurBackdrop[idx], image.Point{}, draw.Src)
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#090B14", 0.35, "left", 0.35))

		// Featured poster on left-upper area with subtle continuous float.
		floatY := math.Sin(t*2*math.Pi) * float64(h) * 0.022
		floatAng := math.Sin(t*2*math.Pi) * 2.0
		CompositeCard(dst, cache.cardCrops[idx], float64(w)*0.18, float64(h)*0.38+floatY, floatAng, 1.0, 0.99*cardOp, cardRad)

		// Right side title + play button pill.
		drawBadgePill(fm, dst, badgeText, float64(w)*0.33, float64(h)*0.21, d.Badge, scaleY, "left")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.33, float64(h)*0.37, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.85 * scaleY, Color: titleCol,
				Weight: titleWeight, LetterSpacing: d.Title.LetterSpacing * scaleY, ShadowAlpha: titleShadow, Align: "left", MaxWidth: float64(w) * 0.60,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.33, float64(h)*0.46, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.85 * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 3 * scaleY, Align: "left", MaxWidth: float64(w) * 0.58,
			})
		}
		// Play CTA button with subtle luminous shimmer sweep.
		btnX, btnY := int(float64(w)*0.33), int(float64(h)*0.52)
		btnW, btnH := max(int(180*scaleY), 96), max(int(54*scaleY), 30)
		FillRoundedRect(dst, btnX, btnY, btnW, btnH, btnH/2, accent, color.NRGBA{255, 255, 255, 96}, 1.5)
		shimmerX := btnX + int(float64(btnW)*math.Mod(t*2.0, 1.0))
		shimmerW := max(btnW/5, 16)
		FillRoundedRect(dst, min(shimmerX, btnX+btnW-shimmerW), btnY+3, shimmerW, max(btnH-6, 4), btnH/2, color.NRGBA{255, 255, 255, 42}, color.NRGBA{}, 0)
		fm.DrawText(dst, "▶  立即观看", float64(btnX+btnW/2), float64(btnY)+float64(btnH)*0.67, textDrawOptions{
			FontKey: "stream", Size: float64(btnH) * 0.44, Color: color.NRGBA{255, 255, 255, 255}, Weight: 700, Align: "center",
		})

		// Bottom thumbnail strip smoothly shifting left seamlessly.
		thumbW := int(float64(w) * 0.145)
		thumbH := int(float64(thumbW) * 0.62)
		gap := max(int(18*scaleY), 8)
		stride := thumbW + gap
		totalCycle := len(posters) * stride
		shiftPx := int(math.Round(t * float64(totalCycle)))
		baseY := int(float64(h) * 0.74)
		maxIdx := len(posters) + w/max(stride, 1) + 2
		for i := -1; i <= maxIdx; i++ {
			tx := int(float64(w)*0.07) + i*stride - (shiftPx % totalCycle)
			if tx+thumbW < 0 || tx > w {
				continue
			}
			pIdx := ((i % len(posters)) + len(posters)) % len(posters)
			rounded := RoundCardImage(cache.thumbCrops[pIdx], max(int(12*scaleY), 6), 0.94*cardOp)
			draw.Draw(dst, image.Rect(tx, baseY, tx+thumbW, baseY+thumbH), rounded, image.Point{}, draw.Over)
		}

	default: // "fbz_fan"
		// 8. 扇面: 8-slot vertical posters arranged along a grand circular fan with elastic bounce & ripple
		paintFBZBase(dst, d, bgImg)
		n := len(posters)
		pivotX := float64(w) * 0.66
		pivotY := float64(h) * 1.24
		radius := float64(h) * 0.76
		// Elastic bounce oscillation with harmonic rebound.
		bounce := math.Sin(t*2*math.Pi)*13.5 + math.Sin(t*4*math.Pi)*3.2
		for i := 0; i < n; i++ {
			u := float64(i)/float64(max(n-1, 1)) - 0.5 // -0.5 .. +0.5
			ripple := math.Sin(t*2*math.Pi+u*2.8) * 2.4
			deg := u*64.0 + bounce + ripple
			rad := deg * math.Pi / 180.0
			rDyn := radius + math.Cos(t*2*math.Pi+u*2.2)*float64(h)*0.018
			cx := pivotX + math.Sin(rad)*rDyn
			cy := pivotY - math.Cos(rad)*rDyn
			CompositeCard(dst, cache.cardCrops[i], cx, cy, deg, 1.0, 0.97*cardOp, cardRad)
		}
		ApplyOverlayScrim(dst, resolveFBZOverlay(d.Overlay, "#080A14", 0.68, "left", 0.45))
		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.29, d.Badge, scaleY, "left")
		if titleVisible {
			fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.50, textDrawOptions{
				FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.95 * scaleY, Color: titleCol,
				Weight: titleWeight, LetterSpacing: d.Title.LetterSpacing * scaleY, ShadowAlpha: titleShadow, Align: "left", MaxWidth: float64(w) * 0.44,
			})
		}
		if subVisible {
			fm.DrawText(dst, subtitle, float64(w)*0.07, float64(h)*0.60, textDrawOptions{
				FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.9 * scaleY, Color: subCol,
				Weight: 600, LetterSpacing: 4 * scaleY, Align: "left", MaxWidth: float64(w) * 0.42,
			})
		}
	}

	return dst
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
