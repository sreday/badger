package snort

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Every POST route of Snort is called here through the real mux with the
// body a browser (or the routine, or the cut-out run) really sends, and the
// test looks at what changed. The Add button answered "ok" and added nobody
// for 65 hours (2026-12-01 to 12-03) because its handler was only ever
// tested below HTTP: the page posts FormData (multipart), the handler read
// url-encoded forms.
//
// A POST route with no case here fails TestEveryPostRouteIsWalked: a new
// button cannot ship without one.

// The three shapes the pages send.
func formData(fields map[string][]string, files map[string][]byte) (io.Reader, string) { // new FormData()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, vs := range fields {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	for k, data := range files {
		fw, _ := mw.CreateFormFile(k, k+".png")
		fw.Write(data)
	}
	mw.Close()
	return &body, mw.FormDataContentType()
}

func urlEncoded(fields map[string]string) (io.Reader, string) { // URLSearchParams, <form method="post">
	v := url.Values{}
	for k, x := range fields {
		v.Set(k, x)
	}
	return strings.NewReader(v.Encode()), "application/x-www-form-urlencoded"
}

func jsonBody(v any) (io.Reader, string) { // fetch with JSON.stringify
	b, _ := json.Marshal(v)
	return bytes.NewReader(b), "application/json"
}

// postRoutes reads the POST patterns the package registers, from its source.
func postRoutes(t *testing.T) []string {
	t.Helper()
	re := regexp.MustCompile(`HandleFunc\("POST ([^"]+)"`)
	files, _ := filepath.Glob("*.go")
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllSubmatch(src, -1) {
			out = append(out, string(m[1]))
		}
	}
	sort.Strings(out)
	return out
}

// waitingCard puts one speaker on the tab (a "Confirmed" mail) and returns
// its id.
func waitingCard(t *testing.T, s *Server, mail *fakeMail, id string) string {
	t.Helper()
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = append(mail.msgs, bridge.SpeakerMessage{ID: id, ThreadID: "th-" + id, Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}})
	s.intake(true)
	if stateOf(s, id) != tWaiting {
		t.Fatalf("no waiting card %s", id)
	}
	return id
}

func stateOf(s *Server, id string) string {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if t := s.talkByID(id); t != nil {
		return t.State
	}
	return ""
}

// needsCard: a card whose pictures wait for Marek, two creations on disk.
func needsCard(t *testing.T, s *Server, mail *fakeMail, id, jobState string) string {
	t.Helper()
	waitingCard(t, s, mail, id)
	cut := pngBytes(t, testPerson(300, 400))
	dir := s.talkDir(id)
	os.MkdirAll(dir, 0o700)
	for n := 0; n < 2; n++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("c-0-%d.png", n)), cut, 0o600)
	}
	s.sp.mu.Lock()
	tk := s.talkByID(id)
	tk.Shots = []shotJob{{State: jobState, Creations: 2, Pick: -1}}
	if jobState == "needs" {
		tk.State, tk.Step = tNeeds, "headshot"
	}
	s.sp.mu.Unlock()
	return id
}

type routeCase struct {
	shape string // what the page's JavaScript sends: formdata, urlencoded, json, png
	run   func(t *testing.T)
}

