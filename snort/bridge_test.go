package snort

import (
	"strings"
	"testing"
)

// Snap's fixes reach a website through these three calls.
func TestBridgeSyncedAndPush(t *testing.T) {
	gh := newFakeGH()
	gh.put("sreday/llmday", "past/2026-hamburg-q4/_db/talks.csv", writeCSV(siteHeader, [][]string{sheetRow("Old Speaker", "Old", "old")}))
	s := testServer(t, gh)
	rows := [][]string{sheetRow("Old Speaker", "Old", "old")}
	s.feed = func(ev Event) ([]string, [][]string, error) { return sheetHeader(), rows, nil }
	const id = "llmday/2026-hamburg-q4"

	found := false
	for _, ev := range s.LineupEvents() {
		found = found || ev.ID == id && ev.Brand == "llmday" && ev.Year == 2026 && ev.Quarter == 4
	}
	if !found {
		t.Fatalf("events: %+v", s.LineupEvents())
	}
	if ok, err := s.LineupSynced(id); err != nil || !ok {
		t.Fatalf("the site has the sheet's rows: %v %v", ok, err)
	}
	rows = [][]string{sheetRow("Old Speaker", "New title", "old")}
	if ok, err := s.LineupSynced(id); err != nil || ok {
		t.Fatalf("the sheet moved on: %v %v", ok, err)
	}
	p := s.PushLineup(id, "Snap")
	if p.Result != "pushed" || !strings.Contains(p.URL, "/commit/") {
		t.Fatalf("push: %+v", p)
	}
	if ok, _ := s.LineupSynced(id); !ok {
		t.Fatal("after the push the site matches again")
	}
	if l := s.recent(1); len(l) != 1 || l[0].Who != "Snap" || l[0].Result != "pushed" {
		t.Fatalf("Snort's log: %+v", l)
	}
	if _, err := s.LineupSynced("llmday/nope"); err == nil {
		t.Fatal("an unknown event is an error")
	}
}
