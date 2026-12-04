package snap

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/sreday/badger/bridge"
)

// Sending a draft by itself (Marek 2026-11-30). Snoop asks for it after a
// call the guest never joined, where Mark spoke to the empty call for over
// a minute: Claude turns his words into an email, Snap saves it as a
// draft, and sends it once AutoAfter has passed, only if all of this holds:
//
//   - it is not a sponsor's case: Snoop didn't say so, the thread isn't in
//     Sponsors, and no sponsor thread has these people or this company;
//   - the draft is still there, word for word as Claude left it (links that
//     Mark's unwrap script cleaned up aside): any edit means Mark is on it;
//   - it goes only to the people from the call (the team aside);
//   - nothing in it is left to fill in ([brackets], TODO, wrapped links);
//   - Gmail, asked at that moment, has no newer mail with these people, and
//     Snoop has no call booked with them.
//
// Before any of that the outbox (outbox.go) has its say: the switch, the
// day's cap, one job per draft, and a sponsor list that is really loaded.
//
// Anything else and it stays a draft, with the reason in Hold. It is the
// only mail Snap ever sends in Mark's name.

// scheduleSend: the draft is in; set when it goes out, or why it won't.
func (s *Server) scheduleSend(id, thread string) {
	var job Compose
	s.updateCompose(id, func(c *Compose) { job = *c })
	if job.ID == "" {
		return
	}
	hold := s.sponsorHold(job, thread) // asked without Snap's lock: it reads the sponsor list
	s.updateCompose(id, func(c *Compose) {
		if hold != "" {
			c.Hold = hold
			return
		}
		c.SendAt = c.Ready.Add(c.AutoAfter)
	})
}

// sponsorHold: "sponsor" when this email belongs to a sponsor.
func (s *Server) sponsorHold(c Compose, thread string) string {
	if c.Sponsor {
		return "sponsor"
	}
	if t, ok := s.store.Get(thread); ok && (t.Category == "sponsors" || t.MovedTo == "sponsors" || t.Sponsor) {
		return "sponsor" // t.Sponsor: looks like sponsorship even before Claude has read it
	}
	for _, p := range c.People {
		if s.sponsorDomain(p) {
			return "sponsor" // at a listed sponsor's own domain, whatever the threads say
		}
	}
	m := bridge.NewMatcher(c.People, c.Company, s.cfg.TeamDomains)
	if m.Empty() {
		return ""
	}
	for _, t := range s.store.All() {
		if (t.Category == "sponsors" || t.MovedTo == "sponsors" || t.Sponsor) && m.Hit(emailsOf(t.People), t.Company) {
			return "sponsor"
		}
	}
	return ""
}

// mailedSince: any thread with the draft's people has a real message (drafts
// don't count) newer than the draft. Then the auto email would be stale.
func (s *Server) mailedSince(c Compose) bool {
	if c.Ready.IsZero() {
		return false
	}
	m := bridge.NewMatcher(c.People, "", s.cfg.TeamDomains)
	for _, t := range s.store.All() {
		if !t.LastAt.After(c.Ready) {
			continue
		}
		if t.ID == c.Thread || (!m.Empty() && m.Hit(emailsOf(t.People), "")) {
			return true
		}
	}
	return false
}

// autoSend sends the drafts whose time has come. Runs with checkSends.
func (s *Server) autoSend() {
	now := s.now()
	s.mu.Lock()
	var due []Compose
	for _, c := range s.composes {
		if !c.SendAt.IsZero() && c.AutoSent.IsZero() && c.Hold == "" && !now.Before(c.SendAt) {
			due = append(due, c)
		}
	}
	s.mu.Unlock()
	for _, c := range due {
		// Through the one gate (outbox.go): switch, cap, claim, sponsor list,
		// then the checks below. It writes the record of what it decided.
		hold := s.outboxSend(outJob{Path: pathNoShow, Job: c.ID, Draft: c.Draft, Thread: c.Thread, Sponsors: true,
			Check: func() string { return s.sendCheck(c) },
			Send:  func() error { return s.gmail.SendDraft(c.Draft) }})
		s.updateCompose(c.ID, func(c *Compose) {
			if hold != "" {
				c.Hold = hold
			} else {
				c.AutoSent = now
			}
		})
	}
}

