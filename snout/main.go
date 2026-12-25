// Command snout (Snout by Badger) is the sponsor lead scanner: sponsors scan attendees'
// badge QR codes (their LinkedIn), and each scan is matched to the event's
// Luma guest list and kept in the order the conversations happened.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/skip2/go-qrcode"
	"github.com/sreday/badger/bridge"
	"github.com/sreday/badger/event"
	"github.com/sreday/badger/ff"
	"github.com/sreday/badger/luma"
	"github.com/sreday/badger/pages"
	"github.com/sreday/badger/pkg"
	"github.com/sreday/badger/pkg/picjob"
	"github.com/sreday/badger/sites"
	"github.com/sreday/badger/snap"
	"github.com/sreday/badger/sniff"
	"github.com/sreday/badger/snitch"
	"github.com/sreday/badger/snoop"
	"github.com/sreday/badger/snore"
	"github.com/sreday/badger/snort"
	"github.com/sreday/badger/snuffle"
	"github.com/sreday/badger/snug/app"
	"github.com/sreday/badger/ui"
	"github.com/sreday/badger/web"
)

var version = "dev"

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets/jsQR.js
var jsQR []byte

//go:embed assets/snout-logo.png
var logoPNG []byte

//go:embed assets/snout-icon.png
var iconPNG []byte

// The Badger logo (hub) and the badger head (every tool's header), cut
// from the logo file with only the background removed.
//
//go:embed assets/badger-logo.webp
var badgerLogo []byte

// The hub draws the logo in two layers, the same pixels split: the badger
// and the word, and the orange frame round the head (which breathes).
//
//go:embed assets/badger-logo-body.webp
var badgerLogoBody []byte

//go:embed assets/badger-frame.webp
var badgerFrame []byte

//go:embed assets/badger-head.png
var badgerHead []byte

// The turning head (head.js): 121 rendered views per size, their angles
// and eye spots, the corners for the header heads, and on the hub the word
// alone with the head on its own layer.
//
//go:embed assets/head/*
var headFS embed.FS

//go:embed assets/badger-logo-word.webp
var badgerLogoWord []byte

// The tab icon: the badger head on a white rounded square, so it shows on
// dark tab bars too.
//
//go:embed assets/badger-favicon.png
var badgerFavicon []byte

//go:embed assets/sw.js
var serviceWorker []byte

// The test badge as printed at the door, one per conference, rendered with
// badger's own pkg.GenerateBadge (no WiFi QR).
//
//go:embed assets/badges/*.jpg
var badgeFS embed.FS

// Config holds the scanner configuration, all from the environment.
type Config struct {
	Host          string
	Port          string
	DataDir       string
	LumaAPIKey    string
	AdminUser     string
	AdminPassword string
	PublicURL     string
	FullAnswers   bool // CSV and lead view include phone + every registration answer
	SMTPAddr      string
	SMTPUser      string
	SMTPPassword  string
	ReplyTo       string
	// StatusPushKey: the site builds' key for PUT /status/push/<brand> (statuspages.go); empty = that address is off.
	StatusPushKey string
}

func loadConfig() Config {
	return Config{
		Host:          envOr("HOST", "0.0.0.0"),
		Port:          envOr("PORT", "8081"),
		DataDir:       envOr("DATA_DIR", "data"),
		LumaAPIKey:    os.Getenv("LUMA_API_KEY"),
		AdminUser:     os.Getenv("ADMIN_USER"),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),
		PublicURL:     strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		StatusPushKey: strings.TrimSpace(os.Getenv("STATUS_PUSH_KEY")),
		FullAnswers:   os.Getenv("FULL_ANSWERS") == "1" || os.Getenv("FULL_ANSWERS") == "true",
		SMTPAddr:      envOr("SMTP_ADDR", "smtp.gmail.com:587"),
		SMTPUser:      os.Getenv("SMTP_USER"),
		SMTPPassword:  os.Getenv("SMTP_PASSWORD"),
		ReplyTo:       envOr("MAIL_REPLY_TO", "mark@sreday.com"),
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
	guests *GuestCache
	secret []byte

	pinMu    sync.Mutex
	pinFails map[string]*pinFail

	siteMu     sync.Mutex
	siteSynced time.Time
	siteErr    error

	now  func() time.Time // the clock; tests move it
	mail Mailer           // nil when SMTP isn't configured

	badger  http.Handler    // Snug at /snug, behind the admin password
	snoop   *snoop.Server   // Snoop at /snoop: a trace of every Meet mark@sreday.com is in
	snap    *snap.Server    // Snap at /snap: loose ends in mark@sreday.com's mail
	snitch  *snitch.Server  // Snitch at /snitch: the team's weekly tasks and work logs
	snore   *snore.Server   // Snore at /snore: speaker prospects near our cities, scouted on Saturdays
	snort   *snort.Server   // Snort at /snort: lineups and certificates
	snuffle *snuffle.Server // Snuffle at /snuffle: the voice remote, behind its own lock

	sniff *sniff.Server // Sniff: questions and feedback per session, at /q, /sniff and /admin/sniff

	mailMu   sync.Mutex
	mailSent map[string][]time.Time // sponsor token -> recent sends, for the rate limit
}

type pinFail struct {
	count int
	until time.Time
}

