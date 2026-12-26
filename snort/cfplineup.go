package snort

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/sreday/badger/budget"
	"github.com/sreday/badger/web"
)

// The Lineups tab (Marek 2026-12-25): sixty days before a Conf42 event its
// cfp.ninja submissions enter the competition here. Snort leaves out talks
// that were already given and keeps one talk per speaker, a routine scores
// what is left without knowing who sent it, and the person ticks the lineup.
//
// Two rules hold everywhere in this file:
//
//   - the score is what the talk earned. Nothing changes it afterwards: no
//     tag, no name, no company, no tick;
//   - nothing about a person is guessed. A tag is a fact (spoke before, the
//     company is on a sponsor's list, what the form itself says).
//
// The scoring rules are not in this repo: they are one file on Drive, read
// for every hand-out (SetRules). No rules, no scoring.

const (
	lineupOpens = 60 * 24 * time.Hour // before the event
	lineupKept  = 30 * 24 * time.Hour // after the event
	lineupEvery = 30 * time.Minute    // how often cfp.ninja is read
	scoreBatch  = 25
	scoreAgain  = 45 * time.Minute // a hand-out with no answer is given out again
	maxScoreOut = 4                // times one talk is handed out in a day
	maxLineRuns = 16               // routine starts a UTC day
	lineFireGap = 6 * time.Minute
)

type lineupPerson struct {
	Name     string `json:"name"`
	Email    string `json:"email,omitempty"`
	JobTitle string `json:"job_title,omitempty"`
	Company  string `json:"company,omitempty"`
	LinkedIn string `json:"linkedin,omitempty"`
	HasPhoto bool   `json:"has_photo,omitempty"`
	Primary  bool   `json:"primary,omitempty"`
}

// earlier is a talk one of the speakers gave at an earlier Conf42.
type earlier struct {
	Title    string `json:"title"`
	Abstract string `json:"abstract"`
}

