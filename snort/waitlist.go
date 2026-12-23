package snort

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sreday/badger/bridge"
)

// The waitlist (Marek 2026-12-23: "Add a button move to the waitlist").
// A new speaker's card has a third button next to Add and Skip. One click:
//
//  1. the talk goes into the event's tab as the last row, status "draft"
//     (a draft row is never shown on the website);
//  2. an email to the speaker is left in Gmail as a draft and sent by Snort
//     an hour later, like the onboarding email: deleting the draft cancels
//     it, editing it changes what goes out. It says the lineup filled up
//     faster than we anticipated, that we stay in touch, and that a spot at
//     another upcoming event is theirs; it lists the brand's next events
//     that still have room;
//  3. the speaker's mail is marked read and the card moves to the page's
//     "On the waitlist" list.
//
// From there two roads lead back to a lineup, each one click:
//   - room opens up at the same event: "Add to the website" on the list
//     turns the draft row into a talk and goes the usual road;
//   - the speaker answers the email with another event: Snap, reading the
//     reply, hands it over (bridge.Lineups.ProposeMove) and a card for that
//     event shows up with the same talk, ready for Add.

const (
	tWaitlist     = "waitlist"
	waitlistDelay = onboardingDelay
	// waitlistLead: an event sooner than this is not offered to a speaker
	// on the waitlist (its day is planned).
	waitlistLead   = 14 * 24 * time.Hour
	waitlistOffers = 5
	waitlistShown  = 30
)

// waitlist is what a card knows about its way to the waitlist.
type waitlist struct {
	Subject string    `json:"subject,omitempty"` // the email's subject, fixed when the draft is made
	Asked   time.Time `json:"asked,omitempty"`   // the draft was asked for then (on disk before the call)
	Due     time.Time `json:"due,omitempty"`     // Snort sends the draft then
	Msg     string    `json:"msg,omitempty"`     // the sent mail's id; "none" = the draft was deleted, no mail went out
	At      time.Time `json:"at,omitempty"`      // on the waitlist since
}

// moved marks a card made from a waitlisted talk for another event.
type moved struct {
	From  string `json:"from"`  // the waitlisted card's id
	Event string `json:"event"` // the event it waited for
	Key   string `json:"key"`   // the asker's side's key: one ask, one card
}

// canWaitlist: a new speaker's card that was not added yet.
func canWaitlist(t *talk) bool {
	return t.Amend == nil && t.Moved == nil && t.Wait == nil && !t.Redo && !t.Test &&
		(t.State == tWaiting || t.State == tNeeds && (t.Step == "" || t.Auto && t.Step == "headshot"))
}

