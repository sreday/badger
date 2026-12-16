package snort

import (
	"image"
	"image/color"
	"math"
	"testing"
)

// Invented pictures only: a flat brand circle and a grey "person" (an oval
// head on a neck and shoulders), as a cut-out with see-through background.

func testCircle(col color.NRGBA) *circle {
	img := image.NewNRGBA(image.Rect(0, 0, hsSize, hsSize))
	for y := 0; y < hsSize; y++ {
		for x := 0; x < hsSize; x++ {
			dx, dy := float64(x)+0.5-499.5, float64(y)+0.5-598.5
			if d := math.Hypot(dx, dy); d <= 370.5 {
				img.SetNRGBA(x, y, col)
			}
		}
	}
	return newCircle(img)
}

var (
	sreCol  = color.NRGBA{140, 47, 69, 255}
	platCol = color.NRGBA{232, 144, 47, 255}
	llmCol  = color.NRGBA{212, 220, 176, 255}
)

// testPerson draws a cut-out of w x h: head, neck, shoulders, in a skin and
// shirt colour.
func testPerson(w, h int) *fimg {
	f := newF(w, h)
	hcx, hcy, hrx, hry := float64(w)/2, float64(h)*0.28, float64(w)*0.16, float64(h)*0.17
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			p := f.at(x, y)
			head := math.Pow((fx-hcx)/hrx, 2)+math.Pow((fy-hcy)/hry, 2) <= 1
			neck := math.Abs(fx-hcx) < float64(w)*0.07 && fy > hcy && fy < float64(h)*0.55
			body := fy >= float64(h)*0.55 && math.Abs(fx-hcx) < float64(w)*0.42-(float64(h)*0.62-fy)*0.4
			switch {
			case head || neck:
				p[0], p[1], p[2], p[3] = 0.85, 0.66, 0.55, 1
			case body:
				p[0], p[1], p[2], p[3] = 0.15, 0.18, 0.25, 1
			}
		}
	}
	return f
}

func TestComposeSolo(t *testing.T) {
	c := testCircle(sreCol)
	out, ok := composeHeadshot(c, []*fimg{testPerson(800, 1000)})
	if !ok {
		t.Fatal("the silhouette was not read")
	}
	if out.Bounds().Dx() != hsSize || out.Bounds().Dy() != hsSize {
		t.Fatalf("size %v", out.Bounds())
	}
	if !seeThroughCorners(out) {
		t.Error("corners must stay see-through")
	}
	if got := circleBrand(out); got != "sreday" {
		t.Errorf("circleBrand = %q, want sreday", got)
	}
	// The person is grey; framed by the face (the test person has no hair,
	// so the face top is the head top): near y 176.
	f := toF(out)
	sil := readSilhouette(f)
	if !sil.ok || sil.top < 165 || sil.top > 190 {
		t.Errorf("head top at %d, want about 176", sil.top)
	}
	p := f.at(503, 250)
	if math.Abs(float64(p[0]-p[1])) > 0.01 || math.Abs(float64(p[1]-p[2])) > 0.01 {
		t.Errorf("the face should be grey, got %v", p)
	}
}

func TestComposeDuoOrder(t *testing.T) {
	c := testCircle(platCol)
	a := testPerson(800, 1000)
	b := testPerson(700, 1000)
	out, ok := composeHeadshot(c, []*fimg{a, b})
	if !ok {
		t.Fatal("duo not composed")
	}
	if got := circleBrand(out); got != "platformday" {
		t.Errorf("circleBrand = %q", got)
	}
	f := toF(out)
	// Both heads: grey pixels around x 342 and x 673 at head height.
	for _, x := range []int{342, 673} {
		p := f.at(x, 260)
		if p[3] < 0.99 || math.Abs(float64(p[0]-p[2])) > 0.01 {
			t.Errorf("no grey head at x %d: %v", x, p)
		}
	}
}

func TestDefringeBrightRing(t *testing.T) {
	f := testPerson(400, 500)
	// Paint a 2 px white rim on the outside of the person.
	orig := newF(f.W, f.H)
	copy(orig.Pix, f.Pix)
	for y := 2; y < f.H-2; y++ {
		for x := 2; x < f.W-2; x++ {
			if orig.at(x, y)[3] > 0 {
				continue
			}
			near := false
			for dy := -2; dy <= 2 && !near; dy++ {
				for dx := -2; dx <= 2; dx++ {
					if orig.at(x+dx, y+dy)[3] >= 1 {
						near = true
						break
					}
				}
			}
			if near {
				p := f.at(x, y)
				p[0], p[1], p[2], p[3] = 1, 1, 1, 0.7
			}
		}
	}
	if n := defringe(f); n == 0 {
		t.Fatal("nothing changed")
	}
	// No edge pixel may stay much brighter than the skin or shirt it borders.
	for y := 0; y < f.H; y++ {
		for x := 0; x < f.W; x++ {
			p := f.at(x, y)
			if p[3] > 0.05 && lum(p) > 0.9 {
				t.Fatalf("bright pixel left at %d,%d: %v", x, y, p)
			}
		}
	}
	// A thin strand (1 px, half see-through, far from the body) survives.
	g := testPerson(400, 500)
	for y := 10; y < 60; y++ {
		p := g.at(200, y)
		p[0], p[1], p[2], p[3] = 0.2, 0.15, 0.1, 0.5
	}
	defringe(g)
	if g.at(200, 30)[3] < 0.45 {
		t.Error("a thin hair strand lost its alpha")
	}
}

