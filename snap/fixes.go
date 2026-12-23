package snap

import (
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"encoding/json"

	"github.com/sreday/badger/bridge"
	"github.com/sreday/badger/sites"
)

// Simple fixes Snap does itself (Marek, 2026-11-29). A speaker writes "I
// moved, please change my company": Claude, reading the thread as usual,
// answers with a "fixes" list; Snap changes the cell in the lineup sheet,
// has Snort push that tab to the website, and only when all of it is done
// sends a heart in the brand's colour to the asker and marks the thread read. Everything is
// kept in a log Mark sees in the app (the Fixed menu).
//
// Two kinds Snap does by itself: one cell of a speaker's own row, and a
// speaker taken off a lineup. A third it only prepares (Marek 2026-12-21:
// "propose a fix directly in Snort"): a co-speaker somebody asks to add
// becomes a card on Snort's Speakers tab, which makes the headshot of the
// two, changes the row and pushes once it is clicked. Snap then sends the
// heart as for its own fixes. A fourth works the same way (Marek 2026-12-23:
// "list in the Speakers tab actionable amendments from the inbox as jobs to
// be pushed"): a speaker asks to present another talk and gives the new
// title and abstract. That is a card in Snort too; the click there is
// Mark's yes. Anything else stays a card for Mark.
//
// Speakers only (Marek 2026-11-29): sponsors stay with Mark, so that no
// automation ever hands leads or lists to somebody who asks. Snap's fixes
// only write to a lineup sheet and send a heart; they send no data at all.
//
// What keeps it safe: Claude only proposes; this file decides. The asker
// must be the speaker (or the team), the event one Snort lists, the field
// one of a short list, the value plain text. The website changes only when
// it matched the sheet before the fix, so a fix never ships somebody's
// half-finished rows.

// FixAsk is one fix Claude proposes for a thread.
type FixAsk struct {
	Kind    string `json:"kind"`    // edit, remove, cospeaker, talk, move
	Event   string `json:"event"`   // an id from the list in the instructions
	Speaker string `json:"speaker"` // full name, as on the lineup
	Field   string `json:"field"`   // edit: job_title company title abstract bio linkedin twitter
	Value   string `json:"value"`   // edit: the new text

	// cospeaker: the person to add to the speaker's talk
	Name     string `json:"name,omitempty"`
	LinkedIn string `json:"linkedin,omitempty"`
	Email    string `json:"email,omitempty"` // never kept in Snap's log: it goes to Snort's card and the sheet
	Company  string `json:"company,omitempty"`

	// talk: the new talk of a speaker on the lineup
	Title    string `json:"title,omitempty"`
	Abstract string `json:"abstract,omitempty"`
}

// FixEntry is one line of the log.
type FixEntry struct {
	At      time.Time `json:"at"`
	Thread  string    `json:"thread"`
	Subject string    `json:"subject,omitempty"`
	Asker   string    `json:"asker,omitempty"`
	AskMsg  string    `json:"ask_msg,omitempty"` // the message the heart answers
	EventID string    `json:"event_id"`
	Event   string    `json:"event,omitempty"`
	Kind    string    `json:"kind"`
	Speaker string    `json:"speaker"`
	Field   string    `json:"field,omitempty"`
	Before  string    `json:"before,omitempty"`
	After   string    `json:"after,omitempty"`
	Sheet   string    `json:"sheet"`          // done, same (it already said so), failed, proposed (a card in Snort waits for a click)
	Ref     string    `json:"ref,omitempty"`  // proposed: the card's id in Snort
	Site    string    `json:"site,omitempty"` // pushed, same, waiting
	SiteURL string    `json:"site_url,omitempty"`
	Note    string    `json:"note,omitempty"` // why not, or what it waits for
	All     bool      `json:"all,omitempty"`  // the fixes were all the thread asked for
	Reacted bool      `json:"reacted,omitempty"`
	Emoji   string    `json:"emoji,omitempty"` // the heart that was sent
	Read    bool      `json:"read,omitempty"`
}

func (e FixEntry) key() string {
	return strings.Join([]string{e.Thread, e.Kind, e.EventID, normName(e.Speaker), e.Field, e.After}, "\x00")
}

func (e FixEntry) sheetOK() bool { return e.Sheet == "done" || e.Sheet == "same" }
func (e FixEntry) complete() bool {
	return e.sheetOK() && (e.Site == "pushed" || e.Site == "same")
}

type fixState struct {
	Off bool       `json:"off,omitempty"` // Mark paused it
	Log []FixEntry `json:"log"`           // oldest first
}

const (
	fixKeep    = 300
	fixShow    = 40
	fixPerMail = 6
	fixWait    = 14 * 24 * time.Hour // how long a fix waits for the website
)

// SetLineups connects Snort's push (Snout does this once, at start).
func (s *Server) SetLineups(l bridge.Lineups) { s.site = l }

func (s *Server) loadFixes() {
	if data, err := os.ReadFile(filepath.Join(s.dir, "fixes.json")); err == nil {
		json.Unmarshal(data, &s.fixes)
	}
}

func (s *Server) saveFixesLocked() {
	if n := len(s.fixes.Log); n > fixKeep {
		s.fixes.Log = append([]FixEntry(nil), s.fixes.Log[n-fixKeep:]...)
	}
	writeJSON(s.dir, "fixes.json", s.fixes)
}

