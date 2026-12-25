package snitch

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var campinas = Event{ID: "sreday/2026-campinas-q4", Brand: "sreday", Name: "SREday Campinas", Day: "2026-12-02", EndDay: "2026-12-03",
	URL: "https://www.sreday.com/2026-campinas-q4/", Base: "https://www.sreday.com/", CFP: "https://cfp.ninja/e/sreday-2026-campinas-q4", Luma: "evt-abc"}

var mlops = Event{ID: "conf42/mlops2026", Brand: "conf42", Name: "Conf42 MLOps 2026", Day: "2026-11-19", EndDay: "2026-11-19", URL: "https://www.conf42.com/mlops2026", Base: "https://www.conf42.com/"}

// testServer: Wednesday 18 Nov 2026, 10:00 UK time, two events known.
func testServer(t *testing.T) (*Server, http.Handler, *time.Time) {
	t.Helper()
	s, err := New(Config{Base: "/snitch", DataDir: t.TempDir(), AdminUser: "admin", AdminPassword: "pw", TZ: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.events.list = []Event{campinas, mlops}
	return s, s.Handler(), &now
}

type reply struct {
	code int
	body string
	hdr  http.Header
}

func call(t *testing.T, h http.Handler, method, path string, form url.Values, set func(*http.Request)) reply {
	t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if set != nil {
		set(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return reply{w.Code, w.Body.String(), w.Header()}
}

func admin(r *http.Request) { r.SetBasicAuth("admin", "pw") }

func TestWeeks(t *testing.T) {
	mon, ok := mondayOf("2026-W47")
	if !ok || mon.Format(dayFmt) != "2026-11-16" {
		t.Fatalf("monday of W47 = %v", mon)
	}
	if id := weekID(time.Date(2026, 11, 22, 23, 0, 0, 0, time.UTC)); id != "2026-W47" {
		t.Fatalf("sunday is in %s", id)
	}
	if mon, _ := mondayOf("2027-W01"); mon.Format(dayFmt) != "2027-01-04" {
		t.Fatalf("2027-W01 starts %v", mon)
	}
	for id, want := range map[string]string{"2026-W47": "November 16-20 2026", "2026-W49": "Nov 30 - Dec 4 2026", "2026-W53": "Dec 28 2026 - Jan 1 2027"} {
		m, _ := mondayOf(id)
		if got := weekLabel(m); got != want {
			t.Fatalf("label of %s: %q, want %q", id, got, want)
		}
	}
	if fmtMin(90) != "1 h 30" || fmtMin(30) != "30 min" || fmtMin(120) != "2 h" {
		t.Fatal("fmtMin")
	}
}

func TestMissionTiming(t *testing.T) {
	get := func(id string) Mission {
		for _, m := range catalogue {
			if m.ID == id {
				return m
			}
		}
		t.Fatalf("no mission %s", id)
		return Mission{}
	}
	day := func(s string) time.Time { return parseDay(s) }
	mon := day("2026-11-16")
	today := day("2026-11-18")
	for id, want := range map[string]string{
		"ip-teasers":  "due",   // 11-18 Nov
		"ip-tomorrow": "later", // 1 Dec
		"ip-li-event": "late",  // closed 2 Nov, the event is still ahead
		"ip-decks":    "later", // after the event
		"ip-general":  "late",
	} {
		if got := get(id).status(campinas, mon, today); got != want {
			t.Errorf("%s in the week of 16 Nov: %q, want %q", id, got, want)
		}
	}
	// "This week" post: the Monday of the event's week.
	if from, to := get("ip-this-week").window(campinas); from.Format(dayFmt) != "2026-11-30" || !from.Equal(to) {
		t.Errorf("this-week window %v %v", from, to)
	}
	// The event is over: nothing to prepare any more, only the after-event work.
	mon, today = day("2026-11-30"), day("2026-12-05")
	for id, want := range map[string]string{"ip-teasers": "", "ip-tomorrow": "", "ip-speaker-posts": "", "ip-decks": "due", "ip-approve-heroes": "due"} {
		if got := get(id).status(campinas, mon, today); got != want {
			t.Errorf("%s after the event: %q, want %q", id, got, want)
		}
	}
	// A week later nothing about it is offered.
	mon, today = day("2026-12-14"), day("2026-12-14")
	for _, m := range catalogue {
		if m.fits("sreday") && m.To <= 10 { // the recordings posts run for a month after
			if got := m.status(campinas, mon, today); got != "" {
				t.Errorf("%s still offered after the event's week: %q", m.ID, got)
			}
		}
	}
	// The Luma set goes with every event.
	if lu := get("lu-blast"); !lu.fits("sreday") || !lu.fits("conf42") || lu.status(campinas, day("2026-11-23"), day("2026-11-23")) != "due" {
		t.Error("Luma missions should be offered for every event")
	}
	// In-person and Conf42 sets never mix.
	if get("ip-teasers").fits("conf42") || get("c42-teasers").fits("sreday") || !get("c42-teasers").fits("conf42") || !get("ip-teasers").fits("pec") {
		t.Error("sets mixed")
	}
}

func TestLinks(t *testing.T) {
	var teasers, c42 Mission
	for _, m := range catalogue {
		switch m.ID {
		case "ip-teasers":
			teasers = m
		case "c42-posts":
			c42 = m
		}
	}
	if l := teasers.links(campinas); len(l) != 1 || l[0].URL != "https://www.sreday.com/2026-campinas-q4/teasers/" {
		t.Errorf("teasers link %v", l)
	}
	l := c42.links(mlops)
	if len(l) != 3 || l[0].URL != "https://www.conf42.com/mlops2026/teasers#thumbnails" || l[2].URL != "https://www.conf42.com/mlops2026" {
		t.Errorf("conf42 links %v", l)
	}
}

func TestParseEvents(t *testing.T) {
	ev, ok := parseEvent("sreday", "2026-campinas-q4", "brand_name: \"SREday\"\nbase_path: \"https://www.sreday.com/\"\nstart_time: \"2026-12-02T09:30:00-03:00\"\ncity_name: \"Campinas\"\nluma_evt: evt-oc2 # from the url\ncfp_url: https://cfp.ninja/e/sreday-2026-campinas-q4\ndays: 2\nsponsors:\n  - logo: x.png\n    days: 9\n")
	if !ok || ev.Name != "SREday Campinas" || ev.Day != "2026-12-02" || ev.EndDay != "2026-12-03" || ev.URL != "https://www.sreday.com/2026-campinas-q4/" || ev.Luma != "evt-oc2" {
		t.Fatalf("event %+v", ev)
	}
	yml := "base_path: x\nevents:\n\n# 2027\n\n  - name: DevOps\n    date: 2027-01-21\n    short_url: devops2027\n    secret_url: hush-hush\n    cfp_url: https://cfp.ninja/e/conf42-devops-2027\n    luma_url: ~\n    sponsors:\n      gold:\n        - name: nope\n\n  - name: FinOps\n    date: 2027-02-04\n    short_url: finops2027\n\npodcasts:\n  - name: Not an event\n    date: 2027-03-01\n    short_url: pod\n"
	list := parseConf42(yml)
	if len(list) != 2 || list[0].Name != "Conf42 DevOps 2027" || list[0].URL != "https://www.conf42.com/devops2027" || list[0].CFP == "" || list[1].ID != "conf42/finops2027" {
		t.Fatalf("conf42 %+v", list)
	}
	if data, _ := json.Marshal(list); strings.Contains(string(data), "hush") {
		t.Fatal("the secret preview key was read")
	}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	in := inWindow([]Event{{ID: "a", Day: "2026-11-02", EndDay: "2026-11-02"}, {ID: "b", Day: "2026-11-07", EndDay: "2026-11-07"}, {ID: "c", Day: "2027-05-13", EndDay: "2027-05-13"}, {ID: "d", Day: "2027-06-09", EndDay: "2027-06-09"}}, now)
	if len(in) != 2 || in[0].ID != "b" || in[1].ID != "c" {
		t.Fatalf("window %+v", in)
	}
}

func TestBoardAndWorker(t *testing.T) {
	s, h, now := testServer(t)
	anya := s.st.people[0]
	base := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
	do := func(action string, kv ...string) reply {
		f := url.Values{}
		for k, v := range base {
			f[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	if r := call(t, h, "GET", "/", nil, nil); r.code != 401 {
		t.Fatalf("board without the password: %d", r.code)
	}
	// Monday and Tuesday are past (it is Wednesday): closed.
	if r := do("place", "mission", "g-admin", "day", "0"); r.code != 409 {
		t.Fatalf("placing on a past day: %d %s", r.code, r.body)
	}
	if r := do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "2"); r.code != 204 {
		t.Fatalf("place: %d %s", r.code, r.body)
	}
	if r := do("place", "mission", "ip-teasers", "day", "2"); r.code != 400 {
		t.Fatalf("a conference mission with no event: %d", r.code)
	}
	if r := do("place", "mission", "c42-teasers", "event", campinas.ID, "day", "2"); r.code != 400 {
		t.Fatalf("a Conf42 mission on an SREday event: %d", r.code)
	}
	do("place", "mission", "g-admin", "day", "2")
	do("place", "mission", "g-newsletter", "day", "3")
	do("place", "mission", "g-outreach", "day", "4")
	// Monday and Tuesday are past: they count as they are.
	w := s.st.week("anya", "2026-W47")
	tease, adminT, news := w.Tasks[0], w.Tasks[1], w.Tasks[2]
	if tease.EventName != "SREday Campinas" || tease.Brand != "sreday" || len(tease.Links) != 1 || !strings.HasSuffix(tease.Links[0].URL, "/2026-campinas-q4/teasers/") {
		t.Fatalf("pill %+v", tease)
	}
	if do("minutes", "task", tease.ID, "delta", "30"); tease.Minutes != 30 {
		t.Fatalf("a mission grew into the next one: %d min", tease.Minutes)
	}
	do("move", "task", adminT.ID, "day", "2", "start", "60")
	if r := do("minutes", "task", tease.ID, "delta", "30"); r.code != 204 || tease.Minutes != 60 {
		t.Fatalf("+30: %d, %d min", r.code, tease.Minutes)
	}
	do("note", "task", tease.ID, "note", "Start with the keynotes")
	// Missions sit where they are dropped, gaps and all, and never overlap.
	if tease.Start != 0 || adminT.Start != 60 {
		t.Fatalf("Wednesday: teasers at %d, admin at %d", tease.Start, adminT.Start)
	}
	if r := do("move", "task", adminT.ID, "day", "2", "start", "200"); r.code != 204 || adminT.Start != 180 {
		t.Fatalf("move with a gap: %d, at %d", r.code, adminT.Start)
	}
	// Stretching pushes the next mission along, as far as the end of the 8 h day.
	if r := do("resize", "task", tease.ID, "minutes", "240"); r.code != 204 || tease.Minutes != 240 || adminT.Start != 240 {
		t.Fatalf("stretching into the next mission: %d, %d min, next at %d", r.code, tease.Minutes, adminT.Start)
	}
	if do("resize", "task", tease.ID, "minutes", "900"); tease.Minutes != 450 || adminT.Start != 450 || adminT.Start+adminT.Minutes != 480 {
		t.Fatalf("stretching past the day: %d min, next at %d", tease.Minutes, adminT.Start)
	}
	do("resize", "task", tease.ID, "minutes", "60")
	if adminT.Start != 450 {
		t.Fatalf("shrinking moved the next mission to %d", adminT.Start)
	}
	if r := do("move", "task", adminT.ID, "day", "2", "start", "30"); r.code != 204 || adminT.Start != 60 {
		t.Fatalf("dropped onto another mission: at %d", adminT.Start)
	}
	do("move", "task", adminT.ID, "day", "2", "start", "240")

	// There is no lock: the worker sees the week as it is planned.
	page := "/" + anya.Token
	cookie := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: s.cookieName(anya), Value: s.cookieValue(anya)})
	}
	if r := call(t, h, "GET", page, nil, nil); r.code != 200 || !strings.Contains(r.body, "Open my week") {
		t.Fatalf("no PIN page: %d", r.code)
	}
	if r := call(t, h, "POST", page+"/pin", url.Values{"pin": {"000000x"}}, nil); r.code != 303 || !strings.Contains(r.hdr.Get("Location"), "Wrong") {
		t.Fatalf("wrong PIN: %d %s", r.code, r.hdr.Get("Location"))
	}
	if r := call(t, h, "POST", page+"/pin", url.Values{"pin": {anya.PIN}}, nil); r.code != 303 || !strings.Contains(r.hdr.Get("Set-Cookie"), s.cookieValue(anya)) {
		t.Fatalf("right PIN: %d %v", r.code, r.hdr)
	}
	if r := do("lock"); r.code != 404 {
		t.Fatalf("the lock is gone, but: %d", r.code)
	}
	r := call(t, h, "GET", page, nil, cookie)
	if !strings.Contains(r.body, "Share teasers with speakers") || !strings.Contains(r.body, "Start with the keynotes") || !strings.Contains(r.body, "2026-campinas-q4/teasers/") {
		t.Fatal("the planned week is not on the worker's page")
	}
	act := func(a, task string, kv ...string) reply {
		f := url.Values{"task": {task}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", page+"/"+a, f, cookie)
	}
	step := func(d time.Duration) { *now = now.Add(d) }

	if r := act("start", news.ID); r.code != 409 || !strings.Contains(r.body, "today") {
		t.Fatalf("starting Thursday's mission on Wednesday: %d %s", r.code, r.body)
	}
	if r := act("start", tease.ID); r.code != 204 {
		t.Fatalf("start: %d %s", r.code, r.body)
	}
	if r := act("pause", tease.ID); r.code != 429 {
		t.Fatalf("a click 0 s after the last: %d", r.code)
	}
	step(6 * time.Second)
	if r := act("start", adminT.ID); r.code != 409 || !strings.Contains(r.body, "Pause") {
		t.Fatalf("two missions at once: %d %s", r.code, r.body)
	}
	step(30 * time.Minute)
	if r := act("pause", tease.ID); r.code != 204 {
		t.Fatalf("pause: %d %s", r.code, r.body)
	}
	step(10 * time.Second)
	if r := act("start", adminT.ID); r.code != 204 {
		t.Fatalf("start the second: %d %s", r.code, r.body)
	}
	step(20 * time.Minute)
	if r := act("finish", adminT.ID, "note", ""); r.code != 400 {
		t.Fatalf("finish with no note: %d", r.code)
	}
	if r := act("finish", adminT.ID, "note", "Inbox cleared", "link", "ftp://x"); r.code != 400 {
		t.Fatalf("finish with a bad link: %d", r.code)
	}
	if r := act("finish", adminT.ID, "note", "Inbox cleared", "link", "https://example.com/x"); r.code != 204 {
		t.Fatalf("finish: %d %s", r.code, r.body)
	}
	if !adminT.Done || adminT.Running() || int(adminT.Spent(*now).Minutes()) != 20 {
		t.Fatalf("finished task %+v", adminT)
	}
	step(10 * time.Second)
	if r := act("start", adminT.ID); r.code != 409 {
		t.Fatalf("restarting a finished mission: %d", r.code)
	}
	if got := int(tease.Spent(*now).Minutes()); got != 30 {
		t.Fatalf("teasers logged %d min", got)
	}

	// The plan: Wednesday is started, so it stays; Thursday can still change.
	if r := do("move", "task", tease.ID, "day", "3"); r.code != 409 {
		t.Fatalf("moving a mission off a started day: %d", r.code)
	}
	if r := do("place", "mission", "g-meetup", "day", "2"); r.code != 409 {
		t.Fatalf("adding to a started day: %d", r.code)
	}
	if r := do("move", "task", news.ID, "day", "4"); r.code != 204 || news.Day != 4 {
		t.Fatalf("moving Thursday's mission: %d", r.code)
	}
	// Start over clears the open days; the started Wednesday stays.
	base.Set("w", "2026-W47")
	if r := do("clear"); r.code != 204 || len(w.Tasks) != 2 || w.Tasks[0].Day != 2 || w.Tasks[1].Day != 2 {
		t.Fatalf("start over: %d, %d missions left", r.code, len(w.Tasks))
	}
	do("place", "mission", "g-newsletter", "day", "4")

	// The worker sees the change at once.
	r = call(t, h, "GET", page, nil, cookie)
	if !strings.Contains(r.body, "Share teasers with speakers") || !strings.Contains(r.body, "Newsletter") {
		t.Fatal("the worker's page misses the week")
	}

	// The log has it all, and the board's Log view draws it.
	var kinds []string
	for _, e := range s.st.readLog("anya", time.Time{}, now.Add(time.Hour)) {
		kinds = append(kinds, e.Kind)
	}
	got := strings.Join(kinds, " ")
	for _, want := range []string{"pin_fail", "pin_ok", "start", "pause", "finish"} {
		if !strings.Contains(got, want) {
			t.Errorf("log misses %s: %s", want, got)
		}
	}
	r = call(t, h, "GET", "/?p=anya&w=2026-W47&view=log", nil, admin)
	if r.code != 200 || !strings.Contains(r.body, "Inbox cleared") || !strings.Contains(r.body, "started Share teasers") {
		t.Fatalf("log view: %d", r.code)
	}
	r = call(t, h, "GET", "/?p=magda&w=2026-W47", nil, admin)
	if r.code != 200 || !strings.Contains(r.body, ">Campinas<") || !strings.Contains(r.body, ">MLOps 2026<") {
		t.Fatalf("schedule view: %d", r.code)
	}
	// Magda gets the same mission: the hint says Anya has it.
	base.Set("p", "magda")
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "3")
	r = call(t, h, "GET", "/?p=magda&w=2026-W47", nil, admin)
	if strings.Contains(r.body, `class="mark flag"`) {
		t.Fatal("the ! marker is back")
	}
	if !strings.Contains(r.body, "Same task assigned to Anya and Magda: Share teasers with speakers (SREday Campinas 2026 Q4)") {
		t.Fatal("the hint box doesn't name the doubled task")
	}
}

// The day's hours are fixed: a mission dropped where it doesn't fit is
// trimmed to the gap, and a full day takes nothing more.
func TestDayIsFixed(t *testing.T) {
	s, h, _ := testServer(t)
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("weekly", "hours", "25") // 5 h a day
	do("place", "mission", "g-admin", "day", "3", "start", "0")
	do("place", "mission", "g-outreach", "day", "4", "start", "0")
	w := s.st.week("anya", "2026-W47")
	long, short := w.Tasks[0], w.Tasks[1]
	do("resize", "task", long.ID, "minutes", "900")
	do("resize", "task", short.ID, "minutes", "60")
	if long.Minutes != 300 || short.Minutes != 60 {
		t.Fatalf("stretched to %d and %d min in a 5 h day", long.Minutes, short.Minutes)
	}
	// The 5 h mission dropped on the day with the 1 h one: trimmed to the 4 h left.
	if r := do("move", "task", long.ID, "day", "4", "start", "20"); r.code != 204 || long.Day != 4 || long.Start != 60 || long.Minutes != 240 {
		t.Fatalf("moved: %d, day %d at %d for %d min", r.code, long.Day, long.Start, long.Minutes)
	}
	if r := do("place", "mission", "g-meetup", "day", "4", "start", "120"); r.code != 409 || len(w.Tasks) != 2 {
		t.Fatalf("a full day took one more: %d", r.code)
	}
	// Into a gap between two: trimmed to the gap.
	do("move", "task", long.ID, "day", "3", "start", "0")
	do("resize", "task", long.ID, "minutes", "60")
	do("place", "mission", "g-meetup", "day", "3", "start", "180")
	do("resize", "task", short.ID, "minutes", "240")
	if r := do("move", "task", short.ID, "day", "3", "start", "60"); r.code != 204 || short.Start != 60 || short.Minutes != 120 {
		t.Fatalf("into the gap: at %d for %d min", short.Start, short.Minutes)
	}
	// 32 h a week = 6.4 h a day: the last mission ends with the day.
	do("weekly", "hours", "32")
	do("place", "mission", "g-admin", "day", "4", "start", "360")
	last := w.Tasks[len(w.Tasks)-1]
	if last.Start != 360 || last.Minutes != 24 {
		t.Fatalf("the day's tail: at %d for %d min", last.Start, last.Minutes)
	}
}

// Dropped on the left side of a mission, the held one takes its place and
// pushes it (and what follows) to the right, inside the day's hours.
func TestPushIn(t *testing.T) {
	s, h, _ := testServer(t)
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("weekly", "hours", "25") // 5 h a day: 300 minutes
	do("place", "mission", "g-admin", "day", "3", "start", "0")
	do("place", "mission", "g-outreach", "day", "3", "start", "60")
	do("place", "mission", "g-meetup", "day", "3", "start", "150")
	do("place", "mission", "g-newsletter", "day", "4", "start", "0")
	w := s.st.week("anya", "2026-W47")
	a, b, c, x := w.Tasks[0], w.Tasks[1], w.Tasks[2], w.Tasks[3]
	do("resize", "task", a.ID, "minutes", "60")
	do("resize", "task", b.ID, "minutes", "60")
	do("resize", "task", x.ID, "minutes", "90")
	// a 0-60, b 60-120, gap, c 150-180. x (90 min) pushed in before b.
	if r := do("move", "task", x.ID, "day", "3", "before", b.ID); r.code != 204 {
		t.Fatalf("push in: %d %s", r.code, r.body)
	}
	got := [4][2]int{{a.Start, a.Minutes}, {x.Start, x.Minutes}, {b.Start, b.Minutes}, {c.Start, c.Minutes}}
	want := [4][2]int{{0, 60}, {60, 90}, {150, 60}, {210, 30}}
	if x.Day != 3 || got != want {
		t.Fatalf("after the push: %v, want %v", got, want)
	}
	// A new 30-minute mission before a: everything slides, the day is 270 of 300.
	do("place", "mission", "g-community", "day", "3", "before", a.ID)
	if a.Start != 30 || x.Start != 90 || b.Start != 180 || c.Start != 240 {
		t.Fatalf("second push: a %d x %d b %d c %d", a.Start, x.Start, b.Start, c.Start)
	}
	// Moving within the day: c pushed in before x.
	if r := do("move", "task", c.ID, "day", "3", "before", x.ID); r.code != 204 || c.Start != 90 || x.Start != 120 || b.Start != 210 {
		t.Fatalf("within the day: %d, c %d x %d b %d", r.code, c.Start, x.Start, b.Start)
	}
	// 30 minutes left in the day: a 2 h mission pushed in is trimmed to them.
	do("place", "mission", "g-admin", "day", "4", "start", "0")
	long := w.task(w.Tasks[len(w.Tasks)-1].ID)
	do("resize", "task", long.ID, "minutes", "120")
	if r := do("move", "task", long.ID, "day", "3", "before", a.ID); r.code != 204 || long.Minutes != 30 || long.Start != 30 || b.Start+b.Minutes != 300 {
		t.Fatalf("trimmed push: %d, %d min at %d, day ends %d", r.code, long.Minutes, long.Start, b.Start+b.Minutes)
	}
	// Dropped on the right side of a mission: right after it, pushing what sits there.
	do("place", "mission", "g-meetup", "day", "2", "start", "0")
	do("place", "mission", "g-newsletter", "day", "2", "start", "30")
	do("place", "mission", "g-community", "day", "2", "start", "120")
	n := len(w.Tasks)
	var m1, m2, m3 *Task
	for _, o := range w.Tasks {
		if o.Day == 2 {
			switch o.Start {
			case 0:
				m1 = o
			case 30:
				m2 = o
			case 120:
				m3 = o
			}
		}
	}
	do("place", "mission", "g-admin", "day", "2", "after", m1.ID)
	if len(w.Tasks) != n+1 || m2.Start != 60 || m3.Start != 120 {
		t.Fatalf("after the first: second at %d, third at %d", m2.Start, m3.Start)
	}
	do("place", "mission", "g-admin", "day", "2", "after", m2.ID) // free time after it: nobody moves
	if m2.Start != 60 || m3.Start != 120 || len(w.Tasks) != n+2 {
		t.Fatalf("into the gap: second at %d, third at %d", m2.Start, m3.Start)
	}

	// Now the day is full: nothing more can be pushed in.
	do("place", "mission", "g-admin", "day", "4", "start", "0")
	extra := w.Tasks[len(w.Tasks)-1]
	if r := do("move", "task", extra.ID, "day", "3", "before", a.ID); r.code != 409 || extra.Day != 4 {
		t.Fatalf("push into a full day: %d", r.code)
	}
}

// The left edge: into free time it just grows; with a mission in the way
// that one is pushed left; with nothing left before it, it stops.
func TestStretchLeft(t *testing.T) {
	s, h, _ := testServer(t)
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "g-admin", "day", "3", "start", "60")
	do("place", "mission", "g-outreach", "day", "3", "start", "120")
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "3", "start", "240")
	w := s.st.week("anya", "2026-W47")
	a, b, c := w.Tasks[0], w.Tasks[1], w.Tasks[2]
	left := func(task *Task, minutes string) { do("resize", "task", task.ID, "minutes", minutes, "side", "left") }
	left(c, "90") // 60 minutes of free time before it: just grows
	if c.Start != 180 || c.Minutes != 90 || b.Start != 120 {
		t.Fatalf("into free time: c %d+%d, b at %d", c.Start, c.Minutes, b.Start)
	}
	left(c, "150") // 30 free, then b and a slide left
	if c.Start != 120 || c.Minutes != 150 || b.Start != 90 || a.Start != 60 {
		t.Fatalf("pushing b: c %d+%d, b %d, a %d", c.Start, c.Minutes, b.Start, a.Start)
	}
	left(c, "600") // the day has 60 minutes left before a: everything packs to the start
	if c.Start != 60 || c.Minutes != 210 || b.Start != 30 || a.Start != 0 || c.Start+c.Minutes != 270 {
		t.Fatalf("no more room: c %d+%d, b %d, a %d", c.Start, c.Minutes, b.Start, a.Start)
	}
	left(c, "240") // nothing left: no change
	if c.Start != 60 || c.Minutes != 210 {
		t.Fatalf("grew with no room: c %d+%d", c.Start, c.Minutes)
	}
	left(c, "60") // shrinking from the left keeps the end, moves nobody
	if c.Start != 210 || c.Minutes != 60 || b.Start != 30 {
		t.Fatalf("shrunk: c %d+%d, b %d", c.Start, c.Minutes, b.Start)
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if !strings.Contains(r.body, ">SREday Campinas 2026 Q4<") {
		t.Fatal("the pill doesn't carry the event's whole name")
	}
	if fullEvent("conf42/mlops2026", "Conf42 MLOps 2026") != "Conf42 MLOps 2026" || fullEvent("", "") != "" {
		t.Fatal("fullEvent")
	}
}

func TestPINs(t *testing.T) {
	s, _, _ := testServer(t)
	for _, p := range s.st.people {
		if len(p.PIN) != 4 || strings.Trim(p.PIN, "0123456789") != "" {
			t.Fatalf("%s has PIN %q", p.Name, p.PIN)
		}
	}
	// A six-digit PIN from before is replaced by a four-digit one; the link stays.
	token := s.st.people[1].Token
	s.st.people[1].PIN = "123456"
	writeJSON(filepath.Join(s.dir, "people.json"), s.st.people)
	st, err := OpenStore(s.dir)
	if err != nil || len(st.people[1].PIN) != 4 || st.people[1].Token != token || st.people[0].PIN != s.st.people[0].PIN {
		t.Fatalf("after reopening: %v %+v", err, st.people[1])
	}
}

func TestGroupMove(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "g-admin", "day", "2", "start", "0")
	do("place", "mission", "g-meetup", "day", "2", "start", "60")
	do("place", "mission", "g-newsletter", "day", "3", "start", "120")
	do("place", "mission", "g-community", "day", "4", "start", "60")
	w := s.st.week("anya", "2026-W47")
	a, b, c, x := w.Tasks[0], w.Tasks[1], w.Tasks[2], w.Tasks[3]
	ids := a.ID + "," + b.ID + "," + c.ID
	// one day down, one hour to the right: each keeps its place in the group
	if r := do("movegroup", "tasks", ids, "dday", "1", "dstart", "60"); r.code != 204 {
		t.Fatalf("group move: %d %s", r.code, r.body)
	}
	if a.Day != 3 || a.Start != 60 || b.Day != 3 || b.Start != 120 || c.Day != 4 || c.Start != 180 || x.Start != 60 {
		t.Fatalf("after the move: a %d@%d b %d@%d c %d@%d", a.Day, a.Start, b.Day, b.Start, c.Day, c.Start)
	}
	// one more day down would push c off the week: nothing moves
	if r := do("movegroup", "tasks", ids, "dday", "1", "dstart", "0"); r.code != 409 || a.Day != 3 || c.Day != 4 {
		t.Fatalf("off the week: %d, a on %d, c on %d", r.code, a.Day, c.Day)
	}
	// back up to a past day: refused
	if r := do("movegroup", "tasks", ids, "dday", "-2", "dstart", "0"); r.code != 409 || a.Day != 3 {
		t.Fatalf("onto a past day: %d", r.code)
	}
	// the arrow with a group picked: every one with room below is copied
	// (b from Thursday to Friday; a's spot on Friday is taken by x, and c
	// is on Friday already)
	n := len(w.Tasks)
	if r := do("copydown", "tasks", ids); r.code != 204 || len(w.Tasks) != n+1 {
		t.Fatalf("group copy: %d, %d missions (was %d)", r.code, len(w.Tasks), n)
	}
	var fri []int
	for _, o := range w.Tasks {
		if o.Day == 4 && o != c && o != x {
			fri = append(fri, o.Start)
		}
	}
	if len(fri) != 1 || fri[0] != 120 {
		t.Fatalf("the copies on Friday: %v", fri)
	}
	for _, o := range append([]*Task(nil), w.Tasks...) {
		if o.Day == 4 && o != c && o != x {
			do("remove", "task", o.ID)
		}
	}
	// dragged off the schedule: all three go, the fourth stays
	if r := do("removegroup", "tasks", ids); r.code != 204 || len(w.Tasks) != 1 || w.Tasks[0] != x {
		t.Fatalf("group remove: %d, %d left", r.code, len(w.Tasks))
	}
}

func TestCopyDown(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "2", "start", "60")
	w := s.st.week("anya", "2026-W47")
	a := w.Tasks[0]
	do("resize", "task", a.ID, "minutes", "90")
	do("note", "task", a.ID, "note", "Keynotes first")
	if r := do("copydown", "task", a.ID); r.code != 204 || len(w.Tasks) != 2 {
		t.Fatalf("copy down: %d, %d missions", r.code, len(w.Tasks))
	}
	b := w.Tasks[1]
	if b.ID == a.ID || b.Day != 3 || b.Start != 60 || b.Minutes != 90 || b.Note != "Keynotes first" || b.Event != campinas.ID || len(b.Links) != 1 {
		t.Fatalf("the copy: %+v", b)
	}
	// Thursday now holds it: no second copy onto the same spot.
	if r := do("copydown", "task", a.ID); r.code != 409 || len(w.Tasks) != 2 {
		t.Fatalf("copy onto a taken spot: %d", r.code)
	}
	do("copydown", "task", b.ID) // Thursday -> Friday
	c := w.Tasks[2]
	if r := do("copydown", "task", c.ID); c.Day != 4 || r.code == 204 || len(w.Tasks) != 3 {
		t.Fatalf("copy below Friday: %d", r.code)
	}
}

