// Package snuffle is the voice remote: a talking badger on the phone. This
// part is its lock: a one-time code, then Face ID or Touch ID. No PIN.
//
//   - A code lets one phone in as one user: made on the owner's computer
//     (tools/snuffle-code.sh) or, for the next phones, on an Ultra phone.
//     Badger's shared admin password opens nothing here.
//   - The phone then turns on Face ID (a passkey) and has its own cookie.
//     Neither opens anything without the other.
//   - Face ID can be tried as often as needed: the phone does the counting.
package snuffle

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/sreday/badger/web"
)

const (
	away     = 5 * time.Minute  // the phone was put down: Face ID again
	longest  = 12 * time.Hour   // even when it never was
	fresh    = 2 * time.Minute  // the check just made is good for a big step
	turnOn   = 24 * time.Hour   // a phone let in has this long to turn Face ID on
	codeLife = 10 * time.Minute // a code made on a phone
	cookie   = "snuffle"
)

//go:embed app face/head.js face/logo.json face/three.module.min.js voice/f.json voice/m.json
var content embed.FS

type Config struct {
	Base      string // "/snuffle"
	DataDir   string
	PublicURL string
	VoiceURL  string // ElevenLabs; the tests point it elsewhere
	CloudURL  string // where cloud sessions are started; the same
	Now       func() time.Time
}

// open is what is known about a phone since the server started: a restart asks for Face ID again.
type open struct {
	checked   time.Time // last Face ID
	seen      time.Time
	challenge *webauthn.SessionData // used once
	adding    bool                  // the challenge is for a new passkey
}

type Server struct {
	cfg    Config
	store  store
	wa     *webauthn.WebAuthn
	secure bool
	assets map[string]asset

	mu    sync.Mutex
	data  *data
	open  map[string]*open
	talks *talks
	stir  chan struct{}        // closed when something was said
	next  map[string]setupCode // codes made on an Ultra phone, by user; gone after a restart
}

func New(cfg Config) (*Server, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.VoiceURL == "" {
		cfg.VoiceURL = elevenLabs
	}
	if cfg.CloudURL == "" {
		cfg.CloudURL = "https://api.anthropic.com"
	}
	if cfg.PublicURL == "" {
		cfg.PublicURL = "http://localhost:8080"
	}
	u, err := url.Parse(cfg.PublicURL)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(cfg.DataDir, "snuffle")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, store: files{dir}, secure: u.Scheme == "https", open: map[string]*open{}, next: map[string]setupCode{}}
	if s.wa, err = webauthn.New(&webauthn.Config{RPID: u.Hostname(), RPDisplayName: "Snuffle", RPOrigins: []string{u.Scheme + "://" + u.Host}}); err != nil {
		return nil, err
	}
	if s.data, err = s.store.load(); err != nil {
		return nil, err
	}
	if s.talks, err = loadTalks(dir); err != nil {
		return nil, fmt.Errorf("talks.json: %w", err)
	}
	s.stir = make(chan struct{})
	s.assets, err = loadAssets()
	return s, err
}

func (s *Server) Healthy(ctx context.Context) error { return web.LockFree(ctx, &s.mu) }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("GET /a/{file}", s.asset)
	mux.HandleFunc("GET /api/state", s.locked(s.state))
	mux.HandleFunc("POST /api/setup", s.locked(s.setup))
	mux.HandleFunc("POST /api/code", s.locked(s.makeCode))
	mux.HandleFunc("POST /api/voice", s.voicePass)
	mux.HandleFunc("POST /api/key", s.locked(s.putKey))
	mux.HandleFunc("POST /api/ask", s.locked(s.ask))
	mux.HandleFunc("POST /api/answer", s.locked(s.answer))
	mux.HandleFunc("POST /api/news", s.news)
	mux.HandleFunc("POST /work/next", s.workNext)
	mux.HandleFunc("POST /work/say", s.workSay)
	mux.HandleFunc("POST /work/bye", s.workBye)
	mux.HandleFunc("POST /api/lock", s.locked(s.lock))
	mux.HandleFunc("POST /api/face/add", s.locked(s.addStart))
	mux.HandleFunc("POST /api/face/add/done", s.locked(s.addDone))
	mux.HandleFunc("POST /api/face", s.locked(s.faceStart))
	mux.HandleFunc("POST /api/face/done", s.locked(s.faceDone))
	mux.HandleFunc("POST /api/phones/{id}/remove", s.locked(s.remove))
	// A cookie signs these requests, so they must come from our own page.
	return http.NewCrossOriginProtection().Handler(web.Private(mux.ServeHTTP))
}

