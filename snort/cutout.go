package snort

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/pkg/picjob"
	"github.com/sreday/badger/web"
)

// The better cut-out (Marek 2026-12-01: "this effect is amazing").
// Seedream makes each headshot on a plain grey backdrop. Instead of
// ElevenLabs' general background removal, the open-source BiRefNet portrait
// model cuts the person out, and the edge is cleaned against the known
// backdrop (snort/cutout/cut.py). The model needs a few GB of memory, more
// than this server has, so it runs on GitHub Actions
// (.github/workflows/cutout.yml), started by Snort for each job:
//
//	GET  /api/cutouts/{job}       how many pictures the job has
//	GET  /api/cutouts/{job}/{n}   creation n on its grey backdrop
//	POST /api/cutouts/{job}/{n}   its cut-out, cleaned (PNG)
//	POST /api/cutouts/{job}/failed  the run failed: use the fallback now
//
// The run authenticates with Snort's cut-out key (a repo secret). The repo
// is public: the run only gets the opaque job id and prints counts. If the
// run never answers, ElevenLabs' own cut-outs are used after cutoutWait.

const (
	cutoutRepo     = "sreday/badger"
	cutoutWorkflow = "cutout.yml"
	cutoutWait     = 15 * time.Minute
)

// cutState: the jobs whose headshots are being made right now.
type cutState struct {
	picState  // guard.go: the picture worker
	cutMu     sync.Mutex
	recutOnce sync.Once // recutWaiting, once after a start
	cutBusy   map[string]bool
}

// cutoutKey is the key the GitHub run uses, made on first use. It is the
// repo secret SNORT_CUTOUT_KEY.
func (s *Server) cutoutKey() string {
	p := filepath.Join(s.dir, "cutout-key")
	if b, err := os.ReadFile(p); err == nil && len(bytes.TrimSpace(b)) >= 32 {
		return string(bytes.TrimSpace(b))
	}
	b := make([]byte, 24)
	rand.Read(b)
	k := hex.EncodeToString(b)
	os.WriteFile(p, []byte(k+"\n"), 0o600)
	return k
}

func (s *Server) requireCutout(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cutoutKey())) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func backdropFile(dir string, i, n int) string {
	return filepath.Join(dir, fmt.Sprintf("bd-%d-%d.png", i, n))
}

func cutFile(dir string, i, n int) string {
	return filepath.Join(dir, fmt.Sprintf("cut-%d-%d.png", i, n))
}

// startCutout saves the grey-backdrop creations and starts the GitHub run.
// False when it can't (no key for the repo, nothing downloaded, GitHub
// refused): then the caller uses ElevenLabs' cut-outs at once.
func (s *Server) startCutout(tid string, i int, backdrops, fallback []string) bool {
	gh := s.cutoutGH()
	if gh == nil {
		log.Printf("snort: cut-out run not started: no GitHub key for it (ElevenLabs' cut-out is used)")
		return false
	}
	dir := s.talkDir(tid)
	os.MkdirAll(dir, 0o700)
	n := 0
	for _, u := range backdrops {
		if n >= 4 || !strings.HasPrefix(u, "https://") {
			continue
		}
		// Saved as it came, then stored as a PNG by the picture worker.
		src := backdropFile(dir, i, n) + ".src"
		// Why a picture was not fetched is written down (never its address):
		// on 2026-12-14 a third try lost both pictures at once, unexplained.
		if err := download(u, src, 40<<20); err != nil {
			log.Printf("snort: cut-out: a creation was not downloaded: %s", shortText(strings.ReplaceAll(err.Error(), u, "<address>"), 120))
			continue
		}
		os.Remove(cutFile(dir, i, n))
		err := s.pic("", "snort.topng", fileArgs{Src: src, Out: backdropFile(dir, i, n)}, nil)
		os.Remove(src)
		if err != nil {
			log.Printf("snort: cut-out: a creation was not a readable picture: %s", shortText(err.Error(), 120))
			continue
		}
		n++
	}
	if n == 0 {
		log.Printf("snort: cut-out run not started: none of the %d pictures could be fetched (ElevenLabs' cut-out is used)", len(backdrops))
		return false
	}
	s.sp.mu.Lock()
	t := s.talkByID(tid)
	if t == nil || i >= len(t.Shots) {
		s.sp.mu.Unlock()
		return false
	}
	job := jobID(t, i)
	j := &t.Shots[i]
	j.Backdrops, j.Fallback, j.Cutting, j.Again = n, fallback, s.now(), false
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	if !s.dispatchCutout(gh, job) {
		s.sp.mu.Lock()
		if t := s.talkByID(tid); t != nil && i < len(t.Shots) {
			t.Shots[i].Cutting, t.Shots[i].Backdrops = time.Time{}, 0
			s.saveSpeakersLocked()
		}
		s.sp.mu.Unlock()
		return false
	}
	log.Printf("snort: cut-out run started (%d pictures)", n)
	return true
}

