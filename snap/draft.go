package snap

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// "Draft reply with Claude" (Marek 2026-11-12: "no need to open anything,
// just get claude in through gmail mcp and get the draft done"). The button
// fires the routine "Snap: draft a reply" (Claude Code on Marek's
// subscription, Gmail connector) through its API trigger, with this
// thread's details as the payload. Claude reads the thread and saves a
// reply as a Gmail draft in it; nothing is sent. Snap then looks at the
// thread every 30 seconds for 15 minutes and shows "Draft ready" once the
// draft is there.
//
// Config: SNAP_DRAFT_ROUTINE (the routine's trig_ id) and SNAP_DRAFT_TOKEN
// (its API trigger token, sk-ant-oat01-..., made in the routine's Edit
// screen: Trigger, +, API, Generate token).

const (
	fireURL      = "https://api.anthropic.com/v1/claude_code/routines/%s/fire"
	draftRefire  = 3 * time.Minute  // a second click within this just waits for the first
	draftWatch   = 15 * time.Minute // how long Snap looks for the draft
	draftUnlock  = 5 * time.Minute  // a draft not in Gmail by then frees the wheel (Marek 2026-12-01); a late one still locks it again
	lateLook     = time.Hour        // a click this soon after a request that got no draft looks in Gmail for it first
	draftLookGap = 10 * time.Second // a longer gap made the progress bar sit at the end waiting for Snap to look
)

// CanDraft: the draft routine is set up.
func (s *Server) CanDraft() bool { return s.cfg.DraftRoutine != "" && s.cfg.DraftToken != "" }

// draftPrompt is the request for one thread (the routine's fire payload).
func (s *Server) draftPrompt(t Thread, ai int, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Draft a reply in this thread of mark@sreday.com, as Mark, and save it as a Gmail draft in the thread. Don't send it.\n\n")
	fmt.Fprintf(&b, "Thread: %q (Gmail thread id %s)", t.Subject, t.ID)
	var who []string
	for _, p := range t.People {
		if p.Name != "" {
			who = append(who, p.Name+" <"+p.Email+">")
		} else {
			who = append(who, p.Email)
		}
		if len(who) == 4 {
			break
		}
	}
	if len(who) > 0 {
		fmt.Fprintf(&b, ", with %s", strings.Join(who, ", "))
	}
	fmt.Fprintf(&b, ". Last message %s", t.LastAt.In(s.tz).Format("2 Jan 2006"))
	switch t.LastFrom {
	case "":
	case "me":
		b.WriteString(" from Mark himself, so this is a follow-up nudge")
	default:
		fmt.Fprintf(&b, " from %s", t.LastFrom)
	}
	b.WriteString(".\n")
	if st := strings.TrimSpace(t.Summary + " " + t.Why); st != "" {
		b.WriteString("Snap's notes (hints, may be wrong; the thread wins): " + st + "\n")
	}
	if t.StillListed != "" {
		b.WriteString("Note: " + t.StillListed + ".\n")
	}
	if note != "" {
		// "Other": Mark's own words win over Snap's suggestions.
		b.WriteString("Mark's own instruction for this reply (follow it; it overrides any suggestion below): " + note + "\n")
	} else if ai >= 0 && ai < len(t.Actions) {
		a := t.Actions[ai]
		b.WriteString("The reply Mark picked: " + a.Title + ".\n")
		if a.Prompt != "" {
			b.WriteString("Details: " + a.Prompt + "\n")
		}
	}
	if note == "" && (ai < 0 || ai >= len(t.Actions)) && len(t.Actions) > 0 {
		var steps []string
		for _, a := range t.Actions {
			steps = append(steps, a.Title)
		}
		b.WriteString("Next steps Snap suggests: " + strings.Join(steps, "; ") + ".\n")
	}
	if t.Label != "" {
		b.WriteString("The loose end: " + t.Label + ".\n")
	}
	if sib := s.siblings(t, s.store.All()); len(sib) > 0 {
		b.WriteString("Other emails on the same topic (read them too; put the reply in the thread where the conversation is now, the one with the newest real message, and use that thread's id instead if it isn't this one):\n")
		for _, o := range sib {
			fmt.Fprintf(&b, "- %q, Gmail thread id %s, last message %s from %s\n", o.Subject, o.ID, o.LastAt.In(s.tz).Format("2 Jan 2006"), o.LastFrom)
		}
	}
	b.WriteString(s.callsLine(t))
	b.WriteString(s.exportLine(t))
	b.WriteString(strings.TrimLeft(s.houseNotes(), "\n"))
	b.WriteString("Write the reply that moves this on. Some steps are Mark's own work, not the email's (a website or talks.csv edit, a contract, an invoice): never claim in the draft that such a step is done or under way; if the reply depends on it, phrase it as what happens next.\n")
	return b.String()
}

// fireDraft starts the draft routine for one thread.
func (s *Server) fireDraft(t Thread, ai int, note string) error {
	return s.fireRoutine(s.draftPrompt(t, ai, note))
}