func bearer(t *testing.T, s *Server, path, token string, body io.Reader, ctype string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, body)
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func routeCases() map[string]routeCase {
	admin := func(t *testing.T, s *Server, path string, body io.Reader, ctype string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := do(t, s.Handler(), "POST", path, body, ctype, true)
		if rec.Code != want {
			t.Fatalf("POST %s answered %d %s, want %d", path, rec.Code, rec.Body.String(), want)
		}
		return rec
	}
	return map[string]routeCase{
		"/admin/push": {"urlencoded", func(t *testing.T) {
			s, gh, _, sheet, _, _ := speakerWorld(t)
			sheet.rows = append(sheet.rows, sheetRow("Jane Doe", "New talk", "new"))
			body, ct := urlEncoded(map[string]string{"event": "sreday/2027-testville-q1"})
			rec := admin(t, s, "/admin/push", body, ct, 200)
			if !strings.Contains(rec.Body.String(), `"pushed"`) || !bytes.Contains(gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"], []byte("Jane Doe")) {
				t.Fatalf("the lineup did not reach the site: %s", rec.Body.String())
			}
		}},
		"/admin/refresh": {"urlencoded", func(t *testing.T) {
			s, _, _, _, _, _ := speakerWorld(t)
			body, ct := urlEncoded(map[string]string{"b": "sreday"})
			rec := admin(t, s, "/admin/refresh", body, ct, http.StatusSeeOther)
			if loc := rec.Header().Get("Location"); !strings.HasSuffix(loc, "?b=sreday") {
				t.Fatalf("the tab was lost: %q", loc)
			}
			if l := s.recent(1); len(l) != 1 || l[0].What != "refresh" {
				t.Fatal("the refresh is not in the log")
			}
		}},
		"/admin/headshots": {"formdata", func(t *testing.T) {
			gh := newFakeGH()
			gh.put("sreday/sreday", "README.md", []byte("x"))
			s := testServer(t, gh)
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			fw, _ := mw.CreateFormFile("files", "Jane Doe.png")
			fw.Write(pngOf(t, headshot(flat(131, 63, 61), 1000)))
			mw.Close()
			admin(t, s, "/admin/headshots", &body, mw.FormDataContentType(), 200)
			if len(s.shots) != 1 {
				t.Fatalf("%d uploads kept", len(s.shots))
			}
		}},
		"/admin/headshots/add": {"json", func(t *testing.T) {
			gh := newFakeGH()
			gh.put("sreday/sreday", "README.md", []byte("x"))
			s := testServer(t, gh)
			s.shots["u1"] = &shot{ID: "u1", Upload: "Jane Doe.png", Name: "Jane Doe.png", Brand: "sreday", data: []byte("png"), at: s.now()}
			body, ct := jsonBody(map[string]any{"ids": []string{"u1"}, "pick": map[string]string{}})
			admin(t, s, "/admin/headshots/add", body, ct, 200)
			if gh.files["sreday/sreday"]["speakers/Jane Doe.png"] == nil {
				t.Fatal("the headshot is not on the site")
			}
			// The uploads are gone (a restart): 422 and the reason, not "ok".
			body, ct = jsonBody(map[string]any{"ids": []string{"u1"}})
			rec := admin(t, s, "/admin/headshots/add", body, ct, 422)
			if !strings.Contains(rec.Body.String(), "Drop them again") {
				t.Fatalf("no reason: %s", rec.Body.String())
			}
		}},
		"/admin/speakers/add": {"formdata", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := waitingCard(t, s, mail, "m20")
			body, ct := formData(map[string][]string{"id": {id}}, nil)
			admin(t, s, "/admin/speakers/add", body, ct, 200)
			if st := stateOf(s, id); st != tWorking {
				t.Fatalf("Add left the card %s", st)
			}
			// Named, nothing changed: 422 with the reason the page shows.
			for _, f := range []map[string][]string{{"id": {id}}, {"id": {"gone"}}, {"event": {"sreday/2027-testville-q1"}}, {}} {
				body, ct = formData(f, nil)
				rec := admin(t, s, "/admin/speakers/add", body, ct, 422)
				var got map[string]any
				json.Unmarshal(rec.Body.Bytes(), &got)
				if why, _ := got["error"].(string); !strings.HasPrefix(why, "Nothing was added: ") {
					t.Fatalf("%v: no plain reason: %s", f, rec.Body.String())
				}
			}
		}},
		"/admin/speakers/skip": {"formdata", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := waitingCard(t, s, mail, "m21")
			body, ct := formData(map[string][]string{"id": {id}}, nil)
			admin(t, s, "/admin/speakers/skip", body, ct, 200)
			if st := stateOf(s, id); st != tSkipped {
				t.Fatalf("Skip left the card %s", st)
			}
			body, ct = formData(map[string][]string{"id": {"gone"}}, nil)
			admin(t, s, "/admin/speakers/skip", body, ct, 422)
		}},
		"/admin/speakers/waitlist": {"formdata", func(t *testing.T) {
			s, _, mail, sheet, _, _ := speakerWorld(t)
			id := waitingCard(t, s, mail, "m21w")
			body, ct := formData(map[string][]string{"id": {id}}, nil)
			admin(t, s, "/admin/speakers/waitlist", body, ct, 200)
			s.runSteps()
			sheet.mu.Lock()
			last := sheet.rows[len(sheet.rows)-1]
			sheet.mu.Unlock()
			if c := cardNow(s, id); c.State != tWorking || c.Step != "wl-sent" || last[1] != "draft" || len(mail.made) != 1 {
				t.Fatalf("the waitlist left the card %s %s, row status %q, %d drafts", c.State, c.Step, last[1], len(mail.made))
			}
			for _, f := range []map[string][]string{{"id": {id}}, {"id": {"gone"}}, {}} {
				body, ct = formData(f, nil)
				rec := admin(t, s, "/admin/speakers/waitlist", body, ct, 422)
				var got map[string]any
				json.Unmarshal(rec.Body.Bytes(), &got)
				if why, _ := got["error"].(string); !strings.HasPrefix(why, "Nothing was moved: ") {
					t.Fatalf("%v: no plain reason: %s", f, rec.Body.String())
				}
			}
		}},
		"/admin/speakers/use": {"formdata", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := needsCard(t, s, mail, "m22", "needs")
			body, ct := formData(map[string][]string{"id": {id}, "person": {"0"}, "n": {"1"}}, nil)
			admin(t, s, "/admin/speakers/use", body, ct, 200)
			s.sp.mu.Lock()
			j := s.talkByID(id).Shots[0]
			s.sp.mu.Unlock()
			if j.State != "picked" || j.Pick != 1 {
				t.Fatalf("the pick was not taken: %+v", j)
			}
			body, ct = formData(map[string][]string{"id": {id}, "person": {"0"}, "n": {"7"}}, nil)
			admin(t, s, "/admin/speakers/use", body, ct, 422)
			body, ct = formData(map[string][]string{"id": {id}, "proposal": {"1"}}, nil)
			admin(t, s, "/admin/speakers/use", body, ct, 422)
		}},
		"/admin/speakers/retry": {"formdata", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := needsCard(t, s, mail, "m23", "needs")
			body, ct := formData(map[string][]string{"id": {id}}, nil)
			admin(t, s, "/admin/speakers/retry", body, ct, 200)
			if st := stateOf(s, id); st != tWaiting {
				t.Fatalf("Try again left the card %s", st)
			}
			body, ct = formData(map[string][]string{"id": {id}}, nil)
			admin(t, s, "/admin/speakers/retry", body, ct, 422) // it no longer needs him
		}},
		"/admin/speakers/fixrow": {"formdata", TestRowCheck},
		"/admin/speakers/photo": {"formdata", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := waitingCard(t, s, mail, "m24")
			body, ct := formData(map[string][]string{"id": {id}, "person": {"0"}}, map[string][]byte{"photo": []byte("a better photo")})
			admin(t, s, "/admin/speakers/photo", body, ct, 200)
			if b, _ := os.ReadFile(filepath.Join(s.talkDir(id), "original-0")); string(b) != "a better photo" {
				t.Fatal("the dropped photo is not on the card")
			}
			body, ct = formData(map[string][]string{"id": {"gone"}, "person": {"0"}}, map[string][]byte{"photo": []byte("x")})
			admin(t, s, "/admin/speakers/photo", body, ct, 400)
		}},
		"/admin/speakers/refresh": {"formdata", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			mail.msgs = []bridge.SpeakerMessage{{ID: "m25", ThreadID: "th25", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now()}}
			body, ct := formData(nil, nil) // the page posts an empty FormData
			admin(t, s, "/admin/speakers/refresh", body, ct, 200)
			for i := 0; stateOf(s, "m25") == "" && i < 200; i++ { // the mail is read in the background
				time.Sleep(10 * time.Millisecond)
			}
			if stateOf(s, "m25") != tWaiting {
				t.Fatal("Look for new mail read nothing")
			}
		}},
		"/admin/speakers/routine": {"urlencoded", func(t *testing.T) { // no page posts it: set from the server, as a form
			s, _, _, _, _, _ := speakerWorld(t)
			body, ct := urlEncoded(map[string]string{"trigger": "trig_0123456789", "token": "tok-0123456789-0123456789"})
			admin(t, s, "/admin/speakers/routine", body, ct, 200)
			if s.sp.st.Routine.Trigger != "trig_0123456789" {
				t.Fatal("the routine was not stored")
			}
			body, ct = urlEncoded(map[string]string{"trigger": "nope", "token": "short"})
			admin(t, s, "/admin/speakers/routine", body, ct, 400)
		}},
		"/admin/speakers/redo": {"formdata", func(t *testing.T) {
			s, gh, _, _, _, _ := speakerWorld(t)
			gh.put("sreday/sreday", "speakers/Cy Placeholder.png", []byte("old"))
			body, ct := formData(map[string][]string{"name": {"Cy Placeholder"}}, map[string][]byte{"photo0": []byte("new photo")})
			admin(t, s, "/admin/speakers/redo", body, ct, 200)
			s.sp.mu.Lock()
			n := 0
			for _, tk := range s.sp.st.Talks {
				if tk.Redo {
					n++
				}
			}
			s.sp.mu.Unlock()
			if n != 1 {
				t.Fatalf("%d redo cards", n)
			}
		}},
		"/api/shots/{job}/edit": {"json", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := needsCard(t, s, mail, "m26", jobEditing)
			cut := pngBytes(t, testPerson(300, 400))
			files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(cut) }))
			defer files.Close()
			picClient = files.Client()
			defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()
			body, ct := jsonBody(map[string]any{"urls": []string{files.URL + "/1.png", files.URL + "/2.png"}})
			if rec := bearer(t, s, "/api/shots/"+id+"~0/edit", s.routineToken(), body, ct); rec.Code != 200 {
				t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
			}
			s.sp.mu.Lock()
			j := s.talkByID(id).Shots[0]
			s.sp.mu.Unlock()
			if j.State != jobChecking {
				t.Fatalf("the creations were not taken: %+v", j)
			}
		}},
		"/api/shots/{job}/verdict": {"json", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := needsCard(t, s, mail, "m27", jobChecking)
			body, ct := jsonBody(map[string]any{"pick": 0, "reasons": "sharper"})
			if rec := bearer(t, s, "/api/shots/"+id+"~0/verdict", s.routineToken(), body, ct); rec.Code != 200 {
				t.Fatalf("verdict: %d %s", rec.Code, rec.Body.String())
			}
			s.sp.mu.Lock()
			j := s.talkByID(id).Shots[0]
			s.sp.mu.Unlock()
			if j.State != "picked" || j.Pick != 0 {
				t.Fatalf("the verdict was not taken: %+v", j)
			}
		}},
		"/api/cutouts/{job}/{n}": {"png", func(t *testing.T) {
			s, _, mail, _, _, _ := speakerWorld(t)
			id := needsCard(t, s, mail, "m28", jobEditing)
			s.sp.mu.Lock()
			tk := s.talkByID(id)
			tk.Shots[0].Cutting, tk.Shots[0].Backdrops = s.now(), 2
			s.sp.mu.Unlock()
			cut := pngBytes(t, testPerson(300, 400))
			if rec := bearer(t, s, "/api/cutouts/"+id+"~0/0", s.cutoutKey(), bytes.NewReader(cut), "image/png"); rec.Code != 200 {
				t.Fatalf("cut-out: %d %s", rec.Code, rec.Body.String())
			}
			if _, err := os.Stat(cutFile(s.talkDir(id), 0, 0)); err != nil {
				t.Fatal("the cut-out was not kept")
			}
		}},
	}
}

