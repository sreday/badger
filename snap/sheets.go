package snap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Sheets is Snap's small Google Sheets client, for the lineup sheets only
// (fixes.go). It runs on Snap's own Google connection.
type Sheets struct {
	Token func() (string, error)
	API   string // tests point it elsewhere
	http  *http.Client
}

func NewSheets(token func() (string, error)) *Sheets {
	return &Sheets{Token: token, API: "https://sheets.googleapis.com/v4/spreadsheets", http: &http.Client{Timeout: 60 * time.Second}}
}

var errSheets = errors.New("Google Sheets did not answer as expected")

func (c *Sheets) do(method, path string, q url.Values, in, out any) error {
	tok, err := c.Token()
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	u := c.API + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errSheets
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return errSheets
	}
	if resp.StatusCode/100 != 2 {
		// Never the body: it can quote the sheet.
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("Google Sheets said no (%d): reconnect Google in Snap's Gmail menu, or the account can't edit this sheet", resp.StatusCode)
		}
		return fmt.Errorf("Google Sheets answered %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// SheetTab is one tab of a spreadsheet.
type SheetTab struct {
	Title string
	GID   int64
	Rows  int // rows the tab's grid has (0: not told)
}

// Tabs lists a spreadsheet's tabs.
func (c *Sheets) Tabs(id string) ([]SheetTab, error) {
	var a struct {
		Sheets []struct {
			Properties struct {
				SheetID int64  `json:"sheetId"`
				Title   string `json:"title"`
				Grid    struct {
					RowCount int `json:"rowCount"`
				} `json:"gridProperties"`
			} `json:"properties"`
		} `json:"sheets"`
	}
	if err := c.do(http.MethodGet, "/"+id, url.Values{"fields": {"sheets.properties(sheetId,title,gridProperties.rowCount)"}}, nil, &a); err != nil {
		return nil, err
	}
	var out []SheetTab
	for _, s := range a.Sheets {
		out = append(out, SheetTab{Title: s.Properties.Title, GID: s.Properties.SheetID, Rows: s.Properties.Grid.RowCount})
	}
	return out, nil
}

// SheetCell is one cell to write: a number, a formula, or plain text (the
// first that is set). Plain text is never read as a formula.
type SheetCell struct {
	Text    string
	Number  *float64
	Formula string
}

func (x SheetCell) value() map[string]any {
	v := map[string]any{}
	switch {
	case x.Formula != "":
		v["formulaValue"] = x.Formula
	case x.Number != nil:
		v["numberValue"] = *x.Number
	case x.Text != "":
		v["stringValue"] = x.Text
	}
	return v
}

// InsertTalkRow opens a fresh row at a 0-based row index and fills it, in
// ONE batch: Google does all of it or none. Because the row is always new,
// nothing a person typed can be written over: a row someone added a moment
// ago only ends up one line lower. The new row takes the look (fills,
// borders) of the row above. Right under a full tab's last row works too:
// Google opens a row there as long as it inherits from the row above, so no
// spare row is added first (one was, until 2026-12-15, and stayed behind
// empty under the lineup). Each cell goes in in its own kind; more: further
// requests of the same batch (the track colour).
func (c *Sheets) InsertTalkRow(id string, gid int64, at int, cells []SheetCell, more ...any) error {
	vals := make([]any, len(cells))
	for i, x := range cells {
		vals[i] = map[string]any{"userEnteredValue": x.value()}
	}
	var reqs []any
	reqs = append(reqs,
		map[string]any{"insertDimension": map[string]any{
			"range":             map[string]any{"sheetId": gid, "dimension": "ROWS", "startIndex": at, "endIndex": at + 1},
			"inheritFromBefore": at > 0,
		}},
		map[string]any{"updateCells": map[string]any{
			"start":  map[string]any{"sheetId": gid, "rowIndex": at, "columnIndex": 0},
			"rows":   []any{map[string]any{"values": vals}},
			"fields": "userEnteredValue",
		}})
	reqs = append(reqs, more...)
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": reqs}, nil)
}

var (
	sheetLocksMu sync.Mutex
	sheetLocks   = map[string]*sync.Mutex{}
)

// sheetLock: one writer per spreadsheet in this process. Whoever reads a
// tab to decide where to write holds it from that read to the read-back,
// so two writes never work from the same picture of the tab.
func sheetLock(id string) *sync.Mutex {
	sheetLocksMu.Lock()
	defer sheetLocksMu.Unlock()
	if sheetLocks[id] == nil {
		sheetLocks[id] = &sync.Mutex{}
	}
	return sheetLocks[id]
}

func quoteTab(tab string) string { return "'" + strings.ReplaceAll(tab, "'", "''") + "'" }

// colName: 0 -> A, 26 -> AA.
func colName(i int) string {
	s := ""
	for i >= 0 {
		s = string(rune('A'+i%26)) + s
		i = i/26 - 1
	}
	return s
}

// Values reads a whole tab as shown, row by row.
func (c *Sheets) Values(id, tab string) ([][]string, error) {
	var a struct {
		Values [][]any `json:"values"`
	}
	if err := c.do(http.MethodGet, "/"+id+"/values/"+url.PathEscape(quoteTab(tab)), url.Values{"valueRenderOption": {"FORMATTED_VALUE"}}, nil, &a); err != nil {
		return nil, err
	}
	out := make([][]string, len(a.Values))
	for i, r := range a.Values {
		out[i] = make([]string, len(r))
		for j, v := range r {
			out[i][j] = fmt.Sprint(v)
		}
	}
	return out, nil
}

// SetCell writes one cell as plain text (RAW: a value is never a formula).
// row and col count from 0.
func (c *Sheets) SetCell(id, tab string, row, col int, value string) error {
	rng := fmt.Sprintf("%s!%s%d", quoteTab(tab), colName(col), row+1)
	return c.do(http.MethodPut, "/"+id+"/values/"+url.PathEscape(rng), url.Values{"valueInputOption": {"RAW"}},
		map[string]any{"values": [][]string{{value}}}, nil)
}

// SetCells writes some cells of one row in one request: all of them or none.
func (c *Sheets) SetCells(id string, gid int64, row int, cells map[int]SheetCell) error {
	var reqs []any
	for _, col := range slices.Sorted(maps.Keys(cells)) {
		x := cells[col]
		reqs = append(reqs, map[string]any{"updateCells": map[string]any{
			"start":  map[string]any{"sheetId": gid, "rowIndex": row, "columnIndex": col},
			"rows":   []any{map[string]any{"values": []any{map[string]any{"userEnteredValue": x.value()}}}},
			"fields": "userEnteredValue",
		}})
	}
	if len(reqs) == 0 {
		return nil
	}
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": reqs}, nil)
}

// DeleteRow takes one row out of a tab. row counts from 0.
func (c *Sheets) DeleteRow(id string, gid int64, row int) error {
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": []any{map[string]any{
		"deleteDimension": map[string]any{"range": map[string]any{"sheetId": gid, "dimension": "ROWS", "startIndex": row, "endIndex": row + 1}},
	}}}, nil)
}

