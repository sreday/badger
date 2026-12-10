package snap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sreday/badger/luma"
)

func TestAsksForList(t *testing.T) {
	for text, want := range map[string]bool{
		"generate an anonymized list for Acme from past SREday London conferences": true,
		"Acme - ship anonymised list for SREday London, keep match over 40%":       true,
		"send Acme the anonymized job titles":                                      true,
		"share the audience list, anonymized, with Acme":                           true,
		"follow up on the anonymized list with Acme":                               false,
		"ask Acme if they've seen the anonymized list":                             false,
		"we already sent the anonymized list, thank them":                          false,
		"ask Acme for a call":                                                      false,
		"send the lead list to Acme":                                               false,
	} {
		if asksForList(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

// A list asked for in "Draft with Claude": the list is built first, then one
// reply is drafted in the right thread, with its link.
func TestComposeBuildsTheList(t *testing.T) {
	r := newJobRig(t)
	r.cfg.LumaAPIKey, r.cfg.PublicURL = "luma", "https://scan.example"
	var fired []string
	texts := make(chan string, 20)
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		var b struct{ Text string }
		json.NewDecoder(q.Body).Decode(&b)
		texts <- b.Text
		w.Write([]byte(`{}`))
	}))
	defer fire.Close()
	s := r.server()
	s.fireBase = fire.URL + "/%s"
	if err := os.WriteFile(filepath.Join(s.dir, recipeFile), []byte(testRecipe), 0o600); err != nil {
		t.Fatal(err)
	}
	writeJSON(s.dir, "qq.json", qqConfig{Token: "sk-ant-oat01-qqqqqqqqqqqqqqqqqqqq"})
	s.listEvents = func(string) ([]luma.Event, error) {
		return []luma.Event{{APIId: "evt-1", Name: "SREday London 2026 Q3", StartAt: "2026-09-18T09:00:00Z", EndAt: "2026-09-18T18:00:00Z"}}, nil
	}
	s.getGuests = func(string, string) ([]luma.Guest, error) {
		var g []luma.Guest
		for i := 0; i < 20; i++ {
			g = append(g, luma.Guest{ID: string(rune('a' + i)), Title: "SRE", Company: "Bank"})
		}
		return g, nil
	}
	card := func(id, company, domain string) {
		r.card(s, id)
		s.store.Update(id, func(x *Thread) {
			x.Company, x.Event, x.People = company, "SREday London", []Person{{Name: "Jane Doe", Email: "jane@" + domain}}
		})
	}
	card("one", "Globex Research", "globexgroup.com")
	card("two", "Initech", "initech.com")
	h := s.Handler()
	compose := func(v string) int {
		return call(t, h, "POST", "/admin/compose", "pw", "brief="+strings.ReplaceAll(v, " ", "+")).Code
	}
	next := func() string {
		select {
		case v := <-texts:
			fired = append(fired, v)
			return v
		case <-time.After(5 * time.Second):
			t.Fatal("no routine was started")
			return ""
		}
	}

	// The Exports menu's own line: any words, no reply drafted.
	ask := func(v string) int {
		return call(t, h, "POST", "/admin/export/ask", "pw", "words="+strings.ReplaceAll(v, " ", "+")).Code
	}
	if c := ask("Umbrella, every SREday London"); c != http.StatusConflict {
		t.Fatalf("a custom list for nobody Snap knows: %d", c)
	}
	if c := ask("Initech, every SREday London, managers and up"); c >= 400 {
		t.Fatalf("custom list: %d", c)
	}
	if v := next(); !strings.Contains(v, exportMarker) {
		t.Fatalf("the list routine was not started: %q", v)
	}
	if c := ask("Initech, every SREday London"); c != http.StatusConflict {
		t.Fatalf("a second custom ask while the list is in the making: %d", c)
	}
	if two, _ := s.store.Get("two"); two.Export.Draft || two.Export.Words == "" {
		t.Fatalf("custom list job: %+v", two.Export)
	}
	if a := s.exportAsks(s.now()); len(a) != 1 || !a[0].Working || a[0].Label != "Initech" {
		t.Fatalf("asks in the menu: %+v", a)
	}
	if page := call(t, h, "GET", "/", "pw", "").Body.String(); !strings.Contains(page, "/admin/export/ask") || !strings.Contains(page, "in the making") {
		t.Fatal("the Exports menu shows neither the line nor the list in the making")
	}
	s.store.Update("two", func(x *Thread) { x.Export = ExportJob{} })
	fired = nil

	if c := compose("generate an anonymized list for Umbrella from SREday London"); c != http.StatusConflict {
		t.Fatalf("a list for nobody Snap knows: %d", c)
	}
	brief := "generate an anonymized list for Globex from past SREday London conferences, no universities"
	if c := compose(brief); c >= 400 {
		t.Fatalf("compose: %d", c)
	}
	if v := next(); !strings.Contains(v, exportMarker) || strings.Contains(v, composeMarker) {
		t.Fatalf("the drafter was started instead of the list: %q", v)
	}
	if c := compose(brief); c != http.StatusConflict {
		t.Fatalf("a second ask while the list is in the making: %d", c)
	}
	bearer := "Bearer " + s.token
	var queue struct {
		Questions []qaItem `json:"questions"`
	}
	json.Unmarshal(call(t, h, "GET", "/api/qa", bearer, "").Body.Bytes(), &queue)
	if len(queue.Questions) != 1 || !strings.Contains(queue.Questions[0].Question, "no universities") {
		t.Fatalf("queue: %+v", queue.Questions)
	}
	call(t, h, "POST", "/api/qa", bearer, `{"answers":[{"id":"`+queue.Questions[0].ID+`","answer":"Done.","titles":{"sre":"Site Reliability Engineer"},"companies":{"bank":"Bank"},"good":["Site Reliability Engineer"]}]}`)
	th, _ := s.store.Get("one")
	l, ok := s.threadExport(th)
	if !ok {
		t.Fatalf("no list: %+v", th.Export)
	}
	if v := next(); !strings.Contains(v, "https://scan.example/snap/"+l.Secret) || !strings.Contains(v, "no universities") || strings.Contains(v, composeMarker) {
		t.Fatalf("the reply's brief: %q", v)
	}
	if other, _ := s.store.Get("two"); other.Export.ID != "" {
		t.Fatal("a list was built for the wrong company")
	}
	if len(liveJobs(s, "reply")) != 1 || len(liveJobs(s, "compose")) != 0 || len(fired) != 2 {
		t.Fatalf("jobs: %+v", s.allJobs())
	}

	// The "Include a list" box: words that never mention a list start one
	// all the same, and a list that fits badly still goes out, with the
	// fit check on the card.
	if page := call(t, h, "GET", "/", "pw", "").Body.String(); !strings.Contains(page, `name="list" value="1"`) || !strings.Contains(page, "Include a list") {
		t.Fatal("the box is not next to Draft with Claude")
	}
	if c := call(t, h, "POST", "/admin/compose", "pw", "list=1&brief=follow+up+with+Initech").Code; c >= 400 {
		t.Fatalf("compose with the box ticked: %d", c)
	}
	if v := next(); !strings.Contains(v, exportMarker) || strings.Contains(v, composeMarker) {
		t.Fatalf("the box did not start the list: %q", v)
	}
	json.Unmarshal(call(t, h, "GET", "/api/qa", bearer, "").Body.Bytes(), &queue)
	if len(queue.Questions) != 1 {
		t.Fatalf("queue: %+v", queue.Questions)
	}
	call(t, h, "POST", "/api/qa", bearer, `{"answers":[{"id":"`+queue.Questions[0].ID+`","answer":"Done.","good":[]}]}`)
	two, _ := s.store.Get("two")
	if l, ok := s.threadExport(two); !ok || l.Fit != 0 || !strings.Contains(two.Export.Note, "Check: 0 is under 70.") {
		t.Fatalf("a list that was asked for and fits badly: %+v", two.Export)
	}
	if v := next(); !strings.Contains(v, "https://scan.example/snap/") || !strings.Contains(v, "follow up with Initech") {
		t.Fatalf("the reply's brief: %q", v)
	}
	if c := call(t, h, "POST", "/admin/compose", "pw", "list=1&brief=write+to+everybody+we+met+in+Lisbon").Code; c != http.StatusConflict {
		t.Fatalf("the box with nobody Snap knows: %d", c)
	}
}

