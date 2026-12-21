package snap

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/sites"
)

// dueRig: a Snap with one upcoming event and no network.
func dueRig(t *testing.T, now time.Time) *Server {
	t.Helper()
	s := mailRig(t, now)
	s.cfg.Repos = []string{"o/sreday", "o2/2026.promptengineering.rocks"}
	tz := time.FixedZone("", 5*3600+1800) // +05:30
	s.lineups.list = []Lineup{
		{Repo: "o/sreday", Dir: "2026-testcity-q4", Brand: "SREday", City: "Testcity", Start: time.Date(2026, 12, 5, 9, 30, 0, 0, tz)},
		{Repo: "o2/2026.promptengineering.rocks", Dir: "2026-other-q4", Brand: "PEC", City: "Other", Start: time.Date(2026, 12, 5, 9, 0, 0, 0, tz)},
	}
	s.lineups.at = now
	s.dispatchFn = func(repo, wf string) (int, error) { return 204, nil }
	return s
}

func report(t *testing.T, s *Server, body string) {
	t.Helper()
	if rec := call(t, s.Handler(), "POST", "/api/mail", "Bearer "+s.mail.key, body); rec.Code != 200 {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
}

// A day-1 reminder goes on the ledger before the day (not PEC's: LLMday's
// reminder reaches them), and nothing by 16:00 local makes it missed and an alert.
func TestDueMissedBecomesAlert(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := dueRig(t, now)
	s.mailTick(now)
	if len(s.mail.due) != 1 {
		t.Fatalf("ledger: %+v", s.mail.due)
	}
	it := s.mail.due["deckdump-remind/sreday/2026-testcity-q4"]
	if it == nil || it.State != "waiting" || it.Due.UTC().Format("15:04") != "06:30" || it.End.UTC().Format("15:04") != "10:30" {
		t.Fatalf("item: %+v", it)
	}
	if len(s.mailAlerts(now)) != 0 {
		t.Fatal("an alert before anything was due")
	}
	late := time.Date(2026, 12, 5, 10, 31, 0, 0, time.UTC)
	s.now = func() time.Time { return late }
	s.lineups.at = late
	s.mailTick(late)
	if it.State != "missed" {
		t.Fatalf("not missed: %+v", it)
	}
	al := s.mailAlerts(late)
	if len(al) == 0 || !strings.HasPrefix(al[0].Text, "MISSED") || !strings.Contains(al[0].Link, "github.com/o/sreday/actions") {
		t.Fatalf("alerts: %+v", al)
	}
	// Handled: gone.
	if rec := call(t, s.Handler(), "POST", "/admin/mail/ack", "pw", "key="+al[0].Key); rec.Code != 303 {
		t.Fatalf("ack: %d", rec.Code)
	}
	for _, a := range s.mailAlerts(late) {
		if a.Key == al[0].Key {
			t.Fatal("handled alert still shown")
		}
	}
	// The catch-up a week later: late, no longer missed.
	week := late.Add(7 * 24 * time.Hour)
	s.now = func() time.Time { return week }
	report(t, s, `{"flow":"deckdump-remind","source":"sreday","outcome":"sent","recipients":9,"key":"2026-testcity-q4","every":3600}`)
	if it.State != "late" || it.Note != "9 recipients" {
		t.Fatalf("catch-up: %+v", it)
	}
}

// A sent report inside the window: on time. A skipped one: not needed.
func TestDueSettledByReports(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := dueRig(t, now)
	s.mailTick(now)
	in := time.Date(2026, 12, 5, 7, 5, 0, 0, time.UTC)
	s.now = func() time.Time { return in }
	report(t, s, `{"flow":"deckdump-remind","source":"sreday","outcome":"sent","recipients":3,"key":"2026-testcity-q4"}`)
	it := s.mail.due["deckdump-remind/sreday/2026-testcity-q4"]
	if it.State != "ontime" {
		t.Fatalf("%+v", it)
	}
	s.mailTick(in.Add(5 * time.Hour))
	if it.State != "ontime" {
		t.Fatal("a sent reminder turned missed")
	}
	// Older scripts send no key: matched by the event's name.
	s2 := dueRig(t, now)
	s2.mailTick(now)
	s2.now = func() time.Time { return in }
	report(t, s2, `{"flow":"deckdump-remind","source":"sreday","outcome":"skipped","event":"SREday Testcity 2026 Q4","reason":"every talk has a deck (5 talks)"}`)
	if it := s2.mail.due["deckdump-remind/sreday/2026-testcity-q4"]; it.State != "notneeded" {
		t.Fatalf("by name: %+v", it)
	}
	// The ledger survives a restart.
	s3, err := testNew(t, s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if it := s3.mail.due["deckdump-remind/sreday/2026-testcity-q4"]; it == nil || it.State != "ontime" {
		t.Fatalf("after restart: %+v", it)
	}
}

// Snap starts a quiet repo's reminder job, once an hour at most, and not a
// repo that reported lately; a refusal is an alert.
func TestDispatchQuietRepos(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := dueRig(t, now)
	var started []string
	s.dispatchFn = func(repo, wf string) (int, error) {
		started = append(started, repo+" "+wf)
		if strings.Contains(repo, "promptengineering") {
			return 403, fmt.Errorf("GitHub said 403: Resource not accessible")
		}
		return 204, nil
	}
	s.now = func() time.Time { return now.Add(-10 * time.Minute) }
	report(t, s, `{"flow":"deckdump-remind","source":"sreday","outcome":"checked","every":3600}`)
	s.now = func() time.Time { return now }
	s.mailTick(now)
	if len(started) != 1 || started[0] != "o2/2026.promptengineering.rocks deckdump-remind.yml" {
		t.Fatalf("started: %v", started)
	}
	found := false
	for _, a := range s.mailAlerts(now) {
		found = found || strings.HasPrefix(a.Text, "CAN'T START")
	}
	if !found {
		t.Fatalf("no alert for the refusal: %+v", s.mailAlerts(now))
	}
	s.mailTick(now.Add(20 * time.Minute)) // too soon again
	if len(started) != 1 {
		t.Fatalf("started twice: %v", started)
	}
	s.mailTick(now.Add(70 * time.Minute)) // both quiet for over 55 minutes now
	if len(started) != 3 {
		t.Fatalf("hourly: %v", started)
	}
}

// The dashboard draws, with the alert and the charts; the Log menu counts alerts.
func TestMailDashboard(t *testing.T) {
	now := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	s := dueRig(t, now)
	s.mail.due = map[string]*dueItem{}
	s.mailTick(now.Add(-48 * time.Hour))
	s.mailTick(now)
	report(t, s, `{"flow":"onboarding","source":"onboarding-form","outcome":"sent","recipients":2,"event":"SREday Testcity 2026"}`)
	report(t, s, `{"flow":"lead-form","source":"lead-form","outcome":"failed","reason":"quota"}`)
	rec := call(t, s.Handler(), "GET", "/admin/mail?d=7", "pw", "")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "MISSED") || !strings.Contains(body, "FAILED") || strings.Count(body, "<svg") < 4 ||
		!strings.Contains(body, "Speaker onboarding") {
		t.Fatalf("dashboard: %d\n%s", rec.Code, body)
	}
	if rec := call(t, s.Handler(), "GET", "/admin/mail", "", ""); rec.Code != 401 {
		t.Fatalf("no login: %d", rec.Code)
	}
	page := call(t, s.Handler(), "GET", "/", "pw", "").Body.String()
	if !strings.Contains(page, `class="n alertn"`) || !strings.Contains(page, "Open the mail dashboard") || !strings.Contains(page, `data-v="both"`) ||
		!strings.Contains(page, `class="pillbtn mailbtn alerting" href="/snap/admin/mail"`) {
		t.Fatal("Log menu: no alert count, dashboard link or switch")
	}
}

// Mail lines come from memory: a page never reads mail.jsonl again.
func TestMailLinesInMemory(t *testing.T) {
	// The restarted Snap loads on the real clock (s2.now is set after New),
	// so a fixed date here aged out of checkKeep on 2026-12-08.
	now := time.Now().UTC().Truncate(time.Minute)
	s := mailRig(t, now)
	report(t, s, `{"flow":"fasttrack","source":"fasttrack-form","outcome":"sent","recipients":1}`)
	if len(s.mail.lines) != 1 || len(s.mailRows(now)) != 1 {
		t.Fatalf("lines: %d", len(s.mail.lines))
	}
	s2, err := testNew(t, s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	s2.now = s.now
	if len(s2.mail.lines) != 1 || len(s2.mail.checks["fasttrack|fasttrack-form"]) != 1 {
		t.Fatal("lines or check-ins lost on restart")
	}
}

// One quiet repo among fresh ones: the alert names that repo and its silence,
// not the newest report of the flow.
func TestQuietNamesOnlyQuietSources(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := dueRig(t, now)
	s.now = func() time.Time { return now.Add(-8 * time.Hour) }
	report(t, s, `{"flow":"deckdump-remind","source":"sreday","outcome":"checked","every":3600}`)
	s.now = func() time.Time { return now.Add(-9 * time.Minute) }
	report(t, s, `{"flow":"deckdump-remind","source":"pec","outcome":"checked","every":3600}`)
	s.now = func() time.Time { return now }
	var q []string
	for _, a := range s.mailAlerts(now) {
		if strings.HasPrefix(a.Text, "QUIET") {
			q = append(q, a.Text)
		}
	}
	if len(q) != 1 || !strings.Contains(q[0], "no report from sreday 8h") || strings.Contains(q[0], "pec") {
		t.Fatalf("quiet: %v", q)
	}
}

// The start is a repository event (the keys Snort holds may send one; they
// may not start a workflow directly, which GitHub refused with 403).
func TestDispatchSendsARepositoryEvent(t *testing.T) {
	var path, body, auth string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, body, auth = r.Method+" "+r.URL.Path, string(b), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer gh.Close()
	api0 := sites.APIURL
	sites.APIURL = gh.URL
	t.Cleanup(func() { sites.APIURL = api0 })
	t.Setenv("SNORT_GITHUB_TOKENS", "o1=key-one")
	s := &Server{}
	code, err := s.dispatch("o1/site", remindWF)
	if err != nil || code != 204 {
		t.Fatalf("dispatch: %d %v", code, err)
	}
	if path != "POST /repos/o1/site/dispatches" || body != `{"event_type":"deckdump-remind"}` || auth != "Bearer key-one" {
		t.Fatalf("sent %q %q %q", path, body, auth)
	}
	if _, err := s.dispatch("nobody/site", remindWF); err == nil {
		t.Fatal("no key for the owner: want an error")
	}
}