func newServer(cfg Config) (*Server, error) {
	pages := []string{"admin.html", "pin.html", "scan.html", "dash.html", "hub.html", "log.html"}
	tmpls := make(map[string]*template.Template, len(pages))
	for _, page := range pages {
		t, err := template.New(page).Funcs(toolFuncs).ParseFS(templateFS, "templates/layout.html", "templates/offline.html", "templates/"+page)
		if err == nil {
			t, err = ui.Parse(t)
		}
		if err != nil {
			return nil, fmt.Errorf("parsing template %s: %w", page, err)
		}
		tmpls[page] = t
	}

	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("opening store: %w", err)
	}
	secret, err := loadSecret(filepath.Join(cfg.DataDir, "secret"))
	if err != nil {
		return nil, fmt.Errorf("loading secret: %w", err)
	}

	if err := store.EnsurePINs(); err != nil {
		return nil, fmt.Errorf("giving links PINs: %w", err)
	}

	srv := &Server{
		cfg:      cfg,
		tmpls:    tmpls,
		store:    store,
		guests:   NewGuestCache(cfg.LumaAPIKey, 5*time.Minute),
		secret:   secret,
		pinFails: make(map[string]*pinFail),
		now:      time.Now,
		mailSent: make(map[string][]time.Time),
	}
	// Sniff: its files stay in Snout's data dir, its admin pages behind
	// Snout's login, and it runs on Snout's clock.
	srv.sniff, err = sniff.New(sniff.Config{
		DataDir:    cfg.DataDir,
		LumaAPIKey: cfg.LumaAPIKey,
		PublicURL:  cfg.PublicURL,
		PIN:        os.Getenv("SNIFF_PIN"),
		OldPIN:     os.Getenv("SNIFF_PIN_OLD"),
		Admin:      srv.requireAdmin,
		Now:        func() time.Time { return srv.now() },
	})
	if err != nil {
		return nil, fmt.Errorf("opening Sniff: %w", err)
	}
	if cfg.SMTPUser != "" && cfg.SMTPPassword != "" {
		srv.mail = smtpMailer(cfg.SMTPAddr, cfg.SMTPUser, cfg.SMTPPassword, cfg.ReplyTo)
	}
	// Snug, hosted: the events of Snout's Luma key, and the browser
	// prints the badges on the laptop's printer. No install.
	b, err := app.NewServer(app.Config{Hosted: true, Base: "/snug", LumaKey: cfg.LumaAPIKey, DataDir: cfg.DataDir})
	if err != nil {
		return nil, fmt.Errorf("starting Snug: %w", err)
	}
	srv.badger = http.StripPrefix("/snug", b.Handler())

	// Snoop: its admin pages use the same login; the Snoop extension posts
	// captions to /snoop/ingest with its own device token.
	sc := snoop.ConfigFromEnv()
	sc.Base, sc.PublicURL, sc.DataDir = "/snoop", cfg.PublicURL, cfg.DataDir
	sc.AdminUser, sc.AdminPassword, sc.Version = cfg.AdminUser, cfg.AdminPassword, version
	if srv.snoop, err = snoop.New(sc); err != nil {
		return nil, fmt.Errorf("starting Snoop: %w", err)
	}
	// Snap: the same login; its own Google connection (Gmail read-only).
	pc := snap.ConfigFromEnv()
	pc.Base, pc.DataDir, pc.PublicURL = "/snap", cfg.DataDir, cfg.PublicURL
	pc.AdminUser, pc.AdminPassword, pc.Version = cfg.AdminUser, cfg.AdminPassword, version
	if srv.snap, err = snap.New(pc); err != nil {
		return nil, fmt.Errorf("starting Snap: %w", err)
	}
	// Snoop and Snap talk through the bridge package: each gets the other's
	// narrow view, neither touches the other's data.
	srv.snap.SetCalls(srv.snoop)
	srv.snoop.SetMail(srv.snap)
	// Snitch: the same login for the board; each worker's page has its own
	// link and PIN.
	tc := snitch.ConfigFromEnv()
	tc.Base, tc.DataDir, tc.PublicURL = "/snitch", cfg.DataDir, cfg.PublicURL
	tc.AdminUser, tc.AdminPassword, tc.Version = cfg.AdminUser, cfg.AdminPassword, version
	if srv.snitch, err = snitch.New(tc); err != nil {
		return nil, fmt.Errorf("starting Snitch: %w", err)
	}
	// Snore: the same login; Claude scouts through its own token.
	rc := snore.ConfigFromEnv()
	rc.Base, rc.DataDir, rc.PublicURL = "/snore", cfg.DataDir, cfg.PublicURL
	rc.AdminUser, rc.AdminPassword, rc.Version = cfg.AdminUser, cfg.AdminPassword, version
	rc.Talks = srv.snap.SponsorTalks
	// Who is registered for an event, for Snore's sponsor leads. Snore holds
	// no registration key of its own.
	rc.Guests = func(eventID string) []bridge.Guest {
		var out []bridge.Guest
		for _, g := range srv.guests.Fresh(eventID, 6*time.Hour).Guests() {
			out = append(out, bridge.Guest{Name: g.Name, Email: g.Email, Title: g.Title, Company: g.Company, LinkedIn: g.LinkedIn})
		}
		return out
	}
	if srv.snore, err = snore.New(rc); err != nil {
		return nil, fmt.Errorf("starting Snore: %w", err)
	}
	// Snort: the same login; its own GitHub keys and sheet feed.
	nc := snort.ConfigFromEnv()
	nc.Base, nc.DataDir = "/snort", cfg.DataDir
	nc.AdminUser, nc.AdminPassword, nc.Version = cfg.AdminUser, cfg.AdminPassword, version
	if srv.snort, err = snort.New(nc); err != nil {
		return nil, fmt.Errorf("starting Snort: %w", err)
	}
	// Snuffle: its own lock (one-time code, Face ID); the shared login opens nothing there.
	if srv.snuffle, err = snuffle.New(snuffle.Config{Base: "/snuffle", DataDir: cfg.DataDir, PublicURL: cfg.PublicURL, VoiceURL: os.Getenv("SNUFFLE_VOICE_URL"), CloudURL: os.Getenv("SNUFFLE_CLOUD_URL")}); err != nil {
		return nil, fmt.Errorf("starting Snuffle: %w", err)
	}
	srv.snap.SetLineups(srv.snort)                           // Snap's fixes reach the websites through Snort's push
	srv.snort.SetSpeakerTools(srv.snap, srv.snap, srv.snoop) // the Speakers tab: Snap's mail and sheets, Snoop's Drive
	srv.snort.SetRules(srv.snoop.ScoringRules)               // the Lineups tab: the scoring rules on Drive
	// The Certificates tab: who was checked in on Luma, and Snap's mail log.
	srv.snort.SetCertTools(func(lumaID string) ([]snort.CertGuest, error) {
		if cfg.LumaAPIKey == "" {
			return nil, fmt.Errorf("no Luma key")
		}
		guests, err := luma.GetGuests(lumaID, cfg.LumaAPIKey)
		if err != nil {
			return nil, err
		}
		var out []snort.CertGuest
		for _, g := range guests {
			if !g.CheckedIn {
				continue
			}
			name := strings.TrimSpace(g.FirstName + " " + g.LastName)
			if name == "" {
				name = g.Name
			}
			out = append(out, snort.CertGuest{Name: name, Email: g.Email})
		}
		return out, nil
	}, func(brand, event, outcome string, recipients int, reason string) {
		srv.snap.LogMail(snap.MailEntry{Flow: "certificates", Source: "snort", Brand: brand, Event: event, Outcome: outcome, Recipients: recipients, Reason: reason})
	})
	return srv, nil
}