// fixNeed says what is missing before Snap can fix things, "" when nothing.
func (s *Server) fixNeed() string {
	switch {
	case s.site == nil:
		return "Snort is not connected to Snap."
	case !s.google.Allowed(scopeModify) || !s.google.Allowed(scopeSheets):
		return "Reconnect Google in the Gmail menu and allow Snap to edit the lineup sheets, send the heart and mark mail read."
	case len(sheetIDs(s.dir)) == 0:
		return "The lineup sheets are not set up on the server yet."
	}
	return ""
}

// needGoogle is why the Gmail pill glows red, "" when Google is fine.
func (s *Server) needGoogle() string {
	if !s.google.CanConnect() {
		return ""
	}
	return s.google.NeedsReconnect(scopeModify, scopeSheets)
}

// CanFix: everything is in place and Mark has not paused it.
func (s *Server) CanFix() bool {
	s.mu.Lock()
	off := s.fixes.Off
	s.mu.Unlock()
	return !off && s.fixNeed() == ""
}

// fixBlock is the part of the instructions about fixes. It is left out
// while Snap can't do them, so Claude proposes none.
func (s *Server) fixBlock() string {
	if !s.CanFix() {
		return ""
	}
	ids := sheetIDs(s.dir)
	var rows []string
	for _, ev := range s.site.LineupEvents() {
		if ids[ev.Brand] == "" {
			continue
		}
		when := "past"
		if ev.Upcoming {
			when = "upcoming"
		}
		rows = append(rows, fmt.Sprintf("- %s = %s, %s (%s)", ev.ID, ev.Name, ev.Day, when))
	}
	if len(rows) == 0 {
		return ""
	}
	return `

SIMPLE FIXES SNAP DOES ITSELF. Snap can make two kinds of small changes to a lineup on its own, then send the asker a heart reaction in Mark's name. When a thread asks for one, add "fixes" to that thread's answer:
"fixes": [{"kind": "edit", "event": "<id from the list below>", "speaker": "<full name as on the lineup>", "field": "job_title|company|title|abstract|bio|linkedin|twitter", "value": "<the new text>"}, {"kind": "remove", "event": "<id>", "speaker": "<full name>"}, {"kind": "cospeaker", "event": "<id>", "speaker": "<full name of the speaker already on the lineup>", "name": "<the new person's full name>", "linkedin": "<their profile address, or empty>", "email": "<their address, or empty>", "company": "<their company, or empty>"}, {"kind": "talk", "event": "<id>", "speaker": "<full name of the speaker on the lineup>", "title": "<the new talk's title>", "abstract": "<the new abstract, or empty>"}, {"kind": "move", "event": "<id of the event they move TO>", "speaker": "<their full name>"}], "fixes_cover_all": true|false
- edit: a speaker (or someone on Mark's team) asks to change the speaker's OWN details or talk on one event below: new employer, new job title, a corrected talk title or abstract, a new bio or link. One fix per field: "Technical Director, Acme" is job_title "Technical Director" plus company "Acme". Copy the value exactly as they wrote it, never reword it, never guess. If the excerpt cuts the text short, propose no fix for that field. Conf42 lineups have no bio; the in-person ones have no job title (company only).
- remove: the speaker themself (or Mark's team) says clearly that they withdraw from one upcoming event below. "I might not make it" or a question about dates is not a withdrawal. Still set speaker_cancelled as before.
- cospeaker: a speaker (or Mark's team) asks to add ONE more person to the speaker's own talk at an upcoming in-person event below (not Conf42), and the thread gives that person's full name, or a LinkedIn profile address that spells it. Snap does not add them itself: it puts a prepared card in Snort, where Mark's click does the rest, so propose it as soon as the name is known, also when Mark has already said yes in the thread. Take the name, profile address, email and company exactly from the thread; from a profile address like linkedin.com/in/jan-kowalski-1a2b3c the name is "Jan Kowalski" only when the thread shows no other spelling. Leave a field empty when the thread does not give it; never guess an email or a company. No photo is needed: Snort asks its operator for one.
- talk: a speaker (or Mark's team) asks to present a DIFFERENT talk at an upcoming in-person event below (not Conf42): a new topic, a new title with a new abstract, and the thread gives the new title in full. Snap does not change it itself: it puts a prepared card in Snort, where Mark's click is his yes and changes the sheet and the website. Propose it also when they only ask whether a change is still possible: the card is how Mark answers, and that question does not count against fixes_cover_all. Copy the title and the abstract exactly as written, without a leading "Title:" or "Abstract:" label, never reworded or shortened; leave the abstract empty when the thread gives none. If the excerpt cuts the title or the abstract short, propose nothing. A typo or a small correction of the talk they already have stays an edit.
- move: a speaker answers the email in which Mark wrote that an event's lineup filled up, that they are on the waitlist and that a spot at another upcoming event is theirs, and names exactly ONE upcoming in-person event below (not Conf42) they would like to speak at instead. "event" is the event they move TO, "speaker" their own full name. Snap does not move them itself: it puts a prepared card for that event in Snort, where Mark's click adds the talk. Only for an answer to that waitlist email: a speaker who is on a lineup and asks for another date or city stays Mark's. Two events named, "either works" or "whichever has room": propose nothing.
- Only the latest ask counts, and only when nobody on Mark's side has answered it since. A reaction from Mark (a thumbs-up, a heart) on an EARLIER message does not cover a later ask.
- Slam dunks only (Mark: "fix the easy slam dunks, leave ambiguous to me"). Propose a fix only when the mail leaves no doubt about who, which event, which field and the exact new text. Anything you have to interpret, choose between, shorten, merge or guess (two possible events, "something like", a title they are still deciding on, a withdrawal with a condition or a question attached) is NOT a fix: leave it out and flag the thread for Mark as usual.
- Speakers only. Snap acts by itself only on a speaker's own lineup entry. Never propose a fix in a sponsor's thread (category sponsors), or for anything about leads, attendee or registration lists, tickets, badges, invoices or contracts: Snap never sends or changes any of that, those are Mark's, whoever asks.
- Not a fix (answer as before, no "fixes"): a name spelling, a photo, a co-speaker swapped or removed, a third speaker, a slot or date change, a new talk whose title is not given yet, anything about money or tickets, an event that is not in the list, a request from someone who is neither the speaker nor Mark's team.
- "fixes_cover_all": true only when these fixes are everything this thread still needs from Mark: no question to answer, no other request. An optional extra Snap has no field for ("here is a new bio if you want it" on Conf42) does not count against it. When unsure, false.
- Fill in the rest of the answer as usual, as if Mark had to do it by hand (loose_end, label, actions). Snap closes the card itself when the fixes are done and cover everything; if a fix can't be done, the card is what Mark sees.
Events Snap can fix:
` + strings.Join(rows, "\n") + "\n"
}

