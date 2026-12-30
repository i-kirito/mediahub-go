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
	o := dst.PixOffset(x, y)
	if alpha >= 0.999 {
		dst.Pix[o+0] = r
		dst.Pix[o+1] = g
		dst.Pix[o+2] = b
		dst.Pix[o+3] = 255
		return
	}
	inv := 1.0 - alpha
	dst.Pix[o+0] = clampUint8(float64(dst.Pix[o+0])*inv + float64(r)*alpha)
	dst.Pix[o+1] = clampUint8(float64(dst.Pix[o+1])*inv + float64(g)*alpha)
	dst.Pix[o+2] = clampUint8(float64(dst.Pix[o+2])*inv + float64(b)*alpha)
	if dst.Pix[o+3] == 255 {
		dst.Pix[o+3] = 255
	} else {
		dst.Pix[o+3] = clampUint8(float64(dst.Pix[o+3])*inv + 255.0*alpha)
	}
}

// RoundCardImage masks an image to rounded corners and premultiplies alpha.
func RoundCardImage(src *image.RGBA, radius int, opacity float64) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	rInt := min(radius, min(w/2, h/2))
	if rInt < 0 {
		rInt = 0
	}
	op := clampFloat(opacity, 0, 1)
	if op <= 0.001 {
		return out
	}

	// Fast path: copy interior directly, only evaluate SDF in the 4 corner rInt x rInt boxes.
	if op >= 0.999 && src.Stride == out.Stride && len(src.Pix) == len(out.Pix) {
		copy(out.Pix, src.Pix)
		if rInt == 0 {
			return out
		}
		r := float64(rInt)
		cx, cy := float64(w)/2.0, float64(h)/2.0
		hw, hh := float64(w)/2.0-r, float64(h)/2.0-r
		maskCorner := func(x0, y0, x1, y1 int) {
			for y := y0; y < y1; y++ {
				dy := math.Abs(float64(y)+0.5-cy) - hh
				row := y * out.Stride
				for x := x0; x < x1; x++ {
					dx := math.Abs(float64(x)+0.5-cx) - hw
					if dx <= 0 || dy <= 0 {
						continue
					}
					sdf := math.Hypot(dx, dy) - r
					cov := clampFloat(0.5-sdf, 0, 1)
					if cov >= 0.999 {
						continue
					}
					o := row + x*4
					if cov <= 0 {
						out.Pix[o+0], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = 0, 0, 0, 0
						continue
					}
					a := cov * (float64(src.Pix[o+3]) / 255.0)
					out.Pix[o+0] = clampUint8(float64(src.Pix[o+0]) * a)
					out.Pix[o+1] = clampUint8(float64(src.Pix[o+1]) * a)
					out.Pix[o+2] = clampUint8(float64(src.Pix[o+2]) * a)
					out.Pix[o+3] = clampUint8(255.0 * a)
				}
			}
		}
		maskCorner(0, 0, rInt+1, rInt+1)
		maskCorner(max(w-rInt-1, 0), 0, w, rInt+1)
		maskCorner(0, max(h-rInt-1, 0), rInt+1, h)
		maskCorner(max(w-rInt-1, 0), max(h-rInt-1, 0), w, h)
		return out
	}

	r := float64(rInt)
	cx, cy := float64(w)/2.0, float64(h)/2.0
	hw, hh := float64(w)/2.0-r, float64(h)/2.0-r
	opScale := uint32(math.Round(op * 256.0))

	for y := 0; y < h; y++ {
		dy := math.Abs(float64(y)+0.5-cy) - hh
		sRow := y * src.Stride
		dRow := y * out.Stride
		if dy <= 0 {
			for x := 0; x < w; x++ {
				so := sRow + x*4
				do := dRow + x*4
				a := (uint32(src.Pix[so+3]) * opScale) >> 8
				out.Pix[do+0] = uint8((uint32(src.Pix[so+0]) * a) / 255)
				out.Pix[do+1] = uint8((uint32(src.Pix[so+1]) * a) / 255)
				out.Pix[do+2] = uint8((uint32(src.Pix[so+2]) * a) / 255)
				out.Pix[do+3] = uint8(a)
			}
			continue
		}
		for x := 0; x < w; x++ {
			dx := math.Abs(float64(x)+0.5-cx) - hw
			var cov float64
			if dx <= 0 {
				cov = clampFloat(0.5-(dy-r), 0, 1) * op
			} else {
				cov = clampFloat(0.5-(math.Hypot(dx, dy)-r), 0, 1) * op
			}
			if cov <= 0 {
				continue
			}
			so := sRow + x*4
			do := dRow + x*4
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
	if w*h > 300000 {
		step = 4
	} else if w*h > 120000 {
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
		items                              []bucket
		rMin, rMax, gMin, gMax, bMin, bMax uint8
		total                              uint64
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
			sort.SliceStable(bx.items, func(i, j int) bool { return bx.items[i].r < bx.items[j].r })
		case gRange >= rRange && gRange >= bRange:
			sort.SliceStable(bx.items, func(i, j int) bool { return bx.items[i].g < bx.items[j].g })
		default:
			sort.SliceStable(bx.items, func(i, j int) bool { return bx.items[i].b < bx.items[j].b })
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

// EncodeGIFWithSizeCap encodes RGBA frames into an animated GIF with per-frame
// adaptive median-cut quantization (no dither) and uniform frame delay.
func EncodeGIFWithSizeCap(frames []*image.RGBA, delayCS int, maxBytes int) ([]byte, int, int, int, bool, error) {
	if len(frames) == 0 {
		return nil, 0, 0, 0, false, fmt.Errorf("%w: no frames to encode", ErrInvalidArgument)
	}
	if delayCS < 4 {
		delayCS = 4
	}
	delays := make([]int, len(frames))
	for i := range delays {
		delays[i] = delayCS
	}
	return EncodeGIFVariableDelayWithSizeCap(frames, delays, maxBytes)
}

// quantizeFrameNoDither quantizes src to a paletted frame using per-frame
// adaptive median-cut palette + lazy 5-bit RGB lookup table with zero dithering
// (matches MoviePilot's paletteuse=new=1:dither=none strategy for clean dark gradients).
func quantizeFrameNoDither(src *image.RGBA, maxColors int) *image.Paletted {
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

	var lut [32768]uint16
	for y := 0; y < h; y++ {
		rowOff := y * src.Stride
		dstOff := y * paletted.Stride
		for x := 0; x < w; x++ {
			so := rowOff + x*4
			r := int32(src.Pix[so+0])
			g := int32(src.Pix[so+1])
			bl := int32(src.Pix[so+2])
			key := ((r >> 3) << 10) | ((g >> 3) << 5) | (bl >> 3)
			if v := lut[key]; v != 0 {
				paletted.Pix[dstOff+x] = uint8(v - 1)
				continue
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
			paletted.Pix[dstOff+x] = uint8(best)
		}
	}
	return paletted
}

// EncodeGIFVariableDelayWithSizeCap encodes RGBA frames with per-frame delays
// (in 10ms centiseconds) into a looping GIF using per-frame no-dither palettes.
// When downgrading to stay within maxBytes, skipped frames accumulate their
// duration onto the preceding retained frame so total loop timing and frame[0]
// hold duration are preserved.
func EncodeGIFVariableDelayWithSizeCap(frames []*image.RGBA, delaysCS []int, maxBytes int) ([]byte, int, int, int, bool, error) {
	return EncodeGIFVariableDelayWithOptions(frames, delaysCS, maxBytes, 224)
}

// EncodeGIFVariableDelayWithOptions encodes RGBA frames with per-frame delays
// and a caller-chosen initial palette color cap (e.g. 256/192/96 from ReduceColors).
func EncodeGIFVariableDelayWithOptions(frames []*image.RGBA, delaysCS []int, maxBytes int, maxColors int) ([]byte, int, int, int, bool, error) {
	if len(frames) == 0 {
		return nil, 0, 0, 0, false, fmt.Errorf("%w: no frames to encode", ErrInvalidArgument)
	}
	if maxBytes <= 0 {
		maxBytes = MaxCoverBytes
	}
	if maxColors < 32 {
		maxColors = 192
	}
	if maxColors > 256 {
		maxColors = 256
	}
	normDelays := make([]int, len(frames))
	lastD := 10
	for i := range frames {
		d := lastD
		if i < len(delaysCS) && delaysCS[i] > 0 {
			d = delaysCS[i]
		}
		if d < 2 {
			d = 2
		}
		normDelays[i] = d
		lastD = d
	}

	type attempt struct {
		scale     float64
		frameStep int
		colors    int
	}
	attempts := []attempt{
		{scale: 1.0, frameStep: 1, colors: maxColors},
		{scale: 0.85, frameStep: 1, colors: min(maxColors, 192)},
		{scale: 0.75, frameStep: 2, colors: min(maxColors, 128)},
		{scale: 0.60, frameStep: 2, colors: min(maxColors, 96)},
		{scale: 0.45, frameStep: 3, colors: min(maxColors, 64)},
	}

	for idx, att := range attempts {
		var selected []*image.RGBA
		var selDelays []int
		for i := 0; i < len(frames); i++ {
			if i == 0 || i%att.frameStep == 0 {
				f := frames[i]
				if att.scale < 0.99 {
					nw := max(int(math.Round(float64(f.Bounds().Dx())*att.scale)), 160)
					nh := max(int(math.Round(float64(f.Bounds().Dy())*att.scale)), 90)
					scaled := image.NewRGBA(image.Rect(0, 0, nw, nh))
					xdraw.BiLinear.Scale(scaled, scaled.Bounds(), f, f.Bounds(), draw.Src, nil)
					f = scaled
				}
				selected = append(selected, f)
				selDelays = append(selDelays, normDelays[i])
			} else if len(selDelays) > 0 {
				selDelays[len(selDelays)-1] += normDelays[i]
			}
		}
		if len(selected) == 0 {
			selected = frames[:1]
			selDelays = normDelays[:1]
		}

		anim := &gif.GIF{
			Image:     make([]*image.Paletted, len(selected)),
			Delay:     selDelays,
			LoopCount: 0,
		}
		workers := min(runtime.NumCPU(), 8)
		if workers < 1 || len(selected) <= 1 {
			for i, f := range selected {
				anim.Image[i] = quantizeFrameNoDither(f, att.colors)
			}
		} else {
			sem := make(chan struct{}, workers)
			var wg sync.WaitGroup
			for i, f := range selected {
				idxFrame := i
				frameImg := f
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					anim.Image[idxFrame] = quantizeFrameNoDither(frameImg, att.colors)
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

// SolvePerspectiveHomography solves the 8-parameter inverse perspective
// transform mapping destination coordinates (x, y) back to source image
// coordinates (u, v). dstQuad corners are ordered TL, TR, BR, BL.
func SolvePerspectiveHomography(dstQuad [4][2]float64, srcW, srcH float64) ([8]float64, bool) {
	var zero [8]float64
	if srcW <= 0 || srcH <= 0 {
		return zero, false
	}
	srcCorners := [4][2]float64{
		{0, 0},
		{srcW, 0},
		{srcW, srcH},
		{0, srcH},
	}
	var aug [8][9]float64
	for i := 0; i < 4; i++ {
		x, y := dstQuad[i][0], dstQuad[i][1]
		u, v := srcCorners[i][0], srcCorners[i][1]
		r0 := 2 * i
		aug[r0] = [9]float64{x, y, 1, 0, 0, 0, -u * x, -u * y, u}
		r1 := r0 + 1
		aug[r1] = [9]float64{0, 0, 0, x, y, 1, -v * x, -v * y, v}
	}

	// Gaussian elimination with partial pivoting.
	for col := 0; col < 8; col++ {
		pivotRow := col
		maxAbs := math.Abs(aug[col][col])
		for row := col + 1; row < 8; row++ {
			if av := math.Abs(aug[row][col]); av > maxAbs {
				maxAbs = av
				pivotRow = row
			}
		}
		if maxAbs < 1e-12 || math.IsNaN(maxAbs) || math.IsInf(maxAbs, 0) {
			return zero, false
		}
		if pivotRow != col {
			aug[col], aug[pivotRow] = aug[pivotRow], aug[col]
		}
		piv := aug[col][col]
		for j := col; j < 9; j++ {
			aug[col][j] /= piv
		}
		for row := 0; row < 8; row++ {
			if row == col {
				continue
			}
			f := aug[row][col]
			if f == 0 {
				continue
			}
			for j := col; j < 9; j++ {
				aug[row][j] -= f * aug[col][j]
			}
		}
	}

	var out [8]float64
	for i := 0; i < 8; i++ {
		if math.IsNaN(aug[i][8]) || math.IsInf(aug[i][8], 0) {
			return zero, false
		}
		out[i] = aug[i][8]
	}
	return out, true
}

// WarpQuadOnto warps a premultiplied RGBA card into an arbitrary destination
// quadrilateral using supersampled inverse bilinear perspective mapping.
func WarpQuadOnto(dst *image.RGBA, src *image.RGBA, quad [4][2]float64, supersample int) {
	warpQuadOntoShaded(dst, src, quad, supersample, 1.0, 1.0)
}

func warpQuadOntoShaded(dst *image.RGBA, src *image.RGBA, quad [4][2]float64, supersample int, brightness, opacity float64) {
	if dst == nil || src == nil || opacity <= 0.005 {
		return
	}
	if supersample < 1 {
		supersample = 2
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return
	}
	db := dst.Bounds()
	minX, minY := quad[0][0], quad[0][1]
	maxX, maxY := minX, minY
	for i := 1; i < 4; i++ {
		if quad[i][0] < minX {
			minX = quad[i][0]
		}
		if quad[i][0] > maxX {
			maxX = quad[i][0]
		}
		if quad[i][1] < minY {
			minY = quad[i][1]
		}
		if quad[i][1] > maxY {
			maxY = quad[i][1]
		}
	}
	x0 := max(db.Min.X, int(math.Floor(minX)))
	y0 := max(db.Min.Y, int(math.Floor(minY)))
	x1 := min(db.Max.X, int(math.Ceil(maxX)))
	y1 := min(db.Max.Y, int(math.Ceil(maxY)))
	if x1 <= x0 || y1 <= y0 {
		return
	}
	h, ok := SolvePerspectiveHomography(quad, float64(sw), float64(sh))
	if !ok {
		return
	}

	fsw, fsh := float64(sw), float64(sh)
	invSS := 1.0 / float64(supersample)
	invSamples := 1.0 / float64(supersample*supersample)
	srcPix := src.Pix
	srcStride := src.Stride
	dstPix := dst.Pix
	dstStride := dst.Stride
	bMul := clampFloat(brightness, 0, 2.0) * clampFloat(opacity, 0, 1.0)
	aMul := clampFloat(opacity, 0, 1.0)

	sampleSrc := func(ix, iy int) (float64, float64, float64, float64) {
		if ix < 0 || ix >= sw || iy < 0 || iy >= sh {
			return 0, 0, 0, 0
		}
		o := iy*srcStride + ix*4
		return float64(srcPix[o+0]), float64(srcPix[o+1]), float64(srcPix[o+2]), float64(srcPix[o+3])
	}

	for y := y0; y < y1; y++ {
		dRow := (y - db.Min.Y) * dstStride
		cy := float64(y) + 0.5
		for x := x0; x < x1; x++ {
			cx := float64(x) + 0.5
			cDenom := h[6]*cx + h[7]*cy + 1.0
			var sr, sg, sbl, sa float64
			useSingle := false
			if math.Abs(cDenom) >= 1e-9 {
				cu := (h[0]*cx + h[1]*cy + h[2]) / cDenom
				cv := (h[3]*cx + h[4]*cy + h[5]) / cDenom
				// Outside bounding margin of source quad -> skip immediately.
				if cu < -2.0 || cu > fsw+2.0 || cv < -2.0 || cv > fsh+2.0 {
					continue
				}
				// Deep interior uses single bilinear sample (already smooth); edges use full ss x ss AA.
				if supersample == 1 || (cu >= 1.5 && cu <= fsw-1.5 && cv >= 1.5 && cv <= fsh-1.5) {
					fu := cu - 0.5
					fv := cv - 0.5
					ix := int(math.Floor(fu))
					iy := int(math.Floor(fv))
					tx := fu - float64(ix)
					ty := fv - float64(iy)
					w00 := (1 - tx) * (1 - ty)
					w10 := tx * (1 - ty)
					w01 := (1 - tx) * ty
					w11 := tx * ty
					r00, g00, b00, a00 := sampleSrc(ix, iy)
					r10, g10, b10, a10 := sampleSrc(ix+1, iy)
					r01, g01, b01, a01 := sampleSrc(ix, iy+1)
					r11, g11, b11, a11 := sampleSrc(ix+1, iy+1)
					sr = (r00*w00 + r10*w10 + r01*w01 + r11*w11) * bMul
					sg = (g00*w00 + g10*w10 + g01*w01 + g11*w11) * bMul
					sbl = (b00*w00 + b10*w10 + b01*w01 + b11*w11) * bMul
					sa = (a00*w00 + a10*w10 + a01*w01 + a11*w11) * aMul
					useSingle = true
				}
			} else if supersample == 1 {
				continue
			}
			if !useSingle {
				var accR, accG, accB, accA float64
				for sy := 0; sy < supersample; sy++ {
					py := float64(y) + (float64(sy)+0.5)*invSS
					for sx := 0; sx < supersample; sx++ {
						px := float64(x) + (float64(sx)+0.5)*invSS
						denom := h[6]*px + h[7]*py + 1.0
						if math.Abs(denom) < 1e-9 {
							continue
						}
						u := (h[0]*px + h[1]*py + h[2]) / denom
						v := (h[3]*px + h[4]*py + h[5]) / denom
						if u < -0.5 || u > fsw+0.5 || v < -0.5 || v > fsh+0.5 {
							continue
						}
						fu := u - 0.5
						fv := v - 0.5
						ix := int(math.Floor(fu))
						iy := int(math.Floor(fv))
						tx := fu - float64(ix)
						ty := fv - float64(iy)
						w00 := (1 - tx) * (1 - ty)
						w10 := tx * (1 - ty)
						w01 := (1 - tx) * ty
						w11 := tx * ty
						r00, g00, b00, a00 := sampleSrc(ix, iy)
						r10, g10, b10, a10 := sampleSrc(ix+1, iy)
						r01, g01, b01, a01 := sampleSrc(ix, iy+1)
						r11, g11, b11, a11 := sampleSrc(ix+1, iy+1)
						accR += r00*w00 + r10*w10 + r01*w01 + r11*w11
						accG += g00*w00 + g10*w10 + g01*w01 + g11*w11
						accB += b00*w00 + b10*w10 + b01*w01 + b11*w11
						accA += a00*w00 + a10*w10 + a01*w01 + a11*w11
					}
				}
				sa = accA * invSamples * aMul
				sr = accR * invSamples * bMul
				sg = accG * invSamples * bMul
				sbl = accB * invSamples * bMul
			}
			if sa <= 0.1 {
				continue
			}
			invA := 1.0 - sa/255.0
			do := dRow + (x-db.Min.X)*4
			dstPix[do+0] = clampUint8(sr + float64(dstPix[do+0])*invA)
			dstPix[do+1] = clampUint8(sg + float64(dstPix[do+1])*invA)
			dstPix[do+2] = clampUint8(sbl + float64(dstPix[do+2])*invA)
			dstPix[do+3] = clampUint8(sa + float64(dstPix[do+3])*invA)
		}
	}
}

// ZoomCenter crops the center region of src by factor (>1 zooms in) and
// scales it smoothly back to src's original dimensions using bilinear sampling.
func ZoomCenter(src *image.RGBA, factor float64) *image.RGBA {
	if src == nil {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	if factor <= 1.0005 {
		return ToRGBA(src)
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	cropW := float64(w) / factor
	cropH := float64(h) / factor
	left := (float64(w) - cropW) / 2.0
	top := (float64(h) - cropH) / 2.0
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	mat := f64.Aff3{
		factor, 0, -left * factor,
		0, factor, -top * factor,
	}
	xdraw.BiLinear.Transform(dst, mat, src, src.Bounds(), draw.Src, nil)
	return dst
}

// LuminousEnhance boosts saturation, stretches per-channel contrast (1% cutoff),
// lifts dark images to target average brightness via gamma, and applies a dark
// floor lift (matching MoviePilot's luminous() for 404 cutout legibility).
func LuminousEnhance(src *image.RGBA, target, floor, saturation float64) *image.RGBA {
	if src == nil {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	total := w * h
	if total == 0 {
		return out
	}

	// Step 1: Saturation enhance + per-channel histogram for 1% autocontrast.
	var histR, histG, histB [256]int
	sp := src.Pix
	dp := out.Pix
	for i := 0; i < len(sp); i += 4 {
		r := float64(sp[i+0])
		g := float64(sp[i+1])
		b := float64(sp[i+2])
		luma := 0.299*r + 0.587*g + 0.114*b
		nr := clampUint8(luma + (r-luma)*saturation)
		ng := clampUint8(luma + (g-luma)*saturation)
		nb := clampUint8(luma + (b-luma)*saturation)
		dp[i+0] = nr
		dp[i+1] = ng
		dp[i+2] = nb
		dp[i+3] = sp[i+3]
		histR[nr]++
		histG[ng]++
		histB[nb]++
	}

	// Step 2: 1% cutoff autocontrast LUT per channel.
	cutoff := total / 100
	buildContrastLUT := func(hist [256]int) [256]uint8 {
		var lut [256]uint8
		lo, acc := 0, 0
		for v := 0; v < 256; v++ {
			acc += hist[v]
			if acc > cutoff {
				lo = v
				break
			}
		}
		hi, acc := 255, 0
		for v := 255; v >= 0; v-- {
			acc += hist[v]
			if acc > cutoff {
				hi = v
				break
			}
		}
		if hi <= lo {
			for v := 0; v < 256; v++ {
				lut[v] = uint8(v)
			}
			return lut
		}
		scale := 255.0 / float64(hi-lo)
		for v := 0; v < 256; v++ {
			if v <= lo {
				lut[v] = 0
			} else if v >= hi {
				lut[v] = 255
			} else {
				lut[v] = clampUint8(float64(v-lo) * scale)
			}
		}
		return lut
	}
	lutR := buildContrastLUT(histR)
	lutG := buildContrastLUT(histG)
	lutB := buildContrastLUT(histB)

	var sum float64
	for i := 0; i < len(dp); i += 4 {
		r := lutR[dp[i+0]]
		g := lutG[dp[i+1]]
		b := lutB[dp[i+2]]
		dp[i+0] = r
		dp[i+1] = g
		dp[i+2] = b
		sum += float64(r) + float64(g) + float64(b)
	}

	// Step 3 + 4: Gamma lift toward target + floor lift via 256-entry LUT.
	mean := sum / (float64(total) * 3.0 * 255.0)
	gamma := 1.0
	targetNorm := clampFloat(target/255.0, 0.05, 0.98)
	if mean > 0.01 && mean < targetNorm {
		gamma = math.Log(targetNorm) / math.Log(mean)
	}
	floorNorm := clampFloat(floor/255.0, 0.0, 0.9)
	var finalLUT [256]uint8
	for v := 0; v < 256; v++ {
		n := float64(v) / 255.0
		if gamma != 1.0 {
			n = math.Pow(n, gamma)
		}
		n = floorNorm + n*(1.0-floorNorm)
		finalLUT[v] = clampUint8(n * 255.0)
	}
	for i := 0; i < len(dp); i += 4 {
		dp[i+0] = finalLUT[dp[i+0]]
		dp[i+1] = finalLUT[dp[i+1]]
		dp[i+2] = finalLUT[dp[i+2]]
	}
	return out
}

// BlendRGBA linearly blends images a and b by ratio in [0, 1].
func BlendRGBA(a, b *image.RGBA, ratio float64) *image.RGBA {
	if a == nil && b == nil {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	if a == nil {
		return ToRGBA(b)
	}
	if b == nil {
		return ToRGBA(a)
	}
	r := clampFloat(ratio, 0, 1)
	if r <= 0.0001 {
		return ToRGBA(a)
	}
	if r >= 0.9999 {
		return ToRGBA(b)
	}
	w := min(a.Bounds().Dx(), b.Bounds().Dx())
	h := min(a.Bounds().Dy(), b.Bounds().Dy())
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	rInt := uint32(math.Round(r * 256.0))
	invInt := 256 - rInt
	aPix, bPix, oPix := a.Pix, b.Pix, out.Pix
	if a.Stride == b.Stride && a.Stride == out.Stride && len(aPix) >= len(oPix) && len(bPix) >= len(oPix) {
		for i := 0; i < len(oPix); i += 4 {
			oPix[i+0] = uint8((uint32(aPix[i+0])*invInt + uint32(bPix[i+0])*rInt + 128) >> 8)
			oPix[i+1] = uint8((uint32(aPix[i+1])*invInt + uint32(bPix[i+1])*rInt + 128) >> 8)
			oPix[i+2] = uint8((uint32(aPix[i+2])*invInt + uint32(bPix[i+2])*rInt + 128) >> 8)
			oPix[i+3] = uint8((uint32(aPix[i+3])*invInt + uint32(bPix[i+3])*rInt + 128) >> 8)
		}
		return out
	}
	for y := 0; y < h; y++ {
		ao := y * a.Stride
		bo := y * b.Stride
		do := y * out.Stride
		for x := 0; x < w; x++ {
			x4 := x * 4
			oPix[do+x4+0] = uint8((uint32(aPix[ao+x4+0])*invInt + uint32(bPix[bo+x4+0])*rInt + 128) >> 8)
			oPix[do+x4+1] = uint8((uint32(aPix[ao+x4+1])*invInt + uint32(bPix[bo+x4+1])*rInt + 128) >> 8)
			oPix[do+x4+2] = uint8((uint32(aPix[ao+x4+2])*invInt + uint32(bPix[bo+x4+2])*rInt + 128) >> 8)
			oPix[do+x4+3] = uint8((uint32(aPix[ao+x4+3])*invInt + uint32(bPix[bo+x4+3])*rInt + 128) >> 8)
		}
	}
	return out
}

// BlendZoomedInto fuses ZoomCenter(a, factorA), ZoomCenter(b, factorB), and
// linear crossfade by ratio directly into dst in a single zero-allocation pass.
func BlendZoomedInto(dst, a, b *image.RGBA, factorA, factorB, ratio float64) {
	if dst == nil || a == nil || b == nil {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	if w <= 0 || h <= 0 {
		return
	}
	if w < 2 || h < 2 || a.Bounds().Dx() < w || a.Bounds().Dy() < h || b.Bounds().Dx() < w || b.Bounds().Dy() < h {
		draw.Draw(dst, dst.Bounds(), BlendRGBA(a, b, ratio), image.Point{}, draw.Src)
		return
	}
	rInt := uint32(math.Round(clampFloat(ratio, 0, 1) * 256.0))
	invInt := 256 - rInt

	invFA := 1.0 / math.Max(factorA, 1.0)
	invFB := 1.0 / math.Max(factorB, 1.0)
	leftA := (float64(w) - float64(w)*invFA) * 0.5
	topA := (float64(h) - float64(h)*invFA) * 0.5
	leftB := (float64(w) - float64(w)*invFB) * 0.5
	topB := (float64(h) - float64(h)*invFB) * 0.5

	// Precompute X lookup tables (fixed 8-bit fractional weights) for both sources.
	xIdxA := make([]int, w)
	xFracA := make([]uint32, w)
	xIdxB := make([]int, w)
	xFracB := make([]uint32, w)
	maxX := w - 2
	if maxX < 0 {
		maxX = 0
	}
	for x := 0; x < w; x++ {
		fxA := leftA + float64(x)*invFA
		ixA := int(fxA)
		if ixA > maxX {
			ixA = maxX
		}
		xIdxA[x] = ixA * 4
		xFracA[x] = uint32(clampFloat(fxA-float64(ixA), 0, 1) * 256.0)

		fxB := leftB + float64(x)*invFB
		ixB := int(fxB)
		if ixB > maxX {
			ixB = maxX
		}
		xIdxB[x] = ixB * 4
		xFracB[x] = uint32(clampFloat(fxB-float64(ixB), 0, 1) * 256.0)
	}

	aPix, bPix, dPix := a.Pix, b.Pix, dst.Pix
	aStride, bStride, dStride := a.Stride, b.Stride, dst.Stride
	maxY := h - 2
	if maxY < 0 {
		maxY = 0
	}

	for y := 0; y < h; y++ {
		fyA := topA + float64(y)*invFA
		iyA := int(fyA)
		if iyA > maxY {
			iyA = maxY
		}
		tyA := uint32(clampFloat(fyA-float64(iyA), 0, 1) * 256.0)
		ityA := 256 - tyA
		aRow0 := iyA * aStride
		aRow1 := min(iyA+1, h-1) * aStride

		fyB := topB + float64(y)*invFB
		iyB := int(fyB)
		if iyB > maxY {
			iyB = maxY
		}
		tyB := uint32(clampFloat(fyB-float64(iyB), 0, 1) * 256.0)
		ityB := 256 - tyB
		bRow0 := iyB * bStride
		bRow1 := min(iyB+1, h-1) * bStride

		dRow := y * dStride
		for x := 0; x < w; x++ {
			xa := xIdxA[x]
			txA := xFracA[x]
			itxA := 256 - txA
			wa00 := (itxA * ityA) >> 8
			wa10 := (txA * ityA) >> 8
			wa01 := (itxA * tyA) >> 8
			wa11 := (txA * tyA) >> 8
			a00 := aRow0 + xa
			a10 := a00 + 4
			a01 := aRow1 + xa
			a11 := a01 + 4
			ar := (uint32(aPix[a00])*wa00 + uint32(aPix[a10])*wa10 + uint32(aPix[a01])*wa01 + uint32(aPix[a11])*wa11) >> 8
			ag := (uint32(aPix[a00+1])*wa00 + uint32(aPix[a10+1])*wa10 + uint32(aPix[a01+1])*wa01 + uint32(aPix[a11+1])*wa11) >> 8
			ab := (uint32(aPix[a00+2])*wa00 + uint32(aPix[a10+2])*wa10 + uint32(aPix[a01+2])*wa01 + uint32(aPix[a11+2])*wa11) >> 8

			xb := xIdxB[x]
			txB := xFracB[x]
			itxB := 256 - txB
			wb00 := (itxB * ityB) >> 8
			wb10 := (txB * ityB) >> 8
			wb01 := (itxB * tyB) >> 8
			wb11 := (txB * tyB) >> 8
			b00 := bRow0 + xb
			b10 := b00 + 4
			b01 := bRow1 + xb
			b11 := b01 + 4
			br := (uint32(bPix[b00])*wb00 + uint32(bPix[b10])*wb10 + uint32(bPix[b01])*wb01 + uint32(bPix[b11])*wb11) >> 8
			bg := (uint32(bPix[b00+1])*wb00 + uint32(bPix[b10+1])*wb10 + uint32(bPix[b01+1])*wb01 + uint32(bPix[b11+1])*wb11) >> 8
			bb := (uint32(bPix[b00+2])*wb00 + uint32(bPix[b10+2])*wb10 + uint32(bPix[b01+2])*wb01 + uint32(bPix[b11+2])*wb11) >> 8

			do := dRow + x*4
			dPix[do+0] = uint8((ar*invInt + br*rInt + 128) >> 8)
			dPix[do+1] = uint8((ag*invInt + bg*rInt + 128) >> 8)
			dPix[do+2] = uint8((ab*invInt + bb*rInt + 128) >> 8)
			dPix[do+3] = 255
		}
	}
}

// AdjustContrast adjusts RGB contrast around 128 in place (PIL ImageEnhance.Contrast).
func AdjustContrast(img *image.RGBA, factor float64) {
	if img == nil || math.Abs(factor-1.0) < 0.005 {
		return
	}
	var lut [256]uint8
	for v := 0; v < 256; v++ {
		lut[v] = clampUint8(128.0 + (float64(v)-128.0)*factor)
	}
	p := img.Pix
	for i := 0; i < len(p); i += 4 {
		p[i+0] = lut[p[i+0]]
		p[i+1] = lut[p[i+1]]
		p[i+2] = lut[p[i+2]]
	}
}

// FillPolygonMask rasterizes an anti-aliased polygon into an *image.Alpha mask
// using supersampled scanline coverage.
func FillPolygonMask(w, h int, pts [][2]float64, supersample int) *image.Alpha {
	mask := image.NewAlpha(image.Rect(0, 0, max(w, 1), max(h, 1)))
	if w <= 0 || h <= 0 || len(pts) < 3 {
		return mask
	}
	if supersample < 1 {
		supersample = 3
	}
	minX, minY := pts[0][0], pts[0][1]
	maxX, maxY := minX, minY
	for _, pt := range pts[1:] {
		if pt[0] < minX {
			minX = pt[0]
		}
		if pt[0] > maxX {
			maxX = pt[0]
		}
		if pt[1] < minY {
			minY = pt[1]
		}
		if pt[1] > maxY {
			maxY = pt[1]
		}
	}
	y0 := max(0, int(math.Floor(minY)))
	y1 := min(h, int(math.Ceil(maxY))+1)
	xMinClamp := max(0, int(math.Floor(minX)))
	xMaxClamp := min(w, int(math.Ceil(maxX))+1)
	if y1 <= y0 || xMaxClamp <= xMinClamp {
		return mask
	}

	n := len(pts)
	invSS := 1.0 / float64(supersample)
	xs := make([]float64, 0, n)
	rowCov := make([]float64, xMaxClamp-xMinClamp)

	for y := y0; y < y1; y++ {
		for i := range rowCov {
			rowCov[i] = 0
		}
		for sy := 0; sy < supersample; sy++ {
			py := float64(y) + (float64(sy)+0.5)*invSS
			xs = xs[:0]
			for i := 0; i < n; i++ {
				p1 := pts[i]
				p2 := pts[(i+1)%n]
				if (p1[1] <= py && p2[1] > py) || (p2[1] <= py && p1[1] > py) {
					t := (py - p1[1]) / (p2[1] - p1[1])
					xs = append(xs, p1[0]+t*(p2[0]-p1[0]))
				}
			}
			sort.Float64s(xs)
			for i := 0; i+1 < len(xs); i += 2 {
				left := math.Max(float64(xMinClamp), xs[i])
				right := math.Min(float64(xMaxClamp), xs[i+1])
				if right <= left {
					continue
				}
				ix0 := int(math.Floor(left))
				ix1 := int(math.Ceil(right))
				for x := ix0; x < ix1; x++ {
					if x < xMinClamp || x >= xMaxClamp {
						continue
					}
					cov := math.Min(float64(x+1), right) - math.Max(float64(x), left)
					if cov > 0 {
						rowCov[x-xMinClamp] += cov * invSS
					}
				}
			}
		}
		rowOff := y * mask.Stride
		for i, c := range rowCov {
			if c > 0.001 {
				mask.Pix[rowOff+xMinClamp+i] = clampUint8(c * 255.0)
			}
		}
	}
	return mask
}

// DrawPolygon paints an anti-aliased solid polygon onto dst.
func DrawPolygon(dst *image.RGBA, pts [][2]float64, col color.NRGBA, supersample int) {
	if dst == nil || col.A == 0 || len(pts) < 3 {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	mask := FillPolygonMask(w, h, pts, supersample)
	baseA := float64(col.A) / 255.0
	for y := 0; y < h; y++ {
		mo := y * mask.Stride
		for x := 0; x < w; x++ {
			ma := mask.Pix[mo+x]
			if ma == 0 {
				continue
			}
			blendPixel(dst, x, y, col.R, col.G, col.B, baseA*(float64(ma)/255.0))
		}
	}
}

// BorderLayer returns a premultiplied RGBA image of an anti-aliased rounded
// rectangle inner border (matching MoviePilot's border_layer).
func BorderLayer(w, h, radius int, col color.NRGBA, strokeWidth float64) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, max(w, 1), max(h, 1)))
	if w <= 0 || h <= 0 || col.A == 0 || strokeWidth <= 0 {
		return out
	}
	r := float64(min(radius, min(w/2, h/2)))
	cx, cy := float64(w)/2.0, float64(h)/2.0
	hw, hh := float64(w)/2.0-r, float64(h)/2.0-r
	baseA := float64(col.A) / 255.0

	for y := 0; y < h; y++ {
		dy := math.Abs(float64(y)+0.5-cy) - hh
		for x := 0; x < w; x++ {
			dx := math.Abs(float64(x)+0.5-cx) - hw
			sdf := math.Hypot(math.Max(dx, 0), math.Max(dy, 0)) + math.Min(math.Max(dx, dy), 0) - r
			outerCov := clampFloat(0.5-sdf, 0, 1)
			if outerCov <= 0 {
				continue
			}
			innerCov := clampFloat(0.5-(sdf+strokeWidth), 0, 1)
			ringCov := clampFloat(outerCov-innerCov, 0, 1)
			if ringCov <= 0.001 {
				continue
			}
			a := ringCov * baseA
			o := out.PixOffset(x, y)
			out.Pix[o+0] = clampUint8(float64(col.R) * a)
			out.Pix[o+1] = clampUint8(float64(col.G) * a)
			out.Pix[o+2] = clampUint8(float64(col.B) * a)
			out.Pix[o+3] = clampUint8(255.0 * a)
		}
	}
	return out
}

// DrawPlayBadge draws a circular translucent glass play badge centered at (cx, cy).
func DrawPlayBadge(dst *image.RGBA, cx, cy, diameter float64, ring, glass color.NRGBA) {
	if dst == nil || diameter <= 4 {
		return
	}
	rad := diameter / 2.0
	strokeW := math.Max(1.4, diameter/28.0)
	b := dst.Bounds()
	x0 := max(b.Min.X, int(math.Floor(cx-rad-2)))
	y0 := max(b.Min.Y, int(math.Floor(cy-rad-2)))
	x1 := min(b.Max.X, int(math.Ceil(cx+rad+2)))
	y1 := min(b.Max.Y, int(math.Ceil(cy+rad+2)))

	glassA := float64(glass.A) / 255.0
	ringA := float64(ring.A) / 255.0

	for y := y0; y < y1; y++ {
		dy := float64(y) + 0.5 - cy
		for x := x0; x < x1; x++ {
			dx := float64(x) + 0.5 - cx
			d := math.Hypot(dx, dy) - rad
			outerCov := clampFloat(0.5-d, 0, 1)
			if outerCov <= 0 {
				continue
			}
			innerCov := clampFloat(0.5-(d+strokeW), 0, 1)
			if glassA > 0 && innerCov > 0 {
				blendPixel(dst, x, y, glass.R, glass.G, glass.B, glassA*innerCov)
			}
			ringCov := clampFloat(outerCov-innerCov, 0, 1)
			if ringA > 0 && ringCov > 0 {
				blendPixel(dst, x, y, ring.R, ring.G, ring.B, ringA*ringCov)
			}
		}
	}

	// Play triangle slightly right of circle center (matching covers.py).
	tx := cx + diameter*0.02
	ty := cy
	tr := diameter * 0.17
	tri := [][2]float64{
		{tx - tr*0.62, ty - tr},
		{tx - tr*0.62, ty + tr},
		{tx + tr, ty},
	}
	DrawPolygon(dst, tri, ring, 3)
}

// DrawPlayChip draws a solid rounded play button chip (matching covers.py play_chip).
func DrawPlayChip(dst *image.RGBA, x, y, w, h int, fill, icon color.NRGBA) {
	if dst == nil || w <= 2 || h <= 2 {
		return
	}
	rad := max(int(math.Round(float64(h)*0.28)), 2)
	FillRoundedRect(dst, x, y, w, h, rad, fill, color.NRGBA{}, 0)
	tx := float64(x) + float64(w)*0.51
	ty := float64(y) + float64(h)*0.5
	tr := float64(h) * 0.20
	tri := [][2]float64{
		{tx - tr*0.62, ty - tr},
		{tx - tr*0.62, ty + tr},
		{tx + tr, ty},
	}
	DrawPolygon(dst, tri, icon, 3)
}

// CompositeOverAt composites a premultiplied RGBA layer onto dst at (x, y),
// supporting negative coordinates and an optional global alpha multiplier.
func CompositeOverAt(dst, src *image.RGBA, x, y int, alpha float64) {
	if dst == nil || src == nil || alpha <= 0.002 {
		return
	}
	alpha = clampFloat(alpha, 0, 1)
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if alpha >= 0.999 {
		draw.Draw(dst, image.Rect(x, y, x+sw, y+sh), src, sb.Min, draw.Over)
		return
	}
	db := dst.Bounds()
	sx0 := max(0, db.Min.X-x)
	sy0 := max(0, db.Min.Y-y)
	sx1 := min(sw, db.Max.X-x)
	sy1 := min(sh, db.Max.Y-y)
	if sx1 <= sx0 || sy1 <= sy0 {
		return
	}
	aScale := uint32(math.Round(alpha * 256.0))
	sPix, dPix := src.Pix, dst.Pix
	for sy := sy0; sy < sy1; sy++ {
		dy := y + sy
		sRow := sy * src.Stride
		dRow := (dy - db.Min.Y) * dst.Stride
		for sx := sx0; sx < sx1; sx++ {
			so := sRow + sx*4
			saRaw := uint32(sPix[so+3])
			if saRaw == 0 {
				continue
			}
			sa := (saRaw * aScale) >> 8
			if sa == 0 {
				continue
			}
			inv := 255 - sa
			do := dRow + (x+sx-db.Min.X)*4
			sr := (uint32(sPix[so+0]) * aScale) >> 8
			sg := (uint32(sPix[so+1]) * aScale) >> 8
			sbl := (uint32(sPix[so+2]) * aScale) >> 8
			r := sr + (uint32(dPix[do+0])*inv+127)/255
			g := sg + (uint32(dPix[do+1])*inv+127)/255
			bl := sbl + (uint32(dPix[do+2])*inv+127)/255
			a := sa + (uint32(dPix[do+3])*inv+127)/255
			if r > 255 {
				r = 255
			}
			if g > 255 {
				g = 255
			}
			if bl > 255 {
				bl = 255
			}
			if a > 255 {
				a = 255
			}
			dPix[do+0] = uint8(r)
			dPix[do+1] = uint8(g)
			dPix[do+2] = uint8(bl)
			dPix[do+3] = uint8(a)
		}
	}
}

// ShadowLayerBox draws a blurred rounded-rectangle drop shadow onto dst.
func ShadowLayerBox(dst *image.RGBA, x, y, w, h, radius int, blur, alpha float64, offsetY int) {
	if dst == nil || w <= 0 || h <= 0 || alpha <= 0.005 {
		return
	}
	blurR := max(int(math.Round(blur)), 2)
	pad := blurR*2 + 4
	bw, bh := w+pad*2, h+pad*2
	box := image.NewRGBA(image.Rect(0, 0, bw, bh))
	r := float64(min(radius, min(w/2, h/2)))
	cx, cy := float64(bw)/2.0, float64(bh)/2.0
	hw, hh := float64(w)/2.0-r, float64(h)/2.0-r
	aVal := clampFloat(alpha, 0, 1)

	for py := pad; py < pad+h; py++ {
		dy := math.Abs(float64(py)+0.5-cy) - hh
		for px := pad; px < pad+w; px++ {
			dx := math.Abs(float64(px)+0.5-cx) - hw
			sdf := math.Hypot(math.Max(dx, 0), math.Max(dy, 0)) + math.Min(math.Max(dx, dy), 0) - r
			cov := clampFloat(0.5-sdf, 0, 1)
			if cov > 0 {
				o := box.PixOffset(px, py)
				box.Pix[o+3] = clampUint8(cov * aVal * 255.0)
			}
		}
	}
	blurred := FastBlur(box, blurR)
	CompositeOverAt(dst, blurred, x-pad, y+offsetY-pad, 1.0)
}

// CompositeCardShaded draws a pre-rounded premultiplied card with drop shadow,
// rotation, scale, brightness shading, and opacity onto dst.
func CompositeCardShaded(dst *image.RGBA, roundedCard *image.RGBA, centerX, centerY, angleDeg, scale, brightness, opacity float64) {
	CompositeCardShadedWithShadow(dst, roundedCard, nil, centerX, centerY, angleDeg, scale, brightness, opacity)
}

// CompositeCardShadedWithShadow is CompositeCardShaded using an optional precomputed
// drop-shadow layer to avoid per-frame shadow allocations in multi-card loops.
func CompositeCardShadedWithShadow(dst, roundedCard, preShadow *image.RGBA, centerX, centerY, angleDeg, scale, brightness, opacity float64) {
	if dst == nil || roundedCard == nil || opacity <= 0.01 || scale <= 0.01 {
		return
	}
	w := float64(roundedCard.Bounds().Dx())
	h := float64(roundedCard.Bounds().Dy())

	layer := roundedCard
	if brightness < 0.995 || opacity < 0.995 {
		bInt := uint32(math.Round(clampFloat(brightness, 0.1, 2.0) * clampFloat(opacity, 0, 1) * 256.0))
		aInt := uint32(math.Round(clampFloat(opacity, 0, 1) * 256.0))
		clone := image.NewRGBA(roundedCard.Bounds())
		sp := roundedCard.Pix
		dp := clone.Pix
		for i := 0; i < len(sp); i += 4 {
			sa := uint32(sp[i+3])
			if sa == 0 {
				continue
			}
			r := (uint32(sp[i+0]) * bInt) >> 8
			g := (uint32(sp[i+1]) * bInt) >> 8
			b := (uint32(sp[i+2]) * bInt) >> 8
			if r > 255 {
				r = 255
			}
			if g > 255 {
				g = 255
			}
			if b > 255 {
				b = 255
			}
			dp[i+0] = uint8(r)
			dp[i+1] = uint8(g)
			dp[i+2] = uint8(b)
			dp[i+3] = uint8((sa * aInt) >> 8)
		}
		layer = clone
	}

	rad := angleDeg * math.Pi / 180.0
	cosA, sinA := math.Cos(rad)*scale, math.Sin(rad)*scale

	shadow := preShadow
	if shadow == nil {
		shadow = image.NewRGBA(layer.Bounds())
		sp := shadow.Pix
		rp := layer.Pix
		for i := 0; i < len(rp); i += 4 {
			sp[i+3] = uint8((uint32(rp[i+3]) * 112) >> 8)
		}
	}
	shadowOff := math.Max(4, h*0.018*scale)
	sMat := f64.Aff3{
		cosA, -sinA, centerX - (cosA*w/2 - sinA*h/2),
		sinA, cosA, centerY + shadowOff - (sinA*w/2 + cosA*h/2),
	}
	xdraw.ApproxBiLinear.Transform(dst, sMat, shadow, shadow.Bounds(), draw.Over, nil)

	mat := f64.Aff3{
		cosA, -sinA, centerX - (cosA*w/2 - sinA*h/2),
		sinA, cosA, centerY - (sinA*w/2 + cosA*h/2),
	}
	xdraw.BiLinear.Transform(dst, mat, layer, layer.Bounds(), draw.Over, nil)
}

// SmartFrameForBox frames src into (targetW, targetH) following MoviePilot's
// framing.py rules: when a portrait image (srcAspect < 1.0) is placed into a
// wide frame (targetAspect > 1.2) and hard-cropping would keep < 60% of the
// image height (MIN_KEEP_FOR_WIDE = 0.6), it preserves the complete portrait
// centered with feathered blurred side extensions rather than slicing heads or
// poster titles. Returns (framedImage, focusXRatio).
func SmartFrameForBox(src *image.RGBA, targetW, targetH int, clean bool) (*image.RGBA, float64) {
	return SmartFrameForBoxAnchor(src, targetW, targetH, 0.5, clean)
}

// SmartFrameForBoxAnchor is SmartFrameForBox with a custom horizontal anchor
// (e.g. 0.57 for Titan/IMAX to balance between left title and right preview card).
func SmartFrameForBoxAnchor(src *image.RGBA, targetW, targetH int, anchor float64, clean bool) (*image.RGBA, float64) {
	if targetW <= 0 || targetH <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1)), 0.5
	}
	if src == nil {
		return image.NewRGBA(image.Rect(0, 0, targetW, targetH)), 0.5
	}
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, targetW, targetH)), 0.5
	}
	srcAspect := float64(sw) / float64(sh)
	targetAspect := float64(targetW) / float64(targetH)

	// Rule 3 from mp_ref/framing.py: portrait image in wide box with keep ratio < 0.60 ->
	// preserve full height centered with feathered blurred extension on both sides.
	if srcAspect < 1.0 && targetAspect > 1.2 && (srcAspect/targetAspect) < 0.60 {
		// Build blurred darkened fill backdrop.
		smallW := max(targetW/4, 16)
		smallH := max(targetH/4, 16)
		small := SmartCrop(src, smallW, smallH, false)
		blurR := max(int(math.Round(float64(smallH)*0.07)), 2)
		small = FastBlur(small, blurR)
		canvas := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
		xdraw.BiLinear.Scale(canvas, canvas.Bounds(), small, small.Bounds(), draw.Src, nil)
		AdjustBrightness(canvas, 0.50)

		shownW := min(targetW, max(1, int(math.Round(float64(targetH)*srcAspect))))
		shown := image.NewRGBA(image.Rect(0, 0, shownW, targetH))
		xdraw.BiLinear.Scale(shown, shown.Bounds(), src, src.Bounds(), draw.Src, nil)

		left := int(math.Round(clampFloat(anchor*float64(targetW)-float64(shownW)/2.0, 0, float64(targetW-shownW))))
		feather := math.Max(1.0, float64(shownW)*0.07)
		ramp := make([]float64, shownW)
		for col := 0; col < shownW; col++ {
			edge := math.Min(float64(col), float64(shownW-1-col))
			t := clampFloat(edge/feather, 0, 1)
			ramp[col] = t * t * (3.0 - 2.0*t)
		}
		for y := 0; y < targetH; y++ {
			sRow := y * shown.Stride
			dRow := y * canvas.Stride
			for col := 0; col < shownW; col++ {
				dx := left + col
				if dx < 0 || dx >= targetW {
					continue
				}
				a := ramp[col]
				so := sRow + col*4
				do := dRow + dx*4
				if a >= 0.999 {
					canvas.Pix[do+0] = shown.Pix[so+0]
					canvas.Pix[do+1] = shown.Pix[so+1]
					canvas.Pix[do+2] = shown.Pix[so+2]
					canvas.Pix[do+3] = 255
				} else {
					inv := 1.0 - a
					canvas.Pix[do+0] = clampUint8(float64(canvas.Pix[do+0])*inv + float64(shown.Pix[so+0])*a)
					canvas.Pix[do+1] = clampUint8(float64(canvas.Pix[do+1])*inv + float64(shown.Pix[so+1])*a)
					canvas.Pix[do+2] = clampUint8(float64(canvas.Pix[do+2])*inv + float64(shown.Pix[so+2])*a)
					canvas.Pix[do+3] = 255
				}
			}
		}
		focusX := clampFloat((float64(left)+float64(shownW)/2.0)/float64(targetW), 0.1, 0.9)
		return canvas, focusX
	}

	_ = clean
	cropped := SmartCrop(src, targetW, targetH, false)
	fx, _ := computeSaliencyCenter(cropped)
	return cropped, clampFloat(fx, 0.15, 0.85)
}

func rgbToHSV(r, g, b uint8) (float64, float64, float64) {
	rf := float64(r) / 255.0
	gf := float64(g) / 255.0
	bf := float64(b) / 255.0
	mx := math.Max(rf, math.Max(gf, bf))
	mn := math.Min(rf, math.Min(gf, bf))
	diff := mx - mn
	var h, s float64
	if mx > 0 {
		s = diff / mx
	}
	if diff > 1e-6 {
		switch mx {
		case rf:
			h = math.Mod((gf-bf)/diff, 6.0)
			if h < 0 {
				h += 6.0
			}
		case gf:
			h = (bf-rf)/diff + 2.0
		default:
			h = (rf-gf)/diff + 4.0
		}
		h /= 6.0
	}
	return h, s, mx
}

func hsvToRGB(h, s, v float64) color.NRGBA {
	h = math.Mod(h, 1.0)
	if h < 0 {
		h += 1.0
	}
	s = clampFloat(s, 0, 1)
	v = clampFloat(v, 0, 1)
	if s <= 1e-6 {
		u := clampUint8(v * 255.0)
		return color.NRGBA{R: u, G: u, B: u, A: 255}
	}
	hf := h * 6.0
	i := int(math.Floor(hf)) % 6
	f := hf - math.Floor(hf)
	p := v * (1.0 - s)
	q := v * (1.0 - s*f)
	t := v * (1.0 - s*(1.0-f))
	var r, g, b float64
	switch i {
	case 0:
		r, g, b = v, t, p
	case 1:
		r, g, b = q, v, p
	case 2:
		r, g, b = p, v, t
	case 3:
		r, g, b = p, q, v
	case 4:
		r, g, b = t, p, v
	default:
		r, g, b = v, p, q
	}
	return color.NRGBA{R: clampUint8(r * 255.0), G: clampUint8(g * 255.0), B: clampUint8(b * 255.0), A: 255}
}

// ExtractDominantTintAndAccent ports MoviePilot's ColorHelper + _accent_and_tint:
// always extracts a dominant chromatic tint from img (macaron-normalized and
// darkened 0.85x) for subtle dark-ground tinting, and resolves accent according
// to colorMode ("auto" -> styleAccent, "image" -> HSV boosted tint, "custom" ->
// parsed customColor, "config" -> parsed configColor, with styleAccent fallback).
func ExtractDominantTintAndAccent(img *image.RGBA, styleAccent color.NRGBA, colorMode, customColor string) (accent, tint color.NRGBA) {
	return ExtractDominantTintAndAccentWithConfig(img, styleAccent, colorMode, customColor, "")
}

func ExtractDominantTintAndAccentWithConfig(img *image.RGBA, styleAccent color.NRGBA, colorMode, customColor, configColor string) (accent, tint color.NRGBA) {
	tint = color.NRGBA{R: 120, G: 110, B: 100, A: 255}
	if img != nil {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		if w > 0 && h > 0 {
			stepX := max(w/48, 1)
			stepY := max(h/48, 1)
			type bin struct {
				rSum, gSum, bSum uint64
				count            uint64
			}
			var bins [32768]bin
			bestIdx := -1
			var bestCount uint64
			for y := 0; y < h; y += stepY {
				for x := 0; x < w; x += stepX {
					o := img.PixOffset(x, y)
					r, g, bl := img.Pix[o+0], img.Pix[o+1], img.Pix[o+2]
					// Filter out near-black, near-white, and near-gray pixels (threshold=30).
					mx := max(r, max(g, bl))
					mn := min(r, min(g, bl))
					if mx < 30 || mn > 225 || (mx-mn) < 30 {
						continue
					}
					idx := (int(r>>3) << 10) | (int(g>>3) << 5) | int(bl>>3)
					bins[idx].rSum += uint64(r)
					bins[idx].gSum += uint64(g)
					bins[idx].bSum += uint64(bl)
					bins[idx].count++
					if bins[idx].count > bestCount {
						bestCount = bins[idx].count
						bestIdx = idx
					}
				}
			}
			if bestIdx >= 0 && bestCount > 0 {
				bn := bins[bestIdx]
				domR := uint8(bn.rSum / bn.count)
				domG := uint8(bn.gSum / bn.count)
				domB := uint8(bn.bSum / bn.count)
				// Macaron adjustment (s in [0.3, 0.6], v in [0.6, 0.9]) + 0.85 darken.
				hv, sv, vv := rgbToHSV(domR, domG, domB)
				sv = clampFloat(sv, 0.30, 0.60)
				vv = clampFloat(vv, 0.60, 0.90)
				mac := hsvToRGB(hv, sv, vv)
				tint = color.NRGBA{
					R: clampUint8(float64(mac.R) * 0.85),
					G: clampUint8(float64(mac.G) * 0.85),
					B: clampUint8(float64(mac.B) * 0.85),
					A: 255,
				}
			}
		}
	}

	accent = styleAccent
	switch strings.ToLower(strings.TrimSpace(colorMode)) {
	case "image":
		hv, sv, _ := rgbToHSV(tint.R, tint.G, tint.B)
		accent = hsvToRGB(hv, clampFloat(sv, 0.45, 0.72), 0.95)
	case "custom":
		if parsed, ok := ParseMPColor(customColor); ok {
			accent = parsed
		}
	case "config":
		if parsed, ok := ParseMPColor(configColor); ok {
			accent = parsed
		}
	}
	return accent, tint
}
