package snort

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Invented people only. A speaker on the lineup asks by mail to bring a
// colleague: the card asks for the photo it lacks, and one click makes the
// headshot of the two, changes the talk's own row, pushes and onboards the
// new person only. The mail stays Snap's.
func TestCoSpeakerCardEndToEnd(t *testing.T) {
	s, gh, mail, sheet, raw, onb := speakerWorld(t)
	// The tab as Snap reads it: with the email column, whose header is blank.
	sheet.mu.Lock()
	sheet.header = append(sheetHeader(), "")
	row := append(sheetRow("Old Speaker", "Old", "old"), "old@example.com")
	row[5], row[7] = "Oldco", "https://www.linkedin.com/in/old-speaker"
	sheet.rows = [][]string{row}
	sheet.mu.Unlock()
	s.feed = func(ev Event) ([]string, [][]string, error) { // the feed cuts the email column
		h, rows, _ := sheet.TalkRows(ev.ID)
		var out [][]string
		for _, r := range rows {
			out = append(out, r[:len(h)-1])
		}
		return h[:len(h)-1], out, nil
	}
	raw.saved["Old Speaker"] = pngBytes(t, testPerson(900, 1100))

	ask := bridge.CoSpeaker{Key: "k1", EventID: "sreday/2027-testville-q1", Speaker: "old speaker", Thread: "th9",
		Name: "New Person", LinkedIn: "https://linkedin.com/in/new-person-1/?utm=x", Email: "new@example.com", Company: "Newco"}
	id, err := s.ProposeCoSpeaker(ask)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.ProposeCoSpeaker(ask); again != id {
		t.Fatalf("the same ask made a second card: %s, %s", id, again)
	}
	if st := s.ProposalState(id); st != tWaiting {
		t.Fatalf("state %q", st)
	}
	// No photo of the new person anywhere: the card asks for one, by name.
	s.runSteps()
	v := s.speakersData()
	if len(v.Waiting) != 1 || len(v.Waiting[0].Cards) != 1 {
		t.Fatalf("cards: %+v", v.Waiting)
	}
	c := v.Waiting[0].Cards[0]
	if c.State != tNeeds || !strings.Contains(c.Note, "New sent no photo") || !strings.Contains(c.Note, "drop one on the card") {
		t.Fatalf("the card should ask for the photo: state %s note %q", c.State, c.Note)
	}
	if c.Source != "Co-speaker" || !strings.Contains(c.Amend, "New Person joins Old Speaker's talk") || v.Waiting[0].Sure != 0 {
		t.Fatalf("card: source %q, line %q, sure %d", c.Source, c.Amend, v.Waiting[0].Sure)
	}
	if got := strings.Join(sheet.rows[0], "|"); !strings.Contains(got, "|Old Speaker|") {
		t.Fatalf("nothing may change before the click: %s", got)
	}
	// The photo turns up (here: a cut-out in the store); Try again goes on.
	raw.mu.Lock()
	raw.saved["New Person"] = pngBytes(t, testPerson(900, 1100))
	raw.mu.Unlock()
	if rec := do(t, s.Handler(), "POST", "/admin/speakers/retry", strings.NewReader("id="+url.QueryEscape(id)), "application/x-www-form-urlencoded", true); rec.Code != 200 {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body.String())
	}
	s.runSteps()
	if gh.files["sreday/sreday"]["speakers/Old Speaker & New Person.png"] == nil {
		s.sp.mu.Lock()
		tk := *s.talkByID(id)
		s.sp.mu.Unlock()
		t.Fatalf("no headshot of the two on the site: state %s step %s note %q", tk.State, tk.Step, tk.Note)
	}
	// Add all leaves it alone: a change to a talk on the lineup is its own click.
	if rec := do(t, s.Handler(), "POST", "/admin/speakers/add", strings.NewReader("event="+url.QueryEscape("sreday/2027-testville-q1")), "application/x-www-form-urlencoded", true); rec.Code != 422 {
		t.Fatalf("Add all took the card: %d", rec.Code)
	}
	if n := s.addTalks([]string{id}); n != 1 {
		t.Fatalf("added %d", n)
	}
	s.runSteps()
	s.sp.mu.Lock()
	tk := *s.talkByID(id)
	s.sp.mu.Unlock()
	if tk.Step != "sent" || tk.State != tWorking {
		t.Fatalf("after the click: state %s step %s note %q", tk.State, tk.Step, tk.Note)
	}
	sheet.mu.Lock()
	got := append([]string(nil), sheet.rows[0]...)
	n := len(sheet.rows)
	sheet.mu.Unlock()
	if n != 1 {
		t.Fatalf("a row was added: %d rows", n)
	}
	want := map[int]string{2: "Old Speaker & New Person", 5: "Oldco & Newco", 6: "Old Speaker & New Person.png",
		7: "https://www.linkedin.com/in/old-speaker", 8: "https://www.linkedin.com/in/new-person-1", 15: "old@example.com ; new@example.com"}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("column %d is %q, want %q", i, got[i], w)
		}
	}
	site := gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"]
	if !bytes.Contains(site, []byte("Old Speaker & New Person")) || bytes.Contains(site, []byte("example.com")) {
		t.Fatal("the website's lineup: the two names must be there, no address")
	}
	if *onb != 1 {
		t.Fatalf("onboarding scheduled %d times", *onb)
	}
	// The onboarding goes to the new person only; the mail is not Snort's to mark.
	later := s.now().Add(2 * time.Hour)
	s.now = func() time.Time { return later }
	mail.draft = true
	s.runSteps()
	s.runSteps()
	if len(mail.sends) != 1 {
		t.Fatalf("onboarding sent %d times", len(mail.sends))
	}
	if st := s.ProposalState(id); st != tDone {
		t.Fatalf("state %q", st)
	}
	if len(mail.read) != 0 {
		t.Fatalf("Snort marked the asker's mail read: %v", mail.read)
	}
	s.sp.mu.Lock()
	only := append([]string(nil), s.talkByID(id).OnbOnly...)
	s.sp.mu.Unlock()
	if len(only) != 1 || only[0] != "new@example.com" {
		t.Fatalf("onboarding went to %v", only)
	}
}