// --- doing a thread's fixes ---------------------------------------------------

type fixJob struct {
	thread string
	asks   []FixAsk
	all    bool
}

// runFixes does what Claude proposed for one thread. One job at a time.
func (s *Server) runFixes(j fixJob) {
	s.fixMu.Lock()
	defer s.fixMu.Unlock()
	if !s.CanFix() || len(j.asks) == 0 {
		return
	}
	t, ok := s.store.Get(j.thread)
	if !ok {
		return
	}
	base := FixEntry{At: s.now(), Thread: j.thread, Subject: t.Subject, All: j.all}
	asker, err := s.gmail.Asker(j.thread)
	if err != nil {
		log.Printf("Snap fixes: no asker found: %v", errShort(err))
		return
	}
	base.Asker, base.AskMsg = asker.From.Name, asker.MessageID
	if base.Asker == "" {
		base.Asker = asker.From.Address
	}
	events := map[string]bridge.LineupEvent{}
	for _, ev := range s.site.LineupEvents() {
		events[ev.ID] = ev
	}
	synced := map[string]bool{}
	syncErr := map[string]error{}
	changed := map[string]bool{}
	var keys []string // this run's entries
	for i, ask := range j.asks {
		e := base
		e.Kind, e.EventID, e.Speaker = strings.TrimSpace(ask.Kind), strings.TrimSpace(ask.Event), strings.TrimSpace(ask.Speaker)
		if e.Kind == "edit" {
			e.Field, e.After = strings.TrimSpace(ask.Field), strings.TrimSpace(ask.Value)
		}
		if e.Kind == "cospeaker" {
			e.Field, e.After = "cospeaker", strings.Join(strings.Fields(ask.Name), " ")
		}
		if e.Kind == "talk" {
			e.Field, e.After = "talk", strings.Join(strings.Fields(ask.Title), " ")
		}
		if e.Kind == "move" {
			e.Field = "move"
		}
		if s.fixKept(e) {
			keys = append(keys, e.key()) // done on an earlier read: keep it, look at the website again below
			continue
		}
		ev, known := events[e.EventID]
		switch {
		case t.Category == "sponsors" || t.MovedTo == "sponsors":
			// Speakers only (Marek 2026-11-29): nothing is done by itself in a
			// sponsor's thread, whatever it asks for.
			e.Sheet, e.Note = "failed", "A sponsor thread: Snap acts by itself for speakers only, so this one is for you."
		case i >= fixPerMail:
			e.Sheet, e.Note = "failed", "Too many changes in one mail for Snap: this one is for you."
		case !known:
			e.Sheet, e.Note = "failed", "Snap does not know this event."
		case e.Kind == "cospeaker":
			e.Event = ev.Name
			if err := s.proposeCoSpeaker(&e, ev, asker, ask); err != nil {
				e.Sheet, e.Note = "failed", err.Error()
			}
		case e.Kind == "talk":
			e.Event = ev.Name
			if err := s.proposeTalk(&e, ev, asker, ask); err != nil {
				e.Sheet, e.Note = "failed", err.Error()
			}
		case e.Kind == "move":
			e.Event = ev.Name
			if err := s.proposeMove(&e, ev, asker); err != nil {
				e.Sheet, e.Note = "failed", err.Error()
			}
		default:
			e.Event = ev.Name
			if _, seen := synced[ev.ID]; !seen {
				synced[ev.ID], syncErr[ev.ID] = s.site.LineupSynced(ev.ID)
			}
			if err := s.sheetFix(&e, ev, asker); err != nil {
				e.Sheet, e.Note = "failed", err.Error()
			}
			if e.Sheet == "done" {
				changed[ev.ID] = true
			}
		}
		s.fixRecord(e)
		keys = append(keys, e.key())
	}
	// The website: only through Snort, and only when it matched the sheet
	// before Snap touched it.
	site := map[string]FixEntry{}
	for id := range synced {
		var r FixEntry
		switch {
		case syncErr[id] != nil:
			r.Site, r.Note = "waiting", "The sheet is right; the website is not updated yet: "+syncErr[id].Error()
		case !synced[id]:
			r.Site, r.Note = "waiting", "The sheet is right, but it holds other changes that are not on the website yet. Push "+events[id].Name+" in Snort and Snap finishes this."
		case changed[id]:
			p := s.site.PushLineup(id)
			switch p.Result {
			case "pushed", "same":
				r.Site, r.SiteURL = p.Result, p.URL
			default:
				r.Site, r.Note = "waiting", "The sheet is right; the website is not updated yet: "+p.Note
			}
		default:
			r.Site = "same"
		}
		site[id] = r
	}
	s.mu.Lock()
	for i := range s.fixes.Log {
		e := &s.fixes.Log[i]
		r, ok := site[e.EventID]
		if !ok || e.Thread != j.thread || !e.sheetOK() || !contains(keys, e.key()) {
			continue
		}
		if e.Site == "pushed" && r.Site == "same" {
			continue // keeps its commit link
		}
		e.Site, e.SiteURL, e.Note = r.Site, r.SiteURL, r.Note
	}
	s.saveFixesLocked()
	s.mu.Unlock()
	s.fixFinish(j.thread, asker)
	s.fixKeepUnread(j.thread, asker)
}

