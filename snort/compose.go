package snort

import (
	"image"
	"math"
	"sort"
)

// The sites' headshot, made on the server: a Go port of the /headshots
// tool's look (website/home/_templates/headshots.html).
//
// Since 2026-12-01 the tool's Auto and Batch export are in turn a line-by-line
// JavaScript port of this file and defringe.go (framing, duo sizing, edge
// clean-up, cut torsos, tones), in all four sites' headshots.html: Snort and
// the manual tool must give the same headshot, so change both together. The person goes
// black and white with the house tones, onto the brand's circle, masked by
// the circle's own alpha, free to stick out above a line 20% of the circle's
// height over its centre. Output: 1000x1000 RGBA, what speakers/ holds.
//
// Framing is read from the cut-out's own silhouette (no face model on the
// server): the top of the hair and the neck (the narrowest row under the
// head). The targets were measured the same way on the sites' headshots
// (2026-11-30: 38 solo and 106 duo files): a solo head is 402 px from hair
// top to neck, its top at y 126, centred at x 503; a duo head 0.93 of that,
// tops at y 150, centres at x 342 and 673.

const hsSize = 1000

// Face targets of a solo headshot, measured on the framing that matched the
// sites' headshots (Marek's Seedream sample, 2026-11-30): hairline at y
// faceTopSolo, face width faceWSolo.
const (
	faceTopSolo = 176.0
	faceWSolo   = 294.0
)

// The circle of a brand: its picture (1000x1000, see-through corners) and
// where it sits.
type circle struct {
	img     *fimg
	cx, cy  float64
	r       float64
	cutLine float64 // y above which a person may leave the circle
}

const circleCut = 0.2 // of the circle's height above its centre (the tool's CUT)

func newCircle(img image.Image) *circle {
	f := toF(img)
	if f.W != hsSize || f.H != hsSize {
		f = f.resize(hsSize, hsSize)
	}
	c := &circle{img: f, cx: 499.5, cy: 598.5, r: 370.5}
	if b := f.alphaBox(0.5); !b.Empty() {
		c.cx = float64(b.Min.X+b.Max.X) / 2
		c.r = float64(b.Dx()) / 2
		c.cy = float64(b.Max.Y) - c.r
	}
	c.cutLine = c.cy - circleCut*2*c.r
	return c
}

// slot is where one person's head goes: by the face (X, FaceTop, FaceW)
// or, without a face, by the outline (X, Top, Head).
type slot struct {
	X, Top, Head   float64 // head centre x, hair top y, hair top to neck
	FaceTop, FaceW float64 // hairline y and face width
}

var soloSlot = []slot{{X: 503, Top: 126, Head: 402, FaceTop: faceTopSolo, FaceW: faceWSolo}}

// Duo: first-named speaker on the left (Marek's rule from 2026-11-30); the
// front one is drawn last.
var duoSlots = []slot{{X: 342, Top: 150, Head: 374, FaceTop: faceTopSolo + 24, FaceW: faceWSolo * 0.93}, {X: 673, Top: 150, Head: 374, FaceTop: faceTopSolo + 24, FaceW: faceWSolo * 0.93}}

// Trio (rare, only ever proposed): two at the back, one in front.
var trioSlots = []slot{{X: 270, Top: 170, Head: 300, FaceTop: faceTopSolo + 44, FaceW: faceWSolo * 0.75}, {X: 730, Top: 170, Head: 300, FaceTop: faceTopSolo + 44, FaceW: faceWSolo * 0.75}, {X: 500, Top: 330, Head: 340, FaceTop: faceTopSolo + 204, FaceW: faceWSolo * 0.85}}

func slotsFor(n int) []slot {
	switch n {
	case 1:
		return soloSlot
	case 2:
		return duoSlots
	case 3:
		return trioSlots
	}
	return nil
}

// face is the face found by skin colour in a colour cut-out: its top (the
// hairline), its width and its centre. Long hair hides the neck, so faces
// frame better than the outline; the outline is the fallback (black and
// white photos, unusual light).
type face struct {
	top, width, cx float64
	ok             bool
}

func isSkin(p []float32) bool {
	r, g, b := float64(p[0])*255, float64(p[1])*255, float64(p[2])*255
	cb := 128 - 0.168736*r - 0.331264*g + 0.5*b
	cr := 128 + 0.5*r - 0.418688*g - 0.081312*b
	return cb >= 77 && cb <= 127 && cr >= 133 && cr <= 173
}

// faceLumShare: skin darker than this share of the picture's brighter skin
// is not taken as face (see findFace).
var faceLumShare = 0.40

