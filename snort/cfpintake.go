package snort

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// cfp.ninja confirmations straight from its database (Marek 2026-12-01:
// "move the headshot trigger to a speaker confirming their talk on the
// platform, and have the email as a double-check"). Every minute Snort asks
// cfp.ninja (read-only, the SNORE_CFP_DB login) for talks whose speakers
// confirmed attendance; each becomes a card at once, with the photo from
// the proposal, so its headshot starts within a minute of the click.
//
// The "Confirmed - <Name> - <Event>" mail is the double-check: when it
// arrives, it is matched to the card (same event, same speakers) and only
// gives the card its Gmail thread, for "mark read" at the end. A mail with
// no card (the database could not be read) still makes one, as before; the
// database then finds the card and leaves it alone.

const cfpLookback = 14 * 24 * time.Hour // the first run, and the furthest back ever

type cfpSpeaker struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Bio      string `json:"bio"`
	JobTitle string `json:"job_title"`
	LinkedIn string `json:"linkedin"`
	Company  string `json:"company"`
	Primary  bool   `json:"primary"`
	Photo    string `json:"photo"`
}

type cfpConfirmed struct {
	ID              uint
	Title, Abstract string
	Speakers        []cfpSpeaker
	At              time.Time
	Event           string
}

// cfpSelect is the intake's one query. It names cfp.ninja's tables and
// columns (another repo): the start-up check runs it once with LIMIT 0, so
// a missing right or a renamed column shows in the first minute of a deploy.
const cfpSelect = `SELECT p.id, p.title, p.abstract, p.speakers, p.attendance_confirmed_at, e.name
		FROM proposals p JOIN events e ON e.id = p.event_id
		WHERE p.deleted_at IS NULL AND p.attendance_confirmed AND p.attendance_confirmed_at > $1
		ORDER BY p.attendance_confirmed_at LIMIT `

// cfpConfirmations reads the talks confirmed since a moment.
var cfpConfirmations = func(since time.Time) ([]cfpConfirmed, error) { return cfpRead(since, 100) }

// cfpProbe runs the intake's query for no rows: nil = the database takes it.
var cfpProbe = func() error {
	_, err := cfpRead(time.Now(), 0)
	return err
}

func cfpRead(since time.Time, limit int) ([]cfpConfirmed, error) {
	dsn := cfpDB()
	if dsn == "" {
		return nil, fmt.Errorf("no cfp.ninja login")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, cfpSelect+strconv.Itoa(limit), since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cfpConfirmed
	for rows.Next() {
		var c cfpConfirmed
		var raw []byte
		if rows.Scan(&c.ID, &c.Title, &c.Abstract, &raw, &c.At, &c.Event) != nil {
			continue
		}
		json.Unmarshal(raw, &c.Speakers)
		out = append(out, c)
	}
	return out, rows.Err()
}

// cfpLog: when the "not readable" line was last logged (at most hourly; a
// restart logs the next failure at once).
type cfpLog struct {
	cfpLogMu   sync.Mutex
	cfpFailLog time.Time
	cfpProblem string    // why the database refuses the read ("" = it does not), for the page
	started    time.Time // when this process started, for "no good read since"
}

// cfpStale: a last good read older than this shows on the Speakers page.
const cfpStale = 15 * time.Minute

// cfpStartCheck runs the intake's query once at start and says in one line
// whether the database takes it (2026-12-01: the intake shipped with a login
// that had no right on the table, and said nothing for 2.5 hours).
func (s *Server) cfpStartCheck() {
	if cfpDB() == "" {
		log.Printf("snort: cfp.ninja: start-up check: no login set, confirmations come by mail only")
		return
	}
	err := cfpProbe()
	if err == nil {
		log.Printf("snort: cfp.ninja: start-up check ok: the database takes the intake's query")
		return
	}
	kind := errKind(err)
	hint := ""
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "42501":
			hint = ": the login has no SELECT right on proposals and events (a GRANT on cfp.ninja's database fixes it)"
		case "42703", "42P01":
			hint = ": cfp.ninja's tables changed, the intake's query must follow"
		}
		s.cfpLogMu.Lock()
		s.cfpProblem = "cfp.ninja's database refuses Snort's read (" + kind + "): confirmations come by mail only."
		s.cfpLogMu.Unlock()
	}
	log.Printf("snort: cfp.ninja: START-UP CHECK FAILED (%s)%s; confirmations come by mail only until this is fixed", kind, hint)
}

