// Package budget keeps one tool's routine budget on disk.
//
// The routines (Snap's and Snoop's readers, Snort's headshots) run on a
// Claude subscription whose allowance is shared with other daily routines.
// The guards that kept a tool from starting its routine over and over lived
// in memory, and the server restarts many times a day, so every restart
// handed out a fresh budget. This store is the one place that counts, and it
// survives a restart:
//
//   - routine starts per UTC day, with a cap the tool names;
//   - how often one item (a call, a thread, a headshot job) was handed out:
//     in the last 24 hours, and in total;
//   - a back-off after the routine API refused a start (401, 429, 5xx):
//     doubling, at most 6 hours, cleared by the next start that works;
//   - the queue the routine was last started for, so "not the same queue
//     twice" holds across a restart.
//
// Every start, every answer and every refusal is one log line. Item ids go
// into the log as a short hash (Tag), never as they are.
//
// The package knows nothing about the tools: each opens its own file under
// its data directory and names its own caps.
package budget

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	dayFmt     = "2006-01-02"
	daysKept   = 30
	window     = 24 * time.Hour
	itemKept   = 60 * 24 * time.Hour // an item nobody touched this long is forgotten
	backoffMin = 5 * time.Minute
	// BackoffMax is the longest wait after refused starts.
	BackoffMax = 6 * time.Hour
)

// Why a start was not allowed.
const (
	OK      = ""
	Capped  = "cap"     // the day's starts are used up
	Backoff = "backoff" // the routine API refused lately
)

// Day is one UTC day's counts.
type Day struct {
	Starts  int `json:"starts,omitempty"`  // routine starts by the server
	Refused int `json:"refused,omitempty"` // starts the routine API refused
	Capped  int `json:"capped,omitempty"`  // starts and hand-outs held back by a cap
	Handed  int `json:"handed,omitempty"`  // items handed to the routine
	Answers int `json:"answers,omitempty"` // answers received
	Applied int `json:"applied,omitempty"` // items those answers settled
	Stale   int `json:"stale,omitempty"`   // items they could not settle
}

type item struct {
	Times []time.Time `json:"times,omitempty"` // hand-outs in the last 24 hours
	Total int         `json:"total,omitempty"` // hand-outs ever
	Last  time.Time   `json:"last"`
	Held  time.Time   `json:"held,omitempty"` // when a cap last held it back
}

type state struct {
	Days  map[string]*Day  `json:"days,omitempty"`
	Items map[string]*item `json:"items,omitempty"`

	// The last start: when, for which queue, and how often in a row for it.
	LastStart time.Time `json:"last_start,omitempty"`
	Mark      string    `json:"mark,omitempty"`
	MarkN     int       `json:"mark_n,omitempty"`

	// The back-off after a refused start.
	RefusedAt     time.Time `json:"refused_at,omitempty"`
	RefusedStatus int       `json:"refused_status,omitempty"`
	RefusedN      int       `json:"refused_n,omitempty"` // refusals in a row
	Until         time.Time `json:"until,omitempty"`     // no start before this

	CapLogged string `json:"cap_logged,omitempty"` // the day the "limit reached" line was written
}

// Store is one tool's budget. A nil *Store allows everything and counts
// nothing, so a tool built without one behaves as before.
type Store struct {
	mu   sync.Mutex
	path string
	name string // the tool, for the log
	now  func() time.Time
	st   state
}

// Open reads the budget at path (made on the first write). name is the
// tool's name in the log lines. A file that can't be read starts an empty
// budget and says so.
func Open(path, name string) *Store {
	s := &Store{path: path, name: name, now: time.Now}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &s.st); err != nil {
			log.Printf("%s: budget: the file could not be read, counting from zero: %v", name, err)
			s.st = state{}
		}
	}
	return s
}

// SetClock replaces the clock (tests).
func (s *Store) SetClock(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}

