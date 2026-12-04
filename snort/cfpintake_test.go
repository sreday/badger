package snort

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Invented people only.
func fakeConfirmation(s *Server) cfpConfirmed {
	photo := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("a jpeg"))
	return cfpConfirmed{ID: 4242, Title: "Pager duty", Abstract: "All about pagers.", At: s.now().Add(-time.Minute), Event: "SREday Testville 2027 Q1",
		Speakers: []cfpSpeaker{{Name: "Cy Placeholder", Email: "cy@example.com", Company: "Hooli", LinkedIn: "https://linkedin.com/in/cy", Primary: true, Photo: photo}}}
}

func confirmedMail(s *Server, id string) bridge.SpeakerMessage {
	return bridge.SpeakerMessage{ID: id, ThreadID: "th-" + id, Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}
}

func talksOf(s *Server, event string) []*talk {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	var out []*talk
	for _, t := range s.sp.st.Talks {
		if t.EventName == event {
			out = append(out, t)
		}
	}
	return out
}

// cfp.ninja first: the card comes from the database with the photo, the
// mail only gives it its thread.
func TestCFPIntakeDatabaseFirst(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	old := cfpConfirmations
	defer func() { cfpConfirmations = old }()
	cfpConfirmations = func(time.Time) ([]cfpConfirmed, error) { return []cfpConfirmed{fakeConfirmation(s)}, nil }

	s.cfpIntake()
	s.cfpIntake() // a second read adds nothing
	list := talksOf(s, "SREday Testville 2027 Q1")
	if len(list) != 1 || list[0].ID != "cfp-4242" || list[0].Thread != "" {
		t.Fatalf("cards: %d", len(list))
	}
	if b, err := os.ReadFile(filepath.Join(s.talkDir("cfp-4242"), "original-0")); err != nil || string(b) != "a jpeg" {
		t.Fatal("the photo from cfp.ninja is not on the card")
	}

	mail.files["att1"] = []byte("mail photo")
	mail.msgs = []bridge.SpeakerMessage{confirmedMail(s, "m9")}
	s.intake(true)
	list = talksOf(s, "SREday Testville 2027 Q1")
	if len(list) != 1 {
		t.Fatalf("the mail made a second card: %d", len(list))
	}
	if list[0].Thread != "th-m9" || !list[0].MailSeen {
		t.Fatalf("the mail did not double-check the card: thread %q", list[0].Thread)
	}
}

// The mail first (the database could not be read): its card stays the only one.
func TestCFPIntakeMailFirst(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	old := cfpConfirmations
	defer func() { cfpConfirmations = old }()
	mail.files["att1"] = []byte("mail photo")
	mail.msgs = []bridge.SpeakerMessage{confirmedMail(s, "m8")}
	s.intake(true)
	cfpConfirmations = func(time.Time) ([]cfpConfirmed, error) { return []cfpConfirmed{fakeConfirmation(s)}, nil }
	s.cfpIntake()
	list := talksOf(s, "SREday Testville 2027 Q1")
	if len(list) != 1 || list[0].ID != "m8" {
		t.Fatalf("cards: %d", len(list))
	}
}

// A finished cfp.ninja card is marked read when its mail comes later.
func TestCFPMailAfterDone(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	old := cfpConfirmations
	defer func() { cfpConfirmations = old }()
	cfpConfirmations = func(time.Time) ([]cfpConfirmed, error) { return []cfpConfirmed{fakeConfirmation(s)}, nil }
	s.cfpIntake()
	s.sp.mu.Lock()
	tk := s.talkByID("cfp-4242")
	next, _, _ := s.stepRead(tk)
	tk.State = tDone
	s.sp.mu.Unlock()
	if next != "done" {
		t.Fatalf("a card without its mail must still finish: %q", next)
	}
	mail.msgs = []bridge.SpeakerMessage{confirmedMail(s, "m10")}
	s.intake(true)
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	marked := false
	for _, th := range mail.read {
		marked = marked || th == "th-m10"
	}
	if s.talkByID("cfp-4242").ReadAt.IsZero() || !marked {
		t.Fatal("the late mail was not marked read")
	}
}

// A card Marek skipped is not brought back by the database.
func TestCFPSkippedStaysSkipped(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	old := cfpConfirmations
	defer func() { cfpConfirmations = old }()
	mail.files["att1"] = []byte("mail photo")
	mail.msgs = []bridge.SpeakerMessage{confirmedMail(s, "m11")}
	s.intake(true)
	s.sp.mu.Lock()
	s.talkByID("m11").State = tSkipped
	s.sp.mu.Unlock()
	cfpConfirmations = func(time.Time) ([]cfpConfirmed, error) { return []cfpConfirmed{fakeConfirmation(s)}, nil }
	s.cfpIntake()
	if n := len(talksOf(s, "SREday Testville 2027 Q1")); n != 1 {
		t.Fatalf("cards: %d", n)
	}
}

// The "Confirmed" mail lands while the card's headshot step is running (the
// step works on a copy for seconds to minutes): the thread it gives the card
// must survive the step's write-back. It was wiped, and the mail, already
// seen, never came again.
func TestCFPMailDuringAStepKeepsItsThread(t *testing.T) {
	s, _, mail, _, raw, _ := speakerWorld(t)
	old := cfpConfirmations
	defer func() { cfpConfirmations = old }()
	cfpConfirmations = func(time.Time) ([]cfpConfirmed, error) { return []cfpConfirmed{fakeConfirmation(s)}, nil }
	s.cfpIntake()
	mail.files["att1"] = []byte("mail photo")
	mail.msgs = []bridge.SpeakerMessage{confirmedMail(s, "m12")}
	once := false
	raw.onFind = func() {
		if !once {
			once = true
			s.intake(true)
		}
	}
	s.earlyHeadshot("cfp-4242")
	if !once {
		t.Fatal("the step never reached the middle")
	}
	list := talksOf(s, "SREday Testville 2027 Q1")
	if len(list) != 1 || list[0].Thread != "th-m12" || !list[0].MailSeen {
		t.Fatalf("the step wiped the mail's thread: %d cards, thread %q", len(list), list[0].Thread)
	}
}

// A card that lost its thread before the fix gets it back from the mail
// Snort has already seen, at the next sweep.
func TestCFPCardWithoutThreadMendsItself(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	old := cfpConfirmations
	defer func() { cfpConfirmations = old }()
	cfpConfirmations = func(time.Time) ([]cfpConfirmed, error) { return []cfpConfirmed{fakeConfirmation(s)}, nil }
	s.cfpIntake()
	mail.msgs = []bridge.SpeakerMessage{confirmedMail(s, "m13")}
	s.sp.mu.Lock()
	s.sp.st.Seen["m13"] = true // looked at, thread lost
	s.sp.mu.Unlock()
	s.intake(true)
	if list := talksOf(s, "SREday Testville 2027 Q1"); len(list) != 1 || list[0].Thread != "th-m13" {
		t.Fatalf("the card did not get its thread back")
	}
}
