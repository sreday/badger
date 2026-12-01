package snort

import (
	"bytes"
	"errors"
	"image"
	"log"
	"os"
	"path/filepath"
)

// Guards for the heavy picture work (postmortem 2026-12-01: a dry test's
// cut-outs ran the 1 GB server out of memory, the box froze, and every
// restart picked the same card up again and froze it again).
//
//  - heavy runs one job at a time (imageWork) and writes the card down
//    first. If the server dies inside the job the note stays; after
//    heavyMaxTries such deaths the card is parked (Needs you) instead of
//    being run a third time, so a restart brings the server back.
//  - decodeImage refuses pictures above maxPixels before decoding them.

const (
	heavyMaxTries = 2
	maxPixels     = 30_000_000 // a 2K Seedream picture is ~4.7 MP
)

type heavyMark struct {
	ID    string `json:"id"`
	Tries int    `json:"tries"`
}

func (s *Server) heavyFile() string { return filepath.Join(s.dir, "heavy.json") }

// heavy runs fn for card id under imageWork; false when the card was parked
// instead because it took the server down before.
func (s *Server) heavy(id string, fn func()) bool {
	imageWork.Lock()
	defer imageWork.Unlock()
	var m heavyMark
	readJSON(s.heavyFile(), &m)
	if m.ID != id {
		m = heavyMark{ID: id}
	}
	if m.Tries >= heavyMaxTries {
		os.Remove(s.heavyFile())
		s.parkCrashed(id)
		return false
	}
	m.Tries++
	writeJSON(s.heavyFile(), m)
	fn()
	os.Remove(s.heavyFile())
	return true
}

func (s *Server) parkCrashed(id string) {
	log.Printf("snort: a card's picture work stopped the server %d times; parked", heavyMaxTries)
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(id); t != nil {
		t.State, t.Updated = tNeeds, s.now()
		t.Note = "Parked: making these pictures ran the server out of memory twice. Retry once the cause is fixed."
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