// loadSecret reads the cookie signing key, creating it on first run so
// sponsor sessions survive restarts.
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
	if name == "pin.html" {
		w.Header().Set("X-Page", "pin") // the service worker doesn't keep this page
	}
	if err := s.tmpls[name].ExecuteTemplate(w, name, data); err != nil {
		log.Printf("Template error: %v", err)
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
			w.Header().Set("WWW-Authenticate", `Basic realm="Snout by Badger"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		web.AdminPassed(r)
		next(w, r)
	}
}

func (s *Server) baseURL(r *http.Request) string { return web.BaseURL(s.cfg.PublicURL, r) }

type sponsorRow struct {
	Sponsor
	Link      string
	DashLink  string // the desktop dashboard: same token and PIN
	Leads     int
	PINDigits []string // one box per digit, so every digit is the same width
}

type eventGroup struct {
	ID       string
	Name     string
	Brand    string // sreday, llmday, platformday: the card's accent
	When     string // "Mon 2 Nov 2026", in the event's time zone
	Day      string // "2"
	Month    string // "Nov"
	Phase    string
	Until    string // when the phase ends, in the event's time zone
	Sponsors []sponsorRow

	Up      bool // upcoming: sponsors can still be added
	Ended   bool // past the Luma end time: the post-conference leads
	Extra   bool // beyond the first three, shown with "Show all"
	CanMail bool
}

// siteSyncEvery is how often the admin page re-reads the sponsor lists on
// the event pages. GitHub allows 60 unauthenticated API calls an hour, and
// a sync uses one per site repo.
const siteSyncEvery = 10 * time.Minute

// syncSiteSponsors keeps a sponsor link for every sponsor listed on an
// upcoming event's page.
func (s *Server) syncSiteSponsors(events []luma.Event, force bool) error {
	s.siteMu.Lock()
	defer s.siteMu.Unlock()
	if !force && time.Since(s.siteSynced) < siteSyncEvery {
		return s.siteErr
	}
	s.siteSynced = time.Now()
	bySite, err := sites.ListSponsors(sites.Repos())
	s.siteErr = err
	// A page we couldn't read looks like "no sponsors", so only remove
	// links when every page was read.
	prune := err == nil
	for _, ev := range events {
		var names []string
		for _, sp := range bySite[ev.APIId] {
			names = append(names, sp.Name)
		}
		added, removed, err := s.store.SyncSiteSponsors(ev, names, prune)
		if err != nil {
			s.siteErr = err
			return err
		}
		if added > 0 || removed > 0 {
			log.Printf("%s: %d sponsor links added, %d removed, from the event page", ev.Name, added, removed)
		}
		if added > 0 {
			go s.guests.Index(ev.APIId)
		}
	}
	return s.siteErr
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{}

	events, err := luma.ListEvents(s.cfg.LumaAPIKey)
	if err != nil {
		data["Error"] = fmt.Sprintf("Failed to fetch events from Luma: %v", err)
	}
	recent := luma.RecentEvents(events)
	data["Events"] = recent

	if err == nil {
		if err := s.syncSiteSponsors(recent, false); err != nil {
			data["SiteError"] = fmt.Sprintf("Some event pages couldn't be read, so their sponsors may be missing: %v", err)
		}
	}

	base := s.baseURL(r)
	now := s.now()
	byEvent := map[string][]sponsorRow{}
	for _, sp := range s.store.Sponsors() {
		link := base + "/s/" + sp.Token
		byEvent[sp.EventID] = append(byEvent[sp.EventID], sponsorRow{Sponsor: sp, Link: link, DashLink: link + "/dashboard", Leads: s.store.LeadCount(sp.Token), PINDigits: strings.Split(sp.PIN, "")})
	}
	group := func(id, name, tz string, start, end time.Time, rows []sponsorRow) eventGroup {
		sort.SliceStable(rows, func(i, j int) bool { return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name) })
		phase, until := phaseLabel(Sponsor{EventStart: start, EventEnd: end, EventTZ: tz}, now)
		g := eventGroup{ID: id, Name: name, Brand: event.Brand(name), Phase: phase, Until: until, Sponsors: rows, CanMail: s.mail != nil}
		if e := end; !e.IsZero() || !start.IsZero() {
			if e.IsZero() {
				e = start.Add(12 * time.Hour)
			}
			g.Ended = now.After(e)
		}
		if !start.IsZero() {
			loc, err := time.LoadLocation(tz)
			if err != nil {
				loc = time.UTC
			}
			t := start.In(loc)
			g.When, g.Day, g.Month = t.Format("Mon 2 Jan 2006"), t.Format("2"), t.Format("Jan")
		}
		return g
	}

	// Upcoming: every Luma event that hasn't closed yet, soonest first.
	var upcoming []eventGroup
	for _, e := range recent {
		start, end := e.Times()
		if g := group(e.APIId, e.Name, e.Timezone, start, end, byEvent[e.APIId]); g.Phase == event.PhaseTest || g.Phase == event.PhaseLive {
			upcoming = append(upcoming, g)
			delete(byEvent, e.APIId)
		}
	}
	// Past: closed events that have sponsor links, most recent first; their
	// CSVs stay downloadable for good.
	var past []eventGroup
	for id, rows := range byEvent {
		sp := rows[0].Sponsor
		past = append(past, group(id, sp.EventName, sp.EventTZ, sp.EventStart, sp.EventEnd, rows))
	}
	sort.Slice(past, func(i, j int) bool {
		return past[i].Sponsors[0].EventStart.After(past[j].Sponsors[0].EventStart)
	})
	for i := range upcoming {
		upcoming[i].Up, upcoming[i].Extra = true, i >= 3
	}
	for i := range past {
		past[i].Extra = i >= 3
	}
	data["Upcoming"] = upcoming
	data["Past"] = past
	data["CanMail"] = s.mail != nil
	data["Flash"] = r.URL.Query().Get("msg")
	s.render(w, "admin.html", data)
}

// phaseLabel returns the phase and when it ends, formatted for people.
func phaseLabel(sp Sponsor, now time.Time) (string, string) {
	if sp.PhaseAt(now) == PhaseDeleted {
		return PhaseDeleted, ""
	}
	return event.Label(sp.window(), sp.EventTZ, now)
}

func (s *Server) handleRefreshSites(w http.ResponseWriter, r *http.Request) {
	events, err := luma.ListEvents(s.cfg.LumaAPIKey)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch events from Luma: %v", err), http.StatusBadGateway)
		return
	}
	s.syncSiteSponsors(luma.RecentEvents(events), true) // errors show on the admin page
	http.Redirect(w, r, "/snout", http.StatusSeeOther)
}

func (s *Server) handleNewPIN(w http.ResponseWriter, r *http.Request) {
	sp, err := s.store.NewPIN(r.PathValue("token"))
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to set PIN: %v", err), http.StatusBadRequest)
		return
	}
	s.pinMu.Lock()
	delete(s.pinFails, sp.Token)
	s.pinMu.Unlock()
	http.Redirect(w, r, "/admin#"+sp.Token, http.StatusSeeOther)
}

func (s *Server) handleAddSponsor(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	eventID := r.FormValue("event_id")
	if name == "" || eventID == "" {
		http.Error(w, "Sponsor name and event are required", http.StatusBadRequest)
		return
	}
	events, err := luma.ListEvents(s.cfg.LumaAPIKey)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch events from Luma: %v", err), http.StatusBadGateway)
		return
	}
	for _, e := range events {
		if e.APIId == eventID {
			if _, err := s.store.AddSponsor(name, e); err != nil {
				http.Error(w, fmt.Sprintf("Failed to save sponsor: %v", err), http.StatusInternalServerError)
				return
			}
			// Warm the guest list so the first scan is instant.
			go s.guests.Index(eventID)
			http.Redirect(w, r, "/snout", http.StatusSeeOther)
			return
		}
	}
	http.Error(w, "Unknown event", http.StatusBadRequest)
}

// handleSponsorReadyLeads exports an event's approved Luma registrations,
// pulled live, in the sheet sponsors get: First name, Last name, Email, Job
// title, Company, LinkedIn, sorted by last name. Once the event's Luma end
// time has passed it is the post-conference sheet, with a Check-in column.
func (s *Server) handleSponsorReadyLeads(w http.ResponseWriter, r *http.Request) {
	eventID := r.PathValue("event")
	events, err := luma.ListEvents(s.cfg.LumaAPIKey)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch events from Luma: %v", err), http.StatusBadGateway)
		return
	}
	var ev luma.Event
	for _, e := range events {
		if e.APIId == eventID {
			ev = e
		}
	}
	_, end := ev.Times()
	if ev.APIId == "" {
		for _, sp := range s.store.Sponsors() {
			if sp.EventID == eventID {
				ev = luma.Event{APIId: eventID, Name: sp.EventName, Timezone: sp.EventTZ}
				end = sp.EventEnd
				if end.IsZero() && !sp.EventStart.IsZero() {
					end = sp.EventStart.Add(12 * time.Hour)
				}
			}
		}
	}
	if ev.APIId == "" {
		http.NotFound(w, r)
		return
	}
	guests, att, post, err := s.readyList(eventID, ev.Name, ev.Timezone, end)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	var b bytes.Buffer
	n, err := WriteSponsorReadyCSV(&b, guests, att, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name := ev.Name
	filename := name + " - sponsor leads (pre-conference)"
	if post {
		filename = name + " - sponsor leads (post-conference)"
	}
	web.SendCSV(w, filename, b.Bytes())
	log.Printf("Sponsor-ready leads downloaded by admin: %s, %d guests (post-conference: %v)", name, n, post)
}

// readyList is an event's approved guests from Luma, and after the event
// (end) their attendance for the Check-in column.
func (s *Server) readyList(eventID, name, tz string, end time.Time) ([]luma.Guest, *Attendance, bool, error) {
	guests, err := luma.GetGuests(eventID, s.cfg.LumaAPIKey)
	if err != nil {
		return nil, nil, false, fmt.Errorf("Failed to fetch guests from Luma: %v", err)
	}
	post := !end.IsZero() && s.now().After(end)
	if !post {
		return guests, nil, false, nil
	}
	site, err := FindEventSite(sites.Repos(), eventID, name)
	if err != nil {
		return nil, nil, false, fmt.Errorf("Couldn't read the event page for speakers and sponsors: %v", err)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" {
		loc = time.UTC
	}
	return guests, &Attendance{Loc: loc, Site: site}, true, nil
}

// sponsorEnd is when a sponsor's event ends (12 hours after the start when
// Luma has no end).
func sponsorEnd(sp *Sponsor) time.Time {
	if sp.EventEnd.IsZero() && !sp.EventStart.IsZero() {
		return sp.EventStart.Add(12 * time.Hour)
	}
	return sp.EventEnd
}

// handleAllLeads is the event's whole leads list for a sponsor who
// purchased it, with their team's ratings and notes on the people they
// scanned: pre-conference until the event ends, post-conference after.
func (s *Server) handleAllLeads(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	now := s.now()
	phase := sp.PhaseAt(now)
	if !sp.PurchasedLeads || phase == PhaseDeleted {
		http.NotFound(w, r)
		return
	}
	guests, att, post, err := s.readyList(sp.EventID, sp.EventName, sp.EventTZ, sponsorEnd(sp))
	if err != nil {
		log.Printf("All leads for %s, %s: %v", sp.Name, sp.EventName, err)
		http.Error(w, "The list isn't available right now. Please try again in a minute.", http.StatusBadGateway)
		return
	}
	// Before scanning goes live there are no real ratings yet, so the
	// pre-conference list is just the registrations: no empty Rating, Note
	// and Scanned by columns (test scans don't belong in it either).
	var notes map[string]LeadNotes
	if phase != event.PhaseTest {
		notes = TeamNotes(sp, s.store.Leads(sp.Token, false, now), NewGuestIndex(guests), s.sponsorDomain(sp))
	}
	var b bytes.Buffer
	n, err := WriteSponsorReadyCSV(&b, guests, att, notes)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	title := fmt.Sprintf("%s - %s - All leads (pre-conference)", sp.EventName, sp.Name)
	if post {
		title = fmt.Sprintf("%s - %s - All leads (post-conference)", sp.EventName, sp.Name)
	}
	web.SendCSV(w, title, b.Bytes())
	log.Printf("All leads downloaded by sponsor: %s, %s, %d guests (post-conference: %v)", sp.Name, sp.EventName, n, post)
}

// handlePurchased ticks or unticks "They purchased leads" on the admin card.
func (s *Server) handlePurchased(w http.ResponseWriter, r *http.Request) {
	if err := s.store.SetPurchasedLeads(r.PathValue("token"), r.FormValue("on") == "1"); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHotIntros exports every lead any sponsor's team rated hot at one
// event, for the organizers' introductions after it.
func (s *Server) handleHotIntros(w http.ResponseWriter, r *http.Request) {
	eventID := r.PathValue("event")
	var intros []HotIntro
	name, tz := "", ""
	for _, sp := range s.store.Sponsors() {
		if sp.EventID != eventID {
			continue
		}
		name, tz = sp.EventName, sp.EventTZ
		for _, l := range s.store.Leads(sp.Token, false, s.now()) {
			intros = append(intros, HotIntro{Sponsor: sp.Name, Lead: l})
		}
	}
	if name == "" {
		http.NotFound(w, r)
		return
	}
	sort.SliceStable(intros, func(i, j int) bool {
		if intros[i].Sponsor != intros[j].Sponsor {
			return strings.ToLower(intros[i].Sponsor) < strings.ToLower(intros[j].Sponsor)
		}
		return intros[i].Lead.ScannedAt.Before(intros[j].Lead.ScannedAt)
	})
	// Who "Peter" on the Imply phone is: the registrants, and each sponsor's
	// website domain from the event page (both optional: without them the
	// raters are left for a double-check).
	guests, err := luma.GetGuests(eventID, s.cfg.LumaAPIKey)
	if err != nil {
		log.Printf("Hot intros for %s: no guest list to match raters: %v", name, err)
	}
	if site, err := FindEventSite(sites.Repos(), eventID, name); err == nil {
		for i := range intros {
			for _, sp := range site.Sponsors {
				if strings.EqualFold(sp.Name, intros[i].Sponsor) {
					if u, err := url.Parse(sp.URL); err == nil {
						intros[i].Domain = baseDomain(u.Hostname())
					}
				}
			}
		}
	}
	var b bytes.Buffer
	if err := WriteHotIntrosCSV(&b, intros, s.guests.Fresh(eventID, time.Minute), guests, tz, name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	filename := strings.NewReplacer(`"`, "", "/", "-", "\\", "-").Replace(name+" - hot intros") + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes())
	log.Printf("Hot intros downloaded by admin: %s", name)
}

func (s *Server) handleAdminExport(w http.ResponseWriter, r *http.Request) {
	sp, ok := s.store.Sponsor(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.writeExport(w, sp, "admin")
}

// --- Sponsor -------------------------------------------------------------

func (s *Server) sessionCookieName(sp *Sponsor) string {
	return "bs_" + sp.Token[:8]
}

func (s *Server) sessionValue(sp *Sponsor) string {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(sp.Token + ":" + sp.PIN))
	return hex.EncodeToString(mac.Sum(nil))
}

// sponsor resolves the token in the URL and checks the PIN cookie.
func (s *Server) sponsor(r *http.Request) (*Sponsor, bool, bool) {
	sp, ok := s.store.Sponsor(r.PathValue("token"))
	if !ok {
		return nil, false, false
	}
	c, err := r.Cookie(s.sessionCookieName(sp))
	authed := err == nil && sp.PIN != "" && hmac.Equal([]byte(c.Value), []byte(s.sessionValue(sp)))
	return sp, true, authed
}

func (s *Server) handleSponsorPage(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	data := map[string]any{"Sponsor": sp}
	if sp.PhaseAt(s.now()) == PhaseDeleted {
		data["Deleted"] = true
		s.render(w, "pin.html", data)
		return
	}
	if !authed {
		s.render(w, "pin.html", data)
		return
	}
	phase, until := phaseLabel(*sp, s.now())
	data["Phase"], data["Until"] = phase, until
	data["CanMail"] = s.mail != nil
	data["Brand"] = event.Brand(sp.EventName)
	s.render(w, "scan.html", data)
}

// handleDashboard is the desktop view of a sponsor's leads: the same link
// and PIN as the scanner, read-only, refreshing itself while it's open.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	data := map[string]any{"Sponsor": sp, "Next": "dashboard"}
	if sp.PhaseAt(s.now()) == PhaseDeleted {
		data["Deleted"] = true
		s.render(w, "pin.html", data)
		return
	}
	if !authed {
		s.render(w, "pin.html", data)
		return
	}
	phase, until := phaseLabel(*sp, s.now())
	data["Phase"], data["Until"] = phase, until
	data["Brand"] = event.Brand(sp.EventName)
	_, data["Badge"] = event.Conference(sp.EventName)
	if sp.PurchasedLeads {
		data["AllLeads"] = "Download pre-conference leads"
		if end := sponsorEnd(sp); !end.IsZero() && s.now().After(end) {
			data["AllLeads"] = "Download post-conference leads"
			data["PostLeads"] = true // first visit after the event: spotlight on this button (dash.html)
		}
	}
	if !sp.EventStart.IsZero() {
		data["When"] = localDate(sp.EventStart, sp.EventTZ)
	}
	s.render(w, "dash.html", data)
}

