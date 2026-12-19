package snap

import (
	"strconv"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sreday/badger/budget"
)

// Hot (Marek 2026-11-13): "the main purpose (snappy replies to hot threads)
// is not there yet... we need to be able to see the HOT messages within
// minutes of receiving them". Old loose ends and snoozes stay on the relaxed
// cadence; fresh mail gets a fast lane:
//
//   - Snout looks at the last two days of the Primary tab every minute
//     (syncRecent), on top of the full read every 15 minutes.
//   - Fresh mail from a person is ripe for Claude after two minutes, not a
//     day (Thread.Ripe), and goes first in the queue.
//   - When such a thread waits in the queue, Snout starts the reading
//     routine itself through its API trigger (fireIfWaiting), at most once every
//     five minutes. Other threads that wait start it too, ten minutes
//     apart. A queue a start didn't settle is tried again after an hour. Two
//     scheduled runs a day stay as the safety net.
//   - The Hot tab shows at most five threads: someone wrote in the last 7
//     days, the ball is with Mark, and Claude says it needs him. The rest
//     wait in their own tab (marked hot) until there's room on the plate.

const (
	hotWindow    = 7 * 24 * time.Hour
	hotSettle    = 2 * time.Minute
	hotPlateSize = 5
	topBlockSize = 5
	topBlockAge  = 30 * 24 * time.Hour
	fireGap      = 5 * time.Minute  // between two starts of the reading routine for fresh mail
	readGap      = 10 * time.Minute // and for anything else that waits; also how long after a fetch the routine counts as at work
	retryGap     = time.Hour        // before the same queue, which a start didn't settle, is tried again
	fetchGrace   = 3 * time.Minute  // the routine fetched the queue this recently: it's at work

	recentQuery = "newer_than:2d category:primary -in:chats -in:spam -in:trash -in:drafts"
	hotMarker   = "SNAP HOT MAIL"
)

// FreshInbound: someone other than Mark wrote last, within the hot window.
func (t *Thread) FreshInbound(now time.Time) bool {
	if t.Form == "speaker" {
		return false // a Fast Track or Waitlist form: relaxed, it goes to the Speakers tab (forms.go)
	}
	return t.Skip == "" && t.LastFrom != "" && t.LastFrom != "me" && !t.LastAt.IsZero() && now.Sub(t.LastAt) <= hotWindow
}

// Hot: a fresh loose end with the ball in Mark's court. Low stakes stay
// hot too (Marek 2026-12-10: "don't give up on past functionalities, just
// enhance"); byStakes puts them last, so they reach the plate only when
// there is room.
func (t *Thread) Hot(now time.Time) bool {
	return t.ByClaude() && t.Open(now) && t.Waiting == "you" && t.FreshInbound(now)
}

func priorityRank(r Row) int {
	if r.StillListed != "" || r.State == "due" {
		return 0 // a cancelled speaker still on the site, a follow-up that's due
	}
	switch r.Priority {
	case "high":
		return 0
	case "low":
		return 2
	}
	return 1
}

func freshOf(r Row) time.Time {
	if r.Fresh.IsZero() {
		return r.LastAt
	}
	return r.Fresh
}

// byStakes puts the ball in Mark's park first (Marek 2026-11-13: "always
// show ball in your park as prioritary"), then sponsorship ahead of
// everything else (Marek 2026-12-04: "the sponsorship emails always need
// to be top priority"), then sorts high, medium, low; the freshest first
// within each.
func byStakes(rows []Row) {
	mine := func(r Row) int {
		if r.Waiting == "you" {
			return 0
		}
		return 1
	}
	money := func(r Row) int {
		if r.Category == "sponsors" || r.MovedTo == "sponsors" {
			return 0
		}
		return 1
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := mine(rows[i]), mine(rows[j]); a != b {
			return a < b
		}
		if a, b := money(rows[i]), money(rows[j]); a != b {
			return a < b
		}
		if a, b := priorityRank(rows[i]), priorityRank(rows[j]); a != b {
			return a < b
		}
		return freshOf(rows[i]).After(freshOf(rows[j]))
	})
}

// hotPlate splits the hot rows into the five on the plate and the ones
// waiting behind them.
func hotPlate(hot []Row) (plate, waiting []Row) {
	byStakes(hot)
	if len(hot) > hotPlateSize {
		return hot[:hotPlateSize], hot[hotPlateSize:]
	}
	return hot, nil
}

// orderTab orders a tab's active cards (Marek 2026-11-13). The ball in
// Mark's park always comes first: all the threads waiting on him, then the
// rest. Within each of the two: the top five of the last 30 days (highest
// stakes, freshest), then everything else high, medium, low, freshest to
// oldest. One divider: between his and the rest, or, when the tab holds
// only one kind, after the top block.
func orderTab(rows []Row, now time.Time) []Row {
	var mine, others []Row
	for _, r := range rows {
		r.Sep = false
		if r.Waiting == "you" {
			mine = append(mine, r)
		} else {
			others = append(others, r)
		}
	}
	mine, mineCut := topThenRest(mine, now)
	others, othersCut := topThenRest(others, now)
	switch {
	case len(mine) > 0 && len(others) > 0:
		others[0].Sep = true
	case mineCut > 0 && mineCut < len(mine):
		mine[mineCut].Sep = true
	case othersCut > 0 && othersCut < len(others):
		others[othersCut].Sep = true
	}
	return append(mine, others...)
}

