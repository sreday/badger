package snort

import (
	"image"
	"math"
)

// recolour moves a finished headshot from one brand's circle to another's
// without a cut-out: the person is grey, the circle coloured, so per pixel
// the old circle colour can be split from the person and the person blended
// again over the new circle. Hair edges survive (a plain mask would cut
// them). The formula is the one used for PEC London (2026-10-17):
//
//	least squares over R, G, B:  I - C_old = -a * C_old + u
//	a clipped to 0..1 (1 = all person, 0 = all circle)
//	out = I + circle_alpha * (1 - a) * (C_new - C_old)
//
// Pixels outside the circle (corners, a head above it) are left alone.
func recolour(src image.Image, from, to *circle) *image.NRGBA {
	I := toF(src)
	if I.W != hsSize || I.H != hsSize {
		I = I.resize(hsSize, hsSize)
	}
	out := newF(hsSize, hsSize)
	copy(out.Pix, I.Pix)
	for i := 0; i < len(I.Pix); i += 4 {
		oa := from.img.Pix[i+3]
		na := to.img.Pix[i+3]
		if oa <= 0 && na <= 0 {
			continue
		}
		if I.Pix[i+3] <= 0 {
			continue
		}
		cold := from.img.Pix[i : i+3]
		cnew := to.img.Pix[i : i+3]
		px := I.Pix[i : i+3]
		a := personShare(px, cold)
		w := float32(math.Max(float64(oa), float64(na))) * (1 - a)
		for c := 0; c < 3; c++ {
			out.Pix[i+c] = clamp01(px[c] + w*(cnew[c]-cold[c]))
		}
	}
	return out.toNRGBA()
}

// personShare solves I - C = -a*C + u for a (how much of the pixel is the
// grey person rather than the circle colour C).
func personShare(I, C []float32) float32 {
	var mx, my float64
	x := [3]float64{float64(C[0]), float64(C[1]), float64(C[2])}
	y := [3]float64{float64(I[0] - C[0]), float64(I[1] - C[1]), float64(I[2] - C[2])}
	for c := 0; c < 3; c++ {
		mx += x[c] / 3
		my += y[c] / 3
	}
	var vx, cxy float64
	for c := 0; c < 3; c++ {
		vx += (x[c] - mx) * (x[c] - mx)
		cxy += (x[c] - mx) * (y[c] - my)
	}
	if vx < 1e-4 {
		// A grey-ish circle colour gives no slope to read: fall back on the
		// distance from the circle colour.
		d := math.Abs(y[0]) + math.Abs(y[1]) + math.Abs(y[2])
		return float32(math.Min(1, d/0.15))
	}
	a := -cxy / vx
	return float32(math.Max(0, math.Min(1, a)))
}