func TestOpensOnTheCurrentWeek(t *testing.T) {
	s, h, now := testServer(t) // Wednesday 18 Nov
	if got := s.currentWeek(*now); got != "2026-W47" {
		t.Fatalf("midweek: %s", got)
	}
	if r := call(t, h, "GET", "/", nil, admin); !strings.Contains(r.body, "November 16-20 2026") {
		t.Fatal("the board doesn't open on this week")
	}
	*now = time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC) // Saturday: the coming week
	if got := s.currentWeek(*now); got != "2026-W48" {
		t.Fatalf("saturday: %s", got)
	}
	*now = time.Date(2026, 11, 23, 0, 30, 0, 0, time.UTC) // Monday
	if got := s.currentWeek(*now); got != "2026-W48" {
		t.Fatalf("monday: %s", got)
	}
}

func TestCalendar(t *testing.T) {
	s, h, now := testServer(t)
	mon, _ := mondayOf("2026-W47")
	cal := s.calendar(s.st.people[0], mon, *now, "schedule")
	if len(cal) != 5 || !cal[2].On || cal[2].Label != "November 16-20 2026" || cal[0].Label != "November 2-6 2026" || len(cal[2].Days) != 7 {
		t.Fatalf("calendar weeks: %+v", cal)
	}
	// MLOps on Thursday 19 Nov; Campinas on 2 and 3 Dec (two weeks on, both days); today is Wednesday.
	if ev := cal[2].Days[3].Events; len(ev) != 1 || ev[0].Brand != "conf42" || ev[0].Name != "Conf42 MLOps 2026" {
		t.Fatalf("19 Nov: %+v", cal[2].Days[3])
	}
	if a, b := cal[4].Days[2].Events, cal[4].Days[3].Events; len(a) != 1 || len(b) != 1 || a[0].Full != "SREday Campinas 2026 Q4" || cal[4].Days[1].Num != "Dec 1" {
		t.Fatalf("2-3 Dec: %+v %+v", cal[4].Days[2], cal[4].Days[3])
	}
	if !cal[0].Past || !cal[1].Past || cal[2].Past || cal[3].Past {
		t.Fatal("past weeks")
	}
	if !cal[2].Days[2].Today || cal[2].Days[1].Today || !cal[2].Days[5].Weekend {
		t.Fatal("today / weekend marks")
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if !strings.Contains(r.body, `id="cal"`) || !strings.Contains(r.body, "w=2026-W49") || strings.Count(r.body, `class="llama"`) != 1 {
		t.Fatal("the calendar is not on the page, or the llama is not on today")
	}
	if img := call(t, h, "GET", "/static/llama.webp", nil, nil); img.code != 200 || !strings.HasPrefix(img.body, "RIFF") {
		t.Fatalf("llama: %d", img.code)
	}
}

func TestWeeklyHours(t *testing.T) {
	s, h, _ := testServer(t)
	set := func(week, hours string) int {
		return call(t, h, "POST", "/admin/weekly", url.Values{"p": {"anya"}, "w": {week}, "hours": {hours}}, admin).code
	}
	per := func(week string) float64 { return s.st.weekly("anya", week) }
	if per("2026-W47") != 40 || s.st.perDay("anya", "2026-W47") != 8 {
		t.Fatalf("default %v", per("2026-W47"))
	}
	if set("2026-W47", "30") != 204 || set("2026-W50", "22,5") != 204 {
		t.Fatal("setting weekly hours")
	}
	// The week before keeps the old value; the weeks after follow the new one.
	for week, want := range map[string]float64{"2026-W46": 40, "2026-W47": 30, "2026-W48": 30, "2026-W50": 22.5, "2027-W02": 22.5} {
		if per(week) != want {
			t.Errorf("%s: %v h a week, want %v", week, per(week), want)
		}
	}
	// A new value on an earlier week carries over the later one too.
	set("2026-W48", "32")
	if per("2026-W47") != 30 || per("2026-W50") != 32 || s.st.weekly("magda", "2026-W50") != 40 {
		t.Fatalf("after the change: W47 %v, W50 %v", per("2026-W47"), per("2026-W50"))
	}
	if set("2026-W48", "2") != 400 || set("2026-W48", "x") != 400 {
		t.Fatal("a bad value was taken")
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W49", nil, admin)
	if !strings.Contains(r.body, `--slots:12.80`) || !strings.Contains(r.body, `value="32"`) || !strings.Contains(r.body, `/ 6.4 h`) {
		t.Fatal("the table is not 6.4 hours wide")
	}
}

func TestAwayAndOldClocks(t *testing.T) {
	s, h, now := testServer(t)
	anya := s.st.people[0]
	w := s.st.week("anya", "2026-W47")
	w.Tasks = []*Task{{ID: "t1", Mission: "g-admin", Name: "Admin / other", Day: 2, Minutes: 60}}
	s.st.saveWeek(w)
	cookie := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: s.cookieName(anya), Value: s.cookieValue(anya)})
	}
	page := "/" + anya.Token
	call(t, h, "GET", page, nil, cookie)
	if r := call(t, h, "POST", page+"/start", url.Values{"task": {"t1"}}, cookie); r.code != 204 {
		t.Fatalf("start: %d %s", r.code, r.body)
	}
	*now = now.Add(time.Minute)
	call(t, h, "POST", page+"/ping", nil, cookie)
	*now = now.Add(3 * time.Hour) // the page was closed, the clock ran
	call(t, h, "POST", page+"/ping", nil, cookie)
	var kinds []string
	for _, e := range s.st.readLog("anya", time.Time{}, now.Add(time.Hour)) {
		kinds = append(kinds, e.Kind)
	}
	if got := strings.Join(kinds, " "); !strings.Contains(got, "away back") {
		t.Fatalf("no away/back in the log: %s", got)
	}
	// The week ends with the clock running: Snitch stops it.
	*now = time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	s.tick()
	if w.Tasks[0].Running() {
		t.Fatal("the clock still runs a week later")
	}
}

