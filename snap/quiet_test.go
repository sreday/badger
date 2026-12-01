package snap

import (
	"net/mail"
	"testing"
	"time"
)

// Marek opens or labels a thread while Claude reads it: Gmail's history id
// moves, but the answer for the old id still holds. New mail ends that.
func TestQuietChangeKeepsAnswer(t *testing.T) {
	now := time.Now()
	jane := mail.Address{Name: "Jane", Address: "jane@acme.com"}
	hers := Mail{From: jane, At: now.Add(-time.Hour), Text: "Can we talk about a booth?"}
	p := &ParsedThread{Subject: "Booth", Mails: []Mail{hers}, HistoryID: "5"}
	th := &Thread{}
	applyMeta(th, p, Look(p, now, nil, nil))

	p.HistoryID = "6" // read or labelled: same messages
	applyMeta(th, p, Look(p, now, nil, nil))
	if !th.SameMail("5") || !th.SameMail("6") || th.HistoryID != "6" {
		t.Fatalf("a quiet change lost the old id: %+v", th.QuietFrom)
	}

	later := Mail{From: jane, At: now, Text: "Any news?"}
	p = &ParsedThread{Subject: "Booth", Mails: []Mail{hers, later}, HistoryID: "7"}
	applyMeta(th, p, Look(p, now, nil, nil))
	if th.SameMail("5") || th.SameMail("6") || !th.SameMail("7") {
		t.Fatalf("new mail kept an old id: %+v", th.QuietFrom)
	}
}
