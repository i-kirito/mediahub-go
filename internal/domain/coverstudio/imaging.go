package coverstudio

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
	_ "golang.org/x/image/webp"
)

const (
	maxImageDimension = 8192
	maxImagePixels    = 32_000_000
)

// DecodeImage decodes PNG, JPEG, GIF, or WebP bytes into an RGBA image.
func DecodeImage(data []byte) (*image.RGBA, string, error) {
	if len(data) == 0 {
		return nil, "", fmt.Errorf("%w: empty image", ErrInvalidArgument)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("%w: decode image config: %v", ErrUnsupportedMedia, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, "", fmt.Errorf("%w: image dimensions %dx%d exceed safe limits", ErrPayloadTooLarge, cfg.Width, cfg.Height)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("%w: decode image: %v", ErrUnsupportedMedia, err)
	}
	return ToRGBA(img), format, nil
}

// ToRGBA converts any image.Image into a contiguous *image.RGBA with origin (0,0).
func ToRGBA(src image.Image) *image.RGBA {
	if src == nil {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

// ParseHexColor parses #RGB, #RRGGBB, #RRGGBBAA into color.NRGBA.
func ParseHexColor(raw string, fallback color.NRGBA) color.NRGBA {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
	switch len(s) {
	case 3:
		r, err1 := strconv.ParseUint(strings.Repeat(s[0:1], 2), 16, 8)
		g, err2 := strconv.ParseUint(strings.Repeat(s[1:2], 2), 16, 8)
		b, err3 := strconv.ParseUint(strings.Repeat(s[2:3], 2), 16, 8)
		if err1 == nil && err2 == nil && err3 == nil {
			return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}
		}
	case 6:
		r, err1 := strconv.ParseUint(s[0:2], 16, 8)
		g, err2 := strconv.ParseUint(s[2:4], 16, 8)
		b, err3 := strconv.ParseUint(s[4:6], 16, 8)
		if err1 == nil && err2 == nil && err3 == nil {
			return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}
		}
	case 8:
		r, err1 := strconv.ParseUint(s[0:2], 16, 8)
		g, err2 := strconv.ParseUint(s[2:4], 16, 8)
		b, err3 := strconv.ParseUint(s[4:6], 16, 8)
		a, err4 := strconv.ParseUint(s[6:8], 16, 8)
		if err1 == nil && err2 == nil && err3 == nil && err4 == nil {
			return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: uint8(a)}
		}
	}
	return fallback
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampUint8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func lerpColor(a, b color.NRGBA, t float64) color.NRGBA {
	t = clampFloat(t, 0, 1)
	return color.NRGBA{
		R: clampUint8(float64(a.R)*(1-t) + float64(b.R)*t),
		G: clampUint8(float64(a.G)*(1-t) + float64(b.G)*t),
		B: clampUint8(float64(a.B)*(1-t) + float64(b.B)*t),
		A: clampUint8(float64(a.A)*(1-t) + float64(b.A)*t),
	}
}

// SmartCrop performs pure-Go salient subject cropping using Sobel edge energy
// centroid with an upper-third portrait bias (yBias=0.35), then scales cleanly
// to (targetW, targetH).
func SmartCrop(src image.Image, targetW, targetH int, highQuality bool) *image.RGBA {
	if targetW <= 0 || targetH <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	rgba := ToRGBA(src)
	sw, sh := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	if sw == 0 || sh == 0 {
		return image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	}

	targetAspect := float64(targetW) / float64(targetH)
	srcAspect := float64(sw) / float64(sh)

	cropW, cropH := sw, sh
	if srcAspect > targetAspect {
		cropW = int(math.Round(float64(sh) * targetAspect))
		if cropW > sw {
			cropW = sw
		}
	} else {
		cropH = int(math.Round(float64(sw) / targetAspect))
		if cropH > sh {
			cropH = sh
		}
	}
	if cropW < 1 {
		cropW = 1
	}
	if cropH < 1 {
		cropH = 1
	}

	cx, cy := computeSaliencyCenter(rgba)
	// Blend saliency centroid with upper-third portrait anchor (0.5, 0.35).
	anchorX := 0.65*cx + 0.35*0.5
	anchorY := 0.55*cy + 0.45*0.35

	x0 := int(math.Round(anchorX*float64(sw))) - cropW/2
	y0 := int(math.Round(anchorY*float64(sh))) - cropH/2
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x0+cropW > sw {
		x0 = sw - cropW
	}
	if y0+cropH > sh {
		y0 = sh - cropH
	}

	sub := rgba.SubImage(image.Rect(x0, y0, x0+cropW, y0+cropH))
	dst := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	if highQuality {
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), sub, sub.Bounds(), draw.Src, nil)
	} else {
		xdraw.BiLinear.Scale(dst, dst.Bounds(), sub, sub.Bounds(), draw.Src, nil)
	}
	return dst
}

