package snort

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Invented people only.

const waitEvent = "sreday/2027-testville-q1"

func clickWaitlist(t *testing.T, s *Server, id string) int {
	t.Helper()
	return do(t, s.Handler(), "POST", "/admin/speakers/waitlist", strings.NewReader("id="+url.QueryEscape(id)), "application/x-www-form-urlencoded", true).Code
}

// waitWorld: the usual world, with three more events of the brand: one with
// room, one as full as the event itself, one too soon.
func waitWorld(t *testing.T) (*Server, *fakeGH, *fakeMail, *fakeSheet, *time.Time) {
	s, gh, mail, sheet, _, _ := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	base := s.events["sreday"][0]
	more := func(id, name, day, city string, tracks int) Event {
		ev := base
		ev.ID, ev.Name, ev.Day, ev.City, ev.Tracks = "sreday/"+id, name, day, city, tracks
		ev.File = id + "/_db/talks.csv"
		return ev
	}
	s.events["sreday"] = append(s.events["sreday"],
		more("2027-otherton-q2", "SREday Otherton 2027 Q2", "2027-05-12", "Otherton", 2),
		more("2027-fullton-q2", "SREday Fullton 2027 Q2", "2027-06-02", "Fullton", 1),
		more("2026-soonville-q4", "SREday Soonville 2026 Q4", "2026-11-28", "Soonville", 2))
	return s, gh, mail, sheet, &now
}

func TestWaitlistEndToEnd(t *testing.T) {
	s, gh, mail, sheet, now := waitWorld(t)
	waitingCard(t, s, mail, "w1")
	if v := s.speakersData(); len(v.Waiting) != 1 || !v.Waiting[0].Cards[0].CanWait {
		t.Fatalf("the card does not offer the waitlist: %+v", v.Waiting)
	}
	if code := clickWaitlist(t, s, "w1"); code != 200 {
		t.Fatalf("the click: %d", code)
	}
	if code := clickWaitlist(t, s, "w1"); code != 422 {
		t.Fatalf("a second click: %d", code)
	}
	s.runSteps()
	sheet.mu.Lock()
	n, row := len(sheet.rows), append([]string(nil), sheet.rows[len(sheet.rows)-1]...)
	sheet.mu.Unlock()
	if n != 2 || row[1] != "draft" || row[2] != "Cy Placeholder" || row[3] != "" || row[4] != "" || row[6] != "" || row[11] != "Pager duty" {
		t.Fatalf("the draft row (%d rows): %q", n, row)
	}
	if len(mail.made) != 1 || len(mail.sends) != 0 {
		t.Fatalf("drafts %d, sends %d", len(mail.made), len(mail.sends))
	}
	m := mail.made[0]
	if len(m.To) != 1 || m.To[0] != "cy@example.com" || m.Subject != "Your talk at SREday Testville 2027 Q1" {
		t.Fatalf("the draft: %+v", m)
	}
	for _, want := range []string{"Hey Cy,", "\"Pager duty\"", "filled up faster than we anticipated", "stay in touch", "guaranteed spot",
		"in Testville or another location", "- SREday Otherton 2027 Q2 (May 12 2027)", "Kind regards,\nMark"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("the email lacks %q:\n%s", want, m.Text)
		}
	}
	for _, not := range []string{"Fullton", "Soonville", "Testville 2027 Q1 ("} {
		if strings.Contains(m.Text, not) {
			t.Errorf("the email offers %q:\n%s", not, m.Text)
		}
	}
	if c := cardNow(s, "w1"); c.State != tWorking || c.Step != "wl-sent" || !strings.Contains(c.Note, "deleting the Gmail draft cancels it") {
		t.Fatalf("card: %s %s %q", c.State, c.Step, c.Note)
	}
	if code := do(t, s.Handler(), "POST", "/admin/speakers/skip", strings.NewReader("id=w1"), "application/x-www-form-urlencoded", true).Code; code != 422 {
		t.Fatalf("Skip on the way to the waitlist: %d", code)
	}
	*now = now.Add(59 * time.Minute)
	s.runSteps()
	if len(mail.sends) != 0 {
		t.Fatal("sent before the due time")
	}
	*now = now.Add(time.Minute)
	s.runSteps()
	if len(mail.sends) != 1 || mail.sends[0] != "cy@example.com" || len(mail.read) != 1 || mail.read[0] != "th-w1" {
		t.Fatalf("sends %v, read %v", mail.sends, mail.read)
	}
	for i := 0; i < 3; i++ {
		s.runSteps()
	}
	s.dropListed()
	if len(mail.sends) != 1 || len(mail.made) != 1 {
		t.Fatalf("later passes: %d drafts, %d sends", len(mail.made), len(mail.sends))
	}
	v := s.speakersData()
	if len(v.Waiting) != 0 || len(v.Waitlist) != 1 || v.Waitlist[0].WaitNote != "email sent" || v.Waitlist[0].State != tWaitlist || len(v.Added) != 0 {
		t.Fatalf("the page: waiting %d, waitlist %+v, added %d", len(v.Waiting), v.Waitlist, len(v.Added))
	}
	if bytes.Contains(gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"], []byte("Cy Placeholder")) {
		t.Fatal("the waitlist pushed the website")
	}
}

