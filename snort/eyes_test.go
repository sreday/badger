package snort

import (
	"math"
	"testing"
)

// drawnFace is a drawn cut-out (no real photo: this repo is public): a
// skin-coloured head 400 wide on a dark torso, two dark eyes at row eyeY,
// and hair from the top of the head down to row hairTo. hairSkin paints the
// hair light brown, a colour the skin test takes for skin.
func drawnFace(eyeY, hairTo int, hairSkin bool) *fimg {
	const W, H = 1000, 1400
	f := newF(W, H)
	set := func(x, y int, r, g, b float32) {
		p := f.at(x, y)
		p[0], p[1], p[2], p[3] = r/255, g/255, b/255, 1
	}
	for y := 100; y < H; y++ {
		half := 0
		if y < 780 { // the head: an oval 400 wide
			half = int(200 * math.Sqrt(1-math.Pow(float64(y-440)/340, 2)))
		}
		if y >= 700 && half < 110 {
			half = 110 // neck
		}
		if y >= 900 {
			half = 480 // shoulders
		}
		for x := W/2 - half; x < W/2+half; x++ {
			switch {
			case y >= 900:
				set(x, y, 20, 20, 24)
			case y < hairTo && hairSkin:
				set(x, y, 110, 75, 50)
			case y < hairTo:
				set(x, y, 25, 22, 20)
			default:
				set(x, y, 215, 170, 140)
			}
		}
	}
	for _, cx := range []int{W/2 - 84, W/2 + 84} { // the eyes
		for y := eyeY - 12; y <= eyeY+12; y++ {
			for x := cx - 36; x <= cx+36; x++ {
				set(x, y, 40, 30, 28)
			}
		}
	}
	return f
}

func TestEyesFound(t *testing.T) {
	for _, hairSkin := range []bool{false, true} {
		ey := findEyes(drawnFace(460, 330, hairSkin))
		if !ey.ok || math.Abs(ey.y-460) > 6 || math.Abs(ey.cx-500) > 45 {
			t.Fatalf("hair as skin %v: eyes %+v, want row 460 at x 500", hairSkin, ey)
		}
	}
	if ey := findEyes(testPerson(600, 900)); ey.ok {
		t.Fatalf("eyes found on a person without any: %+v", ey)
	}
}

// The headshot of 2026-12-14 that started this: light brown hair read as
// face put the hairline at the top of the head, so the head came out too
// big with its eyes 120 px under the eye line. Dark hair, hair the colour
// of skin and a fringe down to the brows must all give the same card.
func TestSoloHangsByTheEyes(t *testing.T) {
	c := testCircle(sreCol)
	line := soloSlot[0].FaceTop + eyeDrop*soloSlot[0].FaceW
	var ks []float64
	for _, v := range []struct {
		name     string
		hairTo   int
		hairSkin bool
	}{{"dark hair", 330, false}, {"hair the colour of skin", 330, true}, {"a fringe to the brows", 400, false}} {
		cut := drawnFace(460, v.hairTo, v.hairSkin)
		if _, ok := composeHeadshot(c, []*fimg{cut}); !ok {
			t.Fatalf("%s: no headshot", v.name)
		}
		L := lastLayers[0]
		k := float64(L.f.W) / float64(cut.W)
		if y := float64(L.y) + 460*k; math.Abs(y-line) > 8 {
			t.Errorf("%s: eyes at y %.0f on the card, want the eye line %.0f", v.name, y, line)
		}
		ks = append(ks, k)
	}
	for _, k := range ks[1:] {
		if math.Abs(k/ks[0]-1) > 0.04 {
			t.Errorf("the same head came out at different sizes: %v", ks)
		}
	}
}

// A black and white picture is sized by the head's outline: taller hair
// must not make the face smaller (2026-12-14: a quiff cost 13%).
func TestTallHairKeepsTheFaceSize(t *testing.T) {
	c := testCircle(sreCol)
	grey := func(quiff int) *fimg {
		f := drawnFace(460, 330, false)
		for y := 100 - quiff; y < 100; y++ {
			for x := f.W/2 - 150; x < f.W/2+150; x++ {
				p := f.at(x, y)
				p[0], p[1], p[2], p[3] = 0.1, 0.1, 0.1, 1
			}
		}
		for i := 0; i < len(f.Pix); i += 4 {
			g := 0.299*f.Pix[i] + 0.587*f.Pix[i+1] + 0.114*f.Pix[i+2]
			f.Pix[i], f.Pix[i+1], f.Pix[i+2] = g, g, g
		}
		return f
	}
	var ks []float64
	for _, quiff := range []int{0, 60} {
		cut := grey(quiff)
		if findFace(cut).ok {
			t.Fatal("a grey picture has no face by colour")
		}
		if _, ok := composeHeadshot(c, []*fimg{cut}); !ok {
			t.Fatalf("quiff %d: no headshot", quiff)
		}
		ks = append(ks, float64(lastLayers[0].f.W)/float64(cut.W))
	}
	if math.Abs(ks[1]/ks[0]-1) > 0.04 {
		t.Errorf("the quiff changed the face's size: %v", ks)
	}
	if want := faceWSolo * earShare / 400; math.Abs(ks[0]/want-1) > 0.04 {
		t.Errorf("the face came out at %.3f, want %.3f (ear to ear)", ks[0], want)
	}
}
