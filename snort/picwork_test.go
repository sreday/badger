package snort

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/pkg/picjob"
)

// pictureCard: a world with one card in its headshot step and a picture
// job waiting for cut-outs.
func pictureCard(t *testing.T, id string) *Server {
	t.Helper()
	s, _, _, _, _, _ := speakerWorld(t)
	s.sp.mu.Lock()
	s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: id, State: tWorking, Step: "headshot",
		People: []person{{Name: "Jane Doe"}}, Shots: []shotJob{{State: jobEditing, Pick: -1}}})
	s.sp.mu.Unlock()
	os.MkdirAll(s.talkDir(id), 0o700)
	return s
}

func cardOf(s *Server, id string) talk {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	return *s.talkByID(id)
}

func sameFile(t *testing.T, what, a, b string) {
	t.Helper()
	x, err1 := os.ReadFile(a)
	y, err2 := os.ReadFile(b)
	if err1 != nil || err2 != nil {
		t.Errorf("%s: missing (%v, %v)", what, err1, err2)
		return
	}
	if !bytes.Equal(x, y) {
		t.Errorf("%s: the worker's file differs from the in-process one (%d vs %d bytes)", what, len(x), len(y))
	}
}

// What the picture worker makes is, byte for byte, what the in-process code
// made: the cleaned cut-outs, the headshots for the check, the edge crops,
// the sites' headshots (solo and duo) and a recoloured headshot.
func TestWorkerMakesTheSameFilesAsInProcess(t *testing.T) {
	old, now := pictureCard(t, "c1"), pictureCard(t, "c1")
	// Two invented cut-outs: one larger than cutMaxSide (shrunk while it is
	// read), one smaller.
	cuts := [][]byte{pngBytes(t, testPerson(1140, 1520)), pngBytes(t, testPerson(600, 800))}
	var files []string
	for k, data := range cuts {
		p := filepath.Join(now.talkDir("c1"), fmt.Sprintf("in-%d.png", k))
		os.WriteFile(p, data, 0o600)
		files = append(files, p)
	}
	for _, smooth := range []bool{true} { // the fallback's way: every clean-up step runs
		var inProcess []*fimg // as the server made them before: decoded whole, turned into floats, shrunk
		for _, data := range cuts {
			img, err := decodeImage(data)
			if err != nil {
				t.Fatal(err)
			}
			inProcess = append(inProcess, fitWithin(toF(img), cutMaxSide))
		}
		if n := old.finishCuts("c1", 0, inProcess, smooth); n != 2 {
			t.Fatalf("in process: %d creations", n)
		}
		if n := now.runCuts("c1", 0, files, smooth); n != 2 {
			t.Fatalf("worker: %d creations (%s)", n, cardOf(now, "c1").Note)
		}
		for n := 0; n < 2; n++ {
			for _, f := range []string{"c-0-%d.png", "hs-0-%d.png", "crop-0-%d.png"} {
				name := fmt.Sprintf(f, n)
				sameFile(t, fmt.Sprintf("%s (smooth %v)", name, smooth), filepath.Join(now.talkDir("c1"), name), filepath.Join(old.talkDir("c1"), name))
			}
		}
	}
	if j := cardOf(now, "c1").Shots[0]; j.State != jobChecking || j.Creations != 2 {
		t.Fatalf("the job did not go on to the check: %+v", j)
	}

	// The sites' headshots from raw cut-outs, solo and duo.
	raws := []string{filepath.Join(old.talkDir("c1"), "c-0-0.png"), filepath.Join(old.talkDir("c1"), "c-0-1.png")}
	for _, people := range [][]string{raws[:1], raws} {
		var in []*fimg
		for _, p := range people {
			data, _ := os.ReadFile(p)
			img, err := decodeImage(data)
			if err != nil {
				t.Fatal(err)
			}
			in = append(in, toF(img))
		}
		brands := headshotSites
		if len(people) == 2 {
			brands = brands[:1]
		}
		tk := cardOf(now, "c1")
		var made map[string][]byte
		var err error
		now.heavy("c1", func() { made, _, err = now.composeAll(&tk, brands, people) })
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range brands {
			c, _ := old.circleOf(b)
			img, ok := composeHeadshot(c, in)
			if !ok {
				t.Fatal("in process: outline not read")
			}
			var want bytes.Buffer
			png.Encode(&want, img)
			if !bytes.Equal(made[b], want.Bytes()) {
				t.Errorf("%s headshot of %d: the worker's differs from the in-process one", b, len(people))
			}
		}
	}

	// A headshot on file, moved from the SREday circle to the others.
	dir := now.talkDir("c1")
	onFile := filepath.Join(old.talkDir("c1"), "hs-0-0.png")
	args := recolourArgs{Src: onFile}
	args.From, _ = now.circleFile("sreday")
	for _, b := range []string{"llmday", "platformday"} {
		c, _ := now.circleFile(b)
		args.To = append(args.To, brandFile{Circle: c, Out: filepath.Join(dir, "re-"+b+".png")})
	}
	if err := now.pic("", "snort.recolour", args, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(onFile)
	src, _ := decodeImage(data)
	fc, _ := old.circleOf("sreday")
	for k, b := range []string{"llmday", "platformday"} {
		tc, _ := old.circleOf(b)
		var want bytes.Buffer
		png.Encode(&want, recolour(src, fc, tc))
		got, _ := os.ReadFile(args.To[k].Out)
		if !bytes.Equal(got, want.Bytes()) {
			t.Errorf("recoloured for %s: the worker's differs from the in-process one", b)
		}
	}
}

// The incident's load: two 4-megapixel cut-outs in one job. The worker must
// finish inside its 300 MB (its own watchdog stops it otherwise), and its
// peak memory, as the system counted it, is checked here too.
func TestWorkerDoesTwoFourMegapixelCutoutsUnder300MB(t *testing.T) {
	s := pictureCard(t, "c1")
	var files []string
	for k := 0; k < 2; k++ {
		p := filepath.Join(s.talkDir("c1"), fmt.Sprintf("big-%d.png", k))
		os.WriteFile(p, pngBytes(t, testPerson(2000, 2000+k*40)), 0o600) // 4.0 and 4.1 megapixels
		files = append(files, p)
	}
	if s.pics().Limit != 0 || picjob.DefaultLimit != 300<<20 {
		t.Fatal("the worker's allowance is not the 300 MB this test is about")
	}
	if n := s.runCuts("c1", 0, files, true); n != 2 {
		t.Fatalf("%d creations: %s", n, cardOf(s, "c1").Note)
	}
	peak := s.pics().Peak()
	t.Logf("picture worker peak memory: %d MB", peak>>20)
	if peak == 0 {
		t.Skip("this system does not report a child's peak memory")
	}
	if peak >= 300<<20 {
		t.Fatalf("the worker's peak memory was %d MB: over its 300 MB", peak>>20)
	}
	if peak < 20<<20 {
		t.Fatalf("a peak of %d MB cannot be the picture work: the measurement is off", peak>>20)
	}
}

// A worker killed in the middle of a job: the job is failed with a plain
// reason and written down, the server goes on answering, and nothing runs
// it again by itself: not the next round of steps, not a restart. After the
// wait it gets one more try; a second failure parks the card for good.
func TestKilledWorkerFailsTheJobAndIsNotRunAgain(t *testing.T) {
	s := pictureCard(t, "c1")
	clock := s.now()
	s.now = func() time.Time { return clock }
	p := filepath.Join(s.talkDir("c1"), "in.png")
	os.WriteFile(p, pngBytes(t, testPerson(900, 1200)), 0o600)
	s.pics().OnStart = func(w *os.Process) { w.Kill() }

	if n := s.runCuts("c1", 0, []string{p}, false); n != 0 {
		t.Fatal("a killed worker made creations")
	}
	tk := cardOf(s, "c1")
	if tk.State != tWorking || !strings.Contains(tk.Note, "killed") || !strings.Contains(tk.Note, "One more try") {
		t.Fatalf("after the first kill: %s %q", tk.State, tk.Note)
	}
	if j := tk.Shots[0]; j.State != jobEditing || j.Tries != 0 {
		t.Fatalf("the photo job was touched: %+v", j)
	}
	var marks map[string]picjob.Mark
	data, _ := os.ReadFile(filepath.Join(s.dir, "pictures", "marks.json"))
	if json.Unmarshal(data, &marks) != nil || marks["c1"].Crashes != 1 || marks["c1"].Running {
		t.Fatalf("the failure is not on disk: %s", data)
	}
	// The server answers.
	if rec := do(t, s.Handler(), "GET", "/api/speakers", nil, "", true); rec.Code != 200 {
		t.Fatalf("the server does not answer: %d", rec.Code)
	}
	// Nothing runs it again by itself.
	s.runSteps()
	s.runCuts("c1", 0, []string{p}, false)
	if s.pics().Runs() != 1 {
		t.Fatalf("the job ran again by itself: %d runs", s.pics().Runs())
	}
	// Not after a restart either (the 21-second re-run of 2026-12-01).
	again, err := New(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	again.now, again.gh = s.now, s.gh
	again.loadSpeakers()
	again.runCuts("c1", 0, []string{p}, false)
	if again.pics().Runs() != 0 {
		t.Fatal("the job ran right after a restart")
	}

	// The wait is over: one more try. It is killed again: parked.
	clock = clock.Add(11 * time.Minute)
	s.runCuts("c1", 0, []string{p}, false)
	tk = cardOf(s, "c1")
	if s.pics().Runs() != 2 || tk.State != tNeeds || !strings.Contains(tk.Note, "Parked") {
		t.Fatalf("after the second kill: %d runs, %s %q", s.pics().Runs(), tk.State, tk.Note)
	}
	// The transitions log has the park, with its reason code.
	if log, _ := os.ReadFile(s.transitionsPath()); !strings.Contains(string(log), `"to":"needs:headshot","reason":"picture-work-crashed-twice"`) {
		t.Fatalf("the park is not in the transitions log with its reason: %s", log)
	}
	clock = clock.Add(24 * time.Hour)
	s.runSteps()
	s.runCuts("c1", 0, []string{p}, false)
	if s.pics().Runs() != 2 {
		t.Fatalf("a parked job ran again: %d runs", s.pics().Runs())
	}

	// Somebody presses Retry: a fresh start, and this time the worker lives.
	s.pics().OnStart = nil
	s.sp.mu.Lock()
	s.talkByID("c1").State = tWorking // what Retry does to a card that needs Marek
	s.sp.mu.Unlock()
	if n := s.runCuts("c1", 0, []string{p}, false); n != 1 {
		t.Fatalf("after Retry: %d creations, %q", n, cardOf(s, "c1").Note)
	}
	if m := s.pics().Mark("c1"); m.Crashes != 0 {
		t.Fatalf("the failures were not forgotten after a good run: %+v", m)
	}
}

// A job the server itself stopped inside (the box froze, 2026-12-01) is not
// picked up when the server starts: it waits, and it counts as a failure.
func TestJobTheServerDiedInWaitsAfterTheStart(t *testing.T) {
	s := pictureCard(t, "c1")
	p := filepath.Join(s.talkDir("c1"), "in.png")
	os.WriteFile(p, pngBytes(t, testPerson(900, 1200)), 0o600)
	os.MkdirAll(filepath.Join(s.dir, "pictures"), 0o700)
	writeJSON(filepath.Join(s.dir, "pictures", "marks.json"), map[string]picjob.Mark{
		"c1": {Running: true, Job: filepath.Join(s.dir, "pictures", "jobs", "gone"), At: s.now()}})
	if n := s.runCuts("c1", 0, []string{p}, false); n != 0 || s.pics().Runs() != 0 {
		t.Fatal("the job ran right after the start")
	}
	if m := s.pics().Mark("c1"); m.Crashes != 1 || m.Running || s.pics().Wait("c1") < 9*time.Minute {
		t.Fatalf("mark: %+v", m)
	}
}

// The GitHub run tells Snort that it failed: the fallback cut-outs are used
// at once instead of after cutoutWait.
func TestCutoutRunFailureIsToldAtOnce(t *testing.T) {
	s := pictureCard(t, "c1")
	s.sp.mu.Lock()
	j := &s.talkByID("c1").Shots[0]
	j.Cutting, j.Backdrops = s.now(), 2
	s.sp.mu.Unlock()
	call := func(key string) int {
		req := newRequest("POST", "/api/cutouts/c1~0/failed", key)
		rec := newRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if code := call("wrong"); code != 401 {
		t.Fatalf("without the key: %d", code)
	}
	if code := call(s.cutoutKey()); code != 200 {
		t.Fatalf("failed: %d", code)
	}
	var got shotJob
	for k := 0; k < 100; k++ { // the fallback runs in the background
		got = cardOf(s, "c1").Shots[0]
		if got.Tries == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// No fallback pictures in this invented job: it counts as a failed try
	// right away, and the job no longer waits for the run.
	if !got.Cutting.IsZero() || got.Tries != 1 {
		t.Fatalf("after the run's failure: %+v", got)
	}
	if code := call(s.cutoutKey()); code != 404 {
		t.Fatalf("a job that no longer waits: %d", code)
	}
}

func newRequest(method, path, key string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	return req
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

// A picture too large for the server to decode itself is only looked at, in
// the worker: an upload's size and corners, a cut-out's see-through pixels.
func TestLargePicturesAreLookedAtInTheWorker(t *testing.T) {
	s := pictureCard(t, "c1")
	person := newF(1500, 1600) // 2.4 megapixels: over smallPixels; solid in the middle, clear around it
	for y := 200; y < 1400; y++ {
		for x := 200; x < 1300; x++ {
			p := person.at(x, y)
			p[0], p[1], p[2], p[3] = 0.6, 0.5, 0.4, 1
		}
	}
	img, err := s.decodeUpload(pngBytes(t, person))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := img.(lookedAt); !ok || img.Bounds().Dx() != 1500 || img.Bounds().Dy() != 1600 || !seeThroughCorners(img) {
		t.Fatalf("a large upload with clear corners: %T %v", img, img.Bounds())
	}
	if img, err := s.decodeUpload(pngBytes(t, onGrey(1500, 1600))); err != nil || seeThroughCorners(img) {
		t.Fatalf("a large upload without clear corners: %v", err)
	}
	if s.pics().Runs() != 2 {
		t.Fatalf("%d worker runs for two large uploads", s.pics().Runs())
	}
	if img, err := s.decodeUpload(pngBytes(t, testPerson(1000, 1000))); err != nil || s.pics().Runs() != 2 {
		t.Fatalf("a real headshot's size is decoded by the server itself: %T %v", img, err)
	}
	cut, grey := filepath.Join(s.talkDir("c1"), "cut"), filepath.Join(s.talkDir("c1"), "grey")
	os.WriteFile(cut, pngBytes(t, person), 0o600)
	os.WriteFile(grey, pngBytes(t, onGrey(1500, 1600)), 0o600)
	if !s.isCutout(cut) || s.isCutout(grey) || s.pics().Runs() != 4 {
		t.Fatalf("large cut-out check: %d runs", s.pics().Runs())
	}
}
