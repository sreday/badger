package snort

import (
	"strings"
	"testing"
	"time"
)

// Invented people and events only. The fake GitHub answers "failure" for
// every commit's workflow runs: none of these tests may depend on it.

func buildOf(t *testing.T, s *Server, id string) string {
	t.Helper()
	rec := do(t, s.Handler(), "GET", "/admin/build?event="+strings.ReplaceAll(id, "/", "%2F"), nil, "", true)
	_, after, _ := strings.Cut(rec.Body.String(), `"build":"`)
	st, _, _ := strings.Cut(after, `"`)
	return st
}

func buildLog(s *Server) string {
	var seq []string
	for _, e := range s.recent(20) {
		if e.What == "build" {
			seq = append(seq, e.Result)
		}
	}
	return strings.Join(seq, ",") // newest first
}

// The site is the judge: building while it still serves the old file, live
// when it serves the pushed one, whatever GitHub says about the runs. After
// 30 minutes it is "failed", and a later good look clears that.
func TestBuildIsJudgedByTheLiveSite(t *testing.T) {
	gh := newFakeGH()
	gh.put("sreday/llmday", "past/2026-hamburg-q4/_db/talks.csv", writeCSV(siteHeader, [][]string{sheetRow("Old Speaker", "Old", "old")}))
	s := testServer(t, gh)
	logs := captureLog(t)
	now := s.now()
	s.now = func() time.Time { return now }
	rows := [][]string{sheetRow("Jane Doe", "New talk", "about graphs")}
	s.feed = func(ev Event) ([]string, [][]string, error) { return sheetHeader(), rows, nil }
	id := "llmday/2026-hamburg-q4"

	gh.freezeSite() // the build has not landed
	if a := pushOf(t, s, id); a.Result != "pushed" {
		t.Fatalf("push: %+v", a)
	}
	if st := buildOf(t, s, id); st != "building" {
		t.Fatalf("right after the push: %q", st)
	}
	now = now.Add(29 * time.Minute)
	if st := buildOf(t, s, id); st != "building" {
		t.Fatalf("29 minutes in, Snort gave up: %q", st)
	}
	now = now.Add(2 * time.Minute)
	if st := buildOf(t, s, id); st != "failed" {
		t.Fatalf("31 minutes and the site still serves the old file: %q", st)
	}
	buildOf(t, s, id)
	if got := buildLog(s); got != "failed" {
		t.Fatalf("log: %q, want one failed entry", got)
	}
	if !strings.Contains(logs.String(), "Snort keeps looking") {
		t.Fatal("no log line when it gave up waiting")
	}
	// A re-run lands the build an hour later: the next look clears "failed".
	now = now.Add(time.Hour)
	gh.thawSite()
	if st := buildOf(t, s, id); st != "live" {
		t.Fatalf("the site serves the pushed file, still %q", st)
	}
	if got := buildLog(s); got != "live,failed" {
		t.Fatalf("log: %q", got)
	}
	if !strings.Contains(logs.String(), "is cleared") {
		t.Fatal("no log line when the failed state was cleared")
	}
	// Live is final: the site is not asked again.
	hits := gh.siteHits
	if st := buildOf(t, s, id); st != "live" || gh.siteHits != hits {
		t.Fatalf("live asked again: %q", st)
	}
}

// Someone pushed again since: the site serves what main holds now, which is
// live too. A site that is down is "building", not "failed", inside the wait.
func TestBuildLiveWhenTheSiteServesMain(t *testing.T) {
	gh := newFakeGH()
	gh.put("sreday/llmday", "past/2026-hamburg-q4/_db/talks.csv", writeCSV(siteHeader, [][]string{sheetRow("Old Speaker", "Old", "old")}))
	s := testServer(t, gh)
	rows := [][]string{sheetRow("Jane Doe", "New talk", "about graphs")}
	s.feed = func(ev Event) ([]string, [][]string, error) { return sheetHeader(), rows, nil }
	id := "llmday/2026-hamburg-q4"
	pushOf(t, s, id)
	gh.siteDown = true
	if st := buildOf(t, s, id); st != "building" {
		t.Fatalf("site down: %q", st)
	}
	gh.siteDown = false
	gh.put("sreday/llmday", "past/2026-hamburg-q4/_db/talks.csv", writeCSV(siteHeader, [][]string{sheetRow("Jane Doe", "New talk", "about graphs"), sheetRow("Acme Person", "Later", "x")}))
	if st := buildOf(t, s, id); st != "live" {
		t.Fatalf("the site serves main: %q", st)
	}
}