// computeSaliencyCenter estimates normalized (cx, cy) in [0,1] from downsampled
// Sobel gradient energy with upper-third portrait weighting.
func computeSaliencyCenter(src *image.RGBA) (float64, float64) {
	const grid = 48
	small := image.NewRGBA(image.Rect(0, 0, grid, grid))
	xdraw.ApproxBiLinear.Scale(small, small.Bounds(), src, src.Bounds(), draw.Src, nil)

	lum := func(x, y int) float64 {
		o := small.PixOffset(x, y)
		return 0.299*float64(small.Pix[o]) + 0.587*float64(small.Pix[o+1]) + 0.114*float64(small.Pix[o+2])
	}

	var sumW, sumX, sumY float64
	for y := 1; y < grid-1; y++ {
		ny := float64(y) / float64(grid-1)
		// Upper-third portrait bias curve.
		portraitBoost := 1.0 + 0.6*math.Exp(-math.Pow((ny-0.33)/0.28, 2))
		for x := 1; x < grid-1; x++ {
			gx := -lum(x-1, y-1) - 2*lum(x-1, y) - lum(x-1, y+1) +
				lum(x+1, y-1) + 2*lum(x+1, y) + lum(x+1, y+1)
			gy := -lum(x-1, y-1) - 2*lum(x, y-1) - lum(x+1, y-1) +
				lum(x-1, y+1) + 2*lum(x, y+1) + lum(x+1, y+1)
			energy := math.Hypot(gx, gy) * portraitBoost
			if energy > 15 {
				sumW += energy
				sumX += energy * (float64(x) / float64(grid-1))
				sumY += energy * ny
			}
		}
	}
	if sumW <= 0 {
		return 0.5, 0.35
	}
	return clampFloat(sumX/sumW, 0.15, 0.85), clampFloat(sumY/sumW, 0.15, 0.75)
}

// FillGradient fills dst with a 2-stop directional or radial gradient.
func FillGradient(dst *image.RGBA, c1, c2 color.NRGBA, direction string) {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return
	}
	dir := strings.ToLower(strings.TrimSpace(direction))
	for y := 0; y < h; y++ {
		ny := float64(y) / float64(max(h-1, 1))
		for x := 0; x < w; x++ {
			nx := float64(x) / float64(max(w-1, 1))
			var t float64
			switch dir {
			case "horizontal":
				t = nx
			case "vertical":
				t = ny
			case "radial":
				t = clampFloat(math.Hypot(nx-0.5, ny-0.5)*1.45, 0, 1)
			default: // diagonal
				t = 0.55*nx + 0.45*ny
			}
			c := lerpColor(c1, c2, t)
			o := dst.PixOffset(x, y)
			dst.Pix[o+0] = c.R
			dst.Pix[o+1] = c.G
			dst.Pix[o+2] = c.B
			dst.Pix[o+3] = 255
		}
	}
}

// AdjustBrightness multiplies RGB channels by factor in place.
func AdjustBrightness(img *image.RGBA, factor float64) {
	if math.Abs(factor-1.0) < 0.01 {
		return
	}
	p := img.Pix
	for i := 0; i < len(p); i += 4 {
		p[i+0] = clampUint8(float64(p[i+0]) * factor)
		p[i+1] = clampUint8(float64(p[i+1]) * factor)
		p[i+2] = clampUint8(float64(p[i+2]) * factor)
	}
}

