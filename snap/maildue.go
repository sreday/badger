package snap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sreday/badger/sites"
	"github.com/sreday/badger/web"
)

// What was due, and alerts (Marek 2026-12-06: "make it as efficient and as
// resilient as possible").
//
// The mail log only knows what senders report. A job that never runs reports
// nothing, so on its own the log can't tell "nothing to do" from "never ran".
// On 2026-12-05 two Deck dump reminders were never sent for that reason:
// GitHub ran the hourly job only every 6-9 hours and skipped the whole
// 12:00-15:59 window.
//
// So Snap works out by itself what has to go out, from the events it already
// reads (lineup.go), and checks it off as reports come in:
//
//   - Deck dump reminder: day 1 of every event at 12:00 local, window until
//     16:00 (the same window as deckdump_pull.py). A "sent" report with the
//     event folder as key checks it off, on time or late; "skipped" (every
//     talk has a deck) makes it not needed; nothing by 16:00 makes it missed.
//   - Snap also starts the reminder job itself (a repository event, see
//     dispatch), once an hour per repo, when the repo has not reported for
//     55 minutes. GitHub's own cron stays as the second way in; the job
//     never sends twice.
//
// Alerts (the Log pill's red count, the top of the mail dashboard): missed
// or failed due mail, jobs gone quiet, Snap unable to start a job, and
// failed sends of the last day. "Handled" hides one.

const (
	mailKeep    = 35 * 24 * time.Hour // mail lines kept in memory (the dashboard shows up to 30 days)
	checkKeep   = 72 * time.Hour      // check-in times kept, for the 48-hour strip
	dueKeep     = 60 * 24 * time.Hour // ledger entries kept
	dueAhead    = 21 * 24 * time.Hour // an event this far ahead is put on the ledger
	remindFrom  = 12                  // local hour the reminder may go (deckdump_pull.py REMIND_FROM_HOUR)
	remindTo    = 16                  // and the hour it may no longer
	trigGap     = 55 * time.Minute    // a repo heard from this recently needs no start
	remindFlow  = "deckdump-remind"
	remindWF    = "deckdump-remind.yml"
	failedAlert = 24 * time.Hour // a failed send stays an alert this long
)

var dueKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// dueItem is one email that had to go out.
type dueItem struct {
	Key    string    `json:"key"` // deckdump-remind/<source>/<folder>
	Flow   string    `json:"flow"`
	Source string    `json:"source"` // the reporting repo's brand key
	Folder string    `json:"folder"`
	Event  string    `json:"event"`
	Due    time.Time `json:"due"`
	End    time.Time `json:"end"`            // the window closes
	State  string    `json:"state"`          // waiting, ontime, late, missed, notneeded, failed
	At     time.Time `json:"at,omitempty"`   // when it was settled
	Note   string    `json:"note,omitempty"` // the reason, the recipients
	Run    string    `json:"run,omitempty"`  // the run that settled it
	TZ     string    `json:"tz,omitempty"`   // the event's offset, for showing local times
}

// trigState: Snap's last start of a repo's reminder job.
type trigState struct {
	At   time.Time `json:"at"`
	Code int       `json:"code"`
	Err  string    `json:"err,omitempty"`
}

// outboxCache: outbox.jsonl (written by outbox.go), read again only when it changed.
type outboxCache struct {
	size  int64
	mod   time.Time
	lines []MailEntry
}

// remindSource: the brand key a site repo reports its reminder under.
func remindSource(repo string) string {
	if strings.Contains(repo, "promptengineering") {
		return "pec"
	}
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		return repo[i+1:]
	}
	return repo
}

func (s *Server) loadMailMemory() {
	m := &s.mail
	now := s.now()
	m.checks, m.due, m.trig, m.acks = map[string][]time.Time{}, map[string]*dueItem{}, map[string]trigState{}, map[string]time.Time{}
	readLines(filepath.Join(s.dir, "mail.jsonl"), func(b []byte) {
		var e MailEntry
		if json.Unmarshal(b, &e) == nil && now.Sub(e.At) <= mailKeep {
			m.lines = append(m.lines, e)
		}
	})
	readLines(filepath.Join(s.dir, "checkins.jsonl"), func(b []byte) {
		var c struct {
			K string    `json:"k"`
			T time.Time `json:"t"`
		}
		if json.Unmarshal(b, &c) == nil && now.Sub(c.T) <= checkKeep {
			m.checks[c.K] = append(m.checks[c.K], c.T)
		}
	})
	s.compactCheckins()
	for _, f := range []struct {
		name string
		v    any
	}{{"dueledger.json", &m.due}, {"triggers.json", &m.trig}, {"mailacks.json", &m.acks}} {
		if data, err := os.ReadFile(filepath.Join(s.dir, f.name)); err == nil {
			json.Unmarshal(data, f.v)
		}
	}
}

