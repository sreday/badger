package snap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mailRig(t *testing.T, now time.Time) *Server {
	t.Helper()
	s, err := testNew(t, Config{Base: "/snap", DataDir: t.TempDir(), AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TZ: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	return s
}

// Every automated mail reports to Snap with its own key; the routine's token
// and the admin password do not work there, and its key reads nothing.
func TestMailLogKeyAndRecord(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 5, 0, 0, time.UTC)
	s := mailRig(t, now)
	h := s.Handler()
	body := `{"flow":"deckdump-remind","source":"sreday","brand":"sreday","event":"Test Event 2026","outcome":"sent","recipients":12,` +
		`"reason":"","note":"No email in the sheet for: Pat Doe <pat@example.com>","run":"https://github.com/o/r/actions/runs/1","every":3600,` +
		`"gmail_search":"label:\"Deck dump\" newer_than:1d"}`
	for _, auth := range []string{"", "pw", "Bearer " + s.token, "Bearer nope"} {
		if rec := call(t, h, "POST", "/api/mail", auth, body); rec.Code != 401 {
			t.Fatalf("auth %q: %d", auth, rec.Code)
		}
	}
	if rec := call(t, h, "GET", "/api/queue", "Bearer "+s.mail.key, ""); rec.Code != 401 {
		t.Fatalf("the mail key read the queue: %d", rec.Code)
	}
	if rec := call(t, h, "POST", "/api/mail", "Bearer "+s.mail.key, body); rec.Code != 200 {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "POST", "/api/mail", "Bearer "+s.mail.key, `{"flow":"Bad Flow!","outcome":"sent"}`); rec.Code != 400 {
		t.Fatalf("bad flow: %d", rec.Code)
	}
	data, _ := os.ReadFile(filepath.Join(s.dir, "mail.jsonl"))
	if strings.Count(string(data), "\n") != 1 || strings.Contains(string(data), "pat@example.com") || !strings.Contains(string(data), "[address]") {
		t.Fatalf("record: %s", data)
	}
	rows := s.mailRows(now)
	if len(rows) != 1 || rows[0].Class != "ready" || rows[0].Result != "Sent to 12 people" || rows[0].Flow != "Deck dump reminder" ||
		!strings.Contains(rows[0].Link, "#search/") || rows[0].Run == "" {
		t.Fatalf("rows: %+v", rows)
	}
	// The key survives a restart.
	s2, err := testNew(t, s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if s2.mail.key != s.mail.key || len(s2.mail.flows) != 1 {
		t.Fatal("key or flows lost on restart")
	}
}

// "checked" only moves "last heard from"; a flow overdue by its own interval
// shows as silent.
func TestMailLogFlowsGoSilent(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 5, 0, 0, time.UTC)
	s := mailRig(t, now)
	h := s.Handler()
	for _, src := range []string{"sreday", "llmday"} {
		if rec := call(t, h, "POST", "/api/mail", "Bearer "+s.mail.key, `{"flow":"deckdump-remind","source":"`+src+`","outcome":"checked","every":3600}`); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
	}
	if len(s.mailRows(now)) != 0 {
		t.Fatal("a check made a line")
	}
	f := s.flowRows(now)
	if len(f) != 1 || f[0].Silent || f[0].Sources != "llmday, sreday" {
		t.Fatalf("flows: %+v", f)
	}
	s.now = func() time.Time { return now.Add(time.Hour) }
	call(t, h, "POST", "/api/mail", "Bearer "+s.mail.key, `{"flow":"deckdump-remind","source":"sreday","outcome":"checked","every":3600}`)
	if f := s.flowRows(now.Add(3 * time.Hour)); !f[0].Silent {
		t.Fatalf("llmday quiet for 3 h, not silent: %+v", f)
	}
}

// Snap's own automatic sends are in the same list.
func TestMailLogShowsOutbox(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 5, 0, 0, time.UTC)
	s := mailRig(t, now)
	line := `{"at":"2026-12-05T11:00:00Z","path":"noshow","job":"c1","thread":"t1","draft":"r1","decision":"held","rule":"daily cap"}` + "\n" +
		`{"at":"2026-12-05T11:30:00Z","path":"noshow","job":"c2","thread":"t2","draft":"r2","decision":"sent","rule":"all checks passed"}` + "\n"
	os.WriteFile(filepath.Join(s.dir, "outbox.jsonl"), []byte(line), 0o600)
	rows := s.mailRows(now)
	if len(rows) != 2 || rows[0].Class != "ready" || rows[1].Result != "Kept as a draft: daily cap" || !strings.HasSuffix(rows[1].Link, "#all/t1") {
		t.Fatalf("rows: %+v", rows)
	}
	// The page draws them.
	if rec := call(t, s.Handler(), "GET", "/", "pw", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Automated mail") {
		t.Fatalf("page: %d", rec.Code)
	}
}

// Mail Snap or Snout sends itself goes in the same log, cleaned the same way.
func TestLogMailInProcess(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 5, 0, 0, time.UTC)
	s := mailRig(t, now)
	s.LogMail(MailEntry{Flow: "lead-csv", Source: "snout", Event: "Test Event", Outcome: "failed", Recipients: 2,
		Reason: "550 no such user x@example.com", Search: "rfc822msgid:abc.123@smtp.example.com"})
	s.LogMail(MailEntry{Flow: "fix-heart", Source: "snap", Outcome: "sent", Recipients: 1, Thread: "t9"})
	var nilServer *Server
	nilServer.LogMail(MailEntry{Flow: "lead-csv", Outcome: "sent"}) // Snout without Snap
	rows := s.mailRows(now)
	if len(rows) != 2 || rows[0].Class != "failed" || strings.Contains(rows[0].Result, "x@example.com") || rows[1].Flow != "Heart after a lineup fix" ||
		!strings.HasSuffix(rows[0].Link, "#search/rfc822msgid:abc.123@smtp.example.com") {
		t.Fatalf("rows: %+v", rows)
	}
}
