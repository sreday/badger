package web

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Life is the server's stop switch. A restart used to cut every background
// loop mid-step (215 restarts in two weeks, postmortem 2026-12-04). Now a
// loop asks before each step and rests through Sleep; when the server is
// asked to stop, no new step starts and the ones in flight get a moment to
// finish (snout waits for them before it closes the door).
//
// A loop whose step saves something looks like this:
//
//	for web.JobStart("snap: mail read") {
//		step()
//		web.JobDone("snap: mail read")
//		if !web.Sleep(time.Minute) {
//			return
//		}
//	}
//
// A loop that only re-reads something (an events list, a guest list) uses
// Sleep alone: it ends between steps, and a stop does not wait for a read
// that can simply be done again. A waited step must be short (seconds):
// a long one holds every restart for the full limit, and the stop log
// names it (tool and step, nothing else).
type Life struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	stopped bool
	jobs    sync.WaitGroup
	names   map[string]int // the steps in flight, by name
}

func NewLife() *Life {
	l := &Life{}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	return l
}

// Main is the running server's Life; tests make their own.
var Main = NewLife()

// Context is cancelled when the server is asked to stop.
func (l *Life) Context() context.Context { return l.ctx }

// JobStart joins the jobs the server waits for when it stops. False: the
// server is stopping, do not start (and do not call JobDone). The name is
// "tool: step" and goes to the log when a stop has to wait for it: no
// private data in it.
func (l *Life) JobStart(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return false
	}
	l.jobs.Add(1)
	if l.names == nil {
		l.names = map[string]int{}
	}
	l.names[name]++
	return true
}

// JobDone ends what a true JobStart with the same name began.
func (l *Life) JobDone(name string) {
	l.mu.Lock()
	if l.names[name]--; l.names[name] <= 0 {
		delete(l.names, name)
	}
	l.mu.Unlock()
	l.jobs.Done()
}

// Running names the steps in flight, sorted, for the stop log.
func (l *Life) Running() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.names))
	for name, n := range l.names {
		if n > 1 {
			name += " x" + strconv.Itoa(n)
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Sleep rests for d. False: the server is stopping, the loop should end.
func (l *Life) Sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-l.ctx.Done():
		return false
	}
}

// Stop: no new jobs from now on, Context is cancelled, Sleep returns.
func (l *Life) Stop() {
	l.mu.Lock()
	l.stopped = true
	l.mu.Unlock()
	l.cancel()
}

// Wait gives the jobs in flight up to limit to finish. False: some did not.
func (l *Life) Wait(limit time.Duration) bool {
	done := make(chan struct{})
	go func() { l.jobs.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// The running server's Life, for the tools' loops.
func Context() context.Context   { return Main.Context() }
func JobStart(name string) bool  { return Main.JobStart(name) }
func JobDone(name string)        { Main.JobDone(name) }
func Sleep(d time.Duration) bool { return Main.Sleep(d) }

// TryLocker is a sync.Mutex or sync.RWMutex.
type TryLocker interface {
	TryLock() bool
	Unlock()
}

// LockFree takes and gives back each lock, trying until ctx ends. An error
// means a lock stayed held the whole time: whatever holds it is stuck (or
// very slow), and so is every page that needs it. The health page asks
// each tool this (snout/health.go).
func LockFree(ctx context.Context, locks ...TryLocker) error {
	for _, m := range locks {
		for !m.TryLock() {
			select {
			case <-ctx.Done():
				return errLockHeld
			case <-time.After(10 * time.Millisecond):
			}
		}
		m.Unlock()
	}
	return nil
}

var errLockHeld = lockHeld{}

type lockHeld struct{}

func (lockHeld) Error() string { return "its lock stayed held" }
