package snitch

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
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
	clip    []*Task             // what was copied in test mode: never pasted on the real board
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
	c.bins = append([]Binned(nil), st.bins...)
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
	realSt, realLearned, realClip := s.st, s.learned, s.clip
	s.st, s.learned, s.clip, s.testing = sh.st, sh.learned, sh.clip, true
	return func() {
		sh.learned, sh.clip = s.learned, s.clip
		s.st, s.learned, s.clip, s.testing = realSt, realLearned, realClip, false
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

// The sandbox log: what was tried in test mode and what came back, one
// line each, so a bug met while playing can be traced afterwards. It is
// the one thing test mode keeps.

type testEntry struct {
	T      time.Time
	Action string
	Form   map[string]string `json:",omitempty"`
	Code   int               `json:",omitempty"`
	Msg    string            `json:",omitempty"`
}

func (s *Server) testLogPath() string { return filepath.Join(s.dir, "log", "sandbox.jsonl") }

func (s *Server) testLog(e testEntry) {
	data, _ := json.Marshal(e)
	f, err := os.OpenFile(s.testLogPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(data, '\n'))
	f.Close()
}

// recorder keeps what an action answered, for the sandbox log.
type recorder struct {
	http.ResponseWriter
	code int
	msg  []byte
}

func (rc *recorder) WriteHeader(code int) {
	rc.code = code
	rc.ResponseWriter.WriteHeader(code)
}

func (rc *recorder) Write(b []byte) (int, error) {
	if rc.code == 0 {
		rc.code = http.StatusOK
	}
	if rc.code >= 400 && len(rc.msg) < 300 {
		rc.msg = append(rc.msg, b...)
	}
	return rc.ResponseWriter.Write(b)
}

// logAction records one test-mode action once it has answered.
func (s *Server) logAction(r *http.Request, action string, rc *recorder, now time.Time) {
	form := map[string]string{}
	for k, v := range r.Form {
		if k == "token" || k == "routine" || len(v) == 0 {
			continue // never a secret in the log
		}
		val := v[0]
		if len(val) > 200 {
			val = val[:200]
		}
		form[k] = val
	}
	msg := strings.TrimSpace(string(rc.msg))
	s.testLog(testEntry{T: now, Action: action, Form: form, Code: rc.code, Msg: msg})
	// The same line in the normal log of the person whose board it was
	// tried on, tagged as test (Marek 2026-11-29).
	if p, ok := s.st.person(form["p"]); ok {
		var kv []string
		for k, v := range form {
			if k != "p" && k != "w" {
				kv = append(kv, k+"="+v)
			}
		}
		sort.Strings(kv)
		note := strings.Join(kv, " ")
		if rc.code >= 400 {
			note = strings.TrimSpace(note + fmt.Sprintf(" -> refused (%d): %s", rc.code, msg))
		}
		s.st.writeLog(p.ID, Entry{T: now, Kind: "test", Name: action, Note: note})
	}
}

// handleTestLog: GET /sandbox.txt, the sandbox log as text, newest last.
func (s *Server) handleTestLog(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	f, err := os.Open(s.testLogPath())
	if err != nil {
		rw.Write([]byte("Nothing has been tried in test mode yet.\n"))
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var e testEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		var kv []string
		for k, v := range e.Form {
			kv = append(kv, k+"="+v)
		}
		sort.Strings(kv)
		line := e.T.In(s.tz).Format("Mon 2 Jan 15:04:05") + "  " + e.Action
		if e.Code != 0 {
			line += fmt.Sprintf("  -> %d", e.Code)
		}
		if e.Msg != "" {
			line += " " + e.Msg
		}
		if len(kv) > 0 {
			line += "  [" + strings.Join(kv, " ") + "]"
		}
		rw.Write([]byte(line + "\n"))
	}
}
