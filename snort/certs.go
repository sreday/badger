package snort

// Certificates: 24 hours after an event kicks off, Snort collects who spoke
// and who was there, settles each name (certs_name.go), and has certified.fyi
// issue and email the certificates (certs_api.go). The run repeats daily for
// a week (late check-ins), and everything it did is kept per event, to be
// read and re-run on the Certificates tab (certs_http.go).
//
// People's details stay in files on the server. Logs get counts only.

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sreday/badger/web"
)

const (
	certsKeepDays = 9 // a finished event stays in the events list this long (events.go)
	certTopUpDays = 7 // the run repeats daily until this many days after it was due
	certTick      = 10 * time.Minute
	certRetry     = 30 * time.Minute // a stopped run tries again, for a day
	certLogKeep   = 60

	certSpeakerTpl  = 1 // certified.fyi's built-in templates
	certAttendeeTpl = 3
)

// certsSince: only events that start after certificates became automatic.
var certsSince = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)

// certDomains is the organisation each brand issues as.
var certDomains = map[string]string{"sreday": "sreday.com", "llmday": "llmday.com", "platformday": "platformday.com", "conf42": "conf42.com"}

// CertGuest is someone who was at an event, as Luma or the badge printer knows them.
type CertGuest struct{ Name, Email string }

// States of a person.
const (
	cReady   = "ready"   // will be issued
	cNameOut = "nameout" // the name is not one: no certificate
	cNoEmail = "noemail" // nowhere to send it
	cFailed  = "failed"  // certified.fyi refused this one
	cIssued  = "issued"  // has a certificate, the email is on its way
	cEmailed = "emailed"
)

type certPerson struct {
	Key       string // the same person and talk always get the same key: issuing twice is safe
	Role      string // speaker, attendee
	Typed     string // the name as it came
	Name      string // the name on the certificate
	Email     string
	Completed bool   `json:",omitempty"` // the name was completed from the email address
	Talk      string `json:",omitempty"`
	State     string
	Note      string `json:",omitempty"`
	CertID    string `json:",omitempty"`
	Amended   string `json:",omitempty"` // "old → new", changed by the holder
	Fixed     bool   `json:",omitempty"` // the name was set on the tab
	Hand      bool   `json:",omitempty"` // the email was typed on the tab
}

type certRefusal struct {
	ID       uint
	From, To string
	At       time.Time
}

type certLine struct {
	At   time.Time
	Text string
}

// certRun is everything about one event's certificates.
type certRun struct {
	Event   string
	State   string    // "", done, stopped, dry
	Why     string    `json:",omitempty"` // a stopped run: which step and why
	Tried   time.Time // the last attempt
	Done    time.Time // the last run that went through
	Stopped time.Time `json:",omitempty"` // since when it has been stopped
	People  []*certPerson
	Refused []certRefusal `json:",omitempty"`
	Log     []certLine
}

type certState struct {
	mu     sync.Mutex
	keys   map[string]certKey // brand -> issuing key
	runs   map[string]*certRun
	busy   map[string]bool
	guests func(lumaID string) ([]CertGuest, error)
	mail   func(brand, event, outcome string, recipients int, reason string)
}

// SetCertTools hands Snort Luma's checked-in guests and Snap's mail log.
// Snout calls it at start.
func (s *Server) SetCertTools(guests func(lumaID string) ([]CertGuest, error), mail func(brand, event, outcome string, recipients int, reason string)) {
	s.ct.guests, s.ct.mail = guests, mail
}

func (s *Server) certDir() string      { return filepath.Join(s.dir, "certs") }
func (s *Server) certKeysPath() string { return filepath.Join(s.dir, "certs_keys.json") }
func (s *Server) certPath(eventID string) string {
	return filepath.Join(s.certDir(), safeFile(strings.ReplaceAll(eventID, "/", "_"))+".json")
}

func (s *Server) loadCerts() {
	os.MkdirAll(s.certDir(), 0o700)
	s.ct.keys, s.ct.runs, s.ct.busy = map[string]certKey{}, map[string]*certRun{}, map[string]bool{}
	readJSON(s.certKeysPath(), &s.ct.keys)
	files, _ := filepath.Glob(filepath.Join(s.certDir(), "*.json"))
	for _, f := range files {
		var r certRun
		if readJSON(f, &r) && r.Event != "" {
			s.ct.runs[r.Event] = &r
		}
	}
}

