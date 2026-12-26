package snort

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The Speakers tab's page and actions (admin login), and the routine's API
// (bearer token). The page asks /api/speakers every 10 seconds.

func (s *Server) speakerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /speakers", s.requireAdmin(s.handleSpeakersPage))
	mux.HandleFunc("GET /api/speakers", s.requireAdmin(s.handleSpeakersJSON))
	mux.HandleFunc("GET /speakers/pic/{talk}/{file}", s.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("file") == readyFile {
			s.serveReady(w, r, r.PathValue("talk"))
			return
		}
		s.servePic(w, r, r.PathValue("talk"), r.PathValue("file"))
	}))
	mux.HandleFunc("POST /admin/speakers/add", s.requireAdmin(s.handleSpeakersAdd))
	mux.HandleFunc("POST /admin/speakers/skip", s.requireAdmin(s.handleSpeakersSkip))
	mux.HandleFunc("POST /admin/speakers/waitlist", s.requireAdmin(s.handleSpeakersWaitlist))
	mux.HandleFunc("POST /admin/speakers/use", s.requireAdmin(s.handleSpeakersUse))
	mux.HandleFunc("POST /admin/speakers/retry", s.requireAdmin(s.handleSpeakersRetry))
	mux.HandleFunc("POST /admin/speakers/fixrow", s.requireAdmin(s.handleFixRow))
	mux.HandleFunc("POST /admin/speakers/photo", s.requireAdmin(s.handleSpeakersPhoto))
	mux.HandleFunc("POST /admin/speakers/refresh", s.requireAdmin(s.handleSpeakersRefresh))
	mux.HandleFunc("POST /admin/speakers/routine", s.requireAdmin(s.handleSpeakersRoutine))
	mux.HandleFunc("GET /api/speakers/headshots", s.requireAdmin(s.handleHeadshotNames))
	mux.HandleFunc("POST /admin/speakers/redo", s.requireAdmin(s.handleHeadshotRedo))
	mux.HandleFunc("GET /api/speakers/redo-photos", s.requireAdmin(s.handleRedoPhotos))
	mux.HandleFunc("GET /speakers/redophoto", s.requireAdmin(s.handleRedoPhoto))

	mux.HandleFunc("GET /api/shots/queue", s.requireRoutine(s.handleShotQueue))
	mux.HandleFunc("POST /api/shots/{job}/edit", s.requireRoutine(s.handleShotEdit))
	mux.HandleFunc("POST /api/shots/{job}/verdict", s.requireRoutine(s.handleShotVerdict))
	mux.HandleFunc("GET /api/cutouts/{job}", s.requireCutout(s.handleCutoutInfo))
	mux.HandleFunc("GET /api/cutouts/{job}/{n}", s.requireCutout(s.handleCutoutGet))
	mux.HandleFunc("POST /api/cutouts/{job}/{n}", s.requireCutout(s.handleCutoutPost))
	mux.HandleFunc("GET /pic/{talk}/{file}", s.handlePic)
}

// cardPerson is one speaker on a card.
type cardPerson struct {
	Name, Company string
	LinkedIn      string   // the profile's address as the sheet row gets it, "" = none given
	Photo         string   // the original's address, "" = none
	Creations     []string // the composites, when the pictures need Marek
	Reasons       string
	Shot          string // the person's headshot state
}

type card struct {
	ID, Event, EventID, Brand, Source, Title, Gmail string
	State, Step, Note                               string
	Redo                                            bool
	Amend                                           string // what the click changes on a talk already on the lineup, "" = a new talk
	Kind                                            string // the change's kind: cospeaker, talk; "" = a new speaker
	Abstract                                        string // talk: the new abstract, to read before the click
	Face                                            string // talk: the headshot the lineup has, "" = the row names none
	People                                          []cardPerson
	Proposal                                        string
	Fixed                                           []string // what Snort put right by itself (tidy.go)
	Ready                                           string   // the finished headshot, while the card waits for Add
	CanWait                                         bool     // a new speaker not added yet: the card offers the waitlist
	Moved                                           string   // the card's line when it came from the waitlist of another event
	WaitNote                                        string   // on the waitlist: what happened to the email
	Twins                                           int      // other waiting talks of the same speakers at this event: Marek adds one
	Steps                                           []stepPill
	Editing                                         *editProgress // the photo's progress bar (progress.go), nil = no photo is being edited
	At                                              time.Time
}

