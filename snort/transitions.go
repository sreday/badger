package snort

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The transitions log: one JSON line for every change of state of a card or
// of a headshot job, appended to DataDir/snort/transitions.jsonl and kept
// when the card is deleted. Before it, a card that left the tab took its
// whole history along (its folder is removed), and the review of 2026-12-04
// could not say how often a headshot job had failed or needed a person.
//
// A line holds the time, the kind (card or job), an opaque id (a hash, so
// the lines of one card can be put together but say nothing about it), the
// state before and after, and a reason code. No names, no addresses, no
// file names. A card's state is "<state>" or "<state>:<step>"; a job's is
// its own (queued, editing, checking, picked, needs, raw). "new" and "gone"
// are the two ends.
//
// It is written from the one place every change passes: the save of
// speakers.json. Whatever part of Snort changed a state, the line is there.
//
// Read it on the server with e.g.
//
//	sudo jq -r '[.at,.kind,.id,.from,.to,.reason]|@tsv' /opt/badger-scan/data/snort/transitions.jsonl

// transitionsMax: past this size the file becomes transitions.jsonl.1 (the
// one before it is dropped) and a new one starts. About 8,000 lines each.
var transitionsMax int64 = 1 << 20

type transition struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	ID     string    `json:"id"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Reason string    `json:"reason"`
	Tries  int       `json:"tries,omitempty"` // a job's failed tries so far
}

func (s *Server) transitionsPath() string { return filepath.Join(s.dir, "transitions.jsonl") }

// opaque turns a card id (a mail's id, a proposal's number, a test's name)
// into a short hash.
func opaque(id string) string {
	sum := sha256.Sum256([]byte("snort transitions " + id))
	return hex.EncodeToString(sum[:6])
}

func cardState(t *talk) string {
	if t.Step != "" && t.State != tDone && t.State != tSkipped {
		return t.State + ":" + t.Step
	}
	return t.State
}

// statesOf lists every card's and job's state now, by opaque id.
func statesOf(talks []*talk) (map[string]string, map[string]*talk, map[string]int) {
	states, cards, tries := map[string]string{}, map[string]*talk{}, map[string]int{}
	for _, t := range talks {
		id := opaque(t.ID)
		states["card "+id] = cardState(t)
		cards[id] = t
		for i, j := range t.Shots {
			if j.State == "" {
				continue
			}
			k := "job " + id + "~" + strconv.Itoa(i)
			states[k], tries[k] = j.State, j.Tries
			if j.State == jobEditing { // handed out again is a change too: each hand-out makes a new pair
				states[k] += "@" + strconv.FormatInt(j.Fired.Unix(), 10)
			}
		}
	}
	return states, cards, tries
}

// noteTransitionsLocked compares the states with the ones last written down
// and appends a line for each difference. The caller holds sp.mu.
func (s *Server) noteTransitionsLocked() {
	now, cards, tries := statesOf(s.sp.st.Talks)
	if s.sp.last == nil { // the first save of a fresh data folder
		s.sp.last = map[string]string{}
	}
	var lines []transition
	for k, to := range now {
		from, known := s.sp.last[k]
		if known && from == to {
			continue
		}
		if !known {
			from = "new"
		}
		kind, id, _ := strings.Cut(k, " ")
		cid, _, _ := strings.Cut(id, "~")
		from, _, _ = strings.Cut(from, "@")
		to, _, _ = strings.Cut(to, "@")
		tr := transition{Kind: kind, ID: id, From: from, To: to, Tries: tries[k]}
		if kind == "card" {
			tr.Reason = cardReason(cards[cid], from, to)
		} else {
			tr.Reason = jobReason(from, to, tries[k])
		}
		lines = append(lines, tr)
	}
	for k, from := range s.sp.last {
		if _, still := now[k]; still {
			continue
		}
		kind, id, _ := strings.Cut(k, " ")
		cid, _, _ := strings.Cut(id, "~")
		reason := "on-the-lineup-by-other-means" // the only way a card leaves (dropListed)
		if kind == "job" {
			reason = "card-gone"
			if cards[cid] != nil {
				reason = "new-photo" // the job was reset: a photo was dropped on the card
			}
		}
		from, _, _ = strings.Cut(from, "@")
		lines = append(lines, transition{Kind: kind, ID: id, From: from, To: "gone", Reason: reason})
	}
	s.sp.last = now
	if len(lines) > 0 {
		s.appendTransitions(lines)
	}
}

// cardReason is the reason code of a card's change, from where it went and
// what its note says. Codes only: a note may name a speaker.
func cardReason(t *talk, from, to string) string {
	state, step, _ := strings.Cut(to, ":")
	switch {
	case from == "new":
		return "intake-" + t.Source
	case state == tSkipped:
		return "skipped-by-admin"
	case state == tWaitlist:
		return "on-the-waitlist"
	case strings.HasPrefix(step, "wl-") && state == tWorking && (strings.HasPrefix(from, tWaiting) || from == tNeeds || from == tNeeds+":headshot"):
		return "waitlist-clicked"
	case from == tWaitlist:
		return "add-clicked"
	case state == tDone && t.Test:
		return "dry-test-done"
	case state == tDone && t.Redo:
		return "redo-done"
	case state == tDone:
		return "on-the-website-and-onboarded"
	case state == tNeeds:
		for prefix, code := range map[string]string{
			"Parked:":                             "picture-work-crashed-twice",
			"The pictures need you":               "pictures-need-a-person",
			"Three or more people":                "proposal-to-look-at",
			"The push was refused":                "push-refused",
			"The website does not list":           "not-on-the-website-after-30-min",
			"A raw cut-out is missing":            "raw-cut-out-missing",
			"No email address":                    "no-email-for-onboarding",
			"The onboarding email never went out": "onboarding-not-sent",
			"The onboarding email bounced":        "onboarding-bounced",
			"The onboarding email can't go out":   "bad-email-for-onboarding",
			"Snort no longer lists this event":    "event-gone",
			"Snap is not connected":               "snap-not-connected",
		} {
			if strings.HasPrefix(t.Note, prefix) || strings.Contains(t.Note, " "+prefix) {
				return code
			}
		}
		if strings.Contains(t.Note, "sent no photo") {
			return "no-photo"
		}
		return "step-kept-failing-" + step
	case strings.HasPrefix(from, tNeeds):
		return "resumed"
	case from == tWaiting && state == tWorking:
		return "add-clicked"
	case state == tWaiting && step == "":
		return "headshot-ready"
	case state == tWaiting:
		return "headshot-started"
	}
	return "step-done"
}

func jobReason(from, to string, tries int) string {
	switch to {
	case jobQueued:
		switch {
		case from == "new":
			return "photo-queued"
		case from == "needs":
			return "retry-clicked"
		}
		return "try-failed-another-pair"
	case jobEditing:
		if from == jobEditing {
			return "handed-out-again-after-30-min"
		}
		return "handed-to-the-routine"
	case jobChecking:
		return "creations-in"
	case "picked":
		if from == "needs" {
			return "picked-by-admin"
		}
		return "picked"
	case "needs":
		if from == jobChecking && tries == 0 {
			return "photo-unusable"
		}
		return "tries-used-up"
	case "raw":
		return "raw-cut-out-on-file"
	}
	return "changed"
}

// appendTransitions writes the lines, turning the file over when it is full.
func (s *Server) appendTransitions(lines []transition) {
	p := s.transitionsPath()
	if st, err := os.Stat(p); err == nil && st.Size() > transitionsMax {
		if os.Rename(p, p+".1") == nil {
			log.Printf("snort: transitions: the log reached its size, turned over (the one before is kept as .1)")
		}
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("snort: transitions: the log could not be written")
		return
	}
	defer f.Close()
	at := s.now().UTC()
	for _, tr := range lines {
		tr.At = at
		b, _ := json.Marshal(tr)
		f.Write(append(b, '\n'))
		log.Printf("snort: transition %s %s %s -> %s (%s)", tr.Kind, tr.ID, tr.From, tr.To, tr.Reason)
	}
}
