package snort

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Everybody here is invented. The bugs the scouts found on 2026-12-26.

func TestTickedTalkNeverLeaves(t *testing.T) {
	s, _, ev := lineupServer(t)
	rows := []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One"), sub42(2, "Ada Example", "ada@example.com", "Two"), sub42(3, "Ben Sample", "ben@example.com", "Three")}
	s.takeSubmissions(ev, rows)
	score42(s, ev, 1, 500).Picked = true
	score42(s, ev, 2, 600).Picked = true
	score42(s, ev, 1, 500).Given = true
	l := s.lu.m[ev.ID]
	if n := len(l.ticked()); n != 2 {
		t.Fatalf("%d ticked talks listed", n)
	}
	s.takeSubmissions(ev, rows[1:]) // the first is withdrawn
	if x := l.Talks[talkKey(ev.ID, 1)]; x == nil || !x.Gone || len(l.ticked()) != 2 {
		t.Fatalf("withdrawn: %+v", x)
	}
}

func TestAnEmptyReadKeepsTheList(t *testing.T) {
	s, _, ev := lineupServer(t)
	old := cfpSubmissions
	defer func() { cfpSubmissions = old }()
	rows := []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One")}
	cfpSubmissions = func(name string) ([]submissionRow, error) {
		if name == ev.Name {
			return rows, nil
		}
		return nil, nil
	}
	s.readLineups()
	score42(s, ev, 1, 500)
	rows = nil
	s.readLineups()
	if x := s.lu.m[ev.ID].Talks[talkKey(ev.ID, 1)]; x == nil || x.Score != 500 || s.lu.problem == "" {
		t.Fatalf("%+v %q", x, s.lu.problem)
	}
}

func TestBlindNames(t *testing.T) {
	p := []lineupPerson{{Name: "Dev Lukasz", Company: "Initech"}}
	got := blind("I am Dev Łukasz of Initech, call +48 600 700 800 or github.com/dlu. ŁUKASZ shows dev teams how a dev releases; dev lukasz.", p)
	want := "I am [speaker] [speaker] of [company], call [number] or [link] [speaker] shows dev teams how a dev releases; [speaker] [speaker]."
	if got != want {
		t.Fatalf("%q", got)
	}
}

func TestRowTakenOutByHandIsNotEmailed(t *testing.T) {
	s, gh, ev, sh, asked := ship42(t)
	if _, err := s.confirmLineup(ev.ID); err != nil {
		t.Fatal(err)
	}
	var left []map[string]string
	for _, c := range sh.cells {
		if c["name1"] == "Ben Sample" {
			continue
		}
		if c["name1"] == "Cleo Specimen" {
			c = maps.Clone(c)
			c["title"] = "Corrected by hand"
		}
		left = append(left, c)
	}
	sh.cells = left
	a, err := s.pushLineup(ev.ID)
	if err != nil || fmt.Sprint(*asked) != "[[1 3 4]]" || !strings.Contains(a.Note, "1 ticked talk(s) are not in the sheet") || a.Emails != 1 {
		t.Fatalf("%+v %v %v", a, err, *asked)
	}
	if strings.Contains(fmt.Sprint(lineupOnSite(t, gh)), "Ben") {
		t.Fatal("published")
	}
}

func TestATrialConfirmDoesNotFixTheTracks(t *testing.T) {
	for _, pushed := range []bool{false, true} {
		s, _, ev, _, _ := ship42(t)
		if _, err := s.confirmLineup(ev.ID); err != nil {
			t.Fatal(err)
		}
		l := s.lu.m[ev.ID]
		if pushed {
			l.Pushed = s.now()
		}
		topics := []string{"Kubernetes operators", "Security scanning secrets", "Observability with traces", "Data pipelines", "Platform teams", "LLM agents"}
		for i := 0; i < 36; i++ {
			k := fmt.Sprintf("extra%d", i)
			l.Talks[k] = &lineupTalk{ID: uint(100 + i), Title: fmt.Sprintf("%s %d", topics[i%6], i), People: []lineupPerson{{Name: fmt.Sprintf("Person Number%c", 'a'+i)}}, Score: 300 + i, Picked: true}
			if i >= 26 {
				l.Talks[k].People[0].Name = fmt.Sprintf("Human Number%c", 'a'+i-26)
			}
		}
		l.giveTracks()
		size := map[string]int{}
		for _, x := range l.ticked() {
			if !x.Keynote {
				size[x.Track]++
			}
		}
		for name, n := range size {
			if n > trackMax || n < trackMin || name == "" {
				t.Fatalf("pushed %v: %v", pushed, size)
			}
		}
	}
}

