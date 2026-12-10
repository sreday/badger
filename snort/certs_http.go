package snort

// The Certificates tab: every event's run, to read and to run again.

import (
	"net/http"
	"sort"
	"strings"
	"time"
)

func (s *Server) certRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /certificates", s.requireAdmin(s.handleCerts))
	mux.HandleFunc("POST /admin/certs/run", s.requireAdmin(s.handleCertRun))
	mux.HandleFunc("POST /admin/certs/name", s.requireAdmin(s.handleCertName))
	mux.HandleFunc("POST /admin/certs/email", s.requireAdmin(s.handleCertEmail))
	mux.HandleFunc("POST /admin/certs/key", s.requireAdmin(s.handleCertKey))
}

type certRow struct {
	Key, Name, Typed, Mail, Role, Talk, Note, Link, Amended string
	Completed, Emailed                                      bool
}

type certCard struct {
	ID, Name, Day    string
	Pill, PillCls    string
	Why              string
	Busy, Real       bool // Real: Snort may issue for this event
	Total            int
	Issued, Emailed  int
	Failed, NoEmail  []certRow
	NameOut, Waiting []certRow
	Done             []certRow
	Amended          []certRow
	Refused          []certRefusal
	Log              []certLine
}

type certBrand struct {
	ID, Name string
	On       bool
	Cards    []certCard
}

type certKeyRow struct {
	Brand, Name, Domain, Want string
	Set                       bool
}

// certMask shows an address without giving it away: p•••@company.com.
func certMask(e string) string {
	at := strings.LastIndex(e, "@")
	if at < 1 {
		return ""
	}
	return e[:1] + "•••" + e[at:]
}

func (s *Server) certCard(ev Event, run *certRun, busy, hasKey bool, now time.Time) certCard {
	due, auto := certDue(ev)
	c := certCard{ID: ev.ID, Name: ev.Name, Day: ev.Day, Busy: busy, Real: auto && !now.Before(ev.Start)}
	switch {
	case busy:
		c.Pill, c.PillCls = "running", "live"
	case run != nil && run.State == "stopped":
		c.Pill, c.PillCls, c.Why = "stopped", "bad", run.Why
	case run != nil && run.State == "done":
		c.Pill, c.PillCls = "issued", "ok"
	case !auto:
		c.Pill, c.PillCls = "from before certificates were automatic", "off"
	case !hasKey:
		c.Pill, c.PillCls = "waits for an issuing key", "bad"
	case now.Before(due):
		c.Pill, c.PillCls = "goes out "+due.UTC().Format("Mon 2 Jan, 15:04")+" UTC", "wait"
	default:
		c.Pill, c.PillCls = "due", "wait"
	}
	if run == nil {
		return c
	}
	if run.State == "dry" && !busy {
		c.Pill += " · tried, nothing sent"
	}
	people := append([]*certPerson(nil), run.People...)
	sort.SliceStable(people, func(i, j int) bool {
		if people[i].Role != people[j].Role {
			return people[i].Role == "speaker"
		}
		return strings.ToLower(people[i].Name) < strings.ToLower(people[j].Name)
	})
	c.Total = len(people)
	for _, p := range people {
		r := certRow{Key: p.Key, Name: p.Name, Typed: p.Typed, Mail: certMask(p.Email), Role: p.Role, Talk: p.Talk, Note: p.Note, Completed: p.Completed, Amended: p.Amended}
		if p.CertID != "" {
			r.Link = certifiedURL + "/c/" + p.CertID
		}
		switch p.State {
		case cFailed:
			c.Failed = append(c.Failed, r)
		case cNoEmail:
			c.NoEmail = append(c.NoEmail, r)
		case cNameOut:
			c.NameOut = append(c.NameOut, r)
		case cReady:
			c.Waiting = append(c.Waiting, r)
		case cIssued, cEmailed:
			r.Emailed = p.State == cEmailed
			c.Issued++
			if r.Emailed {
				c.Emailed++
			}
			c.Done = append(c.Done, r)
			if p.Amended != "" {
				c.Amended = append(c.Amended, r)
			}
		}
	}
	c.Refused = run.Refused
	for i := len(run.Log) - 1; i >= 0 && len(c.Log) < 14; i-- {
		c.Log = append(c.Log, run.Log[i])
	}
	return c
}

func (s *Server) handleCerts(w http.ResponseWriter, r *http.Request) {
	on := r.URL.Query().Get("b")
	if brandTabs[on] == "" {
		on = "sreday"
	}
	now := s.now()
	s.mu.Lock()
	events := map[string][]Event{}
	for b, l := range s.events {
		events[b] = append([]Event(nil), l...)
	}
	s.mu.Unlock()
	s.ct.mu.Lock()
	var tabs []certBrand
	var keys []certKeyRow
	for _, b := range brandOrder {
		t := certBrand{ID: b, Name: brandTabs[b], On: b == on}
		for _, ev := range events[b] {
			t.Cards = append(t.Cards, s.certCard(ev, s.ct.runs[ev.ID], s.ct.busy[ev.ID], s.ct.keys[b].Key != "", now))
		}
		tabs = append(tabs, t)
		k := s.ct.keys[b]
		keys = append(keys, certKeyRow{Brand: b, Name: brandNames[b], Domain: k.Domain, Want: certDomains[b], Set: k.Key != ""})
	}
	s.ct.mu.Unlock()
	s.render(w, "certificates.html", map[string]any{"Tabs": tabs, "On": on, "Keys": keys, "Version": s.cfg.Version})
}

