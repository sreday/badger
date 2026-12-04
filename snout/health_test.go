package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sreday/badger/web"
)

func healthServer(t *testing.T) *Server {
	t.Helper()
	srv, err := newServer(Config{DataDir: t.TempDir(), LumaAPIKey: "test-key", AdminPassword: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func getHealth(t *testing.T, srv *Server) (int, health, time.Duration) {
	t.Helper()
	rec := httptest.NewRecorder()
	start := time.Now()
	srv.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil)) // no login
	var h health
	if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
		t.Fatalf("answer is not JSON: %v: %s", err, rec.Body)
	}
	return rec.Code, h, time.Since(start)
}

func TestHealthzAllFree(t *testing.T) {
	code, h, took := getHealth(t, healthServer(t))
	if code != 200 || !h.OK || len(h.Stuck) != 0 {
		t.Fatalf("healthy server: %d %+v", code, h)
	}
	for _, tool := range []string{"snout", "sniff", "snoop", "snap", "snitch", "snore", "snort"} {
		if !h.Tools[tool].OK {
			t.Errorf("%s not reported ok: %+v", tool, h.Tools)
		}
	}
	if h.Version != version {
		t.Errorf("version = %q", h.Version)
	}
	if took > time.Second {
		t.Errorf("a healthy answer took %s", took)
	}
}

// The 2026-11-27 hang: a lock that is never given back. / and /robots.txt
// kept answering; /healthz must say 503 and name the tool, in about 2 s.
func TestHealthzHeldLockIs503(t *testing.T) {
	srv := healthServer(t)
	srv.store.mu.Lock()
	defer srv.store.mu.Unlock()
	code, h, took := getHealth(t, srv)
	if code != http.StatusServiceUnavailable || h.OK {
		t.Fatalf("held lock: %d %+v", code, h)
	}
	if len(h.Stuck) != 1 || h.Stuck[0] != "snout" || h.Tools["snout"].OK {
		t.Errorf("stuck = %v, tools = %+v", h.Stuck, h.Tools)
	}
	if !h.Tools["snap"].OK || !h.Tools["snoop"].OK {
		t.Errorf("the other tools must still read ok: %+v", h.Tools)
	}
	if took < healthLimit-200*time.Millisecond || took > healthLimit+time.Second {
		t.Errorf("answered after %s, want about %s", took, healthLimit)
	}
}

func TestHeartbeatFields(t *testing.T) {
	var got atomic.Value
	hb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.URL.Query())
	}))
	defer hb.Close()
	srv := healthServer(t)
	if code := srv.beat(hb.Client(), hb.URL+"/beat?key=abc", time.Now().Add(-90*time.Second)); code != 200 {
		t.Fatalf("beat answered %d", code)
	}
	q := got.Load().(url.Values)
	if q.Get("beat") != "1" || q.Get("ok") != "1" || q.Get("v") != version || q.Get("key") != "abc" || q.Has("stuck") {
		t.Errorf("fields = %v", q)
	}
	if up := q.Get("up"); up != "90" && up != "91" {
		t.Errorf("up = %q", up)
	}
	if len(q) != 5 {
		t.Errorf("only beat, v, ok, up (and the address's own key) may be sent, got %v", q)
	}

	u, err := heartbeatURL("https://example.com/x", health{Version: "v1", Stuck: []string{"snap", "snoop"}}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/x?beat=1&ok=0&stuck=snap%2Csnoop&up=60&v=v1"; u != want {
		t.Errorf("not ok beat = %s, want %s", u, want)
	}
	if _, err := heartbeatURL("not a url", health{}, 0); err == nil {
		t.Error("a broken address must be refused")
	}
}

func TestHeartbeatLoopBeatsAndStops(t *testing.T) {
	var beats atomic.Int32
	hb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { beats.Add(1) }))
	defer hb.Close()
	srv, life := healthServer(t), web.NewLife()
	done := make(chan struct{})
	go func() { srv.heartbeat(life, hb.URL, time.Millisecond, 20*time.Millisecond); close(done) }()
	for end := time.Now().Add(3 * time.Second); beats.Load() < 2 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if beats.Load() < 2 {
		t.Fatal("no heartbeats arrived")
	}
	life.Stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the heartbeat loop ignored the stop")
	}
	// Off without an address: returns at once.
	srv.heartbeat(web.NewLife(), "", time.Hour, time.Hour)
}

// A restart must not cut work off: a request and a background step in
// flight both finish, and nothing new starts once the stop was asked for.
func TestServeStopsGently(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	life := web.NewLife()
	inRequest, release := make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(inRequest)
		<-release
		io.WriteString(w, "whole answer")
	})
	stop, served := make(chan struct{}), make(chan error, 1)
	go func() { served <- serve(life, ln, mux, stop, 5*time.Second, 5*time.Second) }()

	answer := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			answer <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-inRequest

	if !life.JobStart("test: step") {
		t.Fatal("a job must start before the stop")
	}
	var jobFinished atomic.Bool
	go func() {
		time.Sleep(200 * time.Millisecond)
		jobFinished.Store(true)
		life.JobDone("test: step")
	}()

	close(stop) // SIGTERM
	<-life.Context().Done()
	if life.JobStart("test: late") {
		t.Fatal("a new job started after the stop was asked for")
	}
	select {
	case err := <-served:
		t.Fatalf("serve returned (%v) with a request still open", err)
	case <-time.After(400 * time.Millisecond):
	}
	if !jobFinished.Load() {
		t.Fatal("the job in flight was not waited for")
	}
	close(release)
	if got := <-answer; got != "whole answer" {
		t.Fatalf("the request in flight got %q", got)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("clean stop returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve did not return after the last request finished")
	}
	if _, err := http.Get("http://" + ln.Addr().String() + "/slow"); err == nil {
		t.Fatal("the door is still open after the stop")
	}
}

// A request that never ends does not hold a restart for ever.
func TestServeGivesUpOnAStuckRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	inRequest, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	mux := http.NewServeMux()
	mux.HandleFunc("/stuck", func(w http.ResponseWriter, r *http.Request) { close(inRequest); <-release })
	stop, served := make(chan struct{}), make(chan error, 1)
	go func() { served <- serve(web.NewLife(), ln, mux, stop, 50*time.Millisecond, 100*time.Millisecond) }()
	go http.Get("http://" + ln.Addr().String() + "/stuck")
	<-inRequest
	close(stop)
	select {
	case <-served:
	case <-time.After(3 * time.Second):
		t.Fatal("serve waited past its limits")
	}
}

// A step that does not end in time is named in the stop log (tool and step),
// so the journal says what held a restart.
func TestServeNamesTheStepItCutsOff(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	life := web.NewLife()
	life.JobStart("snore: due jobs") // never done
	stop := make(chan struct{})
	close(stop)
	if err := serve(life, ln, http.NewServeMux(), stop, 50*time.Millisecond, time.Second); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"waiting for: snore: due jobs", "not waiting longer: snore: due jobs", "cut off: snore: due jobs"} {
		if !strings.Contains(out, want) {
			t.Errorf("stop log lacks %q:\n%s", want, out)
		}
	}
}
