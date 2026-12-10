package pages

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func liveServer(t *testing.T) (*httptest.Server, string, string, context.CancelFunc) {
	t.Helper()
	dir := t.TempDir()
	const secret = "abc123xyz0"
	os.MkdirAll(filepath.Join(dir, secret), 0o755)
	os.WriteFile(filepath.Join(dir, secret, "index.html"), []byte("<!DOCTYPE html><p>hello</p>"), 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	l := NewLive(ctx, dir)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p/{secret}/live", l.Get)
	mux.HandleFunc("POST /p/{secret}/live", l.Post)
	mux.HandleFunc("GET /p/{secret}/live/events", l.Events)
	mux.HandleFunc("GET /p/{secret}/{file...}", Handler(dir))
	mux.HandleFunc("GET /p/{secret}", Redirect)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { cancel(); srv.Close() })
	return srv, srv.URL + "/p/" + secret, dir, cancel
}

func livePost(t *testing.T, url, body string) (int, liveState) {
	t.Helper()
	res, err := http.Post(url+"/live", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var st liveState
	json.NewDecoder(res.Body).Decode(&st)
	return res.StatusCode, st
}

func TestLiveMerge(t *testing.T) {
	srv, url, dir, _ := liveServer(t)

	code, st := livePost(t, url, `{"set":{"a":{"yes":true},"b":1}}`)
	if code != 200 || st.V != 1 || len(st.Data) != 2 {
		t.Fatalf("first change: %d %+v", code, st)
	}
	// somebody else changes another key: both stay
	_, st = livePost(t, url, `{"set":{"c":"x"}}`)
	if st.V != 2 || len(st.Data) != 3 || string(st.Data["a"]) != `{"yes":true}` {
		t.Fatalf("merge: %+v", st)
	}
	// the same value again changes nothing
	if _, st = livePost(t, url, `{"set":{"c":"x"}}`); st.V != 2 {
		t.Fatalf("no-op raised the version: %+v", st)
	}
	// keep: existing keys stay, new ones are added
	_, st = livePost(t, url, `{"keep":true,"set":{"a":0,"d":4}}`)
	if st.V != 3 || string(st.Data["a"]) != `{"yes":true}` || string(st.Data["d"]) != "4" {
		t.Fatalf("keep: %+v", st)
	}
	_, st = livePost(t, url, `{"del":["b","nothere"]}`)
	if st.V != 4 || len(st.Data) != 3 {
		t.Fatalf("del: %+v", st)
	}

	// a later visitor reads the same notes
	res, _ := http.Get(url + "/live")
	var got liveState
	json.NewDecoder(res.Body).Decode(&got)
	res.Body.Close()
	if got.V != 4 || len(got.Data) != 3 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("get: %+v", got)
	}

	_, st = livePost(t, url, `{"clear":true}`)
	if st.V != 5 || len(st.Data) != 0 {
		t.Fatalf("clear: %+v", st)
	}
	// every change is in the log, and neither file can be fetched
	log, _ := os.ReadFile(filepath.Join(dir, "abc123xyz0", liveLog))
	if n := strings.Count(string(log), "\n"); n != 5 {
		t.Errorf("log has %d lines, want 5", n)
	}
	for _, f := range []string{liveFile, liveLog} {
		res, _ := http.Get(url + "/" + f)
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("%s is served: %d", f, res.StatusCode)
		}
	}
	// the page itself still answers
	res, _ = http.Get(url + "/")
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Errorf("page: %d", res.StatusCode)
	}
	_ = srv
}

func TestLiveRefuses(t *testing.T) {
	srv, url, _, _ := liveServer(t)
	for body, want := range map[string]int{
		`not json`:       400,
		`{"set":{"":1}}`: 400,
		`{"set":{"` + strings.Repeat("k", 65) + `":1}}`:      400,
		`{"set":{"a":"` + strings.Repeat("v", 3000) + `"}}`:  400,
		`{"set":{"a":"` + strings.Repeat("v", 70000) + `"}}`: 413,
	} {
		if code, _ := livePost(t, url, body); code != want {
			t.Errorf("%.30s: got %d, want %d", body, code, want)
		}
	}
	// unknown page, wrong secret: a plain 404 on all three
	for _, p := range []string{"/p/wrongsecre/live", "/p/wrongsecre/live/events", "/p/short/live"} {
		res, _ := http.Get(srv.URL + p)
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("GET %s: %d", p, res.StatusCode)
		}
	}
	res, _ := http.Post(srv.URL+"/p/wrongsecre/live", "application/json", strings.NewReader(`{"set":{"a":1}}`))
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("POST to an unknown page: %d", res.StatusCode)
	}
}

// One browser changes something; another, already open, hears about it.
func TestLiveEvents(t *testing.T) {
	_, url, _, cancel := liveServer(t)
	livePost(t, url, `{"set":{"a":1}}`)

	res, err := http.Get(url + "/live/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if s, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				lines <- s
			}
		}
		close(lines)
	}()
	next := func() liveState {
		t.Helper()
		select {
		case s, ok := <-lines:
			if !ok {
				t.Fatal("stream ended")
			}
			var st liveState
			if err := json.Unmarshal([]byte(s), &st); err != nil {
				t.Fatalf("bad event %q", s)
			}
			return st
		case <-time.After(3 * time.Second):
			t.Fatal("no event")
		}
		return liveState{}
	}
	if st := next(); st.V != 1 {
		t.Fatalf("first event: %+v", st)
	}
	livePost(t, url, `{"set":{"b":2}}`)
	if st := next(); st.V != 2 || string(st.Data["b"]) != "2" {
		t.Fatalf("second event: %+v", st)
	}
	// the server stopping ends the stream
	cancel()
	select {
	case _, ok := <-lines:
		if ok {
			t.Fatal("an event after the stop")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream stayed open after the stop")
	}
	io.Copy(io.Discard, res.Body)
}

// every page load and every change is noted with a browser tag that stays the
// same for one browser, and the visits log is never served
func TestVisitsLog(t *testing.T) {
	_, url, dir, _ := liveServer(t)
	res, err := http.Get(url + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	var tag string
	for _, c := range res.Cookies() {
		if c.Name == visitCookie {
			tag = c.Value
			if c.Path != "/p/abc123xyz0/" || !c.HttpOnly {
				t.Errorf("cookie: %+v", c)
			}
		}
	}
	if !validTag(tag) {
		t.Fatalf("no browser tag: %q", tag)
	}
	req, _ := http.NewRequest("POST", url+"/live", strings.NewReader(`{"set":{"a":1}}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: visitCookie, Value: tag})
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	// files other than the page itself are not visits
	res, _ = http.Get(url + "/live")
	res.Body.Close()

	b, _ := os.ReadFile(filepath.Join(dir, "abc123xyz0", visitsLog))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("visits log has %d lines, want 2:\n%s", len(lines), b)
	}
	for i, want := range []string{"open", "change"} {
		var l struct{ What, Who, IP string }
		json.Unmarshal([]byte(lines[i]), &l)
		if l.What != want || l.Who != tag || l.IP == "" {
			t.Errorf("line %d: %s", i, lines[i])
		}
	}
	res, _ = http.Get(url + "/" + visitsLog)
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("visits log is served: %d", res.StatusCode)
	}
}
