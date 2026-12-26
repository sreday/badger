package snort

import (
	"errors"
	"image"
	"math"
	"path/filepath"
)

// Conf42's headshot: 500x400, black and white, on the event's sky, tight
// from the top of the hair to just under the chin. The numbers are the Auto
// of conf42.com/headshots (conf42/src, _templates/headshots.html): change
// both together.

const (
	w42, h42  = 500, 400
	top42     = 0.033 // the room above the hair, of the height
	chin42    = 0.930 // where the chin sits
	x42       = 0.501
	eyeShare  = 0.46 // hair top to eyes, of hair top to chin (150 published headshots)
	neckShare = 0.90 // hair top to chin, of hair top to neck
)

var look42 = tones{exp: 0.7, con: 3, hil: 5, sha: 13, wht: -2}

type slot42 struct{ x, top, s float64 }

// One to three people, in name order: the first-named in front (the tool's
// naming), so drawn last.
var slots42 = map[int][]slot42{
	1: {{x42, top42, 1}},
	2: {{0.746, 0.08, 0.82}, {0.268, 0.08, 0.87}},
	3: {{0.50, 0.12, 0.68}, {0.80, 0.16, 0.66}, {0.20, 0.16, 0.66}},
}

// faceMark is where the face model saw a face, in shares of the cut-out.
type faceMark struct {
	X    float64 `json:"x"`
	Chin float64 `json:"chin"`
}

func (m faceMark) ok() bool { return m.X > 0.05 && m.X < 0.95 && m.Chin > 0.1 && m.Chin < 0.98 }

type args42 struct {
	Sky   string     `json:"sky"`
	Raws  []string   `json:"raws"`
	Faces []faceMark `json:"faces"` // one per raw; zero = not known
	Out   string     `json:"out"`
}

func make42(a args42) error {
	sky, err := readPicture(a.Sky)
	if err != nil {
		return errors.New("The event's background could not be read.")
	}
	var cuts []*fimg
	for _, p := range a.Raws {
		f, err := loadFit(p, cutMaxSide)
		if err != nil {
			return errRawMissing
		}
		cuts = append(cuts, f)
	}
	img, ok := compose42(toF(sky), cuts, a.Faces)
	if !ok {
		return errors.New(errOutline)
	}
	return writePNG(a.Out, img)
}

func compose42(sky *fimg, people []*fimg, faces []faceMark) (image.Image, bool) {
	slots := slots42[len(people)]
	if slots == nil {
		return nil, false
	}
	out := sky
	if out.W != w42 || out.H != h42 {
		out = sky.resize(w42, h42)
	}
	for i := len(people) - 1; i >= 0; i-- {
		cut, s := people[i], slots[i]
		sil := readSilhouette(cut)
		if !sil.ok {
			return nil, false
		}
		top, cx, chin := float64(sil.top), sil.cx, 0.0
		if i < len(faces) && faces[i].ok() && faces[i].Chin*float64(cut.H) > top {
			cx, chin = faces[i].X*float64(cut.W), faces[i].Chin*float64(cut.H)
		} else if e := findEyes(cut); e.ok {
			cx, chin = e.cx, top+(e.y-top)/eyeShare
		} else {
			chin = top + neckShare*float64(sil.neck-sil.top)
		}
		k := (chin42 - s.top) * h42 * s.s / math.Max(chin-top, 1)
		w, h := int(math.Round(float64(cut.W)*k)), int(math.Round(float64(cut.H)*k))
		if w < 1 || h < 1 || w > 8*w42 || h > 12*h42 {
			return nil, false
		}
		dx, dy := int(math.Round(s.x*w42-cx*k)), int(math.Round(s.top*h42-top*k))
		placed := grey42(cut).resize(w, h)
		if gap := h42 - (dy + h); gap > 0 {
			placed = extendBottom(placed, gap)
		}
		over(out, placed, dx, dy)
	}
	return out.toNRGBA(), true
}

func grey42(f *fimg) *fimg {
	var lut [256]float32
	for v := range lut {
		lut[v] = float32(toneValue(float64(v), look42) / 255)
	}
	out := newF(f.W, f.H)
	for i := 0; i < len(f.Pix); i += 4 {
		g := 0.2126*f.Pix[i] + 0.7152*f.Pix[i+1] + 0.0722*f.Pix[i+2]
		v := lut[int(math.Round(float64(clamp01(g))*255))]
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = v, v, v, f.Pix[i+3]
	}
	return out
}

// skyFile is the event's background, kept on disk for the picture worker.
func (s *Server) skyFile(topic string) (string, error) {
	p := filepath.Join(s.dir, "pictures", "circles", "sky-"+safeFile(topic)+".png")
	if fileThere(p) {
		return p, nil
	}
	data, err := s.gh.raw("conf42/src", "headshot-backgrounds/"+topic+".png")
	if err != nil {
		return "", errors.New("No headshot background for " + topic + ".")
	}
	return p, saveBytes(p, data)
}
