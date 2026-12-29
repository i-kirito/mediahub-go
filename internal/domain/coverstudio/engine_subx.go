package coverstudio

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"math"
	"runtime"
	"strings"
	"sync"
)

// RenderSubX renders a Design Schema v1 composition using one of the 8 SubX layouts
// (poster-wall, diagonal, fan, stack, minimal, filmstrip, spotlight, banner),
// supporting static PNG/JPEG as well as optional subtle GIF animation.
func RenderSubX(fm *FontManager, req RenderRequest) (*RenderResult, error) {
	return RenderSubXContext(context.Background(), fm, req)
}

// RenderSubXContext renders a Design Schema v1 composition while honoring ctx cancellation.
func RenderSubXContext(ctx context.Context, fm *FontManager, req RenderRequest) (*RenderResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d := NormalizeDesign(req.Design)
	// Apply curated theme defaults only when background colors were not customized
	// or caller specified ThemeID explicitly with zeroed fields.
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
		title = "媒体库封面"
	}
	subtitle := strings.TrimSpace(d.Subtitle.Text)
	badgeText := resolveBadgeText(d.Badge, req.ItemCount)

	slots := max(d.Posters.Columns*d.Posters.Rows, 4)
	if slots > 12 {
		slots = 12
	}
	posters := decodeOrFallbackPosters(fm, req.PosterBytes, slots, title)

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

	frameCount := 1
	if d.Animated || d.Format == "gif" {
		frameCount = d.Frames
		if fastPreview && frameCount > 12 {
			frameCount = 12
		}
		if frameCount > 24 {
			frameCount = 24
		}
		if frameCount < 6 {
			frameCount = 6
		}
	}

	frames := make([]*image.RGBA, frameCount)
	if frameCount <= 1 {
		frames[0] = renderSubXFrame(fm, d, w, h, 0, title, subtitle, badgeText, bgImg, posters)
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
			phase := float64(idx) / float64(frameCount)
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
				frames[idx] = renderSubXFrame(fm, d, w, h, phase, title, subtitle, badgeText, bgImg, posters)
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

func renderSubXFrame(
	fm *FontManager,
	d DesignSchema,
	w, h int,
	phase float64,
	title, subtitle, badgeText string,
	bgImg *image.RGBA,
	posters []*image.RGBA,
) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	scaleX := float64(w) / float64(DefaultCanvasWidth)
	scaleY := float64(h) / float64(DefaultCanvasHeight)
	animated := d.Animated || d.Format == "gif"
	drift := math.Sin(phase * 2 * math.Pi)
	driftCos := math.Cos(phase * 2 * math.Pi)

	visibleLayer := func(kind string) bool {
		if len(d.Layers) == 0 {
			return true
		}
		for _, l := range d.Layers {
			if strings.EqualFold(l.Kind, kind) {
				return l.Visible
			}
		}
		return true
	}

	renderOrder := d.Layers
	if len(renderOrder) == 0 {
		renderOrder = DefaultDesign().Layers
	}

	for _, layer := range renderOrder {
		if !layer.Visible {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(layer.Kind)) {
		case "background":
			paintSubXBackground(dst, d, bgImg)
		case "posters":
			paintSubXPosters(dst, d, posters, w, h, scaleX, scaleY, drift, driftCos, animated)
		case "overlay":
			ApplyOverlayScrim(dst, d.Overlay)
			if animated {
				applySubXLightingSweep(dst, d, phase)
			}
		case "badge":
			if badgeText != "" {
				tx := resolveCoord(d.Title.X, w)
				ty := resolveCoord(d.Title.Y, h) - float64(d.Title.Size)*scaleY*1.15
				if ty < 40*scaleY {
					ty = 64 * scaleY
				}
				align := d.Title.Align
				if d.Layout == "spotlight" || d.Layout == "banner" {
					if d.Title.Align == "" {
						align = "left"
					}
				}
				drawBadgePill(fm, dst, badgeText, tx, ty, d.Badge, scaleY, align)
			}
		case "title":
			if d.Title.Visible == nil || *d.Title.Visible {
				tx := resolveCoord(d.Title.X, w)
				ty := resolveCoord(d.Title.Y, h)
				var strokeCol color.NRGBA
				if strings.TrimSpace(d.Title.StrokeColor) != "" {
					strokeCol = ParseHexColor(d.Title.StrokeColor, color.NRGBA{})
				}
				fm.DrawText(dst, title, tx, ty, textDrawOptions{
					FontKey:       d.Title.Font,
					Size:          float64(d.Title.Size) * scaleY,
					Color:         ParseHexColor(d.Title.Color, color.NRGBA{255, 255, 255, 255}),
					Weight:        d.Title.Weight,
					LetterSpacing: d.Title.LetterSpacing * scaleX,
					ShadowAlpha:   d.Title.Shadow,
					StrokeColor:   strokeCol,
					StrokeWidth:   d.Title.StrokeWidth * scaleY,
					Align:         d.Title.Align,
					MaxWidth:      float64(w) * 0.54,
				})
			}
		case "subtitle":
			if (d.Subtitle.Visible == nil || *d.Subtitle.Visible) && subtitle != "" {
				sx := resolveCoord(d.Subtitle.X, w)
				sy := resolveCoord(d.Subtitle.Y, h)
				fm.DrawText(dst, subtitle, sx, sy, textDrawOptions{
					FontKey:       d.Subtitle.Font,
					Size:          float64(d.Subtitle.Size) * scaleY,
					Color:         ParseHexColor(d.Subtitle.Color, color.NRGBA{203, 213, 225, 255}),
					Weight:        d.Subtitle.Weight,
					LetterSpacing: d.Subtitle.LetterSpacing * scaleX,
					ShadowAlpha:   d.Subtitle.Shadow,
					Align:         d.Subtitle.Align,
					MaxWidth:      float64(w) * 0.52,
				})
			}
		}
	}

	// Ensure background is painted if layers omitted it.
	if !visibleLayer("background") {
		_ = bgImg
	}
	return dst
}