// While three are going, every card's wheel spins and shows no options, not
// only the cards being drafted (Marek, later that day).
// Three drafts at once, no more (Marek 2026-11-13: "let's not allow more
// than 3 drafts at once, when 3 pending items are going then keep the wheels
// spinning"). A fourth click isn't refused: its wheel spins too, and the
// draft starts by itself as soon as one of the three is done.
const (
	maxDrafts = 3
	waitKeep  = 30 * time.Minute // a queued draft that never got a slot is dropped
)

// DraftWait is a draft Marek asked for that waits for a free slot.
type DraftWait struct {
	At   time.Time `json:"at,omitempty"`
	A    int       `json:"a,omitempty"` // which option's reply (-1: none picked)
	Note string    `json:"note,omitempty"`
}

// Queued: the draft waits for one of the three slots.
func (t *Thread) Queued4Draft(now time.Time) bool {
	return !t.DraftWait.At.IsZero() && now.Sub(t.DraftWait.At) < waitKeep
}

// activeDrafts counts what Claude is writing right now: thread replies,
// corrections and Draft with Claude emails.
func (s *Server) activeDrafts(now time.Time) int {
	n := 0
	for _, t := range s.store.All() {
		if t.Drafting(now) {
			n++
		}
		if t.Fix.Saving(now) {
			n++
		}
	}
	for _, c := range s.recentComposes(now) {
		if c.Working(now) {
			n++
		}
	}
	for _, j := range s.allJobs() {
		if j.Kind == "reply" && j.State == jobRequested && !j.Fired.IsZero() {
			n++ // being started right now: its card does not say so yet
		}
	}
	return n
}