func TestPoolFollowsTheSpeakers(t *testing.T) {
	s, ev := pool42(t, "20")
	row := sub42(2, "Ben Sample", "ben@example.com", "Two")
	s.fillPool()
	id := poolID(talkKey(ev.ID, 2))
	card := func() *talk { return s.talkByID(id) }
	saveBytes(filepath.Join(s.talkDir(id), "raw-0.png"), []byte("bens cut-out"))
	saveBytes(filepath.Join(s.talkDir(id), head42File), skyPNG())
	card().Shots[0], card().HeadReady = shotJob{State: "picked", Pick: 0}, true

	// A co-speaker joins, first in line: Ben's cut-out moves to his place.
	row.People = []lineupPerson{{Name: "Finn Dummy", Email: "f@example.com", Primary: true}, {Name: "Ben Sample", Email: "ben@example.com", HasPhoto: true}}
	all := []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One"), row, sub42(3, "Cleo Specimen", "cleo@example.com", "Three")}
	s.takeSubmissions(ev, all)
	s.fillPool()
	c := card()
	raw, _ := os.ReadFile(filepath.Join(s.talkDir(id), "raw-1.png"))
	if c == nil || c.HeadReady || len(c.Shots) != 2 || c.Shots[0].State != "nophoto" || c.Shots[1].State != "picked" || string(raw) != "bens cut-out" || fileThere(filepath.Join(s.talkDir(id), head42File)) {
		t.Fatalf("%+v %q", c, raw)
	}

	// Finn's photo comes later: only Finn is edited.
	all[1].People[0].HasPhoto = true
	s.takeSubmissions(ev, all)
	old := cfpPhotos
	cfpPhotos = func(uint) ([]cfpSpeaker, error) {
		return []cfpSpeaker{{Name: "Finn Dummy", Photo: "data:image/jpeg;base64,YQ=="}}, nil
	}
	defer func() { cfpPhotos = old }()
	c.At = s.now().Add(-2 * time.Hour)
	s.fillPool()
	if c = card(); c.Shots[0].State != jobQueued || c.Shots[1].State != "picked" || !fileThere(filepath.Join(s.talkDir(id), "raw-1.png")) {
		t.Fatalf("late photo: %+v", c.Shots)
	}
}

func TestNoEditIsPaidTwice(t *testing.T) {
	s, ev := pool42(t, "1")
	s.fillPool()
	c := s.sp.st.Pool[0]
	start := s.now()
	clock := start
	s.now = func() time.Time { return clock }
	s.bud = nil
	if q := shotQueue(t, s); len(q) != 1 || q[0].Kind != "edit" {
		t.Fatalf("%+v", q)
	}
	// The creations are in and being cut: not an edit to hand out again.
	clock = start.Add(31 * time.Minute)
	c.Shots[0].Cutting = clock.Add(-4 * time.Minute)
	if q := shotQueue(t, s); len(q) != 0 {
		t.Fatalf("paid again: %+v", q)
	}
	// Both creations have a fault, said by two runs: one new pair.
	c.Shots[0].State, c.Shots[0].Creations = jobChecking, 2
	for i, want := range []int{200, 409} {
		body, ct := jsonBody(map[string]any{"pick": -1, "reasons": "a fault"})
		if rec := bearer(t, s, "/api/shots/"+jobID(c, 0)+"/verdict", s.routineToken(), body, ct); rec.Code != want {
			t.Fatalf("verdict %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if j := c.Shots[0]; j.Tries != 1 || j.State != jobQueued || !j.Cutting.IsZero() {
		t.Fatalf("%+v", j)
	}
	_ = ev
}

func readyCard(s *Server, ev Event, id uint, name string) {
	s.sp.st.Pool = append(s.sp.st.Pool, &talk{ID: poolID(talkKey(ev.ID, id)), HeadReady: true, People: []person{{Name: name}}})
}
