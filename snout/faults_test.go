package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Lines that report a failure are kept under their tool; a repeat with other
// numbers is the same entry; ordinary lines and "0 failed" are not kept.
func TestFaultsKeepWhatWentWrong(t *testing.T) {
	var out bytes.Buffer
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	f := openFaults(filepath.Join(t.TempDir(), "faults.json"), &out)
	f.now = func() time.Time { return now }
	lines := []string{
		"2026/12/21 12:00:00 Snap: could not start the reminder job in o1/site: GitHub answered 403\n",
		"2026/12/21 12:00:01 Snap: 14 threads read\n",
		"2026/12/21 12:00:02 snort: confirmation kept waiting (unknown-event), 9 so far\n",
		"2026/12/21 12:00:03 Snug: 2 of 2 log entries not saved\n",
		"2026/12/21 12:00:04 heartbeat: not delivered (status 0)\n",
		"2026/12/21 12:00:05 Snore: run done, 0 failed\n",
	}
	for _, l := range lines {
		f.Write([]byte(l))
	}
	now = now.Add(time.Hour)
	f.Write([]byte("2026/12/21 13:00:00 Snap: could not start the reminder job in o1/site: GitHub answered 404\n"))
	if got := out.String(); strings.Count(got, "\n") != 7 {
		t.Fatalf("every line still goes to the journal, got %d lines", strings.Count(got, "\n"))
	}
	fresh := f.fresh()
	if fresh["snap"] != 1 || fresh["snort"] != 1 || fresh["snug"] != 1 || fresh["badger"] != 1 || fresh["snore"] != 0 || len(f.items) != 4 {
		t.Fatalf("fresh: %v, %d entries", fresh, len(f.items))
	}
	var snap faultGroup
	for _, g := range f.groups("snap") {
		snap = g
	}
	if len(snap.Rows) != 1 || snap.Rows[0].N != 2 || !strings.HasSuffix(snap.Rows[0].Text, "404") || snap.Rows[0].Since == "" {
		t.Fatalf("snap rows: %+v", snap.Rows)
	}
	// a restart forgets nothing
	if err := f.save(); err != nil {
		t.Fatal(err)
	}
	g := openFaults(f.path, &out)
	g.now = f.now
	if len(g.items) != 4 || g.fresh()["snap"] != 1 {
		t.Fatalf("after a restart: %d entries", len(g.items))
	}
	// a day later the hub is quiet again, the page still lists them
	now = now.Add(25 * time.Hour)
	if n := len(g.fresh()); n != 0 {
		t.Fatalf("a day later: %v", g.fresh())
	}
	// after 30 days they go
	now = now.Add(31 * 24 * time.Hour)
	g.Write([]byte("Sniff: could not save a question\n"))
	if len(g.items) != 1 {
		t.Fatalf("after 30 days: %d entries", len(g.items))
	}
}

// The hub shows numbers only and has no login; the lines are behind the admin login.
func TestFaultsHubCountsLogBehindLogin(t *testing.T) {
	s := healthServer(t)
	old := faults
	t.Cleanup(func() { faults = old })
	var out bytes.Buffer
	faults = openFaults("", &out)
	faults.Write([]byte("Snap: could not reach Somebody Private\n"))
	mux := s.routes()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `href="/log?tool=snap"`) || !strings.Contains(body, "1 went wrong today") {
		t.Fatalf("hub: %d, count shown: %v", rec.Code, strings.Contains(body, "/log?tool=snap"))
	}
	if strings.Contains(body, "Somebody Private") || strings.Contains(body, "could not reach") {
		t.Fatal("the hub shows a log line without a login")
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/log", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/log without a login: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/log?tool=snap", nil)
	req.SetBasicAuth(s.cfg.AdminUser, s.cfg.AdminPassword)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "could not reach Somebody Private") {
		t.Fatalf("/log signed in: %d", rec.Code)
	}
}

// A handled entry leaves the hub's count and keeps its note; the same line
// logged again brings it back. The routine's API needs its token and lists
// only what is open.
func TestFaultsHandledAndTheRoutineAPI(t *testing.T) {
	s := healthServer(t)
	old := faults
	t.Cleanup(func() { faults = old })
	var out bytes.Buffer
	faults = openFaults("", &out)
	faults.Write([]byte("Snap: could not reach the list, try 1\n"))
	faults.Write([]byte("Sniff: could not save a question\n"))
	mux := s.routes()

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/log", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/api/log without the token: %d", rec.Code)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.logToken())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	var got struct {
		Instructions string
		Entries      []faultEntry
	}
	rec = call("GET", "/api/log", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got.Entries) != 2 || got.Instructions == "" {
		t.Fatalf("/api/log: %d, %d entries, %v", rec.Code, len(got.Entries), err)
	}
	var snap string
	for _, e := range got.Entries {
		if e.Tool == "snap" {
			snap = e.ID
		}
	}
	if rec = call("POST", "/api/log/"+snap, `{"note":"The list was away for a minute.","done":true}`); rec.Code != 200 {
		t.Fatalf("note: %d", rec.Code)
	}
	if rec = call("POST", "/api/log/nosuch", `{"done":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("a note for no entry: %d", rec.Code)
	}
	if f := faults.fresh(); f["snap"] != 0 || f["sniff"] != 1 || len(faults.openEntries()) != 1 {
		t.Fatalf("after handling: %v", f)
	}
	req := httptest.NewRequest("GET", "/log?tool=snap", nil)
	req.SetBasicAuth(s.cfg.AdminUser, s.cfg.AdminPassword)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "The list was away for a minute.") || !strings.Contains(body, "handled, open again") {
		t.Fatal("/log does not show the note of a handled entry")
	}
	// the same line again (another number): open, marked as back, note kept
	faults.Write([]byte("Snap: could not reach the list, try 2\n"))
	open := faults.openEntries()
	if faults.fresh()["snap"] != 1 || len(open) != 2 {
		t.Fatalf("it came back: %v", faults.fresh())
	}
	for _, e := range open {
		if e.Tool == "snap" && (!e.Back || e.Note == "" || e.N != 2) {
			t.Fatalf("back: %+v", e)
		}
	}
	// the button on /log
	req = httptest.NewRequest("POST", "/log/"+snap, strings.NewReader("tool=snap"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(s.cfg.AdminUser, s.cfg.AdminPassword)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/log?tool=snap" || faults.fresh()["snap"] != 0 {
		t.Fatalf("the button: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}
