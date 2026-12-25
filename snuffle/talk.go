package snuffle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sreday/badger/web"
)

// Talking. The phone asks, a Claude session in the cloud answers; no
// computer of anybody's has to be awake.
//
//   - Each user has their own cloud task on their own Claude account
//     (cloud-<user>.json). An ask starts a session there, never on another
//     user's account.
//   - Asks and answers are locked by the phones and the session for each
//     other (app/box.js). This server passes them on and cannot read them.
//   - The session proves itself with a ticket that is good for its own talk
//     only. A yes to something that changes real data counts only when the
//     phone gave Face ID just now, and it is this server that checks that.

const (
	talkLife   = 12 * time.Hour
	quietAfter = 10 * time.Minute // a session not heard from for so long is gone
	pickUp     = 3 * time.Minute  // an ask nobody took by then starts a new session
	askLife    = time.Hour
	keepMsgs   = 200
	keepFor    = 30 * 24 * time.Hour
	startsHour = 25 // Claude's own limit is 30 an hour for each task
	history    = 20
)

// msg is one line of a user's conversation. Box is locked; Note is the server's own plain word.
type msg struct {
	N    int             `json:"n"`
	Talk string          `json:"talk,omitempty"` // the session that took it or said it
	Kind string          `json:"kind"`           // ask, yes, no, say, note
	Box  json.RawMessage `json:"box,omitempty"`
	Note string          `json:"note,omitempty"`
	For  int             `json:"for,omitempty"`  // yes and no: the question's number
	Wait bool            `json:"wait,omitempty"` // say: a yes is needed to go on
	More bool            `json:"more,omitempty"` // say: still working
	At   time.Time       `json:"at"`
}

func (m *msg) fromPhone() bool { return m.Kind == "ask" || m.Kind == "yes" || m.Kind == "no" }

type talk struct {
	ID     string    `json:"id"`
	User   string    `json:"user"`
	Ticket string    `json:"ticket"` // sha256
	Begun  time.Time `json:"begun"`
	Heard  time.Time `json:"heard"`          // last sign of life
	Busy   bool      `json:"busy,omitempty"` // did not take an ask in time; may still finish what it has
	Over   bool      `json:"over,omitempty"`
}

type talks struct {
	Next  int               `json:"next"`
	Msgs  map[string][]*msg `json:"msgs"` // by user
	Talks []*talk           `json:"talks"`
	Keys  map[string]string `json:"keys"` // phone id -> its public key
}

// cloudTask is written by tools/snuffle-cloud.sh.
type cloudTask struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Key   string `json:"key"` // the session's public key
}

func (s *Server) cloud(user string) (c cloudTask, ok bool) {
	b, err := os.ReadFile(filepath.Join(s.cfg.DataDir, "snuffle", "cloud-"+user+".json"))
	return c, err == nil && json.Unmarshal(b, &c) == nil && c.Token != "" && c.Key != "" && strings.HasPrefix(c.URL, s.cfg.CloudURL+"/v1/claude_code/routines/")
}

