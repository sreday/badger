package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/web"
)

// The failure log. Until 2026-12-21 a tool that failed said so in the
// server's journal only: Snap asked GitHub to start a job every hour for two
// weeks, was refused every time (1,379 lines), and nobody saw it. Now every
// line the tools log passes through here; the ones that say something went
// wrong are kept, per tool, and shown in two places:
//
//   - the hub (/) puts a red count on a tool's button: how many different
//     things went wrong there in the last 24 hours. A number only, the hub
//     has no login;
//   - /log, behind the admin login, lists them per tool: what, when last,
//     how often. The lines may carry names, so they never leave the login.
//
// Nothing has to call this: it reads the standard logger's output (main sets
// log.SetOutput), so a failure logged anywhere, today or in code not written
// yet, is counted. A line that repeats (the same words, other numbers) is one
// entry with a count, not a thousand.
//
// Kept in DATA_DIR/faults.json (400 entries at most, 30 days), so a restart
// or a deploy forgets nothing.
//
// An entry that was looked into is marked handled, with a note saying what
// was found (on /log, or by the debugging routine: faultsapi.go). A handled
// entry leaves the hub's count and greys out on /log. If the same line is
// logged again it comes back, red, with its old note.

const (
	faultKeep   = 400
	faultMaxAge = 30 * 24 * time.Hour
	faultFresh  = 24 * time.Hour
	faultText   = 300
	faultNote   = 600
)

// The tools, in the hub's order; "badger" is the server itself and anything
// that names no tool.
var faultTools = []string{"snap", "sniff", "snitch", "snoop", "snore", "snort", "snout", "snuffle", "snug", "badger"}

