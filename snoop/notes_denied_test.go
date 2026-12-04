package snoop

import (
	"testing"
	"time"
)

// Gemini's notes in a doc that isn't ours to open: the call has no notes.
// No error sticks to it, and one stored by an older build is taken off.
func TestNotesWeCannotOpen(t *testing.T) {
	start := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	f := &fakeGoogle{docs: map[string]string{}, start: start, owner: true, gemini: true, denied: true}
	withFakeGoogle(t, f)
	s := newTestServer(t)
	s.google.tok = googleToken{RefreshToken: "rt", Email: "mark@sreday.com"}
	s.now = func() time.Time { return start.Add(time.Hour) }
	if err := s.syncOnce(); err != nil {
		t.Fatal(err)
	}
	c, _ := s.store.Get("evt1")
	if c.Error != "" || c.APINotes != nil || len(c.APILines) != 2 {
		t.Fatalf("error %q, notes %v, %d lines: want the transcript, no notes, no error", c.Error, c.APINotes, len(c.APILines))
	}

	// What the build before left behind, long after anything is fetched again.
	s.store.Update("evt1", func(c *Call) { c.Error = "reading Gemini's notes: Google API 404: File not found" })
	s.now = func() time.Time { return start.Add(4 * 24 * time.Hour) }
	if err := s.syncOnce(); err != nil {
		t.Fatal(err)
	}
	if c, _ = s.store.Get("evt1"); c.Error != "" {
		t.Errorf("the old notes error is still on the call: %q", c.Error)
	}
	// Another error is left alone.
	s.store.Update("evt1", func(c *Call) { c.Error = "writing the Drive doc: no space" })
	s.syncOnce()
	if c, _ = s.store.Get("evt1"); c.Error == "" {
		t.Error("an unrelated error was cleared")
	}
}
