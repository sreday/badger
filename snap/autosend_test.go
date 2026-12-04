package snap

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// autoRig: one Claude draft r1 in Gmail, waiting to go out by itself.
type autoRig struct {
	s      *Server
	mu     sync.Mutex
	body   string
	to     string
	drafts string
	sent   []string
	found  bool // Gmail's search finds newer mail with the people
	bcc    string
}

func newAutoRig(t *testing.T, now time.Time) *autoRig {
	r := &autoRig{body: "Hi Jane,\n\nSorry we missed each other today. Happy to find another time: https://calendly.com/example\n\nMark",
		to: "Jane Doe <jane@acme.com>", drafts: `{"drafts":[{"id":"r1","message":{"id":"m1","threadId":"t1"}}]}`}
	gm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch q.URL.Path {
		case "/drafts":
			w.Write([]byte(r.drafts))
		case "/drafts/r1":
			w.Write([]byte(`{"id":"r1","message":{"id":"m1","threadId":"t1","payload":{"mimeType":"text/plain","headers":[{"name":"Subject","value":"Sorry we missed each other"},{"name":"To","value":"` + r.to + `"},{"name":"Bcc","value":"` + r.bcc + `"}],"body":{"data":"` + b64(r.body) + `"}}}}`))
		case "/threads/t1":
			w.Write([]byte(`{"id":"t1","historyId":"1","messages":[]}`))
		case "/messages":
			if r.found {
				w.Write([]byte(`{"messages":[{"id":"m9"}]}`))
			} else {
				w.Write([]byte(`{}`))
			}
		case "/drafts/send":
			r.sent = append(r.sent, q.Method)
			w.Write([]byte(`{}`))
		default:
			http.NotFound(w, q)
		}
	}))
	t.Cleanup(gm.Close)
	s := newTestServer(t, now)
	s.gmail = NewGmail(func() (string, error) { return "tok", nil })
	s.gmail.API, s.gmail.Gap = gm.URL, 0
	s.google.tok = googleToken{RefreshToken: "r", Email: "mark@sreday.com", Scope: "openid " + scopeModify}
	s.keepDraft("r1", "t1", "compose", "no-show")
	s.composes = []Compose{{ID: "c1", Asked: now.Add(-3 * time.Hour), Ready: now.Add(-150 * time.Minute), Thread: "t1", Draft: "r1",
		AutoAfter: 2 * time.Hour, People: []string{"jane@acme.com"}, Company: "Acme"}}
	r.s = s
	return r
}

func TestAutoSendUntouched(t *testing.T) {
	now := time.Now()
	r := newAutoRig(t, now)
	r.s.scheduleSend("c1", "t1")
	if c := r.s.composes[0]; c.SendAt.IsZero() || c.Hold != "" {
		t.Fatalf("scheduled: %+v", c)
	}
	// The unwrap script cleaned a link meanwhile: still Claude's words.
	r.s.sends[0].Claude = strings.Replace(r.body, "https://calendly.com/example", "https://www.google.com/url?q=https://calendly.com/example&source=gmail&sa=E", 1)
	r.s.autoSend()
	if len(r.sent) != 1 || r.s.composes[0].AutoSent.IsZero() {
		t.Fatalf("not sent: %+v", r.s.composes[0])
	}
	r.s.autoSend()
	if len(r.sent) != 1 {
		t.Fatal("sent twice")
	}
	if st := r.s.DraftState("c1"); st.Hold != "" {
		t.Errorf("state: %+v", st)
	}
}

func TestAutoSendHolds(t *testing.T) {
	now := time.Now()
	cases := map[string]struct {
		change func(r *autoRig)
		hold   string
	}{
		"not due yet": {func(r *autoRig) { r.s.composes[0].Ready = now.Add(-time.Hour) }, ""},
		"edited":      {func(r *autoRig) { r.body += "\nP.S. one more thing" }, "edited"},
		"deleted":     {func(r *autoRig) { r.drafts = `{"drafts":[]}` }, "deleted or sent by Mark"},
		"stranger":    {func(r *autoRig) { r.to = "Jane Doe <jane@acme.com>, Bo <bo@globex.io>" }, "recipients"},
		"sponsor":     {func(r *autoRig) { r.s.composes[0].Sponsor = true }, "sponsor"},
		"sponsor thread": {func(r *autoRig) {
			r.s.store.Update("t9", func(x *Thread) { *x = flagged("acme", "sponsors", "high", now) })
		}, "sponsor"},
		"no send permission": {func(r *autoRig) { r.s.google.tok.Scope = "openid" }, "no permission to send"},
		"newer mail": {func(r *autoRig) { // Jane wrote (or Mark did by hand) after the draft was made
			r.s.store.Update("t8", func(x *Thread) { *x = flagged("acme", "events", "low", now) })
		}, "newer mail with them"},
		"sponsor-looking thread not read yet": {func(r *autoRig) {
			r.s.store.Update("t7", func(x *Thread) {
				*x = flagged("acme", "", "", now.Add(-5*time.Hour))
				x.Sponsor, x.Category, x.AnalyzedBy = true, "", "rules"
			})
		}, "sponsor"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newAutoRig(t, now)
			tc.change(r)
			r.s.scheduleSend("c1", "t1")
			r.s.autoSend()
			if len(r.sent) != 0 {
				t.Fatal("sent anyway")
			}
			if got := r.s.composes[0].Hold; got != tc.hold {
				t.Errorf("hold %q, want %q", got, tc.hold)
			}
		})
	}
}

func TestUnfinishedAndWrappedLinks(t *testing.T) {
	if !unfinished("Pick a time here: [Calendly link]") || unfinished("All set, see you soon.") {
		t.Error("placeholders")
	}
	wrapped := "Book: https://www.google.com/url?q=https://calendly.com/example&source=gmail&ust=1&sa=E"
	if !sameDraft(wrapped, "Book: https://calendly.com/example") {
		t.Error("an unwrapped link is the same draft")
	}
	if !unfinished(wrapped) {
		t.Error("a wrapped link never goes out")
	}
}