// --- Page and files --------------------------------------------------------

type asset struct {
	kind     string
	raw, gz  []byte
	longLife bool
}

func loadAssets() (map[string]asset, error) {
	out := map[string]asset{}
	read := func(name string) []byte { b, _ := content.ReadFile(name); return b }
	head := bytes.Replace(read("face/head.js"), []byte("/*LOGO*/null"), read("face/logo.json"), 1)
	head = bytes.Replace(head, []byte("from 'three'"), []byte("from './three.module.min.js'"), 1)
	all := map[string][]byte{
		"index.html": read("app/index.html"), "app.css": read("app/app.css"), "app.js": read("app/app.js"), "voice.js": read("app/voice.js"), "box.js": read("app/box.js"), "talk.js": read("app/talk.js"), "mic.js": read("app/mic.js"),
		"voice-f.json": read("voice/f.json"), "voice-m.json": read("voice/m.json"),
		"app.webmanifest": read("app/app.webmanifest"), "head.js": head, "three.module.min.js": read("face/three.module.min.js"),
	}
	for name, raw := range all {
		if len(raw) == 0 {
			return nil, fmt.Errorf("page file %s is missing", name)
		}
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Write(raw)
		z.Close()
		kind := mime.TypeByExtension(path.Ext(name))
		switch path.Ext(name) {
		case ".js":
			kind = "text/javascript; charset=utf-8"
		case ".webmanifest":
			kind = "application/manifest+json"
		}
		out[name] = asset{kind, raw, b.Bytes(), name == "three.module.min.js"}
	}
	return out, nil
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, name string) {
	a, ok := s.assets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.kind)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Vary", "Accept-Encoding")
	h.Set("Cache-Control", "no-cache")
	if a.longLife {
		h.Set("Cache-Control", "public, max-age=2592000")
	}
	body := a.raw
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = a.gz
	}
	w.Write(body)
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src 'self' data: blob:; connect-src 'self' "+voiceSocket(s.cfg.VoiceURL)+"; manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	s.send(w, r, "index.html")
}

func (s *Server) asset(w http.ResponseWriter, r *http.Request) { s.send(w, r, r.PathValue("file")) }

// --- Requests --------------------------------------------------------------

// request is one call with the phone it came from (nil: not known here).
type request struct {
	w     http.ResponseWriter
	r     *http.Request
	now   time.Time
	phone *phone
	open  *open
	body  []byte
}

// refusal is an answer the page shows as it is.
type refusal struct {
	status int
	Msg    string `json:"error"`
	Again  bool   `json:"again,omitempty"` // Face ID once more, then repeat
}

func (e *refusal) Error() string { return e.Msg }

func no(status int, msg string) error { return &refusal{status: status, Msg: msg} }

var errAgain = &refusal{status: http.StatusForbidden, Msg: "Confirm it is you.", Again: true}

// locked runs one call at a time and answers in JSON.
func (s *Server) locked(f func(*request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		q := &request{w: w, r: r}
		if r.Method == http.MethodPost {
			var err error
			if q.body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10)); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		out, err := func() (any, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			q.now = s.cfg.Now()
			s.dropUnfinished(q.now)
			if c, err := r.Cookie(cookie); err == nil {
				s.know(q, c.Value)
			}
			return f(q)
		}()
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
}

func hashOf(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }

func (s *Server) know(q *request, token string) {
	h := hashOf(token)
	for _, p := range s.data.Phones {
		if subtle.ConstantTimeCompare([]byte(p.Token), []byte(h)) == 1 {
			q.phone, q.open = p, s.openOf(p.ID)
		}
	}
}

