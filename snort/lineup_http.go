package snort

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"

)

// The Lineups tab's page, behind the same login as the other tabs.

// lineupPost: a click has to come from Snort's own page. The browser sends
// the login along with any request, and a push emails people.
func (s *Server) lineupPost(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if from := r.Header.Get("Sec-Fetch-Site"); from != "" && from != "same-origin" {
			writeJSONResp(w, http.StatusForbidden, map[string]string{"error": "Open the Lineups tab and click there."})
			return
		}
		next(w, r)
	})
}

func (s *Server) lineupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /lineups", s.requireAdmin(s.handleLineupsPage))
	mux.HandleFunc("POST /admin/lineups/pick", s.lineupPost(s.handleLineupPick))
	mux.HandleFunc("GET /lineups/headshot", s.requireAdmin(s.handleLineupHead))
	mux.HandleFunc("POST /admin/lineups/photo", s.lineupPost(s.handleLineupPhoto))
	mux.HandleFunc("POST /admin/lineups/confirm", s.lineupPost(s.handleLineupConfirm))
	mux.HandleFunc("POST /admin/lineups/edit", s.lineupPost(s.handleLineupEdit))
	mux.HandleFunc("POST /admin/lineups/push", s.lineupPost(s.handleLineupPush))
	mux.HandleFunc("POST /admin/lineups/companies", s.lineupPost(s.handleLineupCompanies))
	mux.HandleFunc("GET /api/lineups/queue", s.requireRoutine(s.handleLineupQueue))
	mux.HandleFunc("POST /api/lineups/scores", s.requireRoutine(s.handleLineupScores))
}

type lineupTab struct {
	ID, Name string
	On       bool
}

// photoDrop is a place on the page to drop a speaker's photo.
type photoDrop struct {
	I    int
	Name string
}

func (d photoDrop) First() string {
	n, _, _ := strings.Cut(d.Name, " ")
	return n
}

type lineupRow struct {
	listed
	Names, Roles string
	NoPhoto      bool
	Head         string // the headshot: ready, making, needs, nophoto or "" (its turn has not come)
	Speakers     []string
	Drops        []photoDrop
	Shown        string // the title as it goes out
}

// withTag is the talk as the page shows it, with one more tag.
func withTag(t *lineupTalk, tag string) *lineupTalk {
	c := *t
	c.Tags = append([]string{tag}, t.Tags...)
	return &c
}

func (s *Server) handleLineupsPage(w http.ResponseWriter, r *http.Request) {
	heads, drops, onFile := s.headStates()
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	all := s.lineupsByDayLocked()
	data := map[string]any{"Problem": strings.TrimSpace(s.lu.problem + " " + s.lu.wait)}
	var cur *lineup
	for _, l := range all {
		if l.EventID == r.URL.Query().Get("e") {
			cur = l
		}
	}
	if cur == nil && len(all) > 0 {
		cur = all[0]
	}
	var tabs []lineupTab
	for _, l := range all {
		tabs = append(tabs, lineupTab{l.EventID, topicOf(l.Name), l == cur})
	}
	data["Tabs"] = tabs
	if cur != nil {
		list, waiting := cur.clean()
		var rows []lineupRow
		picked := 0
		for _, t := range list {
			row := lineupRow{listed: t}
			var names, roles []string
			for _, p := range t.People {
				names = append(names, p.Name)
				if x := strings.Trim(p.JobTitle+", "+p.Company, ", "); x != "" {
					roles = append(roles, x)
				}
				row.NoPhoto = row.NoPhoto || !p.HasPhoto
			}
			row.Head, row.Speakers, row.Shown = heads[t.Key], names, t.title()
			row.NoPhoto = row.NoPhoto && row.Head != "ready" && row.Head != "making" || row.Head == "nophoto"
			if row.Head == "" && row.NoPhoto {
				for i, p := range t.People {
					if !p.HasPhoto {
						row.Drops = append(row.Drops, photoDrop{i, p.Name})
					}
				}
			}
			for _, i := range drops[t.Key] {
				if i < len(names) {
					row.Drops = append(row.Drops, photoDrop{i, names[i]})
				}
			}
			if t.Gone {
				row.listed.lineupTalk = withTag(t.lineupTalk, "withdrawn on cfp.ninja")
			} else if t.Given {
				row.listed.lineupTalk = withTag(t.lineupTalk, "given before")
			}
			if row.Head == "ready" && onFile[t.Key] {
				row.listed.lineupTalk = withTag(row.listed.lineupTalk, "headshot on file")
			}
			row.Names, row.Roles = strings.Join(names, " & "), strings.Join(roles, " · ")
			if t.Picked {
				picked++
			}
			rows = append(rows, row)
		}
		ev, _ := s.event(cur.EventID)
		cur.shipView(ev, data)
		data["Event"], data["Rows"], data["Picked"], data["Waiting"], data["All"] = cur, rows, picked, waiting, len(cur.Talks)
	}
	s.render(w, "lineups.html", data)
}

// handleLineupPick saves one tick (or keynote mark) and answers the count.
func (s *Server) handleLineupPick(w http.ResponseWriter, r *http.Request) {
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	l := s.lu.m[r.FormValue("event")]
	if l == nil || l.Talks[r.FormValue("key")] == nil {
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "This talk is not on the list any more. Load the page again."})
		return
	}
	t := l.Talks[r.FormValue("key")]
	on, was := r.FormValue("on") == "1", *t
	switch r.FormValue("what") {
	case "picked":
		t.Picked = on
		t.Keynote = t.Keynote && on
	case "keynote":
		t.Keynote = on
		t.Picked = t.Picked || on
	default:
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if !s.saveLineupsLocked() {
		t.Picked, t.Keynote = was.Picked, was.Keynote
		writeJSONResp(w, http.StatusInternalServerError, map[string]string{"error": "Not saved, try again."})
		return
	}
	n := 0
	list, _ := l.clean()
	for _, x := range list {
		if x.Picked {
			n++
		}
	}
	a := map[string]any{"picked": t.Picked, "keynote": t.Keynote, "count": n}
	s.shipState(l, a)
	writeJSONResp(w, http.StatusOK, a)
}

// handleLineupCompanies takes a sponsor's company list (JSON) and sets the
// tags again. The scores are not touched.
func (s *Server) handleLineupCompanies(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sponsor string `json:"sponsor"`
		sponsorList
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil || strings.TrimSpace(req.Sponsor) == "" {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	lists := s.sponsorLists()
	lists[strings.TrimSpace(req.Sponsor)] = req.sponsorList
	if err := writeJSON(filepath.Join(s.dir, "sponsor-companies.json"), lists); err != nil {
		writeJSONResp(w, http.StatusInternalServerError, map[string]string{"error": "The list could not be saved."})
		return
	}
	s.mu.Lock()
	evs := append([]Event(nil), s.events["conf42"]...)
	s.mu.Unlock()
	go func() {
		for _, ev := range evs {
			if lineupOpen(ev, s.now()) {
				s.lookBack(ev)
			}
		}
	}()
	writeJSONResp(w, http.StatusOK, map[string]any{"clients": len(req.Clients), "prospects": len(req.Prospects)})
}
