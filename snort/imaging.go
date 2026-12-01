package snort

import (
	"image"
	"image/draw"
	"math"
	"sync"
)

// imageWork lets one heavy picture job run at a time. A 2K cut-out is ~50 MB
// as float RGBA and a job holds several plus their resizes; two or three at
// once filled the 1 GB server and froze it (2026-12-01, a dry test's cut-outs
// arriving together with a retry).
var imageWork sync.Mutex

// Small image helpers for the headshot pipeline: a float RGBA picture with
// straight (not premultiplied) colour, an area resampler, and PNG-friendly
// conversions. Everything stays in the standard library.

// fimg is a picture as float32 RGBA, colour in 0..1, straight alpha.
type fimg struct {
	W, H int
	Pix  []float32 // r g b a per pixel, row by row
}

func newF(w, h int) *fimg { return &fimg{W: w, H: h, Pix: make([]float32, w*h*4)} }

func (f *fimg) at(x, y int) []float32 { i := (y*f.W + x) * 4; return f.Pix[i : i+4] }

// toF converts any image to a fimg.
func toF(img image.Image) *fimg {
	b := img.Bounds()
	n := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(n, n.Bounds(), img, b.Min, draw.Src)
	f := newF(b.Dx(), b.Dy())
	for i := 0; i < len(n.Pix); i++ {
		f.Pix[i] = float32(n.Pix[i]) / 255
	}
	return f
}

// toNRGBA converts back, rounding.
func (f *fimg) toNRGBA() *image.NRGBA {
	n := image.NewNRGBA(image.Rect(0, 0, f.W, f.H))
	for i, v := range f.Pix {
		n.Pix[i] = uint8(math.Round(float64(clamp01(v)) * 255))
	}
	return n
}

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// resize scales f to w x h with an area filter (each output pixel averages
// the source area it covers), on premultiplied colour so edges stay clean.
func (f *fimg) resize(w, h int) *fimg {
	if w == f.W && h == f.H {
		c := newF(w, h)
		copy(c.Pix, f.Pix)
		return c
	}
	pre := newF(f.W, f.H)
	for i := 0; i < len(f.Pix); i += 4 {
		a := f.Pix[i+3]
		pre.Pix[i], pre.Pix[i+1], pre.Pix[i+2], pre.Pix[i+3] = f.Pix[i]*a, f.Pix[i+1]*a, f.Pix[i+2]*a, a
	}
	tmp := resample1D(pre, w, true)
	out := resample1D(tmp, h, false)
	for i := 0; i < len(out.Pix); i += 4 {
		if a := out.Pix[i+3]; a > 1e-6 {
			out.Pix[i], out.Pix[i+1], out.Pix[i+2] = out.Pix[i]/a, out.Pix[i+1]/a, out.Pix[i+2]/a
		} else {
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = 0, 0, 0, 0
		}
	}
	return out
}

// resample1D resizes along one axis: area average when shrinking, linear
// when growing.
func resample1D(src *fimg, n int, horiz bool) *fimg {
	srcN, other := src.H, src.W
	if horiz {
		srcN, other = src.W, src.H
	}
	var out *fimg
	if horiz {
		out = newF(n, src.H)
	} else {
		out = newF(src.W, n)
	}
	scale := float64(srcN) / float64(n)
	idx := func(i, o int) int {
		if horiz {
			return (o*src.W + i) * 4
		}
		return (i*src.W + o) * 4
	}
	oidx := func(i, o int) int {
		if horiz {
			return (o*out.W + i) * 4
		}
		return (i*out.W + o) * 4
	}
	for i := 0; i < n; i++ {
		var ws []float64
		var is []int
		if scale >= 1 { // shrink: area
			a, b := float64(i)*scale, float64(i+1)*scale
			for s := int(a); s < int(math.Ceil(b)) && s < srcN; s++ {
				w := math.Min(b, float64(s+1)) - math.Max(a, float64(s))
				if w > 0 {
					ws, is = append(ws, w), append(is, s)
				}
			}
		} else { // grow: linear
			c := (float64(i)+0.5)*scale - 0.5
			s0 := int(math.Floor(c))
			t := c - float64(s0)
			for k, w := range []float64{1 - t, t} {
				s := s0 + k
				if s < 0 {
					s = 0
				}
				if s >= srcN {
					s = srcN - 1
				}
				ws, is = append(ws, w), append(is, s)
			}
		}
		var sum float64
		for _, w := range ws {
			sum += w
		}
		for o := 0; o < other; o++ {
			var acc [4]float64
			for k, s := range is {
				p := src.Pix[idx(s, o):]
				for c := 0; c < 4; c++ {
					acc[c] += float64(p[c]) * ws[k]
				}
			}
			q := out.Pix[oidx(i, o):]
			for c := 0; c < 4; c++ {
				q[c] = float32(acc[c] / sum)
			}
		}
	}
	return out
}

// over draws src onto dst at (dx, dy) with straight-alpha "over".
func over(dst, src *fimg, dx, dy int) {
	for y := 0; y < src.H; y++ {
		ty := y + dy
		if ty < 0 || ty >= dst.H {
			continue
		}
		for x := 0; x < src.W; x++ {
			tx := x + dx
			if tx < 0 || tx >= dst.W {
				continue
			}
			s := src.at(x, y)
			sa := s[3]
			if sa <= 0 {
				continue
			}
			d := dst.at(tx, ty)
			da := d[3]
			oa := sa + da*(1-sa)
			for c := 0; c < 3; c++ {
				d[c] = (s[c]*sa + d[c]*da*(1-sa)) / oa
			}
			d[3] = oa
		}
	}
}

// alphaBox returns the bounding box of pixels with alpha above t, or an
// empty rectangle.
func (f *fimg) alphaBox(t float32) image.Rectangle {
	x0, y0, x1, y1 := f.W, f.H, -1, -1
	for y := 0; y < f.H; y++ {
		for x := 0; x < f.W; x++ {
			if f.Pix[(y*f.W+x)*4+3] > t {
				if x < x0 {
					x0 = x
				}
				if x > x1 {
					x1 = x
				}
				if y < y0 {
					y0 = y
				}
				if y > y1 {
					y1 = y
				}
			}
		}
	}
	if x1 < 0 {
		return image.Rectangle{}
	}
	return image.Rect(x0, y0, x1+1, y1+1)
}

// crop returns the part of f inside r.
func (f *fimg) crop(r image.Rectangle) *fimg {
	r = r.Intersect(image.Rect(0, 0, f.W, f.H))
	out := newF(r.Dx(), r.Dy())
	for y := 0; y < r.Dy(); y++ {
		copy(out.Pix[y*out.W*4:(y+1)*out.W*4], f.Pix[((y+r.Min.Y)*f.W+r.Min.X)*4:((y+r.Min.Y)*f.W+r.Max.X)*4])
	}
	return out
}
