package snort

import (
	"strings"
	"testing"

	"github.com/sreday/badger/bridge"
)

// Invented people and events only.

func cfpMail(s *Server, id, title string) bridge.SpeakerMessage {
	return bridge.SpeakerMessage{ID: id, ThreadID: "th-" + id, Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1",
		Text: strings.ReplaceAll(cfpText, "Pager duty", title), At: s.now()}
}

func talkOf(s *Server, id string) talk {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	return *s.talkByID(id)
}

// One speaker, two talks at one event: two cards, each says so, Add all
// leaves them alone. Adding one sets the other aside and marks its mail
// read; the added one keeps its unread mark until it is onboarded.
func TestTwoTalksOneIsPicked(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.msgs = []bridge.SpeakerMessage{cfpMail(s, "m1", "Pager duty"), cfpMail(s, "m2", "Quiet nights")}
	s.intake(true)
	v := s.speakersData()
	if len(v.Waiting) != 1 || len(v.Waiting[0].Cards) != 2 {
		t.Fatalf("two talks should be two cards: %+v", v.Waiting)
	}
	if g := v.Waiting[0]; g.Cards[0].Twins != 1 || g.Cards[1].Twins != 1 || g.Sure != 0 {
		t.Fatalf("cards should point at each other: twins %d %d, sure %d", g.Cards[0].Twins, g.Cards[1].Twins, g.Sure)
	}
	if n := s.addTalks([]string{"m2"}); n != 1 {
		t.Fatalf("added %d", n)
	}
	s.runSteps()
	if a := talkOf(s, "m1"); a.State != tSkipped || !a.Passed || a.ReadAt.IsZero() {
		t.Fatalf("the other talk: state %s passed %v read %v", a.State, a.Passed, a.ReadAt)
	}
	if b := talkOf(s, "m2"); b.State == tSkipped || b.State == tWaiting {
		t.Fatalf("the picked talk: state %s", b.State)
	}
	if len(mail.read) != 1 || mail.read[0] != "th-m1" {
		t.Fatalf("read: %v", mail.read)
	}
	s.runSteps()
	if len(mail.read) != 1 {
		t.Fatalf("marked read twice: %v", mail.read)
	}
	if v := s.speakersData(); len(v.Waiting) != 1 || len(v.Waiting[0].Cards) != 1 {
		t.Fatalf("the talk set aside is still on the tab: %+v", v.Waiting)
	}
}

// A solo talk and a duo talk that share a speaker are two talks: both stay,
// both can be added.
func TestSoloAndDuoStaySeparate(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	solo := strings.Split(ftText, "---------- Co-speaker")[0]
	mail.msgs = []bridge.SpeakerMessage{
		{ID: "m1", ThreadID: "th-m1", Subject: "Ada Example - Fast Track - SREday Testville 2027 Q1", Text: strings.Replace(solo, "Error budgets", "Solo budgets", 1), At: s.now()},
		{ID: "m2", ThreadID: "th-m2", Subject: "Ada Example & Ben Sample - Fast Track - SREday Testville 2027 Q1", Text: ftText, At: s.now()}}
	s.intake(true)
	v := s.speakersData()
	if len(v.Waiting) != 1 || len(v.Waiting[0].Cards) != 2 || v.Waiting[0].Cards[0].Twins != 0 || v.Waiting[0].Sure != 2 {
		t.Fatalf("solo + duo: %+v", v.Waiting)
	}
	s.addTalks([]string{"m1"})
	if b := talkOf(s, "m2"); b.State != tWaiting {
		t.Fatalf("the duo was touched: %s", b.State)
	}
}

// cfp.ninja: a second confirmed proposal of the same speaker is its own
// card, and each confirmation mail finds the card with its title.
func TestCFPSecondTalkGetsItsOwnCard(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	a := fakeConfirmation(s)
	b := fakeConfirmation(s)
	b.ID, b.Title = 4243, "Quiet nights"
	list := []cfpConfirmed{a, b}
	fakeCFP(t, &list)
	s.cfpIntake()
	s.cfpIntake()
	if n := len(talksOf(s, "SREday Testville 2027 Q1")); n != 2 {
		t.Fatalf("%d cards for two proposals", n)
	}
	mail.msgs = []bridge.SpeakerMessage{cfpMail(s, "m2", "Quiet nights"), cfpMail(s, "m1", "Pager duty")}
	s.intake(true)
	if n := len(talksOf(s, "SREday Testville 2027 Q1")); n != 2 {
		t.Fatalf("the mails made cards: %d", n)
	}
	if x, y := talkOf(s, "cfp-4242"), talkOf(s, "cfp-4243"); x.Thread != "th-m1" || y.Thread != "th-m2" {
		t.Fatalf("threads: %q %q", x.Thread, y.Thread)
	}
}