// fixKeepUnread: a mail Snap worked on but could not settle (the website
// waits, a fix failed, the mail asks for more) must not look dealt with.
// If it was read meanwhile, by anyone or anything, it goes back to unread
// (Marek 2026-11-29). A label change is no news to Snap, so this starts
// no new read by Claude.
func (s *Server) fixKeepUnread(thread string, asker Asker) {
	s.mu.Lock()
	n, reacted := 0, false
	for _, e := range s.fixes.Log {
		if e.Thread == thread && e.AskMsg == asker.MessageID {
			n++
			reacted = reacted || e.Reacted
		}
	}
	s.mu.Unlock()
	if n == 0 || reacted || asker.Unread || asker.ID == "" {
		return
	}
	if err := s.gmail.MarkUnread(asker.ID); err != nil {
		log.Printf("Snap fixes: the mail could not be put back to unread: %s", errShort(err))
	}
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// errShort keeps Gmail's answer body (it can quote mail) out of the log.
func errShort(err error) string {
	if ge, ok := err.(*GmailError); ok {
		return "Gmail API " + strconv.Itoa(ge.Status)
	}
	return err.Error()
}

// fixKept: this exact fix was done for this thread before (Claude reads a
// thread again whenever it moves). The old line then stands for the new
// ask too. A line that failed is dropped, to be tried again.
func (s *Server) fixKept(e FixEntry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := e.key()
	for i := len(s.fixes.Log) - 1; i >= 0; i-- {
		old := &s.fixes.Log[i]
		if old.key() != k {
			continue
		}
		if old.sheetOK() || old.Sheet == "proposed" {
			old.AskMsg, old.Asker, old.All = e.AskMsg, e.Asker, e.All
			return true
		}
		s.fixes.Log = append(s.fixes.Log[:i], s.fixes.Log[i+1:]...)
	}
	return false
}

func (s *Server) fixRecord(e FixEntry) {
	s.mu.Lock()
	s.fixes.Log = append(s.fixes.Log, e)
	s.saveFixesLocked()
	s.mu.Unlock()
	log.Printf("Snap fixes: %s %s on %s: sheet %s", e.Kind, e.Field, e.EventID, e.Sheet) // public facts only
}

// fixFinish: when every fix of the thread is on the sheet and on the
// website, and they were all the thread asked for, the asker gets the
// heart, the thread is marked read and its card closes.
func (s *Server) fixFinish(thread string, asker Asker) {
	s.mu.Lock()
	n, done, all, reacted, heart, eventID := 0, true, false, false, "", ""
	for _, e := range s.fixes.Log {
		if e.Thread != thread || e.AskMsg != asker.MessageID {
			continue
		}
		n++
		heart, eventID = brandHeart(e.EventID), e.EventID // the latest fix's brand
		done = done && e.complete()
		all = e.All // the latest read's word
		reacted = reacted || e.Reacted
	}
	s.mu.Unlock()
	if n == 0 || !done || !all || reacted {
		return
	}
	brand, _, _ := strings.Cut(eventID, "/")
	if err := s.gmail.React(s.cfg.Account, asker, heart); err != nil {
		log.Printf("Snap fixes: the heart was not sent: %s", errShort(err))
		s.LogMail(MailEntry{Flow: "fix-heart", Source: "snap", Brand: brand, Outcome: "failed", Recipients: 1, Thread: thread, Reason: errShort(err)})
		s.fixMark(thread, asker.MessageID, func(e *FixEntry) { e.Note = "Done, but the heart could not be sent: " + errShort(err) })
		return
	}
	s.LogMail(MailEntry{Flow: "fix-heart", Source: "snap", Brand: brand, Outcome: "sent", Recipients: 1, Thread: thread, Subject: asker.Subject})
	read := s.gmail.MarkRead(thread) == nil
	s.fixMark(thread, asker.MessageID, func(e *FixEntry) { e.Reacted, e.Read, e.Note, e.Emoji = true, read, "", heart })
	now := s.now()
	s.updateTopic(thread, func(t *Thread) { t.Done, t.DoneAt = true, now })
}

// brandHeart is the reaction Snap sends (Marek 2026-11-29: "brand-colored
// heart instead of thumb up"): the heart in the event's brand colour.
// The event id starts with the brand (sreday/2026-..., conf42/...).
func brandHeart(eventID string) string {
	brand, _, _ := strings.Cut(eventID, "/")
	switch brand {
	case "sreday":
		return "\U0001F49C" // purple
	case "llmday":
		return "\U0001F49A" // green
	case "platformday":
		return "\U0001F9E1" // orange
	}
	return "\U0001F499" // blue: Conf42, and anything else
}

func (s *Server) fixMark(thread, msg string, fn func(*FixEntry)) {
	s.mu.Lock()
	for i := range s.fixes.Log {
		if e := &s.fixes.Log[i]; e.Thread == thread && e.AskMsg == msg {
			fn(e)
		}
	}
	s.saveFixesLocked()
	s.mu.Unlock()
}

// retryFixes looks again at fixes that wait for the website (someone
// pushed the tab in Snort since, or GitHub was down).
func (s *Server) retryFixes() {
	s.fixMu.Lock()
	defer s.fixMu.Unlock()
	if !s.CanFix() {
		return
	}
	now := s.now()
	s.mu.Lock()
	events := map[string]bool{}
	threads := map[string]bool{} // every thread with a fix that waits
	cards := map[string]string{} // Snort's cards that wait for a click, and where each stands
	for _, e := range s.fixes.Log {
		if e.Site == "waiting" && now.Sub(e.At) < fixWait {
			events[e.EventID] = true
			threads[e.Thread] = true
		}
		if e.Sheet == "proposed" && e.Ref != "" && now.Sub(e.At) < fixWait {
			cards[e.Ref] = ""
			threads[e.Thread] = true
		}
	}
	s.mu.Unlock()
	for ref := range cards {
		cards[ref] = s.site.ProposalState(ref)
	}
	if len(cards) > 0 {
		s.mu.Lock()
		for i := range s.fixes.Log {
			if e := &s.fixes.Log[i]; e.Sheet == "proposed" {
				if st, ok := cards[e.Ref]; ok {
					proposalMoved(e, st)
				}
			}
		}
		s.saveFixesLocked()
		s.mu.Unlock()
	}
	for id := range events {
		ok, err := s.site.LineupSynced(id)
		if err != nil || !ok {
			continue
		}
		s.mu.Lock()
		for i := range s.fixes.Log {
			if e := &s.fixes.Log[i]; e.EventID == id && e.Site == "waiting" {
				e.Site, e.Note = "same", ""
			}
		}
		s.saveFixesLocked()
		s.mu.Unlock()
	}
	for thread := range threads {
		asker, err := s.gmail.Asker(thread)
		if err != nil {
			continue
		}
		s.fixFinish(thread, asker)     // nothing happens if they wrote again since
		s.fixKeepUnread(thread, asker) // still waiting: it stays unread
	}
}

// --- a card in Snort ------------------------------------------------------------

// proposalMoved writes down where Snort's card stands: done counts like a
// fix that is on the sheet and the website; set aside (or gone) is Mark's
// own answer to the asker, so nothing is sent.
func proposalMoved(e *FixEntry, state string) {
	switch state {
	case "done":
		e.Sheet, e.Site, e.Note = "done", "pushed", ""
	case "skipped":
		e.Sheet, e.Note = "failed", "Set aside in Snort: the answer to the asker is yours."
	case "":
		e.Sheet, e.Note = "failed", "The card is no longer in Snort (was the speaker added by hand?): the answer to the asker is yours."
	}
}

// proposeCoSpeaker checks the ask like a fix (the asker is the speaker or
// the team, the speaker has one row and is alone on it) and hands it to
// Snort, where it waits as a card for Mark's click. The sheet is only read.
func (s *Server) proposeCoSpeaker(e *FixEntry, ev bridge.LineupEvent, asker Asker, ask FixAsk) error {
	link, addr, company := strings.TrimSpace(ask.LinkedIn), strings.TrimSpace(ask.Email), strings.TrimSpace(ask.Company)
	switch {
	case ev.Brand == "conf42":
		return fmt.Errorf("Snap prepares co-speakers for the in-person events only: this one is for you.")
	case !ev.Upcoming:
		return fmt.Errorf("The event is over.")
	case len(strings.Fields(e.After)) < 2 || len([]rune(e.After)) > 120 || fixEmailRe.MatchString(e.After) || fixPhoneRe.MatchString(e.After):
		return fmt.Errorf("The new speaker's full name did not come with the request: this one is for you.")
	case link != "" && !(strings.HasPrefix(link, "https://") && strings.Contains(strings.ToLower(link), "linkedin.com/in/")):
		return fmt.Errorf("The new speaker's link is not a LinkedIn profile address.")
	case addr != "" && fixEmailRe.FindString(addr) != addr:
		return fmt.Errorf("The new speaker's email address does not look like one.")
	case len([]rune(company)) > 120 || fixEmailRe.MatchString(company) || fixPhoneRe.MatchString(company):
		return fmt.Errorf("The new speaker's company does not look like one.")
	}
	id := sheetIDs(s.dir)[ev.Brand]
	if id == "" {
		return fmt.Errorf("Snap does not know this brand's sheet yet.")
	}
	tabs, err := s.sheets.Tabs(id)
	if err != nil {
		return err
	}
	tab, err := findTab(tabs, ev)
	if err != nil {
		return err
	}
	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return err
	}
	if len(vals) < 2 {
		return fmt.Errorf("The event's tab in the sheet is empty.")
	}
	p, err := locate(vals, ev.Brand, e.Speaker)
	if err != nil {
		return err
	}
	if !askerOK(asker.From, e.Speaker, vals[p.row], s.cfg.TeamDomains) {
		return fmt.Errorf("Snap could not tell that the asker is this speaker or the team: this one is for you.")
	}
	if !p.solo {
		return fmt.Errorf("The talk already has two speakers: this one is for you.")
	}
	ref, err := s.site.ProposeCoSpeaker(bridge.CoSpeaker{Key: e.key(), EventID: ev.ID, Speaker: e.Speaker, Thread: e.Thread,
		Name: e.After, LinkedIn: link, Email: addr, Company: company})
	if err != nil {
		return err
	}
	e.Sheet, e.Ref, e.Note = "proposed", ref, "Prepared in Snort: it waits for your click on the Speakers tab."
	proposalMoved(e, s.site.ProposalState(ref)) // a card clicked or set aside on an earlier read
	if e.Sheet == "failed" {
		return fmt.Errorf("%s", e.Note)
	}
	return nil
}