// FastBlur applies a fast 2-pass separable box blur (downsampled for large radii).
func FastBlur(src *image.RGBA, radius int) *image.RGBA {
	if radius <= 0 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if w < 4 || h < 4 {
		return src
	}
	// Downsample for speed when radius is large, then smoothly upscale.
	scale := 1
	if radius >= 8 && w >= 320 {
		scale = 4
	} else if radius >= 4 && w >= 160 {
		scale = 2
	}
	sw, sh := max(w/scale, 2), max(h/scale, 2)
	r := max(radius/scale, 1)

	work := image.NewRGBA(image.Rect(0, 0, sw, sh))
	if scale > 1 {
		xdraw.ApproxBiLinear.Scale(work, work.Bounds(), src, src.Bounds(), draw.Src, nil)
	} else {
		copy(work.Pix, src.Pix)
	}

	tmp := image.NewRGBA(work.Bounds())
	for pass := 0; pass < 2; pass++ {
		boxBlurH(work, tmp, r)
		boxBlurV(tmp, work, r)
	}
	if scale > 1 {
		out := image.NewRGBA(image.Rect(0, 0, w, h))
		xdraw.BiLinear.Scale(out, out.Bounds(), work, work.Bounds(), draw.Src, nil)
		return out
	}
	return work
}

func boxBlurH(src, dst *image.RGBA, r int) {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	div := float64(2*r + 1)
	for y := 0; y < h; y++ {
		var sr, sg, sb, sa float64
		for i := -r; i <= r; i++ {
			cx := min(max(i, 0), w-1)
			o := src.PixOffset(cx, y)
			sr += float64(src.Pix[o+0])
			sg += float64(src.Pix[o+1])
			sb += float64(src.Pix[o+2])
			sa += float64(src.Pix[o+3])
		}
		for x := 0; x < w; x++ {
			do := dst.PixOffset(x, y)
			dst.Pix[do+0] = clampUint8(sr / div)
			dst.Pix[do+1] = clampUint8(sg / div)
			dst.Pix[do+2] = clampUint8(sb / div)
			dst.Pix[do+3] = clampUint8(sa / div)

			addX := min(x+r+1, w-1)
			remX := max(x-r, 0)
			ao := src.PixOffset(addX, y)
			ro := src.PixOffset(remX, y)
			sr += float64(src.Pix[ao+0]) - float64(src.Pix[ro+0])
			sg += float64(src.Pix[ao+1]) - float64(src.Pix[ro+1])
			sb += float64(src.Pix[ao+2]) - float64(src.Pix[ro+2])
			sa += float64(src.Pix[ao+3]) - float64(src.Pix[ro+3])
		}
	}
}

func boxBlurV(src, dst *image.RGBA, r int) {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	div := float64(2*r + 1)
	for x := 0; x < w; x++ {
		var sr, sg, sb, sa float64
		for i := -r; i <= r; i++ {
			cy := min(max(i, 0), h-1)
			o := src.PixOffset(x, cy)
			sr += float64(src.Pix[o+0])
			sg += float64(src.Pix[o+1])
			sb += float64(src.Pix[o+2])
			sa += float64(src.Pix[o+3])
		}
		for y := 0; y < h; y++ {
			do := dst.PixOffset(x, y)
			dst.Pix[do+0] = clampUint8(sr / div)
			dst.Pix[do+1] = clampUint8(sg / div)
			dst.Pix[do+2] = clampUint8(sb / div)
			dst.Pix[do+3] = clampUint8(sa / div)

			addY := min(y+r+1, h-1)
			remY := max(y-r, 0)
			ao := src.PixOffset(x, addY)
			ro := src.PixOffset(x, remY)
			sr += float64(src.Pix[ao+0]) - float64(src.Pix[ro+0])
			sg += float64(src.Pix[ao+1]) - float64(src.Pix[ro+1])
			sb += float64(src.Pix[ao+2]) - float64(src.Pix[ro+2])
			sa += float64(src.Pix[ao+3]) - float64(src.Pix[ro+3])
		}
	}
}

