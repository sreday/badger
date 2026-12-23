package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/sreday/badger/event"
	"github.com/sreday/badger/luma"
	"github.com/sreday/badger/sites"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPhases(t *testing.T) {
	start := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	sp := Sponsor{EventStart: start, EventEnd: start.Add(8 * time.Hour)}
	for _, tc := range []struct {
		at   time.Time
		want string
	}{
		{start.AddDate(0, -2, 0), event.PhaseTest},
		{start.Add(-6*time.Hour - time.Second), event.PhaseTest},
		{start.Add(-6 * time.Hour), event.PhaseLive},
		{start.Add(14*time.Hour - time.Second), event.PhaseLive}, // end + 6h
		{start.Add(14 * time.Hour), event.PhaseClosed},
		{start.Add(14*time.Hour + 90*24*time.Hour), event.PhaseClosed}, // kept indefinitely
		{start.AddDate(10, 0, 0), event.PhaseClosed},
	} {
		if got := sp.PhaseAt(tc.at); got != tc.want {
			t.Errorf("PhaseAt(%v) = %s, want %s", tc.at, got, tc.want)
		}
	}
	if got := (Sponsor{}).PhaseAt(time.Now()); got != event.PhaseLive {
		t.Errorf("link without event times = %s, want live", got)
	}
}

func TestUniquePIN(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ev := func(id string) luma.Event {
		return luma.Event{APIId: id, StartAt: now.Add(48 * time.Hour).Format(time.RFC3339)}
	}
	seen := map[string]bool{}
	for i := 0; i < 300; i++ {
		sp, err := st.AddSponsor(fmt.Sprint("S", i), ev(fmt.Sprint("evt-", i%7)))
		if err != nil {
			t.Fatal(err)
		}
		if seen[sp.PIN] {
			t.Fatalf("PIN %s given out twice", sp.PIN)
		}
		seen[sp.PIN] = true
	}

	// Every PIN taken: one held by a link idle for 100+ days is the only
	// one that can be given out again.
	st2, _ := OpenStore(t.TempDir())
	old := now.Add(-101 * 24 * time.Hour)
	for i := 0; i < 10000; i++ {
		at := now
		if i == 1234 {
			at = old
		}
		st2.sponsors[fmt.Sprint(i)] = &Sponsor{Token: fmt.Sprint(i), PIN: fmt.Sprintf("%04d", i), EventID: "evt-old", CreatedAt: at}
	}
	st2.mu.Lock()
	pin, err := st2.uniquePIN("evt-new", now)
	st2.mu.Unlock()
	if err != nil || pin != "1234" {
		t.Errorf("uniquePIN = %q, %v; want 1234, the only PIN idle for 100 days", pin, err)
	}

	// A link for an event months away isn't idle while it waits for it.
	st2.sponsors["1234"].EventStart = now.Add(30 * 24 * time.Hour)
	st2.mu.Lock()
	pin, err = st2.uniquePIN("evt-new", now)
	st2.mu.Unlock()
	if err != nil || len(pin) != 4 {
		t.Errorf("fallback to unique-in-event: %q, %v", pin, err)
	}
}

// lifecycleServer runs the server on a fake clock against the fake Luma.
type lifecycleServer struct {
	t     *testing.T
	srv   *Server
	ts    *httptest.Server
	clock time.Time
	sp    *Sponsor
	c     *http.Client
	mails []Mail
}

