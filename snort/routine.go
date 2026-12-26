package snort

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sreday/badger/budget"
)

// The headshot routine ("Snort: headshots", Claude Code in the cloud on
// Marek's subscription, with the ElevenLabs connector) works through a
// small API, like Snap's and Snoop's routines:
//
//	GET  /api/shots/queue            the jobs, with the instructions (prompt.go)
//	POST /api/shots/{job}/edit       the two creations' URLs, after ElevenLabs
//	POST /api/shots/{job}/verdict    which creation, or why neither
//
// The routine authenticates with Snort's bearer token. Pictures are handed
// out as signed links (ElevenLabs fetches the original itself), valid two
// hours. Snout starts the routine through its API trigger when a job waits.

const (
	jobQueued   = "queued"   // waits for the routine
	jobEditing  = "editing"  // handed out
	jobChecking = "checking" // creations in, composites made, waiting for the verdict
	shotTTL     = 2 * time.Hour
	fireGapShot = 4 * time.Minute
	maxTries    = 3 // a third failed pair: Needs you (rarely: Marek wants as few as possible)
)

// The routine budget (package budget; kept in data/snort/budget.json, so a
// restart doesn't hand out a new one). A start uses the Claude allowance the
// daily routines share, and every edit handed out is a new pair of pictures
// on paid image credits. A job that uses up its share stops and its card
// says the pictures need Marek, with the reason.
const (
	maxShotStarts  = 40 // times a UTC day Snort starts the headshot routine
	maxJobHandouts = 6  // times one job is handed to the routine (edits and checks), in total
	maxJobRounds   = 3  // paid image rounds (an edit handed out) for one job, in total
	maxJobFires    = 6  // starts of the routine in a row while one job waits and the routine never comes for it
)

// shotBudget is the headshot routine's budget, on Snort's clock.
func (s *Server) shotBudget() *budget.Store {
	s.budOnce.Do(func() {
		s.bud = budget.Open(filepath.Join(s.dir, "budget.json"), "Snort")
		s.bud.SetClock(func() time.Time { return s.now() })
	})
	return s.bud
}

// ShotBudgetPill is the page's pill while the routine can't be started:
// the day's starts are used up, or the routine API refused.
func (s *Server) ShotBudgetPill() (pill, title string) {
	if v := s.shotBudget().Snapshot(maxShotStarts); v.Limit || v.Refused {
		return v.Pill(), v.Title()
	}
	return "", ""
}

func jobKeys(id string) (handout, round, fire string) {
	return "handout:" + id, "round:" + id, "fire:" + id
}

// freshJobLocked gives a job a new budget when a person asked for it again
// (Try again, a new photo on the card). That is the only way a job is
// "queued" with no failed try while image rounds are already counted against
// it: the routine's own path back to "queued" is a failed try (shotFailed).
func (s *Server) freshJobLocked(id string, j *shotJob) {
	if j.State != jobQueued || j.Tries != 0 {
		return
	}
	h, r, f := jobKeys(id)
	if _, rounds := s.shotBudget().Count(r); rounds > 0 {
		s.shotBudget().Reset(h, r, f)
	}
}

// stopJobLocked parks a job that used up its budget: Needs you, with why.
// Its creations (if any) show on the card, like after a third failed pair.
func (s *Server) stopJobLocked(id string, j *shotJob, why string) {
	log.Printf("snort: headshot job %s stopped in %q: %s", budget.Tag(id), j.State, why)
	j.State, j.Reasons = "needs", why
}

// deadEdit: a job was handed out for an edit and the run died on it. Not
// while its creations are being cut, nor while a run is still sending edits
// in (it works several jobs one by one): each new hand-out is paid again.
func (s *Server) deadEdit(j *shotJob) bool {
	if j.State != jobEditing || !j.Cutting.IsZero() {
		return false
	}
	out := s.now().Sub(j.Fired)
	return out > 30*time.Minute && s.now().Sub(s.sp.st.Routine.LastEdit) > 15*time.Minute || out > 2*time.Hour
}

const (
	whyRounds   = "The photo was edited 3 times and no result came out of it. Have a look before more pictures are made."
	whyHandouts = "The headshot routine was given this photo 6 times and never finished it. Have a look."
	whyFires    = "The headshot routine was started 6 times for this photo and never finished it. Have a look."
)