func certRefuse(w http.ResponseWriter, why string) {
	writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": why})
}

// handleCertRun: the three buttons of an event. finish issues what is left,
// again collects first, dry collects and issues nothing.
func (s *Server) handleCertRun(w http.ResponseWriter, r *http.Request) {
	ev, ok := s.event(r.FormValue("event"))
	mode := r.FormValue("mode")
	if !ok || mode != "finish" && mode != "again" && mode != "dry" {
		certRefuse(w, "That event is not on the list any more. Reload the page.")
		return
	}
	if _, auto := certDue(ev); mode != "dry" {
		switch {
		case !auto:
			certRefuse(w, "This event is from before certificates were automatic. It can be tried, nothing is issued for it.")
			return
		case s.now().Before(ev.Start):
			certRefuse(w, "The event has not started yet.")
			return
		}
	}
	run := s.certBegin(ev.ID)
	if run == nil {
		certRefuse(w, "A run of this event is going right now.")
		return
	}
	go func() {
		s.certRunEvent(ev, run, mode)
		s.certEnd(run)
	}()
	writeJSONResp(w, http.StatusOK, map[string]bool{"ok": true})
}

func certFind(run *certRun, key string) *certPerson {
	for _, p := range run.People {
		if p.Key == key {
			return p
		}
	}
	return nil
}

// handleCertName sets the name on someone's certificate from the tab. A
// certificate that exists is replaced there and then; otherwise the name
// is used when the person is issued.
func (s *Server) handleCertName(w http.ResponseWriter, r *http.Request) {
	ev, ok := s.event(r.FormValue("event"))
	name := strings.Join(strings.Fields(r.FormValue("name")), " ")
	if !ok || name == "" || len(name) > 200 {
		certRefuse(w, "Type the name as it should be on the certificate.")
		return
	}
	run := s.certBegin(ev.ID)
	if run == nil {
		certRefuse(w, "A run of this event is going right now. Try again in a minute.")
		return
	}
	defer s.certEnd(run)
	p := certFind(run, r.FormValue("key"))
	if p == nil {
		certRefuse(w, "That person is not on the list any more. Reload the page.")
		return
	}
	if p.CertID != "" {
		key, ok := s.certKeyOf(ev.Brand)
		if !ok {
			certRefuse(w, "There is no issuing key for "+brandNames[ev.Brand]+".")
			return
		}
		id, err := key.replace(p.CertID, name)
		if err != nil {
			certRefuse(w, "The certificate was not changed: "+err.Error())
			return
		}
		run.say(s.now(), "A name was fixed on the tab: the certificate was replaced and emailed again")
		p.CertID, p.State = id, cIssued
	} else {
		run.say(s.now(), "A name was set on the tab")
		p.State = cReady
		if p.Email == "" {
			p.State = cNoEmail
		}
	}
	p.Name, p.Fixed, p.Completed, p.Note = name, true, false, ""
	writeJSONResp(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleCertEmail gives someone without an address one, typed on the tab.
func (s *Server) handleCertEmail(w http.ResponseWriter, r *http.Request) {
	ev, ok := s.event(r.FormValue("event"))
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	if !ok || !certEmailOK(email) {
		certRefuse(w, "That does not look like an email address.")
		return
	}
	run := s.certBegin(ev.ID)
	if run == nil {
		certRefuse(w, "A run of this event is going right now. Try again in a minute.")
		return
	}
	defer s.certEnd(run)
	p := certFind(run, r.FormValue("key"))
	if p == nil || p.CertID != "" {
		certRefuse(w, "That person is not waiting for an email address any more. Reload the page.")
		return
	}
	p.Email, p.Hand = email, true
	if p.State == cNoEmail || p.State == cFailed {
		p.State, p.Note = cReady, ""
	}
	run.say(s.now(), "An email address was typed on the tab")
	writeJSONResp(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleCertKey keeps a brand's issuing key, after certified.fyi has said
// which organisation it is for. The key is never shown again.
func (s *Server) handleCertKey(w http.ResponseWriter, r *http.Request) {
	brand, key := r.FormValue("brand"), strings.TrimSpace(r.FormValue("key"))
	want := certDomains[brand]
	if want == "" || key == "" || len(key) > 200 {
		certRefuse(w, "Paste the issuing key from the organisation's page on certified.fyi.")
		return
	}
	org, domain, canIssue, err := certWhoami(key)
	switch {
	case err != nil:
		certRefuse(w, "The key was not accepted: "+err.Error())
		return
	case !strings.EqualFold(domain, want):
		certRefuse(w, "That key issues for "+domain+", and "+brandNames[brand]+" needs one for "+want+".")
		return
	case !canIssue:
		certRefuse(w, want+" is not approved on certified.fyi yet, so its key cannot issue.")
		return
	}
	s.ct.mu.Lock()
	s.ct.keys[brand] = certKey{Key: key, Org: org, Domain: domain}
	writeJSON(s.certKeysPath(), s.ct.keys)
	s.ct.mu.Unlock()
	s.record(Entry{What: "certificates", Result: "added", Note: "issuing key saved for " + brandNames[brand]})
	writeJSONResp(w, http.StatusOK, map[string]bool{"ok": true})
}
