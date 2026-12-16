package notify

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"math"
)

const (
	posterCardWidth  = 1280
	posterCardHeight = 720
	posterCardRatio  = 0.80 // poster height as a fraction of canvas height
)

// buildPosterCard composes a landscape 16:9 card: a blurred & darkened copy of the
// poster fills the background while a smaller, centered copy of the poster sits on top
// with a soft shadow and thin border. Telegram scales landscape photos by width, so
// the resulting chat card shows the poster noticeably smaller than a raw 2:3 photo.
// Returns nil when the input cannot be decoded (caller keeps the original bytes).
func buildPosterCard(raw []byte) []byte {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil || src == nil {
		return nil
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw < 32 || sh < 32 {
		return nil
	}

	// Background: cover-fit, large soft blur, darkened.
	small := coverResize(src, 160, 90)
	blurred := boxBlur(small, 3)
	bg := fitResize(blurred, posterCardWidth, posterCardHeight)
	darkenRGBA(bg, 0.42)

	canvas := image.NewRGBA(image.Rect(0, 0, posterCardWidth, posterCardHeight))
	draw.Draw(canvas, canvas.Bounds(), bg, image.Point{}, draw.Src)

	// Poster: fit height to posterCardRatio of the canvas, keep aspect, clamp width.
	targetH := int(float64(posterCardHeight) * posterCardRatio)
	targetW := int(math.Round(float64(targetH) * float64(sw) / float64(sh)))
	maxW := posterCardWidth * 42 / 100
	if targetW > maxW {
		targetW = maxW
		targetH = int(math.Round(float64(targetW) * float64(sh) / float64(sw)))
	}
	if targetW < 16 || targetH < 16 {
		return nil
	}
	poster := resizeBilinear(src, targetW, targetH)
	x0 := (posterCardWidth - targetW) / 2
	y0 := (posterCardHeight - targetH) / 2

	// Soft shadow then thin translucent border, then the poster itself.
	drawSoftShadow(canvas, x0, y0, targetW, targetH)
	drawRectColor(canvas, x0-2, y0-2, targetW+4, targetH+4, color.RGBA{R: 255, G: 255, B: 255, A: 72})
	draw.Draw(canvas, image.Rect(x0, y0, x0+targetW, y0+targetH), poster, image.Point{}, draw.Over)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 86}); err != nil {
		return nil
	}
	return buf.Bytes()
}

func drawSoftShadow(dst *image.RGBA, x, y, w, h int) {
	const spread = 14
	for i := spread; i >= 1; i-- {
		a := uint8(18 + (spread-i)*3)
		drawRectColor(dst, x-i, y-i+4, w+2*i, h+2*i, color.RGBA{R: 0, G: 0, B: 0, A: a})
	}
}

func drawRectColor(dst *image.RGBA, x, y, w, h int, c color.RGBA) {
	r := image.Rect(x, y, x+w, y+h).Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	draw.Draw(dst, r, image.NewUniform(c), image.Point{}, draw.Over)
}

func darkenRGBA(img *image.RGBA, factor float64) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i] = uint8(float64(img.Pix[i]) * factor)
			img.Pix[i+1] = uint8(float64(img.Pix[i+1]) * factor)
			img.Pix[i+2] = uint8(float64(img.Pix[i+2]) * factor)
		}
	}
}

// coverResize scales src to completely fill w x h and center-crops the overflow.
func coverResize(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	sw, sh := float64(b.Dx()), float64(b.Dy())
	scale := math.Max(float64(w)/sw, float64(h)/sh)
	nw := int(math.Ceil(sw * scale))
	nh := int(math.Ceil(sh * scale))
	scaled := resizeBilinear(src, nw, nh)
	x0 := (nw - w) / 2
	y0 := (nh - h) / 2
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), scaled, image.Point{X: x0, Y: y0}, draw.Src)
	return out
}

// fitResize resizes src to exactly w x h (stretching); used for already-cover-sized inputs.
func fitResize(src image.Image, w, h int) *image.RGBA {
	return resizeBilinear(src, w, h)
}

// resizeBilinear scales src to w x h using bilinear sampling.
func resizeBilinear(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if sw == 0 || sh == 0 || w <= 0 || h <= 0 {
		return dst
	}
	// Pre-extract source pixels as NRGBA for fast indexing.
	srcRGBA := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	draw.Draw(srcRGBA, srcRGBA.Bounds(), src, b.Min, draw.Src)
	xr := float64(sw) / float64(w)
	yr := float64(sh) / float64(h)
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*yr - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(fy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := fy - float64(y0)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*xr - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(fx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := fx - float64(x0)
			i00 := srcRGBA.PixOffset(x0, y0)
			i10 := srcRGBA.PixOffset(x1, y0)
			i01 := srcRGBA.PixOffset(x0, y1)
			i11 := srcRGBA.PixOffset(x1, y1)
			di := dst.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				top := float64(srcRGBA.Pix[i00+c])*(1-wx) + float64(srcRGBA.Pix[i10+c])*wx
				bot := float64(srcRGBA.Pix[i01+c])*(1-wx) + float64(srcRGBA.Pix[i11+c])*wx
				dst.Pix[di+c] = uint8(math.Round(top*(1-wy) + bot*wy))
			}
		}
	}
	return dst
}

// boxBlur applies a separable box blur of the given radius to an RGBA image.
func boxBlur(src *image.RGBA, radius int) *image.RGBA {
	if radius <= 0 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	tmp := image.NewRGBA(image.Rect(0, 0, w, h))
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	div := float64(2*radius + 1)
	// horizontal pass
	for y := 0; y < h; y++ {
		var sum [4]float64
		for k := -radius; k <= radius; k++ {
			x := clampInt(k, 0, w-1)
			i := src.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				sum[c] += float64(src.Pix[i+c])
			}
		}
		for x := 0; x < w; x++ {
			di := tmp.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				tmp.Pix[di+c] = uint8(sum[c] / div)
			}
			outX := clampInt(x-radius, 0, w-1)
			inX := clampInt(x+radius+1, 0, w-1)
			oi := src.PixOffset(outX, y)
			ii := src.PixOffset(inX, y)
			for c := 0; c < 4; c++ {
				sum[c] += float64(src.Pix[ii+c]) - float64(src.Pix[oi+c])
			}
		}
	}
	// vertical pass (tmp -> out)
	for x := 0; x < w; x++ {
		var sum [4]float64
		for k := -radius; k <= radius; k++ {
			y := clampInt(k, 0, h-1)
			i := tmp.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				sum[c] += float64(tmp.Pix[i+c])
			}
		}
		for y := 0; y < h; y++ {
			di := out.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				out.Pix[di+c] = uint8(sum[c] / div)
			}
			oy := clampInt(y-radius, 0, h-1)
			ny := clampInt(y+radius+1, 0, h-1)
			oi := tmp.PixOffset(x, oy)
			ni := tmp.PixOffset(x, ny)
			for c := 0; c < 4; c++ {
				sum[c] += float64(tmp.Pix[ni+c]) - float64(tmp.Pix[oi+c])
			}
		}
	}
	return out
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