// Tag is an item id as the log shows it: a short hash.
func Tag(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

func (s *Store) dayLocked(now time.Time) *Day {
	key := now.UTC().Format(dayFmt)
	if s.st.Days == nil {
		s.st.Days = map[string]*Day{}
	}
	d := s.st.Days[key]
	if d == nil {
		d = &Day{}
		s.st.Days[key] = d
		oldest := now.UTC().AddDate(0, 0, -daysKept).Format(dayFmt)
		for k := range s.st.Days {
			if k < oldest {
				delete(s.st.Days, k)
			}
		}
		for k, it := range s.st.Items { // once a day: forget what nobody touched
			if now.Sub(it.Last) > itemKept {
				delete(s.st.Items, k)
			}
		}
	}
	return d
}

// saveLocked writes the file: a temp file, then a rename.
func (s *Store) saveLocked() {
	data, err := json.Marshal(s.st)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		log.Printf("%s: budget: %v", s.name, err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".budget-*")
	if err != nil {
		log.Printf("%s: budget: %v", s.name, err)
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil && cerr == nil {
		os.Chmod(tmp.Name(), 0o600)
		werr = os.Rename(tmp.Name(), s.path)
	}
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		log.Printf("%s: budget: saving failed", s.name)
	}
}

// --- Starts -------------------------------------------------------------------

// CanStart says whether the server may start the routine now: not while the
// API's refusal still holds, and not past max starts this UTC day. It counts
// nothing. The first "no" of a day for the cap is one log line.
func (s *Store) CanStart(max int) (why string) {
	if s == nil {
		return OK
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canStartLocked(max, s.now())
}

func (s *Store) canStartLocked(max int, now time.Time) string {
	if now.Before(s.st.Until) {
		return Backoff
	}
	if d := s.dayLocked(now); d.Starts >= max {
		if today := now.UTC().Format(dayFmt); s.st.CapLogged != today {
			s.st.CapLogged = today
			d.Capped++
			log.Printf("%s: budget: routine limit reached today (%d starts): what waits is read by the scheduled run or tomorrow", s.name, d.Starts)
			s.saveLocked()
		}
		return Capped
	}
	return OK
}

// Start counts one start of the routine at now (the caller's own reading of
// the clock), for the queue named by mark ("" when the tool keeps no mark),
// and logs it. It reports false, and counts nothing, when CanStart says no.
func (s *Store) Start(now time.Time, max int, mark string) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.canStartLocked(max, now) != OK {
		return false
	}
	d := s.dayLocked(now)
	d.Starts++
	if mark != "" && mark == s.st.Mark {
		s.st.MarkN++
	} else {
		s.st.Mark, s.st.MarkN = mark, 1
	}
	s.st.LastStart = now
	log.Printf("%s: budget: routine start %d of %d today", s.name, d.Starts, max)
	s.saveLocked()
	return true
}

// Last is the last start: the queue it was for, how many starts in a row
// that queue got, and when.
func (s *Store) Last() (mark string, n int, at time.Time) {
	if s == nil {
		return "", 0, time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Mark, s.st.MarkN, s.st.LastStart
}

// ResetLast forgets the last start altogether (a new token was pasted): the
// queue is tried again at once. The day's count stays.
func (s *Store) ResetLast() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Mark, s.st.MarkN, s.st.LastStart = "", 0, time.Time{}
	s.st.RefusedN, s.st.Until = 0, time.Time{}
	s.saveLocked()
}

// ClearMark forgets which queue the last start was for (the queue emptied),
// so the next queue starts the routine again.
func (s *Store) ClearMark() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Mark == "" && s.st.MarkN == 0 {
		return
	}
	s.st.Mark, s.st.MarkN = "", 0
	s.saveLocked()
}

// Result takes what the routine API answered to a start (0: it could not be
// reached). 200 clears the back-off. A refusal (any 4xx or 5xx) starts or
// doubles it: 5 minutes, 10, 20, ... at most 6 hours, kept on disk.
func (s *Store) Result(status int) {
	if s == nil || status == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if status < 400 {
		if s.st.RefusedN != 0 || !s.st.Until.IsZero() {
			s.st.RefusedN, s.st.Until = 0, time.Time{}
			s.saveLocked()
		}
		return
	}
	wait := backoffMin
	for i := 0; i < s.st.RefusedN && wait < BackoffMax; i++ {
		wait *= 2
	}
	if wait > BackoffMax {
		wait = BackoffMax
	}
	s.st.RefusedN++
	s.st.RefusedAt, s.st.RefusedStatus, s.st.Until = now, status, now.Add(wait)
	s.dayLocked(now).Refused++
	log.Printf("%s: budget: the routine API refused the start (%d), refusal %d in a row: no start for %s", s.name, status, s.st.RefusedN, wait)
	s.saveLocked()
}

// --- Items --------------------------------------------------------------------

func (s *Store) countLocked(key string, now time.Time) (recent, total int) {
	it := s.st.Items[key]
	if it == nil {
		return 0, 0
	}
	for _, t := range it.Times {
		if now.Sub(t) < window {
			recent++
		}
	}
	return recent, it.Total
}

// Count is how often an item was handed out: in the last 24 hours, and ever.
func (s *Store) Count(key string) (recent, total int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.countLocked(key, s.now())
}

// holdLocked notes that a cap held an item back: one log line per item per
// 24 hours, however often the queue is looked at.
func (s *Store) holdLocked(key string, now time.Time, what string, n, max int) {
	it := s.st.Items[key]
	if it == nil || now.Sub(it.Held) < window {
		return
	}
	it.Held = now
	s.dayLocked(now).Capped++
	log.Printf("%s: budget: item %s reached its limit (%d of %d %s): it waits", s.name, Tag(key), n, max, what)
	s.saveLocked()
}