func waitlistEmails(t *talk) []string {
	var out []string
	for _, p := range t.People {
		if e := strings.TrimSpace(p.Email); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// handleSpeakersWaitlist: the click on "Move to the waitlist".
func (s *Server) handleSpeakersWaitlist(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	ev := Event{}
	s.sp.mu.Lock()
	t := s.talkByID(id)
	if t != nil {
		s.sp.mu.Unlock()
		ev, _ = s.event(t.EventID) // never under the speakers' lock
		s.sp.mu.Lock()
		t = s.talkByID(id)
	}
	why := ""
	switch {
	case t == nil:
		why = "Nothing was moved: that card is no longer on the tab."
	case t.State == tWaitlist || t.Wait != nil && t.State == tWorking:
		why = "Nothing was moved: this speaker is on the waitlist already."
	case !canWaitlist(t):
		why = "Nothing was moved: only a new speaker who was not added yet can go to the waitlist."
	case ev.ID == "" || ev.Brand == "conf42" || !ev.Upcoming(s.now()):
		why = "Nothing was moved: the event is over or no longer listed."
	case len(waitlistEmails(t)) == 0:
		why = "Nothing was moved: the card has no email address for the waitlist email."
	default:
		for _, e := range waitlistEmails(t) {
			if !validEmail(e) {
				why = "Nothing was moved: \"" + e + "\" is not an email address."
			}
		}
	}
	if why == "" {
		t.State, t.Step, t.Note, t.Auto, t.Batch, t.Updated = tWorking, "wl-sheet", "", false, "", s.now()
		t.FailSince = time.Time{}
		t.Wait = &waitlist{}
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	if why != "" {
		nothingDone(w, "waitlist", why)
		return
	}
	s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "waitlist"})
}

// stepWaitSheet writes the talk as the tab's last row, status draft: no day
// and no track (it has no slot), the photo only when the headshot is made.
func (s *Server) stepWaitSheet(t *talk) (string, string, bool) {
	if s.sp.sheet == nil {
		return "", "Snap is not connected.", true
	}
	if r := s.sp.sheet.SheetReady(); r != "" {
		return "", r, true
	}
	header, rows, err := s.sp.sheet.TalkRows(t.EventID)
	if err != nil {
		return s.retry(t, err)
	}
	for _, r := range rows {
		if c := colIndex(header, "name"); c >= 0 && c < len(r) && sameName(r[c], joinNames(t.People)) {
			return "wl-mail", "", false // already there (an earlier try, or someone typed it)
		}
	}
	cells := talkCells(t, header, rows, 1, 1)
	delete(cells, "day")
	delete(cells, "track")
	cells["status"] = "draft"
	if !t.HeadReady {
		delete(cells, "photo")
	}
	if _, err := s.sp.sheet.AppendTalk(t.EventID, cells); err != nil {
		return s.retry(t, err)
	}
	return "wl-mail", "", false
}

// notOnStage: a row that holds no slot.
var notOnStage = regexp.MustCompile(`(?i)draft|reject|declin|waitlist|backup|maybe|cancel`)

// talksPerSlot: the talks on an event's tab per day and track. ok = false:
// the tab could not be read (an event without a tab yet has all its room).
func (s *Server) talksPerSlot(ev Event) (per float64, ok bool) {
	if s.sp.sheet == nil {
		return 0, false
	}
	header, rows, err := s.sp.sheet.TalkRows(ev.ID)
	if err != nil {
		return 0, false
	}
	nc, sc := colIndex(header, "name"), colIndex(header, "status")
	n := 0
	for _, r := range rows {
		if strings.TrimSpace(at(r, nc)) != "" && !notOnStage.MatchString(at(r, sc)) {
			n++
		}
	}
	return float64(n) / float64(max(ev.Days, 1)*max(ev.Tracks, 1)), true
}

// offersFor lists the events the waitlist email names: the same brand's
// next in-person events (the topic fits the brand), at least waitlistLead
// away, that have room. Room is measured against the event that just filled
// up: an event with as many talks per day and track as that one is full too.
func (s *Server) offersFor(ev Event) []Event {
	s.mu.Lock()
	all := append([]Event(nil), s.events[ev.Brand]...)
	s.mu.Unlock()
	full, known := s.talksPerSlot(ev)
	var out []Event
	for _, o := range all {
		day, err := time.Parse(dayFmt, o.Day)
		if o.ID == ev.ID || o.Brand == "conf42" || err != nil || day.Before(s.now().Add(waitlistLead)) {
			continue
		}
		if per, ok := s.talksPerSlot(o); ok && known && full > 0 && per >= full {
			continue
		}
		out = append(out, o)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Day < out[b].Day })
	if len(out) > waitlistOffers {
		out = out[:waitlistOffers]
	}
	return out
}

// waitlistSubject is the email's subject.
func waitlistSubject(ev Event) string { return "Your talk at " + ev.Name }

