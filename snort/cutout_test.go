package snort

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	s.sp.mu.Lock()
	j := s.talkByID("m7").Shots[0]
	s.sp.mu.Unlock()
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
