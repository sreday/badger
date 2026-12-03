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

// A new talk goes under the last row of its day and track; a track with no
// row yet goes under its day's last row; a day with no row takes the bottom.
func TestTalkRowFor(t *testing.T) {
	vals := [][]string{
		{"YouTube", "status", "name", "track", "", "day"},
		{"", "keynote", "", "1", "", "1"},
		{"", "talk", "Ada Example", "1", "", "1"},
		{"", "talk", "Ben Sample", "2", "", "1"},
		{"", "talk", "Cy Placeholder", "1", "", "2"},
		{},
	}
	for _, c := range []struct {
		day, track string
		at         int
		between    bool
	}{{"1", "1", 3, true}, {"1", "2", 4, true}, {"1", "3", 4, true}, {"2", "1", 5, false}, {"2", "2", 5, false}, {"3", "1", 5, false}} {
		at, between := talkRowFor(vals, c.day, c.track)
		if at != c.at || between != c.between {
			t.Errorf("day %s track %s: row %d between %v, want %d %v", c.day, c.track, at, between, c.at, c.between)
		}
	}
	if at, between := talkRowFor(vals[:1], "1", "1"); at != 1 || between {
		t.Errorf("empty tab: %d %v", at, between)
	}
}
