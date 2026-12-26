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

// fillPool gives the best-scored listed talks without a headshot a place,
// the soonest event first, a few at a time and within the allowance. Cards
// whose talk left the lists are dropped with their pictures.
func (s *Server) fillPool() {
	type want struct {
		key, event, topic string
		id                uint
		people            []lineupPerson
	}
	var wants []want
	keep := map[string]bool{}
	sent := map[string]bool{} // every speaker of the talk has a photo on cfp.ninja
	s.lu.mu.Lock()
	for _, l := range s.lineupsByDayLocked() {
		list, _ := l.clean()
		for _, t := range list {
			keep[poolID(t.Key)] = true
			if t.Score > 0 && len(t.People) <= 3 && s.now().Before(dayEnd(l.Day)) {
				wants = append(wants, want{t.Key, l.EventID, topicOf(l.Name), t.ID, t.People})
			}
		}
		for k := range l.Talks { // off the list, still in the CFP: its pictures stay until the purge
			keep[poolID(k)] = true
			sent[poolID(k)] = true
			for _, p := range l.Talks[k].People {
				sent[poolID(k)] = sent[poolID(k)] && p.HasPhoto
			}
		}
	}
	s.lu.mu.Unlock()

	s.sp.mu.Lock()
	var left []*talk
	have, busy, paid := map[string]bool{}, 0, 0
	for _, t := range s.sp.st.Pool {
		late := false // the photo came after the card was made
		for i := range t.Shots {
			late = late || t.Shots[i].State == "nophoto" && sent[t.ID] && s.now().Sub(t.At) > time.Hour
		}
		if !keep[t.ID] || late {
			os.RemoveAll(s.talkDir(t.ID))
			continue
		}
		left = append(left, t)
		have[t.ID] = true
		for i := range t.Shots {
			switch t.Shots[i].State {
			case "raw", "nophoto":
				continue
			case jobQueued, jobEditing, jobChecking:
				busy++
			}
			paid++
		}
	}
	if len(left) != len(s.sp.st.Pool) {
		s.sp.st.Pool = left
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()

	allowed := s.shotsAllowed()
	for _, w := range wants {
		if have[poolID(w.key)] {
			continue
		}
		if busy >= poolAtOnce || paid+len(w.people) > allowed {
			return
		}
		t := &talk{ID: poolID(w.key), Source: poolSource, EventID: w.event, Brand: "conf42", State: tWorking, Step: "headshot", Updated: s.now(), At: s.now()}
		dir := s.talkDir(t.ID)
		os.MkdirAll(dir, 0o700)
		var photos []cfpSpeaker
		asked := false
		for i, p := range w.people {
			t.People = append(t.People, person{Name: p.Name})
			j := shotJob{Pick: -1}
			if raw := s.rawOnFile(p.Name); raw != nil && saveBytes(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), raw) == nil {
				j.State = "raw"
				t.Shots = append(t.Shots, j)
				continue
			}
			if !asked {
				var err error
				if photos, err = cfpPhotos(w.id); err != nil {
					log.Printf("snort: lineups: photos not readable (%s)", errKind(err))
					return
				}
				asked = true
			}
			j.State = "nophoto"
			for _, c := range photos {
				if plainLatin(c.Name) != p.Name {
					continue
				}
				if data, ok := dataURLBytes(c.Photo); ok && saveBytes(filepath.Join(dir, fmt.Sprintf("original-%d", i)), data) == nil {
					j.State = jobQueued
				}
			}
			if j.State == jobQueued {
				busy++
				paid++
			}
			t.Shots = append(t.Shots, j)
		}
		s.sp.mu.Lock()
		s.sp.st.Pool = append(s.sp.st.Pool, t)
		s.saveSpeakersLocked()
		s.sp.mu.Unlock()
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
func (s *Server) rawOnFile(name string) []byte {
	if raw, _ := s.sameShot("", name, false); raw != nil {
		return raw
	}
	s.sp.mu.Lock()
	for _, o := range s.sp.st.Pool {
		for k := range o.Shots {
			if st := o.Shots[k].State; (st == "raw" || st == "picked") && sameName(o.People[k].Name, name) {
				if d, err := os.ReadFile(filepath.Join(s.talkDir(o.ID), fmt.Sprintf("raw-%d.png", k))); err == nil && len(d) > 0 {
					s.sp.mu.Unlock()
					return d
				}
			}
		}
	}
	s.sp.mu.Unlock()
	if s.sp.raw != nil && s.sp.raw.RawReady() == "" {
		if d, ok, err := s.sp.raw.FindRaw(name); err == nil && ok {
			return d
		}
	}
	return nil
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
	if j.State != "picked" || j.Pick < 0 || j.Pick >= len(j.From) {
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

// headState is what the list shows for a talk's headshot.
func (s *Server) headStates() map[string]string {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	out := map[string]string{}
	for _, t := range s.sp.st.Pool {
		st := "making"
		if t.HeadReady {
			st = "ready"
		} else if t.State == tNeeds {
			st = "needs"
		}
		for i := range t.Shots {
			switch t.Shots[i].State {
			case "nophoto":
				st = "nophoto"
			case "needs":
				st = "needs"
			}
		}
		out[strings.TrimPrefix(t.ID, poolPrefix)] = st
	}
	return out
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
	t.Shots[i] = shotJob{State: jobQueued, Pick: -1}
	s.freshJobLocked(jobID(t, i), &t.Shots[i])
	s.saveSpeakersLocked()
	s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "photo in"})
}
