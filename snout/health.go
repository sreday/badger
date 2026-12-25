package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/web"
)

// The health page. "The service is up" said nothing on 2026-11-27: one
// tool's pages hung on a lock for 95 minutes while / and /robots.txt
// answered. /healthz takes each tool's main lock, 2 seconds at most each,
// and answers 503 with the tool's name when one cannot be taken. The server's
// watchdog and the outside alarm ask this page. It shows tool names, times
// and the build only: no login needed, nothing private.

const healthLimit = 2 * time.Second

// Healthy: the lead store's lock (scans, sponsors).
func (st *Store) Healthy(ctx context.Context) error { return web.LockFree(ctx, &st.mu) }

type healthCheck struct {
	name  string
	check func(context.Context) error
}

func (s *Server) healthChecks() []healthCheck {
	return []healthCheck{
		{"snout", s.store.Healthy},
		{"sniff", s.sniff.Healthy},
		{"snoop", s.snoop.Healthy},
		{"snap", s.snap.Healthy},
		{"snitch", s.snitch.Healthy},
		{"snore", s.snore.Healthy},
		{"snort", s.snort.Healthy},
		{"snuffle", s.snuffle.Healthy},
	}
}

type toolHealth struct {
	OK bool  `json:"ok"`
	MS int64 `json:"ms"`
}

type health struct {
	OK      bool                  `json:"ok"`
	Version string                `json:"version"`
	Stuck   []string              `json:"stuck,omitempty"`
	Tools   map[string]toolHealth `json:"tools"`
}

// health asks every tool at once, so the answer takes 2 seconds at worst.
func (s *Server) health(ctx context.Context) health {
	ctx, cancel := context.WithTimeout(ctx, healthLimit)
	defer cancel()
	h := health{OK: true, Version: version, Tools: map[string]toolHealth{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range s.healthChecks() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			err := c.check(ctx)
			mu.Lock()
			defer mu.Unlock()
			h.Tools[c.name] = toolHealth{OK: err == nil, MS: time.Since(start).Milliseconds()}
			if err != nil {
				h.OK = false
				h.Stuck = append(h.Stuck, c.name)
			}
		}()
	}
	wg.Wait()
	sort.Strings(h.Stuck)
	return h
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	h := s.health(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if !h.OK {
		log.Printf("healthz: 503, lock held for %s: %s", healthLimit, strings.Join(h.Stuck, ", "))
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	json.NewEncoder(w).Encode(h)
}

// The heartbeat: every 5 minutes the server tells an outside address that
// it is alive, which build it runs and what /healthz says. The other end
// (an Apps Script on a Google clock) mails when the beats stop or say
// "not ok": the only alarm that still speaks when the whole box is frozen.
// BADGER_HEARTBEAT_URL unset: off. The address may hold a key, so it is
// never logged.
const (
	heartbeatEvery = 5 * time.Minute
	heartbeatFirst = 30 * time.Second // soon after a start: on a day of many deploys a 5 minute wait would never end
)

// heartbeatURL adds the beat's fields to the configured address:
// beat=1, v (the build), ok (1 or 0), stuck (tool names, only when ok=0),
// up (seconds since this process started).
func heartbeatURL(base string, h health, up time.Duration) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", errBadHeartbeatURL
	}
	q := u.Query()
	q.Set("beat", "1")
	q.Set("v", h.Version)
	q.Set("ok", map[bool]string{true: "1", false: "0"}[h.OK])
	q.Del("stuck")
	if len(h.Stuck) > 0 {
		q.Set("stuck", strings.Join(h.Stuck, ","))
	}
	q.Set("up", strconv.Itoa(int(up.Seconds())))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

var errBadHeartbeatURL = heartbeatErr("BADGER_HEARTBEAT_URL is not a web address")

type heartbeatErr string

func (e heartbeatErr) Error() string { return string(e) }

// beat sends one heartbeat; the answer's status, 0 when nothing answered.
func (s *Server) beat(client *http.Client, base string, started time.Time) int {
	u, err := heartbeatURL(base, s.health(context.Background()), time.Since(started))
	if err != nil {
		return 0
	}
	resp, err := client.Get(u)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// heartbeat runs until the server stops. It logs when beats stop getting
// through and when they get through again, not every beat.
func (s *Server) heartbeat(life *web.Life, base string, first, every time.Duration) {
	if base == "" {
		log.Printf("heartbeat: off (BADGER_HEARTBEAT_URL not set)")
		return
	}
	if _, err := heartbeatURL(base, health{}, 0); err != nil {
		log.Printf("heartbeat: off (%v)", err)
		return
	}
	log.Printf("heartbeat: on, every %s", every)
	client := &http.Client{Timeout: 30 * time.Second}
	started, failing := time.Now(), false
	for wait := first; life.Sleep(wait); wait = every {
		code := s.beat(client, base, started)
		switch ok := code >= 200 && code < 300; {
		case !ok && !failing:
			log.Printf("heartbeat: not delivered (status %d)", code)
		case ok && failing:
			log.Printf("heartbeat: delivered again")
		}
		failing = !(code >= 200 && code < 300)
	}
}

func heartbeatAddr() string { return strings.TrimSpace(os.Getenv("BADGER_HEARTBEAT_URL")) }