func (s *Server) openOf(id string) *open {
	o := s.open[id]
	if o == nil {
		o = &open{}
		s.open[id] = o
	}
	return o
}

func (o *open) unlocked(now time.Time) bool {
	return !o.checked.IsZero() && now.Sub(o.seen) < away && now.Sub(o.checked) < longest
}

func (o *open) check(now time.Time) { o.checked, o.seen = now, now }

// known: a phone that was let in, open or not.
func (q *request) known() error {
	if q.phone == nil {
		return no(http.StatusUnauthorized, "This phone is not let in.")
	}
	return nil
}

// just: open, and Face ID was given in the last two minutes.
func (q *request) just() error {
	if err := q.known(); err != nil {
		return err
	}
	if !q.open.unlocked(q.now) || q.now.Sub(q.open.checked) >= fresh {
		return errAgain
	}
	return nil
}

func (q *request) read(v any) error {
	if json.Unmarshal(q.body, v) != nil {
		return no(http.StatusBadRequest, "That could not be read.")
	}
	return nil
}

// --- State -----------------------------------------------------------------

type phoneView struct {
	ID    string `json:"id"`
	User  string `json:"user"`
	Name  string `json:"name"`
	Added string `json:"added"`
	Here  bool   `json:"here,omitempty"`
}

type stateView struct {
	Step   string      `json:"step"` // new, face (turn it on), locked, in
	User   string      `json:"user,omitempty"`
	Phones []phoneView `json:"phones,omitempty"`
	Boss   bool        `json:"boss,omitempty"`
}

func (s *Server) state(q *request) (any, error) {
	p := q.phone
	if p == nil {
		return stateView{Step: "new"}, nil
	}
	v := stateView{User: p.User}
	switch {
	case len(p.Passkey) == 0:
		v.Step = "face"
		return v, nil
	case !q.open.unlocked(q.now):
		v.Step = "locked"
		return v, nil
	}
	q.open.seen = q.now
	v.Step, v.Boss = "in", p.User == boss
	for _, o := range s.data.Phones {
		if v.Boss || o.User == p.User {
			v.Phones = append(v.Phones, phoneView{o.ID, o.User, o.Name, o.Added.Format("January 2 2006"), o == p})
		}
	}
	return v, nil
}

// --- Letting a phone in ----------------------------------------------------

func newToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) userOf(name string) *user {
	u := s.data.Users[name]
	if u == nil {
		u = &user{Handle: make([]byte, 32)}
		rand.Read(u.Handle)
		s.data.Users[name] = u
	}
	return u
}

// addPhone gives the caller's browser a phone record and its cookie. A record it had is replaced.
func (s *Server) addPhone(q *request, name string) error {
	if q.phone != nil {
		s.forget(q.phone)
	}
	token := newToken()
	p := &phone{ID: newToken()[:16], User: name, Name: phoneName(q.r.UserAgent()), Token: hashOf(token), Added: q.now}
	s.data.Phones = append(s.data.Phones, p)
	if err := s.store.save(s.data); err != nil {
		return err
	}
	q.phone, q.open = p, s.openOf(p.ID)
	http.SetCookie(q.w, &http.Cookie{Name: cookie, Value: token, Path: s.cfg.Base + "/", MaxAge: 400 * 86400, HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode})
	return nil
}

func phoneName(ua string) string {
	for _, k := range [][2]string{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android phone"}, {"Macintosh", "Mac"}, {"Windows", "Windows PC"}} {
		if strings.Contains(ua, k[0]) {
			return k[1]
		}
	}
	return "Phone"
}

func cleanCode(c string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 32
		}
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, c)
}

func (c setupCode) is(hash string, now time.Time) bool {
	return now.Before(c.Expires) && subtle.ConstantTimeCompare([]byte(c.Hash), []byte(hash)) == 1
}

