package snort

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"

	"github.com/sreday/badger/pkg/picjob"
)

// The picture work the worker does for Snort (pkg/picjob): everything that
// decodes, shrinks, cleans or composes a headshot. Each op reads the files
// its args name and writes files; the server never holds the pictures.
// One picture is decoded at a time, and a cut-out larger than cutMaxSide is
// shrunk while it is read (shrink.go).
//
// The headshots must come out exactly as the in-process code made them
// (finishCuts, composeHeadshot, recolour): picwork_test.go compares the two
// byte for byte.

func init() {
	picjob.Register("snort.cuts", func(raw json.RawMessage) (any, error) {
		var a cutsArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		return makeCuts(a), nil
	})
	picjob.Register("snort.compose", func(raw json.RawMessage) (any, error) {
		var a composeArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		return makeComposed(a)
	})
	picjob.Register("snort.recolour", func(raw json.RawMessage) (any, error) {
		var a recolourArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		return nil, makeRecoloured(a)
	})
	picjob.Register("snort.topng", func(raw json.RawMessage) (any, error) {
		var a fileArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		return nil, makePNG(a)
	})
	picjob.Register("snort.head42", func(raw json.RawMessage) (any, error) {
		var a args42
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		return nil, make42(a)
	})
	picjob.Register("snort.look", func(raw json.RawMessage) (any, error) {
		var a fileArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		return lookAt(a.Src)
	})
}

type fileArgs struct {
	Src string `json:"src"`
	Out string `json:"out,omitempty"`
}

// readPicture decodes a picture file whole, after the size check.
func readPicture(p string) (image.Image, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, errTooBig
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bufio.NewReader(f))
	return img, err
}

func writePNG(p string, img image.Image) error {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	return os.WriteFile(p, buf.Bytes(), 0o600)
}

