package snap

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sreday/badger/bridge"
)

// Invented people only.

// A speaker answers the waitlist email with another event: Snap hands it to
// Snort, touches no sheet, and sends the heart once the card is done.
func TestMoveFromTheWaitlistIsProposedInSnort(t *testing.T) {
	r := newFixRig(t, "Dee Marsh <dee@mail.test>")
	ask := FixAsk{Kind: "move", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh"}
	before := strings.Join(r.sheet.tabs["London 2026 Q4"][1], "|")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if got := strings.Join(r.sheet.tabs["London 2026 Q4"][1], "|"); got != before {
		t.Fatalf("Snap must not touch the row: %s", got)
	}
	if len(r.site.moves) != 1 || r.site.moves[0].EventID != "sreday/2026-london-q4" || r.site.moves[0].Speaker != "Dee Marsh" ||
		r.site.moves[0].Asker != "dee@mail.test" || r.site.moves[0].Team || r.site.moves[0].Thread != "th1" {
		t.Fatalf("handed to Snort: %+v", r.site.moves)
	}
	l := r.log()
	if len(l) != 1 || l[0].Sheet != "proposed" || l[0].Ref != "amend-3" || len(r.site.pushes) != 0 || len(r.mail.sent) != 0 {
		t.Fatalf("log %+v, pushes %v, sent %d", l, r.site.pushes, len(r.mail.sent))
	}
	if rows := r.s.fixRows(); len(rows) != 1 || !strings.Contains(rows[0].Title, "from the waitlist") {
		t.Fatalf("menu rows: %+v", rows)
	}
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if len(r.log()) != 1 || len(r.site.moves) != 1 {
		t.Fatalf("a second read proposed again: %d lines, %d cards", len(r.log()), len(r.site.moves))
	}
	r.site.mu.Lock()
	r.site.card = "done"
	r.site.mu.Unlock()
	r.s.retryFixes()
	l = r.log()
	if !l[0].complete() || !l[0].Reacted || len(r.mail.sent) != 1 {
		t.Fatalf("after the click: log %+v, sent %d", l, len(r.mail.sent))
	}
	if rows := r.s.fixRows(); !strings.Contains(rows[0].Steps, "added in Snort") {
		t.Fatalf("menu rows: %+v", rows)
	}
}

func TestMoveFromTheWaitlistRefused(t *testing.T) {
	r := newFixRig(t, "Dee Marsh <dee@mail.test>")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "move", Event: "conf42/topic2026", Speaker: "Dee Marsh"}}})
	if l := r.log(); len(l) != 1 || l[0].Sheet != "failed" || len(r.site.moves) != 0 {
		t.Errorf("an online event: log %+v, cards %d", l, len(r.site.moves))
	}
	r = newFixRig(t, "Dee Marsh <dee@mail.test>")
	r.site.moveErr = fmt.Errorf("Nobody by that name and address is on Snort's waitlist: this one is for you.")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "move", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh"}}})
	if l := r.log(); len(l) != 1 || l[0].Sheet != "failed" || !strings.Contains(l[0].Note, "waitlist") || len(r.mail.sent) != 0 {
		t.Errorf("not on the waitlist: log %+v", l)
	}
}

func TestPlainMail(t *testing.T) {
	raw, err := plainMail("mark@org.test", bridge.NewMail{To: []string{"dee@mail.test", "bo@mail.test"}, Subject: "Your talk at  SREday Łódź 2027 Q1",
		Text: "Hey Dee and Bo,\n\nZażółć.\n\nKind regards,\nMark\n"})
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{"From: mark@org.test\r\n", "To: <dee@mail.test>, <bo@mail.test>\r\n", "Subject: =?utf-8?q?Your_talk_at_SREday_", "Content-Type: text/plain; charset=\"UTF-8\"\r\n",
		"\r\n\r\nHey Dee and Bo,\r\n\r\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the mail lacks %q:\n%s", want, got)
		}
	}
	for name, m := range map[string]bridge.NewMail{
		"nobody":     {Subject: "S", Text: "T"},
		"a name":     {To: []string{"Dee Marsh <dee@mail.test>"}, Subject: "S", Text: "T"},
		"two in one": {To: []string{"dee@mail.test, bo@mail.test"}, Subject: "S", Text: "T"},
		"a header":   {To: []string{"dee@mail.test\r\nBcc: x@mail.test"}, Subject: "S", Text: "T"},
		"no text":    {To: []string{"dee@mail.test"}, Subject: "S", Text: " "},
	} {
		if _, err := plainMail("mark@org.test", m); err == nil {
			t.Errorf("%s: a mail was made", name)
		}
	}
}
