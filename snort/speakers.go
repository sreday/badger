package snort

import (
	"bytes"
	"errors"
	"fmt"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/sreday/badger/bridge"
	"github.com/sreday/badger/pkg/picjob"
	"github.com/sreday/badger/web"
)

// The Speakers tab (Marek 2026-11-30): speakers who sent a fast track or
// confirmed on cfp.ninja show up here within a minute; "Add to the website"
// (or "Add all") runs the rest:
//
//  1. headshot: an existing one is reused (any of the four sites, or the
//     raw store on Drive); otherwise the Claude routine edits the photo
//     with ElevenLabs (two creations), Snort cleans the edge and puts both
//     on the circle, Claude picks the better one (or Needs you). The raw
//     cut-out goes to the private Drive store; the headshot goes to all four
//     sites, each on its own circle, only where it is missing.
//  2. sheet: a row under the last row of its track in the event's tab of
//     the WWW sheet (one track: the first; more: the one with fewest talks).
//  3. push: the event's lineup goes to the website through Snort's own push
//     (one push per event for Add all). Always (Marek 2026-12-11: "when I
//     add the speaker, the sheet should be pushed without me having to do it
//     in Snort"): until then a website that differed from the sheet before
//     the new row made the card wait for him to push by hand.
//  4. live: the site build is live.
//  5. onboarding: the site's onboarding email, scheduled an hour ahead (a
//     Gmail draft: deleting it cancels it).
//  6. read: once the onboarding email went out and the speaker is on the
//     website, the speaker's mail is marked read. Never archived.
//
// The repo is public: no names, emails or mail content in logs or tests.

// Talk states.
const (
	tWaiting = "waiting" // on the tab, nobody clicked yet
	tWorking = "working" // Add was clicked: the steps run
	tNeeds   = "needs"   // stuck: Marek decides (pictures, a refused push, ...)
	tDone    = "done"
	tSkipped = "skipped"
)

// Steps, in order.
var talkSteps = []string{"headshot", "sheet", "push", "live", "onboarding", "sent", "read"}

// talk is one mail on the tab.
type talk struct {
	ID        string    `json:"id"` // the mail's message id
	Thread    string    `json:"thread"`
	MailSeen  bool      `json:"mail_seen,omitempty"` // a cfp.ninja card: its confirmation mail came (the double-check)
	Source    string    `json:"source"`              // fasttrack, cfpninja
	EventID   string    `json:"event_id"`
	EventName string    `json:"event_name"`
	Brand     string    `json:"brand"`
	Title     string    `json:"title"`
	Abstract  string    `json:"abstract"`
	People    []person  `json:"people"`
	At        time.Time `json:"at"`

	State   string    `json:"state"`
	Step    string    `json:"step,omitempty"`
	Note    string    `json:"note,omitempty"`
	Batch   string    `json:"batch,omitempty"` // Add all: the talks pushed together
	Updated time.Time `json:"updated"`

	// Auto: the headshot is made as soon as the mail lands, before Add
	// (Marek 2026-12-01: worst case an unused photo in the repo, best case
	// Add only has to write the sheet row). HeadReady: it is on the sites.
	Auto       bool      `json:"auto,omitempty"`
	Redo       bool      `json:"redo,omitempty"`        // a headshot made again from a new photo: replaces the files
	Test       bool      `json:"test,omitempty"`        // a dry test (testinbox.go): the real headshot path, nothing shipped
	PECRefused bool      `json:"pec_refused,omitempty"` // PEC's GitHub refused the file (the others have it)
	NamesDone  bool      `json:"names_done,omitempty"`  // the names were matched with the sites' headshots
	FailSince  time.Time `json:"fail_since,omitempty"`  // a step keeps failing since then (retried quietly)
	HeadReady  bool      `json:"head_ready,omitempty"`
	Shots      []shotJob `json:"shots,omitempty"`     // one per person
	Photo      string    `json:"photo,omitempty"`     // the headshot's file name, "A & B.png"
	OnFile     []string  `json:"on_file,omitempty"`   // brands that had it already
	Shipped    []string  `json:"shipped,omitempty"`   // brands it was added to
	Proposal   bool      `json:"proposal,omitempty"`  // 3+ people: the composite waits for Marek
	Synced     *bool     `json:"synced,omitempty"`    // the website matched the sheet before the row (kept for the record; the push no longer waits for it)
	SheetRow   int       `json:"sheet_row,omitempty"` // 0 = not yet
	Commit     string    `json:"commit,omitempty"`
	LiveSince  time.Time `json:"live_since,omitempty"` // Snort started looking for the speaker on the website then
	OnbAsked   time.Time `json:"onb_asked,omitempty"`  // the form was asked for the draft then (on disk before the call)
	OnbDue     time.Time `json:"onb_due,omitempty"`
	OnbDraft   string    `json:"onb_draft,omitempty"` // the draft Snort set out to send (on disk before the send)
	OnbMsg     string    `json:"onb_msg,omitempty"`   // the sent onboarding mail's id: sent is a fact, and never done twice
	OnbSentAt  time.Time `json:"onb_sent_at,omitempty"`
	OnbPushed  bool      `json:"onb_pushed,omitempty"` // Snort sent the draft itself (not the form's timer)
	ReadAt     time.Time `json:"read_at,omitempty"`
	Passed     bool      `json:"passed,omitempty"` // set aside: another talk of the same speakers was added; its mail is marked read

	Fixed   []string `json:"fixed,omitempty"`    // obvious slips put right at the intake (tidy.go)
	Bounced []string `json:"bounced,omitempty"`  // the onboarding came back from these addresses (bounce.go)
	OnbOnly []string `json:"onb_only,omitempty"` // sent again: only to these

	Amend *amend `json:"amend,omitempty"` // the card changes a talk already on the lineup (amend.go)

	Wait  *waitlist `json:"wait,omitempty"`  // the card went to the waitlist (waitlist.go); it stays set when the talk is added after all
	Moved *moved    `json:"moved,omitempty"` // the card was made from a waitlisted talk, for another event
}

// shotJob is the headshot work for one person.
type shotJob struct {
	State     string    `json:"state"` // onfile, raw, queued, editing, checking, picked, needs
	Tries     int       `json:"tries,omitempty"`
	Creations int       `json:"creations,omitempty"` // how many cut-outs are on disk
	Pick      int       `json:"pick"`                // the chosen creation, -1 = none
	Reasons   string    `json:"reasons,omitempty"`
	Fired     time.Time `json:"fired,omitempty"`
	Cutting   time.Time `json:"cutting,omitempty"`   // handed to the GitHub cut-out run then
	Backdrops int       `json:"backdrops,omitempty"` // grey-backdrop creations on disk for it
	Fallback  []string  `json:"fallback,omitempty"`  // ElevenLabs' own cut-outs, if the run never answers
	Again     bool      `json:"again,omitempty"`     // its cut-out run was started a second time
	Follow    bool      `json:"follow,omitempty"`    // the same person got a new photo on another lineup card: its cut-out comes here too
	Dropped   bool      `json:"dropped,omitempty"`   // the photo was put in by hand: it wins over a picture on file
	Earlier   bool      `json:"earlier,omitempty"`   // the cut-out comes from the store, made for an earlier talk
	Shipped   bool      `json:"shipped,omitempty"`   // in a published lineup: the store keeps the cut-out
	InStore   bool      `json:"in_store,omitempty"`  // the store has this cut-out
	Stored    bool      `json:"stored,omitempty"`    // the store has this cut-out only because of this lineup card
	Recut     int       `json:"recut,omitempty"`     // the clean-up version its saved creations were cut again with (cutout.go)

	From  []int               `json:"from,omitempty"`  // which cut-out each creation was made from
	Faces map[string]faceMark `json:"faces,omitempty"` // the face in each cut-out (lineup cards only)
}

// speakersState is what Snort keeps in DataDir/snort/speakers.json.
type speakersState struct {
	Talks      []*talk         `json:"talks"`
	Pool       []*talk         `json:"pool,omitempty"` // the Lineups tab's headshots (lineup_shots.go)
	Seen       map[string]bool `json:"seen"` // message ids already looked at
	History    string          `json:"history,omitempty"`
	Swept      time.Time       `json:"swept,omitempty"`
	CFPSince   time.Time       `json:"cfp_since,omitempty"`   // the newest cfp.ninja confirmation read (cfpintake.go)
	CFPChecked time.Time       `json:"cfp_checked,omitempty"` // the last good read of cfp.ninja's database
	Skipped    int             `json:"skipped,omitempty"`     // mails for unknown, past or Conf42 events
	Skips      map[string]int  `json:"skips,omitempty"`       // what made no card, by source and reason code (cfpintake.go)
	Routine    routineState    `json:"routine"`
	Runs       []int           `json:"runs,omitempty"` // seconds the newest photo runs took (progress.go)
}

