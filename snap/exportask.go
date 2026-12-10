package snap

// An anonymized list asked for in Mark's own words (2026-12-05). The card's
// option was the only way to a list: the same ask typed into "Draft with
// Claude" or "Other" went to the drafter, who can't build one and attached a
// file of its own making. Now the words start the list (export.go) and the
// reply is drafted with its link once it is built.

import (
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var (
	listAsk = regexp.MustCompile(`(?i)\banonymi[sz]ed\b.{0,40}\b(lists?|audience|attendees?|titles|breakdown|export|registrations)\b|\b(audience|attendees?)\b.{0,20}\banonymi[sz]ed\b|\banonymi[sz]e\b.{0,40}\b(list|audience|attendees?|registrations)\b`)
	// Words about a list that already went out: a plain email.
	listSent = regexp.MustCompile(`(?i)\b(i|we|already|you)('ve| have)? (sent|shared|shipped)\b|\bfollow(ing)?[- ]?up (on|about)\b|\b(nudge|ask|check|remind)\b.{0,60}\b(got|saw|seen|received|think|thinks|thought|read|looked)\b`)
)

// asksForList: the words ask for an anonymized audience list to be made.
func asksForList(text string) bool { return listAsk.MatchString(text) && !listSent.MatchString(text) }

// briefThread finds the conversation a free-form ask is about, by the
// company, the people or their domain. An ask that fits two companies
// equally well fits none: a list is never drafted to a guess.
func (s *Server) briefThread(brief string) (Thread, bool) {
	low := " " + strings.Join(strings.FieldsFunc(strings.ToLower(brief), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127)
	}), " ") + " "
	has := func(v string) bool {
		v = strings.Join(strings.FieldsFunc(strings.ToLower(v), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127)
		}), " ")
		return len(v) > 2 && strings.Contains(low, " "+v+" ")
	}
	var best Thread
	top, tie := 0, false
	who := func(t Thread) string {
		if d := workDomains(outsidePeople(t.People)); len(d) > 0 {
			return d[0]
		}
		return companyKey(t.Company)
	}
	for _, t := range s.store.All() {
		score := 0
		if has(t.Company) {
			score = 4
		} else if f := strings.Fields(t.Company); len(f) > 1 && len(f[0]) > 4 && has(f[0]) {
			score = 3
		}
		for _, p := range outsidePeople(t.People) {
			if strings.Contains(strings.TrimSpace(p.Name), " ") && has(p.Name) || p.Email != "" && strings.Contains(strings.ToLower(brief), strings.ToLower(p.Email)) {
				score = 5
			}
		}
		for _, d := range workDomains(outsidePeople(t.People)) {
			if score < 3 && has(strings.SplitN(d, ".", 2)[0]) {
				score = 3
			}
		}
		switch {
		case score == 0 || score < top:
		case score > top:
			best, top, tie = t, score, false
		default:
			if who(t) != who(best) {
				tie = true
			}
			if t.LastAt.After(best.LastAt) {
				best = t
			}
		}
	}
	return best, top > 0 && !tie
}

func outsidePeople(ps []Person) []Person {
	var out []Person
	for _, p := range ps {
		if outside(p.Email) {
			out = append(out, p)
		}
	}
	return out
}

// composeList handles a "Draft with Claude" ask for a list.
func (s *Server) composeList(brief string) error {
	t, ok := s.briefThread(brief)
	if !ok {
		return fmt.Errorf("Who is the list for? Name the company or person as on their card, so the link goes to the right conversation.")
	}
	now := s.now()
	if t.Export.Working(now) {
		return fmt.Errorf("The list for %s is already in the making.", firstOf(t.Company, t.Subject))
	}
	if t.DraftLocked(now) || t.Queued4Draft(now) {
		return fmt.Errorf("A draft for %s is already there. Send or delete it first, then ask for the list again.", firstOf(t.Company, t.Subject))
	}
	s.startExport(t, -1, brief, brief, true)
	return nil
}

// listFirst: the reply asked for needs a list that isn't built yet.
func (s *Server) listFirst(t Thread, ai int, note string) bool {
	words := note
	if words == "" && ai >= 0 && ai < len(t.Actions) {
		words = t.Actions[ai].Title + ". " + t.Actions[ai].Prompt
	}
	if !asksForList(words) || !s.CanExport() {
		return false
	}
	_, built := s.threadExport(t)
	return !built || s.now().Sub(t.Export.At) > 24*time.Hour
}

// startExport puts a list on record and starts Claude on it. asked names
// the event; words are Mark's own, if he typed any.
func (s *Server) startExport(t Thread, a int, asked, words string, draft bool) {
	s.startExportJob(t, ExportJob{ID: "x" + newJobID(), Status: "asking", At: s.now(), A: a, Asked: clip(asked, 400), Words: words, Sponsor: s.exportSponsor(t), Round: 1, Draft: draft})
}