func loadTalks(dir string) (*talks, error) {
	t := &talks{}
	b, err := os.ReadFile(filepath.Join(dir, "talks.json"))
	if err == nil {
		err = json.Unmarshal(b, t)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if t.Msgs == nil {
		t.Msgs = map[string][]*msg{}
	}
	if t.Keys == nil {
		t.Keys = map[string]string{}
	}
	return t, nil
}

// saveTalks also throws out what is old, and wakes everybody who waits.
func (s *Server) saveTalks() error {
	now := s.cfg.Now()
	for u, l := range s.talks.Msgs {
		if len(l) > keepMsgs {
			l = l[len(l)-keepMsgs:]
		}
		s.talks.Msgs[u] = slices.DeleteFunc(l, func(m *msg) bool { return now.Sub(m.At) > keepFor })
	}
	s.talks.Talks = slices.DeleteFunc(s.talks.Talks, func(t *talk) bool { return now.Sub(t.Begun) > talkLife })
	for id := range s.talks.Keys {
		if s.phoneByID(id) == nil {
			delete(s.talks.Keys, id)
		}
	}
	close(s.stir)
	s.stir = make(chan struct{})
	b, err := json.Marshal(s.talks)
	if err != nil {
		return err
	}
	return writeWhole(filepath.Join(s.cfg.DataDir, "snuffle"), "talks.json", b)
}

func (s *Server) add(user string, m *msg) *msg {
	s.talks.Next++
	m.N, m.At = s.talks.Next, s.cfg.Now()
	s.talks.Msgs[user] = append(s.talks.Msgs[user], m)
	return m
}

// --- The phone's side ------------------------------------------------------

func (q *request) in() error {
	if err := q.known(); err != nil {
		return err
	}
	if !q.open.unlocked(q.now) {
		return no(http.StatusForbidden, "Open Snuffle first.")
	}
	return nil
}

type keysView struct {
	Cloud  string            `json:"cloud,omitempty"`
	Phones map[string]string `json:"phones"`
	Me     string            `json:"me,omitempty"`
}

func (s *Server) keysOf(user string) keysView {
	v := keysView{Phones: map[string]string{}}
	if c, ok := s.cloud(user); ok {
		v.Cloud = c.Key
	}
	for _, p := range s.data.Phones {
		if k := s.talks.Keys[p.ID]; k != "" && p.User == user {
			v.Phones[p.ID] = k
		}
	}
	return v
}

// putKey: the phone tells its public key and gets the others'.
func (s *Server) putKey(q *request) (any, error) {
	if err := q.in(); err != nil {
		return nil, err
	}
	var in struct{ Key string }
	if err := q.read(&in); err != nil || len(in.Key) < 40 || len(in.Key) > 200 {
		return nil, no(http.StatusBadRequest, "That key does not fit.")
	}
	if s.talks.Keys[q.phone.ID] != in.Key {
		s.talks.Keys[q.phone.ID] = in.Key
		if err := s.saveTalks(); err != nil {
			return nil, err
		}
	}
	v := s.keysOf(q.phone.User)
	v.Me = q.phone.ID
	return v, nil
}

func (s *Server) ask(q *request) (any, error) {
	if err := q.in(); err != nil {
		return nil, err
	}
	var in struct{ Box json.RawMessage }
	if err := q.read(&in); err != nil || len(in.Box) == 0 {
		return nil, no(http.StatusBadRequest, "That could not be read.")
	}
	if _, ok := s.cloud(q.phone.User); !ok {
		return nil, no(http.StatusServiceUnavailable, "The cloud link is not set up yet.")
	}
	m := s.add(q.phone.User, &msg{Kind: "ask", Box: in.Box})
	return map[string]int{"n": m.N}, s.deliver(q.phone.User)
}

// answer is a yes or a no to something Claude wants to do. A yes takes a fresh Face ID.
func (s *Server) answer(q *request) (any, error) {
	if err := q.in(); err != nil {
		return nil, err
	}
	var in struct {
		N   int
		Yes bool
	}
	if err := q.read(&in); err != nil {
		return nil, err
	}
	if in.Yes {
		if err := q.just(); err != nil {
			return nil, err
		}
	}
	list := s.talks.Msgs[q.phone.User]
	i := slices.IndexFunc(list, func(m *msg) bool { return m.N == in.N && m.Kind == "say" && m.Wait })
	if i < 0 || slices.ContainsFunc(list, func(m *msg) bool { return m.For == in.N }) || q.now.Sub(list[i].At) > askLife {
		return nil, no(http.StatusConflict, "That question is closed.")
	}
	kind := "no"
	if in.Yes {
		kind = "yes"
	}
	m := s.add(q.phone.User, &msg{Kind: kind, For: in.N})
	return map[string]int{"n": m.N}, s.deliver(q.phone.User)
}

// deliver: the live session gets it when it asks next; without one, a new session starts.
func (s *Server) deliver(user string) error {
	if err := s.saveTalks(); err != nil {
		return err
	}
	if s.live(user) == nil {
		s.start(user)
	}
	time.AfterFunc(pickUp, func() { s.unpicked(user) })
	return nil
}

func (s *Server) live(user string) *talk {
	now := s.cfg.Now()
	for _, t := range s.talks.Talks {
		if t.User == user && !t.Over && !t.Busy && now.Sub(t.Heard) < quietAfter && now.Sub(t.Begun) < talkLife {
			return t
		}
	}
	return nil
}

func (s *Server) untaken(user string) []*msg { // asked and not taken yet
	now := s.cfg.Now()
	var out []*msg
	for _, m := range s.talks.Msgs[user] {
		if m.fromPhone() && m.Talk == "" && now.Sub(m.At) < askLife {
			out = append(out, m)
		}
	}
	return out
}

// unpicked: the session that should have taken it is busy or gone. A new one starts; after three tries' time it is given up, and said so.
func (s *Server) unpicked(user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	late, given := false, false
	for _, m := range s.untaken(user) {
		if age := now.Sub(m.At); age >= 3*pickUp {
			m.Talk, given = "-", true
		} else if age >= pickUp {
			late = true
		}
	}
	if given {
		s.note(user, "The cloud did not start. Ask again.")
	}
	if !late {
		return
	}
	if t := s.live(user); t == nil || now.Sub(t.Heard) >= pickUp {
		if t != nil {
			t.Busy = true
		}
		s.start(user)
	}
	time.AfterFunc(pickUp, func() { s.unpicked(user) })
}

func (s *Server) note(user, text string) {
	s.add(user, &msg{Kind: "note", Note: text})
	if err := s.saveTalks(); err != nil {
		log.Printf("snuffle: %v", err)
	}
}

// start begins a session on the user's own account. Called with the lock held; the call itself runs outside it.
func (s *Server) start(user string) {
	c, ok := s.cloud(user)
	if !ok {
		return
	}
	now := s.cfg.Now()
	n := 0
	for _, t := range s.talks.Talks {
		if t.User == user && now.Sub(t.Begun) < time.Hour {
			n++
		}
	}
	if n >= startsHour {
		s.note(user, "Too many starts this hour. Try again later.")
		return
	}
	ticket := newToken()
	t := &talk{ID: newToken()[:16], User: user, Ticket: hashOf(ticket), Begun: now, Heard: now}
	s.talks.Talks = append(s.talks.Talks, t)
	if err := s.saveTalks(); err != nil {
		log.Printf("snuffle: %v", err)
	}
	if !web.JobStart("snuffle: cloud session") {
		return // Badger is stopping; Start picks it up afterwards
	}
	go func() {
		defer web.JobDone("snuffle: cloud session")
		status := s.fire(c, ticket)
		if status == http.StatusOK {
			return
		}
		log.Printf("snuffle: a cloud session did not start (%d)", status)
		s.mu.Lock()
		defer s.mu.Unlock()
		t.Over = true
		why := "Claude's cloud does not answer. Try again in a moment."
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			why = "The cloud link needs a new token."
		case http.StatusTooManyRequests:
			why = "Claude's limit is used up for now."
		}
		for _, m := range s.untaken(user) {
			m.Talk = t.ID // told so: not tried again by itself
		}
		s.note(user, why)
	}()
}