func TestClaudeJobs(t *testing.T) {
	s, h, _ := testServer(t)
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+s.token) }
	if r := call(t, h, "GET", "/api/queue", nil, nil); r.code != 401 {
		t.Fatalf("queue without the token: %d", r.code)
	}
	f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
	call(t, h, "POST", "/admin/place", url.Values{"p": {"anya"}, "w": {"2026-W47"}, "mission": {"g-admin"}, "day": {"2"}}, admin)
	call(t, h, "POST", "/admin/summarise", f, admin)
	call(t, h, "POST", "/admin/summarise", f, admin) // asked twice, queued once
	call(t, h, "POST", "/admin/autofill", f, admin)
	r := call(t, h, "GET", "/api/queue", nil, bearer)
	var q struct {
		Instructions string
		Jobs         []map[string]any
	}
	if err := json.Unmarshal([]byte(r.body), &q); err != nil || len(q.Jobs) != 2 || !strings.Contains(q.Instructions, "autofill") {
		t.Fatalf("queue: %v, %d jobs", err, len(q.Jobs))
	}
	if !strings.Contains(r.body, "ip-teasers") || !strings.Contains(r.body, campinas.ID) {
		t.Fatal("auto-fill got no candidates")
	}
	ans := map[string]any{"model": "test", "answers": []map[string]any{
		{"id": q.Jobs[0]["id"], "summary": "Wed 10:00-10:30 Anya did Admin"},
		{"id": q.Jobs[1]["id"], "tasks": []map[string]any{
			{"mission": "ip-teasers", "event": campinas.ID, "day": 3, "minutes": 95, "note": "first"},
			{"mission": "g-admin", "day": 0, "minutes": 60},                       // a past day: skipped
			{"mission": "nope", "day": 4, "minutes": 60},                          // unknown: skipped
			{"mission": "c42-teasers", "event": campinas.ID, "day": 4},            // wrong set: skipped
			{"mission": "c42-factory", "event": mlops.ID, "day": 4, "minutes": 0}, // default time kept
		}},
	}}
	data, _ := json.Marshal(ans)
	r = call(t, h, "POST", "/api/answers", nil, func(req *http.Request) {
		bearer(req)
		req.Body = http.NoBody
		*req = *httptest.NewRequest("POST", "/api/answers", strings.NewReader(string(data)))
		bearer(req)
	})
	if r.code != 200 || !strings.Contains(r.body, `"taken":2`) {
		t.Fatalf("answers: %d %s", r.code, r.body)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "summaries", "anya", "2026-W47.json")); err != nil {
		t.Fatal("no summary written")
	}
	w := s.st.week("anya", "2026-W47")
	if len(w.Tasks) != 3 || w.Tasks[1].Minutes != 90 || w.Tasks[1].Day != 3 || w.Tasks[2].Mission != "c42-factory" || w.Tasks[2].Minutes != 30 {
		t.Fatalf("auto-fill drafted %d tasks: %+v", len(w.Tasks), w.Tasks)
	}
	if r := call(t, h, "GET", "/api/queue", nil, bearer); !strings.Contains(r.body, `"jobs":[]`) {
		t.Fatal("answered jobs are still queued")
	}
	// Lessons are kept; every mission still starts at half an hour.
	s.mu.Lock()
	s.addJob(&Job{Kind: "lessons", Week: "2026-W46"}, s.now())
	id := s.jobs[len(s.jobs)-1].ID
	s.mu.Unlock()
	data, _ = json.Marshal(map[string]any{"answers": []map[string]any{{"id": id, "lessons": []string{"Teasers take longer"}, "minutes": map[string]int{"ip-teasers": 125, "nope": 60}}}})
	call(t, h, "POST", "/api/answers", nil, func(req *http.Request) {
		*req = *httptest.NewRequest("POST", "/api/answers", strings.NewReader(string(data)))
		bearer(req)
	})
	if m, _ := s.mission("ip-teasers"); m.Minutes != 30 || len(s.lessons.Lines) != 1 {
		t.Fatalf("lessons: %d min, %v", m.Minutes, s.lessons.Lines)
	}
}