type speakers struct {
	mu   sync.Mutex
	missed map[string]time.Time // lineup talks whose stored picture was not there yet (fillPool only)
	st   speakersState
	pend pendingState      // confirmations and mails waiting for their event (cfpintake.go)
	last map[string]string // every card's and job's state as last written to the transitions log (transitions.go)
	kick chan struct{}

	flags   []rowFlag // cells in the sheets that look wrong (rowcheck.go)
	flagsAt time.Time

	mail  bridge.SpeakerMail
	sheet bridge.LineupSheet
	raw   bridge.RawStore
}

// SetSpeakerTools hands Snort the views of Snap (mail, sheets) and Snoop
// (Drive). Snout calls it at start.
func (s *Server) SetSpeakerTools(mail bridge.SpeakerMail, sheet bridge.LineupSheet, raw bridge.RawStore) {
	s.sp.mail, s.sp.sheet, s.sp.raw = mail, sheet, raw
}

func (s *Server) speakersPath() string { return filepath.Join(s.dir, "speakers.json") }
func (s *Server) talkDir(id string) string {
	return filepath.Join(s.dir, "speakers", safeFile(id))
}

func safeFile(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
}

func (s *Server) loadSpeakers() {
	readJSON(s.speakersPath(), &s.sp.st)
	if s.sp.st.Seen == nil {
		s.sp.st.Seen = map[string]bool{}
	}
	readJSON(s.pendingPath(), &s.sp.pend)
	if s.sp.pend.Mail == nil {
		s.sp.pend.Mail = map[string]time.Time{}
	}
	// Cards whose headshot is not out yet get their names in simple letters
	// (cards made before plainName was part of the intake).
	for _, t := range s.sp.st.Talks {
		if (t.State == tWaiting || t.State == tNeeds) && t.SheetRow == 0 && !t.Redo && !t.Test && (!t.HeadReady || t.Shots != nil) {
			for i := range t.People {
				if n := plainName(t.People[i].Name); n != t.People[i].Name {
					t.People[i].Name = n
					t.HeadReady = false // made under the old name: its cut-outs go out again under the plain one
				}
			}
		}
	}
	s.started = s.now()
	s.sp.last, _, _ = statesOf(s.sp.st.Talks) // what is on disk is known: a restart writes no lines
	// SNORT_ROUTINE="trig_...:<token>" sets the headshot routine up from the env.
	if v := os.Getenv("SNORT_ROUTINE"); v != "" && s.sp.st.Routine.Trigger == "" {
		if trig, tok, ok := strings.Cut(v, ":"); ok {
			s.sp.st.Routine.Trigger, s.sp.st.Routine.FireToken = strings.TrimSpace(trig), strings.TrimSpace(tok)
		}
	}
	s.sp.kick = make(chan struct{}, 1)
}

// saveSpeakersLocked writes the state; the caller holds sp.mu.
func (s *Server) saveSpeakersLocked() {
	s.noteTransitionsLocked()
	writeJSON(s.speakersPath(), s.sp.st)
}

func (s *Server) kickSpeakers() {
	select {
	case s.sp.kick <- struct{}{}:
	default:
	}
}

// startSpeakers runs the intake every minute and the steps whenever there
// is work.
func (s *Server) startSpeakers() {
	go s.pics().Probe() // one log line: where the picture worker runs
	go func() {
		s.cfpStartCheck()
		if !web.Sleep(20 * time.Second) {
			return
		}
		var rechecked time.Time
		for web.JobStart("snort: speaker intake") { // false: the server is stopping
			s.cfpIntake()
			s.intake(false)
			s.testInbox()
			if s.now().Sub(rechecked) >= recheckEvery {
				s.dropListed()
				s.checkBounces()
				s.sp.mu.Lock()
				rows := s.now().Sub(s.sp.flagsAt) >= rowsEvery
				s.sp.mu.Unlock()
				if rows {
					s.checkRows()
				}
				rechecked = s.now()
			}
			web.JobDone("snort: speaker intake")
			if !web.Sleep(time.Minute) {
				return
			}
		}
	}()
	go func() {
		for web.JobStart("snort: speaker steps") {
			s.runSteps()
			web.JobDone("snort: speaker steps")
			select {
			case <-s.sp.kick:
			case <-time.After(30 * time.Second):
			case <-web.Context().Done():
			}
		}
	}()
}

// --- Intake -------------------------------------------------------------------

const (
	intakeRecent = "newer_than:2d"
	intakeSweep  = "newer_than:14d"
)

func intakeQuery(window string) string {
	return `(subject:"fast track" OR (from:notifications@updates.cfp.ninja subject:"confirmed")) ` + window
}

// intake reads new speaker mails. Every minute it only asks whether the
// mailbox changed; once an hour (or on Refresh) it looks two weeks back.
func (s *Server) intake(sweep bool) {
	if s.sp.mail == nil || s.sp.mail.MailReady() != "" {
		return
	}
	now := s.now()
	s.sp.mu.Lock()
	if now.Sub(s.sp.st.Swept) > time.Hour {
		sweep = true
	}
	last := s.sp.st.History
	s.sp.mu.Unlock()
	hist, err := s.sp.mail.MailboxHistory()
	if err != nil {
		return
	}
	if !sweep && hist == last {
		return
	}
	window, max := intakeRecent, 30
	if sweep {
		window, max = intakeSweep, 120
	}
	msgs, err := s.sp.mail.SpeakerMails(intakeQuery(window), max)
	if err != nil {
		log.Printf("snort: speakers: reading mail failed")
		return
	}
	added := 0
	for _, m := range msgs {
		s.sp.mu.Lock()
		seen := s.sp.st.Seen[m.ID]
		s.sp.mu.Unlock()
		if seen {
			s.attachConfirmed(m)
			continue
		}
		t, why := s.readSubmission(m)
		s.sp.mu.Lock()
		first, waits := s.sp.pend.Mail[m.ID]
		before := len(s.sp.pend.Mail)
		switch {
		case why == whyUnknownEvent && (!waits || now.Sub(first) <= pendingKeep) && len(s.sp.pend.Mail) < pendingMax:
			// Not seen, not lost: read again at every sweep until its event
			// is listed (the events may not have been read yet).
			if !waits {
				s.sp.pend.Mail[m.ID] = now
				s.sp.st.Skipped++
				s.skipLocked("mail", why)
			}
		default:
			s.sp.st.Seen[m.ID] = true
			delete(s.sp.pend.Mail, m.ID)
			switch {
			case t != nil:
				s.sp.st.Talks = append(s.sp.st.Talks, t)
				added++
				if waits {
					log.Printf("snort: speakers: a waiting mail found its event")
				}
			case why == whyUnknownEvent && waits:
				s.skipLocked("mail", whyExpired)
			case why == whyUnknownEvent:
				s.sp.st.Skipped++
				s.skipLocked("mail", whyPendingFull)
			default:
				if (why == whyConf42 || why == whyPastEvent) && !waits {
					s.sp.st.Skipped++
				}
				s.skipLocked("mail", why)
			}
		}
		if len(s.sp.pend.Mail) != before {
			s.savePendingLocked()
		}
		s.sp.mu.Unlock()
	}
	s.sp.mu.Lock()
	s.sp.st.History = hist
	if sweep {
		s.sp.st.Swept = now
		// A waiting mail older than the sweep's window never comes back.
		for id, first := range s.sp.pend.Mail {
			if now.Sub(first) > pendingKeep+24*time.Hour {
				delete(s.sp.pend.Mail, id)
				s.sp.st.Seen[id] = true
				s.skipLocked("mail", whyExpired)
				s.savePendingLocked()
			}
		}
	}
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	if added > 0 {
		log.Printf("snort: speakers: %d new", added)
	}
}

// recheckEvery is how often waiting speakers are compared with the lineups.
const recheckEvery = 5 * time.Minute