type stepPill struct{ Name, State string } // done, now, bad, ""

type speakersView struct {
	Waiting  []eventCards
	Waitlist []card // on the waitlist, newest first (waitlist.go)
	Added    []card
	Rows     []rowFlag // cells in the sheets that look wrong (rowcheck.go)
	Skipped  int
	Problems []string
	Limit    string // the routine budget's pill, "" while the routine can be started (routine.go)
	LimitWhy string
	CFPStale string // "cfp.ninja: last good read N minutes ago" when the read is old, else ""
	Token    string // for the routine set-up, shown once Marek opens Set up
	Routine  routineState
}

type eventCards struct {
	EventID, Event, Brand string
	Cards                 []card
	Waiting               int
	Sure                  int // waiting, and the speaker's only talk here: what Add all adds
}

var stepNames = map[string]string{"headshot": "Headshot", "sheet": "Sheet", "push": "Website", "live": "Website", "onboarding": "Onboarding", "sent": "Onboarding", "read": "Email read",
	"wl-sheet": "Sheet", "wl-mail": "Waitlist email", "wl-read": "Email read"}
var waitOrder = []string{"wl-sheet", "wl-mail", "wl-read"}
var pillOrder = []string{"headshot", "sheet", "push", "onboarding", "read"}

func (s *Server) cardOf(t *talk) card {
	c := card{ID: t.ID, Event: t.EventName, EventID: t.EventID, Brand: t.Brand, Source: map[string]string{"fasttrack": "Fast track", "cfpninja": "cfp.ninja", "redo": "Headshot redo", "amend": "Co-speaker", "waitlist": "From the waitlist"}[t.Source],
		Title: t.Title, State: t.State, Step: t.Step, Note: t.Note, At: t.At, Redo: t.Redo, Fixed: t.Fixed,
		Gmail: "https://mail.google.com/mail/?authuser=mark@sreday.com#all/" + t.Thread}
	for i, p := range t.People {
		cp := cardPerson{Name: p.Name, Company: p.Company}
		if l := cleanLinkedIn(p.LinkedIn); strings.HasPrefix(l, "https://") { // a link only: the field sometimes holds other text
			cp.LinkedIn = l
		}
		if _, err := os.Stat(filepath.Join(s.talkDir(t.ID), fmt.Sprintf("original-%d", i))); err == nil {
			cp.Photo = fmt.Sprintf("speakers/pic/%s/original-%d", t.ID, i)
		}
		if i < len(t.Shots) {
			j := t.Shots[i]
			cp.Shot, cp.Reasons = j.State, j.Reasons
			if j.State == "needs" {
				for n := 0; n < j.Creations; n++ {
					cp.Creations = append(cp.Creations, fmt.Sprintf("speakers/pic/%s/hs-%d-%d.png", t.ID, i, n))
				}
			}
		}
		c.People = append(c.People, cp)
	}
	c.Editing = s.progressLocked(t)
	c.Amend = amendLine(t)
	if t.Amend != nil {
		c.Kind = t.Amend.Kind
	}
	order := pillOrder
	if t.newTalk() {
		c.Source, c.Abstract, order = "Talk change", t.Abstract, []string{"sheet", "push"}
		if t.Photo != "" {
			c.Face = "speakers/pic/" + t.ID + "/" + readyFile
		}
	}
	c.CanWait = canWaitlist(t)
	if t.Moved != nil && t.State != tDone {
		c.Moved = "Asked by mail: a move here from the waitlist of " + t.Moved.Event + ". One click adds the talk as usual."
	}
	if t.Wait != nil && strings.HasPrefix(t.Step, "wl-") {
		order = waitOrder
	}
	if t.State == tWaitlist {
		c.WaitNote = "email sent"
		if t.Wait != nil && t.Wait.Msg == "none" {
			c.WaitNote = "no email sent"
		}
		c.At = t.Updated
		if t.Wait != nil && !t.Wait.At.IsZero() {
			c.At = t.Wait.At
		}
	}
	if t.Proposal {
		c.Proposal = "speakers/pic/" + t.ID + "/proposal.png"
	}
	if t.HeadReady && t.State == tWaiting && !t.Redo && !t.Test && !t.newTalk() {
		c.Ready = "speakers/pic/" + t.ID + "/" + readyFile
	}
	cur := -1
	for k, st := range order {
		if st == t.Step || (t.Step == "live" && st == "push") || (t.Step == "sent" && st == "onboarding") || (t.Step == "wl-sent" && st == "wl-mail") {
			cur = k
		}
	}
	for k, st := range order {
		p := stepPill{Name: stepNames[st]}
		switch {
		case t.State == tDone || cur > k:
			p.State = "done"
		case cur == k && t.State == tNeeds:
			p.State = "bad"
		case cur == k:
			p.State = "now"
		}
		c.Steps = append(c.Steps, p)
	}
	return c
}

