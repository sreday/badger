package snort

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sreday/badger/bridge"
)

// Invented people and events only.

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func fakeCFP(t *testing.T, list *[]cfpConfirmed) {
	t.Helper()
	old, oldDB := cfpConfirmations, cfpDB
	t.Cleanup(func() { cfpConfirmations, cfpDB = old, oldDB })
	cfpDB = func() string { return "postgres://test.invalid/x" }
	cfpConfirmations = func(since time.Time) ([]cfpConfirmed, error) {
		var out []cfpConfirmed
		for _, c := range *list {
			if c.At.After(since) {
				out = append(out, c)
			}
		}
		return out, nil
	}
}

// A confirmation for an event Snort does not list yet is not marked seen
// and lost: it waits on disk and becomes a card when the event is listed.
func TestCFPUnknownEventWaitsForItsEvent(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	logs := captureLog(t)
	c := fakeConfirmation(s)
	c.Event = "SREday Newtown 2027 Q2"
	list := []cfpConfirmed{c}
	fakeCFP(t, &list)

	s.cfpIntake()
	s.cfpIntake()
	s.cfpIntake()
	if n := len(talksOf(s, "SREday Newtown 2027 Q2")); n != 0 {
		t.Fatalf("%d cards for an event that is not listed", n)
	}
	s.sp.mu.Lock()
	seen, waiting, counted := s.sp.st.Seen["cfp-4242"], len(s.sp.pend.CFP), s.sp.st.Skips["confirmation:unknown-event"]
	s.sp.mu.Unlock()
	if seen || waiting != 1 || counted != 1 {
		t.Fatalf("seen %v, waiting %d, counted %d: want not seen, 1 waiting, counted once", seen, waiting, counted)
	}
	if n := strings.Count(logs.String(), "confirmation kept waiting (unknown-event)"); n != 1 {
		t.Fatalf("the skip was logged %d times, want once:\n%s", n, logs.String())
	}
	// It is on disk: a restart keeps it.
	s2, err := New(s.cfg)
	if err != nil || len(s2.sp.pend.CFP) != 1 || s2.sp.pend.CFP[0].C.ID != 4242 {
		t.Fatalf("the waiting confirmation did not survive a restart: %v", err)
	}
	// Its photo waits in a file, not in memory or in pending.json.
	if disk, _ := os.ReadFile(s.pendingPath()); strings.Contains(string(disk), "base64") || !strings.Contains(string(disk), `"photo": "pending:"`) {
		t.Fatal("pending.json holds the photo itself")
	}

	// The event is listed (the sites were read again): the card appears, with its photo.
	s.mu.Lock()
	s.events["sreday"] = append(s.events["sreday"], Event{ID: "sreday/2027-newtown-q2", Brand: "sreday", Name: "SREday Newtown 2027 Q2", Day: "2027-05-10",
		Repo: "sreday/sreday", File: "2027-newtown-q2/_db/talks.csv", City: "Newtown", Year: 2027, Quarter: 2})
	s.mu.Unlock()
	s.eventsChanged()
	got := talksOf(s, "SREday Newtown 2027 Q2")
	if len(got) != 1 || got[0].ID != "cfp-4242" {
		t.Fatalf("the waiting confirmation made %d cards once its event was listed", len(got))
	}
	if b, err := os.ReadFile(s.talkDir("cfp-4242") + "/original-0"); err != nil || string(b) != "a jpeg" {
		t.Fatal("the card lost the photo while it waited")
	}
	if _, err := os.Stat(s.pendingPhotoFile(4242, 0)); err == nil {
		t.Fatal("the parked photo was left behind")
	}
	s.cfpIntake()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if len(s.sp.pend.CFP) != 0 || len(s.sp.st.Talks) != 1 || !s.sp.st.Seen["cfp-4242"] {
		t.Fatalf("after the card: %d waiting, %d cards", len(s.sp.pend.CFP), len(s.sp.st.Talks))
	}
}