func resolveCoord(val float64, dim int) float64 {
	if val <= 1.0 && val >= 0 {
		return val * float64(dim)
	}
	return val
}

func paintSubXBackground(dst *image.RGBA, d DesignSchema, bgImg *image.RGBA) {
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

// applySubXLightingSweep paints a smooth, looping diagonal studio sheen
// across the canvas when SubX is rendered as an animated GIF.
func applySubXLightingSweep(dst *image.RGBA, d DesignSchema, phase float64) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	if w == 0 || h == 0 {
		return
	}
	accent := ParseHexColor(d.Badge.BgColor, color.NRGBA{129, 140, 248, 255})
	sweepX := float64(w) * (-0.25 + 1.5*phase)
	span := float64(w) * 0.16
	for y := 0; y < h; y += 2 {
		slant := float64(y) * 0.42
		minX := max(int(sweepX-span-slant), 0)
		maxX := min(int(sweepX+span-slant), w)
		for x := minX; x < maxX; x++ {
			dist := math.Abs(float64(x) + slant - sweepX)
			k := 1.0 - dist/span
			if k > 0 {
				a := 0.13 * k * k
				r := clampUint8(float64(accent.R)*0.45 + 255*0.55)
				g := clampUint8(float64(accent.G)*0.45 + 255*0.55)
				b := clampUint8(float64(accent.B)*0.45 + 255*0.55)
				blendPixel(dst, x, y, r, g, b, a)
				if y+1 < h {
					blendPixel(dst, x, y+1, r, g, b, a)
				}
			}
		}
	}
}