// readSubmission turns a mail into a talk on the tab, or says why not with
// a reason code (cfpintake.go): no form's subject, an unknown, Conf42 or
// past event, nobody named, a card or a lineup that has the speakers.
func (s *Server) readSubmission(m bridge.SpeakerMessage) (*talk, string) {
	source, _, evName, ok := parseSubject(m.Subject)
	if !ok {
		return nil, whyNotAForm
	}
	ev, ok := s.eventByName(evName)
	switch {
	case !ok:
		return nil, whyUnknownEvent
	case ev.Brand == "conf42":
		return nil, whyConf42
	case !ev.Upcoming(s.now()):
		return nil, whyPastEvent
	}
	title, abstract, people := parseBody(m.Text)
	if len(people) == 0 {
		return nil, whyNoPeople
	}
	var files []mailFile
	for _, f := range m.Files {
		files = append(files, mailFile{Name: f.Name, MIME: f.MIME, ID: f.ID})
	}
	matchPhotos(people, files)
	// A cfp.ninja confirmation is normally already a card, made from
	// cfp.ninja's database a minute after the click (cfpintake.go): the
	// mail only double-checks it and gives it its thread for "mark read".
	if source == "cfpninja" && s.giveThread(ev.ID, people, title, m.ThreadID) {
		return nil, whyHasCard
	}
	// Already on the lineup (the website's file or the sheet's tab)?
	if s.onLineup(ev, people) {
		return nil, whyOnLineup
	}
	t := &talk{ID: m.ID, Thread: m.ThreadID, Source: source, EventID: ev.ID, EventName: ev.Name, Brand: ev.Brand,
		Title: title, Abstract: abstract, People: people, At: m.At, State: tWaiting, Updated: s.now(), Auto: true}
	t.Fixed = tidy(t) // the photos are paired already: their files carry the name as typed
	// The photos, kept with the talk.
	dir := s.talkDir(t.ID)
	os.MkdirAll(dir, 0o700)
	for i, p := range people {
		if p.Photo == "" {
			continue
		}
		data, err := s.sp.mail.Attachment(m.ID, p.Photo)
		if err != nil || len(data) == 0 {
			t.People[i].Photo = ""
			continue
		}
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("original-%d", i)), data, 0o600)
	}
	return t, ""
}

