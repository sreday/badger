package snort

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Headshot redo (Marek 2026-12-01): pick a speaker who already has a
// headshot on the sites (type, then choose from the list), upload a new base
// photo, and the headshot is made again the usual way (Seedream, the check,
// compose) and REPLACES the files on all three sites. The old files stay in
// the repos' history.

// headshotIndex: every headshot file name on the three sites, with the sites
// that have it. Cached for a few minutes.
type headshotIndex struct {
	at    time.Time
	names map[string][]string // "A & B" -> sites
}

const indexTTL = 10 * time.Minute

func (s *Server) headshotNames() map[string][]string {
	s.redoMu.Lock()
	defer s.redoMu.Unlock()
	if s.redoIdx.names != nil && s.now().Sub(s.redoIdx.at) < indexTTL {
		return s.redoIdx.names
	}
	out := map[string][]string{}
	for _, b := range headshotSites {
		for _, n := range s.speakerFiles(headshotRepos[b]) {
			out[n] = append(out[n], b)
		}
	}
	if len(out) > 0 {
		s.redoIdx = headshotIndex{at: s.now(), names: out}
	}
	return out
}

// speakerFiles lists the PNGs in a repo's speakers/ folder (names without
// ".png"), through the git trees API (no 1000-file limit).
func (s *Server) speakerFiles(repo string) []string {
	var tree struct {
		Tree []struct{ Path, Type, Sha string } `json:"tree"`
	}
	data, err := s.gh.get(repo, "git/trees/main")
	if err != nil || json.Unmarshal(data, &tree) != nil {
		return nil
	}
	sha := ""
	for _, e := range tree.Tree {
		if e.Path == "speakers" && e.Type == "tree" {
			sha = e.Sha
		}
	}
	if sha == "" {
		return nil
	}
	tree.Tree = nil
	if data, err = s.gh.get(repo, "git/trees/"+sha); err != nil || json.Unmarshal(data, &tree) != nil {
		return nil
	}
	var out []string
	for _, e := range tree.Tree {
		if e.Type == "blob" && strings.HasSuffix(strings.ToLower(e.Path), ".png") {
			out = append(out, strings.TrimSuffix(e.Path, filepath.Ext(e.Path)))
		}
	}
	return out
}

// handleHeadshotNames: the names for the redo field's list.
func (s *Server) handleHeadshotNames(w http.ResponseWriter, r *http.Request) {
	idx := s.headshotNames()
	type hit struct {
		Name  string   `json:"name"`
		Sites []string `json:"sites"`
	}
	out := make([]hit, 0, len(idx))
	for n, sites := range idx {
		sort.Strings(sites)
		out = append(out, hit{n, sites})
	}
	sort.Slice(out, func(a, b int) bool { return strings.ToLower(out[a].Name) < strings.ToLower(out[b].Name) })
	writeJSONResp(w, http.StatusOK, out)
}

// handleHeadshotRedo: name (from the list) + photo0..photoN (one per person,
// in the name's order) -> a redo card that makes the headshot again.
func (s *Server) handleHeadshotRedo(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "The upload did not come through."})
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if _, ok := s.headshotNames()[name]; !ok || name == "" {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "Pick a name from the list: only existing headshots can be redone."})
		return
	}
	names := splitNames(name)
	var photos [][]byte
	for i := range names {
		var data []byte
		if f, _, err := r.FormFile(fmt.Sprintf("photo%d", i)); err == nil { // an upload wins
			data, _ = io.ReadAll(io.LimitReader(f, 20<<20))
			f.Close()
		}
		if len(data) == 0 {
			if p, ok := s.basePhotoCached(names[i]); ok {
				data = p.data
			}
		}
		if len(data) == 0 {
			writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("No photo of %s in cfp.ninja or the mail: upload one.", firstName(names[i]))})
			return
		}
		photos = append(photos, data)
	}
	t := &talk{ID: "redo-" + newID(), Source: "redo", EventID: "redo", EventName: "Headshot redos", Brand: "sreday",
		Title: "New headshot from a new photo", At: s.now(), State: tWaiting, Updated: s.now(), Auto: true, Redo: true}
	for _, n := range names {
		t.People = append(t.People, person{Name: n, Photo: "uploaded"})
	}
	dir := s.talkDir(t.ID)
	os.MkdirAll(dir, 0o700)
	for i, data := range photos {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("original-%d", i)), data, 0o600)
	}
	s.sp.mu.Lock()
	s.sp.st.Talks = append(s.sp.st.Talks, t)
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	s.record(Entry{What: "headshots", Result: "redo", Note: "a headshot redo was started"})
	go s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "making the new headshot"})
}

