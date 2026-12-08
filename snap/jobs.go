package snap

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sreday/badger/web"
)

// The draft-job ledger (2026-12-04). Every draft Claude is asked for is one
// record in DATA_DIR/snap/jobs.json, written before the routine is started:
//
//	requested -> writing -> in Gmail -> finished
//	                    \-> failed
//
// A reply job is keyed by its thread: a click on a thread with a live job
// joins that job, it never starts a second one. One reconciler looks after
// all of them (with the minute's tick, and every few seconds while a job is
// live), instead of one sleeping goroutine per request that a restart
// killed: it starts the queued jobs when a slot is free, lists Gmail's
// drafts once, hands each new draft to the one job it belongs to (the claim
// is on disk, outbox.go), and gives up on a job after draftWatch. After a
// restart the same loop carries on from the file. The cards' own fields
// (DraftAsked, HasDraft, DraftWait...) are what a job leaves on its card.

const (
	jobRequested = "requested" // on record; waiting for a slot, or being started right now (Fired set)
	jobWriting   = "writing"   // the routine was started; no draft linked yet
	jobInGmail   = "in Gmail"  // its draft is linked and waits to be sent or thrown away
	jobFinished  = "finished"
	jobFailed    = "failed"

	jobKeep = 7 * 24 * time.Hour // ended jobs stay on record this long

	// A free-form request may come back as several drafts, one per company
	// ("a tailored offer for each of last year's sponsors"). After its first
	// draft the job keeps taking new ones until none came for manyQuiet, or
	// manyCap after it was asked.
	manyQuiet = 10 * time.Minute
	manyCap   = 90 * time.Minute
)

