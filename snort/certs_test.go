package snort

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A stand-in for certified.fyi: it keeps what Snort sent and answers as the
// real one does. Everyone here is invented.
type fakeCertified struct {
	mu      sync.Mutex
	batches [][]certItem
	certs   map[string]map[string]any // idempotency key -> certificate
	amends  []map[string]any
	down    bool
	domain  string
	n       int
}

const fakeCertKey = "cfy_testkey"

func (f *fakeCertified) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("Authorization") != "Bearer "+fakeCertKey {
		answer(401, map[string]string{"error": "Invalid or revoked key"})
		return
	}
	if f.down {
		answer(500, map[string]string{"error": "Internal server error"})
		return
	}
	p := r.URL.Path
	switch {
	case p == "/api/v0/issuing-key":
		answer(200, map[string]any{"organisation_id": 7, "domain": f.domain, "can_issue": true})
	case p == "/api/v0/organisations/7/certificates/batch":
		var b certBatch
		json.NewDecoder(r.Body).Decode(&b)
		f.batches = append(f.batches, b.Items)
		var results []map[string]any
		for _, it := range b.Items {
			status := "exists"
			if f.certs[it.Key] == nil {
				f.n++
				status = "created"
				f.certs[it.Key] = map[string]any{"idempotency_key": it.Key, "certificate_id": "CERT" + strconv.Itoa(f.n), "name": it.Name}
			}
			results = append(results, map[string]any{"idempotency_key": it.Key, "status": status, "certificate_id": f.certs[it.Key]["certificate_id"]})
		}
		answer(200, map[string]any{"results": results})
	case p == "/api/v0/organisations/7/certificates/issued":
		items := []map[string]any{}
		for _, c := range f.certs {
			items = append(items, c)
		}
		answer(200, map[string]any{"items": items, "total": len(items)})
	case p == "/api/v0/organisations/7/amend-requests":
		answer(200, map[string]any{"items": append([]map[string]any{}, f.amends...)})
	case strings.HasSuffix(p, "/replace"):
		var b struct{ Name string }
		json.NewDecoder(r.Body).Decode(&b)
		old := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v0/organisations/7/certificates/"), "/replace")
		for _, c := range f.certs {
			if c["certificate_id"] == old {
				f.n++
				c["certificate_id"], c["name"] = "CERT"+strconv.Itoa(f.n), b.Name
				answer(201, map[string]any{"certificate_id": c["certificate_id"]})
				return
			}
		}
		answer(404, map[string]string{"error": "Certificate not found"})
	default:
		answer(404, map[string]string{"error": "not found"})
	}
}

func (f *fakeCertified) emailAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.certs {
		c["notified_at"] = "2027-01-13T10:00:00Z"
	}
}

const certTestEvent = "sreday/2027-testville-q1"

type certTestWorld struct {
	s      *Server
	fake   *fakeCertified
	sheet  *fakeSheet
	guests []CertGuest
	mails  []string
	now    time.Time
}

