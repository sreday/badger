package snort

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// Is a pushed lineup live? The website is the judge, not a GitHub run.
//
// 2026-12-03 and 12-04: the site's build was green, a later check job of
// the same run failed (and passed on a re-run), and Snort read "the website
// build failed", for good: it never looked again. A run result says how a
// workflow ended, not what the site shows.
//
// So Snort looks at the site itself:
//   - in-person sites serve each event's lineup at <event page>talks.csv,
//     byte for byte the repo's file when nothing private is in it (the
//     site's scrub_csv.py; Snort never pushes a file that has). Live = the
//     served file is the pushed one, or is what main holds now (a later
//     push replaced ours), or, for a speaker's card, names the speaker.
//   - Conf42 serves no file: live = the event's page shows every talk
//     title of the lineup on main.
//
// It keeps looking for liveWait. After that the state is "failed" (shown as
// "not on the website yet"), but never for good: every later look asks the
// site again, and a good answer clears it.

const liveWait = 30 * time.Minute

var siteClient = &http.Client{Timeout: 20 * time.Second}

func hashOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var bom = []byte{0xEF, 0xBB, 0xBF}

// served reads a page or file of the live site, past any cache.
func served(u string, now time.Time) ([]byte, error) {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	req, err := http.NewRequest("GET", fmt.Sprintf("%s%st=%d", u, sep, now.UnixMilli()), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (snort-by-badger live check)") // the sites turn bare clients away
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := siteClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the website did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the website answered %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

// siteShows: the live website shows the lineup. want is the hash of the
// pushed file ("" = not known); people, when given, are a card's speakers,
// and then only their names on the site count.
func (s *Server) siteShows(ev Event, want string, people []person) (bool, error) {
	if ev.URL == "" {
		return false, fmt.Errorf("the event has no page")
	}
	if ev.Brand == "conf42" {
		return s.pageShows(ev)
	}
	got, err := served(strings.TrimSuffix(ev.URL, "/")+"/talks.csv", s.now())
	if err != nil {
		return false, err
	}
	got = bytes.TrimPrefix(got, bom)
	if len(people) > 0 {
		names := map[string]bool{}
		for _, n := range lineupNames(got) {
			names[normName(n)] = true
		}
		for _, p := range people {
			if !names[normName(p.Name)] {
				return false, nil
			}
		}
		return true, nil
	}
	if want != "" && hashOf(got) == want {
		return true, nil
	}
	// Not the pushed bytes: someone pushed again since. Live when the site
	// serves what main holds now.
	cur, err := s.gh.raw(ev.Repo, ev.File)
	if err != nil {
		return false, nil
	}
	return bytes.Equal(got, bytes.TrimPrefix(cur, bom)), nil
}

// pageShows: Conf42's event page shows every talk title of the lineup.
func (s *Server) pageShows(ev Event) (bool, error) {
	cur, err := s.gh.raw(ev.Repo, ev.File)
	if err != nil {
		return false, err
	}
	header, rows, err := parseCSV(cur)
	if err != nil {
		return false, err
	}
	page, err := served(ev.URL, s.now())
	if err != nil {
		return false, err
	}
	col := colIndex(header, "title")
	for _, r := range rows {
		if col < 0 || col >= len(r) {
			continue
		}
		title := strings.TrimSpace(r[col])
		if title == "" {
			continue
		}
		if !bytes.Contains(page, []byte(title)) && !bytes.Contains(page, []byte(html.EscapeString(title))) {
			return false, nil
		}
	}
	return true, nil
}

// checkBuild asks the website about the event's last push and keeps the
// answer: building, live, failed, or "" when nothing was pushed. Only
// "live" is final.
func (s *Server) checkBuild(id string) string {
	p := s.lastPush(id)
	if p == nil || p.Commit == "" {
		return ""
	}
	if p.Build == "live" {
		return "live"
	}
	ev, ok := s.event(id)
	if !ok {
		return p.Build
	}
	shows, _ := s.siteShows(s.located(ev), p.Hash, nil) // a site that does not answer does not show it
	since := p.Since
	if since.IsZero() {
		since = p.At
	}
	st := "building"
	switch {
	case shows:
		st = "live"
	case s.now().Sub(since) > liveWait:
		st = "failed"
	}
	s.mu.Lock()
	changed := false
	if q := s.st.Pushes[id]; q != nil && q.Commit == p.Commit && q.Build != st {
		changed = true
		q.Build = st
		writeJSON(filepath.Join(s.dir, "state.json"), s.st)
	}
	s.mu.Unlock()
	if !changed {
		return st
	}
	switch st {
	case "live":
		if p.Build == "failed" {
			log.Printf("snort: push %s: the website shows it now, the earlier \"not live\" is cleared", id)
		}
		s.record(Entry{What: "build", Event: ev.Name, Result: "live", Note: "the website is live", Repo: p.Repo, Commit: p.Commit})
	case "failed":
		log.Printf("snort: push %s: not on the website %d minutes after the push; Snort keeps looking", id, int(liveWait/time.Minute))
		s.record(Entry{What: "build", Event: ev.Name, Result: "failed", Note: "not on the website 30 minutes after the push; Snort keeps looking", Repo: p.Repo, Commit: p.Commit})
	}
	return st
}

// recheckLive looks again for the cards that stopped because the website
// did not show their speaker: a card is never stuck there for good.
func (s *Server) recheckLive() {
	type look struct {
		id, event string
		people    []person
		talk      *talk // a new talk for a speaker on the lineup: the title counts, not the name
	}
	var todo []look
	s.sp.mu.Lock()
	for _, t := range s.sp.st.Talks {
		if t.State == tNeeds && t.Step == "live" {
			l := look{id: t.ID, event: t.EventID, people: append([]person(nil), t.People...)}
			if t.newTalk() {
				cp := *t
				l.talk = &cp
			}
			todo = append(todo, l)
		}
	}
	s.sp.mu.Unlock()
	for _, l := range todo {
		ev, ok := s.event(l.event)
		if !ok {
			continue
		}
		if l.talk != nil {
			if !s.talkShown(ev, l.talk) {
				continue
			}
		} else if shows, _ := s.siteShows(ev, "", l.people); !shows {
			continue
		}
		s.sp.mu.Lock()
		if t := s.talkByID(l.id); t != nil && t.State == tNeeds && t.Step == "live" {
			t.State, t.Note, t.LiveSince, t.Updated = tWorking, "", time.Time{}, s.now()
			s.saveSpeakersLocked()
			log.Printf("snort: speakers: the website shows a speaker it did not show before, the card goes on")
		}
		s.sp.mu.Unlock()
		s.kickSpeakers()
	}
}
