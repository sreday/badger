package snap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Plays (Marek 2026-12-09): "connecting these loose ends... propose to send
// the conferences to past sponsors when new ones are announced, when a
// quarter comes to an end and ESPECIALLY when a year is closing and people
// plan budget for the next year."
//
// Everything else in Snap starts with a mail that arrived. A play starts
// with the calendar. Snap proposes it in the Plays menu; nothing is drafted
// until Mark asks, and then it is the usual many-drafts job (jobs.go): one
// draft per company, ten companies at a time.
//
//   - A new event: an event folder Snap has not seen before appears on a
//     site. Open for 30 days.
//   - A quarter closing: from 21 days before its end until 14 days after,
//     with the next quarter's events. The first quarter's opens on
//     1 January: December belongs to the year's close.
//   - The year: budgets being written (1 October), the year closing
//     (1 December) and new budgets live (5 January), each with that year's
//     events.
//
// Who is written to: the book (DATA_DIR/snap/book.json, a private file on
// the server: companies that sponsored or that talked to Mark and never
// bought) and Snap's own sponsor threads that went quiet. Being in the book
// is not enough: the mail with a company is read before it is proposed, and
// only a company where a paid offer still makes sense is (standing.go).
// This repo is public: the book is never committed.

const (
	playBatch     = 10                  // companies per draft job
	playQuiet     = 21 * 24 * time.Hour // a company Mark and they exchanged mail with this recently waits
	playEventOpen = 30 * 24 * time.Hour
	playLater     = 7 * 24 * time.Hour
)

// Play is one proposal, kept in plays.json.
type Play struct {
	ID     string      `json:"id"`  // short, for the address
	Key    string      `json:"key"` // "year-close:2027", "quarter:2027Q2", "event:owner/repo/2027-lisbon-q3"
	Kind   string      `json:"kind"`
	Opens  time.Time   `json:"opens"`
	Closes time.Time   `json:"closes"`
	Done   time.Time   `json:"done,omitempty"`
	Later  time.Time   `json:"later,omitempty"`
	Asked  []time.Time `json:"asked,omitempty"` // each batch handed to Claude
	Sent   []string    `json:"sent,omitempty"`  // company keys already handed out
}

type playState struct {
	Seen  map[string]time.Time `json:"seen"` // event folders Snap has seen
	Plays []Play               `json:"plays"`
}

// BookCompany is one line of the private book.
type BookCompany struct {
	Name   string   `json:"name"`
	Domain string   `json:"domain,omitempty"`
	Kind   string   `json:"kind"`             // "sponsor" (paid or hosted before) or "lead" (talked, never bought)
	Events []string `json:"events,omitempty"` // what they sponsored
	Note   string   `json:"note,omitempty"`   // one line for the drafter: last call, why it stalled, who to write to
	Skip   bool     `json:"skip,omitempty"`   // never in a play
	// Mark's own word on where the company stands (standing.go): open,
	// active, host or no, and one line of why. It wins over what the mail says.
	Standing string `json:"standing,omitempty"`
	Why      string `json:"why,omitempty"`
	Check    string `json:"-"` // where it stands and why, for the drafter
}

type plays struct {
	mu     sync.Mutex
	st     playState
	drafts map[string][]string // Gmail draft id -> the domains it is addressed to (waitingDrafts)
	checks checkState          // what the mail says about each company (standing.go)
}

func (s *Server) loadPlays() {
	if data, err := os.ReadFile(filepath.Join(s.dir, "plays.json")); err == nil {
		json.Unmarshal(data, &s.plays.st)
	}
	s.loadChecks()
}

func (s *Server) book() []BookCompany {
	var b struct {
		Companies []BookCompany `json:"companies"`
	}
	if data, err := os.ReadFile(filepath.Join(s.dir, "book.json")); err == nil {
		if err := json.Unmarshal(data, &b); err != nil {
			log.Printf("Snap: plays: book.json: %v", err)
		}
	}
	return b.Companies
}

func playID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:5])
}

// quarter: the year and quarter (1 to 4) of t, and the first day of the next one.
func quarter(t time.Time) (y, q int, next time.Time) {
	y, q = t.Year(), (int(t.Month())-1)/3+1
	return y, q, time.Date(y, time.Month(q*3+1), 1, 0, 0, 0, 0, t.Location())
}

