package snitch

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Person is one team member with a page of their own. The link token and
// the PIN are made once and never change.
type Person struct {
	ID    string
	Name  string
	Token string
	PIN   string
	Email string // empty for now: the key for matching the humans app later
	TZ    string // the person's own day ("today" on their page); Europe/London unless set
}

// Link is one chip on a mission pill.
type Link struct{ Label, URL string }

// Seg is one stretch of work on a task; a zero To means the clock runs.
type Seg struct {
	From time.Time
	To   time.Time
}

// Task is a mission placed on a day. What the worker reads (name, how-to,
// links) is copied in when it's placed, so later catalogue changes don't
// rewrite a week already planned.
type Task struct {
	ID        string
	Mission   string
	Name      string
	Brand     string
	Event     string // event id, "" for a generic mission
	EventName string
	Day       int // 0 = Monday ... 4 = Friday
	Start     int // minutes from the left end of the day's track (a place on the timeline, not a clock time)
	Minutes   int
	Note      string
	// DaySensitive: the mission has to be done on its own day; the worker
	// can't move it to another one.
	DaySensitive bool `json:",omitempty"`
	// Priority: the mission goes first, before the others of its day.
	Priority bool `json:",omitempty"`
	// TimeOn: time-sensitive, to be done at TimeAt (minutes from midnight)
	// in TimeZone, the clock of the people it reaches; TimePlace is that
	// zone as the board says it ("NYC"). No TimeZone: the worker's own time.
	TimeOn    bool   `json:",omitempty"`
	TimeAt    int    `json:",omitempty"`
	TimeZone  string `json:",omitempty"`
	TimePlace string `json:",omitempty"`
	// Where: typed on the note tab; empty = the mission's own.
	Where string `json:",omitempty"`
	// QtyRate: how many per half hour, typed on the note tab (as a
	// quantity); 0 = the mission's rate. The quantity follows the length.
	QtyRate float64 `json:",omitempty"`
	How     string
	Links   []Link

	Segs     []Seg
	Done     bool
	DoneAt   time.Time
	DoneNote string
	DoneLink string
	DoneQty  int `json:",omitempty"` // how many the worker counted, where the mission asks for a number
}

func (t *Task) Running() bool { return len(t.Segs) > 0 && t.Segs[len(t.Segs)-1].To.IsZero() }
func (t *Task) Started() bool { return len(t.Segs) > 0 }

// Spent is the time on the clock so far.
func (t *Task) Spent(now time.Time) time.Duration {
	var d time.Duration
	for _, s := range t.Segs {
		to := s.To
		if to.IsZero() {
			to = now
		}
		if to.After(s.From) {
			d += to.Sub(s.From)
		}
	}
	return d
}

// State: "" (not started), running, paused, done.
func (t *Task) State() string {
	switch {
	case t.Done:
		return "done"
	case t.Running():
		return "running"
	case t.Started():
		return "paused"
	}
	return ""
}

// Week is one person's Monday-Friday plan.
type Week struct {
	Person   string
	ID       string     // 2026-W47
	Weekly   float64    // the worker's hours for the week, set on this week; 0 = as the weeks before
	Hours    [5]float64 // no longer used: each day had its own hours
	Tasks    []*Task
	Locked   bool
	LockedAt time.Time
}

