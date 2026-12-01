package snoop

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/sreday/badger/bridge"
)

// A message left to an empty call (Marek 2026-11-30: "if the transcript
// covers more than 1 minute of me speaking, we use it to send an automated
// follow up email, based on what I say").
//
// When a guest from outside the team never joins a calendar call and Mark
// talks to the empty Meet for over a minute, Snoop asks Snap, once Claude
// has read (and proofread) the call, for the email that carries his words.
// Snap saves it as a draft and sends it by itself 2 hours later if Mark
// hasn't edited or deleted it; a sponsor's case always stays a draft
// (snap/autosend.go). The tile on Needs attention shows where it stands.

const (
	noShowTalk   = time.Minute      // Mark must speak at least this long
	noShowWindow = 24 * time.Hour   // asked only this soon after the call
	noShowSend   = 2 * time.Hour    // the draft goes out by itself after this
	noShowRetry  = 15 * time.Minute // a request Snap turned down is tried again after this
	noShowKey    = "m"              // the call-level tile, as for a missed call
)

// talkPace: seconds per spoken word, to time the last line.
const talkPace = 0.4

// NoShowTalk: a calendar call with an outside guest who never spoke, where
// only Mark's voice is in the transcript, for over a minute.
func (c *Call) NoShowTalk(now time.Time, guests int) bool {
	if c.EventID == "" || c.Cancelled || c.Declined || guests == 0 || now.Before(c.End) {
		return false
	}
	lines := c.Lines()
	if len(lines) == 0 {
		return false
	}
	for _, l := range lines {
		if !mineStep.MatchString(l.Speaker) {
			return false // a second voice: the call happened
		}
	}
	var first, last *Line
	pl := c.ProofLines()
	for i := range pl {
		if len(strings.Fields(pl[i].Text)) < 4 {
			continue // "mic check", "okay": waiting, not talking
		}
		if first == nil {
			first = &pl[i]
		}
		last = &pl[i]
	}
	if first == nil {
		return false
	}
	talk := last.At.Sub(first.At) + time.Duration(float64(len(strings.Fields(last.Text)))*talkPace*float64(time.Second))
	return talk >= noShowTalk
}

// outsideGuests: the call's people from outside the team.
func (s *Server) outsideGuests(c *Call) []bridge.Person {
	var out []bridge.Person
	for _, p := range s.people(c) {
		team := false
		for _, d := range teamDomains {
			team = team || strings.HasSuffix(p.Email, "@"+d)
		}
		if !team {
			out = append(out, p)
		}
	}
	return out
}

// noShowCase: the call is a message left to an empty call.
func (s *Server) noShowCase(c *Call, now time.Time) bool {
	guests := s.outsideGuests(c)
	if len(guests) == 0 || len(guests) > noShowMaxGuests {
		return false // a group call: someone may well have listened in silence
	}
	for _, g := range guests {
		if mineStep.MatchString(guestName(g)) {
			return false // a guest called Mark: "only Mark spoke" proves nothing
		}
	}
	for _, l := range c.Lines() {
		if speakerIsGuest(l.Speaker, guests) {
			return false // the label is one of the guests: they were there
		}
	}
	return c.NoShowTalk(now, len(guests))
}

// noShowMaxGuests: a no-show email only for a one-to-one or a pair; with more
// outside people a silent listener is too likely.
const noShowMaxGuests = 2

// guestName: the display name, else the address before the @ ("jane.doe").
func guestName(p bridge.Person) string {
	if n := strings.TrimSpace(p.Name); n != "" {
		return n
	}
	at := strings.IndexByte(p.Email, '@')
	if at < 0 {
		return p.Email
	}
	return strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(p.Email[:at])
}

// speakerIsGuest: a transcript label that carries any 3+ letter word of a
// guest's name (Meet labels people by display name).
func speakerIsGuest(speaker string, guests []bridge.Person) bool {
	sp := " " + strings.ToLower(speaker) + " "
	for _, g := range guests {
		for _, w := range strings.Fields(strings.ToLower(guestName(g))) {
			if len(w) >= 3 && !mineStep.MatchString(w) && strings.Contains(sp, " "+w+" ") {
				return true
			}
		}
	}
	return false
}