// cfpStaleLine is the page's small line about an old read ("" = fresh, or
// no login set).
func (s *Server) cfpStaleLine(checked time.Time) string {
	if cfpDB() == "" {
		return ""
	}
	now := s.now()
	if checked.IsZero() {
		if now.Sub(s.started) > cfpStale {
			return "cfp.ninja: no good read since Snort started"
		}
		return ""
	}
	age := now.Sub(checked)
	switch {
	case age <= cfpStale:
		return ""
	case age < 2*time.Hour:
		return fmt.Sprintf("cfp.ninja: last good read %d minutes ago", int(age/time.Minute))
	case age < 48*time.Hour:
		return fmt.Sprintf("cfp.ninja: last good read %d hours ago", int(age/time.Hour))
	}
	return fmt.Sprintf("cfp.ninja: last good read %d days ago", int(age/(24*time.Hour)))
}

// --- Pending and skips ----------------------------------------------------------
//
// A confirmation for an event Snort does not list yet (a new event, or the
// events could not be read) used to be marked seen and was gone for good.
// It now waits in DataDir/snort/pending.json and is tried again every
// minute and whenever the event list changes, for pendingKeep; a mail in
// the same spot is left unseen and read again at the next sweep. Every
// confirmation or mail that makes no card is counted by reason code in
// speakers.json ("skips") and logged once, codes and counts only.

const (
	pendingKeep = 14 * 24 * time.Hour
	pendingMax  = 200
)

// Reason codes.
const (
	whyUnknownEvent = "unknown-event" // waits on the pending list
	whyConf42       = "conf42"
	whyPastEvent    = "past-event"
	whyNoPeople     = "no-people"
	whyOnLineup     = "on-lineup"
	whyNotAForm     = "not-a-submission" // a reply, or a subject that is no form
	whyHasCard      = "has-card"         // the other source made the card first: the double-check, working as meant
	whyExpired      = "expired"          // waited pendingKeep, the event never came
	whyPendingFull  = "pending-full"
	whyOtherEvent   = "other-event" // not one of our brands: another organiser's event on cfp.ninja
)

// brandOfName is the brand an event's name starts with ("SREday Newtown
// 2027 Q2" is sreday's), or "" when it is none of ours.
func brandOfName(name string) string {
	k := strings.ToLower(strings.TrimSpace(name))
	for _, b := range brandOrder {
		if strings.HasPrefix(k, strings.ToLower(brandNames[b])) {
			return b
		}
	}
	return ""
}

type pendingCFP struct {
	First time.Time    `json:"first"`
	C     cfpConfirmed `json:"c"`
}

type pendingState struct {
	CFP  []pendingCFP         `json:"cfp,omitempty"`
	Mail map[string]time.Time `json:"mail,omitempty"` // message id -> first seen
}

func (s *Server) pendingPath() string { return filepath.Join(s.dir, "pending.json") }

// A waiting confirmation's photos go to files (DataDir/snort/pending/) and
// leave memory: a photo is megabytes, the server has 1 GB, and a
// confirmation for an event of another brand waits its full two weeks.
const pendingPhoto = "pending:"

func (s *Server) pendingPhotoFile(id uint, k int) string {
	return filepath.Join(s.dir, "pending", fmt.Sprintf("cfp-%d-%d", id, k))
}