func (s *Server) speakersData() speakersView {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	v := speakersView{Rows: s.sp.flags, Skipped: s.sp.st.Skipped, Routine: s.sp.st.Routine, CFPStale: s.cfpStaleLine(s.sp.st.CFPChecked)}
	s.cfpLogMu.Lock()
	if s.cfpProblem != "" {
		v.Problems = append(v.Problems, s.cfpProblem)
	}
	s.cfpLogMu.Unlock()
	groups := map[string]*eventCards{}
	var order []string
	talks := append([]*talk(nil), s.sp.st.Talks...)
	sort.SliceStable(talks, func(a, b int) bool { return talks[a].At.Before(talks[b].At) })
	for _, t := range talks {
		switch t.State {
		case tSkipped:
			continue
		case tDone:
			v.Added = append(v.Added, s.cardOf(t))
			continue
		case tWaitlist:
			v.Waitlist = append(v.Waitlist, s.cardOf(t))
			continue
		}
		g := groups[t.EventID]
		if g == nil {
			g = &eventCards{EventID: t.EventID, Event: t.EventName, Brand: t.Brand}
			groups[t.EventID] = g
			order = append(order, t.EventID)
		}
		c := s.cardOf(t)
		if t.State == tWaiting || t.State == tNeeds {
			c.Twins = len(s.twinsLocked(t))
		}
		g.Cards = append(g.Cards, c)
		if t.State == tWaiting {
			g.Waiting++
			if c.Twins == 0 && t.Amend == nil {
				g.Sure++
			}
		}
	}
	for _, id := range order {
		v.Waiting = append(v.Waiting, *groups[id])
	}
	sort.SliceStable(v.Added, func(a, b int) bool { return v.Added[a].At.After(v.Added[b].At) })
	sort.SliceStable(v.Waitlist, func(a, b int) bool { return v.Waitlist[a].At.After(v.Waitlist[b].At) })
	if len(v.Waitlist) > waitlistShown {
		v.Waitlist = v.Waitlist[:waitlistShown]
	}
	if len(v.Added) > 20 {
		v.Added = v.Added[:20]
	}
	if s.sp.mail == nil {
		v.Problems = append(v.Problems, "Snap is not connected to Snort.")
	} else if r := s.sp.mail.MailReady(); r != "" {
		v.Problems = append(v.Problems, r)
	} else if r := s.sp.sheet.SheetReady(); r != "" {
		v.Problems = append(v.Problems, r)
	}
	if s.sp.raw != nil {
		if r := s.sp.raw.RawReady(); r != "" {
			v.Problems = append(v.Problems, "Raw cut-outs can't be saved to Drive: "+r)
		}
	}
	if s.sp.st.Routine.Trigger == "" {
		v.Problems = append(v.Problems, "The headshot routine is not set up yet: photo edits wait.")
	} else if s.sp.st.Routine.Problem != "" {
		v.Problems = append(v.Problems, s.sp.st.Routine.Problem)
	}
	v.Limit, v.LimitWhy = s.ShotBudgetPill()
	return v
}

