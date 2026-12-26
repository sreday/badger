package snort

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sreday/badger/pkg/picjob"
)

// The headshots of the Lineups tab. A listed talk gets a place in the pool:
// a card of its own that the headshot routine, the cut-out run and the
// check work on like any other, but that no step of the Speakers tab ever
// sees, so nothing of it can reach a website by itself. When every person's
// cut-out is chosen, the Conf42 headshot is made next to it.
//
// Every photo edit is paid. DataDir/snort/lineup-headshots holds how many
// people may be edited in all; without the file none are.

const (
	poolPrefix  = "lu-"
	poolAtOnce  = 8  // people in the works at one time
	poolStarts  = 25 // the day's routine starts the pool may use up; the rest stay for the speaker cards
	head42File  = "ready42.png"
	poolSource  = "lineup"
	cfpPhotoSQL = `SELECT speakers FROM proposals WHERE id = $1 AND deleted_at IS NULL`
)

func poolID(key string) string { return poolPrefix + key }

func isPool(id string) bool { return strings.HasPrefix(id, poolPrefix) }

func fileThere(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Size() > 0
}

func saveBytes(p string, data []byte) error {
	os.MkdirAll(filepath.Dir(p), 0o700)
	return saveTo(p, bytes.NewReader(data))
}

// shotTalksLocked: every card the headshot routine may work on, the
// speaker cards first.
func (s *Server) shotTalksLocked() []*talk {
	return append(append([]*talk(nil), s.sp.st.Talks...), s.sp.st.Pool...)
}

