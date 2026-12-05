package snoop

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func page(t *testing.T, s *Server, path string) string {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.SetBasicAuth("", "pw")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

// The phone layout: what a change to the templates must not lose.
func TestPhonePages(t *testing.T) {
	s := newTestServer(t)
	end := s.now().Add(-26 * time.Hour).Truncate(time.Minute)
	s.store.Update("c1", func(c *Call) {
		c.Title, c.MeetingCode, c.Start, c.End, c.EventID = "Booth chat", "abc-defg-hij", end.Add(-time.Hour), end, "e1"
	})
	home, call := page(t, s, "/"), page(t, s, "/admin/call/c1")
	for name, b := range map[string]string{"the list": home, "a call": call} {
		for _, want := range []string{
			`<meta name="viewport" content="width=device-width, initial-scale=1">`,
			`@media (max-width: 760px)`,
			`class="pillbtn menubtn`, `id="midmenus"`, `class="sheetapps"`, // the header's menus fold into Menu
			`.top .midmenus .drop .menu { position: static; width: auto;`, // no fixed-width menu on a phone
			`font-size: 16px`, // inputs: Safari zooms in under 16 px
		} {
			if !strings.Contains(b, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
	}
	if !strings.Contains(home, `main:has(> #results) > #results { order: 1; }`) {
		t.Error("the list should put the calls before the notes on a phone")
	}
	// Dead end without dragging: a button on the call's page.
	for _, want := range []string{`class="pillbtn backbtn" href="/snoop/"`, `<form class="tobin" method="post" action="/snoop/admin/call/c1/dead"><input type="hidden" name="dead" value="1">`, "calltools"} {
		if !strings.Contains(call, want) {
			t.Errorf("the call page is missing %q", want)
		}
	}
	s.store.Update("c1", func(c *Call) { c.DeadEnd = true })
	if b := page(t, s, "/admin/call/c1"); !strings.Contains(b, `name="dead" value="0"><button class="ghost" title="Out of the bin, back on its tab">Bring back</button>`) {
		t.Error("a call in the bin should offer Bring back on its page")
	}
}