func (s *Server) handlePIN(w http.ResponseWriter, r *http.Request) {
	sp, ok, _ := s.sponsor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// The dashboard sends people back to itself; anything else goes to the scanner.
	next, back := "", "/s/"+sp.Token
	if r.FormValue("next") == "dashboard" {
		next, back = "dashboard", back+"/dashboard"
	}

	s.pinMu.Lock()
	f := s.pinFails[sp.Token]
	if f != nil && time.Now().Before(f.until) {
		s.pinMu.Unlock()
		s.render(w, "pin.html", map[string]any{"Sponsor": sp, "Next": next, "Error": "Too many attempts. Try again in a few minutes."})
		return
	}
	s.pinMu.Unlock()

	if sp.PIN == "" {
		s.render(w, "pin.html", map[string]any{"Sponsor": sp, "Next": next})
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(r.FormValue("pin"))), []byte(sp.PIN)) != 1 {
		s.pinMu.Lock()
		if f == nil {
			f = &pinFail{}
			s.pinFails[sp.Token] = f
		}
		f.count++
		if f.count >= 5 {
			f.count = 0
			f.until = time.Now().Add(10 * time.Minute)
		}
		s.pinMu.Unlock()
		s.render(w, "pin.html", map[string]any{"Sponsor": sp, "Next": next, "Error": "Wrong PIN."})
		return
	}

	s.pinMu.Lock()
	delete(s.pinFails, sp.Token)
	s.pinMu.Unlock()
	s.store.Touch(sp.Token, s.now())

	http.SetCookie(w, &http.Cookie{
		Name:     s.sessionCookieName(sp),
		Value:    s.sessionValue(sp),
		Path:     "/s/" + sp.Token,
		MaxAge:   60 * 60 * 24 * 30,
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// LeadView is what the scanner page shows for a lead.
type LeadView struct {
	ScanID    string        `json:"scan_id"`
	ScannedAt time.Time     `json:"scanned_at"`
	ScannedBy string        `json:"scanned_by"`
	Matched   bool          `json:"matched"`
	Name      string        `json:"name"`
	Title     string        `json:"title"`
	Company   string        `json:"company"`
	LinkedIn  string        `json:"linkedin"`
	Rating    string        `json:"rating"` // the viewer's own rating (the team's for old pages)
	Note      string        `json:"note"`   // the viewer's own note (everyone's for old pages)
	Team      string        `json:"team"`   // the team rating: hot, unsure, cold, split or ""
	Takes     []Take        `json:"takes"`  // everyone's ratings and notes
	Email     string        `json:"email,omitempty"`
	Phone     string        `json:"phone,omitempty"`
	Answers   []luma.Answer `json:"answers,omitempty"`
	ExpiresAt time.Time     `json:"expires_at,omitzero"` // test leads only
}

// viewLead is a lead as one person sees it: me is the phone's "Scanning
// as" name or "Dashboard", whose own take fills Rating and Note. Without a
// name (an old page) they're the team's. Phones see only their own take,
// so nobody is swayed by a colleague's rating; everyone's ratings and notes
// are on the dashboard.
func (s *Server) viewLead(l Lead, ix *GuestIndex, me string) LeadView {
	v := LeadView{
		ScanID:    l.ScanID,
		ScannedAt: l.ScannedAt,
		ScannedBy: l.ScannedBy,
		Rating:    l.Rating,
		Note:      l.Note,
		Team:      l.Rating,
		Takes:     append([]Take{}, l.Takes...),
	}
	if me != "" {
		v.Rating, v.Note = "", ""
		for _, t := range l.Takes {
			if strings.EqualFold(t.By, me) {
				v.Rating, v.Note = t.Rating, t.Note
			}
		}
		if !strings.EqualFold(me, "Dashboard") {
			v.Team, v.Takes = "", []Take{}
		}
	}
	if l.Test {
		v.ExpiresAt = l.ReceivedAt.Add(testLeadTTL)
	}
	event := ""
	if sp, ok := s.store.Sponsor(l.Sponsor); ok {
		event = sp.EventName
	}
	if g, ok := lookupFor(ix, l.Key, event); ok {
		v.Matched = true
		v.Name, v.Title, v.Company, v.LinkedIn, v.Email = g.Name, g.Title, g.Company, g.LinkedIn, g.Email
		if s.cfg.FullAnswers {
			v.Phone, v.Answers = g.Phone, g.ExtraAnswers()
		}
		return v
	}
	switch l.Key.Kind {
	case "linkedin":
		v.LinkedIn = "https://www.linkedin.com/in/" + l.Key.Value
		v.Name = "linkedin.com/in/" + l.Key.Value
	case "email":
		v.Name = l.Key.Value
	default:
		v.Name = "Luma guest " + l.Key.Value
	}
	return v
}

// identity is the per-sponsor deduplication key: the Luma guest when the scan
// matched one, so a badge scan and a ticket scan of one person collapse.
func identity(k ScanKey, ix *GuestIndex) string {
	if g, ok := ix.Lookup(k); ok {
		return "guest:" + g.ID
	}
	return k.String()
}

type syncOp struct {
	Op        string    `json:"op"` // "scan" or "update"
	ScanID    string    `json:"scan_id"`
	Raw       string    `json:"raw"`
	ScannedAt time.Time `json:"scanned_at"`
	ScannedBy string    `json:"scanned_by"`
	Rating    string    `json:"rating"`
	Note      string    `json:"note"`
}

type syncResult struct {
	ScanID string    `json:"scan_id"`
	Status string    `json:"status"` // "ok", "duplicate", "unreadable", "closed", "error"
	Lead   *LeadView `json:"lead,omitempty"`
}

// handleSync applies the page's queued scans and updates, in order.
// Every op is idempotent, so the page can safely resend after a timeout.
func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		Ops []syncOp `json:"ops"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	now := s.now().UTC()
	if sp.PhaseAt(now) == PhaseDeleted {
		http.Error(w, "No longer available", http.StatusGone)
		return
	}
	s.store.Touch(sp.Token, now)
	liveFrom, closesAt := sp.Window()
	// Scans made before closing still count when the phone was offline and
	// syncs late, up to a day after.
	open := closesAt.IsZero() || now.Before(closesAt.Add(event.LateSync))

	ix := s.guests.Index(sp.EventID)
	results := make([]syncResult, 0, len(req.Ops))
	for _, op := range req.Ops {
		if op.ScanID == "" || len(op.ScanID) > 64 {
			results = append(results, syncResult{ScanID: op.ScanID, Status: "error"})
			continue
		}
		switch op.Op {
		case "scan":
			key, ok := ParseScan(op.Raw)
			if !ok {
				results = append(results, syncResult{ScanID: op.ScanID, Status: "unreadable"})
				continue
			}
			scannedAt := op.ScannedAt.UTC()
			// Trust the device clock for ordering (scans may arrive late from
			// an offline queue), unless it is clearly wrong.
			if scannedAt.IsZero() || scannedAt.After(now.Add(5*time.Minute)) || scannedAt.Before(now.AddDate(0, 0, -7)) {
				scannedAt = now
			}
			if !open || (!closesAt.IsZero() && !scannedAt.Before(closesAt)) {
				results = append(results, syncResult{ScanID: op.ScanID, Status: "closed"})
				continue
			}
			lead, dup, err := s.store.AddScan(sp, Lead{
				// A scan made before the live window is a test scan, even
				// when it reaches us later from an offline queue.
				Test:       !liveFrom.IsZero() && scannedAt.Before(liveFrom),
				ScanID:     op.ScanID,
				ScannedAt:  scannedAt,
				ScannedBy:  truncate(op.ScannedBy, 100),
				Raw:        truncate(op.Raw, 500),
				Key:        key,
				Identity:   identity(key, ix),
				ReceivedAt: now,
			})
			if err != nil {
				log.Printf("Storing scan for %s: %v", sp.Name, err)
				results = append(results, syncResult{ScanID: op.ScanID, Status: "error"})
				continue
			}
			v := s.viewLead(lead, ix, author(op.ScannedBy))
			status := "ok"
			if dup {
				status = "duplicate"
			}
			results = append(results, syncResult{ScanID: op.ScanID, Status: status, Lead: &v})
		case "update":
			if !open {
				results = append(results, syncResult{ScanID: op.ScanID, Status: "closed"})
				continue
			}
			by := author(op.ScannedBy)
			lead, err := s.store.UpdateLead(sp, op.ScanID, by, truncate(op.Rating, 20), truncate(op.Note, 2000), now)
			if err != nil {
				results = append(results, syncResult{ScanID: op.ScanID, Status: "error"})
				continue
			}
			v := s.viewLead(lead, ix, by)
			results = append(results, syncResult{ScanID: op.ScanID, Status: "ok", Lead: &v})
		default:
			results = append(results, syncResult{ScanID: op.ScanID, Status: "error"})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"results": results})
}

// author is who a change is from: the phone's name, or "No name".
func author(name string) string {
	if name = truncate(name, 100); name == "" {
		return noName
	}
	return name
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Server) handleLeads(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	now := s.now()
	phase := sp.PhaseAt(now)
	if phase == PhaseDeleted {
		http.Error(w, "No longer available", http.StatusGone)
		return
	}
	ix := s.guests.Index(sp.EventID)
	leads := s.store.Leads(sp.Token, phase == event.PhaseTest, now)
	// ?by= is who's looking (phone name or "Dashboard"): their own take
	// comes back as rating and note.
	me := ""
	if q := r.URL.Query(); q.Has("by") {
		me = author(q.Get("by"))
	}
	views := make([]LeadView, 0, len(leads))
	for _, l := range leads {
		views = append(views, s.viewLead(l, ix, me))
	}
	// The dashboard shows full names: "Mark" from a phone is Mark Smith
	// when he's the only registered Mark from this sponsor.
	if strings.EqualFold(me, "Dashboard") {
		guests, domain, full := ix.Guests(), s.sponsorDomain(sp), map[string]string{}
		for i := range views {
			for j, t := range views[i].Takes {
				if _, ok := full[t.By]; !ok {
					full[t.By] = FindRater(t.By, sp.Name, domain, guests).Name
				}
				if n := full[t.By]; n != "" {
					views[i].Takes[j].By = n
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"leads": views, "phase": phase})
}

// sponsorDomain is the sponsor's website domain from the event page, or ""
// when the page can't be read (the event page is cached for 10 minutes).
func (s *Server) sponsorDomain(sp *Sponsor) string {
	site, err := FindEventSite(sites.Repos(), sp.EventID, sp.EventName)
	if err != nil {
		return ""
	}
	for _, x := range site.Sponsors {
		if strings.EqualFold(x.Name, sp.Name) {
			if u, err := url.Parse(x.URL); err == nil {
				return baseDomain(u.Hostname())
			}
		}
	}
	return ""
}

// handleTeam lists the full names of the sponsor's registered people, for
// the phone's "Who's scanning?" suggestions. Names only, own sponsor only.
func (s *Server) handleTeam(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	names := TeamNames(s.guests.Index(sp.EventID).Guests(), sp.Name, s.sponsorDomain(sp))
	if names == nil {
		names = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"names": names})
}

// handleHistory downloads the scanning history: every scan, rating and
// note by everyone on the team, in order.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	now := s.now()
	phase := sp.PhaseAt(now)
	if phase == PhaseDeleted {
		http.Error(w, "No longer available", http.StatusGone)
		return
	}
	test := phase == event.PhaseTest
	var b bytes.Buffer
	if err := WriteHistoryCSV(&b, sp, s.store.History(sp.Token, test, now), s.store.Leads(sp.Token, test, now), s.guests.Index(sp.EventID)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name := fmt.Sprintf("%s - %s - Scanning history", sp.EventName, sp.Name)
	if test {
		name = "TEST - " + name
	}
	filename := strings.NewReplacer(`"`, "", "/", "-", "\\", "-").Replace(name) + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes())
	log.Printf("Scanning history downloaded by sponsor: %s, %s (%s)", sp.Name, sp.EventName, sp.Token[:8])
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	s.writeExport(w, sp, "sponsor")
}

// writeExport sends the CSV and logs who took it (the sponsor or an
// admin), so there's a record of where attendee data went.
func (s *Server) writeExport(w http.ResponseWriter, sp *Sponsor, by string) {
	csvData, filename, err := s.exportCSV(sp)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errDeleted) {
			code = http.StatusGone
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(csvData)
	log.Printf("CSV downloaded by %s: %s, %s (%s)", by, sp.Name, sp.EventName, sp.Token[:8])
}

var errDeleted = errors.New("no longer available")

// exportCSV builds a sponsor's CSV: the test leads during test mode, the
// real ones after.
func (s *Server) exportCSV(sp *Sponsor) ([]byte, string, error) {
	now := s.now()
	phase := sp.PhaseAt(now)
	if phase == PhaseDeleted {
		return nil, "", errDeleted
	}
	// Re-match against a fresh guest list so late registrations and
	// LinkedIn fixes land in the export.
	ix := s.guests.Fresh(sp.EventID, time.Minute)
	name := fmt.Sprintf("%s - %s - Leads Scanned", sp.EventName, sp.Name)
	if phase == event.PhaseTest {
		name = "TEST - " + name
	}
	filename := strings.NewReplacer(`"`, "", "/", "-", "\\", "-").Replace(name) + ".csv"
	var b bytes.Buffer
	if err := WriteCSV(&b, sp, s.store.Leads(sp.Token, phase == event.PhaseTest, now), ix, s.sponsorDomain(sp), s.cfg.FullAnswers); err != nil {
		return nil, "", err
	}
	return b.Bytes(), filename, nil
}

// emailCSV sends a sponsor's CSV to one address, at most 10 times an hour
// per link.
func (s *Server) emailCSV(sp *Sponsor, to, cc, link string) error {
	if s.mail == nil {
		return errors.New("email isn't set up")
	}
	if liveFrom, _ := sp.Window(); sp.PhaseAt(s.now()) == event.PhaseTest {
		return fmt.Errorf("emailing opens %s, 6 hours before the event; test mode can't send emails", event.LocalTime(liveFrom, sp.EventTZ))
	}
	addr, err := mail.ParseAddress(strings.TrimSpace(to))
	if err != nil {
		return errors.New("that doesn't look like an email address")
	}
	var ccs []string
	for _, c := range strings.FieldsFunc(cc, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		a, err := mail.ParseAddress(c)
		if err != nil {
			return fmt.Errorf("%q in CC doesn't look like an email address", c)
		}
		if !strings.EqualFold(a.Address, addr.Address) {
			ccs = append(ccs, a.Address)
		}
	}
	if len(ccs) > 10 {
		return errors.New("at most 10 people in CC")
	}
	now := s.now()
	s.mailMu.Lock()
	var recent []time.Time
	for _, t := range s.mailSent[sp.Token] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if len(recent) >= 10 {
		s.mailMu.Unlock()
		return errors.New("too many emails this hour; download the CSV instead")
	}
	s.mailSent[sp.Token] = append(recent, now)
	s.mailMu.Unlock()

	csvData, filename, err := s.exportCSV(sp)
	if err != nil {
		return err
	}
	phase := sp.PhaseAt(now)
	ix := s.guests.Index(sp.EventID)
	leads := s.store.Leads(sp.Token, phase == event.PhaseTest, now)
	report := teamReport(sp, leads, now, ix.Len())
	hotText, hotHTML := hotLeads(leads, ix, sp.EventName)
	tail := ""
	if phase == event.PhaseTest {
		tail += "\nThese are test scans. They will be reset before the event.\n"
	}
	if phase != event.PhaseClosed {
		tail += fmt.Sprintf("\nYour scanner link: %s\nPIN: %s\nEveryone on your team can use the same link and PIN, each with their own name.\n", link, sp.PIN)
	} else {
		tail += fmt.Sprintf("\nYour leads on a computer: %s/dashboard (PIN %s)\n", link, sp.PIN)
	}
	tail += "\nQuestions? Just reply to this email. The list is attached.\n"
	tail += "\n" + signature(sp.EventName) + "\n"
	body := report + hotText + tail
	htmlBody := `<div style="font-family:Arial,Helvetica,sans-serif;font-size:14px;line-height:1.5;color:#141c25">` +
		textToHTML(report) + hotHTML + textToHTML(tail) + `</div>`

	// Every email for this sponsor link replies to the one before, so they
	// stay in one thread.
	cur, _ := s.store.Sponsor(sp.Token)
	m := Mail{
		To:        addr.Address,
		Cc:        ccs,
		Subject:   fmt.Sprintf("%s Team Lead Scanning - %s", sp.Name, sp.EventName),
		MessageID: newMessageID(s.cfg.SMTPUser),
		Body:      body,
		HTML:      htmlBody,
		Filename:  filename,
		CSV:       csvData,
	}
	root := m.MessageID
	if cur != nil && cur.MailRoot != "" {
		root = cur.MailRoot
		m.InReplyTo = cur.MailLast
		m.References = cur.MailRoot
		if cur.MailLast != cur.MailRoot {
			m.References += " " + cur.MailLast
		}
	}
	entry := snap.MailEntry{Flow: "lead-csv", Source: "snout", Event: sp.EventName, Recipients: 1 + len(ccs), Subject: m.Subject,
		Search: "rfc822msgid:" + strings.Trim(m.MessageID, "<>")}
	if err := s.mail(m); err != nil {
		entry.Outcome, entry.Reason = "failed", err.Error()
		s.snap.LogMail(entry)
		return err
	}
	entry.Outcome = "sent"
	s.snap.LogMail(entry)
	if err := s.store.SetMailThread(sp.Token, root, m.MessageID); err != nil {
		log.Printf("Saving mail thread for %s: %v", sp.Name, err)
	}
	return nil
}

// teamReport is the top of the email: the event's registrations, then how
// the sponsor's team is doing. The registrations come first so a sponsor
// never mistakes their team's scan count for the event's attendance.
func teamReport(sp *Sponsor, leads []Lead, now time.Time, registered int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hey %s Team,\n\n", sp.Name)
	// While the event is on (or still to come) the numbers are a snapshot;
	// once scanning has closed they're final.
	if sp.PhaseAt(now) == event.PhaseClosed {
		fmt.Fprintf(&b, "Here's how your team did at %s.\n\n", sp.EventName)
	} else {
		fmt.Fprintf(&b, "Here's how your team is doing at %s, as of right now.\n\n", sp.EventName)
	}
	if registered > 0 {
		fmt.Fprintf(&b, "The event: (%d attendees registered).\n", registered)
	}
	b.WriteString("The list shows only people scanned by your team at the conference.\n\n")
	if len(leads) == 0 {
		b.WriteString("No conversations scanned yet. Open your scanner link and scan a badge to get started.\n")
		return b.String()
	}
	hot, unsure, cold, split, notes := 0, 0, 0, 0, 0
	for _, l := range leads {
		switch l.Rating {
		case "hot":
			hot++
		case "unsure":
			unsure++
		case "cold":
			cold++
		case RatingSplit:
			split++
		}
		if strings.TrimSpace(l.Note) != "" {
			notes++
		}
	}
	n := len(leads)
	splits := ""
	if split > 0 {
		splits = fmt.Sprintf(", %d split (your team rated them differently)", split)
	}
	fmt.Fprintf(&b, "%d %s scanned by your team: %d hot, %d not sure, %d cold%s, %d unrated, %d with a note.\n",
		n, web.Plural(n, "conversation", "conversations"), hot, unsure, cold, splits, n-hot-unsure-cold-split, notes)
	return b.String()
}

// signature signs the email as the conference's team.
func signature(eventName string) string {
	n := strings.ToLower(eventName)
	switch {
	case strings.Contains(n, "llmday") && strings.Contains(n, "prompt engineering"):
		return "LLMday & PEC Team"
	case strings.Contains(n, "prompt engineering"):
		return "PEC Team"
	case strings.Contains(n, "llmday"):
		return "LLMday Team"
	case strings.Contains(n, "platformday"):
		return "PLATFORMday Team"
	default:
		return "SREday Team"
	}
}

// localDate formats t's date in the event's time zone, e.g. "31 Jan 2027".
func localDate(t time.Time, tz string) string {
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" {
		loc = time.UTC
	}
	return t.In(loc).Format("2 Jan 2006")
}

