package snoop

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fireCounter is the routine API: it counts the starts and answers status.
func fireCounter(t *testing.T, s *Server, fires *int, status *int) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*fires++
		w.WriteHeader(*status)
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(ts.Close)
	s.fireBase = ts.URL + "/%s"
}

func answer(t *testing.T, s *Server, id string, extra map[string]any) {
	t.Helper()
	c, _ := s.store.Get(id)
	_, hash := s.claudeInput(&c)
	a := map[string]any{"id": id, "read": hash, "summary": "A booth was discussed.", "tldr": "Jane Doe of Acme.", "ours": []string{"Mark: send the prospectus by Fri"}}
	for k, v := range extra {
		a[k] = v
	}
	body, _ := json.Marshal(map[string]any{"model": "test", "calls": []any{a}})
	req := httptest.NewRequest("POST", "/api/claude/answers", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+s.claude.token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"applied":1`) {
		t.Fatalf("answer not applied: %s", rec.Body)
	}
}

func queued(t *testing.T, s *Server) []claudeItem {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/claude/queue", nil)
	req.Header.Set("Authorization", "Bearer "+s.claude.token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var q struct {
		Calls []claudeItem `json:"calls"`
	}
	json.Unmarshal(rec.Body.Bytes(), &q)
	return q.Calls
}

// The loop of 2026-11-13 to 12-01: something the answer itself changes (or
// that changes by itself after the call) was in the "has this changed" hash.
// Answer a call, then nothing but new words or a correction may make it due.
func TestAnsweredCallIsNotDueAgain(t *testing.T) {
	for _, facts := range []string{"", "Offices in two cities."} {
		s := newTestServer(t)
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return now }
		s.claude.eventsAt = now
		mail := &fakeMail{facts: "What the mail says about Acme."}
		s.mail = mail
		talked(s, "c1", now)
		s.store.Update("c1", func(c *Call) {
			c.Calendly, c.CalendlyEvent, c.CalendlyAnswers = true, "Sponsor", map[string]string{"your company": "Acme"}
			c.Attendees = []Attendee{{Name: "Jane Doe", Email: "jane@acme.example", Response: "needsAction"}, {Name: "Alex Example", Email: "alex@acme.example", Response: "accepted"}}
		})
		due := func() bool {
			c, _ := s.store.Get("c1")
			_, _, d := s.claudeDue(&c, now)
			return d
		}
		if !due() {
			t.Fatal("a finished call with a transcript must be due")
		}
		answer(t, s, "c1", map[string]any{"company_facts": facts})
		if due() {
			t.Fatalf("due again straight after the answer (company_facts %q)", facts)
		}
		mail.facts = "Snap learned something new about Acme."
		if due() {
			t.Fatal("Snap's facts changed: that is no reason to read the call again")
		}
		// The calendar keeps rewriting the invite for days after the call.
		s.store.Update("c1", func(c *Call) {
			c.Title = "Acme x us (renamed)"
			c.Attendees = []Attendee{{Name: "Alex E.", Email: "alex@acme.example", Response: "declined"}, {Name: "Jane Doe", Email: "Jane@acme.example", Response: "accepted"}}
		})
		if due() {
			t.Fatal("an RSVP, a display name or the title changed after the call: that is no reason to read it again")
		}
		s.store.Update("c1", func(c *Call) { c.Ticked = map[int]bool{0: true} })
		if due() {
			t.Fatal("a ticked step is no reason to read the call again")
		}
		// What is a reason: more of the call, or somebody new on the invite.
		s.store.Update("c1", func(c *Call) {
			c.APILines = append(c.APILines, Line{At: now.Add(-2 * time.Hour), Speaker: "Jane Doe", Text: "One more thing, we would also like to bring a speaker for the main track."})
		})
		if !due() {
			t.Fatal("new transcript lines must make the call due")
		}
	}
}

// Calls read before the hash lost the title and the RSVPs are still read:
// the change must not send every call of the last 45 days back at once.
func TestOldHashStillCountsAsRead(t *testing.T) {
	s := newTestServer(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	talked(s, "c1", now)
	c, _ := s.store.Get("c1")
	_, hash, legacy := s.claudeInputs(&c)
	if hash == legacy {
		t.Fatal("the test needs the two hashes to differ")
	}
	s.store.Update("c1", func(c *Call) { c.ClaudeRead, c.ClaudeAt = legacy, now })
	if q := s.claudeQueue(now); len(q) != 0 {
		t.Fatalf("a call read under the old hash came back: %d", len(q))
	}
	if c, _ := s.store.Get("c1"); c.ClaudeRead != hash {
		t.Fatal("the call should now be known by the new hash")
	}
	s.store.Update("c1", func(c *Call) { c.Attendees[0].Response = "declined" })
	if q := s.claudeQueue(now); len(q) != 0 {
		t.Fatal("an RSVP change after the move to the new hash made the call due")
	}
}

// The server restarts with every deploy. A new Server on the same data must
// not start the routine again for the queue it was already started for.
func TestRestartDoesNotStartTheRoutineAgain(t *testing.T) {
	s := newTestServer(t)
	s.cfg.ReadRoutine, s.cfg.ReadToken = "trig_read", "sk-ant-test"
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	fires, status := 0, http.StatusOK
	fireCounter(t, s, &fires, &status)
	talked(s, "c1", now)
	s.fireIfWaiting(now)
	if fires != 1 {
		t.Fatalf("a waiting call starts the routine: %d", fires)
	}
	for i := 1; i <= 20; i++ { // twenty deploys, the run never settles the call
		at := now.Add(time.Duration(i) * 10 * time.Minute)
		s2, err := New(s.cfg)
		if err != nil {
			t.Fatal(err)
		}
		s2.now = func() time.Time { return at }
		s2.fireBase = s.fireBase
		s2.fireIfWaiting(at)
	}
	if fires != 1 {
		t.Fatalf("restarts started the routine %d more time(s) for the same queue", fires-1)
	}
}

// At most maxReadStarts starts a UTC day, whatever keeps changing the queue
// and however often the server restarts. The scheduled run still gets every
// call that waits, and the page says the limit is reached.
func TestDailyCapOnStarts(t *testing.T) {
	s := newTestServer(t)
	s.cfg.ReadRoutine, s.cfg.ReadToken = "trig_read", "sk-ant-test"
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	fires, status := 0, http.StatusOK
	fireCounter(t, s, &fires, &status)
	base := s.fireBase
	for i := 0; i < 60; i++ { // every 20 minutes: a restart and a queue that changed
		at := day.Add(time.Duration(i) * 20 * time.Minute)
		var err error
		if s, err = New(s.cfg); err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return at }
		s.claude.eventsAt = at
		s.fireBase = base
		talked(s, fmt.Sprintf("c%d", i), at)
		s.fireIfWaiting(at)
	}
	if fires != maxReadStarts {
		t.Fatalf("%d starts in one day, the cap is %d", fires, maxReadStarts)
	}
	if v := s.BudgetView(); !v.Limit || v.Pill() != "Routine limit reached today" {
		t.Fatalf("the page should say so: %+v", v)
	}
	// The safety net: the scheduled run asks for the queue and gets work.
	if got := queued(t, s); len(got) != claudeBatch {
		t.Fatalf("the scheduled run got %d calls, want a full batch of %d", len(got), claudeBatch)
	}
	// Tomorrow the server starts the routine again.
	next := day.Add(24*time.Hour + time.Minute)
	s.now = func() time.Time { return next }
	talked(s, "tomorrow", next)
	s.fireIfWaiting(next)
	if fires != maxReadStarts+1 {
		t.Fatal("a new UTC day should allow a start")
	}
}

// One call is handed out at most maxReadsPerCall times in 24 hours, even
// when no answer ever sticks; Mark's correction is read all the same.
func TestCallReadAtMostThreeTimesADay(t *testing.T) {
	s := newTestServer(t)
	s.cfg.ReadRoutine, s.cfg.ReadToken = "trig_read", "sk-ant-test"
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.claude.eventsAt = now
	fires, status := 0, http.StatusOK
	fireCounter(t, s, &fires, &status)
	talked(s, "c1", now)
	handed := 0
	for i := 0; i < 10; i++ { // a run every 20 minutes that never answers
		now = now.Add(20 * time.Minute)
		handed += len(queued(t, s))
	}
	if handed != maxReadsPerCall {
		t.Fatalf("the call was handed out %d times, the cap is %d", handed, maxReadsPerCall)
	}
	before := fires
	now = now.Add(20 * time.Minute)
	s.claude.mu.Lock()
	s.claude.seen = time.Time{}
	s.claude.mu.Unlock()
	s.fireIfWaiting(now)
	if fires != before {
		t.Fatal("the routine was started for a call that won't be handed out")
	}
	if v := s.BudgetView(); v.Held != 1 || v.Pill() == "" {
		t.Fatalf("the page should show a call is held: %+v", v)
	}
	s.store.Update("c1", func(c *Call) {
		c.Corrections = append(c.Corrections, Correction{At: now, Text: "The booth is for two days."})
	})
	if len(queued(t, s)) != 1 {
		t.Fatal("Mark's correction must be read, cap or no cap")
	}
	s.store.Update("c1", func(c *Call) { c.Corrections = nil })
	now = now.Add(25 * time.Hour)
	if len(queued(t, s)) != 1 {
		t.Fatal("a day later the call is handed out again: nothing is dropped")
	}
}

// A refused start (limit reached, token revoked) is not repeated at once,
// and the page says the routine can't be started.
func TestRefusedStartBacksOff(t *testing.T) {
	s := newTestServer(t)
	s.cfg.ReadRoutine, s.cfg.ReadToken = "trig_read", "sk-ant-test"
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	fires, status := 0, http.StatusTooManyRequests
	fireCounter(t, s, &fires, &status)
	for i := 0; i < 12; i++ { // a new call every 6 minutes for over an hour
		talked(s, fmt.Sprintf("c%d", i), now)
		s.fireIfWaiting(now)
		now = now.Add(6 * time.Minute)
	}
	// 5, 10, 20, 40 minutes apart: starts at 0, 6, 18, 42 minutes.
	if fires != 4 {
		t.Fatalf("%d starts against a refusing API in 72 minutes, want 4", fires)
	}
	if v := s.BudgetView(); !v.Refused || v.Pill() != "Claude's routine limit reached" {
		t.Fatalf("the page should say so: %+v", v)
	}
}