// topThenRest: the top block first, then the rest by stakes; cut is where
// the rest begins.
func topThenRest(rows []Row, now time.Time) (out []Row, cut int) {
	byStakes(rows)
	var top, rest []Row
	for _, r := range rows {
		recent := now.Sub(freshOf(r)) <= topBlockAge || r.StillListed != "" || r.State == "due"
		if recent && len(top) < topBlockSize {
			top = append(top, r)
		} else {
			rest = append(rest, r)
		}
	}
	return append(top, rest...), len(top)
}

// --- The fast lane -----------------------------------------------------------

// syncRecent is the minute's look at the newest mail: only threads that
// moved are read, nothing is pruned, and no run is logged.
func (s *Server) syncRecent(ctx context.Context) {
	if !s.syncMu.TryLock() {
		return // the full read is at it
	}
	defer s.syncMu.Unlock()
	if email, _ := s.google.Connected(); email == "" {
		return
	}
	now := s.now()
	refs, err := s.gmail.List(recentQuery)
	if err != nil {
		log.Printf("Snap: fast lane: %v", err)
		return
	}
	doms := s.sponsorDomains(now)
	changed, replied, err := s.readChanged(ctx, refs, now, doms)
	if err != nil {
		log.Printf("Snap: fast lane: %v", err)
	}
	if changed > 0 {
		for _, id := range replied {
			s.updateTopic(id, reopen)
		}
		s.markRelated()
		if err := s.fillQueue(now, doms); err != nil {
			log.Printf("Snap: fast lane: %v", err)
		}
	}
	s.fireIfWaiting(now)
	s.checkSends() // a draft that just went out is known within the minute (Snoop asks, through the bridge)
	s.pumpDrafts() // queued drafts get a slot as soon as one is free
}

// waiting counts the threads waiting for Claude right now: all of them, the
// fresh ones among them, and a mark of exactly which queue that is.
func (s *Server) waiting(now time.Time) (all, hot int, mark string) {
	threads := s.store.All()
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for _, t := range threads {
		if c, ok := s.excerpts[t.ID]; ok && c.history == t.HistoryID && t.Queued(now) && s.mayRead(t) {
			keys = append(keys, t.ID+"@"+strconv.FormatInt(t.LastAt.Unix(), 10)) // last message, not history id: Mark opening a thread isn't a new queue
			if t.FreshInbound(now) {
				hot++
			}
		}
	}
	sort.Strings(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return len(keys), hot, hex.EncodeToString(sum[:8])
}

// readConfig is the reading routine's API trigger: from the env, or pasted
// once into the Claude menu (data/snap/read.json).
type readConfig struct {
	Routine string `json:"routine"`
	Token   string `json:"token"`
}

const readRoutineDefault = "trig_013ao9x811n225gTGP8KSw5M" // "Snap", the reading routine

func (s *Server) readCfg() readConfig {
	c := readConfig{Routine: os.Getenv("SNAP_READ_ROUTINE"), Token: os.Getenv("SNAP_READ_TOKEN")}
	var f readConfig
	if data, err := os.ReadFile(filepath.Join(s.dir, "read.json")); err == nil {
		json.Unmarshal(data, &f)
	}
	if f.Routine != "" {
		c.Routine = f.Routine
	}
	if f.Token != "" {
		c.Token = f.Token
	}
	if c.Routine == "" {
		c.Routine = readRoutineDefault
	}
	return c
}

// CanFire: Snout can start the reading routine itself.
func (s *Server) CanFire() bool { return s.readCfg().Token != "" }

// handleReadToken: POST /admin/read-token stores the reading routine's API token.
func (s *Server) handleReadToken(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.FormValue("token"))
	if len(tok) < 20 || strings.ContainsAny(tok, " \n\t") {
		http.Error(w, "That doesn't look like a routine token", http.StatusBadRequest)
		return
	}
	c := s.readCfg()
	c.Token = tok
	if rt := strings.TrimSpace(r.FormValue("routine")); strings.HasPrefix(rt, "trig_") {
		c.Routine = rt
	}
	writeJSON(s.dir, "read.json", c)
	s.budget().ResetLast() // a new token: the queue is tried again, and the refusal is forgotten
	back(w, r)
}

// The routine budget (package budget; kept in data/snap/budget.json, so a
// restart doesn't hand out a new one). The routine's own scheduled runs are not
// limited: they read what waits.
const (
	maxSelfStarts     = 60 // times a UTC day Snout starts the reading routine itself
	maxReadsPerThread = 3  // times one thread is handed out in 24 hours without new mail in it
	maxHotFires       = 3  // starts in a row for the same queue with fresh mail in it
)