func findFace(f *fimg) face {
	fc := findFaceFrom(f, 0)
	if !fc.ok {
		return fc
	}
	// The eyes settle where the face is (eyes.go, 2026-12-14). Far under the
	// top that was found, that top is the top of the head: hair the colour
	// of skin, or a bald head. The face's width is then read again around
	// the eyes (hair rows are narrower than the cheeks: the head came out
	// 15% too big). Either way the hairline is set from the eyes, so a
	// fringe, a high forehead and a bald head all get the same eye line.
	ey := findEyesBelow(f, fc.top+0.1*fc.width)
	if !ey.ok {
		return fc
	}
	gap := (ey.y - fc.top) / fc.width
	if gap < eyeGapMin || gap > eyeGapMax {
		return fc // not this face's eyes
	}
	if gap > eyeGapHead {
		if g := findFaceFrom(f, int(ey.y-0.6*fc.width)); g.ok {
			fc.width, fc.cx = g.width, g.cx
		}
	}
	// Hair the colour of skin beside the face (auburn, light brown) is
	// counted into the width and the person comes out small (2026-12-16: a
	// face read 1.5 times too wide). Such hair is much darker than the
	// cheeks: when it adds clearly to the rows at the eyes, it is taken off.
	if share := hairShare(f, ey); share > hairWide {
		fc.width *= hairWide / share // down to what a face without such hair reads as: no jump at the threshold, and not the bare cheeks (that made the person too big)
		if g := findFaceFrom(f, int(ey.y-0.6*fc.width)); g.ok {
			fc.cx = g.cx
		}
	}
	fc.top = ey.y - eyeDrop*fc.width
	return fc
}

// hairWide: rows at the eyes this much wider by all skin than by skin as
// bright as the cheeks have skin-coloured hair counted in. hairLum: skin
// darker than this share of the cheeks is hair.
const (
	hairWide = 1.2
	hairLum  = 0.35
)

// hairShare is how much wider the face is by all skin than by skin at least
// hairLum as bright as the cheeks, on the rows around the eyes (above a
// beard, under a fringe): 1 when no skin-coloured hair lies beside the face.
func hairShare(f *fimg, ey eyes) float64 {
	lum := func(p []float32) float64 { return 255 * float64(0.299*p[0]+0.587*p[1]+0.114*p[2]) }
	var all, bright []int
	var cheeks []float64
	y0, y1 := int(ey.y-0.05*ey.f), int(ey.y+0.3*ey.f)
	if y0 < 0 || y1 >= f.H {
		return 1
	}
	// the cheeks' own brightness: the brighter half of the skin on these rows
	for y := y0; y <= y1; y += 2 {
		for x := 0; x < f.W; x += 2 {
			if p := f.at(x, y); p[3] > 0.9 && isSkin(p) {
				cheeks = append(cheeks, lum(p))
			}
		}
	}
	if len(cheeks) < 50 {
		return 1
	}
	sort.Float64s(cheeks)
	minLum := hairLum * cheeks[len(cheeks)*3/4]
	for y := y0; y <= y1; y++ {
		a, b := 0, 0
		for x := 0; x < f.W; x++ {
			if p := f.at(x, y); p[3] > 0.9 && isSkin(p) {
				a++
				if lum(p) >= minLum {
					b++
				}
			}
		}
		all, bright = append(all, a), append(bright, b)
	}
	sort.Ints(all)
	sort.Ints(bright)
	a, b := all[len(all)*85/100], bright[len(bright)*85/100]
	if b == 0 {
		return 1
	}
	return float64(a) / float64(b)
}

// findFaceFrom is the face by skin colour alone, looked for from row start
// down (0: from the top of the head).
func findFaceFrom(f *fimg, start int) face {
	W, H := f.W, f.H
	sil := readSilhouette(f)
	if !sil.ok {
		return face{}
	}
	if start > sil.top {
		sil.top = min(start, H-1)
	}
	need := int(math.Max(3, float64(W)*0.02))
	// Skin-coloured hair is much darker than the face it frames (dark curls
	// ~55 against a face ~140, 2026-12-01): only skin at least 40% as bright
	// as the picture's brighter skin (90th percentile) counts.
	var lums []float64
	for y := sil.top; y < H; y += 4 {
		for x := 0; x < W; x += 4 {
			if p := f.at(x, y); p[3] > 0.9 && isSkin(p) {
				lums = append(lums, 255*float64(0.299*p[0]+0.587*p[1]+0.114*p[2]))
			}
		}
	}
	minLum := 0.0
	if len(lums) > 50 {
		sort.Float64s(lums)
		minLum = faceLumShare * lums[len(lums)*9/10]
	}
	faceSkin := func(p []float32) bool {
		return p[3] > 0.9 && isSkin(p) && 255*float64(0.299*p[0]+0.587*p[1]+0.114*p[2]) >= minLum
	}
	plainSkin := func(p []float32) bool { return p[3] > 0.9 && isSkin(p) }
	// skinCount: all skin in a row (the calibrated measure of a face's width).
	skinCount := func(y int) int {
		n := 0
		for x := 0; x < W; x++ {
			if plainSkin(f.at(x, y)) {
				n++
			}
		}
		return n
	}
	// longestRun: the longest run of skin in a row (gaps of up to 3 px
	// bridged): a face is one solid band, while dark curly hair with a warm
	// tint passes the skin test only in scattered pixels (2026-12-01).
	longestRun := func(y int, skin func([]float32) bool) int {
		n, run, gap := 0, 0, 0
		for x := 0; x < W; x++ {
			if skin(f.at(x, y)) {
				run += 1 + gap
				gap = 0
				if run > n {
					n = run
				}
			} else if run > 0 && gap < 3 {
				gap++
			} else {
				run, gap = 0, 0
			}
		}
		return n
	}
	// Where the face starts: bright enough skin (the hair can't pass). How
	// wide it is: all skin on those rows (a shadowed cheek still counts).
	counts := make([]int, H)
	top := -1
	for y := sil.top; y < H; y++ {
		if top < 0 {
			if longestRun(y, faceSkin) < need {
				continue
			}
			top = y
		}
		counts[y] = skinCount(y)
		if top >= 0 && y > top+H/4 {
			break
		}
	}
	if top < 0 {
		return face{}
	}
	// A darker forehead under the hairline still belongs to the face: when
	// plain skin starts a little higher (within 0.2 face widths), the face
	// starts there; much higher is skin-coloured hair (curls), not face.
	plainTop, hairAbove := -1, true // hairAbove: the face starts below skin-coloured hair
	for y := sil.top; y < top; y++ {
		if skinCount(y) >= need {
			plainTop = y
			break
		}
	}
	if plainTop >= 0 {
		est := 0
		for y := top; y < H && y <= top+H/8; y++ {
			est = max(est, counts[y])
		}
		if float64(top-plainTop) <= 0.2*float64(est) {
			for y := plainTop; y < top; y++ {
				counts[y] = skinCount(y)
			}
			top = plainTop
			hairAbove = false
		}
	} else {
		hairAbove = false
	}
	// The face band: from the hairline down a quarter of the picture; its
	// width is the 85th percentile of the rows' skin counts (cheeks), and
	// its centre the mean x of its skin.
	band := []int{}
	var sx, n float64
	for y := top; y < H && y <= top+H/4; y++ {
		band = append(band, counts[y])
	}
	sort.Ints(band)
	width := float64(band[len(band)*85/100])
	for y := top; y < H && y <= top+int(width); y++ {
		for x := 0; x < W; x++ {
			if p := f.at(x, y); plainSkin(p) && (!hairAbove || faceSkin(p)) {
				sx += float64(x)
				n++
			}
		}
	}
	if n == 0 || width < float64(W)*0.05 || width > float64(W)*0.7 {
		return face{}
	}
	return face{top: float64(top), width: width, cx: sx / n, ok: true}
}

