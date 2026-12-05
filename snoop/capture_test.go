package snoop

import (
	"bytes"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// The extension sat in a call and found no captions. It says so once; an
// older extension says it again every 30 seconds. The repeats change
// nothing: the call's file is not rewritten, one line is logged, and the
// call reads "the extension found no captions", not "waiting".
func TestIngestIgnoresARepeatedProblem(t *testing.T) {
	s := newTestServer(t)
	logged := captureLog(t)
	start := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	now := start.Add(2 * time.Minute)
	s.now = func() time.Time { return now }
	s.store.Update("evt1", func(c *Call) {
		c.EventID, c.Title, c.MeetingCode, c.Start, c.End = "evt1", "Booth chat", "abc-defg-hij", start, start.Add(30*time.Minute)
		c.Organizer = "host@example.com"
	})
	d := Device{Name: "Mac"}
	post := ingestReq{MeetingCode: "abc-defg-hij", StartedAt: start.Add(time.Minute), Problem: "the extension found no captions", ExtVersion: "0.2.0",
		Diag: map[string]int{"leave_label": 1, "cc_on_label": 0, "region_found": 0, "Jane said hello": 1}}
	if _, err := s.ingest(d, post); err != nil {
		t.Fatal(err)
	}
	c, _ := s.store.Get("evt1")
	if c.ExtDiag["leave_label"] != 1 || len(c.ExtDiag) != 3 || c.ExtVersion != "0.2.0" {
		t.Fatalf("diagnostics should be the counts under plain names only: %+v", c.ExtDiag)
	}
	file := filepath.Join(s.cfg.DataDir, "snoop", "calls", "evt1.json")
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	firstAt := c.ExtLastAt

	// The same report, 40 times over 20 minutes.
	for i := 0; i < 40; i++ {
		now = now.Add(30 * time.Second)
		if id, err := s.ingest(d, post); err != nil || id != "evt1" {
			t.Fatalf("repeat = %q, %v", id, err)
		}
	}
	c, _ = s.store.Get("evt1")
	after, _ := os.Stat(file)
	if !c.ExtLastAt.Equal(firstAt) || !after.ModTime().Equal(before.ModTime()) {
		t.Error("a post that changes nothing rewrote the call")
	}
	if n := strings.Count(logged.String(), "evt1"); n != 2 { // the problem, then "again with nothing new"
		t.Errorf("%d log lines for 41 posts, want 2:\n%s", n, logged)
	}
	if strings.Contains(logged.String(), "Jane") {
		t.Error("the log carries text from the diagnostics")
	}
	now = start.Add(45 * time.Minute)
	if st, why := c.Status(now); st != StatusNoTranscript || why != extNoCaptions {
		t.Errorf("status %q (%s), want no transcript: %s", st, why, extNoCaptions)
	}
	// Even while the old extension keeps talking, the call is not "waiting".
	now = start.Add(31 * time.Minute)
	if st, _ := c.Status(now); st == StatusWaiting {
		t.Error("a call with no captions still reads waiting")
	}

	// The call ended: said once, stored once.
	post.Ended = true
	s.ingest(d, post)
	c, _ = s.store.Get("evt1")
	endedAt := c.ExtLastAt
	now = now.Add(time.Minute)
	s.ingest(d, post)
	if c, _ = s.store.Get("evt1"); !c.ExtEnded || !c.ExtLastAt.Equal(endedAt) {
		t.Errorf("ended twice: %+v", c.ExtLastAt)
	}

	// Captions after all: lines are stored and the problem goes.
	s.ingest(d, ingestReq{MeetingCode: "abc-defg-hij", StartedAt: start.Add(time.Minute),
		Lines: []Line{{At: start.Add(4 * time.Minute), Speaker: "Jane Doe", Text: "hello"}}})
	if c, _ = s.store.Get("evt1"); len(c.ExtLines) != 1 || c.ExtProblem != "" {
		t.Errorf("lines after a problem: %+v", c)
	}
}

// "N of M calls captured" on the Snoop page, in the warning tint when a
// call hosted by someone else was missed.
func TestCaptureCount(t *testing.T) {
	s := newTestServer(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	page := func() string {
		r := httptest.NewRequest("GET", "/?view=other", nil)
		r.SetBasicAuth("", "pw")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Body.String()
	}
	talked(s, "mine", now) // captured
	// Mark's own Meet, nobody came: nothing to capture.
	s.store.Update("empty", func(c *Call) {
		*c = Call{ID: "empty", EventID: "empty", Title: "Office hours", Owned: true, Start: now.Add(-50 * time.Hour), End: now.Add(-49 * time.Hour)}
	})
	// Cancelled, and one from before the 14 days.
	s.store.Update("off", func(c *Call) {
		*c = Call{ID: "off", EventID: "off", Cancelled: true, Start: now.Add(-30 * time.Hour), End: now.Add(-29 * time.Hour)}
	})
	s.store.Update("old", func(c *Call) {
		*c = Call{ID: "old", EventID: "old", Organizer: "host@example.com", Start: now.Add(-20 * 24 * time.Hour), End: now.Add(-20*24*time.Hour + time.Hour)}
	})
	if k := s.capture(now); k != (Capture{Total: 1, Captured: 1}) {
		t.Fatalf("capture = %+v", k)
	}
	if p := page(); !strings.Contains(p, "1 of 1 calls captured in the last 14 days.") || strings.Contains(p, `class="note err glass"`) {
		t.Error("everything captured: the count should show, without the warning tint")
	}

	// Two calls hosted by others left nothing; the extension sat in one.
	s.store.Update("theirs1", func(c *Call) {
		*c = Call{ID: "theirs1", EventID: "theirs1", Title: "Acme sync", Organizer: "host@example.com", Start: now.Add(-26 * time.Hour), End: now.Add(-25 * time.Hour)}
	})
	s.store.Update("theirs2", func(c *Call) {
		*c = Call{ID: "theirs2", EventID: "theirs2", Title: "Acme review", Organizer: "host@example.com", Start: now.Add(-6 * time.Hour), End: now.Add(-5 * time.Hour),
			ExtProblem: "the extension found no captions", ExtLastAt: now.Add(-5 * time.Hour)}
	})
	if k := s.capture(now); k != (Capture{Total: 3, Captured: 1, MissedOthers: 2, NoCaptions: 1}) {
		t.Fatalf("capture = %+v", k)
	}
	p := page()
	if !strings.Contains(p, `<div class="note err glass"`) || !strings.Contains(p, "1 of 3 calls captured in the last 14 days. 2 hosted by others were missed (1 where the extension found no captions)") {
		t.Error("missed calls hosted by others: the count should show in the warning tint")
	}
	r := httptest.NewRequest("GET", "/admin/call/theirs2", nil)
	r.SetBasicAuth("", "pw")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), extNoCaptions) {
		t.Error("the call's page should say the extension found no captions")
	}
}

// The call's page shows what the extension found (it used to fail to draw:
// the page holds the call by value).
func TestExtensionCheckOnCallPage(t *testing.T) {
	s := newTestServer(t)
	end := s.now().Add(-26 * time.Hour).Truncate(time.Minute)
	s.store.Update("c1", func(c *Call) {
		c.Title, c.MeetingCode, c.Start, c.End, c.EventID = "Booth chat", "abc-defg-hij", end.Add(-time.Hour), end, "e1"
		c.Organizer, c.ExtProblem, c.ExtVersion = "jane@example.com", "captions not found", "0.2.0"
		c.ExtDiag = map[string]int{"cc_on_label": 0, "region_found": 0}
	})
	r := httptest.NewRequest("GET", "/admin/call/c1", nil)
	r.SetBasicAuth("", "pw")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Extension 0.2.0 check: <code>cc_on_label=0 region_found=0</code>") {
		t.Errorf("the call page should show what the extension found: %d", w.Code)
	}
}
