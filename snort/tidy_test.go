package snort

import (
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Invented people and companies only.

func TestTidyPeople(t *testing.T) {
	for _, c := range []struct {
		what      string
		in        person
		name, org string
		email     string
	}{
		{"surname under Company, work address, the bio's spelling", person{Name: "Ottilie", Company: "Brandvold", Email: "ottilie.brandvold@iniTech.example", Bio: "Ottilie runs InTake at IniTech."}, "Ottilie Brandvold", "IniTech", ""},
		{"told by the LinkedIn profile only", person{Name: "Ottilie", Company: "Brandvold", Email: "o@gmail.com", LinkedIn: "https://www.linkedin.com/in/obrandvold/"}, "Ottilie Brandvold", "", ""},
		{"full name and the surname again", person{Name: "Ada Example", Company: "Example", Email: "ada@initech.com"}, "Ada Example", "Initech", ""},
		{"a founder keeps the company", person{Name: "Ada Example", Company: "Example", Email: "ada@example.com"}, "Ada Example", "Example", ""},
		{"a private address settles nothing", person{Name: "Ada Example", Company: "Example", Email: "ada@gmail.com"}, "Ada Example", "Example", ""},
		{"one name and a real company", person{Name: "Ottilie", Company: "Initech", Email: "ottilie@gmail.com"}, "Ottilie", "Initech", ""},
		{"an ordinary speaker", person{Name: "Ada Example", Company: "Globex", Email: "ada.example@initech.com"}, "Ada Example", "Globex", ""},
		{"two letters swapped", person{Name: "Ottilie Brandvold", Company: "Initech", Email: "ottliie.brandvold@initech.com"}, "Ottilie Brandvold", "Initech", "ottilie.brandvold@initech.com"},
		{"spelt so on LinkedIn too", person{Name: "Marian Sample", Company: "Initech", Email: "marain.sample@initech.com", LinkedIn: "https://www.linkedin.com/in/marain-sample"}, "Marian Sample", "Initech", ""},
		{"another spelling is no slip", person{Name: "Mateusz Sample", Company: "Initech", Email: "mateus.sample@initech.com"}, "Mateusz Sample", "Initech", ""},
		{"a provider misspelt", person{Name: "Ada Example", Company: "Initech", Email: "ada99@gmial.com"}, "Ada Example", "Initech", "ada99@gmail.com"},
		{"a note under Company", person{Name: "Ada Example", Company: "Initech (please do not write the name of my company until I have approval)", Email: "ada@gmail.com"}, "Ada Example", "", ""},
		{"a note with an apostrophe", person{Name: "Ada Example", Company: "Initech - don’t publish yet", Email: "ada@gmail.com"}, "Ada Example", "", ""},
		{"brackets are no note", person{Name: "Ada Example", Company: "Initech (YC F25)", Email: "ada@gmail.com"}, "Ada Example", "Initech (YC F25)", ""},
		{"one swapped name may be a name of its own until it bounces", person{Name: "Ada Example", Company: "Initech", Email: "aad@initech.com"}, "Ada Example", "Initech", ""},
		{"two-part country domain", person{Name: "Ada Example", Company: "Example", Email: "ada@initech.co.uk"}, "Ada Example", "Initech", ""},
	} {
		c.in.Email = strings.ToLower(c.in.Email)
		if c.email == "" {
			c.email = c.in.Email
		}
		tk := &talk{People: []person{c.in}}
		did := tidy(tk)
		p := tk.People[0]
		if p.Name != c.name || p.Company != c.org || p.Email != c.email {
			t.Errorf("%s: %q at %q, %s", c.what, p.Name, p.Company, p.Email)
		}
		if changed := p != c.in; changed != (len(did) > 0) {
			t.Errorf("%s: changed %v, told %v", c.what, changed, did)
		}
	}
}

func TestTidyLabels(t *testing.T) {
	tk := &talk{Title: "Title: Pager duty", Abstract: "Abstract: All about pagers."}
	if did := tidy(tk); tk.Title != "Pager duty" || tk.Abstract != "All about pagers." || len(did) != 2 {
		t.Errorf("%q %q %v", tk.Title, tk.Abstract, did)
	}
	tk = &talk{Title: "Titles and how to earn them", Abstract: "Abstract thinking."}
	if did := tidy(tk); len(did) != 0 {
		t.Errorf("an ordinary title or abstract was changed: %v", did)
	}
}

// The slip is put right before the card exists, so the headshot and the row
// are made under the full name; the card says what was changed.
func TestIntakeTidies(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	text := strings.NewReplacer("Name: Cy Placeholder", "Name: Cy", "Organization: Hooli", "Organization: Placeholder", "cy@example.com", "cy.placeholder@hooli.com",
		"Talk Title: Pager", "Talk Title: Title: Pager").Replace(cfpText)
	mail.msgs = []bridge.SpeakerMessage{{ID: "m1", ThreadID: "th1", Subject: "Cy - Fast Track - SREday Testville 2027 Q1", Text: text, At: s.now()}}
	s.intake(true)
	c := s.speakersData().Waiting[0].Cards[0]
	if c.People[0].Name != "Cy Placeholder" || c.People[0].Company != "Hooli" || c.Title != "Pager duty" || len(c.Fixed) != 2 {
		t.Fatalf("card: %+v", c)
	}
}

// withEmails gives the tab its blank-headed email column; the website's feed
// goes on without it.
func withEmails(s *Server, sheet *fakeSheet) {
	n := len(sheet.header)
	sheet.header = append(sheet.header, "")
	for i := range sheet.rows {
		sheet.rows[i] = append(sheet.rows[i], "")
	}
	s.feed = func(ev Event) ([]string, [][]string, error) {
		h, rows, _ := sheet.TalkRows(ev.ID)
		for i := range rows {
			rows[i] = rows[i][:n]
		}
		return h[:n], rows, nil
	}
}

// doneCard: a speaker on the website whose onboarding went out.
func doneCard(s *Server, sheet *fakeSheet, email string) {
	s.sp.mu.Lock()
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: "m1", Thread: "th1", Source: "fasttrack", EventID: "sreday/2027-testville-q1", EventName: "SREday Testville 2027 Q1", Brand: "sreday",
		Title: "T", People: []person{{Name: "Cy Placeholder", Email: email}}, State: tDone, SheetRow: 2, HeadReady: true,
		OnbAsked: s.now().Add(-2 * time.Hour), OnbDue: s.now().Add(-time.Hour), OnbSentAt: s.now().Add(-time.Hour), OnbMsg: "sent-0", ReadAt: s.now()})
	s.sp.mu.Unlock()
	sheet.AppendTalk("", map[string]string{"status": "talk", "name": "Cy Placeholder", "email": email})
}