func TestRecolour(t *testing.T) {
	sre, plat := testCircle(sreCol), testCircle(platCol)
	src, ok := composeHeadshot(sre, []*fimg{testPerson(800, 1000)})
	if !ok {
		t.Fatal("compose")
	}
	out := recolour(src, sre, plat)
	if got := circleBrand(out); got != "platformday" {
		t.Errorf("circleBrand after recolour = %q, want platformday", got)
	}
	// The person stays as it was.
	a, b := toF(src).at(503, 250), toF(out).at(503, 250)
	for c := 0; c < 4; c++ {
		if math.Abs(float64(a[c]-b[c])) > 0.02 {
			t.Fatalf("the face changed: %v -> %v", a, b)
		}
	}
	// And onto LLMday's pale circle too.
	if got := circleBrand(recolour(src, sre, testCircle(llmCol))); got != "llmday" {
		t.Errorf("circleBrand to llmday = %q", got)
	}
}

// In a duo the one behind is never bigger than the one in front, whatever
// the two cut-outs' sizes: neither in face width nor in face length.
func TestDuoBackNeverBigger(t *testing.T) {
	front, back := testPerson(800, 1000), testPerson(500, 1100) // a long, narrow face behind
	pl, ok := duoPlacement(front, back, duoSlots)
	if !ok {
		t.Fatal("no faces")
	}
	_, fw, fl, _ := faceSize(front)
	_, bw, bl, _ := faceSize(back)
	if bw*pl[1].k > backShare*fw*pl[0].k+0.5 || bl*pl[1].k > backShare*fl*pl[0].k+0.5 {
		t.Errorf("back face %.0fx%.0f vs front %.0fx%.0f", bw*pl[1].k, bl*pl[1].k, fw*pl[0].k, fl*pl[0].k)
	}
}

// A torso that ends well above the circle's bottom is flagged for a redo
// (not stretched); one cut just a few pixels short is continued unseen.
func TestTorsoShort(t *testing.T) {
	c := testCircle(sreCol)
	full := testPerson(800, 1000)
	if _, ok := composeHeadshot(c, []*fimg{full}); !ok || lastShort {
		t.Fatalf("a full torso was flagged short (ok %v)", ok)
	}
	// Cut the person off at 70% of the height: the torso ends mid-card.
	cut := newF(800, 700)
	copy(cut.Pix, full.Pix[:800*700*4])
	if _, ok := composeHeadshot(c, []*fimg{cut}); !ok || !lastShort {
		t.Errorf("a short torso was not flagged (ok %v)", ok)
	}
}

// Inside the circle a person's soft edge sits on the full circle: no
// see-through line around the person.
func TestNoSeeThroughRim(t *testing.T) {
	c := testCircle(sreCol)
	p := testPerson(800, 1000)
	for i := 3; i < len(p.Pix); i += 4 { // soften the whole outline a little
		if p.Pix[i] > 0 && p.Pix[i] < 1 {
			p.Pix[i] = 0.5
		}
	}
	defringe(p)
	out, ok := composeHeadshot(c, []*fimg{p})
	if !ok {
		t.Fatal("not composed")
	}
	f := toF(out)
	for y := 380; y < 900; y++ {
		for x := 200; x < 800; x++ {
			dx, dy := float64(x)+0.5-499.5, float64(y)+0.5-598.5
			if dx*dx+dy*dy < 360*360 && f.at(x, y)[3] < 0.999 {
				t.Fatalf("see-through pixel inside the circle at %d,%d: alpha %.3f", x, y, f.at(x, y)[3])
			}
		}
	}
}

// Hair the colour of skin beside the face (auburn, light brown) is not
// face: the width is the bright skin's, and a face without such hair keeps
// the width it had.
func TestSkinColouredHairIsNotFace(t *testing.T) {
	plain := testPerson(800, 1000)
	eyesOn := func(f *fimg) {
		for _, dx := range []int{-55, 55} { // two dark eyes, so the face is hung by them
			for y := 255; y < 275; y++ {
				for x := 400 + dx - 28; x < 400+dx+28; x++ {
					p := f.at(x, y)
					p[0], p[1], p[2] = 0.2, 0.12, 0.1
				}
			}
		}
	}
	eyesOn(plain)
	want := findFace(plain)
	if !want.ok {
		t.Fatal("no face on the plain person")
	}
	hairy := testPerson(800, 1000)
	eyesOn(hairy)
	for y := 150; y < 600; y++ { // long dark auburn hair down both sides of the head
		for x := 190; x < 610; x++ {
			if p := hairy.at(x, y); p[3] == 0 || x < 272 || x >= 528 {
				p[0], p[1], p[2], p[3] = 0.30, 0.17, 0.12, 1
			}
		}
	}
	if !isSkin(hairy.at(200, 300)) {
		t.Fatal("the test hair must pass the skin test")
	}
	got := findFace(hairy)
	// Down to what a face without such hair reads as (hairWide of the bare
	// cheeks at most), never smaller than the face itself.
	if !got.ok || got.width < 0.95*want.width || got.width > (hairWide+0.05)*want.width {
		t.Fatalf("face width with skin-coloured hair %.0f, without %.0f", got.width, want.width)
	}
	if raw := findFaceFrom(hairy, 0); raw.width < 1.3*want.width {
		t.Fatalf("the test does not show the fault: all-skin width %.0f against %.0f", raw.width, want.width)
	}
}