func (s *Server) handleSpeakersPage(w http.ResponseWriter, r *http.Request) {
	v := s.speakersData()
	s.render(w, "speakers.html", map[string]any{"V": v, "Token": s.routineToken(), "Base": publicBase()})
}

func (s *Server) handleSpeakersJSON(w http.ResponseWriter, r *http.Request) {
	writeJSONResp(w, http.StatusOK, s.speakersData())
}

// nothingDone answers a request that named something and changed nothing:
// 422 with the reason in plain words, never an "ok" (2026-12: the Add
// button answered ok for 65 hours while it added nobody). One log line.
func nothingDone(w http.ResponseWriter, action, why string) {
	log.Printf("snort: speakers: %s changed nothing, answered 422", action)
	writeJSONResp(w, http.StatusUnprocessableEntity, map[string]any{"error": why})
}

func (s *Server) handleSpeakersAdd(w http.ResponseWriter, r *http.Request) {
	// The page posts a multipart form (FormData): plain ParseForm leaves
	// its fields out, so every "id" was dropped and nothing was added.
	r.ParseMultipartForm(1 << 20)
	named, ev := r.Form["id"], r.FormValue("event")
	ids := append([]string(nil), named...)
	if ev != "" {
		s.sp.mu.Lock()
		for _, t := range s.sp.st.Talks {
			// Add all leaves a speaker's several talks alone: one is picked by hand.
			// Nor a change to a talk on the lineup: each of those is its own click.
			if t.EventID == ev && t.State == tWaiting && t.Amend == nil && len(s.twinsLocked(t)) == 0 {
				ids = append(ids, t.ID)
			}
		}
		s.sp.mu.Unlock()
	}
	n := s.addTalks(ids)
	if n == 0 {
		nothingDone(w, "add", s.whyNotAdded(named, ev))
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]int{"added": n})
}

// whyNotAdded says why Add started nobody.
func (s *Server) whyNotAdded(ids []string, event string) string {
	if len(ids) == 0 && event == "" {
		return "Nothing was added: the request named no speaker."
	}
	if len(ids) == 0 {
		return "Nothing was added: nobody here waits with a single talk. Pick one talk for a speaker who sent several."
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t := s.talkByID(ids[0])
	switch {
	case t == nil:
		return "Nothing was added: that card is no longer on the tab."
	case t.Test:
		return "Nothing was added: a dry test never goes to the website."
	case t.Redo:
		return "Nothing was added: a headshot redo has no talk to add."
	case t.State == tWorking:
		return "Nothing was added: this speaker is already being added."
	case t.State == tDone:
		return "Nothing was added: this speaker is already on the website."
	case t.State == tNeeds:
		return "Nothing was added: the card needs you first (see its note)."
	}
	return "Nothing was added: the card was skipped."
}

func (s *Server) handleSpeakersSkip(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	s.sp.mu.Lock()
	t := s.talkByID(id)
	why := ""
	switch {
	case t == nil:
		why = "Nothing was skipped: that card is no longer on the tab."
	case t.State == tDone:
		why = "Nothing was skipped: this speaker is already on the website."
	case t.Wait != nil && t.State == tWorking && strings.HasPrefix(t.Step, "wl-"):
		why = "Nothing was skipped: the card is on its way to the waitlist. To stop the email, delete its draft in Gmail."
	case t.State == tSkipped:
		why = "Nothing was skipped: the card was skipped before."
	default:
		t.State, t.Updated = tSkipped, s.now()
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	if why != "" {
		nothingDone(w, "skip", why)
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "skipped"})
}

// handleSpeakersUse: Marek picks a creation (or the proposal) himself.
func (s *Server) handleSpeakersUse(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	if r.FormValue("proposal") == "1" {
		s.sp.mu.Lock()
		t := s.talkByID(id)
		took := t != nil && t.Proposal && t.State == tNeeds
		if took {
			t.State, t.Note = tWorking, ""
			s.saveSpeakersLocked()
		}
		s.sp.mu.Unlock()
		if !took {
			nothingDone(w, "use", "Nothing was used: no proposed headshot waits on that card.")
			return
		}
		s.kickSpeakers()
		s.proposalAccepted(id)
		writeJSONResp(w, http.StatusOK, map[string]string{"ok": "using the proposal"})
		return
	}
	i, _ := strconv.Atoi(r.FormValue("person"))
	n, _ := strconv.Atoi(r.FormValue("n"))
	s.sp.mu.Lock()
	t := s.talkByID(id)
	if t == nil || i < 0 || i >= len(t.Shots) || n < 0 || n >= t.Shots[i].Creations {
		s.sp.mu.Unlock()
		nothingDone(w, "use", "Nothing was used: that picture is no longer on the card.")
		return
	}
	name, brand := strings.TrimSpace(t.People[i].Name), t.Brand
	s.sp.mu.Unlock()
	if err := s.usePick(id, i, n, name, brand); err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "using it"})
}

