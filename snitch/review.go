package snitch

import (
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The weekly review (Marek 2026-11-29): when a week is over, Snitch looks
// at what was planned and what happened, and says what it will change for
// the weeks after it. Every change is one line with a tick; what stays
// ticked is applied on Monday morning, what is unticked stays as it was. A
// change turned down twice is not offered again. No model is involved: it
// is all counted from the board and the workers' clocks.

type Review struct {
	Week    string
	Made    time.Time
	Applied time.Time
	People  []reviewPerson
	Items   []*reviewItem
	// Notes: what was noticed but is left alone (one run only, a time
	// missed, a change already turned down twice).
	Notes []string
}

type reviewPerson struct {
	Name  string
	Lines []string
}

type reviewItem struct {
	ID      string
	Kind    string // minutes rate carry slip
	Key     string // what a refusal is counted against
	Text    string
	Why     string
	On      bool
	Mission string
	Event   string
	Person  string
	Minutes int
	Rate    float64
	Note    string
	Where   string
	Link    string
	Task    *Task  // slip: the task to put back
	Orig    string // slip: the unfinished task's own id
}

// carry is what a mission's next copies start with.
type carry struct{ Note, Where, Link string }

// Learned is what the reviews changed for good.
type Learned struct {
	Minutes  map[string]int   // mission -> the length it lands with
	Carry    map[string]carry // mission|event -> note, place and link
	Declined map[string]int   // kind|mission -> times turned down
}

func (l *Learned) init() {
	if l.Minutes == nil {
		l.Minutes = map[string]int{}
	}
	if l.Carry == nil {
		l.Carry = map[string]carry{}
	}
	if l.Declined == nil {
		l.Declined = map[string]int{}
	}
}

func (s *Server) saveLearned() {
	if !s.testing {
		writeJSON(filepath.Join(s.dir, "learned.json"), s.learned)
	}
}

func (s *Server) reviewPath(week string) string {
	return filepath.Join(s.dir, "reviews", week+".json")
}

// weekOver: Friday 18:00 UTC of that week has passed.
func weekOver(week string, now time.Time) bool {
	mon, ok := mondayOf(week)
	return ok && !now.UTC().Before(mon.AddDate(0, 0, 4).Add(18*time.Hour))
}

// review returns the week's review: the kept one, or a new one when the
// week is over and something was planned on it.
func (s *Server) review(week string, now time.Time) *Review {
	if s.testing {
		if rv := s.shadow.reviews[week]; rv != nil {
			return rv
		}
	}
	var rv Review
	if readJSON(s.reviewPath(week), &rv) && rv.Week == week {
		return &rv
	}
	if !weekOver(week, now) {
		return nil
	}
	out := s.buildReview(week, now)
	if out == nil {
		return nil
	}
	s.saveReview(out)
	return out
}

func (s *Server) saveReview(rv *Review) {
	if s.testing {
		s.shadow.reviews[rv.Week] = rv
		return
	}
	writeJSON(s.reviewPath(rv.Week), rv)
}

func (s *Server) buildReview(week string, now time.Time) *Review {
	rv := &Review{Week: week, Made: now}
	type run struct {
		t     *Task
		spent int
	}
	runs := map[string][]run{} // mission -> finished runs
	var order []string
	add := func(it *reviewItem) {
		if s.learned.Declined[it.Key] >= 2 {
			rv.Notes = append(rv.Notes, "Not offered again, turned down twice: "+strings.ToLower(it.Text[:1])+it.Text[1:]+".")
			return
		}
		it.ID, it.On = newID(), true
		rv.Items = append(rv.Items, it)
	}
	any := false
	for _, p := range s.st.people {
		w := s.st.week(p.ID, week)
		if len(w.Tasks) == 0 {
			continue
		}
		any = true
		loc := s.personTZ(p)
		given, spent, done, never, late := 0, 0, 0, 0, 0
		asked, counted := 0, 0
		var slipped []*Task
		var over, quick []string
		for _, t := range w.Tasks {
			sp := int(t.Spent(now).Minutes())
			given, spent = given+t.Minutes, spent+sp
			if m, ok := s.mission(t.Mission); ok && t.Done && t.DoneQty > 0 {
				asked, counted = asked+s.quantity(t, m), counted+t.DoneQty
			}
			switch {
			case t.Done:
				done++
				switch {
				case sp > t.Minutes+t.Minutes/4 && sp-t.Minutes >= 10:
					over = append(over, fmt.Sprintf("%s (%s against %s)", s.gist(t), fmtMin(sp), fmtMin(t.Minutes)))
				case sp > 0 && sp < t.Minutes/2:
					quick = append(quick, fmt.Sprintf("%s (%s against %s)", s.gist(t), fmtMin(sp), fmtMin(t.Minutes)))
				}
				if sp > 0 {
					if _, ok := runs[t.Mission]; !ok {
						order = append(order, t.Mission)
					}
					runs[t.Mission] = append(runs[t.Mission], run{t, sp})
				}
			default:
				if !t.Started() {
					never++
				}
				slipped = append(slipped, t)
			}
			if t.TimeOn && t.Started() {
				mon, _ := mondayOf(week)
				if d := t.Segs[0].From.Sub(taskInstant(t, mon.AddDate(0, 0, t.Day), loc)); d > time.Hour || d < -time.Hour {
					late++
				}
			}
		}
		rp := reviewPerson{Name: p.Name}
		rp.Lines = append(rp.Lines, fmt.Sprintf("Given %s, logged %s.", fmtMin(given), fmtMin(spent)))
		rp.Lines = append(rp.Lines, fmt.Sprintf("%d of %d tasks finished%s.", done, len(w.Tasks), map[bool]string{true: fmt.Sprintf(", %d never started", never), false: ""}[never > 0]))
		if late > 0 {
			rp.Lines = append(rp.Lines, fmt.Sprintf("%d time-sensitive task(s) started more than an hour off their time.", late))
			rv.Notes = append(rv.Notes, fmt.Sprintf("%s started %d time-sensitive task(s) more than an hour off their time. The times stay as they are.", p.Name, late))
		}
		if len(over) > 0 {
			rp.Lines = append(rp.Lines, "Took longer than given: "+strings.Join(over, ", ")+".")
		}
		if len(quick) > 0 {
			rp.Lines = append(rp.Lines, "Done in under half the time: "+strings.Join(quick, ", ")+".")
		}
		if asked > 0 {
			rp.Lines = append(rp.Lines, fmt.Sprintf("Counted %d where %d were asked for.", counted, asked))
		}
		if len(slipped) > 0 {
			var names []string
			for _, t := range slipped {
				names = append(names, s.gist(t))
			}
			rp.Lines = append(rp.Lines, "Not finished: "+strings.Join(names, ", ")+".")
		}
		rv.People = append(rv.People, rp)

		next := s.st.week(p.ID, weekAfter(week))
		for _, t := range slipped {
			dup := false
			for _, o := range next.Tasks {
				dup = dup || (o.Mission == t.Mission && o.Event == t.Event)
			}
			if dup {
				continue
			}
			state := "was started but not finished"
			if !t.Started() {
				state = "was never started"
			}
			c := copyTask(t)
			c.Segs, c.Done, c.DoneAt, c.DoneNote, c.DoneLink = nil, false, time.Time{}, "", ""
			add(&reviewItem{Kind: "slip", Key: "slip|" + t.Mission, Mission: t.Mission, Event: t.Event, Person: p.ID, Task: c, Orig: t.ID,
				Text: fmt.Sprintf("Put \"%s\" back on %s's next week", s.gist(t), p.Name), Why: "It " + state + " (" + dayNames[t.Day] + ")."})
		}

		// What Mark wrote or corrected on a repeating mission goes on its next copies.
		seen := map[string]bool{}
		for i := len(w.Tasks) - 1; i >= 0; i-- {
			t := w.Tasks[i]
			m, ok := s.mission(t.Mission)
			key := t.Mission + "|" + t.Event
			if !ok || m.Repeat == "" || seen[key] {
				continue
			}
			seen[key] = true
			c := carry{Note: t.Note, Where: t.Where}
			if len(t.Links) > 0 && t.Links[0].Label == "Link" { // typed on the strip, not the catalogue's
				c.Link = t.Links[0].URL
			}
			if c == (carry{}) || c == s.learned.Carry[key] {
				continue
			}
			var parts []string
			if c.Note != "" {
				parts = append(parts, "note \""+c.Note+"\"")
			}
			if c.Where != "" {
				parts = append(parts, "where: "+c.Where)
			}
			if c.Link != "" {
				parts = append(parts, "link "+linkText(c.Link))
			}
			add(&reviewItem{Kind: "carry", Key: "carry|" + t.Mission, Mission: t.Mission, Event: t.Event, Note: c.Note, Where: c.Where, Link: c.Link,
				Text: fmt.Sprintf("New \"%s\" tasks start with: %s", s.gist(t), strings.Join(parts, "; ")), Why: "Taken from " + p.Name + "'s " + dayNames[t.Day] + "."})
		}
	}
	if !any {
		return nil
	}

	for _, id := range order {
		rs := runs[id]
		m, ok := s.mission(id)
		if ok && len(rs) == 1 {
			if r := rs[0]; r.spent >= r.t.Minutes*3/2 || r.spent <= r.t.Minutes/2 {
				rv.Notes = append(rv.Notes, fmt.Sprintf("\"%s\" took %s against %s given. One run isn't enough to change its length.", m.short(), fmtMin(r.spent), fmtMin(r.t.Minutes)))
			}
		}
		if !ok || len(rs) < 2 {
			continue
		}
		spent, given, qty, qspent := 0, 0, 0, 0
		var each []string
		for _, r := range rs {
			spent, given = spent+r.spent, given+r.t.Minutes
			each = append(each, fmtMin(r.spent))
			if r.t.DoneQty > 0 {
				qty, qspent = qty+r.t.DoneQty, qspent+r.spent
			}
		}
		// The length a new one lands with: the usual time it took, in half hours.
		avg := (spent/len(rs) + 15) / 30 * 30
		avg = max(30, min(480, avg))
		if avg != m.Minutes {
			add(&reviewItem{Kind: "minutes", Key: "minutes|" + id, Mission: id, Minutes: avg,
				Text: fmt.Sprintf("\"%s\" lands as %s instead of %s", m.short(), fmtMin(avg), fmtMin(m.Minutes)),
				Why:  fmt.Sprintf("%d finished runs took %s.", len(rs), strings.Join(each, ", "))})
		}
		// How many fit in half an hour, from what the workers counted.
		if qty > 0 && qspent > 0 {
			rate := float64(qty) * 30 / float64(qspent)
			cur := s.st.rates[id]
			if cur == 0 {
				cur = m.Per30
			}
			if cur == 0 || rate < cur*.85 || rate > cur*1.15 {
				unit := m.Unit
				if unit == "" {
					unit = "done"
				}
				add(&reviewItem{Kind: "rate", Key: "rate|" + id, Mission: id, Rate: rate,
					Text: rateText(m.short(), rate, cur, unit),
					Why:  fmt.Sprintf("%d %s were reported in %s of work.", qty, unit, fmtMin(qspent))})
			}
		}
	}
	// Tasks typed by hand this week: Claude tidies their names, and the
	// renames join this review when its answer comes.
	typed := false
	if mon, ok := mondayOf(week); ok {
		for _, m := range s.st.custom {
			typed = typed || (!m.Added.Before(mon) && m.Added.Before(mon.AddDate(0, 0, 7)))
		}
	}
	if typed {
		s.addJob(&Job{Kind: "tidy", Week: week, Auto: true}, now)
	}
	// What was let go this week.
	for _, b := range s.st.bins {
		if b.Week == week {
			rv.Notes = append(rv.Notes, fmt.Sprintf("\"%s\" was put in the bin this week: it is no longer offered.", b.Name))
		}
	}
	return rv
}

// tidied adds Claude's renames of the week's hand-typed tasks to its
// review, as lines to tick like the others.
func (s *Server) tidied(week string, names map[string]string, now time.Time) int {
	rv := s.review(week, now)
	if rv == nil || !rv.Applied.IsZero() {
		return 0
	}
	n := 0
	for _, m := range s.st.custom {
		name := strings.TrimSpace(names[m.ID])
		if name == "" || name == m.Name || len(name) > 80 {
			continue
		}
		rv.Items = append(rv.Items, &reviewItem{ID: newID(), Kind: "rename", Key: "rename|" + m.ID, Mission: m.ID, Note: name, On: true,
			Text: fmt.Sprintf("Rename the task \"%s\" to \"%s\"", m.Name, name), Why: "It was typed by hand this week; tidied to read like the others."})
		n++
	}
	if n > 0 {
		s.saveReview(rv)
	}
	return n
}

func weekAfter(week string) string {
	mon, _ := mondayOf(week)
	return weekID(mon.AddDate(0, 0, 7))
}

// applyReview does what is still ticked and counts what was turned down.
func (s *Server) applyReview(rv *Review, now time.Time) {
	if !rv.Applied.IsZero() {
		return
	}
	for _, it := range rv.Items {
		if !it.On {
			if it.Kind != "slip" {
				s.learned.Declined[it.Key]++
			}
			continue
		}
		switch it.Kind {
		case "minutes":
			s.learned.Minutes[it.Mission] = it.Minutes
		case "rate":
			s.st.rates[it.Mission] = it.Rate
			s.st.saveRates()
		case "carry":
			s.learned.Carry[it.Mission+"|"+it.Event] = carry{it.Note, it.Where, it.Link}
		case "rename":
			for i := range s.st.custom {
				if s.st.custom[i].ID == it.Mission {
					s.st.custom[i].Name = it.Note
				}
			}
			s.st.saveCustom()
		case "slip":
			p, ok := s.st.person(it.Person)
			if !ok || it.Task == nil {
				continue
			}
			// Finished after the review was written (a late Friday): nothing to put back.
			if o := s.st.week(p.ID, rv.Week).task(it.Orig); o != nil && o.Done {
				continue
			}
			wid := weekAfter(rv.Week)
			w := s.st.week(p.ID, wid)
			for d := 0; d < 5; d++ {
				if s.frozen(p, w, d, now) {
					continue
				}
				at, length, ok := w.fit(d, 0, it.Task.Minutes, nil, s.st.dayCap(p.ID, wid))
				if !ok || length < it.Task.Minutes {
					continue
				}
				c := copyTask(it.Task)
				c.ID, c.Day, c.Start, c.Minutes = newID(), d, at, length
				w.Tasks = append(w.Tasks, c)
				s.st.saveWeek(w)
				break
			}
		}
	}
	rv.Applied = now
	s.saveLearned()
	s.saveReview(rv)
}

// dueReviews: last week's review is written once the week is over, and
// applied on Monday from 06:00 UTC.
func (s *Server) dueReviews(now time.Time) {
	u := now.UTC()
	if rv := s.review(weekID(u), now); rv != nil {
		return // this week is over: its review waits for Monday
	}
	if u.Weekday() == time.Monday && u.Hour() < 6 {
		return
	}
	if rv := s.review(weekID(u.AddDate(0, 0, -7)), now); rv != nil && rv.Applied.IsZero() {
		s.applyReview(rv, now)
	}
}

type reviewView struct {
	Base, Version string
	W, Label      string
	Prev, Next    string
	R             *Review
	Pending       bool   // the week isn't over yet
	When          string // when it will be applied, or when it was
}

func (s *Server) reviewWeek(r *http.Request, now time.Time) string {
	if _, ok := mondayOf(r.FormValue("w")); ok {
		return r.FormValue("w")
	}
	wid := weekID(now.UTC())
	if !weekOver(wid, now) {
		wid = weekID(now.UTC().AddDate(0, 0, -7))
	}
	return wid
}

func (s *Server) handleReview(rw http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.testMode(r)()
	now := s.now()
	wid := s.reviewWeek(r, now)
	mon, _ := mondayOf(wid)
	v := reviewView{Base: s.cfg.Base, Version: s.cfg.Version, W: wid, Label: weekLabel(mon),
		Prev: weekID(mon.AddDate(0, 0, -7)), Next: weekID(mon.AddDate(0, 0, 7)), Pending: !weekOver(wid, now)}
	v.R = s.review(wid, now)
	if v.R != nil {
		if v.R.Applied.IsZero() {
			v.When = "Applied on " + mon.AddDate(0, 0, 7).Format("Monday 2 January") + ", 06:00 UTC"
		} else {
			v.When = "Applied " + v.R.Applied.In(s.tz).Format("Mon 2 Jan, 15:04")
		}
	}
	switch {
	case strings.HasSuffix(r.URL.Path, ".txt"):
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("Content-Disposition", "attachment; filename=\"snitch-review-"+wid+".txt\"")
		rw.Write([]byte(docText(reviewDoc(wid, v.R, v.When))))
		return
	case strings.HasSuffix(r.URL.Path, ".pdf"):
		name, lines := "snitch-review-"+wid, reviewDoc(wid, v.R, v.When)
		if r.FormValue("all") == "1" {
			name, lines = "snitch-reviews-all", nil
			files, _ := filepath.Glob(filepath.Join(s.dir, "reviews", "*.json"))
			sort.Sort(sort.Reverse(sort.StringSlice(files))) // the newest week first
			for _, f := range files {
				var rv Review
				if !readJSON(f, &rv) || rv.Week == "" {
					continue
				}
				when := "Not applied yet"
				if !rv.Applied.IsZero() {
					when = "Applied " + rv.Applied.In(s.tz).Format("Mon 2 Jan, 15:04")
				}
				doc := reviewDoc(rv.Week, &rv, when)
				doc[0].Break = true
				lines = append(lines, doc...)
			}
			if len(lines) == 0 {
				lines = []pdfLine{{Text: "Snitch weekly reviews", Style: 1}, {Text: "No week has been reviewed yet."}}
			}
		}
		rw.Header().Set("Content-Type", "application/pdf")
		rw.Header().Set("Content-Disposition", "attachment; filename=\""+name+".pdf\"")
		rw.Write(textPDF(lines))
		return
	}
	s.render(rw, "review.html", "review.html", v)
}

// reviewDoc is the week's write-up (Marek 2026-11-29): the three main
// things that change, three things noticed and left alone, then how each
// worker did.
func reviewDoc(week string, rv *Review, when string) []pdfLine {
	mon, _ := mondayOf(week)
	n := week
	if i := strings.Index(week, "-W"); i > 0 {
		n = strings.TrimLeft(week[i+2:], "0")
	}
	out := []pdfLine{{Text: "Week " + n, Style: 1}, {Text: weekLabel(mon) + " · Snitch weekly review", Style: 3}}
	if rv == nil {
		return append(out, pdfLine{Text: "Nothing was planned that week, so there is nothing to review."})
	}
	var change, kept []string
	for _, it := range rv.Items {
		line := it.Text + ". " + it.Why
		if it.On {
			change = append(change, line)
		} else {
			kept = append(kept, "Kept as it was: "+strings.ToLower(it.Text[:1])+it.Text[1:]+". "+it.Why)
		}
	}
	kept = append(kept, rv.Notes...)
	list := func(title string, lines []string, none string) {
		out = append(out, pdfLine{Text: title, Style: 2})
		if len(lines) == 0 {
			out = append(out, pdfLine{Text: none})
		}
		for i, l := range lines {
			if i == 3 {
				out = append(out, pdfLine{Text: fmt.Sprintf("Plus %d smaller one(s) on the Review page.", len(lines)-3), Style: 3})
				break
			}
			out = append(out, pdfLine{Text: fmt.Sprintf("%d. %s", i+1, l)})
		}
	}
	list("3 main things I change for the next week", change, "Nothing: the week went as planned.")
	list("3 other considerations, not changed", kept, "None this week.")
	out = append(out, pdfLine{Text: "Notes on workers' performance", Style: 2})
	for _, p := range rv.People {
		out = append(out, pdfLine{Text: p.Name + ": " + strings.Join(p.Lines, " ")})
	}
	return append(out, pdfLine{Text: when + ".", Style: 3})
}

func docText(lines []pdfLine) string {
	var b strings.Builder
	for _, l := range lines {
		switch l.Style {
		case 1:
			b.WriteString(strings.ToUpper(l.Text) + "\n")
		case 2:
			b.WriteString("\n" + l.Text + "\n")
		default:
			b.WriteString(l.Text + "\n")
		}
	}
	return b.String()
}

// gist names a mission the way its pill does, with the event or the brand.
func (s *Server) gist(t *Task) string {
	v := taskView{Task: t, Full: t.EventName}
	s.dress(&v)
	if v.Full != "" {
		return v.Pill + " (" + v.Full + ")"
	}
	return v.Pill
}

// rateText words a new quantity per half hour; a task that had none yet has nothing to compare with.
func rateText(name string, rate, was float64, unit string) string {
	if was == 0 {
		return fmt.Sprintf("\"%s\" asks for %.0f %s per half hour from now on", name, rate, unit)
	}
	return fmt.Sprintf("\"%s\" asks for %.0f %s per half hour instead of %.0f", name, rate, unit, was)
}