// proposeTalk checks the ask like a fix (the asker is the speaker or the
// team, the speaker has one row, the new title and abstract are plain text
// a website can show) and hands it to Snort, where it waits as a card for
// Mark's click. The sheet is only read.
func (s *Server) proposeTalk(e *FixEntry, ev bridge.LineupEvent, asker Asker, ask FixAsk) error {
	abstract := strings.TrimSpace(ask.Abstract)
	switch {
	case ev.Brand == "conf42":
		return fmt.Errorf("Snap prepares talk changes for the in-person events only: this one is for you.")
	case !ev.Upcoming:
		return fmt.Errorf("The event is over.")
	case e.After == "":
		return fmt.Errorf("The new talk's title did not come with the request: this one is for you.")
	}
	if err := fixValueOK("title", e.After); err != nil {
		return err
	}
	if abstract != "" {
		if err := fixValueOK("abstract", abstract); err != nil {
			return err
		}
	}
	id := sheetIDs(s.dir)[ev.Brand]
	if id == "" {
		return fmt.Errorf("Snap does not know this brand's sheet yet.")
	}
	tabs, err := s.sheets.Tabs(id)
	if err != nil {
		return err
	}
	tab, err := findTab(tabs, ev)
	if err != nil {
		return err
	}
	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return err
	}
	if len(vals) < 2 {
		return fmt.Errorf("The event's tab in the sheet is empty.")
	}
	p, err := locate(vals, ev.Brand, e.Speaker)
	if err != nil {
		return err
	}
	if !askerOK(asker.From, e.Speaker, vals[p.row], s.cfg.TeamDomains) {
		return fmt.Errorf("Snap could not tell that the asker is this speaker or the team: this one is for you.")
	}
	e.Before = cell(vals[p.row], colOf(vals[0], "title"))
	ref, err := s.site.ProposeTalk(bridge.TalkChange{Key: e.key(), EventID: ev.ID, Speaker: e.Speaker, Thread: e.Thread,
		Title: e.After, Abstract: abstract})
	if err != nil {
		return err
	}
	e.Sheet, e.Ref, e.Note = "proposed", ref, "Prepared in Snort: it waits for your click on the Speakers tab."
	proposalMoved(e, s.site.ProposalState(ref)) // a card clicked or set aside on an earlier read
	if e.Sheet == "failed" {
		return fmt.Errorf("%s", e.Note)
	}
	return nil
}

