package snap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// jobRig: a fake Gmail whose drafts the test adds by hand, a fake routine
// that only counts its starts, and a clock the test moves. Nothing here
// reaches the network.
type jobRig struct {
	t      *testing.T
	mu     sync.Mutex
	now    time.Time
	drafts []rigDraft // newest first, as Gmail lists them
	fired  atomic.Int32
	slow   time.Duration
	gm     *httptest.Server
	fire   *httptest.Server
	cfg    Config
}

type rigDraft struct {
	id, thread, to string
	at             time.Time // when it was saved (zero: long ago)
}

func newJobRig(t *testing.T) *jobRig {
	r := &jobRig{t: t, now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r.gm = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch p := q.URL.Path; {
		case p == "/drafts":
			var out []map[string]any
			for _, d := range r.drafts {
				out = append(out, map[string]any{"id": d.id, "message": map[string]any{"id": "m-" + d.id, "threadId": d.thread}})
			}
			json.NewEncoder(w).Encode(map[string]any{"drafts": out})
		case strings.HasPrefix(p, "/drafts/"):
			for _, d := range r.drafts {
				if d.id == strings.TrimPrefix(p, "/drafts/") {
					date := "1700000000000"
					if !d.at.IsZero() {
						date = strconv.FormatInt(d.at.UnixMilli(), 10)
					}
					json.NewEncoder(w).Encode(map[string]any{"id": d.id, "message": map[string]any{"id": "m-" + d.id, "threadId": d.thread, "internalDate": date,
						"payload": map[string]any{"mimeType": "text/plain", "headers": []map[string]string{{"name": "Subject", "value": "Re: Hello"}, {"name": "To", "value": d.to}},
							"body": map[string]any{"data": b64("Hi Jane, happy to chat.")}}}})
					return
				}
			}
			http.NotFound(w, q)
		default: // a thread: no mail, a draft when one of the drafts lives in it
			id := strings.TrimPrefix(p, "/threads/")
			msgs := []any{}
			for _, d := range r.drafts {
				if d.thread == id {
					msgs = append(msgs, map[string]any{"id": "m-" + d.id, "labelIds": []string{"DRAFT"}, "internalDate": "1796385600000",
						"payload": map[string]any{"headers": []map[string]string{{"name": "From", "value": "Mark <mark@sreday.com>"}, {"name": "To", "value": d.to}}}})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"id": id, "historyId": "1", "messages": msgs})
		}
	}))
	t.Cleanup(r.gm.Close)
	r.fire = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.fired.Add(1)
		time.Sleep(r.slow)
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(r.fire.Close)
	r.cfg = Config{Base: "/snap", DataDir: t.TempDir(), AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TeamDomains: team, TZ: "Europe/London",
		DraftRoutine: "trig_draft", DraftToken: "sk-ant-oat01-x"}
	return r
}

// server starts Snap on the rig's data folder: called again, it is a restart.
func (r *jobRig) server() *Server {
	s, err := testNew(r.t, r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	s.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	s.gmail = NewGmail(func() (string, error) { return "tok", nil })
	s.gmail.API, s.gmail.Gap = r.gm.URL, 0
	s.fireBase = r.fire.URL + "/%s"
	s.draftGap = time.Hour // the test runs the reconciler by hand
	return s
}

func (r *jobRig) card(s *Server, id string) {
	r.mu.Lock()
	th := flagged(id, "speakers", "high", r.now.Add(-time.Hour))
	r.mu.Unlock()
	th.Actions = []Action{{Title: "Yes", Kind: "reply"}, {Title: "Later", Kind: "reply"}}
	th.People = []Person{{Name: "Jane Doe", Email: "jane@acme.com"}}
	s.store.Update(id, func(x *Thread) { *x = th })
}

func (r *jobRig) add(d rigDraft) {
	r.mu.Lock()
	r.drafts = append([]rigDraft{d}, r.drafts...)
	r.mu.Unlock()
}

func (r *jobRig) later(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func liveJobs(s *Server, kind string) (out []Job) {
	for _, j := range s.allJobs() {
		if j.Kind == kind && j.live() {
			out = append(out, j)
		}
	}
	return out
}

// 2026-12-01: four clicks within 150 ms started four routines. One job.
func TestFourClicksOneJob(t *testing.T) {
	r := newJobRig(t)
	r.slow = 150 * time.Millisecond // starting a routine takes a moment
	s := r.server()
	r.card(s, "one")
	h := s.Handler()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=0")
		}()
		time.Sleep(30 * time.Millisecond)
	}
	wg.Wait()
	jobs := liveJobs(s, "reply")
	if n := r.fired.Load(); n != 1 || len(jobs) != 1 || jobs[0].State != jobWriting || len(s.allJobs()) != 1 {
		t.Fatalf("four clicks: %d starts, jobs %+v", n, s.allJobs())
	}
	// A fifth, later click joins it too.
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=1")
	if r.fired.Load() != 1 || len(s.allJobs()) != 1 {
		t.Fatal("a click on a thread with a live job should join it")
	}
}

