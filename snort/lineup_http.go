package snort

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/sreday/badger/web"
)

// The Lineups tab's page. It shows submissions and scores, so it opens only
// with its own code on top of the shared login: the code is made on the
// server (DataDir/snort/lineup-code) and asked for once per browser.

const lineupCookie = "snort_lineups"

func (s *Server) lineupCode() string {
	p := filepath.Join(s.dir, "lineup-code")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 12 {
		return strings.TrimSpace(string(b))
	}
	b := make([]byte, 8)
	rand.Read(b)
	code := hex.EncodeToString(b)
	os.WriteFile(p, []byte(code+"\n"), 0o600)
	return code
}

func (s *Server) lineupPass() string {
	m := hmac.New(sha256.New, []byte(s.lineupCode()))
	m.Write([]byte("snort lineups"))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) requireLineups(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(lineupCookie)
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.lineupPass())) != 1 {
			if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/") {
				s.render(w, "lineups.html", map[string]any{"Locked": true})
				return
			}
			writeJSONResp(w, http.StatusForbidden, map[string]string{"error": "Open the Lineups tab again and type the code."})
			return
		}
		next(w, r)
	})
}

func (s *Server) lineupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /lineups", s.requireLineups(s.handleLineupsPage))
	mux.HandleFunc("POST /admin/lineups/unlock", s.requireAdmin(s.handleLineupUnlock))
	mux.HandleFunc("POST /admin/lineups/pick", s.requireLineups(s.handleLineupPick))
	mux.HandleFunc("GET /lineups/headshot", s.requireLineups(s.handleLineupHead))
	mux.HandleFunc("POST /admin/lineups/photo", s.requireLineups(s.handleLineupPhoto))
	mux.HandleFunc("POST /admin/lineups/confirm", s.requireLineups(s.handleLineupConfirm))
	mux.HandleFunc("POST /admin/lineups/edit", s.requireLineups(s.handleLineupEdit))
	mux.HandleFunc("POST /admin/lineups/push", s.requireLineups(s.handleLineupPush))
	mux.HandleFunc("POST /admin/lineups/companies", s.requireLineups(s.handleLineupCompanies))
	mux.HandleFunc("GET /api/lineups/queue", s.requireRoutine(s.handleLineupQueue))
	mux.HandleFunc("POST /api/lineups/scores", s.requireRoutine(s.handleLineupScores))
}

func (s *Server) handleLineupUnlock(w http.ResponseWriter, r *http.Request) {
	if web.AdminLocked(r) {
		web.TooMany(w)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	if subtle.ConstantTimeCompare([]byte(code), []byte(s.lineupCode())) != 1 {
		web.AdminFailed(r, code)
		s.render(w, "lineups.html", map[string]any{"Locked": true, "Wrong": true})
		return
	}
	web.AdminPassed(r)
	http.SetCookie(w, &http.Cookie{Name: lineupCookie, Value: s.lineupPass(), Path: s.cfg.Base, MaxAge: 180 * 24 * 3600,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, s.cfg.Base+"/lineups", http.StatusSeeOther)
}

type lineupTab struct {
	ID, Name string
	On       bool
}

type lineupRow struct {
	listed
	Names, Roles string
	NoPhoto      bool
	Head         string // the headshot: ready, making, needs, nophoto or "" (its turn has not come)
	Speakers     []string
	Shown        string // the title as it goes out
}

func (s *Server) handleLineupsPage(w http.ResponseWriter, r *http.Request) {
	heads := s.headStates()
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	all := s.lineupsByDayLocked()
	data := map[string]any{"Problem": s.lu.problem}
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
				roles = append(roles, strings.Trim(p.JobTitle+", "+p.Company, ", "))
				row.NoPhoto = row.NoPhoto || !p.HasPhoto
			}
			row.Head, row.Speakers, row.Shown = heads[t.Key], names, t.title()
			row.NoPhoto = row.NoPhoto && row.Head != "ready" && row.Head != "making"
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
	on := r.FormValue("on") == "1"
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
	s.saveLineupsLocked()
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
