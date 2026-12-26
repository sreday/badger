package snort

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sreday/badger/web"
)

// Speaker pictures from elsewhere, brought into the private store so nobody
// is edited who has a cut-out already: files put into DataDir/snort/
// raw-import/<folder>/ are copied to the store under their own names and
// leave the server once Drive has them. A person's cut-out is
// "First Last.png"; one that is black and white is "First Last (bw).png" and
// serves Conf42 only, whose headshots are black and white.

const (
	bwRaw      = " (bw)"
	importRoom = 5 << 30 // what stays free on the Drive for everything else
)

func (s *Server) startRawImport() {
	go func() {
		for web.Sleep(time.Minute) {
			if s.sp.raw != nil && s.sp.raw.RawReady() == "" {
				s.storeMade()
				s.importRaws()
			}
		}
	}()
}

// storeMade puts every finished lineup cut-out into the store under the
// person's name, so the next event has it. When their talk ends up in no
// lineup it leaves again with the purge (unstoreLocked).
func (s *Server) storeMade() {
	type made struct{ id, name, file string }
	var todo []made
	s.sp.mu.Lock()
	for _, t := range s.sp.st.Pool {
		for i := range t.Shots {
			if t.Shots[i].State == "picked" && !t.Shots[i].InStore && i < len(t.People) {
				todo = append(todo, made{t.ID, t.People[i].Name, filepath.Join(s.talkDir(t.ID), fmt.Sprintf("raw-%d.png", i))})
			}
		}
	}
	s.sp.mu.Unlock()
	for _, m := range todo {
		data, err := os.ReadFile(m.file)
		if err != nil {
			continue
		}
		_, had, err := s.findRaw(m.name)
		if err != nil || s.sp.raw.SaveRaw("conf42", m.name, data) != nil {
			log.Printf("snort: raw store: saving failed, tried again in a minute")
			return
		}
		s.sp.mu.Lock()
		if t := s.talkByID(m.id); t != nil {
			for i := range t.Shots {
				if i < len(t.People) && t.People[i].Name == m.name && t.Shots[i].State == "picked" {
					s.noteFaceLocked(m.name, t.Shots[i].face())
					t.Shots[i].InStore, t.Shots[i].Stored = true, (!had || t.Shots[i].Stored) && !t.Shots[i].Shipped
				}
			}
			s.saveSpeakersLocked()
		}
		s.sp.mu.Unlock()
	}
}

// importing: pictures are coming in, or did within the last hour.
func (s *Server) importing() bool {
	if files, _ := filepath.Glob(filepath.Join(s.dir, "raw-import", "*", "*")); len(files) > 0 {
		return true
	}
	st, err := os.Stat(filepath.Join(s.dir, "raw-staging"))
	return err == nil && s.now().Sub(st.ModTime()) < time.Hour
}

func (s *Server) importRaws() (added int) {
	files, _ := filepath.Glob(filepath.Join(s.dir, "raw-import", "*", "*"))
	if len(files) == 0 {
		return 0
	}
	if free, err := s.sp.raw.RawRoom(); err != nil || free >= 0 && free < importRoom {
		log.Printf("snort: picture import: waits, %d GB left on the Drive (readable: %v)", free>>30, err == nil)
		return 0
	}
	there, failed := 0, 0
	for i, p := range files {
		if i >= 400 || failed >= 5 { // the room is looked at again
			break
		}
		name := filepath.Base(p)
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".part") { // still on its way
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		ok, err := s.sp.raw.AddRaw(filepath.Base(filepath.Dir(p)), name, data)
		if err != nil {
			failed++
			log.Printf("snort: picture import: one was not taken, tried again (%s)", errKind(err))
			continue
		}
		if ok {
			added++
		} else {
			there++
		}
		if stem := strings.TrimSuffix(name, ".png"); stem != name {
			s.useImported(stem, data)
		}
		os.Remove(p)
	}
	log.Printf("snort: picture import: %d added, %d there already, %d to try again", added, there, failed)
	return added
}

// rawFaces says where the face is in the store's cut-outs, by the person's
// name (DataDir/snort/raw-faces.json): the Conf42 framing goes by it.
func (s *Server) rawFacesLocked() map[string]faceMark {
	m := map[string]faceMark{}
	readJSON(filepath.Join(s.dir, "raw-faces.json"), &m)
	return m
}

func (s *Server) noteFaceLocked(name string, f faceMark) {
	m := s.rawFacesLocked()
	if f.ok() {
		m[normName(name)] = f
	} else {
		delete(m, normName(name)) // the old mark is not this picture's
	}
	if err := writeJSON(filepath.Join(s.dir, "raw-faces.json"), m); err != nil {
		log.Printf("snort: raw store: the faces could not be saved")
	}
}

// earlierShot is a cut-out from the store as a finished job.
func earlierShot(f faceMark) shotJob {
	j := shotJob{State: "raw", Pick: -1, Earlier: true}
	if f.ok() {
		j.Pick, j.From, j.Faces = 0, []int{0}, map[string]faceMark{"0": f}
	}
	return j
}

// useImported gives the cut-out to the lineup cards that wait for this very
// person's edit, or lack a photo.
func (s *Server) useImported(name string, data []byte) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	mark := s.rawFacesLocked()[normName(name)]
	name = strings.TrimSuffix(name, bwRaw)
	on := false
	for _, t := range s.sp.st.Pool {
		for i := range t.Shots {
			x := &t.Shots[i]
			waits := x.State == jobQueued && x.Fired.IsZero() && x.Tries == 0 && !x.Dropped
			if i >= len(t.People) || !sameName(t.People[i].Name, name) || !waits && x.State != "nophoto" && x.State != "needs" {
				continue
			}
			if saveBytes(filepath.Join(s.talkDir(t.ID), fmt.Sprintf("raw-%d.png", i)), data) == nil {
				*x, on = earlierShot(mark), true
				s.settleLocked(t)
			}
		}
	}
	if on {
		s.saveSpeakersLocked()
		s.kickSpeakers()
	}
}
