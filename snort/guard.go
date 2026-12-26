package snort

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/pkg/picjob"
	"github.com/sreday/badger/web"
)

// Guards for the heavy picture work (postmortem 2026-12-01: a dry test's
// cut-outs ran the 1 GB server out of memory, the box froze twice, and the
// restart picked the same card up again 21 seconds later).
//
//   - The picture work itself runs in the picture worker (pkg/picjob,
//     picwork.go): a short-lived child with its own memory cap. The server
//     hands it files and reads files back; it decodes only small pictures
//     itself (smallPixels).
//   - heavy runs one card's picture job at a time. A worker that is killed
//     or fails is written down for the card (pictures/marks.json): the job
//     may run once more, and only after a wait; after two failures the card
//     is parked (Needs you) until somebody asks again. A job the server
//     itself stopped inside also waits, so nothing runs right after a start.
//   - decodeImage refuses pictures above maxPixels before decoding them.

const (
	maxPixels   = 30_000_000 // a 2K Seedream picture is ~4.7 MP
	smallPixels = 2_000_000  // up to here the server may decode a picture itself (8 MB)
)

// picState: the worker's runner and what goes with it (part of cutState, so
// the Server struct stays as it is).
type picState struct {
	picOnce     sync.Once
	picRunner   *picjob.Runner
	picMu       sync.Mutex
	picTold     map[string]bool // card -> "waits" was logged
	picLater    map[string]bool // cut-out jobs that run again after the wait
	circleFiles map[string]string
}

// pics is the picture worker's runner.
func (s *Server) pics() *picjob.Runner {
	s.picOnce.Do(func() {
		s.picRunner = &picjob.Runner{Dir: filepath.Join(s.dir, "pictures"), Now: func() time.Time { return s.now() }, Stop: web.Context().Done()}
		os.Remove(filepath.Join(s.dir, "heavy.json")) // the note of the guard before this one
	})
	return s.picRunner
}

// pic runs one picture job in the worker. key is the card it is for ("" for
// work that no card waits on: nothing is written down for it).
func (s *Server) pic(key, op string, args, out any) error {
	return s.pics().Run(key, op, args, out)
}

// heavy runs fn, the picture job of card id, one card at a time. False when
// it was not run (the card is parked, or waits after a failure) or when it
// ended with the card parked.
func (s *Server) heavy(id string, fn func()) bool {
	imageWork.Lock()
	defer imageWork.Unlock()
	r := s.pics()
	if m := r.Mark(id); m.Crashes >= picjob.MaxCrashes {
		if !m.Told { // the last failure was the server stopping inside the job
			s.parkCrashed(id, m.Reason)
			return false
		}
		s.sp.mu.Lock()
		t := s.talkByID(id)
		still := t == nil || t.State == tNeeds
		s.sp.mu.Unlock()
		if still {
			return false
		}
		r.Clear(id) // somebody asked again: a fresh start
		log.Printf("snort: a parked card's pictures are tried again")
	}
	s.picMu.Lock()
	if s.picTold == nil {
		s.picTold = map[string]bool{}
	}
	if w := r.Wait(id); w > 0 {
		if !s.picTold[id] {
			s.picTold[id] = true
			log.Printf("snort: a card's pictures wait %s after a failure", w.Round(time.Second))
		}
		s.picMu.Unlock()
		return false
	}
	delete(s.picTold, id)
	s.picMu.Unlock()

	fn()

	if m := r.Mark(id); m.Crashes >= picjob.MaxCrashes {
		s.parkCrashed(id, m.Reason)
		return false
	}
	return true
}

func (s *Server) parkCrashed(id, reason string) {
	log.Printf("snort: a card's picture work failed %d times; parked", picjob.MaxCrashes)
	s.pics().Tell(id)
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(id); t != nil {
		t.State, t.Updated = tNeeds, s.now()
		if t.Step == "" {
			t.Step = "headshot"
		}
		t.Note = strings.TrimSpace("Parked: these pictures could not be made, twice. " + reason + " Retry once the cause is fixed.")
		for i := range t.Shots {
			t.Shots[i].Cutting = time.Time{} // a late cut-out run finds no job
		}
		s.saveSpeakersLocked()
	}
}