func (w *Week) task(id string) *Task {
	for _, t := range w.Tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// noCap is a day with no end, for weeks read from disk as they were planned.
const noCap = 1 << 30

// fit finds where a mission can sit on a day's track and how long it may
// be there. It starts at start when that spot is free, otherwise right
// after the mission lying there. It never reaches past the next mission or
// past the end of the day (cap, in minutes): a mission too long for the
// gap is trimmed to it. The day's hours are fixed; ok is false when the
// day has no room left from there on. skip is the mission being moved (its
// old place doesn't count).
func (w *Week) fit(day, start, minutes int, skip *Task, cap int) (at, length int, ok bool) {
	if start < 0 {
		start = 0
	}
	start = start / 30 * 30
	for {
		if start >= cap {
			return 0, 0, false
		}
		limit, inside := cap, false
		for _, t := range w.Tasks {
			if t == skip || t.Day != day {
				continue
			}
			switch {
			case t.Start <= start && start < t.Start+t.Minutes:
				start, inside = (t.Start+t.Minutes+29)/30*30, true
			case t.Start > start && t.Start < limit:
				limit = t.Start
			}
		}
		if !inside {
			return start, min(minutes, limit-start), true
		}
	}
}

// insert makes room for a mission of that length where another one
// (before) starts: before and whatever follows it slide right, into the
// gaps behind them. The day still ends at cap, so the newcomer is trimmed
// to what the day has left; ok is false when that is nothing. skip is the
// mission being moved. The slide is applied here; the caller places the
// newcomer at the returned spot.
func (w *Week) insert(before *Task, minutes int, skip *Task, cap int) (at, length int, ok bool) {
	return w.insertAt(before.Day, before.Start, minutes, skip, cap)
}

// insertAt is insert for a spot on the day (a paste in between two tasks,
// Marek 2026-11-29): what starts there or later slides right just as far
// as the newcomer needs. A spot inside a task is no spot.
func (w *Week) insertAt(day, at, minutes int, skip *Task, cap int) (_, length int, ok bool) {
	at = max(0, at) / 30 * 30
	var after []*Task
	for _, o := range w.Tasks {
		if o != skip && o.Day == day && o.Start < at && at < o.Start+o.Minutes {
			return 0, 0, false
		}
		if o != skip && o.Day == day && o.Start >= at {
			after = append(after, o)
		}
	}
	sort.SliceStable(after, func(i, j int) bool { return after[i].Start < after[j].Start })
	// slide returns where everything ends up with the newcomer that long.
	slide := func(length int) ([]int, int) {
		starts, cur := make([]int, len(after)), at+length
		for i, o := range after {
			starts[i] = max(o.Start, (cur+29)/30*30)
			cur = starts[i] + o.Minutes
		}
		return starts, cur
	}
	for length = minutes; length >= 30; length = (length - 1) / 30 * 30 {
		if starts, end := slide(length); end <= cap {
			for i, o := range after {
				o.Start = starts[i]
			}
			return at, length, true
		}
	}
	return 0, 0, false
}

// grow stretches (or shrinks) a mission to the wanted length. The missions
// behind it slide right as it grows, into the gaps behind them, as far as
// the end of the day; it stops growing when the day is full.
func (w *Week) grow(t *Task, minutes, cap int) {
	minutes = max(30, minutes/30*30)
	if minutes <= t.Minutes {
		t.Minutes = minutes
		return
	}
	var after []*Task
	for _, o := range w.Tasks {
		if o != t && o.Day == t.Day && o.Start > t.Start {
			after = append(after, o)
		}
	}
	sort.SliceStable(after, func(i, j int) bool { return after[i].Start < after[j].Start })
	for length := minutes; length > t.Minutes; length -= 30 {
		starts, cur := make([]int, len(after)), t.Start+length
		for i, o := range after {
			starts[i] = max(o.Start, (cur+29)/30*30)
			cur = starts[i] + o.Minutes
		}
		if cur <= cap {
			for i, o := range after {
				o.Start = starts[i]
			}
			t.Minutes = length
			return
		}
	}
}

// growLeft stretches (or shrinks) a mission by its left edge: its end stays
// where it is. Into free time it simply grows; when another mission is in
// the way that one (and the ones before it) slide left, into the gaps
// before them; when the day has nothing left before it, it stops.
func (w *Week) growLeft(t *Task, minutes int) {
	minutes = max(30, minutes/30*30)
	if minutes <= t.Minutes {
		t.Start, t.Minutes = t.Start+t.Minutes-minutes, minutes
		return
	}
	var before []*Task
	for _, o := range w.Tasks {
		if o != t && o.Day == t.Day && o.Start < t.Start {
			before = append(before, o)
		}
	}
	sort.SliceStable(before, func(i, j int) bool { return before[i].Start > before[j].Start }) // nearest first
	for length := minutes; length > t.Minutes; length -= 30 {
		start := t.Start - (length - t.Minutes)
		starts, limit := make([]int, len(before)), start
		for i, o := range before {
			starts[i] = o.Start
			if o.Start+o.Minutes > limit {
				starts[i] = (limit - o.Minutes) / 30 * 30
				if limit-o.Minutes < 0 {
					starts[i] = -1
				}
			}
			limit = starts[i]
		}
		if limit >= 0 && start >= 0 {
			for i, o := range before {
				o.Start = starts[i]
			}
			t.Start, t.Minutes = start, length
			return
		}
	}
}

// fullEvent is the event's whole name for a pill: "SREday Campinas 2026 Q4"
// from the short name and the event's folder (2026-campinas-q4). Conf42
// names carry their year already.
func fullEvent(id, name string) string {
	_, folder, ok := strings.Cut(id, "/")
	if m := eventFolder.FindStringSubmatch(folder); ok && m != nil && name != "" {
		return name + " " + m[1] + " Q" + m[2]
	}
	return name
}

// free reports whether a stretch of a day's track has nothing on it and
// ends inside the day.
func (w *Week) free(day, start, minutes, cap int) bool {
	if start < 0 || start+minutes > cap {
		return false
	}
	for _, o := range w.Tasks {
		if o.Day == day && start < o.Start+o.Minutes && o.Start < start+minutes {
			return false
		}
	}
	return true
}

// room is how long a mission may grow: up to the next one, and never past
// the end of the day.
func (w *Week) room(t *Task, cap int) int {
	room := max(cap-t.Start, t.Minutes) // a mission already past the day's end may shrink, not grow
	for _, o := range w.Tasks {
		if o != t && o.Day == t.Day && o.Start > t.Start && o.Start-t.Start < room {
			room = o.Start - t.Start
		}
	}
	return room
}

// spread gives every mission its own stretch: weeks planned before
// missions had a place had them all at the start of the day.
func (w *Week) spread() {
	var done []*Task
	all := w.Tasks
	for _, t := range all {
		w.Tasks = done
		t.Start, _, _ = w.fit(t.Day, t.Start, t.Minutes, nil, noCap)
		done = append(done, t)
	}
	w.Tasks = all
}

// dayStarted: the worker has touched this day, so it can't change any more.
func (w *Week) dayStarted(day int) bool {
	for _, t := range w.Tasks {
		if t.Day == day && t.Started() {
			return true
		}
	}
	return false
}

// Entry is one line of a person's log.
type Entry struct {
	T    time.Time
	Kind string // open pin_ok pin_fail start resume pause finish away back auto_pause lock unlock edit test
	Task string `json:",omitempty"`
	Name string `json:",omitempty"`
	Note string `json:",omitempty"`
	Link string `json:",omitempty"`
}

// Store keeps everything in plain files under dir. The Server's lock guards it.
type Store struct {
	dir    string
	people []Person
	weeks  map[string]*Week // person/weekID
	custom []Mission
	// rates: a mission's quantity per half hour as the operator last set
	// it on the board; it replaces the catalogue's from then on.
	rates map[string]float64
	// bins: tasks dragged to the bin, each with the week it happened in.
	bins []Binned
	// shadow: test mode's copy (testmode.go). It never writes to disk; its
	// undo history lives in mem.
	shadow bool
	mem    map[string]History
}

// purgeMark: everything planned and logged before 2026-11-29 was Marek
// trying the tool out. It is cleared once, at the first start after that;
// the people, their links and PINs, and Claude's setup stay.
const purgeMark = "purged-2026-11-29"

func purgeOnce(dir string) {
	mark := filepath.Join(dir, purgeMark)
	if _, err := os.Stat(mark); err == nil {
		return
	}
	for _, pat := range []string{"weeks/*/*.json", "history/*/*.json", "summaries/*/*.json", "log/*.jsonl"} {
		files, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pat)))
		for _, f := range files {
			os.Remove(f)
		}
	}
	for _, f := range []string{"missions.json", "rates.json", "lessons.json", "jobs.json"} {
		os.Remove(filepath.Join(dir, f))
	}
	os.WriteFile(mark, []byte("cleared\n"), 0o600)
}

