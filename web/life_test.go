package web

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLifeStopsLoopsAndWaitsForJobs(t *testing.T) {
	l := NewLife()
	if !l.JobStart("test: step") {
		t.Fatal("a job must start while the server runs")
	}
	finished := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond) // a step in flight
		close(finished)
		l.JobDone("test: step")
	}()
	slept := make(chan bool, 1)
	go func() { slept <- l.Sleep(time.Hour) }()

	l.Stop()
	if l.JobStart("test: late") {
		t.Fatal("a job started after Stop")
	}
	select {
	case ok := <-slept:
		if ok {
			t.Fatal("Sleep said carry on after Stop")
		}
	case <-time.After(time.Second):
		t.Fatal("Sleep did not wake on Stop")
	}
	if l.Context().Err() == nil {
		t.Fatal("Context not cancelled after Stop")
	}
	if !l.Wait(2 * time.Second) {
		t.Fatal("Wait gave up on a job that finishes in 100 ms")
	}
	select {
	case <-finished:
	default:
		t.Fatal("Wait returned before the job in flight finished")
	}
}

func TestLifeWaitGivesUpOnAStuckJob(t *testing.T) {
	l := NewLife()
	l.JobStart("test: stuck") // never done
	l.JobStart("test: stuck")
	l.JobStart("test: quick")
	l.JobDone("test: quick")
	l.Stop()
	if got := l.Running(); len(got) != 1 || got[0] != "test: stuck x2" {
		t.Fatalf("Running = %v, want the stuck step named once with its count", got)
	}
	start := time.Now()
	if l.Wait(50 * time.Millisecond) {
		t.Fatal("Wait said all done with a job still running")
	}
	if time.Since(start) > time.Second {
		t.Fatal("Wait did not keep to its limit")
	}
}

func TestLockFree(t *testing.T) {
	var a, b sync.Mutex
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := LockFree(ctx, &a, &b); err != nil {
		t.Fatalf("free locks: %v", err)
	}
	b.Lock()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if err := LockFree(ctx2, &a, &b); err == nil {
		t.Fatal("a held lock passed")
	}
	// A lock that is only busy for a moment passes.
	go func() { time.Sleep(50 * time.Millisecond); b.Unlock() }()
	ctx3, cancel3 := context.WithTimeout(context.Background(), time.Second)
	defer cancel3()
	if err := LockFree(ctx3, &a, &b); err != nil {
		t.Fatalf("a lock freed after 50 ms: %v", err)
	}
	if !a.TryLock() || !b.TryLock() {
		t.Fatal("LockFree kept a lock")
	}
}
