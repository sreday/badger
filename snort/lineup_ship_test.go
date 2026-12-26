package snort

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sreday/badger/bridge"
)

// Everybody here is invented.

func TestTracksHoldThreeToSix(t *testing.T) {
	titles := []string{"Terraform drift", "Kubernetes operators", "Incident reviews", "GitOps rollouts", "Agents on call", "Tracing with OpenTelemetry", "Nothing in particular"}
	for n := 1; n <= 80; n++ {
		var talks []*lineupTalk
		for i := 0; i < n; i++ {
			talks = append(talks, &lineupTalk{Title: titles[(i*i+n)%len(titles)]})
		}
		size := map[string]int{}
		for _, name := range proposeTracks(talks) {
			size[name]++
			if !trackRe.MatchString(name) {
				t.Fatalf("track %q", name)
			}
		}
		for name, k := range size {
			if k > trackMax || k < trackMin && n >= trackMin {
				t.Fatalf("%d talks: %s has %d (%v)", n, name, k, size)
			}
		}
	}
	got := proposeTracks([]*lineupTalk{{Title: "Terraform at scale"}, {Title: "OpenTofu and Terraform"}, {Title: "Pulumi or Terraform"},
		{Title: "Incident reviews"}, {Title: "The outage postmortem"}, {Title: "Incident roles"}})
	if !reflect.DeepEqual(got, []string{"infrastructure", "infrastructure", "infrastructure", "incidents", "incidents", "incidents"}) {
		t.Fatal(got)
	}
}

// tabSheet is a sheet that takes whole lineups.
type tabSheet struct {
	fakeSheet
	calls []([]bridge.TalkRow)
	mine  []bool
	head  []string
	cells []map[string]string // the rows, as the feed would give them
	err   error
}

func (f *tabSheet) SyncTalks(id string, header []string, rows []bridge.TalkRow, mine bool) error {
	if f.err != nil {
		return f.err
	}
	f.calls, f.mine, f.head = append(f.calls, rows), append(f.mine, mine), header
	for _, r := range rows {
		at := -1
		for i, c := range f.cells {
			if r.Name != "" && c["name1"] == r.Name && c["title"] == r.Title {
				at = i
			}
		}
		switch {
		case r.Gone:
			f.cells = append(f.cells[:at], f.cells[at+1:]...)
		case at >= 0:
			f.cells[at] = r.Cells
		default:
			f.cells = append(f.cells, r.Cells)
		}
	}
	return nil
}

func ship42(t *testing.T) (*Server, *fakeGH, Event, *tabSheet, *[][]uint) {
	t.Helper()
	s, gh, ev := lineupServer(t)
	gh.put("conf42/src", "_db/DEVOPS_2026.csv", []byte(strings.Join(header42, ",")+"\n"))
	gh.put(conf42Static, "README.md", []byte("x"))
	sh := &tabSheet{}
	s.sp.sheet = sh
	s.feed = func(Event) ([]string, [][]string, error) { // the feed cuts the email column
		var rows [][]string
		for _, c := range sh.cells {
			r := make([]string, len(header42))
			for i, h := range header42 {
				r[i] = c[strings.ToLower(h)]
			}
			rows = append(rows, r)
		}
		return header42, rows, nil
	}
	t.Setenv("SNORT_ACCEPT_KEY", "an invented key")
	var asked [][]uint
	old := acceptTalks
	t.Cleanup(func() { acceptTalks = old })
	acceptTalks = func(event string, ids []uint) ([]uint, error) {
		if event != "devops2027" {
			t.Fatalf("event %q", event)
		}
		asked = append(asked, ids)
		return ids, nil
	}
	var rows []submissionRow
	for i, n := range []string{"Ada Example", "Ben Sample", "Cleo Specimen", "Dag Placeholder", "Eva Mockup"} {
		r := sub42(uint(i+1), n, strings.ToLower(n[:3])+"@example.com", "Terraform story number "+n[:3])
		r.Abstract += ", write to me@example.com"
		rows = append(rows, r)
	}
	s.takeSubmissions(ev, rows)
	for i := 1; i <= 5; i++ {
		x := score42(s, ev, uint(i), 900-i*100)
		x.Picked, x.Keywords = i <= 4, []string{"terraform", "story", "number"}
	}
	score42(s, ev, 1, 900).Keynote = true
	return s, gh, ev, sh, &asked
}

