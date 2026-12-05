package snoop

import (
	"fmt"
	"log"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// What the extension tells Snoop about itself, and what Snoop says about
// how much it captures (2026-12-04). Until then the extension had found no
// captions in any call and nothing on a page said so: a missed call read
// "waiting" or "no transcript", the same failed report was stored again
// every 30 seconds, and there was no count anywhere.

// extNoCaptions is what a call the extension sat in without captions says.
const extNoCaptions = "the extension found no captions"

var (
	diagKey      = regexp.MustCompile(`^[a-z_]{1,32}$`)
	extVersionRe = regexp.MustCompile(`^[0-9]{1,4}(\.[0-9]{1,4}){0,3}$`)
)

// cleanDiag keeps the extension's diagnostics to what they are meant to be:
// counts under fixed names (which of the page elements it looks for were
// found). Anything that could carry text from a call is dropped.
func cleanDiag(in map[string]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := map[string]int{}
	for k, v := range in {
		if diagKey.MatchString(k) && len(out) < 40 {
			out[k] = max(0, min(v, 1_000_000))
		}
	}
	return out
}

// diagText is the diagnostics on one line, names in order.
func diagText(d map[string]int) string {
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s=%d", k, d[k])
	}
	return b.String()
}

// ExtDiagText is for the call's page.
func (c Call) ExtDiagText() string { return diagText(c.ExtDiag) } // a value method: the page's template holds the call by value

// extChanges says whether a post from the extension would change the call.
// A post that changes nothing is not stored: the call's file is not
// rewritten and its "last heard from the extension" does not move.
func extChanges(c *Call, req *ingestReq, diag map[string]int, version string) bool {
	if c.ExtLastAt.IsZero() {
		return true // the first word from the extension about this call
	}
	if len(mergeLines(append([]Line(nil), c.ExtLines...), req.Lines)) != len(c.ExtLines) {
		return true
	}
	if req.Notes != nil {
		n := *req.Notes
		n.By = "Chrome on-device AI"
		if c.ExtNotes == nil || !reflect.DeepEqual(*c.ExtNotes, n) {
			return true
		}
	}
	if req.Ended && !c.ExtEnded {
		return true
	}
	if req.Problem != "" && truncate(req.Problem, 200) != c.ExtProblem {
		return true
	}
	if req.Problem == "" && len(req.Lines) > 0 && c.ExtProblem != "" {
		return true
	}
	if diag != nil && !reflect.DeepEqual(diag, c.ExtDiag) {
		return true
	}
	return version != "" && version != c.ExtVersion
}

var (
	extLogMu sync.Mutex
	extLog   = map[string]string{} // data dir + call id -> the last thing logged about it
)

// logExt writes one line about a call's extension state, and not again
// until the state is another one: one line per call, not one per post.
func (s *Server) logExt(id, state, line string) {
	extLogMu.Lock()
	defer extLogMu.Unlock()
	key := s.cfg.DataDir + "\x00" + id
	if extLog[key] == state {
		return
	}
	if len(extLog) > 5000 {
		extLog = map[string]string{}
	}
	extLog[key] = state
	log.Print(line)
}

// --- "N of M calls captured" ---------------------------------------------------

const captureWindow = 14 * 24 * time.Hour

// Capture counts the calls of the last 14 days that were there to be
// captured, and how many were.
type Capture struct {
	Total    int // calls that should have left words or notes
	Captured int // calls that did
	// Calls hosted by someone else with nothing captured: only the
	// extension can capture those.
	MissedOthers int
	// Of those, the calls the extension sat in and found no captions.
	NoCaptions int
}

func (s *Server) capture(now time.Time) Capture {
	var k Capture
	for _, c := range s.store.All() {
		if c.End.After(now) || now.Sub(c.End) > captureWindow || c.Cancelled || c.DeadEnd {
			continue
		}
		got := len(c.Lines()) > 0 || c.Notes() != nil
		switch {
		case got:
		case c.Declined || c.OthersDeclined:
			continue // called off
		case c.EventID == "":
			continue // a Meet opened for a moment: nothing was said
		case c.Owned && c.ConferenceID == "" && c.ExtLastAt.IsZero():
			continue // Mark's own Meet and nobody joined: nothing to capture
		}
		k.Total++
		switch {
		case got:
			k.Captured++
		case !c.Owned:
			k.MissedOthers++
			if c.ExtProblem != "" {
				k.NoCaptions++
			}
		}
	}
	return k
}