// silhouette is what framing needs from a cut-out.
type silhouette struct {
	top, neck int     // rows: hair top and neck
	cx        float64 // head centre x
	ok        bool
}

// readSilhouette finds the hair top (the first row with 0.5% of the width
// solid, as the tool does) and the neck: the narrowest solid row between
// 0.55 and 1.6 head widths below the top, where the shoulders have not
// started yet.
func readSilhouette(f *fimg) silhouette {
	W, H := f.W, f.H
	need := int(math.Max(2, float64(W)*0.005))
	widths := make([]int, H)
	lefts := make([]int, H)
	rights := make([]int, H)
	top := -1
	for y := 0; y < H; y++ {
		l, r, n := -1, -1, 0
		for x := 0; x < W; x++ {
			if f.Pix[(y*W+x)*4+3] > 0.5 {
				n++
				if l < 0 {
					l = x
				}
				r = x
			}
		}
		widths[y], lefts[y], rights[y] = n, l, r
		if top < 0 && n >= need {
			top = y
		}
	}
	if top < 0 {
		return silhouette{}
	}
	// Head width: the widest row in the first part of the head.
	headW := 0
	var headCx float64
	for y := top; y < H && y < top+int(0.25*float64(H)); y++ {
		if widths[y] > headW {
			headW = widths[y]
			headCx = float64(lefts[y]+rights[y]) / 2
		}
	}
	if headW == 0 {
		return silhouette{}
	}
	lo := top + int(0.55*float64(headW))
	hi := top + int(1.6*float64(headW))
	if hi >= H {
		hi = H - 1
	}
	neck, best := -1, W+1
	for y := lo; y <= hi; y++ {
		if widths[y] > 0 && widths[y] < best {
			best, neck = widths[y], y
		}
	}
	if neck < 0 || neck <= top {
		return silhouette{}
	}
	// The narrowest row can sit inside a long flat neck: take its middle.
	end := neck
	for end+1 <= hi && widths[end+1] <= best+best/50+1 {
		end++
	}
	neck = (neck + end) / 2
	return silhouette{top: top, neck: neck, cx: headCx, ok: true}
}

// The house look (the tool's AUTO.look): exposure +0.2, shadows +20,
// highlights +5, plus auto levels.
type tones struct{ exp, con, hil, sha, wht, blk float64 }

var houseLook = tones{exp: 0.2, hil: 5, sha: 20}

// toneValue is the tool's toneValue, on 0..255.
func toneValue(v float64, t tones) float64 {
	l := math.Min(1, (v/255)*math.Pow(2, t.exp*0.25))
	l = 0.5 + (l-0.5)*(1+t.con/100*0.6)
	l = math.Max(0, math.Min(1, l))
	sh, hi := t.sha*0.009, t.hil*0.009
	k := l + 0.25
	if sh > 0 {
		k = 1
	}
	l += sh * 0.5 * math.Pow(1-l, 2) * l * 4 * k
	l += hi * 0.5 * math.Pow(l, 2) * (1 - l) * 4
	l += t.wht / 100 * 0.35 * l * l
	l += t.blk / 100 * 0.35 * (1 - l) * (1 - l)
	return math.Max(0, math.Min(1, l)) * 255
}