type routineState struct {
	Trigger   string    `json:"trigger,omitempty"` // trig_...
	FireToken string    `json:"fire_token,omitempty"`
	LastFire  time.Time `json:"last_fire,omitempty"`
	LastFetch time.Time `json:"last_fetch,omitempty"`
	LastEdit  time.Time `json:"last_edit,omitempty"` // a run sent an edit in then: it is alive
	Problem   string    `json:"problem,omitempty"`
}

var routineFireURL = "https://api.anthropic.com/v1/claude_code/routines/%s/fire"

// routineToken is Snort's bearer token for the routine, made on first use.
func (s *Server) routineToken() string {
	p := filepath.Join(s.dir, "routine-token")
	if b, err := os.ReadFile(p); err == nil && len(bytes.TrimSpace(b)) >= 32 {
		return string(bytes.TrimSpace(b))
	}
	b := make([]byte, 24)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	os.WriteFile(p, []byte(tok+"\n"), 0o600)
	return tok
}

func (s *Server) requireRoutine(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.routineToken())) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// signed links to a talk's pictures.
func (s *Server) sign(path string, exp int64) string {
	m := hmac.New(sha256.New, []byte(s.routineToken()))
	fmt.Fprintf(m, "%s|%d", path, exp)
	return hex.EncodeToString(m.Sum(nil))[:32]
}

func (s *Server) signedURL(path string) string {
	exp := s.now().Add(shotTTL).Unix()
	return publicBase() + path + "?e=" + strconv.FormatInt(exp, 10) + "&s=" + s.sign(path, exp)
}

func publicBase() string {
	if b := os.Getenv("SNORT_PUBLIC"); b != "" {
		return strings.TrimSuffix(b, "/")
	}
	return "https://scan.sreday.com/snort"
}

// handlePic serves a talk's picture on a signed link: /pic/{talk}/{file}.
func (s *Server) handlePic(w http.ResponseWriter, r *http.Request) {
	path := "/pic/" + r.PathValue("talk") + "/" + r.PathValue("file")
	exp, _ := strconv.ParseInt(r.URL.Query().Get("e"), 10, 64)
	if exp < s.now().Unix() || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("s")), []byte(s.sign(path, exp))) != 1 {
		http.NotFound(w, r)
		return
	}
	s.servePic(w, r, r.PathValue("talk"), r.PathValue("file"))
}

func validPic(file string) bool {
	for _, p := range []string{"original-", "c-", "hs-", "raw-", "crop-", "proposal"} {
		if strings.HasPrefix(file, p) && !strings.ContainsAny(file, "/\\") && !strings.Contains(file, "..") {
			return true
		}
	}
	return false
}

func (s *Server) servePic(w http.ResponseWriter, r *http.Request, talkID, file string) {
	if !validPic(file) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(filepath.Join(s.talkDir(talkID), file))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Write(data)
}

// job ids: "<talk id>~<person index>"
func jobID(t *talk, i int) string { return t.ID + "~" + strconv.Itoa(i) }

func (s *Server) jobOf(id string) (*talk, int, bool) {
	tid, is, ok := strings.Cut(id, "~")
	if !ok {
		return nil, 0, false
	}
	i, err := strconv.Atoi(is)
	t := s.talkByID(tid)
	if err != nil || t == nil || i < 0 || i >= len(t.Shots) || i >= len(t.People) {
		return nil, 0, false
	}
	return t, i, true
}

type queueJob struct {
	Job        string   `json:"job"`
	Kind       string   `json:"kind"` // edit or check
	Original   string   `json:"original"`
	Composites []string `json:"composites,omitempty"`
	Edges      []string `json:"edges,omitempty"`
	Try        int      `json:"try"`
	Duo        bool     `json:"duo,omitempty"`
}

