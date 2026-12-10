package snap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func playKeys(ps []Play) string {
	var k []string
	for _, p := range ps {
		k = append(k, p.Key)
	}
	return strings.Join(k, " ")
}

func TestCalendarPlays(t *testing.T) {
	at := func(s string) time.Time { d, _ := time.Parse("2006-01-02", s); return d }
	for day, want := range map[string]string{
		"2026-12-09": "year-close:2027",
		"2026-10-01": "year-plan:2027 quarter:2026Q4",
		"2026-11-30": "year-plan:2027",
		"2027-01-02": "quarter:2027Q1",
		"2027-01-06": "year-open:2027 quarter:2027Q1",
		"2027-02-10": "",
		"2027-03-09": "",
		"2027-03-11": "quarter:2027Q2",
		"2027-04-10": "quarter:2027Q2",
		"2027-04-15": "",
		"2027-09-20": "quarter:2027Q4",
	} {
		if got := playKeys(calendarPlays(at(day))); got != want {
			t.Errorf("%s: plays %q, want %q", day, got, want)
		}
	}
}

func TestPlaysNewEventAndBatches(t *testing.T) {
	now := time.Date(2027, 2, 10, 9, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	ev := func(dir, city string, start time.Time) Lineup {
		return Lineup{Repo: "acme/site", Dir: dir, Brand: "Confday", City: city, Start: start}
	}
	s.lineups.list = []Lineup{ev("2027-oslo-q2", "Oslo", now.AddDate(0, 3, 0))}
	s.lineups.at = now

	s.playsTick(now) // the first look: what is on the site is old news
	if rows := s.playRows(now); len(rows) != 0 {
		t.Fatalf("first look proposed %d plays, want none", len(rows))
	}

	s.lineups.list = append(s.lineups.list, ev("2027-rome-q3", "Rome", now.AddDate(0, 6, 0)))
	s.playsTick(now)
	s.playsTick(now) // twice: still one play
	var book strings.Builder
	book.WriteString(`{"companies":[{"name":"Nimbus Labs","domain":"nimbus.example","kind":"lead"},{"name":"Left Out","kind":"sponsor","skip":true}`)
	for i := 0; i < 12; i++ {
		book.WriteString(`,{"name":"Sponsor ` + string(rune('A'+i)) + `","kind":"sponsor","events":["Confday Oslo 2026"]}`)
	}
	book.WriteString(`]}`)
	os.WriteFile(filepath.Join(s.dir, "book.json"), []byte(book.String()), 0o600)

	rows := s.playRows(now)
	if len(rows) != 1 || !strings.Contains(rows[0].Title, "Confday Rome") || rows[0].N != playBatch {
		t.Fatalf("rows = %+v, want one play for Confday Rome with a batch of %d", rows, playBatch)
	}
	if strings.Contains(rows[0].Next, "Nimbus") || strings.Contains(rows[0].Next, "Left Out") || !strings.Contains(rows[0].Progress, "0 of 13") {
		t.Errorf("past sponsors go first and a skipped company never: %q, %q", rows[0].Next, rows[0].Progress)
	}

	var fired []string
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		json.NewDecoder(r.Body).Decode(&in)
		fired = append(fired, in.Text)
		w.Write([]byte(`{"type":"routine_fire"}`))
	}))
	defer fire.Close()
	gm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"drafts":[]}`)) }))
	defer gm.Close()
	s.fireBase = fire.URL + "/%s"
	s.cfg.DraftRoutine, s.cfg.DraftToken = "trig_x", "tok"
	s.gmail = NewGmail(func() (string, error) { return "tok", nil })
	s.gmail.API, s.gmail.Gap = gm.URL, 0
	s.draftGap = 10 * time.Millisecond

	if body := call(t, s.Handler(), "GET", "/", "pw", "").Body.String(); !strings.Contains(body, "Draft the next 10") || !strings.Contains(body, "Confday Rome") {
		t.Error("the Plays menu does not show the play")
	}
	post := func(what string) int {
		req := httptest.NewRequest("POST", "/admin/play/"+rows[0].ID+"/"+what, nil)
		req.SetBasicAuth("", "pw")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		return w.Code
	}
	if code := post("draft"); code >= 400 {
		t.Fatalf("draft: HTTP %d", code)
	}
	if len(fired) != 1 || !strings.Contains(fired[0], "Sponsor A") || !strings.Contains(fired[0], "Confday Rome") || strings.Contains(fired[0], "Nimbus") || strings.Contains(strings.Split(fired[0], "COMPANIES:")[0], "Confday Oslo") {
		t.Fatalf("the brief names the batch and the play's event only: %q", fired)
	}
	rows = s.playRows(now)
	if rows[0].N != 3 || !strings.Contains(rows[0].Progress, "10 of 13") || !strings.Contains(rows[0].Next, "Nimbus Labs") {
		t.Errorf("after one batch: %+v", rows[0])
	}
	if post("done"); len(s.playRows(now)) != 0 {
		t.Errorf("a play marked done is still listed")
	}
	s2, err := testNew(t, Config{Base: "/snap", DataDir: s.cfg.DataDir, AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TeamDomains: team, TZ: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	s2.now = func() time.Time { return now }
	s2.lineups.list, s2.lineups.at = s.lineups.list, now
	s2.playsTick(now)
	if len(s2.playRows(now)) != 0 || len(s2.plays.st.Plays) == 0 {
		t.Errorf("after a restart the play came back or was lost")
	}
}

func TestPlaysLeaveBusyCompaniesAlone(t *testing.T) {
	now := time.Date(2027, 2, 10, 9, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	os.WriteFile(filepath.Join(s.dir, "book.json"), []byte(`{"companies":[{"name":"Nimbus Labs","domain":"nimbus.example","kind":"sponsor"},{"name":"Quiet Co","domain":"quiet.example","kind":"sponsor"}]}`), 0o600)
	put(s, Thread{ID: "t1", People: []Person{{Email: "jo@nimbus.example"}}, LastAt: now.Add(-48 * time.Hour), LastFrom: "me"})
	put(s, Thread{ID: "t2", People: []Person{{Email: "al@quiet.example"}}, LastAt: now.Add(-60 * 24 * time.Hour), LastFrom: "me"})
	all, busy, _, _ := s.playAudience(now)
	batch, _ := playNext(Play{}, all, busy)
	if len(batch) != 1 || batch[0].Name != "Quiet Co" {
		t.Errorf("batch = %+v, want only the company with no mail in three weeks", batch)
	}
	s.plays.drafts = map[string][]string{"r1": {"quiet.example"}}
	all, busy, _, _ = s.playAudience(now)
	if batch, _ = playNext(Play{}, all, busy); len(batch) != 0 {
		t.Errorf("batch = %+v, want nobody: a draft to Quiet Co already waits", batch)
	}
}

func TestLowStakesComeLastOnThePlate(t *testing.T) {
	now := time.Date(2027, 2, 10, 9, 0, 0, 0, time.UTC)
	low := flagged("low", "sponsors", "low", now.Add(-time.Minute))
	if !low.Hot(now) {
		t.Fatal("a fresh low-stakes thread waiting on Mark is still hot")
	}
	rows := []Row{{Thread: low}, {Thread: flagged("mid", "sponsors", "medium", now.Add(-time.Hour))}}
	if plate, _ := hotPlate(rows); plate[0].Priority != "medium" {
		t.Error("a low-stakes thread is ahead of a medium one")
	}
}

func put(s *Server, th Thread) {
	s.store.Update(th.ID, func(t *Thread) { id := t.ID; *t = th; t.ID = id })
}

// The mail is read before a company is proposed: a host, a refusal and an
// unread company stay out of the batch, Mark's word wins over the mail, and
// a company listed twice is one company.
func TestPlaysReadTheMailFirst(t *testing.T) {
	now := time.Date(2027, 2, 10, 9, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	var fired []string
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		json.NewDecoder(r.Body).Decode(&in)
		fired = append(fired, in.Text)
		w.Write([]byte(`{"type":"routine_fire"}`))
	}))
	defer fire.Close()
	s.fireBase = fire.URL + "/%s"
	writeJSON(s.dir, "qq.json", qqConfig{Routine: "trig_q", Token: "a-long-enough-routine-token"})
	os.WriteFile(filepath.Join(s.dir, "book.json"), []byte(`{"companies":[
		{"name":"Venue Co","domain":"venue.example","kind":"sponsor","events":["Confday Oslo 2026"]},
		{"name":"Gone Co","domain":"gone.example","kind":"sponsor","events":["Confday Oslo 2025"]},
		{"name":"Payer Co","domain":"payer.example","kind":"sponsor","events":["Confday Oslo 2025"]},
		{"name":"Newer Lead","domain":"newer.example","kind":"lead","note":"call 2026-11"},
		{"name":"Told Co","domain":"told.example","kind":"sponsor","standing":"no","why":"being acquired"},
		{"name":"Twice Co","domain":"twice.example","kind":"sponsor","events":["Confday Oslo 2025"]},
		{"name":"Twice Co","domain":"twice.example","kind":"lead","note":"cannot host again"},
		{"name":"Unread Co","domain":"unread.example","kind":"sponsor"}]}`), 0o600)

	all, _, left, waiting := s.playAudience(now)
	if len(all) != 0 || waiting != 6 || len(left) != 1 || left[0].Why != "being acquired" {
		t.Fatalf("before the mail is read: %d proposed, %d waiting, left %+v; want nobody proposed, 6 waiting, Told Co left out", len(all), waiting, left)
	}

	s.vetTick(now)
	if len(fired) != 1 || !strings.Contains(fired[0], "6 companies") {
		t.Fatalf("the mail check was not asked for: %q", fired)
	}
	s.vetTick(now) // one at a time
	if len(fired) != 1 {
		t.Fatal("a second mail check started while the first is out")
	}
	tok := s.token
	get := httptest.NewRequest("GET", "/api/qa", nil)
	get.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, get)
	var q struct {
		Instructions string
		Questions    []struct {
			ID, Mode  string
			Companies []vetAsk
		}
	}
	json.Unmarshal(w.Body.Bytes(), &q)
	if len(q.Questions) != 1 || q.Questions[0].Mode != "vet" || len(q.Questions[0].Companies) != 6 || !strings.Contains(q.Instructions, `"mode": "vet"`) {
		t.Fatalf("the queue does not carry the mail check: %s", w.Body.String())
	}
	for _, c := range q.Questions[0].Companies {
		if c.Name == "Told Co" {
			t.Error("a company Mark spoke about was sent to be checked")
		}
		if c.Name == "Twice Co" && !strings.Contains(c.Note, "cannot host again") {
			t.Error("the second line's note of a company listed twice was lost")
		}
	}
	answer := `{"answers":[{"id":"` + q.Questions[0].ID + `","verdicts":[
		{"company":"Venue Co","standing":"host","paid":"no","why":"hosted Oslo, never paid"},
		{"company":"Gone Co","standing":"no","why":"closed in 2026"},
		{"company":"Payer Co","standing":"open","paid":"yes","why":"paid Oslo 2025","last":"2025-06-01","contact":"jo@payer.example"},
		{"company":"Newer Lead","standing":"open","paid":"no","why":"asked for 2027 prices","last":"2026-11-20"},
		{"company":"Twice Co","standing":"host","why":"cannot host again"},
		{"company":"Stranger Co","standing":"open"},
		{"company":"Unread Co","standing":"maybe"}]}]}`
	post := httptest.NewRequest("POST", "/api/qa", strings.NewReader(answer))
	post.Header.Set("Authorization", "Bearer "+tok)
	w = httptest.NewRecorder()
	if s.Handler().ServeHTTP(w, post); w.Code != 200 {
		t.Fatalf("answers: HTTP %d %s", w.Code, w.Body.String())
	}

	all, _, left, waiting = s.playAudience(now)
	if len(all) != 2 || all[0].Name != "Payer Co" || all[1].Name != "Newer Lead" || waiting != 1 || len(left) != 4 {
		t.Fatalf("after the mail is read: proposed %+v, %d waiting, left %+v; want Payer Co then Newer Lead, 1 waiting, 4 left out", all, waiting, left)
	}
	if !strings.Contains(all[0].Check, "paid Oslo 2025") || !strings.Contains(all[0].Check, "jo@payer.example") {
		t.Errorf("the drafter is not told where Payer Co stands: %q", all[0].Check)
	}
	brief := playBrief("T", "W", nil, all, time.UTC)
	if !strings.Contains(brief, "where it stands, from the mail: paid Oslo 2025") {
		t.Errorf("the brief does not carry the standing: %s", brief)
	}
	s.lineups.list = []Lineup{{Repo: "acme/site", Dir: "2027-oslo-q2", Brand: "Confday", City: "Oslo", Start: now.AddDate(0, 3, 0)}}
	s.lineups.at = now
	s.plays.st.Seen = map[string]time.Time{}
	s.plays.st.Plays = []Play{{ID: "p1", Key: "quarter:2027Q2", Kind: "quarter", Opens: now.Add(-time.Hour), Closes: now.Add(time.Hour)}}
	rows := s.playRows(now)
	if len(rows) != 1 || !strings.Contains(rows[0].Out, "Venue Co (hosted Oslo, never paid)") || !strings.Contains(rows[0].Out, "Told Co (being acquired)") || !strings.Contains(rows[0].Reading, "1 more") || strings.Contains(rows[0].Next, "Venue") {
		t.Errorf("the menu row: %+v", rows)
	}
	// After a restart the checks are still there.
	s2, err := testNew(t, Config{Base: "/snap", DataDir: s.cfg.DataDir, AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TeamDomains: team, TZ: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	s2.now = func() time.Time { return now }
	if all, _, _, _ := s2.playAudience(now); len(all) != 2 {
		t.Errorf("after a restart %d companies are proposed, want 2", len(all))
	}
}
