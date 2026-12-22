package snort

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEditProgress(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	id := needsCard(t, s, mail, "m60", jobQueued)
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	tk := s.talkByID(id)
	tk.State, tk.Step = tWorking, "headshot"

	if p := s.progressLocked(tk); p == nil || !p.Since.IsZero() || p.Normal != 400 || p.Again {
		t.Fatalf("queued: %+v", p)
	}
	fired := s.now().Add(-2 * time.Minute)
	for _, st := range []string{jobEditing, jobChecking} {
		tk.Shots[0].State, tk.Shots[0].Fired = st, fired
		if p := s.progressLocked(tk); p == nil || !p.Since.Equal(fired) {
			t.Fatalf("%s: %+v", st, p)
		}
	}
	// Two people: the bar follows the later one, and a waiting one before all.
	later := fired.Add(time.Minute)
	tk.Shots = append(tk.Shots, shotJob{State: jobEditing, Fired: later, Tries: 1})
	if p := s.progressLocked(tk); !p.Since.Equal(later) || !p.Again {
		t.Fatalf("duo: %+v", p)
	}
	tk.Shots[0].State = jobQueued
	if p := s.progressLocked(tk); !p.Since.IsZero() {
		t.Fatalf("duo, one waiting: %+v", p)
	}
	tk.Shots[0].State, tk.Shots[1].State = "picked", "raw"
	if p := s.progressLocked(tk); p != nil {
		t.Fatalf("all done: %+v", p)
	}
	tk.State, tk.Shots[0].State = tNeeds, jobEditing
	if p := s.progressLocked(tk); p != nil {
		t.Fatalf("needs you: %+v", p)
	}
}

// The normal time is the median of the newest runs, taken when the check
// picks a headshot, and it is kept with the cards.
func TestNormalRun(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	id := needsCard(t, s, mail, "m61", jobChecking)
	if err := s.usePick(id, 0, 0, "Cy Placeholder", "sreday"); err != nil {
		t.Fatal(err)
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if len(s.sp.st.Runs) != 0 {
		t.Fatalf("a job with no start was timed: %v", s.sp.st.Runs)
	}
	for _, sec := range []int{300, 310, 2000, 320} {
		s.noteRunLocked(&shotJob{Fired: s.now().Add(-time.Duration(sec) * time.Second)})
	}
	if d := s.normalRunLocked(); d != normalRun {
		t.Fatalf("four runs: %v", d)
	}
	s.noteRunLocked(&shotJob{Fired: s.now().Add(-330 * time.Second)})
	if d := s.normalRunLocked(); d < 319*time.Second || d > 321*time.Second {
		t.Fatalf("median: %v", d)
	}
	for i := 0; i < 30; i++ {
		s.noteRunLocked(&shotJob{Fired: s.now().Add(-500 * time.Second)})
	}
	if len(s.sp.st.Runs) != runsKept {
		t.Fatalf("kept %d", len(s.sp.st.Runs))
	}
	b, _ := json.Marshal(s.sp.st)
	var back speakersState
	if json.Unmarshal(b, &back); len(back.Runs) != runsKept {
		t.Fatal("the runs are not saved")
	}
}

func TestRunIsTimedOnPick(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	id := needsCard(t, s, mail, "m62", jobChecking)
	for _, from := range []string{jobChecking, "needs"} { // only the routine's own pick is a run
		s.sp.mu.Lock()
		j := &s.talkByID(id).Shots[0]
		j.State, j.Fired = from, s.now().Add(-6*time.Minute)
		s.sp.mu.Unlock()
		if err := s.usePick(id, 0, 0, "Cy Placeholder", "sreday"); err != nil {
			t.Fatal(err)
		}
		s.sp.mu.Lock()
		n := len(s.sp.st.Runs)
		s.sp.mu.Unlock()
		if n != 1 {
			t.Fatalf("after a pick from %q: %d runs", from, n)
		}
	}
}