func (s *Server) startExportJob(t Thread, job ExportJob) {
	words := job.Words
	s.store.Update(t.ID, func(t *Thread) { t.Export = job })
	s.spawn("snap: list", func() {
		if words != "" { // free words may not name an event: the card does
			if _, err := s.exportEvents(job.Asked, 1); err != nil && t.Event != "" {
				s.store.Update(t.ID, func(t *Thread) { t.Export.Asked = series(t.Event) })
			}
		}
		if err := s.askExport(t.ID, true); err != nil {
			log.Printf("Snap: anonymized list: %v", err)
			s.failExport(t.ID, err.Error())
		}
	})
}

// exportSponsor: who the list is for, as the card names them.
func (s *Server) exportSponsor(t Thread) string {
	if c := strings.TrimSpace(t.Company); c != "" {
		return c
	}
	d := workDomains(t.People)
	if len(d) == 0 {
		return "them"
	}
	// No company on the card yet: the name Snap knows for their domain, else the domain.
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.facts[companyKey(strings.SplitN(d[0], ".", 2)[0])]; ok && f.Company != "" {
		return f.Company
	}
	return d[0]
}

// handleExportAsk: POST /admin/export/ask, the Exports menu's own line. The
// words name who the list is for and how it should be cut; the list is
// built and its link lands in the menu. No reply is drafted: the link is
// Mark's to copy.
func (s *Server) handleExportAsk(w http.ResponseWriter, r *http.Request) {
	words := strings.TrimSpace(r.FormValue("words"))
	if words == "" {
		http.Error(w, "Type who the list is for and what it should cover", http.StatusBadRequest)
		return
	}
	if !s.CanExport() {
		http.Error(w, "Anonymized lists need the Luma key, the quick-question routine and the recipe on the server", http.StatusServiceUnavailable)
		return
	}
	words = clip(words, 1000)
	if id := strings.TrimSpace(r.FormValue("fix")); id != "" {
		if err := s.fixExport(id, words); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		s.recordBrief("compose", words, nil)
		back(w, r)
		return
	}
	t, ok := s.briefThread(words)
	if !ok {
		http.Error(w, "Who is the list for? Name the company or person as on their card.", http.StatusConflict)
		return
	}
	if t.Export.Working(s.now()) {
		http.Error(w, fmt.Sprintf("The list for %s is already in the making.", firstOf(t.Company, t.Subject)), http.StatusConflict)
		return
	}
	s.startExport(t, -1, words, words, false)
	s.recordBrief("compose", words, nil)
	back(w, r)
}

// ExportAsk is a list asked for in words that isn't a link (yet): in the
// making, or not built and why.
type ExportAsk struct {
	Label, Words, Why string
	Working           bool
}

// exportAsks: the last day's asks without a link, for the Exports menu.
func (s *Server) exportAsks(now time.Time) []ExportAsk {
	var out []ExportAsk
	for _, t := range s.store.All() {
		j := t.Export
		if j.Words == "" || j.Status == "done" || now.Sub(j.At) > 24*time.Hour {
			continue
		}
		a := ExportAsk{Label: firstOf(j.Sponsor, t.Company, t.Subject), Words: j.Words, Working: j.Working(now), Why: j.Note}
		if !a.Working && a.Why == "" {
			a.Why = "No list: Claude didn't come back with it. Try again."
		}
		out = append(out, a)
	}
	return out
}

// exNarrow: words that take something out of a list rather than add to it.
var exNarrow = regexp.MustCompile(`(?i)\b(only|just|drop|remove|without|instead|leave out|take out)\b`)

// fixExport reworks a live list in place (the Exports menu's "Fix the
// list", Marek 2026-12-10): the same thread, the same address, built again
// from what was asked plus what is wrong with it. Words that name events
// and take some out decide the events alone; otherwise they add to the ask.
func (s *Server) fixExport(id, words string) error {
	now := s.now()
	s.mu.Lock()
	var l ExportLink
	found := false
	for _, o := range s.exports {
		if o.ID == id && o.Live(now) {
			l, found = o, true
		}
	}
	s.mu.Unlock()
	if !found {
		return fmt.Errorf("That list is gone or killed. Ask for a new one instead.")
	}
	t, ok := s.store.Get(l.Thread)
	if !ok {
		return fmt.Errorf("The conversation of the %s list is gone. Ask for a new one instead.", l.Sponsor)
	}
	if t.Export.Working(now) {
		return fmt.Errorf("The list for %s is already in the making.", l.Sponsor)
	}
	asked := l.Asked + ". " + words
	if all, err := s.lumaEvents(); err == nil && exNarrow.MatchString(words) {
		if c, b, _ := exAsk(words, all); len(c) > 0 || len(b) > 0 {
			asked = words
		}
	}
	before := l.Asked
	if t.Export.Link == l.ID && t.Export.Words != "" {
		before = t.Export.Words
	}
	s.startExportJob(t, ExportJob{ID: "x" + newJobID(), Status: "asking", At: now, A: -1, Asked: clip(asked, 1000), Sponsor: l.Sponsor, Round: 1, Fix: l.ID,
		Words: clip("The list as first asked: "+before+" What to fix now: "+words, 1500)})
	return nil
}
