package snort

import (
	"math"
	"sort"
)

// Edge clean-up of an AI cut-out (Marek 2026-11-30: "photos edited with
// Seedream often come with a thin line of bright pixels on the edge, clean
// these up"). On the brand circle, in black and white, a light rim around
// the hair and shoulders stands out. Three steps, in order:
//
//  1. Colour pull-in: every edge pixel (see-through at all, or within
//     edgeBand pixels of the see-through area) takes its colour from the
//     nearest fully solid pixels inside the person. The alpha is kept, so
//     thin hair stays, but it loses the light halo it carried.
//  2. Bright-line check: an edge pixel that is still clearly brighter than
//     the solid pixels just inside it is darkened to match them.
//  3. Choke: only where step 2 found a bright line, the alpha is pulled in
//     by about a pixel. Hair elsewhere keeps its full softness.

const (
	edgeBand   = 3    // pixels from the see-through area that count as edge
	solidAlpha = 0.98 // alpha from which a pixel counts as solid inside
	brightGap  = 0.12 // luminance (0..1) above the inside that counts as a bright line
	pullRadius = 6    // how far to look inside for solid colour
	chokeBy    = 0.55 // alpha kept on a bright-line pixel (about one pixel pulled in)
)

func lum(p []float32) float32 { return 0.2126*p[0] + 0.7152*p[1] + 0.0722*p[2] }

// defringe cleans the edge of a cut-out in place and returns how many edge
// pixels it changed (for the tests and the log).
// smoothOn switches the outline smoothing (on; trials may turn it off).
var smoothOn = true

func defringe(f *fimg) int { return defringeWith(f, smoothOn) }

// defringeWith is defringe with the outline smoothing on or off. The
// smoothing is for Seedream's own rough cut-outs; on the portrait model's
// cut-outs (cutout.go) it turns fine strands into blobs, so it stays off.
func defringeWith(f *fimg, smooth bool) int {
	if smooth {
		smoothOutline(f)
	}
	W, H := f.W, f.H
	alpha := func(x, y int) float32 { return f.Pix[(y*W+x)*4+3] }
	// Distance (in pixels, chessboard) to the nearest pixel that is not solid.
	const far = 1 << 20
	dist := make([]int, W*H)
	queue := make([]int, 0, W*H/8)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			if alpha(x, y) < solidAlpha {
				dist[y*W+x] = 0
				queue = append(queue, y*W+x)
			} else {
				dist[y*W+x] = far
			}
		}
	}
	for qi := 0; qi < len(queue); qi++ {
		i := queue[qi]
		x, y := i%W, i/W
		d := dist[i]
		if d >= pullRadius+edgeBand {
			continue
		}
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				nx, ny := x+dx, y+dy
				if nx < 0 || ny < 0 || nx >= W || ny >= H {
					continue
				}
				j := ny*W + nx
				if dist[j] > d+1 {
					dist[j] = d + 1
					queue = append(queue, j)
				}
			}
		}
	}
	isEdge := func(i int) bool { return f.Pix[i*4+3] > 0.004 && dist[i] <= edgeBand }
	isInside := func(i int) bool { return dist[i] > edgeBand && dist[i] <= edgeBand+pullRadius }

	// The colour of the solid inside near each edge pixel: average of inside
	// pixels within pullRadius, weighted towards the closest.
	orig := make([]float32, len(f.Pix))
	copy(orig, f.Pix)
	changed := 0
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			i := y*W + x
			if !isEdge(i) {
				continue
			}
			var acc [3]float32
			var wsum float32
			r := pullRadius + edgeBand
			for dy := -r; dy <= r; dy++ {
				ny := y + dy
				if ny < 0 || ny >= H {
					continue
				}
				for dx := -r; dx <= r; dx++ {
					nx := x + dx
					if nx < 0 || nx >= W {
						continue
					}
					j := ny*W + nx
					if !isInside(j) {
						continue
					}
					w := 1 / float32(1+dx*dx+dy*dy)
					p := orig[j*4:]
					acc[0] += p[0] * w
					acc[1] += p[1] * w
					acc[2] += p[2] * w
					wsum += w
				}
			}
			if wsum == 0 {
				continue // a thin bit (hair) with no solid inside nearby: leave it
			}
			in := []float32{acc[0] / wsum, acc[1] / wsum, acc[2] / wsum}
			p := f.Pix[i*4:]
			// 1. pull the colour in; the more see-through, the more of the inside colour.
			a := p[3]
			mix := float32(1)
			if a >= solidAlpha {
				mix = 0.6 // solid edge pixels keep some of their own detail
			}
			for c := 0; c < 3; c++ {
				p[c] = p[c]*(1-mix) + in[c]*mix
			}
			// 2 + 3. a bright line that survives is darkened and choked.
			if lum(orig[i*4:]) > lum(in)+brightGap {
				for c := 0; c < 3; c++ {
					p[c] = in[c]
				}
				if dist[i] <= 1 {
					p[3] = a * chokeBy
				}
			}
			changed++
		}
	}
	changed += fadeHaze(f, orig)
	changed += unwall(f)
	return changed
}