// ApplyOverlayScrim blends a directional gradient scrim and radial vignette onto dst.
func ApplyOverlayScrim(dst *image.RGBA, cfg OverlayConfig) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	if w == 0 || h == 0 {
		return
	}
	col := ParseHexColor(cfg.Color, color.NRGBA{R: 8, G: 10, B: 18, A: 255})
	op := clampFloat(cfg.Opacity, 0, 1)
	vig := clampFloat(cfg.Vignette, 0, 1)
	if op <= 0 && vig <= 0 {
		return
	}
	dir := strings.ToLower(strings.TrimSpace(cfg.Direction))

	for y := 0; y < h; y++ {
		ny := float64(y) / float64(max(h-1, 1))
		for x := 0; x < w; x++ {
			nx := float64(x) / float64(max(w-1, 1))
			var g float64
			switch dir {
			case "left":
				g = clampFloat(1.0-nx*1.35, 0, 1)
			case "right":
				g = clampFloat((nx-0.25)*1.35, 0, 1)
			case "bottom":
				g = clampFloat((ny-0.2)*1.25, 0, 1)
			case "top":
				g = clampFloat(1.0-ny*1.3, 0, 1)
			default: // full
				g = 1.0
			}
			a := op * g
			if vig > 0 {
				dist := math.Hypot((nx-0.5)*1.6, (ny-0.5)*1.6)
				v := clampFloat((dist-0.55)/0.65, 0, 1)
				a = clampFloat(a+vig*v*v*0.75, 0, 0.92)
			}
			if a <= 0.001 {
				continue
			}
			o := dst.PixOffset(x, y)
			inv := 1.0 - a
			dst.Pix[o+0] = clampUint8(float64(dst.Pix[o+0])*inv + float64(col.R)*a)
			dst.Pix[o+1] = clampUint8(float64(dst.Pix[o+1])*inv + float64(col.G)*a)
			dst.Pix[o+2] = clampUint8(float64(dst.Pix[o+2])*inv + float64(col.B)*a)
		}
	}
}

// FillRoundedRect draws an anti-aliased filled rounded rectangle with optional border.
func FillRoundedRect(dst *image.RGBA, x0, y0, w, h, radius int, fill color.NRGBA, border color.NRGBA, borderW float64) {
	if w <= 0 || h <= 0 {
		return
	}
	r := float64(min(radius, min(w/2, h/2)))
	bounds := dst.Bounds()
	minX := max(x0, bounds.Min.X)
	minY := max(y0, bounds.Min.Y)
	maxX := min(x0+w, bounds.Max.X)
	maxY := min(y0+h, bounds.Max.Y)

	cx := float64(x0) + float64(w)/2.0
	cy := float64(y0) + float64(h)/2.0
	hw := float64(w)/2.0 - r
	hh := float64(h)/2.0 - r

	for y := minY; y < maxY; y++ {
		dy := math.Abs(float64(y)+0.5-cy) - hh
		for x := minX; x < maxX; x++ {
			dx := math.Abs(float64(x)+0.5-cx) - hw
			sdf := math.Hypot(math.Max(dx, 0), math.Max(dy, 0)) + math.Min(math.Max(dx, dy), 0) - r
			cov := clampFloat(0.5-sdf, 0, 1)
			if cov <= 0 {
				continue
			}
			col := fill
			if borderW > 0 && border.A > 0 && sdf > -borderW {
				col = border
			}
			alpha := (float64(col.A) / 255.0) * cov
			blendPixel(dst, x, y, col.R, col.G, col.B, alpha)
		}
	}
}

func blendPixel(dst *image.RGBA, x, y int, r, g, b uint8, alpha float64) {
	if alpha <= 0 {
		return
	}
	if alpha >= 0.999 {
		o := dst.PixOffset(x, y)
		dst.Pix[o+0] = r
		dst.Pix[o+1] = g
		dst.Pix[o+2] = b
		dst.Pix[o+3] = 255
		return
	}
	o := dst.PixOffset(x, y)
	inv := 1.0 - alpha
	dst.Pix[o+0] = clampUint8(float64(dst.Pix[o+0])*inv + float64(r)*alpha)
	dst.Pix[o+1] = clampUint8(float64(dst.Pix[o+1])*inv + float64(g)*alpha)
	dst.Pix[o+2] = clampUint8(float64(dst.Pix[o+2])*inv + float64(b)*alpha)
	dst.Pix[o+3] = 255
}

// RoundCardImage masks an image to rounded corners and premultiplies alpha.
func RoundCardImage(src *image.RGBA, radius int, opacity float64) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	r := float64(min(radius, min(w/2, h/2)))
	op := clampFloat(opacity, 0, 1)
	cx, cy := float64(w)/2.0, float64(h)/2.0
	hw, hh := float64(w)/2.0-r, float64(h)/2.0-r

	for y := 0; y < h; y++ {
		dy := math.Abs(float64(y)+0.5-cy) - hh
		for x := 0; x < w; x++ {
			dx := math.Abs(float64(x)+0.5-cx) - hw
			sdf := math.Hypot(math.Max(dx, 0), math.Max(dy, 0)) + math.Min(math.Max(dx, dy), 0) - r
			cov := clampFloat(0.5-sdf, 0, 1) * op
			if cov <= 0 {
				continue
			}
			so := src.PixOffset(x, y)
			do := out.PixOffset(x, y)
			a := cov * (float64(src.Pix[so+3]) / 255.0)
			out.Pix[do+0] = clampUint8(float64(src.Pix[so+0]) * a)
			out.Pix[do+1] = clampUint8(float64(src.Pix[so+1]) * a)
			out.Pix[do+2] = clampUint8(float64(src.Pix[so+2]) * a)
			out.Pix[do+3] = clampUint8(255.0 * a)
		}
	}
	return out
}

