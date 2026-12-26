package snap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Everybody here is invented.

// bookSheet is a spreadsheet served like the Sheets API: tabs by title.
type bookSheet struct {
	tabs map[string][][]string
	gids map[string]int64
	puts int
}

var pictureFormula = regexp.MustCompile(`^=C(\d+)(?:&" & "&G(\d+))?&"([^"]+)"$`)

func (b *bookSheet) server(t *testing.T) *httptest.Server {
	byGID := func(g int64) string {
		for k, v := range b.gids {
			if v == g {
				return k
			}
		}
		t.Fatalf("no tab %d", g)
		return ""
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := url.PathUnescape(r.URL.EscapedPath())
		tabRange, isVals := strings.CutPrefix(p, "/book/values/")
		switch {
		case r.Method == "GET" && p == "/book":
			var out []any
			for k, g := range b.gids {
				out = append(out, map[string]any{"properties": map[string]any{"sheetId": g, "title": k}})
			}
			json.NewEncoder(w).Encode(map[string]any{"sheets": out})
		case r.Method == "GET" && isVals:
			json.NewEncoder(w).Encode(map[string]any{"values": b.tabs[strings.Trim(tabRange, "'")]})
		case r.Method == "PUT" && isVals:
			b.puts++
			tab, cell, _ := strings.Cut(tabRange, "!")
			tab = strings.Trim(tab, "'")
			row, _ := strconv.Atoi(cell[1:])
			var in struct{ Values [][]string }
			json.NewDecoder(r.Body).Decode(&in)
			line := append([]string(nil), b.tabs[tab][row-1]...)
			line[cell[0]-'A'] = in.Values[0][0]
			b.tabs[tab][row-1] = line
		case r.Method == "POST" && p == "/book:batchUpdate":
			var in struct {
				Requests []struct {
					AddSheet *struct {
						Properties struct {
							SheetID int64 `json:"sheetId"`
							Title   string
						}
					}
					InsertDimension, DeleteDimension *struct {
						Range struct {
							SheetID    int64 `json:"sheetId"`
							StartIndex int
						}
					}
					UpdateCells *struct {
						Start struct {
							SheetID  int64 `json:"sheetId"`
							RowIndex int
						}
						Rows []struct {
							Values []struct {
								UserEnteredValue struct{ StringValue, FormulaValue string }
							}
						}
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			for _, q := range in.Requests {
				switch {
				case q.AddSheet != nil:
					title := q.AddSheet.Properties.Title
					if _, taken := b.gids[title]; taken {
						http.Error(w, "taken", 400)
						return
					}
					b.gids[title], b.tabs[title] = q.AddSheet.Properties.SheetID, nil
				case q.InsertDimension != nil:
					k, at := byGID(q.InsertDimension.Range.SheetID), q.InsertDimension.Range.StartIndex
					b.tabs[k] = append(b.tabs[k][:at:at], append([][]string{nil}, b.tabs[k][at:]...)...)
				case q.DeleteDimension != nil:
					k, at := byGID(q.DeleteDimension.Range.SheetID), q.DeleteDimension.Range.StartIndex
					b.tabs[k] = append(b.tabs[k][:at:at], b.tabs[k][at+1:]...)
				case q.UpdateCells != nil:
					k := byGID(q.UpdateCells.Start.SheetID)
					for i, row := range q.UpdateCells.Rows {
						at := q.UpdateCells.Start.RowIndex + i
						var line []string
						for _, v := range row.Values {
							line = append(line, v.UserEnteredValue.StringValue+v.UserEnteredValue.FormulaValue)
						}
						for j, v := range line {
							if m := pictureFormula.FindStringSubmatch(v); m != nil {
								if m[1] != strconv.Itoa(at+1) {
									t.Errorf("row %d has the formula %q", at+1, v)
								}
								line[j] = line[2] + m[3]
								if m[2] != "" {
									line[j] = line[2] + " & " + line[6] + m[3]
								}
							}
						}
						for len(b.tabs[k]) <= at {
							b.tabs[k] = append(b.tabs[k], nil)
						}
						b.tabs[k][at] = line
					}
				}
			}
			w.Write([]byte("{}"))
		default:
			http.Error(w, "no", 404)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

var head42 = []string{"Featured", "Track", "Name1", "", "JobTitle1", "Company1", "Name2", "Title", "Picture"}

func row42(name, name2, track, title string) bridge.TalkRow {
	c := map[string]string{"featured": "No", "track": track, "name1": name, "email": "x@example.com", "name2": name2, "title": title, "picture": name + "_devops.png"}
	if name2 != "" {
		c["picture"] = name + " & " + name2 + "_devops.png"
	}
	return bridge.TalkRow{Cells: c}
}

func TestLineupTab(t *testing.T) {
	b := &bookSheet{tabs: map[string][][]string{"DEVOPS_2026": {{"keep"}}}, gids: map[string]int64{"DEVOPS_2026": 5}}
	s := newTestServer(t, time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
	s.sheets = NewSheets(func() (string, error) { return "tok", nil })
	s.sheets.API = b.server(t).URL
	s.google.ClientID, s.google.ClientSecret = "id", "secret"
	s.google.tok = googleToken{RefreshToken: "r", Email: "mark@sreday.com", Scope: "openid " + scopeSheets}
	os.WriteFile(filepath.Join(s.dir, "sheets.json"), []byte(`{"conf42":"book"}`), 0o600)
	s.SetLineups(&fakeSite{synced: true, events: []bridge.LineupEvent{{ID: "conf42/devops2027", Brand: "conf42", Name: "Conf42 DevOps 2027", Tab: "DEVOPS_2027"}}})
	const ev = "conf42/devops2027"

	// No tab: one is made, whole.
	if err := s.SyncTalks(ev, head42, []bridge.TalkRow{row42("Ada Example", "", "cloud", "One"), row42("Ben Sample", "Cleo Specimen", "data", "Two")}, false); err != nil {
		t.Fatal(err)
	}
	want := [][]string{head42,
		{"No", "cloud", "Ada Example", "x@example.com", "", "", "", "One", "Ada Example_devops.png"},
		{"No", "data", "Ben Sample", "x@example.com", "", "", "Cleo Specimen", "Two", "Ben Sample & Cleo Specimen_devops.png"}}
	if !reflect.DeepEqual(b.tabs["DEVOPS_2027"], want) || len(b.tabs["DEVOPS_2026"]) != 1 {
		t.Fatalf("%v", b.tabs)
	}

	// A tab with talks that Snort never wrote is left alone.
	if err := s.SyncTalks(ev, head42, []bridge.TalkRow{row42("Dag Placeholder", "", "data", "Three")}, false); err == nil || !reflect.DeepEqual(b.tabs["DEVOPS_2027"], want) {
		t.Fatalf("written over: %v", err)
	}

	// An amendment, on a tab somebody typed into: one row in under its
	// track, one title, one row out. The typed cell stays.
	b.tabs["DEVOPS_2027"][1][4] = "typed by hand"
	title := row42("Ben Sample", "Cleo Specimen", "data", "Two, again")
	title.Name, title.Title, title.Changed = "Ben Sample", "Two", []string{"title"}
	amend := []bridge.TalkRow{row42("Dag Placeholder", "", "cloud", "Three"), title}
	for i := 0; i < 2; i++ { // the second time nothing is doubled
		if err := s.SyncTalks(ev, head42, amend, true); err != nil {
			t.Fatal(err)
		}
	}
	got := b.tabs["DEVOPS_2027"]
	if len(got) != 4 || got[1][4] != "typed by hand" || got[2][2] != "Dag Placeholder" || got[3][7] != "Two, again" {
		t.Fatalf("%v", got)
	}
	if err := s.SyncTalks(ev, head42, []bridge.TalkRow{{Name: "Ada Example", Title: "One", Gone: true}}, true); err != nil || len(b.tabs["DEVOPS_2027"]) != 3 || b.tabs["DEVOPS_2027"][1][2] != "Dag Placeholder" {
		t.Fatalf("%v %v", err, b.tabs["DEVOPS_2027"])
	}
}
