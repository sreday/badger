package snap

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// routineAPI is the routine API for the reading routine: it counts the
// starts and answers with *status.
func routineAPI(t *testing.T, fires, status *int) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*fires++
		w.WriteHeader(*status)
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/%s"
}

// waitingThread puts a thread in the queue: read by Claude before, moved on since.
func waitingThread(s *Server, id string, last time.Time) {
	th := flagged(id, "sponsors", "high", last)
	th.HistoryID = "2"
	s.store.Update(id, func(x *Thread) { *x = th })
	s.mu.Lock()
	s.excerpts[id] = cached{"2", "<thread id=\"" + id + "\">...</thread>\n"}
	s.mu.Unlock()
}

func fetchQueue(t *testing.T, s *Server) []QueueItem {
	t.Helper()
	rec := call(t, s.Handler(), "GET", "/api/queue", "Bearer "+s.token, "")
	var q struct {
		Threads []QueueItem `json:"threads"`
	}
	json.Unmarshal(rec.Body.Bytes(), &q)
	return q.Threads
}

// 2026-12-03: one call with 83 people from 41 companies sent 183 old threads
// back to Claude in an hour, because a thread with anyone at any of those
// companies matched. A big call matches by exact address only, and no call
// sends back more than maxCallRequeue threads a day.
func TestBigCallRequeuesAtMostTen(t *testing.T) {
	now := time.Date(2026, 12, 3, 19, 10, 0, 0, time.UTC)
	s := newTestServer(t, now)
	var people []bridge.Person
	for d := 0; d < 41; d++ {
		for p := 0; p < 2; p++ {
			people = append(people, bridge.Person{Name: "Guest", Email: fmt.Sprintf("guest%d@company%d.example", p, d)})
		}
	}
	people = append(people, bridge.Person{Name: "Jane Doe", Email: "jane@acme.example"})
	if len(people) != 83 {
		t.Fatal("the test wants 83 people")
	}
	// 183 threads with colleagues of the guests (same domains, other people),
	// read by Claude before the call.
	for i := 0; i < 183; i++ {
		th := flagged(fmt.Sprintf("old%d", i), "sponsors", "medium", now.AddDate(0, 0, -1-i%100))
		th.People = []Person{{Name: "Colleague", Email: fmt.Sprintf("colleague%d@company%d.example", i, i%41)}}
		s.store.Update(th.ID, func(x *Thread) { *x = th })
	}
	// 25 threads with the guests themselves.
	for i := 0; i < 25; i++ {
		th := flagged(fmt.Sprintf("own%d", i), "sponsors", "medium", now.AddDate(0, 0, -1-i))
		th.People = []Person{{Name: "Guest", Email: fmt.Sprintf("guest0@company%d.example", i)}}
		s.store.Update(th.ID, func(x *Thread) { *x = th })
	}
	s.calls = &fakeCalls{calls: []bridge.Call{{ID: "big", Title: "Group call", Start: now.Add(-time.Hour), End: now.Add(-10 * time.Minute), Updated: now.Add(-4 * time.Minute),
		People: people, Steps: []bridge.Step{{Text: "Mark: send the slides", Mine: true}}}}}
	sent := func() (n int, colleagues int, ids []string) {
		for _, th := range s.store.All() {
			if th.ClaudeHistory == "" {
				n++
				ids = append(ids, th.ID)
				if strings.HasPrefix(th.ID, "old") {
					colleagues++
				}
			}
		}
		return
	}
	for i := 0; i < 8; i++ { // every read of Gmail for two hours
		s.callsTick(now.Add(time.Duration(i) * 15 * time.Minute))
	}
	n, colleagues, ids := sent()
	if colleagues != 0 {
		t.Fatalf("a big call sent back %d threads of people who were not on it", colleagues)
	}
	if n != maxCallRequeue {
		t.Fatalf("the call sent back %d threads, the cap is %d", n, maxCallRequeue)
	}
	for _, id := range ids { // the newest first
		var k int
		fmt.Sscanf(id, "own%d", &k)
		if k >= maxCallRequeue {
			t.Fatalf("not the newest threads: %v", ids)
		}
	}
	// Nothing is dropped: the rest follow, ten a day.
	s.now = func() time.Time { return now.Add(25 * time.Hour) }
	s.callsTick(now.Add(25 * time.Hour))
	if n, _, _ := sent(); n != 2*maxCallRequeue {
		t.Fatalf("the next day: %d sent back in all, want %d", n, 2*maxCallRequeue)
	}
}

