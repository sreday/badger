package snoop

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The privacy hold fails closed. The routine came once, long ago; Snoop
// restarts; three days later a new transcript lands. Nothing raw is written
// to the Drive doc, shown, found by the search or handed to Snap until
// Claude's read is in, and after a day the page says it waits for the read.
func TestHoldSurvivesRestartAndALongGap(t *testing.T) {
	start := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	f := &fakeGoogle{docs: map[string]string{}, start: start, owner: true, gemini: true}
	withFakeGoogle(t, f)
	cfg := ConfigFromEnv()
	cfg.Base, cfg.DataDir, cfg.AdminPassword, cfg.PublicURL = "/snoop", t.TempDir(), "pw", "https://scan.example"
	cfg.ClientID, cfg.ClientSecret = "id", "secret"
	cfg.ReadRoutine, cfg.ReadToken = "", "" // Snoop can't start the routine: only its old visit says there is a reader

	// The routine's one visit, three days before the call. It read nothing.
	first, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	visit := start.Add(-72 * time.Hour)
	first.now = func() time.Time { return visit }
	first.claude.eventsAt = visit // no GitHub in tests
	req := httptest.NewRequest("GET", "/api/claude/queue", nil)
	req.Header.Set("Authorization", "Bearer "+first.claude.token)
	rec := httptest.NewRecorder()
	first.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("queue = %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "snoop", "claude-visit.json")); err != nil {
		t.Fatalf("the routine's visit was not saved: %v", err)
	}

	// Restart.
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.google.tok = googleToken{RefreshToken: "rt", Email: "mark@sreday.com"}
	now := start.Add(time.Hour)
	s.now = func() time.Time { return now }
	page := func() string {
		out := ""
		for _, p := range []string{"/admin/call/evt1", "/admin/call/evt1/transcript", "/?q=contract"} {
			r := httptest.NewRequest("GET", p, nil)
			r.SetBasicAuth("", "pw")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			out += w.Body.String()
		}
		return out
	}
	nothingRaw := func(when string) {
		t.Helper()
		c, _ := s.store.Get("evt1")
		if len(c.APILines) != 2 {
			t.Fatalf("%s: the transcript should be stored: %+v", when, c)
		}
		if len(f.docs) != 0 || c.DocID != "" {
			t.Fatalf("%s: a Drive doc was written before Claude's read: %v", when, f.docs)
		}
		if v := s.view(&c, now); v.Summary != "" || len(v.Steps) != 0 {
			t.Fatalf("%s: raw notes handed to Snap: %+v", when, v)
		}
		if hits := s.SearchCalls("contract", 5); len(hits) != 0 {
			t.Fatalf("%s: raw lines found through the bridge: %d", when, len(hits))
		}
		if p := page(); strings.Contains(p, "send me the contract") || strings.Contains(p, "corner booth") {
			t.Fatalf("%s: the page shows raw lines", when)
		}
	}
	if err := s.syncOnce(); err != nil {
		t.Fatal(err)
	}
	nothingRaw("an hour after the call")
	if p := page(); !strings.Contains(p, "Waiting for Claude") || strings.Contains(p, "Waiting for the read") {
		t.Error("a fresh unread call should say it waits for Claude")
	}

	// A day on, still no read: the page says so, and still nothing leaves.
	now = start.Add(26 * time.Hour)
	if err := s.syncOnce(); err != nil {
		t.Fatal(err)
	}
	nothingRaw("a day after the call")
	if p := page(); !strings.Contains(p, "Waiting for the read") {
		t.Error("a call unread for a day should say it waits for the read")
	}

	// Claude's read: now the doc is written.
	c, _ := s.store.Get("evt1")
	_, hash := s.claudeInput(&c)
	s.store.Update("evt1", func(c *Call) {
		applyClaude(c, ClaudeAnswer{Read: hash, Summary: "Alex takes the corner booth."}, "Claude", now)
	})
	if err := s.syncOnce(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.docs["DOC1"], "Alex takes the corner booth") {
		t.Errorf("after the read the doc should be written: %q", f.docs["DOC1"])
	}
}

// A Snoop nobody reads for (no routine ever came, none can be started)
// keeps working as before: there is no filter to wait for.
func TestNoReaderNoHold(t *testing.T) {
	s := newTestServer(t)
	now := s.now()
	talked(s, "c1", now)
	c, _ := s.store.Get("c1")
	if s.held(&c, now) {
		t.Error("held a call with no reader configured")
	}
}
