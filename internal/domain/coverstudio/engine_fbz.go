package coverstudio

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"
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

	w, h := d.Width, d.Height
	if d.Animated || d.Format == "gif" {
		if d.Resolution == "540p" {
			w, h = 960, 540
		} else {
			w, h = 1280, 720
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
	if subtitle == "" {
		subtitle = strings.ToUpper(spec.ID)
	}
	badgeText := resolveBadgeText(d.Badge, req.ItemCount)

	// Prepare custom background if provided.
	var bgImg *image.RGBA
	if len(req.BgBytes) > 0 {
		if dec, _, err := DecodeImage(req.BgBytes); err == nil {
			bgImg = SmartCrop(dec, w, h, !d.Animated)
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
		if frameCount < 4 {
			frameCount = 4
		}
	}

	frames := make([]*image.RGBA, frameCount)
	for f := 0; f < frameCount; f++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t := 0.0
		if frameCount > 1 {
			t = float64(f) / float64(frameCount)
		}
		frames[f] = renderFBZFrame(fm, spec, d, w, h, t, title, subtitle, badgeText, bgImg, posters)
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
) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	accent := ParseHexColor(spec.Accent, color.NRGBA{99, 102, 241, 255})
	titleCol := ParseHexColor(d.Title.Color, color.NRGBA{255, 255, 255, 255})
	subCol := ParseHexColor(d.Subtitle.Color, color.NRGBA{203, 213, 225, 255})
	scaleY := float64(h) / float64(DefaultCanvasHeight)

	switch spec.ID {
	case "fbz_prologue":
		// 1. 序幕: 6-slot full-screen vertical gallery unfolding + title fade-in
		paintFBZBase(dst, d, bgImg)
		cols := 6
		gap := max(int(14*scaleY), 6)
		stripW := (w - gap*(cols+1)) / cols
		shift := t * float64(cols)
		for i := 0; i < cols; i++ {
			idx := (i + int(math.Floor(shift))) % len(posters)
			frac := shift - math.Floor(shift)
			x := gap + i*(stripW+gap)
			// Vertical wave unfold motion.
			wave := math.Sin(2*math.Pi*(t+float64(i)*0.16)) * float64(h) * 0.045
			cardH := int(float64(h) * 0.86)
			y := (h-cardH)/2 + int(wave)
			crop := SmartCrop(posters[idx], stripW, cardH, false)
			if frac > 0.7 && i == 0 {
				AdjustBrightness(crop, 0.88+0.12*(1-frac))
			}
			rounded := RoundCardImage(crop, max(int(16*scaleY), 6), 0.94)
			draw.Draw(dst, image.Rect(x, y, x+stripW, y+cardH), rounded, image.Point{}, draw.Over)
		}
		ApplyOverlayScrim(dst, OverlayConfig{Color: "#060812", Opacity: 0.62, Direction: "bottom", Vignette: 0.52})
		fade := 0.72 + 0.28*math.Sin(t*2*math.Pi)
		tCol := titleCol
		tCol.A = clampUint8(float64(tCol.A) * fade)
		drawBadgePill(fm, dst, badgeText, float64(w)*0.5, float64(h)*0.68, d.Badge, scaleY, "center")
		fm.DrawText(dst, title, float64(w)*0.5, float64(h)*0.81, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * scaleY, Color: tCol,
			Weight: 800, LetterSpacing: 3 * scaleY, ShadowAlpha: 0.85, Align: "center", MaxWidth: float64(w) * 0.86,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.5, float64(h)*0.89, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 5 * scaleY, ShadowAlpha: 0.6, Align: "center", MaxWidth: float64(w) * 0.8,
		})

	case "fbz_imax":
		// 2. 巨幕: 4-slot full-bleed hero backdrop + bold title + corner glass card sliding up
		heroIdx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		nextIdx := (heroIdx + 1) % len(posters)
		hero := SmartCrop(posters[heroIdx], w, h, false)
		AdjustBrightness(hero, 0.82)
		draw.Draw(dst, dst.Bounds(), hero, image.Point{}, draw.Src)
		ApplyOverlayScrim(dst, OverlayConfig{Color: "#070912", Opacity: 0.74, Direction: "left", Vignette: 0.55})

		// Corner glass-styled preview card sliding upward smoothly.
		localT := math.Mod(t*float64(len(posters)), 1.0)
		slide := math.Sin(localT * math.Pi)
		cardW := int(float64(w) * 0.24)
		cardH := int(float64(cardW) * 1.44)
		cx := int(float64(w)*0.72) - 10
		cy := int(float64(h)*0.52) + int((1-slide)*float64(h)*0.07)
		// Glass frame backing.
		pad := max(int(16*scaleY), 8)
		FillRoundedRect(dst, cx-cardW/2-pad, cy-cardH/2-pad, cardW+pad*2, cardH+pad*2, max(int(26*scaleY), 12),
			color.NRGBA{255, 255, 255, 32}, color.NRGBA{255, 255, 255, 92}, 2)
		cardCrop := SmartCrop(posters[nextIdx], cardW, cardH, false)
		CompositeCard(dst, cardCrop, float64(cx), float64(cy), -3.5, 1.0, 0.98, max(int(18*scaleY), 8))

		// Bold left typography + IMAX accent bar.
		FillRoundedRect(dst, int(float64(w)*0.07), int(float64(h)*0.33), max(int(88*scaleY), 32), max(int(8*scaleY), 4), 4, accent, color.NRGBA{}, 0)
		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.27, d.Badge, scaleY, "left")
		titleFont := strings.TrimSpace(d.Title.Font)
		if titleFont == "" || titleFont == "auto" {
			titleFont = "heavy"
		}
		fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.50, textDrawOptions{
			FontKey: titleFont, Size: float64(d.Title.Size) * 1.08 * scaleY, Color: titleCol,
			Weight: 900, LetterSpacing: 2 * scaleY, ShadowAlpha: 0.9, Align: "left", MaxWidth: float64(w) * 0.52,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.072, float64(h)*0.61, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 5 * scaleY, ShadowAlpha: 0.65, Align: "left", MaxWidth: float64(w) * 0.5,
		})

	case "fbz_404":
		// 3. 404: pure black backdrop, giant "404" cutout showing poster through + signal glitch flash to full image
		draw.Draw(dst, dst.Bounds(), image.NewUniform(color.RGBA{8, 8, 12, 255}), image.Point{}, draw.Src)
		idx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		hero := SmartCrop(posters[idx], w, h, false)
		flashWindow := math.Mod(t*4.0, 1.0)
		if flashWindow > 0.78 {
			// Signal glitch flash revealing full hero with horizontal scanlines.
			draw.Draw(dst, dst.Bounds(), hero, image.Point{}, draw.Src)
			for y := 0; y < h; y += 6 {
				for x := 0; x < w; x++ {
					blendPixel(dst, x, y, 255, 60, 80, 0.16)
				}
			}
		} else {
			// Cutout giant "404" showing poster inside the glyph silhouette.
			mask := fm.DrawTextMask(w, h, "404", float64(w)*0.5, float64(h)*0.66, textDrawOptions{
				FontKey: "heavy", Size: float64(h) * 0.56, Weight: 900, LetterSpacing: 16 * scaleY, Align: "center",
			})
			glitchOff := 0
			if flashWindow > 0.65 {
				glitchOff = int(14 * scaleY)
			}
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					mo := mask.PixOffset(x, y)
					a := float64(mask.Pix[mo+3]) / 255.0
					if a <= 0.02 {
						continue
					}
					sx := min(max(x+glitchOff, 0), w-1)
					ho := hero.PixOffset(sx, y)
					blendPixel(dst, x, y, hero.Pix[ho+0], hero.Pix[ho+1], hero.Pix[ho+2], a)
				}
			}
			// Subtle RGB glitch bar.
			barY := int(float64(h) * (0.2 + 0.6*math.Mod(t*3.7, 1.0)))
			FillRoundedRect(dst, 0, barY, w, max(int(4*scaleY), 2), 0, color.NRGBA{239, 68, 68, 120}, color.NRGBA{}, 0)
		}
		ApplyOverlayScrim(dst, OverlayConfig{Color: "#000000", Opacity: 0.32, Direction: "bottom", Vignette: 0.4})
		fm.DrawText(dst, title, float64(w)*0.5, float64(h)*0.84, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.72 * scaleY, Color: titleCol,
			Weight: 800, LetterSpacing: 4 * scaleY, ShadowAlpha: 0.85, Align: "center", MaxWidth: float64(w) * 0.84,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.5, float64(h)*0.91, textDrawOptions{
			FontKey: "wide", Size: float64(d.Subtitle.Size) * 0.85 * scaleY, Color: accent,
			Weight: 700, LetterSpacing: 5 * scaleY, Align: "center", MaxWidth: float64(w) * 0.75,
		})

	case "fbz_trailer":
		// 4. 预告: right parallelogram hero + bottom-left diagonal ticks lighting up sequentially
		paintFBZBase(dst, d, bgImg)
		idx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		hero := SmartCrop(posters[idx], int(float64(w)*0.66), h, false)
		// Paint clipped parallelogram on right half.
		skew := float64(h) * 0.16
		leftTop := float64(w) * 0.44
		for y := 0; y < h; y++ {
			ny := float64(y) / float64(max(h-1, 1))
			edgeX := leftTop - ny*skew
			for x := int(edgeX) - 2; x < w; x++ {
				if x < 0 {
					continue
				}
				cov := clampFloat(float64(x)-edgeX, 0, 1)
				if cov <= 0 {
					continue
				}
				sx := min(max(x-int(leftTop-skew), 0), hero.Bounds().Dx()-1)
				ho := hero.PixOffset(sx, y)
				blendPixel(dst, x, y, hero.Pix[ho+0], hero.Pix[ho+1], hero.Pix[ho+2], cov)
			}
		}
		// Diagonal neon divider line.
		for y := 0; y < h; y++ {
			ny := float64(y) / float64(max(h-1, 1))
			ex := int(leftTop - ny*skew)
			for dx := -3; dx <= 3; dx++ {
				px := ex + dx
				if px >= 0 && px < w {
					blendPixel(dst, px, y, accent.R, accent.G, accent.B, 0.92)
				}
			}
		}

		// Bottom-left slanted indicator ticks lighting up one by one.
		tickCount := len(posters)
		activeTick := int(math.Floor(t*float64(tickCount))) % tickCount
		for i := 0; i < tickCount; i++ {
			tx := int(float64(w)*0.07) + i*int(44*scaleY)
			ty := int(float64(h) * 0.78)
			col := color.NRGBA{255, 255, 255, 55}
			if i <= activeTick {
				col = accent
			}
			for dy := 0; dy < int(36*scaleY); dy++ {
				sx := tx - dy/3
				for dx := 0; dx < max(int(12*scaleY), 5); dx++ {
					if sx+dx >= 0 && sx+dx < w && ty+dy >= 0 && ty+dy < h {
						blendPixel(dst, sx+dx, ty+dy, col.R, col.G, col.B, float64(col.A)/255.0)
					}
				}
			}
		}

		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.27, d.Badge, scaleY, "left")
		fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.48, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.92 * scaleY, Color: titleCol,
			Weight: 800, ShadowAlpha: 0.85, Align: "left", MaxWidth: float64(w) * 0.34,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.07, float64(h)*0.58, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.9 * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 4 * scaleY, Align: "left", MaxWidth: float64(w) * 0.34,
		})

	case "fbz_surround":
		// 5. 环幕: 6-slot curved panoramic arc rotating smoothly + centered title
		paintFBZBase(dst, d, bgImg)
		n := len(posters)
		cardW := int(float64(w) * 0.19)
		cardH := int(float64(cardW) * 1.48)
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
			x := float64(w)*0.5 + math.Sin(theta)*float64(w)*0.42
			y := float64(h)*0.46 - z*float64(h)*0.06
			sc := 0.72 + 0.36*(z+1)/2
			ang := math.Sin(theta) * 9.0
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
			crop := SmartCrop(posters[it.idx], cardW, cardH, false)
			op := 0.55 + 0.45*(it.z+1)/2
			CompositeCard(dst, crop, it.x, it.y, it.angle, it.scale, op, max(int(18*scaleY), 8))
		}
		ApplyOverlayScrim(dst, OverlayConfig{Color: "#060812", Opacity: 0.55, Direction: "bottom", Vignette: 0.48})
		drawBadgePill(fm, dst, badgeText, float64(w)*0.5, float64(h)*0.72, d.Badge, scaleY, "center")
		fm.DrawText(dst, title, float64(w)*0.5, float64(h)*0.84, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.92 * scaleY, Color: titleCol,
			Weight: 800, LetterSpacing: 3 * scaleY, ShadowAlpha: 0.9, Align: "center", MaxWidth: float64(w) * 0.82,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.5, float64(h)*0.91, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.85 * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 5 * scaleY, Align: "center", MaxWidth: float64(w) * 0.78,
		})

	case "fbz_depth":
		// 6. 景深: 5-slot receding stacked cards, front card flying toward camera
		paintFBZBase(dst, d, bgImg)
		n := len(posters)
		cardW := int(float64(w) * 0.25)
		cardH := int(float64(cardW) * 1.46)
		cycle := t * float64(n)
		baseIdx := int(math.Floor(cycle)) % n
		prog := cycle - math.Floor(cycle)

		// Draw receding depth layers from back (depth=n-1) to front (depth=0).
		for depth := n - 1; depth >= 0; depth-- {
			idx := (baseIdx + depth) % n
			effDepth := float64(depth) - prog
			sc := 1.0 - effDepth*0.13
			if effDepth < 0 {
				// Front card zooms toward viewer and fades out.
				sc = 1.0 + (-effDepth)*0.45
			}
			cx := float64(w)*0.68 - effDepth*float64(w)*0.055
			cy := float64(h)*0.52 - effDepth*float64(h)*0.025
			op := clampFloat(1.0-effDepth*0.15, 0.25, 1.0)
			if effDepth < 0 {
				op = clampFloat(1.0-(-effDepth)*1.15, 0, 1)
			}
			crop := SmartCrop(posters[idx], cardW, cardH, false)
			CompositeCard(dst, crop, cx, cy, -6+effDepth*2.5, sc, op, max(int(20*scaleY), 10))
		}
		ApplyOverlayScrim(dst, OverlayConfig{Color: "#080A16", Opacity: 0.58, Direction: "left", Vignette: 0.4})
		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.30, d.Badge, scaleY, "left")
		fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.50, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.95 * scaleY, Color: titleCol,
			Weight: 800, ShadowAlpha: 0.85, Align: "left", MaxWidth: float64(w) * 0.42,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.07, float64(h)*0.60, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.9 * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 4 * scaleY, Align: "left", MaxWidth: float64(w) * 0.42,
		})

	case "fbz_detail":
		// 7. 详情: blurred backdrop + featured poster card + right title & play button + bottom thumbnail strip shifting left
		idx := int(math.Floor(t*float64(len(posters)))) % len(posters)
		blurBG := FastBlur(SmartCrop(posters[idx], w, h, false), 14)
		AdjustBrightness(blurBG, 0.42)
		draw.Draw(dst, dst.Bounds(), blurBG, image.Point{}, draw.Src)

		// Featured poster on left-upper area.
		mainW := int(float64(w) * 0.20)
		mainH := int(float64(mainW) * 1.46)
		mainCrop := SmartCrop(posters[idx], mainW, mainH, false)
		CompositeCard(dst, mainCrop, float64(w)*0.18, float64(h)*0.38, 0, 1.0, 0.99, max(int(20*scaleY), 10))

		// Right side title + play button pill.
		drawBadgePill(fm, dst, badgeText, float64(w)*0.33, float64(h)*0.21, d.Badge, scaleY, "left")
		fm.DrawText(dst, title, float64(w)*0.33, float64(h)*0.37, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.85 * scaleY, Color: titleCol,
			Weight: 800, ShadowAlpha: 0.85, Align: "left", MaxWidth: float64(w) * 0.60,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.33, float64(h)*0.46, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.85 * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 3 * scaleY, Align: "left", MaxWidth: float64(w) * 0.58,
		})
		// Play CTA button.
		btnX, btnY := int(float64(w)*0.33), int(float64(h)*0.52)
		btnW, btnH := max(int(180*scaleY), 96), max(int(54*scaleY), 30)
		FillRoundedRect(dst, btnX, btnY, btnW, btnH, btnH/2, accent, color.NRGBA{255, 255, 255, 80}, 1.5)
		fm.DrawText(dst, "▶  立即观看", float64(btnX+btnW/2), float64(btnY)+float64(btnH)*0.67, textDrawOptions{
			FontKey: "stream", Size: float64(btnH) * 0.44, Color: color.NRGBA{255, 255, 255, 255}, Weight: 700, Align: "center",
		})

		// Bottom thumbnail strip smoothly shifting left.
		thumbW := int(float64(w) * 0.145)
		thumbH := int(float64(thumbW) * 0.62)
		gap := max(int(18*scaleY), 8)
		stride := thumbW + gap
		shiftPx := int(t * float64(len(posters)) * float64(stride))
		baseY := int(float64(h) * 0.74)
		for i := 0; i < len(posters)+2; i++ {
			p := posters[i%len(posters)]
			tx := int(float64(w)*0.07) + i*stride - (shiftPx % (len(posters) * stride))
			if tx+thumbW < 0 || tx > w {
				continue
			}
			crop := SmartCrop(p, thumbW, thumbH, false)
			rounded := RoundCardImage(crop, max(int(12*scaleY), 6), 0.94)
			draw.Draw(dst, image.Rect(tx, baseY, tx+thumbW, baseY+thumbH), rounded, image.Point{}, draw.Over)
		}

	default: // "fbz_fan"
		// 8. 扇面: 8-slot vertical posters arranged along a grand circular fan with elastic bounce
		paintFBZBase(dst, d, bgImg)
		n := len(posters)
		cardW := int(float64(w) * 0.17)
		cardH := int(float64(cardW) * 1.48)
		pivotX := float64(w) * 0.66
		pivotY := float64(h) * 1.24
		radius := float64(h) * 0.76
		// Elastic bounce oscillation.
		bounce := math.Sin(t*2*math.Pi)*10.0 + math.Sin(t*4*math.Pi)*2.5
		for i := 0; i < n; i++ {
			u := float64(i)/float64(max(n-1, 1)) - 0.5 // -0.5 .. +0.5
			deg := u*62.0 + bounce
			rad := deg * math.Pi / 180.0
			cx := pivotX + math.Sin(rad)*radius
			cy := pivotY - math.Cos(rad)*radius
			crop := SmartCrop(posters[i], cardW, cardH, false)
			CompositeCard(dst, crop, cx, cy, deg, 1.0, 0.97, max(int(16*scaleY), 8))
		}
		ApplyOverlayScrim(dst, OverlayConfig{Color: "#080A14", Opacity: 0.68, Direction: "left", Vignette: 0.45})
		drawBadgePill(fm, dst, badgeText, float64(w)*0.07, float64(h)*0.29, d.Badge, scaleY, "left")
		fm.DrawText(dst, title, float64(w)*0.07, float64(h)*0.50, textDrawOptions{
			FontKey: d.Title.Font, Size: float64(d.Title.Size) * 0.95 * scaleY, Color: titleCol,
			Weight: 800, ShadowAlpha: 0.88, Align: "left", MaxWidth: float64(w) * 0.44,
		})
		fm.DrawText(dst, subtitle, float64(w)*0.07, float64(h)*0.60, textDrawOptions{
			FontKey: d.Subtitle.Font, Size: float64(d.Subtitle.Size) * 0.9 * scaleY, Color: subCol,
			Weight: 600, LetterSpacing: 4 * scaleY, Align: "left", MaxWidth: float64(w) * 0.42,
		})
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