// calendarPlays: the plays the calendar opens around now, whether or not
// there are events to offer.
func calendarPlays(now time.Time) []Play {
	loc := now.Location()
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, loc) }
	y, q, next := quarter(now)
	var out []Play
	add := func(kind, key string, opens, closes time.Time) {
		if !now.Before(opens) && now.Before(closes) {
			out = append(out, Play{ID: playID(key), Key: key, Kind: kind, Opens: opens, Closes: closes})
		}
	}
	add("year-plan", fmt.Sprintf("year-plan:%d", y+1), day(y, 10, 1), day(y, 12, 1))
	add("year-close", fmt.Sprintf("year-close:%d", y+1), day(y, 12, 1), day(y+1, 1, 1))
	add("year-open", fmt.Sprintf("year-open:%d", y), day(y, 1, 5), day(y, 2, 1))
	// A quarter's play runs from three weeks before the quarter starts until
	// two weeks into it. The first quarter's waits for 1 January: December
	// belongs to the year's close.
	for _, start := range []time.Time{day(y, time.Month(q*3-2), 1), next} {
		sy, sq, _ := quarter(start)
		opens := start.AddDate(0, 0, -21)
		if sq == 1 {
			opens = start
		}
		add("quarter", fmt.Sprintf("quarter:%dQ%d", sy, sq), opens, start.AddDate(0, 0, 14))
	}
	return out
}