func (s *Server) shotsAllowed() int {
	b, _ := os.ReadFile(filepath.Join(s.dir, "lineup-headshots"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// cfpPhotos reads one proposal's speakers with their photos.
var cfpPhotos = func(id uint) ([]cfpSpeaker, error) {
	dsn := cfpDB()
	if dsn == "" {
		return nil, fmt.Errorf("no cfp.ninja login")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	var raw []byte
	if err := tx.QueryRow(ctx, cfpPhotoSQL, id).Scan(&raw); err != nil {
		return nil, err
	}
	var out []cfpSpeaker
	err = json.Unmarshal(raw, &out)
	return out, err
}

// peopleKey is a talk's speakers, in order.
func peopleKey(people []lineupPerson) string {
	var n []string
	for _, p := range people {
		n = append(n, p.Name)
	}
	return strings.Join(n, "\n")
}

func (t *talk) peopleKey() string {
	var n []string
	for _, p := range t.People {
		n = append(n, p.Name)
	}
	return strings.Join(n, "\n")
}

// poolNames: whom each finished card was made for, by the talk's key.
func (s *Server) poolNames() map[string]string {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	out := map[string]string{}
	for _, t := range s.sp.st.Pool {
		if t.HeadReady {
			out[strings.TrimPrefix(t.ID, poolPrefix)] = t.peopleKey()
		}
	}
	return out
}

// inWork: a photo edit is queued, being made or being checked.
func inWork(j *shotJob) bool {
	return j.State == jobQueued || j.State == jobEditing || j.State == jobChecking
}

// carried is a finished cut-out of somebody whose card is made anew.
type carried struct {
	shot shotJob
	raw  []byte
}

// sharedShot is the person's finished cut-out from another lineup card, so
// somebody with a talk alone and one with others has one headshot, made
// once. failed: their photo did not work there.
func (s *Server) sharedShotLocked(not, name string) (c carried, ok, failed bool) {
	for _, o := range s.sp.st.Pool {
		if o.ID == not {
			continue
		}
		for k := range o.Shots {
			x := &o.Shots[k]
			if k >= len(o.People) || x.Follow || !sameName(o.People[k].Name, name) {
				continue
			}
			failed = failed || x.State == "needs"
			if x.State != "raw" && x.State != "picked" {
				continue
			}
			if d, err := os.ReadFile(filepath.Join(s.talkDir(o.ID), fmt.Sprintf("raw-%d.png", k))); err == nil && len(d) > 0 {
				return carried{shotJob{State: "raw", Pick: x.Pick, From: x.From, Faces: x.Faces, Earlier: x.Earlier}, d}, true, false
			}
		}
	}
	return carried{}, false, failed
}

// shareCutsLocked brings the cut-outs to the other cards of the same person
// that lack one, or that wait for the newer one.
func (s *Server) shareCutsLocked() {
	on := false
	for _, t := range s.sp.st.Pool {
		for i := range t.Shots {
			x := &t.Shots[i]
			if i >= len(t.People) || x.State != "nophoto" && x.State != "needs" && !(x.Follow && !inWork(x)) {
				continue
			}
			c, ok, _ := s.sharedShotLocked(t.ID, t.People[i].Name)
			if !ok || saveBytes(filepath.Join(s.talkDir(t.ID), fmt.Sprintf("raw-%d.png", i)), c.raw) != nil {
				continue
			}
			*x, on = c.shot, true
			s.settleLocked(t)
		}
	}
	if on {
		s.saveSpeakersLocked()
		s.kickSpeakers()
	}
}

// settleLocked: one of the card's cut-outs is new, the headshot is made again.
func (s *Server) settleLocked(t *talk) {
	t.HeadReady, t.Updated = false, s.now()
	for k := range t.Shots {
		if t.Shots[k].State == "needs" {
			return
		}
	}
	t.State, t.Step, t.Note = tWorking, "headshot", ""
}

// findRaw asks the store for a person, as the name is written and in the
// plain alphabet.
func (s *Server) findRaw(name string) ([]byte, bool, error) {
	name = strings.TrimSpace(name)
	d, ok, err := s.sp.raw.FindRaw(name)
	if p := plainLatin(name); err == nil && !ok && p != name && p != "" {
		return s.sp.raw.FindRaw(p)
	}
	return d, ok, err
}

// unstoreLocked takes a cut-out of somebody who was not in a lineup out of the
// store with their card, unless another card of theirs still has it.
func (s *Server) unstoreLocked(t *talk, i int) {
	if !t.Shots[i].Stored || i >= len(t.People) {
		return
	}
	name := t.People[i].Name
	for _, o := range s.sp.st.Pool {
		for k := range o.Shots {
			if x := &o.Shots[k]; o != t && k < len(o.People) && sameName(o.People[k].Name, name) && (x.State == "raw" || x.State == "picked") {
				x.Stored = !x.Shipped
				return
			}
		}
	}
	if s.sp.raw != nil {
		go func() {
			if err := s.sp.raw.DropRaw(name); err != nil {
				log.Printf("snort: raw store: an unused cut-out could not be taken out")
			}
		}()
	}
}

// fillPool gives the best-scored listed talks without a headshot a place,
// the soonest event first, a few at a time and within the allowance. Cards
// whose talk left the lists are dropped with their pictures; a card whose
// talk has other speakers now is made anew, with the cut-outs it has.
func (s *Server) fillPool() {
	type want struct {
		key, event, topic string
		id                uint
		people            []lineupPerson
	}
	var wants []want
	keep, wanted := map[string]bool{}, map[string]string{}
	sent := map[string]uint{} // every speaker of the talk has a photo on cfp.ninja: the proposal
	s.lu.mu.Lock()
	for _, l := range s.lineupsByDayLocked() {
		list, _ := l.clean()
		for _, t := range list {
			if t.Score > 0 && !t.Gone && len(t.People) <= 3 && s.now().Before(dayEnd(l.Day)) {
				wants = append(wants, want{t.Key, l.EventID, topicOf(l.Name), t.ID, t.People})
				wanted[poolID(t.Key)] = peopleKey(t.People)
			}
		}
		for k, t := range l.Talks { // off the list, still in the CFP: its pictures stay until the purge
			keep[poolID(k)] = true
			all := true
			for _, p := range t.People {
				all = all && p.HasPhoto
			}
			if all {
				sent[poolID(k)] = t.ID
			}
		}
	}
	s.lu.mu.Unlock()

	s.sp.mu.Lock()
	s.shareCutsLocked()
	var left []*talk
	var late []string // the photo came after the card was made
	have, carry, busy, paid := map[string]bool{}, map[string]map[string]carried{}, 0, 0
	for _, t := range s.sp.st.Pool {
		if !keep[t.ID] {
			for i := range t.Shots {
				s.unstoreLocked(t, i)
			}
			os.RemoveAll(s.talkDir(t.ID))
			continue
		}
		if now := wanted[t.ID]; now != "" && now != t.peopleKey() {
			t.HeadReady = false
			settled := true
			for i := range t.Shots {
				x := t.Shots[i].State
				settled = settled && x != jobEditing && x != jobChecking
			}
			if settled {
				m := map[string]carried{}
				for i := range t.Shots {
					if x := t.Shots[i].State; x != "raw" && x != "picked" {
						continue
					}
					if d, err := os.ReadFile(filepath.Join(s.talkDir(t.ID), fmt.Sprintf("raw-%d.png", i))); err == nil {
						m[t.People[i].Name] = carried{t.Shots[i], d}
					}
				}
				carry[t.ID] = m
				os.RemoveAll(s.talkDir(t.ID))
				continue
			}
		}
		left = append(left, t)
		have[t.ID] = true
		asked := false
		for i := range t.Shots {
			switch t.Shots[i].State {
			case "raw":
				continue
			case "nophoto":
				asked = asked || sent[t.ID] != 0 && s.now().Sub(t.At) > time.Hour
				continue
			}
			if inWork(&t.Shots[i]) && inHeadshot(t) {
				busy++
			}
			paid++
		}
		if asked {
			late = append(late, t.ID)
			t.At = s.now() // looked at again in an hour
		}
	}
	if len(left) != len(s.sp.st.Pool) || len(late) > 0 {
		s.sp.st.Pool = left
		s.saveSpeakersLocked()
	}
	making := map[string]bool{} // somebody being edited on another card: the cut-out is used here when it is done
	for _, t := range s.shotTalksLocked() {
		for i := range t.Shots {
			if i < len(t.People) && inHeadshot(t) && inWork(&t.Shots[i]) {
				making[nameKey(t.People[i].Name)] = true
			}
		}
	}
	s.sp.mu.Unlock()

	for _, id := range late {
		s.latePhotos(id, sent[id])
	}

	allowed, full := s.shotsAllowed(), false
	s.sp.mu.Lock()
	marks := s.rawFacesLocked()
	if s.sp.missed == nil {
		s.sp.missed = map[string]time.Time{}
	}
	s.sp.mu.Unlock()
	looks := 0 // questions to the Drive in this round
	for _, w := range wants {
		old, again := carry[poolID(w.key)]
		if have[poolID(w.key)] {
			continue
		}
		if !again {
			full = full || busy >= poolAtOnce || paid+len(w.people) > allowed
			wait, kept := allowed == 0, 0
			for _, p := range w.people {
				wait = wait || making[nameKey(p.Name)]
				if marks[normName(p.Name)].ok() || marks[normName(p.Name+bwRaw)].ok() {
					kept++
				}
			}
			// Whoever has a picture in the store needs no edit and no place.
			if wait || full && kept < len(w.people) {
				continue
			}
			if kept > 0 {
				if looks >= 30 || s.now().Sub(s.sp.missed[w.key]) < 20*time.Minute {
					continue
				}
				looks++
			}
		}
		t := &talk{ID: poolID(w.key), Source: poolSource, EventID: w.event, Brand: "conf42", State: tWorking, Step: "headshot", Updated: s.now(), At: s.now()}
		dir := s.talkDir(t.ID)
		os.MkdirAll(dir, 0o700)
		var photos []cfpSpeaker
		var asked, failed, later bool
		for i, p := range w.people {
			t.People = append(t.People, person{Name: p.Name})
			j := shotJob{Pick: -1}
			if c, ok := old[p.Name]; ok && saveBytes(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), c.raw) == nil {
				t.Shots = append(t.Shots, c.shot)
				continue
			}
			s.sp.mu.Lock()
			c, ok, bad := s.sharedShotLocked(t.ID, p.Name)
			s.sp.mu.Unlock()
			if ok && saveBytes(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), c.raw) == nil {
				t.Shots = append(t.Shots, c.shot)
				continue
			}
			if raw, mark := s.rawOnFile(p.Name); raw != nil && saveBytes(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), raw) == nil {
				t.Shots = append(t.Shots, earlierShot(mark))
				continue
			}
			if (marks[normName(p.Name)].ok() || marks[normName(p.Name+bwRaw)].ok()) && !again && (full || s.importing()) {
				later = true // the picture is still on its way to the store
				break
			}
			if bad { // one better photo, on either card, is for both
				j.State = "needs"
				t.Shots = append(t.Shots, j)
				continue
			}
			if !asked {
				var err error
				if photos, err = cfpPhotos(w.id); err != nil {
					failed = true
					log.Printf("snort: lineups: photos not readable (%s)", errKind(err))
					if !again && !errors.Is(err, pgx.ErrNoRows) {
						return
					}
				}
				asked = true
			}
			j.State = "nophoto"
			if photoOf(photos, p.Name, filepath.Join(dir, fmt.Sprintf("original-%d", i))) {
				j.State = jobQueued
				busy++
				paid++
				making[nameKey(p.Name)] = true
				s.shotBudget().Reset(jobKeyList(jobID(t, i))...)
			}
			t.Shots = append(t.Shots, j)
		}
		if later {
			s.sp.missed[w.key] = s.now()
			os.RemoveAll(dir)
			continue
		}
		if failed && !again {
			continue // withdrawn a moment ago
		}
		s.sp.mu.Lock()
		if s.talkByID(t.ID) == nil { // a photo dropped in meanwhile may have made it
			s.sp.st.Pool = append(s.sp.st.Pool, t)
			s.saveSpeakersLocked()
		}
		s.sp.mu.Unlock()
		s.kickSpeakers()
	}
}

func jobKeyList(id string) []string {
	h, r, f := jobKeys(id)
	return []string{h, r, f}
}

// photoOf saves the speaker's photo from cfp.ninja, when there is one.
func photoOf(photos []cfpSpeaker, name, to string) bool {
	for _, c := range photos {
		if plainLatin(c.Name) != name {
			continue
		}
		if data, ok := dataURLBytes(c.Photo); ok && saveBytes(to, data) == nil {
			return true
		}
	}
	return false
}

// latePhotos looks for the photos a card was missing. The other speakers'
// pictures on it stay as they are.
func (s *Server) latePhotos(id string, proposal uint) {
	photos, err := cfpPhotos(proposal)
	if err != nil {
		return
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t := s.talkByID(id)
	if t == nil {
		return
	}
	on := false
	busy := func(name string) bool { // on another card already: shared when it is done
		for _, o := range s.shotTalksLocked() {
			for k := range o.Shots {
				if o != t && k < len(o.People) && sameName(o.People[k].Name, name) && (inWork(&o.Shots[k]) && inHeadshot(o) || isPool(o.ID) && o.Shots[k].State == "needs") {
					return true
				}
			}
		}
		return false
	}
	for i := range t.Shots {
		if t.Shots[i].State == "nophoto" && !busy(t.People[i].Name) && photoOf(photos, t.People[i].Name, filepath.Join(s.talkDir(id), fmt.Sprintf("original-%d", i))) {
			t.Shots[i], on = shotJob{State: jobQueued, Pick: -1}, true
			s.shotBudget().Reset(jobKeyList(jobID(t, i))...)
		}
	}
	if on {
		t.State, t.Step, t.Note, t.HeadReady, t.Updated = tWorking, "headshot", "", false, s.now()
		s.saveSpeakersLocked()
		s.kickSpeakers()
	}
}

func dayEnd(day string) time.Time {
	d, err := time.Parse(dayFmt, day)
	if err != nil {
		return time.Time{}
	}
	return d.Add(24 * time.Hour)
}

// rawOnFile: the person's cut-out from an earlier headshot, so nobody is
// edited (and paid for) twice.
func (s *Server) rawOnFile(name string) ([]byte, faceMark) {
	s.sp.mu.Lock()
	marks := s.rawFacesLocked()
	s.sp.mu.Unlock()
	if raw, _ := s.sameShot("", name, false); raw != nil {
		return raw, marks[normName(name)]
	}
	if s.sp.raw != nil && s.sp.raw.RawReady() == "" {
		if d, ok, err := s.findRaw(name); err == nil && ok {
			return d, marks[normName(name)]
		}
		if d, ok, err := s.sp.raw.FindRaw(name + bwRaw); err == nil && ok {
			return d, marks[normName(name+bwRaw)]
		}
	}
	return nil, faceMark{}
}

// finishPool makes the Conf42 headshots of the cards whose cut-outs are
// all chosen.
func (s *Server) finishPool() {
	type job struct {
		id, topic string
		args      args42
	}
	topics := map[string]string{}
	s.lu.mu.Lock()
	for id, l := range s.lu.m {
		topics[id] = topicOf(l.Name)
	}
	s.lu.mu.Unlock()
	var jobs []job
	s.sp.mu.Lock()
	for _, t := range s.sp.st.Pool {
		if t.HeadReady || t.State != tWorking || len(t.Shots) == 0 || topics[t.EventID] == "" {
			continue
		}
		j, done := job{id: t.ID, topic: topics[t.EventID]}, true
		for i := range t.Shots {
			x := &t.Shots[i]
			done = done && (x.State == "raw" || x.State == "picked")
			j.args.Raws = append(j.args.Raws, filepath.Join(s.talkDir(t.ID), fmt.Sprintf("raw-%d.png", i)))
			j.args.Faces = append(j.args.Faces, x.face())
		}
		if done {
			j.args.Out = filepath.Join(s.talkDir(t.ID), head42File)
			jobs = append(jobs, j)
		}
	}
	s.sp.mu.Unlock()
	for _, j := range jobs {
		sky, err := s.skyFile(j.topic)
		if err != nil {
			log.Printf("snort: lineups: an event's headshot background could not be read")
			continue // GitHub may be away: tried again
		}
		j.args.Sky = sky
		s.heavy(j.id, func() { err = s.pic(j.id, "snort.head42", j.args, nil) })
		var crash *picjob.Crash
		if errors.As(err, &crash) {
			s.picFailed(j.id, crash)
			continue
		}
		s.sp.mu.Lock()
		if t := s.talkByID(j.id); t != nil {
			t.Note = ""
			if err != nil {
				t.State, t.Note = tNeeds, shortText(err.Error(), 200)
				log.Printf("snort: lineups: a headshot was not made")
			}
			t.HeadReady = err == nil && fileThere(j.args.Out)
			t.Updated = s.now()
			s.saveSpeakersLocked()
		}
		s.sp.mu.Unlock()
	}
}

// face is what the face model said about the chosen creation.
func (j *shotJob) face() faceMark {
	if j.State != "picked" && j.State != "raw" || j.Pick < 0 || j.Pick >= len(j.From) {
		return faceMark{}
	}
	return j.Faces[strconv.Itoa(j.From[j.Pick])]
}

// handleFaces takes the faces found in a lineup card's cut-outs (the last
// step of the cut-out run).
func (s *Server) handleFaces(w http.ResponseWriter, r *http.Request) {
	var faces map[string]faceMark
	if json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&faces) != nil || len(faces) > 4 {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t, i, ok := s.jobOf(r.PathValue("job"))
	if !ok || !isPool(t.ID) {
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such job"})
		return
	}
	t.Shots[i].Faces, t.HeadReady = faces, false // framed (again) with them
	s.saveSpeakersLocked()
	s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "noted"})
}