// CompositeCard draws a poster card with drop shadow, rounded corners, rotation, and scale.
func CompositeCard(dst *image.RGBA, card *image.RGBA, centerX, centerY, angleDeg, scale, opacity float64, radius int) {
	if dst == nil || card == nil || opacity <= 0.01 || scale <= 0.01 {
		return
	}
	w := float64(card.Bounds().Dx())
	h := float64(card.Bounds().Dy())
	rounded := RoundCardImage(card, radius, opacity)

	rad := angleDeg * math.Pi / 180.0
	cosA, sinA := math.Cos(rad)*scale, math.Sin(rad)*scale

	// Drop shadow offset.
	shadow := image.NewRGBA(rounded.Bounds())
	sp := shadow.Pix
	rp := rounded.Pix
	for i := 0; i < len(rp); i += 4 {
		a := uint8(float64(rp[i+3]) * 0.42)
		sp[i+0] = 0
		sp[i+1] = 0
		sp[i+2] = 0
		sp[i+3] = a
	}
	shadowOff := math.Max(6, w*0.04*scale)
	sMat := f64.Aff3{
		cosA, -sinA, centerX + shadowOff*0.6 - (cosA*w/2 - sinA*h/2),
		sinA, cosA, centerY + shadowOff - (sinA*w/2 + cosA*h/2),
	}
	xdraw.ApproxBiLinear.Transform(dst, sMat, shadow, shadow.Bounds(), draw.Over, nil)

	// Main card transform.
	mat := f64.Aff3{
		cosA, -sinA, centerX - (cosA*w/2 - sinA*h/2),
		sinA, cosA, centerY - (sinA*w/2 + cosA*h/2),
	}
	xdraw.BiLinear.Transform(dst, mat, rounded, rounded.Bounds(), draw.Over, nil)
}

