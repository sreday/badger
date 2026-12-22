package snort

import (
	"sort"
	"time"
)

// The photo's progress bar on a card. A run is timed from the moment the
// routine takes the photo to the moment the check picks a headshot; the bar
// fills over the normal time of a run and then says "Finishing up".

// normalRun is the normal time until Snort has measured enough of its own
// (the median of 37 runs, December 2026, was 6 to 7 minutes).
const normalRun = 400 * time.Second

const (
	runsKept   = 20 // the newest runs the normal time is taken from
	runsNeeded = 5  // fewer than this: normalRun
)

// editProgress is what the page draws the bar from. Only the start is sent,
// not the time gone by: the page redraws its cards when the answer changes.
type editProgress struct {
	Since  time.Time // the routine took the photo then; zero = still waiting for it
	Normal int       // seconds a run normally takes
	Again  bool      // an earlier pair of pictures was not good enough
}

// noteRunLocked keeps how long a run took. The caller holds sp.mu.
func (s *Server) noteRunLocked(j *shotJob) {
	took := int(s.now().Sub(j.Fired).Seconds())
	if j.Fired.IsZero() || took <= 0 {
		return
	}
	runs := append(s.sp.st.Runs, took)
	if len(runs) > runsKept {
		runs = runs[len(runs)-runsKept:]
	}
	s.sp.st.Runs = runs
}

// normalRunLocked: the median of the runs kept, so one that hung for half an
// hour does not stretch the bar. The caller holds sp.mu.
func (s *Server) normalRunLocked() time.Duration {
	if len(s.sp.st.Runs) < runsNeeded {
		return normalRun
	}
	runs := append([]int(nil), s.sp.st.Runs...)
	sort.Ints(runs)
	return time.Duration(runs[len(runs)/2]) * time.Second
}

// progressLocked is the card's bar, nil when no photo is being edited. With
// two people on a card it follows the one that is furthest behind.
func (s *Server) progressLocked(t *talk) *editProgress {
	if !inHeadshot(t) {
		return nil
	}
	var p *editProgress
	for _, j := range t.Shots {
		var since time.Time
		switch j.State {
		case jobQueued:
		case jobEditing, jobChecking:
			since = j.Fired
		default:
			continue
		}
		if p == nil {
			p = &editProgress{Since: since, Normal: int(s.normalRunLocked().Seconds())}
		} else if since.IsZero() || !p.Since.IsZero() && since.After(p.Since) {
			p.Since = since
		}
		p.Again = p.Again || j.Tries > 0
	}
	return p
}
