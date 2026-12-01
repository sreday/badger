package snort

import (
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Dry tests (Marek 2026-12-01: "let's run another dry test"). A photo put in
// DataDir/snort/test-inbox (on the server, e.g. with gcloud compute scp)
// becomes a test card within a minute: the real headshot path (the routine,
// Seedream, the GitHub cut-out, the check, compose), but nothing is looked
// up, saved to the Drive store or shipped. The finished headshots stay in
// the card's folder as test-<site>.png, and the card can be skipped.

const testPrefix = "test-"

func (s *Server) testInbox() {
	in := filepath.Join(s.dir, "test-inbox")
	entries, err := os.ReadDir(in)
	if err != nil {
		return
	}
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if e.IsDir() || ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
			continue
		}
		t := &talk{ID: testPrefix + newID(), Source: "test", EventID: "test", EventName: "Dry tests", Brand: "sreday",
			Title: "Dry test: nothing ships", At: s.now(), State: tWaiting, Updated: s.now(), Auto: true, Test: true,
			People: []person{{Name: "Test person", Photo: "uploaded"}}}
		dir := s.talkDir(t.ID)
		os.MkdirAll(dir, 0o700)
		if os.Rename(filepath.Join(in, e.Name()), filepath.Join(dir, "original-0")) != nil {
			continue
		}
		s.sp.mu.Lock()
		s.sp.st.Talks = append(s.sp.st.Talks, t)
		s.saveSpeakersLocked()
		s.sp.mu.Unlock()
		log.Printf("snort: dry test started")
		go s.kickSpeakers()
	}
}
