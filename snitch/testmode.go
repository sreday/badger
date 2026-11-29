package snitch

import (
	"encoding/json"
	"net/http"
)

// Test mode (Marek 2026-11-29): a tick on the board. While it is on,
// everything can be changed, on any day of anyone's week, to try the tool
// out; nothing of it is saved, logged or seen by the workers. Unticking it
// puts everything back.
//
// How: the first request with the tick makes a copy of everything planned
// (the shadow). Requests with the tick work on the copy; the workers'
// pages and the clock keep working on the real thing. A request without
// the tick throws the copy away.

const testCookie = "snitch_test"

type shadowState struct {
	st      *Store
	learned Learned
	reviews map[string]*Review  // week -> the review as changed in test mode
	sums    map[string]*Summary // person/week -> Claude's summary of a test week
}

// clone copies the store deeply; the copy never writes to disk.
func (st *Store) clone() *Store {
	c := &Store{dir: st.dir, people: append([]Person(nil), st.people...), weeks: map[string]*Week{}, mem: map[string]History{}, rates: map[string]float64{}, shadow: true}
	data, _ := json.Marshal(st.weeks)
	json.Unmarshal(data, &c.weeks)
	for _, w := range c.weeks {
		w.spread()
	}
	c.custom = append([]Mission(nil), st.custom...)
	for k, v := range st.rates {
		c.rates[k] = v
	}
	return c
}

func (l Learned) clone() Learned {
	var c Learned
	data, _ := json.Marshal(l)
	json.Unmarshal(data, &c)
	c.init()
	return c
}

// swapTest points the server at the shadow until the returned func is
// called. The caller holds s.mu.
func (s *Server) swapTest() func() {
	if s.shadow == nil {
		s.shadow = &shadowState{st: s.st.clone(), learned: s.learned.clone(), reviews: map[string]*Review{}, sums: map[string]*Summary{}}
	}
	sh := s.shadow
	realSt, realLearned := s.st, s.learned
	s.st, s.learned, s.testing = sh.st, sh.learned, true
	return func() {
		sh.learned = s.learned
		s.st, s.learned, s.testing = realSt, realLearned, false
	}
}

// testMode is called by every admin page and action, with s.mu held: with
// the tick it works on the shadow; without it the shadow is dropped, and
// with it everything tried out.
func (s *Server) testMode(r *http.Request) func() {
	if c, err := r.Cookie(testCookie); err == nil && c.Value == "1" {
		return s.swapTest()
	}
	if s.shadow != nil {
		s.shadow = nil
		keep := s.jobs[:0]
		for _, j := range s.jobs {
			if !j.Test {
				keep = append(keep, j)
			}
		}
		s.jobs = keep
		s.saveJobs()
	}
	return func() {}
}

// forJob points at the shadow for a job asked in test mode. ok is false
// when test mode was left meanwhile: the job has nothing to work on.
func (s *Server) forJob(j *Job) (restore func(), ok bool) {
	if !j.Test {
		return func() {}, true
	}
	if s.shadow == nil {
		return func() {}, false
	}
	return s.swapTest(), true
}

// testSummary: Claude's summary of a week as it stands in test mode.
func (s *Server) testSummary(person, week string) *Summary {
	if !s.testing {
		return nil
	}
	return s.shadow.sums[person+"/"+week]
}