// --- Finding the base photo (Marek 2026-12-01: "ask for a picture only if
// cfp.ninja nor my email have one - which they should") ---------------------

// foundPhoto is a base photo found for one person of a redo.
type foundPhoto struct {
	data   []byte
	source string // "an earlier card", "cfp.ninja", "the fast-track mail", "the cfp.ninja confirmation"
	at     time.Time
}

// findBasePhoto looks for a person's photo (names match loosely: a mail's
// "Ottilie" or "Ottilie B" is the site's "Ottilie Brandvold"): Snort's own earlier cards, then
// cfp.ninja (the newest proposal with that speaker and a photo), then the
// newest speaker mail with that name and a photo attached.
func (s *Server) findBasePhoto(name string) (foundPhoto, bool) {
	if p, ok := s.photoFromCards(name); ok {
		return p, true
	}
	if p, ok := s.photoFromCFP(name); ok {
		return p, true
	}
	if p, ok := s.photoFromMail(name); ok {
		return p, true
	}
	return foundPhoto{}, false
}

func (s *Server) photoFromCards(name string) (foundPhoto, bool) {
	s.sp.mu.Lock()
	talks := append([]*talk(nil), s.sp.st.Talks...)
	s.sp.mu.Unlock()
	sort.SliceStable(talks, func(a, b int) bool { return talks[a].At.After(talks[b].At) })
	for _, t := range talks {
		for i, p := range t.People {
			if !looseSameName(p.Name, name) {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(s.talkDir(t.ID), fmt.Sprintf("original-%d", i))); err == nil && len(data) > 0 {
				return foundPhoto{data: data, source: "an earlier card", at: t.At}, true
			}
		}
	}
	return foundPhoto{}, false
}

// cfpDB is the read-only login Snore uses for cfp.ninja.
var cfpDB = func() string { return os.Getenv("SNORE_CFP_DB") }

func (s *Server) photoFromCFP(name string) (foundPhoto, bool) {
	dsn := cfpDB()
	if dsn == "" || strings.TrimSpace(name) == "" {
		return foundPhoto{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return foundPhoto{}, false
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return foundPhoto{}, false
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, `SELECT p.speakers, p.created_at FROM proposals p
		WHERE p.deleted_at IS NULL AND p.speakers::text ILIKE '%' || $1 || '%' AND p.speakers::text LIKE '%"photo"%'
		ORDER BY p.created_at DESC LIMIT 40`, firstName(name))
	if err != nil {
		return foundPhoto{}, false
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var at time.Time
		if rows.Scan(&raw, &at) != nil {
			continue
		}
		var sp []struct {
			Name  string `json:"name"`
			Photo string `json:"photo"`
		}
		json.Unmarshal(raw, &sp)
		for _, p := range sp {
			if p.Photo == "" || !looseSameName(p.Name, name) {
				continue
			}
			if data, ok := dataURLBytes(p.Photo); ok {
				return foundPhoto{data: data, source: "cfp.ninja", at: at}, true
			}
		}
	}
	return foundPhoto{}, false
}

// dataURLBytes decodes "data:image/...;base64,...".
func dataURLBytes(u string) ([]byte, bool) {
	head, body, ok := strings.Cut(u, ",")
	if !ok || !strings.HasPrefix(head, "data:image/") || !strings.HasSuffix(head, ";base64") {
		return nil, false
	}
	data, err := base64.StdEncoding.DecodeString(body)
	return data, err == nil && len(data) > 0
}

func (s *Server) photoFromMail(name string) (foundPhoto, bool) {
	if s.sp.mail == nil || s.sp.mail.MailReady() != "" {
		return foundPhoto{}, false
	}
	q := `(subject:"fast track" OR (from:notifications@updates.cfp.ninja subject:"confirmed")) has:attachment "` + strings.ReplaceAll(firstName(name), `"`, "") + `"` // mails often carry a short name
	msgs, err := s.sp.mail.SpeakerMails(q, 30)
	if err != nil {
		return foundPhoto{}, false
	}
	sort.SliceStable(msgs, func(a, b int) bool { return msgs[a].At.After(msgs[b].At) })
	for _, m := range msgs {
		source, _, _, ok := parseSubject(m.Subject)
		if !ok {
			continue
		}
		_, _, people := parseBody(m.Text)
		var files []mailFile
		for _, f := range m.Files {
			files = append(files, mailFile{Name: f.Name, MIME: f.MIME, ID: f.ID})
		}
		matchPhotos(people, files)
		for _, p := range people {
			if p.Photo == "" || !looseSameName(p.Name, name) {
				continue
			}
			if data, err := s.sp.mail.Attachment(m.ID, p.Photo); err == nil && len(data) > 0 {
				src := "the fast-track mail"
				if source == "cfpninja" {
					src = "the cfp.ninja confirmation"
				}
				return foundPhoto{data: data, source: src, at: m.At}, true
			}
		}
	}
	return foundPhoto{}, false
}

// The photos found for the redo field, kept for a while so the page can
// show them and the redo can use them without searching again.
type foundCache struct {
	mu sync.Mutex
	m  map[string]foundEntry
}

type foundEntry struct {
	p  foundPhoto
	ok bool
	at time.Time
}

var redoFound = foundCache{m: map[string]foundEntry{}}

func (s *Server) basePhotoCached(name string) (foundPhoto, bool) {
	k := normName(name)
	redoFound.mu.Lock()
	e, hit := redoFound.m[k]
	redoFound.mu.Unlock()
	ttl := 30 * time.Minute
	if !e.ok {
		ttl = 5 * time.Minute // nothing found: look again soon (a mail may arrive)
	}
	if hit && s.now().Sub(e.at) < ttl {
		return e.p, e.ok
	}
	p, ok := s.findBasePhoto(name)
	redoFound.mu.Lock()
	redoFound.m[k] = foundEntry{p, ok, s.now()}
	redoFound.mu.Unlock()
	return p, ok
}

// handleRedoPhotos: for a picked name, which people already have a photo
// (and where it came from), so the page asks only for the missing ones.
func (s *Server) handleRedoPhotos(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if _, ok := s.headshotNames()[name]; !ok || name == "" {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "Pick a name from the list."})
		return
	}
	type who struct {
		Name    string `json:"name"`
		Found   bool   `json:"found"`
		Source  string `json:"source,omitempty"`
		When    string `json:"when,omitempty"`
		Preview string `json:"preview,omitempty"`
	}
	var out []who
	for _, n := range splitNames(name) {
		p, ok := s.basePhotoCached(n)
		h := who{Name: n, Found: ok}
		if ok {
			h.Source, h.Preview = p.source, "speakers/redophoto?name="+url.QueryEscape(n)
			if !p.at.IsZero() {
				h.When = p.at.Format("2 Jan 2006")
			}
		}
		out = append(out, h)
	}
	writeJSONResp(w, http.StatusOK, out)
}