func TestCopyRightAndDaySensitive(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "2", "start", "0")
	w := s.st.week("anya", "2026-W47")
	a := w.Tasks[0]
	do("resize", "task", a.ID, "minutes", "90")
	do("note", "task", a.ID, "note", "Keynotes first")
	if r := do("daysens", "task", a.ID, "on", "1"); r.code != 204 || !a.DaySensitive {
		t.Fatalf("day-sensitive on: %d %v", r.code, a.DaySensitive)
	}
	if r := do("copyright", "task", a.ID); r.code != 204 || len(w.Tasks) != 2 {
		t.Fatalf("copy right: %d, %d missions", r.code, len(w.Tasks))
	}
	b := w.task(w.Tasks[1].ID)
	if b.Day != 2 || b.Start != 90 || b.Minutes != 90 || b.Note != "Keynotes first" || !b.DaySensitive || len(b.Links) != 1 {
		t.Fatalf("the copy: %+v", b)
	}
	// The spot right of the first one is taken now.
	if r := do("copyright", "task", a.ID); r.code != 409 {
		t.Fatalf("copy onto a taken spot: %d", r.code)
	}
	// The day ends at 8 h (40 h a week): no copy reaching past it.
	do("move", "task", b.ID, "day", "2", "start", "390")
	if r := do("copyright", "task", b.ID); r.code != 409 || len(w.Tasks) != 2 {
		t.Fatalf("copy past the day's end: %d, %d missions", r.code, len(w.Tasks))
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if n := strings.Count(r.body, `data-act="copy`); n != 0 {
		t.Fatalf("%d copy arrows, want none (copy and paste replaced them, 2026-11-28)", n)
	}
	if n := strings.Count(r.body, `class="nbox`); n != 2 {
		t.Fatalf("%d note tabs, want 2", n)
	}
	do("daysens", "task", a.ID, "on", "0")
	if a.DaySensitive {
		t.Fatal("day-sensitive stayed on")
	}
	if r := do("priority", "task", a.ID, "on", "1"); r.code != 204 || !a.Priority || a.DaySensitive {
		t.Fatalf("prioritize on: %d %v %v", r.code, a.Priority, a.DaySensitive)
	}
	do("priority", "task", a.ID, "on", "0")
	if a.Priority {
		t.Fatal("priority stayed on")
	}
	// A closed day can't change.
	old := s.st.week("anya", "2026-W46")
	old.Tasks = append(old.Tasks, &Task{ID: "x1", Mission: "ip-teasers", Name: "Old", Day: 1, Minutes: 60})
	s.st.saveWeek(old)
	if r := do("daysens", "w", "2026-W46", "task", "x1", "on", "1"); r.code != 409 {
		t.Fatalf("day-sensitive on a past day: %d", r.code)
	}
}

