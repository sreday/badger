package snap

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// testNew is how every test makes a Snap: the server is closed, and its
// background work waited for, before the test's data folder is removed.
// (Cleanups run last in, first out, and the folder's t.TempDir() is always
// called before this, so Close runs first.) On 2026-12-04 a draft-job loop
// that outlived its test was still saving while the folder was deleted.
func testNew(t *testing.T, cfg Config) (*Server, error) {
	t.Helper()
	s, err := New(cfg)
	if err == nil {
		t.Cleanup(s.Close)
	}
	return s, err
}

var rawNew = regexp.MustCompile(`(^|[^A-Za-z.])New\(`)

// No test makes a Snap around testNew: one that did could leave work
// running into the removal of its folder.
func TestEveryTestServerIsClosed(t *testing.T) {
	files, _ := filepath.Glob("*_test.go")
	for _, f := range files {
		if f == "close_test.go" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if rawNew.MatchString(line) {
				t.Errorf("%s:%d makes a server with New: use testNew(t, cfg), which closes it", f, i+1)
			}
		}
	}
}

// Close waits for the draft jobs' loop, and nothing starts after it.
func TestCloseStopsTheLoop(t *testing.T) {
	r := newJobRig(t)
	s := r.server()
	s.draftGap = 1
	r.card(s, "one")
	call(t, s.Handler(), "POST", "/admin/thread/one/draft", "pw", "a=0")
	s.Close()
	s.jobs.mu.Lock()
	looping := s.jobs.looping
	s.jobs.mu.Unlock()
	if looping {
		t.Fatal("the loop was still running after Close")
	}
	s.kickJobs()
	s.jobs.mu.Lock()
	looping = s.jobs.looping
	s.jobs.mu.Unlock()
	if looping {
		t.Fatal("a loop started after Close")
	}
}