var (
	// "2026/12/21 14:15:48 " in front of every line of the standard logger.
	faultStamp = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(\.\d+)? `)
	// What a line that reports a failure says. Wide on purpose: a line too
	// many on a page behind a login costs a glance, a missed one costs weeks.
	faultWords = regexp.MustCompile(`(?i)could ?n[o']t|cannot|can'?t |fail|error|refus|not saved|not delivered|not sent|kept waiting|unreadable|timed out|timeout|panic|denied|invalid|gave up|giving up|stuck|missing|no such|(answered|said|status|http|code)[ :]+[45]\d\d\b`)
	// ...unless it only says there were none.
	faultNone   = regexp.MustCompile(`(?i)\b(no|0|zero) (errors?|failures?|failed)\b|\b0 of \d+ failed\b`)
	faultDigits = regexp.MustCompile(`\d+`)
)

type fault struct {
	Tool  string    `json:"tool"`
	Text  string    `json:"text"`  // the line as last logged, without its date
	Key   string    `json:"key"`   // tool + the text with its numbers taken out
	First time.Time `json:"first"` // first seen
	Last  time.Time `json:"last"`  // last seen
	N     int       `json:"n"`     // how many times
	Done  time.Time `json:"done"`  // marked handled (zero: open)
	Note  string    `json:"note,omitempty"`
	Back  bool      `json:"back,omitempty"` // logged again after it was handled
}

// id names an entry in a link: the start of its key's hash.
func (it *fault) id() string {
	h := sha256.Sum256([]byte(it.Key))
	return hex.EncodeToString(h[:6])
}

func (it *fault) open() bool { return it.Done.IsZero() }

type faultLog struct {
	mu    sync.Mutex
	out   io.Writer // where every line still goes (stderr: the journal)
	path  string    // "" keeps nothing on disk
	items []*fault
	dirty bool
	now   func() time.Time
}

// faults is the server's one failure log; nil (tests, --check-data) counts nothing.
var faults *faultLog

func openFaults(path string, out io.Writer) *faultLog {
	f := &faultLog{out: out, path: path, now: time.Now}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			json.Unmarshal(b, &f.items) // a broken file starts an empty log
		}
	}
	return f
}

// faultTool: which tool a line is from, by its first word ("Snap: ...",
// "snort: ...", "Snug: ...").
func faultTool(line string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	first = strings.ToLower(strings.TrimRight(first, ":,"))
	for _, t := range faultTools {
		if first == t {
			return t
		}
	}
	return "badger"
}

// Write is the standard logger's output: one call per logged line. It must
// never log itself (the logger holds its lock while it writes).
func (f *faultLog) Write(p []byte) (int, error) {
	n, err := f.out.Write(p)
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		f.note(faultStamp.ReplaceAllString(line, ""))
	}
	return n, err
}

func (f *faultLog) note(line string) {
	line = strings.TrimSpace(line)
	if line == "" || !faultWords.MatchString(line) || faultNone.MatchString(line) {
		return
	}
	if r := []rune(line); len(r) > faultText {
		line = string(r[:faultText]) + "..."
	}
	tool := faultTool(line)
	key := tool + "|" + faultDigits.ReplaceAllString(line, "#")
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now().UTC()
	f.dirty = true
	for _, it := range f.items {
		if it.Key == key {
			it.Text, it.Last, it.N = line, now, it.N+1
			if !it.open() { // handled, and here it is again
				it.Done, it.Back = time.Time{}, true
			}
			return
		}
	}
	f.items = append(f.items, &fault{Tool: tool, Text: line, Key: key, First: now, Last: now, N: 1})
	f.trim(now)
}

// trim drops what is older than 30 days, then the longest-quiet entries past 400.
func (f *faultLog) trim(now time.Time) {
	keep := f.items[:0]
	for _, it := range f.items {
		if now.Sub(it.Last) < faultMaxAge {
			keep = append(keep, it)
		}
	}
	f.items = keep
	if len(f.items) > faultKeep {
		sort.SliceStable(f.items, func(a, b int) bool { return f.items[a].Last.After(f.items[b].Last) })
		f.items = f.items[:faultKeep]
	}
}

// save writes the log when it changed: a new file beside the old one, then
// swapped in, so a stop halfway leaves the old file whole.
func (f *faultLog) save() error {
	if f == nil || f.path == "" {
		return nil
	}
	f.mu.Lock()
	if !f.dirty {
		f.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(f.items)
	f.dirty = false
	f.mu.Unlock()
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

// run saves every 20 seconds until the server stops, and once more then.
// A failed save is not logged (that line would come back here and mark the
// log changed again, for ever); the next round tries again.
func (f *faultLog) run(life *web.Life) {
	for life.Sleep(20 * time.Second) {
		f.save()
	}
	f.save()
}

// fresh: per tool, how many different things went wrong in the last 24 hours
// and are not handled yet.
func (f *faultLog) fresh() map[string]int {
	out := map[string]int{}
	if f == nil {
		return out
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	for _, it := range f.items {
		if it.open() && now.Sub(it.Last) < faultFresh {
			out[it.Tool]++
		}
	}
	return out
}

type faultRow struct {
	Text  string
	When  string // "Dec 21 14:05 UTC"
	Since string // first seen, when it is not the same minute
	N     int
	Fresh bool // in the last 24 hours and not handled: red
	ID    string
	Done  bool // handled
	Note  string
	Back  bool // came back after it was handled
}

type faultGroup struct {
	Tool  string
	Fresh int
	Rows  []faultRow
}

// groups: every tool in the hub's order (or only one), newest first.
func (f *faultLog) groups(only string) []faultGroup {
	var items []fault
	now := time.Now()
	if f != nil {
		f.mu.Lock()
		now = f.now()
		for _, it := range f.items {
			items = append(items, *it)
		}
		f.mu.Unlock()
	}
	sort.SliceStable(items, func(a, b int) bool { return items[a].Last.After(items[b].Last) })
	const stamp = "Jan 2 15:04"
	var out []faultGroup
	for _, t := range faultTools {
		if only != "" && only != t {
			continue
		}
		g := faultGroup{Tool: t}
		for _, it := range items {
			if it.Tool != t {
				continue
			}
			row := faultRow{Text: it.Text, When: it.Last.UTC().Format(stamp) + " UTC", N: it.N, Fresh: it.open() && now.Sub(it.Last) < faultFresh,
				ID: it.id(), Done: !it.open(), Note: it.Note, Back: it.Back && it.open()}
			if it.Last.Sub(it.First) >= time.Minute {
				row.Since = it.First.UTC().Format(stamp)
			}
			if row.Fresh {
				g.Fresh++
			}
			g.Rows = append(g.Rows, row)
		}
		out = append(out, g)
	}
	return out
}

// handle marks an entry handled (or open again) and sets its note; an empty
// note leaves the one it has. False: no such entry.
func (f *faultLog) handle(id string, done bool, note string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.items {
		if it.id() != id {
			continue
		}
		if note = strings.TrimSpace(note); note != "" {
			if r := []rune(note); len(r) > faultNote {
				note = string(r[:faultNote]) + "..."
			}
			it.Note = note
		}
		if done && it.open() {
			it.Done, it.Back = f.now().UTC(), false
		} else if !done {
			it.Done = time.Time{}
		}
		f.dirty = true
		return true
	}
	return false
}

// handleLogDone is the button on /log: an entry is handled, or open again.
func (s *Server) handleLogDone(w http.ResponseWriter, r *http.Request) {
	faults.handle(r.PathValue("id"), r.FormValue("open") == "", "")
	back := "/log"
	if t := r.FormValue("tool"); t != "" && faultTool(t) == t {
		back += "?tool=" + t
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// hubFaults is what the hub shows: the count per tool and their sum.
func hubFaults() (map[string]int, int) {
	m := faults.fresh()
	total := 0
	for _, n := range m {
		total += n
	}
	return m, total
}

// handleLog is /log, behind the admin login: the failures per tool.
// ?tool=snap shows one tool.
func (s *Server) handleLog(w http.ResponseWriter, r *http.Request) {
	only := r.URL.Query().Get("tool")
	known := false
	for _, t := range faultTools {
		known = known || t == only
	}
	if !known {
		only = ""
	}
	_, total := hubFaults()
	s.render(w, "log.html", map[string]any{"Groups": faults.groups(only), "Only": only, "Tools": faultTools, "Total": total})
}