func newLifecycleServer(t *testing.T, full bool) *lifecycleServer {
	// No GitHub in these tests: event pages can't be read, so sponsors'
	// website domains are unknown and matching is by company name only.
	api, raw := sites.APIURL, sites.RawURL
	sites.APIURL, sites.RawURL = "http://127.0.0.1:1", "http://127.0.0.1:1"
	t.Cleanup(func() { sites.APIURL, sites.RawURL = api, raw })
	fake := fakeLuma(t)
	t.Cleanup(fake.Close)
	luma.BaseURL = fake.URL

	l := &lifecycleServer{t: t}
	dir := t.TempDir()
	srv, err := newServer(Config{DataDir: dir, LumaAPIKey: "test-key", AdminPassword: "pw", FullAnswers: full})
	if err != nil {
		t.Fatal(err)
	}
	srv.now = func() time.Time { return l.clock }
	srv.mail = func(m Mail) error { l.mails = append(l.mails, m); return nil }
	l.srv = srv
	l.ts = httptest.NewServer(srv.routes())
	t.Cleanup(l.ts.Close)

	start := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	l.sp, err = srv.store.AddSponsor("Acme", luma.Event{
		APIId: "evt-1", Name: "SREday Test", Timezone: "Europe/Amsterdam",
		StartAt: start.Format(time.RFC3339), EndAt: start.Add(8 * time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	l.clock = start.AddDate(0, -2, 0) // two months early: test mode

	jar, _ := cookiejar.New(nil)
	l.c = &http.Client{Jar: jar}
	l.c.PostForm(l.base()+"/pin", url.Values{"pin": {l.sp.PIN}})
	return l
}

func (l *lifecycleServer) base() string { return l.ts.URL + "/s/" + l.sp.Token }

func (l *lifecycleServer) scan(id, raw string, at time.Time) syncResult {
	l.t.Helper()
	return postSync(l.t, l.c, l.base(), []syncOp{{Op: "scan", ScanID: id, Raw: raw, ScannedAt: at}})[0]
}

func (l *lifecycleServer) leads() (string, []LeadView) {
	l.t.Helper()
	var out struct {
		Phase string
		Leads []LeadView
	}
	if err := json.Unmarshal([]byte(get(l.t, l.c, l.base()+"/leads")), &out); err != nil {
		l.t.Fatal(err)
	}
	return out.Phase, out.Leads
}

func TestLifecycle(t *testing.T) {
	l := newLifecycleServer(t, false)
	leadsFile := filepath.Join(l.srv.cfg.DataDir, "events", "evt-1", "leads.jsonl")

	// Test mode: everything works, nothing reaches the disk, gone in an hour.
	if body := get(t, l.c, l.base()); !strings.Contains(body, "TEST MODE") || !strings.Contains(body, "Tap to start camera") {
		t.Fatal("expected the scanner in test mode")
	}
	if r := l.scan("t1", "linkedin://in/ada-l", l.clock); r.Status != "ok" || r.Lead.ExpiresAt.IsZero() || r.Lead.Name != "Ada Lovelace" {
		t.Fatalf("test scan = %+v", r)
	}
	postSync(t, l.c, l.base(), []syncOp{{Op: "update", ScanID: "t1", Rating: "hot", Note: "tried it"}})
	if resp, _ := l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"bob@acme.com"}`)); resp.StatusCode != http.StatusBadRequest || len(l.mails) != 0 {
		t.Errorf("test mode must not send email: %d, %d sent", resp.StatusCode, len(l.mails))
	}
	if phase, leads := l.leads(); phase != event.PhaseTest || len(leads) != 1 || leads[0].Rating != "hot" {
		t.Fatalf("test leads = %s %+v", phase, leads)
	}
	if csv := get(t, l.c, l.base()+"/export.csv"); !strings.Contains(csv, "Ada Lovelace") || !strings.Contains(csv, "tried it") {
		t.Errorf("test CSV =\n%s", csv)
	}
	if _, err := os.Stat(leadsFile); !os.IsNotExist(err) {
		t.Error("test scans must never be written to disk")
	}
	// The same badge again is a new test lead (sponsors try it with one badge).
	if r := l.scan("t1b", "linkedin://in/ada-l", l.clock); r.Status != "ok" || r.Lead.ScanID != "t1b" {
		t.Errorf("repeat test scan = %+v", r)
	}
	l.srv.store.mu.Lock()
	l.srv.store.testLeads[l.sp.Token] = l.srv.store.testLeads[l.sp.Token][:1]
	delete(l.srv.store.testByScan, "t1b")
	l.srv.store.mu.Unlock()
	l.clock = l.clock.Add(59 * time.Minute)
	if _, leads := l.leads(); len(leads) != 1 {
		t.Error("test lead gone too early")
	}
	l.clock = l.clock.Add(time.Minute)
	if _, leads := l.leads(); len(leads) != 0 {
		t.Error("test lead should be gone after 60 minutes")
	}

	// A test scan still within its hour doesn't follow into the live list.
	liveFrom, closesAt := l.sp.Window()
	l.clock = liveFrom.Add(-10 * time.Minute)
	l.scan("t2", "linkedin://in/ada-l", l.clock)
	l.clock = liveFrom
	if phase, leads := l.leads(); phase != event.PhaseLive || len(leads) != 0 {
		t.Fatalf("live list should start empty: %s %+v", phase, leads)
	}
	// An offline test scan synced after going live is still a test scan.
	if r := l.scan("t3", "linkedin://in/ada-l", liveFrom.Add(-time.Minute)); r.Lead == nil || r.Lead.ExpiresAt.IsZero() {
		t.Errorf("late test scan = %+v", r)
	}

	// Live.
	if r := l.scan("a", "linkedin://in/ada-l", l.clock); r.Status != "ok" || !r.Lead.ExpiresAt.IsZero() {
		t.Fatalf("live scan = %+v", r)
	}
	if _, leads := l.leads(); len(leads) != 1 {
		t.Fatalf("live leads = %+v", leads)
	}

	// Closed: new scans refused, an offline scan from before closing is
	// accepted for a day, the CSV stays.
	l.clock = closesAt.Add(time.Hour)
	if body := get(t, l.c, l.base()); !strings.Contains(body, "Scanning has closed") || strings.Contains(body, "Tap to start camera") {
		t.Error("closed page should have no camera")
	}
	if r := l.scan("b", "https://luma.com/check-in/evt-1?pk=g-bbbbbb2", l.clock); r.Status != "closed" {
		t.Errorf("scan after closing = %s", r.Status)
	}
	if r := l.scan("c", "https://luma.com/check-in/evt-1?pk=g-bbbbbb2", closesAt.Add(-time.Hour)); r.Status != "ok" {
		t.Errorf("offline scan from before closing = %s", r.Status)
	}
	l.clock = closesAt.Add(event.LateSync + time.Minute)
	if r := l.scan("d", "x@example.com", closesAt.Add(-time.Hour)); r.Status != "closed" {
		t.Errorf("offline scan more than a day late = %s", r.Status)
	}
	if r := postSync(t, l.c, l.base(), []syncOp{{Op: "update", ScanID: "a", Rating: "cold"}})[0]; r.Status != "closed" {
		t.Errorf("update after closing = %s", r.Status)
	}
	if csv := get(t, l.c, l.base()+"/export.csv"); strings.Count(csv, "\n") != 3 {
		t.Errorf("closed CSV =\n%s", csv)
	}

	// Email works while closed.
	resp, _ := l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"bob@acme.com","cc":"ceo@acme.com, Bob@acme.com; sales@acme.com"}`))
	if resp.StatusCode != http.StatusNoContent || len(l.mails) != 1 || l.mails[0].To != "bob@acme.com" ||
		!bytes.Contains(l.mails[0].CSV, []byte("Ada Lovelace")) || !strings.Contains(l.mails[0].Body, "2 conversations scanned by your team: 0 hot, 0 not sure, 0 cold, 2 unrated, 0 with a note.") ||
		!strings.HasSuffix(l.mails[0].Body, "Questions? Just reply to this email. The list is attached.\n\nSREday Team\n") ||
		l.mails[0].Subject != "Acme Team Lead Scanning - SREday Test" {
		t.Fatalf("email: %d %+v", resp.StatusCode, l.mails)
	}
	first := l.mails[0]
	if strings.Join(first.Cc, ",") != "ceo@acme.com,sales@acme.com" {
		t.Errorf("cc = %v (the To address is not repeated in CC)", first.Cc)
	}
	if !strings.Contains(first.Body, l.base()) || !strings.Contains(first.Body, "PIN "+l.sp.PIN) || !strings.Contains(first.Body, l.base()+"/dashboard") {
		t.Errorf("body should carry the scanner link, PIN and signature:\n%s", first.Body)
	}
	if first.MessageID == "" || first.InReplyTo != "" {
		t.Errorf("first email starts the thread: %+v", first)
	}
	l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"bob@acme.com"}`))
	l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"alice@acme.com"}`))
	second, third := l.mails[1], l.mails[2]
	if second.InReplyTo != first.MessageID || second.References != first.MessageID || second.Subject != first.Subject {
		t.Errorf("second email should follow up on the first: %+v", second)
	}
	if third.InReplyTo != second.MessageID || third.References != first.MessageID+" "+second.MessageID {
		t.Errorf("third email should follow up on the second: %+v", third)
	}
	if resp, _ := l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"bob@acme.com","cc":"nope"}`)); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad CC: %d", resp.StatusCode)
	}
	l.mails = l.mails[:1]
	l.srv.mailMu.Lock()
	l.srv.mailSent = map[string][]time.Time{l.sp.Token: {l.clock}}
	l.srv.mailMu.Unlock()
	if resp, _ := l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"not an email"}`)); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad address: %d", resp.StatusCode)
	}
	for i := 0; i < 12; i++ {
		l.c.Post(l.base()+"/email", "application/json", strings.NewReader(`{"to":"bob@acme.com"}`))
	}
	if len(l.mails) != 10 {
		t.Errorf("rate limit: %d emails sent, want 10 an hour", len(l.mails))
	}

	// Leads are kept indefinitely: years after closing nothing is deleted.
	l.clock = closesAt.AddDate(5, 0, 0)
	if n, err := l.srv.store.DeleteExpired(l.clock); n != 0 || err != nil {
		t.Fatalf("DeleteExpired = %d, %v", n, err)
	}
	if _, err := os.Stat(leadsFile); err != nil {
		t.Errorf("leads file should stay: %v", err)
	}
	if phase, leads := l.leads(); phase != event.PhaseClosed || len(leads) == 0 {
		t.Errorf("5 years on: %s, %d leads", phase, len(leads))
	}

	// And a restart still has them.
	st, err := OpenStore(l.srv.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if sp, _ := st.Sponsor(l.sp.Token); !sp.DeletedAt.IsZero() || len(st.Leads(sp.Token, false, l.clock)) == 0 {
		t.Error("leads lost on restart")
	}
}

