package pages

// Live: a small set of notes that everybody looking at one private page
// shares. A page keeps "key -> value" pairs (say, where each card on a board
// sits); a change made in one browser reaches every other open browser at
// once, and a browser that opens later starts from the same notes.
//
//	GET  /p/<secret>/live          the notes now: {"v":7,"data":{...}}
//	POST /p/<secret>/live          a change: {"set":{..},"del":[..],"clear":true,"keep":true}
//	GET  /p/<secret>/live/events   a stream that sends the notes after every change
//	GET  /p/<secret>/live/log      who changed what, browsers as numbers (who.go)
//
// Changes are merged key by key on the server, so two people moving different
// things at the same moment both keep their move. The notes live next to the
// page's files in .live.json; every change is also added to .live.log, which
// is the way back after a mistake, and .visits.log says which browser made
// each one (visits.go). The names start with a dot, so the file
// handler never serves them.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	liveFile     = ".live.json"
	liveLog      = ".live.log"
	liveMaxBody  = 64 << 10
	liveMaxKeys  = 1000
	liveMaxKey   = 64
	liveMaxValue = 2 << 10
	liveMaxSubs  = 200 // open streams per page
	livePing     = 25 * time.Second
)

type liveState struct {
	V    int64                      `json:"v"`
	Data map[string]json.RawMessage `json:"data"`
}

type liveChange struct {
	Set   map[string]json.RawMessage `json:"set,omitempty"`
	Del   []string                   `json:"del,omitempty"`
	Clear bool                       `json:"clear,omitempty"`
	// Keep: keys that already have a value stay as they are. For a browser
	// sending up notes it had kept for itself, without undoing newer ones.
	Keep bool `json:"keep,omitempty"`
}

// Live holds the open streams of every page under dir.
type Live struct {
	dir  string
	done <-chan struct{} // closed when the server stops
	mu   sync.Mutex
	subs map[string]map[chan []byte]struct{}
}

// NewLive serves the shared notes of the pages under dir. Streams end when
// ctx does.
func NewLive(ctx context.Context, dir string) *Live {
	return &Live{dir: dir, done: ctx.Done(), subs: map[string]map[chan []byte]struct{}{}}
}

// page: the folder of a real page, or "" (answered as a plain 404).
func (l *Live) page(r *http.Request) (secret, folder string) {
	secret = r.PathValue("secret")
	if !ValidSecret(secret) {
		return "", ""
	}
	folder = filepath.Join(l.dir, secret)
	if fi, err := os.Stat(filepath.Join(folder, "index.html")); err != nil || !fi.Mode().IsRegular() {
		return "", ""
	}
	return secret, folder
}

func readLive(folder string) liveState {
	st := liveState{}
	if b, err := os.ReadFile(filepath.Join(folder, liveFile)); err == nil {
		json.Unmarshal(b, &st)
	}
	if st.Data == nil {
		st.Data = map[string]json.RawMessage{}
	}
	return st
}

func writeLive(folder string, st liveState) ([]byte, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(folder, liveFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return nil, err
	}
	return b, os.Rename(tmp, filepath.Join(folder, liveFile))
}

func sendJSON(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

// Get answers GET /p/{secret}/live.
func (l *Live) Get(w http.ResponseWriter, r *http.Request) {
	_, folder := l.page(r)
	if folder == "" {
		http.NotFound(w, r)
		return
	}
	l.mu.Lock()
	b, _ := json.Marshal(readLive(folder))
	l.mu.Unlock()
	sendJSON(w, b)
}

func validChange(c liveChange) error {
	for k, v := range c.Set {
		if k == "" || len(k) > liveMaxKey {
			return fmt.Errorf("bad key")
		}
		if len(v) > liveMaxValue || !json.Valid(v) {
			return fmt.Errorf("bad value")
		}
	}
	return nil
}

// Post answers POST /p/{secret}/live: merges the change into the notes,
// answers with the notes as they are now and tells every open stream.
func (l *Live) Post(w http.ResponseWriter, r *http.Request) {
	secret, folder := l.page(r)
	if folder == "" {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, liveMaxBody))
	if err != nil {
		http.Error(w, "too big", http.StatusRequestEntityTooLarge)
		return
	}
	var c liveChange
	if err := json.Unmarshal(body, &c); err != nil || validChange(c) != nil {
		http.Error(w, "bad change", http.StatusBadRequest)
		return
	}

	l.mu.Lock()
	st := readLive(folder)
	changed := false
	if c.Clear && len(st.Data) > 0 {
		st.Data = map[string]json.RawMessage{}
		changed = true
	}
	for _, k := range c.Del {
		if _, ok := st.Data[k]; ok {
			delete(st.Data, k)
			changed = true
		}
	}
	for k, v := range c.Set {
		old, ok := st.Data[k]
		if ok && (c.Keep || bytes.Equal(old, v)) {
			continue
		}
		st.Data[k] = v
		changed = true
	}
	if len(st.Data) > liveMaxKeys {
		l.mu.Unlock()
		http.Error(w, "too many notes", http.StatusRequestEntityTooLarge)
		return
	}
	var out []byte
	if changed {
		st.V++
		if out, err = writeLive(folder, st); err != nil {
			l.mu.Unlock()
			http.Error(w, "not saved", http.StatusInternalServerError)
			return
		}
		logLive(folder, st.V, body)
		logVisit(folder, r, visitor(w, r, secret), "change", st.V) // who made it (visits.go)
		for ch := range l.subs[secret] {
			select { // a stream that is behind skips to the newest notes
			case <-ch:
			default:
			}
			ch <- out
		}
	} else {
		out, _ = json.Marshal(st)
	}
	l.mu.Unlock()
	sendJSON(w, out)
}

// logLive adds the change to the page's .live.log: one line per change, with
// the time and the version it made.
func logLive(folder string, v int64, change []byte) {
	f, err := os.OpenFile(filepath.Join(folder, liveLog), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	var compact bytes.Buffer
	if json.Compact(&compact, change) != nil {
		return
	}
	fmt.Fprintf(f, "{\"t\":%q,\"v\":%d,\"change\":%s}\n", time.Now().UTC().Format(time.RFC3339), v, compact.Bytes())
}

// Events answers GET /p/{secret}/live/events: the notes now, then again
// after every change, as server-sent events.
func (l *Live) Events(w http.ResponseWriter, r *http.Request) {
	secret, folder := l.page(r)
	fl, ok := w.(http.Flusher)
	if folder == "" || !ok {
		http.NotFound(w, r)
		return
	}
	ch := make(chan []byte, 1)
	l.mu.Lock()
	if len(l.subs[secret]) >= liveMaxSubs {
		l.mu.Unlock()
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	if l.subs[secret] == nil {
		l.subs[secret] = map[chan []byte]struct{}{}
	}
	l.subs[secret][ch] = struct{}{}
	first, _ := json.Marshal(readLive(folder))
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.subs[secret], ch)
		if len(l.subs[secret]) == 0 {
			delete(l.subs, secret)
		}
		l.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fmt.Fprintf(w, "retry: 2000\ndata: %s\n\n", first)
	fl.Flush()

	ping := time.NewTicker(livePing)
	defer ping.Stop()
	for {
		select {
		case b := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", b)
		case <-ping.C:
			io.WriteString(w, ": ping\n\n")
		case <-r.Context().Done():
			return
		case <-l.done:
			return
		}
		fl.Flush()
	}
}
