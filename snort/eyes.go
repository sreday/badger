package snort

import "math"

// The eye line (2026-12-14). A solo headshot is hung by the eyes: every
// speaker's eyes sit on the same line of the card. Until now that line was
// worked out from the hairline (eyes 0.45 face widths under it), so a
// fringe over the forehead put the eyes too high, and hair read as face
// (light brown, the colour of skin) put them 120 px too low on a head 15%
// too big. findEyes reads the eyes themselves, by brightness alone, so it
// also works on black and white pictures.
//
// Like compose.go this file has a line-by-line JavaScript twin in the four
// sites' headshots.html: change both together.

// eyeDrop is how far under the hairline the eyes sit, in face widths. With
// the solo targets (hairline y 176, face width 294) the eye line of a solo
// is y 346: where the outline framing put the eyes of the test cut-outs
// (345 to 347), and the middle of where the hairline framing put them (351,
// spread 266 to 461).
const eyeDrop = 0.58

// Eyes are a face's own between eyeGapMin and eyeGapMax face widths under
// the top found by colour; past eyeGapHead that top is the top of the head
// (hair read as face, or a bald head), not a hairline. Hairlines of the test
// cut-outs: 0.47 to 0.67.
const (
	eyeGapMin  = 0.12
	eyeGapMax  = 1.15
	eyeGapHead = 0.7
)

// eyes is the pair of eyes found in a cut-out: their row, the point between
// them, and the face width the match was made at.
type eyes struct {
	y, cx, f float64
	score    float64 // grey levels the eyes are darker than the nose bridge and the cheeks
	ok       bool
}

// eyeMinScore: under this many grey levels of contrast the eyes are not
// taken as found (the weakest true pair of the 88 test cut-outs had 31).
const eyeMinScore = 22.0

// eyeCover: how much of each measured box must be on the person.
const eyeCover = 0.85

// greySums are summed-area tables of a cut-out's grey levels and of its
// solid pixels, so the mean grey of any box costs four reads.
type greySums struct {
	w, h int
	g, n []float64
}

func newGreySums(f *fimg) *greySums {
	s := &greySums{w: f.W + 1, h: f.H + 1}
	s.g = make([]float64, s.w*s.h)
	s.n = make([]float64, s.w*s.h)
	for y := 0; y < f.H; y++ {
		var rg, rn float64
		for x := 0; x < f.W; x++ {
			p := f.Pix[(y*f.W+x)*4 : (y*f.W+x)*4+4]
			if p[3] > 0.5 {
				rg += 255 * float64(0.299*p[0]+0.587*p[1]+0.114*p[2])
				rn++
			}
			i := (y+1)*s.w + x + 1
			s.g[i] = s.g[i-s.w] + rg
			s.n[i] = s.n[i-s.w] + rn
		}
	}
	return s
}

// box is the mean grey of the person's pixels in a box, and whether enough
// of the box is on the person.
func (s *greySums) box(x0, y0, x1, y1 float64) (float64, bool) {
	c := func(v float64, hi int) int {
		i := int(math.Round(v))
		if i < 0 {
			return 0
		}
		if i > hi {
			return hi
		}
		return i
	}
	ax, bx, ay, by := c(x0, s.w-1), c(x1, s.w-1), c(y0, s.h-1), c(y1, s.h-1)
	area := math.Round(x1-x0) * math.Round(y1-y0)
	if bx <= ax || by <= ay || area <= 0 {
		return 0, false
	}
	sum := func(t []float64) float64 { return t[by*s.w+bx] - t[ay*s.w+bx] - t[by*s.w+ax] + t[ay*s.w+ax] }
	n := sum(s.n)
	if n < eyeCover*area {
		return 0, false
	}
	return sum(s.g) / n, true
}

// findEyes looks for the one pattern only a pair of eyes makes: two dark
// boxes side by side with a brighter nose bridge between them and brighter
// cheeks under them. It is tried at every row of the head, a few face
// sizes and a few centres; the best match wins. Left and right must be
// about as dark as each other (a head turned away has one eye in shadow
// or off the face, and is not hung by its eyes).
//
// A parting shows the same pattern (bright skin between dark hair, the
// forehead under it): with a face found by colour, findFace looks for the
// eyes from a fifth of a face width under its top.
func findEyes(f *fimg) eyes { return findEyesBelow(f, 0) }

// findEyesBelow is findEyes from row min down.
func findEyesBelow(f *fimg, min float64) eyes {
	sil := readSilhouette(f)
	if !sil.ok {
		return eyes{}
	}
	L := float64(sil.neck - sil.top)
	from := math.Max(float64(sil.top)+0.25*L, min)
	to := float64(sil.top) + 0.8*L
	s := newGreySums(f)
	best := eyes{score: -1e9}
	for _, fs := range []float64{0.42, 0.5, 0.58, 0.66} {
		F := fs * L
		h := 0.035 * F
		for _, sx := range []float64{-0.08, -0.04, 0, 0.04, 0.08} {
			c := sil.cx + sx*L
			for y := math.Round(from); y < to; y += 2 {
				eL, ok1 := s.box(c-0.31*F, y-h, c-0.11*F, y+h)
				eR, ok2 := s.box(c+0.11*F, y-h, c+0.31*F, y+h)
				br, ok3 := s.box(c-0.045*F, y-h, c+0.045*F, y+h)
				cL, ok4 := s.box(c-0.31*F, y+0.17*F, c-0.11*F, y+0.27*F)
				cR, ok5 := s.box(c+0.11*F, y+0.17*F, c+0.31*F, y+0.27*F)
				if !(ok1 && ok2 && ok3 && ok4 && ok5) {
					continue
				}
				e := (eL + eR) / 2
				sc := math.Min(br-e, (cL+cR)/2-e) - 0.5*math.Abs(eL-eR)
				if sc > best.score {
					best = eyes{y: y, cx: c, f: F, score: sc}
				}
			}
		}
	}
	best.ok = best.score >= eyeMinScore
	return best
}
