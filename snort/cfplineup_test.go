package snort

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Everybody here is invented.

func lineupServer(t *testing.T) (*Server, *fakeGH, Event) {
	t.Helper()
	gh := newFakeGH()
	gh.put("conf42/src", "_db/DEVOPS_2025.csv", []byte("Name1,Title,Abstract,LinkedIn1\nOttilie Brandvold,Pipelines that heal,We healed a pipeline,https://www.linkedin.com/in/ottilie-b/"))
	s := testServer(t, gh)
	s.now = func() time.Time { return time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC) }
	s.lu.bud.SetClock(s.now)
	s.SetRules(func() (string, error) { return "judge the talk", nil })
	ev, _ := s.event("conf42/devops2027")
	ev.Sponsors = []string{"acme"}
	return s, gh, ev
}

func sub42(id uint, name, email, title string) submissionRow {
	return submissionRow{ID: id, Title: title, Abstract: "An abstract by " + name + " about " + title, At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		People: []lineupPerson{{Name: name, Email: email, Company: "Initech", Primary: true, HasPhoto: true}}}
}

func score42(s *Server, ev Event, id uint, n int) *lineupTalk {
	t := s.lu.m[ev.ID].Talks[talkKey(ev.ID, id)]
	t.Score = n
	return t
}

func TestLineupOpensSixtyDaysBefore(t *testing.T) {
	ev := Event{Brand: "conf42", Day: "2027-03-04"}
	at := func(d string) time.Time { x, _ := time.Parse(dayFmt, d); return x }
	if lineupOpen(ev, at("2027-01-02")) || !lineupOpen(ev, at("2027-01-03")) || !lineupOpen(ev, at("2027-03-04")) || lineupOpen(ev, at("2027-03-05")) {
		t.Fatal("wrong days")
	}
	ev.Brand = "sreday"
	if lineupOpen(ev, at("2027-02-01")) {
		t.Fatal("in-person events have no list here")
	}
}

