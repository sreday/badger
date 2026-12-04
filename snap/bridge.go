package snap

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sreday/badger/bridge"
)

// Snap and Snoop (Marek 2026-11-13). Snap never reads Snoop's data and
// Snoop never reads Snap's: they talk through the bridge package, and Snout
// hands each one the other's view (SetCalls here).
//
// What Snap does with Snoop's calls:
//   - "Related call" under Quick question: the call with the thread's
//     people, one click away in Snoop.
//   - Claude reads a thread together with the notes of the calls with the
//     same people, so it knows what was agreed out loud. New notes send an
//     open loose end back to Claude.
//   - A promise Mark made on a call sends the matching thread to Claude
//     again; promises with no thread at all are listed on the Hot tab.
//   - A call booked with a card's people parks the card until the call.
//   - Quick question can search the calls; company facts are shared.
//
// What Snap offers Snoop (bridge.Mail): drafting the email that settles a
// call's step ("Resolve in Snap"), how that draft is doing, the cards with
// a call's people (the pre-call brief), and what Mark has sent them since.

// CallRef is the trace of a call on a draft Snap made for it.
type CallRef struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	URL   string    `json:"url"`
	At    time.Time `json:"at"`
	What  string    `json:"what,omitempty"` // the step the email settles
}

// SetCalls connects Snoop's view (Snout does this once, at start).
func (s *Server) SetCalls(c bridge.Calls) { s.calls = c }

func emailsOf(people []Person) []string {
	out := make([]string, 0, len(people))
	for _, p := range people {
		out = append(out, p.Email)
	}
	return out
}

func (s *Server) snapURL(t Thread, now time.Time) string {
	base := strings.TrimRight(s.cfg.PublicURL, "/")
	if base == "" {
		base = "https://scan.sreday.com"
	}
	u := base + s.cfg.Base + "/?view=" + t.Category
	if b := t.Bucket(now); b != "active" {
		u += "&st=" + b
	}
	return u + "&t=" + t.ID
}

func (s *Server) gmailURL(thread string) string {
	return "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#all/" + thread
}

// --- bridge.Mail: what Snoop can ask of Snap ---------------------------------

// Draft starts the email that settles something from a call. Claude finds
// the conversation with those people and replies in it, or writes a new
// email when there is none; nothing is sent.
func (s *Server) Draft(req bridge.DraftRequest) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Follow up on a call. Mark had the call %q on %s", req.CallTitle, req.CallAt.In(s.tz).Format("Mon 2 Jan 2006"))
	var who []string
	for _, p := range req.People {
		if p.Name != "" {
			who = append(who, p.Name+" <"+p.Email+">")
		} else {
			who = append(who, p.Email)
		}
	}
	if len(who) > 0 {
		fmt.Fprintf(&b, " with %s", strings.Join(who, ", "))
	}
	if req.Company != "" {
		fmt.Fprintf(&b, " (%s)", req.Company)
	}
	b.WriteString(".\n\nWhat this email must settle: " + req.Brief + "\n")
	if req.Words != "" {
		b.WriteString("\nMark's message, as he said it to the empty call (proofread transcript; the guest never joined, so this is what the email carries):\n" + req.Words)
	}
	if req.Notes != "" {
		b.WriteString("\nFrom the call (Snoop's notes; use them for facts, don't recap the call):\n" + req.Notes)
	}
	b.WriteString("\nFind the email conversation with these people about this matter and reply in it; if there is none, write a new email to them. One draft, addressed to the people from the call.")
	if req.AutoSend > 0 {
		fmt.Fprintf(&b, "\n\nThis draft may go out BY ITSELF %s after you save it, if Mark doesn't touch it. So it must be ready to send as it is: addressed only to the people from the call, no placeholders or brackets to fill in, no notes to Mark inside it, no promise, offer, price or date Mark didn't make. When in doubt about a word, leave it out.", req.AutoSend.Round(time.Minute))
	}
	var people []string
	for _, p := range req.People {
		people = append(people, strings.ToLower(p.Email))
	}
	c, err := s.startCompose(b.String(), "After the call with "+firstOf(req.Company, req.CallTitle)+": "+clip(req.Brief, 120),
		&CallRef{ID: req.CallID, Title: req.CallTitle, URL: req.CallURL, At: req.CallAt, What: clip(req.Brief, 200)},
		func(c *Compose) {
			c.AutoAfter, c.Sponsor, c.People, c.Company = req.AutoSend, req.Sponsor, people, req.Company
		})
	if err != nil {
		return "", err
	}
	return c.ID, nil
}