func (s *Server) dispatchCutout(gh *github, job string) bool {
	body := map[string]any{"ref": "main", "inputs": map[string]string{"job": job}}
	_, code, err := gh.do("POST", cutoutRepo, "actions/workflows/"+cutoutWorkflow+"/dispatches", body, "")
	if err != nil || code/100 != 2 {
		log.Printf("snort: cut-out run not started (%d)", code)
		return false
	}
	return true
}

// cutFallback goes on without the cut-out run: with ElevenLabs' own
// cut-outs, or, when their addresses gave nothing, with one more run on the
// creations that are on disk. They are paid for, so they are not made again
// before that.
func (s *Server) cutFallback(tid string, i int, fallback []string) {
	files := s.fetchCutFiles(tid, i, fallback)
	if len(files) == 0 {
		s.sp.mu.Lock()
		t := s.talkByID(tid)
		ok := t != nil && i < len(t.Shots) && t.Shots[i].State == jobEditing && !t.Shots[i].Again && t.Shots[i].Backdrops > 0
		job := ""
		if ok {
			j := &t.Shots[i]
			for n := 0; n < j.Backdrops; n++ {
				ok = ok && fileThere(backdropFile(s.talkDir(tid), i, n))
			}
			if ok {
				j.Again, j.Cutting, job = true, s.now(), jobID(t, i)
				s.saveSpeakersLocked()
			}
		}
		s.sp.mu.Unlock()
		if gh := s.cutoutGH(); ok && gh != nil && s.dispatchCutout(gh, job) {
			log.Printf("snort: the saved creations are cut once more")
			return
		}
	}
	s.runCuts(tid, i, files, true)
}

// cleanVersion counts the fixes to the cut-out's clean-up (cutout/cut.py)
// that are worth cutting saved creations again for. 2 (2026-12-08): a grey
// shirt on the grey backdrop stays whole. 3 (2026-12-14): a person cut by the
// creation's bottom or side edge gets more room past it.
const cleanVersion = 3