func OpenStore(dir string) (*Store, error) {
	for _, d := range []string{dir, filepath.Join(dir, "weeks"), filepath.Join(dir, "log"), filepath.Join(dir, "summaries"), filepath.Join(dir, "reviews")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	purgeOnce(dir)
	st := &Store{dir: dir, weeks: map[string]*Week{}, mem: map[string]History{}}
	if !readJSON(filepath.Join(dir, "people.json"), &st.people) || len(st.people) == 0 {
		for _, name := range []string{"Anya", "Magda", "Petras"} {
			p, err := newPerson(name)
			if err != nil {
				return nil, err
			}
			st.people = append(st.people, p)
		}
		if err := writeJSON(filepath.Join(dir, "people.json"), st.people); err != nil {
			return nil, err
		}
	}
	// PINs are four digits (Marek, 2026-11-14): anyone still holding one of
	// the first six-digit ones gets a new one, once.
	changed := false
	for i := range st.people {
		if len(st.people[i].PIN) != 4 {
			pin, err := newPIN()
			if err != nil {
				return nil, err
			}
			st.people[i].PIN, changed = pin, true
		}
	}
	if changed {
		if err := writeJSON(filepath.Join(dir, "people.json"), st.people); err != nil {
			return nil, err
		}
	}
	readJSON(filepath.Join(dir, "missions.json"), &st.custom)
	readJSON(filepath.Join(dir, "bins.json"), &st.bins)
	st.rates = map[string]float64{}
	readJSON(filepath.Join(dir, "rates.json"), &st.rates)
	files, _ := filepath.Glob(filepath.Join(dir, "weeks", "*", "*.json"))
	for _, f := range files {
		var w Week
		if readJSON(f, &w) && w.Person != "" && w.ID != "" {
			w.spread()
			st.weeks[w.Person+"/"+w.ID] = &w
		}
	}
	return st, nil
}

func newPerson(name string) (Person, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return Person{}, err
	}
	pin, err := newPIN()
	if err != nil {
		return Person{}, err
	}
	return Person{ID: strings.ToLower(name), Name: name, Token: hex.EncodeToString(b), PIN: pin, TZ: "Europe/London"}, nil
}

