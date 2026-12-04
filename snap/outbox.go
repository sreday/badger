package snap

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/sites"
)

// The outbox: the one gate for mail Snap sends by itself (2026-12-04).
// Every automatic send goes through outboxSend, which asks, in this order:
//
//  1. the switch: off means nothing goes out by itself (the Log menu);
//  2. the day's cap: so many automatic sends per UTC day, kept on disk;
//  3. the claim: a Gmail draft belongs to one job only. The first job to
//     hold a draft id owns it; any other job with that id is refused
//     (2026-11-30: two requests were handed the same draft);
//  4. the sponsor list: if it could not be loaded, or came back empty when
//     it was not before, nothing is sent (it used to count as "no sponsors");
//  5. the path's own checks (autosend.go: hold window, edited draft,
//     recipients, sponsor, newer mail, a call booked meanwhile);
//
// and only then sends. Every send, hold and refusal is one line in
// outbox.jsonl, kept for good: the time, opaque ids and the rule that
// decided. No names, addresses, subjects or text.

const (
	pathNoShow  = "noshow"  // the message left to an empty call (autosend.go)
	pathWaiting = "waiting" // a draft a form left waiting (speakers.go)

	claimKeep = 120 * 24 * time.Hour // a claim on a draft is forgotten after this
)

// outboxCaps: automatic sends per UTC day. Mail Claude wrote: three. A
// form's own waiting draft is fixed text a person queued; its number is
// only a stop for a runaway.
var outboxCaps = map[string]int{pathNoShow: 3, pathWaiting: 30}

// Claim says which job a Gmail draft belongs to.
type Claim struct {
	Job string    `json:"job"`
	At  time.Time `json:"at"`
}

type outboxState struct {
	Off     bool                      `json:"off,omitempty"`
	Changed time.Time                 `json:"changed,omitempty"`
	Days    map[string]map[string]int `json:"days,omitempty"`   // UTC day -> path -> sends
	Claims  map[string]Claim          `json:"claims,omitempty"` // Gmail draft id -> its job
}

type outbox struct {
	sendMu sync.Mutex // one automatic send at a time
	mu     sync.Mutex
	st     outboxState
	said   map[string]string // job|rule -> the day it was last logged

	spBad  string    // why the sponsor list is not to be trusted right now
	spGood time.Time // the last good load
}

// outJob is one automatic send asking to go out.
type outJob struct {
	Path     string
	Job      string // the job's own id
	Draft    string // the Gmail draft id
	Thread   string
	Sponsors bool          // the sponsor list must be loaded
	Check    func() string // the path's own checks: "" = may go
	Send     func() error
}

func (s *Server) loadOutbox() {
	o := &s.outbox
	if data, err := os.ReadFile(filepath.Join(s.dir, "outbox.json")); err == nil {
		json.Unmarshal(data, &o.st)
	}
	o.said = map[string]string{}
	var sp struct {
		Domains []string  `json:"domains"`
		At      time.Time `json:"at"`
	}
	if data, err := os.ReadFile(filepath.Join(s.dir, "sponsors.json")); err == nil && json.Unmarshal(data, &sp) == nil && len(sp.Domains) > 0 {
		s.spDoms = map[string]bool{}
		for _, d := range sp.Domains {
			s.spDoms[d] = true
		}
		o.spGood = sp.At // spDomsAt stays zero: the first use reads the list afresh
	}
	// Drafts handed out before claims existed: the first job to hold one keeps it.
	for _, c := range s.composes {
		if c.Draft != "" {
			s.claimDraft(c.Draft, c.ID)
		}
	}
}

// saveLocked writes the outbox; call with o.mu held.
func (s *Server) saveOutboxLocked() {
	o := &s.outbox
	now := s.now()
	for d, c := range o.st.Claims {
		if now.Sub(c.At) > claimKeep {
			delete(o.st.Claims, d)
		}
	}
	keep := now.UTC().AddDate(0, 0, -40).Format("2006-01-02")
	for day := range o.st.Days {
		if day < keep {
			delete(o.st.Days, day)
		}
	}
	writeJSON(s.dir, "outbox.json", o.st)
}

// OutboxOn: Snap may send by itself.
func (s *Server) OutboxOn() bool {
	s.outbox.mu.Lock()
	defer s.outbox.mu.Unlock()
	return !s.outbox.st.Off
}

// handleOutboxToggle: POST /admin/outbox (on=1 or on=).
func (s *Server) handleOutboxToggle(w http.ResponseWriter, r *http.Request) {
	o := &s.outbox
	o.mu.Lock()
	o.st.Off, o.st.Changed = r.FormValue("on") != "1", s.now()
	off := o.st.Off
	s.saveOutboxLocked()
	o.mu.Unlock()
	log.Printf("Snap: outbox: sending by itself switched %s", map[bool]string{true: "off", false: "on"}[off])
	back(w, r)
}

// claimDraft: job takes the Gmail draft, or already has it. False when
// another job holds it.
func (s *Server) claimDraft(draft, job string) bool {
	if draft == "" || job == "" {
		return false
	}
	o := &s.outbox
	o.mu.Lock()
	defer o.mu.Unlock()
	if c, ok := o.st.Claims[draft]; ok {
		return c.Job == job
	}
	if o.st.Claims == nil {
		o.st.Claims = map[string]Claim{}
	}
	o.st.Claims[draft] = Claim{Job: job, At: s.now()}
	s.saveOutboxLocked()
	return true
}

// draftOwner: the job a Gmail draft belongs to ("" = nobody's yet).
func (s *Server) draftOwner(draft string) string {
	s.outbox.mu.Lock()
	defer s.outbox.mu.Unlock()
	return s.outbox.st.Claims[draft].Job
}

