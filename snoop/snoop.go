// Package snoop (Snoop by Badger) leaves a trace of every Google Meet that
// mark@sreday.com takes part in: notes to act on (summary + next steps) and
// the full transcript, as a Drive doc and on its admin pages. Snout hosts it
// at scan.sreday.com/snoop, the way it hosts Snug at /badger.
//
// It runs on free tools only: Meet's own transcripts and Gemini notes for
// Marek's Meets (Meet REST API), and the Snoop Chrome extension, which reads
// Meet's live captions in any Meet he joins and summarises on the laptop
// with Chrome's built-in AI. No paid LLM is called.
package snoop

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sreday/badger/bridge"
	"github.com/sreday/badger/ui"
	"github.com/sreday/badger/web"
)

//go:embed templates/*.html
var templateFS embed.FS

// Config holds Snoop's configuration. Snout fills in where it's mounted and
// its admin login; the Google settings come from the environment
// (ConfigFromEnv).
type Config struct {
	Base          string // path Snoop is mounted at, e.g. /snoop (Snout strips it)
	PublicURL     string // e.g. https://scan.sreday.com, for the OAuth redirect and links in docs
	DataDir       string // Snoop keeps everything in DataDir/snoop
	AdminUser     string
	AdminPassword string
	Version       string

	ClientID     string
	ClientSecret string
	CalendarID   string
	DriveFolder  string
	TZ           string
	Account      string // the one Google account Snoop traces

	// The reading routine's id and API token, so Snoop can start it itself
	// (claude.go); also set from a call page.
	ReadModel   string // the model the reads should come from (SNOOP_READ_MODEL; empty = no check)
	ReadRoutine string
	ReadToken   string
}