// newPIN is a worker's PIN: four digits.
func newPIN() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%04d", n.Int64()), nil
}

// setTZ keeps the clock a worker confirmed on their own page.
func (st *Store) setTZ(id, tz string) error {
	for i := range st.people {
		if st.people[i].ID == id {
			st.people[i].TZ = tz
		}
	}
	return writeJSON(filepath.Join(st.dir, "people.json"), st.people)
}

func (st *Store) person(id string) (Person, bool) {
	for _, p := range st.people {
		if p.ID == id {
			return p, true
		}
	}
	return Person{}, false
}

func (st *Store) byToken(token string) (Person, bool) {
	for _, p := range st.people {
		if p.Token == token {
			return p, true
		}
	}
	return Person{}, false
}

// week returns the person's week, a blank 8-hours-a-day one when it was
// never planned (not saved until something is put on it).
func (st *Store) week(person, id string) *Week {
	if w, ok := st.weeks[person+"/"+id]; ok {
		return w
	}
	return &Week{Person: person, ID: id, Hours: [5]float64{8, 8, 8, 8, 8}}
}

// History is a week's board changes, for undo and redo: each entry is the
// week's missions as they were before (undo) or after (redo) a change.
type History struct {
	Undo, Redo [][]*Task
}

// historyMax: how many steps back the board can go.
const historyMax = 50

func (st *Store) historyPath(person, week string) string {
	return filepath.Join(st.dir, "history", person, week+".json")
}

func (st *Store) history(person, week string) History {
	if st.shadow {
		return st.mem[person+"/"+week]
	}
	var h History
	readJSON(st.historyPath(person, week), &h)
	return h
}

func (st *Store) saveHistory(person, week string, h History) error {
	if len(h.Undo) > historyMax {
		h.Undo = h.Undo[len(h.Undo)-historyMax:]
	}
	if len(h.Redo) > historyMax {
		h.Redo = h.Redo[len(h.Redo)-historyMax:]
	}
	if st.shadow {
		st.mem[person+"/"+week] = h
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.historyPath(person, week)), 0o700); err != nil {
		return err
	}
	return writeJSON(st.historyPath(person, week), h)
}

// remember keeps the missions as they were before a board change, so the
// change can be undone; a new change ends what could be redone.
func (st *Store) remember(person, week string, before []*Task) {
	h := st.history(person, week)
	h.Undo = append(h.Undo, before)
	h.Redo = nil
	st.saveHistory(person, week, h)
}

// cloneTasks copies missions deeply: a snapshot nothing else can change.
func cloneTasks(ts []*Task) []*Task {
	out := make([]*Task, 0, len(ts))
	for _, t := range ts {
		c := *t
		c.Links = append([]Link(nil), t.Links...)
		c.Segs = append([]Seg(nil), t.Segs...)
		out = append(out, &c)
	}
	return out
}

// copyTask is a fresh copy of a mission for another spot: the same mission,
// length, note, day-sensitive mark and links; no clock, not done.
func copyTask(o *Task) *Task {
	c := *o
	c.ID = newID()
	c.Segs, c.Done, c.DoneAt, c.DoneNote, c.DoneLink, c.DoneQty = nil, false, time.Time{}, "", "", 0
	c.Links = append([]Link(nil), o.Links...)
	return &c
}

func (st *Store) saveWeek(w *Week) error {
	sort.SliceStable(w.Tasks, func(i, j int) bool {
		if w.Tasks[i].Day != w.Tasks[j].Day {
			return w.Tasks[i].Day < w.Tasks[j].Day
		}
		return w.Tasks[i].Start < w.Tasks[j].Start
	})
	st.weeks[w.Person+"/"+w.ID] = w
	if st.shadow {
		return nil
	}
	dir := filepath.Join(st.dir, "weeks", w.Person)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, w.ID+".json"), w)
}

// defaultWeekly is a worker's week until someone types another value.
const defaultWeekly = 40