type lineupTalk struct {
	ID       uint           `json:"id"` // cfp.ninja's proposal
	Title    string         `json:"title"`
	Abstract string         `json:"abstract"`
	People   []lineupPerson `json:"people"`
	At       time.Time      `json:"at"`
	Seen     time.Time      `json:"seen"` // when it entered the list

	Text     string    `json:"text"` // hash of what was scored: a changed abstract is scored again
	Score    int       `json:"score,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	AI       bool      `json:"ai,omitempty"`
	Keywords []string  `json:"keywords,omitempty"`
	Given    bool      `json:"given,omitempty"` // already delivered at an earlier Conf42
	Earlier  []earlier `json:"earlier"`
	Tags     []string  `json:"tags,omitempty"`
	Out      time.Time `json:"out,omitempty"` // handed to the routine then

	Gone    bool `json:"gone,omitempty"` // ticked, and no longer on cfp.ninja (withdrawn or cancelled)
	Picked  bool `json:"picked,omitempty"`
	Keynote bool `json:"keynote,omitempty"`

	Track    string    `json:"track,omitempty"`
	TrackSet bool      `json:"track_set,omitempty"` // the track was typed on the page
	NewTitle string    `json:"new_title,omitempty"` // changed by hand on the page
	Accepted time.Time `json:"accepted,omitempty"`  // on cfp.ninja, which emailed the speakers
	HeadSent string    `json:"head_sent,omitempty"` // the headshot conf42/static has
}

type lineup struct {
	EventID string                 `json:"event_id"`
	Name    string                 `json:"name"`
	Day     string                 `json:"day"`
	Read    time.Time              `json:"read"` // the last good read of cfp.ninja
	Talks   map[string]*lineupTalk `json:"talks"`

	Sponsors  []string                     `json:"sponsors,omitempty"` // the event's sponsors when the tags were set
	Confirmed time.Time                    `json:"confirmed,omitempty"`
	Pushed    time.Time                    `json:"pushed,omitempty"`
	Written   map[string]map[string]string `json:"written,omitempty"` // the sheet's rows as Snort wrote them, by talk
}

type lineups struct {
	mu      sync.Mutex
	m       map[string]*lineup
	problem string // reading cfp.ninja
	wait    string // why scoring waits
	fired   time.Time
	fetched time.Time
	bud     *budget.Store
	trigger string
	token   string
	rules   func() (string, error)
	kick    chan struct{}
	busy    map[string]bool // events a confirm or push is running for
}

func (s *Server) lineupsPath() string { return filepath.Join(s.dir, "lineups.json") }

func (s *Server) loadLineups() {
	s.lu.m = map[string]*lineup{}
	readJSON(s.lineupsPath(), &s.lu.m)
	if s.lu.m == nil {
		s.lu.m = map[string]*lineup{}
	}
	s.lu.kick = make(chan struct{}, 1)
	s.lu.bud = budget.Open(filepath.Join(s.dir, "lineup-budget.json"), "Snort lineups")
	s.lu.bud.SetClock(func() time.Time { return s.now() })
	s.lu.trigger, s.lu.token, _ = strings.Cut(os.Getenv("SNORT_LINEUP_ROUTINE"), ":")
}

// saveLineupsLocked is the one place the lists are written.
func (s *Server) saveLineupsLocked() bool {
	err := writeJSON(s.lineupsPath(), s.lu.m)
	if err != nil {
		log.Printf("snort: lineups: could not be saved")
	}
	return err == nil
}

// SetRules hands Snort the reader of the scoring rules (Snoop's Drive).
func (s *Server) SetRules(read func() (string, error)) { s.lu.rules = read }

// --- The clock ----------------------------------------------------------------

// lineupOpen: the event's submissions are in the competition.
func lineupOpen(ev Event, now time.Time) bool {
	d, err := time.Parse(dayFmt, ev.Day)
	return err == nil && ev.Brand == "conf42" && !now.Before(d.Add(-lineupOpens)) && now.Before(d.Add(24*time.Hour))
}

func (s *Server) startLineups() {
	s.startRawImport()
	go func() {
		if !web.Sleep(40 * time.Second) {
			return
		}
		var read time.Time
		for web.JobStart("snort: lineups") {
			if s.now().Sub(read) >= lineupEvery {
				s.readLineups()
				read = s.now()
			}
			s.fillPool()
			s.fireLineupRoutine()
			web.JobDone("snort: lineups")
			select {
			case <-s.lu.kick:
			case <-time.After(time.Minute):
			case <-web.Context().Done():
			}
		}
	}()
}

func (s *Server) readLineups() {
	s.mu.Lock()
	evs := append([]Event(nil), s.events["conf42"]...)
	s.mu.Unlock()
	now := s.now()
	// The purge comes first and never waits for cfp.ninja to be readable. An
	// event that was moved is kept by its new day.
	s.lu.mu.Lock()
	for _, ev := range evs {
		if l := s.lu.m[ev.ID]; l != nil && ev.Day != "" {
			l.Day = ev.Day
		}
	}
	s.purgeLineupsLocked(now)
	s.saveLineupsLocked()
	s.lu.mu.Unlock()
	problem := ""
	for _, ev := range evs {
		if !lineupOpen(ev, now) {
			continue
		}
		got, err := cfpSubmissions(ev.Name)
		if err != nil {
			log.Printf("snort: lineups: cfp.ninja not readable (%s)", errKind(err))
			problem = "cfp.ninja could not be read. Snort tries again every half hour."
			continue
		}
		s.lu.mu.Lock()
		had := s.lu.m[ev.ID] != nil && len(s.lu.m[ev.ID].Talks) > 0
		s.lu.mu.Unlock()
		if len(got) == 0 && had {
			// An event renamed on one side reads as empty for a while: the
			// list, its scores and its paid headshots stay.
			log.Printf("snort: lineups: %s reads as empty on cfp.ninja, the list stays as it was", ev.ID)
			problem = "cfp.ninja shows no submissions for " + ev.Name + " right now. The list stays as it was."
			continue
		}
		s.takeSubmissions(ev, got)
	}
	s.lu.mu.Lock()
	s.lu.problem = problem
	s.lu.mu.Unlock()
}

// purgeLineupsLocked forgets an event 30 days after it took place.
func (s *Server) purgeLineupsLocked(now time.Time) {
	for id, l := range s.lu.m {
		if d, err := time.Parse(dayFmt, l.Day); err == nil && !now.Before(d.Add(lineupKept)) {
			delete(s.lu.m, id)
			log.Printf("snort: lineups: %s purged, 30 days after the event", id)
		}
	}
}

// --- cfp.ninja ------------------------------------------------------------------

type submissionRow struct {
	ID              uint
	Title, Abstract string
	People          []lineupPerson
	At              time.Time
}

// The photos stay in the database: they are megabytes each time.
const submissionSelect = `SELECT p.id, p.title, p.abstract, p.created_at,
		(SELECT jsonb_agg((x - 'photo' - 'bio') || jsonb_build_object('has_photo', coalesce(x->>'photo','') <> ''))
		   FROM jsonb_array_elements(p.speakers) x)
		FROM proposals p JOIN events e ON e.id = p.event_id
		WHERE p.deleted_at IS NULL AND e.name = $1 AND p.status <> 'rejected' ORDER BY p.id`

// cfpSubmissions reads an event's submissions (tests replace it).
var cfpSubmissions = func(event string) ([]submissionRow, error) {
	dsn := cfpDB()
	if dsn == "" {
		return nil, fmt.Errorf("no cfp.ninja login")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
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
	rows, err := tx.Query(ctx, submissionSelect, event)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []submissionRow
	for rows.Next() {
		var r submissionRow
		var raw []byte
		if err := rows.Scan(&r.ID, &r.Title, &r.Abstract, &r.At, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r.People); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func talkKey(event string, id uint) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("snort lineup %s %d", event, id)))
	return hex.EncodeToString(sum[:8])
}

func textHash(title, abstract string) string {
	sum := sha256.Sum256([]byte(title + "\x00" + abstract))
	return hex.EncodeToString(sum[:8])
}

// takeSubmissions brings an event's list up to date. Ticks and scores stay;
// a talk whose text changed is scored again; a withdrawn one leaves.
func (s *Server) takeSubmissions(ev Event, got []submissionRow) {
	s.lu.mu.Lock()
	l := s.lu.m[ev.ID]
	if l == nil {
		l = &lineup{EventID: ev.ID, Talks: map[string]*lineupTalk{}}
		s.lu.m[ev.ID] = l
	}
	l.Name, l.Day, l.Read = ev.Name, ev.Day, s.now()
	have, fresh, moved := map[string]bool{}, 0, false
	for _, r := range got {
		var people []lineupPerson
		for _, p := range r.People {
			p.Name = plainLatin(p.Name)
			p.Email = strings.ToLower(strings.TrimSpace(p.Email))
			p.Company, p.JobTitle = strings.TrimSpace(p.Company), strings.TrimSpace(p.JobTitle)
			if p.Name != "" {
				people = append(people, p)
			}
		}
		if len(people) == 0 || strings.TrimSpace(r.Title) == "" {
			continue
		}
		sort.SliceStable(people, func(i, j int) bool { return people[i].Primary && !people[j].Primary })
		key := talkKey(ev.ID, r.ID)
		have[key] = true
		h := textHash(r.Title, r.Abstract)
		t := l.Talks[key]
		if t == nil {
			t = &lineupTalk{ID: r.ID, At: r.At, Seen: s.now()}
			l.Talks[key] = t
		}
		moved = moved || !sameSpeakers(t.People, people)
		t.People, t.Gone = people, false
		if t.Text != h {
			t.Title, t.Abstract, t.Text = strings.TrimSpace(r.Title), strings.TrimSpace(r.Abstract), h
			t.Score, t.Reason, t.AI, t.Given, t.Out = 0, "", false, false, time.Time{}
			if l.Written[key] == nil { // in the sheet: the talk's address is made of them
				t.Keywords = nil
			}
			fresh++
		}
	}
	for key := range l.Talks {
		if have[key] {
			continue
		}
		if l.Talks[key].Picked { // a ticked talk is never taken away by Snort
			l.Talks[key].Gone = true
			continue
		}
		delete(l.Talks, key)
	}
	look := fresh > 0 || moved || strings.Join(l.Sponsors, "\n") != strings.Join(ev.Sponsors, "\n")
	for _, t := range l.Talks {
		look = look || t.Earlier == nil // the last look back failed
	}
	s.saveLineupsLocked()
	s.lu.mu.Unlock()
	if look {
		log.Printf("snort: lineups: %s: %d submissions, %d new or changed", ev.ID, len(have), fresh)
		s.lookBack(ev)
	}
}

// sameSpeakers: nothing changed that the tags or the look back go by.
func sameSpeakers(a, b []lineupPerson) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Name != y.Name || x.LinkedIn != y.LinkedIn || x.Company != y.Company || x.JobTitle != y.JobTitle {
			return false
		}
	}
	return true
}

// --- What they gave before ----------------------------------------------------

var dayTalks = regexp.MustCompile(`^(?:past/)?20\d\d-[^/]+/_db/talks\.csv$`)

// pastTalk is one row of an earlier lineup, as public as the websites.
type pastTalk struct {
	names, handles  []string
	title, abstract string
}

func pastTalks(data []byte) []pastTalk {
	header, rows, err := parseCSV(data)
	if err != nil {
		return nil
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	get := func(r []string, k string) string {
		if i, ok := col[k]; ok && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}
	var out []pastTalk
	for _, r := range rows {
		if st := get(r, "status"); strings.EqualFold(st, "draft") || noShowRe.MatchString(st) {
			continue
		}
		t := pastTalk{title: get(r, "title"), abstract: get(r, "abstract"), names: splitNames(get(r, "name"))}
		for _, k := range []string{"name1", "name2"} {
			if n := get(r, k); n != "" {
				t.names = append(t.names, n)
			}
		}
		for _, k := range []string{"linkedin", "linkedin1", "linkedin2"} {
			if h := linkedinHandle(get(r, k)); h != "" {
				t.handles = append(t.handles, h)
			}
		}
		out = append(out, t)
	}
	return out
}

// spokeIn: the person is one of the talk's speakers. Two different profiles
// are two people, whatever the names; a name alone counts only in full.
func spokeIn(p lineupPerson, t pastTalk) bool {
	h := linkedinHandle(p.LinkedIn)
	if h != "" && contains(t.handles, h) {
		return true
	}
	if h != "" && len(t.handles) >= len(t.names) && len(t.handles) > 0 {
		return false
	}
	n := nameKey(p.Name)
	for _, x := range t.names {
		if len(strings.Fields(n)) >= 2 && nameKey(x) == n {
			return true
		}
	}
	return false
}

const waitEarlier = "The earlier Conf42 lineups could not be read, so scoring waits."

// lookBack finds who spoke before, and the talks the routine compares with.
func (s *Server) lookBack(ev Event) {
	var conf, days []pastTalk
	// A lineup whose day is still ahead was not given yet.
	ahead := map[string]bool{ev.Repo + "/" + ev.File: true}
	s.mu.Lock()
	for _, list := range s.events {
		for _, e := range list {
			if s.now().Before(dayEnd(e.Day)) {
				ahead[e.Repo+"/"+e.File] = true
			}
		}
	}
	s.mu.Unlock()
	whole := false
	if body, err := s.gh.get(siteRepos["conf42"], "contents/_db"); err == nil {
		var list []struct{ Name string }
		whole = json.Unmarshal(body, &list) == nil
		for _, f := range list {
			if stem := strings.TrimSuffix(f.Name, ".csv"); stem != f.Name && conf42Tab.MatchString(stem) && !ahead[siteRepos["conf42"]+"/_db/"+f.Name] {
				data, err := s.gh.file(siteRepos["conf42"], "_db/"+f.Name)
				if err != nil {
					whole = false
					break
				}
				conf = append(conf, pastTalks(data)...)
			}
		}
	}
	for _, b := range []string{"sreday", "llmday", "platformday"} {
		body, err := s.gh.get(siteRepos[b], "git/trees/main?recursive=1")
		if err != nil {
			continue
		}
		var tree struct {
			Tree []struct{ Path string }
		}
		json.Unmarshal(body, &tree)
		for _, f := range tree.Tree {
			if dayTalks.MatchString(f.Path) && !ahead[siteRepos[b]+"/"+f.Path] {
				if data, err := s.gh.file(siteRepos[b], f.Path); err == nil {
					days = append(days, pastTalks(data)...)
				}
			}
		}
	}
	lists := s.sponsorLists()
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	l := s.lu.m[ev.ID]
	if l == nil {
		return
	}
	if !whole || len(conf) == 0 {
		// Without all the earlier lineups a talk given before would pass as new.
		s.lu.wait = waitEarlier
		return
	}
	if s.lu.wait == waitEarlier {
		s.lu.wait = ""
	}
	l.Sponsors = append([]string(nil), ev.Sponsors...)
	for _, t := range l.Talks {
		t.Earlier = nil
		at42, atDays := false, false
		for _, p := range t.People {
			for _, x := range conf {
				if spokeIn(p, x) {
					at42 = true
					t.Earlier = append(t.Earlier, earlier{Title: x.title, Abstract: cutText(x.abstract, 700)})
				}
			}
			for _, x := range days {
				atDays = atDays || spokeIn(p, x)
			}
		}
		t.Tags = factTags(t, at42, atDays, ev.Sponsors, lists)
		if t.Earlier == nil {
			t.Earlier = []earlier{} // looked, found none
		}
	}
	s.saveLineupsLocked()
}

// --- Tags: facts, never points ----------------------------------------------------

// sponsorList is what a sponsor told us about companies: DataDir/snort/
// sponsor-companies.json, never in the repo.
type sponsorList struct {
	Clients   []string `json:"clients"`
	Prospects []string `json:"prospects"`
}

func (s *Server) sponsorLists() map[string]sponsorList {
	out := map[string]sponsorList{}
	readJSON(filepath.Join(s.dir, "sponsor-companies.json"), &out)
	return out
}

var stealthRe = regexp.MustCompile(`(?i)\bstealth\b`)

func factTags(t *lineupTalk, at42, atDays bool, sponsors []string, lists map[string]sponsorList) []string {
	var tags []string
	if at42 {
		tags = append(tags, "spoke at Conf42")
	}
	if atDays {
		tags = append(tags, "spoke at our in-person events")
	}
	for _, p := range t.People {
		if stealthRe.MatchString(p.Company + " " + p.JobTitle) {
			tags = append(tags, "stealth company")
			break
		}
	}
	var names []string
	for n := range lists {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		on := false
		for _, sp := range sponsors {
			on = on || strings.EqualFold(sp, n)
		}
		if !on {
			continue
		}
		kind := ""
		for _, p := range t.People {
			c := companyKey(p.Company)
			if c == "" {
				continue
			}
			if hasCompany(lists[n].Clients, c) {
				kind = "existing client"
				break
			}
			if hasCompany(lists[n].Prospects, c) {
				kind = "prospect"
			}
		}
		if kind != "" {
			tags = append(tags, n+": "+kind)
		}
	}
	return tags
}

func hasCompany(list []string, key string) bool {
	for _, c := range list {
		if companyKey(c) == key {
			return true
		}
	}
	return false
}

var companyNoise = regexp.MustCompile(`\b(inc|llc|ltd|limited|corp|corporation|gmbh|pvt|private|technologies|technology|services|solutions|the|co|company|group)\b`)

func companyKey(c string) string {
	c = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, c)
	return strings.Join(strings.Fields(companyNoise.ReplaceAllString(c, " ")), " ")
}

// --- Names ---------------------------------------------------------------------

var latinLetters = strings.NewReplacer("Ł", "L", "ł", "l", "Ø", "O", "ø", "o", "Đ", "D", "đ", "d", "Ð", "D", "ð", "d",
	"Þ", "Th", "þ", "th", "ß", "ss", "Æ", "Ae", "æ", "ae", "Œ", "Oe", "œ", "oe", "ı", "i", "’", "'", "‘", "'")

var bracketed = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)

// plainLatin writes a name in the plain English alphabet: accents, emoji,
// (nicknames) and what follows a comma go. A name in another script stays
// as it is, for a person to spell.
func plainLatin(name string) string {
	name = bracketed.ReplaceAllString(name, " ")
	name, _, _ = strings.Cut(name, ",")
	name = latinLetters.Replace(name)
	var b strings.Builder
	for _, r := range norm.NFD.String(name) {
		switch {
		case unicode.Is(unicode.Mn, r) && r < 0x0370:
		case unicode.IsLetter(r) || unicode.Is(unicode.M, r) || r == '-' || r == '\'' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	words := strings.Fields(norm.NFC.String(b.String()))
	name = strings.Join(words, " ")
	if name == strings.ToLower(name) || name == strings.ToUpper(name) {
		for i, w := range words {
			r := []rune(strings.ToLower(w))
			r[0] = unicode.ToUpper(r[0])
			words[i] = string(r)
		}
		name = strings.Join(words, " ")
	}
	return name
}

// nameKey compares names whatever their order, case and accents.
func nameKey(name string) string {
	w := strings.Fields(strings.ToLower(strings.NewReplacer(".", " ", "-", " ", "'", "").Replace(plainLatin(name))))
	sort.Strings(w)
	return strings.Join(w, " ")
}

// sameSpeaker: two submissions of one person.
func sameSpeaker(a, b lineupPerson) bool {
	ha, hb := linkedinHandle(a.LinkedIn), linkedinHandle(b.LinkedIn)
	if a.Email != "" && a.Email == b.Email {
		// One mailbox may send for two people (an assistant, an agency).
		return ha == "" || hb == "" || ha == hb || nameKey(a.Name) == nameKey(b.Name)
	}
	if ha != "" && hb != "" {
		return ha == hb
	}
	k := nameKey(a.Name)
	return len(strings.Fields(k)) >= 2 && k == nameKey(b.Name)
}

// --- The list --------------------------------------------------------------------

type listed struct {
	Key string
	*lineupTalk
}

// clean is the list as shown: talks given before are out, each submitter
// has one talk alone and one with others (the ticked one, else the best),
// the biggest score first. A
// ticked talk is always on it.
// Talks still being scored come last.
func (l *lineup) clean() (list []listed, waiting int) {
	var all []listed
	for k, t := range l.Talks {
		if !t.Given || t.Picked {
			all = append(all, listed{k, t})
		}
	}
	byScore := func(a, b listed) bool {
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.ID < b.ID
	}
	// Who wins between two talks of one speaker: a tick is never undone.
	sort.Slice(all, func(i, j int) bool {
		if all[i].Picked != all[j].Picked {
			return all[i].Picked
		}
		return byScore(all[i], all[j])
	})
	for _, t := range all {
		dup := false
		for _, k := range list {
			dup = dup || (len(t.People) > 1) == (len(k.People) > 1) && sameSpeaker(t.People[0], k.People[0])
		}
		if dup && !t.Picked {
			if t.Score == 0 {
				waiting++
			}
			continue
		}
		list = append(list, t)
		if t.Score == 0 {
			waiting++
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return byScore(list[i], list[j]) })
	return list, waiting
}

// lineupsByDayLocked: the lists, the soonest event first.
func (s *Server) lineupsByDayLocked() []*lineup {
	var all []*lineup
	for _, l := range s.lu.m {
		all = append(all, l)
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].Day < all[j].Day || all[i].Day == all[j].Day && all[i].EventID < all[j].EventID
	})
	return all
}

func cutText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// blind takes the speakers' names, addresses and links out of a text, so
// the one who scores it cannot tell who sent it.
//
// The text's words are compared in the plain alphabet, so "Łukasz" is found
// for Lukasz. A single name counts as it is written (or in capitals): "Will"
// and "Dev" are names, "will" and "dev" are words. In small letters it counts
// only next to another part of the name.
var (
	linkRe  = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+|\b(?:[a-z0-9-]+\.)+(?:com|io|dev|org|net|me|in|ai|co|app)/\S+`)
	wordsRe = regexp.MustCompile(`[\p{L}\p{M}]+`)
)

