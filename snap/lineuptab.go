package snap

import (
	"fmt"
	"log"
	"strings"

	"github.com/sreday/badger/bridge"
)

// A whole Conf42 lineup from Snort's Lineups tab (bridge.LineupTab).

// tabCells is a talk's row under the tab's header. The picture is a formula
// on the name cells of the same row, as in every Conf42 tab (Marek: "the
// Picture uses a command rather than plain text"), written without a
// separator, so it reads the same in every sheet language.
func tabCells(header []string, cells map[string]string, row int) []SheetCell {
	out := make([]SheetCell, len(header))
	n1, n2 := colOf(header, "name1"), colOf(header, "name2")
	for i, h := range header {
		key := strings.ToLower(strings.TrimSpace(h))
		if key == "" && i == n1+1 {
			key = "email"
		}
		v := cells[key]
		out[i] = SheetCell{Text: v}
		if key != "picture" || n1 < 0 {
			continue
		}
		base := cells["name1"]
		f := fmt.Sprintf("=%s%d", colName(n1), row+1)
		if cells["name2"] != "" && n2 >= 0 {
			base += " & " + cells["name2"]
			f += fmt.Sprintf(`&" & "&%s%d`, colName(n2), row+1)
		}
		if tail, ok := strings.CutPrefix(v, base); ok && !strings.Contains(tail, `"`) {
			out[i] = SheetCell{Formula: f + `&"` + tail + `"`}
		}
	}
	return out
}

func tabCol(header []string, column string) int {
	if column == "email" {
		if n := colOf(header, "name1"); n >= 0 && n+1 < len(header) && strings.TrimSpace(header[n+1]) == "" {
			return n + 1
		}
		return -1
	}
	return colOf(header, column)
}

// talkAt finds a talk's row by its speaker and title. 0: not there, or not
// to be told apart.
func talkAt(vals [][]string, name, title string) int {
	nc, tc, at := colOf(vals[0], "name1"), colOf(vals[0], "title"), 0
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(cell(vals[i], nc)) == name && strings.TrimSpace(cell(vals[i], tc)) == title {
			if at > 0 {
				return 0
			}
			at = i
		}
	}
	return at
}

// ownTab: every talk in the tab is one of the rows being written, so it is a
// first try of Snort's that broke off half way, not somebody's work.
func ownTab(vals [][]string, rows []bridge.TalkRow) bool {
	nc, tc := colOf(vals[0], "name1"), colOf(vals[0], "title")
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(strings.Join(vals[i], "")) == "" {
			continue
		}
		known := false
		for _, r := range rows {
			known = known || !r.Gone && strings.TrimSpace(cell(vals[i], nc)) == r.Cells["name1"] && strings.TrimSpace(cell(vals[i], tc)) == r.Cells["title"]
		}
		if !known {
			return false
		}
	}
	return true
}

func nameThere(vals [][]string, name string) bool {
	for i, nc := 1, colOf(vals[0], "name1"); i < len(vals); i++ {
		if strings.TrimSpace(cell(vals[i], nc)) == name {
			return true
		}
	}
	return false
}

// handColumns: what people correct in the sheet. The rest is Snort's, or is
// changed on its page.
var handColumns = map[string]bool{"abstract": true, "email": true, "jobtitle1": true, "jobtitle2": true, "company1": true, "company2": true, "linkedin1": true, "linkedin2": true}

