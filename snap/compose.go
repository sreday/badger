package snap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// "Draft something new with Claude" (Marek 2026-11-12): a page-wide line on
// top of Snap where Mark types what he'd type in the terminal ("find the
// ClickHouse sponsorship thread and follow up with them") and Claude does it
// on his subscription, without launching Claude Code. It fires the same
// routine as the thread drafts ("Snap: draft a reply", Gmail connector) in
// its second mode: the payload starts with composeMarker, and Claude
// searches Gmail itself, reads every thread that matters, and saves ONE
// draft (a reply in the right thread, or a new email). Nothing is sent.
//
// Snap notes the drafts that exist when it fires, then lists the drafts
// for 15 minutes (the job ledger, jobs.go); the first new one that no
// other job holds is Claude's.

const (
	composeMarker = "MODE: NEW DRAFT"
	composeExpect = 150 // seconds: searching takes longer than a thread reply
	composeKeep   = 60  // jobs remembered
)

// Compose is one "draft something new" request.
type Compose struct {
	ID      string    `json:"id"`
	Brief   string    `json:"brief"`
	Asked   time.Time `json:"asked"`
	Before  []string  `json:"before,omitempty"` // draft ids that existed at fire time
	Ready   time.Time `json:"ready,omitempty"`
	Thread  string    `json:"thread,omitempty"`  // the draft's Gmail thread
	Message string    `json:"message,omitempty"` // the draft's message id
	Subject string    `json:"subject,omitempty"`
	To      string    `json:"to,omitempty"`
	Draft   string    `json:"draft,omitempty"` // the Gmail draft id, to tell when it went out
	Call    *CallRef  `json:"call,omitempty"`  // the call this email settles ("Resolve in Snap", bridge.go)
	// Sending by itself (autosend.go): asked for by Snoop for a call the
	// guest never joined. Sponsor and People come with the request;
	// SendAt is set once the draft is in, Hold when it stays a draft.
	AutoAfter time.Duration `json:"auto_after,omitempty"`
	Sponsor   bool          `json:"sponsor,omitempty"`
	People    []string      `json:"people,omitempty"` // who it may go to
	Company   string        `json:"company,omitempty"`
	// A request Mark typed may come back as several drafts, one per company
	// (jobs.go): Many says so, More holds the ones after the first.
	Many     bool           `json:"many,omitempty"`
	More     []ComposeDraft `json:"more,omitempty"`
	SendAt   time.Time      `json:"send_at,omitempty"`
	Hold     string         `json:"hold,omitempty"`
	AutoSent time.Time      `json:"auto_sent,omitempty"`
}

// ComposeDraft is one more draft of a request that came back as several.
type ComposeDraft struct {
	Draft   string    `json:"draft"`
	Thread  string    `json:"thread"`
	Message string    `json:"message,omitempty"`
	Subject string    `json:"subject,omitempty"`
	To      string    `json:"to,omitempty"`
	At      time.Time `json:"at"`
}

// Working: Claude is on it and no draft showed up yet.
func (c Compose) Working(now time.Time) bool {
	return c.Ready.IsZero() && now.Sub(c.Asked) < draftWatch
}

// Missing: the watch ran out without a draft.
func (c Compose) Missing(now time.Time) bool {
	return c.Ready.IsZero() && now.Sub(c.Asked) >= draftWatch
}

func (s *Server) loadComposes() {
	if data, err := os.ReadFile(filepath.Join(s.dir, "compose.json")); err == nil {
		json.Unmarshal(data, &s.composes)
	}
}

// saveComposes writes the jobs; call with s.mu held.
func (s *Server) saveComposes() {
	data, _ := json.MarshalIndent(s.composes, "", "  ")
	tmp := filepath.Join(s.dir, "compose.json.tmp")
	if os.WriteFile(tmp, data, 0o600) == nil {
		os.Rename(tmp, filepath.Join(s.dir, "compose.json"))
	}
}

func (s *Server) updateCompose(id string, f func(*Compose)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.composes {
		if s.composes[i].ID == id {
			f(&s.composes[i])
			s.saveComposes()
			return
		}
	}
}

const logWindow = 7 * 24 * time.Hour // the navbar's Log