func cloneRun(r *certRun, eventID string) *certRun {
	out := &certRun{Event: eventID}
	if r != nil {
		b, _ := json.Marshal(r)
		json.Unmarshal(b, out)
	}
	return out
}

// certBegin takes an event's run for one job; nil when another job has it.
// The job works on its own copy and hands it back with certEnd.
func (s *Server) certBegin(eventID string) *certRun {
	s.ct.mu.Lock()
	defer s.ct.mu.Unlock()
	if s.ct.busy[eventID] {
		return nil
	}
	s.ct.busy[eventID] = true
	return cloneRun(s.ct.runs[eventID], eventID)
}

func (s *Server) certEnd(run *certRun) {
	if len(run.Log) > certLogKeep {
		run.Log = run.Log[len(run.Log)-certLogKeep:]
	}
	s.ct.mu.Lock()
	defer s.ct.mu.Unlock()
	s.ct.runs[run.Event] = run
	delete(s.ct.busy, run.Event)
	writeJSON(s.certPath(run.Event), run)
}

func (s *Server) certKeyOf(brand string) (certKey, bool) {
	s.ct.mu.Lock()
	defer s.ct.mu.Unlock()
	k, ok := s.ct.keys[brand]
	return k, ok && k.Key != ""
}

func (r *certRun) say(now time.Time, format string, a ...any) {
	r.Log = append(r.Log, certLine{At: now, Text: fmt.Sprintf(format, a...)})
}

// --- Collect ------------------------------------------------------------------

func certHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.Join(parts, "|"))))
	return hex.EncodeToString(h[:12])
}

func certPersonKey(role, name, email, talk string) string {
	if email != "" {
		return role + "-" + certHash(email, talk)
	}
	return role + "-n" + certHash(name, talk)
}

func certEmailOK(e string) bool {
	at := strings.LastIndex(e, "@")
	return at > 0 && strings.Contains(e[at+1:], ".") && !strings.ContainsAny(e, " \t,;<>") && len(e) <= 254
}

// certNewPerson settles the name and the state of one collected person.
func certNewPerson(role, typed, email, talk string) *certPerson {
	typed, email = strings.Join(strings.Fields(typed), " "), strings.ToLower(strings.TrimSpace(email))
	if !certEmailOK(email) {
		email = ""
	}
	p := &certPerson{Role: role, Typed: typed, Email: email, Talk: talk, Key: certPersonKey(role, typed, email, talk)}
	name, completed, usable := certName(typed, email)
	p.Name, p.Completed = name, completed
	switch {
	case !usable:
		p.State = cNameOut
	case email == "":
		p.State = cNoEmail
	default:
		p.State = cReady
	}
	return p
}

// certEmailCol finds the emails of a lineup: the column called email, else
// the one with no heading, else the one with the most addresses in it.
func certEmailCol(header []string, rows [][]string) int {
	if c := colIndex(header, "email"); c >= 0 {
		return c
	}
	best, most := -1, 0
	width := len(header)
	for _, r := range rows {
		width = max(width, len(r))
	}
	for c := 0; c < width; c++ {
		n := 0
		for _, r := range rows {
			if c < len(r) && strings.Contains(r[c], "@") {
				n++
			}
		}
		if c < len(header) && strings.TrimSpace(header[c]) == "" && n > 0 {
			return c
		}
		if n > most {
			best, most = c, n
		}
	}
	return best
}