// hotLeads lists the leads someone rated hot, as "John Smith, CTO at Acme -
// john@acme.com - Notes: (note)" with the name linked to their LinkedIn. It
// returns the plain-text and HTML versions.
func hotLeads(leads []Lead, ix *GuestIndex, event string) (string, string) {
	var t, h strings.Builder
	n := 0
	for _, l := range leads {
		if !l.hasRating("hot") {
			continue
		}
		name, title, company, email, linkedin := "", "", "", "", ""
		if g, ok := lookupFor(ix, l.Key, event); ok {
			name, title, company, email, linkedin = g.Name, g.Title, g.Company, g.Email, g.LinkedIn
		} else {
			switch l.Key.Kind {
			case "linkedin":
				linkedin = "https://www.linkedin.com/in/" + l.Key.Value
				name = "linkedin.com/in/" + l.Key.Value
			case "email":
				email, name = l.Key.Value, l.Key.Value
			default:
				name = "Luma guest " + l.Key.Value
			}
		}
		if n == 0 {
			t.WriteString("\n🔥 Hot leads registered:\n")
			h.WriteString(`<p style="margin:16px 0 6px">🔥 Hot leads registered:</p><ul style="margin:0;padding-left:20px">`)
		}
		n++
		role := ""
		switch {
		case title != "" && company != "":
			role = title + " at " + company
		case title != "":
			role = title
		default:
			role = company
		}
		t.WriteString("- " + name)
		h.WriteString("<li>")
		if linkedin != "" {
			t.WriteString(" (" + linkedin + ")")
			fmt.Fprintf(&h, `<a href="%s" style="color:#0a66c2;font-weight:bold;text-decoration:none">%s</a>`, html.EscapeString(linkedin), html.EscapeString(name))
		} else {
			fmt.Fprintf(&h, "<b>%s</b>", html.EscapeString(name))
		}
		if role != "" {
			t.WriteString(", " + role)
			h.WriteString(", " + html.EscapeString(role))
		}
		if email != "" && email != name {
			t.WriteString(" - " + email)
			fmt.Fprintf(&h, ` - <a href="mailto:%s" style="color:#141c25">%s</a>`, html.EscapeString(email), html.EscapeString(email))
		}
		if note := strings.TrimSpace(l.Note); note != "" {
			t.WriteString(" - Notes: (" + note + ")")
			h.WriteString(" - Notes: (" + html.EscapeString(note) + ")")
		}
		t.WriteString("\n")
		h.WriteString("</li>")
	}
	if n > 0 {
		h.WriteString("</ul>")
	}
	return t.String(), h.String()
}