// proposalAccepted ships a 3+ people headshot Marek looked at.
func (s *Server) proposalAccepted(id string) {
	s.sp.mu.Lock()
	t := s.talkByID(id)
	if t == nil {
		s.sp.mu.Unlock()
		return
	}
	cp := *t
	s.sp.mu.Unlock()
	var err error
	missing := false
	if !s.heavy(id, func() {
		var cuts []string
		for i := range cp.People {
			f, e := rawCut(filepath.Join(s.talkDir(id), fmt.Sprintf("raw-%d.png", i)))
			if e != nil {
				missing = true
				return
			}
			cuts = append(cuts, f)
		}
		err = s.shipComposed(&cp, cp.headshotName(), cuts)
	}) || missing || pictureWaits(err) { // (the headshot step composes again after the wait)
		return
	}
	s.sp.mu.Lock()
	if t := s.talkByID(id); t != nil {
		t.Shipped = cp.Shipped
		if err == nil {
			t.Step = "sheet"
		} else {
			t.State, t.Note = tNeeds, err.Error()
		}
		s.saveSpeakersLocked()
	}
	s.sp.mu.Unlock()
	s.kickSpeakers()
}

// handleSpeakersRetry runs a stuck talk's step again (after Marek fixed
// whatever it said). A headshot that needed him gets a fresh pair.
func (s *Server) handleSpeakersRetry(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	s.sp.mu.Lock()
	t := s.talkByID(id)
	if t == nil || t.State != tNeeds {
		s.sp.mu.Unlock()
		nothingDone(w, "retry", "Nothing to try again: that card is not waiting for you.")
		return
	}
	if len(t.Bounced) > 0 { // the sheet is read again; the card goes on once the address there is another one
		s.sp.mu.Unlock()
		go s.checkBounces()
		writeJSONResp(w, http.StatusOK, map[string]string{"ok": "reading the sheet"})
		return
	}
	if t.Auto && t.Step == "headshot" {
		t.State, t.Note = tWaiting, "" // before Add: only the headshot runs again
	} else {
		t.State, t.Note = tWorking, ""
	}
	for i := range t.Shots {
		if t.Shots[i].State == "needs" {
			t.Shots[i].State, t.Shots[i].Tries = jobQueued, 0
			s.shotBudget().Reset(jobKeyList(jobID(t, i))...)
		}
	}
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "again"})
}