// certSpeakers reads the event's lineup with its emails from the sheet:
// one entry per speaker per talk, no-shows left out.
func (s *Server) certSpeakers(ev Event) ([]*certPerson, error) {
	if s.sp.sheet == nil {
		return nil, fmt.Errorf("Snap is not connected, so the lineup's emails cannot be read")
	}
	if r := s.sp.sheet.SheetReady(); r != "" {
		return nil, fmt.Errorf("the lineup sheet is not ready: %s", r)
	}
	header, rows, err := s.sp.sheet.TalkRows(ev.ID)
	if err != nil {
		return nil, fmt.Errorf("the event's lineup could not be read from the sheet: %v", err)
	}
	cell := func(r []string, c int) string {
		if c >= 0 && c < len(r) {
			return strings.TrimSpace(r[c])
		}
		return ""
	}
	nc, n1, n2 := colIndex(header, "name"), colIndex(header, "name1"), colIndex(header, "name2")
	tc, sc, ec := colIndex(header, "title"), colIndex(header, "status"), certEmailCol(header, rows)
	if nc < 0 && n1 < 0 {
		return nil, fmt.Errorf("the event's lineup in the sheet has no name column")
	}
	var out []*certPerson
	seen := map[string]bool{}
	for _, r := range rows {
		title := cell(r, tc)
		if strings.EqualFold(cell(r, sc), "noshow") || title == "" {
			continue // a talk that was not given, or a row still waiting for its details
		}
		var names []string
		if nc >= 0 {
			names = splitNames(cell(r, nc))
		} else {
			for _, c := range []int{n1, n2} {
				if n := cell(r, c); n != "" {
					names = append(names, n)
				}
			}
		}
		var emails []string
		for _, e := range strings.FieldsFunc(cell(r, ec), func(c rune) bool { return c == ';' || c == ',' || c == ' ' || c == '\n' }) {
			emails = append(emails, e)
		}
		for i, n := range names {
			email := ""
			if i < len(emails) {
				email = emails[i]
			}
			p := certNewPerson("speaker", n, email, certClip(title, 280))
			if !seen[p.Key] {
				seen[p.Key] = true
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// certClip shortens a text to n bytes without cutting a letter in half.
func certClip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return strings.TrimSpace(s) + "…"
}

// certPrinted reads who had a badge printed, from the printer's log of the event.
func (s *Server) certPrinted(lumaID string) []CertGuest {
	if safeFile(lumaID) != lumaID || lumaID == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(s.cfg.DataDir, "checkins", lumaID+".csv"))
	if err != nil {
		return nil
	}
	defer f.Close()
	cr := csv.NewReader(f)
	cr.FieldsPerRecord = -1
	rows, _ := cr.ReadAll()
	var out []CertGuest
	for i, r := range rows {
		// Time, Name, Email, Job title, Company, How, Result, ...
		if i == 0 || len(r) < 7 || !strings.EqualFold(strings.TrimSpace(r[6]), "printed") {
			continue
		}
		out = append(out, CertGuest{Name: r[1], Email: r[2]})
	}
	return out
}

type certCounts struct{ Speakers, Attendees, Luma, Printed int }

// certCollect gathers the event's people: speakers, then (in person) everyone
// who was checked in on Luma or had a badge printed. A speaker gets the
// speaker certificate only.
func (s *Server) certCollect(ev Event) ([]*certPerson, certCounts, error) {
	var n certCounts
	people, err := s.certSpeakers(ev)
	if err != nil {
		return nil, n, err
	}
	n.Speakers = len(people)
	if ev.Brand == "conf42" {
		return people, n, nil
	}
	if ev.Luma == "" {
		return nil, n, fmt.Errorf("the event has no Luma id (luma_evt) in its metadata.yml")
	}
	if s.ct.guests == nil {
		return nil, n, fmt.Errorf("Luma is not connected")
	}
	guests, err := s.ct.guests(ev.Luma)
	if err != nil {
		return nil, n, fmt.Errorf("Luma's guest list could not be read")
	}
	printed := s.certPrinted(ev.Luma)
	n.Luma, n.Printed = len(guests), len(printed)
	speaker := map[string]bool{}
	for _, p := range people {
		if p.Email != "" {
			speaker["e:"+p.Email] = true
		}
		speaker["n:"+strings.ToLower(p.Typed)] = true
		speaker["n:"+strings.ToLower(p.Name)] = true
	}
	seen := map[string]bool{}
	for _, g := range append(guests, printed...) {
		p := certNewPerson("attendee", g.Name, g.Email, "")
		id := "e:" + p.Email
		if p.Email == "" {
			id = "n:" + strings.ToLower(p.Typed)
		}
		if p.Typed == "" && p.Email == "" || seen[id] || speaker[id] || speaker["n:"+strings.ToLower(p.Typed)] {
			continue
		}
		seen[id] = true
		people = append(people, p)
		n.Attendees++
	}
	return people, n, nil
}

// certMerge brings a fresh collection into what the run already knows.
// Whoever has a certificate, or was set by hand on the tab, stays as they are.
func certMerge(old, fresh []*certPerson) []*certPerson {
	byKey := map[string]*certPerson{}
	same := map[string]bool{} // role, email and talk of people kept by hand
	for _, o := range old {
		byKey[o.Key] = o
	}
	var out []*certPerson
	used := map[string]bool{}
	for _, f := range fresh {
		o := byKey[f.Key]
		if o == nil {
			continue
		}
		used[o.Key] = true
		if o.CertID == "" && !o.Fixed {
			email, hand := o.Email, o.Hand
			note := o.Note
			*o = *f
			if hand && f.Email == "" {
				o.Email, o.Hand = email, true
				if o.State == cNoEmail {
					o.State = cReady
				}
			}
			if o.State == cReady {
				o.Note = note // why the last try failed, until one goes through
			}
		}
		out = append(out, o)
	}
	for _, o := range old {
		if !used[o.Key] && (o.CertID != "" || o.Fixed || o.Hand) {
			out = append(out, o)
			used[o.Key] = true
		}
	}
	for _, o := range out {
		same[o.Role+"|"+o.Email+"|"+o.Talk] = o.Email != ""
	}
	for _, f := range fresh {
		if byKey[f.Key] != nil || same[f.Role+"|"+f.Email+"|"+f.Talk] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// --- The run ------------------------------------------------------------------

// certRunEvent does one run of an event on the given copy: collect (unless
// only finishing), issue, follow. dry collects and settles names only.
// It returns how many certificates were newly issued.
func (s *Server) certRunEvent(ev Event, run *certRun, mode string) int {
	now := s.now()
	run.Tried = now
	stop := func(step string, err error) int {
		if run.State != "stopped" {
			run.Stopped = now
		}
		run.State, run.Why = "stopped", step+": "+err.Error()
		run.say(now, "Stopped at %s: %s", strings.ToLower(step), err.Error())
		log.Printf("snort: certificates: %s stopped at %s", ev.ID, strings.ToLower(step))
		if s.ct.mail != nil {
			s.ct.mail(ev.Brand, ev.Name, "failed", 0, "stopped at "+strings.ToLower(step))
		}
		return 0
	}
	if mode != "finish" || len(run.People) == 0 {
		fresh, n, err := s.certCollect(ev)
		if err != nil {
			return stop("Collect", err)
		}
		if mode == "dry" && run.State != "done" && run.State != "stopped" {
			run.People = fresh // a try keeps nothing from an earlier try
		} else {
			run.People = certMerge(run.People, fresh)
		}
		if ev.Brand == "conf42" {
			run.say(now, "Collected %d speakers from the lineup", n.Speakers)
		} else {
			run.say(now, "Collected %d speakers and %d attendees (%d checked in on Luma, %d badges printed)", n.Speakers, n.Attendees, n.Luma, n.Printed)
		}
		c := certCount(run.People)
		done := 0
		for _, p := range run.People {
			if p.Completed {
				done++
			}
		}
		run.say(now, "Names: %d completed from the email address, %d not usable, %d without an email", done, c[cNameOut], c[cNoEmail])
	}
	if mode == "dry" {
		if run.State != "done" && run.State != "stopped" {
			run.State, run.Why = "dry", ""
		}
		run.say(now, "A try: %d would be issued, nothing was sent", certCount(run.People)[cReady])
		return 0
	}
	key, ok := s.certKeyOf(ev.Brand)
	if !ok {
		return stop("Issue", fmt.Errorf("no issuing key for %s yet (paste one at the bottom of this page)", brandNames[ev.Brand]))
	}
	created, existed, failed, err := certIssue(ev, run, key)
	if err != nil {
		return stop("Issue", err)
	}
	run.say(now, "Issued %d (%d already had theirs), %d refused by certified.fyi", created, existed, failed)
	if err := certFollow(ev, run, key); err != nil {
		return stop("Follow", err)
	}
	run.State, run.Why, run.Done, run.Stopped = "done", "", now, time.Time{}
	log.Printf("snort: certificates: %s issued %d", ev.ID, created)
	if s.ct.mail != nil {
		outcome := "sent"
		if created == 0 {
			outcome = "checked"
		}
		s.ct.mail(ev.Brand, ev.Name, outcome, created, "")
	}
	return created
}

func certCount(people []*certPerson) map[string]int {
	c := map[string]int{}
	for _, p := range people {
		c[p.State]++
	}
	return c
}

// certIssue sends everyone who is ready (or failed last time) in batches.
func certIssue(ev Event, run *certRun, key certKey) (created, existed, failed int, err error) {
	var todo []*certPerson
	for _, p := range run.People {
		if p.State == cReady || p.State == cFailed {
			todo = append(todo, p)
		}
	}
	location := ev.City
	if ev.Brand == "conf42" || location == "" {
		location = "Online"
	}
	for len(todo) > 0 {
		part := todo[:min(100, len(todo))]
		todo = todo[len(part):]
		b := certBatch{EventKey: ev.ID, Name: ev.Name, Date: ev.Day, Location: location}
		byKey := map[string]*certPerson{}
		for _, p := range part {
			it := certItem{Key: p.Key, Name: p.Name, Email: p.Email, Description: "Attendee", Template: certAttendeeTpl}
			if p.Role == "speaker" {
				it.Description, it.Template = p.Talk, certSpeakerTpl
			}
			b.Items = append(b.Items, it)
			byKey[p.Key] = p
		}
		results, e := key.issue(b)
		if e != nil {
			return created, existed, failed, e
		}
		for _, r := range results {
			p := byKey[r.Key]
			if p == nil {
				continue
			}
			switch r.Status {
			case "created", "exists":
				if p.State != cEmailed {
					p.State = cIssued
				}
				p.CertID, p.Note = r.CertID, ""
				if r.Status == "created" {
					created++
				} else {
					existed++
				}
			default:
				p.State, p.Note = cFailed, r.Error
				if p.Note == "" {
					p.Note = "certified.fyi did not take this one"
				}
				failed++
			}
		}
	}
	return created, existed, failed, nil
}

// certFollow reads back what certified.fyi did since: which emails went
// out, and what holders changed or tried to change.
func certFollow(ev Event, run *certRun, key certKey) error {
	issued, err := key.issued(ev.ID)
	if err != nil {
		return err
	}
	byKey := map[string]*certPerson{}
	for _, p := range run.People {
		byKey[p.Key] = p
	}
	for _, c := range issued {
		p := byKey[c.Key]
		if p == nil {
			continue
		}
		p.CertID = c.CertID
		if c.Name != "" {
			p.Name = c.Name
		}
		if c.NotifiedAt != nil {
			p.State = cEmailed
		} else if p.State != cEmailed {
			p.State = cIssued
		}
	}
	amends, err := key.amends(ev.ID)
	if err != nil {
		return err
	}
	known := map[uint]bool{}
	for _, r := range run.Refused {
		known[r.ID] = true
	}
	for _, a := range amends {
		switch a.Status {
		case "applied":
			if p := byKey[a.Key]; p != nil {
				p.Amended = a.From + " → " + a.To
			}
		case "refused":
			if !known[a.ID] {
				known[a.ID] = true
				run.Refused = append(run.Refused, certRefusal{ID: a.ID, From: a.From, To: a.To, At: a.At})
			}
		}
	}
	sort.SliceStable(run.Refused, func(i, j int) bool { return run.Refused[i].At.After(run.Refused[j].At) })
	if len(run.Refused) > 200 {
		run.Refused = run.Refused[:200]
	}
	return nil
}

// --- The clock ----------------------------------------------------------------

func (s *Server) startCerts() {
	go func() {
		for web.Sleep(certTick) {
			s.certTickOnce()
		}
	}()
}

func (s *Server) allEvents() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, b := range brandOrder {
		out = append(out, s.events[b]...)
	}
	return out
}

// certDue: when an event's certificates go out, and whether Snort does it
// by itself (only events from after this was built).
func certDue(ev Event) (time.Time, bool) {
	if ev.Start.IsZero() {
		return time.Time{}, false
	}
	return ev.Start.Add(24 * time.Hour), !ev.Start.Before(certsSince)
}

// certTickOnce looks at every event: a run that is due starts, a stopped one
// tries again, a finished one is topped up daily for a week, and in between
// the emails and the holders' changes are read back.
func (s *Server) certTickOnce() {
	now := s.now()
	for _, ev := range s.allEvents() {
		due, auto := certDue(ev)
		if !auto || now.Before(due) || now.After(due.AddDate(0, 0, certTopUpDays+1)) {
			continue
		}
		if _, ok := s.certKeyOf(ev.Brand); !ok {
			continue // nothing goes out by itself until the brand has its issuing key (the card says so)
		}
		run := s.certBegin(ev.ID)
		if run == nil {
			continue
		}
		last := now.After(due.AddDate(0, 0, certTopUpDays)) // the week is over: only read back
		switch {
		case run.State == "stopped" && (now.Sub(run.Stopped) < 24*time.Hour && now.Sub(run.Tried) >= certRetry || now.Sub(run.Tried) >= 24*time.Hour):
			s.certRunEvent(ev, run, "auto")
		case run.State != "stopped" && !last && (run.Done.IsZero() || now.Sub(run.Done) >= 24*time.Hour):
			s.certRunEvent(ev, run, "auto")
		case run.State == "done":
			if key, ok := s.certKeyOf(ev.Brand); ok {
				certFollow(ev, run, key) // a miss here is caught by the next look
			}
		}
		s.certEnd(run)
	}
}
