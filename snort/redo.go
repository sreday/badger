package snort

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Headshot redo (Marek 2026-12-01): pick a speaker who already has a
// headshot on the sites (type, then choose from the list), upload a new base
// photo, and the headshot is made again the usual way (Seedream, the check,
// compose) and REPLACES the files on all four sites. The old files stay in
// the repos' history.

// headshotIndex: every headshot file name on the four sites, with the sites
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
		f, _, err := r.FormFile(fmt.Sprintf("photo%d", i))
		if err != nil {
			writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Add a photo of %s.", firstName(names[i]))})
			return
		}
		data, _ := io.ReadAll(io.LimitReader(f, 20<<20))
		f.Close()
		if len(data) == 0 {
			writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "An empty photo."})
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