// headStates is what the list shows for the talks' headshots, and which of
// the speakers need a (better) photo.
func (s *Server) headStates() (map[string]string, map[string][]int, map[string]bool) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	out, drop, onFile := map[string]string{}, map[string][]int{}, map[string]bool{}
	for _, t := range s.sp.st.Pool {
		key := strings.TrimPrefix(t.ID, poolPrefix)
		st := "making"
		if t.HeadReady {
			st = "ready"
		} else if t.State == tNeeds {
			st = "needs"
		}
		for i := range t.Shots {
			onFile[key] = onFile[key] || t.Shots[i].Earlier
			switch t.Shots[i].State {
			case "nophoto":
				st = "nophoto"
				drop[key] = append(drop[key], i)
			case "needs":
				st = "needs"
				drop[key] = append(drop[key], i)
			}
		}
		if st == "needs" && len(drop[key]) == 0 { // parked: any of the photos may be the one
			for i := range t.Shots {
				drop[key] = append(drop[key], i)
			}
		}
		out[key] = st
	}
	return out, drop, onFile
}

func (s *Server) handleLineupHead(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	data, err := os.ReadFile(filepath.Join(s.talkDir(poolID(key)), head42File))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.Header().Set("Content-Type", "image/png")
	w.Write(data)
}

