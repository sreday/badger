package snort

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// onGrey is an invented person on a flat grey studio backdrop, as Seedream
// makes it: no see-through pixels at all.
func onGrey(w, h int) *fimg {
	p := testPerson(w, h)
	for i := 0; i < len(p.Pix); i += 4 {
		a := p.Pix[i+3]
		for c := 0; c < 3; c++ {
			p.Pix[i+c] = p.Pix[i+c]*a + 0.5*(1-a)
		}
		p.Pix[i+3] = 1
	}
	return p
}

// The grey-backdrop creations go to the GitHub run; its cut-outs come back
// and the job goes on to the check. A run that never answers falls back to
// ElevenLabs' cut-outs.
func TestCutoutRun(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m7", ThreadID: "th7", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}}
	s.intake(true)
	s.addTalks([]string{"m7"})
	s.runSteps()

	// GitHub: records the workflow dispatches.
	var mu sync.Mutex
	var dispatched []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/actions/workflows/cutout.yml/dispatches") && r.Header.Get("Authorization") != "" {
			var body struct {
				Inputs map[string]string `json:"inputs"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			dispatched = append(dispatched, body.Inputs["job"])
			mu.Unlock()
			w.WriteHeader(204)
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	oldAPI := apiURL
	apiURL = gh.URL
	defer func() { apiURL = oldAPI }()
	s.gh = &github{tokens: parseTokens("sreday=t1")}

	grey, cut := pngBytes(t, onGrey(900, 1200)), pngBytes(t, testPerson(900, 1200))
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/grey") {
			w.Write(grey)
			return
		}
		w.Write(cut)
	}))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()

	call := func(method, path, key string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, body)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	job := "m7~0"
	edit, _ := json.Marshal(map[string]any{"urls": []string{files.URL + "/c1.png", files.URL + "/c2.png"}, "backdrops": []string{files.URL + "/grey1.png", files.URL + "/grey2.png"}})
	if rec := call("POST", "/api/shots/"+job+"/edit", s.routineToken(), bytes.NewReader(edit)); rec.Code != 200 || !strings.Contains(rec.Body.String(), "cutting") {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}
	if len(dispatched) != 1 || dispatched[0] != job {
		t.Fatalf("dispatches: %v", dispatched)
	}

	key := s.cutoutKey()
	if rec := call("GET", "/api/cutouts/"+job, "", nil); rec.Code != 401 {
		t.Fatalf("no key: %d", rec.Code)
	}
	if rec := call("GET", "/api/cutouts/"+job, s.routineToken(), nil); rec.Code != 401 {
		t.Fatalf("the routine's token is not the cut-out key: %d", rec.Code)
	}
	if rec := call("GET", "/api/cutouts/"+job, key, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"count":2`) {
		t.Fatalf("info: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", "/api/cutouts/"+job+"/1", key, nil); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), grey) {
		t.Fatalf("backdrop picture: %d", rec.Code)
	}
	if rec := call("POST", "/api/cutouts/"+job+"/0", key, bytes.NewReader(grey)); rec.Code != 400 {
		t.Fatalf("a picture without see-through pixels is no cut-out: %d", rec.Code)
	}
	call("POST", "/api/cutouts/"+job+"/0", key, bytes.NewReader(cut))
	s.sp.mu.Lock()
	if st := s.talkByID("m7").Shots[0].State; st == jobChecking {
		t.Fatal("on to the check before both cut-outs are in")
	}
	s.sp.mu.Unlock()
	if rec := call("POST", "/api/cutouts/"+job+"/1", key, bytes.NewReader(cut)); rec.Code != 200 || !strings.Contains(rec.Body.String(), "check next") {
		t.Fatalf("second cut-out: %d %s", rec.Code, rec.Body.String())
	}
	// The headshots are made in the background: wait for them.
	var j shotJob
	for k := 0; k < 200; k++ {
		s.sp.mu.Lock()
		j = s.talkByID("m7").Shots[0]
		s.sp.mu.Unlock()
		if j.State == jobChecking {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if j.State != jobChecking || j.Creations != 2 || !j.Cutting.IsZero() {
		t.Fatalf("after the cut-outs: %+v", j)
	}
	if rec := call("GET", "/api/cutouts/"+job, key, nil); rec.Code != 404 {
		t.Fatalf("a finished job is closed: %d", rec.Code)
	}

	// The fallback: a run that never answers.
	s.sp.mu.Lock()
	jj := &s.talkByID("m7").Shots[0]
	jj.State, jj.Creations, jj.Cutting, jj.Backdrops = jobEditing, 0, s.now().Add(-cutoutWait-time.Minute), 2
	jj.Fallback = []string{files.URL + "/c1.png", files.URL + "/c2.png"}
	s.sp.mu.Unlock()
	s.cutoutTimeouts()
	s.sp.mu.Lock()
	j = s.talkByID("m7").Shots[0]
	s.sp.mu.Unlock()
	if j.State != jobChecking || j.Creations != 2 {
		t.Fatalf("fallback: %+v", j)
	}
}

// A dry test runs the real path and ships nothing.
func TestDryTestShipsNothing(t *testing.T) {
	s, gh, _, _, raw, _ := speakerWorld(t)
	in := filepath.Join(s.dir, "test-inbox")
	os.MkdirAll(in, 0o700)
	os.WriteFile(filepath.Join(in, "photo.jpg"), []byte("a photo"), 0o600)
	s.testInbox()
	s.runSteps()
	var id string
	s.sp.mu.Lock()
	for _, tk := range s.sp.st.Talks {
		if tk.Test {
			id = tk.ID
		}
	}
	s.sp.mu.Unlock()
	if id == "" {
		t.Fatal("no test card")
	}
	// The routine's work, done by hand: a creation, then the pick.
	s.sp.mu.Lock()
	tk := s.talkByID(id)
	if tk.Shots == nil || tk.Shots[0].State != jobQueued {
		s.sp.mu.Unlock()
		t.Fatalf("test card not queued: %+v", tk.Shots)
	}
	s.sp.mu.Unlock()
	s.finishCuts(id, 0, []*fimg{testPerson(900, 1200)}, false)
	if err := s.usePick(id, 0, 0, "Test person", "sreday"); err != nil {
		t.Fatal(err)
	}
	s.sp.mu.Lock()
	s.talkByID(id).Shots[0].State = "picked"
	s.sp.mu.Unlock()
	s.runSteps()
	s.sp.mu.Lock()
	tk = s.talkByID(id)
	state := tk.State
	s.sp.mu.Unlock()
	if state != tDone {
		t.Fatalf("state %s", state)
	}
	for _, b := range headshotSites {
		if _, err := os.Stat(filepath.Join(s.talkDir(id), "test-"+b+".png")); err != nil {
			t.Errorf("no %s test headshot", b)
		}
	}
	for repo, files := range gh.files {
		for p := range files {
			if strings.HasPrefix(p, "speakers/Test person") {
				t.Errorf("shipped to %s", repo)
			}
		}
	}
	if len(raw.saved) != 0 {
		t.Errorf("saved to the Drive store: %d", len(raw.saved))
	}
	s.addTalks([]string{id})
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if s.talkByID(id).State != tDone {
		t.Error("Add must not touch a dry test")
	}
}

// A card that waits for a pick with its grey-backdrop creations on disk,
// cut by an older clean-up, is cut again from those pictures after a start:
// once, with no new pair, and left as it was when GitHub refuses.
func TestRecutWaiting(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m7", ThreadID: "th7", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}}
	s.intake(true)
	s.addTalks([]string{"m7"})
	s.runSteps()

	refuse := true
	var dispatched []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/actions/workflows/cutout.yml/dispatches") {
			if refuse {
				w.WriteHeader(403)
				return
			}
			var body struct {
				Inputs map[string]string `json:"inputs"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			dispatched = append(dispatched, body.Inputs["job"])
			w.WriteHeader(204)
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	oldAPI := apiURL
	apiURL = gh.URL
	defer func() { apiURL = oldAPI }()
	s.gh = &github{tokens: parseTokens("sreday=t1")}

	s.sp.mu.Lock()
	tk := s.sp.st.Talks[0]
	tid := tk.ID
	dir := s.talkDir(tid)
	os.MkdirAll(dir, 0o700)
	for n := 0; n < 2; n++ {
		os.WriteFile(backdropFile(dir, 0, n), []byte("grey"), 0o600)
		os.WriteFile(cutFile(dir, 0, n), []byte("old cut"), 0o600)
	}
	tk.State, tk.Step, tk.Note = tNeeds, "headshot", "The pictures need you."
	tk.Shots[0] = shotJob{State: "needs", Tries: maxTries, Creations: 1, Pick: -1, Backdrops: 2}
	s.sp.mu.Unlock()

	s.recutWaiting() // GitHub refuses: nothing changes
	if j := s.sp.st.Talks[0].Shots[0]; j.State != "needs" || j.Recut != 0 || !j.Cutting.IsZero() || s.sp.st.Talks[0].State != tNeeds {
		t.Fatalf("a refused recut changed the card: %+v", j)
	}
	if _, err := os.Stat(cutFile(dir, 0, 0)); err != nil {
		t.Fatal("a refused recut removed the old cut-out")
	}

	refuse = false
	s.recutWaiting()
	j := s.sp.st.Talks[0].Shots[0]
	if len(dispatched) != 1 || j.State != jobEditing || j.Cutting.IsZero() || j.Recut != cleanVersion || j.Backdrops != 2 {
		t.Fatalf("recut not started: %v %+v", dispatched, j)
	}
	if s.sp.st.Talks[0].State == tNeeds {
		t.Fatal("the card still says it needs a pick while its pictures are cut again")
	}
	if _, err := os.Stat(cutFile(dir, 0, 0)); err == nil {
		t.Fatal("the old cut-out is still there: the job would count it as the new one")
	}

	// Once per clean-up version: back at needs, a second start does nothing.
	s.sp.mu.Lock()
	s.sp.st.Talks[0].State = tNeeds
	s.sp.st.Talks[0].Shots[0].State, s.sp.st.Talks[0].Shots[0].Cutting = "needs", time.Time{}
	s.sp.mu.Unlock()
	s.recutWaiting()
	if len(dispatched) != 1 {
		t.Fatalf("cut again twice: %v", dispatched)
	}
}

// The same edit result sent twice at once is taken in once: the second is
// answered at once and starts no second run.
func TestEditResultTwiceAtOnce(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m7", ThreadID: "th7", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}}
	s.intake(true)
	s.addTalks([]string{"m7"})
	s.runSteps()

	var mu sync.Mutex
	dispatches := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dispatches++
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer gh.Close()
	oldAPI := apiURL
	apiURL = gh.URL
	defer func() { apiURL = oldAPI }()
	s.gh = &github{tokens: parseTokens("sreday=t1")}

	grey := pngBytes(t, onGrey(900, 1200))
	asked, second := make(chan struct{}), make(chan struct{})
	var once sync.Once
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(asked) })
		<-second // the first result is still being fetched when the second arrives
		w.Write(grey)
	}))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()

	edit, _ := json.Marshal(map[string]any{"urls": []string{files.URL + "/c1.png"}, "backdrops": []string{files.URL + "/grey1.png", files.URL + "/grey2.png"}})
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/shots/m7~0/edit", bytes.NewReader(edit))
		req.Header.Set("Authorization", "Bearer "+s.routineToken())
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- call() }()
	<-asked
	if rec := call(); rec.Code != 200 || !strings.Contains(rec.Body.String(), "already in hand") {
		t.Fatalf("second result: %d %s", rec.Code, rec.Body.String())
	}
	close(second)
	if rec := <-first; rec.Code != 200 || !strings.Contains(rec.Body.String(), "cutting") {
		t.Fatalf("first result: %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if dispatches != 1 {
		t.Fatalf("runs started: %d", dispatches)
	}
	s.sp.mu.Lock()
	n := s.talkByID("m7").Shots[0].Backdrops
	s.sp.mu.Unlock()
	if n != 2 {
		t.Fatalf("pictures kept: %d", n)
	}
}