// handleShotQueue hands out the waiting jobs: edits (queued) and checks.
func (s *Server) handleShotQueue(w http.ResponseWriter, r *http.Request) {
	s.sp.mu.Lock()
	s.sp.st.Routine.LastFetch = s.now()
	bud, stopped := s.shotBudget(), false
	jobs := []queueJob{} // never null: the routine reads "jobs" as a list
	for _, t := range s.shotTalksLocked() {
		if !inHeadshot(t) {
			continue
		}
		for i := range t.Shots {
			j := &t.Shots[i]
			orig := s.signedURL("/pic/" + t.ID + "/original-" + strconv.Itoa(i))
			handout, round, fire := jobKeys(jobID(t, i))
			s.freshJobLocked(jobID(t, i), j)
			switch {
			case j.State == jobQueued, s.deadEdit(j):
				// Every edit handed out is a new pair on paid credits: a job
				// left "editing" came back every 30 minutes with no end.
				if !bud.AllowTotal(round, maxJobRounds) {
					s.stopJobLocked(jobID(t, i), j, whyRounds)
					stopped = true
					continue
				}
				if !bud.AllowTotal(handout, maxJobHandouts) {
					s.stopJobLocked(jobID(t, i), j, whyHandouts)
					stopped = true
					continue
				}
				bud.Record(handout, round)
				bud.Reset(fire) // the routine came for it: the starts did their work
				j.State, j.Fired = jobEditing, s.now()
				jobs = append(jobs, queueJob{Job: jobID(t, i), Kind: "edit", Original: orig, Try: j.Tries + 1, Duo: len(t.People) > 1})
			case j.State == jobChecking:
				if !bud.AllowTotal(handout, maxJobHandouts) {
					s.stopJobLocked(jobID(t, i), j, whyHandouts)
					stopped = true
					continue
				}
				bud.Record(handout)
				bud.Reset(fire)
				q := queueJob{Job: jobID(t, i), Kind: "check", Original: orig, Try: j.Tries + 1, Duo: len(t.People) > 1}
				for n := 0; n < j.Creations; n++ {
					q.Composites = append(q.Composites, s.signedURL(fmt.Sprintf("/pic/%s/hs-%d-%d.png", t.ID, i, n)))
					q.Edges = append(q.Edges, s.signedURL(fmt.Sprintf("/pic/%s/crop-%d-%d.png", t.ID, i, n)))
				}
				jobs = append(jobs, q)
			}
		}
	}
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	bud.HandedOut(len(jobs), 0)
	if stopped {
		s.kickSpeakers() // the cards say so
	}
	writeJSONResp(w, http.StatusOK, map[string]any{
		"instructions": routineInstructions, "prompt": editPrompt, "model": editModel, "settings": editSettings, "jobs": jobs,
	})
}

var picClient = &http.Client{Timeout: 90 * time.Second}

