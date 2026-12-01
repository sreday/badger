package snoop

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// noShowCall: Jane never joins; Mark talks to the empty call for two minutes.
func noShowCall(now time.Time) Call {
	at := now.Add(-2 * time.Hour)
	return Call{ID: "ns", Title: "Jane and Mark", Start: at, End: at.Add(30 * time.Minute), EventID: "e9", Calendly: true,
		CalendlyAnswers: map[string]string{"looking to sponsor, or host an event?": "Host"},
		Attendees:       []Attendee{{Name: "Jane Doe", Email: "jane@acme.com"}, {Email: "mark@sreday.com"}},
		ClaudeRead:      "h1", ClaudeAt: at.Add(40 * time.Minute), TranscriptDone: true,
		APILines: []Line{
			{At: at, Speaker: "Mark Pawlikowski", Text: "Mic check."},
			{At: at.Add(5 * time.Minute), Speaker: "Mark Pawlikowski", Text: "Hello Jane, I see something held you back, we can reschedule."},
			{At: at.Add(6 * time.Minute), Speaker: "Mark Pawlikowski", Text: "The idea is a workshop where attendees try the free account during the event."},
			{At: at.Add(7 * time.Minute), Speaker: "Mark Pawlikowski", Text: "Happy to meet another time, let's keep in touch, thank you."},
		}}
}

func TestNoShowTalk(t *testing.T) {
	now := time.Now()
	c := noShowCall(now)
	if !c.NoShowTalk(now, 1) {
		t.Fatal("two minutes of Mark alone: a message to send")
	}
	if c.NoShowTalk(now, 0) {
		t.Error("no outside guest: nobody to write to")
	}
	if c.NoShowTalk(c.End.Add(-time.Minute), 1) {
		t.Error("the slot isn't over: they may still come")
	}
	short := noShowCall(now)
	short.APILines = short.APILines[:2]
	if short.NoShowTalk(now, 1) {
		t.Error("one sentence: under a minute of talk")
	}
	two := noShowCall(now)
	two.APILines = append(two.APILines, Line{At: two.Start.Add(8 * time.Minute), Speaker: "Jane Doe", Text: "Sorry, I am here now, let's talk."})
	if two.NoShowTalk(now, 1) {
		t.Error("a second voice: the call happened")
	}
	adhoc := noShowCall(now)
	adhoc.EventID = ""
	if adhoc.NoShowTalk(now, 1) {
		t.Error("no calendar event: no guest who missed it")
	}
}

func TestNoShowAsksSnapOnce(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	mail := &fakeMail{}
	s.SetMail(mail)
	c := noShowCall(now)
	s.store.Update(c.ID, func(x *Call) { *x = c })
	unread := noShowCall(now)
	unread.ID, unread.ClaudeRead, unread.Title = "unread", "", "Unread call"
	s.store.Update(unread.ID, func(x *Call) { *x = unread })
	old := noShowCall(now.Add(-3 * 24 * time.Hour))
	old.ID, old.Title = "old", "Old call" // other titles: not one recurring meeting
	s.store.Update(old.ID, func(x *Call) { *x = old })

	s.noShowTick(now)
	s.noShowTick(now.Add(time.Hour))
	if len(mail.asked) != 1 {
		t.Fatalf("asked %d times, want once (only the fresh, read call)", len(mail.asked))
	}
	r := mail.asked[0]
	if r.AutoSend != noShowSend || r.Sponsor || r.Words == "" || !strings.Contains(r.Words, "workshop") {
		t.Errorf("request: %+v", r)
	}
	if strings.Contains(r.Words, "Mic check") {
		t.Error("waiting lines aren't part of the message")
	}
	if len(r.People) != 1 || r.People[0].Email != "jane@acme.com" {
		t.Errorf("people: %+v", r.People)
	}

	// The tile shows the send time, then settles when the email went out.
	mail.state["ref1"] = bridge.DraftState{Status: "ready", Subject: "Sorry we missed each other", SendAt: now.Add(2 * time.Hour)}
	s.snapTick()
	got, _ := s.store.Get("ns")
	if tr := traceFor(got, noShowKey); tr == nil || tr.SendAt.IsZero() {
		t.Fatalf("trace: %+v", tr)
	}
	open, _ := s.openActions(now)
	found := false
	for _, a := range open {
		found = found || a.Call.ID == "ns" && a.Missed
	}
	if !found {
		t.Error("the no-show tile is on Needs attention")
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.SetBasicAuth("", "pw")
	s.Handler().ServeHTTP(w, req)
	if b := w.Body.String(); !strings.Contains(b, "Automated sends") || !strings.Contains(b, "Sorry we missed each other") {
		t.Error("the Automated sends menu lists the email")
	}
	if !strings.Contains(w.Body.String(), "Sends itself at") {
		t.Error("the tile says when it goes out")
	}
	mail.state["ref1"] = bridge.DraftState{Status: "sent", At: now}
	s.snapTick()
	got, _ = s.store.Get("ns")
	if !got.Resolved {
		t.Error("sent: the call is followed up")
	}
}

func TestNoShowSponsorFlag(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	mail := &fakeMail{}
	s.SetMail(mail)
	c := noShowCall(now)
	c.CalendlyAnswers = map[string]string{"looking to sponsor, or host an event?": "Sponsor"}
	s.store.Update(c.ID, func(x *Call) { *x = c })
	s.noShowTick(now)
	if len(mail.asked) != 1 || !mail.asked[0].Sponsor {
		t.Fatalf("a sponsor's call is flagged so it stays a draft: %+v", mail.asked)
	}
}

func TestNoShowNotAfterMarkWrote(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	mail := &fakeMail{}
	s.SetMail(mail)
	c := noShowCall(now)
	c.MailedAt = now.Add(-30 * time.Minute)
	s.store.Update(c.ID, func(x *Call) { *x = c })
	s.noShowTick(now)
	if len(mail.asked) != 0 {
		t.Error("Mark already emailed them: nothing to draft")
	}
}

// A no-show email never goes to someone who was there: a label carrying a
// guest's name, or a guest who is a Mark too, rules the call out.
func TestNoShowGuestChecks(t *testing.T) {
	jane := bridge.Person{Name: "Jane Doe", Email: "jane@acme.example"}
	bob := bridge.Person{Email: "bob.stone@acme.example"}
	if !speakerIsGuest("Jane Doe", []bridge.Person{jane}) || !speakerIsGuest("Stone", []bridge.Person{bob}) {
		t.Fatal("a guest's own label not recognised")
	}
	if speakerIsGuest("Mark Pawlikowski", []bridge.Person{jane, bob}) {
		t.Fatal("Mark's label taken for a guest")
	}
	if !mineStep.MatchString(guestName(bridge.Person{Name: "Mark Smith", Email: "mark@acme.example"})) {
		t.Fatal("a guest called Mark not caught")
	}
}