// handleSpeakersPhoto: Marek drops a photo for a speaker who sent none (or
// a better one).
func (s *Server) handleSpeakersPhoto(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(20 << 20); err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "The photo is too big (20 MB at most)."})
		return
	}
	id := r.FormValue("id")
	i, _ := strconv.Atoi(r.FormValue("person"))
	f, _, err := r.FormFile("photo")
	if err != nil {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "No photo came through: try again."})
		return
	}
	data, _ := io.ReadAll(io.LimitReader(f, 20<<20))
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	t := s.talkByID(id)
	if t == nil || i < 0 || i >= len(t.People) {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "Nothing changed: that card is no longer on the tab."})
		return
	}
	os.MkdirAll(s.talkDir(id), 0o700)
	os.WriteFile(filepath.Join(s.talkDir(id), fmt.Sprintf("original-%d", i)), data, 0o600)
	t.People[i].Photo = "dropped"
	if i < len(t.Shots) {
		t.Shots[i] = shotJob{Pick: -1}
	}
	backFromNeeds(t)
	s.saveSpeakersLocked()
	go s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "photo in"})
}

func (s *Server) handleSpeakersRefresh(w http.ResponseWriter, r *http.Request) {
	go func() { s.intake(true); s.dropListed() }()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "reading the mail"})
}

// handleSpeakersRoutine stores the headshot routine's trigger and token.
func (s *Server) handleSpeakersRoutine(w http.ResponseWriter, r *http.Request) {
	trig, tok := strings.TrimSpace(r.FormValue("trigger")), strings.TrimSpace(r.FormValue("token"))
	if !strings.HasPrefix(trig, "trig_") || len(tok) < 20 {
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "That doesn't look like a routine id and token"})
		return
	}
	s.sp.mu.Lock()
	s.sp.st.Routine.Trigger, s.sp.st.Routine.FireToken, s.sp.st.Routine.Problem = trig, tok, ""
	s.shotBudget().ResetLast() // a new token: an earlier refusal no longer holds the starts back
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	s.kickSpeakers()
	writeJSONResp(w, http.StatusOK, map[string]string{"ok": "saved"})
}

// readyFile: the finished headshot as on the card's own site, kept in the
// talk's folder so the waiting card can show it next to Add.
const readyFile = "ready.png"

// readyBrand: the site whose circle the card shows, the event's own when
// it is one of the headshot sites.
func readyBrand(t *talk) string {
	if contains(headshotSites, t.Brand) {
		return t.Brand
	}
	return headshotSites[0]
}

// keepReady saves the headshot that went to the card's own site. Other
// cards waiting with the same headshot (a redo replaced it, Marek
// 2026-12-11: the waiting cards still showed the old pictures) drop their
// kept copy, so they read the new one from GitHub once.
func (s *Server) keepReady(t *talk, files map[string][]byte) {
	if data := files[readyBrand(t)]; len(data) > 0 {
		os.WriteFile(filepath.Join(s.talkDir(t.ID), readyFile), data, 0o600)
	}
	name := t.Photo
	if name == "" {
		name = t.headshotName()
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for _, o := range s.sp.st.Talks {
		if o.ID == t.ID || !o.HeadReady {
			continue
		}
		if on := o.Photo; on == name || on == "" && o.headshotName() == name {
			os.Remove(filepath.Join(s.talkDir(o.ID), readyFile))
		}
	}
}

// serveReady: the kept headshot; a card made before Snort kept them (or a
// reused one that every site already had) reads it once from GitHub.
func (s *Server) serveReady(w http.ResponseWriter, r *http.Request, id string) {
	s.sp.mu.Lock()
	t := s.talkByID(id)
	var name, brand string
	if t != nil && t.HeadReady {
		name, brand = t.Photo, readyBrand(t)
		if name == "" {
			name = t.headshotName()
		}
	}
	s.sp.mu.Unlock()
	if name == "" {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(s.talkDir(id), readyFile)
	data, err := os.ReadFile(p)
	if err != nil || len(data) == 0 {
		if data, err = s.gh.file(headshotRepos[brand], "speakers/"+name); err != nil || len(data) == 0 {
			if data, err = s.gh.raw(headshotRepos[brand], "speakers/"+name); err != nil || len(data) == 0 {
				http.NotFound(w, r)
				return
			}
		}
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, data, 0o600)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Write(data)
}