func firstOf(a ...string) string {
	for _, s := range a {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// DraftState: where a draft asked for through Draft stands.
func (s *Server) DraftState(ref string) bridge.DraftState {
	now := s.now()
	s.mu.Lock()
	var c *Compose
	for i := range s.composes {
		if s.composes[i].ID == ref {
			cc := s.composes[i]
			c = &cc
		}
	}
	var send *Send
	if c != nil && c.Draft != "" {
		for i := range s.sends {
			if s.sends[i].Draft == c.Draft {
				p := s.sends[i]
				send = &p
			}
		}
	}
	s.mu.Unlock()
	switch {
	case c == nil:
		return bridge.DraftState{}
	case c.Working(now):
		return bridge.DraftState{Status: "working", At: c.Asked}
	case c.Thread == "":
		return bridge.DraftState{Status: "missing", At: c.Asked}
	}
	st := bridge.DraftState{Status: "ready", Subject: c.Subject, To: c.To, At: c.Ready,
		Gmail: "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#drafts/" + c.Thread}
	if t, ok := s.store.Get(c.Thread); ok && t.IsLoose() {
		st.Snap = s.snapURL(t, now)
	}
	switch {
	case send != nil && send.Sent != "":
		st.Status, st.At, st.Gmail = "sent", send.SentAt, s.gmailURL(c.Thread)
	case send != nil && send.Gone:
		st.Status = "missing" // the draft was thrown away
	}
	if st.Status == "ready" {
		st.SendAt, st.Hold = c.SendAt, c.Hold
	}
	return st
}

// CardsWith: Snap's loose ends with these people or this company, the ones
// to act on first.
func (s *Server) CardsWith(emails []string, company string) []bridge.Card {
	m := bridge.NewMatcher(emails, company, s.cfg.TeamDomains)
	if m.Empty() {
		return nil
	}
	now := s.now()
	all := s.store.All()
	leads := topicLeads(all)
	var out []bridge.Card
	for _, t := range all {
		if !t.IsLoose() || !m.Hit(emailsOf(t.People), t.Company) {
			continue
		}
		if k := normTopic(t.Topic); k != "" && t.ByClaude() && leads[k].ID != t.ID {
			continue
		}
		fixCard(&t)
		head := t.Label
		if head == "" {
			head = t.Subject
		}
		out = append(out, bridge.Card{ID: t.ID, Headline: head, Status: firstOf(t.Why, t.Summary), Ball: t.Waiting, Bucket: t.Bucket(now),
			Event: tagOf(t), LastAt: t.LastAt, URL: s.snapURL(t, now)})
	}
	rank := map[string]int{"active": 0, "snoozed": 1, "closed": 2}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := rank[out[i].Bucket], rank[out[j].Bucket]; a != b {
			return a < b
		}
		return out[i].LastAt.After(out[j].LastAt)
	})
	return out
}

// SentTo: the newest thread where Mark himself wrote last to any of these
// people, after since.
func (s *Server) SentTo(emails []string, since time.Time) (bridge.Sent, bool) {
	m := bridge.NewMatcher(emails, "", s.cfg.TeamDomains)
	if m.Empty() {
		return bridge.Sent{}, false
	}
	var best Thread
	for _, t := range s.store.All() {
		if t.LastFrom == "me" && t.LastAt.After(since) && t.LastAt.After(best.LastAt) && m.Hit(emailsOf(t.People), "") {
			best = t
		}
	}
	if best.ID == "" {
		return bridge.Sent{}, false
	}
	return bridge.Sent{At: best.LastAt, Subject: fixBrands(best.Subject), URL: s.gmailURL(best.ID)}, true
}

// CompanyFacts: Snap's background check on a company ("" if none).
func (s *Server) CompanyFacts(company string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.facts[companyKey(company)].Facts
}

// Search: a Gmail search for Snoop's reading of a call (the threads with the
// call's people, similar situations). Newest threads first, text clipped.
func (s *Server) Search(q string, n int) ([]bridge.MailThread, error) {
	if n <= 0 || n > 10 {
		n = 10
	}
	var res struct {
		Threads []ThreadRef `json:"threads"`
	}
	if err := s.gmail.get("/threads", url.Values{"q": {q}, "maxResults": {strconv.Itoa(n)}}, &res); err != nil {
		return nil, err
	}
	var out []bridge.MailThread
	for _, ref := range res.Threads {
		p, err := s.gmail.Thread(ref.ID, true)
		if err != nil {
			continue
		}
		th := bridge.MailThread{Subject: p.Subject}
		for _, m := range s.mailBlock(p, 1200) {
			th.Mails = append(th.Mails, bridge.MailLine{Date: fmt.Sprint(m["date"]), From: fmt.Sprint(m["from"]), Text: fmt.Sprint(m["text"])})
		}
		if len(th.Mails) > 6 { // the start and the latest say the most
			th.Mails = append(th.Mails[:1:1], th.Mails[len(th.Mails)-5:]...)
		}
		out = append(out, th)
	}
	return out, nil
}

