package snap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A tab whose grid is full: Tabs tells how many rows it has, and AddRows
// asks for more at the bottom of that tab.
func TestAddRowsToAFullTab(t *testing.T) {
	var asked map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/sheet1":
			w.Write([]byte(`{"sheets":[{"properties":{"sheetId":7,"title":"Testville 2027 Q1","gridProperties":{"rowCount":3}}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/sheet1:batchUpdate":
			json.NewDecoder(r.Body).Decode(&asked)
			w.Write([]byte("{}"))
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	defer ts.Close()
	c := NewSheets(func() (string, error) { return "tok", nil })
	c.API = ts.URL
	tabs, err := c.Tabs("sheet1")
	if err != nil || len(tabs) != 1 || tabs[0].Rows != 3 || tabs[0].GID != 7 {
		t.Fatalf("tabs = %+v, %v", tabs, err)
	}
	if err := c.AddRows("sheet1", tabs[0].GID, 1); err != nil {
		t.Fatal(err)
	}
	reqs, _ := asked["requests"].([]any)
	if len(reqs) != 1 {
		t.Fatalf("asked %v", asked)
	}
	ad, _ := reqs[0].(map[string]any)["appendDimension"].(map[string]any)
	if ad["sheetId"] != float64(7) || ad["dimension"] != "ROWS" || ad["length"] != float64(1) {
		t.Fatalf("asked %v", asked)
	}
}

// A new talk goes under the last row of its track; a track with no row yet,
// or the last track of the tab, takes the bottom.
func TestTalkRowFor(t *testing.T) {
	vals := [][]string{
		{"YouTube", "status", "name", "track"},
		{"", "keynote", "", "1"},
		{"", "talk", "Ada Example", "1"},
		{"", "talk", "Ben Sample", "2"},
		{},
	}
	for track, want := range map[string]struct {
		at      int
		between bool
	}{"1": {3, true}, "2": {4, false}, "3": {4, false}, "": {4, false}} {
		at, between := talkRowFor(vals, track)
		if at != want.at || between != want.between {
			t.Errorf("track %q: row %d between %v, want %d %v", track, at, between, want.at, want.between)
		}
	}
	if at, between := talkRowFor(vals[:1], "1"); at != 1 || between {
		t.Errorf("empty tab: %d %v", at, between)
	}
}