func lineupOnSite(t *testing.T, gh *fakeGH) [][]string {
	t.Helper()
	gh.mu.Lock()
	defer gh.mu.Unlock()
	rows, err := csv.NewReader(strings.NewReader(string(gh.files["conf42/src"]["_db/DEVOPS_2027.csv"]))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestConfirmPushAmend(t *testing.T) {
	s, gh, ev, sh, asked := ship42(t)
	talk := func(id uint) *lineupTalk { return s.lu.m[ev.ID].Talks[talkKey(ev.ID, id)] }

	if _, err := s.pushLineup(ev.ID); err == nil || len(*asked) != 0 {
		t.Fatal("pushed before the confirm")
	}
	if n, err := s.confirmLineup(ev.ID); err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	if h := strings.Join(sh.head[:5], ","); h != "Featured,Track,Name1,,JobTitle1" || sh.mine[0] || len(sh.calls[0]) != 4 {
		t.Fatalf("header %q, mine %v, %d rows", h, sh.mine, len(sh.calls[0]))
	}
	first := sh.calls[0][0].Cells
	if first["featured"] != "Yes" || first["track"] != "" || first["email"] != "ada@example.com" || first["picture"] != "Ada Example_devops.png" || strings.Contains(first["abstract"], "@") {
		t.Fatalf("%v", first)
	}
	if sh.calls[0][1].Cells["track"] != "infrastructure" {
		t.Fatalf("%v", sh.calls[0][1].Cells)
	}
	if len(*asked) != 0 || gh.made["conf42/src"] != 0 {
		t.Fatal("a confirm reached the website or cfp.ninja")
	}

	// The push: headshot, lineup, acceptances.
	saveBytes(filepath.Join(s.talkDir(poolID(talkKey(ev.ID, 2))), head42File), skyPNG())
	readyCard(s, ev, 2, "Ben Sample")
	a, err := s.pushLineup(ev.ID)
	if err != nil || a.Accepted != 4 || !reflect.DeepEqual(*asked, [][]uint{{1, 2, 3, 4}}) || !strings.Contains(a.Note, "3 without a headshot") {
		t.Fatalf("%+v %v %v", a, err, *asked)
	}
	rows := lineupOnSite(t, gh)
	if len(rows) != 5 || rows[1][2] != "Ada Example" || strings.Contains(fmt.Sprint(rows), "@") {
		t.Fatalf("%v", rows)
	}
	if gh.files[conf42Static]["headshots/Ben Sample_devops.png"] == nil {
		t.Fatal("no headshot")
	}

	// A double click changes nothing and emails nobody.
	if a, err = s.pushLineup(ev.ID); err != nil || a.Accepted != 0 || len(*asked) != 1 || gh.made[conf42Static] != 1 {
		t.Fatalf("%+v %v %v", a, err, *asked)
	}

	// An amendment: one out, one in, one title. Only those rows move, only
	// the new speaker is accepted.
	talk(3).Picked, talk(5).Picked, talk(2).NewTitle = false, true, "Terraform, retold"
	if _, err := s.pushLineup(ev.ID); err == nil {
		t.Fatal("pushed changes nobody confirmed")
	}
	if n, err := s.confirmLineup(ev.ID); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	last := sh.calls[len(sh.calls)-1]
	if len(last) != 3 || !sh.mine[1] {
		t.Fatalf("%+v", last)
	}
	for _, r := range last {
		if r.Cells["name1"] == "Ben Sample" && !reflect.DeepEqual(r.Changed, []string{"title"}) {
			t.Fatalf("changed %v", r.Changed)
		}
		if r.Gone && r.Name != "Cleo Specimen" || r.Cells["name1"] == "Eva Mockup" && r.Cells["track"] != "infrastructure" {
			t.Fatalf("%+v", r)
		}
	}
	if a, err = s.pushLineup(ev.ID); err != nil || !reflect.DeepEqual((*asked)[1:], [][]uint{{5}}) {
		t.Fatalf("%+v %v %v", a, err, *asked)
	}
	if got := fmt.Sprint(lineupOnSite(t, gh)); strings.Contains(got, "Cleo") || !strings.Contains(got, "retold") || !strings.Contains(got, "Eva") {
		t.Fatal(got)
	}
	// Scores and ticks never moved each other.
	if talk(1).Score != 900 || talk(5).Score != 400 {
		t.Fatal("a score changed")
	}
}

func TestNobodyIsEmailedWhenThePushFails(t *testing.T) {
	s, gh, ev, sh, asked := ship42(t)
	sh.err = errors.New("The sheet already has a tab for this event with talks in it. Snort left it alone.")
	if _, err := s.confirmLineup(ev.ID); err == nil || !s.lu.m[ev.ID].Confirmed.IsZero() {
		t.Fatal("confirmed without the sheet")
	}
	sh.err = nil
	if _, err := s.confirmLineup(ev.ID); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNORT_ACCEPT_KEY", "")
	if _, err := s.pushLineup(ev.ID); err == nil || gh.made["conf42/src"] != 0 {
		t.Fatal("half a push without the key")
	}
	t.Setenv("SNORT_ACCEPT_KEY", "an invented key")
	s.feed = func(Event) ([]string, [][]string, error) { return nil, nil, errFeedDown }
	if _, err := s.pushLineup(ev.ID); err == nil || len(*asked) != 0 {
		t.Fatal("accepted although the lineup did not go out")
	}
}

func lineupShipCases() map[string]routeCase {
	call := func(t *testing.T, s *Server, path string, f map[string]string, open bool) *httptest.ResponseRecorder {
		body, ct := urlEncoded(f)
		return open42(s, path, body, ct, open)
	}
	return map[string]routeCase{
		"/admin/lineups/confirm": {"urlencoded", func(t *testing.T) {
			s, _, ev, sh, _ := ship42(t)
			f := map[string]string{"event": ev.ID}
			if rec := call(t, s, "/admin/lineups/confirm", f, false); rec.Code != 401 || len(sh.calls) != 0 {
				t.Fatal("confirmed without the login")
			}
			if rec := call(t, s, "/admin/lineups/confirm", f, true); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"count":4`) {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}},
		"/admin/lineups/push": {"urlencoded", func(t *testing.T) {
			s, _, ev, _, asked := ship42(t)
			s.confirmLineup(ev.ID)
			f := map[string]string{"event": ev.ID}
			if rec := call(t, s, "/admin/lineups/push", f, false); rec.Code != 401 || len(*asked) != 0 {
				t.Fatal("pushed without the login")
			}
			if rec := call(t, s, "/admin/lineups/push", f, true); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"accepted":4`) {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}},
		"/admin/lineups/edit": {"urlencoded", func(t *testing.T) {
			s, _, ev, _, _ := ship42(t)
			s.confirmLineup(ev.ID)
			f := map[string]string{"event": ev.ID, "key": talkKey(ev.ID, 2), "what": "track", "value": "Two words"}
			if rec := call(t, s, "/admin/lineups/edit", f, true); rec.Code != 422 {
				t.Fatalf("%d", rec.Code)
			}
			f["value"] = "Cloud"
			if rec := call(t, s, "/admin/lineups/edit", f, false); rec.Code != 401 {
				t.Fatal("edited without the login")
			}
			if rec := call(t, s, "/admin/lineups/edit", f, true); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"changes":1`) || s.lu.m[ev.ID].Talks[f["key"]].Track != "cloud" {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		}},
	}
}
