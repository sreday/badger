package picjob

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	Register("test.echo", func(raw json.RawMessage) (any, error) {
		var s string
		json.Unmarshal(raw, &s)
		return "got " + s, nil
	})
	Register("test.no", func(json.RawMessage) (any, error) { return nil, errors.New("not a picture") })
	Register("test.sleep", func(json.RawMessage) (any, error) { time.Sleep(time.Minute); return nil, nil })
	Register("test.hog", func(json.RawMessage) (any, error) {
		var keep [][]byte
		for i := 0; i < 400; i++ { // up to 1.6 GB, touched page by page
			b := make([]byte, 4<<20)
			for j := 0; j < len(b); j += 4096 {
				b[j] = 1
			}
			keep = append(keep, b)
			time.Sleep(2 * time.Millisecond)
		}
		return len(keep), nil
	})
	Register("test.alone", func(raw json.RawMessage) (any, error) {
		var lock string
		json.Unmarshal(raw, &lock)
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, errors.New("another worker is running")
		}
		f.Close()
		time.Sleep(60 * time.Millisecond)
		return nil, os.Remove(lock)
	})
	MaybeWorker()
	os.Setenv("BADGER_PICTURE_SCOPE", "off")
	os.Exit(m.Run())
}

func testRunner(t *testing.T) (*Runner, *time.Time) {
	clock := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	return &Runner{Dir: t.TempDir(), Now: func() time.Time { return clock }}, &clock
}

func TestAJobRunsInAChild(t *testing.T) {
	r, _ := testRunner(t)
	var out string
	if err := r.Run("k", "test.echo", "hello", &out); err != nil || out != "got hello" {
		t.Fatalf("%q %v", out, err)
	}
	if r.Runs() != 1 {
		t.Fatalf("runs %d", r.Runs())
	}
	if m := r.Mark("k"); m.Crashes != 0 || m.Running {
		t.Fatalf("a good job left a mark: %+v", m)
	}
	if left, _ := os.ReadDir(filepath.Join(r.Dir, "jobs")); len(left) != 0 {
		t.Fatalf("%d job folders left behind", len(left))
	}
	// An op that says no is an answer, not a failure of the worker.
	var op *OpError
	if err := r.Run("k", "test.no", nil, nil); !errors.As(err, &op) || op.Msg != "not a picture" {
		t.Fatalf("%v", err)
	}
	if r.Wait("k") != 0 || r.Parked("k") {
		t.Fatal("an op's no was counted as a failure")
	}
}

// However many ask at once, one worker runs at a time.
func TestOneWorkerAtATime(t *testing.T) {
	r, _ := testRunner(t)
	lock := filepath.Join(t.TempDir(), "busy")
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { errs <- r.Run("", "test.alone", lock, nil) }()
	}
	for i := 0; i < 4; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if r.Runs() != 4 {
		t.Fatalf("runs %d", r.Runs())
	}
}

// One failure: the job waits, then gets one more try. Two: parked, and
// nothing runs it again until Clear.
func TestAKilledWorkerIsRetriedOnceAfterTheWaitThenParked(t *testing.T) {
	r, clock := testRunner(t)
	r.OnStart = func(p *os.Process) { p.Kill() }
	var crash *Crash
	if err := r.Run("k", "test.echo", "x", nil); !errors.As(err, &crash) || crash.Final || !strings.Contains(crash.Reason, "killed") {
		t.Fatalf("first kill: %v", err)
	}
	if err := r.Run("k", "test.echo", "x", nil); err != ErrBlocked || r.Runs() != 1 {
		t.Fatalf("it ran again inside the wait: %v, %d runs", err, r.Runs())
	}
	if err := r.Run("other", "test.echo", "x", nil); !errors.As(err, &crash) {
		t.Fatalf("another job must run (and here be killed too): %v", err)
	}
	*clock = clock.Add(r.cooldown() + time.Second)
	if err := r.Run("k", "test.echo", "x", nil); !errors.As(err, &crash) || !crash.Final {
		t.Fatalf("second kill: %v", err)
	}
	*clock = clock.Add(100 * time.Hour)
	if err := r.Run("k", "test.echo", "x", nil); err != ErrBlocked || !r.Parked("k") {
		t.Fatalf("a parked job ran: %v", err)
	}
	// The marks are on disk: a new server knows them.
	again := &Runner{Dir: r.Dir, Now: r.Now}
	if !again.Parked("k") || again.Run("k", "test.echo", "x", nil) != ErrBlocked || again.Runs() != 0 {
		t.Fatal("the park did not survive a restart")
	}
	again.Clear("k")
	var out string
	if err := again.Run("k", "test.echo", "x", &out); err != nil || out != "got x" {
		t.Fatalf("after Clear: %v", err)
	}
}

