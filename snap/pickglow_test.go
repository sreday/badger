package snap

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// While Claude drafts, the spinning wheel glows in the colour of the option
// Marek picked (Marek 2026-12-01), gold only for the recommended one.
func TestBusyWheelGlowsInPickedColour(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer fire.Close()
	gm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/threads/"), "historyId": "1", "messages": []any{}})
	}))
	defer gm.Close()
	s, err := New(Config{Base: "/snap", DataDir: t.TempDir(), AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TZ: "Europe/London",
		DraftRoutine: "trig_draft", DraftToken: "sk-ant-oat01-x"})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	s.gmail = NewGmail(func() (string, error) { return "tok", nil })
	s.gmail.API = gm.URL
	s.gmail.Gap = 0
	s.fireBase = fire.URL + "/%s"
	s.draftGap = time.Hour
	h := s.Handler()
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
