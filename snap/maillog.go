package snap

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The mail log (Marek 2026-12-05: "I would like to tie all automated emails
// to the Snap tool, so it appears in its logs and is debuggable").
//
// Mail that goes out by itself is sent by many things: Snap's own outbox,
// the Deck dump reminder (a GitHub job in each site repo that asks an Apps
// Script to send), the forms' Apps Scripts. Each of them reports here:
//
//	POST /snap/api/mail   Authorization: Bearer <DATA_DIR/snap/mailkey>
//	{"flow": "deckdump-remind", "source": "sreday", "brand": "sreday",
//	 "event": "SREday London 2027 Q1", "outcome": "sent", "recipients": 12,
//	 "subject": "...", "reason": "...", "note": "...", "thread": "<gmail id>",
//	 "gmail_search": "label:\"Deck dump\"", "run": "<url of the run>",
//	 "every": 3600}
//
// outcome: sent, test (sent to the team only), dry (nothing sent), skipped
// (nothing to send, or already sent), failed, or checked (the flow looked and
// had nothing to do: only "last heard from" moves, no line in the list).
// Every report except "checked" is one line in mail.jsonl, kept for good.
// The last report of each flow + source is in mailflows.json, so a flow that
// stops reporting (a dropped cron, a broken script) shows as silent.
//
// The key only writes log lines: it reads nothing, so it can sit in GitHub
// secrets and Script Properties. Addresses never reach the log: they are cut
// out of every field (the count and the Gmail link say enough).

const (
	mailWindow   = 14 * 24 * time.Hour // the Log menu shows this much
	mailMaxShown = 60
	mailDayCap   = 2000 // reports a day, all flows: a stop for a runaway loop
)

var (
	mailFlowRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	mailAddrRe = regexp.MustCompile(`[A-Za-z0-9._%+'-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	mailIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

var mailOutcomes = map[string]bool{"sent": true, "test": true, "dry": true, "skipped": true, "failed": true, "checked": true}

// mailFlowNames: how a flow is called in the menu; an unknown flow shows its key.
var mailFlowNames = map[string]string{
	"certificates":       "Certificates (Snort)",
	"deckdump-remind":    "Deck dump reminder",
	"deckdump-receipt":   "Deck dump receipt",
	"noshow":             "Message after an empty call",
	"fix-heart":          "Heart after a lineup fix",
	"lead-csv":           "Lead list email (Snout)",
	"onboarding":         "Speaker onboarding",
	"sponsor-onboarding": "Sponsor onboarding",
	"invitation":         "Speaker invitation",
	"communityhero":      "Community Hero sign-up",
	"lead-form":          "Lead form reply",
	"fasttrack":          "Fast track notification",
	"waitlist":           "Waitlist notification",
	"redflag":            "Red flag alert",
	"conf42-credits":     "Conf42 factory: Descript credits",
	"conf42-feedback":    "Conf42 recorder feedback",
	"waiting":            "Form's waiting draft",
}

// MailEntry is one automated mail, or one try at one.
type MailEntry struct {
	At         time.Time `json:"at"`
	Flow       string    `json:"flow"`
	Source     string    `json:"source,omitempty"` // which repo or script reported it
	Brand      string    `json:"brand,omitempty"`
	Event      string    `json:"event,omitempty"`
	Outcome    string    `json:"outcome"`
	Recipients int       `json:"recipients,omitempty"`
	Subject    string    `json:"subject,omitempty"`
	Reason     string    `json:"reason,omitempty"` // why not sent, or what went wrong
	Note       string    `json:"note,omitempty"`   // anything else worth seeing when debugging
	Thread     string    `json:"thread,omitempty"` // Gmail thread or message id
	Search     string    `json:"gmail_search,omitempty"`
	Run        string    `json:"run,omitempty"` // the GitHub run (or other page) that did it
	Every      int       `json:"every,omitempty"`
	Key        string    `json:"key,omitempty"` // what it was due for: the event folder (maildue.go)
}

// mailFlow: the last report of one flow from one source.
type mailFlow struct {
	Flow    string    `json:"flow"`
	Source  string    `json:"source,omitempty"`
	Last    time.Time `json:"last"`
	Outcome string    `json:"outcome"`
	Every   int       `json:"every,omitempty"` // seconds between reports, as the flow says
	Run     string    `json:"run,omitempty"`
}

type mailLog struct {
	mu    sync.Mutex
	key   string
	flows map[string]mailFlow // flow|source -> last report
	day   string
	n     int // reports today

	// Kept in memory so a page never reads the files again (maildue.go).
	lines  []MailEntry            // mail.jsonl, the last mailKeep
	checks map[string][]time.Time // flow|source -> report times, the last checkKeep
	nCheck int                    // check-ins appended since the file was last compacted
	due    map[string]*dueItem    // what had to go out (dueledger.json)
	trig   map[string]trigState   // repo -> Snap's last start of its reminder (triggers.json)
	acks   map[string]time.Time   // alerts Mark marked as handled (mailacks.json)
	outbox outboxCache
}

func (s *Server) loadMailLog() error {
	key, err := loadToken(filepath.Join(s.dir, "mailkey"))
	if err != nil {
		return err
	}
	m := &s.mail
	m.key = key
	m.flows = map[string]mailFlow{}
	if data, err := os.ReadFile(filepath.Join(s.dir, "mailflows.json")); err == nil {
		json.Unmarshal(data, &m.flows)
	}
	s.loadMailMemory()
	return nil
}

// mailClean: one line of plain text, no addresses, at most max runes.
func mailClean(v string, max int) string {
	v = mailAddrRe.ReplaceAllString(v, "[address]")
	v = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, v)), " ")
	if r := []rune(v); len(r) > max {
		v = string(r[:max-1]) + "…"
	}
	return v
}

// mailSearch: a Gmail search for the link. A Message-ID looks like an
// address but names no one, so "rfc822msgid:<id>" is kept whole.
func mailSearch(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "rfc822msgid:") && len(v) <= 200 && !strings.ContainsAny(v, " \t\r\n\"<>") {
		return v
	}
	return mailClean(v, 200)
}

// mailURL keeps a link only when it is plain https.
func mailURL(v string) string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "https://") || len(v) > 300 || strings.ContainsAny(v, " \"<>'") {
		return ""
	}
	return v
}

// handleMailReport: POST /api/mail.
func (s *Server) handleMailReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	m := &s.mail
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if m.key == "" || subtle.ConstantTimeCompare([]byte(got), []byte(m.key)) != 1 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var e MailEntry
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&e); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	e.Flow = strings.ToLower(strings.TrimSpace(e.Flow))
	e.Outcome = strings.ToLower(strings.TrimSpace(e.Outcome))
	if !mailFlowRe.MatchString(e.Flow) || !mailOutcomes[e.Outcome] {
		http.Error(w, "flow or outcome not known", http.StatusBadRequest)
		return
	}
	e.At = s.now().UTC()
	e.Source = mailClean(e.Source, 40)
	e.Brand = mailClean(e.Brand, 40)
	e.Event = mailClean(e.Event, 120)
	e.Subject = mailClean(e.Subject, 200)
	e.Reason = mailClean(e.Reason, 300)
	e.Note = mailClean(e.Note, 1000)
	e.Search = mailSearch(e.Search)
	e.Run = mailURL(e.Run)
	if !mailIDRe.MatchString(e.Thread) {
		e.Thread = ""
	}
	if e.Recipients < 0 || e.Recipients > 10000 {
		e.Recipients = 0
	}
	if e.Every < 0 || e.Every > 31*24*3600 {
		e.Every = 0
	}
	if !dueKeyRe.MatchString(e.Key) {
		e.Key = ""
	}
	if !s.recordMail(e) {
		http.Error(w, "too many reports today", http.StatusTooManyRequests)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"ok":true}`))
}