// sheetIDs: which spreadsheet holds a brand's lineups. The ids are not in
// the repo: DATA_DIR/snap/sheets.json ({"sreday": "<id>", ...}) or
// SNAP_SHEETS ("sreday=<id>,conf42=<id>"). Read on every use, so a new id
// needs no restart.
func sheetIDs(dir string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(os.Getenv("SNAP_SHEETS"), ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok && v != "" {
			out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	var file map[string]string
	if data, err := os.ReadFile(filepath.Join(dir, "sheets.json")); err == nil && json.Unmarshal(data, &file) == nil {
		for k, v := range file {
			if v = strings.TrimSpace(v); v != "" {
				out[strings.ToLower(strings.TrimSpace(k))] = v
			}
		}
	}
	return out
}

// SetRow writes a whole row as plain text (RAW: never a formula), from
// column A. row counts from 0.
func (c *Sheets) SetRow(id, tab string, row int, values []string) error {
	if len(values) == 0 {
		return nil
	}
	rng := fmt.Sprintf("%s!A%d:%s%d", quoteTab(tab), row+1, colName(len(values)-1), row+1)
	return c.do(http.MethodPut, "/"+id+"/values/"+url.PathEscape(rng), url.Values{"valueInputOption": {"RAW"}},
		map[string]any{"values": [][]string{values}}, nil)
}

// AddTab makes a new tab and fills it from the first row, in one request:
// Google does all of it or none. A title that is taken is refused by
// Google, so a tab that exists is never written over.
func (c *Sheets) AddTab(id, title string, rows [][]SheetCell) error {
	gid := time.Now().UnixMilli() % 2000000000
	var data []any
	cols := 0
	for _, r := range rows {
		vals := make([]any, len(r))
		for i, x := range r {
			vals[i] = map[string]any{"userEnteredValue": x.value()}
		}
		cols = max(cols, len(r))
		data = append(data, map[string]any{"values": vals})
	}
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": []any{
		map[string]any{"addSheet": map[string]any{"properties": map[string]any{"sheetId": gid, "title": title,
			"gridProperties": map[string]any{"rowCount": len(rows) + 20, "columnCount": cols + 2, "frozenRowCount": 1}}}},
		map[string]any{"updateCells": map[string]any{
			"start": map[string]any{"sheetId": gid, "rowIndex": 0, "columnIndex": 0}, "rows": data, "fields": "userEnteredValue"}},
	}}, nil)
}