// A restart while Claude writes: the job carries on from the file, the
// wheel still spins, a click joins it, and the draft is linked when it
// lands, also in another thread. Never a second routine.
func TestRestartMidDraft(t *testing.T) {
	r := newJobRig(t)
	r.add(rigDraft{id: "old", thread: "elsewhere", to: "Bo <bo@globex.example>"})
	s1 := r.server()
	r.card(s1, "one")
	if rec := call(t, s1.Handler(), "POST", "/admin/thread/one/draft", "pw", "a=1"); rec.Code != 204 {
		t.Fatalf("draft: %d %s", rec.Code, rec.Body)
	}
	r.later(time.Minute)

	s2 := r.server() // the restart
	h := s2.Handler()
	if page := call(t, h, "GET", "/?view=hot&t=one", "pw", "").Body.String(); !strings.Contains(page, `class="wheel k3 busy p1"`) {
		t.Error("after a restart the wheel should still spin, in the picked colour")
	}
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=0")
	s2.reconcile()
	if r.fired.Load() != 1 {
		t.Fatalf("a restart mid-draft started the routine again: %d", r.fired.Load())
	}
	r.add(rigDraft{id: "new", thread: "reply", to: "Jane Doe <jane@acme.com>"}) // Claude answered in the conversation's other thread
	s2.reconcile()
	got, _ := s2.store.Get("one")
	jobs := liveJobs(s2, "reply")
	if !got.HasDraft || got.DraftID != "new" || got.DraftThread != "reply" || len(jobs) != 1 || jobs[0].State != jobInGmail || jobs[0].Draft != "new" {
		t.Fatalf("the draft was not linked after the restart: card %+v jobs %+v", got, jobs)
	}
	if s2.draftOwner("new") != jobs[0].ID || s2.draftOwner("old") != "" {
		t.Fatal("the claim should be the job's, and only on its own draft")
	}
	// Locked on that draft: no click starts another one.
	r.later(time.Hour)
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "note=Something+else")
	if r.fired.Load() != 1 {
		t.Fatal("a second draft while one sits in Gmail")
	}
}

// The process died between writing the job down and starting the routine:
// the routine may be running. The job is watched, never started again.
func TestRestartWhileStarting(t *testing.T) {
	r := newJobRig(t)
	s1 := r.server()
	r.card(s1, "one")
	s1.addJob(Job{ID: "j1", Kind: "reply", Thread: "one", State: jobRequested, Asked: r.now, Fired: r.now, A: 0, Listed: true})
	s2 := r.server()
	if jobs := liveJobs(s2, "reply"); len(jobs) != 1 || jobs[0].State != jobWriting {
		t.Fatalf("jobs after the restart: %+v", jobs)
	}
	if got, _ := s2.store.Get("one"); !got.Drafting(r.now) {
		t.Fatal("the card should show Claude drafting")
	}
	call(t, s2.Handler(), "POST", "/admin/thread/one/draft", "pw", "a=0")
	s2.reconcile()
	if r.fired.Load() != 0 {
		t.Fatal("a job that may already be running was started again")
	}
}

