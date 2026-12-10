package snap

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// A company's standing (Marek 2026-12-10, after a play proposed former hosts
// that had said no, a company being acquired and one that had never paid:
// "my memory is much more powerful than Snap that has instant access to all
// my emails?").
//
// The book says who was once on a sponsors' page or on a call. It does not
// say where things stand today, and a play used to find that out only after
// Mark pressed Draft. Now the mail is read first: before a company is
// proposed, the question routine reads the whole history with it and comes
// back with a standing and one line of why. Only "open" companies are
// proposed; the others are listed as left out, with the reason, so a wrong
// read is seen and corrected.
//
//   - open:   a paid offer makes sense.
//   - active: a deal for a coming event is already under way; no pitch on top.
//   - host:   gives a venue, pays no cash. Not a target for a paid offer.
//   - no:     said it is over, was acquired, closed, or nobody is left to write to.
//
// What Mark says wins over what the mail says: "standing" and "why" on a
// line of the book are his word and are never checked again. What the mail
// says is kept in book-checks.json and checked again when it is older than
// vetFresh. Both files are private and stay on the server.

const (
	vetBatch   = 8                   // companies per mail check
	vetFresh   = 45 * 24 * time.Hour // a check older than this is done again while a play is open
	vetTimeout = 40 * time.Minute    // a check that never came back
	vetGap     = 15 * time.Minute    // between two checks
)

// Check is what the mail says about one company.
type Check struct {
	Company  string    `json:"company"`
	Standing string    `json:"standing"`
	Paid     string    `json:"paid,omitempty"`    // yes, no, unknown: did they ever pay for a sponsorship
	Why      string    `json:"why,omitempty"`     // one line, with the date and who said it
	Last     string    `json:"last,omitempty"`    // the latest real contact, YYYY-MM-DD
	Contact  string    `json:"contact,omitempty"` // who to write to today
	Checked  time.Time `json:"checked"`
}

type vetJob struct {
	ID        string    `json:"id,omitempty"`
	At        time.Time `json:"at,omitempty"`
	Companies []string  `json:"companies,omitempty"` // names, as in the book
}

type checkState struct {
	Checks map[string]Check `json:"checks"` // by companyKey
	Job    vetJob           `json:"job"`
	Fired  time.Time        `json:"fired,omitempty"`
}

var standings = map[string]bool{"open": true, "active": true, "host": true, "no": true}

func (s *Server) loadChecks() {
	if data, err := os.ReadFile(filepath.Join(s.dir, "book-checks.json")); err == nil {
		if err := json.Unmarshal(data, &s.plays.checks); err != nil {
			log.Printf("Snap: plays: book-checks.json: %v", err)
		}
	}
	if s.plays.checks.Checks == nil {
		s.plays.checks.Checks = map[string]Check{}
	}
}

// mergedBook: the book with one line per company. A company listed twice
// (once as a sponsor, once for a later call) keeps both notes; a skip, or
// Mark's word on either line, holds for the company.
func mergedBook(book []BookCompany) []BookCompany {
	var out []BookCompany
	at := map[string]int{}
	for _, c := range book {
		k := companyKey(c.Name)
		if k == "" {
			continue
		}
		i, ok := at[k]
		if !ok {
			at[k] = len(out)
			out = append(out, c)
			continue
		}
		m := &out[i]
		m.Skip = m.Skip || c.Skip
		if m.Kind != "sponsor" && c.Kind == "sponsor" {
			m.Kind = "sponsor"
		}
		m.Events = append(m.Events, c.Events...)
		if c.Note != "" && !strings.Contains(m.Note, c.Note) {
			m.Note = strings.TrimPrefix(m.Note+" · "+c.Note, " · ")
		}
		if m.Standing == "" {
			m.Standing, m.Why = c.Standing, c.Why
		}
		if m.Domain == "" {
			m.Domain = c.Domain
		}
	}
	return out
}

var yearRE = regexp.MustCompile(`20\d\d(-\d\d)?(-\d\d)?`)

// recency: the latest date known for a company, as text that sorts.
func recency(c BookCompany, ck Check) string {
	best := ck.Last
	for _, t := range append([]string{c.Note}, c.Events...) {
		for _, m := range yearRE.FindAllString(t, -1) {
			if m > best {
				best = m
			}
		}
	}
	return best
}

// LeftOut is a company a play does not write to, and why.
type LeftOut struct{ Name, Why string }