// giveThread gives the card of a cfp.ninja confirmation its mail thread (the
// double-check) and marks the mail read when the card is already done. True
// when there is such a card. A speaker with several talks has several cards:
// the mail goes to the card with its title, else to a cfp.ninja card of the
// same speakers that still has no mail.
func (s *Server) giveThread(eventID string, people []person, title, thread string) bool {
	s.sp.mu.Lock()
	t := s.sameTitleLocked(eventID, people, title)
	if t == nil {
		for _, u := range s.sameTalksLocked(eventID, people) {
			if u.Source == "cfpninja" && u.Thread == "" {
				t = u
				break
			}
		}
	}
	markNow := false
	if t != nil && t.Thread == "" && thread != "" {
		t.Thread, t.MailSeen = thread, true
		markNow = t.State == tDone && t.ReadAt.IsZero()
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	if t == nil {
		return false
	}
	if markNow && s.sp.mail.MarkThreadRead(thread) == nil {
		s.sp.mu.Lock()
		t.ReadAt = s.now()
		s.saveSpeakersLocked()
		s.sp.mu.Unlock()
	}
	return true
}

// attachConfirmed: a "Confirmed" mail Snort has already looked at still
// gives its thread to a cfp.ninja card that has none (cards that lost it to
// the fault copyBack fixes mend themselves at the next hourly sweep).
func (s *Server) attachConfirmed(m bridge.SpeakerMessage) {
	s.sp.mu.Lock()
	need := false
	for _, t := range s.sp.st.Talks {
		need = need || t.Source == "cfpninja" && t.Thread == "" && (t.State != tSkipped || t.Passed)
	}
	s.sp.mu.Unlock()
	if !need {
		return
	}
	source, _, evName, ok := parseSubject(m.Subject)
	if !ok || source != "cfpninja" {
		return
	}
	ev, ok := s.eventByName(evName)
	if !ok {
		return
	}
	if title, _, people := parseBody(m.Text); len(people) > 0 {
		s.giveThread(ev.ID, people, title, m.ThreadID)
	}
}

func (s *Server) eventByName(name string) (Event, bool) {
	want := eventKey(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.events {
		for _, ev := range l {
			if eventKey(ev.Name) == want {
				return ev, true
			}
		}
	}
	return Event{}, false
}

// lineupEntry is one person on an event's lineup (the website's file or the
// sheet's tab).
type lineupEntry struct{ name, linkedin, email string }

// lineupOf reads who is on an event's lineup: the website's talks.csv and,
// when Snap is connected, the sheet's tab (which also has the emails).
func (s *Server) lineupOf(ev Event) []lineupEntry {
	var out []lineupEntry
	add := func(header []string, rows [][]string) {
		nc, l1, l2, ec := colIndex(header, "name"), colIndex(header, "linkedin"), colIndex(header, "linkedin2"), colIndex(header, "email")
		cell := func(r []string, c int) string {
			if c >= 0 && c < len(r) {
				return r[c]
			}
			return ""
		}
		for _, r := range rows {
			names := splitNames(cell(r, nc))
			links := []string{cell(r, l1), cell(r, l2)}
			mails := strings.Split(cell(r, ec), ";")
			for i, n := range names {
				e := lineupEntry{name: n}
				if i < len(links) {
					e.linkedin = links[i]
				}
				if i < len(mails) {
					e.email = strings.TrimSpace(mails[i])
				}
				out = append(out, e)
			}
			// A duo's second LinkedIn or email may sit in a row whose names
			// didn't split: keep them as nameless entries too.
			for _, l := range links[min(len(names), 2):] {
				if l != "" {
					out = append(out, lineupEntry{linkedin: l})
				}
			}
		}
	}
	if data, err := s.gh.raw(ev.Repo, ev.File); err == nil {
		if header, rows, err := parseCSV(data); err == nil {
			add(header, rows)
		}
	}
	if s.sp.sheet != nil && s.sp.sheet.SheetReady() == "" {
		if header, rows, err := s.sp.sheet.TalkRows(ev.ID); err == nil {
			add(header, rows)
		}
	}
	return out
}

// onLineup: every speaker of the talk is already on the website's lineup
// or on the event's sheet tab.
func (s *Server) onLineup(ev Event, people []person) bool {
	return allOnLineup(s.lineupOf(ev), people)
}

func allOnLineup(lineup []lineupEntry, people []person) bool {
	if len(people) == 0 {
		return false
	}
	for _, p := range people {
		found := false
		for _, e := range lineup {
			if samePerson(p, e) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// samePerson matches a speaker from a mail with a lineup entry: the same
// LinkedIn profile or email, else the same name, where the mail may carry a
// shortened one ("Ottilie B" = "Ottilie Brandvold", "Ottilie" = "Ottilie
// Brandvold").
func samePerson(p person, e lineupEntry) bool {
	ph, eh := linkedinHandle(p.LinkedIn), linkedinHandle(e.linkedin)
	if ph != "" && ph == eh {
		return true
	}
	if a, b := strings.ToLower(strings.TrimSpace(p.Email)), strings.ToLower(e.email); a != "" && a == b {
		return true
	}
	if ph != "" && eh != "" {
		return false // two different profiles: two people, whatever the names
	}
	return looseSameName(p.Name, e.name)
}

func linkedinHandle(u string) string {
	u = strings.ToLower(strings.TrimSpace(u))
	i := strings.Index(u, "linkedin.com/in/")
	if i < 0 {
		return ""
	}
	h := u[i+len("linkedin.com/in/"):]
	if j := strings.IndexAny(h, "/?#"); j >= 0 {
		h = h[:j]
	}
	return h
}

// looseSameName: the same first name, and one name is a shortened form of
// the other: each later part of it is the start (an initial, or the whole
// word) of the other's later words, in order. "Ottilie B" = "Ottilie
// Brandvold"; "Ottilie" = "Ottilie Brandvold".
func looseSameName(a, b string) bool {
	return shortFor(a, b) || shortFor(b, a)
}

func shortFor(short, full string) bool {
	x, y := strings.Fields(normName(short)), strings.Fields(normName(full))
	if len(x) == 0 || len(y) == 0 || x[0] != y[0] || len(x) > len(y) {
		return false
	}
	j := 1
	for _, part := range x[1:] {
		for j < len(y) && !strings.HasPrefix(y[j], part) {
			j++
		}
		if j == len(y) {
			return false
		}
		j++
	}
	return true
}

func lineupNames(data []byte) []string {
	header, rows, err := parseCSV(data)
	if err != nil {
		return nil
	}
	col := colIndex(header, "name")
	var out []string
	for _, r := range rows {
		if col >= 0 && col < len(r) {
			out = append(out, splitNames(r[col])...)
		}
	}
	return out
}

// dropListed takes waiting speakers off the tab once they are on the
// lineup by other means (added by hand, pushed from the sheet). Runs every
// few minutes from the intake.
func (s *Server) dropListed() int {
	s.sp.mu.Lock()
	byEvent := map[string][]*talk{}
	for _, t := range s.sp.st.Talks {
		if (t.State == tWaiting || t.State == tNeeds && t.Step == "") && !t.newTalk() { // a new talk's speaker is on the lineup by definition
			byEvent[t.EventID] = append(byEvent[t.EventID], t)
		}
	}
	s.sp.mu.Unlock()
	gone := map[string]bool{}
	for id, ts := range byEvent {
		ev, ok := s.event(id)
		if !ok {
			continue
		}
		lineup := s.lineupOf(ev)
		for _, t := range ts {
			if allOnLineup(lineup, t.People) {
				gone[t.ID] = true
			}
		}
	}
	if len(gone) == 0 {
		return 0
	}
	s.sp.mu.Lock()
	keep := s.sp.st.Talks[:0]
	for _, t := range s.sp.st.Talks {
		if gone[t.ID] && (t.State == tWaiting || t.State == tNeeds && t.Step == "") {
			os.RemoveAll(s.talkDir(t.ID))
			continue
		}
		keep = append(keep, t)
	}
	s.sp.st.Talks = keep
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	log.Printf("snort: speakers: %d already on the lineup, off the tab", len(gone))
	return len(gone)
}

func colIndex(header []string, name string) int {
	for i, h := range header {
		if strings.EqualFold(strings.TrimSpace(h), name) {
			return i
		}
	}
	return -1
}

// splitNames splits "A & B", "A and B", "A, B & C".
func splitNames(s string) []string {
	s = strings.NewReplacer(" and ", " & ", ", ", " & ").Replace(s)
	var out []string
	for _, p := range strings.Split(s, "&") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// --- Add ----------------------------------------------------------------------

// addTalks starts the steps for the given talks (one batch: one push per
// event at the end). A speaker with several talks at one event gets one of
// them (Marek 2026-12-16: "let us pick one"): the talk added sets the
// others of the same speakers aside, and their mail is marked read. A solo
// talk and a duo sharing a speaker are two talks, both stay.
func (s *Server) addTalks(ids []string) int {
	batch := newID()
	n := 0
	s.sp.mu.Lock()
	for _, id := range ids {
		t := s.talkByID(id)
		if t == nil || t.Redo || t.Test || !(t.State == tWaiting || t.State == tWaitlist || t.State == tNeeds && t.Step == "") {
			continue
		}
		step := "headshot"
		if t.HeadReady {
			step = "sheet" // made when the mail landed
		}
		t.State, t.Step, t.Note, t.Batch, t.Updated, t.Auto = tWorking, step, "", batch, s.now(), false
		n++
		for _, u := range s.twinsLocked(t) {
			u.State, u.Step, u.Passed, u.Auto, u.Updated = tSkipped, "", true, false, s.now()
			u.Note = "Set aside: another talk of this speaker was added."
		}
	}
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	s.kickSpeakers()
	return n
}

// readPassed marks the mails of the talks set aside read (never archived).
// A cfp.ninja card whose mail has not come yet waits for it (giveThread).
func (s *Server) readPassed() {
	if s.sp.mail == nil {
		return
	}
	s.sp.mu.Lock()
	var threads []string
	for _, t := range s.sp.st.Talks {
		if t.State != tSkipped || !t.Passed || !t.ReadAt.IsZero() || t.Thread == "" {
			continue
		}
		shared := false // a thread another card still works on keeps its mark
		for _, u := range s.sp.st.Talks {
			shared = shared || u != t && u.Thread == t.Thread && u.State != tSkipped && u.State != tDone
		}
		if !shared {
			threads = append(threads, t.Thread)
		}
	}
	s.sp.mu.Unlock()
	for _, th := range threads {
		if s.sp.mail.MarkThreadRead(th) != nil {
			continue // tried again at the next round
		}
		s.sp.mu.Lock()
		for _, t := range s.sp.st.Talks {
			if t.Thread == th && t.State == tSkipped && t.Passed && t.ReadAt.IsZero() {
				t.ReadAt = s.now()
				s.record(Entry{What: "speaker", Event: t.EventName, Result: "set aside", Note: "another talk of the speaker was added, mail read"})
			}
		}
		s.saveSpeakersLocked()
		s.sp.mu.Unlock()
	}
}

func (s *Server) talkByID(id string) *talk {
	for _, t := range s.sp.st.Talks {
		if t.ID == id {
			return t
		}
	}
	for _, t := range s.sp.st.Pool {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// --- The steps ----------------------------------------------------------------

// runSteps moves every working talk on as far as it can go now, and makes
// the headshots of the talks still waiting for Add.
func (s *Server) runSteps() {
	s.sp.mu.Lock()
	var work, early []string
	for _, t := range s.sp.st.Talks {
		if t.State == tWorking {
			work = append(work, t.ID)
		}
		if t.State == tWaiting && !t.HeadReady {
			t.Auto = true // also the talks that were waiting before this rule
			early = append(early, t.ID)
		}
	}
	s.sp.mu.Unlock()
	for _, id := range early {
		s.earlyHeadshot(id)
	}
	for _, id := range work {
		for i := 0; i < len(talkSteps); i++ {
			if !s.step(id) {
				break
			}
		}
	}
	s.readPassed()
	s.recheckLive()
	s.recutOnce.Do(s.recutWaiting)
	s.cutoutTimeouts()
	s.finishPool()
	s.fireRoutineIfNeeded()
}

// step runs the talk's current step once; true when it moved on.
func (s *Server) step(id string) bool {
	s.sp.mu.Lock()
	t := s.talkByID(id)
	if t == nil || t.State != tWorking {
		s.sp.mu.Unlock()
		return false
	}
	cp := *t
	if t.Wait != nil { // the step writes to it: its own copy, like the rest of the card
		w := *t.Wait
		cp.Wait = &w
	}
	s.sp.mu.Unlock()

	next, note, stuck := "", "", false
	switch cp.Step {
	case "headshot":
		if !s.heavy(id, func() { next, note, stuck = s.stepHeadshot(&cp) }) {
			return false
		}
	case "sheet":
		next, note, stuck = s.stepSheet(&cp)
	case "push":
		next, note, stuck = s.stepPush(&cp)
	case "live":
		next, note, stuck = s.stepLive(&cp)
	case "onboarding":
		next, note, stuck = s.stepOnboarding(&cp)
	case "sent":
		next, note, stuck = s.stepSent(&cp)
	case "read":
		next, note, stuck = s.stepRead(&cp)
	case "wl-sheet":
		next, note, stuck = s.stepWaitSheet(&cp)
	case "wl-mail":
		next, note, stuck = s.stepWaitMail(&cp)
	case "wl-sent":
		next, note, stuck = s.stepWaitSent(&cp)
	case "wl-read":
		next, note, stuck = s.stepWaitRead(&cp)
	}

	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t = s.talkByID(id)
	if t == nil || t.State != tWorking {
		return false
	}
	// Keep what the step learned (the step works on a copy).
	keep := t.State
	copyBack(t, cp)
	t.State = keep
	t.Note = note
	t.Updated = s.now()
	if next != "" {
		t.FailSince = time.Time{} // it moved on: any earlier failure is over
	}
	switch {
	case stuck:
		t.State = tNeeds
	case next == "done":
		t.State, t.Step = tDone, ""
	case next == tWaitlist:
		t.State, t.Step = tWaitlist, ""
	case next != "":
		t.Step = next
	}
	s.saveSpeakersLocked()
	return next != "" && !stuck && t.State == tWorking
}

// earlyHeadshot runs the headshot step for a talk that waits for Add. The
// talk stays waiting; when the pictures need Marek it shows Needs you (and
// goes back to waiting once he picks or drops a photo).
func (s *Server) earlyHeadshot(id string) {
	s.sp.mu.Lock()
	t := s.talkByID(id)
	if t == nil || t.State != tWaiting || t.HeadReady {
		s.sp.mu.Unlock()
		return
	}
	cp := *t
	s.sp.mu.Unlock()

	var next, note string
	var stuck bool
	if !s.heavy(id, func() { next, note, stuck = s.stepHeadshot(&cp) }) {
		return
	}

	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t = s.talkByID(id)
	if t == nil || t.State != tWaiting {
		return // skipped or added meanwhile
	}
	copyBack(t, cp)
	t.State, t.Updated = tWaiting, s.now()
	if next != "" {
		t.FailSince = time.Time{}
	}
	// keep what the name match said ("Named as on the sites: ...")
	names := ""
	if strings.HasPrefix(cp.Note, "Named as on the sites") || strings.HasPrefix(cp.Note, "Several headshots") {
		names = cp.Note + " "
	}
	switch {
	case stuck:
		t.State, t.Step, t.Note = tNeeds, "headshot", names+note
	case next == "sheet" && t.Test:
		t.HeadReady, t.State, t.Step, t.Note = true, tDone, "", "Dry test done: headshots made, nothing shipped."
	case next == "sheet" && t.Redo:
		t.HeadReady, t.State, t.Step, t.Note = true, tDone, "", "New headshot on the sites."
	case next == "sheet":
		t.HeadReady, t.Step, t.Note = true, "", names+"Headshot on the sites."
	default:
		t.Step, t.Note = "headshot", strings.TrimSpace(names+note)
	}
	s.saveSpeakersLocked()
}

// copyBack puts a step's copy of a talk back, keeping what the mail intake
// wrote meanwhile. A step can run for minutes (GitHub, the pictures) and the
// "Confirmed" mail lands in that time: writing the whole copy back wiped the
// thread it had just given the card, and the mail, already seen, never came
// again (2026-12: both cfp.ninja cards on file had no thread).
func copyBack(t *talk, cp talk) {
	thread, seen, read := t.Thread, t.MailSeen, t.ReadAt
	*t = cp
	if t.Thread == "" && thread != "" {
		t.Thread = thread
		log.Printf("snort: speakers: a card kept the mail thread it got during a step")
	}
	t.MailSeen = t.MailSeen || seen
	if t.ReadAt.IsZero() {
		t.ReadAt = read
	}
}

// inHeadshot: the talk's headshot is being made (after Add, or early).
func inHeadshot(t *talk) bool {
	return t.State == tWorking && t.Step == "headshot" || t.Auto && t.State == tWaiting && !t.HeadReady
}

// backFromNeeds: after Marek settled the pictures, an early talk waits for
// Add again, an added one goes on working.
func backFromNeeds(t *talk) {
	if t.State == tNeeds && t.Step == "headshot" {
		if t.Auto {
			t.State = tWaiting
		} else {
			t.State = tWorking
		}
		t.Note = ""
	}
}

// retryFor: how long a failing step (GitHub, the sheet, Gmail, the
// onboarding form) is retried quietly before it asks Marek (2026-12-01:
// "I don't want to ever see Needs you unless it's really necessary").
const retryFor = 2 * time.Hour

// retry keeps a step that failed for a passing reason going: the card says
// it tries again, and only after retryFor does it ask Marek.
func (s *Server) retry(t *talk, err error) (string, string, bool) {
	if t.FailSince.IsZero() {
		t.FailSince = s.now()
	}
	if s.now().Sub(t.FailSince) < retryFor {
		return "", "Trying again: " + err.Error(), false
	}
	return "", err.Error(), true
}

// headshotName is the file name of the talk's headshot: "A & B.png".
func (t *talk) headshotName() string {
	var names []string
	for _, p := range t.People {
		names = append(names, strings.TrimSpace(p.Name))
	}
	if len(names) > 2 {
		return strings.Join(names[:len(names)-1], ", ") + " & " + names[len(names)-1] + ".png"
	}
	return strings.Join(names, " & ") + ".png"
}

// The sites a headshot goes to (democratised headshots). PEC is out of
// Snort's flow for now (Marek 2026-12-01: "we'll trigger it differently");
// its repo stays known below so the line can come back.
var headshotSites = []string{"sreday", "llmday", "platformday"}

var headshotRepos = map[string]string{
	"sreday": "sreday/sreday", "llmday": "sreday/llmday", "platformday": "sreday/platformday",
	"pec": "Prompt-Engineering-Conference/2026.promptengineering.rocks",
}

func (s *Server) circleOf(brand string) (*circle, error) {
	s.circlesMu.Lock()
	defer s.circlesMu.Unlock()
	if c := s.circles[brand]; c != nil {
		return c, nil
	}
	data, err := s.gh.raw(headshotRepos[brand], "home/assets/images/headshot-circle.png")
	if err != nil {
		return nil, fmt.Errorf("could not read the %s circle", brand)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("the %s circle is not a PNG", brand)
	}
	if s.circles == nil {
		s.circles = map[string]*circle{}
	}
	s.circles[brand] = newCircle(img)
	return s.circles[brand], nil
}

// existingHeadshots: which sites already have the file, and its bytes from
// one of them.
func (s *Server) existingHeadshots(name string) (have []string, data []byte, from string) {
	for _, b := range headshotSites {
		if d, err := s.gh.raw(headshotRepos[b], "speakers/"+name); err == nil && len(d) > 0 {
			have = append(have, b)
			if data == nil {
				data, from = d, b
			}
		}
	}
	return
}

// stepHeadshot: reuse, recolour, or edit with the routine and compose.
func (s *Server) stepHeadshot(t *talk) (next, note string, stuck bool) {
	if !t.NamesDone && !t.Redo && !t.Test && t.Shots == nil {
		s.matchSiteNames(t)
	}
	name := t.headshotName()
	t.Photo = name
	dir := s.talkDir(t.ID)

	// 1. The talk's own file on any site: reuse and fill in the others.
	if t.Shots == nil && !t.Redo && !t.Test {
		have, data, from := s.existingHeadshots(name)
		if data != nil {
			t.OnFile = have
			if err := s.shipRecoloured(t, name, data, from, have); err != nil {
				if next, note, stuck, stop := composeStopped(err); stop {
					return next, note, stuck
				}
				return s.retry(t, err)
			}
			return "sheet", "", false
		}
	}
	if t.Shots == nil {
		t.Shots = make([]shotJob, len(t.People))
		for i := range t.Shots {
			t.Shots[i].Pick = -1
		}
	}

	// 2. Each person: a raw cut-out from Drive, else the routine.
	for i := range t.People {
		j := &t.Shots[i]
		if j.State == "raw" || j.State == "picked" {
			continue
		}
		// One job per person: the same person on another card (a second
		// fast track, a cfp.ninja talk, five of them at once) uses that
		// card's cut-out, or waits for it, instead of a second paid edit.
		// A job already in the edit or the check takes a finished cut-out
		// too: one person never ends up with two different headshots.
		fresh := j.State == "" || j.State == jobQueued
		if (fresh || j.State == jobEditing || j.State == jobChecking) && !t.Redo && !t.Test {
			if raw, busy := s.sameShot(t.ID, t.People[i].Name, j.State == jobQueued); raw != nil {
				os.MkdirAll(dir, 0o700)
				os.WriteFile(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), raw, 0o600)
				j.State, j.Cutting, j.Fallback, j.Backdrops = "raw", time.Time{}, nil, 0
				continue
			} else if busy && fresh {
				j.State = "" // looked at again when the other card's job ends
				continue
			}
		}
		if j.State == "" {
			if !t.Redo && !t.Test && s.sp.raw != nil && s.sp.raw.RawReady() == "" {
				if data, ok, err := s.findRaw(t.People[i].Name); err == nil && ok {
					os.WriteFile(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), data, 0o600)
					j.State = "raw"
					continue
				}
			}
			// A solo speaker with a site headshot but no raw: recolour it.
			if len(t.People) == 1 && !t.Redo && !t.Test {
				if have, data, from := s.existingHeadshots(strings.TrimSpace(t.People[i].Name) + ".png"); data != nil {
					t.OnFile = have
					if err := s.shipRecoloured(t, name, data, from, have); err != nil {
						if next, note, stuck, stop := composeStopped(err); stop {
							return next, note, stuck
						}
						return s.retry(t, err)
					}
					return "sheet", "", false
				}
			}
			if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("original-%d", i))); err != nil {
				// No photo with this mail: look for one (an earlier card,
				// cfp.ninja, the speaker's other mails) before asking Marek.
				if p, ok := s.findBasePhoto(strings.TrimSpace(t.People[i].Name)); ok {
					os.MkdirAll(dir, 0o700)
					os.WriteFile(filepath.Join(dir, fmt.Sprintf("original-%d", i)), p.data, 0o600)
				} else {
					return "", fmt.Sprintf("%s sent no photo and none was found in cfp.ninja or the mail: drop one on the card.", firstName(t.People[i].Name)), true
				}
			}
			j.State = "queued"
		}
		if j.State == "needs" {
			return "", "The pictures need you.", true
		}
	}
	for _, j := range t.Shots {
		if j.State != "raw" && j.State != "picked" {
			return "", "editing the photo", false // the routine is on it
		}
	}

	// 3. All raw cut-outs are here: compose for every site.
	var cuts []string
	for i := range t.People {
		f, err := rawCut(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)))
		if err != nil {
			return "", "A raw cut-out is missing.", true
		}
		cuts = append(cuts, f)
	}
	if len(cuts) > 2 && !t.Proposal {
		made, _, err := s.composeAll(t, []string{"sreday"}, cuts)
		if next, note, stuck, stop := composeStopped(err); stop {
			return next, note, stuck
		}
		t.Proposal = true
		if out := made["sreday"]; out != nil {
			os.WriteFile(filepath.Join(dir, "proposal.png"), out, 0o600)
		}
		return "", "Three or more people: look at the proposed headshot.", true
	}
	if t.Test { // a dry test: the headshots stay in Snort, nothing is shipped
		made, _, err := s.composeAll(t, headshotSites, cuts)
		if next, note, stuck, stop := composeStopped(err); stop {
			return next, note, stuck
		}
		for _, b := range headshotSites {
			if out := made[b]; out != nil {
				os.WriteFile(filepath.Join(dir, "test-"+b+".png"), out, 0o600)
			}
		}
		return "sheet", "", false
	}
	if err := s.shipComposed(t, name, cuts); err != nil {
		if next, note, stuck, stop := composeStopped(err); stop {
			return next, note, stuck
		}
		if err.Error() == errDuoCut {
			// Never ship it (Marek 2026-12-11): both people get a new pair.
			// Tries goes up, so the job keeps its image budget (freshJobLocked)
			// and a third bad round ends in Needs you as usual.
			for i := range t.Shots {
				os.Remove(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)))
				t.Shots[i].State, t.Shots[i].Pick = jobQueued, -1
				t.Shots[i].Tries++
				if t.Shots[i].Tries >= maxTries {
					t.Shots[i].State, t.Shots[i].Reasons = "needs", errDuoCut
				}
			}
			return "", errDuoCut, false
		}
		return s.retry(t, err)
	}
	return "sheet", "", false
}

