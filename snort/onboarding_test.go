package snort

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Invented people only.

// addedCard: a speaker whose headshot is ready, added to the website; the
// steps run until the onboarding draft is scheduled (step "sent").
func addedCard(t *testing.T, s *Server, mail *fakeMail, id string) {
	t.Helper()
	waitingCard(t, s, mail, id)
	s.sp.mu.Lock()
	s.talkByID(id).HeadReady = true
	s.sp.mu.Unlock()
	s.addTalks([]string{id})
	s.runSteps()
	if c := cardNow(s, id); c.Step != "sent" || c.OnbDue.IsZero() || c.OnbAsked.IsZero() {
		t.Fatalf("not scheduled: %s %s %q", c.State, c.Step, c.Note)
	}
}

func cardNow(s *Server, id string) talk {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(id); t != nil {
		return *t
	}
	return talk{}
}

// restartFrom is the server coming back with the state a moment's
// speakers.json held: same world, same mailbox, new process.
func restartFrom(t *testing.T, s *Server, speakersJSON []byte) *Server {
	t.Helper()
	cfg := s.cfg
	cfg.DataDir = t.TempDir()
	dir := filepath.Join(cfg.DataDir, "snort")
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, "speakers.json"), speakersJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s2.now, s2.gh, s2.feed = s.now, s.gh, s.feed
	s2.events = s.events
	s2.SetSpeakerTools(s.sp.mail, s.sp.sheet, s.sp.raw)
	return s2
}

// At the due time Snort sends the waiting draft itself, once, and writes
// the sent message's id on the card. Nothing before the due time, nothing
// on a second pass. (2026-12-03: the form's timer never ran; the mail went
// out 3.5 hours late.)
func TestOnboardingSentBySnortAtTheDueTime(t *testing.T) {
	s, _, mail, _, _, onb := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	addedCard(t, s, mail, "m60")
	mail.draft = true // the form left its draft

	now = now.Add(59 * time.Minute)
	s.runSteps()
	if len(mail.sends) != 0 {
		t.Fatal("sent before the due time")
	}
	now = now.Add(time.Minute) // due
	s.runSteps()
	if len(mail.sends) != 1 {
		t.Fatalf("at the due time Snort sent %d mails", len(mail.sends))
	}
	c := cardNow(s, "m60")
	if c.OnbMsg != "sent-1" || c.OnbDraft != "draft-1" || !c.OnbPushed || c.OnbSentAt.IsZero() || c.State != tDone {
		t.Fatalf("card: msg %q draft %q state %s step %s", c.OnbMsg, c.OnbDraft, c.State, c.Step)
	}
	for i := 0; i < 3; i++ {
		s.runSteps()
	}
	if len(mail.sends) != 1 || *onb != 1 {
		t.Fatalf("later passes: %d mails, the form asked %d times", len(mail.sends), *onb)
	}
}

// The server dies after Gmail sent the draft and before the card was saved.
// The disk of that moment says "Snort set out to send this draft"; the new
// process finds the draft gone and the mail in Sent, writes its id down and
// sends nothing.
func TestOnboardingRestartBetweenSentAndSaved(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	logs := captureLog(t)
	now := s.now()
	s.now = func() time.Time { return now }
	addedCard(t, s, mail, "m61")
	mail.draft = true
	var atSend []byte
	mail.afterSend = func() { atSend, _ = os.ReadFile(s.speakersPath()) } // what a crash right here leaves behind
	now = now.Add(time.Hour)
	s.runSteps()
	if len(mail.sends) != 1 || atSend == nil {
		t.Fatalf("%d mails sent", len(mail.sends))
	}
	if !strings.Contains(string(atSend), `"onb_draft": "draft-1"`) || strings.Contains(string(atSend), `"onb_msg"`) {
		t.Fatal("the disk at the moment of the send must hold the draft's id and no sent id yet")
	}

	s2 := restartFrom(t, s, atSend)
	mail.afterSend = nil
	for i := 0; i < 3; i++ {
		s2.runSteps()
	}
	if len(mail.sends) != 1 {
		t.Fatalf("after the restart Snort sent again: %d mails", len(mail.sends))
	}
	if c := cardNow(s2, "m61"); c.OnbMsg != "sent-1" || c.State != tDone {
		t.Fatalf("card after the restart: msg %q state %s step %s note %q", c.OnbMsg, c.State, c.Step, c.Note)
	}
	if !strings.Contains(logs.String(), "found in Sent, not sent again") {
		t.Fatal("no log line for the mail found after the restart")
	}
}

// The server dies after the form made the draft and before the card knew.
// The new process finds the draft waiting and does not ask the form for a
// second one (two drafts would be two mails).
func TestOnboardingRestartBetweenAskedAndSaved(t *testing.T) {
	s, _, mail, _, _, onb := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	waitingCard(t, s, mail, "m62")
	s.sp.mu.Lock()
	tk := s.talkByID("m62")
	tk.HeadReady, tk.State, tk.Step = true, tWorking, "onboarding"
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	// The step up to the form's answer, then the crash: OnbAsked is on disk, OnbDue is not.
	cp := cardNow(s, "m62")
	s.persist(&cp, func(t *talk) { t.OnbAsked = s.now() })
	disk, _ := os.ReadFile(s.speakersPath())
	if !strings.Contains(string(disk), `"onb_asked": "2026-`) || !strings.Contains(string(disk), `"onb_due": "0001-01-01T00:00:00Z"`) {
		t.Fatal("the disk must say the form was asked")
	}
	mail.draft = true // the form did make it

	s2 := restartFrom(t, s, disk)
	s2.runSteps()
	if *onb != 0 {
		t.Fatalf("the form was asked again after the restart (%d)", *onb)
	}
	c := cardNow(s2, "m62")
	if c.Step != "sent" || !c.OnbDue.Equal(c.OnbAsked.Add(onboardingDelay)) {
		t.Fatalf("card: step %s due %v", c.Step, c.OnbDue)
	}
	now = now.Add(time.Hour)
	s2.runSteps()
	if len(mail.sends) != 1 {
		t.Fatalf("%d mails", len(mail.sends))
	}
}