// standing sorts the book into who a play may write to (the best first: who
// paid, then the latest contact), who is left out and why, and who still
// waits for the mail to be read. Without the question routine nothing can be
// read, and an unread company is proposed as before.
func (s *Server) standing(book []BookCompany, now time.Time) (open []BookCompany, out []LeftOut, waiting int) {
	canRead := s.CanAsk()
	s.plays.mu.Lock()
	checks := make(map[string]Check, len(s.plays.checks.Checks))
	for k, v := range s.plays.checks.Checks {
		checks[k] = v
	}
	s.plays.mu.Unlock()
	type ranked struct {
		c    BookCompany
		paid bool
		when string
	}
	var rs []ranked
	for _, c := range book {
		ck := checks[companyKey(c.Name)]
		st, why := c.Standing, c.Why
		if st == "" {
			st, why = ck.Standing, ck.Why
		}
		switch st {
		case "open":
		case "":
			if canRead {
				waiting++
				continue
			}
		default:
			if why == "" {
				why = map[string]string{"host": "hosts, pays no cash", "active": "a deal is under way", "no": "not a target"}[st]
			}
			out = append(out, LeftOut{c.Name, why})
			continue
		}
		if why != "" {
			c.Check = why
			if ck.Contact != "" && c.Standing == "" {
				c.Check += " · write to " + ck.Contact
			}
		}
		rs = append(rs, ranked{c, ck.Paid == "yes", recency(c, ck)})
	}
	rank := func(r ranked) int {
		switch {
		case r.paid:
			return 0
		case r.c.Kind == "sponsor":
			return 1
		}
		return 2
	}
	sort.SliceStable(rs, func(i, j int) bool {
		if a, b := rank(rs[i]), rank(rs[j]); a != b {
			return a < b
		}
		return rs[i].when > rs[j].when
	})
	for _, r := range rs {
		open = append(open, r.c)
	}
	sort.Slice(out, func(i, j int) bool { return companyKey(out[i].Name) < companyKey(out[j].Name) })
	return open, out, waiting
}

// vetTick starts the next mail check when a play is open and somebody in
// the book has not been read, or was read too long ago. One check at a time.
func (s *Server) vetTick(now time.Time) {
	c := s.qq()
	if c.Routine == "" || c.Token == "" {
		return
	}
	book := mergedBook(s.book())
	p := &s.plays
	p.mu.Lock()
	st := &p.checks
	if st.Job.ID != "" && now.Sub(st.Job.At) < vetTimeout || now.Sub(st.Fired) < vetGap {
		p.mu.Unlock()
		return
	}
	var fresh, stale []string
	for _, b := range book {
		if b.Skip || b.Standing != "" {
			continue
		}
		ck, ok := st.Checks[companyKey(b.Name)]
		switch {
		case !ok:
			fresh = append(fresh, b.Name)
		case now.Sub(ck.Checked) > vetFresh:
			stale = append(stale, b.Name)
		}
	}
	names := append(fresh, stale...)
	if len(names) == 0 {
		p.mu.Unlock()
		return
	}
	if len(names) > vetBatch {
		names = names[:vetBatch]
	}
	var rb [6]byte
	rand.Read(rb[:])
	job := vetJob{ID: "vet" + hex.EncodeToString(rb[:]), At: now, Companies: names}
	st.Job, st.Fired = job, now
	writeJSON(s.dir, "book-checks.json", *st)
	p.mu.Unlock()
	text := fmt.Sprintf("%s %s\n\nSnap asks where %d companies stand before it proposes them for outreach: fetch the questions from Snap and do the item with \"mode\": \"vet\" as the instructions that come with it say.", qaMarker, job.ID, len(names))
	if err := s.fireTrigger(c.Routine, c.Token, text); err != nil {
		log.Printf("Snap: plays: mail check: %v", err)
		p.mu.Lock()
		st.Job = vetJob{} // the next round tries again, after the gap
		writeJSON(s.dir, "book-checks.json", *st)
		p.mu.Unlock()
		return
	}
	log.Printf("Snap: plays: mail check asked for %d companies", len(names))
}

// vetAsk is one company in a mail check.
type vetAsk struct {
	Name     string   `json:"name"`
	Domain   string   `json:"domain,omitempty"`
	Listed   string   `json:"listed_as"`
	Events   []string `json:"on_the_page_of,omitempty"`
	Note     string   `json:"earlier_note,omitempty"`
	Searches []string `json:"suggested_searches"`
}