// proposeMove hands a waitlisted speaker's wish for another event to Snort,
// where it waits as a card for Mark's click. Snort holds the waitlist: it
// checks that the asker is that speaker (or the team). Nothing is read from
// or written to a sheet here.
func (s *Server) proposeMove(e *FixEntry, ev bridge.LineupEvent, asker Asker) error {
	switch {
	case ev.Brand == "conf42":
		return fmt.Errorf("Snap prepares moves to the in-person events only: this one is for you.")
	case !ev.Upcoming:
		return fmt.Errorf("The event is over.")
	case len(strings.Fields(e.Speaker)) < 2:
		return fmt.Errorf("The speaker's full name did not come with the request: this one is for you.")
	}
	ref, err := s.site.ProposeMove(bridge.TalkMove{Key: e.key(), EventID: ev.ID, Speaker: e.Speaker, Thread: e.Thread,
		Asker: asker.From.Address, Team: isTeam(asker.From.Address, s.cfg.TeamDomains)})
	if err != nil {
		return err
	}
	e.Sheet, e.Ref, e.Note = "proposed", ref, "Prepared in Snort: it waits for your click on the Speakers tab."
	proposalMoved(e, s.site.ProposalState(ref)) // a card clicked or set aside on an earlier read
	if e.Sheet == "failed" {
		return fmt.Errorf("%s", e.Note)
	}
	return nil
}

// --- the sheet ------------------------------------------------------------------

var (
	fixEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)
	fixPhoneRe = regexp.MustCompile(`\+\s?\(?\d[\d\s().\-]{7,}\d`)
)

// fixLimits: the fields Snap may change and how long a value may be.
var fixLimits = map[string]int{"job_title": 120, "company": 120, "title": 220, "abstract": 4000, "bio": 2500, "linkedin": 200, "twitter": 200}

func fixValueOK(field, v string) error {
	max, ok := fixLimits[field]
	switch {
	case !ok:
		return fmt.Errorf("Snap does not change this field.")
	case v == "":
		return fmt.Errorf("No new text came with the request.")
	case len([]rune(v)) > max:
		return fmt.Errorf("The new text is too long for Snap: this one is for you.")
	case fixEmailRe.MatchString(v) || fixPhoneRe.MatchString(v):
		return fmt.Errorf("The new text holds an email address or a phone number, which can't go on a website.")
	case strings.ContainsAny(v, "\r\n") && field != "abstract" && field != "bio":
		return fmt.Errorf("The new text has line breaks where one line is expected.")
	case (field == "linkedin" || field == "twitter") && !strings.HasPrefix(v, "https://"):
		return fmt.Errorf("The new link is not a full https:// address.")
	}
	return nil
}

func normTab(s string) string {
	return " " + strings.Join(strings.Fields(nonLetters.ReplaceAllString(strings.ToLower(s), " ")), " ") + " "
}