func TestExportEveryEdition(t *testing.T) {
	r := newJobRig(t)
	s := r.server()
	if err := os.WriteFile(filepath.Join(s.dir, recipeFile), []byte(testRecipe), 0o600); err != nil {
		t.Fatal(err)
	}
	s.listEvents = func(string) ([]luma.Event, error) {
		return []luma.Event{
			{APIId: "next", Name: "SREday London 2027 Q1", StartAt: "2027-03-18T09:00:00Z"},
			{APIId: "last", Name: "SREday London 2026 Q3", StartAt: "2026-09-24T09:00:00Z"},
			{APIId: "old", Name: "SREday London 2023", StartAt: "2023-09-14T09:00:00Z"},
			{APIId: "llm", Name: "LLMday London 2026 Q2", StartAt: "2026-05-14T09:00:00Z"},
			{APIId: "nyc", Name: "SREday NYC 2026 Q2", StartAt: "2026-05-20T09:00:00Z"},
			{APIId: "plat", Name: "PLATFORMday London 2027 Q2", StartAt: "2027-05-13T09:00:00Z"},
			{APIId: "nyc25", Name: "SREday New York City 2025 Q1", StartAt: "2025-02-28T09:00:00Z"},
		}, nil
	}
	s.getGuests = func(string, string) ([]luma.Guest, error) { return make([]luma.Guest, 9), nil }
	for asked, want := range map[string]string{
		"anonymized list for Acme from all SREday London events":       "next last old",
		"anonymized list for Acme from past SREday London conferences": "last old",
		// Every edition unless the words narrow it (2026-12-10: "always ship as much info as possible")
		"SREday London":                         "next last old",
		"SREday London 2026":                    "last",
		"latest SREday London edition":          "next",
		"only the latest SREday NYC and London": "next nyc",
		// Two cities, two brands: every edition of both (2026-12-10: NYC was left out)
		"Acme thread: create a list for SREday and PLATFORMday, all events in NYC and London": "plat next last nyc nyc25 old",
		"SREday NYC and London": "next last nyc nyc25 old",
	} {
		for round := 1; round <= 2; round++ {
			if round == 2 && strings.Contains(asked, "latest") {
				continue
			}
			es, err := s.exportEvents(asked, round)
			var ids []string
			for _, e := range es {
				ids = append(ids, e.ID)
			}
			if err != nil || strings.Join(ids, " ") != want {
				t.Errorf("%q round %d: %v %v, want %s", asked, round, ids, err, want)
			}
		}
	}
	// What Luma has nothing for yet is named on the card.
	es, _ := s.exportEvents("SREday and PLATFORMday in NYC and London", 1)
	var names []string
	for _, e := range es {
		names = append(names, e.Name)
	}
	if g := strings.Join(s.exportGaps("SREday and PLATFORMday in NYC and London", names), ", "); g != "PLATFORMday NYC" {
		t.Errorf("gaps: %q", g)
	}
	if g := s.exportGaps("SREday London", names); len(g) != 0 {
		t.Errorf("gaps of a covered ask: %q", g)
	}
}