func (s *Server) parkPhotos(c *cfpConfirmed) {
	c.Speakers = append([]cfpSpeaker(nil), c.Speakers...)
	for k := range c.Speakers {
		data, ok := dataURLBytes(c.Speakers[k].Photo)
		c.Speakers[k].Photo = ""
		if ok {
			p := s.pendingPhotoFile(c.ID, k)
			os.MkdirAll(filepath.Dir(p), 0o700)
			if os.WriteFile(p, data, 0o600) == nil {
				c.Speakers[k].Photo = pendingPhoto
			}
		}
	}
}

func (s *Server) dropParkedPhotos(c cfpConfirmed) {
	for k := range c.Speakers {
		os.Remove(s.pendingPhotoFile(c.ID, k))
	}
}

// photoOf is a speaker's photo: from the proposal, or parked on disk.
func (s *Server) photoOf(c cfpConfirmed, k int) ([]byte, bool) {
	if c.Speakers[k].Photo == pendingPhoto {
		data, err := os.ReadFile(s.pendingPhotoFile(c.ID, k))
		return data, err == nil && len(data) > 0
	}
	return dataURLBytes(c.Speakers[k].Photo)
}

// savePendingLocked writes the pending list; the caller holds sp.mu.
func (s *Server) savePendingLocked() { writeJSON(s.pendingPath(), s.sp.pend) }

// skipLocked counts one confirmation or mail that made no card, and logs it
// once. The caller holds sp.mu.
func (s *Server) skipLocked(source, why string) {
	if s.sp.st.Skips == nil {
		s.sp.st.Skips = map[string]int{}
	}
	key := source + ":" + why
	s.sp.st.Skips[key]++
	switch why {
	case whyHasCard:
		// not a loss: no line
	case whyUnknownEvent:
		log.Printf("snort: speakers: %s kept waiting (%s), %d so far", source, why, s.sp.st.Skips[key])
	default:
		log.Printf("snort: speakers: %s not used (%s), %d so far", source, why, s.sp.st.Skips[key])
	}
}

// retryPending tries the waiting confirmations again: one whose event is
// now listed becomes a card (or is settled with its reason), one that
// waited pendingKeep is dropped with a line.
func (s *Server) retryPending() {
	s.sp.mu.Lock()
	list := append([]pendingCFP(nil), s.sp.pend.CFP...)
	s.sp.mu.Unlock()
	if len(list) == 0 {
		return
	}
	var keep []pendingCFP
	found, added := 0, 0
	for _, p := range list {
		t, why := s.cfpCard(p.C)
		if why == whyUnknownEvent {
			if s.now().Sub(p.First) > pendingKeep {
				why = whyExpired
			} else {
				keep = append(keep, p)
				continue
			}
		} else {
			found++
		}
		if s.settleCFP(p.C, t, why) {
			added++
		}
		s.dropParkedPhotos(p.C)
	}
	if len(keep) == len(list) {
		return
	}
	s.sp.mu.Lock()
	// keep what arrived meanwhile
	for _, p := range s.sp.pend.CFP {
		known := false
		for _, q := range list {
			known = known || q.C.ID == p.C.ID
		}
		if !known {
			keep = append(keep, p)
		}
	}
	s.sp.pend.CFP = keep
	s.savePendingLocked()
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	if found > 0 {
		log.Printf("snort: cfp.ninja: %d waiting confirmations found their event, %d new cards", found, added)
	}
	if added > 0 {
		go s.kickSpeakers()
	}
}

// settleCFP ends a confirmation: its card goes on the tab (true), or the
// reason it made none is counted. It is seen from here on.
func (s *Server) settleCFP(c cfpConfirmed, t *talk, why string) bool {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	s.sp.st.Seen[cfpTalkID(c.ID)] = true
	if t != nil {
		if s.sameTitleLocked(t.EventID, t.People, t.Title) == nil { // another talk of the same speaker is its own card: Marek picks one
			s.sp.st.Talks = append(s.sp.st.Talks, t)
			return true
		}
		os.RemoveAll(s.talkDir(t.ID)) // the mail was first: leave its card
		why = whyHasCard
	}
	s.skipLocked("confirmation", why)
	return false
}

