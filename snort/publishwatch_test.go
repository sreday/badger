package snort

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A site behind its live branch gets one publish, not one per look; a site
// that shows the build, or whose build is minutes old, gets none.
func TestPublishWatch(t *testing.T) {
	var mu sync.Mutex
	branch, site := "abc-20270102T100000Z", "old-20270101T100000Z"
	started := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/contents/build.json"):
			w.Write([]byte(`{"build": "` + branch + `"}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/actions/workflows/publish.yml/dispatches"):
			started++
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Write([]byte(`{"build": "` + site + `"}`))
	}))
	defer web.Close()
	oldAPI, oldURL, oldSites := apiURL, publishStampURL, publishSites
	apiURL, publishStampURL, publishSites = gh.URL, func(string) string { return web.URL + "/build.json" }, map[string]string{"sreday/testsite": "example.test"}
	defer func() { apiURL, publishStampURL, publishSites = oldAPI, oldURL, oldSites }()
	publishAsked.Lock()
	publishAsked.at = map[string]time.Time{}
	publishAsked.Unlock()

	now := time.Date(2027, 1, 2, 10, 5, 0, 0, time.UTC)
	s := &Server{now: func() time.Time { return now }, gh: &github{tokens: parseTokens("sreday=t1")}}
	count := func() int { mu.Lock(); defer mu.Unlock(); return started }

	s.publishTickOnce() // the build is 5 minutes old: its own deploy is still publishing
	if count() != 0 {
		t.Fatalf("a fresh build was published again: %d", count())
	}
	now = now.Add(40 * time.Minute)
	s.publishTickOnce()
	if count() != 1 {
		t.Fatalf("behind: want 1 publish, got %d", count())
	}
	now = now.Add(20 * time.Minute)
	s.publishTickOnce() // asked 20 minutes ago
	if count() != 1 {
		t.Fatalf("asked again too soon: %d", count())
	}
	now = now.Add(50 * time.Minute)
	s.publishTickOnce()
	if count() != 2 {
		t.Fatalf("still behind after an hour: want 2, got %d", count())
	}
	mu.Lock()
	site = branch
	mu.Unlock()
	now = now.Add(2 * time.Hour)
	s.publishTickOnce()
	if count() != 2 {
		t.Fatalf("the site shows the build, yet a publish started: %d", count())
	}
}
