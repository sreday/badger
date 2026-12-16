package snap

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// gridSheet is one tab served like the Sheets API, with the grid's own row
// count, and batch updates applied all or nothing as Google does.
type gridSheet struct {
	mu      sync.Mutex
	rows    [][]string
	grid    int        // rows the grid has
	batches [][]string // per batchUpdate call: the kinds of its requests, in order
	fail    bool       // the next batch is refused
	before  func()     // runs when a batch arrives, before it is applied: what a person did meanwhile
}

var concat = regexp.MustCompile(`^=CONCATENATE\(([A-Z])(\d+),"\.png"\)$`)

func (g *gridSheet) server(t *testing.T) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := url.PathUnescape(r.URL.EscapedPath())
		switch {
		case r.Method == http.MethodGet && p == "/sheet1":
			g.mu.Lock()
			defer g.mu.Unlock()
			fmt.Fprintf(w, `{"sheets":[{"properties":{"sheetId":7,"title":"Testville 2027 Q1","gridProperties":{"rowCount":%d}}}]}`, g.grid)
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/sheet1/values/"):
			g.mu.Lock()
			defer g.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"values": g.rows})
		case r.Method == http.MethodPost && p == "/sheet1:batchUpdate":
			var in struct {
				Requests []map[string]json.RawMessage `json:"requests"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			g.mu.Lock()
			hook := g.before
			g.before = nil
			g.mu.Unlock()
			if hook != nil {
				hook()
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			var kinds []string
			rows, grid := append([][]string(nil), g.rows...), g.grid
			ok := !g.fail
			for _, req := range in.Requests {
				for kind, raw := range req {
					kinds = append(kinds, kind)
					switch kind {
					case "insertDimension":
						var a struct {
							Range             struct{ StartIndex int }
							InheritFromBefore bool
						}
						json.Unmarshal(raw, &a)
						at := a.Range.StartIndex
						// right under the last row only when it inherits from the row above
						if at > grid || at == grid && !a.InheritFromBefore {
							ok = false
							break
						}
						for len(rows) < at {
							rows = append(rows, nil)
						}
						rows = append(rows[:at], append([][]string{nil}, rows[at:]...)...)
						grid++
					case "updateCells":
						var a struct {
							Start struct{ RowIndex int }
							Rows  []struct {
								Values []struct {
									UserEnteredValue struct {
										StringValue  *string  `json:"stringValue"`
										NumberValue  *float64 `json:"numberValue"`
										FormulaValue *string  `json:"formulaValue"`
									} `json:"userEnteredValue"`
								}
							}
						}
						json.Unmarshal(raw, &a)
						at := a.Start.RowIndex
						if at >= grid {
							ok = false // writing under the grid's last row is refused
							break
						}
						for len(rows) <= at {
							rows = append(rows, nil)
						}
						out := make([]string, len(a.Rows[0].Values))
						for i, v := range a.Rows[0].Values {
							switch u := v.UserEnteredValue; {
							case u.StringValue != nil:
								out[i] = *u.StringValue
							case u.NumberValue != nil:
								out[i] = fmt.Sprint(*u.NumberValue)
							case u.FormulaValue != nil:
								m := concat.FindStringSubmatch(*u.FormulaValue)
								if m == nil || m[2] != fmt.Sprint(at+1) {
									t.Errorf("formula %q in row %d", *u.FormulaValue, at+1)
									break
								}
								out[i] = out[int(m[1][0]-'A')] + ".png"
							}
						}
						rows[at] = out
					}
				}
			}
			g.batches = append(g.batches, kinds)
			if !ok {
				http.Error(w, "no", http.StatusBadRequest)
				return
			}
			g.rows, g.grid = rows, grid
			w.Write([]byte("{}"))
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func talkRig(t *testing.T, g *gridSheet) *Server {
	s := newTestServer(t, time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC))
	s.sheets = NewSheets(func() (string, error) { return "tok", nil })
	s.sheets.API = g.server(t).URL
	s.google.ClientID, s.google.ClientSecret = "id", "secret"
	s.google.tok = googleToken{RefreshToken: "r", Email: "mark@sreday.com", Scope: "openid " + scopeSheets}
	os.WriteFile(filepath.Join(s.dir, "sheets.json"), []byte(`{"sreday":"sheet1"}`), 0o600)
	s.SetLineups(&fakeSite{synced: true, events: []bridge.LineupEvent{
		{ID: "sreday/2027-testville-q1", Brand: "sreday", Name: "SREday Testville 2027 Q1", Day: "2027-02-10", City: "Testville", Year: 2027, Quarter: 1, Upcoming: true}}})
	return s
}

func talkTab() [][]string {
	return [][]string{
		{"YouTube", "status", "name", "track", "", "day", "organization", "photo"},
		{"", "talk", "Ada Example", "1", "ada@example.com", "1", "Initech", "Ada Example.png"},
		{"", "talk", "Ben Sample", "2", "ben@example.com", "1", "Globex", "Ben Sample.png"},
	}
}

func newTalk(name, track string) map[string]string {
	return map[string]string{"status": "talk", "name": name, "track": track, "day": "1", "organization": "Acme", "photo": name + ".png", "email": "jane@example.com"}
}

// Someone adds a row by hand under the tab's last row while Snap is writing
// a new talk there: the hand-added row keeps every cell. The talk goes in
// as one request that opens its own row first.
func TestNewTalkNeverWritesOverAHandAddedRow(t *testing.T) {
	g := &gridSheet{rows: talkTab(), grid: 3} // a full tab: no spare row under the last one
	s := talkRig(t, g)
	hand := []string{"", "talk", "Hand Added", "2", "hand@example.com", "1", "Hooli", "Hand Added.png"}
	g.before = func() { // between Snap's read and its write
		g.mu.Lock()
		g.rows, g.grid = append(g.rows, hand), g.grid+1
		g.mu.Unlock()
	}
	row, err := s.AppendTalk("sreday/2027-testville-q1", newTalk("Jane Doe", "2"))
	if err != nil {
		t.Fatal(err)
	}
	if len(g.batches) != 1 || !reflect.DeepEqual(g.batches[0][:3], []string{"insertDimension", "updateCells", "copyPaste"}) {
		t.Fatalf("one request, the row opened before it is filled: %v", g.batches)
	}
	want := []string{"", "talk", "Jane Doe", "2", "jane@example.com", "1", "Acme", "Jane Doe.png"}
	if !reflect.DeepEqual(g.rows[row], want) {
		t.Fatalf("the new row %d: %v", row, g.rows[row])
	}
	found := false
	for _, r := range g.rows {
		found = found || reflect.DeepEqual(r, hand)
	}
	if !found || len(g.rows) != 5 {
		t.Fatalf("the hand-added row was touched: %v", g.rows)
	}
	for i, r := range talkTab() {
		if !reflect.DeepEqual(g.rows[i], r) {
			t.Fatalf("row %d changed: %v", i, g.rows[i])
		}
	}
}

// New talks in a full tab leave no empty row under the lineup.
func TestNewTalkLeavesNoEmptyRow(t *testing.T) {
	g := &gridSheet{rows: talkTab(), grid: 3}
	s := talkRig(t, g)
	for _, n := range [][2]string{{"Jane Doe", "2"}, {"John Roe", "1"}, {"Jo Bloggs", "2"}} {
		if _, err := s.AppendTalk("sreday/2027-testville-q1", newTalk(n[0], n[1])); err != nil {
			t.Fatal(err)
		}
	}
	if len(g.rows) != 6 || g.grid != 6 {
		t.Fatalf("%d rows filled, the grid has %d", len(g.rows), g.grid)
	}
}

// Its track ends above other rows: the row opens there, in the same single
// request, and the rows below move down untouched.
func TestNewTalkBetweenRows(t *testing.T) {
	g := &gridSheet{rows: talkTab(), grid: 50}
	s := talkRig(t, g)
	row, err := s.AppendTalk("sreday/2027-testville-q1", newTalk("Jane Doe", "1"))
	if err != nil {
		t.Fatal(err)
	}
	if row != 2 || len(g.batches) != 1 || g.batches[0][0] != "insertDimension" || g.batches[0][1] != "updateCells" || g.batches[0][2] != "copyPaste" {
		t.Fatalf("row %d, requests %v", row, g.batches)
	}
	if g.rows[2][2] != "Jane Doe" || g.rows[2][3] != "1" || g.rows[3][2] != "Ben Sample" || len(g.rows) != 4 {
		t.Fatalf("tab: %v", g.rows)
	}
}

// A refused request leaves the tab exactly as it was: no empty row behind.
func TestNewTalkRefusedLeavesTheTabAlone(t *testing.T) {
	g := &gridSheet{rows: talkTab(), grid: 50, fail: true}
	s := talkRig(t, g)
	if _, err := s.AppendTalk("sreday/2027-testville-q1", newTalk("Jane Doe", "1")); err == nil {
		t.Fatal("a refused write should be an error")
	}
	if len(g.batches) != 1 || !reflect.DeepEqual(g.rows, talkTab()) || g.grid != 50 {
		t.Fatalf("the tab changed: %d requests, %v", len(g.batches), g.rows)
	}
}

// Two talks confirmed at once get a row each.
func TestTwoNewTalksAtOnce(t *testing.T) {
	g := &gridSheet{rows: talkTab(), grid: 3}
	s := talkRig(t, g)
	var wg sync.WaitGroup
	for _, name := range []string{"Jane Doe", "John Roe"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.AppendTalk("sreday/2027-testville-q1", newTalk(name, "2")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	names := map[string]int{}
	for _, r := range g.rows[1:] {
		names[r[2]]++
	}
	if len(g.rows) != 5 || names["Jane Doe"] != 1 || names["John Roe"] != 1 || names["Ada Example"] != 1 || names["Ben Sample"] != 1 {
		t.Fatalf("tab: %v", g.rows)
	}
}