func TestUndoRedo(t *testing.T) {
	s, h, now := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	if r := do("undo"); r.code != 409 {
		t.Fatalf("undo with nothing done: %d", r.code)
	}
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "2", "start", "0")
	w := s.st.week("anya", "2026-W47")
	id := w.Tasks[0].ID
	do("move", "task", id, "day", "3", "start", "120")
	do("remove", "task", id)
	if len(w.Tasks) != 0 {
		t.Fatal("not removed")
	}
	w = s.st.week("anya", "2026-W47")
	do("undo")
	w = s.st.week("anya", "2026-W47")
	if len(w.Tasks) != 1 || w.Tasks[0].Day != 3 || w.Tasks[0].Start != 120 {
		t.Fatalf("undo the remove: %+v", w.Tasks)
	}
	do("undo")
	if w.Tasks[0].Day != 2 || w.Tasks[0].Start != 0 {
		t.Fatalf("undo the move: %+v", w.Tasks[0])
	}
	do("redo")
	if w.Tasks[0].Day != 3 {
		t.Fatalf("redo the move: %+v", w.Tasks[0])
	}
	// A new change ends the redo.
	do("note", "task", id, "note", "x")
	if r := do("redo"); r.code != 409 {
		t.Fatalf("redo after a new change: %d", r.code)
	}
	// A day that closed since is left as it is: Thursday started, undo
	// can't take its mission away.
	do("undo") // the note
	w.Tasks[0].Segs = []Seg{{From: *now}}
	if r := do("undo"); r.code != 204 || len(w.Tasks) != 1 || w.Tasks[0].Day != 3 || len(w.Tasks[0].Segs) != 1 {
		t.Fatalf("undo over a started day: %d %+v", r.code, w.Tasks)
	}
	// Fifty steps back at most.
	for i := 0; i < 60; i++ {
		do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "4", "start", strconv.Itoa(i%8*30))
		do("removegroup", "tasks", w.Tasks[len(w.Tasks)-1].ID)
	}
	if hs := s.st.history("anya", "2026-W47"); len(hs.Undo) != historyMax {
		t.Fatalf("%d steps kept, want %d", len(hs.Undo), historyMax)
	}
}

func TestCopyCutPaste(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(p, action string, kv ...string) reply {
		f := url.Values{"p": {p}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	if r := do("anya", "paste", "day", "2", "start", "0"); r.code != 409 {
		t.Fatalf("paste with nothing copied: %d", r.code)
	}
	do("anya", "place", "mission", "ip-teasers", "event", campinas.ID, "day", "2", "start", "0")
	do("anya", "place", "mission", "ip-teasers", "event", campinas.ID, "day", "3", "start", "120")
	w := s.st.week("anya", "2026-W47")
	ids := w.Tasks[0].ID + "," + w.Tasks[1].ID
	if r := do("anya", "copy", "tasks", ids); r.code != 204 || len(w.Tasks) != 2 {
		t.Fatalf("copy: %d", r.code)
	}
	// Into another worker's week: the gap between them stays (a day and two hours).
	other := s.st.people[1].ID
	if r := do(other, "paste", "day", "3", "start", "60"); r.code != 204 {
		t.Fatalf("paste: %d %s", r.code, r.body)
	}
	o := s.st.week(other, "2026-W47")
	if len(o.Tasks) != 2 || o.Tasks[0].Day != 3 || o.Tasks[0].Start != 60 || o.Tasks[1].Day != 4 || o.Tasks[1].Start != 180 {
		t.Fatalf("pasted: %+v %+v", o.Tasks[0], o.Tasks[1])
	}
	// Onto Friday the second one would fall off the week: only the first lands.
	if r := do(other, "paste", "day", "4", "start", "300"); r.code != 204 || len(o.Tasks) != 3 {
		t.Fatalf("paste at the week's end: %d, %d missions", r.code, len(o.Tasks))
	}
	// Onto a closed day: nothing lands.
	if r := do(other, "paste", "day", "0", "start", "0"); r.code != 409 {
		t.Fatalf("paste onto Monday (past): %d", r.code)
	}
	// Cut takes them off; paste puts them back elsewhere.
	if r := do("anya", "cut", "tasks", ids); r.code != 204 || len(w.Tasks) != 0 {
		t.Fatalf("cut: %d, %d missions", r.code, len(w.Tasks))
	}
	do("anya", "paste", "day", "2", "start", "240")
	if len(w.Tasks) != 2 {
		t.Fatalf("paste after cut: %d missions", len(w.Tasks))
	}
}

func TestHintsDropFinishedEvents(t *testing.T) {
	s, _, now := testServer(t) // Wednesday 18 Nov; Conf42 MLOps is on Thursday 19 Nov
	w := s.st.week("anya", "2026-W47")
	mon, _ := mondayOf("2026-W47")
	has := func() bool {
		for _, h := range s.hintLines(w, mon, *now) {
			if strings.HasPrefix(h, mlops.Name+" is on") {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Fatalf("no hint for the coming event: %q", s.hintLines(w, mon, *now))
	}
	*now = time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC) // its own day: still shown
	if !has() {
		t.Fatal("the hint went on the event's own day")
	}
	*now = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) // the day after: gone
	if has() {
		t.Fatalf("hint for a finished event: %q", s.hintLines(w, mon, *now))
	}
}

func TestCopyGroup(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "2", "start", "0")
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "2", "start", "120")
	w := s.st.week("anya", "2026-W47")
	ids := w.Tasks[0].ID + "," + w.Tasks[1].ID
	// Cmd-dragged one day down and an hour along: copies, the originals stay.
	if r := do("copygroup", "tasks", ids, "dday", "1", "dstart", "60"); r.code != 204 || len(w.Tasks) != 4 {
		t.Fatalf("copy group: %d, %d missions", r.code, len(w.Tasks))
	}
	var thu []*Task
	for _, o := range w.Tasks {
		if o.Day == 3 {
			thu = append(thu, o)
		}
	}
	if len(thu) != 2 || thu[0].Start != 60 || thu[1].Start != 180 {
		t.Fatalf("copies on Thursday: %+v", thu)
	}
	// Onto Monday (past): nothing lands.
	if r := do("copygroup", "tasks", ids, "dday", "-2", "dstart", "0"); r.code != 409 {
		t.Fatalf("copy onto a past day: %d", r.code)
	}
}

func TestLinkStripAndTimeSensitive(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	// Outreach lands time-sensitive: 10:00 in Campinas, in the worker's own time.
	do("place", "mission", "ip-onboard", "event", campinas.ID, "day", "2", "start", "0")
	w := s.st.week("anya", "2026-W47")
	a := w.Tasks[0]
	if !a.TimeOn || a.TimeAt != 10*60 || a.TimeZone != "America/Sao_Paulo" || a.TimePlace != "Campinas" {
		t.Fatalf("outreach time: %v %d %q %q", a.TimeOn, a.TimeAt, a.TimeZone, a.TimePlace)
	}
	p, _ := s.st.person("anya")
	if got := localClock(a, time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC), s.personTZ(p)); got != "13:00" {
		t.Fatalf("10:00 in Campinas on the worker's clock: %s", got)
	}
	// A parked mission cannot be placed.
	for _, id := range []string{"ip-heroes", "ip-approve-heroes"} {
		if _, ok := s.mission(id); ok {
			t.Fatalf("%s is parked but still offered", id)
		}
	}
	// A task with no best hour is not; one sent by mail is, mid-morning.
	do("place", "mission", "ip-cards", "event", campinas.ID, "day", "4", "start", "0")
	if c := w.Tasks[1]; c.TimeOn {
		t.Fatalf("making cards has no best hour: %+v", c)
	}
	do("place", "mission", "ip-teasers", "event", campinas.ID, "day", "3", "start", "0")
	b := w.Tasks[1]
	if !b.TimeOn || b.TimeAt != 8*60 || len(b.Links) == 0 || !strings.HasSuffix(b.Links[0].URL, "teasers/") {
		t.Fatalf("teasers: time %v %d, links %v", b.TimeOn, b.TimeAt, b.Links)
	}
	// The time and whose clock it is can both be changed; a place nobody knows is refused.
	if r := do("timesens", "task", b.ID, "on", "1", "at", "16:30", "zone", "nyc"); r.code != 204 || b.TimeAt != 16*60+30 || b.TimeZone != "America/New_York" || b.TimePlace != "NYC" {
		t.Fatalf("time and place: %d %d %q %q", r.code, b.TimeAt, b.TimeZone, b.TimePlace)
	}
	if r := do("timesens", "task", b.ID, "on", "1", "at", "16:30", "zone", "Atlantis"); r.code != 400 || b.TimePlace != "NYC" {
		t.Fatalf("an unknown place: %d %q", r.code, b.TimePlace)
	}
	// One or the other: Has to be completed today takes Time-sensitive off, and back.
	if r := do("daysens", "task", a.ID, "on", "1"); r.code != 204 || !a.DaySensitive || a.TimeOn {
		t.Fatalf("today takes the time off: %v %v", a.DaySensitive, a.TimeOn)
	}
	if r := do("timesens", "task", a.ID, "on", "1", "at", "09:15"); r.code != 204 || !a.TimeOn || a.DaySensitive || a.TimePlace != "Campinas" {
		t.Fatalf("the time takes today off: %v %v %q", a.TimeOn, a.DaySensitive, a.TimePlace)
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if !strings.Contains(r.body, "calendar.google.com/calendar/render") || !strings.Contains(r.body, `value="16:30"`) {
		t.Fatal("no calendar link or time on the note tab")
	}
	// The link strip: a typed address, without https://; junk is refused; empty takes it off.
	if r := do("link", "task", b.ID, "url", "www.sreday.com/x/teasers/"); r.code != 204 || b.Links[0].URL != "https://www.sreday.com/x/teasers/" {
		t.Fatalf("link: %d %v", r.code, b.Links)
	}
	if r := do("link", "task", b.ID, "url", "not a link"); r.code != 400 {
		t.Fatalf("junk link: %d", r.code)
	}
	n := len(b.Links)
	if r := do("link", "task", b.ID, "url", ""); r.code != 204 || len(b.Links) != n-1 {
		t.Fatalf("empty link: %d, %d links", r.code, len(b.Links))
	}
	if r := do("timesens", "task", b.ID, "on", "0", "at", "16:30"); r.code != 204 || b.TimeOn {
		t.Fatal("time off")
	}
}