func TestEveryPostRouteIsWalked(t *testing.T) {
	cases := routeCases()
	for r, c := range certRouteCases() { // the Certificates tab's buttons (certs_test.go)
		cases[r] = c
	}
	for r, c := range lineupRouteCases() { // the Lineups tab (cfplineup_test.go)
		cases[r] = c
	}
	for r, c := range lineupShipCases() { // its confirm and push (lineup_ship_test.go)
		cases[r] = c
	}
	routes := postRoutes(t)
	if len(routes) < 10 {
		t.Fatalf("only %d POST routes found in the source: the pattern no longer matches", len(routes))
	}
	seen := map[string]bool{}
	for _, r := range routes {
		seen[r] = true
		c, ok := cases[r]
		if !ok {
			t.Errorf("POST %s has no case in routes_test.go: add one that sends what the page sends and checks what changed", r)
			continue
		}
		t.Run(r+" ("+c.shape+")", c.run)
	}
	for r := range cases {
		if !seen[r] {
			t.Errorf("a case for POST %s, which is no longer a route", r)
		}
	}
}

// The shapes above are the pages' own: when a page changes how it posts,
// this fails and the case must follow.
func TestPagesPostTheShapesTheRouteWalkSends(t *testing.T) {
	speakers, _ := templateFS.ReadFile("templates/speakers.html")
	board, _ := templateFS.ReadFile("templates/board.html")
	for what, ok := range map[string]bool{
		"speakers.html post() sends FormData":           bytes.Contains(speakers, []byte("var f = new FormData(); Object.keys(data)")) && bytes.Contains(speakers, []byte("method: 'POST', body: f,")),
		"speakers.html photo drop sends FormData":       bytes.Contains(speakers, []byte("fetch('admin/speakers/photo', { method: 'POST', body: fd,")),
		"speakers.html redo sends FormData":             bytes.Contains(speakers, []byte("fetch('admin/speakers/redo', { method: 'POST', body: fd,")),
		"speakers.html shows the reason of a 422":       bytes.Contains(speakers, []byte("toast(e && e.reason || 'That did not work, try again')")),
		"board.html push sends URLSearchParams":         bytes.Contains(board, []byte("var body = new URLSearchParams({ event:")),
		"speakers.html headshots upload sends FormData": bytes.Contains(speakers, []byte("fetch('admin/headshots', { method: 'POST', body: fd,")),
		"speakers.html add headshots sends JSON":        bytes.Contains(speakers, []byte("fetch('admin/headshots/add', { method: 'POST', body: JSON.stringify(")),
		"board.html refresh is a plain form":            bytes.Contains(board, []byte(`<form method="post" action="admin/refresh">`)),
		"speakers.html shows why nothing was added":     bytes.Contains(speakers, []byte("if (j.error) { toast(j.error); return; }")),
	} {
		if !ok {
			t.Errorf("%s: no longer true, update the route walk to what the page sends now", what)
		}
	}
}