func TestFullAnswers(t *testing.T) {
	l := newLifecycleServer(t, true)
	l.clock, _ = l.sp.Window()
	r := l.scan("a", "linkedin://in/ada-l", l.clock)
	if r.Lead == nil || r.Lead.Email != "ada@example.com" || len(r.Lead.Answers) != 1 || r.Lead.Answers[0].Value != "Yes" {
		t.Fatalf("full lead view = %+v", r.Lead)
	}
	l.scan("b", "https://luma.com/check-in/evt-1?pk=g-bbbbbb2", l.clock.Add(time.Minute))
	csv := strings.TrimPrefix(get(t, l.c, l.base()+"/export.csv"), "\ufeff")
	lines := strings.Split(strings.TrimSpace(csv), "\n")
	if lines[0] != "Conference name,Time,Lead Full Name,Lead Job Title,Lead Company,Lead LinkedIn,Rating,Note,Scanned by - Name,Scanned by - Email,Lead Email,Lead Phone,Terms and Conditions" {
		t.Errorf("header = %s", lines[0])
	}
	if !strings.HasSuffix(lines[1], ",Yes") || !strings.HasSuffix(lines[2], ",") {
		t.Errorf("rows =\n%s", csv)
	}
}

func TestTeamReport(t *testing.T) {
	sp := &Sponsor{Name: "Harness", EventName: "SREday Amsterdam 2026 Q4", EventTZ: "Europe/Amsterdam"}
	at := func(h, m int) time.Time { return time.Date(2026, 11, 2, h-1, m, 0, 0, time.UTC) } // CET = UTC+1
	leads := []Lead{
		{ScannedAt: at(9, 12), ScannedBy: "Bob", Rating: "hot", Note: "Wants a demo"},
		{ScannedAt: at(12, 5), ScannedBy: "Alice", Rating: "cold"},
		{ScannedAt: at(12, 20), ScannedBy: "bob", Rating: "hot"},
		{ScannedAt: at(12, 41), ScannedBy: "Bob", Rating: "unsure"},
		{ScannedAt: at(16, 55), Note: "Send pricing"},
	}
	want := "Hey Harness Team,\n\n" +
		"Here's how your team is doing at SREday Amsterdam 2026 Q4, as of right now.\n\n" +
		"The event: (400 attendees registered).\n" +
		"The list shows only people scanned by your team at the conference.\n\n" +
		"5 conversations scanned by your team: 2 hot, 1 not sure, 1 cold, 1 unrated, 2 with a note.\n"
	if got := teamReport(sp, leads, at(17, 40), 400); got != want {
		t.Errorf("report =\n%s\nwant\n%s", got, want)
	}
	closed := *sp
	closed.EventStart, closed.EventEnd = at(9, 0), at(11, 0)
	if got := teamReport(&closed, leads, at(17, 40), 400); !strings.Contains(got, "Here's how your team did at SREday Amsterdam 2026 Q4.\n") {
		t.Errorf("closed report should say did:\n%s", got)
	}
	if got := teamReport(sp, nil, at(10, 0), 400); !strings.HasSuffix(got, "No conversations scanned yet. Open your scanner link and scan a badge to get started.\n") {
		t.Errorf("empty report = %s", got)
	}
	for name, want := range map[string]string{
		"SREday Amsterdam 2026 Q4": "SREday Team", "LLMday NYC 2026 Q4": "LLMday Team",
		"PLATFORMday San Francisco 2026 Q4":                       "PLATFORMday Team",
		"LLMday + Prompt Engineering Conference - London 2026 Q4": "LLMday & PEC Team",
	} {
		if got := signature(name); got != want {
			t.Errorf("signature(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestHotLeads(t *testing.T) {
	ix := NewGuestIndex([]luma.Guest{{ID: "gst-1", Name: "John Smith", Email: "john@acme.com", Title: "CTO", Company: "Acme", LinkedIn: "https://www.linkedin.com/in/john-smith"}})
	leads := []Lead{
		{Key: ScanKey{Kind: "linkedin", Value: "john-smith"}, Rating: "hot", Note: "Wants a demo"},
		{Key: ScanKey{Kind: "email", Value: "jane@<x>.com"}, Rating: "hot"},
		{Key: ScanKey{Kind: "linkedin", Value: "cold-one"}, Rating: "cold"},
	}
	text, h := hotLeads(leads, ix, "SREday Test")
	if !strings.Contains(text, "🔥 Hot leads registered:\n- John Smith (https://www.linkedin.com/in/john-smith), CTO at Acme - john@acme.com - Notes: (Wants a demo)\n") ||
		!strings.Contains(text, "- jane@<x>.com\n") || strings.Contains(text, "cold-one") {
		t.Errorf("text =\n%s", text)
	}
	if !strings.Contains(h, `<li><a href="https://www.linkedin.com/in/john-smith" style="color:#0a66c2;font-weight:bold;text-decoration:none">John Smith</a>, CTO at Acme - <a href="mailto:john@acme.com" style="color:#141c25">john@acme.com</a> - Notes: (Wants a demo)</li>`) ||
		!strings.Contains(h, "jane@&lt;x&gt;.com") {
		t.Errorf("html =\n%s", h)
	}
	if text, h := hotLeads(leads[2:], ix, "SREday Test"); text != "" || h != "" {
		t.Error("no hot leads: no section")
	}
}

func TestRetention(t *testing.T) {
	// Leads are kept indefinitely, for 2026 and later events alike.
	for _, sp := range []Sponsor{
		{EventStart: time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)},
		{EventStart: time.Date(2027, 3, 1, 8, 0, 0, 0, time.UTC), EventEnd: time.Date(2027, 3, 1, 16, 0, 0, 0, time.UTC)},
	} {
		_, closesAt := sp.Window()
		for _, later := range []time.Time{closesAt, closesAt.AddDate(0, 3, 0), closesAt.AddDate(1, 1, 0), closesAt.AddDate(20, 0, 0)} {
			if got := sp.PhaseAt(later); got != event.PhaseClosed {
				t.Errorf("%v after a %d event = %s, want closed", later.Sub(closesAt), sp.EventStart.Year(), got)
			}
		}
	}
	long := Sponsor{EventStart: time.Date(2027, 3, 1, 8, 0, 0, 0, time.UTC), EventEnd: time.Date(2027, 3, 1, 16, 0, 0, 0, time.UTC)}
	_, closesAt := long.Window()

	// A PIN stays taken while its link still has leads, even when idle.
	st, _ := OpenStore(t.TempDir())
	now := closesAt.Add(200 * 24 * time.Hour)
	for i := 0; i < 10000; i++ {
		st.sponsors[fmt.Sprint(i)] = &Sponsor{Token: fmt.Sprint(i), PIN: fmt.Sprintf("%04d", i), EventID: "evt-old", CreatedAt: now}
	}
	st.sponsors["42"] = &Sponsor{Token: "42", PIN: "0042", EventID: "evt-old", EventStart: long.EventStart, EventEnd: long.EventEnd}
	st.mu.Lock()
	pin, _ := st.uniquePIN("evt-old", now)
	st.mu.Unlock()
	if pin == "0042" {
		t.Error("PIN of a link that still has leads was given out again")
	}
}

func TestDashboard(t *testing.T) {
	l := newLifecycleServer(t, false)
	_, closesAt := l.sp.Window()
	l.clock = closesAt.Add(-time.Hour)
	l.scan("a", "linkedin://in/ada-l", l.clock)

	// A computer without the PIN gets the PIN page, which comes back here.
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	resp, err := c.Get(l.base() + "/dashboard")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Robots-Tag") == "" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("dashboard headers = %v", resp.Header)
	}
	resp.Body.Close()
	if body := get(t, c, l.base()+"/dashboard"); !strings.Contains(body, `name="next" value="dashboard"`) || !strings.Contains(body, "Open dashboard") {
		t.Fatal("expected the dashboard's PIN page")
	}
	resp, err = c.PostForm(l.base()+"/pin", url.Values{"pin": {l.sp.PIN}, "next": {"dashboard"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Path != "/s/"+l.sp.Token+"/dashboard" {
		t.Errorf("after the PIN landed on %s, want the dashboard", resp.Request.URL.Path)
	}
	body := get(t, c, l.base()+"/dashboard")
	if !strings.Contains(body, "Download CSV") || strings.Contains(body, "deleted") || strings.Contains(body, "90 days") {
		t.Error("expected the dashboard, with nothing about deletion")
	}
	// The same PIN signs this computer in to the scanner's data too.
	if phase, leads := l.leads(); phase != event.PhaseLive || len(leads) != 1 {
		t.Errorf("leads = %s %+v", phase, leads)
	}

	// A year on the dashboard is still there.
	_, closesAt = l.sp.Window()
	l.clock = closesAt.AddDate(1, 0, 0)
	l.srv.store.DeleteExpired(l.clock)
	if body := get(t, c, l.base()+"/dashboard"); strings.Contains(body, "no longer available") || strings.Contains(body, "90 days") {
		t.Error("dashboard should still be there a year after the event")
	}

	if body := get(t, c, l.ts.URL+"/robots.txt"); !strings.Contains(body, "Disallow: /") {
		t.Errorf("robots.txt = %q", body)
	}
}

func TestTestBadge(t *testing.T) {
	// Resolves without any guest list.
	var ix *GuestIndex
	for _, raw := range []string{testBadgeQR, "https://www.linkedin.com/in/marek-pawlikowski/"} {
		k, _ := ParseScan(raw)
		if g, ok := ix.Lookup(k); !ok || g.Name != "Mark Pawlikowski" || g.Email != "mark@sreday.com" {
			t.Errorf("Lookup(%q) = %+v, %v", raw, g, ok)
		}
	}

	l := newLifecycleServer(t, false)
	if r := l.scan("t1", testBadgeQR, l.clock); r.Lead == nil || r.Lead.Name != "Mark Pawlikowski" || r.Lead.Company != "SREday" {
		t.Fatalf("test-mode scan = %+v", r)
	}
	resp, err := l.c.Get(l.base() + "/export.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="TEST - SREday Test - Acme - Leads Scanned.csv"`) {
		t.Errorf("test CSV name: %s", cd)
	}
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	if !strings.Contains(b.String(), "SREday Test,2026-09-02 10:00:00,Mark Pawlikowski,Organizer,SREday,https://www.linkedin.com/in/marek-pawlikowski") {
		t.Errorf("test CSV =\n%s", b.String())
	}

	// It works at the event too.
	l.clock, _ = l.sp.Window()
	if r := l.scan("a", testBadgeQR, l.clock); r.Status != "ok" || r.Lead.Name != "Mark Pawlikowski" {
		t.Errorf("live scan = %+v", r)
	}
	if body := get(t, l.c, l.base()+"/dashboard"); !strings.Contains(body, "/assets/test-badge/sreday.jpg") || !strings.Contains(body, l.sp.PIN) {
		t.Error("dashboard should show the setup steps with the test badge and the PIN")
	}
	resp, err = l.c.Get(l.base() + "/qr.png")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
		t.Errorf("scanner QR: %d", resp.StatusCode)
	}
	if resp, err := http.Get(l.base() + "/qr.png"); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("scanner QR without the PIN: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	resp, err = http.Get(l.ts.URL + "/assets/test-badge/sreday.jpg")
	if err != nil {
		t.Fatal(err)
	}
	png, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" || len(png) < 50000 {
		t.Errorf("test badge: %d %s, %d bytes", resp.StatusCode, resp.Header.Get("Content-Type"), len(png))
	}
}

func TestSponsorReadyCSV(t *testing.T) {
	guests := []luma.Guest{
		{FirstName: "Grace", LastName: "Hopper", Email: "grace@navy.mil", Title: "Rear Admiral", Company: "US Navy", LinkedIn: "https://www.linkedin.com/in/grace-h", CheckedIn: true},
		{Name: "Ada Lovelace", Email: "ada@example.com", Title: "=CTO", Company: "Analytical", LinkedIn: "https://www.linkedin.com/in/ada-l"},
		{FirstName: "Élodie", LastName: "Ásgeirsdóttir", Email: "e@example.is", Title: "SRE", Company: "Íslandsbanki"},
	}
	var b bytes.Buffer
	n, err := WriteSponsorReadyCSV(&b, guests, nil, nil)
	if err != nil || n != 3 {
		t.Fatalf("WriteSponsorReadyCSV = %d, %v", n, err)
	}
	want := "\ufeffFirst name,Last name,Email,Job title,Company,LinkedIn" + "\n" +
		"Élodie,Ásgeirsdóttir,e@example.is,SRE,Íslandsbanki," + "\n" +
		"Grace,Hopper,grace@navy.mil,Rear Admiral,US Navy,https://linkedin.com/in/grace-h" + "\n" +
		"Ada,Lovelace,ada@example.com,'=CTO,Analytical,https://linkedin.com/in/ada-l" + "\n"
	if b.String() != want {
		t.Errorf("CSV ="+"\n"+"%s"+"\n"+"want"+"\n"+"%s", b.String(), want)
	}
}

func TestCheckIn(t *testing.T) {
	sf, _ := time.LoadLocation("America/Los_Angeles")
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, sf)
	site := &EventSite{
		Sponsors: []sites.Sponsor{{Name: "Harness", URL: "https://www.harness.io/"}, {Name: "Grafana Labs", URL: "https://grafana.com"}},
		Speakers: parseLiveTalks([]byte("status,name,linkedin,linkedin2" + "\n" +
			"keynote,Paula Mendes,https://www.linkedin.com/in/paulamendesio/," + "\n" +
			"talk,Ana Lima & Bo Chen,,https://linkedin.com/in/bo-chen" + "\n" +
			"noshow,Ghost Speaker,https://www.linkedin.com/in/ghost/," + "\n" +
			"draft,Draft Person,," + "\n" +
			"talk,_Registration & Networking,," + "\n")),
	}
	a := Attendance{Loc: sf, Site: site}
	for _, tc := range []struct {
		g    luma.Guest
		want string
	}{
		{luma.Guest{Name: "Early Bird", CheckedInAt: day.Add(9*time.Hour + 30*time.Minute)}, CheckInMorning},
		{luma.Guest{Name: "Late Lunch", CheckedInAt: day.Add(12 * time.Hour)}, CheckInAfternoon},
		{luma.Guest{Name: "Paula M", LinkedIn: "https://www.linkedin.com/in/PaulaMendesIO"}, CheckInThere},
		{luma.Guest{FirstName: "Ana", LastName: "Lima"}, CheckInThere},
		{luma.Guest{Name: "Bo", LinkedIn: "https://www.linkedin.com/in/bo-chen"}, CheckInThere},
		{luma.Guest{Name: "Ghost Speaker", LinkedIn: "https://www.linkedin.com/in/ghost"}, CheckInNo},
		{luma.Guest{Name: "Draft Person"}, CheckInNo},
		{luma.Guest{Name: "Sam", Email: "sam@eu.harness.io", Company: "Acme"}, CheckInThere},
		{luma.Guest{Name: "Gus", Email: "gus@gmail.com", Company: "Grafana Labs"}, CheckInThere},
		{luma.Guest{Name: "Org", Email: "x@gmail.com", Company: "SREday / LLMday / PLATFORMday / PEC"}, CheckInThere},
		{luma.Guest{Name: "Nobody", Email: "n@gmail.com", Company: "Spectrum"}, CheckInNo},
	} {
		if got := a.CheckIn(tc.g); got != tc.want {
			t.Errorf("CheckIn(%s) = %q, want %q", tc.g.Name, got, tc.want)
		}
	}

	var b bytes.Buffer
	WriteSponsorReadyCSV(&b, []luma.Guest{{FirstName: "Early", LastName: "Bird", CheckedInAt: day.Add(8 * time.Hour)}}, &a, nil)
	if !strings.Contains(b.String(), ",LinkedIn,Check-in"+"\n") || !strings.Contains(b.String(), ",yes - morning"+"\n") {
		t.Errorf("post-conference CSV ="+"\n"+"%s", b.String())
	}
}

func TestTakesAndHistory(t *testing.T) {
	l := newLifecycleServer(t, false)
	l.clock, _ = l.sp.Window() // live
	start := l.clock
	l.c.Get(l.base()) // sign in is done; keep the cookie warm
	postSync(t, l.c, l.base(), []syncOp{{Op: "scan", ScanID: "a", Raw: "linkedin://in/ada-l", ScannedAt: start, ScannedBy: "Mark"}})
	l.clock = start.Add(time.Minute)
	postSync(t, l.c, l.base(), []syncOp{{Op: "scan", ScanID: "a2", Raw: "linkedin://in/ada-l", ScannedAt: l.clock, ScannedBy: "David"}})
	l.clock = start.Add(2 * time.Minute)
	postSync(t, l.c, l.base(), []syncOp{{Op: "update", ScanID: "a", Rating: "hot", Note: "Wants a demo", ScannedBy: "Mark"}})
	l.clock = start.Add(3 * time.Minute)
	res := postSync(t, l.c, l.base(), []syncOp{{Op: "update", ScanID: "a", Rating: "cold", ScannedBy: "David"}})
	// A phone sees only its own take: no colleague's rating to sway it.
	if v := res[0].Lead; v == nil || v.Rating != "cold" || v.Note != "" || v.Team != "" || len(v.Takes) != 0 {
		t.Fatalf("David's view after rating = %+v", v)
	}
	// The dashboard is one more voice, never an override.
	l.clock = start.Add(4 * time.Minute)
	postSync(t, l.c, l.base(), []syncOp{{Op: "update", ScanID: "a", Rating: "hot", Note: "Follow up", ScannedBy: "Dashboard"}})

	var views struct{ Leads []LeadView }
	if err := json.Unmarshal([]byte(get(t, l.c, l.base()+"/leads?by=Mark")), &views); err != nil {
		t.Fatal(err)
	}
	v := views.Leads[0]
	if v.Rating != "hot" || v.Note != "Wants a demo" || v.Team != "" || len(v.Takes) != 0 {
		t.Errorf("Mark's view = %+v", v)
	}
	// The dashboard sees everyone's.
	if err := json.Unmarshal([]byte(get(t, l.c, l.base()+"/leads?by=Dashboard")), &views); err != nil {
		t.Fatal(err)
	}
	if v := views.Leads[0]; v.Rating != "hot" || v.Note != "Follow up" || v.Team != RatingSplit || len(v.Takes) != 3 {
		t.Errorf("dashboard view = %+v", v)
	}
	ld := l.srv.store.Leads(l.sp.Token, false, l.clock)[0]
	if ld.Note != "Mark: Wants a demo | Dashboard: Follow up" || teamRatings(ld.Takes) != "Mark: hot; David: cold; Dashboard: hot" {
		t.Errorf("team note %q, ratings %q", ld.Note, teamRatings(ld.Takes))
	}

	// Everyone agreeing is the team's rating.
	if r := teamRating([]Take{{By: "A", Rating: "cold"}, {By: "B"}, {By: "C", Rating: "cold"}}); r != "cold" {
		t.Errorf("agreeing team = %q", r)
	}

	hist := strings.TrimPrefix(get(t, l.c, l.base()+"/history.csv"), "\ufeff")
	for _, want := range []string{
		"Mark scans Ada Lovelace (Analytical)",
		"David also scans Ada Lovelace (Analytical)",
		"Mark marks Ada Lovelace (Analytical) as hot",
		`Mark adds a note about Ada Lovelace (Analytical): ""Wants a demo""`,
		"David marks Ada Lovelace (Analytical) as cold",
		"Dashboard marks Ada Lovelace (Analytical) as hot",
	} {
		if !strings.Contains(hist, want) {
			t.Errorf("history is missing %q:\n%s", want, hist)
		}
	}
	if strings.Index(hist, "Mark marks") > strings.Index(hist, "David marks") {
		t.Errorf("history out of order:\n%s", hist)
	}

	// Kept on disk.
	st, err := OpenStore(l.srv.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if r := st.Leads(l.sp.Token, false, l.clock); len(r) != 1 || r[0].Rating != RatingSplit || len(r[0].Takes) != 3 {
		t.Errorf("takes after reload = %+v", r)
	}
	if h := st.History(l.sp.Token, false, l.clock); len(h) != 7 {
		t.Errorf("history after reload: %d events, want 7: %+v", len(h), h)
	}
}

func TestRatingsNotesAndHotIntros(t *testing.T) {
	l := newLifecycleServer(t, false)
	_, closesAt := l.sp.Window()
	l.clock = closesAt.Add(-time.Hour)
	postSync(t, l.c, l.base(), []syncOp{
		{Op: "scan", ScanID: "a", Raw: "linkedin://in/ada-l", ScannedAt: l.clock, ScannedBy: "John"},
		{Op: "update", ScanID: "a", Rating: "hot", Note: "Agreed to meet", ScannedBy: "John"},
		{Op: "update", ScanID: "a", Rating: "cold", Note: "No budget", ScannedBy: "David"},
		{Op: "update", ScanID: "a", Note: "Call in January", ScannedBy: "Dashboard"},
	})
	// Who rated what; notes one per line, the dashboard's first.
	ld := l.srv.store.Leads(l.sp.Token, false, l.clock)[0]
	if got := teamRatings(ld.Takes); got != "John: hot; David: cold" {
		t.Errorf("ratings = %q", got)
	}
	if got := notesLines(ld.Takes); got != "Dashboard: Call in January\nJohn: Agreed to meet\nDavid: No budget" {
		t.Errorf("notes = %q", got)
	}
	csv := get(t, l.c, l.base()+"/export.csv")
	if !strings.Contains(csv, ",John: hot; David: cold,\"Dashboard: Call in January\nJohn: Agreed to meet\nDavid: No budget\",John") {
		t.Errorf("CSV =\n%s", csv)
	}

	// The organizers' hot intros: who on the sponsor's team thinks so.
	req, _ := http.NewRequest("GET", l.ts.URL+"/admin/hot-intros/evt-1", nil)
	req.SetBasicAuth("admin", "pw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	resp.Body.Close()
	if !strings.Contains(b.String(), "Acme,John,,,John: no Acme registrant by that name,Ada,Lovelace,ada@example.com,CTO,Analytical,") {
		t.Errorf("hot intros =\n%s", b.String())
	}
}

func TestFindRater(t *testing.T) {
	guests := []luma.Guest{
		{FirstName: "Paula", LastName: "Mendes", Email: "paula@imply.io", Company: "Imply"},
		{FirstName: "Peter", LastName: "Parker", Email: "peter@dailybugle.com", Company: "Daily Bugle"},
		{FirstName: "Anna", LastName: "Nowak", Email: "anna@harness.io", Company: "Freelance"},
		{FirstName: "Tom", LastName: "Lee", Email: "tom@grafana.com", Company: "Grafana Labs"},
		{FirstName: "Tom", LastName: "Wu", Email: "twu@grafana.com", Company: "Grafana Labs"},
	}
	for _, tc := range []struct {
		by, sponsor, domain string
		name, email, check  string
	}{
		{"Paula", "Imply", "imply.io", "Paula Mendes", "paula@imply.io", ""},
		{"paula mendes", "Imply", "", "Paula Mendes", "paula@imply.io", ""},
		{"Anna", "Harness", "harness.io", "Anna Nowak", "anna@harness.io", ""},
		{"John", "Imply", "imply.io", "", "", "John: no Imply registrant by that name"},
		{"Tom", "Grafana Labs", "grafana.com", "", "", "Tom: 2 possible (tom@grafana.com, twu@grafana.com)"},
		{"Tom Wu", "Grafana Labs", "grafana.com", "Tom Wu", "twu@grafana.com", ""},
		{"No name", "Imply", "imply.io", "", "", "No name: no name to match"},
	} {
		r := FindRater(tc.by, tc.sponsor, tc.domain, guests)
		if r.Name != tc.name || r.Email != tc.email || r.Check != tc.check {
			t.Errorf("FindRater(%q, %q) = %+v", tc.by, tc.sponsor, r)
		}
	}
}

func TestConference(t *testing.T) {
	for name, want := range map[string]string{
		"SREday Amsterdam 2026 Q4":                  "SREday",
		"LLMday + PEC London 2026 Q4":               "LLMday",
		"PLATFORMday NYC 2026 Q4":                   "PLATFORMday",
		"Prompt Engineering Conference London 2026": "PEC",
		"DevOps Not Dead Paris 2026":                "DevOps Not Dead",
	} {
		if got, slug := event.Conference(name); got != want {
			t.Errorf("event.Conference(%q) = %q (%s), want %q", name, got, slug, want)
		} else if _, err := badgeFS.ReadFile("assets/badges/test-badge-" + slug + ".jpg"); err != nil {
			t.Errorf("no badge picture for %s: %v", slug, err)
		}
	}
	g, ok := lookupFor(nil, ScanKey{Kind: "linkedin", Value: "marek-pawlikowski"}, "PLATFORMday NYC 2026 Q4")
	if !ok || g.Company != "PLATFORMday" || testBadge.Company != "SREday" {
		t.Errorf("test badge at PLATFORMday = %+v (shared copy %q)", g, testBadge.Company)
	}
}

func TestTeamNames(t *testing.T) {
	guests := []luma.Guest{
		{FirstName: "Mark", LastName: "Smith", Email: "mark.smith@imply.io", Company: "Imply"},
		{FirstName: "Mark", LastName: "Grunner", Email: "mg@imply.io", Company: "Self"},
		{FirstName: "Mark", LastName: "Smith", Email: "msmith2@imply.io", Company: "Imply"},
		{FirstName: "Peter", LastName: "Parker", Email: "peter@dailybugle.com", Company: "Daily Bugle"},
	}
	got := TeamNames(guests, "Imply", "imply.io")
	if strings.Join(got, "|") != "Mark Grunner|Mark Smith" {
		t.Errorf("TeamNames = %q", got)
	}
	// Two registered Marks: a phone that typed only "Mark" can't be told
	// apart, so it's left for a check; the full names match.
	if r := FindRater("Mark", "Imply", "imply.io", guests[:2]); r.Name != "" || !strings.Contains(r.Check, "2 possible") {
		t.Errorf("Mark = %+v", r)
	}
	if r := FindRater("Mark Grunner", "Imply", "imply.io", guests[:2]); r.Email != "mg@imply.io" {
		t.Errorf("Mark Grunner = %+v", r)
	}

	l := newLifecycleServer(t, false)
	var team struct{ Names []string }
	if err := json.Unmarshal([]byte(get(t, l.c, l.base()+"/team")), &team); err != nil || team.Names == nil {
		t.Errorf("team = %+v, %v", team, err)
	}
	if resp, _ := http.Get(l.base() + "/team"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("team without the PIN: %d", resp.StatusCode)
	}
}

func TestPurchasedLeads(t *testing.T) {
	l := newLifecycleServer(t, false)
	l.clock, _ = l.sp.Window()
	postSync(t, l.c, l.base(), []syncOp{
		{Op: "scan", ScanID: "a", Raw: "linkedin://in/ada-l", ScannedAt: l.clock, ScannedBy: "Peter"},
		{Op: "update", ScanID: "a", Rating: "hot", Note: "They want a trial", ScannedBy: "Peter"},
	})

	// Not purchased: no button, no list.
	if strings.Contains(get(t, l.c, l.base()+"/dashboard"), "all-leads.csv") {
		t.Error("button shown before purchase")
	}
	if resp, _ := l.c.Get(l.base() + "/all-leads.csv"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("list before purchase: %d", resp.StatusCode)
	}

	// The admin ticks "They purchased leads".
	req, _ := http.NewRequest("POST", l.ts.URL+"/admin/purchased/"+l.sp.Token, strings.NewReader("on=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("admin", "pw")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("tick: %v %v", resp, err)
	}
	if !strings.Contains(get(t, l.c, l.base()+"/dashboard"), ">Download pre-conference leads</a>") {
		t.Error("no pre-conference button after purchase")
	}
	if strings.Contains(get(t, l.c, l.base()+"/dashboard"), `data-spot="post"`) {
		t.Error("leads spotlight before the event")
	}
	// Before scanning goes live: registrations only, no empty rating columns.
	start, _ := l.sp.Window()
	l.clock = start.Add(-time.Hour)
	if csv := strings.TrimPrefix(get(t, l.c, l.base()+"/all-leads.csv"), "\ufeff"); !strings.HasPrefix(csv, "First name,Last name,Email,Job title,Company,LinkedIn\n") {
		t.Errorf("all leads before going live =\n%s", csv)
	}
	l.clock = start

	resp, _ := l.c.Get(l.base() + "/all-leads.csv")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csv := strings.TrimPrefix(string(b), "\ufeff")
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "SREday Test - Acme - All leads (pre-conference).csv") ||
		!strings.HasPrefix(csv, "First name,Last name,Email,Job title,Company,LinkedIn,Rating,Note,Scanned by\n") ||
		!strings.Contains(csv, ",Peter: hot,Peter: They want a trial,Peter\n") || !strings.Contains(csv, "Grace,Hopper,grace@example.com") {
		t.Errorf("all leads =\n%s", csv)
	}

	// Without a PIN: nothing.
	if resp, _ := http.Get(l.base() + "/all-leads.csv"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no PIN: %d", resp.StatusCode)
	}

	// After the event the label says post-conference.
	_, end := l.sp.Window()
	l.clock = end.Add(time.Hour)
	dash := get(t, l.c, l.base()+"/dashboard")
	if !strings.Contains(dash, `data-spot="post">Download post-conference leads</a>`) || !strings.Contains(dash, "The leads are ready") {
		t.Error("no post-conference button with the leads spotlight after the event")
	}
}

// A sponsor named in SNOUT_STABLE_PINS has that PIN on every event: new
// links, New PIN, and old links at startup. Nobody else gets the number.
// (The values here are made up: the real ones live in the server's settings.)
func TestStablePIN(t *testing.T) {
	t.Cleanup(func() { setPINSettings("", "") })
	if bad := setPINSettings("Stable Co: 4821, no number, short:12, twin:4821, late:7310", "7310, nope"); bad != 5 {
		t.Fatalf("entries left out = %d, want 5 (no number, short, twin, late, nope)", bad)
	}
	if len(stablePINs) != 1 || stablePIN(" stable co ") != "4821" || len(retiredPINs) != 1 || !retiredPINs["7310"] {
		t.Fatalf("settings read as %d stable, %d retired", len(stablePINs), len(retiredPINs))
	}
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev := luma.Event{APIId: "evt-1", Name: "SREday Test"}
	rb, err := st.AddSponsor("Stable Co", ev)
	if err != nil || rb.PIN != "4821" {
		t.Fatalf("stable sponsor's PIN %q, %v", rb.PIN, err)
	}
	if _, _, err := st.SyncSiteSponsors(luma.Event{APIId: "evt-2", Name: "SREday Two"}, []string{"stable co "}, false); err != nil {
		t.Fatal(err)
	}
	if again, _ := st.NewPIN(rb.Token); again.PIN != "4821" {
		t.Errorf("New PIN gave %q", again.PIN)
	}
	for i := 0; i < 300; i++ {
		sp, err := st.AddSponsor(fmt.Sprint("Acme ", i), ev)
		if err != nil || sp.PIN == "4821" || sp.PIN == "7310" {
			t.Fatalf("Acme %d: PIN %q, %v", i, sp.PIN, err)
		}
	}
	// A link made before: its PIN becomes the stable one at startup.
	st.mu.Lock()
	cp := *st.sponsors[rb.Token]
	cp.PIN = "0000"
	st.sponsors[rb.Token] = &cp
	st.mu.Unlock()
	if err := st.EnsurePINs(); err != nil {
		t.Fatal(err)
	}
	for _, sp := range st.Sponsors() {
		if strings.EqualFold(strings.TrimSpace(sp.Name), "stable co") != (sp.PIN == "4821") {
			t.Errorf("%s on %s: PIN %s", sp.Name, sp.EventID, sp.PIN)
		}
	}

	// The number changes in the settings: at the next start every link of that sponsor follows, nobody else moves.
	before := map[string]string{}
	for _, sp := range st.Sponsors() {
		before[sp.Token] = sp.PIN
	}
	setPINSettings("stable co:5930", "4821")
	if err := st.EnsurePINs(); err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, sp := range st.Sponsors() {
		stable := strings.EqualFold(strings.TrimSpace(sp.Name), "stable co")
		if stable && sp.PIN != "5930" || !stable && sp.PIN != before[sp.Token] {
			t.Errorf("%s on %s after the change: PIN %s", sp.Name, sp.EventID, sp.PIN)
		}
		if sp.PIN != before[sp.Token] {
			moved++
		}
	}
	if moved != 2 {
		t.Errorf("%d links changed PIN, want the stable sponsor's 2", moved)
	}
	// Without the setting nobody is stable: the link keeps its number and New PIN gives a new one.
	setPINSettings("", "5930")
	if err := st.EnsurePINs(); err != nil {
		t.Fatal(err)
	}
	if sp, _ := st.Sponsor(rb.Token); sp.PIN != "5930" {
		t.Errorf("without the setting the link's PIN became %q", sp.PIN)
	}
	if again, _ := st.NewPIN(rb.Token); again.PIN == "5930" || len(again.PIN) != 4 {
		t.Errorf("New PIN without the setting gave %q, want a fresh number (5930 is retired)", again.PIN)
	}
}

// A retired number is never given out again, however few are left.
func TestRetiredPINNeverGiven(t *testing.T) {
	t.Cleanup(func() { setPINSettings("", "") })
	retired := make([]string, 0, 9998)
	for i := 0; i < 10000; i++ {
		if p := fmt.Sprintf("%04d", i); p != "0007" && p != "4821" {
			retired = append(retired, p)
		}
	}
	if bad := setPINSettings("Stable Co:4821", strings.Join(retired, ",")); bad != 0 {
		t.Fatalf("%d entries left out", bad)
	}
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev := luma.Event{APIId: "evt-1", Name: "SREday Test"}
	sp, err := st.AddSponsor("Acme", ev)
	if err != nil || sp.PIN != "0007" {
		t.Fatalf("the one free number is 0007, got %q, %v", sp.PIN, err)
	}
	if sp2, err := st.AddSponsor("Globex", ev); err == nil {
		t.Fatalf("no number is free, yet Globex got %q", sp2.PIN)
	}
}