// Fix the list (2026-12-10): a live list is reworked in place, same
// address, with the events the fix adds, and the words reach Claude.
func TestFixTheList(t *testing.T) {
	r := newJobRig(t)
	r.cfg.LumaAPIKey, r.cfg.PublicURL = "luma", "https://scan.example"
	texts := make(chan string, 20)
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		texts <- "fired"
		w.Write([]byte(`{}`))
	}))
	defer fire.Close()
	s := r.server()
	s.fireBase = fire.URL + "/%s"
	if err := os.WriteFile(filepath.Join(s.dir, recipeFile), []byte(testRecipe), 0o600); err != nil {
		t.Fatal(err)
	}
	writeJSON(s.dir, "qq.json", qqConfig{Token: "sk-ant-oat01-qqqqqqqqqqqqqqqqqqqq"})
	s.listEvents = func(string) ([]luma.Event, error) {
		return []luma.Event{
			{APIId: "lon", Name: "SREday London 2026 Q3", StartAt: "2026-09-18T09:00:00Z"},
			{APIId: "nyc", Name: "SREday NYC 2026 Q2", StartAt: "2026-05-20T09:00:00Z"},
		}, nil
	}
	s.getGuests = func(string, string) ([]luma.Guest, error) {
		var g []luma.Guest
		for i := 0; i < 20; i++ {
			g = append(g, luma.Guest{ID: string(rune('a' + i)), Title: "SRE", Company: "Bank"})
		}
		return g, nil
	}
	r.card(s, "one")
	s.store.Update("one", func(x *Thread) { x.Company = "Initech" })
	now := s.now()
	s.mu.Lock()
	s.exports = append(s.exports, ExportLink{ID: "xold", Secret: "abcdefghij", Sponsor: "Initech", Thread: "one", Created: now.Add(-time.Hour), Expires: now.AddDate(0, 6, 0),
		Events: []string{"SREday London 2026 Q3"}, Asked: "SREday London", Titles: []string{"SRE"}, Companies: []string{"Bank"}})
	s.mu.Unlock()
	h := s.Handler()
	if c := call(t, h, "POST", "/admin/export/ask", "pw", "fix=xgone&words=add+NYC").Code; c != http.StatusConflict {
		t.Fatalf("fixing a list that isn't there: %d", c)
	}
	if c := call(t, h, "POST", "/admin/export/ask", "pw", "fix=xold&words=add+every+SREday+NYC").Code; c >= 400 {
		t.Fatalf("fix: %d", c)
	}
	select {
	case <-texts:
	case <-time.After(5 * time.Second):
		t.Fatal("the list routine was not started")
	}
	th, _ := s.store.Get("one")
	if th.Export.Fix != "xold" || strings.Join(th.Export.Events, "|") != "SREday London 2026 Q3|SREday NYC 2026 Q2" || !strings.Contains(th.Export.Words, "add every SREday NYC") {
		t.Fatalf("fix job: %+v", th.Export)
	}
	var queue struct {
		Questions []qaItem `json:"questions"`
	}
	json.Unmarshal(call(t, h, "GET", "/api/qa", "Bearer "+s.token, "").Body.Bytes(), &queue)
	if len(queue.Questions) != 1 || !strings.Contains(queue.Questions[0].Question, "add every SREday NYC") {
		t.Fatalf("queue: %+v", queue.Questions)
	}
	call(t, h, "POST", "/api/qa", "Bearer "+s.token, `{"answers":[{"id":"`+queue.Questions[0].ID+`","answer":"Done.","titles":{"sre":"Site Reliability Engineer"},"companies":{"bank":"Bank"},"good":["Site Reliability Engineer"]}]}`)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.exports) != 1 || s.exports[0].ID != "xold" || s.exports[0].Secret != "abcdefghij" || len(s.exports[0].Events) != 2 || s.exports[0].Updated.IsZero() {
		t.Fatalf("the list was not reworked in place: %+v", s.exports)
	}
}