// GeneratePlaceholderPoster creates a clean, cinematic abstract art poster card
// when a media library has no posters or is offline. It intentionally avoids
// duplicating the library's main cover title in large text so backdrops (such as
// fbz_imax) stay visually clean and never clash with the foreground typography.
func GeneratePlaceholderPoster(fm *FontManager, width, height int, seed int, _ string) *image.RGBA {
	palettes := [][3]string{
		{"#0F172A", "#3730A3", "#818CF8"},
		{"#042F2E", "#0F766E", "#5EEAD4"},
		{"#2E1065", "#7E22CE", "#D8B4FE"},
		{"#431407", "#C2410C", "#FDBA74"},
		{"#172554", "#1D4ED8", "#93C5FD"},
		{"#500724", "#BE185D", "#F9A8D4"},
		{"#111827", "#374151", "#D1D5DB"},
		{"#022C22", "#047857", "#6EE7B7"},
	}
	pal := palettes[absInt(seed)%len(palettes)]
	c1 := ParseHexColor(pal[0], color.NRGBA{15, 23, 42, 255})
	c2 := ParseHexColor(pal[1], color.NRGBA{55, 48, 163, 255})
	c3 := ParseHexColor(pal[2], color.NRGBA{129, 140, 248, 255})

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	FillGradient(img, c1, c2, "diagonal")

	// Layered cinematic glow orbs + geometric horizon sweep.
	cx1, cy1 := float64(width)*0.74, float64(height)*0.26
	r1 := float64(min(width, height)) * 0.56
	cx2, cy2 := float64(width)*0.24, float64(height)*0.76
	r2 := float64(min(width, height)) * 0.44
	for y := 0; y < height; y++ {
		ny := float64(y) / float64(max(height-1, 1))
		for x := 0; x < width; x++ {
			d1 := math.Hypot(float64(x)-cx1, float64(y)-cy1)
			if d1 < r1 {
				k := 1 - d1/r1
				blendPixel(img, x, y, c3.R, c3.G, c3.B, 0.24*k*k)
			}
			d2 := math.Hypot(float64(x)-cx2, float64(y)-cy2)
			if d2 < r2 {
				k := 1 - d2/r2
				blendPixel(img, x, y, 255, 255, 255, 0.12*k*k)
			}
			// Subtle bottom gradient anchor for poster card depth.
			if ny > 0.62 {
				blendPixel(img, x, y, 6, 8, 16, (ny-0.62)*0.95)
			}
		}
	}

	// Minimalist editorial frame & abstract film reel aperture motif.
	pad := max(width/16, 10)
	FillRoundedRect(img, pad, pad, width-pad*2, height-pad*2, max(width/18, 10),
		color.NRGBA{255, 255, 255, 8}, color.NRGBA{255, 255, 255, 36}, 1.5)

	// Decorative accent bar & subtle series marker at bottom-left.
	barW := max(width/4, 36)
	barH := max(height/90, 4)
	FillRoundedRect(img, pad*2, height-pad*3-barH, barW, barH, barH/2, c3, color.NRGBA{}, 0)

	if fm != nil && width >= 180 {
		fm.DrawText(img, fmt.Sprintf("EDITION · %02d", (absInt(seed)%24)+1), float64(pad*2), float64(height-pad*2+4), textDrawOptions{
			FontKey:       "wide",
			Size:          float64(min(width, height)) * 0.052,
			Color:         color.NRGBA{255, 255, 255, 165},
			Weight:        600,
			LetterSpacing: 2.5,
			Align:         "left",
			MaxWidth:      float64(width) * 0.72,
		})
	}
	return img
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// EncodeStatic encodes an RGBA image as PNG or JPEG.
func EncodeStatic(img *image.RGBA, format string) ([]byte, string, error) {
	var buf bytes.Buffer
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg", "jpg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	default:
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/png", nil
	}
}