// setup lets a phone in with a code. The code is good once.
func (s *Server) setup(q *request) (any, error) {
	var in struct{ Code string }
	if err := q.read(&in); err != nil {
		return nil, err
	}
	h, who := hashOf(cleanCode(in.Code)), ""
	for _, name := range Users {
		c, ok := s.store.setup(name)
		if s.next[name].is(h, q.now) || ok && c.is(h, q.now) && s.userOf(name).UsedCode != h {
			who = name
			if ok && c.Hash == h {
				s.userOf(name).UsedCode = h
			}
		}
	}
	if who == "" {
		return nil, no(http.StatusForbidden, "That code is wrong, used or too old.")
	}
	fromPhone := s.next[who].is(h, q.now)
	if err := s.addPhone(q, who); err != nil {
		return nil, err
	}
	if fromPhone {
		delete(s.next, who)
	} else {
		s.store.dropSetup(who)
	}
	log.Printf("snuffle: a phone was let in with a code")
	return s.state(q)
}

const codeLetters = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// makeCode: an Ultra phone lets the next phone in.
func (s *Server) makeCode(q *request) (any, error) {
	if err := q.known(); err != nil {
		return nil, err
	}
	if q.phone.User != boss {
		return nil, no(http.StatusForbidden, "Only Ultra lets phones in.")
	}
	if err := q.just(); err != nil {
		return nil, err
	}
	var in struct{ User string }
	if err := q.read(&in); err != nil {
		return nil, err
	}
	if !slices.Contains(Users, in.User) {
		return nil, no(http.StatusBadRequest, "Pick a user.")
	}
	b := make([]byte, 12) // about 59 bits, for ten minutes
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(codeLetters))))
		if err != nil {
			return nil, err
		}
		b[i] = codeLetters[n.Int64()]
	}
	s.next[in.User] = setupCode{hashOf(string(b)), q.now.Add(codeLife)}
	return map[string]string{"code": string(b[:4]) + "-" + string(b[4:8]) + "-" + string(b[8:])}, nil
}

func (s *Server) lock(q *request) (any, error) {
	if q.phone != nil {
		delete(s.open, q.phone.ID)
		q.open = s.openOf(q.phone.ID)
	}
	return s.state(q)
}

// --- Face ID and Touch ID --------------------------------------------------

// person is a user as the passkey library wants it.
type person struct {
	name string
	*user
}

func (p person) WebAuthnID() []byte                         { return p.Handle }
func (p person) WebAuthnName() string                       { return p.name }
func (p person) WebAuthnDisplayName() string                { return p.name }
func (p person) WebAuthnCredentials() []webauthn.Credential { return p.Passkeys }

func (s *Server) person(q *request) person { return person{q.phone.User, s.userOf(q.phone.User)} }

// mayAdd: a phone turns Face ID on once, right after its code. Later, a cookie alone must not add a key.
func (q *request) mayAdd() error {
	if err := q.known(); err != nil {
		return err
	}
	if len(q.phone.Passkey) > 0 {
		return no(http.StatusConflict, "Face ID is on already.")
	}
	return nil
}

func (s *Server) addStart(q *request) (any, error) {
	if err := q.mayAdd(); err != nil {
		return nil, err
	}
	who := s.person(q)
	opts, ch, err := s.wa.BeginRegistration(who,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			AuthenticatorAttachment: protocol.Platform, // the phone itself, not a USB key
			ResidentKey:             protocol.ResidentKeyRequirementPreferred,
			UserVerification:        protocol.VerificationRequired,
		}),
		webauthn.WithExclusions(webauthn.Credentials(who.Passkeys).CredentialDescriptors()))
	if err != nil {
		return nil, err
	}
	ch.Expires = q.now.Add(5 * time.Minute)
	q.open.challenge, q.open.adding = ch, true
	return opts, nil
}

// take hands out the phone's challenge once.
func (q *request) take(adding bool) (webauthn.SessionData, error) {
	ch := q.open.challenge
	q.open.challenge = nil
	if ch == nil || q.open.adding != adding || !q.now.Before(ch.Expires) {
		return webauthn.SessionData{}, no(http.StatusForbidden, "That took too long. Try again.")
	}
	ch.Expires = time.Time{} // checked here, by our own clock
	return *ch, nil
}