func TestLineupPurgedThirtyDaysAfter(t *testing.T) {
	s, _, ev := lineupServer(t)
	s.takeSubmissions(ev, []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One")})
	s.purgeLineupsLocked(time.Date(2027, 2, 19, 23, 0, 0, 0, time.UTC))
	if s.lu.m[ev.ID] == nil {
		t.Fatal("purged too early")
	}
	s.purgeLineupsLocked(time.Date(2027, 2, 20, 0, 0, 0, 0, time.UTC))
	if s.lu.m[ev.ID] != nil {
		t.Fatal("still there")
	}
}

func TestLineupIsCleanAndByScore(t *testing.T) {
	s, _, ev := lineupServer(t)
	s.takeSubmissions(ev, []submissionRow{
		sub42(1, "Ada Example", "ada@example.com", "One"),
		sub42(2, "Ada Example", "ada@example.com", "Two"),
		sub42(3, "Ben Sample", "ben@example.com", "Three"),
		sub42(4, "Cleo Specimen", "cleo@example.com", "Four"),
	})
	score42(s, ev, 1, 500)
	score42(s, ev, 2, 700)
	score42(s, ev, 3, 900).Given = true
	score42(s, ev, 4, 600)
	ids := func() (out []uint) {
		list, _ := s.lu.m[ev.ID].clean()
		for _, x := range list {
			out = append(out, x.ID)
		}
		return
	}
	if got := ids(); !reflect.DeepEqual(got, []uint{2, 4}) {
		t.Fatalf("list %v", got)
	}
	// A tick is never undone by a better talk of the same speaker.
	s.lu.m[ev.ID].Talks[talkKey(ev.ID, 1)].Picked = true
	if got := ids(); !reflect.DeepEqual(got, []uint{4, 1}) {
		t.Fatalf("ticked list %v", got)
	}
}

func TestLineupKeepsScoresAndTicksUntilTheTextChanges(t *testing.T) {
	s, _, ev := lineupServer(t)
	row := sub42(1, "Ada Example", "ada@example.com", "One")
	s.takeSubmissions(ev, []submissionRow{row})
	score42(s, ev, 1, 640).Picked = true
	s.takeSubmissions(ev, []submissionRow{row})
	if x := s.lu.m[ev.ID].Talks[talkKey(ev.ID, 1)]; x.Score != 640 || !x.Picked {
		t.Fatalf("%+v", x)
	}
	row.Abstract = "rewritten"
	s.takeSubmissions(ev, []submissionRow{row})
	if x := s.lu.m[ev.ID].Talks[talkKey(ev.ID, 1)]; x.Score != 0 || !x.Picked {
		t.Fatalf("%+v", x)
	}
}

// Same talk, other person: the routine sees the same thing, tags or not.
func TestScoringIsBlind(t *testing.T) {
	ask := func(p lineupPerson) (job map[string]any, raw string) {
		s, _, ev := lineupServer(t)
		s.takeSubmissions(ev, []submissionRow{{ID: 1, Title: "Rollbacks at night", Abstract: "I am " + p.Name + ", write to " + p.Email + " or " + p.LinkedIn + " about rollbacks.", People: []lineupPerson{p}}})
		req := httptest.NewRequest("GET", "/api/lineups/queue", nil)
		req.Header.Set("Authorization", "Bearer "+s.routineToken())
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var a struct{ Jobs []map[string]any }
		json.Unmarshal(rec.Body.Bytes(), &a)
		if len(a.Jobs) != 1 {
			t.Fatalf("jobs: %s", rec.Body.String())
		}
		b, _ := json.Marshal(a.Jobs[0])
		return a.Jobs[0], string(b)
	}
	one, raw1 := ask(lineupPerson{Name: "Ada Example", Email: "ada@example.com", LinkedIn: "https://linkedin.com/in/ada-x", Company: "Acme", JobTitle: "SRE", Primary: true})
	two, _ := ask(lineupPerson{Name: "Benedikt Sample", Email: "ben@example.org", LinkedIn: "https://linkedin.com/in/ben-y", Company: "Stealth", JobTitle: "CTO", Primary: true})
	if !reflect.DeepEqual(one, two) {
		t.Fatalf("the person shows: %v / %v", one, two)
	}
	for _, x := range []string{"Ada", "Example", "ada-x", "Acme", "SRE", "@"} {
		if strings.Contains(raw1, x) {
			t.Fatalf("%q in the queue: %s", x, raw1)
		}
	}
	var fields []string
	for k := range one {
		fields = append(fields, k)
	}
	if len(fields) != 5 {
		t.Fatalf("fields %v", fields)
	}
}

func TestNoRulesNoScoring(t *testing.T) {
	s, _, ev := lineupServer(t)
	s.SetRules(func() (string, error) { return "", http.ErrServerClosed })
	s.takeSubmissions(ev, []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One")})
	req := httptest.NewRequest("GET", "/api/lineups/queue", nil)
	req.Header.Set("Authorization", "Bearer "+s.routineToken())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"jobs":[]`) || s.lu.problem == "" {
		t.Fatal(rec.Body.String())
	}
}

func TestLineupTagsAreFacts(t *testing.T) {
	s, _, ev := lineupServer(t)
	writeJSON(s.dir+"/sponsor-companies.json", map[string]sponsorList{"Acme": {Clients: []string{"Initech Inc."}, Prospects: []string{"Hooli"}}, "Other": {Clients: []string{"Initech"}}})
	p := sub42(1, "Ottilie Brandvold", "o@example.com", "New one")
	p.People[0].LinkedIn = "https://linkedin.com/in/ottilie-b"
	s.takeSubmissions(ev, []submissionRow{p})
	x := s.lu.m[ev.ID].Talks[talkKey(ev.ID, 1)]
	if !reflect.DeepEqual(x.Tags, []string{"spoke at Conf42", "Acme: existing client"}) || len(x.Earlier) != 1 || x.Score != 0 {
		t.Fatalf("%+v", x)
	}
}

func TestLineupPageNeedsItsCode(t *testing.T) {
	s, _, ev := lineupServer(t)
	s.takeSubmissions(ev, []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One")})
	rec := do(t, s.Handler(), "GET", "/lineups", nil, "", true)
	if strings.Contains(rec.Body.String(), "Ada") || !strings.Contains(rec.Body.String(), "lineups code") {
		t.Fatal("open without the code")
	}
	req := httptest.NewRequest("GET", "/lineups", nil)
	req.SetBasicAuth("admin", "pw")
	req.AddCookie(&http.Cookie{Name: lineupCookie, Value: s.lineupPass()})
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if b := rec.Body.String(); !strings.Contains(b, "Ada Example") || strings.Contains(b, "ada@example.com") || !strings.Contains(b, `id="count">0<`) {
		t.Fatal(b)
	}
}

// open42 sends a request with the shared login and, when unlocked, the page's own cookie.
func open42(s *Server, path string, body io.Reader, ctype string, unlocked bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, body)
	req.Header.Set("Content-Type", ctype)
	req.SetBasicAuth("admin", "pw")
	if unlocked {
		req.AddCookie(&http.Cookie{Name: lineupCookie, Value: s.lineupPass()})
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func lineupRouteCases() map[string]routeCase {
	return map[string]routeCase{
		"/admin/lineups/unlock": {"urlencoded", func(t *testing.T) {
			s, _, _ := lineupServer(t)
			body, ct := urlEncoded(map[string]string{"code": "nope"})
			if rec := open42(s, "/admin/lineups/unlock", body, ct, false); len(rec.Result().Cookies()) != 0 {
				t.Fatal("a wrong code opened the page")
			}
			body, ct = urlEncoded(map[string]string{"code": s.lineupCode()})
			rec := open42(s, "/admin/lineups/unlock", body, ct, false)
			if c := rec.Result().Cookies(); rec.Code != 303 || len(c) != 1 || c[0].Value != s.lineupPass() || rec.Header().Get("Location") != "/snort/lineups" {
				t.Fatalf("%d %v", rec.Code, rec.Header())
			}
		}},
		"/admin/lineups/photo": {"multipart", lineupPhotoCase},
		"/admin/lineups/pick": {"urlencoded", func(t *testing.T) {
			s, _, ev := lineupServer(t)
			s.takeSubmissions(ev, []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One")})
			x := score42(s, ev, 1, 640)
			send := func(what, on string, unlocked bool) *httptest.ResponseRecorder {
				body, ct := urlEncoded(map[string]string{"event": ev.ID, "key": talkKey(ev.ID, 1), "what": what, "on": on})
				return open42(s, "/admin/lineups/pick", body, ct, unlocked)
			}
			if rec := send("picked", "1", false); rec.Code != 403 || x.Picked {
				t.Fatalf("a tick without the code: %d", rec.Code)
			}
			if rec := send("keynote", "1", true); rec.Code != 200 || !x.Picked || !x.Keynote || !strings.Contains(rec.Body.String(), `"count":1`) {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			if send("picked", "0", true); x.Picked || x.Keynote || x.Score != 640 {
				t.Fatalf("%+v", x)
			}
			saved := map[string]*lineup{}
			if !readJSON(s.lineupsPath(), &saved) || saved[ev.ID].Talks[talkKey(ev.ID, 1)].Picked {
				t.Fatal("not saved")
			}
		}},
		"/admin/lineups/companies": {"json", func(t *testing.T) {
			s, _, _ := lineupServer(t)
			body, ct := jsonBody(map[string]any{"sponsor": "Acme", "clients": []string{"Initech"}, "prospects": []string{"Hooli"}})
			if rec := open42(s, "/admin/lineups/companies", body, ct, true); rec.Code != 200 || len(s.sponsorLists()["Acme"].Clients) != 1 {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}},
		"/api/lineups/scores": {"json", func(t *testing.T) {
			s, _, ev := lineupServer(t)
			s.takeSubmissions(ev, []submissionRow{sub42(1, "Ada Example", "ada@example.com", "Rollbacks at night")})
			k := talkKey(ev.ID, 1)
			s.lu.m[ev.ID].Talks[k].Out = s.now()
			send := func(n int) string {
				body, ct := jsonBody(map[string]any{"scores": []map[string]any{{"key": k, "score": n, "reason": "clear case", "already_given": true, "keywords": []string{"rollbacks", "night", "pizza"}}}})
				return bearer(t, s, "/api/lineups/scores", s.routineToken(), body, ct).Body.String()
			}
			if a := send(1000); !strings.Contains(a, `"taken":0`) {
				t.Fatal(a)
			}
			send(700)
			send(300) // a score stands
			// No earlier talk of theirs was shown, so it cannot be a repeat.
			if x := s.lu.m[ev.ID].Talks[k]; x.Score != 700 || x.Given || !reflect.DeepEqual(x.Keywords, []string{"rollbacks", "night"}) {
				t.Fatalf("%+v", x)
			}
		}},
	}
}
