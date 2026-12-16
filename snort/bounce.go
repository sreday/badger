package snort

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// An onboarding email that bounced (Marek 2026-12-15: one went to a
// mistyped address, and the mail server's answer sat in the inbox unseen).
// For three days after an onboarding went out Snort looks for a mail
// server's "could not be delivered" naming the address. The card then needs
// Marek: he corrects the address in the sheet, and Snort sends the
// onboarding again, to the corrected address only, through the same draft
// an hour ahead. One he already sent by hand is found and not repeated.

const bounceWatch = 72 * time.Hour

func (s *Server) bounced(email string, since time.Time) (bool, error) {
	ids, err := s.sp.mail.MailIDs(fmt.Sprintf(`{from:mailer-daemon from:postmaster} -subject:delay "%s" after:%d`, strings.ReplaceAll(email, `"`, ""), since.Add(-time.Minute).Unix()), 1)
	return len(ids) > 0, err
}

// onboardedAt: this event's onboarding already went to the address, from
// the form or by hand, in To or Bcc.
func (s *Server) onboardedAt(event, email string) (bool, error) {
	ids, err := s.sp.mail.MailIDs(fmt.Sprintf(`in:sent subject:"%s" subject:"%s" {to:%s bcc:%s}`, onboardingSubject, strings.ReplaceAll(event, `"`, ""), email, email), 1)
	return len(ids) > 0, err
}

// checkBounces looks at the onboardings of the last days. Runs every few
// minutes from the intake.
func (s *Server) checkBounces() {
	if s.sp.mail == nil || s.sp.mail.MailReady() != "" {
		return
	}
	s.sp.mu.Lock()
	var todo []talk
	for _, t := range s.sp.st.Talks {
		waits := len(t.Bounced) > 0 && t.State == tNeeds
		fresh := len(t.Bounced) == 0 && t.State == tDone && !t.OnbSentAt.IsZero() && s.now().Sub(t.OnbSentAt) < bounceWatch
		if (waits || fresh) && !t.Test && !t.Redo {
			todo = append(todo, *t)
		}
	}
	s.sp.mu.Unlock()
	for _, t := range todo {
		s.checkBounce(t)
	}
}

func (s *Server) checkBounce(t talk) {
	was := t.State
	back := t.Bounced
	if len(back) == 0 {
		for _, e := range onboardingEmails(&t) {
			hit, err := s.bounced(e, t.OnbSentAt)
			if err != nil {
				return
			}
			if hit {
				back = append(back, e)
			}
		}
		if len(back) == 0 {
			return
		}
	}
	fresh, people := s.correctedEmails(&t, back)
	var send []string
	for _, e := range fresh {
		there, err := s.onboardedAt(t.EventName, e)
		if err != nil {
			return
		}
		if !there {
			send = append(send, e)
		}
	}

	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	o := s.talkByID(t.ID)
	if o == nil || o.State != was || o.OnbMsg != t.OnbMsg {
		return // it moved on meanwhile
	}
	switch {
	case len(fresh) == 0:
		if was == tNeeds {
			return // still waiting for the correction
		}
		o.State, o.Step, o.Bounced = tNeeds, "onboarding", back
		o.Note = "The onboarding email bounced: no mailbox at " + strings.Join(back, " and ") + ". Correct the address in the sheet and Snort sends it again."
		log.Printf("snort: speakers: an onboarding email bounced")
	case len(send) == 0: // sent by hand already
		o.State, o.Step, o.Note, o.Bounced, o.People, o.OnbOnly = tDone, "", "", nil, people, fresh
		log.Printf("snort: speakers: a bounced onboarding had gone to the corrected address already")
	default:
		o.State, o.Step, o.Note, o.Bounced, o.People, o.OnbOnly = tWorking, "onboarding", "", nil, people, send
		o.OnbAsked, o.OnbDue, o.OnbSentAt, o.OnbDraft, o.OnbMsg, o.OnbPushed = time.Time{}, time.Time{}, time.Time{}, "", "", false
		log.Printf("snort: speakers: a bounced onboarding goes out again to the corrected address")
		defer s.kickSpeakers()
	}
	o.Updated = s.now()
	s.saveSpeakersLocked()
}

// correctedEmails reads the speaker's row in the sheet: the addresses that
// stand there instead of the bounced ones, and the people with them. None
// while a bounced address is still there.
func (s *Server) correctedEmails(t *talk, back []string) ([]string, []person) {
	list := s.sheetEmails(t)
	var fresh []string
	for _, e := range list {
		if contains(back, e) || !validEmail(e) {
			return nil, nil
		}
		known := false
		for _, p := range t.People {
			known = known || strings.EqualFold(p.Email, e)
		}
		if !known {
			fresh = append(fresh, e)
		}
	}
	if len(fresh) < len(back) {
		return nil, nil
	}
	people := append([]person(nil), t.People...)
	k := 0
	for i := range people {
		if contains(back, people[i].Email) && k < len(fresh) {
			people[i].Email = fresh[k]
			k++
		}
	}
	return fresh, people
}

// emailCol: the sheets' email column has a blank header.
func emailCol(header []string) int {
	if c := colIndex(header, "email"); c >= 0 {
		return c
	}
	return colIndex(header, "")
}

// sheetEmails are the addresses in the talk's own row of the sheet, nil
// when the row or the sheet can't be read.
func (s *Server) sheetEmails(t *talk) []string {
	if s.sp.sheet == nil || s.sp.sheet.SheetReady() != "" || len(t.People) == 0 {
		return nil
	}
	header, rows, err := s.sp.sheet.TalkRows(t.EventID)
	if err != nil {
		return nil
	}
	nc, lc, ec := colIndex(header, "name"), colIndex(header, "linkedin"), emailCol(header)
	for _, r := range rows {
		h := linkedinHandle(at(r, lc))
		if sameName(at(r, nc), joinNames(t.People)) || h != "" && h == linkedinHandle(t.People[0].LinkedIn) {
			return splitEmails(at(r, ec))
		}
	}
	return nil
}

func at(r []string, c int) string {
	if c >= 0 && c < len(r) {
		return strings.TrimSpace(r[c])
	}
	return ""
}

func splitEmails(s string) []string {
	var out []string
	for _, e := range strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' }) {
		if _, in, ok := strings.Cut(e, "<"); ok { // "Ada Example <ada@example.com>"
			e = strings.TrimSuffix(strings.TrimSpace(in), ">")
		}
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// emailsFromSheet: an address Marek corrected in the sheet before the
// onboarding is asked for is the one that gets it.
func (s *Server) emailsFromSheet(t *talk) {
	list := s.sheetEmails(t)
	if len(list) != len(t.People) {
		return
	}
	people := append([]person(nil), t.People...)
	changed := false
	for i, e := range list {
		if !validEmail(e) {
			return
		}
		changed = changed || people[i].Email != e
		people[i].Email = e
	}
	if changed {
		log.Printf("snort: speakers: the onboarding goes to the address as corrected in the sheet")
		s.persist(t, func(t *talk) { t.People = people })
	}
}