// After five minutes the wheel is free. A click then looks in Gmail first:
// a draft that is there is linked, and no second one is asked for.
func TestClickAfterUnlockFindsTheDraft(t *testing.T) {
	r := newJobRig(t)
	s1 := r.server()
	r.card(s1, "one")
	call(t, s1.Handler(), "POST", "/admin/thread/one/draft", "pw", "a=0")
	r.later(6 * time.Minute)
	s := r.server() // a restart on top: nothing was watching when the draft came
	h := s.Handler()
	if page := call(t, h, "GET", "/?view=hot&t=one", "pw", "").Body.String(); strings.Contains(page, `class="wheel k3 busy`) || !strings.Contains(page, `name="a" value="1"`) {
		t.Fatal("six minutes in with no draft, the options should be back")
	}
	r.add(rigDraft{id: "late", thread: "reply", to: "Jane Doe <jane@acme.com>"})
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=1")
	got, _ := s.store.Get("one")
	if r.fired.Load() != 1 || !got.HasDraft || got.DraftID != "late" {
		t.Fatalf("the draft in Gmail should be linked, not doubled: starts %d card %+v", r.fired.Load(), got)
	}
}

// No draft in Gmail after the unlock: the new request takes over, and when
// the first routine's draft turns up late it becomes this job's draft.
func TestClickAfterUnlockTakesOver(t *testing.T) {
	r := newJobRig(t)
	s := r.server()
	r.card(s, "one")
	h := s.Handler()
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=0")
	r.later(6 * time.Minute)
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=1")
	jobs := liveJobs(s, "reply")
	if r.fired.Load() != 2 || len(jobs) != 1 || jobs[0].A != 1 {
		t.Fatalf("starts %d, live jobs %+v", r.fired.Load(), jobs)
	}
	r.add(rigDraft{id: "first", thread: "one", to: "Jane Doe <jane@acme.com>"})
	s.reconcile()
	r.add(rigDraft{id: "second", thread: "one", to: "Jane Doe <jane@acme.com>"})
	s.reconcile()
	jobs = liveJobs(s, "reply")
	if len(jobs) != 1 || jobs[0].State != jobInGmail || jobs[0].Draft != "first" {
		t.Fatalf("one linked draft, one job: %+v", jobs)
	}
	// Fifteen minutes with nothing: the job fails and says so in the file.
	r.card(s, "two")
	call(t, h, "POST", "/admin/thread/two/draft", "pw", "a=0")
	r.later(16 * time.Minute)
	s.reconcile()
	if j, _ := s.replyJob("two"); j.State != jobFailed || j.Why != "no draft" {
		t.Fatalf("a draft that never came: %+v", j)
	}
	data, _ := os.ReadFile(filepath.Join(s.dir, "jobs.json"))
	if !strings.Contains(string(data), `"state": "failed"`) {
		t.Fatal("the ledger on disk should hold the failed job")
	}
}

// 2026-11-30: a job that may send by itself took a draft another request
// had made. Two jobs wait, one new draft: it goes to the job whose people
// it is addressed to, and only to that one.
func TestOneDraftOneComposeJob(t *testing.T) {
	r := newJobRig(t)
	s := r.server()
	auto, err := s.startCompose("follow up", "After the call", nil, func(c *Compose) {
		c.AutoAfter, c.People = 2*time.Hour, []string{"jane@acme.com"}
	})
	if err != nil {
		t.Fatal(err)
	}
	r.later(3 * time.Second)
	plain, err := s.startCompose("write to Bo", "write to Bo", nil)
	if err != nil {
		t.Fatal(err)
	}
	find := func(id string) Compose {
		for _, c := range s.recentComposes(s.now()) {
			if c.ID == id {
				return c
			}
		}
		return Compose{}
	}
	// The other request's draft lands first: the sending job leaves it alone.
	r.add(rigDraft{id: "to-bo", thread: "t-bo", to: "Bo <bo@globex.example>"})
	s.reconcile()
	if a, p := find(auto.ID), find(plain.ID); a.Draft != "" || p.Draft != "to-bo" {
		t.Fatalf("a draft to someone else: auto %q plain %q", a.Draft, p.Draft)
	}
	r.add(rigDraft{id: "to-jane", thread: "t-jane", to: "Jane Doe <jane@acme.com>"})
	s.reconcile()
	a := find(auto.ID)
	if a.Draft != "to-jane" || a.SendAt.IsZero() {
		t.Fatalf("its own draft: %+v", a)
	}
	seen := map[string]string{}
	for _, c := range s.recentComposes(s.now()) {
		if c.Draft == "" {
			continue
		}
		if other, dup := seen[c.Draft]; dup {
			t.Fatalf("jobs %s and %s hold the same draft", other, c.ID)
		}
		seen[c.Draft] = c.ID
	}
	// Both wait and ONE draft to the sending job's people lands: only that job takes it.
	r2 := newJobRig(t)
	s = r2.server()
	plain, _ = s.startCompose("write to Jane", "write to Jane", nil)
	r2.later(3 * time.Second)
	auto, _ = s.startCompose("follow up", "After the call", nil, func(c *Compose) {
		c.AutoAfter, c.People = 2*time.Hour, []string{"jane@acme.com"}
	})
	r2.add(rigDraft{id: "one", thread: "t-jane", to: "Jane Doe <jane@acme.com>"})
	s.reconcile()
	s.reconcile()
	if a, p := find(auto.ID), find(plain.ID); a.Draft != "one" || p.Draft != "" {
		t.Fatalf("one draft, two jobs: auto %q plain %q", a.Draft, p.Draft)
	}
}

