package sniff

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/luma"
)

// The old PIN opens the events whose speakers already had it, and no other.
func TestOldPIN(t *testing.T) {
	st := newSniffTest(t)
	const oldPIN = "old-pin" // never a real one
	sniffOldPIN = oldPIN
	t.Cleanup(func() { sniffOldPIN = "" })

	add := func(id, name string) SniffSession {
		t.Helper()
		ev := luma.Event{APIId: id, Name: name, Timezone: "Europe/London",
			StartAt: st.start.Format(time.RFC3339), EndAt: st.start.Add(8 * time.Hour).Format(time.RFC3339)}
		if _, err := st.srv.sniff.SyncSchedule(ev, []SchedItem{{Key: "k-" + id, Title: "Engines", Who: "Ada Lovelace", Kind: "talk"}}); err != nil {
			t.Fatal(err)
		}
		return st.srv.sniff.Sessions(id)[0]
	}
	listed := []SniffSession{
		add("evt-a", "SREday Warsaw 2027 Q1"), add("evt-b", "SREday NYC 2027 Q1"), add("evt-c", "SREday London 2027 Q1"),
		add("evt-d", "PLATFORMday London 2027 Q2"), add("evt-e", "SREday Katowice 2027 Q2"),
	}
	unlisted := []SniffSession{add("evt-f", "SREday Pune 2027 Q1"), add("evt-g", "PLATFORMday NYC 2027 Q1"), add("evt-h", "SREday London 2027 Q2"), st.ss}

	browser := func(cookiePIN string) *http.Client {
		jar, _ := cookiejar.New(nil)
		if cookiePIN != "" {
			u, _ := url.Parse(st.ts.URL)
			jar.SetCookies(u, []*http.Cookie{{Name: sniffCookie, Value: sniffCookieValue(cookiePIN), Path: "/"}})
		}
		return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	// enter types a PIN on the desktop page or the phone; true: let in.
	enter := func(c *http.Client, path, pin string) bool {
		t.Helper()
		r, err := c.PostForm(st.ts.URL+path+"/pin", url.Values{"pin": {pin}})
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return !strings.Contains(r.Header.Get("Location"), "pin=")
	}
	// open checks every door of a session: the page, its feed and CSV, hearts
	// on the desktop and on the phone.
	open := func(what string, c *http.Client, ss SniffSession, want bool) {
		t.Helper()
		for _, path := range []string{st.srv.speakerPath(ss), "/sniff/" + ss.Token + "/feed", "/sniff/" + ss.Token + "/export.csv"} {
			r, err := c.Get(st.ts.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if got := r.StatusCode == 200; got != want {
				t.Errorf("%s, %s, page %d: open %v, want %v", what, ss.EventName, r.StatusCode, got, want)
			}
		}
		for _, path := range []string{"/sniff/" + ss.Token + "/mod", "/q/" + ss.Code + "/mod"} {
			r, err := c.Post(st.ts.URL+path, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if got := r.StatusCode != http.StatusForbidden; got != want { // let in: 400, nothing was asked
				t.Errorf("%s, %s, hearts %d: open %v, want %v", what, ss.EventName, r.StatusCode, got, want)
			}
		}
	}

	for _, ss := range listed {
		for _, box := range []string{"/sniff/" + ss.Token, "/q/" + ss.Code} {
			c := browser("")
			if !enter(c, box, oldPIN) {
				t.Errorf("%s: the old PIN was refused", ss.EventName)
			}
			open("old PIN", c, ss, true)
			open("signed in elsewhere with the old PIN", c, unlisted[0], false)
			if !enter(browser(""), box, sniffPIN) || enter(browser(""), box, "wrong") {
				t.Errorf("%s: the new PIN refused, or a wrong one let in", ss.EventName)
			}
		}
		open("a cookie from before the change", browser(oldPIN), ss, true)
		open("new PIN", browser(sniffPIN), ss, true)
	}
	for _, ss := range unlisted {
		for _, box := range []string{"/sniff/" + ss.Token, "/q/" + ss.Code} {
			if enter(browser(""), box, oldPIN) {
				t.Errorf("%s: the old PIN was let in", ss.EventName)
			}
		}
		open("old cookie", browser(oldPIN), ss, false)
		open("new PIN", browser(sniffPIN), ss, true)
	}

	// Typing the old PIN never takes the wider sign-in away.
	c := browser(sniffPIN)
	enter(c, "/sniff/"+listed[0].Token, oldPIN)
	open("new PIN, then the old one", c, unlisted[0], true)

	// No old PIN set: refused everywhere, an empty one too.
	sniffOldPIN = ""
	for _, ss := range append(listed, unlisted...) {
		if enter(browser(""), "/sniff/"+ss.Token, oldPIN) || enter(browser(""), "/q/"+ss.Code, "") {
			t.Errorf("%s: let in without an old PIN set", ss.EventName)
		}
		open("no old PIN set", browser(oldPIN), ss, false)
	}
}