// Should the form's own timer still send the draft first, Snort finds no
// draft, sends nothing and takes the mail in Sent as the fact.
func TestOnboardingTheFormWasFirst(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	addedCard(t, s, mail, "m63")
	mail.sent = true // gone from Drafts, in Sent
	now = now.Add(time.Hour)
	s.runSteps()
	if c := cardNow(s, "m63"); len(mail.sends) != 0 || c.OnbMsg != "sent-by-the-form" || c.OnbPushed || c.State != tDone {
		t.Fatalf("sends %d, msg %q, state %s", len(mail.sends), c.OnbMsg, c.State)
	}
}

// A mail in Sent that another card already counts as its own is not this
// card's: the same speaker onboarded for two events on one day.
func TestOnboardingSentMailBelongsToOneCard(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	addedCard(t, s, mail, "m64")
	s.sp.mu.Lock()
	other := *s.talkByID("m64")
	other.ID, other.State, other.Step, other.OnbMsg = "m65", tDone, "", "sent-by-the-form"
	s.sp.st.Talks = append(s.sp.st.Talks, &other)
	s.sp.mu.Unlock()
	mail.sent = true // one onboarding mail to this speaker in Sent: the other card's
	now = now.Add(time.Hour)
	s.runSteps()
	if c := cardNow(s, "m64"); c.OnbMsg != "" || c.State != tWorking || c.Step != "sent" {
		t.Fatalf("took another card's mail: msg %q state %s", c.OnbMsg, c.State)
	}
}

// Snap may not send mail (the Gmail right is missing): the card says so at
// the due time, not after 48 hours, and sends once the right is there.
func TestOnboardingSaysWhenSnapMayNotSend(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	addedCard(t, s, mail, "m66")
	mail.draft = true
	mail.findErr = errors.New("Reconnect Google in Snap and allow sending mail.")
	now = now.Add(time.Hour)
	s.runSteps()
	if c := cardNow(s, "m66"); !strings.Contains(c.Note, "Reconnect Google in Snap") || len(mail.sends) != 0 {
		t.Fatalf("note %q", c.Note)
	}
	mail.findErr = nil
	s.runSteps()
	if len(mail.sends) != 1 {
		t.Fatalf("%d mails once the right is there", len(mail.sends))
	}
}

// A send that fails sends nothing and is tried again; it still goes out once.
func TestOnboardingSendFailsThenWorks(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	addedCard(t, s, mail, "m67")
	mail.draft = true
	mail.sendErr = errors.New("Gmail did not answer")
	now = now.Add(time.Hour)
	s.runSteps()
	s.runSteps()
	if len(mail.sends) != 0 || cardNow(s, "m67").OnbMsg != "" {
		t.Fatal("a failed send counted as sent")
	}
	mail.sendErr = nil
	s.runSteps()
	s.runSteps()
	if c := cardNow(s, "m67"); len(mail.sends) != 1 || c.OnbMsg != "sent-1" {
		t.Fatalf("%d mails, msg %q", len(mail.sends), c.OnbMsg)
	}
}

// The onboarding was sent from the site's page by hand before Add: Snort
// finds it in Sent (that event, the speaker in Bcc), asks the form for no
// second one and finishes the card. (2026-12-08: a fast-track speaker had
// it a day before Add.)
func TestOnboardingSentByHandBeforeAdd(t *testing.T) {
	s, _, mail, _, _, onb := speakerWorld(t)
	waitingCard(t, s, mail, "m66")
	s.sp.mu.Lock()
	tk := s.talkByID("m66")
	tk.HeadReady = true
	evName := tk.EventName
	s.sp.mu.Unlock()
	mail.byHand = "sent-from-the-page"
	s.addTalks([]string{"m66"})
	s.runSteps()
	s.runSteps()
	c := cardNow(s, "m66")
	if *onb != 0 || len(mail.sends) != 0 || c.OnbMsg != "sent-from-the-page" || !c.OnbAsked.IsZero() || c.State != tDone {
		t.Fatalf("form asked %d, sends %d, msg %q, state %s step %s note %q", *onb, len(mail.sends), c.OnbMsg, c.State, c.Step, c.Note)
	}
	if q := mail.byHandQ; !strings.Contains(q, `subject:"`+evName+`"`) || !strings.Contains(q, "bcc:") || !strings.Contains(q, "in:sent") {
		t.Fatalf("query: %s", q)
	}
}

// Nothing sent by hand: the form is asked as before.
func TestOnboardingNoneByHandAsksTheForm(t *testing.T) {
	s, _, mail, _, _, onb := speakerWorld(t)
	addedCard(t, s, mail, "m67")
	if *onb != 1 {
		t.Fatalf("form asked %d times", *onb)
	}
}