// budget is Snap's routine budget, on Snap's clock.
func (s *Server) budget() *budget.Store {
	s.budOnce.Do(func() {
		s.bud = budget.Open(filepath.Join(s.dir, "budget.json"), "Snap")
		s.bud.SetClock(func() time.Time { return s.now() })
	})
	return s.bud
}

// BudgetView is the routine budget for the Claude menu's pill.
func (s *Server) BudgetView() budget.View { return s.budget().Snapshot(maxSelfStarts) }

// readKey names one thread as it stands for the budget: the thread and its
// last message. New mail is a new read; the same mail read again and again
// (a re-queue by a call, by related threads, by a dropped answer) is what
// the limit is for.
func readKey(t Thread) string {
	return "read:" + t.ID + "@" + strconv.FormatInt(t.LastAt.Unix(), 10)
}

// mayRead: the thread hasn't been handed out maxReadsPerThread times in the
// last 24 hours as it stands. One that has waits: it is not in the queue and
// starts nothing, until the day is over or new mail arrives in it.
func (s *Server) mayRead(t Thread) bool { return s.budget().Allow(readKey(t), maxReadsPerThread) }

// handedOut counts a hand-out of the queue against each thread in it.
func (s *Server) handedOut(items []QueueItem, remaining int) {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if t, ok := s.store.Get(it.ID); ok {
			keys = append(keys, readKey(t))
		}
	}
	s.budget().Record(keys...)
	s.budget().HandedOut(len(keys), remaining)
}

// fireStatus is the HTTP status behind a failed start (fireTrigger words
// it): 0 when the API wasn't reached.
func fireStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case err == errBadToken:
		return http.StatusUnauthorized
	case strings.Contains(err.Error(), "hourly limit"):
		return http.StatusTooManyRequests
	}
	status := 0
	fmt.Sscanf(err.Error(), "starting Claude: %d", &status)
	return status
}

// fireIfWaiting starts the reading routine when the queue has work (Marek
// 2026-11-17: most hourly runs found it empty, so the schedule is only the
// safety net). Fresh mail keeps its fast lane: a start every five minutes
// while it waits, maxHotFires times. Anything else starts the routine once.
// When that changes nothing (the start failed, or the run couldn't settle a
// thread), the same queue is tried again an hour later (retryGap), not fired
// at all day: since 2026-12-19 the schedule runs only twice a day (its hourly
// runs mostly found an empty queue), so the retry is Snout's own. All of it within the day's budget (maxSelfStarts), not
// while the routine API's last refusal holds, and remembered on disk: a
// restart is not a reason to start the routine again.
func (s *Server) fireIfWaiting(now time.Time) {
	bud := s.budget()
	all, hot, mark := s.waiting(now)
	if all == 0 {
		bud.ClearMark()
		return
	}
	c := s.readCfg()
	if c.Token == "" {
		return // the scheduled run reads it
	}
	gap, grace := fireGap, fetchGrace
	if hot == 0 {
		gap, grace = readGap, readGap
	}
	firedFor, firedN, lastFire := bud.Last()
	s.mu.Lock()
	// Fresh mail fires every few minutes until read, but a queue the runs
	// can't settle (an answer dropped, a run that dies) stops after
	// maxHotFires starts and is tried again an hour later, like the rest.
	same := mark == firedFor
	busy := now.Sub(lastFire) < gap || now.Sub(s.claude.LastFetch) < grace || (same && (hot == 0 || firedN >= maxHotFires) && now.Sub(lastFire) < retryGap)
	s.mu.Unlock()
	if busy || !bud.Start(now, maxSelfStarts, mark) {
		return
	}
	text := fmt.Sprintf("%s\n\n%d fresh thread(s) just arrived in Mark's inbox and wait in Snap's queue. Read the queue now and answer it, exactly as your prompt says for a scheduled run.", hotMarker, hot)
	if hot == 0 {
		text = fmt.Sprintf("%s\n\nNo fresh mail this time: %d thread(s) wait in Snap's queue. Read the queue now and answer it, exactly as your prompt says for a scheduled run.", hotMarker, all)
	}
	err := s.fireTrigger(c.Routine, c.Token, text)
	bud.Result(fireStatus(err))
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		log.Printf("Snap: starting Claude for %d waiting (%d fresh): %v", all, hot, err)
		s.claude.LastProblem = "Couldn't start Claude for the queue: " + err.Error()
		if err == errBadToken {
			s.claude.LastProblem = "The reading routine's token is wrong or was regenerated: paste the new one below."
		}
	} else {
		log.Printf("Snap: started Claude: %d waiting (%d fresh)", all, hot)
		s.claude.Fires++
		s.claude.LastFire = now
	}
	s.saveClaudeLocked()
}