func TestCoSpeakerCardRefusals(t *testing.T) {
	s, _, _, sheet, _, _ := speakerWorld(t)
	sheet.mu.Lock()
	sheet.rows = append(sheet.rows, sheetRow("Ann One & Bo Two", "Pair", "pair"))
	sheet.mu.Unlock()
	for name, c := range map[string]bridge.CoSpeaker{
		"no such event":  {Key: "a", EventID: "sreday/none", Speaker: "Old Speaker", Name: "New Person"},
		"not on the tab": {Key: "b", EventID: "sreday/2027-testville-q1", Speaker: "Who Else", Name: "New Person"},
		"already a duo":  {Key: "c", EventID: "sreday/2027-testville-q1", Speaker: "Ann One", Name: "New Person"},
		"one word":       {Key: "d", EventID: "sreday/2027-testville-q1", Speaker: "Old Speaker", Name: "New"},
		"themself":       {Key: "e", EventID: "sreday/2027-testville-q1", Speaker: "Old Speaker", Name: "Old Speaker"},
	} {
		if id, err := s.ProposeCoSpeaker(c); err == nil {
			t.Errorf("%s: a card was made (%s)", name, id)
		}
	}
	if v := s.speakersData(); len(v.Waiting) != 0 {
		t.Fatalf("cards: %+v", v.Waiting)
	}
	if st := s.ProposalState("amend-nothing"); st != "" {
		t.Fatalf("state of no card: %q", st)
	}
}

