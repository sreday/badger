package snort

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/sreday/badger/bridge"
)

// Amendments (Marek 2026-12-21: "as people ask for amendments, please do the
// necessary stuff and propose a fix directly in Snort"). A speaker writes
// "can my colleague join my talk?": Snap, reading the mail, hands the ask
// over (bridge.Lineups.ProposeCoSpeaker) and a card shows up on the Speakers
// tab with everything prepared. Nothing changes until the card is clicked.
//
// The card is a talk card with both people on it, so the rest is the usual
// road: the duo headshot (the speaker's own cut-out from the store, the new
// person's photo looked up, or asked for on the card when there is none),
// then the sheet, the push, the website and the onboarding email, which goes
// to the new person only. The one step that differs is the sheet: the
// talk's own row is changed, no row is added.
//
// The mail is Snap's: Snort does not mark it read. Snap asks for the card's
// state (ProposalState), answers the asker and closes its own card.

// amend says what a card changes on a talk that is already on the lineup.
type amend struct {
	Kind    string `json:"kind"`          // cospeaker, talk
	Speaker string `json:"speaker"`       // the row's name cell before the change
	Key     string `json:"key"`           // the asker's side's key: one ask, one card
	Was     string `json:"was,omitempty"` // talk: the title the row had when the card was made
}

// newTalk: the card replaces the talk's title and abstract (the talk's own
// fields hold the new ones); nobody is added.
func (t *talk) newTalk() bool { return t.Amend != nil && t.Amend.Kind == "talk" }

func amendID(key string) string {
	h := sha1.Sum([]byte(key))
	return "amend-" + hex.EncodeToString(h[:6])
}