// A confirmation whose event never comes is dropped after two weeks, with
// one line and a count.
func TestCFPPendingExpires(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	logs := captureLog(t)
	c := fakeConfirmation(s)
	c.Event = "SREday Nowhere 2027 Q3"
	list := []cfpConfirmed{c}
	fakeCFP(t, &list)
	s.cfpIntake()
	later := s.now().Add(15 * 24 * time.Hour)
	s.now = func() time.Time { return later }
	list = nil
	s.cfpIntake()
	s.cfpIntake()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if len(s.sp.pend.CFP) != 0 || s.sp.st.Skips["confirmation:expired"] != 1 || !s.sp.st.Seen["cfp-4242"] {
		t.Fatalf("waiting %d, expired %d", len(s.sp.pend.CFP), s.sp.st.Skips["confirmation:expired"])
	}
	if n := strings.Count(logs.String(), "confirmation not used (expired)"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
}

// A confirmation for another organiser's event is not ours to wait for: it
// is settled at once, and one that was already waiting is let go. Neither
// is logged as waiting.
func TestCFPOtherOrganisersEventIsNotWaitedFor(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	logs := captureLog(t)
	c, old := fakeConfirmation(s), fakeConfirmation(s)
	c.Event = "Some Other Conference 2027"
	old.ID, old.Event = 77, "Otherfest 2027"
	s.sp.mu.Lock()
	s.sp.pend.CFP = append(s.sp.pend.CFP, pendingCFP{First: s.now(), C: old}) // parked by an older build
	s.sp.mu.Unlock()
	list := []cfpConfirmed{c}
	fakeCFP(t, &list)
	s.cfpIntake()
	s.cfpIntake()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if len(s.sp.pend.CFP) != 0 || !s.sp.st.Seen["cfp-4242"] || !s.sp.st.Seen["cfp-77"] || s.sp.st.Skips["confirmation:other-event"] != 2 {
		t.Fatalf("waiting %d, counted %d", len(s.sp.pend.CFP), s.sp.st.Skips["confirmation:other-event"])
	}
	if strings.Contains(logs.String(), "kept waiting") || strings.Count(logs.String(), "confirmation not used (other-event)") != 2 {
		t.Fatalf("log:\n%s", logs.String())
	}
	if len(s.sp.st.Talks) != 0 {
		t.Fatal("a card for another organiser's event")
	}
}

// Every confirmation that makes no card has a reason code, counted and
// logged once.
func TestCFPSkipsCarryAReason(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	logs := captureLog(t)
	conf42, past, nobody := fakeConfirmation(s), fakeConfirmation(s), fakeConfirmation(s)
	conf42.ID, conf42.Event = 1, "Conf42 DevOps 2027"
	past.ID, past.Event = 2, "LLMday Hamburg 2026 Q4"
	nobody.ID, nobody.Speakers = 3, nil
	list := []cfpConfirmed{conf42, past, nobody}
	fakeCFP(t, &list)
	s.cfpIntake()
	s.cfpIntake()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for _, why := range []string{"conf42", "past-event", "no-people"} {
		if s.sp.st.Skips["confirmation:"+why] != 1 {
			t.Errorf("%s counted %d times", why, s.sp.st.Skips["confirmation:"+why])
		}
		if n := strings.Count(logs.String(), "confirmation not used ("+why+")"); n != 1 {
			t.Errorf("%s logged %d times", why, n)
		}
	}
	if strings.Contains(logs.String(), "Placeholder") || strings.Contains(logs.String(), "example.com") {
		t.Error("a name or an address in the log")
	}
}

// A mail for an event that is not listed yet is read again once it is.
func TestMailForUnknownEventWaits(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.msgs = []bridge.SpeakerMessage{{ID: "m30", ThreadID: "th30", Subject: "Cy Placeholder - Fast Track - SREday Newtown 2027 Q2",
		Text: strings.Replace(cfpText, "Testville 2027 Q1", "Newtown 2027 Q2", -1), At: s.now()}}
	s.intake(true)
	s.intake(true)
	s.sp.mu.Lock()
	seen, waits, counted, skipped := s.sp.st.Seen["m30"], len(s.sp.pend.Mail), s.sp.st.Skips["mail:unknown-event"], s.sp.st.Skipped
	s.sp.mu.Unlock()
	if seen || waits != 1 || counted != 1 || skipped != 1 {
		t.Fatalf("seen %v, waiting %d, counted %d, skipped %d", seen, waits, counted, skipped)
	}
	s.mu.Lock()
	s.events["sreday"] = append(s.events["sreday"], Event{ID: "sreday/2027-newtown-q2", Brand: "sreday", Name: "SREday Newtown 2027 Q2", Day: "2027-05-10",
		Repo: "sreday/sreday", File: "2027-newtown-q2/_db/talks.csv", City: "Newtown", Year: 2027, Quarter: 2})
	s.mu.Unlock()
	s.eventsChanged()
	s.intake(false) // the next minute's check: the change made it a sweep
	if got := talksOf(s, "SREday Newtown 2027 Q2"); len(got) != 1 || got[0].ID != "m30" {
		t.Fatalf("the waiting mail made %d cards once its event was listed", len(got))
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if len(s.sp.pend.Mail) != 0 || !s.sp.st.Seen["m30"] {
		t.Fatal("the mail still waits")
	}
}

// The start-up check runs the intake's query once and says clearly when
// the database refuses it (2026-12-01: 42501, nothing logged for hours).
func TestCFPStartCheckSaysWhenTheDatabaseRefuses(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	logs := captureLog(t)
	var list []cfpConfirmed
	fakeCFP(t, &list)
	oldProbe := cfpProbe
	defer func() { cfpProbe = oldProbe }()
	cfpProbe = func() error { return &pgconn.PgError{Code: "42501", Message: "permission denied for table proposals"} }
	s.cfpStartCheck()
	out := logs.String()
	if !strings.Contains(out, "START-UP CHECK FAILED (database error 42501: permission denied for table proposals)") || !strings.Contains(out, "GRANT") {
		t.Fatalf("no clear line: %q", out)
	}
	if v := s.speakersData(); !strings.Contains(strings.Join(v.Problems, "|"), "cfp.ninja's database refuses Snort's read") {
		t.Fatalf("the page says nothing: %v", v.Problems)
	}
	// The grant is fixed: the next good read clears the line.
	s.cfpIntake()
	if v := s.speakersData(); strings.Contains(strings.Join(v.Problems, "|"), "cfp.ninja") {
		t.Fatalf("the line stayed after a good read: %v", v.Problems)
	}
	logs.Reset()
	cfpProbe = func() error { return nil }
	s.cfpStartCheck()
	if !strings.Contains(logs.String(), "start-up check ok") {
		t.Fatalf("a good check is not logged: %q", logs.String())
	}
}

// The Speakers page says when the last good read of cfp.ninja is old.
func TestCFPStaleLine(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	var list []cfpConfirmed
	fakeCFP(t, &list)
	s.started = s.now().Add(-time.Hour)
	if got := s.speakersData().CFPStale; got != "cfp.ninja: no good read since Snort started" {
		t.Fatalf("never read: %q", got)
	}
	s.cfpIntake()
	if got := s.speakersData().CFPStale; got != "" {
		t.Fatalf("a fresh read shows %q", got)
	}
	t0 := s.now()
	s.now = func() time.Time { return t0.Add(42 * time.Minute) }
	if got := s.speakersData().CFPStale; got != "cfp.ninja: last good read 42 minutes ago" {
		t.Fatalf("stale: %q", got)
	}
	rec := do(t, s.Handler(), "GET", "/api/speakers", nil, "", true)
	if !strings.Contains(rec.Body.String(), `"CFPStale":"cfp.ninja: last good read 42 minutes ago"`) {
		t.Fatal("the page's data lacks the line")
	}
	page, _ := templateFS.ReadFile("templates/speakers.html")
	if !bytes.Contains(page, []byte(`id="cfpstale"`)) || !bytes.Contains(page, []byte("v.CFPStale")) {
		t.Fatal("the page does not show the line")
	}
	cfpDB = func() string { return "" } // no login: nothing to be stale
	if got := s.speakersData().CFPStale; got != "" {
		t.Fatalf("no login, still %q", got)
	}
}