// compactCheckins rewrites checkins.jsonl with the last checkKeep only. Caller holds m.mu or is loading.
func (s *Server) compactCheckins() {
	m := &s.mail
	var buf bytes.Buffer
	for k, ts := range m.checks {
		for _, t := range ts {
			line, _ := json.Marshal(map[string]any{"k": k, "t": t})
			buf.Write(append(line, '\n'))
		}
	}
	tmp := filepath.Join(s.dir, "checkins.jsonl.tmp")
	if os.WriteFile(tmp, buf.Bytes(), 0o600) == nil {
		os.Rename(tmp, filepath.Join(s.dir, "checkins.jsonl"))
	}
	m.nCheck = 0
}

// noteCheckin keeps one report time. Caller holds m.mu.
func (s *Server) noteCheckin(k string, at time.Time) {
	m := &s.mail
	if m.checks == nil {
		m.checks = map[string][]time.Time{}
	}
	ts := append(m.checks[k], at)
	for len(ts) > 0 && at.Sub(ts[0]) > checkKeep {
		ts = ts[1:]
	}
	m.checks[k] = ts
	line, _ := json.Marshal(map[string]any{"k": k, "t": at})
	if f, err := os.OpenFile(filepath.Join(s.dir, "checkins.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	}
	if m.nCheck++; m.nCheck > 3000 {
		s.compactCheckins()
	}
}

// resolveDue checks a report against the ledger. Caller holds m.mu.
func (s *Server) resolveDue(e MailEntry) {
	m := &s.mail
	if e.Flow != remindFlow || m.due == nil {
		return
	}
	it := m.due[remindFlow+"/"+e.Source+"/"+e.Key]
	if it == nil && e.Key == "" && e.Event != "" { // older scripts: by the event's name
		ev := strings.ToLower(e.Event)
		for _, d := range m.due {
			if d.Source == e.Source && d.Event != "" && strings.HasPrefix(ev, strings.ToLower(d.Event)) && e.At.Sub(d.Due) > -24*time.Hour && e.At.Sub(d.Due) < 31*24*time.Hour {
				it = d
				break
			}
		}
	}
	if it == nil {
		return
	}
	open := it.State == "waiting" || it.State == "missed" || it.State == "failed"
	switch {
	case e.Outcome == "sent" && open:
		it.State, it.At, it.Run = "ontime", e.At, e.Run
		if e.At.After(it.End) {
			it.State = "late"
		}
		it.Note = plural(e.Recipients, "recipient", "recipients")
	case e.Outcome == "checked" && e.Key != "" && open: // the script found it sent already
		it.State, it.At, it.Note = "ontime", e.At, "sent earlier (the script saw it)"
		if e.At.After(it.End) {
			it.State = "late"
		}
	case e.Outcome == "skipped" && open:
		it.State, it.At, it.Run, it.Note = "notneeded", e.At, e.Run, e.Reason
	case e.Outcome == "failed" && open:
		it.State, it.At, it.Run, it.Note = "failed", e.At, e.Run, e.Reason
	default:
		return
	}
	writeJSON(s.dir, "dueledger.json", m.due)
}

// mailTick: put coming events on the ledger, mark what was missed, start
// quiet reminder jobs. Every few minutes (Start); network only for the
// lineups (cached an hour) and the job starts.
func (s *Server) mailTick(now time.Time) {
	lineups, _ := s.lineups.Get(now)
	m := &s.mail
	m.mu.Lock()
	if m.due == nil {
		m.due = map[string]*dueItem{}
	}
	changed := false
	for _, l := range lineups {
		src := remindSource(l.Repo)
		if l.Start.IsZero() || src == "pec" { // PEC's speakers get LLMday's reminder
			continue
		}
		st := l.Start
		due := time.Date(st.Year(), st.Month(), st.Day(), remindFrom, 0, 0, 0, st.Location())
		if due.Sub(now) > dueAhead || now.Sub(due) > 36*time.Hour {
			continue
		}
		key := remindFlow + "/" + src + "/" + l.Dir
		if it, ok := m.due[key]; ok {
			if it.State == "waiting" && !it.Due.Equal(due) { // the date moved
				it.Due, it.End, changed = due, due.Add((remindTo-remindFrom)*time.Hour), true
			}
			continue
		}
		m.due[key] = &dueItem{Key: key, Flow: remindFlow, Source: src, Folder: l.Dir, Event: l.Name(), Due: due,
			End: due.Add((remindTo - remindFrom) * time.Hour), State: "waiting", TZ: st.Format("-07:00")}
		changed = true
	}
	for k, it := range m.due {
		if it.State == "waiting" && !now.Before(it.End) {
			it.State, it.At, changed = "missed", it.End, true
			log.Printf("Snap: mail log: a due %s was missed", it.Flow)
		}
		if now.Sub(it.Due) > dueKeep {
			delete(m.due, k)
			changed = true
		}
	}
	if changed {
		writeJSON(s.dir, "dueledger.json", m.due)
	}
	old := 0
	for old < len(m.lines) && now.Sub(m.lines[old].At) > mailKeep {
		old++
	}
	m.lines = m.lines[old:]
	// Which repos to start: quiet for trigGap, and not started for trigGap.
	var start []string
	if os.Getenv("SNAP_DISPATCH") != "off" {
		for _, repo := range s.cfg.Repos {
			f := m.flows[remindFlow+"|"+remindSource(repo)]
			if now.Sub(f.Last) < trigGap || now.Sub(m.trig[repo].At) < trigGap {
				continue
			}
			start = append(start, repo)
		}
	}
	m.mu.Unlock()
	for _, repo := range start {
		code, err := s.dispatch(repo, remindWF)
		ts := trigState{At: now, Code: code}
		if err != nil {
			ts.Err = mailClean(err.Error(), 200)
		}
		if err != nil {
			log.Printf("Snap: could not start the %s job in %s: GitHub answered %d", remindFlow, remindSource(repo), code)
		} else {
			log.Printf("Snap: started the %s job in %s", remindFlow, remindSource(repo))
		}
		m.mu.Lock()
		if m.trig == nil {
			m.trig = map[string]trigState{}
		}
		m.trig[repo] = ts
		writeJSON(s.dir, "triggers.json", m.trig)
		m.mu.Unlock()
	}
}

// dispatch starts a workflow on main with the owner's GitHub key, by sending
// the repository event the workflow listens for (repository_dispatch, type =
// the workflow's file name without .yml). Until 2026-12-21 this was a
// workflow_dispatch, which GitHub refused every hour for two weeks (403):
// starting a workflow that way needs the key's Actions permission, and the
// keys Snort holds have Contents only. A repository event needs Contents. It
// carries no inputs, so the run behaves like a scheduled one.
// s.dispatchFn replaces it in tests.
func (s *Server) dispatch(repo, workflow string) (int, error) {
	if s.dispatchFn != nil {
		return s.dispatchFn(repo, workflow)
	}
	owner, _, _ := strings.Cut(repo, "/")
	tok := sites.TokenFor(owner)
	if tok == "" {
		return 0, fmt.Errorf("no GitHub key for %s", owner)
	}
	body, _ := json.Marshal(map[string]string{"event_type": strings.TrimSuffix(workflow, ".yml")})
	req, _ := http.NewRequest("POST", sites.APIURL+"/repos/"+repo+"/dispatches", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		var e struct{ Message string }
		json.NewDecoder(resp.Body).Decode(&e)
		return resp.StatusCode, fmt.Errorf("GitHub said %d: %s", resp.StatusCode, e.Message)
	}
	return resp.StatusCode, nil
}

// startMailTicks runs mailTick every five minutes, the first a minute after start.
func (s *Server) startMailTicks() {
	go func() {
		if !web.Sleep(time.Minute) {
			return
		}
		for web.JobStart("snap: mail checks") {
			s.mailTick(s.now())
			web.JobDone("snap: mail checks")
			if !web.Sleep(5 * time.Minute) {
				return
			}
		}
	}()
}

// mailEntries: the mail lines and Snap's own sends of the last window, oldest first.
func (s *Server) mailEntries(now time.Time, window time.Duration) []MailEntry {
	m := &s.mail
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []MailEntry
	for _, e := range m.lines {
		if now.Sub(e.At) <= window {
			out = append(out, e)
		}
	}
	for _, e := range s.outboxLines() {
		if now.Sub(e.At) <= window {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// outboxLines: outbox.jsonl as mail lines, parsed again only when the file changed. Caller holds m.mu.
func (s *Server) outboxLines() []MailEntry {
	c := &s.mail.outbox
	fi, err := os.Stat(filepath.Join(s.dir, "outbox.jsonl"))
	if err != nil {
		return nil
	}
	if fi.Size() == c.size && fi.ModTime().Equal(c.mod) {
		return c.lines
	}
	var lines []MailEntry
	readLines(filepath.Join(s.dir, "outbox.jsonl"), func(b []byte) {
		var o struct {
			At       time.Time `json:"at"`
			Path     string    `json:"path"`
			Thread   string    `json:"thread"`
			Decision string    `json:"decision"`
			Rule     string    `json:"rule"`
		}
		if json.Unmarshal(b, &o) != nil {
			return
		}
		e := MailEntry{At: o.At, Flow: o.Path, Source: "snap", Thread: o.Thread, Outcome: "skipped", Reason: o.Rule}
		switch o.Decision {
		case "sent":
			e.Outcome, e.Reason = "sent", ""
		case "held", "refused":
			e.Outcome = "held"
			if o.Rule == "failed" {
				e.Outcome = "failed"
			}
		}
		lines = append(lines, e)
	})
	c.size, c.mod, c.lines = fi.Size(), fi.ModTime(), lines
	return lines
}

// MailAlert is one thing that needs a look.
type MailAlert struct {
	Key   string // for "handled"
	Level string // red, amber
	Text  string
	Link  string
}

// mailAlerts: what needs a look now, the worst first.
func (s *Server) mailAlerts(now time.Time) []MailAlert {
	m := &s.mail
	m.mu.Lock()
	var out []MailAlert
	acked := func(k string) bool { _, ok := m.acks[k]; return ok }
	var items []*dueItem
	for _, it := range m.due {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Due.Before(items[j].Due) })
	for _, it := range items {
		if (it.State != "missed" && it.State != "failed") || acked(it.Key) || now.Sub(it.Due) > 14*24*time.Hour {
			continue
		}
		what := "MISSED"
		if it.State == "failed" {
			what = "FAILED"
		}
		t := fmt.Sprintf("%s · %s · %s · due %s local", what, mailFlowName(it.Flow), it.Event, it.Due.Format("2 Jan 15:04"))
		if it.Note != "" {
			t += " · " + it.Note
		}
		link := it.Run
		if link == "" {
			link = "https://github.com/" + repoFor(s.cfg.Repos, it.Source) + "/actions/workflows/" + remindWF
		}
		out = append(out, MailAlert{Key: it.Key, Level: "red", Text: t, Link: link})
	}
	// One line per reason, naming the repos it hits.
	var reasons []string
	byReason := map[string][]string{}
	for _, repo := range s.cfg.Repos {
		ts, ok := m.trig[repo]
		if ok && ts.Err != "" && now.Sub(ts.At) < 3*time.Hour {
			why := ts.Err
			if ts.Code == 403 {
				why = "GitHub refused (403): the GitHub key needs Actions: Read and write"
			}
			if byReason[why] == nil {
				reasons = append(reasons, why)
			}
			byReason[why] = append(byReason[why], remindSource(repo))
		}
	}
	for _, why := range reasons {
		out = append(out, MailAlert{Key: "trig/" + why + "/" + now.Format("2006010215"), Level: "red",
			Text: fmt.Sprintf("CAN'T START · %s job in %s · %s", mailFlowName(remindFlow), strings.Join(byReason[why], ", "), why)})
	}
	m.mu.Unlock()
	for _, f := range s.flowRows(now) {
		if k := "quiet/" + f.Name + "/" + f.QuietAt.Format("20060102"); f.Silent && !acked(k) {
			out = append(out, MailAlert{Key: k, Level: "red",
				Text: fmt.Sprintf("QUIET · %s · no report from %s", f.Name, f.Quiet)})
		}
	}
	for _, e := range s.mailEntries(now, failedAlert) {
		k := "line/" + e.Flow + "/" + e.At.Format(time.RFC3339Nano)
		if e.Outcome != "failed" || acked(k) {
			continue
		}
		r := s.mailRow(e)
		t := "FAILED · " + r.Flow
		if r.Event != "" {
			t += " · " + r.Event
		}
		if e.Reason != "" {
			t += " · " + e.Reason
		}
		link := r.Link
		if link == "" {
			link = r.Run
		}
		out = append(out, MailAlert{Key: k, Level: "amber", Text: t, Link: link})
	}
	return out
}

func repoFor(repos []string, src string) string {
	for _, r := range repos {
		if remindSource(r) == src {
			return r
		}
	}
	return ""
}

func agoShort(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	if d >= time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

// handleMailAck: POST /admin/mail/ack, key=... hides one alert.
func (s *Server) handleMailAck(w http.ResponseWriter, r *http.Request) {
	k := strings.TrimSpace(r.FormValue("key"))
	if k == "" || len(k) > 200 {
		http.Error(w, "no key", http.StatusBadRequest)
		return
	}
	m := &s.mail
	m.mu.Lock()
	if m.acks == nil {
		m.acks = map[string]time.Time{}
	}
	now := s.now()
	m.acks[k] = now
	for a, t := range m.acks { // forget old ones
		if now.Sub(t) > 60*24*time.Hour {
			delete(m.acks, a)
		}
	}
	writeJSON(s.dir, "mailacks.json", m.acks)
	m.mu.Unlock()
	http.Redirect(w, r, s.cfg.Base+"/admin/mail", http.StatusSeeOther)
}