// unwall (2026-12-01, curly hair test): in big curly hair the AI keeps the
// light wall behind the outer curls as solid pixels, a pale web around the
// head. In the hair's outer band (wallBand px of the see-through area, at
// 2048), above the chin, a pixel that is not skin, sits in dark hair (most
// of its neighbours dark) and is clearly brighter than that hair (its 25th
// percentile) fades out. Grey or blonde
// hair is as light as its neighbours and stays; collars and shirts are below
// the chin; earrings sit deeper inside the hair.
const (
	wallBand = 60   // px at 2048
	wallGap  = 0.25 // brighter than the local hair by this much (0..1)
	wallFade = 0.2  // over this much more it is fully gone
	wallDark = 0.3  // most of the neighbours must be darker than this (dark hair)
)

func unwall(f *fimg) int {
	W, H := f.W, f.H
	scale := float64(max(W, H)) / 2048
	band := int(wallBand * scale)
	// the chin: below it nothing is touched
	chin := H * 45 / 100
	fc := findFace(f)
	if fc.ok {
		chin = min(H, int(fc.top+1.3*fc.width))
	}
	// the face itself, ears and glasses arms included: never touched
	nearFace := func(x, y int) bool {
		return fc.ok && float64(y) >= fc.top-0.1*fc.width && math.Abs(float64(x)-fc.cx) < 0.75*fc.width
	}
	// distance (chessboard) to the see-through area, up to band
	const far = 1 << 20
	dist := make([]int, W*H)
	queue := make([]int, 0, W*H/8)
	for i := 0; i < W*H; i++ {
		if f.Pix[i*4+3] < 0.5 {
			queue = append(queue, i)
		} else {
			dist[i] = far
		}
	}
	for qi := 0; qi < len(queue); qi++ {
		i := queue[qi]
		x, y, d := i%W, i/W, dist[i]
		if d >= band {
			continue
		}
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				nx, ny := x+dx, y+dy
				if nx < 0 || ny < 0 || nx >= W || ny >= H {
					continue
				}
				if j := ny*W + nx; dist[j] > d+1 {
					dist[j] = d + 1
					queue = append(queue, j)
				}
			}
		}
	}
	lumAt := func(i int) float64 { return float64(lum(f.Pix[i*4:])) }
	r := max(4, int(12*scale))
	step := max(1, r/4)
	n := 0
	var neigh []float64
	for y := 0; y < chin; y++ {
		for x := 0; x < W; x++ {
			i := y*W + x
			p := f.Pix[i*4:]
			if p[3] < 0.5 || dist[i] == 0 || dist[i] > band || isSkin(p) || nearFace(x, y) {
				continue
			}
			l := lumAt(i)
			if l < 0.4 {
				continue
			}
			neigh = neigh[:0]
			for dy := -r; dy <= r; dy += step {
				for dx := -r; dx <= r; dx += step {
					nx, ny := x+dx, y+dy
					if nx < 0 || ny < 0 || nx >= W || ny >= H {
						continue
					}
					if j := ny*W + nx; f.Pix[j*4+3] >= 0.5 {
						neigh = append(neigh, lumAt(j))
					}
				}
			}
			if len(neigh) < 6 {
				continue
			}
			sort.Float64s(neigh)
			if neigh[len(neigh)/2] > wallDark {
				continue // not inside dark hair (an ear, a collar, light hair)
			}
			hair := neigh[len(neigh)/4]
			if over := l - hair - wallGap; over > 0 {
				p[3] *= float32(math.Max(0, 1-over/wallFade))
				n++
			}
		}
	}
	return n
}