// textToHTML escapes plain text for the HTML email, keeping line breaks,
// indentation and making links clickable.
func textToHTML(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		indent := len(line) - len(strings.TrimLeft(line, " "))
		esc := html.EscapeString(strings.TrimLeft(line, " "))
		esc = urlRe.ReplaceAllString(esc, `<a href="$0">$0</a>`)
		b.WriteString(strings.Repeat("&nbsp;", indent) + esc + "<br>\n")
	}
	return b.String()
}

var urlRe = regexp.MustCompile(`https?://[^\s<]+`)

func (s *Server) handleEmail(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var req struct {
		To string `json:"to"`
		Cc string `json:"cc"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if err := s.emailCSV(sp, req.To, req.Cc, s.baseURL(r)+"/s/"+sp.Token); err != nil {
		log.Printf("Email for %s: %v", sp.Name, err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminEmail(w http.ResponseWriter, r *http.Request) {
	sp, ok := s.store.Sponsor(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	msg := "Sent " + sp.Name + "'s leads to " + r.FormValue("to")
	if err := s.emailCSV(sp, r.FormValue("to"), r.FormValue("cc"), s.baseURL(r)+"/s/"+sp.Token); err != nil {
		msg = "Couldn't email " + sp.Name + "'s leads: " + err.Error()
	}
	http.Redirect(w, r, "/admin?msg="+url.QueryEscape(msg)+"#"+sp.Token, http.StatusSeeOther)
}

// handleQR serves a QR code of a sponsor's scanner link, so a sponsor can
// open it by scanning the admin screen. ?size= picks the pixel size.
func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	sp, ok := s.store.Sponsor(r.PathValue("token"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	size := 256
	if n, err := strconv.Atoi(r.URL.Query().Get("size")); err == nil && n >= 64 && n <= 2048 {
		size = n
	}
	png, err := qrcode.Encode(s.baseURL(r)+"/s/"+sp.Token, qrcode.Medium, size)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Write(png)
}

// handleSponsorQR is the QR code to the sponsor's own scanner link, for
// the dashboard's setup steps.
func (s *Server) handleSponsorQR(w http.ResponseWriter, r *http.Request) {
	sp, ok, authed := s.sponsor(r)
	if !ok || !authed {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	png, err := qrcode.Encode(s.baseURL(r)+"/s/"+sp.Token, qrcode.Medium, 512)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Write(png)
}

// handleTestBadge serves one conference's test badge for the dashboard.
func (s *Server) handleTestBadge(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSuffix(r.PathValue("file"), ".jpg")
	data, err := badgeFS.ReadFile("assets/badges/test-badge-" + slug + ".jpg")
	if err != nil || strings.ContainsAny(slug, "/.") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(data)
}

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(serviceWorker)
}

// cleanup drops test leads older than an hour, every hour. Real leads are
// kept indefinitely.
func (s *Server) cleanup() {
	for {
		if n, err := s.store.DeleteExpired(s.now()); err != nil {
			log.Printf("Deleting expired leads: %v", err)
		} else if n > 0 {
			log.Printf("Deleted the leads of %d sponsor links", n)
		}
		if !web.Sleep(time.Hour) {
			return
		}
	}
}

func (s *Server) handleLogo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(logoPNG)
}

// handleIcon serves the badger head, the tab and home-screen icon.
func (s *Server) handleIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(iconPNG)
}

func (s *Server) handleJSQR(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(jsQR)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	// Every app lives at scan.sreday.com/<app>: /snout, /snug, /sniff,
	// /snoop. The old homes (/admin, /badger, /snoop/admin) redirect; the
	// action URLs under /admin/... stay as they are.
	mux.HandleFunc("GET /snout", s.requireAdmin(s.handleAdmin))
	mux.HandleFunc("GET /admin", movedTo("/snout"))
	mux.HandleFunc("POST /admin/sponsors", s.requireAdmin(s.handleAddSponsor))
	mux.HandleFunc("POST /admin/refresh", s.requireAdmin(s.handleRefreshSites))
	mux.HandleFunc("POST /admin/pin/{token}", s.requireAdmin(s.handleNewPIN))
	mux.HandleFunc("POST /admin/purchased/{token}", s.requireAdmin(s.handlePurchased))
	mux.HandleFunc("GET /admin/export/{token}", s.requireAdmin(s.handleAdminExport))
	mux.HandleFunc("GET /admin/sponsor-leads/{event}", s.requireAdmin(s.handleSponsorReadyLeads))
	mux.HandleFunc("GET /admin/hot-intros/{event}", s.requireAdmin(s.handleHotIntros))
	mux.HandleFunc("GET /admin/qr/{token}", s.requireAdmin(s.handleQR))
	mux.HandleFunc("POST /admin/email/{token}", s.requireAdmin(s.handleAdminEmail))
	mux.HandleFunc("/snug/", s.requireAdmin(web.Private(s.badger.ServeHTTP)))
	// Snug was at /badger: door laptops may still have pages, bookmarks and
	// offline check-ins pointing there. 308 keeps POSTs (queued check-ins)
	// as POSTs.
	mux.HandleFunc("/badger/", func(w http.ResponseWriter, r *http.Request) {
		u := *r.URL
		u.Path = "/snug/" + strings.TrimPrefix(r.URL.Path, "/badger/")
		http.Redirect(w, r, u.RequestURI(), http.StatusPermanentRedirect)
	})
	mux.HandleFunc("GET /badger", movedTo("/snug/"))
	mux.Handle("/snoop/", http.StripPrefix("/snoop", s.snoop.Handler()))
	mux.HandleFunc("GET /snoop", movedTo("/snoop/"))
	mux.Handle("/snap/", http.StripPrefix("/snap", s.snap.Handler()))
	mux.HandleFunc("GET /snap", movedTo("/snap/"))
	mux.Handle("/snitch/", http.StripPrefix("/snitch", s.snitch.Handler()))
	mux.HandleFunc("GET /snitch", movedTo("/snitch/"))
	mux.Handle("/snore/", http.StripPrefix("/snore", s.snore.Handler()))
	mux.HandleFunc("GET /snore", movedTo("/snore/"))
	mux.Handle("/snort/", http.StripPrefix("/snort", s.snort.Handler()))
	mux.HandleFunc("GET /snort", movedTo("/snort/"))
	// Filmforum practice app (its own data, elsewhere): addresses only, see ff/.
	mux.Handle("/ff/", http.StripPrefix("/ff", ff.Moved("https://f-network.eu/jury"))) // the app moved to Filmforum's own domain; to go back: ff.Handler(os.Getenv("FF_UPSTREAM"))
	s.sniff.Register(mux)
	mux.HandleFunc("GET /snuffle", movedTo("/snuffle/"))
	mux.Handle("/snuffle/", http.StripPrefix("/snuffle", s.snuffle.Handler()))
	mux.HandleFunc("GET /snug", movedTo("/snug/"))
	mux.HandleFunc("GET /t/{event}", web.Private(s.handleTestTicket))
	mux.HandleFunc("GET /t/{event}/link.png", web.Private(s.handleTestTicketLink))
	mux.HandleFunc("GET /s/{token}", web.Private(s.handleSponsorPage))
	mux.HandleFunc("GET /s/{token}/dashboard", web.Private(s.handleDashboard))
	mux.HandleFunc("GET /s/{token}/qr.png", web.Private(s.handleSponsorQR))
	mux.HandleFunc("POST /s/{token}/pin", web.Private(s.handlePIN))
	mux.HandleFunc("POST /s/{token}/sync", web.Private(s.handleSync))
	mux.HandleFunc("GET /s/{token}/leads", web.Private(s.handleLeads))
	mux.HandleFunc("GET /s/{token}/export.csv", web.Private(s.handleExport))
	mux.HandleFunc("GET /s/{token}/history.csv", web.Private(s.handleHistory))
	mux.HandleFunc("GET /s/{token}/all-leads.csv", web.Private(s.handleAllLeads))
	mux.HandleFunc("GET /s/{token}/team", web.Private(s.handleTeam))
	mux.HandleFunc("POST /s/{token}/email", web.Private(s.handleEmail))
	// The sites' organiser pages, behind the admin sign-in (statuspages.go).
	mux.HandleFunc("PUT /status/push/{brand}", web.Private(s.handleStatusPush))
	mux.HandleFunc("GET /status/{brand}", s.requireAdmin(web.Private(s.handleStatusPage)))
	mux.HandleFunc("GET /status/{$}", s.requireAdmin(web.Private(s.handleStatusIndex)))
	mux.HandleFunc("GET /status", movedTo("/status/"))
	mux.HandleFunc("GET /healthz", s.handleHealthz) // no login: tool names, times and the build only (health.go)
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, `User-agent: *
Disallow: /
`)
	})
	mux.HandleFunc("GET /s/sw.js", s.handleServiceWorker)
	mux.HandleFunc("GET /assets/jsQR.js", s.handleJSQR)
	mux.HandleFunc("GET /assets/test-badge/{file}", s.handleTestBadge)
	mux.HandleFunc("GET /assets/snout-logo.png", s.handleLogo)
	mux.HandleFunc("GET /assets/snout-icon.png", s.handleIcon)
	mux.HandleFunc("GET /app.webmanifest", handleManifest)
	mux.HandleFunc("GET /assets/icon-192.png", pngHandler(icon192))
	mux.HandleFunc("GET /assets/icon-512.png", pngHandler(icon512))
	mux.HandleFunc("GET /favicon.ico", pngHandler(badgerFavicon))
	mux.HandleFunc("GET /{$}", web.Private(s.handleHub))
	mux.HandleFunc("GET /log", web.Private(s.requireAdmin(s.handleLog))) // what went wrong, per tool (faults.go)
	mux.HandleFunc("POST /log/{id}", web.Private(s.requireAdmin(s.handleLogDone)))
	mux.HandleFunc("GET /api/log", s.requireLogRoutine(s.handleLogAPI)) // the debugging routine (faultsapi.go)
	mux.HandleFunc("POST /api/log/{id}", s.requireLogRoutine(s.handleLogNote))
	mux.HandleFunc("GET /p/{secret}/{file...}", web.Private(pages.Handler(filepath.Join(s.cfg.DataDir, "pages")))) // hand-made private pages, files on the server only (pages/)
	mux.HandleFunc("GET /p/{secret}", web.Private(pages.Redirect))
	live := pages.NewLive(web.Context(), filepath.Join(s.cfg.DataDir, "pages")) // notes everybody on one page shares, sent to open browsers as they change (pages/live.go)
	mux.HandleFunc("GET /p/{secret}/live", web.Private(live.Get))
	mux.HandleFunc("POST /p/{secret}/live", web.Private(live.Post))
	mux.HandleFunc("GET /p/{secret}/live/events", web.Private(live.Events))
	mux.HandleFunc("GET /p/{secret}/live/log", web.Private(live.Log)) // who changed what, browsers as numbers only (pages/who.go)
	mux.HandleFunc("GET /{secret}", web.Private(s.snap.OldLink))      // the first anonymized lists' links, sent before they moved under /snap
	mux.HandleFunc("GET /assets/badger-logo.webp", assetHandler("image/webp", badgerLogo))
	mux.HandleFunc("GET /assets/badger-logo-body.webp", assetHandler("image/webp", badgerLogoBody))
	mux.HandleFunc("GET /assets/badger-frame.webp", assetHandler("image/webp", badgerFrame))
	mux.HandleFunc("GET /assets/badger-head.png", pngHandler(badgerHead))
	mux.HandleFunc("GET /assets/badger-favicon.png", pngHandler(badgerFavicon))
	mux.HandleFunc("GET /assets/badger-logo-word.webp", assetHandler("image/webp", badgerLogoWord))
	mux.HandleFunc("GET /assets/head/{file...}", handleHeadAsset)
	return web.OwnPages(mux) // every tool above: a signed-in change must come from Badger's own pages
}

func main() {
	picjob.MaybeWorker()                                  // started as "<binary> picture-worker <job folder>": do that picture job and exit
	if len(os.Args) > 1 && os.Args[1] == "--check-data" { // load the data, start nothing (checkdata.go)
		os.Exit(checkDataMain(os.Args[2:]))
	}
	// Every line logged from here on also passes the failure log (faults.go): the hub counts what went wrong per tool.
	faults = openFaults(filepath.Join(envOr("DATA_DIR", "data"), "faults.json"), os.Stderr)
	log.SetOutput(faults)
	go faults.run(web.Main)
	log.Printf("snout %s starting", version)
	// The server is a 1 GB e2-micro. A soft memory limit makes the Go runtime
	// collect hard before the box runs out (it froze on 2026-12-01 while
	// making headshots). GOMEMLIMIT in the env overrides it.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(450 << 20)
	}

	cfg := loadConfig()
	if cfg.LumaAPIKey == "" {
		log.Fatal("LUMA_API_KEY is required")
	}
	if cfg.AdminPassword == "" {
		log.Fatal("ADMIN_PASSWORD is required")
	}
	if u := os.Getenv("LUMA_BASE_URL"); u != "" {
		luma.BaseURL = strings.TrimRight(u, "/") // for local testing against a fake Luma
		pkg.SetLumaBaseURL(u)                    // and Snug's
	}

	// Which sponsor keeps one PIN for good, and which numbers are out of use: the server's settings, not the code.
	if bad := setPINSettings(os.Getenv("SNOUT_STABLE_PINS"), os.Getenv("SNOUT_RETIRED_PINS")); bad > 0 {
		log.Printf("SNOUT_STABLE_PINS / SNOUT_RETIRED_PINS: %d entries do not fit and were left out", bad)
	}

	srv, err := newServer(cfg)
	if err != nil {
		log.Fatalf("Failed to initialize server: %v", err)
	}

	if srv.mail == nil {
		log.Printf("SMTP_USER/SMTP_PASSWORD not set: emailing CSVs is off")
	}
	go srv.cleanup()
	srv.snoop.Start()
	srv.snap.Start()
	srv.snitch.Start()
	srv.snore.Start()
	srv.snort.Start()
	srv.snuffle.Start()

	go srv.heartbeat(web.Main, heartbeatAddr(), heartbeatFirst, heartbeatEvery)

	addr := cfg.Host + ":" + cfg.Port
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("Server error: %v", err)
	}
	log.Printf("Listening on %s", addr)
	// SIGTERM (systemd, every deploy) and SIGINT stop the server gently (life.go).
	stop, _ := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	if err := serve(web.Main, ln, srv.routes(), stop.Done(), jobsLimit, httpLimit); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

// movedTo redirects to an app's address, keeping the query string.
func movedTo(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		to := path
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusMovedPermanently)
	}
}