// Job is one draft Claude was asked for.
type Job struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`             // reply, compose
	Thread      string    `json:"thread,omitempty"` // reply: the card's thread
	State       string    `json:"state"`
	Asked       time.Time `json:"asked"`
	Fired       time.Time `json:"fired,omitempty"` // saved right before the routine is started
	A           int       `json:"a"`               // reply: the option picked (-1: none)
	Note        string    `json:"note,omitempty"`  // reply: Mark's own instruction
	Before      []string  `json:"before,omitempty"`
	Listed      bool      `json:"listed,omitempty"` // Before holds the drafts that were in Gmail at the start
	Draft       string    `json:"draft,omitempty"`  // the Gmail draft id
	DraftThread string    `json:"draft_thread,omitempty"`
	Auto        bool      `json:"auto,omitempty"`       // may go out by itself: only a draft to its people is its own
	People      []string  `json:"people,omitempty"`     // compose: who it may go to
	Many        bool      `json:"many,omitempty"`       // compose: may come back as several drafts
	More        []string  `json:"more,omitempty"`       // the drafts after the first
	LastDraft   time.Time `json:"last_draft,omitempty"` // when its newest draft was linked
	Closed      bool      `json:"closed,omitempty"`     // many: no more drafts are taken
	Ended       time.Time `json:"ended,omitempty"`
	Why         string    `json:"why,omitempty"`
}

// collecting: its first draft is in Gmail and more may follow.
func (j Job) collecting() bool {
	return j.Kind == "compose" && j.Many && j.State == jobInGmail && !j.Closed
}

// drafts: every Gmail draft the job holds.
func (j Job) drafts() []string {
	if j.Draft == "" {
		return j.More
	}
	return append([]string{j.Draft}, j.More...)
}

func (j Job) live() bool {
	return j.State == jobRequested || j.State == jobWriting || j.State == jobInGmail
}

type ledger struct {
	mu      sync.Mutex
	jobs    []Job
	looping bool
	recMu   sync.Mutex      // one reconcile at a time
	passed  map[string]bool // job|draft pairs already logged as not this job's
}

func newJobID() string {
	var b [6]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// loadJobs reads the ledger and picks up what a restart interrupted.
func (s *Server) loadJobs() {
	l := &s.jobs
	l.passed = map[string]bool{}
	if data, err := os.ReadFile(filepath.Join(s.dir, "jobs.json")); err == nil {
		json.Unmarshal(data, &l.jobs)
	}
	now := s.now()
	resumed := 0
	have := map[string]bool{}
	for i := range l.jobs {
		j := &l.jobs[i]
		if j.State == jobRequested && !j.Fired.IsZero() {
			// The process stopped while starting the routine: it may be
			// running. Watch for its draft; never start it a second time.
			j.State = jobWriting
			resumed++
			if j.Kind == "reply" {
				fired, pick := j.Fired, draftPick(j.A, j.Note)
				s.store.Update(j.Thread, func(t *Thread) {
					if t.DraftAsked.Before(fired) {
						t.DraftAsked, t.HasDraft, t.DraftWait, t.DraftPick, t.DraftThread, t.DraftID = fired, false, DraftWait{}, pick, "", ""
					}
				})
			}
		}
		if j.live() {
			if j.Kind == "compose" {
				have["compose|"+j.ID] = true
			} else {
				have["reply|"+j.Thread] = true
			}
		}
	}
	// Drafts in the making from before the ledger existed.
	for _, t := range s.store.All() {
		switch {
		case have["reply|"+t.ID]:
		case !t.DraftAsked.IsZero() && !t.HasDraft && now.Sub(t.DraftAsked) < draftWatch:
			l.jobs = append(l.jobs, Job{ID: newJobID(), Kind: "reply", Thread: t.ID, State: jobWriting, Asked: t.DraftAsked, Fired: t.DraftAsked, A: t.DraftPick - 1})
			resumed++
		case t.Queued4Draft(now):
			l.jobs = append(l.jobs, Job{ID: newJobID(), Kind: "reply", Thread: t.ID, State: jobRequested, Asked: t.DraftWait.At, A: t.DraftWait.A, Note: t.DraftWait.Note})
			resumed++
		}
	}
	for _, c := range s.composes {
		if c.Working(now) && !have["compose|"+c.ID] {
			l.jobs = append(l.jobs, Job{ID: c.ID, Kind: "compose", State: jobWriting, Asked: c.Asked, Fired: c.Asked, Before: c.Before, Listed: true, Auto: c.AutoAfter > 0, People: c.People, Many: c.Many})
			resumed++
		}
	}
	if resumed > 0 {
		log.Printf("Snap: draft jobs: %d picked up after a restart", resumed)
		l.mu.Lock()
		s.saveJobsLocked()
		l.mu.Unlock()
	}
}

// saveJobsLocked writes the ledger; call with l.mu held.
func (s *Server) saveJobsLocked() {
	l := &s.jobs
	now := s.now()
	kept := l.jobs[:0]
	for _, j := range l.jobs {
		if j.live() || now.Sub(j.Ended) < jobKeep {
			kept = append(kept, j)
		}
	}
	l.jobs = kept
	writeJSON(s.dir, "jobs.json", l.jobs)
}

// addJob puts a new job on record.
func (s *Server) addJob(j Job) {
	l := &s.jobs
	l.mu.Lock()
	l.jobs = append(l.jobs, j)
	s.saveJobsLocked()
	l.mu.Unlock()
	log.Printf("Snap: draft job %s (%s): %s", j.ID, j.Kind, j.State)
}

// setJob changes one job and writes one journal line when its state moves.
func (s *Server) setJob(id string, f func(*Job)) {
	l := &s.jobs
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.jobs {
		if l.jobs[i].ID != id {
			continue
		}
		was := l.jobs[i].State
		f(&l.jobs[i])
		j := &l.jobs[i]
		if !j.live() && j.Ended.IsZero() {
			j.Ended = s.now()
		}
		s.saveJobsLocked()
		if j.State != was {
			why := ""
			if j.Why != "" {
				why = " (" + j.Why + ")"
			}
			log.Printf("Snap: draft job %s (%s): %s -> %s%s", id, j.Kind, was, j.State, why)
		}
		return
	}
}

// endJob finishes or fails a job.
func (s *Server) endJob(id, state, why string) {
	s.setJob(id, func(j *Job) { j.State, j.Why = state, why })
}

// allJobs: a copy of the ledger, oldest first.
func (s *Server) allJobs() []Job {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	return append([]Job(nil), s.jobs.jobs...)
}

// replyJob: the newest reply job of a thread.
func (s *Server) replyJob(thread string) (Job, bool) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	for i := len(s.jobs.jobs) - 1; i >= 0; i-- {
		if j := s.jobs.jobs[i]; j.Kind == "reply" && j.Thread == thread {
			return j, true
		}
	}
	return Job{}, false
}

// draftFace is what a card's wheel shows of its draft.
type draftFace struct {
	Drafting bool // Claude is writing: the wheel spins
	Waits    bool // three are in the making: this one waits its turn
	Locked   bool // its draft sits in Gmail: only the option picked shows
	Pick     int  // draftPick of the option (0: none)
}

// draftFace reads the wheel's state from the ledger. A thread with no live
// job (or a card another part of Snap has already cleared) shows what its
// card says.
func (s *Server) draftFace(t Thread, now time.Time) draftFace {
	card := draftFace{Waits: t.Queued4Draft(now) && !t.Drafting(now), Pick: t.DraftPick}
	card.Drafting = t.Drafting(now) || card.Waits
	if card.Waits {
		card.Pick = draftPick(t.DraftWait.A, t.DraftWait.Note)
	}
	card.Locked = !card.Drafting && t.DraftLocked(now)
	j, ok := s.replyJob(t.ID)
	if !ok || !j.live() {
		return card
	}
	f := draftFace{Pick: draftPick(j.A, j.Note)}
	switch {
	case j.State == jobRequested && j.Fired.IsZero():
		f.Waits = now.Sub(j.Asked) < waitKeep
		f.Drafting = f.Waits
	case j.State == jobRequested:
		f.Drafting = true // being started this very moment
	case t.DraftAsked.IsZero():
		return card // sent or thrown away: the next tick closes the job
	case t.HasDraft:
		f.Locked = true
	case j.State == jobWriting:
		f.Drafting = now.Sub(j.Fired) < draftUnlock // after that the wheel is free; a late draft still locks it
	}
	return f
}

// jobsBusy: something needs the reconciler's quick loop.
func (s *Server) jobsBusy() bool {
	for _, j := range s.jobs.jobs {
		if j.State == jobRequested || j.State == jobWriting {
			return true
		}
	}
	now := s.now()
	for _, t := range s.store.All() {
		if t.Fix.Saving(now) {
			return true
		}
	}
	return false
}

// kickJobs makes sure the reconciler's loop runs while a job is live. One
// loop for all jobs; it ends when nothing is in the making.
func (s *Server) kickJobs() {
	l := &s.jobs
	l.mu.Lock()
	if l.looping {
		l.mu.Unlock()
		return
	}
	if !s.hold() {
		l.mu.Unlock()
		return // closed: nothing new starts
	}
	l.looping = true
	l.mu.Unlock()
	go func() {
		defer s.bg.Done()
		stop := func() {
			l.mu.Lock()
			l.looping = false
			l.mu.Unlock()
		}
		for {
			// The server is stopping, or this Snap was closed: the loop ends
			// between steps. The jobs are on disk; the next start carries on.
			if !s.rest(s.draftGap) || !web.JobStart("snap: draft jobs") {
				stop()
				return
			}
			s.reconcile() // saves the ledger and the cards: a restart waits for it
			web.JobDone("snap: draft jobs")
			l.mu.Lock()
			if !s.jobsBusy() {
				l.looping = false
				l.mu.Unlock()
				return
			}
			l.mu.Unlock()
		}
	}()
}

// rest waits for d. False: the server is stopping or Snap was closed.
func (s *Server) rest(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-s.done:
		return false
	case <-web.Context().Done():
		return false
	}
}

// pumpDrafts is the reconciler under its old name: the minute's tick calls it.
func (s *Server) pumpDrafts() { s.reconcile() }

// reconcile moves every job on: what the cards say, the queue, and one look
// at Gmail's drafts for all the jobs still writing.
func (s *Server) reconcile() {
	l := &s.jobs
	l.recMu.Lock()
	defer l.recMu.Unlock()
	now := s.now()

	// 1. What the cards and the clock say.
	for _, j := range s.allJobs() {
		if !j.live() {
			continue
		}
		if j.Kind == "compose" {
			if j.State == jobWriting && now.Sub(j.Asked) >= draftWatch {
				s.updateCompose(j.ID, func(c *Compose) { c.Before = nil })
				s.endJob(j.ID, jobFailed, "no draft")
			}
			continue
		}
		t, ok := s.store.Get(j.Thread)
		switch {
		case !ok:
			s.endJob(j.ID, jobFailed, "thread gone")
		case j.State == jobRequested && j.Fired.IsZero():
			if now.Sub(j.Asked) >= waitKeep {
				s.store.Update(j.Thread, func(t *Thread) { t.DraftWait = DraftWait{} }) // waited too long
				s.endJob(j.ID, jobFailed, "waited too long")
			}
		case j.State == jobRequested:
		case t.DraftAsked.IsZero():
			s.endJob(j.ID, jobFinished, "sent or thrown away")
		case j.State == jobWriting && t.HasDraft:
			s.setJob(j.ID, func(j *Job) { j.State, j.Draft, j.DraftThread = jobInGmail, t.DraftID, t.DraftThread })
		case j.State == jobInGmail && !t.HasDraft:
			s.endJob(j.ID, jobFinished, "sent or thrown away")
		case j.State == jobWriting && now.Sub(j.Fired) >= draftWatch:
			s.endJob(j.ID, jobFailed, "no draft")
		}
	}

	// 2. The queue: oldest first, while a slot is free.
	var waiting []Job
	for _, j := range s.allJobs() {
		if j.Kind == "reply" && j.State == jobRequested && j.Fired.IsZero() {
			waiting = append(waiting, j)
		}
	}
	sort.Slice(waiting, func(a, b int) bool { return waiting[a].Asked.Before(waiting[b].Asked) })
	for _, j := range waiting {
		if s.activeDrafts(now) >= maxDrafts {
			break
		}
		if !s.claimStart(j.Thread) {
			continue // a click on this thread is being handled right now
		}
		err := s.fireJob(j.ID)
		s.releaseStart(j.Thread)
		if err != nil {
			log.Printf("Snap: queued draft for %s: %v", j.Thread, err)
		}
	}

	// 3. Gmail: one list of drafts for every job still writing.
	var writing, collecting []Job
	for _, j := range s.allJobs() {
		switch {
		case j.State == jobWriting:
			writing = append(writing, j)
		case j.collecting():
			collecting = append(collecting, j)
		}
	}
	if len(writing) > 0 {
		s.linkDrafts(writing)
	} else if len(collecting) > 0 {
		// Only while nothing else waits for a draft: a job still writing
		// picks first, and what it leaves is taken on the next look.
		s.collectDrafts(collecting, now)
	}
	s.fixTick(now)
}

// linkDrafts hands Gmail's new drafts to the jobs waiting for one. The most
// certain matches go first: a reply in its own thread, a draft to exactly
// the people of a job that may send by itself, a reply that landed in
// another thread of the same conversation, and last the free-form
// requests, which take the first new draft nobody else holds.
func (s *Server) linkDrafts(writing []Job) {
	ds, derr := s.gmail.Drafts()
	var elsewhere []Job
	for _, j := range writing {
		if j.Kind != "reply" {
			continue
		}
		p, err := s.gmail.Thread(j.Thread, false)
		if err != nil {
			continue
		}
		if !p.HasDraft {
			if j.Listed && derr == nil {
				elsewhere = append(elsewhere, j)
			}
			continue
		}
		d, mine := "", derr != nil || !j.Listed // without the list, a draft in the thread is taken as the reply
		for _, x := range ds {
			if x.Thread == j.Thread && s.newFor(j, x.ID) {
				d, mine = x.ID, true
				break
			}
		}
		if mine {
			s.linkReply(j, DraftRef{ID: d, Thread: j.Thread}, false)
		}
	}
	if derr != nil {
		return
	}
	for _, auto := range []bool{true, false} {
		if !auto {
			for _, j := range elsewhere {
				if d, ok := s.draftElsewhere(j, ds); ok {
					s.linkReply(j, d, true)
				}
			}
		}
		for _, j := range writing {
			if j.Kind != "compose" || j.Auto != auto {
				continue
			}
			for _, d := range ds {
				if !s.newFor(j, d.ID) || s.threadDrafting(d.Thread) {
					continue
				}
				if j.Auto && !s.toPeople(j, d.ID) {
					continue
				}
				if j.Many && !s.manyOwn(j, d, s.now()) {
					continue
				}
				if s.linkCompose(j, d) {
					break
				}
			}
		}
	}
}

// newFor: the draft was not there when the job started, and no other job
// holds it.
func (s *Server) newFor(j Job, draft string) bool {
	for _, b := range j.Before {
		if b == draft {
			return false
		}
	}
	own := s.draftOwner(draft)
	return own == "" || own == j.ID
}

// toPeople: the draft goes to somebody, and to nobody outside the job's
// people. A job that may send by itself takes no other draft.
func (s *Server) toPeople(j Job, draft string) bool {
	ok := map[string]bool{}
	for _, p := range j.People {
		ok[p] = true
	}
	to := s.gmail.DraftTo(draft)
	fits := len(to) > 0
	for _, a := range to {
		if !ok[a] && outside(a) {
			fits = false
		}
	}
	if !fits {
		l := &s.jobs
		l.mu.Lock()
		first := !l.passed[j.ID+"|"+draft]
		l.passed[j.ID+"|"+draft] = true
		l.mu.Unlock()
		if first {
			log.Printf("Snap: draft job %s: a new draft is not addressed to its people, left alone", j.ID)
		}
	}
	return fits
}

// linkReply: the reply to a card's thread is in Gmail.
func (s *Server) linkReply(j Job, d DraftRef, away bool) {
	if d.ID != "" && !s.claimDraft(d.ID, j.ID) {
		log.Printf("Snap: draft job %s: refused a draft another job holds", j.ID)
		return
	}
	t, ok := s.store.Get(j.Thread)
	if !ok {
		return
	}
	if !t.DraftAsked.IsZero() {
		s.noteTook("draft", s.now().Sub(t.DraftAsked))
	}
	s.store.Update(j.Thread, func(t *Thread) {
		t.HasDraft = true
		if away {
			t.DraftThread, t.DraftID = d.Thread, d.ID
		}
	})
	if d.ID != "" {
		brief := j.Note
		if brief == "" && j.A >= 0 && j.A < len(t.Actions) {
			brief = t.Actions[j.A].Title
		}
		if brief == "" {
			brief = replyBrief(t)
		}
		s.keepDraft(d.ID, d.Thread, "reply", brief) // as Claude wrote it, before Mark edits it
	}
	s.setJob(j.ID, func(j *Job) { j.State, j.Draft, j.DraftThread = jobInGmail, d.ID, d.Thread })
}

// linkCompose: a "draft something new" job's draft is in Gmail.
func (s *Server) linkCompose(j Job, d DraftRef) bool {
	if !s.claimDraft(d.ID, j.ID) {
		log.Printf("Snap: draft job %s: refused a draft another job holds", j.ID)
		return false
	}
	subj, to := s.gmail.DraftHead(d.ID)
	now := s.now()
	var c Compose
	s.updateCompose(j.ID, func(x *Compose) {
		x.Ready, x.Thread, x.Message, x.Subject, x.To, x.Before, x.Draft = now, d.Thread, d.Message, subj, to, nil, d.ID
		c = *x
	})
	s.setJob(j.ID, func(j *Job) { j.State, j.Draft, j.DraftThread, j.LastDraft = jobInGmail, d.ID, d.Thread, now })
	if c.ID == "" {
		return true // the request itself is no longer kept
	}
	s.noteTook("compose", now.Sub(c.Asked))
	s.keepDraft(d.ID, d.Thread, "compose", c.Brief)
	if c.AutoAfter > 0 {
		s.scheduleSend(c.ID, d.Thread)
	}
	if c.Call != nil {
		s.traceCall(d.Thread, *c.Call)
	}
	return true
}

// collectDrafts hands the later drafts of a many-drafts request to its job
// and closes the job's collection when it has been quiet long enough. Only a
// draft that is certainly new and certainly nobody else's is taken: written
// after the request, held by no job, addressed to somebody outside the team
// (a form's waiting draft goes to Mark with the people in Bcc, and is left
// alone), and not in a thread where Snap itself is drafting or correcting.
func (s *Server) collectDrafts(jobs []Job, now time.Time) {
	ds, err := s.gmail.Drafts()
	if err != nil {
		return
	}
	still := map[string]bool{}
	for _, d := range ds {
		still[d.ID] = true
	}
	for _, j := range jobs {
		for i := len(ds) - 1; i >= 0; i-- { // oldest first: the Log keeps the order they were written in
			d := ds[i]
			if s.draftOwner(d.ID) != "" || !s.manyOwn(j, d, now) {
				continue
			}
			s.linkMore(j, d, now)
		}
		var cur Job
		s.setJob(j.ID, func(x *Job) {
			if now.Sub(x.LastDraft) >= manyQuiet || now.Sub(x.Asked) >= manyCap {
				x.Closed = true
			}
			cur = *x
		})
		if cur.Closed {
			log.Printf("Snap: draft job %s: %d drafts in all", cur.ID, len(cur.drafts()))
			s.settleJob(cur, still)
		}
	}
}

// manyOwn: a draft a many-drafts job may take (see collectDrafts). What a
// draft was written for does not change, so a "no" is remembered.
func (s *Server) manyOwn(j Job, d DraftRef, now time.Time) bool {
	if !s.newFor(j, d.ID) || s.threadDrafting(d.Thread) || s.cardBusy(d.Thread, now) {
		return false
	}
	l := &s.jobs
	l.mu.Lock()
	no := l.passed[j.ID+"|"+d.ID]
	l.mu.Unlock()
	if no {
		return false
	}
	to, at := s.gmail.DraftMeta(d.ID)
	if at.IsZero() {
		return false // Gmail did not answer: the next look asks again
	}
	if at.Before(j.Asked) || !anyOutside(to) {
		l.mu.Lock()
		l.passed[j.ID+"|"+d.ID] = true
		l.mu.Unlock()
		return false
	}
	return true
}

// cardBusy: Snap asked for a reply in that thread, or is saving Mark's
// correction there; a new draft in it is that work's, not a free-form job's.
func (s *Server) cardBusy(thread string, now time.Time) bool {
	t, ok := s.store.Get(thread)
	return ok && (!t.DraftAsked.IsZero() || t.Fix.Saving(now))
}

func anyOutside(addrs []string) bool {
	for _, a := range addrs {
		if outside(a) {
			return true
		}
	}
	return false
}

// linkMore: one more draft of a many-drafts request is in Gmail.
func (s *Server) linkMore(j Job, d DraftRef, now time.Time) {
	if !s.claimDraft(d.ID, j.ID) {
		return
	}
	subj, to := s.gmail.DraftHead(d.ID)
	brief := ""
	s.updateCompose(j.ID, func(c *Compose) {
		c.More = append(c.More, ComposeDraft{Draft: d.ID, Thread: d.Thread, Message: d.Message, Subject: subj, To: to, At: now})
		brief = c.Brief
	})
	s.setJob(j.ID, func(j *Job) { j.More, j.LastDraft = append(j.More, d.ID), now })
	s.keepDraft(d.ID, d.Thread, "compose", brief)
}

// settleJob finishes a "draft something new" job once every draft it holds
// has left Gmail (sent or thrown away). A job still taking drafts stays.
func (s *Server) settleJob(j Job, still map[string]bool) {
	if j.Kind != "compose" || j.State != jobInGmail || j.collecting() {
		return
	}
	for _, d := range j.drafts() {
		if still[d] {
			return
		}
	}
	s.endJob(j.ID, jobFinished, "sent or thrown away")
}

// settleJobs closes the "draft something new" jobs whose drafts have left
// Gmail. still: the drafts in Gmail right now.
func (s *Server) settleJobs(still map[string]bool) {
	for _, j := range s.allJobs() {
		s.settleJob(j, still)
	}
}