func setEmail(sheet *fakeSheet, email string) {
	sheet.mu.Lock()
	defer sheet.mu.Unlock()
	sheet.rows[len(sheet.rows)-1][emailCol(sheet.header)] = email
}

func tidyCard(s *Server) talk {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	return *s.talkByID("m1")
}

// A bounced onboarding shows on the tab; once the address is corrected in
// the sheet it goes out again, once, to the corrected address.
func TestBouncedOnboardingGoesOutAgain(t *testing.T) {
	s, _, mail, sheet, _, onb := speakerWorld(t)
	withEmails(s, sheet)
	doneCard(s, sheet, "cyy@hooli.com")
	s.checkBounces()
	if c := tidyCard(s); c.State != tDone {
		t.Fatalf("no bounce, yet the card is %s", c.State)
	}
	mail.bounces = []string{"cyy@hooli.com"}
	s.checkBounces()
	s.checkBounces()
	if c := tidyCard(s); c.State != tNeeds || !strings.Contains(c.Note, "cyy@hooli.com") || *onb != 0 {
		t.Fatalf("bounced: %s %q, %d asked", c.State, c.Note, *onb)
	}
	setEmail(sheet, "cy@hooli.com")
	s.checkBounces()
	s.runSteps()
	s.checkBounces()
	s.runSteps()
	if c := tidyCard(s); c.State != tWorking || c.Step != "sent" || *onb != 1 || len(onboardingEmails(&c)) != 1 || onboardingEmails(&c)[0] != "cy@hooli.com" {
		t.Fatalf("after the correction: %s %s %q, %d asked", c.State, c.Step, c.Note, *onb)
	}
}