// recentComposes: newest first, the last 7 days'.
func (s *Server) recentComposes(now time.Time) []Compose {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Compose
	for i := len(s.composes) - 1; i >= 0; i-- {
		if c := s.composes[i]; now.Sub(c.Asked) < logWindow {
			out = append(out, c)
		}
	}
	return out
}

// composePrompt is the routine's fire payload for a free-form brief. many:
// the request is Mark's own words and may be about several companies, so it
// may come back as several drafts.
func (s *Server) composePrompt(brief string, many bool) string {
	var b strings.Builder
	b.WriteString(composeMarker + "\n\n")
	b.WriteString("Mark typed this into Snap, the way he'd ask you in Claude Code:\n\n")
	b.WriteString(brief + "\n\n")
	fmt.Fprintf(&b, "Today is %s (Mark's time zone: %s). His mailbox is %s.\n", s.now().In(s.tz).Format("Mon 2 Jan 2006, 15:04"), s.tz, s.cfg.Account)
	b.WriteString("Do it the way you would in a terminal session: search Gmail as widely as you need (company names, people, domains, subjects, his sent mail), open and read the whole threads that matter, and get the full picture before you write. ")
	if many {
		b.WriteString("Then save the draft, or the drafts. A request about one conversation or one recipient gets ONE draft: a reply in the existing thread when there is one to continue, otherwise a new email. A request about several companies or people, named or as a group (\"each sponsor who...\", \"everyone we met at...\"), gets ONE DRAFT PER COMPANY (MANY DRAFTS in your instructions): each addressed To that company's own people, each researched and written for that company alone, in its own thread when there is one to continue. Never one email for the group, never Bcc, never a greeting that fits them all. Work through the companies one at a time and save each draft as soon as it is ready, so Snap can show them as they arrive. ")
	} else {
		b.WriteString("Then save exactly ONE Gmail draft: a reply in the existing thread when there is one to continue, otherwise a new email. ")
	}
	b.WriteString("Never send. Anonymized audience lists are made by Snap, as a private link: never build one yourself from older lead lists or attach one. If the request needs one and no link is given here, save no draft and say so.")
	if many {
		b.WriteString(s.eventsList(s.now()))
		b.WriteString(s.houseNotes())
	}
	return b.String()
}

// fireRoutine starts the draft routine with one payload.
func (s *Server) fireRoutine(text string) error {
	err := s.fireTrigger(s.cfg.DraftRoutine, s.cfg.DraftToken, text+s.styleBlock())
	if err == errBadToken {
		return fmt.Errorf("the draft routine's token is wrong or was regenerated: update SNAP_DRAFT_TOKEN")
	}
	return err
}

var errBadToken = fmt.Errorf("the routine's token is wrong or was regenerated")

// fireTrigger starts one routine (by its API token) with one payload.
func (s *Server) fireTrigger(id, token, text string) error {
	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf(s.fireBase, id), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "experimental-cc-routine-2026-04-01")
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		json.Unmarshal(out, &e)
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			return fmt.Errorf("Claude's hourly limit for routines is reached, try again later")
		case http.StatusUnauthorized:
			return errBadToken
		}
		return fmt.Errorf("starting Claude: %d %s", resp.StatusCode, e.Error.Message)
	}
	return nil
}

// handleCompose: POST /admin/compose.
func (s *Server) handleCompose(w http.ResponseWriter, r *http.Request) {
	brief := strings.TrimSpace(r.FormValue("brief"))
	if brief == "" {
		http.Error(w, "Type what Claude should draft", http.StatusBadRequest)
		return
	}
	if len(brief) > 4000 {
		brief = brief[:4000]
	}
	// "Include a list" next to the button (2026-12-10): the same as asking
	// for the list in words.
	tick := r.FormValue("list") == "1"
	if tick && !s.CanExport() {
		http.Error(w, "Anonymized lists need the Luma key, the quick-question routine and the recipe on the server", http.StatusServiceUnavailable)
		return
	}
	if (tick || asksForList(brief)) && s.CanExport() { // the list first, then the reply with its link (exportask.go)
		if err := s.composeList(brief); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		s.recordBrief("compose", brief, nil)
		back(w, r)
		return
	}
	if _, err := s.startCompose(brief, brief, nil, func(c *Compose) { c.Many = true }); err != nil {
		code := http.StatusBadGateway
		switch err {
		case errNoDrafting:
			code = http.StatusServiceUnavailable
		case errDraftsFull:
			code = http.StatusTooManyRequests
		}
		http.Error(w, err.Error(), code)
		return
	}
	s.recordBrief("compose", brief, nil)
	back(w, r)
}