func TestAddedMissionsOnTop(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	add := func(name, tab string) {
		if r := call(t, h, "POST", "/admin/mission", url.Values{"name": {name}, "tab": {tab}}, admin); r.code != 204 {
			t.Fatalf("add %s: %d", name, r.code)
		}
	}
	add("First own", "sreday")
	add("Second own", "sreday")
	add("Own generic", "generic")
	mon, _ := mondayOf("2026-W47")
	for _, tab := range s.shelf(mon, s.now()) {
		switch tab.Key {
		case "generic":
			if tab.Items[0].Name != "Own generic" {
				t.Fatalf("generic starts with %q", tab.Items[0].Name)
			}
		case "sreday":
			for _, ev := range tab.Events {
				if len(ev.Items) < 2 || ev.Items[0].Name != "Second own" || ev.Items[1].Name != "First own" {
					t.Fatalf("%s starts with %+v", ev.Name, ev.Items[:2])
				}
			}
		}
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if !strings.Contains(r.body, `class="addm" data-tab="sreday"`) {
		t.Fatal("no Add box on the SREday tab")
	}
}

func TestPillGistWhereAndQuantity(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "g-follow-llmday", "day", "2", "start", "0")
	do("place", "mission", "g-follow-llmday", "day", "3", "start", "0")
	w := s.st.week("anya", "2026-W47")
	a, b := w.Tasks[0], w.Tasks[1]
	view := func(x *Task) taskView { v := taskView{Task: x}; s.dress(&v); return v }
	if v := view(a); v.Pill != "LinkedIn follow invites" || v.Full != "LLMday" || v.Where != "Company LinkedIn" || v.Qty != 50 {
		t.Fatalf("half an hour: %q %q %q %d", v.Pill, v.Full, v.Where, v.Qty)
	}
	// The quantity follows the length, up to the page's limit.
	do("resize", "task", a.ID, "minutes", "60")
	if v := view(a); v.Qty != 100 {
		t.Fatalf("an hour: %d", v.Qty)
	}
	do("resize", "task", a.ID, "minutes", "120")
	if v := view(a); v.Qty != 100 {
		t.Fatalf("two hours, limit 100: %d", v.Qty)
	}
	// A typed quantity is a rate: it shifts the default for the other one too.
	do("resize", "task", a.ID, "minutes", "60")
	if r := do("qty", "task", a.ID, "qty", "60"); r.code != 204 {
		t.Fatalf("qty: %d", r.code)
	}
	if va, vb := view(a), view(b); va.Qty != 60 || vb.Qty != 30 {
		t.Fatalf("after 60 an hour: %d and %d", va.Qty, vb.Qty)
	}
	if r := do("where", "task", b.ID, "where", "Personal LinkedIn"); r.code != 204 || view(b).Where != "Personal LinkedIn" || view(a).Where != "Company LinkedIn" {
		t.Fatalf("where: %d", r.code)
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if !strings.Contains(r.body, `<span class="pn">LinkedIn follow invites</span>`) || !strings.Contains(r.body, `value="Personal LinkedIn"`) {
		t.Fatal("the board doesn't show the gist or the place")
	}
}

func TestPurgeOnce(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "weeks", "anya"), 0o700)
	old := filepath.Join(dir, "weeks", "anya", "2026-W40.json")
	os.WriteFile(old, []byte(`{"Person":"anya","ID":"2026-W40"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "lessons.json"), []byte(`{}`), 0o600)
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil || len(st.weeks) != 0 {
		t.Fatal("the try-out weeks are still there")
	}
	if _, err := os.Stat(filepath.Join(dir, "people.json")); err != nil {
		t.Fatal("the people are gone")
	}
	// Once only: what is planned from now on stays.
	w := st.week("anya", "2026-W50")
	w.Tasks = []*Task{{ID: "a", Name: "x", Minutes: 30}}
	st.saveWeek(w)
	if st, _ = OpenStore(dir); len(st.weeks) != 1 {
		t.Fatalf("%d weeks after a second start, want 1", len(st.weeks))
	}
}

func TestWeeklyReview(t *testing.T) {
	s, h, now := testServer(t) // Wednesday 18 Nov 2026, week 47
	do := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	do("place", "mission", "g-follow-llmday", "day", "2", "start", "0")
	do("place", "mission", "g-follow-llmday", "day", "3", "start", "0")
	do("place", "mission", "g-newsletter", "day", "4", "start", "0")
	w := s.st.week("anya", "2026-W47")
	a, b, c := w.Tasks[0], w.Tasks[1], w.Tasks[2]
	do("note", "task", b.ID, "note", "Engineers first")
	do("where", "task", b.ID, "where", "Personal LinkedIn")
	// Not over yet: no review.
	if s.review("2026-W47", *now) != nil {
		t.Fatal("a review before the week is over")
	}
	// Both invite runs took about an hour and reached 60 people each.
	for i, x := range []*Task{a, b} {
		from := time.Date(2026, 11, 18+i, 10, 0, 0, 0, time.UTC)
		x.Segs = []Seg{{From: from, To: from.Add(58 * time.Minute)}}
		x.Done, x.DoneAt, x.DoneQty = true, from.Add(time.Hour), 60
	}
	*now = time.Date(2026, 11, 20, 19, 0, 0, 0, time.UTC) // Friday evening
	rv := s.review("2026-W47", *now)
	if rv == nil {
		t.Fatal("no review after Friday 18:00")
	}
	kinds := map[string]*reviewItem{}
	for _, it := range rv.Items {
		kinds[it.Kind] = it
	}
	if it := kinds["minutes"]; it == nil || it.Minutes != 60 {
		t.Fatalf("length: %+v", it)
	}
	if it := kinds["rate"]; it == nil || int(it.Rate+.5) != 31 {
		t.Fatalf("rate: %+v", it)
	}
	if it := kinds["carry"]; it == nil || it.Note != "Engineers first" || it.Where != "Personal LinkedIn" {
		t.Fatalf("carry: %+v", it)
	}
	if it := kinds["slip"]; it == nil || it.Task.Mission != c.Mission {
		t.Fatalf("slip: %+v", it)
	}
	// Mark keeps the length as it was; the rest goes through on Monday.
	if r := call(t, h, "POST", "/admin/review-tick", url.Values{"rw": {"2026-W47"}, "id": {kinds["minutes"].ID}, "on": {"0"}}, admin); r.code != 204 {
		t.Fatalf("tick: %d", r.code)
	}
	r := call(t, h, "GET", "/review.txt?w=2026-W47", nil, admin)
	for _, want := range []string{"WEEK 47", "3 main things I change for the next week", "3 other considerations, not changed", "Kept as it was", "Notes on workers' performance", "Not finished: Newsletter"} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("the write-up misses %q:\n%s", want, r.body)
		}
	}
	for _, q := range []string{"w=2026-W47", "all=1"} {
		pdf := call(t, h, "GET", "/review.pdf?"+q, nil, admin)
		if !strings.HasPrefix(pdf.body, "%PDF-1.4") || !strings.Contains(pdf.body, "(Week 47)") || !strings.HasSuffix(pdf.body, "%%EOF\n") {
			t.Fatalf("pdf %s: %.80q", q, pdf.body)
		}
		if out := os.Getenv("SNITCH_PDF_OUT"); out != "" && q == "all=1" {
			os.WriteFile(out, []byte(pdf.body), 0o600)
		}
	}
	if r := call(t, h, "GET", "/review?w=2026-W47", nil, admin); r.code != 200 || !strings.Contains(r.body, "Apply now") {
		t.Fatalf("page: %d", r.code)
	}
	*now = time.Date(2026, 11, 23, 7, 0, 0, 0, time.UTC) // Monday morning
	s.dueReviews(*now)
	if m, _ := s.mission("g-follow-llmday"); m.Minutes != 30 || s.learned.Declined["minutes|g-follow-llmday"] != 1 {
		t.Fatalf("the length changed anyway: %d", m.Minutes)
	}
	if int(s.st.rates["g-follow-llmday"]+.5) != 31 {
		t.Fatalf("rate not applied: %v", s.st.rates)
	}
	next := s.st.week("anya", "2026-W48")
	if len(next.Tasks) != 1 || next.Tasks[0].Mission != "g-newsletter" || next.Tasks[0].Done {
		t.Fatalf("the slipped one isn't on next week: %+v", next.Tasks)
	}
	nt, _ := s.newTask("g-follow-llmday", "", *now)
	if nt.Note != "Engineers first" || nt.Where != "Personal LinkedIn" {
		t.Fatalf("not carried: %+v", nt)
	}
	// Applied once.
	s.dueReviews(*now)
	if len(s.st.week("anya", "2026-W48").Tasks) != 1 {
		t.Fatal("applied twice")
	}
}

func TestTestMode(t *testing.T) {
	s, h, _ := testServer(t) // Wednesday 18 Nov 2026
	ticked := func(r *http.Request) {
		admin(r)
		r.AddCookie(&http.Cookie{Name: testCookie, Value: "1"})
	}
	do := func(as func(*http.Request), action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, as)
	}
	// Something real first.
	do(admin, "place", "mission", "g-newsletter", "day", "3", "start", "0")
	// With the tick: a past day, a task of one's own, a new quantity. All of it works.
	if r := do(ticked, "place", "mission", "g-follow-llmday", "day", "0", "start", "0"); r.code != 204 {
		t.Fatalf("Monday is past, but this is test mode: %d %s", r.code, r.body)
	}
	if r := do(ticked, "mission", "name", "Tried out", "tab", "generic"); r.code != 204 {
		t.Fatalf("adding a task in test mode: %d %s", r.code, r.body)
	}
	sh := s.shadow.st.week("anya", "2026-W47")
	if len(sh.Tasks) != 2 || len(s.shadow.st.custom) != 1 {
		t.Fatalf("the shadow: %d tasks, %d own", len(sh.Tasks), len(s.shadow.st.custom))
	}
	do(ticked, "qty", "task", sh.Tasks[0].ID, "qty", "80")
	r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, ticked)
	if !strings.Contains(r.body, `class="week glass test"`) || !strings.Contains(r.body, "Tried out") {
		t.Fatal("the board doesn't show test mode")
	}
	// The real thing never moved, and nothing was written.
	if w := s.st.week("anya", "2026-W47"); len(w.Tasks) != 1 || len(s.st.custom) != 0 || len(s.st.rates) != 0 {
		t.Fatalf("test mode leaked: %d tasks, %d own, %v", len(w.Tasks), len(s.st.custom), s.st.rates)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "missions.json")); err == nil {
		t.Fatal("test mode wrote the task list")
	}
	// Unticked: everything is back.
	r = call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin)
	if s.shadow != nil || strings.Contains(r.body, "Tried out") || strings.Count(r.body, `class="clip `) != 1 {
		t.Fatal("leaving test mode didn't put everything back")
	}
	if r := do(admin, "place", "mission", "g-follow-llmday", "day", "0", "start", "0"); r.code != 409 {
		t.Fatalf("a past day outside test mode: %d", r.code)
	}
}