// --- What Snap does with the calls -------------------------------------------

const (
	callsShown   = 3
	callsWindow  = 120 * 24 * time.Hour // older calls don't go into Claude's reading
	bookedWindow = 30 * 24 * time.Hour  // a booking further out than this doesn't park a card
)

// callsFor: the calls with a thread's people or company, newest first.
func (s *Server) callsFor(t Thread) []bridge.Call {
	if s.calls == nil {
		return nil
	}
	return s.calls.CallsWith(emailsOf(t.People), t.Company)
}

// relatedCall picks the call a card links to: the next one booked, else the
// latest one held.
func relatedCall(calls []bridge.Call) (bridge.Call, bool) {
	// A real booking (they picked a time) comes first; a standing meeting
	// that happens to be next week says little about this thread, so the
	// latest call held beats it.
	var booked, last, standing *bridge.Call
	for i := range calls {
		c := &calls[i]
		switch {
		case c.Upcoming && c.Sales:
			if booked == nil || c.Start.Before(booked.Start) {
				booked = c
			}
		case c.Upcoming:
			if standing == nil || c.Start.Before(standing.Start) {
				standing = c
			}
		default:
			if last == nil || c.Start.After(last.Start) {
				last = c
			}
		}
	}
	for _, c := range []*bridge.Call{booked, last, standing} {
		if c != nil {
			return *c, true
		}
	}
	return bridge.Call{}, false
}

// callsBlock: the calls with the same people, for the excerpt Claude reads.
func (s *Server) callsBlock(t Thread) string {
	calls := s.callsFor(t)
	if len(calls) == 0 {
		return ""
	}
	now := s.now()
	var b strings.Builder
	n := 0
	for _, c := range calls {
		if n == callsShown || (!c.Upcoming && now.Sub(c.Start) > callsWindow) {
			continue
		}
		if n == 0 {
			b.WriteString("CALLS WITH THE SAME PEOPLE OR COMPANY (from Snoop, Mark's call notes; newest first):\n")
		}
		n++
		when := c.Start.In(s.tz).Format("2 Jan 2006")
		switch {
		case c.Upcoming && c.Sales:
			fmt.Fprintf(&b, "- BOOKED for %s: %q. They picked this time: the thread can wait for the call unless something must happen before.\n", c.Start.In(s.tz).Format("Mon 2 Jan 2006, 15:04"), c.Title)
			continue
		case c.Upcoming:
			fmt.Fprintf(&b, "- a meeting with them is in the calendar for %s: %q (it may be a standing one: it does not settle this thread by itself).\n", c.Start.In(s.tz).Format("Mon 2 Jan 2006"), c.Title)
			continue
		case c.Missed && !c.Resolved:
			fmt.Fprintf(&b, "- %s %q: the call did NOT happen (nobody showed up) and it was not followed up.\n", when, c.Title)
			continue
		}
		fmt.Fprintf(&b, "- %s %q", when, c.Title)
		if c.Summary != "" {
			fmt.Fprintf(&b, ": %s", clip(c.Summary, 900))
		}
		b.WriteString(clip(c.Context(), 2500))
		b.WriteString("\n")
		for _, st := range c.Steps {
			state := "open"
			if st.Done {
				state = "done"
			}
			fmt.Fprintf(&b, "    next step (%s): %s\n", state, clip(st.Text, 220))
		}
	}
	return b.String()
}

// callsLine: the latest call, in a sentence, for a draft request.
func (s *Server) callsLine(t Thread) string {
	calls := s.callsFor(t)
	now := s.now()
	for _, c := range calls {
		if c.Upcoming || now.Sub(c.Start) > callsWindow || c.Summary == "" {
			continue
		}
		line := fmt.Sprintf("Mark's call with them on %s (%q, from Snoop's notes; facts to build on, don't recap the call): %s", c.Start.In(s.tz).Format("2 Jan 2006"), c.Title, clip(c.Summary, 900)+clip(c.Context(), 2500))
		for _, st := range c.Open(false) {
			line += " Open step: " + clip(st.Text, 200) + "."
		}
		return line + "\n"
	}
	return ""
}

