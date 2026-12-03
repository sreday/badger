package snap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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

// SetCells writes one row from column A on, each cell in its own kind, and
// leaves the row's look alone. more: further requests of the same batch
// (all of it happens, or none).
func (c *Sheets) SetCells(id string, gid int64, row int, cells []SheetCell, more ...any) error {
	vals := make([]any, len(cells))
	for i, x := range cells {
		v := map[string]any{}
		switch {
		case x.Formula != "":
			v["formulaValue"] = x.Formula
		case x.Number != nil:
			v["numberValue"] = *x.Number
		case x.Text != "":
			v["stringValue"] = x.Text
		}
		vals[i] = map[string]any{"userEnteredValue": v}
	}
	reqs := []any{map[string]any{"updateCells": map[string]any{
		"start":  map[string]any{"sheetId": gid, "rowIndex": row, "columnIndex": 0},
		"rows":   []any{map[string]any{"values": vals}},
		"fields": "userEnteredValue",
	}}}
	reqs = append(reqs, more...)
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": reqs}, nil)
}

// InsertRow opens one empty row at a 0-based row index; it takes the look
// (fills, borders) of the row above, so a track's colour carries on.
func (c *Sheets) InsertRow(id string, gid int64, at int) error {
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": []any{
		map[string]any{"insertDimension": map[string]any{
			"range":             map[string]any{"sheetId": gid, "dimension": "ROWS", "startIndex": at, "endIndex": at + 1},
			"inheritFromBefore": true,
		}},
	}}, nil)
}

// AddRows puts n empty rows at the bottom of a tab. A tab only has the rows
// it was made with: writing under its last one is refused (400) otherwise.
func (c *Sheets) AddRows(id string, gid int64, n int) error {
	if n <= 0 {
		return nil
	}
	return c.do(http.MethodPost, "/"+id+":batchUpdate", nil, map[string]any{"requests": []any{
		map[string]any{"appendDimension": map[string]any{"sheetId": gid, "dimension": "ROWS", "length": n}},
	}}, nil)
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