func TestSandboxLog(t *testing.T) {
	_, h, _ := testServer(t)
	ticked := func(r *http.Request) {
		admin(r)
		r.AddCookie(&http.Cookie{Name: testCookie, Value: "1"})
	}
	f := url.Values{"p": {"anya"}, "w": {"2026-W47"}, "mission": {"g-newsletter"}, "day": {"1"}, "start": {"0"}}
	call(t, h, "POST", "/admin/place", f, ticked)
	call(t, h, "POST", "/admin/nonsense", f, ticked)
	call(t, h, "POST", "/admin/place", f, admin) // real: not in the sandbox log
	r := call(t, h, "GET", "/sandbox.txt", nil, admin)
	if strings.Count(r.body, "\n") != 2 || !strings.Contains(r.body, "place  -> 204") || !strings.Contains(r.body, "nonsense  -> 404 Unknown action") || !strings.Contains(r.body, "mission=g-newsletter") {
		t.Fatalf("sandbox log:\n%s", r.body)
	}
}

func TestTestModeInTheNormalLog(t *testing.T) {
	s, h, now := testServer(t)
	ticked := func(r *http.Request) {
		admin(r)
		r.AddCookie(&http.Cookie{Name: testCookie, Value: "1"})
	}
	f := url.Values{"p": {"anya"}, "w": {"2026-W47"}, "mission": {"g-newsletter"}, "day": {"1"}, "start": {"0"}}
	call(t, h, "POST", "/admin/place", f, ticked)
	es := s.st.readLog("anya", now.Add(-time.Hour), now.Add(time.Hour))
	if len(es) != 1 || es[0].Kind != "test" || es[0].Name != "place" || !strings.Contains(es[0].Note, "mission=g-newsletter") {
		t.Fatalf("anya's log: %+v", es)
	}
	r := call(t, h, "GET", "/?p=anya&w=2026-W47&view=log", nil, admin)
	if !strings.Contains(r.body, `class="k-test"`) || !strings.Contains(r.body, "[test mode] place") {
		t.Fatal("the Log view doesn't show the tagged line")
	}
}

func TestProofreadFixes(t *testing.T) {
	s, h, now := testServer(t) // Wednesday 18 Nov 2026
	ticked := func(r *http.Request) {
		admin(r)
		r.AddCookie(&http.Cookie{Name: testCookie, Value: "1"})
	}
	do := func(as func(*http.Request), action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, as)
	}
	// What is copied in test mode can't be pasted on the real board.
	do(ticked, "place", "mission", "g-newsletter", "day", "3", "start", "0")
	do(ticked, "copy", "tasks", s.shadow.st.week("anya", "2026-W47").Tasks[0].ID)
	if len(s.clip) != 0 || len(s.shadow.clip) != 1 {
		t.Fatalf("the copy left the sandbox: %d real, %d test", len(s.clip), len(s.shadow.clip))
	}
	// Claude's connection is real: not changed from the sandbox.
	if r := do(ticked, "claude", "routine", "trig_x"); r.code != 409 || s.claude.Routine == "trig_x" {
		t.Fatalf("claude setup in test mode: %d", r.code)
	}
	// A task finished after its week's review was written is not put back.
	do(admin, "place", "mission", "g-newsletter", "day", "4", "start", "0")
	w := s.st.week("anya", "2026-W47")
	a := w.Tasks[0]
	*now = time.Date(2026, 11, 20, 19, 0, 0, 0, time.UTC)
	if rv := s.review("2026-W47", *now); rv == nil || len(rv.Items) != 1 || rv.Items[0].Kind != "slip" || rv.Items[0].Orig != a.ID {
		t.Fatalf("review: %+v", rv)
	}
	a.Done, a.DoneAt = true, *now
	*now = time.Date(2026, 11, 23, 7, 0, 0, 0, time.UTC)
	s.dueReviews(*now)
	if n := len(s.st.week("anya", "2026-W48").Tasks); n != 0 {
		t.Fatalf("a finished task was put back: %d", n)
	}
	if c := copyTask(&Task{Done: true, DoneQty: 40}); c.DoneQty != 0 || c.Done {
		t.Fatal("a copy kept what its original had done")
	}
}

func TestBinReliaburgerAndTidy(t *testing.T) {
	s, h, now := testServer(t) // Wednesday 18 Nov 2026, week 47
	post := func(action string, kv ...string) reply {
		f := url.Values{"p": {"anya"}, "w": {"2026-W47"}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return call(t, h, "POST", "/admin/"+action, f, admin)
	}
	onShelf := func(week, id string) bool {
		mon, _ := mondayOf(week)
		for _, tab := range s.shelf(mon, s.now()) {
			for _, it := range tab.Items {
				if it.Mission == id {
					return true
				}
			}
			for _, ev := range tab.Events {
				for _, it := range ev.Items {
					if it.Mission == id {
						return true
					}
				}
			}
		}
		return false
	}
	// Reliaburger has its own tab, with its own tasks and their pages; a catch-up call is a generic task.
	if !onShelf("2026-W47", "rb-release") || !onShelf("2026-W47", "g-catchup") {
		t.Fatal("no Reliaburger tasks or no catch-up call on the shelf")
	}
	if r := post("place", "mission", "rb-compare", "day", "2", "start", "0"); r.code != 204 {
		t.Fatalf("placing a Reliaburger task: %d %s", r.code, r.body)
	}
	if rb := s.st.week("anya", "2026-W47").Tasks[0]; rb.Brand != "reliaburger" || len(rb.Links) != 1 || rb.Links[0].URL != "https://reliaburger.com/compare/" || rb.Minutes != 30 {
		t.Fatalf("the Reliaburger task: %+v", rb)
	}
	// The bin: off the shelf at once, shown in this week's bin, back with a drag during the week.
	if r := post("bin", "mission", "g-game"); r.code != 204 || onShelf("2026-W47", "g-game") || !onShelf("2026-W46", "g-game") {
		t.Fatalf("binning: %d", r.code)
	}
	if r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin); !strings.Contains(r.body, `data-unbin="g-game"`) {
		t.Fatal("the bin doesn't show it")
	}
	post("unbin", "mission", "g-game")
	if !onShelf("2026-W47", "g-game") {
		t.Fatal("dragged back, but not on the shelf")
	}
	post("bin", "mission", "g-game")
	*now = time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC) // the week after
	if r := post("unbin", "mission", "g-game"); r.code != 409 || onShelf("2026-W48", "g-game") {
		t.Fatalf("after its week it stays binned: %d", r.code)
	}
	if r := call(t, h, "GET", "/?p=anya&w=2026-W47", nil, admin); !strings.Contains(r.body, `data-unbin="g-game"`) {
		t.Fatal("the old week's bin forgot it")
	}
	// A task typed by hand is tidied by Claude and offered as a rename in the week's review.
	*now = time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	call(t, h, "POST", "/admin/mission", url.Values{"name": {"chck spekers slidse"}, "tab": {"reliaburger"}}, admin)
	own := s.st.custom[0]
	if own.Brand != "reliaburger" || !onShelf("2026-W47", own.ID) {
		t.Fatalf("own Reliaburger task: %+v", own)
	}
	*now = time.Date(2026, 11, 20, 19, 0, 0, 0, time.UTC)
	rv := s.review("2026-W47", *now)
	var tidy *Job
	for _, j := range s.jobs {
		if j.Kind == "tidy" {
			tidy = j
		}
	}
	if rv == nil || tidy == nil {
		t.Fatalf("no review or no tidy job: %v %v", rv, tidy)
	}
	if d := s.jobData(tidy, *now); len(d["typed"].([]map[string]string)) != 1 {
		t.Fatalf("tidy job data: %+v", d)
	}
	if n := s.tidied("2026-W47", map[string]string{own.ID: "Check speakers' slides"}, *now); n != 1 {
		t.Fatalf("%d renames", n)
	}
	*now = time.Date(2026, 11, 23, 7, 0, 0, 0, time.UTC)
	s.dueReviews(*now)
	if s.st.custom[0].Name != "Check speakers' slides" {
		t.Fatalf("not renamed: %q", s.st.custom[0].Name)
	}
}

