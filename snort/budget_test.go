package snort

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// shotRoutine is the routine API: it counts the starts and answers *status.
func shotRoutine(t *testing.T, s *Server, fires, status *int) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*fires++
		w.WriteHeader(*status)
	}))
	old := routineFireURL
	routineFireURL = ts.URL + "/%s"
	t.Cleanup(func() { routineFireURL = old; ts.Close() })
	s.sp.st.Routine = routineState{Trigger: "trig_test", FireToken: "test"}
}

func shotQueue(t *testing.T, s *Server) []queueJob {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/shots/queue", nil)
	req.Header.Set("Authorization", "Bearer "+s.routineToken())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var q struct {
		Jobs []queueJob `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil {
		t.Fatalf("queue: %v %s", err, rec.Body)
	}
	return q.Jobs
}

// restart is a deploy: a new Server on the same data, at the same moment.
func restart(t *testing.T, s *Server) *Server {
	t.Helper()
	s.sp.mu.Lock()
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	n, err := New(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	n.now = s.now
	return n
}

// A routine that starts but never finishes (a connector missing, a limit
// reached mid-run) left the job in "checking", and the routine was started
// again every four minutes with no end. Now: maxJobFires starts, restarts or
// not, then the card says the pictures need Marek.
func TestStuckCheckStopsBeingFired(t *testing.T) {
	s := testServer(t, newFakeGH())
	fires, status := 0, http.StatusOK
	shotRoutine(t, s, &fires, &status)
	clock := s.now()
	now := func() time.Time { return clock }
	s.now = now
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: "t1", State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}},
		Shots: []shotJob{{State: jobChecking, Creations: 2, Pick: -1, Tries: 0}}})
	for i := 0; i < 60; i++ { // five hours, a deploy every 20 minutes
		clock = clock.Add(5 * time.Minute)
		if i%4 == 3 {
			s = restart(t, s)
			s.now = now
		}
		s.fireRoutineIfNeeded()
	}
	if fires != maxJobFires {
		t.Fatalf("the routine was started %d times for one stuck job, the budget is %d", fires, maxJobFires)
	}
	s.sp.mu.Lock()
	j := s.talkByID("t1").Shots[0]
	s.sp.mu.Unlock()
	if j.State != "needs" || !strings.Contains(j.Reasons, "never finished") {
		t.Fatalf("the job should need Marek, with the reason: %q %q", j.State, j.Reasons)
	}
	s.step("t1")
	s.sp.mu.Lock()
	tk := s.talkByID("t1")
	state, note := tk.State, tk.Note
	s.sp.mu.Unlock()
	if state != tNeeds || note != "The pictures need you." {
		t.Fatalf("the card should say it needs a look: %s %q", state, note)
	}
	// And nothing more is started for it.
	clock = clock.Add(time.Hour)
	s.fireRoutineIfNeeded()
	if fires != maxJobFires {
		t.Fatal("a parked job started the routine")
	}
}

// A job left "editing" was handed out again every 30 minutes, each time a
// new pair of pictures on paid credits. Now: maxJobRounds rounds in total.
func TestStaleEditIsPaidForThreeTimesAtMost(t *testing.T) {
	s := testServer(t, newFakeGH())
	clock := s.now()
	now := func() time.Time { return clock }
	s.now = now
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: "t1", State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobQueued, Pick: -1}}})
	edits := 0
	for i := 0; i < 20; i++ { // ten hours: the routine fetches, makes the pair, then dies
		for _, j := range shotQueue(t, s) {
			if j.Kind == "edit" {
				edits++
			}
		}
		clock = clock.Add(31 * time.Minute)
		if i%3 == 2 {
			s = restart(t, s)
			s.now = now
		}
	}
	if edits != maxJobRounds {
		t.Fatalf("the edit was handed out %d times, the budget is %d image rounds", edits, maxJobRounds)
	}
	s.sp.mu.Lock()
	j := s.talkByID("t1").Shots[0]
	s.sp.mu.Unlock()
	if j.State != "needs" || !strings.Contains(j.Reasons, "edited 3 times") {
		t.Fatalf("the job should need Marek, with the reason: %q %q", j.State, j.Reasons)
	}
	// Try again is Marek's word: the job gets a fresh budget.
	s.sp.mu.Lock()
	s.talkByID("t1").Shots[0].State, s.talkByID("t1").Shots[0].Tries = jobQueued, 0
	s.sp.mu.Unlock()
	if q := shotQueue(t, s); len(q) != 1 || q[0].Kind != "edit" {
		t.Fatalf("after Try again the edit should be handed out: %+v", q)
	}
}

// A check that the routine fetches but never answers is handed out
// maxJobHandouts times in total, not on every fetch for good.
func TestCheckHandedOutSixTimesAtMost(t *testing.T) {
	s := testServer(t, newFakeGH())
	clock := s.now()
	s.now = func() time.Time { return clock }
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: "t1", State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobChecking, Creations: 2, Pick: -1}}})
	handed := 0
	for i := 0; i < 30; i++ {
		handed += len(shotQueue(t, s))
		clock = clock.Add(3 * time.Minute)
	}
	if handed != maxJobHandouts {
		t.Fatalf("the check was handed out %d times, the budget is %d", handed, maxJobHandouts)
	}
}

// The usual path stays inside the budget: three pairs, each edited and
// checked once, are all handed out.
func TestThreePairsFitTheBudget(t *testing.T) {
	s := testServer(t, newFakeGH())
	clock := s.now()
	s.now = func() time.Time { return clock }
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: "t1", State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobQueued, Pick: -1}}})
	for try := 0; try < maxTries; try++ {
		if q := shotQueue(t, s); len(q) != 1 || q[0].Kind != "edit" {
			t.Fatalf("try %d: the edit should be handed out: %+v", try+1, q)
		}
		s.sp.mu.Lock()
		s.talkByID("t1").Shots[0].State, s.talkByID("t1").Shots[0].Creations = jobChecking, 2
		s.sp.mu.Unlock()
		clock = clock.Add(3 * time.Minute)
		if q := shotQueue(t, s); len(q) != 1 || q[0].Kind != "check" {
			t.Fatalf("try %d: the check should be handed out: %+v", try+1, q)
		}
		s.shotFailed("t1", 0, "Both creations have a fault.")
		clock = clock.Add(3 * time.Minute)
	}
	s.sp.mu.Lock()
	j := s.talkByID("t1").Shots[0]
	s.sp.mu.Unlock()
	if j.State != "needs" || j.Reasons != "Both creations have a fault." {
		t.Fatalf("three failed pairs end as before: %q %q", j.State, j.Reasons)
	}
}

// At most maxShotStarts starts a UTC day whatever waits; the page shows the
// pill, the routine's own run still gets the queue, and the next day starts again.
func TestDailyCapOnHeadshotStarts(t *testing.T) {
	s := testServer(t, newFakeGH())
	fires, status := 0, http.StatusOK
	shotRoutine(t, s, &fires, &status)
	clock := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	s.now = now
	for i := 0; i < 280; i++ { // 23 hours, every 5 minutes; a new photo every half hour, and the routine never finishes one
		clock = clock.Add(5 * time.Minute)
		if i%6 == 0 {
			s.sp.mu.Lock()
			s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: fmt.Sprintf("t%d", i), State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobQueued, Pick: -1}}})
			s.sp.mu.Unlock()
		}
		if i%20 == 19 {
			s = restart(t, s)
			s.now = now
		}
		s.fireRoutineIfNeeded()
	}
	if fires != maxShotStarts {
		t.Fatalf("%d starts in one day, the cap is %d", fires, maxShotStarts)
	}
	if pill, why := s.ShotBudgetPill(); pill != "Routine limit reached today" || why == "" {
		t.Fatalf("the page should show the pill: %q %q", pill, why)
	}
	if v := s.speakersData(); v.Limit == "" {
		t.Fatal("the pill is not on the page's data")
	}
	// The routine's own run still gets the jobs that wait, and tomorrow Snort starts it again.
	if len(shotQueue(t, s)) == 0 {
		t.Fatal("the routine's own run must still get work")
	}
	clock = time.Date(2026, 12, 5, 0, 10, 0, 0, time.UTC)
	s.sp.mu.Lock()
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: "tomorrow", State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobQueued, Pick: -1}}})
	s.sp.mu.Unlock()
	s.fireRoutineIfNeeded()
	if fires != maxShotStarts+1 {
		t.Fatal("a new UTC day should allow a start")
	}
}

// A refused start is not repeated every four minutes.
func TestRefusedHeadshotStartBacksOff(t *testing.T) {
	s := testServer(t, newFakeGH())
	fires, status := 0, http.StatusTooManyRequests
	shotRoutine(t, s, &fires, &status)
	clock := s.now()
	s.now = func() time.Time { return clock }
	for i := 0; i < 4; i++ {
		s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: fmt.Sprintf("t%d", i), State: tWorking, Step: "headshot", People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobQueued, Pick: -1}}})
	}
	for i := 0; i < 14; i++ { // 70 minutes
		s.fireRoutineIfNeeded()
		clock = clock.Add(5 * time.Minute)
	}
	// 5, 10, 20, 40 minutes apart: starts at 0, 5, 15 and 35 minutes.
	if fires != 4 {
		t.Fatalf("%d starts against a refusing API in 70 minutes, want 4", fires)
	}
	s.sp.mu.Lock()
	for _, tk := range s.sp.st.Talks {
		if tk.Shots[0].State != jobQueued {
			t.Fatalf("a refused start must not be held against the job: %q", tk.Shots[0].State)
		}
	}
	s.sp.mu.Unlock()
	if _, n := s.shotBudget().Count("fire:t0~0"); n != 0 {
		t.Fatalf("refused starts were counted against the job: %d", n)
	}
	if pill, _ := s.ShotBudgetPill(); pill != "Claude's routine limit reached" {
		t.Fatalf("the page should say so: %q", pill)
	}
}