// weekly is the worker's hours in a week: the value set on that week, else
// the one from the nearest week before it that has one. So a change
// carries into every later week until it is changed again.
func (st *Store) weekly(person, id string) float64 {
	best, at := float64(defaultWeekly), ""
	for _, w := range st.weeks {
		if w.Person == person && w.Weekly > 0 && w.ID <= id && w.ID > at {
			best, at = w.Weekly, w.ID
		}
	}
	return best
}

// dayCap is the end of the worker's day on the track, in minutes.
func (st *Store) dayCap(person, id string) int { return int(st.perDay(person, id)*60 + .5) }

// perDay spreads the week evenly over Monday to Friday.
func (st *Store) perDay(person, id string) float64 { return st.weekly(person, id) / 5 }

// setWeekly sets the weekly hours from this week on: later weeks follow it
// (a value typed on a later week before is dropped).
func (st *Store) setWeekly(w *Week, hours float64) error {
	for _, o := range st.weeks {
		if o.Person == w.Person && o.ID > w.ID && o.Weekly > 0 {
			o.Weekly = 0
			if err := st.saveWeek(o); err != nil {
				return err
			}
		}
	}
	w.Weekly = hours
	return st.saveWeek(w)
}

// Binned is a task someone dragged to the bin under the tasks: "not
// needed any more". It stays in that week's bin for good, as the record
// of when it was let go. During that week it can be dragged back; from the
// week after, the task is no longer offered.
type Binned struct {
	Mission string
	Week    string
	Name    string
	Brand   string
	Family  string // "inperson" or "conf42" for a task every brand shares; "" otherwise
	At      time.Time
}

func (st *Store) saveBins() error {
	if st.shadow {
		return nil
	}
	return writeJSON(filepath.Join(st.dir, "bins.json"), st.bins)
}

// binnedBy: the week a task was binned in, "" when it wasn't.
func (st *Store) binnedIn(mission, family string) string {
	for _, b := range st.bins {
		if b.Mission == mission && (b.Family == "" || b.Family == family) {
			return b.Week
		}
	}
	return ""
}

func (st *Store) saveRates() error {
	if st.shadow {
		return nil
	}
	return writeJSON(filepath.Join(st.dir, "rates.json"), st.rates)
}

func (st *Store) saveCustom() error {
	if st.shadow {
		return nil
	}
	return writeJSON(filepath.Join(st.dir, "missions.json"), st.custom)
}

// appendLog adds one line to the person's log; lines are never rewritten.
func (st *Store) appendLog(person string, e Entry) {
	if st.shadow {
		return
	}
	st.writeLog(person, e)
}

// writeLog writes the line whatever the store: test mode's own entries
// (Kind "test") go into the person's real log, tagged.
func (st *Store) writeLog(person string, e Entry) {
	data, _ := json.Marshal(e)
	f, err := os.OpenFile(filepath.Join(st.dir, "log", person+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(data, '\n'))
	f.Sync()
	f.Close()
}

// readLog returns the person's entries from..to (to exclusive), oldest first.
func (st *Store) readLog(person string, from, to time.Time) []Entry {
	f, err := os.Open(filepath.Join(st.dir, "log", person+".jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.T.Before(from) || !e.T.Before(to) {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T.Before(out[j].T) })
	return out
}

func readJSON(path string, v any) bool {
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, v) == nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Weeks and days ---------------------------------------------------------

const dayFmt = "2006-01-02"

// weekID is the ISO week of t, as 2026-W47.
func weekID(t time.Time) string {
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

// mondayOf returns the Monday (UTC midnight) of a week id.
func mondayOf(id string) (time.Time, bool) {
	var y, w int
	if _, err := fmt.Sscanf(id, "%d-W%d", &y, &w); err != nil || w < 1 || w > 53 || y < 2020 || y > 2100 {
		return time.Time{}, false
	}
	jan4 := time.Date(y, 1, 4, 0, 0, 0, 0, time.UTC) // always in week 1
	mon := jan4.AddDate(0, 0, -int((jan4.Weekday()+6)%7))
	return mon.AddDate(0, 0, (w-1)*7), true
}

// dateOf is the calendar day of t in loc, as a UTC midnight (days are
// compared as dates, never as instants).
func dateOf(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func parseDay(s string) time.Time {
	t, _ := time.Parse(dayFmt, s)
	return t
}

// fmtMin: 30 min, 1 h, 1 h 30.
func fmtMin(m int) string {
	if m < 0 {
		m = 0
	}
	h, r := m/60, m%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d min", r)
	case r == 0:
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %02d", h, r)
}

func fmtHours(h float64) string {
	return strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.1f", h), "0"), ".")
}