// A job that was running when the server stopped waits after the start. It
// counts as a failure unless the worker noted that the server went away.
func TestAJobCutShortByARestartWaits(t *testing.T) {
	for _, deploy := range []bool{false, true} {
		dir := t.TempDir()
		job := filepath.Join(dir, "jobs", "abc")
		os.MkdirAll(job, 0o700)
		if deploy {
			os.WriteFile(filepath.Join(job, "stopped"), []byte("the server went away\n"), 0o600)
		}
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		writeJSON(filepath.Join(dir, "marks.json"), map[string]*Mark{"k": {Running: true, Job: job, At: now}})
		r := &Runner{Dir: dir, Now: func() time.Time { return now }}
		if err := r.Run("k", "test.echo", "x", nil); err != ErrBlocked || r.Runs() != 0 {
			t.Fatalf("deploy %v: it ran right after the start: %v", deploy, err)
		}
		want := 1
		if deploy {
			want = 0
		}
		if m := r.Mark("k"); m.Crashes != want || m.Running || r.Wait("k") != r.cooldown() {
			t.Fatalf("deploy %v: %+v", deploy, m)
		}
		if _, err := os.Stat(job); err == nil {
			t.Fatalf("deploy %v: the old job folder is still there", deploy)
		}
	}
}

// The worker notes it when the server tells it to stop (a deploy).
func TestAStoppedWorkerLeavesANote(t *testing.T) {
	r, _ := testRunner(t)
	var noted bool
	r.OnStart = func(p *os.Process) {
		for i := 0; i < 200; i++ { // until the worker is up
			if left, _ := filepath.Glob(filepath.Join(r.Dir, "jobs", "*", "started")); len(left) == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		p.Signal(os.Interrupt)
		for i := 0; i < 200 && !noted; i++ {
			left, _ := filepath.Glob(filepath.Join(r.Dir, "jobs", "*", "stopped"))
			noted = len(left) == 1
			time.Sleep(10 * time.Millisecond)
		}
	}
	var crash *Crash
	if err := r.Run("k", "test.sleep", nil, nil); !errors.As(err, &crash) || !noted {
		t.Fatalf("noted %v, %v", noted, err)
	}
}

func TestAJobThatTakesTooLongIsStopped(t *testing.T) {
	r, _ := testRunner(t)
	r.Timeout = 300 * time.Millisecond
	var crash *Crash
	if err := r.Run("k", "test.sleep", nil, nil); !errors.As(err, &crash) || !strings.Contains(crash.Reason, "longer") {
		t.Fatalf("%v", err)
	}
}

// A worker that eats memory is stopped at its allowance: here by its own
// watchdog (no systemd scope in tests), long before the 1.6 GB it asks for.
func TestAWorkerOverItsMemoryIsStopped(t *testing.T) {
	r, _ := testRunner(t)
	r.Limit = 96 << 20
	var crash *Crash
	err := r.Run("k", "test.hog", nil, nil)
	if !errors.As(err, &crash) || !strings.Contains(crash.Reason, "memory") {
		t.Fatalf("%v", err)
	}
	if p := r.Peak(); p == 0 {
		t.Log("this system does not report a child's peak memory")
	} else if p > 200<<20 {
		t.Fatalf("stopped only at %d MB, the allowance was 96 MB", p>>20)
	}
}

// Where systemd's user manager is there (the server; some CI machines) the
// worker runs in its own scope. This never fails: it logs what happened, so
// the flags can be seen to work wherever the tests run.
func TestScopeWhereThereIsOne(t *testing.T) {
	os.Unsetenv("BADGER_PICTURE_SCOPE")
	defer os.Setenv("BADGER_PICTURE_SCOPE", "off")
	r, _ := testRunner(t)
	r.Timeout = 30 * time.Second
	if !r.scopeHere() {
		t.Skip("no systemd user manager here")
	}
	var in Info
	err := r.Run("", "ping", struct{}{}, &in)
	t.Logf("scope run: err=%v, own cgroup=%v, kernel cap %d MB, fell back=%v", err, in.Cgroup != "" && in.Cgroup != ownCgroup(), in.MemMax>>20, r.noScope)
}

// The server stops while a worker runs: the worker is told at once (the
// stop does not wait for the picture), nothing is counted as a failure, and
// after the next start the job waits instead of running straight away.
func TestAServerStopTellsTheWorkerAndIsNotAFailure(t *testing.T) {
	r, _ := testRunner(t)
	stop := make(chan struct{})
	r.Stop = stop
	r.OnStart = func(*os.Process) {
		go func() { time.Sleep(150 * time.Millisecond); close(stop) }()
	}
	began := time.Now()
	if err := r.Run("k", "test.sleep", nil, nil); err != ErrStopped {
		t.Fatalf("%v", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("the stop waited %s for the worker", took)
	}
	if err := r.Run("k", "test.echo", "x", nil); err != ErrStopped || r.Runs() != 1 {
		t.Fatalf("a job started while the server stops: %v", err)
	}
	again := &Runner{Dir: r.Dir, Now: r.Now}
	if err := again.Run("k", "test.echo", "x", nil); err != ErrBlocked || again.Runs() != 0 {
		t.Fatalf("after the restart it ran straight away: %v", err)
	}
	if m := again.Mark("k"); m.Crashes != 0 || m.Running || again.Wait("k") != again.cooldown() {
		t.Fatalf("after the restart: %+v", m)
	}
}