// waitlistText is the email, as plain text. The wording is Marek's brief of
// 2026-12-23; he edits the draft when one speaker needs other words.
func waitlistText(t *talk, ev Event, offers []Event) string {
	var names []string
	for _, p := range t.People {
		names = append(names, firstName(p.Name))
	}
	talk := "your talk"
	if t.Title != "" {
		talk = "your talk \"" + t.Title + "\""
	}
	brand := brandNames[ev.Brand]
	where := "in " + ev.City + " or another location"
	if ev.City == "" {
		where = "in the same city or another location"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Hey %s,\n\n", strings.Join(names, " and "))
	fmt.Fprintf(&b, "Thanks a lot for sending %s for %s.\n\n", talk, ev.Name)
	b.WriteString("The lineup filled up faster than we anticipated, so we can't fit it in right now. You're on our waitlist and we'll stay in touch: if a slot opens up, you'll be the first to know.\n\n")
	if len(offers) > 0 {
		fmt.Fprintf(&b, "Either way, you have a guaranteed spot at another upcoming %s event, %s. These are coming up next:\n\n", brand, where)
		for _, o := range offers {
			line := "- " + o.Name
			if d, err := time.Parse(dayFmt, o.Day); err == nil {
				line += " (" + d.Format("January 2 2006") + ")"
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\nIf one of them works for you, just reply with the one you'd like and we'll move your talk there.\n\n")
	} else {
		fmt.Fprintf(&b, "Either way, you have a guaranteed spot at one of our next %s events, %s. I'll get back to you as soon as the next dates are out.\n\n", brand, where)
	}
	b.WriteString("Kind regards,\nMark\n")
	return b.String()
}

// waitlistSent finds the card's waitlist email in Sent ("" = not there).
func (s *Server) waitlistSent(t *talk, emails []string) (string, error) {
	q := fmt.Sprintf(`in:sent subject:"%s" after:%d`, strings.ReplaceAll(t.Wait.Subject, `"`, ""), t.Wait.Asked.Add(-time.Minute).Unix())
	for _, e := range emails {
		q += " to:" + e
	}
	ids, err := s.sp.mail.MailIDs(q, 1)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	return ids[0], nil
}

// stepWaitMail leaves the email in Gmail as a draft, due in an hour. Once
// per card: that the draft was asked for is on disk before the call, so a
// restart in between looks for the draft instead of making a second one.
func (s *Server) stepWaitMail(t *talk) (string, string, bool) {
	if !t.Wait.Due.IsZero() {
		return "wl-sent", "", false
	}
	if s.sp.mail == nil {
		return "", "Snap is not connected.", true
	}
	ev, ok := s.event(t.EventID)
	if !ok {
		return "", "Snort no longer lists this event.", true
	}
	emails := waitlistEmails(t)
	if len(emails) == 0 {
		return "", "No email address for the waitlist email.", true
	}
	if !t.Wait.Asked.IsZero() {
		d, err := s.sp.mail.WaitingDraft(t.Wait.Subject, emails)
		if err != nil {
			return s.retry(t, err)
		}
		msg := ""
		if d == "" {
			if msg, err = s.waitlistSent(t, emails); err != nil {
				return s.retry(t, err)
			}
		}
		if d != "" || msg != "" {
			log.Printf("snort: speakers: the waitlist draft was already made before a restart, not made again")
			s.persist(t, func(t *talk) { t.Wait.Due, t.Wait.Msg = t.Wait.Asked.Add(waitlistDelay), msg })
			return "wl-sent", "", false
		}
	}
	subject := waitlistSubject(ev)
	text := waitlistText(t, ev, s.offersFor(ev))
	s.persist(t, func(t *talk) { t.Wait.Subject, t.Wait.Asked = subject, s.now() })
	if _, err := s.sp.mail.DraftMail(bridge.NewMail{To: emails, Subject: subject, Text: text}); err != nil {
		return s.retry(t, err) // Asked stays: the draft may have been made before the answer got lost
	}
	s.persist(t, func(t *talk) { t.Wait.Due = t.Wait.Asked.Add(waitlistDelay) })
	return "wl-sent", "", false
}

// stepWaitSent sends the draft at its due time. A draft that is gone and
// not in Sent was deleted: that cancels the email, and the card goes on.
func (s *Server) stepWaitSent(t *talk) (string, string, bool) {
	if t.Wait.Msg != "" {
		return "wl-read", "", false
	}
	if s.now().Before(t.Wait.Due) {
		return "", "waitlist email scheduled: deleting the Gmail draft cancels it", false
	}
	emails := waitlistEmails(t)
	d, err := s.sp.mail.WaitingDraft(t.Wait.Subject, emails)
	if err != nil {
		return s.retry(t, err)
	}
	if d != "" {
		msg, sent, err := s.sp.mail.SendDraft(d)
		if err != nil {
			return s.retry(t, err)
		}
		if !sent {
			return "", "waiting for the waitlist email to go out", false
		}
		if msg == "" {
			msg = "sent:" + d
		}
		s.persist(t, func(t *talk) { t.Wait.Msg = msg })
		log.Printf("snort: speakers: waitlist email sent by Snort at its due time")
		return "wl-read", "", false
	}
	msg, err := s.waitlistSent(t, emails)
	if err != nil {
		return s.retry(t, err)
	}
	if msg == "" {
		msg = "none"
		log.Printf("snort: speakers: the waitlist draft was deleted, no email went out")
	}
	s.persist(t, func(t *talk) { t.Wait.Msg = msg })
	return "wl-read", "", false
}

// stepWaitRead marks the speaker's mail read and puts the card on the list.
func (s *Server) stepWaitRead(t *talk) (string, string, bool) {
	if t.Thread != "" && t.ReadAt.IsZero() {
		if err := s.sp.mail.MarkThreadRead(t.Thread); err != nil {
			return s.retry(t, err)
		}
		t.ReadAt = s.now()
	}
	t.Wait.At = s.now()
	note := "draft row in the sheet, waitlist email sent"
	if t.Wait.Msg == "none" {
		note = "draft row in the sheet, no email (the draft was deleted)"
	}
	s.record(Entry{What: "speaker", Event: t.EventName, Result: "waitlisted", Note: note})
	return tWaitlist, "", false
}

// offWaitlist turns the talk's draft row into a talk: room opened up and
// Marek clicked Add on the waitlist. The row gets a day and a track like a
// new talk, and its photo when the cell is still blank.
func (s *Server) offWaitlist(t *talk, header []string, rows [][]string, row []string) error {
	name := strings.TrimSpace(at(row, colIndex(header, "name")))
	fix := func(column, after string) error {
		c := colIndex(header, column)
		if c < 0 || after == "" {
			return nil
		}
		return s.sp.sheet.FixTalkCell(t.EventID, name, column, strings.TrimSpace(at(row, c)), after)
	}
	days, tracks := 1, 1
	if ev, ok := s.event(t.EventID); ok {
		days, tracks = ev.Days, ev.Tracks
	}
	day, track := quietSlot(header, rows, days, tracks)
	for _, ch := range [][2]string{{"day", day}, {"track", track}, {"photo", t.headshotName()}} {
		if c := colIndex(header, ch[0]); c >= 0 && strings.TrimSpace(at(row, c)) == "" {
			if err := fix(ch[0], ch[1]); err != nil {
				return err
			}
		}
	}
	if c := colIndex(header, "status"); c >= 0 && strings.Contains(strings.ToLower(at(row, c)), "draft") {
		return fix("status", "talk") // last: until then the row stays off the website
	}
	return nil
}

// ProposeMove makes a card for another event from a talk on the waitlist
// (bridge.Lineups): the speaker answered the waitlist email with the event
// they would like. Nothing changes until the card is clicked.
func (s *Server) ProposeMove(c bridge.TalkMove) (string, error) {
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
		return "", fmt.Errorf("Snort moves talks to the in-person events only: this one is for you.")
	case !ev.Upcoming(s.now()):
		return "", fmt.Errorf("The event is over.")
	}
	s.sp.mu.Lock()
	var src *talk
	for _, t := range s.sp.st.Talks {
		if t.State != tWaitlist || t.Wait == nil || t.EventID == ev.ID {
			continue
		}
		named, asked := false, c.Team
		for _, p := range t.People {
			named = named || sameName(p.Name, c.Speaker)
			asked = asked || c.Asker != "" && strings.EqualFold(strings.TrimSpace(p.Email), strings.TrimSpace(c.Asker))
		}
		if named && asked && (src == nil || t.Wait.At.After(src.Wait.At)) {
			src = t
		}
	}
	var cp talk
	if src != nil {
		cp = *src
		cp.People = append([]person(nil), src.People...)
	}
	s.sp.mu.Unlock()
	if src == nil {
		return "", fmt.Errorf("Nobody by that name and address is on Snort's waitlist: this one is for you.")
	}
	if s.onLineup(ev, cp.People) {
		return "", fmt.Errorf("The speaker is already on that event's lineup or sheet.")
	}
	now := s.now()
	t := &talk{ID: id, Thread: c.Thread, Source: "waitlist", EventID: ev.ID, EventName: ev.Name, Brand: ev.Brand,
		Title: cp.Title, Abstract: cp.Abstract, People: cp.People, At: now, Updated: now,
		State: tWaiting, Auto: true, Moved: &moved{From: cp.ID, Event: cp.EventName, Key: c.Key}}
	// The photos the speaker sent come along: the headshot is made (or found
	// on the sites) for the new event's brand like for any new card.
	dir := s.talkDir(id)
	os.MkdirAll(dir, 0o700)
	if files, err := os.ReadDir(s.talkDir(cp.ID)); err == nil {
		for _, f := range files {
			if !strings.HasPrefix(f.Name(), "original-") {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(s.talkDir(cp.ID), f.Name())); err == nil {
				os.WriteFile(filepath.Join(dir, f.Name()), data, 0o600)
			}
		}
	}
	s.sp.mu.Lock()
	if s.talkByID(id) == nil {
		s.sp.st.Talks = append(s.sp.st.Talks, t)
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	log.Printf("snort: speakers: a move from the waitlist asked by mail is on the tab")
	s.kickSpeakers()
	return id, nil
}

// movedDone: the moved talk is on its new event's website. The card it came
// from leaves the waitlist.
func (s *Server) movedDone(t *talk) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if o := s.talkByID(t.Moved.From); o != nil && o.State == tWaitlist {
		o.State, o.Note, o.Updated = tSkipped, "Moved to "+t.EventName+".", s.now()
		s.saveSpeakersLocked()
	}
}