// sameShot looks for the same person's headshot job on another card. raw:
// that card's finished cut-out (the newest, when several have one). busy:
// another card's job for the person is on its way, so this one waits. A job
// handed out, checked or waiting for Marek always goes first; of two jobs
// still queued, the card higher on the list does. Dry tests are left out.
func (s *Server) sameShot(id, name string, queued bool) (raw []byte, busy bool) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	var newest time.Time
	first := true // no queued card above this one yet
	for _, o := range s.sp.st.Talks {
		if o.ID == id {
			first = false
			continue
		}
		if o.Test || o.State == tSkipped {
			continue
		}
		for k := range o.Shots {
			if k >= len(o.People) || !sameName(o.People[k].Name, name) {
				continue
			}
			switch o.Shots[k].State {
			case "raw", "picked":
				if raw == nil || o.Updated.After(newest) {
					if d, err := os.ReadFile(filepath.Join(s.talkDir(o.ID), fmt.Sprintf("raw-%d.png", k))); err == nil && len(d) > 0 {
						raw, newest = d, o.Updated
					}
				}
			case jobQueued:
				// this card not queued yet: the queued one leads
				busy = busy || (inHeadshot(o) && (first || !queued))
			case jobEditing, jobChecking, "needs":
				busy = busy || inHeadshot(o) || o.State == tNeeds && o.Step == "headshot"
			}
		}
	}
	return raw, busy
}