// ProposeCoSpeaker makes the card (bridge.Lineups).
func (s *Server) ProposeCoSpeaker(c bridge.CoSpeaker) (string, error) {
	id := amendID(c.Key)
	s.sp.mu.Lock()
	known := s.talkByID(id) != nil
	s.sp.mu.Unlock()
	if known {
		return id, nil
	}
	ev, ok := s.event(c.EventID)
	switch {
	case !ok:
		return "", errNoEvent
	case ev.Brand == "conf42":
		return "", fmt.Errorf("Snort adds co-speakers to the in-person events only: this one is for you.")
	case !ev.Upcoming(s.now()):
		return "", fmt.Errorf("The event is over.")
	case s.sp.sheet == nil:
		return "", fmt.Errorf("Snap is not connected to Snort.")
	}
	if r := s.sp.sheet.SheetReady(); r != "" {
		return "", fmt.Errorf("%s", r)
	}
	name := plainName(strings.TrimSpace(c.Name))
	if len(strings.Fields(name)) < 2 {
		return "", fmt.Errorf("The new speaker's full name is missing: this one is for you.")
	}
	header, rows, err := s.sp.sheet.TalkRows(ev.ID)
	if err != nil {
		return "", err
	}
	nc := colIndex(header, "name")
	var row []string
	for _, r := range rows {
		names := splitNames(at(r, nc))
		for _, n := range names {
			if !sameName(n, c.Speaker) {
				continue
			}
			if len(names) > 1 {
				return "", fmt.Errorf("The talk already has more than one speaker: this one is for you.")
			}
			if row != nil {
				return "", fmt.Errorf("This speaker has more than one row on the event's tab: this one is for you.")
			}
			row = r
		}
	}
	if row == nil {
		return "", fmt.Errorf("This speaker is not on the event's tab in the sheet.")
	}
	first := person{Name: at(row, nc), Company: at(row, colIndex(header, "organization")),
		LinkedIn: at(row, colIndex(header, "linkedin")), Email: at(row, emailCol(header))}
	second := person{Name: name, Company: strings.TrimSpace(c.Company), LinkedIn: cleanLinkedIn(c.LinkedIn), Email: strings.TrimSpace(c.Email)}
	if sameName(first.Name, second.Name) {
		return "", fmt.Errorf("The new speaker is the speaker of the talk.")
	}
	t := &talk{ID: id, Thread: c.Thread, Source: "amend", EventID: ev.ID, EventName: ev.Name, Brand: ev.Brand,
		Title: at(row, colIndex(header, "title")), People: []person{first, second}, At: s.now(), Updated: s.now(),
		State: tWaiting, NamesDone: true, // the names stay as the sheet has them
		Amend: &amend{Kind: "cospeaker", Speaker: first.Name, Key: c.Key}}
	if validEmail(second.Email) {
		t.OnbOnly = []string{second.Email} // the speaker of the talk was onboarded when they were added
	}
	os.MkdirAll(s.talkDir(id), 0o700) // the cut-outs and photos land here
	s.sp.mu.Lock()
	if s.talkByID(id) == nil {
		s.sp.st.Talks = append(s.sp.st.Talks, t)
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	log.Printf("snort: speakers: a co-speaker ask from the mail is on the tab")
	s.kickSpeakers()
	return id, nil
}

// ProposalState is where the card stands (bridge.Lineups).
func (s *Server) ProposalState(id string) string {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(id); t != nil && (t.Amend != nil || t.Moved != nil) {
		return t.State
	}
	return ""
}

// amendLine is the card's one line about what the click does.
func amendLine(t *talk) string {
	if t.newTalk() {
		what := "the title"
		if t.Abstract != "" {
			what = "the title and abstract"
		}
		return fmt.Sprintf("Asked by mail: a new talk instead of “%s”. One click changes %s in the sheet and pushes the website.", t.Amend.Was, what)
	}
	if t.Amend == nil || len(t.People) < 2 {
		return ""
	}
	return fmt.Sprintf("Asked by mail: %s joins %s's talk. One click makes the headshot of the two, changes the talk's row, pushes the website and sends %s the onboarding email.",
		t.People[1].Name, t.Amend.Speaker, firstName(t.People[1].Name))
}

// stepAmendSheet changes the talk's own row: the second speaker's LinkedIn,
// email and company first, the name cell last (the row is found by it). It
// reads the row before every write and writes only what is not there yet,
// so a second run after a failure finishes the job instead of doubling it.
func (s *Server) stepAmendSheet(t *talk) (string, string, bool) {
	if len(t.People) != 2 {
		return "", "This card does not name two speakers.", true
	}
	header, rows, err := s.sp.sheet.TalkRows(t.EventID)
	if err != nil {
		return s.retry(t, err)
	}
	nc := colIndex(header, "name")
	old, joined, add := t.Amend.Speaker, joinNames(t.People), t.People[1]
	find := func(rows [][]string, name string) []string {
		for _, r := range rows {
			if at(r, nc) == name {
				return r
			}
		}
		return nil
	}
	if row := find(rows, old); row != nil {
		type change struct{ column, before, after string }
		var todo []change
		if c := colIndex(header, "linkedin2"); c >= 0 && at(row, c) == "" && add.LinkedIn != "" {
			todo = append(todo, change{"linkedin2", "", add.LinkedIn})
		}
		if c := emailCol(header); c >= 0 && add.Email != "" && !strings.Contains(strings.ToLower(at(row, c)), strings.ToLower(add.Email)) {
			after := add.Email
			if at(row, c) != "" {
				after = at(row, c) + " ; " + add.Email
			}
			todo = append(todo, change{"email", at(row, c), after})
		}
		if c := colIndex(header, "organization"); c >= 0 && add.Company != "" && !strings.Contains(strings.ToLower(at(row, c)), strings.ToLower(add.Company)) {
			after := add.Company
			if at(row, c) != "" {
				after = at(row, c) + " & " + add.Company
			}
			todo = append(todo, change{"organization", at(row, c), after})
		}
		todo = append(todo, change{"name", old, joined})
		for _, ch := range todo {
			if err := s.sp.sheet.FixTalkCell(t.EventID, old, ch.column, ch.before, ch.after); err != nil {
				return s.retry(t, err)
			}
		}
		if header, rows, err = s.sp.sheet.TalkRows(t.EventID); err != nil {
			return s.retry(t, err)
		}
	}
	row := find(rows, joined)
	if row == nil {
		return "", old + " is no longer on the event's tab in the sheet: add " + firstName(add.Name) + " to the row by hand, then Skip this card.", true
	}
	// A photo cell typed by hand still names the old file; one that follows
	// the name cell already shows the new one.
	if c := colIndex(header, "photo"); c >= 0 && at(row, c) == old+".png" {
		if err := s.sp.sheet.FixTalkCell(t.EventID, joined, "photo", old+".png", joined+".png"); err != nil {
			return s.retry(t, err)
		}
	}
	t.SheetRow = -1
	return "push", "", false
}

// --- a new talk for a speaker on the lineup -------------------------------------
//
// Marek 2026-12-23: "list in the Speakers tab actionable amendments from the
// inbox as jobs to be pushed". A speaker writes "could I change my topic?"
// with the new title and abstract: Snap hands it over (ProposeTalk) and the
// card waits. The click is Marek's yes: the title and abstract cells of the
// talk's own row change, the website is pushed, and the card is done once
// the website shows the new title. No headshot, no onboarding email.

// ProposeTalk makes the card (bridge.Lineups).
func (s *Server) ProposeTalk(c bridge.TalkChange) (string, error) {
	id := amendID(c.Key)
	s.sp.mu.Lock()
	known := s.talkByID(id) != nil
	s.sp.mu.Unlock()
	if known {
		return id, nil
	}
	ev, ok := s.event(c.EventID)
	switch {
	case !ok:
		return "", errNoEvent
	case ev.Brand == "conf42":
		return "", fmt.Errorf("Snort changes talks of the in-person events only: this one is for you.")
	case !ev.Upcoming(s.now()):
		return "", fmt.Errorf("The event is over.")
	case s.sp.sheet == nil:
		return "", fmt.Errorf("Snap is not connected to Snort.")
	}
	if r := s.sp.sheet.SheetReady(); r != "" {
		return "", fmt.Errorf("%s", r)
	}
	title, abstract := strings.Join(strings.Fields(c.Title), " "), strings.TrimSpace(c.Abstract)
	if title == "" {
		return "", fmt.Errorf("The new talk's title is missing: this one is for you.")
	}
	header, rows, err := s.sp.sheet.TalkRows(ev.ID)
	if err != nil {
		return "", err
	}
	nc, tc, ac := colIndex(header, "name"), colIndex(header, "title"), colIndex(header, "abstract")
	if tc < 0 || abstract != "" && ac < 0 {
		return "", fmt.Errorf("The event's tab has no column for the talk's title or abstract.")
	}
	var row []string
	for _, r := range rows {
		for _, n := range splitNames(at(r, nc)) {
			if !sameName(n, c.Speaker) {
				continue
			}
			if row != nil {
				return "", fmt.Errorf("This speaker has more than one row on the event's tab: this one is for you.")
			}
			row = r
		}
	}
	if row == nil {
		return "", fmt.Errorf("This speaker is not on the event's tab in the sheet.")
	}
	if at(row, tc) == title && (abstract == "" || at(row, ac) == abstract) {
		return "", fmt.Errorf("The sheet already has this title and abstract.")
	}
	var people []person
	for i, n := range splitNames(at(row, nc)) {
		p := person{Name: n}
		switch i {
		case 0:
			p.Company, p.LinkedIn = at(row, colIndex(header, "organization")), at(row, colIndex(header, "linkedin"))
		case 1:
			p.LinkedIn = at(row, colIndex(header, "linkedin2"))
		}
		people = append(people, p)
	}
	t := &talk{ID: id, Thread: c.Thread, Source: "amend", EventID: ev.ID, EventName: ev.Name, Brand: ev.Brand,
		Title: title, Abstract: abstract, People: people, At: s.now(), Updated: s.now(),
		State: tWaiting, NamesDone: true, HeadReady: true, // the headshot stays as it is
		Photo: at(row, colIndex(header, "photo")),
		Amend: &amend{Kind: "talk", Speaker: at(row, nc), Key: c.Key, Was: at(row, tc)}}
	s.sp.mu.Lock()
	if s.talkByID(id) == nil {
		s.sp.st.Talks = append(s.sp.st.Talks, t)
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	log.Printf("snort: speakers: a talk change asked by mail is on the tab")
	return id, nil
}

// stepTalkSheet writes the new title and abstract into the talk's own row.
// It reads the row first and writes only what differs, so a second run
// after a failure finishes the job.
func (s *Server) stepTalkSheet(t *talk) (string, string, bool) {
	header, rows, err := s.sp.sheet.TalkRows(t.EventID)
	if err != nil {
		return s.retry(t, err)
	}
	nc := colIndex(header, "name")
	var row []string
	for _, r := range rows {
		if at(r, nc) == t.Amend.Speaker {
			row = r
		}
	}
	if row == nil {
		return "", t.Amend.Speaker + " is no longer on the event's tab in the sheet under that name: change the talk by hand, then Skip this card.", true
	}
	for _, ch := range [][2]string{{"title", t.Title}, {"abstract", t.Abstract}} {
		c := colIndex(header, ch[0])
		if ch[1] == "" || c >= 0 && at(row, c) == ch[1] {
			continue
		}
		if c < 0 {
			return "", "The event's tab has no " + ch[0] + " column.", true
		}
		if err := s.sp.sheet.FixTalkCell(t.EventID, t.Amend.Speaker, ch[0], at(row, c), ch[1]); err != nil {
			return s.retry(t, err)
		}
	}
	t.SheetRow = -1
	return "push", "", false
}

// talkShown: the website's own lineup file has the new title on the
// speaker's row (and the new abstract, when one was asked for).
func (s *Server) talkShown(ev Event, t *talk) bool {
	if ev.URL == "" {
		return false
	}
	got, err := served(strings.TrimSuffix(ev.URL, "/")+"/talks.csv", s.now())
	if err != nil {
		return false
	}
	header, rows, err := parseCSV(got)
	if err != nil {
		return false
	}
	nc, tc, ac := colIndex(header, "name"), colIndex(header, "title"), colIndex(header, "abstract")
	flat := func(v string) string { return strings.Join(strings.Fields(v), " ") }
	for _, r := range rows {
		if at(r, nc) == t.Amend.Speaker {
			return flat(at(r, tc)) == flat(t.Title) && (t.Abstract == "" || flat(at(r, ac)) == flat(t.Abstract))
		}
	}
	return false
}