// A small call still matches by company, and is held to the same ten.
func TestSmallCallMatchesByCompanyWithinTheCap(t *testing.T) {
	now := time.Date(2026, 12, 3, 19, 10, 0, 0, time.UTC)
	s := newTestServer(t, now)
	for i := 0; i < 40; i++ {
		th := flagged(fmt.Sprintf("t%d", i), "sponsors", "medium", now.AddDate(0, 0, -1-i))
		th.People = []Person{{Name: "Colleague", Email: fmt.Sprintf("c%d@acme.example", i)}}
		s.store.Update(th.ID, func(x *Thread) { *x = th })
	}
	s.calls = &fakeCalls{calls: []bridge.Call{{ID: "small", Title: "Acme", Start: now.Add(-time.Hour), End: now.Add(-10 * time.Minute), Updated: now.Add(-4 * time.Minute),
		People: []bridge.Person{{Name: "Jane Doe", Email: "jane@acme.example"}}, Steps: []bridge.Step{{Text: "Mark: send the deck", Mine: true}}}}}
	s.callsTick(now)
	s.callsTick(now.Add(15 * time.Minute))
	n := 0
	for _, th := range s.store.All() {
		if th.ClaudeHistory == "" {
			n++
		}
	}
	if n != maxCallRequeue {
		t.Fatalf("a small call sent back %d colleagues' threads, want %d", n, maxCallRequeue)
	}
}

// The loops of 2026-11-13 to 12-01 had this shape: answering a thread made
// something else say "read it again". Answer, then it must not be due.
func TestAnsweredThreadIsNotDueAgain(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	waitingThread(s, "a", now.Add(-26*time.Hour))
	waitingThread(s, "b", now.Add(-27*time.Hour)) // the same people: a related thread
	s.store.Update("b", func(x *Thread) { x.People = []Person{{Name: "Jane", Email: "jane@a.com"}} })
	s.calls = &fakeCalls{calls: []bridge.Call{{ID: "c", Title: "Acme", Company: "Acme", Start: now.Add(-3 * time.Hour), End: now.Add(-2 * time.Hour), Updated: now.Add(-time.Hour),
		People: []bridge.Person{{Name: "Jane", Email: "jane@a.com"}}, Steps: []bridge.Step{{Text: "Mark: send the deck", Mine: true}}}}}
	q := fetchQueue(t, s)
	if len(q) != 2 {
		t.Fatalf("both threads should wait: %d", len(q))
	}
	var answers []map[string]any
	for _, it := range q {
		answers = append(answers, map[string]any{"id": it.ID, "history": it.History, "loose": true, "label": "Deck owed", "waiting": "you", "category": "sponsors", "priority": "high", "company": "Acme", "company_facts": "Offices in two cities."})
	}
	body, _ := json.Marshal(map[string]any{"model": "test", "threads": answers})
	clock := now.Add(time.Minute)
	s.now = func() time.Time { return clock }
	if rec := call(t, s.Handler(), "POST", "/api/answers", "Bearer "+s.token, string(body)); !strings.Contains(rec.Body.String(), `"applied":2`) {
		t.Fatalf("answers: %s", rec.Body)
	}
	due := func() int {
		n := 0
		for _, th := range s.store.All() {
			if th.Queued(clock) {
				n++
			}
		}
		return n
	}
	if due() != 0 {
		t.Fatal("due again straight after the answer")
	}
	// What runs after every answer and every read of Gmail.
	for i := 0; i < 5; i++ {
		clock = clock.Add(time.Minute)
		s.markRelated()
		s.callsTick(clock)
		if n := due(); n != 0 {
			t.Fatalf("pass %d after the answer: %d thread(s) due again with no new mail and no new call notes", i+1, n)
		}
	}
	if q := fetchQueue(t, s); len(q) != 0 {
		t.Fatalf("the queue should be empty: %d", len(q))
	}
}