// recutWaiting runs once after a start: a job that waits for Marek with its
// grey-backdrop creations still on disk, cut by an older clean-up, is cut
// again from those same pictures and goes back to the check. No new pair is
// made: the job's paid rounds stay counted, and a recut that fails leaves
// the card where it was, needing him.
func (s *Server) recutWaiting() {
	gh := s.cutoutGH()
	if gh == nil {
		return
	}
	type redo struct {
		tid string
		i   int
		job string
	}
	var todo []redo
	s.sp.mu.Lock()
	for _, t := range s.sp.st.Talks {
		if t.State != tNeeds || t.Step != "headshot" {
			continue
		}
		for i := range t.Shots {
			j := &t.Shots[i]
			if j.State != "needs" || j.Backdrops == 0 || j.Recut >= cleanVersion || !j.Cutting.IsZero() {
				continue
			}
			whole := true
			for n := 0; n < j.Backdrops; n++ {
				if _, err := os.Stat(backdropFile(s.talkDir(t.ID), i, n)); err != nil {
					whole = false
				}
			}
			if whole {
				todo = append(todo, redo{t.ID, i, jobID(t, i)})
			}
		}
	}
	s.sp.mu.Unlock()
	for _, r := range todo {
		// The job must be waiting for its cut-outs before the run asks for them.
		s.sp.mu.Lock()
		t := s.talkByID(r.tid)
		if t == nil || r.i >= len(t.Shots) || t.State != tNeeds || t.Shots[r.i].State != "needs" {
			s.sp.mu.Unlock()
			continue
		}
		j := &t.Shots[r.i]
		was, wasTalk, wasNote := *j, t.State, t.Note
		j.State, j.Fired, j.Cutting, j.Recut, j.Tries = jobEditing, s.now(), s.now(), cleanVersion, maxTries-1
		h, _, f := jobKeys(r.job)
		s.shotBudget().Reset(h, f) // the check may be handed out; the paid rounds stay counted
		if t.Auto {
			t.State, t.Note = tWaiting, ""
		} else {
			t.State, t.Note = tWorking, ""
		}
		s.saveSpeakersLocked()
		s.sp.mu.Unlock()
		body := map[string]any{"ref": "main", "inputs": map[string]string{"job": r.job}}
		_, code, err := gh.do("POST", cutoutRepo, "actions/workflows/"+cutoutWorkflow+"/dispatches", body, "")
		if err != nil || code/100 != 2 {
			log.Printf("snort: saved creations not cut again (%d): the card stays as it was", code)
			s.sp.mu.Lock()
			if t := s.talkByID(r.tid); t != nil && r.i < len(t.Shots) {
				was.Recut = 0 // the next start tries again
				t.Shots[r.i], t.State, t.Note = was, wasTalk, wasNote
				s.saveSpeakersLocked()
			}
			s.sp.mu.Unlock()
			continue
		}
		// The old cut-outs go now, well before the run posts its first: the
		// job counts its cut-outs by their files.
		for n := 0; n < was.Backdrops; n++ {
			os.Remove(cutFile(s.talkDir(r.tid), r.i, n))
		}
		log.Printf("snort: saved creations are cut again with the new clean-up (%d pictures)", was.Backdrops)
	}
	if len(todo) > 0 {
		s.kickSpeakers()
	}
}

// cutoutGH is the GitHub client that starts the runs: its own token
// (SNORT_CUTOUT_TOKEN, Actions only on badger), so the site repos' token
// never needs any right on badger's code. Tests may set s.gh instead.
func (s *Server) cutoutGH() *github {
	if t := s.cfg.CutoutToken; t != "" {
		return &github{tokens: map[string]string{"sreday": t}}
	}
	if s.gh.canWrite(cutoutRepo) {
		return s.gh
	}
	return nil
}

// cutoutJob finds a job that waits for its cut-outs.
func (s *Server) cutoutJob(r *http.Request) (tid string, i, n int, ok bool) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t, i, found := s.jobOf(r.PathValue("job"))
	if !found || t.Shots[i].Cutting.IsZero() {
		return "", 0, 0, false
	}
	return t.ID, i, t.Shots[i].Backdrops, true
}

func (s *Server) handleCutoutInfo(w http.ResponseWriter, r *http.Request) {
	_, _, n, ok := s.cutoutJob(r)
	if !ok {
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such job"})
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]int{"count": n})
}

func (s *Server) handleCutoutGet(w http.ResponseWriter, r *http.Request) {
	tid, i, n, ok := s.cutoutJob(r)
	k, err := strconv.Atoi(r.PathValue("n"))
	if !ok || err != nil || k < 0 || k >= n {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(backdropFile(s.talkDir(tid), i, k))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(data)
}

func (s *Server) handleCutoutPost(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("n") == "failed" {
		s.handleCutoutFailed(w, r)
		return
	}
	if r.PathValue("n") == "faces" {
		s.handleFaces(w, r)
		return
	}
	tid, i, n, ok := s.cutoutJob(r)
	k, err := strconv.Atoi(r.PathValue("n"))
	if !ok || err != nil || k < 0 || k >= n {
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such picture"})
		return
	}
	// Straight to disk: the server never holds the picture.
	dir := s.talkDir(tid)
	in := cutFile(dir, i, k) + "." + newID()
	if err := saveTo(in, io.LimitReader(r.Body, 60<<20)); err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad picture"})
		return
	}
	if !s.isCutout(in) {
		os.Remove(in)
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "not a cut-out"})
		return
	}
	os.Rename(in, cutFile(dir, i, k))
	for m := 0; m < n; m++ {
		if _, err := os.Stat(cutFile(dir, i, m)); err != nil {
			writeJSONResp(w, http.StatusOK, map[string]string{"ok": "noted"})
			return
		}
	}
	// All of the job's cut-outs are in. Making the headshots takes a while
	// on this small server: answer now (the run must not time out) and make
	// them in the background, once per job.
	key := tid + "~" + strconv.Itoa(i)
	s.cutMu.Lock()
	if s.cutBusy == nil {
		s.cutBusy = map[string]bool{}
	}
	busy := s.cutBusy[key]
	s.cutBusy[key] = true
	s.cutMu.Unlock()
	if !busy {
		go func() {
			defer func() {
				s.cutMu.Lock()
				delete(s.cutBusy, key)
				s.cutMu.Unlock()
			}()
			var files []string
			for m := 0; m < n; m++ {
				files = append(files, cutFile(dir, i, m))
			}
			s.runCuts(tid, i, files, false)
		}()
	}
	writeJSONResp(w, http.StatusOK, map[string]any{"ok": "check next"})
}