// picFailed tells the card that its picture job failed and is tried once
// more (the last failure parks it: parkCrashed).
func (s *Server) picFailed(id string, c *picjob.Crash) {
	if c.Final {
		return
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(id); t != nil {
		t.Note = fmt.Sprintf("%s One more try in %d minutes.", c.Reason, int(s.pics().Wait(id).Round(time.Minute).Minutes()))
		t.Updated = s.now()
		s.saveSpeakersLocked()
	}
}

var errTooBig = errors.New("picture too large")

// decodeImage decodes a picture after checking its size from the header.
func decodeImage(data []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, errTooBig
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// pictureSize reads a picture file's size from its header.
func pictureSize(p string) (w, h int, err error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil {
		return 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return 0, 0, errTooBig
	}
	return cfg.Width, cfg.Height, nil
}

// rawCut checks that a raw cut-out is there and is a picture of a size the
// worker takes; the worker reads it.
func rawCut(p string) (string, error) {
	_, _, err := pictureSize(p)
	return p, err
}

// lookedAt stands in for a picture the server did not decode itself: it
// knows the size and the corners, which is all the upload's sorting asks of
// a picture that is not 1000 x 1000.
type lookedAt struct{ l look }

func (p lookedAt) ColorModel() color.Model { return color.NRGBA64Model }
func (p lookedAt) Bounds() image.Rectangle { return image.Rect(0, 0, p.l.W, p.l.H) }
func (p lookedAt) At(x, y int) color.Color {
	k := -1
	switch {
	case x == 0 && y == 0:
		k = 0
	case x == p.l.W-1 && y == 0:
		k = 1
	case x == 0 && y == p.l.H-1:
		k = 2
	case x == p.l.W-1 && y == p.l.H-1:
		k = 3
	}
	if k < 0 {
		return color.NRGBA64{A: 0xffff}
	}
	return color.NRGBA64{A: uint16(p.l.Corners[k])}
}

// decodeUpload reads an uploaded PNG headshot. A small one (every real
// headshot is 1000 x 1000) is decoded here; a larger one is only looked at,
// in the worker.
func (s *Server) decodeUpload(data []byte) (image.Image, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, errTooBig
	}
	if cfg.Width*cfg.Height <= smallPixels {
		return png.Decode(bytes.NewReader(data))
	}
	dir := filepath.Join(s.dir, "pictures", "tmp")
	os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, "upload-"+newID())
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return nil, err
	}
	defer os.Remove(p)
	var l look
	if err := s.pic("", "snort.look", fileArgs{Src: p}, &l); err != nil {
		return nil, err
	}
	return lookedAt{l}, nil
}

// isCutout: the picture file has see-through pixels.
func (s *Server) isCutout(p string) bool {
	w, h, err := pictureSize(p)
	if err != nil {
		return false
	}
	if w*h <= smallPixels {
		data, err := os.ReadFile(p)
		if err != nil {
			return false
		}
		img, err := decodeImage(data)
		return err == nil && hasAlpha(img)
	}
	var l look
	return s.pic("", "snort.look", fileArgs{Src: p}, &l) == nil && l.Alpha
}

// download saves what is at u in file p (at most max bytes), without
// holding it in memory.
func download(u, p string, max int64) error {
	resp, err := picClient.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { // an error page is not the picture
		return fmt.Errorf("the address answered %d", resp.StatusCode)
	}
	return saveTo(p, io.LimitReader(resp.Body, max))
}

func saveTo(p string, r io.Reader) error {
	f, err := os.OpenFile(p+".part", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(p + ".part")
		return err
	}
	return os.Rename(p+".part", p)
}

// circleFile is the brand's circle as a file for the worker, read from the
// site once.
func (s *Server) circleFile(brand string) (string, error) {
	s.circlesMu.Lock()
	defer s.circlesMu.Unlock()
	if p := s.circleFiles[brand]; p != "" {
		return p, nil
	}
	data, err := s.gh.raw(headshotRepos[brand], "home/assets/images/headshot-circle.png")
	if err != nil {
		return "", fmt.Errorf("could not read the %s circle", brand)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(data)); err != nil {
		return "", fmt.Errorf("the %s circle is not a PNG", brand)
	}
	dir := filepath.Join(s.dir, "pictures", "circles")
	os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, safeFile(brand)+".png")
	if err := saveTo(p, bytes.NewReader(data)); err != nil {
		return "", fmt.Errorf("could not keep the %s circle", brand)
	}
	if s.circleFiles == nil {
		s.circleFiles = map[string]string{}
	}
	s.circleFiles[brand] = p
	return p, nil
}

// pictureWaits: the picture worker did not get the job done for a reason
// that is not the job's answer: it failed (the card waits for its one more
// try, or is parked), it is not run again yet, or the server is stopping.
// The caller leaves the card as it is.
func pictureWaits(err error) bool {
	var crash *picjob.Crash
	return errors.As(err, &crash) || errors.Is(err, picjob.ErrBlocked) || errors.Is(err, picjob.ErrStopped)
}