// Whatever keeps saying "read it again", one thread is handed out at most
// maxReadsPerThread times in 24 hours as it stands. New mail in it is a new read.
func TestThreadReadAtMostThreeTimesADay(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	clock := now
	s.now = func() time.Time { return clock }
	fires, status := 0, http.StatusOK
	s.fireBase = routineAPI(t, &fires, &status)
	writeJSON(s.dir, "read.json", readConfig{Token: "sk-ant-test-0000000000000000"})
	waitingThread(s, "a", now.Add(-26*time.Hour))
	handed := 0
	for i := 0; i < 12; i++ { // a trigger that stays true: every 20 minutes the thread is due again
		clock = clock.Add(20 * time.Minute)
		handed += len(fetchQueue(t, s))
		s.store.Update("a", func(x *Thread) { x.ClaudeHistory = "" })
	}
	if handed != maxReadsPerThread {
		t.Fatalf("the thread was handed out %d times, the cap is %d", handed, maxReadsPerThread)
	}
	clock = clock.Add(time.Hour)
	before := fires
	s.fireIfWaiting(clock)
	if fires != before {
		t.Fatal("the routine was started for a thread that won't be handed out")
	}
	if v := s.BudgetView(); v.Held != 1 || v.Pill() == "" {
		t.Fatalf("the Claude menu should say a thread is held: %+v", v)
	}
	// New mail: read at once, cap or no cap.
	s.store.Update("a", func(x *Thread) { x.LastAt, x.HistoryID = clock.Add(-5*time.Minute), "3" })
	s.mu.Lock()
	s.excerpts["a"] = cached{"3", "<thread id=\"a\">...</thread>\n"}
	s.mu.Unlock()
	if len(fetchQueue(t, s)) != 1 {
		t.Fatal("new mail in the thread must be read")
	}
}

// Marek's rule: "an answer that never settles plus a restart every few
// minutes" must not start the routine more than maxSelfStarts times a day.
// The hourly run still gets the queue, and the page says the limit is reached.
func TestDailyCapOnSelfStarts(t *testing.T) {
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	fires, status := 0, http.StatusOK
	base := routineAPI(t, &fires, &status)
	var s *Server
	for i := 0; i < 24*10; i++ { // every 6 minutes: a restart, and fresh mail that no run settles
		at := day.Add(time.Duration(i) * 6 * time.Minute)
		var err error
		s, err = testNew(t, Config{Base: "/snap", DataDir: dir, AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TeamDomains: team, TZ: "Europe/London"})
		if err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return at }
		s.fireBase = base
		if i == 0 {
			writeJSON(s.dir, "read.json", readConfig{Token: "sk-ant-test-0000000000000000"})
		}
		fresh := Thread{ID: fmt.Sprintf("f%d", i), Subject: "Hello", HistoryID: "2", LastAt: at.Add(-3 * time.Minute), LastFrom: "Jane", Waiting: "you", AnalyzedBy: "rules", AnalyzedHistory: "2"}
		s.store.Update(fresh.ID, func(x *Thread) { *x = fresh })
		for _, th := range s.store.All() { // (excerpts are memory only: a restart fills them again)
			s.excerpts[th.ID] = cached{th.HistoryID, "<thread>...</thread>\n"}
		}
		s.fireIfWaiting(at)
	}
	if fires != maxSelfStarts {
		t.Fatalf("%d self-starts in one day, the cap is %d", fires, maxSelfStarts)
	}
	rec := call(t, s.Handler(), "GET", "/", "pw", "")
	if !strings.Contains(rec.Body.String(), `<span class="phase bad"`) || !strings.Contains(rec.Body.String(), "Routine limit reached today") {
		t.Fatal("the page should show the limit pill")
	}
	if len(fetchQueue(t, s)) == 0 {
		t.Fatal("the hourly run must still get the queue")
	}
}

// A refused start (429, 401, 5xx) is not repeated every five minutes.
func TestRefusedSelfStartBacksOff(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusServiceUnavailable} {
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		s := newTestServer(t, now)
		clock := now
		s.now = func() time.Time { return clock }
		fires, status := 0, code
		s.fireBase = routineAPI(t, &fires, &status)
		writeJSON(s.dir, "read.json", readConfig{Token: "sk-ant-test-0000000000000000"})
		for i := 0; i < 12; i++ { // fresh mail every 6 minutes for over an hour
			fresh := Thread{ID: fmt.Sprintf("f%d", i), Subject: "Hello", HistoryID: "2", LastAt: clock.Add(-3 * time.Minute), LastFrom: "Jane", Waiting: "you", AnalyzedBy: "rules", AnalyzedHistory: "2"}
			s.store.Update(fresh.ID, func(x *Thread) { *x = fresh })
			s.excerpts[fresh.ID] = cached{"2", "<thread>...</thread>\n"}
			s.fireIfWaiting(clock)
			clock = clock.Add(6 * time.Minute)
		}
		// 5, 10, 20, 40 minutes apart: starts at 0, 6, 18, 42 minutes.
		if fires != 4 {
			t.Fatalf("status %d: %d starts against a refusing API in 72 minutes, want 4", code, fires)
		}
		if v := s.BudgetView(); !v.Refused || v.RefusedStatus != code {
			t.Fatalf("status %d: the budget should know the refusal: %+v", code, v)
		}
	}
}
