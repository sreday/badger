package snap

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// While Claude drafts, the spinning wheel glows in the colour of the option
// Marek picked (Marek 2026-12-01), gold only for the recommended one.
func TestBusyWheelGlowsInPickedColour(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s, h := pickServer(t, &now, nil)
	for i, c := range []struct{ form, want string }{
		{"a=0", ` busy">`},
		{"a=1", ` busy p1">`},
		{"a=2", ` busy p2">`},
		{"note=Offer+Amsterdam", ` busy p3">`},
	} {
		id := fmt.Sprintf("g%d", i)
		th := flagged(id, "sponsors", "high", now.Add(-time.Hour))
		th.Actions = []Action{{Title: "Yes", Kind: "reply"}, {Title: "Later", Kind: "reply"}, {Title: "No", Kind: "reply"}}
		s.store.Update(id, func(x *Thread) { *x = th })
		if rec := call(t, h, "POST", "/admin/thread/"+id+"/draft", "pw", c.form); rec.Code != 204 {
			t.Fatalf("%s: %d %s", c.form, rec.Code, rec.Body)
		}
		page := call(t, h, "GET", "/?view=hot&t="+id, "pw", "").Body.String()
		if !strings.Contains(page, `class="wheel k4 busy`) || !strings.Contains(page, c.want) {
			t.Errorf("%s: the spinning wheel should carry %q", c.form, c.want)
		}
		s.store.Update(id, func(x *Thread) { x.HasDraft = true }) // done: frees the slot
	}
}

// One draft per thread until the email is finished (Marek 2026-12-01: three
// drafts in one thread): the wheel sticks with the option picked.
func TestWheelSticksWithPickUntilSent(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var fired atomic.Int32
	s, h := pickServer(t, &now, &fired)
	th := flagged("one", "sponsors", "high", now.Add(-time.Hour))
	th.Actions = []Action{{Title: "Yes", Kind: "reply"}, {Title: "Offer the later slot", Kind: "reply"}, {Title: "No", Kind: "reply"}}
	s.store.Update("one", func(x *Thread) { *x = th })
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=1")
	// Still drafting after the old 3-minute window: no second run.
	now = now.Add(4 * time.Minute)
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=2")
	// The draft lands in Gmail: the wheel shows only the option picked, and
	// no option, Other or list starts another draft.
	s.store.Update("one", func(x *Thread) { x.HasDraft = true })
	now = now.Add(time.Hour)
	page := call(t, h, "GET", "/?view=hot&t=one", "pw", "").Body.String()
	if !strings.Contains(page, `class="wheel k4 locked p1"`) || !strings.Contains(page, `<b>Offer the later slot</b><small>Picked`) || strings.Contains(page, `name="a" value="2"`) {
		t.Error("with Claude's draft in Gmail, the wheel should show only the option picked")
	}
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=0")
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "note=Something+else")
	if n := fired.Load(); n != 1 {
		t.Fatalf("one thread, %d drafts", n)
	}
	// Sent: the options are back.
	s.store.Update("one", func(x *Thread) { x.HasDraft, x.DraftAsked = false, time.Time{} })
	if page := call(t, h, "GET", "/?view=hot&t=one", "pw", "").Body.String(); strings.Contains(page, `class="wheel k4 locked`) || !strings.Contains(page, `name="a" value="2"`) {
		t.Error("once the email is sent, the options should be back")
	}
	call(t, h, "POST", "/admin/thread/one/draft", "pw", "a=0")
	if n := fired.Load(); n != 2 {
		t.Fatalf("after sending, a new draft should start: %d", n)
	}
	// A draft that isn't in Gmail after five minutes frees the wheel.
	now = now.Add(4 * time.Minute)
	if page := call(t, h, "GET", "/?view=hot&t=one", "pw", "").Body.String(); !strings.Contains(page, `class="wheel k4 busy`) {
		t.Error("four minutes in, Claude is still drafting")
	}
	now = now.Add(2 * time.Minute)
	if page := call(t, h, "GET", "/?view=hot&t=one", "pw", "").Body.String(); strings.Contains(page, `class="wheel k4 busy`) || strings.Contains(page, `class="wheel k4 locked`) || !strings.Contains(page, `name="a" value="2"`) {
		t.Error("six minutes in with no draft, the options should be back")
	}
}

func pickServer(t *testing.T, now *time.Time, fired *atomic.Int32) (*Server, http.Handler) {
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fired != nil {
			fired.Add(1)
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(fire.Close)
	gm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/threads/"), "historyId": "1", "messages": []any{}})
	}))
	t.Cleanup(gm.Close)
	s, err := testNew(t, Config{Base: "/snap", DataDir: t.TempDir(), AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TZ: "Europe/London",
		DraftRoutine: "trig_draft", DraftToken: "sk-ant-oat01-x"})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	s.gmail = NewGmail(func() (string, error) { return "tok", nil })
	s.gmail.API = gm.URL
	s.gmail.Gap = 0
	s.fireBase = fire.URL + "/%s"
	s.draftGap = time.Hour // the watchers stay asleep: the test moves things by hand
	return s, s.Handler()
}