// A brand's own weekly tasks sit with that brand's events, and every chip
// has a fixed seat: by theme (LinkedIn first), then A to Z.
func TestShelfBrandTasksAndFixedOrder(t *testing.T) {
	s, _, _ := testServer(t)
	mon, _ := mondayOf("2026-W47")
	for _, tab := range s.shelf(mon, s.now()) {
		switch tab.Key {
		case "generic":
			seen := map[string]bool{}
			for i, it := range tab.Items {
				seen[it.Mission] = true
				if i > 0 {
					a, b := tab.Items[i-1], it
					if a.theme > b.theme || a.theme == b.theme && strings.ToLower(a.Name) > strings.ToLower(b.Name) {
						t.Fatalf("generic is out of order at %q, %q", a.Name, b.Name)
					}
				}
			}
			if tab.Items[0].Group != "LinkedIn" || tab.Items[1].Group != "" {
				t.Fatalf("each group is named once, on its first chip: %q %q", tab.Items[0].Group, tab.Items[1].Group)
			}
			if seen["g-follow-sreday"] || seen["g-c42-podcast"] {
				t.Fatal("tasks of a brand with events must leave Generic")
			}
			if !seen["g-follow-llmday"] || tab.Items[0].theme != 0 {
				t.Fatalf("a brand with no event keeps its task on Generic, LinkedIn first: %+v", tab.Items[0])
			}
		case "sreday", "conf42":
			want := map[string]string{"sreday": "g-follow-sreday", "conf42": "g-c42-session"}[tab.Key]
			if len(tab.Events) == 0 {
				t.Fatalf("%s has no events", tab.Key)
			}
			for _, ev := range tab.Events {
				found := false
				for _, it := range ev.Items {
					found = found || it.Mission == want
				}
				if !found {
					t.Fatalf("%s: %s is missing under %s", tab.Key, want, ev.Name)
				}
			}
		}
	}
	// It still lands on the board as the brand's task, with no event.
	task, msg := s.newTask("g-follow-sreday", campinas.ID, s.now())
	if msg != "" || task.Event != "" || task.Brand != "sreday" {
		t.Fatalf("placed: %+v %q", task, msg)
	}
}

// A paste in between two tasks: the ones behind slide right to fit it.
func TestInsertAtSpreadsTheDay(t *testing.T) {
	w := &Week{Tasks: []*Task{{ID: "a", Day: 1, Start: 0, Minutes: 60}, {ID: "b", Day: 1, Start: 60, Minutes: 30}, {ID: "c", Day: 1, Start: 120, Minutes: 30}, {ID: "d", Day: 2, Start: 60, Minutes: 30}}}
	at, length, ok := w.insertAt(1, 60, 60, nil, 8*60)
	if !ok || at != 60 || length != 60 {
		t.Fatalf("spot: %d %d %v", at, length, ok)
	}
	if w.Tasks[0].Start != 0 || w.Tasks[1].Start != 120 || w.Tasks[2].Start != 150 || w.Tasks[3].Start != 60 {
		t.Fatalf("b moves right, c only as far as needed, other days stay: %d %d %d %d", w.Tasks[0].Start, w.Tasks[1].Start, w.Tasks[2].Start, w.Tasks[3].Start)
	}
	if _, _, ok := w.insertAt(1, 30, 30, nil, 8*60); ok {
		t.Fatal("a spot inside a task is no spot")
	}
	if _, length, ok := w.insertAt(1, 120, 600, nil, 4*60); !ok || length != 60 {
		t.Fatalf("a full day trims the newcomer: %d %v", length, ok)
	}
}

// A task every brand shares is binned per family: binned on an in-person
// brand it leaves all in-person brands and stays on Conf42.
func TestBinStaysInItsFamily(t *testing.T) {
	s, h, _ := testServer(t)
	mon, _ := mondayOf("2026-W47")
	where := func() (has map[string]bool, ev map[string]string) {
		has, ev = map[string]bool{}, map[string]string{}
		for _, tab := range s.shelf(mon, s.now()) {
			if tab.Key == "generic" && tab.Name != "General" {
				t.Fatalf("the tab is called %q", tab.Name)
			}
			for _, e := range tab.Events {
				for _, it := range e.Items {
					if it.Mission == "lu-guests" {
						has[tab.Key], ev[tab.Key] = true, e.ID
					}
				}
			}
		}
		return
	}
	has, ev := where()
	if !has["sreday"] || !has["conf42"] {
		t.Skipf("the shared task is not on both families in the test events: %v", has)
	}
	r := call(t, h, "POST", "/admin/bin", url.Values{"p": {"anya"}, "w": {"2026-W47"}, "mission": {"lu-guests"}, "event": {ev["sreday"]}}, admin)
	if r.code != 204 {
		t.Fatalf("bin: %d %s", r.code, r.body)
	}
	if has, _ = where(); has["sreday"] || has["llmday"] || has["platformday"] || !has["conf42"] {
		t.Fatalf("binned on SREday it must leave the in-person brands only: %v", has)
	}
	r = call(t, h, "POST", "/admin/unbin", url.Values{"p": {"anya"}, "w": {"2026-W47"}, "mission": {"lu-guests"}, "fam": {"inperson"}}, admin)
	if has, _ = where(); r.code != 204 || !has["sreday"] {
		t.Fatalf("dragged back: %d %v", r.code, has)
	}
}

// The Friday summary is queued once and starts the routine once. While it
// waits unanswered the routine is started again after six hours, twice at
// most; a job that failed is queued again, an answered one is not.
func TestAutoJobIsNudgedAndRequeued(t *testing.T) {
	s, h, _ := testServer(t)
	var fires atomic.Int32
	fired := make(chan struct{}, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fires.Add(1)
		fired <- struct{}{}
	}))
	defer srv.Close()
	s.fireBase = srv.URL + "/%s"
	s.cfg.Routine, s.cfg.RoutineToken = "trig_test", "token"
	call(t, h, "POST", "/admin/place", url.Values{"p": {"anya"}, "w": {"2026-W47"}, "mission": {"g-admin"}, "day": {"2"}}, admin)

	friday := time.Date(2026, 11, 20, 18, 5, 0, 0, time.UTC) // W47
	at := func(d time.Duration, wantJobs, wantFires int) {
		t.Helper()
		s.mu.Lock()
		s.dueJobs(friday.Add(d))
		n := 0
		for _, j := range s.jobs {
			if j.Auto && j.Kind == "summary" && j.Person == "anya" {
				n++
			}
		}
		s.mu.Unlock()
		for int(fires.Load()) < wantFires {
			select {
			case <-fired:
			case <-time.After(2 * time.Second):
				t.Fatalf("after %s: %d start(s), want %d", d, fires.Load(), wantFires)
			}
		}
		time.Sleep(20 * time.Millisecond) // a start too many would land now
		if n != wantJobs || int(fires.Load()) != wantFires {
			t.Fatalf("after %s: %d job(s), %d start(s); want %d and %d", d, n, fires.Load(), wantJobs, wantFires)
		}
	}
	at(0, 1, 1)
	at(time.Hour, 1, 1)    // waiting: nothing new
	at(7*time.Hour, 1, 2)  // unanswered for six hours: one more start
	at(8*time.Hour, 1, 2)  // not again straight away
	at(14*time.Hour, 1, 3) // the second and last
	at(30*time.Hour, 1, 3)

	// It failed: asked again. Then answered: left alone.
	s.mu.Lock()
	s.jobs[len(s.jobs)-1].Done, s.jobs[len(s.jobs)-1].Err = friday.Add(31*time.Hour), "the run broke off"
	s.mu.Unlock()
	at(32*time.Hour, 2, 4)
	s.mu.Lock()
	s.jobs[len(s.jobs)-1].Done = friday.Add(33 * time.Hour)
	s.mu.Unlock()
	at(34*time.Hour, 2, 4)
	at(45*time.Hour, 2, 4)
}

// The key-prefix refusal is logged when it starts and when it ends, not on
// every read.
func TestKeysErrText(t *testing.T) {
	a := keysErrText(errors.New(`ERROR: permission denied for table users (SQLSTATE 42501)`))
	b := keysErrText(errors.New(`ERROR: permission denied for table users (SQLSTATE 42501) at 12:00`))
	if a != b || a != "permission denied for table users" {
		t.Fatalf("the same refusal should read the same: %q, %q", a, b)
	}
}

// The About page says what Snitch records. A worker reads it with their own
// link before any PIN; the board's copy sits behind the sign-in. Its numbers
// are the code's own, and opening it leaves no trace in the log.
func TestAbout(t *testing.T) {
	s, h, _ := testServer(t)
	p := s.st.people[0]
	if r := call(t, h, "GET", "/about", nil, nil); r.code != 401 {
		t.Fatalf("the board's About page without the password: %d", r.code)
	}
	r := call(t, h, "GET", "/about", nil, admin)
	if r.code != 200 || !strings.Contains(r.body, "About this tool") || !strings.Contains(r.body, `href="/snitch/"`) || !strings.Contains(r.body, "Back to the board") {
		t.Fatalf("the board's About page: %d", r.code)
	}
	r = call(t, h, "GET", "/"+p.Token+"/about", nil, nil)
	if r.code != 200 || !strings.Contains(r.body, `href="/snitch/`+p.Token+`"`) || !strings.Contains(r.body, "Back to my week") {
		t.Fatalf("a worker's About page before the PIN: %d", r.code)
	}
	if got := r.hdr.Get("X-Robots-Tag"); !strings.Contains(got, "noindex") || !strings.Contains(r.body, `content="noindex, nofollow"`) {
		t.Fatalf("the About page should stay out of search engines: %q", got)
	}
	for _, want := range []string{
		"remembers you for 30&nbsp;days", "after more than 10&nbsp;minutes away", "5&nbsp;wrong tries lock the page for 10&nbsp;minutes",
		"After more than 10&nbsp;silent minutes", "every 6&nbsp;hours", "5&nbsp;minutes before and after", "the 3&nbsp;longest notes",
	} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("the About page should say %q", want)
		}
	}
	if strings.Contains(strings.ToLower(r.body), "mission") {
		t.Fatal("they are tasks, never missions, in what a person reads")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "log", p.ID+".jsonl")); err == nil || len(s.lastSeen) != 0 {
		t.Fatal("opening the About page was logged")
	}
	if r := call(t, h, "GET", "/nobody/about", nil, nil); r.code != 404 {
		t.Fatalf("an unknown link's About page: %d", r.code)
	}
	// The way in: on the PIN screen (also while it is locked), on the worker's week and on the board.
	link := `href="/snitch/` + p.Token + `/about"`
	if r := call(t, h, "GET", "/"+p.Token, nil, nil); !strings.Contains(r.body, "Open my week") || !strings.Contains(r.body, link) {
		t.Fatal("the PIN screen should link to the About page")
	}
	for i := 0; i < pinTries; i++ {
		call(t, h, "POST", "/"+p.Token+"/pin", url.Values{"pin": {"x"}}, nil)
	}
	if r := call(t, h, "GET", "/"+p.Token, nil, nil); !strings.Contains(r.body, "Too many wrong tries") || !strings.Contains(r.body, link) {
		t.Fatal("the locked PIN screen should link to the About page")
	}
	cookie := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: s.cookieName(p), Value: s.cookieValue(p)})
	}
	if r := call(t, h, "GET", "/"+p.Token, nil, cookie); r.code != 200 || !strings.Contains(r.body, link) {
		t.Fatalf("the worker's week should link to the About page: %d", r.code)
	}
	if r := call(t, h, "GET", "/", nil, admin); r.code != 200 || !strings.Contains(r.body, `href="/snitch/about"`) {
		t.Fatalf("the board should link to the About page: %d", r.code)
	}
}