func hasAlpha(img image.Image) bool {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y += 7 {
		for x := b.Min.X; x < b.Max.X; x += 7 {
			if _, _, _, a := img.At(x, y).RGBA(); a < 0xff00 {
				return true
			}
		}
	}
	return false
}

// cutoutTimeouts uses ElevenLabs' cut-outs for jobs whose GitHub run never
// answered (GitHub down, the run failed): the speaker still gets a headshot.
func (s *Server) cutoutTimeouts() {
	type late struct {
		tid      string
		i        int
		fallback []string
	}
	var todo []late
	s.sp.mu.Lock()
	for _, t := range s.shotTalksLocked() {
		for i := range t.Shots {
			j := &t.Shots[i]
			if !j.Cutting.IsZero() && s.now().Sub(j.Cutting) > cutoutWait {
				todo = append(todo, late{t.ID, i, j.Fallback})
				j.Cutting = time.Time{}
				j.Fired = s.now() // the edit is in: not one to hand out again
			}
		}
	}
	if len(todo) > 0 {
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	for _, l := range todo {
		log.Printf("snort: cut-out run late, ElevenLabs' cut-out used")
		s.cutFallback(l.tid, l.i, l.fallback)
	}
}

// handleCutoutFailed: the GitHub run says it failed (its last step, see
// cutout.yml). The job does not wait cutoutWait for it: ElevenLabs'
// cut-outs are used at once.
func (s *Server) handleCutoutFailed(w http.ResponseWriter, r *http.Request) {
	s.sp.mu.Lock()
	t, i, ok := s.jobOf(r.PathValue("job"))
	if !ok || t.Shots[i].Cutting.IsZero() {
		s.sp.mu.Unlock()
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such job"})
		return
	}
	j := &t.Shots[i]
	tid, fallback := t.ID, j.Fallback
	s.cutMu.Lock()
	busy := s.cutBusy[tid+"~"+strconv.Itoa(i)]
	s.cutMu.Unlock()
	if busy { // every cut-out is in and the headshots are being made
		s.sp.mu.Unlock()
		writeJSONResp(w, http.StatusOK, map[string]string{"ok": "already in"})
		return
	}
	j.Cutting, j.Fired = time.Time{}, s.now()
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	log.Printf("snort: cut-out run failed, ElevenLabs' cut-out used")
	go s.cutFallback(tid, i, fallback)
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "fallback"})
}

// fetchCutFiles downloads up to four cut-outs into the card's folder and
// returns the files; what is not a picture is left out.
func (s *Server) fetchCutFiles(tid string, i int, urls []string) []string {
	dir := s.talkDir(tid)
	os.MkdirAll(dir, 0o700)
	var out []string
	for _, u := range urls {
		if len(out) >= 4 || !strings.HasPrefix(u, "https://") {
			continue
		}
		p := filepath.Join(dir, fmt.Sprintf("fb-%d-%d", i, len(out)))
		if download(u, p, 40<<20) != nil {
			continue
		}
		if _, _, err := pictureSize(p); err != nil {
			os.Remove(p)
			continue
		}
		out = append(out, p)
	}
	return out
}

