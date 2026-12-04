package snort

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// Invented people only.

func readTransitions(t *testing.T, s *Server) []transition {
	t.Helper()
	data, err := os.ReadFile(s.transitionsPath())
	if err != nil {
		return nil
	}
	var out []transition
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		var tr transition
		if err := json.Unmarshal(sc.Bytes(), &tr); err != nil {
			t.Fatalf("not a JSON line: %q", sc.Text())
		}
		if tr.At.IsZero() || tr.ID == "" || tr.From == "" || tr.To == "" || tr.Reason == "" {
			t.Fatalf("a line lacks a field: %q", sc.Text())
		}
		out = append(out, tr)
	}
	return out
}

func trPath(trs []transition, kind string) string {
	var seq []string
	for _, tr := range trs {
		if tr.Kind == kind {
			seq = append(seq, tr.From+">"+tr.To+"("+tr.Reason+")")
		}
	}
	return strings.Join(seq, " ")
}

// Every change of a card and of its headshot job is one line, whoever made
// it; the lines carry nothing about the speaker and outlive the card.
func TestTransitionsLog(t *testing.T) {
	s, gh, mail, sheet, _, _ := speakerWorld(t)
	id := waitingCard(t, s, mail, "m50")
	s.runSteps() // the early headshot: the photo is queued for the routine

	tok := s.routineToken()
	// The routine takes the job (GET the queue), then says the photo shows no person.
	getQueue(t, s)
	body, ct := jsonBody(map[string]any{"pick": -1, "not_a_person": true, "reasons": "a logo"})
	s.sp.mu.Lock()
	s.talkByID(id).Shots[0].State = jobChecking // creations came in
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	if rec := bearer(t, s, "/api/shots/"+id+"~0/verdict", tok, body, ct); rec.Code != 200 {
		t.Fatalf("verdict: %d", rec.Code)
	}
	s.runSteps()

	trs := readTransitions(t, s)
	if got, want := trPath(trs, "job"), "new>queued(photo-queued) queued>editing(handed-to-the-routine) editing>checking(creations-in) checking>needs(photo-unusable)"; got != want {
		t.Fatalf("job lines:\n got %s\nwant %s", got, want)
	}
	if got, want := trPath(trs, "card"), "new>waiting(intake-cfpninja) waiting>waiting:headshot(headshot-started) waiting:headshot>needs:headshot(pictures-need-a-person)"; got != want {
		t.Fatalf("card lines:\n got %s\nwant %s", got, want)
	}

	// Nothing about the person or the mail in the file.
	raw, _ := os.ReadFile(s.transitionsPath())
	for _, private := range []string{"Cy", "Placeholder", "example.com", "m50", "th-m50", "Hooli", "Pager", ".png", ".jpg", "a logo", "original"} {
		if bytes.Contains(raw, []byte(private)) {
			t.Errorf("the log holds %q", private)
		}
	}
	for _, tr := range trs {
		if len(strings.TrimSuffix(tr.ID, "~0")) != 12 {
			t.Errorf("id %q is not an opaque hash", tr.ID)
		}
	}

	// The speaker is put on the lineup by hand: the card and its folder go,
	// the lines stay and say so.
	s.sp.mu.Lock()
	tk := s.talkByID(id)
	tk.State, tk.Step = tWaiting, ""
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	row := sheetRow("Cy Placeholder", "Pager duty", "x")
	sheet.rows = append(sheet.rows, row)
	gh.put("sreday/sreday", "2027-testville-q1/_db/talks.csv", writeCSV(siteHeader, sheet.rows))
	if n := s.dropListed(); n != 1 {
		t.Fatalf("dropped %d", n)
	}
	if _, err := os.Stat(s.talkDir(id)); err == nil {
		t.Fatal("the card's folder is still there")
	}
	trs = readTransitions(t, s)
	if got := trPath(trs, "card"); !strings.HasSuffix(got, "waiting>gone(on-the-lineup-by-other-means)") {
		t.Fatalf("the deleted card left no last line: %s", got)
	}
	if got := trPath(trs, "job"); !strings.HasSuffix(got, "needs>gone(card-gone)") || len(trs) < 8 {
		t.Fatalf("the earlier lines did not survive the card: %s", got)
	}

	// A restart writes nothing: what is on disk is known.
	before := len(trs)
	s2, err := New(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	s2.sp.mu.Lock()
	s2.saveSpeakersLocked()
	s2.sp.mu.Unlock()
	if n := len(readTransitions(t, s2)); n != before {
		t.Fatalf("a restart wrote %d lines", n-before)
	}
}

// getQueue is the routine asking for its jobs: queued ones are handed out.
func getQueue(t *testing.T, s *Server) {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/shots/queue", nil)
	req.Header.Set("Authorization", "Bearer "+s.routineToken())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("queue: %d", rec.Code)
	}
}

// A job handed out again after 30 minutes (the run died mid-edit) is a line
// too: each hand-out makes a new pair of pictures.
func TestTransitionsLogSeesASecondHandOut(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	waitingCard(t, s, mail, "m51")
	s.runSteps()
	getQueue(t, s)
	now = now.Add(31 * time.Minute)
	getQueue(t, s)
	if got := trPath(readTransitions(t, s), "job"); !strings.HasSuffix(got, "editing>editing(handed-out-again-after-30-min)") {
		t.Fatalf("job lines: %s", got)
	}
}

// The file is capped: past its size it turns over, one earlier file is kept.
func TestTransitionsLogTurnsOver(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	old := transitionsMax
	transitionsMax = 2000
	defer func() { transitionsMax = old }()
	for i := 0; i < 60; i++ {
		s.appendTransitions([]transition{{Kind: "card", ID: "0123456789ab", From: "waiting", To: "working:sheet", Reason: "add-clicked"}})
	}
	a, errA := os.Stat(s.transitionsPath())
	b, errB := os.Stat(s.transitionsPath() + ".1")
	if errA != nil || errB != nil {
		t.Fatalf("files: %v %v", errA, errB)
	}
	if a.Size() > 2300 || b.Size() > 2300 || b.Size() < 2000 {
		t.Fatalf("sizes %d and %d with a cap of 2000", a.Size(), b.Size())
	}
}