// handleRedoPhoto serves a found photo to the page (admin only).
func (s *Server) handleRedoPhoto(w http.ResponseWriter, r *http.Request) {
	p, ok := s.basePhotoCached(r.URL.Query().Get("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", http.DetectContentType(p.data))
	w.Write(p.data)
}

// --- Names as on the sites (Marek 2026-12-01: speakers leave out middle
// names here and there) ---------------------------------------------------

// matchSiteNames: when the talk's file name is not on the sites, look for a
// headshot whose names match loosely ("Ottilie Brandvold" = "Ottilie Maria
// Brandvold" = "Ottilie B"), person by person in order. Exactly one match,
// or one with the same surname among several: the talk takes the site's
// spelling, so the existing file is reused and the sheet row names it.
// Several candidates and no surname to tell them apart: no guess.
func (s *Server) matchSiteNames(t *talk) {
	t.NamesDone = true
	idx := s.headshotNames()
	if len(idx) == 0 {
		t.NamesDone = false // the list could not be read: try again next time
		return
	}
	if _, ok := idx[strings.TrimSuffix(t.headshotName(), ".png")]; ok {
		return // the exact file is there
	}
	var cands []string
	for n := range idx {
		names := splitNames(n)
		if len(names) != len(t.People) {
			continue
		}
		all := true
		for i, p := range t.People {
			if !looseSameName(p.Name, names[i]) {
				all = false
				break
			}
		}
		if all {
			cands = append(cands, n)
		}
	}
	if len(cands) > 1 { // keep those with the same surnames
		var same []string
		for _, c := range cands {
			names, ok := splitNames(c), true
			for i, p := range t.People {
				if lastWord(p.Name) == "" || lastWord(p.Name) != lastWord(names[i]) {
					ok = false
				}
			}
			if ok {
				same = append(same, c)
			}
		}
		cands = same
	}
	switch len(cands) {
	case 0:
	case 1:
		names := splitNames(cands[0])
		for i := range t.People {
			t.People[i].Name = names[i]
		}
		t.Note = "Named as on the sites: " + cands[0] + "."
	default:
		sort.Strings(cands)
		t.Note = "Several headshots could be this speaker (" + strings.Join(cands, ", ") + "): made as new."
	}
}

func lastWord(n string) string {
	f := strings.Fields(normName(n))
	if len(f) < 2 {
		return ""
	}
	return f[len(f)-1]
}