const vetInstructions = `
An item with "mode": "vet" is not Mark's question. Snap is about to propose outreach about sponsoring, and asks where each company in "companies" stands TODAY, from his mailbox and his calls. "listed_as" says why the company is on the list: "sponsor" means its logo was on an event's page (which may have been as the venue's host, a partner or a free slot, not for money), "lead" means it had a call about sponsoring and never bought.
For EACH company read the whole history before you decide: run the suggested searches and your own (the domain on the list may be a logo link, so try the plain company domain; search the people's names once you know them; his sent mail matters most), open the threads about money, hosting or a decision, and the latest contact. Mail Mark sent to many people at once says nothing about a company.
Answer with "verdicts": one object per company, {"company": the name exactly as given, "standing", "paid", "why", "last", "contact"}.
"standing" is one of:
"no": no pitch. They said it is over (will not sponsor or host again, no budget for events as a rule), asked not to be contacted, the company was acquired, closed or stopped spending, or every known address bounces and nobody is left.
"host": they give or may give a venue, and nothing shows they pay money, or they said there is none.
"active": a deal, an invoice or the planning of a coming event with them is agreed or under way in the last 60 days.
"open": a paid offer makes sense: they paid before or showed real interest and nothing later closes the door. "Not this time, maybe next year" is open.
"paid": "yes" when the mail shows an invoice, a contract or a payment for a sponsorship, "no" when it was a venue, a partnership, speakers or a free slot, "unknown" when the mail does not tell.
"why": ONE factual line, at most 160 characters, with the date and who said what, in their words where there are any. When the mailbox holds nothing about the company, say exactly that.
"last": the date of the latest real contact in either direction, YYYY-MM-DD, or "". "contact": the address of the latest person who answered about sponsoring or hosting and has not bounced or left, or "".
Never guess a refusal or a payment. Between "open" and anything else, when unsure, answer "open" and say in "why" what is missing. A vet item needs no "answer", "context" or "sources".`

// vetItems: the mail check waiting for Claude, for GET /api/qa.
func (s *Server) vetItems(now time.Time) []qaItem {
	s.plays.mu.Lock()
	job := s.plays.checks.Job
	s.plays.mu.Unlock()
	if job.ID == "" || now.Sub(job.At) > vetTimeout {
		return nil
	}
	by := map[string]BookCompany{}
	for _, c := range mergedBook(s.book()) {
		by[companyKey(c.Name)] = c
	}
	var asks []vetAsk
	for _, n := range job.Companies {
		c, ok := by[companyKey(n)]
		if !ok {
			continue
		}
		a := vetAsk{Name: c.Name, Domain: c.Domain, Listed: c.Kind, Events: c.Events, Note: c.Note}
		if c.Domain != "" && !strings.Contains(c.Domain, "@") {
			a.Searches = append(a.Searches, "from:"+c.Domain, "in:sent to:"+c.Domain)
		}
		a.Searches = append(a.Searches, fmt.Sprintf("%q (sponsor OR sponsorship OR invoice OR host OR hosting OR budget)", c.Name))
		asks = append(asks, a)
	}
	if len(asks) == 0 {
		return nil
	}
	return []qaItem{{ID: job.ID, Mode: "vet", Question: "Where does each of these companies stand today?", Asked: job.At.In(s.tz).Format("Mon 2 Jan 2006 15:04"), Companies: asks}}
}

// takeVet takes a mail check's answer; it reports whether id was one. Only
// companies that were asked about are kept, and only a known standing.
func (s *Server) takeVet(id string, raw map[string]json.RawMessage) bool {
	p := &s.plays
	p.mu.Lock()
	defer p.mu.Unlock()
	st := &p.checks
	if id == "" || st.Job.ID != id {
		return false
	}
	asked := map[string]string{}
	for _, n := range st.Job.Companies {
		asked[companyKey(n)] = n
	}
	var verdicts []Check
	json.Unmarshal(raw["verdicts"], &verdicts)
	now, kept := s.now(), 0
	for _, v := range verdicts {
		k := companyKey(v.Company)
		name, ok := asked[k]
		v.Standing = strings.ToLower(strings.TrimSpace(v.Standing))
		if !ok || !standings[v.Standing] {
			continue
		}
		v.Company, v.Why, v.Checked = name, clip(strings.TrimSpace(v.Why), 200), now
		st.Checks[k] = v
		kept++
	}
	st.Job = vetJob{}
	writeJSON(s.dir, "book-checks.json", *st)
	log.Printf("Snap: plays: mail check came back for %d of %d companies", kept, len(asked))
	return true
}