// sendCheck: "" when the draft may go out, else why not.
func (s *Server) sendCheck(c Compose) string {
	if !s.google.Allowed(scopeModify) {
		return "no permission to send"
	}
	if h := s.sponsorHold(c, c.Thread); h != "" {
		return h
	}
	if s.mailedSince(c) {
		return "newer mail with them" // Mark wrote by hand, or they replied or rebooked: this one is stale
	}
	if h := s.freshHold(c); h != "" {
		return h
	}
	ds, err := s.gmail.Drafts()
	if err != nil {
		return "Gmail unreachable"
	}
	there := false
	for _, d := range ds {
		there = there || d.ID == c.Draft
	}
	if !there {
		return "deleted or sent by Mark"
	}
	var kept string
	s.mu.Lock()
	for _, p := range s.sends {
		if p.Draft == c.Draft {
			kept = p.Claude
		}
	}
	s.mu.Unlock()
	text, _, err := s.gmail.DraftBody(c.Draft)
	if err != nil || kept == "" {
		return "can't read the draft"
	}
	if !sameDraft(kept, text) {
		return "edited"
	}
	if unfinished(text) {
		return "unfinished"
	}
	ok := map[string]bool{}
	for _, p := range c.People {
		ok[strings.ToLower(p)] = true
	}
	to := s.gmail.DraftTo(c.Draft)
	if len(to) == 0 {
		return "no recipient"
	}
	for _, a := range to {
		if !ok[a] && outside(a) {
			return "recipients"
		}
	}
	return ""
}

// freshHold asks Gmail and Snoop right now, not Snap's own copy of the
// mail (up to a minute old, Primary tab only): a message in the draft's
// thread, any mail to, from or about its people (a reply elsewhere, Mark's
// own mail, a booking notice), or a call now booked with them, each newer
// than the draft, means the email is stale.
func (s *Server) freshHold(c Compose) string {
	if c.Thread != "" {
		p, err := s.gmail.Thread(c.Thread, false)
		if err != nil {
			return "Gmail unreachable"
		}
		if n := len(p.Mails); n > 0 && p.Mails[n-1].At.After(c.Ready) {
			return "newer mail with them"
		}
	}
	for _, a := range c.People {
		if !outside(a) || c.Ready.IsZero() {
			continue
		}
		found, err := s.MailExists(fmt.Sprintf(`"%s" after:%d -in:drafts`, a, c.Ready.Unix()))
		if err != nil {
			return "Gmail unreachable"
		}
		if found {
			return "newer mail with them"
		}
	}
	if s.calls != nil {
		for _, k := range s.calls.CallsWith(c.People, "") {
			if k.Upcoming && k.Start.After(s.now()) {
				return "call booked with them"
			}
		}
	}
	return ""
}

var (
	wrappedLink = regexp.MustCompile(`https?://(?:www\.)?google\.com/url\?q=([^&\s>]+)[^\s>]*`)
	toFill      = regexp.MustCompile(`\[[^\]]{1,60}\]|\bTODO\b|\bTBD\b|google\.com/url\?q=`)
)

// sameDraft: the same words, whitespace and Gmail's link wrapping aside.
func sameDraft(a, b string) bool {
	norm := func(s string) string {
		s = wrappedLink.ReplaceAllStringFunc(s, func(m string) string {
			q := wrappedLink.FindStringSubmatch(m)[1]
			if u, err := url.QueryUnescape(q); err == nil {
				return u
			}
			return q
		})
		return strings.Join(strings.Fields(s), " ")
	}
	return norm(a) == norm(b)
}

// unfinished: something in the draft is still to fill in.
func unfinished(text string) bool { return toFill.MatchString(text) }

// SendDraft sends one Gmail draft as it is.
func (g *Gmail) SendDraft(id string) error {
	return g.post("/drafts/send", map[string]string{"id": id}, nil)
}