// sponsorCall: the guest came as a sponsor (their Calendly answer says so).
// Snap also holds back anyone it knows from a sponsor thread.
func sponsorCall(c *Call) bool {
	for k, v := range c.CalendlyAnswers {
		if strings.Contains(strings.ToLower(k), "sponsor") && strings.Contains(strings.ToLower(v), "sponsor") {
			return true
		}
	}
	return false
}

// noShowTick asks Snap for the follow-ups that are due. Runs with every sync.
func (s *Server) noShowTick(now time.Time) {
	if s.mail == nil {
		return
	}
	for _, c := range s.store.All() {
		if c.Resolved || c.DeadEnd || now.Sub(c.End) > noShowWindow || !c.MailedAt.IsZero() {
			continue
		}
		if c.ClaudeRead == "" || !c.TranscriptDone && c.moreComing(now) {
			continue // the words aren't proofread, or Meet still owes some
		}
		if traceFor(c, noShowKey) != nil || now.Sub(s.noShowTried[c.ID]) < noShowRetry {
			continue
		}
		if !s.noShowCase(&c, now) {
			continue
		}
		s.noShowTried[c.ID] = now
		if err := s.askNoShow(&c, now); err != nil {
			log.Printf("Snoop: no-show follow-up: %v", err)
		}
	}
}

const noShowWhat = "The message you left them, as an email"

// IsAuto: a draft Snoop asked for by itself (the first ones predate Auto).
func (t SnapTrace) IsAuto() bool { return t.Auto || t.What == noShowWhat }

// AutoSend is one row of the "Automated sends" menu.
type AutoSend struct {
	Call  Call
	Trace SnapTrace
}

// autoSends: every email Claude drafted to go out by itself, newest first.
func (s *Server) autoSends() []AutoSend {
	var out []AutoSend
	for _, c := range s.store.All() {
		for _, t := range c.Snap {
			if t.IsAuto() {
				out = append(out, AutoSend{Call: c, Trace: t})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Trace.At.After(out[j].Trace.At) })
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

const noShowBrief = "The guest didn't join this call. Mark waited and spoke to the empty call instead: turn what he said into a short, warm email from him. " +
	"Open with no hard feelings about the missed call, give the gist of his message in his voice, and close by offering a new time (his booking link if his earlier emails have one). " +
	"Use only what he said and facts from the earlier mail with them. Proofread: right names, plain grammar, no filler. A word or name the transcript may have misheard, that the mail doesn't confirm, is left out, never guessed. " +
	"Leave out plans about other partners and anything internal he said aloud."

// askNoShow sends the request to Snap and keeps its trace on the call.
func (s *Server) askNoShow(c *Call, now time.Time) error {
	sc := s.shown(*c, now)
	var words strings.Builder
	for _, l := range sc.ProofLines() {
		if len(strings.Fields(l.Text)) < 4 {
			continue // "mic check": waiting, not the message
		}
		fmt.Fprintf(&words, "[%s] %s\n", l.At.In(s.tz).Format("15:04"), l.Text)
	}
	var notes strings.Builder
	if c.TLDR != "" {
		notes.WriteString("Who they are: " + c.TLDR + "\n")
	}
	if c.Calendly {
		notes.WriteString("Booked through Calendly: " + c.CalendlyEvent + "\n")
		for k, v := range c.CalendlyAnswers {
			notes.WriteString("  " + k + ": " + v + "\n")
		}
	}
	if c.CompanyFacts != "" {
		notes.WriteString("About their company: " + c.CompanyFacts + "\n")
	}
	v := s.view(c, now)
	ref, err := s.mail.Draft(bridge.DraftRequest{CallID: c.ID, CallTitle: v.Title, CallURL: v.URL, CallAt: c.Start,
		People: s.outsideGuests(c), Company: v.Company, Brief: noShowBrief, Notes: notes.String(), Words: words.String(),
		AutoSend: noShowSend, Sponsor: sponsorCall(c)})
	if err != nil {
		return err
	}
	_, err = s.store.Update(c.ID, func(c *Call) {
		c.Snap = append(c.Snap, SnapTrace{Key: noShowKey, Ref: ref, What: noShowWhat, At: now, Status: "working", Auto: true})
		if len(c.Snap) > snapTraces {
			c.Snap = c.Snap[len(c.Snap)-snapTraces:]
		}
	})
	return err
}