// An obvious slip needs nobody: Snort corrects the sheet and sends it again,
// once. If the corrected address bounces too, the card needs Marek.
func TestBouncedSlipCorrectsItself(t *testing.T) {
	s, _, mail, sheet, _, onb := speakerWorld(t)
	withEmails(s, sheet)
	doneCard(s, sheet, "palceholder@hooli.com")
	mail.bounces = []string{"palceholder@hooli.com"}
	s.checkBounces()
	s.runSteps()
	s.checkBounces()
	s.runSteps()
	c := tidyCard(s)
	if c.Step != "sent" || *onb != 1 || len(c.Fixed) != 1 || onboardingEmails(&c)[0] != "placeholder@hooli.com" {
		t.Fatalf("%s %s %q %v, %d asked", c.State, c.Step, c.Note, c.Fixed, *onb)
	}
	if got := s.sheetEmails(&c); len(got) != 1 || got[0] != "placeholder@hooli.com" {
		t.Fatalf("sheet: %v", got)
	}
	s.persist(&c, func(t *talk) { t.State, t.Step, t.OnbSentAt = tDone, "", s.now() })
	mail.bounces = append(mail.bounces, "placeholder@hooli.com")
	s.checkBounces()
	if c := tidyCard(s); c.State != tNeeds || *onb != 1 {
		t.Fatalf("second bounce: %s %q, %d asked", c.State, c.Note, *onb)
	}
}

// Marek sent it to the right address himself: nothing goes out twice.
func TestBouncedOnboardingSentByHand(t *testing.T) {
	s, _, mail, sheet, _, onb := speakerWorld(t)
	withEmails(s, sheet)
	doneCard(s, sheet, "cyy@hooli.com")
	setEmail(sheet, "cy@hooli.com")
	mail.bounces, mail.onboarded = []string{"cyy@hooli.com"}, []string{"cy@hooli.com"}
	s.checkBounces()
	s.checkBounces()
	s.runSteps()
	if c := tidyCard(s); c.State != tDone || *onb != 0 || c.People[0].Email != "cy@hooli.com" {
		t.Fatalf("%s %q, %d asked", c.State, c.Note, *onb)
	}
}

// The rows typed by hand are listed, not changed; Fix changes the one cell.
// (Run by the route walk too: routes_test.go.)
func TestRowCheck(t *testing.T) {
	s, gh, _, sheet, _, _ := speakerWorld(t)
	withEmails(s, sheet)
	sheet.AppendTalk("", map[string]string{"status": "talk", "name": "Cy Placeholder", "organization": "Placeholder", "email": "cy@hooli.com", "title": "Title: Pager duty"})
	sheet.AppendTalk("", map[string]string{"status": "talk", "name": "Ben Sample", "organization": "Globex", "email": "Info for speakers", "title": "Fine"})
	s.events = map[string][]Event{"sreday": s.events["sreday"]} // the fake sheet answers for any event
	s.checkRows()
	rows := s.speakersData().Rows
	if len(rows) != 3 {
		t.Fatalf("%d cells listed: %+v", len(rows), rows)
	}
	for _, f := range rows {
		body, ct := formData(map[string][]string{"id": {f.ID}}, nil)
		rec := do(t, s.Handler(), "POST", "/admin/speakers/fixrow", body, ct, true)
		if want := map[bool]int{true: 200, false: 422}[f.After != ""]; rec.Code != want {
			t.Errorf("%s: %d %s", f.Field, rec.Code, rec.Body.String())
		}
	}
	csv := string(gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"])
	if !strings.Contains(csv, "Hooli") || strings.Contains(csv, "Title: Pager") {
		t.Error("the fixes did not reach the website's lineup")
	}
	if n := len(s.speakersData().Rows); n != 1 {
		t.Errorf("%d cells still listed, want the email", n)
	}
}