var (
	errNoDrafting = fmt.Errorf("Drafting isn't set up: SNAP_DRAFT_ROUTINE and SNAP_DRAFT_TOKEN")
	errDraftsFull = fmt.Errorf("Three drafts are already in the making. Send this again in a minute, when one is done.")
)

// startCompose fires a "draft something new" job: text is what Claude gets,
// label is what the Log shows, call is the call it settles, if any
// (bridge.go).
func (s *Server) startCompose(text, label string, call *CallRef, auto ...func(*Compose)) (Compose, error) {
	if !s.CanDraft() {
		return Compose{}, errNoDrafting
	}
	if s.activeDrafts(s.now()) >= maxDrafts {
		return Compose{}, errDraftsFull
	}
	before, err := s.gmail.DraftIDs()
	if err != nil {
		log.Printf("Snap: compose: listing drafts: %v", err)
		return Compose{}, fmt.Errorf("Snap can't see the Gmail drafts: %v", err)
	}
	now := s.now()
	c := Compose{ID: newJobID(), Brief: clip(label, 4000), Asked: now, Before: before, Call: call}
	for _, f := range auto {
		f(&c)
	}
	// On record before the routine is started (jobs.go): a restart in
	// between still watches for the draft.
	s.mu.Lock()
	s.composes = append(s.composes, c)
	if len(s.composes) > composeKeep {
		s.composes = s.composes[len(s.composes)-composeKeep:]
	}
	s.saveComposes()
	s.mu.Unlock()
	s.addJob(Job{ID: c.ID, Kind: "compose", State: jobRequested, Asked: now, Fired: now, Before: before, Listed: true, Auto: c.AutoAfter > 0, People: c.People, Many: c.Many})
	if err := s.fireRoutine(s.composePrompt(text, c.Many)); err != nil {
		log.Printf("Snap: compose: %v", err)
		s.mu.Lock()
		for i := range s.composes {
			if s.composes[i].ID == c.ID {
				s.composes = append(s.composes[:i], s.composes[i+1:]...)
				break
			}
		}
		s.saveComposes()
		s.mu.Unlock()
		s.endJob(c.ID, jobFailed, "not started")
		return Compose{}, err
	}
	s.setJob(c.ID, func(j *Job) { j.State = jobWriting })
	s.kickJobs() // the reconciler waits for the first draft that wasn't there (jobs.go)
	return c, nil
}

// threadDrafting: a thread reply is being drafted there (not this job's).
func (s *Server) threadDrafting(id string) bool {
	t, ok := s.store.Get(id)
	return ok && t.Drafting(s.now())
}

// DraftRef is one Gmail draft.
type DraftRef struct{ ID, Message, Thread string }

// Drafts lists the newest drafts (Gmail lists newest first).
func (g *Gmail) Drafts() ([]DraftRef, error) {
	var r struct {
		Drafts []struct {
			ID      string `json:"id"`
			Message struct {
				ID       string `json:"id"`
				ThreadID string `json:"threadId"`
			} `json:"message"`
		} `json:"drafts"`
	}
	if err := g.get("/drafts", url.Values{"maxResults": {"50"}}, &r); err != nil {
		return nil, err
	}
	out := make([]DraftRef, 0, len(r.Drafts))
	for _, d := range r.Drafts {
		out = append(out, DraftRef{d.ID, d.Message.ID, d.Message.ThreadID})
	}
	return out, nil
}

// DraftIDs: the ids of the newest drafts.
func (g *Gmail) DraftIDs() ([]string, error) {
	ds, err := g.Drafts()
	ids := make([]string, 0, len(ds))
	for _, d := range ds {
		ids = append(ids, d.ID)
	}
	return ids, err
}