// A deleted draft cancels the email: the card still lands on the list.
func TestWaitlistDraftDeleted(t *testing.T) {
	s, _, mail, _, now := waitWorld(t)
	waitingCard(t, s, mail, "w2")
	clickWaitlist(t, s, "w2")
	s.runSteps()
	mail.mu.Lock()
	mail.draft = false
	mail.mu.Unlock()
	*now = now.Add(61 * time.Minute)
	s.runSteps()
	v := s.speakersData()
	if len(mail.sends) != 0 || len(v.Waitlist) != 1 || v.Waitlist[0].WaitNote != "no email sent" {
		t.Fatalf("sends %d, waitlist %+v", len(mail.sends), v.Waitlist)
	}
}

// Room opened up: Add on the list turns the draft row into a talk and the
// usual road follows.
func TestWaitlistThenAdded(t *testing.T) {
	s, gh, mail, sheet, now := waitWorld(t)
	waitingCard(t, s, mail, "w3")
	clickWaitlist(t, s, "w3")
	s.runSteps()
	*now = now.Add(61 * time.Minute)
	s.runSteps()
	if stateOf(s, "w3") != tWaitlist {
		t.Fatalf("state %s", stateOf(s, "w3"))
	}
	s.sp.mu.Lock()
	s.talkByID("w3").HeadReady = true
	s.sp.mu.Unlock()
	if code := do(t, s.Handler(), "POST", "/admin/speakers/add", strings.NewReader("id=w3"), "application/x-www-form-urlencoded", true).Code; code != 200 {
		t.Fatalf("Add from the waitlist: %d", code)
	}
	s.runSteps()
	sheet.mu.Lock()
	n, row := len(sheet.rows), append([]string(nil), sheet.rows[len(sheet.rows)-1]...)
	sheet.mu.Unlock()
	if n != 2 || row[1] != "talk" || row[2] != "Cy Placeholder" || row[3] != "1" || row[4] != "1" || row[6] != "Cy Placeholder.png" {
		t.Fatalf("the row after Add (%d rows): %q", n, row)
	}
	if !bytes.Contains(gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"], []byte("Cy Placeholder")) {
		t.Fatal("the website was not pushed")
	}
	if c := cardNow(s, "w3"); c.State != tWorking || c.Step != "sent" {
		t.Fatalf("card: %s %s %q", c.State, c.Step, c.Note)
	}
	if v := s.speakersData(); len(v.Waitlist) != 0 {
		t.Fatalf("still on the list: %+v", v.Waitlist)
	}
}