// autoLevels is the tool's: blacks and whites bring the person's darkest
// and brightest 1% near black and white, only as far as needed.
func autoLevels(grays []float64, t tones) tones {
	if len(grays) < 200 {
		return t
	}
	s := append([]float64(nil), grays...)
	sort.Float64s(s)
	p1, p99 := s[int(0.01*float64(len(s)-1))], s[int(0.99*float64(len(s)-1))]
	const lo, hi = 12.0, 238.0
	best := math.Inf(1)
	out := t
	for blk := -30.0; blk <= 0; blk += 5 {
		for wht := -20.0; wht <= 40; wht += 5 {
			t.blk, t.wht = blk, wht
			a, b := toneValue(p1, t), toneValue(p99, t)
			sq := func(v float64) float64 { return v * v }
			cost := sq(math.Max(0, a-lo)) + sq(math.Max(0, lo-4-a))*0.5 + sq(math.Max(0, hi-b)) + sq(math.Max(0, b-250))*2 + 0.4*(blk*blk+wht*wht)/25
			if cost < best {
				best, out = cost, t
			}
		}
	}
	return out
}

// toneFn is the tone step compose uses (swappable in trials).
var toneFn = grayTone

// grayTone turns a cut-out black and white (Rec.709) with the house look,
// tone proposal E (Marek 2026-12-01): darker skin gets its shadows lifted,
// some more exposure and a little contrast, with deeper blacks, so it keeps
// its contrast; light skin stays at the house look. Guardrails, which only
// pull back: a soft roll-off above 220 first (so white shirts keep their
// folds and faces are untouched), exposure back only past 3% pure white,
// at most 3% pure black. Faces are brought up to faceTarget first (a face
// whose skin colour can't be read is found by the head's outline).
func grayTone(f *fimg) *fimg {
	var person []float64
	for i := 0; i < len(f.Pix); i += 4 * 5 {
		if f.Pix[i+3] >= 0.98 {
			person = append(person, 255*float64(0.2126*f.Pix[i]+0.7152*f.Pix[i+1]+0.0722*f.Pix[i+2]))
		}
	}
	face, skin := faceGreys(f)
	if len(face) == 0 {
		face, skin = headGreys(f), 0
	}
	k := toneE(person, face, skin)
	var lut [256]float32
	for v := 0; v < 256; v++ {
		lut[v] = float32(math.Round(k.value(float64(v))) / 255)
	}
	out := newF(f.W, f.H)
	for i := 0; i < len(f.Pix); i += 4 {
		g := 0.2126*f.Pix[i] + 0.7152*f.Pix[i+1] + 0.0722*f.Pix[i+2]
		v := lut[int(math.Round(float64(clamp01(g))*255))]
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = v, v, v, f.Pix[i+3]
	}
	return out
}

// curve is the tones plus a highlight roll-off: above kneeAt, values are
// compressed by knee (1 = none).
type curve struct {
	t    tones
	knee float64
	mid  float64 // midtone lift: a gamma (1 = none, below 1 brighter); black and white stay
}

const kneeAt = 220.0

func (k curve) value(v float64) float64 {
	o := toneValue(v, k.t)
	if k.mid > 0 && k.mid != 1 {
		o = 255 * math.Pow(o/255, k.mid)
	}
	if o > kneeAt && k.knee < 1 {
		o = kneeAt + (o-kneeAt)*k.knee
	}
	return o
}

// faceGreys: the grey values of the face's skin (cheeks, nose, chin) and
// the median of its brightest channel (how dark the skin is; ~175+ = light).
func faceGreys(f *fimg) ([]float64, float64) {
	fc := findFace(f)
	if !fc.ok {
		return nil, 0
	}
	var grey, bright []float64
	x0, x1 := int(fc.cx-0.3*fc.width), int(fc.cx+0.3*fc.width)
	y0, y1 := int(fc.top+0.35*fc.width), int(fc.top+0.9*fc.width)
	for y := max(0, y0); y < y1 && y < f.H; y += 2 {
		for x := max(0, x0); x < x1 && x < f.W; x += 2 {
			p := f.at(x, y)
			if p[3] > 0.98 && isSkin(p) {
				grey = append(grey, 255*float64(0.2126*p[0]+0.7152*p[1]+0.0722*p[2]))
				bright = append(bright, 255*float64(max(p[0], max(p[1], p[2]))))
			}
		}
	}
	if len(bright) == 0 {
		return nil, 0
	}
	sort.Float64s(bright)
	return grey, bright[len(bright)/2]
}

// headGreys: the face's greys found by the head's outline, for a photo
// whose skin colour can't be read (black and white): the middle of the
// head between the hair top and the neck. No skin tone: it counts as light.
func headGreys(f *fimg) []float64 {
	sl := readSilhouette(f)
	if !sl.ok || sl.neck <= sl.top {
		return nil
	}
	h := float64(sl.neck - sl.top)
	x0, x1 := int(sl.cx-0.22*h), int(sl.cx+0.22*h)
	y0, y1 := sl.top+int(0.4*h), sl.top+int(0.85*h)
	var grey []float64
	for y := max(0, y0); y < y1 && y < f.H; y += 2 {
		for x := max(0, x0); x < x1 && x < f.W; x += 2 {
			if p := f.at(x, y); p[3] > 0.98 {
				grey = append(grey, 255*float64(0.2126*p[0]+0.7152*p[1]+0.0722*p[2]))
			}
		}
	}
	if len(grey) < 200 {
		return nil
	}
	return grey
}