// composeStopped: what the headshot step answers when the picture worker
// could not do the composing at all. A missing raw cut-out needs Marek; a
// worker that failed leaves the card as it is (the job runs once more after
// a wait, then the card is parked: guard.go).
func composeStopped(err error) (next, note string, stuck, stop bool) {
	var crash *picjob.Crash
	switch {
	case err == nil:
		return "", "", false, false
	case errors.Is(err, errRawMissing):
		return "", errRawMissing.Error(), true, true
	case errors.As(err, &crash):
		if crash.Final {
			return "", crash.Reason, false, true
		}
		return "", crash.Reason + " It is tried once more in a few minutes.", false, true
	case errors.Is(err, picjob.ErrBlocked):
		return "", "The pictures wait after a failed try.", false, true
	case errors.Is(err, picjob.ErrStopped):
		return "", "", false, true // the server is stopping: the step runs again after the start
	}
	return "", "", false, false
}

// composeAll makes the headshot of the raw cut-outs on each brand's circle,
// in the picture worker (one job for all brands). made holds the PNGs;
// errs why a brand has none. err is for the whole job: a raw cut-out that
// cannot be read (errRawMissing), or the worker failing.
func (s *Server) composeAll(t *talk, brands, cuts []string) (made map[string][]byte, errs map[string]error, err error) {
	made, errs = map[string][]byte{}, map[string]error{}
	dir := s.talkDir(t.ID)
	args := composeArgs{Raws: cuts}
	var asked []string
	for _, b := range brands {
		c, err := s.circleFile(b)
		if err != nil {
			errs[b] = err
			continue
		}
		asked = append(asked, b)
		args.Brands = append(args.Brands, brandFile{Circle: c, Out: filepath.Join(dir, "composed-"+b+".png")})
	}
	if len(asked) == 0 {
		return made, errs, nil
	}
	var out composeOut
	if err := s.pic(t.ID, "snort.compose", args, &out); err != nil {
		var op *picjob.OpError
		if errors.As(err, &op) && op.Msg == errRawMissing.Error() {
			return nil, nil, errRawMissing
		}
		return nil, nil, err
	}
	for k, b := range asked {
		p := args.Brands[k].Out
		if k < len(out.Errs) && out.Errs[k] != "" {
			errs[b] = errors.New(out.Errs[k])
		} else if data, err := os.ReadFile(p); err != nil {
			errs[b] = err
		} else {
			made[b] = data
		}
		os.Remove(p)
	}
	return made, errs, nil
}

// shipComposed makes the headshot for every site that lacks it and commits.
func (s *Server) shipComposed(t *talk, name string, cuts []string) error {
	have, _, _ := s.existingHeadshots(name)
	var brands []string
	for _, b := range headshotSites {
		if contains(have, b) && !t.Redo { // a redo replaces them; otherwise never
			continue
		}
		brands = append(brands, b)
	}
	made, errs, err := s.composeAll(t, brands, cuts)
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	for _, b := range brands {
		if errs[b] != nil {
			return errs[b]
		}
		files[b] = made[b]
	}
	return s.shipFiles(t, name, files)
}

// shipRecoloured moves an existing headshot onto the circles of the sites
// that lack it (the picture worker recolours).
func (s *Server) shipRecoloured(t *talk, name string, data []byte, from string, have []string) error {
	dir := s.talkDir(t.ID)
	os.MkdirAll(dir, 0o700)
	args := recolourArgs{Src: filepath.Join(dir, "on-file.png")}
	if err := os.WriteFile(args.Src, data, 0o600); err != nil {
		return err
	}
	defer os.Remove(args.Src)
	s.keepReady(t, map[string][]byte{from: data}) // the card's own site had it already
	var err error
	if args.From, err = s.circleFile(from); err != nil {
		return err
	}
	var brands []string
	for _, b := range headshotSites {
		if contains(have, b) {
			continue
		}
		c, err := s.circleFile(b)
		if err != nil {
			return err
		}
		brands = append(brands, b)
		args.To = append(args.To, brandFile{Circle: c, Out: filepath.Join(dir, "recoloured-"+b+".png")})
	}
	files := map[string][]byte{}
	if len(brands) > 0 {
		if err := s.pic(t.ID, "snort.recolour", args, nil); err != nil {
			return err
		}
	}
	for k, b := range brands {
		out, err := os.ReadFile(args.To[k].Out)
		os.Remove(args.To[k].Out)
		if err != nil {
			return err
		}
		files[b] = out
	}
	return s.shipFiles(t, name, files)
}

// shipFiles commits speakers/<name> to each site, one commit per site. A
// file that exists is never replaced.
func (s *Server) shipFiles(t *talk, name string, files map[string][]byte) error {
	s.keepReady(t, files)
	brands := make([]string, 0, len(files))
	for b := range files {
		brands = append(brands, b)
	}
	sort.Strings(brands)
	for _, b := range brands {
		if contains(t.Shipped, b) {
			continue
		}
		repo := headshotRepos[b]
		if !s.gh.canWrite(repo) {
			if b == "pec" {
				continue // no PEC key yet: the other sites still get it
			}
			return fmt.Errorf("Snort has no GitHub key for %s yet.", b)
		}
		msg, note, res := "Snort: 1 headshot", "1 headshot from the Speakers tab", "added"
		if t.Redo {
			msg, note, res = "Snort: 1 headshot redone", "1 headshot redone from a new photo", "redone"
		}
		sha, err := s.gh.commit(repo, msg, map[string][]byte{"speakers/" + name: files[b]})
		e := Entry{What: "headshots", Result: res, Repo: repo, Commit: sha, Note: note}
		if err != nil {
			e.Result, e.Commit = "refused", ""
			s.record(e)
			if b == "pec" { // PEC never holds up the other sites
				t.PECRefused = true
				continue
			}
			return fmt.Errorf("GitHub did not take the headshot on %s: try again.", b)
		}
		s.record(e)
		t.Shipped = append(t.Shipped, b)
	}
	return nil
}

func firstName(n string) string {
	if f := strings.Fields(n); len(f) > 0 {
		return f[0]
	}
	return n
}

