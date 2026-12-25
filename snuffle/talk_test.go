package snuffle

import (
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
)

// cloudRig is a stand-in for Claude's cloud: it keeps the tickets it was started with.
type cloudRig struct {
	mu      sync.Mutex
	status  int
	tickets []string
	bad     string
	URL     string
}

func newCloud(t *testing.T, r *rig, user string) *cloudRig {
	c := &cloudRig{status: 200}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		var in struct{ Text string }
		json.NewDecoder(q.Body).Decode(&in)
		if q.Header.Get("Authorization") != "Bearer tok" || q.Header.Get("anthropic-version") == "" || q.URL.Path != "/v1/claude_code/routines/trig_1/fire" {
			c.bad = q.URL.Path
		}
		c.tickets = append(c.tickets, strings.TrimPrefix(in.Text, "snuffle ticket: "))
		w.WriteHeader(c.status)
	}))
	t.Cleanup(ts.Close)
	c.URL = ts.URL
	r.s.cfg.CloudURL = ts.URL
	b, _ := json.Marshal(cloudTask{URL: ts.URL + "/v1/claude_code/routines/trig_1/fire", Token: "tok", Key: "cloudkey"})
	os.WriteFile(filepath.Join(r.dir, "snuffle", "cloud-"+user+".json"), b, 0o600)
	return c
}