func (s *Server) fire(c cloudTask, ticket string) int {
	body, _ := json.Marshal(map[string]string{"text": "snuffle ticket: " + ticket})
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return 0
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	r.Header.Set("anthropic-version", "2026-10-21")
	r.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	return res.StatusCode
}

// --- Waiting ---------------------------------------------------------------

// wait calls look, with the lock held, until it has something or the time is up.
func (s *Server) wait(r *http.Request, long time.Duration, look func() (any, error)) (any, error) {
	end := time.NewTimer(long)
	defer end.Stop()
	for {
		s.mu.Lock()
		out, err := look()
		stir := s.stir
		s.mu.Unlock()
		if out != nil || err != nil {
			return out, err
		}
		select {
		case <-stir:
		case <-end.C:
			return map[string]any{"msgs": []*msg{}}, nil
		case <-r.Context().Done():
			return nil, no(499, "gone")
		case <-web.Main.Context().Done():
			return map[string]any{"msgs": []*msg{}}, nil
		}
	}
}

func reply(w http.ResponseWriter, out any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		var no *refusal
		if !errors.As(err, &no) {
			log.Printf("snuffle: %v", err)
			no = &refusal{status: http.StatusInternalServerError, Msg: "Something broke on the server. Try again."}
		}
		w.WriteHeader(no.status)
		out = no
	}
	json.NewEncoder(w).Encode(out)
}