// handleLineupPhoto: a photo dropped in for a speaker of a listed talk who
// sent none, or a better one. It is edited even past the allowance: a
// person asked for it.
func (s *Server) handleLineupPhoto(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(20 << 20); err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "The photo is too big (20 MB at most)."})
		return
	}
	key, i := r.FormValue("key"), 0
	if v := r.FormValue("person"); v != "" {
		i, _ = strconv.Atoi(v)
	}
	f, _, err := r.FormFile("photo")
	if err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "No photo came through: try again."})
		return
	}
	data, _ := io.ReadAll(io.LimitReader(f, 20<<20))
	if !strings.HasPrefix(http.DetectContentType(data), "image/") {
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "That file is not a photo."})
		return
	}
	s.lu.mu.Lock()
	var people []lineupPerson
	event := ""
	for _, l := range s.lu.m {
		if t := l.Talks[key]; t != nil {
			people, event = t.People, l.EventID
		}
	}
	s.lu.mu.Unlock()
	if i < 0 || i >= len(people) {
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "This talk is not on the list any more. Load the page again."})
		return
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t := s.talkByID(poolID(key))
	if t == nil {
		t = &talk{ID: poolID(key), Source: poolSource, EventID: event, Brand: "conf42", At: s.now()}
		for _, p := range people {
			t.People = append(t.People, person{Name: p.Name})
			t.Shots = append(t.Shots, shotJob{State: "nophoto", Pick: -1})
		}
		s.sp.st.Pool = append(s.sp.st.Pool, t)
	}
	if i >= len(t.Shots) || saveBytes(filepath.Join(s.talkDir(t.ID), fmt.Sprintf("original-%d", i)), data) != nil {
		writeJSONResp(w, http.StatusInternalServerError, map[string]string{"error": "The photo could not be saved, try again."})
		return
	}
	t.State, t.Step, t.Note, t.HeadReady, t.Updated = tWorking, "headshot", "", false, s.now()
	t.Shots[i] = shotJob{State: jobQueued, Pick: -1, Dropped: true, Stored: t.Shots[i].Stored, Shipped: t.Shots[i].Shipped}
	for _, o := range s.sp.st.Pool { // their other talk at this event gets the new headshot too
		for k := range o.Shots {
			if o != t && o.EventID == t.EventID && k < len(o.People) && sameName(o.People[k].Name, t.People[i].Name) {
				if o.Shots[k].State == jobQueued {
					o.Shots[k] = shotJob{State: "nophoto", Pick: -1}
				}
				o.Shots[k].Follow = true
			}
		}
	}
	s.shotBudget().Reset(jobKeyList(jobID(t, i))...)
	s.saveSpeakersLocked()
	s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "photo in"})
}