func (s *Server) SyncTalks(eventID string, header []string, rows []bridge.TalkRow, mine bool) error {
	if r := s.SheetReady(); r != "" {
		return fmt.Errorf("%s", r)
	}
	ev, err := s.lineupEvent(eventID)
	if err != nil {
		return err
	}
	id := sheetIDs(s.dir)[ev.Brand]
	if id == "" || ev.Tab == "" {
		return fmt.Errorf("Snap does not know this event's sheet yet.")
	}
	mu := sheetLock(id)
	mu.Lock()
	defer mu.Unlock()
	tabs, err := s.sheets.Tabs(id)
	if err != nil {
		return err
	}
	var tab *SheetTab
	for i := range tabs {
		if strings.EqualFold(strings.TrimSpace(tabs[i].Title), ev.Tab) {
			if tab != nil {
				return fmt.Errorf("More than one tab fits this event in the sheet.")
			}
			tab = &tabs[i]
		}
	}
	if tab == nil {
		head := make([]SheetCell, len(header))
		for i, h := range header {
			head[i] = SheetCell{Text: h}
		}
		all := [][]SheetCell{head}
		for _, r := range rows {
			if !r.Gone {
				all = append(all, tabCells(header, r.Cells, len(all)))
			}
		}
		if err := s.sheets.AddTab(id, ev.Tab, all); err != nil {
			return err
		}
		back, err := s.sheets.Values(id, ev.Tab)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if !r.Gone && (len(back) == 0 || talkAt(back, r.Cells["name1"], r.Cells["title"]) == 0) {
				return fmt.Errorf("The new tab did not read back as written: check it in the sheet.")
			}
		}
		log.Printf("Snap: a lineup tab was made for Snort (%d talks)", len(all)-1)
		return nil
	}

	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return err
	}
	talks := 0
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(strings.Join(vals[i], "")) != "" {
			talks++
		}
	}
	if len(vals) == 0 || colOf(vals[0], "name1") < 0 || colOf(vals[0], "title") < 0 {
		return fmt.Errorf("The event's tab in the sheet has no Conf42 header, so Snort left it alone.")
	}
	if !mine && talks > 0 && !ownTab(vals, rows) {
		return fmt.Errorf("The sheet already has a tab for this event with talks in it. Snort left it alone.")
	}
	again := func() (err error) { vals, err = s.sheets.Values(id, tab.Title); return }
	lost := 0
	for _, r := range rows {
		at := 0
		if r.Name != "" {
			at = talkAt(vals, r.Name, r.Title)
			if at == 0 && !r.Gone { // an earlier try got as far as the title
				at = talkAt(vals, r.Cells["name1"], r.Cells["title"])
			}
		}
		switch {
		case r.Gone && at > 0:
			if err := s.sheets.DeleteRow(id, tab.GID, at); err != nil {
				return err
			}
			if err := again(); err != nil {
				return err
			}
		case r.Gone && r.Alone && nameThere(vals, r.Name):
			lost++ // still there, under another title
		case r.Gone: // gone already
		case r.Name == "" && talkAt(vals, r.Cells["name1"], r.Cells["title"]) > 0: // an earlier try wrote it
		case r.Name == "":
			at = tabPlace(vals, r.Cells["track"])
			if err := s.sheets.InsertTalkRow(id, tab.GID, at, tabCells(vals[0], r.Cells, at)); err != nil {
				return err
			}
			if err := again(); err != nil {
				return err
			}
		case at == 0:
			lost++ // renamed or removed in the sheet by hand
		default:
			set, line, duo := map[int]SheetCell{}, tabCells(vals[0], r.Cells, at), false
			for _, c := range r.Changed {
				duo = duo || c == "name2"
			}
			for _, c := range r.Changed {
				col := tabCol(vals[0], c)
				if col < 0 || c == "picture" && !duo { // the formula follows the name by itself
					continue
				}
				if now := strings.TrimSpace(cell(vals[at], col)); handColumns[c] && r.Was != nil && now != strings.TrimSpace(r.Was[c]) {
					continue // corrected by hand meanwhile
				}
				set[col] = line[col]
			}
			if len(set) > 0 {
				if err := s.sheets.SetCells(id, tab.GID, at, set); err != nil {
					return err
				}
				if err := again(); err != nil {
					return err
				}
				if talkAt(vals, r.Cells["name1"], r.Cells["title"]) == 0 {
					return fmt.Errorf("A row did not read back as written: check %s in the sheet.", r.Cells["name1"])
				}
			}
		}
	}
	if lost > 0 {
		return fmt.Errorf("%d talk(s) could not be found in the sheet by speaker and title: they were changed there by hand. Change them in the sheet too.", lost)
	}
	return nil
}

// tabPlace: under the last row of the track, else under the last talk.
func tabPlace(vals [][]string, track string) int {
	tc, last, of := colOf(vals[0], "track"), 0, 0
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(strings.Join(vals[i], "")) == "" {
			continue
		}
		last = i
		if strings.TrimSpace(cell(vals[i], tc)) == track {
			of = i
		}
	}
	if of > 0 {
		return of + 1
	}
	return last + 1
}