// Conf42 serves no lineup file: its event page must show every talk title.
func TestConf42BuildIsJudgedByThePage(t *testing.T) {
	gh := newFakeGH()
	header := []string{"Featured", "Track", "Name1", "JobTitle1", "Company1", "Title", "Abstract", "Picture"}
	gh.put("conf42/src", "_db/DEVOPS_2027.csv", writeCSV(header, [][]string{{"", "1", "Old Speaker", "SRE", "Acme", "Old", "old", "Old Speaker_devops.png"}}))
	s := testServer(t, gh)
	rows := [][]string{{"", "1", "Jane Doe", "Engineer", "Acme", "Graphs & <charts>", "about graphs", "Jane Doe_devops.png"}}
	s.feed = func(ev Event) ([]string, [][]string, error) { return header, rows, nil }
	gh.pages = map[string][]byte{"devops2027": []byte("<h3>Old</h3>")}
	if a := pushOf(t, s, "conf42/devops2027"); a.Result != "pushed" {
		t.Fatalf("push: %+v", a)
	}
	if st := buildOf(t, s, "conf42/devops2027"); st != "building" {
		t.Fatalf("the page still shows the old lineup: %q", st)
	}
	gh.mu.Lock()
	gh.pages["devops2027"] = []byte("<h3>Graphs &amp; &lt;charts&gt;</h3>")
	gh.mu.Unlock()
	if st := buildOf(t, s, "conf42/devops2027"); st != "live" {
		t.Fatalf("the page shows the talk: %q", st)
	}
}

// A card waits for the website to list its speaker, for 30 minutes; then it
// asks, keeps looking, and goes on by itself when the site catches up.
func TestCardWaitsForTheSiteAndNeverLatches(t *testing.T) {
	s, gh, mail, _, _, onb := speakerWorld(t)
	now := s.now()
	s.now = func() time.Time { return now }
	waitingCard(t, s, mail, "m40")
	s.sp.mu.Lock()
	tk := s.talkByID("m40")
	tk.HeadReady = true // the headshot is on the sites
	s.sp.mu.Unlock()
	gh.freezeSite()
	s.addTalks([]string{"m40"})
	s.runSteps()
	card := func() talk {
		s.sp.mu.Lock()
		defer s.sp.mu.Unlock()
		return *s.talkByID("m40")
	}
	if c := card(); c.State != tWorking || c.Step != "live" || c.Note != "the website is building" {
		t.Fatalf("after the push: %s %s %q", c.State, c.Step, c.Note)
	}
	now = now.Add(31 * time.Minute)
	s.runSteps()
	if c := card(); c.State != tNeeds || c.Step != "live" || !strings.Contains(c.Note, "keeps looking") {
		t.Fatalf("31 minutes, not listed: %s %s %q", c.State, c.Step, c.Note)
	}
	if *onb != 0 {
		t.Fatal("onboarding scheduled for a speaker the website does not list")
	}
	now = now.Add(20 * time.Minute)
	s.runSteps() // still not listed: stays
	if c := card(); c.State != tNeeds {
		t.Fatalf("state %s", c.State)
	}
	gh.thawSite() // the build landed after all
	s.runSteps()  // the look clears it
	s.runSteps()  // and the card goes on
	if c := card(); c.State != tWorking || c.Step != "sent" || *onb != 1 {
		t.Fatalf("the site lists the speaker: %s %s %q, onboarding %d", c.State, c.Step, c.Note, *onb)
	}
}