// outboxNote appends one line to the permanent record and the journal. A
// job stopped by the same rule again the same day is not written twice.
func (s *Server) outboxNote(j outJob, decision, rule string) {
	now := s.now().UTC()
	o := &s.outbox
	o.mu.Lock()
	key, day := j.Job+"|"+rule, now.Format("2006-01-02")
	again := decision != "sent" && o.said[key] == day
	o.said[key] = day
	o.mu.Unlock()
	if again {
		return
	}
	line, _ := json.Marshal(map[string]string{"at": now.Format(time.RFC3339), "path": j.Path, "job": j.Job, "thread": j.Thread, "draft": j.Draft,
		"decision": decision, "rule": rule})
	if f, err := os.OpenFile(filepath.Join(s.dir, "outbox.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	} else {
		log.Printf("Snap: outbox: the record could not be written: %v", err)
	}
	log.Printf("Snap: outbox: %s 1 (%s): %s", decision, j.Path, rule)
}

// outboxSend is the gate. It returns "" when the mail went out, else the
// rule that kept it a draft.
func (s *Server) outboxSend(j outJob) string {
	o := &s.outbox
	o.sendMu.Lock()
	defer o.sendMu.Unlock()
	now := s.now()
	day := now.UTC().Format("2006-01-02")

	o.mu.Lock()
	rule := ""
	switch {
	case o.st.Off:
		rule = "switched off"
	case o.st.Days[day][j.Path] >= outboxCaps[j.Path]:
		rule = "daily cap"
	}
	o.mu.Unlock()
	if rule != "" {
		s.outboxNote(j, "held", rule)
		return rule
	}
	if !s.claimDraft(j.Draft, j.Job) {
		rule = "draft held by another job"
		s.outboxNote(j, "refused", rule)
		return rule
	}
	if j.Sponsors {
		rule = s.sponsorListHold(now)
	}
	if rule == "" && j.Check != nil {
		rule = j.Check()
	}
	if rule != "" {
		s.outboxNote(j, "held", rule)
		return rule
	}
	// Counted before the send: a crash in between can only make the day stricter.
	o.mu.Lock()
	if o.st.Days == nil {
		o.st.Days = map[string]map[string]int{}
	}
	if o.st.Days[day] == nil {
		o.st.Days[day] = map[string]int{}
	}
	o.st.Days[day][j.Path]++
	s.saveOutboxLocked()
	o.mu.Unlock()
	if err := j.Send(); err != nil {
		log.Printf("Snap: outbox: sending (%s): %v", j.Path, err)
		o.mu.Lock()
		o.st.Days[day][j.Path]--
		s.saveOutboxLocked()
		o.mu.Unlock()
		s.outboxNote(j, "held", "failed")
		return "failed"
	}
	s.outboxNote(j, "sent", "all checks passed")
	return ""
}

// --- the sponsor list ---------------------------------------------------------

// loadSponsors reads the sponsors' web domains from the event pages. A read
// that fails, or comes back empty when there was a list before, never
// replaces the list: the last good one stays (also on disk), the outbox
// stops sending until a read works again, and the next try is in 5 minutes.
func (s *Server) loadSponsors(now time.Time) map[string]bool {
	list := s.listSponsors
	if list == nil {
		list = sites.ListSponsors
	}
	all, err := list(s.cfg.Repos)
	doms := map[string]bool{}
	for _, l := range all {
		for _, sp := range l {
			d := strings.ToLower(sp.URL)
			d = strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://")
			d = strings.TrimPrefix(d, "www.")
			if i := strings.IndexAny(d, "/?#"); i >= 0 {
				d = d[:i]
			}
			if d != "" {
				doms[d] = true
			}
		}
	}
	s.mu.Lock()
	prev := s.spDoms
	s.mu.Unlock()
	bad := ""
	switch {
	case err != nil:
		bad = "the read failed"
	case len(doms) == 0 && len(prev) > 0:
		bad = "the read came back empty"
	}
	o := &s.outbox
	if bad != "" {
		for d := range prev {
			doms[d] = true // what the failed read did bring is added, nothing is dropped
		}
		s.mu.Lock()
		s.spDoms, s.spDomsAt = doms, now.Add(5*time.Minute-time.Hour)
		s.mu.Unlock()
		o.mu.Lock()
		first := o.spBad == ""
		o.spBad = bad
		o.mu.Unlock()
		if first {
			log.Printf("Snap: sponsor list: %s; keeping the last good list (%d domains), nothing is sent by itself until it loads", bad, len(prev))
		}
		return doms
	}
	s.mu.Lock()
	s.spDoms, s.spDomsAt = doms, now
	s.mu.Unlock()
	o.mu.Lock()
	o.spBad, o.spGood = "", now
	o.mu.Unlock()
	list2 := make([]string, 0, len(doms))
	for d := range doms {
		list2 = append(list2, d)
	}
	sort.Strings(list2)
	writeJSON(s.dir, "sponsors.json", map[string]any{"domains": list2, "at": now})
	return doms
}

// sponsorListHold: "" when the sponsor list is loaded and current.
func (s *Server) sponsorListHold(now time.Time) string {
	s.sponsorDomains(now) // reads it again when it is over an hour old, or failed
	o := &s.outbox
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spBad != "" || o.spGood.IsZero() {
		return "sponsor list not loaded"
	}
	return ""
}

// sponsorDomain: the address is at a listed sponsor's web domain.
func (s *Server) sponsorDomain(addr string) bool {
	d := domainOf(addr)
	if d == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for sp := range s.spDoms {
		if d == sp || strings.HasSuffix(d, "."+sp) {
			return true
		}
	}
	return false
}