// stepSheet appends the talk to the event's tab.
func (s *Server) stepSheet(t *talk) (string, string, bool) {
	if s.sp.sheet == nil {
		return "", "Snap is not connected.", true
	}
	if r := s.sp.sheet.SheetReady(); r != "" {
		return "", r, true
	}
	if t.SheetRow > 0 {
		return "push", "", false
	}
	if t.newTalk() {
		return s.stepTalkSheet(t)
	}
	if t.Amend != nil {
		return s.stepAmendSheet(t)
	}
	if t.Synced == nil {
		synced, err := s.LineupSynced(t.EventID)
		if err != nil {
			synced = false
		}
		t.Synced = &synced
	}
	header, rows, err := s.sp.sheet.TalkRows(t.EventID)
	if err != nil {
		return s.retry(t, err)
	}
	for _, r := range rows {
		if c := colIndex(header, "name"); c >= 0 && c < len(r) && sameName(r[c], joinNames(t.People)) {
			if t.Wait != nil { // back from the waitlist: its draft row becomes a talk
				if err := s.offWaitlist(t, header, rows, r); err != nil {
					return s.retry(t, err)
				}
			}
			t.SheetRow = -1 // already there (someone typed it)
			return "push", "", false
		}
	}
	days, tracks := 1, 1
	if ev, ok := s.event(t.EventID); ok {
		days, tracks = ev.Days, ev.Tracks
	}
	row, err := s.sp.sheet.AppendTalk(t.EventID, talkCells(t, header, rows, days, tracks))
	if err != nil {
		return s.retry(t, err)
	}
	t.SheetRow = row
	return "push", "", false
}

func joinNames(ps []person) string {
	var n []string
	for _, p := range ps {
		n = append(n, p.Name)
	}
	return strings.Join(n, " & ")
}

// talkCells builds the sheet row, keyed by the tab's header names.
func talkCells(t *talk, header []string, rows [][]string, days, tracks int) map[string]string {
	day, track := quietSlot(header, rows, days, tracks)
	// Always a talk, never a keynote or workshop: Marek changes it by hand.
	c := map[string]string{
		"status": "talk", "name": joinNames(t.People), "track": track, "day": day,
		"photo": t.headshotName(), "title": t.Title, "abstract": t.Abstract,
	}
	var orgs, emails, bios []string
	for i, p := range t.People {
		if p.Company != "" && !contains(orgs, p.Company) {
			orgs = append(orgs, p.Company)
		}
		if p.Email != "" {
			emails = append(emails, p.Email)
		}
		if p.Bio != "" {
			if len(t.People) > 1 {
				bios = append(bios, p.Name+": "+p.Bio)
			} else {
				bios = append(bios, p.Bio)
			}
		}
		key := "linkedin"
		tw := "twitter"
		if i == 1 {
			key, tw = "linkedin2", "twitter2"
		}
		if i < 2 {
			c[key] = cleanLinkedIn(p.LinkedIn)
			c[tw] = p.Twitter
		}
	}
	c["organization"] = strings.Join(orgs, " & ")
	c["email"] = strings.Join(emails, " ; ")
	c["bio"] = strings.Join(bios, "\n\n")
	for k, v := range c {
		if v == "" {
			delete(c, k)
		}
	}
	return c
}

// quietSlot is the day and track a new speaker joins (Marek, 2026-12-03):
// the day with the fewest named rows so far (one-day events: day 1), and in
// that day the track with the fewest (one track: the first). The lower
// number wins a tie. The row itself goes under the last row of that day and
// track (Snap's AppendTalk).
func quietSlot(header []string, rows [][]string, days, tracks int) (day, track string) {
	if days < 1 {
		days = 1
	}
	if tracks < 1 {
		tracks = 1
	}
	dc, tc, nc := colIndex(header, "day"), colIndex(header, "track"), colIndex(header, "name")
	num := func(r []string, c, max int) int {
		if c < 0 || c >= len(r) || strings.TrimSpace(r[c]) == "" {
			return 1 // a blank day or track is the first
		}
		n, err := strconv.Atoi(strings.TrimSpace(r[c]))
		if err != nil || n < 1 || n > max {
			return 0
		}
		return n
	}
	perDay := make([]int, days+1)
	slot := make([][]int, days+1)
	for d := range slot {
		slot[d] = make([]int, tracks+1)
	}
	for _, r := range rows {
		if nc < 0 || nc >= len(r) || strings.TrimSpace(r[nc]) == "" {
			continue // a row without a name is nobody's talk
		}
		d, t := num(r, dc, days), num(r, tc, tracks)
		if d == 0 || t == 0 {
			continue
		}
		perDay[d]++
		slot[d][t]++
	}
	d := 1
	for i := 2; i <= days; i++ {
		if perDay[i] < perDay[d] {
			d = i
		}
	}
	t := 1
	for i := 2; i <= tracks; i++ {
		if slot[d][i] < slot[d][t] {
			t = i
		}
	}
	return strconv.Itoa(d), strconv.Itoa(t)
}

// cleanLinkedIn: https://www.linkedin.com/in/<handle>, tracking cut off.
func cleanLinkedIn(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	if i := strings.Index(strings.ToLower(u), "linkedin.com/in/"); i >= 0 {
		h := strings.Trim(u[i+len("linkedin.com/in/"):], "/")
		if h != "" {
			return "https://www.linkedin.com/in/" + h
		}
	}
	return u
}

// stepPush pushes the event once every talk of the batch is on the sheet.
// Whatever else is on the tab goes out with it: the tab is the lineup.
func (s *Server) stepPush(t *talk) (string, string, bool) {
	ev, ok := s.event(t.EventID)
	if !ok {
		return "", "Snort no longer lists this event.", true
	}
	if t.Commit != "" {
		return "live", "", false
	}
	// Someone pushed meanwhile (the Push button, a batch mate): the
	// website already names the speaker. (A new talk's speaker is there all
	// along: that card always pushes. So does a talk back from the waitlist:
	// the lineup file may name it as a draft.)
	if data, err := s.gh.raw(ev.Repo, ev.File); err == nil && !t.newTalk() && t.Wait == nil {
		all := true
		names := map[string]bool{}
		for _, n := range lineupNames(data) {
			names[normName(n)] = true
		}
		for _, p := range t.People {
			all = all && names[normName(p.Name)]
		}
		if all {
			if p := s.lastPush(ev.ID); p != nil && p.Commit != "" {
				t.Commit = p.Commit
			} else {
				t.Commit = "-"
			}
			return "live", "", false
		}
	}
	// Batch mates of the same event still on their way to the sheet: wait.
	s.sp.mu.Lock()
	for _, o := range s.sp.st.Talks {
		if o.ID != t.ID && o.Batch == t.Batch && o.EventID == t.EventID && o.State == tWorking && (o.Step == "headshot" || o.Step == "sheet") {
			s.sp.mu.Unlock()
			return "", "waiting for the other speakers of this event", false
		}
	}
	s.sp.mu.Unlock()
	a := s.PushLineup(t.EventID)
	switch a.Result {
	case "pushed":
		if p := s.lastPush(t.EventID); p != nil {
			t.Commit = p.Commit
		}
		return "live", "", false
	case "same":
		t.Commit = "-"
		return "live", "", false
	}
	return "", "The push was refused: " + a.Note, true
}

func (s *Server) lastPush(id string) *Push {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.st.Pushes[id]; p != nil {
		cp := *p
		return &cp
	}
	return nil
}

// stepLive waits until the website itself lists the speaker (sitelive.go).
// A GitHub run result is not asked: a green build with a failed check job
// read as "the website build failed" twice (2026-12-03, 12-04).
func (s *Server) stepLive(t *talk) (string, string, bool) {
	ev, ok := s.event(t.EventID)
	if !ok {
		return "", "Snort no longer lists this event.", true
	}
	if t.newTalk() {
		if s.talkShown(ev, t) {
			t.LiveSince = time.Time{}
			return "read", "", false // nobody new: no onboarding email
		}
	} else if shows, _ := s.siteShows(ev, "", t.People); shows {
		t.LiveSince = time.Time{}
		return "onboarding", "", false
	}
	if t.LiveSince.IsZero() {
		t.LiveSince = s.now()
	}
	if s.now().Sub(t.LiveSince) <= liveWait {
		return "", "the website is building", false
	}
	// Not for good: recheckLive keeps looking and lets the card go on.
	if t.newTalk() {
		return "", "The website does not show the new title 30 minutes after the push: look at the site's build. Snort keeps looking and goes on by itself.", true
	}
	return "", "The website does not list the speaker 30 minutes after the push: look at the site's build. Snort keeps looking and goes on by itself.", true
}