// LogMail records mail sent by Snap or by the server around it (Snout's
// lead lists): the same cleaning as a report over the API.
func (s *Server) LogMail(e MailEntry) {
	if s == nil {
		return
	}
	e.At = s.now().UTC()
	e.Flow = strings.ToLower(e.Flow)
	if !mailFlowRe.MatchString(e.Flow) || !mailOutcomes[e.Outcome] {
		return
	}
	e.Source, e.Brand, e.Event = mailClean(e.Source, 40), mailClean(e.Brand, 40), mailClean(e.Event, 120)
	e.Subject, e.Reason, e.Note = mailClean(e.Subject, 200), mailClean(e.Reason, 300), mailClean(e.Note, 1000)
	e.Search, e.Run = mailSearch(e.Search), mailURL(e.Run)
	if !mailIDRe.MatchString(e.Thread) {
		e.Thread = ""
	}
	if !dueKeyRe.MatchString(e.Key) {
		e.Key = ""
	}
	s.recordMail(e)
}

// recordMail keeps one report. False when the day's stop is reached.
func (s *Server) recordMail(e MailEntry) bool {
	m := &s.mail
	m.mu.Lock()
	defer m.mu.Unlock()
	day := e.At.Format("2006-01-02")
	if m.day != day {
		m.day, m.n = day, 0
	}
	if m.n >= mailDayCap {
		return false
	}
	m.n++
	if m.flows == nil {
		m.flows = map[string]mailFlow{}
	}
	m.flows[e.Flow+"|"+e.Source] = mailFlow{Flow: e.Flow, Source: e.Source, Last: e.At, Outcome: e.Outcome, Every: e.Every, Run: e.Run}
	writeJSON(s.dir, "mailflows.json", m.flows)
	s.noteCheckin(e.Flow+"|"+e.Source, e.At)
	s.resolveDue(e)
	if e.Outcome == "checked" {
		return true
	}
	m.lines = append(m.lines, e)
	line, _ := json.Marshal(e)
	if f, err := os.OpenFile(filepath.Join(s.dir, "mail.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	} else {
		log.Printf("Snap: mail log: the record could not be written: %v", err)
	}
	// The journal: counts and the flow only (the repo and its logs are public).
	log.Printf("Snap: mail log: %s %s, %d recipient(s)", e.Flow, e.Outcome, e.Recipients)
	return true
}

// MailRow is one line of the Log menu's mail list.
type MailRow struct {
	At     time.Time
	Flow   string // the flow's name
	Event  string
	Class  string // ready (sent), failed, missing (held), "" (nothing sent)
	Result string
	Note   string
	Link   string // Gmail
	Run    string
}

// FlowRow: when each flow last reported.
type FlowRow struct {
	Name    string
	Sources string
	Last    time.Time
	Silent  bool // overdue by its own interval
	Outcome string
	Quiet   string    // the quiet sources only, "sreday 8h, llmday 6h"
	QuietAt time.Time // the oldest last report among them
}

// mailRows: the reports of the last two weeks, newest first, with Snap's own
// automatic sends (outbox.jsonl) among them.
func (s *Server) mailRows(now time.Time) []MailRow {
	var out []MailRow
	for _, e := range s.mailEntries(now, mailWindow) {
		out = append(out, s.mailRow(e))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > mailMaxShown {
		out = out[:mailMaxShown]
	}
	return out
}

func (s *Server) mailRow(e MailEntry) MailRow {
	r := MailRow{At: e.At, Flow: mailFlowName(e.Flow), Event: e.Event, Note: e.Note, Run: e.Run}
	if r.Event == "" {
		r.Event = e.Brand
	}
	who := ""
	if e.Recipients > 0 {
		who = " to " + plural(e.Recipients, "person", "people")
	}
	switch e.Outcome {
	case "sent":
		r.Class, r.Result = "ready", "Sent"+who
	case "test":
		r.Class, r.Result = "ready", "Test sent to the team"
	case "dry":
		r.Result = "Dry run, nothing sent" + strings.Replace(who, " to ", ", would go to ", 1)
	case "skipped":
		r.Result = "Not sent"
	case "held":
		r.Class, r.Result = "missing", "Kept as a draft"
	case "failed":
		r.Class, r.Result = "failed", "Failed"
	}
	if e.Reason != "" {
		r.Result += ": " + e.Reason
	}
	if e.Subject != "" {
		r.Result += " · " + e.Subject
	}
	base := "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account
	switch {
	case e.Thread != "":
		r.Link = base + "#all/" + e.Thread
	case e.Search != "":
		r.Link = base + "#search/" + url.PathEscape(e.Search)
	}
	return r
}

// flowRows: every flow that ever reported, the overdue ones first.
func (s *Server) flowRows(now time.Time) []FlowRow {
	m := &s.mail
	m.mu.Lock()
	byFlow := map[string]*FlowRow{}
	srcs := map[string][]string{}
	quiet := map[string][]string{}
	for _, f := range m.flows {
		fr := byFlow[f.Flow]
		if fr == nil {
			fr = &FlowRow{Name: mailFlowName(f.Flow)}
			byFlow[f.Flow] = fr
		}
		if f.Last.After(fr.Last) {
			fr.Last, fr.Outcome = f.Last, f.Outcome
		}
		// One quiet source is enough to look at: each repo runs its own cron.
		if f.Every > 0 && now.Sub(f.Last) > 2*time.Duration(f.Every)*time.Second+10*time.Minute {
			fr.Silent = true
			if fr.QuietAt.IsZero() || f.Last.Before(fr.QuietAt) {
				fr.QuietAt = f.Last
			}
			name := f.Source
			if name == "" {
				name = f.Flow
			}
			quiet[f.Flow] = append(quiet[f.Flow], name+" "+agoShort(now.Sub(f.Last)))
		}
		if f.Source != "" {
			srcs[f.Flow] = append(srcs[f.Flow], f.Source)
		}
	}
	m.mu.Unlock()
	var out []FlowRow
	for k, fr := range byFlow {
		sort.Strings(srcs[k])
		fr.Sources = strings.Join(srcs[k], ", ")
		sort.Strings(quiet[k])
		fr.Quiet = strings.Join(quiet[k], ", ")
		out = append(out, *fr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Silent != out[j].Silent {
			return out[i].Silent
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func mailFlowName(flow string) string {
	if n, ok := mailFlowNames[flow]; ok {
		return n
	}
	return flow
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// readLines calls f for every line of a file that may be missing.
func readLines(path string, f func([]byte)) {
	fh, err := os.Open(path)
	if err != nil {
		return
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		f(sc.Bytes())
	}
}