// A "draft something new" request survives a restart: the draft that lands
// afterwards is still linked.
func TestComposeSurvivesRestart(t *testing.T) {
	r := newJobRig(t)
	s1 := r.server()
	c, err := s1.startCompose("write to Jane", "write to Jane", nil)
	if err != nil {
		t.Fatal(err)
	}
	s2 := r.server()
	r.add(rigDraft{id: "n1", thread: "t-jane", to: "Jane Doe <jane@acme.com>"})
	s2.reconcile()
	got := s2.recentComposes(s2.now())
	if len(got) != 1 || got[0].ID != c.ID || got[0].Draft != "n1" || got[0].Ready.IsZero() || r.fired.Load() != 1 {
		t.Fatalf("after the restart: %+v, starts %d", got, r.fired.Load())
	}
}

// A request Mark typed may come back as several drafts, one per company:
// the job takes each new one, leaves alone what is not its own, and closes
// when no draft came for a while.
func TestComposeTakesManyDrafts(t *testing.T) {
	r := newJobRig(t)
	s := r.server()
	r.add(rigDraft{id: "old", thread: "t-old", to: "Old Friend <old@initech.example>"})
	c, err := s.startCompose("an offer for each of last year's sponsors", "an offer for each", nil, func(c *Compose) { c.Many = true })
	if err != nil {
		t.Fatal(err)
	}
	find := func() Compose {
		for _, x := range s.recentComposes(s.now()) {
			if x.ID == c.ID {
				return x
			}
		}
		return Compose{}
	}
	job := func() Job {
		for _, j := range s.allJobs() {
			if j.ID == c.ID {
				return j
			}
		}
		return Job{}
	}
	stamp := func(d rigDraft) rigDraft { d.at = s.now(); return d }

	r.later(2 * time.Minute)
	r.add(stamp(rigDraft{id: "d1", thread: "t-acme", to: "Jane Doe <jane@acme.com>"}))
	s.reconcile()
	if got := find(); got.Draft != "d1" || got.Ready.IsZero() || !job().collecting() {
		t.Fatalf("the first draft: %+v, job %+v", got, job())
	}

	r.later(3 * time.Minute)
	r.add(stamp(rigDraft{id: "d2", thread: "t-globex", to: "Bo <bo@globex.example>"}))
	r.add(stamp(rigDraft{id: "form", thread: "t-form", to: "Mark <mark@sreday.com>"})) // a form's waiting draft: to Mark, the people in Bcc
	s.reconcile()
	r.later(3 * time.Minute)
	r.add(stamp(rigDraft{id: "d3", thread: "t-umbrella", to: "Al <al@umbrella.example>"}))
	s.reconcile()
	got := find()
	if len(got.More) != 2 || got.More[0].Draft != "d2" || got.More[1].Draft != "d3" {
		t.Fatalf("the later drafts: %+v", got.More)
	}
	if o := s.draftOwner("form"); o != "" {
		t.Fatalf("a form's waiting draft was taken by %s", o)
	}
	if o := s.draftOwner("old"); o != "" {
		t.Fatalf("a draft from before the request was taken by %s", o)
	}
	rows := s.logRows(s.now())
	if len(rows) != 1 || len(rows[0].Drafts) != 3 || !rows[0].More {
		t.Fatalf("the Log: %+v", rows)
	}

	// A reply Snap asked for in a card's thread is that card's, not this job's.
	r.card(s, "t-card")
	s.store.Update("t-card", func(x *Thread) { x.DraftAsked, x.HasDraft = s.now(), true })
	r.add(stamp(rigDraft{id: "card", thread: "t-card", to: "Jane Doe <jane@acme.com>"}))
	s.reconcile()
	if o := s.draftOwner("card"); o != "" {
		t.Fatalf("a card's reply was taken by %s", o)
	}

	// Quiet for long enough: closed, and a draft after that is not taken.
	r.later(manyQuiet + time.Minute)
	s.reconcile()
	if j := job(); j.collecting() || !j.Closed || j.State != jobInGmail {
		t.Fatalf("after the quiet time: %+v", j)
	}
	r.add(stamp(rigDraft{id: "late", thread: "t-late", to: "Cy <cy@hooli.example>"}))
	s.reconcile()
	if o := s.draftOwner("late"); o != "" {
		t.Fatalf("a draft after the job closed was taken by %s", o)
	}
	if rows := s.logRows(s.now()); rows[0].More {
		t.Fatal("the Log still says more may follow")
	}

	// It finishes only when every draft has left Gmail.
	left := func(keep ...string) map[string]bool {
		m := map[string]bool{}
		for _, k := range keep {
			m[k] = true
		}
		return m
	}
	s.settleJobs(left("d2", "d3"))
	if j := job(); j.State != jobInGmail {
		t.Fatalf("finished with drafts still in Gmail: %+v", j)
	}
	s.settleJobs(left())
	if j := job(); j.State != jobFinished {
		t.Fatalf("every draft left Gmail: %+v", j)
	}
}

