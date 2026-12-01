package snort

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A routine run that died mid-edit leaves its job "editing". After 30
// minutes the routine is started again, so the job never sits there for good.
func TestStaleEditRefiresRoutine(t *testing.T) {
	s := testServer(t, newFakeGH())
	fired := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fired++ }))
	defer ts.Close()
	old := routineFireURL
	routineFireURL = ts.URL + "/%s"
	defer func() { routineFireURL = old }()

	s.sp.st.Routine = routineState{Trigger: "trig_test", FireToken: "test"}
	tk := &talk{ID: "t1", State: tWorking, Step: "headshot", Shots: []shotJob{{State: jobEditing, Fired: s.now().Add(-10 * time.Minute)}}}
	s.sp.st.Talks = append(s.sp.st.Talks, tk)

	s.fireRoutineIfNeeded()
	if fired != 0 {
		t.Fatalf("a fresh edit must not start another run, fired %d", fired)
	}
	tk.Shots[0].Fired = s.now().Add(-31 * time.Minute)
	s.fireRoutineIfNeeded()
	if fired != 1 {
		t.Fatalf("a stale edit must start the routine again, fired %d", fired)
	}
}