var cityAliases = map[string][]string{"san francisco": {"sf"}, "new york": {"nyc", "ny"}}

// findTab picks the event's tab. In-person tabs are named city, year and
// quarter ("London 2026 Q4"); Conf42's are named like the site's file.
func findTab(tabs []SheetTab, ev bridge.LineupEvent) (SheetTab, error) {
	var hits []SheetTab
	for _, t := range tabs {
		if ev.Brand == "conf42" {
			if ev.Tab != "" && strings.TrimSpace(t.Title) == ev.Tab {
				hits = append(hits, t)
			}
			continue
		}
		n := normTab(t.Title)
		city := strings.TrimSpace(normTab(ev.City))
		in := city != "" && strings.Contains(n, " "+city+" ")
		for _, a := range cityAliases[city] {
			in = in || strings.Contains(n, " "+a+" ")
		}
		if in && strings.Contains(n, " "+strconv.Itoa(ev.Year)+" ") && strings.Contains(n, " q"+strconv.Itoa(ev.Quarter)+" ") {
			hits = append(hits, t)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return SheetTab{}, fmt.Errorf("Snap found no tab for this event in the sheet.")
	}
	return SheetTab{}, fmt.Errorf("More than one tab fits this event in the sheet.")
}

func colOf(header []string, name string) int {
	for i, h := range header {
		if strings.EqualFold(strings.TrimSpace(h), name) {
			return i
		}
	}
	return -1
}

func cell(row []string, i int) string {
	if i < 0 || i >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[i])
}

// place is where a speaker sits on a tab.
type place struct {
	row   int  // in the tab, 0 = the header
	which int  // 1 = the first speaker of the talk, 2 = the second
	solo  bool // the talk has one speaker
}

// locate finds the one row of a speaker.
func locate(vals [][]string, brand, speaker string) (place, error) {
	header := vals[0]
	var hits []place
	for i := 1; i < len(vals); i++ {
		var names []string
		if brand == "conf42" {
			names = []string{cell(vals[i], colOf(header, "Name1")), cell(vals[i], colOf(header, "Name2"))}
			if names[1] == "" {
				names = names[:1]
			}
		} else {
			for _, n := range sites.SplitNames(cell(vals[i], colOf(header, "name"))) {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
		}
		for w, n := range names {
			if sameName(n, speaker) {
				hits = append(hits, place{row: i, which: w + 1, solo: len(names) == 1})
			}
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return place{}, fmt.Errorf("This speaker is not on the event's tab in the sheet.")
	}
	return place{}, fmt.Errorf("This speaker has more than one row on the event's tab: this one is for you.")
}

// fieldCol is the sheet column of a field for that speaker.
func fieldCol(header []string, brand, field string, p place) (int, error) {
	if p.which > 2 {
		return -1, fmt.Errorf("Snap only changes the first two speakers of a talk.")
	}
	n := strconv.Itoa(p.which)
	name := ""
	if brand == "conf42" {
		name = map[string]string{"job_title": "JobTitle" + n, "company": "Company" + n, "title": "Title", "abstract": "Abstract",
			"linkedin": "LinkedIn" + n, "twitter": "Twitter" + n}[field]
	} else {
		second := ""
		if p.which == 2 {
			second = "2"
		}
		name = map[string]string{"company": "organization", "title": "title", "abstract": "abstract", "bio": "bio",
			"linkedin": "linkedin" + second, "twitter": "twitter" + second}[field]
		if (field == "company" || field == "bio") && !p.solo {
			return -1, fmt.Errorf("Two speakers share this cell: this one is for you.")
		}
	}
	if name == "" {
		return -1, fmt.Errorf("This lineup has no such field.")
	}
	c := colOf(header, name)
	if c < 0 {
		return -1, fmt.Errorf("The sheet's tab has no column for this field.")
	}
	return c, nil
}

// askerOK: the asker is Mark's team, or the speaker: the address is on the
// speaker's own row, the sender's name is the speaker's, or the address
// carries the speaker's last name (people write from a second address).
// It is a check on Claude's reading, not proof of who wrote: a forged
// sender could pass it, which is why Snap only changes small things and
// logs each one with the old value.
func askerOK(a mail.Address, speaker string, row []string, team []string) bool {
	addr := strings.ToLower(strings.TrimSpace(a.Address))
	if addr == "" {
		return false
	}
	if isTeam(addr, team) {
		return true
	}
	for _, c := range row {
		if strings.Contains(strings.ToLower(c), addr) {
			return true
		}
	}
	if sameName(a.Name, speaker) {
		return true
	}
	f := strings.Fields(normName(speaker))
	if len(f) < 2 || len(f[len(f)-1]) < 4 {
		return false
	}
	local, _, _ := strings.Cut(addr, "@")
	hay := strings.ReplaceAll(normName(a.Name), " ", "") + " " + strings.ReplaceAll(normName(local), " ", "")
	return strings.Contains(hay, f[len(f)-1])
}

// sheetFix makes one change in the sheet, or says why not. It reads the tab
// right before writing and finds the row by the speaker's name (the sheets
// are sorted and edited by hand all day), and reads it back after.
func (s *Server) sheetFix(e *FixEntry, ev bridge.LineupEvent, asker Asker) error {
	id := sheetIDs(s.dir)[ev.Brand]
	if id == "" {
		return fmt.Errorf("Snap does not know this brand's sheet yet.")
	}
	if e.Kind != "edit" && e.Kind != "remove" {
		return fmt.Errorf("Snap does not do this kind of change.")
	}
	if e.Kind == "edit" {
		if err := fixValueOK(e.Field, e.After); err != nil {
			return err
		}
	}
	mu := sheetLock(id) // not while a new talk's row is going in (speakers.go)
	mu.Lock()
	defer mu.Unlock()
	tabs, err := s.sheets.Tabs(id)
	if err != nil {
		return err
	}
	tab, err := findTab(tabs, ev)
	if err != nil {
		return err
	}
	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return err
	}
	if len(vals) < 2 {
		return fmt.Errorf("The event's tab in the sheet is empty.")
	}
	p, err := locate(vals, ev.Brand, e.Speaker)
	if err != nil {
		return err
	}
	if !askerOK(asker.From, e.Speaker, vals[p.row], s.cfg.TeamDomains) {
		return fmt.Errorf("Snap could not tell that the asker is this speaker or the team: this one is for you.")
	}
	if e.Kind == "remove" {
		if !ev.Upcoming {
			return fmt.Errorf("The event is over: Snap removes speakers from upcoming events only.")
		}
		if !p.solo {
			return fmt.Errorf("The talk has two speakers: this one is for you.")
		}
		e.Before = cell(vals[p.row], colOf(vals[0], "Title"))
		if err := s.sheets.DeleteRow(id, tab.GID, p.row); err != nil {
			return err
		}
		e.Sheet = "done"
		return nil
	}
	col, err := fieldCol(vals[0], ev.Brand, e.Field, p)
	if err != nil {
		return err
	}
	e.Before = cell(vals[p.row], col)
	if e.Before == e.After {
		e.Sheet = "same"
		return nil
	}
	if err := s.sheets.SetCell(id, tab.Title, p.row, col, e.After); err != nil {
		return err
	}
	after, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return fmt.Errorf("The cell was written, but Snap could not read it back: check the row.")
	}
	if q, err := locate(after, ev.Brand, e.Speaker); err != nil || cell(after[q.row], col) != e.After {
		return fmt.Errorf("The sheet moved while Snap wrote: check this speaker's row.")
	}
	e.Sheet = "done"
	return nil
}