// While the job still takes drafts, its first one leaving Gmail does not
// finish it; and a restart carries on collecting.
func TestManyDraftsSurviveSendAndRestart(t *testing.T) {
	r := newJobRig(t)
	s1 := r.server()
	c, err := s1.startCompose("write to each", "write to each", nil, func(c *Compose) { c.Many = true })
	if err != nil {
		t.Fatal(err)
	}
	r.later(time.Minute)
	r.add(rigDraft{id: "d1", thread: "t-acme", to: "Jane Doe <jane@acme.com>", at: s1.now()})
	s1.reconcile()
	s1.settleJobs(map[string]bool{}) // Mark sent the first one at once
	s2 := r.server()
	r.later(2 * time.Minute)
	r.add(rigDraft{id: "d2", thread: "t-globex", to: "Bo <bo@globex.example>", at: s2.now()})
	s2.reconcile()
	for _, x := range s2.recentComposes(s2.now()) {
		if x.ID == c.ID && len(x.More) == 1 && x.More[0].Draft == "d2" {
			return
		}
	}
	t.Fatalf("after the restart: %+v", s2.recentComposes(s2.now()))
}

// The request tells Claude it may save several drafts only when Mark typed
// it himself; a call's follow-up stays one draft.
func TestComposePromptManyOrOne(t *testing.T) {
	r := newJobRig(t)
	s := r.server()
	many, one := s.composePrompt("x", true), s.composePrompt("x", false)
	if !strings.Contains(many, "ONE DRAFT PER COMPANY") || strings.Contains(many, "exactly ONE Gmail draft") {
		t.Fatalf("many: %s", many)
	}
	if strings.Contains(one, "PER COMPANY") || !strings.Contains(one, "exactly ONE Gmail draft") {
		t.Fatalf("one: %s", one)
	}
	if strings.Contains(many, "HOUSE NOTES") {
		t.Fatal("house notes without a file")
	}
	os.WriteFile(filepath.Join(r.cfg.DataDir, "snap", "sales.md"), []byte("Never offer the moon.\n"), 0o600)
	if many = s.composePrompt("x", true); !strings.Contains(many, "HOUSE NOTES") || !strings.Contains(many, "Never offer the moon.") {
		t.Fatalf("house notes: %s", many)
	}
}