// The speaker answers the email with another event: a card for that event.
func TestWaitlistMoveToAnotherEvent(t *testing.T) {
	s, _, mail, sheet, now := waitWorld(t)
	waitingCard(t, s, mail, "w4")
	clickWaitlist(t, s, "w4")
	s.runSteps()
	*now = now.Add(61 * time.Minute)
	s.runSteps()
	sheet.mu.Lock()
	sheet.other = map[string][][]string{"sreday/2027-otherton-q2": {}}
	sheet.mu.Unlock()
	ask := bridge.TalkMove{Key: "k1", EventID: "sreday/2027-otherton-q2", Speaker: "Cy Placeholder", Thread: "th9", Asker: "CY@example.com"}
	for name, bad := range map[string]bridge.TalkMove{
		"a stranger":      {Key: "b1", EventID: ask.EventID, Speaker: "Cy Placeholder", Asker: "else@example.com"},
		"nobody by name":  {Key: "b2", EventID: ask.EventID, Speaker: "Who Else", Asker: "cy@example.com"},
		"the same event":  {Key: "b3", EventID: waitEvent, Speaker: "Cy Placeholder", Asker: "cy@example.com"},
		"no such event":   {Key: "b4", EventID: "sreday/none", Speaker: "Cy Placeholder", Asker: "cy@example.com"},
		"on that lineup":  {Key: "b5", EventID: "sreday/2027-fullton-q2", Speaker: "Cy Placeholder", Asker: "cy@example.com"},
		"a nameless team": {Key: "b6", EventID: ask.EventID, Speaker: "Who Else", Team: true},
	} {
		if id, err := s.ProposeMove(bad); err == nil {
			t.Errorf("%s: a card was made (%s)", name, id)
		}
	}
	id, err := s.ProposeMove(ask)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.ProposeMove(ask); again != id {
		t.Fatalf("the same ask made a second card: %s, %s", id, again)
	}
	c := cardNow(s, id)
	if c.State != tWaiting || c.EventID != ask.EventID || c.Title != "Pager duty" || c.Thread != "th9" || len(c.People) != 1 || c.People[0].Email != "cy@example.com" {
		t.Fatalf("the card: %+v", c)
	}
	v := s.speakersData()
	if len(v.Waiting) != 1 || v.Waiting[0].Event != "SREday Otherton 2027 Q2" || v.Waiting[0].Cards[0].Source != "From the waitlist" ||
		!strings.Contains(v.Waiting[0].Cards[0].Moved, "from the waitlist of SREday Testville 2027 Q1") || v.Waiting[0].Cards[0].CanWait {
		t.Fatalf("the page: %+v", v.Waiting)
	}
	if st := s.ProposalState(id); st != tWaiting {
		t.Fatalf("Snap is told %q", st)
	}
	// Once the moved talk is on its new event's website, the old card leaves
	// the list, and the mail stays Snap's to answer.
	read := len(mail.read)
	if next, _, _ := s.stepRead(&c); next != "done" {
		t.Fatalf("the last step: %s", next)
	}
	if stateOf(s, "w4") != tSkipped || len(mail.read) != read {
		t.Fatalf("the old card: %s, mails read %d -> %d", stateOf(s, "w4"), read, len(mail.read))
	}
}

// Only a new speaker who was not added yet has the button.
func TestWaitlistRefusals(t *testing.T) {
	s, _, mail, _, _ := waitWorld(t)
	id, err := s.ProposeTalk(bridge.TalkChange{Key: "t1", EventID: waitEvent, Speaker: "Old Speaker", Title: "Another Talk"})
	if err != nil {
		t.Fatal(err)
	}
	if code := clickWaitlist(t, s, id); code != 422 {
		t.Errorf("a talk change went to the waitlist: %d", code)
	}
	if code := clickWaitlist(t, s, "nobody"); code != 422 {
		t.Errorf("no such card: %d", code)
	}
	waitingCard(t, s, mail, "w5")
	s.sp.mu.Lock()
	s.talkByID("w5").People[0].Email = ""
	s.sp.mu.Unlock()
	if code := clickWaitlist(t, s, "w5"); code != 422 || stateOf(s, "w5") != tWaiting {
		t.Errorf("no address: %d, %s", code, stateOf(s, "w5"))
	}
	if len(mail.made) != 0 {
		t.Errorf("drafts: %d", len(mail.made))
	}
}