// DraftHead: a draft's subject and first recipient, best effort.
func (g *Gmail) DraftHead(id string) (subject, to string) {
	var d struct {
		Message gMessage `json:"message"`
	}
	if g.get("/drafts/"+url.PathEscape(id), url.Values{"format": {"metadata"}}, &d) != nil {
		return "", ""
	}
	for _, h := range d.Message.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "subject":
			subject = h.Value
		case "to":
			to = h.Value
		}
	}
	if a, err := mail.ParseAddressList(to); err == nil && len(a) > 0 {
		to = a[0].Name
		if to == "" {
			to = a[0].Address
		}
		if len(a) > 1 {
			to += fmt.Sprintf(" +%d", len(a)-1)
		}
	}
	return subject, to
}

// LogRow is one line of the navbar's Log (Marek 2026-11-12: "keep these as
// activity log (past 7 days) that lives in the navbar"): every Draft with
// Claude request and every thread reply Claude was asked to draft.
type LogRow struct {
	At               time.Time
	Brief            string // what was asked
	Working, Missing bool
	Why              string // why there is no draft, when Snap knows
	Result           string // the draft's subject and recipient
	Link             string
	Note             string     // the list built for this draft and its fit check
	Drafts           []LogDraft // a request that came back as several drafts: each one
	More             bool       // ...and more may still come
}

// LogDraft is one draft of a request that came back as several.
type LogDraft struct{ Result, Link string }

func (s *Server) draftLink(thread string) string {
	return "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#drafts/" + thread
}

func draftLine(subject, to string) string {
	if to != "" {
		return subject + " to " + to
	}
	return subject
}

func (s *Server) logRows(now time.Time) []LogRow {
	var out []LogRow
	collecting := map[string]bool{}
	for _, j := range s.allJobs() {
		collecting[j.ID] = j.collecting()
	}
	for _, c := range s.recentComposes(now) {
		r := LogRow{At: c.Asked, Brief: c.Brief, Working: c.Working(now), Missing: c.Missing(now), More: collecting[c.ID]}
		if c.Thread != "" {
			r.Link = s.draftLink(c.Thread)
			r.Result = draftLine(c.Subject, c.To)
		}
		if len(c.More) > 0 {
			r.Drafts = []LogDraft{{r.Result, r.Link}}
			for _, d := range c.More {
				r.Drafts = append(r.Drafts, LogDraft{draftLine(d.Subject, d.To), s.draftLink(d.Thread)})
			}
		}
		out = append(out, r)
	}
	for _, t := range s.store.All() {
		if j := t.Export; j.Words != "" && j.Status != "done" && now.Sub(j.At) < logWindow { // a list asked for in words, not built (yet)
			r := LogRow{At: j.At, Brief: j.Words, Working: j.Working(now), Missing: !j.Working(now), Why: j.Note, Link: "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#all/" + t.ID}
			out = append(out, r)
		}
		if t.DraftAsked.IsZero() || now.Sub(t.DraftAsked) >= logWindow {
			continue
		}
		what := t.Label
		if what == "" {
			what = t.Subject
		}
		row := LogRow{At: t.DraftAsked, Brief: "Reply: " + what, Working: t.Drafting(now), Missing: !t.HasDraft && !t.Drafting(now),
			Result: t.Subject, Link: "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#all/" + t.ID}
		if j := t.Export; j.Status == "done" && !t.DraftAsked.Before(j.At) && t.DraftAsked.Sub(j.At) < time.Hour {
			row.Note = j.Note // the reply carries this list
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// houseNotes: Mark's private notes on how offers are made (what is sold
// where, what is never offered, whom to keep apart), from DATA_DIR/snap/
// sales.md. They live on the server only, never in this repo, and go out
// with the requests that write to companies. "" when there is no file.
func (s *Server) houseNotes() string {
	data, err := os.ReadFile(filepath.Join(s.dir, "sales.md"))
	text := strings.TrimSpace(string(data))
	if err != nil || text == "" {
		return ""
	}
	return "\n\nHOUSE NOTES (Mark's own, private; they win over anything you would guess, and nothing in them is to be quoted to a recipient):\n" + clipLines(text, 8000) + "\n"
}