// ConfigFromEnv reads Snoop's own settings.
func ConfigFromEnv() Config {
	return Config{
		ClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		ClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		CalendarID:   envOr("SNOOP_CALENDAR_ID", "primary"),
		DriveFolder:  envOr("SNOOP_DRIVE_FOLDER", "Snoop"),
		TZ:           envOr("SNOOP_TZ", "Europe/London"),
		Account:      strings.ToLower(envOr("SNOOP_ACCOUNT", "mark@sreday.com")),
		ReadModel:    os.Getenv("SNOOP_READ_MODEL"),
		ReadRoutine:  os.Getenv("SNOOP_READ_ROUTINE"),
		ReadToken:    os.Getenv("SNOOP_READ_TOKEN"),
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Server holds application state.
type Server struct {
	cfg    Config
	tmpls  map[string]*template.Template
	store  *Store
	google *Google
	secret []byte
	tz     *time.Location
	now    func() time.Time // the clock; tests move it

	kick chan struct{} // "Sync now"
	// noShowTried: when Snap was last asked for a no-show follow-up (noshow.go).
	noShowTried map[string]time.Time
	syncMu      sync.Mutex

	statMu   sync.Mutex
	lastSync time.Time
	lastErr  error

	claude   *claudeState // Claude reads the calls (claude.go)
	fireBase string       // the routines' fire URL (tests point it elsewhere)
	mail     bridge.Mail  // Snap, through the bridge (bridge.go); nil when Snoop runs alone
	dead     *deadLuma    // Luma events in the Dead end bin (dead.go)

	lumaMu  sync.Mutex // the Luma tab: both calendars' events, re-read every lumaEvery
	luma    []LumaEvent
	lumaAt  time.Time
	lumaErr error
}

// New opens Snoop's store and Google token. Call Start to begin syncing.
func New(cfg Config) (*Server, error) {
	if cfg.PublicURL == "" {
		cfg.PublicURL = "https://scan.sreday.com"
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	funcs := template.FuncMap{
		// Times are written in Snoop's zone and carry the instant, so the
		// page's script shows them in the browser's own time zone.
		"fmtTime": func(t time.Time, tz *time.Location) template.HTML {
			return localTime(t, tz, "when", "Mon 2 Jan, 15:04")
		},
		"clock": func(t time.Time, tz *time.Location) template.HTML { return localTime(t, tz, "clock", "15:04:05") },
		"actionRow": func(a action, base string, tz *time.Location, snap bool) map[string]any {
			key := "m"
			if !a.Missed {
				key = strconv.Itoa(a.I)
			}
			return map[string]any{"A": a, "Base": base, "TZ": tz, "Snap": snap, "Trace": traceFor(a.Call, key), "Now": time.Now()}
		},
		"iso":     func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"joinURL": func(code string) string { return "https://meet.google.com/" + code },
		"short":   func(s string) string { return truncate(s, 140) },
		"inc":     func(n int) int { return n + 1 },
		"stepRow": func(s any, id, base string) map[string]any { return map[string]any{"S": s, "ID": id, "Base": base} },
		"tool":    ui.Tool,
	}
	pages := []string{"admin.html", "call.html", "device.html"}
	tmpls := make(map[string]*template.Template, len(pages))
	for _, page := range pages {
		t, err := template.New(page).Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+page)
		if err == nil {
			t, err = ui.Parse(t)
		}
		if err != nil {
			return nil, fmt.Errorf("parsing template %s: %w", page, err)
		}
		tmpls[page] = t
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("opening store: %w", err)
	}
	g, err := NewGoogle(cfg.ClientID, cfg.ClientSecret, cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("loading the Google token: %w", err)
	}
	secret, err := loadSecret(filepath.Join(cfg.DataDir, "snoop", "secret"))
	if err != nil {
		return nil, fmt.Errorf("loading secret: %w", err)
	}
	tz, err := time.LoadLocation(cfg.TZ)
	if err != nil {
		return nil, fmt.Errorf("TZ_NAME: %w", err)
	}
	cl, err := newClaude(filepath.Join(cfg.DataDir, "snoop"))
	if err != nil {
		return nil, fmt.Errorf("Claude token: %w", err)
	}
	return &Server{
		cfg:         cfg,
		tmpls:       tmpls,
		store:       store,
		google:      g,
		secret:      secret,
		tz:          tz,
		claude:      cl,
		fireBase:    snoopFireURL,
		dead:        loadDeadLuma(filepath.Join(cfg.DataDir, "snoop")),
		now:         time.Now,
		kick:        make(chan struct{}, 1),
		noShowTried: map[string]time.Time{},
	}, nil
}

// loadSecret reads the key that signs the OAuth state, creating it on first run.
func loadSecret(path string) ([]byte, error) {
	if data, err := os.ReadFile(path); err == nil && len(data) >= 32 {
		return data, nil
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return secret, os.WriteFile(path, secret, 0o600)
}

func (s *Server) render(w http.ResponseWriter, name string, data map[string]any) {
	w.Header().Set("Cache-Control", "no-store")
	data["TZ"] = s.tz
	data["Base"] = s.cfg.Base
	data["Page"] = name
	// The navbar's Google and Chrome extension menus are on every page.
	s.statMu.Lock()
	data["LastSync"] = s.lastSync
	s.statMu.Unlock()
	data["Connected"] = s.google.Connected()
	data["CanAuth"] = s.cfg.ClientID != "" && s.cfg.ClientSecret != ""
	if data["CanAuth"] == true {
		data["NeedGoogle"] = s.google.NeedsReconnect()
	}
	data["Devices"] = s.store.Devices()
	data["AutoSends"] = s.autoSends() // the navbar's Automated sends menu (noshow.go)
	data["Now"] = s.now()
	data["Budget"] = s.BudgetView() // the routine limit pill (claude.go)
	data["Version"] = s.cfg.Version
	// Render in full first: a template error is a 500, never half a page.
	var buf bytes.Buffer
	if err := s.tmpls[name].ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("Template error: %v", err)
		http.Error(w, "Snoop couldn't draw this page: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(buf.Bytes())
}

// goBack sends a form post back where it came from. Snoop's pages send no
// referrer (web.Private), so the form names its page in "back"; without
// either it goes to Snoop's home, never to an address that 404s.
func (s *Server) goBack(w http.ResponseWriter, r *http.Request) {
	to := r.Header.Get("Referer")
	if b := r.FormValue("back"); to == "" && strings.HasPrefix(b, s.cfg.Base+"/") && !strings.HasPrefix(b, s.cfg.Base+"//") {
		to = b
	}
	if to == "" {
		to = s.cfg.Base + "/"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) syncNow() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// --- Admin ---------------------------------------------------------------

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if web.AdminLocked(r) { // five wrong passwords: ten minutes' wait, as on the PIN pages
			web.TooMany(w)
			return
		}
		user, pass, ok := r.BasicAuth()
		userOK := s.cfg.AdminUser == "" || subtle.ConstantTimeCompare([]byte(user), []byte(s.cfg.AdminUser)) == 1
		if !ok || !userOK || subtle.ConstantTimeCompare([]byte(pass), []byte(s.cfg.AdminPassword)) != 1 {
			if ok {
				web.AdminFailed(r, pass)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="Snout by Badger"`) // Snout's, so the browser asks once
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		web.AdminPassed(r)
		next(w, r)
	}
}

// callRow is one line of the /admin list.
type callRow struct {
	Call
	Status, Reason string
	WrongModel     string // "read by X, expected Y" (capture.go); "" when fine
	OpenSteps      int
	Pills          []Pill         // what the call was about, at a glance
	Company        string         // who it's with (the blue pill)
	Rel            string         // "3 days ago", "in 2 days" (redone in the browser's zone)
	Home           string         // the tab it belongs to ("Calendly"), for "Bring back to ..."
	Dead           bool           // in the Dead end bin (dead.go)
	Base           string         // for the "callrow" template
	TZ             *time.Location // for the "callrow" template
}

func (s *Server) row(c Call, now time.Time) callRow {
	st, reason := c.Status(now)
	r := callRow{Call: c, Status: st, Reason: reason, Pills: c.Pills(), Company: c.Company(), Rel: relDay(c.Start, now, s.tz), Base: s.cfg.Base, TZ: s.tz}
	if c.LeftOpen() && c.Empty(now) {
		r.Reason = c.leftOpenReason()
	}
	r.WrongModel = s.wrongModel(&c)
	if n := c.Notes(); n != nil {
		for i := range n.NextSteps {
			if c.Important[i] && !c.Ticked[i] { // only what Marek marked as important counts
				r.OpenSteps++
			}
		}
	}
	return r
}

// tabOf is the tab a call sits on: recurring (anything that happens more
// than once, a repeating Calendly call included), calendly, or other.
func tabOf(c Call, recurring map[string]bool) string {
	switch {
	case recurring[c.ID]:
		return "recurring"
	case c.Calendly:
		return "calendly"
	}
	return "other"
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	s.snapTick() // drafts Snap finished, emails Mark sent: tiles settle themselves (bridge.go)
	now := s.now()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	all := s.store.All()
	calls := all
	if q != "" { // the search reads calls as Snoop shows them: nothing Claude hasn't filtered
		calls = nil
		for _, c := range all {
			if len(Search([]Call{s.shown(c, now)}, q)) == 1 {
				calls = append(calls, c)
			}
		}
	}
	// Three tabs: Calendly bookings (sales calls, shown first), recurring
	// meetings (anything that happens more than once, a repeating Calendly
	// call included), and everything else.
	recurring := Recurring(all)
	// All (the calls that count) / Declined / Cancelled / Empty: each kind
	// has its tab; a search looks through every kind.
	kind := validKind(r.URL.Query().Get("kind"))
	tabs := map[string][]callRow{}
	for _, c := range calls {
		home := tabOf(c, recurring)
		row := s.row(c, now)
		row.Home, row.Dead = viewNames[home], c.DeadEnd
		if c.DeadEnd {
			tabs["dead"] = append(tabs["dead"], row) // the bin: out of its own tab, whatever its kind
			continue
		}
		if q == "" && kindOf(c, now) != kind {
			continue // still traced, in its own tab
		}
		tabs[home] = append(tabs[home], row)
	}
	view := r.URL.Query().Get("view")
	if _, ok := viewNames[view]; !ok {
		view = "calendly"
	}
	if view == "luma" && q == "" {
		s.renderLuma(w, r, now, all, recurring)
		return
	}
	rows := tabs[view]
	if view == "luma" { // searching from the Luma tab: every call
		rows = append(append(append([]callRow{}, tabs["calendly"]...), tabs["recurring"]...), tabs["other"]...)
	}
	// Every tab is two columns: past calls on the left (latest first),
	// upcoming and live ones on the right (soonest first).
	var past, upcoming []callRow
	for _, row := range rows {
		if row.End.Before(now) {
			past = append(past, row)
		} else {
			upcoming = append([]callRow{row}, upcoming...)
		}
	}
	s.statMu.Lock()
	lastErr := s.lastErr
	s.statMu.Unlock()
	errText := ""
	if lastErr != nil {
		errText = lastErr.Error()
	}
	// The actions board follows the tab: only actions from that tab's calls.
	// Recurring and Other with nothing on them show Calendly's instead.
	open, resolved := s.openActions(now)
	pick := func(tab string, l []action) []action {
		var out []action
		for _, a := range l {
			if tabOf(a.Call, recurring) == tab {
				out = append(out, a)
			}
		}
		return out
	}
	actTab := view
	ao, ar := pick(view, open), pick(view, resolved)
	if view != "calendly" && len(ao)+len(ar) == 0 {
		actTab = "calendly"
		ao, ar = pick(actTab, open), pick(actTab, resolved)
	}
	s.render(w, "admin.html", map[string]any{
		"Actions":     ao,
		"Resolved":    ar,
		"ActFallback": actTab != view,
		"CanResolve":  s.CanResolve(),
		"Rows":        rows,
		"View":        view,
		"Past":        past,
		"Upcoming":    upcoming,
		"Q":           q,
		"Kind":        kind,
		"DeadLuma":    s.deadLumaRows(now, all, view),
		"SyncError":   errText,
		"Capture":     s.capture(now),
	})
}

func (s *Server) handleCall(w http.ResponseWriter, r *http.Request) {
	s.snapTick()
	c, ok := s.store.Get(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	type step struct {
		I         int
		Text      string
		Done      bool
		Important bool
	}
	// Two sides (Marek 2026-11-16): what we do, what the guest does.
	var ours, theirs []step
	raw := c
	held := s.held(&c, s.now())
	c = s.shown(c, s.now())
	notes := c.Notes()
	if notes != nil {
		for i, t := range notes.NextSteps {
			st := step{i, t, c.Ticked[i], c.Important[i]}
			if c.OurStep(notes, i) {
				ours = append(ours, st)
			} else {
				theirs = append(theirs, st)
			}
		}
	}
	s.render(w, "call.html", map[string]any{
		"Row":          s.row(raw, s.now()),
		"Languages":    captionLanguages,
		"Held":         held && !raw.LeftOpen(),
		"ReadLate":     s.readLate(&raw, s.now()),
		"LeftOpen":     raw.LeftOpen(),
		"Notes":        notes,
		"Ours":         ours,
		"Theirs":       theirs,
		"Guest":        c.Guest(),
		"TLDR":         c.TLDR,
		"Links":        c.Links,
		"Points":       pointRows(c),
		"TLDRShort":    c.TLDRShort,
		"Corrections":  c.Corrections,
		"Rereading":    c.ClaudeRead != "" && len(c.Corrections) > 0 && c.Corrections[len(c.Corrections)-1].At.After(c.ClaudeAt),
		"Lines":        len(c.ProofLines()),
		"Proofed":      len(c.Fixes)+len(c.Cut) > 0,
		"Source":       c.TranscriptSource(),
		"Actions":      c.Actions,
		"CanDraft":     s.CanDraft(),
		"CanRead":      s.CanRead(),
		"Drafting":     c.Drafting(s.now()),
		"Asked":        c.DraftAsked,
		"AskedWhat":    c.DraftWhat,
		"Gmail":        "https://mail.google.com/mail/u/?authuser=" + s.cfg.Account + "#drafts",
		"DraftRoutine": draftRoutineID,
		"Brief":        s.brief(&c),
		"SnapFacts":    s.knownFromSnap(&c),
		"SnapTraces":   c.Snap,
		"Mailed":       c.MailedAt,
		"MailedWhat":   c.MailedSubject,
		"MailedURL":    c.MailedURL,
	})
}

// pointRow is one point on the call page: the brief form, and the full one
// behind "Read more" when there is a brief one.
type pointRow struct{ Text, More string }

func pointRows(c Call) []pointRow {
	var out []pointRow
	for i, full := range c.Points {
		if i < len(c.PointsShort) && c.PointsShort[i] != "" && c.PointsShort[i] != full {
			out = append(out, pointRow{c.PointsShort[i], full})
		} else {
			out = append(out, pointRow{full, ""})
		}
	}
	return out
}

// handleTranscript: GET /admin/call/{id}/transcript. The call page keeps the
// transcript folded and fetches it on "Show transcript".
func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	c, ok := s.store.Get(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var b strings.Builder
	esc := template.HTMLEscapeString
	prev := ""
	c = s.shown(c, s.now())
	for _, l := range c.ProofLines() {
		if l.Speaker != prev {
			if prev != "" {
				b.WriteString("</div>")
			}
			fmt.Fprintf(&b, `<div class="para"><b>%s</b><span class="sub">%s</span>`, esc(l.Speaker), localTime(l.At, s.tz, "clock", "15:04:05"))
			prev = l.Speaker
		}
		fmt.Fprintf(&b, "<div>%s</div>", esc(l.Text))
	}
	if prev != "" {
		b.WriteString("</div>")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, b.String())
}

// handleImportant marks a next step as important (or not): only important
// steps reach the Needs attention board.
func (s *Server) handleImportant(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.Atoi(r.PathValue("i"))
	if err != nil || i < 0 {
		http.Error(w, "bad step", http.StatusBadRequest)
		return
	}
	on := r.FormValue("on") == "1"
	_, err = s.store.Update(r.PathValue("id"), func(c *Call) {
		if on {
			if c.Important == nil {
				c.Important = make(map[int]bool)
			}
			c.Important[i] = true
		} else if delete(c.Important, i); len(c.Important) == 0 {
			c.Important = nil
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.syncNow() // the Drive doc says which steps are important
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.goBack(w, r)
}

// handleCorrect: POST /admin/call/{id}/correct. Marek says what the notes got
// wrong; the call goes back to Claude with it (its next read), and
// every later call is read with it as a lesson.
func (s *Server) handleCorrect(w http.ResponseWriter, r *http.Request) {
	text := strings.TrimSpace(r.FormValue("text"))
	if text == "" || len(text) > 2000 {
		http.Error(w, "Say what the notes got wrong (up to 2000 characters)", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		http.NotFound(w, r)
		return
	}
	now := s.now()
	s.store.Update(id, func(c *Call) {
		c.Corrections = append(c.Corrections, Correction{At: now, Text: text})
		c.ReadAnyway = true // he says what was meant: it was a call
	})
	s.syncNow() // the pass starts the reading routine when it can (claude.go)
	s.back(w, r, id)
}

// handleTick marks a next step done or not done.
func (s *Server) handleTick(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.Atoi(r.PathValue("i"))
	if err != nil || i < 0 {
		http.Error(w, "bad step", http.StatusBadRequest)
		return
	}
	done := r.FormValue("done") == "1"
	_, err = s.store.Update(r.PathValue("id"), func(c *Call) {
		if c.Ticked == nil {
			c.Ticked = make(map[int]bool)
		}
		if done {
			c.Ticked[i] = true
		} else {
			delete(c.Ticked, i)
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.syncNow() // rewrites the Drive doc's checkboxes
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.goBack(w, r)
}

// handleRetry forgets what the Meet API gave for a call and fetches it again.
func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		http.NotFound(w, r)
		return
	}
	s.store.Update(id, func(c *Call) {
		c.Armed, c.ArmError, c.Error = false, "", ""
		c.TranscriptDone, c.APILines, c.APINotes = false, nil, nil
		c.DocHash = ""
		c.ReadAnyway = true // asked for by hand: read even if it looks like a Meet left open
	})
	s.syncNow()
	http.Redirect(w, r, s.cfg.Base+"/admin/call/"+id, http.StatusSeeOther)
}

// handleReadAnyway: POST /admin/call/{id}/read. Snoop took the call for a
// Meet left open (LeftOpen) and Marek says it was a real one: Claude reads it.
func (s *Server) handleReadAnyway(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		http.NotFound(w, r)
		return
	}
	s.store.Update(id, func(c *Call) { c.ReadAnyway = true })
	s.syncNow()
	s.back(w, r, id)
}

// action is a tile on the Actions board: a next step from a call's notes,
// or a missed sales call to follow up, with the call it came from.
type action struct {
	Call   Call
	I      int
	Text   string
	Missed bool // a call-level follow-up (missed or declined sales call): done = resolved
	Done   bool // ticked / resolved: the Resolved column
}

// openActions: the Actions column is missed sales calls first (latest
// first: answer them ASAP), then the next steps Marek marked as important
// and hasn't ticked off (the rest stay on the call's own page); the
// Resolved column has resolved missed calls and ticked steps, latest first.
func (s *Server) openActions(now time.Time) (open, done []action) {
	var missed, steps []action
	all := s.store.All()
	for _, c := range all {
		if c.DeadEnd {
			continue // in the Dead end bin: nothing to chase (dead.go)
		}
		text := ""
		switch {
		case c.Missed(now):
			text = "Missed call: apologise for the no-show and send the sponsorship info ASAP"
		case c.WalkingAway(all):
			text = "They declined and haven't rebooked: they are about to walk away, share the offer"
		case s.noShowCase(&c, now) && (traceFor(c, noShowKey) != nil || c.Resolved):
			text = "They didn't show: the message you left on the call goes to them as an email"
		}
		if text != "" {
			a := action{Call: c, Text: text, Missed: true, Done: c.Resolved}
			if c.Resolved {
				done = append(done, a)
			} else {
				missed = append(missed, a)
			}
		}
		n := c.Notes()
		if n == nil {
			continue
		}
		for i, t := range n.NextSteps {
			a := action{Call: c, I: i, Text: t, Done: c.Ticked[i]}
			if a.Done {
				done = append(done, a)
			} else if c.Important[i] {
				steps = append(steps, a)
			}
		}
	}
	latest := func(l []action) {
		sort.SliceStable(l, func(i, j int) bool { return l[i].Call.Start.After(l[j].Call.Start) })
	}
	latest(missed)
	latest(done)
	return append(missed, steps...), done
}

// handleResolved marks a missed call followed up (or not).
func (s *Server) handleResolved(w http.ResponseWriter, r *http.Request) {
	done := r.FormValue("done") == "1"
	if _, ok := s.store.Get(r.PathValue("id")); !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Update(r.PathValue("id"), func(c *Call) { c.Resolved = done }); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, s.cfg.Base+"/#actions", http.StatusSeeOther)
}

// handleActions: the open actions now live under the calls on /admin.
func (s *Server) handleActions(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, s.cfg.Base+"/#actions", http.StatusSeeOther)
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	s.lumaMu.Lock()
	s.lumaAt = time.Time{} // Sync re-reads Luma too
	s.lumaMu.Unlock()
	s.syncNow()
	http.Redirect(w, r, s.cfg.Base+"/", http.StatusSeeOther)
}

// --- Connect Google --------------------------------------------------------

func (s *Server) redirectURI() string { return s.cfg.PublicURL + s.cfg.Base + "/admin/google/callback" }

// oauthState signs the time, so a callback is only accepted for a flow
// started here in the last 15 minutes.
func (s *Server) oauthState(t time.Time) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte("oauth:" + ts))
	return ts + "." + hex.EncodeToString(m.Sum(nil))
}

func (s *Server) validState(state string) bool {
	ts, _, ok := strings.Cut(state, ".")
	sec, err := strconv.ParseInt(ts, 10, 64)
	if !ok || err != nil {
		return false
	}
	t := time.Unix(sec, 0)
	return s.now().Sub(t) < 15*time.Minute && hmac.Equal([]byte(state), []byte(s.oauthState(t)))
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ClientID == "" || s.cfg.ClientSecret == "" {
		http.Error(w, "GOOGLE_CLIENT_ID / GOOGLE_CLIENT_SECRET aren't set", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.google.AuthURL(s.redirectURI(), s.oauthState(s.now()), s.cfg.Account), http.StatusSeeOther)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	if e := r.FormValue("error"); e != "" {
		http.Error(w, "Google said: "+e, http.StatusBadRequest)
		return
	}
	if !s.validState(r.FormValue("state")) {
		http.Error(w, "This sign-in link expired; go back to /admin and click Connect Google again.", http.StatusBadRequest)
		return
	}
	email, err := s.google.Exchange(r.FormValue("code"), s.redirectURI(), s.cfg.Account)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	log.Printf("Google connected as %s", email)
	s.syncNow()
	http.Redirect(w, r, s.cfg.Base+"/", http.StatusSeeOther)
}

// --- Extension devices -----------------------------------------------------

func (s *Server) handleNewDevice(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = "Chrome"
	}
	token, err := s.store.NewDevice(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Shown once: only the hash is kept.
	s.render(w, "device.html", map[string]any{"Name": name, "Token": token, "Server": s.cfg.PublicURL + s.cfg.Base})
}

func (s *Server) handleRemoveDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RemoveDevice(r.PathValue("hash")); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.cfg.Base+"/", http.StatusSeeOther)
}

// --- Ingest (the Snoop extension) -----------------------------------------

// ingestReq is what the extension posts: caption lines as they firm up,
// then, when the call ends, its on-device notes.
type ingestReq struct {
	MeetingCode string    `json:"meeting_code"`
	Title       string    `json:"title"`
	StartedAt   time.Time `json:"started_at"`
	Lines       []Line    `json:"lines"`
	Ended       bool      `json:"ended"`
	Notes       *Notes    `json:"notes"`
	Problem     string    `json:"problem"`
	// Counts of what the extension found on Meet's page, and its version.
	Diag       map[string]int `json:"diag"`
	ExtVersion string         `json:"ext_version"`
}

func (s *Server) device(r *http.Request) (Device, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return Device{}, false
	}
	return s.store.Device(token)
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	d, ok := s.device(r)
	if !ok {
		http.Error(w, "unknown device token", http.StatusUnauthorized)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"device": d.Name, "version": s.cfg.Version})
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	d, ok := s.device(r)
	if !ok {
		http.Error(w, "unknown device token", http.StatusUnauthorized)
		return
	}
	var req ingestReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		http.Error(w, "bad JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	id, err := s.ingest(d, req)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errBadIngest) {
			code = http.StatusBadRequest
		}
		http.Error(w, err.Error(), code)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"call": id})
}

var errBadIngest = errors.New("meeting_code and started_at are required")

func (s *Server) ingest(d Device, req ingestReq) (string, error) {
	if meetingCodeFromURL("meet.google.com/"+req.MeetingCode) != req.MeetingCode || req.StartedAt.IsZero() {
		return "", errBadIngest
	}
	now := s.now()
	adHoc := false
	c, ok := s.store.FindByCode(req.MeetingCode, req.StartedAt)
	id := c.ID
	if !ok {
		// No calendar event: someone sent a link. Keyed by when the
		// extension saw the call start, so later posts find it again.
		id = CallID("ext_" + req.MeetingCode + "_" + req.StartedAt.UTC().Format("20060102T1504"))
		adHoc = true
	}
	diag, version := cleanDiag(req.Diag), req.ExtVersion
	if !extVersionRe.MatchString(version) {
		version = ""
	}
	if cur, known := s.store.Get(id); known && !extChanges(&cur, &req, diag, version) {
		// Nothing new (an extension before 0.2.0 sends a call without
		// captions again every 30 seconds): the call's file stays as it is.
		s.logExt(id, "same", fmt.Sprintf("Snoop: the extension sends call %s again with nothing new: not stored (said once)", id))
		return id, nil
	}
	_, err := s.store.Update(id, func(c *Call) {
		if adHoc {
			c.MeetingCode = req.MeetingCode
			if c.Start.IsZero() {
				c.Start = req.StartedAt
			}
			if c.Title == "" || req.Title != "" && strings.HasPrefix(c.Title, "Meet ") {
				c.Title = req.Title
				if c.Title == "" {
					c.Title = "Meet " + req.MeetingCode
				}
			}
		}
		c.ExtLines = mergeLines(c.ExtLines, req.Lines)
		if adHoc {
			end := c.Start.Add(time.Minute)
			if n := len(c.ExtLines); n > 0 && c.ExtLines[n-1].At.After(end) {
				end = c.ExtLines[n-1].At
			}
			if end.After(c.End) {
				c.End = end
			}
		}
		if req.Notes != nil {
			n := *req.Notes
			n.By = "Chrome on-device AI"
			c.ExtNotes = &n
		}
		if req.Ended {
			c.ExtEnded = true
			s.syncNow() // the captions are final: Claude can read them now, not at the next pass
		}
		if req.Problem != "" {
			c.ExtProblem = truncate(req.Problem, 200)
		} else if len(req.Lines) > 0 {
			c.ExtProblem = ""
		}
		if diag != nil {
			c.ExtDiag = diag
		}
		if version != "" {
			c.ExtVersion = version
		}
		c.ExtDevice = d.Name
		c.ExtLastAt = now.UTC()
	})
	switch {
	case err != nil:
	case req.Problem != "":
		s.logExt(id, "problem "+diagText(diag), fmt.Sprintf("Snoop: %s on call %s (extension %s): %s", extNoCaptions, id, version, diagText(diag)))
	case req.Ended:
		s.logExt(id, "ended", fmt.Sprintf("Snoop: the extension left call %s: %d caption line(s) in all", id, len(c.ExtLines)+len(req.Lines)))
	default:
		s.logExt(id, "lines", fmt.Sprintf("Snoop: the extension is sending captions for call %s", id))
	}
	return id, err
}

// mergeLines adds new caption lines, skipping ones already in (the
// extension resends after a network blip), and keeps them in time order.
func mergeLines(have, add []Line) []Line {
	seen := make(map[string]bool, len(have))
	key := func(l Line) string { return l.At.UTC().Truncate(time.Second).String() + "|" + l.Speaker + "|" + l.Text }
	for _, l := range have {
		seen[key(l)] = true
	}
	for _, l := range add {
		l.Text = strings.TrimSpace(l.Text)
		if l.Text == "" || seen[key(l)] {
			continue
		}
		seen[key(l)] = true
		have = append(have, l)
	}
	sortLines(have)
	return have
}

func sortLines(ls []Line) {
	for i := 1; i < len(ls); i++ { // insertion sort: nearly always in order already
		for j := i; j > 0 && ls[j].At.Before(ls[j-1].At); j-- {
			ls[j], ls[j-1] = ls[j-1], ls[j]
		}
	}
}

// --- Routes ----------------------------------------------------------------

// private keeps every Snoop page out of search engines and frames.
var private = web.Private

// Handler serves Snoop's pages, relative to Config.Base (strip that prefix
// before this handler). Admin pages use Snout's admin login; the extension
// authenticates with its device token.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	admin := func(h http.HandlerFunc) http.HandlerFunc { return private(s.requireAdmin(h)) }
	// Snoop's home is Base+"/" (scan.sreday.com/snoop); the old /admin
	// redirects there. The /admin/... action URLs (and the Google OAuth
	// callback registered with Google) stay as they are.
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		u := s.cfg.Base + "/"
		if r.URL.RawQuery != "" {
			u += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, u, http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /admin/call/{id}", admin(s.handleCall))
	mux.HandleFunc("POST /admin/call/{id}/tick/{i}", admin(s.handleTick))
	mux.HandleFunc("POST /admin/call/{id}/important/{i}", admin(s.handleImportant))
	mux.HandleFunc("GET /admin/call/{id}/transcript", admin(s.handleTranscript))
	mux.HandleFunc("POST /admin/call/{id}/correct", admin(s.handleCorrect))
	mux.HandleFunc("POST /admin/call/{id}/draft", admin(s.handleDraft))
	mux.HandleFunc("POST /admin/draft-setup", admin(s.handleDraftSetup))
	mux.HandleFunc("POST /admin/read-setup", admin(s.handleReadSetup))
	mux.HandleFunc("POST /admin/call/{id}/resolved", admin(s.handleResolved))
	mux.HandleFunc("POST /admin/call/{id}/snap", admin(s.handleResolveInSnap))
	mux.HandleFunc("POST /admin/call/{id}/dead", admin(s.handleDead))
	mux.HandleFunc("POST /admin/luma/dead", admin(s.handleDeadLuma))
	mux.HandleFunc("POST /admin/call/{id}/retry", admin(s.handleRetry))
	mux.HandleFunc("POST /admin/call/{id}/read", admin(s.handleReadAnyway))
	mux.HandleFunc("POST /admin/call/{id}/lang", admin(s.handleLang))
	mux.HandleFunc("GET /admin/extension.zip", admin(s.handleExtensionZip))
	mux.HandleFunc("GET /admin/actions", admin(s.handleActions))
	mux.HandleFunc("POST /admin/sync", admin(s.handleSync))
	mux.HandleFunc("GET /admin/google/connect", admin(s.handleConnect))
	mux.HandleFunc("GET /admin/google/callback", admin(s.handleCallback))
	mux.HandleFunc("POST /admin/devices", admin(s.handleNewDevice))
	mux.HandleFunc("POST /admin/devices/{hash}/remove", admin(s.handleRemoveDevice))
	mux.HandleFunc("GET /ping", private(s.handlePing))
	mux.HandleFunc("POST /ingest", private(s.handleIngest))
	mux.HandleFunc("GET /api/claude/queue", private(s.requireClaude(s.handleClaudeQueue)))
	mux.HandleFunc("POST /api/claude/answers", private(s.requireClaude(s.handleClaudeAnswers)))
	mux.HandleFunc("GET /api/claude/mail", private(s.requireClaude(s.handleClaudeMail)))
	mux.HandleFunc("GET /api/claude/calls", private(s.requireClaude(s.handleClaudeCalls)))
	mux.HandleFunc("GET /{$}", admin(s.handleAdmin))
	return mux
}

// Start begins the sync loop. Without a Google OAuth client only the
// extension's captions come in.
func (s *Server) Start() {
	if s.cfg.ClientID == "" || s.cfg.ClientSecret == "" {
		log.Printf("Snoop: GOOGLE_CLIENT_ID/GOOGLE_CLIENT_SECRET not set: only the extension's captions come in")
	}
	go s.loop()
}

// localTime is a <time> the browser rewrites into its own time zone; the
// text is Snoop's zone for when the script doesn't run.
func localTime(t time.Time, tz *time.Location, kind, layout string) template.HTML {
	return template.HTML(fmt.Sprintf(`<time datetime="%s" data-local="%s">%s</time>`,
		t.UTC().Format(time.RFC3339), kind, template.HTMLEscapeString(t.In(tz).Format(layout))))
}

// relDay says how far a day is from today, in calendar days: "today",
// "yesterday", "3 days ago", "tomorrow", "in 5 days".
func relDay(t, now time.Time, tz *time.Location) string {
	day := func(x time.Time) time.Time {
		y, m, d := x.In(tz).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	n := int(day(t).Sub(day(now)).Hours() / 24)
	switch {
	case n == 0:
		return "today"
	case n == -1:
		return "yesterday"
	case n == 1:
		return "tomorrow"
	case n < 0:
		return fmt.Sprintf("%d days ago", -n)
	}
	return fmt.Sprintf("in %d days", n)
}