// toneE picks the curve: the house look; for skin darker than 175 (brightest
// channel) shadows +0.6 and exposure +0.006 per level below, contrast +10;
// deeper auto levels; then the face is brought up to faceTarget (Marek
// 2026-12-08: "better a tiny bit too bright than grey and somber"); then
// the guardrails: the highlight roll-off first (white shirts), exposure
// back only when the roll-off can't hold them or the face gets too bright.
func toneE(person, face []float64, skin float64) curve {
	t := houseLook
	lift := 0.0
	if skin > 0 && skin < 175 {
		lift = 175 - skin
	}
	t.exp = math.Min(0.7, 0.3+lift*0.006)
	t.sha = math.Min(60, 20+lift*0.6)
	t.con = 10
	t = levelsE(person, t)
	k := curve{t, 1, 1}
	target := faceTarget(skin)
	for len(face) > 0 && k.mid > minMid && medianOf(face, k) < target {
		k.mid -= 0.02
		k.t.con = t.con + (1-k.mid)*popCon // the lift flattens: contrast back, so it pops
	}
	for i := 0; i < 200; i++ {
		hiClip, loClip, p99 := clips(person, k)
		hot := hiClip > 0.01 || p99 > 246
		faceHot := len(face) > 0 && medianOf(face, k) > target+12
		switch {
		case hot && k.knee > 0.3:
			k.knee -= 0.05
		case faceHot && k.mid < 1:
			k.mid += 0.02
		case (hiClip > 0.03 || faceHot) && k.t.exp > 0:
			k.t.exp -= 0.05
		case loClip > 0.03:
			k.t.blk += 5
		default:
			return k
		}
	}
	return k
}

// minMid: the most midtone lift the face target may use; popCon: contrast
// added per unit of lift.
const (
	minMid = 0.6
	popCon = 40.0
)

// faceTarget: the face's median grey after the tone. Light skin (or none
// read) 188; darker skin a little lower so it stays itself, never under 140.
func faceTarget(skin float64) float64 {
	if skin <= 0 || skin >= 175 {
		return 188
	}
	return math.Max(140, 188-(175-skin)*0.6)
}

// levelsE: auto levels with a deeper black target (near-black at 4, blacks
// down to -50), only as far as needed.
func levelsE(person []float64, t tones) tones {
	if len(person) < 200 {
		return t
	}
	s := append([]float64(nil), person...)
	sort.Float64s(s)
	p1, p99 := s[int(0.01*float64(len(s)-1))], s[int(0.99*float64(len(s)-1))]
	const lo, hi = 4.0, 238.0
	best, out := math.Inf(1), t
	sq := func(v float64) float64 { return v * v }
	for blk := -50.0; blk <= 0; blk += 5 {
		for wht := -20.0; wht <= 40; wht += 5 {
			t.blk, t.wht = blk, wht
			a, b := toneValue(p1, t), toneValue(p99, t)
			c := sq(math.Max(0, a-lo)) + sq(math.Max(0, lo-3-a))*0.5 + sq(math.Max(0, hi-b)) + sq(math.Max(0, b-250))*2 + 0.25*(blk*blk+wht*wht)/25
			if c < best {
				best, out = c, t
			}
		}
	}
	return out
}

// clips: share of the person at pure white (>= 252) and pure black (<= 3),
// and its 99th percentile, after the curve.
func clips(person []float64, k curve) (hi, lo, p99 float64) {
	if len(person) == 0 {
		return
	}
	var nh, nl int
	o := make([]float64, len(person))
	for i, v := range person {
		o[i] = k.value(v)
		if o[i] >= 252 {
			nh++
		}
		if o[i] <= 3 {
			nl++
		}
	}
	sort.Float64s(o)
	n := float64(len(o))
	return float64(nh) / n, float64(nl) / n, o[int(0.99*(n-1))]
}

func medianOf(v []float64, k curve) float64 {
	o := make([]float64, len(v))
	for i, x := range v {
		o[i] = k.value(x)
	}
	sort.Float64s(o)
	return o[len(o)/2]
}

// composeHeadshot puts one or more cut-outs (in name order) on the circle.
// It returns false when a silhouette can't be read.
func composeHeadshot(c *circle, people []*fimg) (*image.NRGBA, bool) {
	return composeOn(c, people, slotsFor(len(people)), len(people) == 1)
}