const (
	bigCall        = 12 // a call with more people than this matches threads by exact address only
	maxCallRequeue = 10 // threads one call sends back to Claude in 24 hours
)

// callsTick runs with every read of Gmail: new call notes send the matching
// threads back to Claude, and a booked call parks the card until it's held.
func (s *Server) callsTick(now time.Time) {
	if s.calls == nil {
		return
	}
	// Promises from calls: a thread Claude read before the notes existed is
	// read again in their light ("you promised the deck on the call").
	//
	// Within limits (2026-12-03: one call with 83 people from 41 companies
	// sent 183 old threads back in an hour, because any thread with anyone at
	// any of those companies matched). A call with more than bigCall people
	// matches by exact address only, and one call sends back at most
	// maxCallRequeue threads in 24 hours, the newest first. The rest wait for
	// the next day: nothing is dropped.
	bud := s.budget()
	for _, c := range s.calls.OpenPromises() {
		m := bridge.NewMatcher(bridge.Emails(c.People), c.Company, s.cfg.TeamDomains)
		if len(c.People) > bigCall {
			m = m.Exact()
		}
		if m.Empty() {
			continue
		}
		var hits []Thread
		for _, t := range s.store.All() {
			if t.Skip != "" || !t.ByClaude() || t.Done || t.DeadEnd || t.ClaudeHistory == "" || !t.AnalyzedAt.Before(c.Updated) || c.Updated.After(now) || now.Sub(t.LastAt) > callsWindow {
				continue
			}
			if m.Hit(emailsOf(t.People), t.Company) {
				hits = append(hits, t)
			}
		}
		sort.Slice(hits, func(i, j int) bool { return hits[i].LastAt.After(hits[j].LastAt) })
		key := "call:" + c.ID
		for _, t := range hits {
			if !bud.Allow(key, maxCallRequeue) {
				break // (the budget logs it, once a day per call)
			}
			s.store.Update(t.ID, func(t *Thread) { t.ClaudeHistory = "" })
			bud.Record(key)
		}
	}
	// A call is booked with a card's people: the card waits for it.
	for _, t := range s.store.All() {
		if !t.Flagged() || t.Bucket(now) != "active" {
			continue
		}
		// Only a real booking counts: they picked a time through Calendly,
		// it is a one-off, it is within a month, and one of the thread's own
		// people is on it (a colleague's call, or a standing team meeting,
		// parks nothing).
		mine := map[string]bool{}
		for _, p := range t.People {
			mine[strings.ToLower(p.Email)] = true
		}
		var next *bridge.Call
		calls := s.callsFor(t)
		for i := range calls {
			c := &calls[i]
			if !c.Upcoming || !c.Sales || c.Start.Sub(now) > bookedWindow {
				continue
			}
			on := false
			for _, p := range c.People {
				on = on || mine[strings.ToLower(p.Email)]
			}
			if on && (next == nil || c.Start.Before(next.Start)) {
				next = c
			}
		}
		if next == nil || !next.End.After(t.SnoozeUntil) || next.Start.Equal(t.CallBooked) {
			continue // (a card Mark woke by hand stays awake)
		}
		at, end, title := next.Start, next.End, next.Title
		s.store.Update(t.ID, func(t *Thread) {
			t.SnoozeUntil, t.CallBooked = end, at
			note := "Call booked for " + at.In(s.tz).Format("Mon 2 Jan") + " (" + title + "). "
			if !strings.HasPrefix(t.Why, "Call booked for ") {
				t.Why = note + t.Why
			}
		})
	}
}

// CallPromise is a call that still needs something from Mark and has no
// card in Snap: listed on the Hot tab, with the way into Snoop.
type CallPromise struct {
	Title, Company, URL, What string
	At                        time.Time
	More                      int // further open steps on the same call
}