func (c *cloudRig) wait(t *testing.T, n int) string {
	t.Helper()
	for i := 0; i < 200; i++ {
		c.mu.Lock()
		l, bad := c.tickets, c.bad
		c.mu.Unlock()
		if bad != "" {
			t.Fatalf("a wrong start: %s", bad)
		}
		if len(l) == n {
			return l[n-1]
		}
		if len(l) > n {
			t.Fatalf("%d starts, want %d", len(l), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no start number %d", n)
	return ""
}

type page struct {
	Msgs   []msg
	Before []msg
	Keys   keysView
	N      int
	Error  string
	Again  bool
}

func (p *ph) talk(want int, path, body string) page {
	p.t.Helper()
	code, b := p.raw("POST", "api/"+path, body)
	if code != want {
		p.t.Fatalf("%s: %d %s, want %d", path, code, b, want)
	}
	var v page
	json.Unmarshal(b, &v)
	return v
}

func (r *rig) work(want int, ticket, path, body string) page {
	r.t.Helper()
	q, _ := http.NewRequest("POST", r.ts.URL+"/snuffle/work/"+path, strings.NewReader(body))
	q.Header.Set("Authorization", "Bearer "+ticket)
	a, err := http.DefaultClient.Do(q)
	if err != nil {
		r.t.Fatal(err)
	}
	defer a.Body.Close()
	b, _ := io.ReadAll(a.Body)
	if a.StatusCode != want {
		r.t.Fatalf("work %s: %d %s, want %d", path, a.StatusCode, b, want)
	}
	var v page
	json.Unmarshal(b, &v)
	return v
}

const box = `{"box":{"ct":"locked"}}`

func TestTalk(t *testing.T) {
	r := newRig(t)
	p := r.boss()
	p.talk(503, "ask", box) // not linked yet
	c := newCloud(t, r, "Ultra")
	key := strings.Repeat("k", 88)
	if _, b := p.raw("POST", "api/key", `{"key":"`+key+`"}`); !strings.Contains(string(b), `"cloud":"cloudkey"`) || !strings.Contains(string(b), key) {
		t.Fatalf("keys: %s", b)
	}
	p.talk(400, "key", `{"key":"x"}`)
	p.talk(400, "ask", `{}`)

	p.talk(200, "ask", box)
	ticket := c.wait(t, 1)
	b, _ := os.ReadFile(filepath.Join(r.dir, "snuffle", "talks.json"))
	if strings.Contains(string(b), ticket) {
		t.Error("the ticket is stored as it is")
	}
	r.work(401, "nonsense", "next", "")
	r.work(401, "", "next", "")
	v := r.work(200, ticket, "next?first=1", "")
	if len(v.Msgs) != 1 || v.Msgs[0].Kind != "ask" || len(v.Before) != 0 || len(v.Keys.Phones) != 1 {
		t.Fatalf("first job: %+v", v)
	}

	// The next one goes to the same session, which is already waiting.
	got := make(chan page)
	go func() { got <- r.work(200, ticket, "next", "") }()
	time.Sleep(50 * time.Millisecond)
	p.talk(200, "ask", box)
	if v = <-got; len(v.Msgs) != 1 {
		t.Fatalf("second job: %+v", v)
	}

	// A question; a yes takes a fresh Face ID.
	n := r.work(200, ticket, "say", `{"box":{"ct":"x"},"wait":true}`).N
	r.now = r.now.Add(fresh)
	yes := `{"n":` + string(mustJSON(n)) + `,"yes":true}`
	if v := p.talk(403, "answer", yes); !v.Again {
		t.Fatal("a yes without Face ID")
	}
	p.post(200, "face/done", p.faceAnswer())
	p.talk(409, "answer", `{"n":1,"yes":true}`) // not a question
	p.talk(200, "answer", yes)
	p.talk(409, "answer", yes) // once
	v = r.work(200, ticket, "next", "")
	if len(v.Msgs) != 1 || v.Msgs[0].Kind != "yes" || v.Msgs[0].For != n {
		t.Fatalf("the yes: %+v", v)
	}
	if v = p.talk(200, "news", `{"after":0,"quick":true}`); len(v.Msgs) != 4 {
		t.Fatalf("news: %+v", v)
	}
	if v = p.talk(200, "news", `{"after":4,"quick":true}`); len(v.Msgs) != 0 {
		t.Fatalf("no news: %+v", v)
	}
	if r.work(200, ticket, "say", `{"box":{"ct":"x"},"wait":true}`); r.s.live("Ultra") == nil {
		t.Fatal("the session is gone")
	}
	p.talk(200, "answer", `{"n":5,"yes":false}`) // a no takes none

	// Ended: the ticket opens nothing, the next ask starts a new session, which hears what went before.
	r.work(200, ticket, "next", "")
	r.work(200, ticket, "bye", "")
	r.work(401, ticket, "say", box)
	p.talk(200, "ask", box)
	if v = r.work(200, c.wait(t, 2), "next?first=1", ""); len(v.Before) != 6 || len(v.Msgs) != 1 {
		t.Fatalf("new session: %+v", v)
	}
	r.now = r.now.Add(away)
	p.talk(403, "ask", box) // locked
	p.talk(403, "news", `{"after":0}`)
	r.phone().talk(401, "ask", box)
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestUsersApart(t *testing.T) {
	r := newRig(t)
	p, q := r.boss(), r.in("SREday", "SSSSTTTT")
	a := newCloud(t, r, "Ultra")
	p.talk(200, "ask", box)
	ta := a.wait(t, 1)
	b := newCloud(t, r, "SREday")
	q.talk(200, "ask", box)
	tb := b.wait(t, 1)
	if v := r.work(200, tb, "next?first=1", ""); len(v.Msgs) != 1 || v.Msgs[0].N != 2 {
		t.Fatalf("SREday's session got %+v", v)
	}
	if v := r.work(200, ta, "next?first=1", ""); len(v.Msgs) != 1 || v.Msgs[0].N != 1 {
		t.Fatalf("Ultra's session got %+v", v)
	}
	n := r.work(200, ta, "say", `{"box":{"ct":"x"},"wait":true}`).N
	q.talk(409, "answer", `{"n":`+string(mustJSON(n))+`,"yes":true}`)
	if v := q.talk(200, "news", `{"quick":true}`); len(v.Msgs) != 1 {
		t.Fatalf("SREday sees %+v", v)
	}
}

func TestCloudTrouble(t *testing.T) {
	r := newRig(t)
	p := r.boss()
	c := newCloud(t, r, "Ultra")
	note := func(want string) {
		t.Helper()
		for i := 0; i < 200; i++ {
			v := p.talk(200, "news", `{"quick":true}`)
			if l := v.Msgs; len(l) > 0 && strings.Contains(l[len(l)-1].Note, want) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no note %q", want)
	}
	c.status = 429
	p.talk(200, "ask", box)
	note("limit")
	c.status = 401
	p.talk(200, "ask", box)
	note("new token")
	if n := len(r.s.untaken("Ultra")); n != 0 {
		t.Fatalf("%d asks still wait after being told", n)
	}

	// Started, but busy or gone: another start, twice, then it is given up.
	c.status = 200
	p.talk(200, "ask", box)
	first := c.wait(t, 3)
	r.work(200, first, "next?first=1", "")
	p.talk(200, "ask", box) // while the session works
	r.s.unpicked("Ultra")   // too early
	step := func(starts int) {
		t.Helper()
		p.raw("GET", "api/state", "")
		r.now = r.now.Add(pickUp)
		p.raw("GET", "api/state", "")
		r.s.unpicked("Ultra")
		c.wait(t, starts)
	}
	step(4)
	r.work(200, first, "say", box) // the busy one may still finish
	step(5)
	step(5)
	note("did not start")

	r.restart()
	r.s.cfg.CloudURL = c.URL
	p.post(200, "face/done", p.faceAnswer())
	if v := p.talk(200, "news", `{"quick":true}`); len(v.Msgs) != 8 {
		t.Fatalf("after a restart: %d lines", len(v.Msgs))
	}
	for range startsHour + 5 {
		p.talk(200, "ask", box)
		r.s.mu.Lock()
		for _, x := range r.s.talks.Talks {
			x.Over = true
		}
		r.s.mu.Unlock()
	}
	note("Too many")
}
