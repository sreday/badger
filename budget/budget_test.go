package budget

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func open(t *testing.T, path string, c *clock) *Store {
	t.Helper()
	s := Open(path, "Test")
	s.SetClock(c.now)
	return s
}

// The server restarts many times a day: a new store on the same file must
// carry on counting, not start a fresh budget.
func TestRestartKeepsTheCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "budget.json")
	c := &clock{time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	s := open(t, path, c)
	for i := 0; i < 3; i++ {
		if !s.Start(c.t, 3, "q1") {
			t.Fatalf("start %d refused", i+1)
		}
	}
	s.Record("call-1", "call-1", "call-2")
	s.Result(429)

	s = open(t, path, c) // the restart
	if why := s.CanStart(3); why != Backoff {
		t.Fatalf("after a restart the refusal must still hold, got %q", why)
	}
	c.t = c.t.Add(10 * time.Minute)
	if why := s.CanStart(3); why != Capped {
		t.Fatalf("after a restart the day's starts must still be used up, got %q", why)
	}
	if s.Start(c.t, 3, "q1") {
		t.Fatal("a fourth start went through after a restart")
	}
	if mark, n, at := s.Last(); mark != "q1" || n != 3 || !at.Equal(c.t.Add(-10*time.Minute)) {
		t.Fatalf("last start lost: %q %d %v", mark, n, at)
	}
	if n, total := s.Count("call-1"); n != 2 || total != 2 {
		t.Fatalf("item counts lost: %d %d", n, total)
	}
	if s.Allow("call-1", 2) || !s.Allow("call-2", 2) {
		t.Fatal("the item limit must hold after a restart")
	}
	v := s.Snapshot(3)
	if !v.Limit || v.Today.Starts != 3 || v.Today.Refused != 1 || v.Held != 1 || v.Pill() == "" {
		t.Fatalf("snapshot: %+v", v)
	}
}

func TestDaysAreUTCAndItemsRoll(t *testing.T) {
	c := &clock{time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)}
	s := open(t, filepath.Join(t.TempDir(), "budget.json"), c)
	s.Start(c.t, 1, "")
	s.Record("x")
	if s.Start(c.t, 1, "") {
		t.Fatal("second start on the same day")
	}
	c.t = c.t.Add(time.Hour) // past midnight UTC
	if !s.Start(c.t, 1, "") {
		t.Fatal("a new UTC day is a new budget")
	}
	if s.Allow("x", 1) {
		t.Fatal("an item's limit is 24 hours, not the calendar day")
	}
	c.t = c.t.Add(23 * time.Hour)
	if !s.Allow("x", 1) {
		t.Fatal("24 hours on the item is free again")
	}
	if _, total := s.Count("x"); total != 1 {
		t.Fatalf("total = %d", total)
	}
	if s.AllowTotal("x", 1) {
		t.Fatal("the total never rolls")
	}
	s.Reset("x")
	if !s.AllowTotal("x", 1) {
		t.Fatal("reset must clear the total")
	}
}

// Refusals double the wait, up to 6 hours; a start that works clears it.
func TestBackoffDoublesAndIsCapped(t *testing.T) {
	c := &clock{time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
	s := open(t, filepath.Join(t.TempDir(), "budget.json"), c)
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute, 320 * time.Minute, 6 * time.Hour, 6 * time.Hour}
	for i, w := range want {
		s.Result([]int{429, 401, 503}[i%3])
		v := s.Snapshot(100)
		if got := v.Until.Sub(c.t); got != w {
			t.Fatalf("refusal %d: wait %s, want %s", i+1, got, w)
		}
		if s.Start(c.t, 100, "") {
			t.Fatalf("refusal %d: a start went through during the back-off", i+1)
		}
		c.t = v.Until
		if s.CanStart(100) != OK {
			t.Fatalf("refusal %d: still held after the wait", i+1)
		}
	}
	s.Result(0) // not reached: neither a refusal nor a success
	s.Result(200)
	s.Result(500)
	if got := s.Snapshot(100).Until.Sub(c.t); got != 5*time.Minute {
		t.Fatalf("after a good start the back-off starts over, got %s", got)
	}
}

func TestSafeAcrossGoroutines(t *testing.T) {
	c := &clock{time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "budget.json")
	s := open(t, path, c)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Start(c.t, 10, "q")
			s.Record("item")
			s.Allow("item", 3)
			s.Snapshot(10)
		}()
	}
	wg.Wait()
	s = open(t, path, c)
	if v := s.Snapshot(10); v.Today.Starts != 10 || v.Today.Handed != 40 {
		t.Fatalf("starts %d (want 10), handed %d (want 40)", v.Today.Starts, v.Today.Handed)
	}
}

// A nil store is a tool without a budget: everything goes, nothing breaks.
func TestNilStore(t *testing.T) {
	var s *Store
	if !s.Start(time.Now(), 1, "q") || s.CanStart(1) != OK || !s.Allow("x", 1) || !s.AllowTotal("x", 1) {
		t.Fatal("a nil store must allow")
	}
	s.Record("x")
	s.Result(429)
	s.Answer(1, 0)
	s.Reset("x")
	s.ClearMark()
	s.ResetLast()
	if s.Snapshot(1).Pill() != "" {
		t.Fatal("a nil store has nothing to show")
	}
}