func (s *Server) callPromises(all []Thread, now time.Time) []CallPromise {
	if s.calls == nil {
		return nil
	}
	var out []CallPromise
	for _, c := range s.calls.OpenPromises() {
		if !c.Sales {
			continue // only sales calls booked through Calendly: standing meetings and Luma events are rarely something to act on (Marek 2026-11-13)
		}
		m := bridge.NewMatcher(bridge.Emails(c.People), c.Company, s.cfg.TeamDomains)
		if m.Empty() {
			continue
		}
		covered := false
		for _, t := range all {
			if !m.Hit(emailsOf(t.People), t.Company) {
				continue
			}
			// A card already carries it, or Mark has written to them since the call.
			if (t.IsLoose() && !t.Done && !t.DeadEnd) || (t.LastFrom == "me" && t.LastAt.After(c.End)) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		p := CallPromise{Title: c.Title, Company: c.Company, URL: c.URL, At: c.Start}
		if open := c.Open(true); len(open) > 0 {
			p.What, p.More = open[0].Text, len(open)-1
		} else {
			p.What = "The call didn't happen and nobody followed up."
		}
		p.What = fixBrands(p.What)
		out = append(out, p)
		if len(out) == 5 {
			break
		}
	}
	return out
}

// handleCalls: GET /api/calls?q= lets the quick-question routine search
// Mark's calls (titles, notes, transcripts) through Snap.
func (s *Server) handleCalls(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || len(q) > 300 {
		http.Error(w, "q: a few words to look for in the calls, up to 300 characters", http.StatusBadRequest)
		return
	}
	hits := []bridge.CallHit{}
	if s.calls != nil {
		hits = append(hits, s.calls.SearchCalls(q, 6)...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"q": q, "calls": hits})
}

// traceCall leaves the call's mark on the thread its email went into, so
// the card (and Claude's next read) know where the email came from.
func (s *Server) traceCall(thread string, c CallRef) {
	if _, ok := s.store.Get(thread); !ok {
		return // a new email: the thread reaches Snap with the next read of Gmail
	}
	line := fmt.Sprintf("Drafted from your call %q on %s: %s", c.Title, c.At.In(s.tz).Format("2 Jan"), c.What)
	s.store.Update(thread, func(t *Thread) {
		for _, old := range t.Context {
			if old == line {
				return
			}
		}
		t.Context = append(t.Context, line)
		if len(t.Context) > 8 {
			t.Context = t.Context[len(t.Context)-8:]
		}
	})
}

// unparkCalls undoes, once, the parking the first version of the booked-call
// rule did (it took standing meetings for bookings). Every card it parked
// comes back to Active; callsTick then parks again only the real bookings.
func (s *Server) unparkCalls(version string) {
	mark := filepath.Join(s.dir, "repair-"+version)
	if _, err := os.Stat(mark); err == nil {
		return
	}
	n := 0
	s.store.UpdateAll(func(t *Thread) {
		if t.CallBooked.IsZero() {
			return
		}
		n++
		t.SnoozeUntil, t.CallBooked = time.Time{}, time.Time{}
		if strings.HasPrefix(t.Why, "Call booked for ") {
			if i := strings.Index(t.Why, "). "); i >= 0 {
				t.Why = t.Why[i+3:]
			}
		}
	})
	os.WriteFile(mark, []byte(fmt.Sprintf("%s: %d cards brought back\n", time.Now().UTC().Format(time.RFC3339), n)), 0o600)
}

// SponsorTalks: every sponsorship conversation in the mail, one per
// company domain, the quiet ones too. Mail nobody answered is no talk.
func (s *Server) SponsorTalks() []bridge.Talk {
	now := s.now()
	by := map[string]*bridge.Talk{}
	for _, t := range s.store.All() {
		cat := t.Category
		if t.MovedTo != "" {
			cat = t.MovedTo
		}
		if t.Internal || t.Skip == "empty" || t.Skip == "no reply from a person" || !(cat == "sponsors" || (cat == "" && t.Sponsor)) {
			continue
		}
		for _, d := range workDomains(t.People) {
			if isTeam("x@"+d, s.cfg.TeamDomains) {
				continue
			}
			k := by[d]
			if k == nil {
				k = &bridge.Talk{Domain: d, FirstAt: t.FirstAt}
				by[d] = k
			}
			k.Threads++
			if t.FirstAt.Before(k.FirstAt) {
				k.FirstAt = t.FirstAt
			}
			if t.Form == "lead" {
				k.Form = true
			}
			if t.LastAt.After(k.LastAt) {
				k.LastAt, k.LastFromUs, k.Bucket = t.LastAt, t.LastFrom == "me", t.Bucket(now)
				k.DeadEnd, k.NoBudget = t.DeadEnd, t.NoBudget
				k.Company, k.Subject, k.Label = fixBrands(t.Company), fixBrands(t.Subject), fixBrands(t.Label)
				k.URL = s.gmailURL(t.ID)
				k.Snippet, k.With = t.Snippet, nil
				for _, p := range t.People {
					if domainOf(p.Email) == d && strings.TrimSpace(p.Name) != "" {
						k.With = append(k.With, strings.TrimSpace(p.Name))
					}
				}
			}
		}
	}
	out := make([]bridge.Talk, 0, len(by))
	for _, k := range by {
		out = append(out, *k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastAt.After(out[j].LastAt) })
	return out
}