// Allow says whether an item may be handed out once more: fewer than max
// times in the last 24 hours. It counts nothing.
func (s *Store) Allow(key string, max int) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	n, _ := s.countLocked(key, now)
	if n < max {
		if it := s.st.Items[key]; it != nil && !it.Held.IsZero() {
			it.Held = time.Time{} // free again: off the page's count
			s.saveLocked()
		}
		return true
	}
	s.holdLocked(key, now, "in 24 hours", n, max)
	return false
}

// AllowTotal is Allow for a limit over the item's whole life.
func (s *Store) AllowTotal(key string, max int) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	_, n := s.countLocked(key, now)
	if n < max {
		return true
	}
	s.holdLocked(key, now, "in total", n, max)
	return false
}

// Record counts one hand-out of an item.
func (s *Store) Record(keys ...string) {
	if s == nil || len(keys) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.st.Items == nil {
		s.st.Items = map[string]*item{}
	}
	for _, key := range keys {
		it := s.st.Items[key]
		if it == nil {
			it = &item{}
			s.st.Items[key] = it
		}
		kept := it.Times[:0]
		for _, t := range it.Times {
			if now.Sub(t) < window {
				kept = append(kept, t)
			}
		}
		it.Times = append(kept, now)
		it.Total++
		it.Last = now
	}
	s.dayLocked(now).Handed += len(keys)
	s.saveLocked()
}

// Reset forgets an item's counts: a person asked for it again.
func (s *Store) Reset(keys ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		delete(s.st.Items, key)
	}
	s.saveLocked()
}

// Answer logs one answer from the routine: how many items it settled and how
// many it could not (stale, unknown).
func (s *Store) Answer(applied, stale int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.dayLocked(s.now())
	d.Answers++
	d.Applied += applied
	d.Stale += stale
	log.Printf("%s: budget: answer received: %d settled, %d not", s.name, applied, stale)
	s.saveLocked()
}

// HandedOut logs one hand-out of the queue (the items are counted by Record).
func (s *Store) HandedOut(n, remaining int) {
	if s == nil || n == 0 {
		return
	}
	log.Printf("%s: budget: handed %d item(s) to the routine, %d more wait", s.name, n, remaining)
}

// --- For the page ---------------------------------------------------------------

// View is the budget as a page shows it. It is a copy: reading it changes
// nothing.
type View struct {
	Today         Day
	Max           int       // the day's cap on starts
	Limit         bool      // the day's starts are used up
	Refused       bool      // the routine API refused lately and the back-off still holds
	RefusedStatus int       // what it answered
	Until         time.Time // no start before this
	Held          int       // items a cap is holding back right now
	LastStart     time.Time
}

// Snapshot is the budget right now, against the day's cap on starts.
func (s *Store) Snapshot(max int) View {
	v := View{Max: max}
	if s == nil {
		return v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if d := s.st.Days[now.UTC().Format(dayFmt)]; d != nil {
		v.Today = *d
	}
	v.Limit = v.Today.Starts >= max
	if now.Before(s.st.Until) {
		v.Refused, v.RefusedStatus, v.Until = true, s.st.RefusedStatus, s.st.Until
	}
	for _, it := range s.st.Items {
		if !it.Held.IsZero() && now.Sub(it.Held) < window {
			v.Held++
		}
	}
	v.LastStart = s.st.LastStart
	return v
}

// Pill is the short line for the tool's page: "" while all is well.
func (v View) Pill() string {
	switch {
	case v.Refused && v.RefusedStatus == 401:
		return "Routine token refused"
	case v.Refused && v.RefusedStatus == 429:
		return "Claude's routine limit reached"
	case v.Refused:
		return "Routine can't be started"
	case v.Limit:
		return "Routine limit reached today"
	case v.Held > 0:
		return "Daily read limit reached"
	}
	return ""
}

// Title is the longer line behind the pill.
func (v View) Title() string {
	switch {
	case v.Refused:
		return "The routine API refused the last start (" + itoa(v.RefusedStatus) + "). No start before " + v.Until.UTC().Format("15:04") + " UTC; the scheduled run still reads what waits."
	case v.Limit:
		return itoa(v.Today.Starts) + " of " + itoa(v.Max) + " starts used today (UTC). What waits is read by the scheduled run, or tomorrow."
	case v.Held > 0:
		return itoa(v.Held) + " item(s) reached the limit for one day. They wait until tomorrow; nothing is dropped."
	}
	return ""
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
