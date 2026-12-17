package snort

import (
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

// The rows already in the sheets, looked at with the same rules (tidy.go).
// Nothing is changed by itself there: people type in the sheets all day.
// The Speakers tab lists what looks wrong, with a Fix button where the
// right value is known.

const rowsEvery = 30 * time.Minute

// rowFlag is one cell that looks wrong.
type rowFlag struct {
	ID, EventID, Event, Brand, Day string
	Name, Field, Before, After     string // After "" = no Fix button
	Why                            string
	column                         string
}

// checkRows reads the upcoming events' tabs.
func (s *Server) checkRows() {
	if s.sp.sheet == nil || s.sp.sheet.SheetReady() != "" {
		return
	}
	s.mu.Lock()
	var evs []Event
	for brand, l := range s.events {
		for _, ev := range l {
			if brand != "conf42" && ev.Upcoming(s.now()) {
				evs = append(evs, ev)
			}
		}
	}
	s.mu.Unlock()
	if len(evs) == 0 {
		return
	}
	var flags []rowFlag
	for _, ev := range evs {
		header, rows, err := s.sp.sheet.TalkRows(ev.ID)
		if err != nil {
			continue // no tab yet
		}
		flags = append(flags, flagsOf(ev, header, rows)...)
	}
	sort.SliceStable(flags, func(a, b int) bool { return flags[a].Day < flags[b].Day })
	s.sp.mu.Lock()
	s.sp.flags, s.sp.flagsAt = flags, s.now()
	s.sp.mu.Unlock()
}

func flagsOf(ev Event, header []string, rows [][]string) []rowFlag {
	col := func(n string) int { return colIndex(header, n) }
	var out []rowFlag
	for _, r := range rows {
		name := at(r, col("name"))
		if name == "" {
			continue
		}
		add := func(column, field, before, after, why string) {
			out = append(out, rowFlag{ID: opaque(strings.Join([]string{ev.ID, name, column, before}, "\x00")), EventID: ev.ID, Event: ev.Name, Brand: ev.Brand, Day: ev.Day,
				Name: name, Field: field, Before: before, After: after, Why: why, column: column})
		}
		mails := at(r, emailCol(header))
		for _, e := range splitEmails(mails) {
			if !validEmail(e) {
				add("email", "Email", mails, "", "not an email address")
				break
			}
		}
		t := talk{Title: at(r, col("title"))}
		if len(splitNames(name)) == 1 {
			one := mails
			if !validEmail(mails) {
				one = "" // none, several for one person, or with a name around it: nothing to compare with
			}
			t.People = []person{{Name: name, Email: one, Company: at(r, col("organization")), LinkedIn: at(r, col("linkedin")), Bio: at(r, col("bio"))}}
		}
		was := t
		tidy(&t)
		if t.Title != was.Title {
			add("title", "Title", was.Title, t.Title, `starts with "Title:"`)
		}
		if len(was.People) == 1 {
			a, b := was.People[0], t.People[0]
			switch {
			case a.Name != b.Name: // the headshot's file carries the name too: not one cell's fix
				full := b.Name
				if b.Company != "" {
					full += " at " + b.Company
				}
				add("name", "Name", a.Name, "", "the surname is under organization: "+full+". The headshot's file needs the full name too")
			case companyNote.MatchString(a.Company):
				add("organization", "Organization", a.Company, "", "a note to you, not a company. It shows on the website")
			case a.Company != b.Company:
				add("organization", "Organization", a.Company, b.Company, "that is the speaker's surname")
			}
			if a.Email != b.Email {
				add("email", "Email", a.Email, b.Email, "letters swapped")
			}
		}
	}
	return out
}

// handleFixRow puts one listed cell right and pushes the lineup.
func (s *Server) handleFixRow(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	var f rowFlag
	s.sp.mu.Lock()
	for _, x := range s.sp.flags {
		if x.ID == id && x.After != "" {
			f = x
		}
	}
	s.sp.mu.Unlock()
	if f.ID == "" {
		nothingDone(w, "fix a row", "Nothing was fixed: that cell is no longer on the list.")
		return
	}
	if err := s.sp.sheet.FixTalkCell(f.EventID, f.Name, f.column, f.Before, f.After); err != nil {
		nothingDone(w, "fix a row", err.Error())
		return
	}
	log.Printf("snort: speakers: a cell of a lineup put right (%s)", f.column)
	s.sp.mu.Lock()
	var rest []rowFlag
	for _, x := range s.sp.flags {
		if x.ID != id {
			rest = append(rest, x)
		}
	}
	s.sp.flags = rest
	s.sp.mu.Unlock()
	if f.column != "email" { // the website's file has no emails
		if a := s.PushLineup(f.EventID); a.Result != "pushed" && a.Result != "same" {
			writeJSONResp(w, http.StatusOK, map[string]string{"ok": "Fixed in the sheet. The push was refused: " + a.Note})
			return
		}
	}
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "Fixed"})
}