// composeOn is composeHeadshot on the given slots; fit runs fitHair (solos).
func composeOn(c *circle, people []*fimg, slots []slot, fit bool) (*image.NRGBA, bool) {
	if slots == nil || len(slots) != len(people) {
		return nil, false
	}
	P := newF(hsSize, hsSize) // all people, placed
	// Draw order: back first. Duo: the right one is drawn first, the
	// first-named (left) in front, as in the tool's naming (front = first name).
	order := make([]int, len(people))
	for i := range order {
		order[i] = len(people) - 1 - i
	}
	if len(people) == 3 {
		order = []int{0, 1, 2} // the front-centre one last
	}
	// Duo: the one behind is never bigger than the one in front (Marek
	// 2026-12-01: "slightly too small still works in the perspective, too
	// big is super uncanny"). See duoPlacement.
	var duo [2]placement
	duoOK := false
	if len(people) == 2 {
		duo, duoOK = duoPlacement(people[0], people[1], slots)
	}
	// Where each person goes, worked out before anything is drawn.
	pl := make([]placement, len(people))
	for i, cut := range people {
		sil := readSilhouette(cut)
		if !sil.ok {
			return nil, false
		}
		s := slots[i]
		k := s.Head / float64(sil.neck-sil.top)
		dx := s.X - sil.cx*k
		dy := s.Top - float64(sil.top)*k
		if fc := findFace(cut); fc.ok {
			k = s.FaceW / fc.width
			dx = s.X - fc.cx*k
			dy = s.FaceTop - fc.top*k
		} else if ey := findEyes(cut); ey.ok {
			// No face by colour (a black and white picture): the outline
			// sizes the head, the eyes hang it on the same eye line. Tall
			// hair makes the outline's head long and the face small, so
			// the width across the ears may make the person bigger.
			if w := earSpan(cut, ey.y, float64(sil.neck-sil.top)); w > 0 {
				k = math.Min(math.Max(k, s.FaceW*earShare/w), k*earGrowMax)
				dx = s.X - sil.cx*k
			}
			dy = s.FaceTop + eyeDrop*s.FaceW - ey.y*k
		}
		if duoOK {
			k, dx, dy = duo[i].k, duo[i].dx, duo[i].dy
		}
		pl[i] = placement{k, dx, dy}
		if fit { // duos keep their measured layout (heads sit near the circle's edges)
			pl[i] = fitHair(cut, c, pl[i])
		}
	}
	// A duo: the one behind stays at most backShare of the one in front,
	// also after the fit made the front one smaller.
	if duoOK && pl[1].k > duo[1].k*pl[0].k/duo[0].k {
		pl[1] = scaleAround(people[1], pl[1], duo[1].k*pl[0].k/duo[0].k/pl[1].k)
	}
	var layers []layer
	for _, i := range order {
		cut := people[i]
		k, dx, dy := pl[i].k, pl[i].dx, pl[i].dy
		w, h := int(math.Round(float64(cut.W)*k)), int(math.Round(float64(cut.H)*k))
		if w < 1 || h < 1 {
			return nil, false
		}
		placed := toneFn(cut).resize(w, h)
		// The AI often cuts the torso at the image's bottom edge; placed
		// smaller than the card, that edge would end above the circle's
		// bottom and leave a strip of circle under the person. Continue the
		// bottom row straight down to the card's edge.
		// Only a few pixels: a longer stretch shows as streaks, and that
		// headshot needs a redo instead (Marek 2026-12-01), see torsoShort.
		if gap := hsSize - (int(math.Round(dy)) + h); gap > 0 && float64(int(math.Round(dy))+h) >= c.cy+c.r-maxStretch {
			placed = extendBottom(placed, gap)
		}
		over(P, placed, int(math.Round(dx)), int(math.Round(dy)))
		layers = append(layers, layer{placed, int(math.Round(dx)), int(math.Round(dy))})
	}
	lastShort = torsoShort(P, c) || edgeShows(layers, c, true)
	lastLayers = layers
	// Mask the people: the circle's alpha, plus everything above the cut line.
	out := newF(hsSize, hsSize)
	for y := 0; y < hsSize; y++ {
		for x := 0; x < hsSize; x++ {
			i := (y*hsSize + x) * 4
			ca := c.img.Pix[i+3]
			m := ca
			if float64(y) < c.cutLine {
				m = 1
			}
			pa := P.Pix[i+3] * m
			// The circle fills only what the people leave uncovered: inside the
			// circle (ca = 1) a soft edge sits on the full circle, so there is
			// no see-through line around a person (Marek 2026-12-01, the
			// "poor photoshop" rim); on the circle's own anti-aliased rim the
			// colour comes from the people only, so no orange line either.
			cb := ca - pa
			if cb < 0 {
				cb = 0
			}
			oa := pa + cb
			if oa <= 0 {
				continue
			}
			for ch := 0; ch < 3; ch++ {
				out.Pix[i+ch] = (P.Pix[i+ch]*pa + c.img.Pix[i+ch]*cb) / oa
			}
			out.Pix[i+3] = oa
		}
	}
	return out.toNRGBA(), true
}

// extendBottom adds n rows under f that repeat its last row, when the person
// reaches the bottom edge (a cut torso); otherwise f is returned as it is.
func extendBottom(f *fimg, n int) *fimg {
	last := f.H - 1
	solid := 0
	for x := 0; x < f.W; x++ {
		if f.at(x, last)[3] > 0.5 {
			solid++
		}
	}
	if solid < f.W/10 {
		return f
	}
	g := newF(f.W, f.H+n)
	copy(g.Pix, f.Pix)
	row := f.Pix[last*f.W*4 : (last+1)*f.W*4]
	for y := f.H; y < f.H+n; y++ {
		copy(g.Pix[y*f.W*4:(y+1)*f.W*4], row)
	}
	return g
}

// earWidth is the head's width ear to ear: the solid run through the face
// centre, measured from the hairline down to 0.6 face widths and taken at
// its narrowest (temples/cheeks, below the hair, above the jaw-neck flare).
// Unlike the skin width it does not shrink behind sunglasses or a beard.
func earWidth(f *fimg, fc face) float64 {
	if !fc.ok {
		return 0
	}
	cx := int(fc.cx)
	best := 0.0
	for y := int(fc.top + 0.35*fc.width); y <= int(fc.top+0.75*fc.width) && y < f.H; y++ {
		if cx < 0 || cx >= f.W || f.at(cx, y)[3] < 0.5 {
			continue
		}
		l, r := cx, cx
		for l > 0 && f.at(l-1, y)[3] >= 0.5 {
			l--
		}
		for r < f.W-1 && f.at(r+1, y)[3] >= 0.5 {
			r++
		}
		w := float64(r - l + 1)
		if best == 0 || w < best {
			best = w
		}
	}
	return best
}

