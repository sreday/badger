package snort

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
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
	cutMu   sync.Mutex
	cutBusy map[string]bool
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
		return false
	}
	dir := s.talkDir(tid)
	os.MkdirAll(dir, 0o700)
	n := 0
	for _, u := range backdrops {
		if n >= 4 || !strings.HasPrefix(u, "https://") {
			continue
		}
		img, err := fetchImage(u)
		if err != nil {
			continue
		}
		var buf bytes.Buffer
		if png.Encode(&buf, img) != nil {
			continue
		}
		os.Remove(cutFile(dir, i, n))
		if os.WriteFile(backdropFile(dir, i, n), buf.Bytes(), 0o600) != nil {
			continue
		}
		n++
	}
	if n == 0 {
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
	j.Backdrops, j.Fallback, j.Cutting = n, fallback, s.now()
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	body := map[string]any{"ref": "main", "inputs": map[string]string{"job": job}}
	_, code, err := gh.do("POST", cutoutRepo, "actions/workflows/"+cutoutWorkflow+"/dispatches", body, "")
	if err != nil || code/100 != 2 {
		log.Printf("snort: cut-out run not started (%d)", code)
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
	tid, i, n, ok := s.cutoutJob(r)
	k, err := strconv.Atoi(r.PathValue("n"))
	if !ok || err != nil || k < 0 || k >= n {
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such picture"})
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 60<<20))
	if err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad picture"})
		return
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || !hasAlpha(img) {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "not a cut-out"})
		return
	}
	dir := s.talkDir(tid)
	os.WriteFile(cutFile(dir, i, k), data, 0o600)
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
			var cuts []*fimg
			for m := 0; m < n; m++ {
				if b, err := os.ReadFile(cutFile(dir, i, m)); err == nil {
					if im, err := png.Decode(bytes.NewReader(b)); err == nil {
						cuts = append(cuts, fitWithin(toF(im), cutMaxSide))
					}
				}
			}
			s.finishCuts(tid, i, cuts, false)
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
	for _, t := range s.sp.st.Talks {
		for i := range t.Shots {
			j := &t.Shots[i]
			if !j.Cutting.IsZero() && s.now().Sub(j.Cutting) > cutoutWait {
				todo = append(todo, late{t.ID, i, j.Fallback})
				j.Cutting = time.Time{}
			}
		}
	}
	if len(todo) > 0 {
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	for _, l := range todo {
		log.Printf("snort: cut-out run late, ElevenLabs' cut-out used")
		imageWork.Lock()
		s.finishCuts(l.tid, l.i, fetchCuts(l.fallback), true)
		imageWork.Unlock()
	}
}
