package snap

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
	"github.com/sreday/badger/sites"
)

func outboxLines(t *testing.T, s *Server) []string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(s.dir, "outbox.jsonl"))
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// 2026-11-30: two requests were handed the same Gmail draft. One job owns a
// draft; the other is refused, and the record says so without a name in it.
func TestOutboxOneDraftOneJob(t *testing.T) {
	now := time.Now()
	r := newAutoRig(t, now)
	second := r.s.composes[0]
	second.ID = "c2"
	r.s.composes = append(r.s.composes, second)
	r.s.scheduleSend("c1", "t1")
	r.s.scheduleSend("c2", "t1")
	r.s.autoSend()
	if len(r.sent) != 1 {
		t.Fatalf("one draft, two jobs: sent %d times", len(r.sent))
	}
	c1, c2 := r.s.composes[0], r.s.composes[1]
	if c1.AutoSent.IsZero() || c2.Hold != "draft held by another job" || !c2.AutoSent.IsZero() {
		t.Fatalf("c1 %+v\nc2 %+v", c1, c2)
	}
	lines := outboxLines(t, r.s)
	if len(lines) != 2 || !strings.Contains(lines[0], `"decision":"sent"`) || !strings.Contains(lines[1], `"decision":"refused"`) || !strings.Contains(lines[1], `"draft":"r1"`) {
		t.Fatalf("record: %q", lines)
	}
	for _, private := range []string{"jane", "acme", "Sorry", "missed"} {
		if strings.Contains(strings.ToLower(strings.Join(lines, "\n")), strings.ToLower(private)) {
			t.Fatalf("the record holds %q", private)
		}
	}
	// The claim is on disk: a restart does not hand the draft to the other job.
	s2, err := testNew(t, r.s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if s2.draftOwner("r1") != "c1" || s2.claimDraft("r1", "c2") {
		t.Fatal("the claim did not survive a restart")
	}
}

// Three automatic sends a UTC day, counted on disk.
func TestOutboxDailyCap(t *testing.T) {
	now := time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	sent := 0
	try := func(s *Server, id string) string {
		return s.outboxSend(outJob{Path: pathNoShow, Job: "j" + id, Draft: "d" + id, Thread: "t" + id, Send: func() error { sent++; return nil }})
	}
	for _, id := range []string{"1", "2", "3"} {
		if rule := try(s, id); rule != "" {
			t.Fatalf("send %s held: %s", id, rule)
		}
	}
	if rule := try(s, "4"); rule != "daily cap" || sent != 3 {
		t.Fatalf("the fourth: %q, sent %d", rule, sent)
	}
	s2, err := testNew(t, s.cfg) // a restart does not reset the day
	if err != nil {
		t.Fatal(err)
	}
	s2.now = func() time.Time { return now.Add(time.Hour) }
	if rule := try(s2, "5"); rule != "daily cap" || sent != 3 {
		t.Fatalf("after a restart: %q, sent %d", rule, sent)
	}
	s2.now = func() time.Time { return now.Add(3 * time.Hour) } // the next UTC day
	if rule := try(s2, "6"); rule != "" || sent != 4 {
		t.Fatalf("the next day: %q, sent %d", rule, sent)
	}
	// A send that fails gives its place back.
	if rule := s2.outboxSend(outJob{Path: pathNoShow, Job: "j7", Draft: "d7", Send: func() error { return errors.New("no") }}); rule != "failed" {
		t.Fatalf("a failed send: %q", rule)
	}
	if n := s2.outbox.st.Days["2026-12-05"][pathNoShow]; n != 1 {
		t.Fatalf("counted %d", n)
	}
}

// The switch in the Log menu: off, and nothing goes out by itself.
func TestOutboxSwitch(t *testing.T) {
	now := time.Now()
	r := newAutoRig(t, now)
	h := r.s.Handler()
	if page := call(t, h, "GET", "/", "pw", "").Body.String(); !strings.Contains(page, `class="switch on"`) || !strings.Contains(page, `/admin/outbox`) {
		t.Fatal("the switch should show, on")
	}
	if rec := call(t, h, "POST", "/admin/outbox", "pw", "on="); rec.Code != 204 {
		t.Fatalf("switch: %d", rec.Code)
	}
	if page := call(t, h, "GET", "/", "pw", "").Body.String(); strings.Contains(page, `class="switch on"`) || !strings.Contains(page, `class="switch"`) {
		t.Fatal("the switch should show, off")
	}
	r.s.scheduleSend("c1", "t1")
	r.s.autoSend()
	if len(r.sent) != 0 || r.s.composes[0].Hold != "switched off" {
		t.Fatalf("sent %d, %+v", len(r.sent), r.s.composes[0])
	}
	if s2, err := testNew(t, r.s.cfg); err != nil || s2.OutboxOn() {
		t.Fatalf("off should survive a restart: %v", err)
	}
	// A waiting draft sent on another tool's behalf goes through the same switch.
	if _, sent, err := r.s.SendDraft("r1"); sent || err != nil || len(r.sent) != 0 {
		t.Fatalf("waiting draft with the switch off: %v %v", sent, err)
	}
	call(t, h, "POST", "/admin/outbox", "pw", "on=1")
	r.s.claimDraft("r1", "c1") // as when the draft was linked to its job
	if _, sent, err := r.s.SendDraft("r1"); sent || err != nil || len(r.sent) != 0 {
		t.Fatalf("a draft another job holds must not go out as a waiting draft: %v %v", sent, err)
	}
	// A waiting draft nobody else holds goes out, and is on the record.
	if _, sent, err := r.s.SendDraft("w1"); !sent || err != nil || len(r.sent) != 1 {
		t.Fatalf("a waiting draft: %v %v", sent, err)
	}
	if lines := outboxLines(t, r.s); !strings.Contains(lines[len(lines)-1], `"path":"waiting"`) || !strings.Contains(lines[len(lines)-1], `"decision":"sent"`) {
		t.Fatalf("record: %q", lines)
	}
}

// The sponsor list that can't be read, or comes back empty when it was not
// before, stops every automatic send; the last good list stays.
func TestOutboxSponsorListFailsClosed(t *testing.T) {
	now := time.Now()
	good := map[string][]sites.Sponsor{"ev": {{Name: "Globex", URL: "https://www.globex.example/about"}}}
	for name, tc := range map[string]struct {
		list map[string][]sites.Sponsor
		err  error
		hold string
	}{
		"read fails":       {nil, errors.New("HTTP 403"), "sponsor list not loaded"},
		"comes back empty": {map[string][]sites.Sponsor{}, nil, "sponsor list not loaded"},
		"still good":       {good, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAutoRig(t, now)
			clock := now.Add(-2 * time.Hour)
			r.s.now = func() time.Time { return clock }
			r.s.listSponsors = func([]string) (map[string][]sites.Sponsor, error) { return good, nil }
			if !r.s.sponsorDomains(clock)["globex.example"] {
				t.Fatal("the list did not load")
			}
			clock = now
			r.s.listSponsors = func([]string) (map[string][]sites.Sponsor, error) { return tc.list, tc.err }
			r.s.scheduleSend("c1", "t1")
			r.s.autoSend()
			if got := r.s.composes[0].Hold; got != tc.hold || (tc.hold != "") != (len(r.sent) == 0) {
				t.Fatalf("hold %q, want %q; sent %d", got, tc.hold, len(r.sent))
			}
			if !r.s.sponsorDomains(clock)["globex.example"] || !r.s.sponsorDomain("bo@mail.globex.example") {
				t.Fatal("the last good list was dropped")
			}
		})
	}
	// Never read at all (a new server whose first read fails): held too.
	r := newAutoRig(t, now)
	r.s.listSponsors = func([]string) (map[string][]sites.Sponsor, error) { return nil, errors.New("HTTP 403") }
	r.s.scheduleSend("c1", "t1")
	r.s.autoSend()
	if r.s.composes[0].Hold != "sponsor list not loaded" || len(r.sent) != 0 {
		t.Fatalf("never loaded: %+v", r.s.composes[0])
	}
	// Someone at a listed sponsor's own domain is a sponsor's case.
	r = newAutoRig(t, now)
	r.s.listSponsors = func([]string) (map[string][]sites.Sponsor, error) {
		return map[string][]sites.Sponsor{"ev": {{Name: "Acme", URL: "https://acme.com"}}}, nil
	}
	r.s.sponsorDomains(now)
	r.s.scheduleSend("c1", "t1")
	if r.s.composes[0].Hold != "sponsor" {
		t.Fatalf("a sponsor's domain: %+v", r.s.composes[0])
	}
}

// Asked at send time: newer mail anywhere in Gmail, or a call booked since.
func TestOutboxFreshFacts(t *testing.T) {
	now := time.Now()
	r := newAutoRig(t, now)
	r.found = true
	r.s.scheduleSend("c1", "t1")
	r.s.autoSend()
	if r.s.composes[0].Hold != "newer mail with them" || len(r.sent) != 0 {
		t.Fatalf("newer mail in Gmail: %+v", r.s.composes[0])
	}
	r = newAutoRig(t, now)
	r.s.SetCalls(&fakeCalls{calls: []bridge.Call{{ID: "k1", Upcoming: true, Start: now.Add(48 * time.Hour), People: []bridge.Person{{Name: "Jane Doe", Email: "jane@acme.com"}}}}})
	r.s.scheduleSend("c1", "t1")
	r.s.autoSend()
	if r.s.composes[0].Hold != "call booked with them" || len(r.sent) != 0 {
		t.Fatalf("a call booked meanwhile: %+v", r.s.composes[0])
	}
}