// A speaker on the lineup asks by mail for another talk: the card waits,
// nothing changes before the click, and the click changes the title and the
// abstract of the talk's own row, pushes, and is done once the website shows
// the new title. No headshot work, no onboarding email, no mail marked.
func TestTalkChangeCardEndToEnd(t *testing.T) {
	s, gh, mail, sheet, _, onb := speakerWorld(t)
	ask := bridge.TalkChange{Key: "t1", EventID: "sreday/2027-testville-q1", Speaker: "old speaker", Thread: "th7",
		Title: "A  Whole New Talk", Abstract: "What we learned.\nAnd what we would do again."}
	id, err := s.ProposeTalk(ask)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.ProposeTalk(ask); again != id {
		t.Fatalf("the same ask made a second card: %s, %s", id, again)
	}
	s.runSteps()
	s.dropListed() // the speaker is on the lineup: the card must stay
	v := s.speakersData()
	if len(v.Waiting) != 1 || len(v.Waiting[0].Cards) != 1 {
		t.Fatalf("cards: %+v", v.Waiting)
	}
	c := v.Waiting[0].Cards[0]
	if c.State != tWaiting || c.Kind != "talk" || c.Source != "Talk change" || c.Title != "A Whole New Talk" ||
		!strings.Contains(c.Amend, "instead of \u201cOld\u201d") || !strings.Contains(c.Abstract, "would do again") || c.Ready != "" || len(c.Steps) != 2 {
		t.Fatalf("card: %+v", c)
	}
	if v.Waiting[0].Sure != 0 || c.Twins != 0 {
		t.Fatalf("Add all must leave it alone: sure %d, twins %d", v.Waiting[0].Sure, c.Twins)
	}
	if got := sheet.rows[0][11]; got != "Old" {
		t.Fatalf("nothing may change before the click: title %q", got)
	}
	if rec := do(t, s.Handler(), "POST", "/admin/speakers/add", strings.NewReader("id="+url.QueryEscape(id)), "application/x-www-form-urlencoded", true); rec.Code != 200 {
		t.Fatalf("the click: %d %s", rec.Code, rec.Body.String())
	}
	s.runSteps()
	sheet.mu.Lock()
	got, n := append([]string(nil), sheet.rows[0]...), len(sheet.rows)
	sheet.mu.Unlock()
	if n != 1 || got[2] != "Old Speaker" || got[11] != "A Whole New Talk" || got[12] != "What we learned.\nAnd what we would do again." || got[6] != "Old Speaker.png" {
		t.Fatalf("the row after the click (%d rows): %q", n, got)
	}
	site := gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"]
	if !bytes.Contains(site, []byte("A Whole New Talk")) || bytes.Contains(site, []byte(",Old,")) {
		t.Fatalf("the website's lineup does not have the new talk: %s", site)
	}
	if st := s.ProposalState(id); st != tDone {
		s.sp.mu.Lock()
		tk := *s.talkByID(id)
		s.sp.mu.Unlock()
		t.Fatalf("state %q step %q note %q", st, tk.Step, tk.Note)
	}
	if *onb != 0 || len(mail.sends) != 0 || len(mail.read) != 0 {
		t.Fatalf("a talk change sends and marks nothing: onboarding %d, sends %d, read %v", *onb, len(mail.sends), mail.read)
	}
	if v := s.speakersData(); len(v.Waiting) != 0 || len(v.Added) != 1 || v.Added[0].Kind != "talk" {
		t.Fatalf("after: waiting %d, added %+v", len(v.Waiting), v.Added)
	}
}

func TestTalkChangeCardRefusals(t *testing.T) {
	s, _, _, sheet, _, _ := speakerWorld(t)
	sheet.mu.Lock()
	sheet.rows = append(sheet.rows, sheetRow("Twice Listed", "One", "one"), sheetRow("Twice Listed", "Two", "two"))
	sheet.mu.Unlock()
	for name, c := range map[string]bridge.TalkChange{
		"no such event":  {Key: "a", EventID: "sreday/none", Speaker: "Old Speaker", Title: "New"},
		"not on the tab": {Key: "b", EventID: "sreday/2027-testville-q1", Speaker: "Who Else", Title: "New"},
		"no title":       {Key: "c", EventID: "sreday/2027-testville-q1", Speaker: "Old Speaker", Abstract: "only this"},
		"two rows":       {Key: "d", EventID: "sreday/2027-testville-q1", Speaker: "Twice Listed", Title: "New"},
		"the same talk":  {Key: "e", EventID: "sreday/2027-testville-q1", Speaker: "Old Speaker", Title: "Old", Abstract: "old"},
	} {
		if id, err := s.ProposeTalk(c); err == nil {
			t.Errorf("%s: a card was made (%s)", name, id)
		}
	}
	if v := s.speakersData(); len(v.Waiting) != 0 {
		t.Fatalf("cards: %+v", v.Waiting)
	}
}