func (s *Server) addDone(q *request) (any, error) {
	if err := q.mayAdd(); err != nil {
		return nil, err
	}
	ch, err := q.take(true)
	if err != nil {
		return nil, err
	}
	answer, err := protocol.ParseCredentialCreationResponseBytes(q.body)
	if err != nil {
		return nil, no(http.StatusBadRequest, "The phone's answer could not be read.")
	}
	who := s.person(q)
	c, err := s.wa.CreateCredential(who, ch, answer)
	if err != nil {
		return nil, no(http.StatusForbidden, "The phone's answer did not check out. Try again.")
	}
	who.Passkeys = append(who.Passkeys, *c)
	q.phone.Passkey = c.ID
	if err := s.store.save(s.data); err != nil {
		return nil, err
	}
	q.open.check(q.now)
	return s.state(q)
}

func (s *Server) faceStart(q *request) (any, error) {
	if err := q.known(); err != nil {
		return nil, err
	}
	who := s.person(q)
	if len(who.Passkeys) == 0 {
		return nil, no(http.StatusConflict, "Turn on Face ID first.")
	}
	opts, ch, err := s.wa.BeginLogin(who, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, err
	}
	ch.Expires = q.now.Add(5 * time.Minute)
	q.open.challenge, q.open.adding = ch, false
	return opts, nil
}

func (s *Server) faceDone(q *request) (any, error) {
	if err := q.known(); err != nil {
		return nil, err
	}
	ch, err := q.take(false)
	if err != nil {
		return nil, err
	}
	answer, err := protocol.ParseCredentialRequestResponseBytes(q.body)
	if err != nil {
		return nil, no(http.StatusBadRequest, "The phone's answer could not be read.")
	}
	who := s.person(q)
	c, err := s.wa.ValidateLogin(who, ch, answer)
	if err != nil || c.Authenticator.CloneWarning {
		return nil, no(http.StatusForbidden, "That did not check out. Try again.")
	}
	for i := range who.Passkeys {
		if bytes.Equal(who.Passkeys[i].ID, c.ID) {
			who.Passkeys[i] = *c
		}
	}
	q.phone.Passkey = c.ID
	if err := s.store.save(s.data); err != nil {
		return nil, err
	}
	q.open.check(q.now)
	return s.state(q)
}

// --- Phones ----------------------------------------------------------------

// forget takes a phone out at once, and its passkey when no other phone of that user opens with it.
func (s *Server) forget(p *phone) {
	s.data.Phones = slices.DeleteFunc(s.data.Phones, func(o *phone) bool { return o == p })
	delete(s.open, p.ID)
	if len(p.Passkey) == 0 || slices.ContainsFunc(s.data.Phones, func(o *phone) bool { return o.User == p.User && bytes.Equal(o.Passkey, p.Passkey) }) {
		return
	}
	u := s.userOf(p.User)
	u.Passkeys = slices.DeleteFunc(u.Passkeys, func(c webauthn.Credential) bool { return bytes.Equal(c.ID, p.Passkey) })
}

func (s *Server) dropUnfinished(now time.Time) {
	for _, p := range slices.Clone(s.data.Phones) {
		if len(p.Passkey) == 0 && now.Sub(p.Added) >= turnOn {
			s.forget(p) // saved with the next change; a restart drops it again
		}
	}
}

func (s *Server) phoneByID(id string) *phone {
	for _, p := range s.data.Phones {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (s *Server) remove(q *request) (any, error) {
	if err := q.just(); err != nil {
		return nil, err
	}
	p := s.phoneByID(q.r.PathValue("id"))
	if p == nil {
		return s.state(q)
	}
	if q.phone.User != boss && p.User != q.phone.User {
		return nil, no(http.StatusForbidden, "Only Ultra removes other users' phones.")
	}
	s.forget(p)
	if err := s.store.save(s.data); err != nil {
		return nil, err
	}
	if p == q.phone {
		q.phone, q.open = nil, nil
	}
	return s.state(q)
}