// fadeHaze handles see-through wisps further out than the edge band (long
// hair against a light wall leaves a pale haze): a wisp clearly brighter
// than the solid hair or skin near it takes that colour and fades; a pale
// wisp with nothing solid nearby fades too. Wisps as dark as the hair stay.
func fadeHaze(f *fimg, orig []float32) int {
	const radius = 14
	W, H := f.W, f.H
	n := 0
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			p := f.Pix[(y*W+x)*4:]
			if p[3] <= 0.004 || p[3] >= 0.9 {
				continue
			}
			var acc [3]float32
			var wsum float32
			for dy := -radius; dy <= radius; dy += 2 {
				ny := y + dy
				if ny < 0 || ny >= H {
					continue
				}
				for dx := -radius; dx <= radius; dx += 2 {
					nx := x + dx
					if nx < 0 || nx >= W {
						continue
					}
					q := orig[(ny*W+nx)*4:]
					if q[3] < solidAlpha {
						continue
					}
					w := 1 / float32(1+dx*dx+dy*dy)
					acc[0] += q[0] * w
					acc[1] += q[1] * w
					acc[2] += q[2] * w
					wsum += w
				}
			}
			var in []float32
			if wsum > 0 {
				in = []float32{acc[0] / wsum, acc[1] / wsum, acc[2] / wsum}
			}
			switch {
			case in != nil && lum(p) <= lum(in)+brightGap:
				// as light as the hair next to it (blonde, grey): keep
			case p[3] < 0.25 && lum(p) > 0.45:
				// a faint, light wisp: the wall behind the photo, not hair
				p[3] = 0
				n++
			case in != nil:
				p[0], p[1], p[2] = in[0], in[1], in[2]
				p[3] *= 0.4
				n++
			case lum(p) > 0.7:
				p[3] *= 0.4
				n++
			}
		}
	}
	return n
}

// smoothOutline rounds the outline of an AI cut-out (Marek 2026-12-01:
// edges are "how we tell a poor photoshop from a good edit"). Seedream's
// mask is drawn coarser than the picture: its outline is a polygon of
// straight runs with corners, soft only across ~3 px. The alpha is blurred
// (outlineSigma, at 2048 px; scaled with the size) and pulled back to a
// thin anti-aliased edge, which turns the corners into curves. Fine detail
// away from the body mass (strands of hair, wisps) keeps its own alpha: where
// the original is clearly more opaque than the smoothed one and the blurred
// mass there is thin. Run before the colour pull-in, so pixels it fills
// take their colour from inside.
const (
	outlineSigma = 3.0  // px at 2048
	outlineGain  = 2.2  // steepness of the edge after blurring
	strandMass   = 0.25 // blurred alpha below this = thin detail, keep it
)

func smoothOutline(f *fimg) {
	W, H := f.W, f.H
	sigma := outlineSigma * float64(max(W, H)) / 2048
	if sigma < 0.8 {
		return
	}
	a := make([]float32, W*H)
	for i := range a {
		a[i] = f.Pix[i*4+3]
	}
	b := gaussBlur(a, W, H, sigma)
	for i := range a {
		s := clamp01((b[i]-0.5)*outlineGain + 0.5)
		if a[i] > s+0.3 && b[i] < strandMass {
			continue // a strand of hair: keep it
		}
		f.Pix[i*4+3] = s
	}
}

// gaussBlur: separable Gaussian blur of a W x H plane.
func gaussBlur(src []float32, W, H int, sigma float64) []float32 {
	r := int(math.Ceil(3 * sigma))
	k := make([]float32, 2*r+1)
	var sum float32
	for i := -r; i <= r; i++ {
		k[i+r] = float32(math.Exp(-float64(i*i) / (2 * sigma * sigma)))
		sum += k[i+r]
	}
	for i := range k {
		k[i] /= sum
	}
	tmp := make([]float32, W*H)
	out := make([]float32, W*H)
	for y := 0; y < H; y++ {
		row := src[y*W : (y+1)*W]
		for x := 0; x < W; x++ {
			var v float32
			for i := -r; i <= r; i++ {
				xx := x + i
				if xx < 0 {
					xx = 0
				} else if xx >= W {
					xx = W - 1
				}
				v += row[xx] * k[i+r]
			}
			tmp[y*W+x] = v
		}
	}
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			var v float32
			for i := -r; i <= r; i++ {
				yy := y + i
				if yy < 0 {
					yy = 0
				} else if yy >= H {
					yy = H - 1
				}
				v += tmp[yy*W+x] * k[i+r]
			}
			out[y*W+x] = v
		}
	}
	return out
}