// persist writes a fact a step learned to disk at once. A step works on a
// copy that is saved only when the step ends: what must never be done twice
// (asking the form for a draft, sending it) is on disk before it is done,
// so a restart in between finds it.
func (s *Server) persist(cp *talk, set func(t *talk)) {
	set(cp)
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(cp.ID); t != nil {
		set(t)
		s.saveSpeakersLocked()
	}
}

func onboardingEmails(t *talk) []string {
	if len(t.OnbOnly) > 0 {
		return t.OnbOnly
	}
	var emails []string
	for _, p := range t.People {
		if p.Email != "" {
			emails = append(emails, p.Email)
		}
	}
	return emails
}

// sentOnboarding finds the talk's onboarding mail in Sent: the id of a
// message to its speakers, sent since the draft was asked for, that no
// other card counts as its own (the same speaker may be onboarded for two
// events on one day). "" = not there.
func (s *Server) sentOnboarding(t *talk, emails []string) (string, error) {
	since := t.OnbAsked
	if since.IsZero() {
		since = t.OnbDue.Add(-onboardingDelay)
	}
	q := fmt.Sprintf(`in:sent subject:"%s" after:%d`, onboardingSubject, since.Add(-time.Minute).Unix())
	for _, e := range emails {
		q += " bcc:" + e
	}
	ids, err := s.sp.mail.MailIDs(q, 10)
	if err != nil {
		return "", err
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	taken := map[string]bool{}
	for _, o := range s.sp.st.Talks {
		if o.ID != t.ID && o.OnbMsg != "" {
			taken[o.OnbMsg] = true
		}
	}
	for k := len(ids) - 1; k >= 0; k-- { // the oldest first
		if !taken[ids[k]] {
			return ids[k], nil
		}
	}
	return "", nil
}

// earlierOnboarding: an onboarding email for this event already in Sent with
// the speakers in Bcc, sent before Snort asked for one (by hand from the
// site's onboarding page). "" = none.
func (s *Server) earlierOnboarding(t *talk, ev Event, emails []string) (string, error) {
	q := fmt.Sprintf(`in:sent subject:"%s" subject:"%s"`, onboardingSubject, strings.ReplaceAll(ev.Name, `"`, ""))
	for _, e := range emails {
		q += " bcc:" + e
	}
	ids, err := s.sp.mail.MailIDs(q, 10)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for _, o := range s.sp.st.Talks {
		if o.ID != t.ID && o.OnbMsg == ids[0] {
			return "", nil // another card's onboarding (a duo partner's talk): this one still needs its own
		}
	}
	return ids[0], nil
}

// stepOnboarding has the site's onboarding form make the email's draft, due
// an hour ahead. Once per talk: that the form was asked is on disk before
// the call, so a restart between the form's answer and the save looks for
// the draft instead of asking for a second one (two drafts are two mails).
func (s *Server) stepOnboarding(t *talk) (string, string, bool) {
	if !t.OnbDue.IsZero() {
		return "sent", "", false
	}
	ev, ok := s.event(t.EventID)
	if !ok {
		return "", "Snort no longer lists this event.", true
	}
	if t.OnbAsked.IsZero() && len(t.OnbOnly) == 0 {
		s.emailsFromSheet(t)
	}
	emails := onboardingEmails(t)
	if len(emails) == 0 {
		return "", "No email address for the onboarding.", true
	}
	for _, e := range emails {
		if !validEmail(e) {
			return "", "The onboarding email can't go out: \"" + e + "\" is not an email address. Correct it in the sheet, then Try again.", true
		}
	}
	if !t.OnbAsked.IsZero() {
		// Asked before, the answer never reached the disk. The mailbox tells.
		d, err := s.sp.mail.WaitingDraft(onboardingSubject, emails)
		if err != nil {
			return s.retry(t, err)
		}
		msg := ""
		if d == "" {
			if msg, err = s.sentOnboarding(t, emails); err != nil {
				return s.retry(t, err)
			}
		}
		if d != "" || msg != "" {
			log.Printf("snort: speakers: the onboarding draft was already made before a restart, not asked for again")
			s.persist(t, func(t *talk) { t.OnbDue, t.OnbMsg = t.OnbAsked.Add(onboardingDelay), msg })
			return "sent", "", false
		}
	}
	if t.OnbAsked.IsZero() {
		// Someone sent this event's onboarding to them already (the site's
		// onboarding page, by hand): never a second one (2026-12-08: a
		// fast-track speaker had it from the page a day before Add).
		msg, err := s.earlierOnboarding(t, ev, emails)
		if err != nil {
			return s.retry(t, err)
		}
		if msg != "" {
			log.Printf("snort: speakers: the onboarding email had gone out already, not asked for again")
			s.persist(t, func(t *talk) { t.OnbDue, t.OnbMsg, t.OnbSentAt = s.now(), msg, s.now() })
			return "sent", "", false
		}
	}
	s.persist(t, func(t *talk) { t.OnbAsked = s.now() })
	if err := s.scheduleOnboarding(ev, emails); err != nil {
		return s.retry(t, err) // OnbAsked stays: the form may have made the draft before it failed to answer
	}
	s.persist(t, func(t *talk) { t.OnbDue = t.OnbAsked.Add(onboardingDelay) })
	return "sent", "", false
}

// stepSent sends the onboarding draft at its due time and waits until it
// is out. Snort is the only sender, and sends once: the draft's id is on
// disk before the send and the sent message's id after it. A restart in
// between finds the draft gone and the mail in Sent, and writes its id
// down; it has nothing left to send a second time.
func (s *Server) stepSent(t *talk) (string, string, bool) {
	now := s.now()
	if t.OnbMsg != "" {
		if t.OnbSentAt.IsZero() {
			t.OnbSentAt = now
		}
		return "read", "", false
	}
	if now.Before(t.OnbDue) {
		return "", "onboarding scheduled: deleting the Gmail draft cancels it", false
	}
	emails := onboardingEmails(t)
	d, err := s.sp.mail.WaitingDraft(onboardingSubject, emails)
	if err != nil {
		return s.retry(t, err) // e.g. Snap may not send mail yet: the card says so at once
	}
	if d != "" {
		s.persist(t, func(t *talk) { t.OnbDraft = d })
		msg, sent, err := s.sp.mail.SendDraft(d)
		if err != nil {
			return s.retry(t, err)
		}
		if sent {
			if msg == "" {
				msg = "sent:" + d // Gmail gave no id: still a fact
			}
			s.persist(t, func(t *talk) { t.OnbMsg, t.OnbPushed, t.OnbSentAt = msg, true, now })
			log.Printf("snort: speakers: onboarding email sent by Snort at its due time")
			return "read", "", false
		}
	}
	// No draft: it went out (Snort's own send before a restart, or the
	// form's timer), or it was deleted, which cancels it.
	msg, err := s.sentOnboarding(t, emails)
	if err != nil {
		return "", "checking the sent onboarding email", false
	}
	if msg != "" {
		if t.OnbDraft != "" {
			log.Printf("snort: speakers: an onboarding email sent before a restart was found in Sent, not sent again")
		}
		s.persist(t, func(t *talk) { t.OnbMsg, t.OnbSentAt = msg, now })
		return "read", "", false
	}
	if now.After(t.OnbDue.Add(48 * time.Hour)) {
		return "", "The onboarding email never went out (was the draft deleted?).", true
	}
	return "", "waiting for the onboarding email to go out", false
}

// stepRead marks the speaker's mail read: on the website and onboarded.
func (s *Server) stepRead(t *talk) (string, string, bool) {
	if t.Moved != nil { // the mail is Snap's, as below
		s.movedDone(t)
		s.record(Entry{What: "speaker", Event: t.EventName, Result: "added", Note: "moved from the waitlist, on the website, onboarded"})
		return "done", "", false
	}
	if t.Amend != nil { // the mail is Snap's: it answers the asker and marks it read (amend.go)
		note := "co-speaker on the website, onboarded"
		if t.newTalk() {
			note = "new talk title and abstract on the website"
		}
		s.record(Entry{What: "speaker", Event: t.EventName, Result: "amended", Note: note})
		return "done", "", false
	}
	if t.Thread == "" { // a cfp.ninja card whose mail has not come yet: it is marked read when it does
		s.record(Entry{What: "speaker", Event: t.EventName, Result: "added", Note: "on the website, onboarded"})
		return "done", "", false
	}
	if err := s.sp.mail.MarkThreadRead(t.Thread); err != nil {
		return s.retry(t, err)
	}
	t.ReadAt = s.now()
	s.record(Entry{What: "speaker", Event: t.EventName, Result: "added", Note: "on the website, onboarded, mail read"})
	return "done", "", false
}