// handleShotEdit takes the creations' URLs, downloads them, cleans the
// edges and puts each on the SREday circle for the check.
func (s *Server) handleShotEdit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URLs      []string `json:"urls"`      // ElevenLabs' cut-outs
		Backdrops []string `json:"backdrops"` // the same creations on their grey backdrop
		Error     string   `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req) != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	s.sp.mu.Lock()
	t, i, ok := s.jobOf(r.PathValue("job"))
	if !ok {
		s.sp.mu.Unlock()
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such job"})
		return
	}
	tid := t.ID
	s.sp.st.Routine.LastEdit = s.now()
	if t.Shots[i].State == jobEditing {
		t.Shots[i].Fired = s.now()
	}
	s.sp.mu.Unlock()
	if req.Error != "" || len(req.URLs) == 0 {
		s.shotBudget().Answer(0, 1)
		s.shotFailed(tid, i, "The photo edit failed: "+shortText(req.Error, 200))
		writeJSONResp(w, http.StatusOK, map[string]string{"ok": "noted"})
		return
	}
	// The better cut-out: the grey-backdrop creations go to the GitHub run
	// (cutout.go); ElevenLabs' own cut-outs are kept as the fallback.
	if len(req.Backdrops) > 0 && s.startCutout(tid, i, req.Backdrops, req.URLs) {
		s.shotBudget().Answer(1, 0)
		writeJSONResp(w, http.StatusOK, map[string]any{"ok": "cutting"})
		return
	}
	files := s.fetchCutFiles(tid, i, req.URLs)
	if len(files) == 0 {
		// The edit is made and paid for; only its addresses are wrong (a long
		// signed link copied with a mistake). Throwing the pair away cost 18
		// pairs on 2026-12-26. The job stays as it is and the routine sends
		// them again; if it never does, the 30 minutes and the rounds hold.
		s.shotBudget().Answer(0, 1)
		log.Printf("snort: edit of job %s: no address gave a picture, asked for them again", budget.Tag(jobID(t, i)))
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "None of these addresses gave a picture. The creations are fine and paid for: do not generate again. Call creative_get_flow_run_status once more and POST this again with the addresses copied exactly, whole, query string included."})
		return
	}
	s.shotBudget().Answer(1, 0)
	n := s.runCuts(tid, i, files, true)
	writeJSONResp(w, http.StatusOK, map[string]any{"ok": "check next", "creations": n})
}

// cutMaxSide: the longest side a cut-out keeps for the headshots.
const cutMaxSide = 1400

// fitWithin shrinks f so its longest side is at most max (never enlarges).
func fitWithin(f *fimg, max int) *fimg {
	if f.W <= max && f.H <= max {
		return f
	}
	k := float64(max) / float64(f.W)
	if f.H > f.W {
		k = float64(max) / float64(f.H)
	}
	return f.resize(int(float64(f.W)*k+0.5), int(float64(f.H)*k+0.5))
}

// finishCuts cleans each cut-out's edge, makes its headshot for the check
// and moves the job on: to the check, or a failed try. It returns how many
// creations are usable.
//
// This is the in-process way, kept as the reference the picture worker's
// output is compared with (picwork_test.go). The server itself goes through
// runCuts (cutout.go), where the worker does the picture work.
func (s *Server) finishCuts(tid string, i int, cuts []*fimg, smooth bool) int {
	dir := s.talkDir(tid)
	n, short := 0, 0
	for k, cut := range cuts {
		// The card is 1000 px: a 4-megapixel cut-out only costs memory, and
		// this server has 1 GB (two at full size restarted it, 2026-12-01).
		cut = fitWithin(cut, cutMaxSide)
		cuts[k] = nil
		if b := cut.alphaBox(0.5); b.Empty() || b.Dx() > cut.W*99/100 && b.Dy() > cut.H*99/100 {
			continue // no see-through background: not a cut-out
		}
		defringeWith(cut, smooth)
		var buf bytes.Buffer
		png.Encode(&buf, cut.toNRGBA())
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("c-%d-%d.png", i, n)), buf.Bytes(), 0o600)
		if c, err := s.circleOf("sreday"); err == nil {
			hs, ok := composeHeadshot(c, []*fimg{cut})
			if ok && lastShort {
				short++
				continue // the torso ends above the circle's bottom: not usable
			}
			if ok {
				var b2 bytes.Buffer
				png.Encode(&b2, hs)
				os.WriteFile(filepath.Join(dir, fmt.Sprintf("hs-%d-%d.png", i, n)), b2.Bytes(), 0o600)
				writeEdgeCrops(filepath.Join(dir, fmt.Sprintf("crop-%d-%d.png", i, n)), cut)
			}
		}
		n++
	}
	return s.cutsDone(tid, i, n, short)
}

// cutsDone moves a job on after its cut-outs were worked on: n usable
// creations go to the check, none is a failed try.
func (s *Server) cutsDone(tid string, i, n, short int) int {
	if n == 0 {
		why := "No usable cut-out came back from the photo edit."
		if short > 0 {
			why = "The torso in the edit is too short: the circle shows under the person."
		}
		s.shotFailed(tid, i, why)
		return 0
	}
	s.sp.mu.Lock()
	if t := s.talkByID(tid); t != nil && i < len(t.Shots) {
		j := &t.Shots[i]
		if j.State == "raw" || j.State == "picked" {
			s.sp.mu.Unlock()
			return n // settled meanwhile (another card's cut-out of the same person)
		}
		j.State, j.Creations, j.Cutting, j.Backdrops, j.Fallback = jobChecking, n, time.Time{}, 0, nil
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	go s.kickSpeakers()
	return n
}

// writeEdgeCrops saves the cut-out's edges zoomed in (head top, both
// shoulders), on mid grey, for the check of bright lines.
func writeEdgeCrops(path string, cut *fimg) {
	sil := readSilhouette(cut)
	if !sil.ok {
		return
	}
	size := cut.W / 5
	cx := int(sil.cx)
	spots := [][2]int{{cx - size/2, sil.top - size/4}, {cx - size*2, sil.neck + size/2}, {cx + size, sil.neck + size/2}}
	out := newF(size*3*2, size*2)
	for k, sp := range spots {
		part := newF(size, size)
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				p := part.at(x, y)
				p[0], p[1], p[2], p[3] = 0.5, 0.5, 0.5, 1
				sx, sy := sp[0]+x, sp[1]+y
				if sx >= 0 && sy >= 0 && sx < cut.W && sy < cut.H {
					q := cut.at(sx, sy)
					for c := 0; c < 3; c++ {
						p[c] = p[c]*(1-q[3]) + q[c]*q[3]
					}
				}
			}
		}
		over(out, part.resize(size*2, size*2), k*size*2, 0)
	}
	var buf bytes.Buffer
	png.Encode(&buf, out.toNRGBA())
	os.WriteFile(path, buf.Bytes(), 0o600)
}

func shortText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// shotFailed counts a failed try: one more pair, then Needs you.
func (s *Server) shotFailed(talkID string, i int, why string) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t := s.talkByID(talkID)
	if t == nil || i >= len(t.Shots) {
		return
	}
	j := &t.Shots[i]
	if j.State == "raw" || j.State == "picked" {
		return // settled meanwhile (another card's cut-out of the same person)
	}
	j.Tries++
	j.Reasons = why
	if j.Tries >= maxTries {
		j.State = "needs"
	} else {
		j.State = jobQueued
		j.Cutting, j.Backdrops, j.Fallback, j.Again = time.Time{}, 0, nil, false // the old pair's run says nothing about the next
	}
	s.saveSpeakersLocked()
	go s.kickSpeakers()
}

// handleShotVerdict: the routine's pick (0 or 1) and its reasons, or -1.
func (s *Server) handleShotVerdict(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pick       int    `json:"pick"`
		Reasons    string `json:"reasons"`
		NotAPerson bool   `json:"not_a_person"` // the original is no photo of a person
		TooSmall   bool   `json:"too_small"`    // the face in the original is too small to keep the likeness
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req) != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	s.sp.mu.Lock()
	t, i, ok := s.jobOf(r.PathValue("job"))
	if !ok {
		s.sp.mu.Unlock()
		writeJSONResp(w, http.StatusNotFound, map[string]string{"error": "no such job"})
		return
	}
	// Two runs may hold the same check: the first answer counts. A pick is
	// still welcome while the card waits for Marek.
	good := !req.NotAPerson && !req.TooSmall && req.Pick >= 0
	if st := t.Shots[i].State; st != jobChecking && !(good && st == "needs") {
		s.sp.mu.Unlock()
		writeJSONResp(w, http.StatusConflict, map[string]string{"error": "This check has its answer already. Go on with the next job."})
		return
	}
	tid, name, brand := t.ID, strings.TrimSpace(t.People[i].Name), t.Brand
	s.shotBudget().Answer(1, 0)
	creations := t.Shots[i].Creations
	if req.NotAPerson || req.TooSmall {
		t.Shots[i].State = "needs"
		t.Shots[i].Reasons = shortText(req.Reasons, 400)
		if req.NotAPerson {
			t.Shots[i].Reasons = "The photo does not show the speaker (" + t.Shots[i].Reasons + "). Ask for a real photo."
		} else {
			t.Shots[i].Reasons = "The face in the photo is too small to keep the likeness. Ask for a closer photo."
		}
		s.saveSpeakersLocked()
		s.sp.mu.Unlock()
		s.kickSpeakers()
		writeJSONResp(w, http.StatusOK, map[string]string{"ok": "needs you"})
		return
	}
	s.sp.mu.Unlock()
	if req.Pick < 0 || req.Pick >= creations {
		s.shotFailed(tid, i, shortText(req.Reasons, 400))
		writeJSONResp(w, http.StatusOK, map[string]string{"ok": "another pair"})
		return
	}
	if err := s.usePick(tid, i, req.Pick, name, brand); err != nil {
		// Counted as a try: left in "checking", the job was handed out and
		// fired for again every few minutes with no end.
		s.shotFailed(tid, i, shortText("The pick could not be used: "+err.Error(), 400))
		writeJSONResp(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.sp.mu.Lock()
	if t := s.talkByID(tid); t != nil {
		t.Shots[i].Reasons = shortText(req.Reasons, 400)
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "picked"})
}

// usePick makes creation n the person's raw cut-out, saves it (and the
// other one) to the private Drive store and lets the talk go on.
func (s *Server) usePick(talkID string, i, n int, name, brand string) error {
	s.sp.mu.Lock()
	if t := s.talkByID(talkID); t != nil && i < len(t.Shots) && t.Shots[i].State == "raw" {
		s.sp.mu.Unlock()
		return nil // settled meanwhile (another card's cut-out of the same person)
	}
	s.sp.mu.Unlock()
	dir := s.talkDir(talkID)
	data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("c-%d-%d.png", i, n)))
	if err != nil {
		return fmt.Errorf("the creation is gone")
	}
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("raw-%d.png", i)), data, 0o600)
	// A lineup card's cut-out stays here: it goes to the store when its
	// talk is on the website, and with the purge when it never is.
	if s.sp.raw != nil && s.sp.raw.RawReady() == "" && !strings.HasPrefix(talkID, testPrefix) && !isPool(talkID) {
		if err := s.sp.raw.SaveRaw(brand, name, data); err != nil {
			log.Printf("snort: raw store: saving failed")
		}
		if alt, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("c-%d-%d.png", i, 1-n))); err == nil && n <= 1 {
			s.sp.raw.SaveRaw(brand, name+" (alt)", alt)
		}
	}
	s.sp.mu.Lock()
	if t := s.talkByID(talkID); t != nil && i < len(t.Shots) {
		if t.Shots[i].State == jobChecking {
			s.noteRunLocked(&t.Shots[i])
		}
		t.Shots[i].State, t.Shots[i].Pick = "picked", n
		backFromNeeds(t)
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	s.kickSpeakers()
	return nil
}

// fireRoutineIfNeeded starts the routine when an edit or a check waits:
// four minutes apart, not while the routine is fetching, within the day's
// budget (maxShotStarts) and not while the routine API's last refusal holds.
// A job the routine was started for maxJobFires times without a result
// (a run that starts but can't finish: a missing connector, a limit reached
// mid-run) stops there, instead of being fired for every four minutes for
// as long as it sits in "checking".
func (s *Server) fireRoutineIfNeeded() {
	s.sp.mu.Lock()
	now := s.now()
	rs := s.sp.st.Routine
	if now.Sub(rs.LastFire) < fireGapShot || now.Sub(rs.LastFetch) < 2*time.Minute || rs.Trigger == "" || rs.FireToken == "" {
		s.sp.mu.Unlock()
		return
	}
	bud := s.shotBudget()
	var fires []string
	stopped := false
	day := bud.Snapshot(maxShotStarts).Today.Starts
	for _, t := range s.shotTalksLocked() {
		if isPool(t.ID) && len(fires) == 0 && day >= poolStarts {
			continue // the rest of the day's starts are for the speaker cards
		}
		if inHeadshot(t) {
			for i := range t.Shots {
				j := &t.Shots[i]
				// A run that died mid-edit leaves its job "editing": after
				// 30 minutes it is handed out again, so it counts as waiting.
				if j.State == jobQueued || j.State == jobChecking || s.deadEdit(j) {
					s.freshJobLocked(jobID(t, i), j)
					_, _, fire := jobKeys(jobID(t, i))
					if !bud.AllowTotal(fire, maxJobFires) {
						s.stopJobLocked(jobID(t, i), j, whyFires)
						stopped = true
						continue
					}
					fires = append(fires, fire)
				}
			}
		}
	}
	waiting := len(fires)
	if stopped {
		s.saveSpeakersLocked()
		s.kickSpeakers() // the cards say so
	}
	if waiting == 0 || !bud.Start(now, maxShotStarts, "") {
		s.sp.mu.Unlock()
		return // (past the day's budget the jobs wait: for the routine's own run, or tomorrow)
	}
	s.sp.st.Routine.LastFire = now
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	status, err := fireRoutine(rs.Trigger, rs.FireToken, fmt.Sprintf("%d headshot job(s) wait in Snort. Work the queue now, exactly as your prompt says.", waiting))
	bud.Result(status)
	if err == nil {
		bud.Record(fires...) // a start that was refused is not held against the jobs
	}
	s.sp.mu.Lock()
	if err != nil {
		log.Printf("snort: starting the headshot routine for %d job(s) failed (status %d)", waiting, status)
		s.sp.st.Routine.Problem = "Couldn't start the headshot routine: " + err.Error()
	} else {
		s.sp.st.Routine.Problem = ""
	}
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
}

// fireRoutine starts the routine; status is what the API answered (0 when it
// couldn't be reached).
func fireRoutine(id, token, text string) (status int, err error) {
	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf(routineFireURL, id), bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "experimental-cc-routine-2026-04-01")
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.StatusCode, nil
	case http.StatusUnauthorized:
		return resp.StatusCode, fmt.Errorf("the routine's token is wrong or was regenerated")
	case http.StatusTooManyRequests:
		return resp.StatusCode, fmt.Errorf("Claude's hourly limit for routines is reached")
	}
	return resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)
}