// runCuts makes the headshots for the check from cut-out files, as the
// card's picture job. When the card waits after a failure, it runs once the
// wait is over.
func (s *Server) runCuts(tid string, i int, files []string, smooth bool) (n int) {
	if !web.JobStart("snort: headshot pictures") { // the server is stopping
		return 0
	}
	defer web.JobDone("snort: headshot pictures")
	if !s.heavy(tid, func() { n = s.finishCutFiles(tid, i, files, smooth) }) {
		if w := s.pics().Wait(tid); w > 0 && !s.pics().Parked(tid) {
			s.cutsLater(tid, i, files, smooth, w)
		}
	}
	return n
}

// cutsLater runs the cut-out job again after the wait, once. Only while the
// job is still the one that failed: when the routine was handed the photo
// again meanwhile (routine.go, 30 minutes after the hand-out), or the job
// moved on, the new pair is on its way and this old one is dropped. So one
// side owns the job at any time: the worker's one more try before a new
// hand-out, the routine and its budget after it.
func (s *Server) cutsLater(tid string, i int, files []string, smooth bool, wait time.Duration) {
	key := tid + "~" + strconv.Itoa(i)
	s.sp.mu.Lock()
	var state string
	var fired time.Time
	if t := s.talkByID(tid); t != nil && i < len(t.Shots) {
		state, fired = t.Shots[i].State, t.Shots[i].Fired
	}
	s.sp.mu.Unlock()
	s.picMu.Lock()
	if s.picLater == nil {
		s.picLater = map[string]bool{}
	}
	again := s.picLater[key]
	s.picLater[key] = true
	s.picMu.Unlock()
	if again {
		return
	}
	time.AfterFunc(wait+time.Second, func() {
		s.picMu.Lock()
		delete(s.picLater, key)
		s.picMu.Unlock()
		s.sp.mu.Lock()
		t := s.talkByID(tid)
		same := t != nil && i < len(t.Shots) && t.Shots[i].State == state && t.Shots[i].Fired.Equal(fired)
		s.sp.mu.Unlock()
		if !same {
			log.Printf("snort: a failed picture job is not tried again: its photo was handed out anew or the job moved on")
			dropFallbackFiles(files)
			return
		}
		s.runCuts(tid, i, files, smooth)
	})
}

// finishCutFiles is finishCuts with the picture work done by the worker.
func (s *Server) finishCutFiles(tid string, i int, files []string, smooth bool) int {
	if len(files) == 0 {
		return s.cutsDone(tid, i, 0, 0)
	}
	circle, _ := s.circleFile("sreday")
	front := false
	s.sp.mu.Lock()
	if t := s.talkByID(tid); t != nil {
		front = i == 0 && len(t.People) == 2
	}
	s.sp.mu.Unlock()
	var out cutsOut
	err := s.pic(tid, "snort.cuts", cutsArgs{Dir: s.talkDir(tid), I: i, Srcs: files, Circle: circle, Smooth: smooth, Front: front}, &out)
	var crash *picjob.Crash
	switch {
	case errors.As(err, &crash):
		s.picFailed(tid, crash)
		if !crash.Final {
			s.cutsLater(tid, i, files, smooth, s.pics().Wait(tid))
		} else {
			dropFallbackFiles(files)
		}
		return 0
	case errors.Is(err, picjob.ErrBlocked), errors.Is(err, picjob.ErrStopped):
		return 0
	case err != nil:
		out = cutsOut{}
	}
	dropFallbackFiles(files)
	s.sp.mu.Lock()
	if t := s.talkByID(tid); t != nil && isPool(tid) && i < len(t.Shots) {
		t.Shots[i].From = out.From
		if smooth { // the fallback's cut-outs: the faces found are not theirs
			t.Shots[i].From = nil
		}
	}
	s.sp.mu.Unlock()
	return s.cutsDone(tid, i, out.N, out.Short)
}

// dropFallbackFiles removes the fallback's downloads once they are not
// needed again (the run's own cut-outs stay, as before).
func dropFallbackFiles(files []string) {
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), "fb-") {
			os.Remove(f)
		}
	}
}