// --- the Fixed menu -----------------------------------------------------------

// FixRow is one line of the Fixed menu.
type FixRow struct {
	At      time.Time
	State   string // done, waiting, failed
	Title   string
	Before  string
	After   string
	Removed bool
	Steps   string
	Note    string
	SiteURL string
	Gmail   string
}

var fieldNames = map[string]string{"job_title": "job title", "company": "company", "title": "talk title", "abstract": "abstract",
	"bio": "bio", "linkedin": "LinkedIn", "twitter": "Twitter"}

func (s *Server) fixRows() []FixRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []FixRow
	for i := len(s.fixes.Log) - 1; i >= 0 && len(out) < fixShow; i-- {
		e := s.fixes.Log[i]
		r := FixRow{At: e.At, Note: e.Note, SiteURL: e.SiteURL, Before: clip(e.Before, 140), After: clip(e.After, 140),
			Gmail: "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#all/" + e.Thread}
		event := e.Event
		if event == "" {
			event = e.EventID
		}
		if e.Kind == "remove" {
			r.Removed, r.Title = true, event+": "+e.Speaker+" taken off the lineup"
		} else if e.Kind == "cospeaker" {
			r.Title = event + ": " + e.Speaker + ", co-speaker"
		} else if e.Kind == "talk" {
			r.Title = event + ": " + e.Speaker + ", new talk"
		} else if e.Kind == "move" {
			r.Title = event + ": " + e.Speaker + ", from the waitlist"
		} else {
			r.Title = event + ": " + e.Speaker + ", " + fieldNames[e.Field]
		}
		var steps []string
		switch {
		case e.Sheet == "proposed":
			r.State = "waiting"
			steps = append(steps, "prepared in Snort, waiting for your click")
		case !e.sheetOK():
			r.State = "failed"
			r.Title = strings.Replace(r.Title, " taken off the lineup", ", removal", 1)
			steps = append(steps, "not done")
		case e.complete():
			r.State = "done"
		default:
			r.State = "waiting"
		}
		if e.Sheet == "done" && (e.Kind == "cospeaker" || e.Kind == "move") {
			steps = append(steps, "added in Snort")
		} else if e.Sheet == "done" && e.Kind == "talk" {
			steps = append(steps, "changed in Snort")
		} else if e.Sheet == "done" {
			steps = append(steps, "sheet changed")
		} else if e.Sheet == "same" {
			steps = append(steps, "sheet already said so")
		}
		switch e.Site {
		case "pushed":
			steps = append(steps, "website updated")
		case "same":
			steps = append(steps, "website up to date")
		case "waiting":
			steps = append(steps, "website waiting")
		}
		if e.Reacted {
			heart := e.Emoji
			if heart == "" {
				heart = brandHeart(e.EventID)
			}
			steps = append(steps, heart+" sent")
		}
		if e.Read {
			steps = append(steps, "marked read")
		}
		if e.complete() && !e.Reacted && !e.All {
			steps = append(steps, "the mail asks for more, so it is still yours")
		}
		if e.Asker != "" {
			steps = append(steps, "asked by "+e.Asker)
		}
		r.Steps = strings.Join(steps, " · ")
		out = append(out, r)
	}
	return out
}

func (s *Server) fixOff() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fixes.Off
}

// handleFixToggle: Mark pauses or resumes the fixes.
func (s *Server) handleFixToggle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.fixes.Off = r.FormValue("on") != "1"
	s.saveFixesLocked()
	s.mu.Unlock()
	back(w, r)
}