// eventsChanged: the event list is not what it was. Waiting confirmations
// are tried at once, and the next mail check looks two weeks back, so a
// waiting mail is read again.
func (s *Server) eventsChanged() {
	s.sp.mu.Lock()
	waiting := len(s.sp.pend.CFP) + len(s.sp.pend.Mail)
	s.sp.st.Swept = time.Time{}
	s.sp.mu.Unlock()
	if waiting > 0 {
		log.Printf("snort: speakers: the event list changed, %d waiting confirmations and mails are tried again", waiting)
	}
	s.retryPending()
}

// errKind says what kind of failure it was, and nothing else (no host,
// login or query text in the log: the repo and its logs are public).
func errKind(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		return "database error " + pg.Code + ": " + pg.Message // schema wording only, never data
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.Contains(err.Error(), "no cfp.ninja login"):
		return "no login set"
	default:
		return "connect"
	}
}

func cfpTalkID(id uint) string { return fmt.Sprintf("cfp-%d", id) }

// cfpIntake turns new confirmations into cards.
func (s *Server) cfpIntake() {
	s.retryPending() // also when the database cannot be read: these are on disk
	s.sp.mu.Lock()
	since := s.sp.st.CFPSince
	s.sp.mu.Unlock()
	if floor := s.now().Add(-cfpLookback); since.Before(floor) {
		since = floor
	}
	list, err := cfpConfirmations(since)
	if err != nil {
		s.cfpLogMu.Lock()
		quiet := !s.cfpFailLog.IsZero() && s.now().Sub(s.cfpFailLog) < time.Hour
		if !quiet {
			s.cfpFailLog = s.now()
		}
		s.cfpLogMu.Unlock()
		if !quiet {
			log.Printf("snort: cfp.ninja: database not readable (%s), the mail still brings confirmations", errKind(err))
		}
		return
	}
	s.cfpLogMu.Lock()
	if s.cfpProblem != "" {
		s.cfpProblem = ""
		log.Printf("snort: cfp.ninja: the database takes the read again")
	}
	s.cfpLogMu.Unlock()
	s.sp.mu.Lock()
	s.sp.st.CFPChecked = s.now()
	s.sp.mu.Unlock()
	added := 0
	for _, c := range list {
		id := cfpTalkID(c.ID)
		s.sp.mu.Lock()
		seen := s.sp.st.Seen[id]
		for _, p := range s.sp.pend.CFP {
			seen = seen || p.C.ID == c.ID
		}
		s.sp.mu.Unlock()
		if !seen {
			t, why := s.cfpCard(c)
			if why == whyUnknownEvent {
				// Not seen, not lost: it waits on disk for its event.
				s.sp.mu.Lock()
				if len(s.sp.pend.CFP) < pendingMax {
					s.parkPhotos(&c)
					s.sp.pend.CFP = append(s.sp.pend.CFP, pendingCFP{First: s.now(), C: c})
					s.savePendingLocked()
					s.skipLocked("confirmation", why)
				} else {
					s.sp.st.Seen[id] = true
					s.skipLocked("confirmation", whyPendingFull)
				}
				s.sp.mu.Unlock()
			} else if s.settleCFP(c, t, why) {
				added++
			}
		}
		s.sp.mu.Lock()
		if c.At.After(s.sp.st.CFPSince) {
			s.sp.st.CFPSince = c.At // a waiting one is kept whole in pending.json
		}
		s.sp.mu.Unlock()
	}
	s.sp.mu.Lock()
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	if added > 0 {
		log.Printf("snort: cfp.ninja: %d confirmed", added)
		go s.kickSpeakers()
	}
}