func foldWord(w string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(latinLetters.Replace(norm.NFC.String(w))) {
		if !unicode.Is(unicode.Mn, r) || r >= 0x0370 {
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(b.String())
}

func blind(text string, people []lineupPerson) string {
	text = phoneRe.ReplaceAllString(emailRe.ReplaceAllString(linkRe.ReplaceAllString(text, "[link]"), "[address]"), "[number]")
	for _, p := range people { // where they work, not a company the talk is about
		if c := strings.TrimSpace(p.Company); len([]rune(c)) >= 2 {
			text = regexp.MustCompile(`(?i)(^|[^\p{L}])(at|of|from|for|with|@)(\s*)`+regexp.QuoteMeta(c)+`($|[^\p{L}\d])`).ReplaceAllString(text, "${1}${2}${3}[company]${4}")
		}
	}
	for _, p := range people {
		exact, loose := map[string]bool{}, map[string]bool{}
		for _, n := range wordsRe.FindAllString(p.Name, -1) {
			n = foldWord(n)
			if len([]rune(n)) >= 3 {
				exact[n], exact[strings.ToUpper(n)] = true, true
			}
			if len([]rune(n)) >= 2 {
				loose[strings.ToLower(n)] = true
			}
		}
		at := wordsRe.FindAllStringIndex(text, -1)
		words, hit := make([]string, len(at)), make([]bool, len(at))
		for i, x := range at {
			words[i] = foldWord(text[x[0]:x[1]])
			hit[i] = exact[words[i]]
		}
		for i := 1; i < len(at); i++ {
			a, b := strings.ToLower(words[i-1]), strings.ToLower(words[i])
			if a != b && loose[a] && loose[b] && len(strings.TrimSpace(text[at[i-1][1]:at[i][0]])) <= 1 {
				hit[i-1], hit[i] = true, true
			}
		}
		var out strings.Builder
		from := 0
		for i, x := range at {
			if hit[i] {
				out.WriteString(text[from:x[0]] + "[speaker]")
				from = x[1]
			}
		}
		out.WriteString(text[from:])
		text = out.String()
	}
	return text
}

func topicOf(name string) string {
	return strings.TrimSpace(strings.TrimPrefix(name[:max(0, strings.LastIndex(name, " "))], "Conf42 "))
}