// earShare: the head's outline at the eyes, ear to ear, against the face
// width found by colour: 1.04-1.05 on short-haired colour cut-outs
// (2026-12-14, 37 measured). Longer hair makes it wider, so it only ever
// makes a person bigger than the outline did, at most by earGrowMax.
const (
	earShare   = 1.045
	earGrowMax = 1.2
)

// earSpan is the outline's width around the eye row (the median row from
// just above the eyes to the nose), L being the head's length. 0: none.
func earSpan(f *fimg, eyeY, L float64) float64 {
	var ws []float64
	for y := max(0, int(eyeY-0.02*L)); y <= int(eyeY+0.12*L) && y < f.H; y++ {
		l, r := -1, -1
		for x := 0; x < f.W; x++ {
			if f.Pix[(y*f.W+x)*4+3] > 0.5 {
				if l < 0 {
					l = x
				}
				r = x
			}
		}
		if l >= 0 {
			ws = append(ws, float64(r-l+1))
		}
	}
	if len(ws) == 0 {
		return 0
	}
	sort.Float64s(ws)
	return ws[len(ws)/2]
}

// placement is one person's scale and offset on the card.
type placement struct{ k, dx, dy float64 }

// backShare is how big the person behind is at most, against the one in
// front, in face width and in face length alike.
const backShare = 0.88

// shapeSlack: how much two faces' length-to-width may differ before the
// length is taken as misread and only the width sizes the duo.
const shapeSlack = 0.1

// faceSize is a face's width (ear to ear) and length (hairline to neck) in
// the cut-out's pixels.
func faceSize(f *fimg) (face, float64, float64, bool) {
	fc := findFace(f)
	sil := readSilhouette(f)
	if !fc.ok || !sil.ok {
		return fc, 0, 0, false
	}
	w := earWidth(f, fc)
	if w <= 0 {
		w = fc.width
	}
	l := float64(sil.neck) - fc.top
	if l < 0.8*w || l > 2*w { // a collar or hair fooled the neck
		l = 1.3 * w
	}
	return fc, w, l, true
}

// duoPlacement places a duo: people[0] (first-named, left) in front at the
// slot's face width; people[1] behind, scaled so neither its face width nor
// its face length passes backShare of the front one's, with the eye lines
// level (eyes about 45% down the face), so the smaller head sits lower.
func duoPlacement(front, back *fimg, slots []slot) ([2]placement, bool) {
	var out [2]placement
	ff, fw, fl, ok1 := faceSize(front)
	bf, bw, bl, ok2 := faceSize(back)
	if !ok1 || !ok2 {
		return out, false
	}
	kf := slots[0].FaceW / fw
	out[0] = placement{k: kf, dx: slots[0].X - ff.cx*kf, dy: slots[0].FaceTop - ff.top*kf}
	FW, FL := fw*kf, fl*kf
	kb := backShare * FW / bw
	// Face length counts too, unless one of the two was misread: a
	// hairline found at the top of the hair makes a face look far longer
	// than wide (Marek 2026-12-11: the back one came out at 78%, "way too
	// small"). Faces differ less than shapeSlack in length to width.
	if math.Abs(fl/fw-bl/bw) <= shapeSlack {
		kb = math.Min(kb, backShare*FL/bl)
	}
	eye := slots[0].FaceTop + 0.45*FL
	out[1] = placement{k: kb, dx: slots[1].X - bf.cx*kb, dy: eye - 0.45*bl*kb - bf.top*kb}
	return out, true
}

// maxStretch is how far (px on the card) a cut torso may be continued down
// unseen; beyond it the stretched rows show as streaks.
const maxStretch = 12

// lastShort tells whether the last composeHeadshot left the circle showing
// under the person (read right after the call; composing is not concurrent
// per talk, and a wrong read only costs a retry).
var lastShort bool

// torsoShort: the circle shows under the person, at the bottom of the
// circle around its centre, where a headshot's torso always is. Such a
// headshot needs a redo (Marek 2026-12-01).
func torsoShort(P *fimg, c *circle) bool {
	bottom := int(c.cy + c.r)
	miss, all := 0, 0
	for y := bottom - 30; y <= bottom-4; y++ {
		if y < 0 || y >= P.H {
			continue
		}
		for x := int(c.cx - 0.35*c.r); x <= int(c.cx+0.35*c.r); x++ {
			all++
			if P.at(x, y)[3] < 0.5 {
				miss++
			}
		}
	}
	return all > 0 && miss*50 > all // over 2% of the strip
}

// --- Big hair (2026-12-01, curly hair test) ---------------------------------

// hairFitMin is how far fitHair may shrink a person; hairSlack how many px
// of stray hair may cross the circle's edge.
const (
	hairFitMin = 0.7
	hairSlack  = 8.0
	hairBand   = 0.45 // in circle radii under the cut line, where hair would be chopped
)