type after struct {
	After int  `json:"after"`
	Quick bool `json:"quick"` // answer at once, also with nothing
}

// news: what was said after a number, for every phone of the user.
func (s *Server) news(w http.ResponseWriter, r *http.Request) {
	var in after
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in)
	c, _ := r.Cookie(cookie)
	long := 25 * time.Second
	if in.Quick {
		long = 0
	}
	out, err := s.wait(r, long, func() (any, error) {
		q := &request{now: s.cfg.Now()}
		if c != nil {
			s.know(q, c.Value)
		}
		if err := q.in(); err != nil {
			return nil, err
		}
		q.open.seen = q.now // the screen is on: this request stops when it is not
		var l []*msg
		for _, m := range s.talks.Msgs[q.phone.User] {
			if m.N > in.After {
				l = append(l, m)
			}
		}
		if len(l) == 0 {
			return nil, nil
		}
		if in.After == 0 && len(l) > history {
			l = l[len(l)-history:]
		}
		return map[string]any{"msgs": copies(l)}, nil
	})
	reply(w, out, err)
}

// copies, because they are written out after the lock is gone.
func copies(l []*msg) []msg {
	out := make([]msg, len(l))
	for i, m := range l {
		out[i] = *m
	}
	return out
}

// --- The session's side ----------------------------------------------------

func (s *Server) holder(r *http.Request) (*talk, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if ok {
		h := hashOf(ticket)
		for _, t := range s.talks.Talks {
			if t.Ticket == h && !t.Over && s.cfg.Now().Sub(t.Begun) < talkLife {
				t.Heard = s.cfg.Now()
				return t, nil
			}
		}
	}
	return nil, no(http.StatusUnauthorized, "This ticket is over.")
}

// workNext hands the session what was asked and not taken yet, the talk so far the first time, and the keys to answer with.
func (s *Server) workNext(w http.ResponseWriter, r *http.Request) {
	first := r.URL.Query().Get("first") == "1"
	out, err := s.wait(r, 50*time.Second, func() (any, error) {
		t, err := s.holder(r)
		if err != nil {
			return nil, err
		}
		l := s.untaken(t.User)
		if len(l) == 0 {
			return nil, nil
		}
		v := map[string]any{"keys": s.keysOf(t.User), "user": t.User}
		if first {
			var old []*msg
			for _, m := range s.talks.Msgs[t.User] {
				if m.Talk != "" && m.Kind != "note" {
					old = append(old, m)
				}
			}
			v["before"] = copies(old[max(0, len(old)-history):])
		}
		for _, m := range l {
			m.Talk = t.ID
		}
		t.Busy = false
		v["msgs"] = copies(l)
		return v, s.saveTalks()
	})
	reply(w, out, err)
}

func (s *Server) workSay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Box  json.RawMessage
		Wait bool
		More bool
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	t, terr := s.holder(r)
	switch {
	case terr != nil:
		reply(w, nil, terr)
	case err != nil || len(in.Box) == 0:
		reply(w, nil, no(http.StatusBadRequest, "That could not be read."))
	default:
		m := s.add(t.User, &msg{Kind: "say", Talk: t.ID, Box: in.Box, Wait: in.Wait, More: in.More})
		reply(w, map[string]int{"n": m.N}, s.saveTalks())
	}
}

func (s *Server) workBye(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.holder(r)
	if err != nil {
		reply(w, nil, err)
		return
	}
	t.Over = true
	err = s.saveTalks()
	if len(s.untaken(t.User)) > 0 { // asked in the last second
		s.start(t.User)
	}
	reply(w, map[string]bool{"ok": true}, err)
}

// Start picks up what was asked before a restart.
func (s *Server) Start() {
	for _, u := range Users {
		time.AfterFunc(pickUp, func() { s.unpicked(u) })
	}
}