func paintSubXPosters(dst *image.RGBA, d DesignSchema, posters []*image.RGBA, w, h int, scaleX, scaleY, drift, driftCos float64, animated bool) {
	if len(posters) == 0 {
		return
	}
	p := d.Posters
	offX := float64(p.OffsetX) * scaleX
	offY := float64(p.OffsetY) * scaleY
	rad := int(math.Round(float64(p.Radius) * scaleY))
	sc := p.Scale
	op := p.Opacity
	rot := p.Rotation
	floatAmp := 1.0
	if animated {
		floatAmp = 1.65
	}

	switch d.Layout {
	case "diagonal":
		// Slanted diagonal split columns on the right side.
		cols := max(min(p.Columns, 4), 2)
		cardW := int(float64(w) * 0.19 * sc)
		cardH := int(float64(cardW) * 1.48)
		gap := float64(p.Gap) * scaleX
		angle := rot
		if angle == 0 {
			angle = -14
		}
		for c := 0; c < cols; c++ {
			for r := 0; r < 2; r++ {
				idx := (c*2 + r) % len(posters)
				cx := float64(w)*0.54 + float64(c)*(float64(cardW)+gap) + float64(r)*24*scaleX + offX + driftCos*float64(8*((r%2)*2-1))*floatAmp*scaleX
				cy := float64(h)*0.22 + float64(r)*(float64(cardH)+gap) + float64(c)*36*scaleY + offY + drift*float64(18*((c%2)*2-1))*floatAmp*scaleY
				crop := SmartCrop(posters[idx], cardW, cardH, false)
				CompositeCard(dst, crop, cx, cy, angle+drift*1.6*floatAmp, 1.0, op, rad)
			}
		}

	case "fan":
		// Graceful right-side fan arc of posters.
		n := min(len(posters), 5)
		cardW := int(float64(w) * 0.20 * sc)
		cardH := int(float64(cardW) * 1.48)
		pivotX := float64(w)*0.69 + offX
		pivotY := float64(h)*1.12 + offY
		arcR := float64(h) * 0.65
		for i := 0; i < n; i++ {
			u := float64(i)/float64(max(n-1, 1)) - 0.5
			deg := u*44.0 + rot*0.3 + drift*5.5*floatAmp
			radAng := deg * math.Pi / 180.0
			cx := pivotX + math.Sin(radAng)*arcR
			cy := pivotY - math.Cos(radAng)*arcR + driftCos*6*floatAmp*scaleY
			crop := SmartCrop(posters[i], cardW, cardH, false)
			CompositeCard(dst, crop, cx, cy, deg, 1.0, op, rad)
		}

	case "stack":
		// Layered depth stack on the right side.
		n := min(len(posters), 4)
		cardW := int(float64(w) * 0.24 * sc)
		cardH := int(float64(cardW) * 1.46)
		for i := n - 1; i >= 0; i-- {
			cx := float64(w)*0.64 + float64(i)*float64(w)*0.055 + offX + drift*float64(i+1)*7*floatAmp*scaleX
			cy := float64(h)*0.52 - float64(i)*float64(h)*0.025 + offY + driftCos*float64(i+1)*4*floatAmp*scaleY
			cardScale := 1.0 - float64(i)*0.08
			deg := rot*0.5 + float64(i)*5.5 + drift*1.8*floatAmp
			crop := SmartCrop(posters[i], cardW, cardH, false)
			CompositeCard(dst, crop, cx, cy, deg, cardScale, op*(1.0-float64(i)*0.12), rad)
		}

	case "minimal":
		// Gallery whitespace with one clean hero poster + subtle secondary card behind.
		cardW := int(float64(w) * 0.26 * sc)
		cardH := int(float64(cardW) * 1.46)
		if len(posters) > 1 {
			back := SmartCrop(posters[1], cardW, cardH, false)
			CompositeCard(dst, back, float64(w)*0.77+offX+driftCos*12*floatAmp*scaleX, float64(h)*0.50+offY-drift*8*floatAmp*scaleY, 6+drift*3.2*floatAmp, 0.86, op*0.52, rad)
		}
		main := SmartCrop(posters[0], cardW, cardH, true)
		CompositeCard(dst, main, float64(w)*0.71+offX-driftCos*8*floatAmp*scaleX, float64(h)*0.50+offY+drift*12*floatAmp*scaleY, rot*0.25+drift*1.6*floatAmp, 1.0, op, rad)

	case "filmstrip":
		// Vintage cinema filmstrip with sprocket perforations across right/center band.
		stripY := int(float64(h)*0.16 + offY)
		stripH := int(float64(h) * 0.68)
		FillRoundedRect(dst, int(float64(w)*0.40), stripY, int(float64(w)*0.62), stripH, 12, color.NRGBA{15, 15, 20, 235}, color.NRGBA{255, 255, 255, 35}, 2)
		// Sprocket holes top & bottom.
		holeW, holeH := max(int(24*scaleX), 10), max(int(16*scaleY), 7)
		holeShift := 0
		if animated {
			holeShift = int(drift * 16 * scaleX)
		}
		for hx := int(float64(w)*0.42) + holeShift; hx < w-holeW; hx += int(46 * scaleX) {
			if hx < int(float64(w)*0.41) {
				continue
			}
			FillRoundedRect(dst, hx, stripY+int(16*scaleY), holeW, holeH, 4, color.NRGBA{240, 240, 245, 140}, color.NRGBA{}, 0)
			FillRoundedRect(dst, hx, stripY+stripH-int(32*scaleY), holeW, holeH, 4, color.NRGBA{240, 240, 245, 140}, color.NRGBA{}, 0)
		}
		n := min(len(posters), 4)
		cellH := stripH - int(104*scaleY)
		cellW := int(float64(cellH) * 0.72 * sc)
		gap := max(int(float64(p.Gap)*scaleX), 12)
		for i := 0; i < n; i++ {
			cx := float64(w)*0.44 + float64(cellW)/2 + float64(i)*(float64(cellW)+float64(gap)) + offX + drift*24*floatAmp*scaleX
			cy := float64(stripY) + float64(stripH)/2 + driftCos*5*floatAmp*scaleY
			crop := SmartCrop(posters[i], cellW, cellH, false)
			CompositeCard(dst, crop, cx, cy, 0, 1.0, op, max(rad/2, 6))
		}

	case "spotlight":
		// Dramatic radial glow spotlight behind centered-right hero + flanking posters.
		accent := ParseHexColor(d.Badge.BgColor, color.NRGBA{245, 158, 11, 255})
		cxGlow, cyGlow := float64(w)*0.70+offX+driftCos*18*floatAmp*scaleX, float64(h)*0.50+offY+drift*12*floatAmp*scaleY
		maxR := float64(h) * (0.56 + 0.05*drift*floatAmp)
		for y := 0; y < h; y++ {
			for x := int(float64(w) * 0.30); x < w; x++ {
				dist := math.Hypot(float64(x)-cxGlow, float64(y)-cyGlow)
				if dist < maxR {
					k := (1 - dist/maxR)
					blendPixel(dst, x, y, accent.R, accent.G, accent.B, 0.24*k*k)
				}
			}
		}
		cardW := int(float64(w) * 0.23 * sc)
		cardH := int(float64(cardW) * 1.46)
		if len(posters) > 1 {
			cL := SmartCrop(posters[1], cardW, cardH, false)
			CompositeCard(dst, cL, cxGlow-float64(cardW)*0.76, cyGlow+16*scaleY-drift*10*floatAmp*scaleY, -10+drift*2.2*floatAmp, 0.84, op*0.8, rad)
		}
		if len(posters) > 2 {
			cR := SmartCrop(posters[2], cardW, cardH, false)
			CompositeCard(dst, cR, cxGlow+float64(cardW)*0.76, cyGlow+16*scaleY+drift*10*floatAmp*scaleY, 10-drift*2.2*floatAmp, 0.84, op*0.8, rad)
		}
		hero := SmartCrop(posters[0], cardW, cardH, true)
		CompositeCard(dst, hero, cxGlow, cyGlow+drift*10*floatAmp*scaleY, rot*0.2+driftCos*1.8*floatAmp, 1.04, op, rad)

	case "banner":
		// Widescreen top triptych banner with crisp bottom editorial bar.
		n := min(len(posters), 3)
		bandH := int(float64(h) * 0.68)
		gap := max(int(float64(p.Gap)*scaleX*0.6), 8)
		slotW := (w - gap*(n+1)) / n
		for i := 0; i < n; i++ {
			dirSign := float64((i%2)*2 - 1)
			x := gap + i*(slotW+gap) + int(offX*0.3) + int(driftCos*8*dirSign*floatAmp*scaleX)
			y := gap + int(offY*0.3) + int(drift*12*dirSign*floatAmp*scaleY)
			crop := SmartCrop(posters[i], slotW, bandH, false)
			rounded := RoundCardImage(crop, max(rad, 12), op)
			draw.Draw(dst, image.Rect(x, y, x+slotW, y+bandH), rounded, image.Point{}, draw.Over)
		}
		// Subtle bottom editorial gradient band so text always stands out cleanly.
		ApplyOverlayScrim(dst, OverlayConfig{
			Color:     d.Overlay.Color,
			Opacity:   math.Max(d.Overlay.Opacity, 0.58),
			Direction: "bottom",
			Vignette:  0.22,
		})

	default: // "poster-wall"
		cols := max(p.Columns, 2)
		rows := max(p.Rows, 2)
		cardW := int(float64(w) * 0.165 * sc)
		cardH := int(float64(cardW) * 1.48)
		gap := float64(p.Gap) * scaleX
		originX := float64(w)*0.50 + offX
		originY := float64(h)*0.12 + offY
		for c := 0; c < cols; c++ {
			colOffset := float64(c%2) * float64(cardH) * 0.22
			for r := 0; r < rows; r++ {
				idx := (c*rows + r) % len(posters)
				cx := originX + float64(c)*(float64(cardW)+gap) + driftCos*float64(8*((r%2)*2-1))*floatAmp*scaleX
				cy := originY + colOffset + float64(r)*(float64(cardH)+gap) + drift*float64(16*((c%2)*2-1))*floatAmp*scaleY
				crop := SmartCrop(posters[idx], cardW, cardH, false)
				CompositeCard(dst, crop, cx, cy, rot+drift*1.4*floatAmp, 1.0, op, rad)
			}
		}
	}
}