// fitHair: hair wider than the circle would be chopped straight along the
// line above which a head may leave the circle. Everything above the chin
// must fit inside the circle below that line (a few px of stray hair
// aside); if not, the person is made smaller around the eyes until it fits,
// at most to hairFitMin; the eyes stay on the eye line. Hair that fits is
// left as it is.
func fitHair(cut *fimg, c *circle, p placement) placement {
	fc := findFace(cut)
	sil := readSilhouette(cut)
	if !sil.ok {
		return p
	}
	chin := cut.H - 1
	if fc.ok {
		chin = min(cut.H-1, int(fc.top+1.3*fc.width))
	} else {
		chin = min(cut.H-1, sil.neck)
	}
	// each row's solid extent, once
	type span struct{ l, r int }
	rows := make([]span, chin+1)
	for y := 0; y <= chin; y++ {
		l, r := -1, -1
		for x := 0; x < cut.W; x++ {
			if cut.Pix[(y*cut.W+x)*4+3] > 0.5 {
				if l < 0 {
					l = x
				}
				r = x
			}
		}
		rows[y] = span{l, r}
	}
	over := func(q placement) bool {
		for y := 0; y <= chin; y++ {
			sp := rows[y]
			if sp.l < 0 {
				continue
			}
			cy := q.dy + float64(y)*q.k
			if cy < c.cutLine || cy > c.cutLine+hairBand*c.r {
				continue // the chop shows just under the line; shoulders sit lower
			}
			half := math.Sqrt(math.Max(0, c.r*c.r-(cy-c.cy)*(cy-c.cy)))
			if q.dx+float64(sp.l)*q.k < c.cx-half-hairSlack || q.dx+float64(sp.r)*q.k > c.cx+half+hairSlack {
				return true
			}
		}
		return false
	}
	if !over(p) {
		return p
	}
	// Smaller around the eyes until it fits: the eyes stay on the sites' eye
	// line (Marek 2026-12-01: moving the person down broke it).
	best := p
	for f := 0.99; f >= hairFitMin-1e-9; f -= 0.01 {
		best = scaleAround(cut, p, f)
		if !over(best) {
			return best
		}
	}
	return best
}

// scaleAround makes a placed person f times the size, keeping the eyes
// (or, without a face, the head centre) where they are on the card.
func scaleAround(cut *fimg, p placement, f float64) placement {
	ax, ay := float64(cut.W)/2, float64(cut.H)*0.3
	if fc := findFace(cut); fc.ok {
		ax, ay = fc.cx, fc.top+eyeDrop*fc.width
	} else if ey := findEyes(cut); ey.ok {
		ax, ay = ey.cx, ey.y
	}
	cx, cy := p.dx+ax*p.k, p.dy+ay*p.k
	k := p.k * f
	return placement{k: k, dx: cx - ax*k, dy: cy - ay*k}
}

// --- Cut edges (Marek 2026-12-11: the duo's front suit ended in a straight
// line well above the circle's bottom, the back one's jacket and the circle
// showing under it: "breaking the cohesion entirely") -----------------------

// layer is one placed person, in draw order.
type layer struct {
	f    *fimg
	x, y int
}

// lastLayers are the last composeHeadshot's placed people (read right
// after the call, like lastShort).
var lastLayers []layer

// edgeSlack is how many px of a cut-out's own border may show on the card
// (stray anti-aliasing); a real cut torso, shoulder or arm is hundreds.
const edgeSlack = 40

// edgeIn: how far inside a cut-out's border the check looks.
const edgeIn = 2

// edgeShows: a person's cut-out border (where the AI picture or the original
// photo ended: a torso cut flat, a shoulder or an arm cut straight) shows
// on the card: solid on the border, inside what the card shows (the circle,
// or anything above its cut line), and not covered by a person in front.
// torsoShort only looks at all people together around the circle's bottom
// centre, so in a duo the one behind hid the front one's cut torso.
func edgeShows(layers []layer, c *circle, sides bool) bool {
	n := 0
	look := func(li, px, py int) {
		L := layers[li]
		if L.f.at(px, py)[3] < 0.5 {
			return
		}
		X, Y := L.x+px, L.y+py
		if X < 0 || Y < 0 || X >= hsSize || Y >= hsSize {
			return
		}
		if float64(Y) >= c.cutLine && c.img.Pix[(Y*hsSize+X)*4+3] < 0.5 {
			return
		}
		for _, q := range layers[li+1:] {
			qx, qy := X-q.x, Y-q.y
			if qx >= 0 && qy >= 0 && qx < q.f.W && qy < q.f.H && q.f.at(qx, qy)[3] >= 0.5 {
				return
			}
		}
		n++
	}
	// edgeIn px inside the border: a scaled picture's outer row is half
	// see-through (the /headshots page draws small working copies).
	e := edgeIn
	for li, L := range layers {
		for px := e; px < L.f.W-e; px++ {
			look(li, px, e)
			look(li, px, L.f.H-1-e)
		}
		for py := e + 1; py < L.f.H-1-e && sides; py++ {
			look(li, e, py)
			look(li, L.f.W-1-e, py)
		}
	}
	return n > edgeSlack
}

// duoFrontFits: a creation for the first-named person of a duo also works
// at the duo's front size and place (smaller than a solo, lower on the
// card), with its torso reaching the circle's edge. A chest-up picture can
// pass as a solo and still end above the circle in the duo.
func duoFrontFits(c *circle, cut *fimg) bool {
	// Placed exactly as in a duo (duoPlacement), with itself as the partner;
	// only the front one's bottom edge counts (its right side is behind the
	// real partner).
	_, ok := composeHeadshot(c, []*fimg{cut, cut})
	return ok && len(lastLayers) == 2 && !edgeShows(lastLayers[1:], c, false)
}