// certWorld: an event that kicked off a day ago, three talks in the sheet
// (one a no-show, one row still a placeholder), guests on Luma and a badge log.
func certWorld(t *testing.T) *certTestWorld {
	t.Helper()
	s, _, _, _, _, _ := speakerWorld(t)
	w := &certTestWorld{s: s, fake: &fakeCertified{certs: map[string]map[string]any{}, domain: "sreday.com"}}
	ts := httptest.NewServer(w.fake)
	t.Cleanup(ts.Close)
	old := certifiedURL
	certifiedURL = ts.URL
	t.Cleanup(func() { certifiedURL = old })
	w.sheet = &fakeSheet{header: []string{"status", "name", "title", ""}, rows: [][]string{
		{"", "Ada Example & Ben Sample", "Talk One", "ada@example.com ; ben.sample@example.com"},
		{"noshow", "Cy Placeholder", "Talk Two", "cy@example.com"},
		{"", "Dee", "Talk Three", "dee.vance@example.com"},
		{"", "Acme Keynote", "", ""},
	}}
	s.sp.sheet = w.sheet
	start := time.Date(2027, 1, 12, 9, 0, 0, 0, time.UTC)
	s.mu.Lock()
	s.events = map[string][]Event{
		"sreday": {
			{ID: certTestEvent, Brand: "sreday", Name: "SREday Testville 2027 Q1", Day: "2027-01-12", City: "Testville", Luma: "evt-test1", Start: start},
			{ID: "sreday/2026-oldtown-q4", Brand: "sreday", Name: "SREday Oldtown 2026 Q4", Day: "2026-12-01", City: "Oldtown", Luma: "evt-test1", Start: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
		},
	}
	s.mu.Unlock()
	w.now = start.Add(24*time.Hour + 5*time.Minute)
	s.now = func() time.Time { return w.now }
	w.guests = []CertGuest{{"Eli Marsh", "eli@example.com"}, {"J", "jx@example.com"}, {"Ada Example", "ada@example.com"}, {"Doggy", "d@example.com"}, {"Fay R", "fay@example.com"}}
	s.SetCertTools(func(id string) ([]CertGuest, error) {
		if id != "evt-test1" {
			t.Errorf("guests asked for %q", id)
		}
		return append([]CertGuest(nil), w.guests...), nil
	}, func(brand, event, outcome string, n int, reason string) {
		w.mails = append(w.mails, outcome+" "+strconv.Itoa(n))
	})
	os.MkdirAll(filepath.Join(s.cfg.DataDir, "checkins"), 0o700)
	os.WriteFile(filepath.Join(s.cfg.DataDir, "checkins", "evt-test1.csv"), []byte(strings.Join([]string{
		"Time,Name,Email,Job title,Company,How,Result,Error,Laptop,Event,Event ID,Entry ID,LinkedIn",
		"2027-01-12 09:01:00,Gus Walkin,,,,walk-in,printed,,L1,E,evt-test1,a1,",
		"2027-01-12 09:02:00,Eli Marsh,eli@example.com,,,scan,printed,,L1,E,evt-test1,a2,",
		"2027-01-12 09:03:00,Hal Jammed,hal@example.com,,,scan,failed,jam,L1,E,evt-test1,a3,",
	}, "\n")+"\n"), 0o600)
	return w
}

func (w *certTestWorld) setKey() {
	w.s.ct.mu.Lock()
	w.s.ct.keys["sreday"] = certKey{Key: fakeCertKey, Org: 7, Domain: "sreday.com"}
	w.s.ct.mu.Unlock()
}

func (w *certTestWorld) run() *certRun {
	w.s.ct.mu.Lock()
	defer w.s.ct.mu.Unlock()
	return cloneRun(w.s.ct.runs[certTestEvent], certTestEvent)
}

func (w *certTestWorld) wait(t *testing.T, id string) {
	t.Helper()
	for i := 0; i < 400; i++ {
		w.s.ct.mu.Lock()
		busy := w.s.ct.busy[id]
		w.s.ct.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the run never ended")
}

func certStates(r *certRun) map[string]string {
	out := map[string]string{}
	for _, p := range r.People {
		out[p.Role+" "+p.Name] = p.State
	}
	return out
}

func certForm(t *testing.T, s *Server, path string, fields map[string]string, want int) string {
	t.Helper()
	multi := map[string][]string{}
	for k, v := range fields {
		multi[k] = []string{v}
	}
	body, ct := formData(multi, nil)
	rec := do(t, s.Handler(), "POST", path, body, ct, true)
	if rec.Code != want {
		t.Fatalf("POST %s answered %d %s, want %d", path, rec.Code, rec.Body.String(), want)
	}
	return rec.Body.String()
}

func TestCertificatesGoOutOnceThenTopUp(t *testing.T) {
	w := certWorld(t)
	w.setKey()
	// An hour before they are due nothing happens.
	w.now = w.now.Add(-time.Hour)
	w.s.certTickOnce()
	if len(w.fake.batches) != 0 || len(w.run().People) != 0 {
		t.Fatal("a run before 24 hours after kick-off")
	}
	w.now = w.now.Add(time.Hour)
	w.s.certTickOnce()
	if len(w.fake.batches) != 1 {
		t.Fatalf("%d batches, want one", len(w.fake.batches))
	}
	got := map[string]certItem{}
	for _, it := range w.fake.batches[0] {
		got[it.Name] = it
	}
	for name, tpl := range map[string]uint{"Ada Example": 1, "Ben Sample": 1, "Dee Vance": 1, "Eli Marsh": 3, "Fay R": 3} {
		if got[name].Template != tpl || got[name].Email == "" {
			t.Errorf("%s: sent as %+v, want template %d", name, got[name], tpl)
		}
	}
	if len(got) != 5 {
		t.Errorf("sent %d people, want 5 (no no-show, no placeholder row, no speaker twice, no fake name): %v", len(got), got)
	}
	if got["Ada Example"].Description != "Talk One" || got["Eli Marsh"].Description == "" {
		t.Errorf("descriptions: %q, %q", got["Ada Example"].Description, got["Eli Marsh"].Description)
	}
	st := certStates(w.run())
	for who, want := range map[string]string{"speaker Dee Vance": cIssued, "attendee J": cNameOut, "attendee Doggy": cNameOut, "attendee Gus Walkin": cNoEmail, "attendee Fay R": cIssued} {
		if st[who] != want {
			t.Errorf("%s is %q, want %q (all: %v)", who, st[who], want, st)
		}
	}
	if r := w.run(); r.State != "done" || len(w.mails) != 1 || w.mails[0] != "sent 5" {
		t.Errorf("state %q, mail log %v", r.State, w.mails)
	}
	// Ten minutes on: only a look at what certified.fyi did since.
	w.fake.emailAll()
	w.fake.amends = []map[string]any{
		{"id": 1, "idempotency_key": got["Fay R"].Key, "from_name": "Fay R", "name": "Fay Rowan", "status": "applied", "created_at": "2027-01-13T11:00:00Z"},
		{"id": 2, "idempotency_key": got["Eli Marsh"].Key, "from_name": "Eli Marsh", "name": "Otto Berg", "status": "refused", "created_at": "2027-01-13T11:05:00Z"},
	}
	w.fake.certs[got["Fay R"].Key]["name"] = "Fay Rowan"
	w.now = w.now.Add(10 * time.Minute)
	w.s.certTickOnce()
	w.s.certTickOnce()
	r := w.run()
	if len(w.fake.batches) != 1 {
		t.Fatal("issued again within the day")
	}
	if st := certStates(r); st["attendee Fay Rowan"] != cEmailed || st["speaker Ada Example"] != cEmailed {
		t.Errorf("emails and the amended name were not read back: %v", st)
	}
	if len(r.Refused) != 1 || r.Refused[0].To != "Otto Berg" {
		t.Errorf("refused tries: %+v", r.Refused)
	}
	// The next day someone checked in late: only they are sent.
	w.guests = append(w.guests, CertGuest{"Ida Late", "ida@example.com"})
	w.now = w.now.Add(24 * time.Hour)
	w.s.certTickOnce()
	if len(w.fake.batches) != 2 || len(w.fake.batches[1]) != 1 || w.fake.batches[1][0].Name != "Ida Late" {
		t.Fatalf("the top-up sent %v", w.fake.batches[1:])
	}
	if st := certStates(w.run()); st["attendee Fay Rowan"] != cEmailed {
		t.Errorf("the top-up undid an amended name: %v", st)
	}
	// After the week it no longer collects.
	w.guests = append(w.guests, CertGuest{"Jo Later", "jo@example.com"})
	w.now = w.now.Add(8 * 24 * time.Hour)
	w.s.certTickOnce()
	if len(w.fake.batches) != 2 {
		t.Fatal("still issuing after the week")
	}
	// The page lists people with masked addresses only.
	rec := do(t, w.s.Handler(), "GET", "/certificates", nil, "", true)
	page := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(page, "Fay Rowan") || !strings.Contains(page, "e•••@example.com") || strings.Contains(page, "eli@example.com") || strings.Contains(page, fakeCertKey) {
		t.Errorf("the page: %d, names shown, addresses masked, no key", rec.Code)
	}
	if !strings.Contains(page, "Fay R → Fay Rowan") || !strings.Contains(page, "Eli Marsh → Otto Berg") {
		t.Error("the page does not list the amended and refused names")
	}
}

func TestCertificateRunStopsAndIsFinished(t *testing.T) {
	w := certWorld(t)
	w.s.certTickOnce() // no key yet: nothing by itself, the card says what is missing
	if page := do(t, w.s.Handler(), "GET", "/certificates", nil, "", true).Body.String(); len(w.run().People) != 0 || len(w.mails) != 0 || !strings.Contains(page, "waits for an issuing key") {
		t.Fatal("without a key the clock must wait, and the card must say so")
	}
	certForm(t, w.s, "/admin/certs/run", map[string]string{"event": certTestEvent, "mode": "again"}, 200)
	w.wait(t, certTestEvent)
	r := w.run()
	if r.State != "stopped" || !strings.Contains(r.Why, "no issuing key for SREday") || len(w.fake.batches) != 0 {
		t.Fatalf("without a key: %q %q", r.State, r.Why)
	}
	if len(r.People) == 0 || len(w.mails) != 1 || !strings.HasPrefix(w.mails[0], "failed") {
		t.Fatalf("a stopped run keeps who it collected and tells the mail log: %d people, %v", len(r.People), w.mails)
	}
	// It tries again after half an hour, not before.
	w.setKey()
	w.fake.down = true
	w.now = w.now.Add(10 * time.Minute)
	w.s.certTickOnce()
	if w.run().Tried.Equal(w.now) {
		t.Fatal("tried again after ten minutes")
	}
	w.now = w.now.Add(25 * time.Minute)
	w.s.certTickOnce()
	if r := w.run(); r.State != "stopped" || !strings.Contains(r.Why, "Internal server error") {
		t.Fatalf("certified.fyi down: %q %q", r.State, r.Why)
	}
	page := do(t, w.s.Handler(), "GET", "/certificates", nil, "", true).Body.String()
	if !strings.Contains(page, `class="why"`) || !strings.Contains(page, "Finish what's left") {
		t.Error("the page does not show why it stopped, or the button to finish")
	}
	w.fake.down = false
	certForm(t, w.s, "/admin/certs/run", map[string]string{"event": certTestEvent, "mode": "finish"}, 200)
	w.wait(t, certTestEvent)
	if r := w.run(); r.State != "done" || len(w.fake.batches) != 1 || len(w.fake.batches[0]) != 5 {
		t.Fatalf("finish: %q, batches %v", r.State, w.fake.batches)
	}
	// Run again: finished people stay finished, nobody is issued twice.
	certForm(t, w.s, "/admin/certs/run", map[string]string{"event": certTestEvent, "mode": "again"}, 200)
	w.wait(t, certTestEvent)
	if len(w.fake.batches) != 1 || len(w.fake.certs) != 5 {
		t.Fatalf("run again sent %d batches, %d certificates", len(w.fake.batches), len(w.fake.certs))
	}
}

func TestOldEventsAreOnlyTried(t *testing.T) {
	w := certWorld(t)
	w.setKey()
	old := "sreday/2026-oldtown-q4"
	if body := certForm(t, w.s, "/admin/certs/run", map[string]string{"event": old, "mode": "again"}, 422); !strings.Contains(body, "before certificates were automatic") {
		t.Fatalf("an old event: %s", body)
	}
	certForm(t, w.s, "/admin/certs/run", map[string]string{"event": old, "mode": "dry"}, 200)
	w.wait(t, old)
	w.s.certTickOnce()
	w.s.ct.mu.Lock()
	r := w.s.ct.runs[old]
	w.s.ct.mu.Unlock()
	if r == nil || r.State != "dry" || certCount(r.People)[cReady] != 5 {
		t.Fatalf("the try: %+v", r)
	}
	for _, b := range w.fake.batches {
		for _, it := range b {
			if strings.Contains(it.Key, "oldtown") {
				t.Fatal("an old event was issued")
			}
		}
	}
	if n := len(w.fake.batches); n != 1 { // the tick issued the due event only
		t.Fatalf("%d batches", n)
	}
}

func TestCertMergeAndColumns(t *testing.T) {
	a := certNewPerson("attendee", "Eli Marsh", "eli@example.com", "")
	a.State, a.CertID, a.Name = cEmailed, "CERT1", "Eli Marsch"
	b := certNewPerson("attendee", "Gus Walkin", "", "")
	b.Email, b.Hand, b.State = "gus@example.com", true, cReady
	gone := certNewPerson("attendee", "Left Out", "left@example.com", "")
	out := certMerge([]*certPerson{a, b, gone}, []*certPerson{
		certNewPerson("attendee", "Eli Marsh", "eli@example.com", ""),
		certNewPerson("attendee", "Gus Walkin", "", ""),
		certNewPerson("attendee", "Gus Walkin", "gus@example.com", ""), // the address reached Luma later
		certNewPerson("attendee", "New Person", "new@example.com", ""),
	})
	st := certStates(&certRun{People: out})
	if len(out) != 3 || st["attendee Eli Marsch"] != cEmailed || st["attendee Gus Walkin"] != cReady || st["attendee New Person"] != cReady {
		t.Fatalf("merge: %v", st)
	}
	if c := certEmailCol([]string{"name", "title", ""}, [][]string{{"A", "T", "a@example.com"}}); c != 2 {
		t.Errorf("blank-headed email column: %d", c)
	}
	if c := certEmailCol([]string{"Name1", "Email", "Title"}, nil); c != 1 {
		t.Errorf("named email column: %d", c)
	}
	if certMask("priya@example.com") != "p•••@example.com" || certEmailOK("not an address") || !certEmailOK("a@b.co") {
		t.Error("mask or address check")
	}
}

// The four buttons of the tab, for the route walk (routes_test.go).
func certRouteCases() map[string]routeCase {
	return map[string]routeCase{
		"/admin/certs/run": {"formdata", func(t *testing.T) {
			w := certWorld(t)
			w.setKey()
			certForm(t, w.s, "/admin/certs/run", map[string]string{"event": certTestEvent, "mode": "again"}, 200)
			w.wait(t, certTestEvent)
			if len(w.fake.certs) != 5 {
				t.Fatalf("%d certificates after the button", len(w.fake.certs))
			}
			certForm(t, w.s, "/admin/certs/run", map[string]string{"event": "sreday/nowhere", "mode": "again"}, 422)
		}},
		"/admin/certs/name": {"formdata", func(t *testing.T) {
			w := certWorld(t)
			w.setKey()
			w.s.certTickOnce()
			var doggy, eli string
			for _, p := range w.run().People {
				switch p.Typed {
				case "Doggy":
					doggy = p.Key
				case "Eli Marsh":
					eli = p.Key
				}
			}
			// A name that was not usable is set and goes out with the next run.
			certForm(t, w.s, "/admin/certs/name", map[string]string{"event": certTestEvent, "key": doggy, "name": "Dora Gray"}, 200)
			certForm(t, w.s, "/admin/certs/run", map[string]string{"event": certTestEvent, "mode": "again"}, 200)
			w.wait(t, certTestEvent)
			if c := w.fake.certs[doggy]; c == nil || c["name"] != "Dora Gray" {
				t.Fatalf("the fixed name was not issued (or a new collection undid it): %v", c)
			}
			// A certificate that exists is replaced.
			before := w.fake.certs[eli]["certificate_id"]
			certForm(t, w.s, "/admin/certs/name", map[string]string{"event": certTestEvent, "key": eli, "name": "Eli Marsch"}, 200)
			if c := w.fake.certs[eli]; c["name"] != "Eli Marsch" || c["certificate_id"] == before {
				t.Fatalf("the certificate was not replaced: %v", c)
			}
			certForm(t, w.s, "/admin/certs/name", map[string]string{"event": certTestEvent, "key": eli, "name": " "}, 422)
		}},
		"/admin/certs/email": {"formdata", func(t *testing.T) {
			w := certWorld(t)
			w.setKey()
			w.s.certTickOnce()
			var gus string
			for _, p := range w.run().People {
				if p.Typed == "Gus Walkin" {
					gus = p.Key
				}
			}
			certForm(t, w.s, "/admin/certs/email", map[string]string{"event": certTestEvent, "key": gus, "email": "nonsense"}, 422)
			certForm(t, w.s, "/admin/certs/email", map[string]string{"event": certTestEvent, "key": gus, "email": "Gus@Example.com"}, 200)
			certForm(t, w.s, "/admin/certs/run", map[string]string{"event": certTestEvent, "mode": "finish"}, 200)
			w.wait(t, certTestEvent)
			last := w.fake.batches[len(w.fake.batches)-1]
			if len(last) != 1 || last[0].Email != "gus@example.com" || last[0].Name != "Gus Walkin" {
				t.Fatalf("the typed address was not used: %+v", last)
			}
		}},
		"/admin/certs/key": {"formdata", func(t *testing.T) {
			w := certWorld(t)
			if body := certForm(t, w.s, "/admin/certs/key", map[string]string{"brand": "sreday", "key": "cfy_wrong"}, 422); !strings.Contains(body, "not accepted") {
				t.Fatalf("a wrong key: %s", body)
			}
			if body := certForm(t, w.s, "/admin/certs/key", map[string]string{"brand": "llmday", "key": fakeCertKey}, 422); !strings.Contains(body, "issues for sreday.com") {
				t.Fatalf("another organisation's key: %s", body)
			}
			certForm(t, w.s, "/admin/certs/key", map[string]string{"brand": "sreday", "key": " " + fakeCertKey + " "}, 200)
			if k, ok := w.s.certKeyOf("sreday"); !ok || k.Org != 7 || k.Key != fakeCertKey {
				t.Fatalf("the key was not kept: %v", ok)
			}
			var onDisk map[string]certKey
			if !readJSON(w.s.certKeysPath(), &onDisk) || onDisk["sreday"].Org != 7 {
				t.Fatal("the key is not on disk")
			}
			page := do(t, w.s.Handler(), "GET", "/certificates", nil, "", true).Body.String()
			if strings.Contains(page, fakeCertKey) || !strings.Contains(page, "key saved") {
				t.Fatal("the page shows the key, or does not say it is saved")
			}
		}},
	}
}

func TestCertificatesPagePostsFormData(t *testing.T) {
	page, _ := templateFS.ReadFile("templates/certificates.html")
	for _, want := range []string{"var f = new FormData(); Object.keys(data)", "post('admin/certs/run', { event: eventOf(run), mode: run.dataset.run })", `data-post="admin/certs/name"`, `data-post="admin/certs/email"`, `data-post="admin/certs/key"`} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the page no longer has %q: update the route walk to what it sends now", want)
		}
	}
}