// handleDraft: POST /admin/thread/{id}/draft.
func (s *Server) handleDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := s.known(w, r)
	if !ok {
		return
	}
	if !s.CanDraft() {
		http.Error(w, "Drafting isn't set up: SNAP_DRAFT_ROUTINE and SNAP_DRAFT_TOKEN", http.StatusServiceUnavailable)
		return
	}
	// One request per thread at a time: clicks that land while the first is
	// still starting the routine used to pass the check below too (2026-12-01:
	// four clicks within 150 ms, four routines, several drafts in Gmail).
	if !s.claimStart(id) {
		back(w, r)
		return
	}
	defer s.releaseStart(id)
	t, _ := s.store.Get(id)
	now := s.now()
	// One draft per thread until it's finished (Marek 2026-12-01: three
	// drafts in one thread): the wheel sticks with the option picked while
	// Claude writes and while the draft waits in Gmail. A click on a thread
	// with a live job joins that job (jobs.go).
	prev, had := s.replyJob(id)
	if now.Sub(t.DraftAsked) < draftRefire || t.Queued4Draft(now) || t.DraftLocked(now) || (had && prev.State == jobRequested) {
		back(w, r) // Claude is already on it, it's in the queue, or its draft waits in Gmail
		return
	}
	ai := -1 // which action's reply (the card has a button per reply)
	if v, err := strconv.Atoi(r.FormValue("a")); err == nil {
		ai = v
	}
	note := strings.TrimSpace(r.FormValue("note")) // "Other": what Mark typed
	if len(note) > 2000 {
		note = note[:2000]
	}
	if t.Export.Working(now) {
		back(w, r) // its list is in the making, the reply follows by itself
		return
	}
	if s.listFirst(t, ai, note) { // the reply needs an anonymized list: build it, then draft (exportask.go)
		asked := note
		if asked == "" {
			asked = firstOf(t.Actions[ai].Event, t.Event, t.Actions[ai].Title+" "+t.Subject)
		}
		if note != "" {
			s.recordBrief("other", note, &t)
		}
		s.startExport(t, ai, asked, note, true)
		back(w, r)
		return
	}
	job := Job{ID: newJobID(), Kind: "reply", Thread: id, State: jobRequested, Asked: now, A: ai, Note: note}
	// The wheel is free again, but the last request never got its draft
	// linked (over five minutes, or a restart in between): its routine may
	// have saved one all the same. Look in Gmail before asking for another,
	// so a thread never gets a second draft while one sits there.
	if had && !t.DraftAsked.IsZero() && now.Sub(prev.Fired) < lateLook && (prev.State == jobWriting || (prev.State == jobFailed && prev.Why == "no draft")) {
		found, err := s.lateDraft(prev)
		if err != nil {
			log.Printf("Snap: draft for %s: looking for the earlier draft: %v", id, err)
			http.Error(w, "Snap can't see the Gmail drafts right now. Try again in a minute.", http.StatusBadGateway)
			return
		}
		if found {
			back(w, r)
			return
		}
		// None there: this request takes over. A draft the earlier routine
		// still saves is then this job's too, not a second one to track.
		s.endJob(prev.ID, jobFailed, "replaced")
		job.Before, job.Listed = prev.Before, prev.Listed
	}
	if note != "" {
		s.recordBrief("other", note, &t)
	}
	s.addJob(job) // on record before anything is started
	if s.activeDrafts(now) >= maxDrafts {
		// All three slots are busy: this one waits its turn, wheel spinning.
		s.store.Update(id, func(t *Thread) { t.DraftWait = DraftWait{At: now, A: ai, Note: note} })
		s.kickJobs()
		back(w, r)
		return
	}
	if err := s.fireJob(job.ID); err != nil {
		log.Printf("Snap: draft for %s: %v", id, err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	back(w, r)
}

func (s *Server) claimStart(id string) bool {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.starting[id] {
		return false
	}
	if s.starting == nil {
		s.starting = map[string]bool{}
	}
	s.starting[id] = true
	return true
}

func (s *Server) releaseStart(id string) {
	s.startMu.Lock()
	delete(s.starting, id)
	s.startMu.Unlock()
}

// startDraft asks for a thread's reply without a click (the anonymized
// list's reply, export.go). It joins the thread's live job when there is one.
func (s *Server) startDraft(id string, ai int, note string) error {
	if !s.claimStart(id) {
		return nil
	}
	defer s.releaseStart(id)
	if j, ok := s.replyJob(id); ok && (j.State == jobRequested || (j.State == jobWriting && s.now().Sub(j.Fired) < draftUnlock)) {
		return nil
	}
	job := Job{ID: newJobID(), Kind: "reply", Thread: id, State: jobRequested, Asked: s.now(), A: ai, Note: note}
	s.addJob(job)
	return s.fireJob(job.ID)
}

// lateDraft looks in Gmail, right now, for the draft of a job that never
// got one linked, and links it when it is there.
func (s *Server) lateDraft(j Job) (bool, error) {
	ds, derr := s.gmail.Drafts()
	p, err := s.gmail.Thread(j.Thread, false)
	if err != nil {
		return false, err
	}
	if derr != nil {
		if p.HasDraft {
			s.linkReply(j, DraftRef{Thread: j.Thread}, false)
			return true, nil
		}
		return false, derr
	}
	for _, d := range ds {
		if d.Thread == j.Thread && s.newFor(j, d.ID) {
			s.linkReply(j, d, false)
			return true, nil
		}
	}
	if !j.Listed {
		if p.HasDraft {
			s.linkReply(j, DraftRef{Thread: j.Thread}, false)
		}
		return p.HasDraft, nil
	}
	if d, ok := s.draftElsewhere(j, ds); ok {
		s.linkReply(j, d, true)
		return true, nil
	}
	return false, nil
}

// fireJob starts the draft routine for a job on record. The job is marked
// as being started, on disk, before the routine is called: a restart in
// between watches for the draft instead of starting a second routine.
func (s *Server) fireJob(jobID string) error {
	var job Job
	s.setJob(jobID, func(j *Job) {
		if j.State == jobRequested && j.Fired.IsZero() {
			job = *j
		}
	})
	if job.ID == "" {
		return nil // started meanwhile, or gone
	}
	id := job.Thread
	fail := func(err error) error {
		s.store.Update(id, func(t *Thread) { t.DraftWait = DraftWait{} })
		s.endJob(jobID, jobFailed, "not started")
		return err
	}
	t, ok := s.store.Get(id)
	if !ok {
		return fail(fmt.Errorf("no such thread"))
	}
	now := s.now()
	before, listed := job.Before, job.Listed
	if !listed {
		if ds, err := s.gmail.DraftIDs(); err == nil {
			before, listed = ds, true
		}
	}
	s.setJob(jobID, func(j *Job) { j.Fired, j.Before, j.Listed = now, before, listed })
	ai, note := job.A, job.Note
	if err := s.fireDraft(t, ai, note); err != nil {
		return fail(err)
	}
	switch {
	case note != "":
		s.recordPick("other", note, &t)
	case ai >= 0 && ai < len(t.Actions):
		s.recordPick("option", "", &t, ai+1)
	}
	again := note != "" && s.othersOn(id) >= 2 // the options keep missing here: Claude reads it again
	s.store.Update(id, func(t *Thread) {
		t.DraftAsked, t.HasDraft, t.DraftWait = now, false, DraftWait{}
		t.DraftPick = draftPick(ai, note)
		t.DraftThread, t.DraftID = "", ""
		if again {
			t.ClaudeHistory = ""
		}
	})
	s.setJob(jobID, func(j *Job) { j.State = jobWriting })
	if again {
		s.runNow()
	}
	s.kickJobs()
	return nil
}

// draftPick says which option a draft is for: 1-3 the options, 4 Other, 0 none.
func draftPick(ai int, note string) int {
	switch {
	case note != "":
		return 4
	case ai >= 0 && ai < 3:
		return ai + 1
	}
	return 0
}

// DraftLocked: a draft Claude was asked for is being written or sits in
// Gmail, not sent or thrown away yet. No second draft for the thread until
// then. A draft that never turned up frees the wheel after draftUnlock.
func (t *Thread) DraftLocked(now time.Time) bool {
	return !t.DraftAsked.IsZero() && (t.HasDraft || t.Drafting(now))
}

// Drafting: Claude was asked and the draft isn't there yet.
func (t *Thread) Drafting(now time.Time) bool {
	return !t.DraftAsked.IsZero() && !t.HasDraft && now.Sub(t.DraftAsked) < draftUnlock
}