// playEvents: the upcoming events a play offers.
func playEvents(p Play, list []Lineup, now time.Time) []Lineup {
	var out []Lineup
	for _, l := range list {
		if l.Start.IsZero() || l.Brand == "" || !l.Start.After(now) {
			continue
		}
		ok := false
		switch p.Kind {
		case "event":
			ok = p.Key == "event:"+l.Repo+"/"+l.Dir
		case "quarter":
			y, q, _ := quarter(l.Start)
			ok = p.Key == fmt.Sprintf("quarter:%dQ%d", y, q)
		default: // the year's plays
			ok = strings.HasSuffix(p.Key, fmt.Sprintf(":%d", l.Start.Year()))
		}
		if ok {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// waitingDrafts keeps the list of who has a draft waiting in Gmail, whoever
// wrote it (Marek 2026-12-10: "do not redo what is done"). Only drafts not
// seen before are read; a failed listing keeps the last list.
func (s *Server) waitingDrafts() {
	if s.gmail == nil {
		return
	}
	if email, _ := s.google.Connected(); email == "" {
		return
	}
	var r struct {
		Drafts []struct {
			ID string `json:"id"`
		} `json:"drafts"`
	}
	if err := s.gmail.get("/drafts", url.Values{"maxResults": {"500"}}, &r); err != nil {
		log.Printf("Snap: plays: listing drafts: %v", err)
		return
	}
	p := &s.plays
	p.mu.Lock()
	old := p.drafts
	p.mu.Unlock()
	now := make(map[string][]string, len(r.Drafts))
	for _, d := range r.Drafts {
		if doms, ok := old[d.ID]; ok {
			now[d.ID] = doms
			continue
		}
		var m struct {
			Message gMessage `json:"message"`
		}
		if s.gmail.get("/drafts/"+url.PathEscape(d.ID), url.Values{"format": {"metadata"}}, &m) != nil {
			continue // read on the next round
		}
		doms := []string{}
		for _, h := range m.Message.Payload.Headers {
			if k := strings.ToLower(h.Name); k == "to" || k == "cc" {
				if as, err := mail.ParseAddressList(h.Value); err == nil {
					for _, a := range as {
						doms = append(doms, domainOf(a.Address))
					}
				}
			}
		}
		now[d.ID] = doms
	}
	p.mu.Lock()
	p.drafts = now
	p.mu.Unlock()
}

// playsTick opens what the calendar and the event list call for. Called
// after every full read; cheap, and it writes only when something changed.
func (s *Server) playsTick(now time.Time) {
	s.waitingDrafts()
	list, _ := s.lineups.Get(now)
	p := &s.plays
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := false
	have := map[string]bool{}
	for _, x := range p.st.Plays {
		have[x.Key] = true
	}
	if len(list) > 0 {
		first := p.st.Seen == nil // the first look: everything on the sites is old news
		if first {
			p.st.Seen = map[string]time.Time{}
		}
		for _, l := range list {
			k := l.Repo + "/" + l.Dir
			if _, ok := p.st.Seen[k]; ok {
				continue
			}
			p.st.Seen[k], changed = now, true
			if !first && l.Brand != "" && l.Start.After(now) {
				key := "event:" + k
				p.st.Plays = append(p.st.Plays, Play{ID: playID(key), Key: key, Kind: "event", Opens: now, Closes: now.Add(playEventOpen)})
				have[key] = true
			}
		}
	}
	for _, c := range calendarPlays(now.In(s.tz)) {
		if !have[c.Key] {
			p.st.Plays = append(p.st.Plays, c)
			changed = true
		}
	}
	// Plays closed for more than a year are forgotten.
	keep := p.st.Plays[:0]
	for _, x := range p.st.Plays {
		if now.Sub(x.Closes) < 365*24*time.Hour {
			keep = append(keep, x)
		} else {
			changed = true
		}
	}
	p.st.Plays = keep
	if changed {
		writeJSON(s.dir, "plays.json", p.st)
	}
	due := false // a play with something to offer is open: the book is read against the mail
	for _, x := range p.st.Plays {
		if x.Done.IsZero() && !now.Before(x.Opens) && now.Before(x.Closes) && len(playEvents(x, list, now)) > 0 {
			due = true
		}
	}
	if due {
		s.spawn("snap: mail check", func() { s.vetTick(now) })
	}
}

// playAudience: who a play may write to: the companies of the book where a
// paid offer makes sense, the best first, then Snap's own sponsor threads
// that went quiet. busy holds the companies that wait because mail went
// either way in the last three weeks or a draft to them waits in Gmail.
// left: who is not written to and why. waiting: how many the mail has not
// been read for yet.
func (s *Server) playAudience(now time.Time) (out []BookCompany, busy map[string]bool, left []LeftOut, waiting int) {
	busy = map[string]bool{}
	seen := map[string]bool{}
	var book []BookCompany
	byDomain := map[string]string{} // a book company's domain -> its key
	for _, c := range mergedBook(s.book()) {
		k := companyKey(c.Name)
		seen[k] = true
		if c.Skip {
			continue
		}
		book = append(book, c)
		if c.Domain != "" {
			byDomain[strings.ToLower(c.Domain)] = k
		}
	}
	out, left, waiting = s.standing(book, now)
	s.plays.mu.Lock()
	for _, doms := range s.plays.drafts { // a draft already waits for them
		for _, d := range doms {
			if k, ok := byDomain[d]; ok {
				busy[k] = true
			}
		}
	}
	s.plays.mu.Unlock()
	threads := s.store.All()
	sort.Slice(threads, func(i, j int) bool { return threads[i].LastAt.After(threads[j].LastAt) })
	for _, t := range threads {
		recent := now.Sub(t.LastAt) < playQuiet
		if recent {
			for _, p := range t.People {
				if k, ok := byDomain[domainOf(p.Email)]; ok {
					busy[k] = true
				}
			}
		}
		if t.Company == "" || t.Internal || !t.ByClaude() {
			continue
		}
		k := companyKey(t.Company)
		if recent {
			busy[k] = true
		}
		money := t.Category == "sponsors" || t.MovedTo == "sponsors"
		if !money || t.MovedTo != "" && t.MovedTo != "sponsors" || t.DeadEnd || t.NoBudget || !t.Loose || seen[k] {
			continue
		}
		seen[k] = true // Claude read this thread already: its card is the check
		out = append(out, BookCompany{Name: t.Company, Kind: "lead", Note: clip(t.Label, 120)})
	}
	return out, busy, left, waiting
}

// playNext: the next batch of a play, and how many are left after it.
func playNext(p Play, all []BookCompany, busy map[string]bool) (batch []BookCompany, left int) {
	sent := map[string]bool{}
	for _, k := range p.Sent {
		sent[k] = true
	}
	for _, c := range all {
		k := companyKey(c.Name)
		if sent[k] || busy[k] {
			continue
		}
		if len(batch) < playBatch {
			batch = append(batch, c)
		} else {
			left++
		}
	}
	return batch, left
}

func eventLine(l Lineup, tz *time.Location) string {
	return fmt.Sprintf("%s %s, %s", l.Brand, l.City, l.Start.In(tz).Format("2 Jan 2006"))
}

// playWords: the title and the one line of why now.
func playWords(p Play, events []Lineup, tz *time.Location) (title, why string) {
	year := p.Key[strings.LastIndex(p.Key, ":")+1:]
	switch p.Kind {
	case "event":
		if len(events) > 0 {
			return eventLine(events[0], tz) + " is announced", "A new event is on the site. Past sponsors and open leads hear it from you first."
		}
		return "A new event is announced", ""
	case "quarter":
		return "The quarter is closing: offer " + strings.Replace(year, "Q", " Q", 1), "Budgets left over get spent now and next quarter's get planned."
	case "year-plan":
		return "Budgets for " + year + " are being written", "October and November are when next year's event money is set. Be in the plan."
	case "year-close":
		return "The year is closing: the " + year + " menu", "Last weeks to get into next year's budget, and to catch money that must be spent before 31 December."
	case "year-open":
		return "New budgets are live: " + year, "Whoever said \"next year\" can say yes now."
	}
	return p.Key, ""
}

// playBrief is what the draft routine gets (the house notes and the events
// list follow it, as for every many-drafts request).
func playBrief(title, why string, events []Lineup, batch []BookCompany, tz *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "A PLAY FROM SNAP: %s. %s\n\n", title, why)
	b.WriteString("Write ONE DRAFT PER COMPANY for the companies listed below, and only for them. Each is a past sponsor or a company that talked to Mark about sponsoring and never bought.\n\n")
	b.WriteString("EVENTS TO OFFER (the sponsorship page of each is <site>/<folder>/sponsorship):\n")
	for _, l := range events {
		fmt.Fprintf(&b, "- %s (folder %s)\n", eventLine(l, tz), l.Dir)
	}
	b.WriteString("\nCOMPANIES:\n")
	for _, c := range batch {
		line := "- " + c.Name
		if c.Domain != "" {
			line += " (" + c.Domain + ")"
		}
		if c.Kind == "sponsor" {
			line += " · past sponsor"
			if len(c.Events) > 0 {
				line += " of " + strings.Join(c.Events, ", ")
			}
		} else {
			line += " · talked, never bought"
		}
		if c.Note != "" {
			line += " · " + c.Note
		}
		if c.Check != "" {
			line += " · where it stands, from the mail: " + c.Check
		}
		b.WriteString(line + "\n")
	}
	b.WriteString(`
FOR EACH COMPANY, in this order:
1. Read the whole history first: every thread with their domain and people, Mark's sent mail, call notes. Find who to write to today (the latest person who answered; a bounced address is never used), what they bought or wanted, and why it stopped.
2. SKIP the company, and say so in your final line, when: Mark or they wrote in the last 21 days; a draft to them already sits in Gmail; a deal for one of these events is agreed or under way; they asked not to be contacted; no working address is left; their own words say it is over and nothing later reopened it; the company was acquired, closed or stopped spending on events; it only ever gave a venue and never paid (a host is asked about hosting, by Mark, not sent a paid menu). "Where it stands" on a line above is what an earlier read of the mail found: your own read of the whole history wins when it is newer or says otherwise, and then say so in your final line.
3. Pick the one to four events from the list that fit what the company sells and where its people are. Never the whole list.
4. Write it short: the event or call you both remember in one line, the picked events with date and sponsorship page link, and ONE direct question that is easy to answer. When their own words say why it stopped, the offer answers that reason.
5. A reply in their latest thread when it is under 60 days old, otherwise a new email.

End with one line per skipped company and why.`)
	return b.String()
}

// PlayRow is one open play in the Plays menu.
type PlayRow struct {
	ID, Title, Why, Events, Until, Progress, Next string
	N                                             int // companies in the next batch
	Asked                                         string
	Out                                           string // who is left out, and why
	Reading                                       string // how many wait for the mail to be read
}

func (s *Server) playRows(now time.Time) []PlayRow {
	list, _ := s.lineups.Get(now)
	p := &s.plays
	p.mu.Lock()
	open := make([]Play, 0, len(p.st.Plays))
	for _, x := range p.st.Plays {
		if x.Done.IsZero() && !now.Before(x.Opens) && now.Before(x.Closes) && !x.Later.After(now) {
			open = append(open, x)
		}
	}
	p.mu.Unlock()
	if len(open) == 0 {
		return nil
	}
	all, busy, left, waiting := s.playAudience(now)
	var outs []string
	for _, l := range left {
		outs = append(outs, l.Name+" ("+l.Why+")")
	}
	rank := map[string]int{"year-close": 0, "year-plan": 1, "year-open": 2, "quarter": 3, "event": 4}
	sort.SliceStable(open, func(i, j int) bool { return rank[open[i].Kind] < rank[open[j].Kind] })
	var out []PlayRow
	for _, x := range open {
		events := playEvents(x, list, now)
		if len(events) == 0 {
			continue // nothing to offer yet
		}
		batch, left := playNext(x, all, busy)
		r := PlayRow{ID: x.ID, N: len(batch), Until: x.Closes.Add(-time.Second).In(s.tz).Format("2 Jan")}
		r.Title, r.Why = playWords(x, events, s.tz)
		var names []string
		for _, l := range events {
			names = append(names, l.Brand+" "+l.City+" "+l.Start.In(s.tz).Format("2 Jan"))
		}
		r.Events = clip(strings.Join(names, " · "), 400)
		r.Progress = fmt.Sprintf("%d of %d companies handed to Claude", len(x.Sent), len(x.Sent)+len(batch)+left)
		if len(batch) > 0 {
			var next []string
			for _, c := range batch {
				next = append(next, c.Name)
			}
			r.Next = "Next: " + strings.Join(next, ", ")
		}
		if n := len(x.Asked); n > 0 {
			r.Asked = "last asked " + x.Asked[n-1].In(s.tz).Format("2 Jan, 15:04")
		}
		if len(outs) > 0 {
			r.Out = clip(fmt.Sprintf("Left out (%d): %s", len(outs), strings.Join(outs, " · ")), 4000)
		}
		if waiting > 0 {
			r.Reading = fmt.Sprintf("%d more wait until Claude has read the mail with them", waiting)
		}
		out = append(out, r)
	}
	return out
}

// handlePlay: POST /admin/play/{id}/{what}: draft (the next batch), later
// (a week) or done.
func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	id, what, now := r.PathValue("id"), r.PathValue("what"), s.now()
	p := &s.plays
	find := func() *Play {
		for i := range p.st.Plays {
			if p.st.Plays[i].ID == id {
				return &p.st.Plays[i]
			}
		}
		return nil
	}
	p.mu.Lock()
	x := find()
	if x == nil {
		p.mu.Unlock()
		http.Error(w, "No such play", http.StatusNotFound)
		return
	}
	switch what {
	case "later":
		x.Later = now.Add(playLater)
	case "done":
		x.Done = now
	}
	play := *x
	if what != "draft" {
		writeJSON(s.dir, "plays.json", p.st)
		p.mu.Unlock()
		back(w, r)
		return
	}
	p.mu.Unlock()

	list, _ := s.lineups.Get(now)
	events := playEvents(play, list, now)
	all, busy, _, _ := s.playAudience(now)
	batch, _ := playNext(play, all, busy)
	if len(events) == 0 || len(batch) == 0 {
		http.Error(w, "Nobody left to write to for this play", http.StatusConflict)
		return
	}
	title, why := playWords(play, events, s.tz)
	label := fmt.Sprintf("Play: %s (%d companies)", title, len(batch))
	if _, err := s.startCompose(playBrief(title, why, events, batch, s.tz), label, nil, func(c *Compose) { c.Many = true }); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	p.mu.Lock()
	if x := find(); x != nil {
		for _, c := range batch {
			x.Sent = append(x.Sent, companyKey(c.Name))
		}
		x.Asked = append(x.Asked, now)
		writeJSON(s.dir, "plays.json", p.st)
	}
	p.mu.Unlock()
	log.Printf("Snap: play %s: %d companies handed to Claude", play.Key, len(batch))
	back(w, r)
}
