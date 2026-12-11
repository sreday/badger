package snort

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/web"
)

// Publish watchdog: is each website showing the build on its live branch?
//
// The sites publish themselves (publish.yml in each site repo): a deploy
// uploads the live branch to GitHub Pages and tries again inside the same
// run when GitHub is slow. When every try fails the run ends quietly and a
// check "every 20 minutes" was meant to publish again. That check was a
// GitHub schedule, and GitHub ran it not once in its first ten hours
// (2026-12-11): a site sat on an old build for hours and nobody was told.
//
// This server is always on, so it asks instead. Every publishTick, for each
// site: the build stamp on the live branch against the build stamp the
// website serves. Behind, and not just deployed: start the site's publish
// workflow, at most once per publishAgain. The workflow itself turns red
// when a site has been behind for hours; this only makes sure it runs.

const (
	publishTick     = 20 * time.Minute
	publishAgain    = 60 * time.Minute // one site is asked again no sooner than this
	publishGrace    = 25 * time.Minute // a fresh build is still being published by its own deploy
	publishWorkflow = "publish.yml"
	publishNudge    = ".github/publish-nudge" // the fallback: a commit that starts a deploy
)

// publishSites: the repos that publish themselves, and the host that shows
// the result.
var publishSites = map[string]string{
	"sreday/sreday":      "sreday.com",
	"sreday/llmday":      "llmday.com",
	"sreday/platformday": "platformday.com",
}

// publishStampURL is where a site serves its build stamp (tests swap it).
var publishStampURL = func(host string) string { return "https://" + host + "/build.json" }

var publishAsked = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

func (s *Server) startPublishWatch() {
	go func() {
		for web.Sleep(publishTick) {
			s.publishTickOnce()
		}
	}()
}

// buildStamp is the "build" of a build.json: "<commit>-<YYYYMMDDTHHMMSSZ>".
func buildStamp(data []byte) string {
	var v struct {
		Build string `json:"build"`
	}
	if json.Unmarshal(data, &v) != nil {
		return ""
	}
	return v.Build
}

// stampTime is when a build was made (zero when the stamp does not say).
func stampTime(stamp string) time.Time {
	i := strings.LastIndex(stamp, "-")
	if i < 0 {
		return time.Time{}
	}
	t, err := time.Parse("20060102T150405Z", stamp[i+1:])
	if err != nil {
		return time.Time{}
	}
	return t
}

func (s *Server) publishTickOnce() {
	now := s.now()
	for repo, host := range publishSites {
		if !s.gh.canWrite(repo) {
			continue
		}
		data, _, err := s.gh.do("GET", repo, "contents/build.json?ref=gh-pages", nil, "application/vnd.github.raw+json")
		want := buildStamp(data)
		if err != nil || want == "" {
			continue // GitHub not readable right now: the next tick looks again
		}
		page, err := served(publishStampURL(host), now)
		if err != nil {
			continue // the site did not answer: nothing a publish would fix is known
		}
		publishAsked.Lock()
		last := publishAsked.at[repo]
		if buildStamp(page) == want {
			delete(publishAsked.at, repo)
			publishAsked.Unlock()
			continue
		}
		made := stampTime(want)
		if (!made.IsZero() && now.Sub(made) < publishGrace) || (!last.IsZero() && now.Sub(last) < publishAgain) {
			publishAsked.Unlock()
			continue
		}
		publishAsked.at[repo] = now
		publishAsked.Unlock()

		body := map[string]any{"ref": "main"}
		_, code, err := s.gh.do("POST", repo, "actions/workflows/"+publishWorkflow+"/dispatches", body, "")
		if err == nil && code/100 == 2 {
			log.Printf("snort: %s is behind its live branch: publish started", host)
			continue
		}
		// The token may not start workflows. A commit starts a deploy, and a
		// deploy that finds the site behind publishes it.
		if _, err := s.gh.commit(repo, "Publish again: the website is behind its live branch", map[string][]byte{publishNudge: []byte(now.UTC().Format(time.RFC3339) + "\n")}); err != nil {
			log.Printf("snort: %s is behind its live branch and no publish could be started (%d)", host, code)
			continue
		}
		log.Printf("snort: %s is behind its live branch: a commit started a deploy", host)
	}
}