// QuantizeMedianCut builds an adaptive <= maxColors palette for an RGBA image using median cut.
func QuantizeMedianCut(img *image.RGBA, maxColors int) color.Palette {
	if maxColors < 16 {
		maxColors = 16
	}
	if maxColors > 256 {
		maxColors = 256
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	step := 1
	if w*h > 120000 {
		step = 3
	} else if w*h > 40000 {
		step = 2
	}

	// 5-bit per channel histogram (32x32x32 = 32768 buckets) for fast, high-quality quantization.
	type bucket struct {
		rSum, gSum, bSum uint64
		count            uint64
		r, g, b          uint8
	}
	var hist [32768]bucket
	for y := 0; y < h; y += step {
		for x := 0; x < w; x += step {
			o := img.PixOffset(x, y)
			r, g, bl := img.Pix[o+0], img.Pix[o+1], img.Pix[o+2]
			idx := (int(r>>3) << 10) | (int(g>>3) << 5) | int(bl>>3)
			hist[idx].rSum += uint64(r)
			hist[idx].gSum += uint64(g)
			hist[idx].bSum += uint64(bl)
			hist[idx].count++
		}
	}

	entries := make([]bucket, 0, 2048)
	for i := range hist {
		if hist[i].count > 0 {
			c := hist[i].count
			hist[i].r = uint8(hist[i].rSum / c)
			hist[i].g = uint8(hist[i].gSum / c)
			hist[i].b = uint8(hist[i].bSum / c)
			entries = append(entries, hist[i])
		}
	}
	if len(entries) == 0 {
		return color.Palette{color.Black, color.White}
	}

	type box struct {
		items []bucket
		rMin, rMax, gMin, gMax, bMin, bMax uint8
		total uint64
	}
	makeBox := func(items []bucket) box {
		bx := box{items: items, rMin: 255, gMin: 255, bMin: 255}
		for _, it := range items {
			if it.r < bx.rMin {
				bx.rMin = it.r
			}
			if it.r > bx.rMax {
				bx.rMax = it.r
			}
			if it.g < bx.gMin {
				bx.gMin = it.g
			}
			if it.g > bx.gMax {
				bx.gMax = it.g
			}
			if it.b < bx.bMin {
				bx.bMin = it.b
			}
			if it.b > bx.bMax {
				bx.bMax = it.b
			}
			bx.total += it.count
		}
		return bx
	}

	boxes := []box{makeBox(entries)}
	for len(boxes) < maxColors {
		bestIdx := -1
		bestScore := uint64(0)
		for i, bx := range boxes {
			if len(bx.items) <= 1 {
				continue
			}
			spread := uint64(max(int(bx.rMax-bx.rMin), max(int(bx.gMax-bx.gMin), int(bx.bMax-bx.bMin))))
			score := spread * bx.total
			if score > bestScore {
				bestScore = score
				bestIdx = i
			}
		}
		if bestIdx < 0 || bestScore == 0 {
			break
		}
		bx := boxes[bestIdx]
		rRange := bx.rMax - bx.rMin
		gRange := bx.gMax - bx.gMin
		bRange := bx.bMax - bx.bMin
		switch {
		case rRange >= gRange && rRange >= bRange:
			sort.Slice(bx.items, func(i, j int) bool { return bx.items[i].r < bx.items[j].r })
		case gRange >= rRange && gRange >= bRange:
			sort.Slice(bx.items, func(i, j int) bool { return bx.items[i].g < bx.items[j].g })
		default:
			sort.Slice(bx.items, func(i, j int) bool { return bx.items[i].b < bx.items[j].b })
		}
		half := bx.total / 2
		var acc uint64
		split := len(bx.items) / 2
		for i, it := range bx.items {
			acc += it.count
			if acc >= half && i > 0 {
				split = i
				break
			}
		}
		if split <= 0 {
			split = 1
		}
		if split >= len(bx.items) {
			split = len(bx.items) - 1
		}
		b1 := makeBox(bx.items[:split])
		b2 := makeBox(bx.items[split:])
		boxes[bestIdx] = b1
		boxes = append(boxes, b2)
	}

	pal := make(color.Palette, 0, len(boxes))
	for _, bx := range boxes {
		var rs, gs, bs, cnt uint64
		for _, it := range bx.items {
			rs += it.rSum
			gs += it.gSum
			bs += it.bSum
			cnt += it.count
		}
		if cnt > 0 {
			pal = append(pal, color.RGBA{
				R: uint8(rs / cnt),
				G: uint8(gs / cnt),
				B: uint8(bs / cnt),
				A: 255,
			})
		}
	}
	return pal
}

// quantizeFrameFloydSteinberg quantizes src to a paletted frame using an adaptive
// median-cut palette + fast cached 5-bit RGB lookup Floyd-Steinberg dithering.
func quantizeFrameFloydSteinberg(src *image.RGBA, maxColors int) *image.Paletted {
	pal := QuantizeMedianCut(src, maxColors)
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	paletted := image.NewPaletted(image.Rect(0, 0, w, h), pal)

	nPal := len(pal)
	pr := make([]int32, nPal)
	pg := make([]int32, nPal)
	pb := make([]int32, nPal)
	for i, c := range pal {
		r, g, bl, _ := c.RGBA()
		pr[i] = int32(r >> 8)
		pg[i] = int32(g >> 8)
		pb[i] = int32(bl >> 8)
	}

	// Lazy 5-bit RGB -> palette index cache (0 = uncomputed, stored as idx+1).
	var lut [32768]uint16
	nearest := func(r, g, bl int32) uint8 {
		if r < 0 {
			r = 0
		} else if r > 255 {
			r = 255
		}
		if g < 0 {
			g = 0
		} else if g > 255 {
			g = 255
		}
		if bl < 0 {
			bl = 0
		} else if bl > 255 {
			bl = 255
		}
		key := ((r >> 3) << 10) | ((g >> 3) << 5) | (bl >> 3)
		if v := lut[key]; v != 0 {
			return uint8(v - 1)
		}
		best := 0
		bestDist := int32(1 << 30)
		for i := 0; i < nPal; i++ {
			dr := r - pr[i]
			dg := g - pg[i]
			db := bl - pb[i]
			d := dr*dr + dg*dg + db*db
			if d < bestDist {
				bestDist = d
				best = i
				if d == 0 {
					break
				}
			}
		}
		lut[key] = uint16(best + 1)
		return uint8(best)
	}

	// Two-row Floyd-Steinberg error diffusion buffer (scaled by 16 for exact integer math).
	errCur := make([][3]int32, w+2)
	errNxt := make([][3]int32, w+2)

	for y := 0; y < h; y++ {
		for i := range errNxt {
			errNxt[i] = [3]int32{}
		}
		rowOff := y * src.Stride
		dstOff := y * paletted.Stride
		for x := 0; x < w; x++ {
			so := rowOff + x*4
			r := int32(src.Pix[so+0]) + errCur[x+1][0]/16
			g := int32(src.Pix[so+1]) + errCur[x+1][1]/16
			bl := int32(src.Pix[so+2]) + errCur[x+1][2]/16

			idx := nearest(r, g, bl)
			paletted.Pix[dstOff+x] = idx

			er := r - pr[idx]
			eg := g - pg[idx]
			eb := bl - pb[idx]

			errCur[x+2][0] += er * 7
			errCur[x+2][1] += eg * 7
			errCur[x+2][2] += eb * 7

			errNxt[x][0] += er * 3
			errNxt[x][1] += eg * 3
			errNxt[x][2] += eb * 3

			errNxt[x+1][0] += er * 5
			errNxt[x+1][1] += eg * 5
			errNxt[x+1][2] += eb * 5

			errNxt[x+2][0] += er
			errNxt[x+2][1] += eg
			errNxt[x+2][2] += eb
		}
		errCur, errNxt = errNxt, errCur
	}
	return paletted
}

// EncodeGIFWithSizeCap encodes RGBA frames into an animated GIF with per-frame
// adaptive 256-color quantization + Floyd-Steinberg dithering. If the encoded
// GIF exceeds maxBytes (default 8 MiB), it gracefully downgrades (reducing
// frames, palette size, and resolution) until strictly <= maxBytes.
func EncodeGIFWithSizeCap(frames []*image.RGBA, delayCS int, maxBytes int) ([]byte, int, int, int, bool, error) {
	if len(frames) == 0 {
		return nil, 0, 0, 0, false, fmt.Errorf("%w: no frames to encode", ErrInvalidArgument)
	}
	if maxBytes <= 0 {
		maxBytes = MaxCoverBytes
	}
	if delayCS < 4 {
		delayCS = 4
	}

	type attempt struct {
		scale     float64
		frameStep int
		colors    int
	}
	attempts := []attempt{
		{scale: 1.0, frameStep: 1, colors: 256},
		{scale: 0.85, frameStep: 1, colors: 192},
		{scale: 0.75, frameStep: 2, colors: 128},
		{scale: 0.60, frameStep: 2, colors: 96},
		{scale: 0.45, frameStep: 3, colors: 64},
	}

	for idx, att := range attempts {
		var selected []*image.RGBA
		for i := 0; i < len(frames); i += att.frameStep {
			f := frames[i]
			if att.scale < 0.99 {
				nw := max(int(math.Round(float64(f.Bounds().Dx())*att.scale)), 160)
				nh := max(int(math.Round(float64(f.Bounds().Dy())*att.scale)), 90)
				scaled := image.NewRGBA(image.Rect(0, 0, nw, nh))
				xdraw.BiLinear.Scale(scaled, scaled.Bounds(), f, f.Bounds(), draw.Src, nil)
				f = scaled
			}
			selected = append(selected, f)
		}
		if len(selected) == 0 {
			selected = frames[:1]
		}

		anim := &gif.GIF{
			Image:     make([]*image.Paletted, len(selected)),
			Delay:     make([]int, len(selected)),
			LoopCount: 0,
		}
		effDelay := delayCS * att.frameStep
		workers := min(runtime.NumCPU(), 4)
		if workers < 1 || len(selected) <= 1 {
			for i, f := range selected {
				anim.Image[i] = quantizeFrameFloydSteinberg(f, att.colors)
				anim.Delay[i] = effDelay
			}
		} else {
			sem := make(chan struct{}, workers)
			var wg sync.WaitGroup
			for i, f := range selected {
				idxFrame := i
				frameImg := f
				anim.Delay[idxFrame] = effDelay
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					anim.Image[idxFrame] = quantizeFrameFloydSteinberg(frameImg, att.colors)
				}()
			}
			wg.Wait()
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, anim); err != nil {
			return nil, 0, 0, 0, false, err
		}
		if buf.Len() <= maxBytes || idx == len(attempts)-1 {
			b := selected[0].Bounds()
			return buf.Bytes(), b.Dx(), b.Dy(), len(selected), idx > 0, nil
		}
	}
	return nil, 0, 0, 0, false, fmt.Errorf("gif encoding exceeded size cap")
}