func loadCircle(p string) (*circle, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := png.Decode(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	return newCircle(img), nil
}

// --- cut-outs to headshots for the check --------------------------------------

type cutsArgs struct {
	Dir    string   `json:"dir"`    // the card's folder: c-, hs- and crop- files go here
	I      int      `json:"i"`      // which person
	Srcs   []string `json:"srcs"`   // the cut-outs, in order
	Circle string   `json:"circle"` // the SREday circle ("" = none: no headshots, only cut-outs)
	Smooth bool     `json:"smooth"`
	Front  bool     `json:"front,omitempty"` // the first-named person of a duo: must also fit the duo's front place
}

type cutsOut struct {
	N     int   `json:"n"`              // usable creations
	Short int   `json:"short"`          // left out: the torso ends above the circle's bottom
	From  []int `json:"from,omitempty"` // which source each usable creation came from
}

// makeCuts is the picture half of finishCuts, from files: each cut-out is
// read (shrunk to cutMaxSide while it is read), its edge cleaned, and its
// headshot made for the check. A file that is no picture, or no cut-out,
// is left out.
func makeCuts(a cutsArgs) cutsOut {
	var c *circle
	if a.Circle != "" {
		c, _ = loadCircle(a.Circle)
	}
	var out cutsOut
	for k, src := range a.Srcs {
		cut, err := loadFit(src, cutMaxSide)
		if err != nil {
			continue
		}
		if b := cut.alphaBox(0.5); b.Empty() || b.Dx() > cut.W*99/100 && b.Dy() > cut.H*99/100 {
			continue // no see-through background: not a cut-out
		}
		defringeWith(cut, a.Smooth)
		writePNG(filepath.Join(a.Dir, fmt.Sprintf("c-%d-%d.png", a.I, out.N)), cut.toNRGBA())
		if c != nil {
			hs, ok := composeHeadshot(c, []*fimg{cut})
			if ok && (lastShort || a.Front && !duoFrontFits(c, cut)) {
				out.Short++
				continue // the torso ends above the circle's bottom: not usable
			}
			if ok {
				writePNG(filepath.Join(a.Dir, fmt.Sprintf("hs-%d-%d.png", a.I, out.N)), hs)
				writeEdgeCrops(filepath.Join(a.Dir, fmt.Sprintf("crop-%d-%d.png", a.I, out.N)), cut)
			}
		}
		out.N++
		out.From = append(out.From, k)
	}
	return out
}

// --- raw cut-outs to the sites' headshots ---------------------------------------

type brandFile struct {
	Circle string `json:"circle"`
	Out    string `json:"out"`
}

type composeArgs struct {
	Raws   []string    `json:"raws"`   // one raw cut-out per person, at its own size
	Brands []brandFile `json:"brands"` // a headshot per circle
}

type composeOut struct {
	Errs []string `json:"errs"` // per brand: "" or why its headshot was not made
}

var errRawMissing = errors.New("A raw cut-out is missing.")

const errOutline = "Snort could not read the outline of a cut-out."

// errDuoCut: the duo put together shows where a picture ends (a torso cut
// flat above the circle, a shoulder cut straight): new creations are made.
const errDuoCut = "In the duo a cut torso or shoulder shows inside the circle: new pictures are being made."

func makeComposed(a composeArgs) (composeOut, error) {
	var cuts []*fimg
	for _, p := range a.Raws {
		f, err := loadFit(p, 0)
		if err != nil {
			return composeOut{}, errRawMissing
		}
		cuts = append(cuts, f)
	}
	out := composeOut{Errs: make([]string, len(a.Brands))}
	for k, b := range a.Brands {
		c, err := loadCircle(b.Circle)
		if err != nil {
			out.Errs[k] = "The circle could not be read."
			continue
		}
		img, ok := composeHeadshot(c, cuts)
		if !ok {
			out.Errs[k] = errOutline
			continue
		}
		if len(cuts) == 2 && lastShort {
			out.Errs[k] = errDuoCut
			continue
		}
		if err := writePNG(b.Out, img); err != nil {
			out.Errs[k] = err.Error()
		}
	}
	return out, nil
}

// --- a finished headshot onto other circles ------------------------------------

type recolourArgs struct {
	Src  string      `json:"src"`  // the headshot on file
	From string      `json:"from"` // the circle it sits on
	To   []brandFile `json:"to"`
}

const errOnFile = "The headshot on file could not be read."

func makeRecoloured(a recolourArgs) error {
	src, err := readPicture(a.Src)
	if err != nil {
		return errors.New(errOnFile)
	}
	fc, err := loadCircle(a.From)
	if err != nil {
		return errors.New("The circle could not be read.")
	}
	for _, b := range a.To {
		tc, err := loadCircle(b.Circle)
		if err != nil {
			return errors.New("The circle could not be read.")
		}
		if err := writePNG(b.Out, recolour(src, fc, tc)); err != nil {
			return err
		}
	}
	return nil
}

// --- small helpers ----------------------------------------------------------------

// makePNG stores any picture as a PNG (the creations on their backdrop, for
// the cut-out run).
func makePNG(a fileArgs) error {
	img, err := readPicture(a.Src)
	if err != nil {
		return err
	}
	return writePNG(a.Out, img)
}

// look is what the server needs to know about a picture too large to
// decode itself: its size, whether it has see-through pixels (a cut-out),
// and its four corners.
type look struct {
	W       int       `json:"w"`
	H       int       `json:"h"`
	Alpha   bool      `json:"alpha"`
	Corners [4]uint32 `json:"corners"` // alpha, 16 bit: top left, top right, bottom left, bottom right
}

func lookAt(p string) (look, error) {
	img, err := readPicture(p)
	if err != nil {
		return look{}, err
	}
	b := img.Bounds()
	l := look{W: b.Dx(), H: b.Dy(), Alpha: hasAlpha(img)}
	for k, pt := range []image.Point{{b.Min.X, b.Min.Y}, {b.Max.X - 1, b.Min.Y}, {b.Min.X, b.Max.Y - 1}, {b.Max.X - 1, b.Max.Y - 1}} {
		_, _, _, l.Corners[k] = img.At(pt.X, pt.Y).RGBA()
	}
	return l, nil
}