// cfpCard is the card for a confirmation, or the reason code why it makes
// none: the event is not listed (yet), is Conf42's or past, nobody is
// named, or the speakers are already on the lineup.
func (s *Server) cfpCard(c cfpConfirmed) (*talk, string) {
	ev, ok := s.eventByName(c.Event)
	switch {
	case !ok:
		// Only an event of ours that is not listed yet is worth waiting for.
		// cfp.ninja also runs other organisers' events: those never get a
		// card, and waiting for them was logged as trouble with every
		// confirmation.
		switch brandOfName(c.Event) {
		case "":
			return nil, whyOtherEvent
		case "conf42":
			return nil, whyConf42
		}
		return nil, whyUnknownEvent
	case ev.Brand == "conf42":
		return nil, whyConf42
	case !ev.Upcoming(s.now()):
		return nil, whyPastEvent
	}
	var people []person
	for _, sp := range c.Speakers {
		if strings.TrimSpace(sp.Name) == "" {
			continue
		}
		people = append(people, person{Name: plainName(sp.Name), Email: sp.Email, Company: sp.Company, LinkedIn: sp.LinkedIn, Bio: sp.Bio})
	}
	if len(people) == 0 {
		return nil, whyNoPeople
	}
	if s.onLineup(ev, people) {
		return nil, whyOnLineup
	}
	t := &talk{ID: cfpTalkID(c.ID), Source: "cfpninja", EventID: ev.ID, EventName: ev.Name, Brand: ev.Brand,
		Title: c.Title, Abstract: c.Abstract, People: people, At: c.At, State: tWaiting, Updated: s.now(), Auto: true}
	t.Fixed = tidy(t)
	dir := s.talkDir(t.ID)
	os.MkdirAll(dir, 0o700)
	k := 0
	for i, sp := range c.Speakers {
		if strings.TrimSpace(sp.Name) == "" {
			continue
		}
		if data, ok := s.photoOf(c, i); ok {
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("original-%d", k)), data, 0o600)
			t.People[k].Photo = "cfp.ninja"
		}
		k++
	}
	return t, ""
}

// samePeople: the two lists name the same speakers (names match loosely: a
// mail's "Ottilie B" is cfp.ninja's "Ottilie Brandvold"). A solo talk and a
// duo that share a speaker are different.
func samePeople(a, b []person) bool {
	if len(a) != len(b) {
		return false
	}
	for _, p := range a {
		found := false
		for _, q := range b {
			if looseSameName(p.Name, q.Name) {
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

// sameTitle compares two talk titles by their letters and digits only.
func sameTitle(a, b string) bool {
	key := func(s string) string {
		var out strings.Builder
		for _, r := range strings.ToLower(s) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				out.WriteRune(r)
			}
		}
		return out.String()
	}
	return key(a) == key(b)
}

// sameTalksLocked: every card of the event with the same speakers, skipped
// ones too (a skipped card never comes back). The caller holds sp.mu.
func (s *Server) sameTalksLocked(eventID string, people []person) []*talk {
	var out []*talk
	for _, t := range s.sp.st.Talks {
		if t.EventID == eventID && !t.Redo && !t.Test && samePeople(t.People, people) {
			out = append(out, t)
		}
	}
	return out
}

// sameTitleLocked: the card of this very talk (same event, speakers and
// title), or nil. The caller holds sp.mu.
func (s *Server) sameTitleLocked(eventID string, people []person, title string) *talk {
	for _, t := range s.sameTalksLocked(eventID, people) {
		if sameTitle(t.Title, title) {
			return t
		}
	}
	return nil
}

// twinsLocked: the other talks of the same speakers at the same event that
// still wait for Marek. He adds one; the others are set aside (addTalks).
// The caller holds sp.mu.
func (s *Server) twinsLocked(t *talk) []*talk {
	var out []*talk
	if t.Redo || t.Test || t.Amend != nil { // a change to a talk on the lineup is nobody's twin
		return nil
	}
	for _, u := range s.sameTalksLocked(t.EventID, t.People) {
		if u != t && u.Amend == nil && (u.State == tWaiting || u.State == tNeeds) {
			out = append(out, u)
		}
	}
	return out
}
