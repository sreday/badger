package snap

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sreday/badger/luma"
)

func TestExportParse(t *testing.T) {
	for name, want := range map[string]string{
		"SREday San Francisco 2026 Q4":                            "sreday|san francisco|2026",
		"LLMday + Prompt Engineering Conference - London 2026 Q4": "llmday,pec|london|2026",
		"PLATFORMday London":                                      "platformday|london|",
		"SRE Day New York":                                        "sreday|nyc|",
		"Team dinner":                                             "|team dinner|",
	} {
		b, c, y := exParse(name)
		if got := strings.Join(b, ",") + "|" + c + "|" + y; got != want {
			t.Errorf("%q: %s, want %s", name, got, want)
		}
	}
}

// testRecipe is a recipe for the tests: its words and numbers are made up
// here and say nothing about the real one, which is not in this repo.
const testRecipe = `{
	"instructions": "\nTEST RECIPE: clean the lists and mark them.",
	"ask": "List for {sponsor} about {subject} ({thread}).",
	"drafter": "PAGE for {sponsor}: {link}\n",
	"notes": {"ready": "List ready for {sponsor}: {titles} titles, {companies} companies, {score} of 100.", "short": "No list for {sponsor}: {score} under {bar}.", "few": "No list: {people} people.", "above": "Check: {score} reaches {offer}.", "below": "Check: {score} is under {offer}."},
	"marks": {"count": "good", "drop": "spare", "hide": "never"},
	"bar": 50, "offer": 70, "people": 10, "rounds": 2, "thin": 5, "wide": 3, "back_months": 24, "ahead_months": 24,
	"wider": ["city", "brand"],
	"drop_titles": "(?i)^pupil$",
	"drop_companies": "(?i)^none$"
}`

// people makes n registrations with one title and company.
func people(n int, title, company string) []exPerson {
	out := make([]exPerson, n)
	for i := range out {
		out[i] = exPerson{title: title, company: company}
	}
	return out
}

func TestExportDecide(t *testing.T) {
	titles := map[string]string{"sre": "Site Reliability Engineer", "dev": "Software Engineer", "ae": "Account Executive", "vendor sre": "Site Reliability Engineer"}
	comps := map[string]string{"bank": "Bank", "shop": "Shop", "rival": "Rival"}
	rc, err := parseRecipe([]byte(testRecipe))
	if err != nil {
		t.Fatal(err)
	}
	marks := map[string][]string{"good": {"site reliability engineer"}, "spare": {"Account Executive"}, "never": {"Rival"}}

	// 8 of 20 count (40, the bar is 50): four of the six spare people go, and it is 8 of 16.
	var ps []exPerson
	ps = append(ps, people(8, "sre", "bank")...)
	ps = append(ps, people(6, "dev", "shop")...)
	ps = append(ps, people(6, "ae", "shop")...)
	ps = append(ps, people(5, "vendor sre", "rival")...) // never in
	res := decide(rc, ps, titles, comps, marks)
	if !res.ok || res.leftOut != 4 || res.score < rc.Bar || res.people != 16 {
		t.Fatalf("trimmed: %+v", res)
	}
	if strings.Join(res.companies, ",") != "Bank,Shop" || strings.Join(res.titles, ",") != "Account Executive,Site Reliability Engineer,Software Engineer" {
		t.Fatalf("lists: %v %v", res.titles, res.companies)
	}
	// Over the bar already: nobody is left out.
	if res := decide(rc, append(people(10, "sre", "bank"), people(8, "ae", "shop")...), titles, comps, marks); !res.ok || res.leftOut != 0 || res.score != 55 {
		t.Fatalf("over the bar: %+v", res)
	}
	// Even without every spare person it stays under the bar: not ok.
	res = decide(rc, append(append(people(4, "sre", "bank"), people(14, "dev", "shop")...), people(2, "ae", "shop")...), titles, comps, marks)
	if res.ok || res.leftOut != 2 || res.score != 22 {
		t.Fatalf("under the bar: %+v", res)
	}
}

func TestExportFlow(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	var fired atomic.Int32 // the routine is started from another goroutine
	fire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fired.Add(1)
		w.Write([]byte(`{"type":"routine_fire"}`))
	}))
	defer fire.Close()
	s, err := testNew(t, Config{Base: "/snap", DataDir: t.TempDir(), AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TeamDomains: team, TZ: "Europe/London",
		LumaAPIKey: "luma", PublicURL: "https://scan.example"})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	s.fireBase = fire.URL + "/%s"
	if s.CanExport() {
		t.Fatal("lists are on without a recipe")
	}
	if err := os.WriteFile(filepath.Join(s.dir, recipeFile), []byte(testRecipe), 0o600); err != nil {
		t.Fatal(err)
	}
	s.listEvents = func(string) ([]luma.Event, error) {
		return []luma.Event{{APIId: "evt-1", Name: "SREday London 2026 Q3", StartAt: "2026-09-18T09:00:00Z", EndAt: "2026-09-18T18:00:00Z"},
			{APIId: "evt-2", Name: "Team dinner", StartAt: "2026-09-19T19:00:00Z"}}, nil
	}
	s.getGuests = func(id, _ string) ([]luma.Guest, error) {
		var g []luma.Guest
		add := func(n int, title, company string) {
			for i := 0; i < n; i++ {
				g = append(g, luma.Guest{ID: fmt.Sprintf("gst-%d", len(g)), Email: fmt.Sprintf("p%d@example.com", len(g)), Title: title, Company: company})
			}
		}
		add(12, "Sr. SRE ", "Bank PLC")
		add(8, "Developer", "shop ltd")
		add(6, "AE", "Rival Inc")
		add(2, "pupil", "Uni")
		add(1, "call me on +44 20 7946 0000", "jane@example.com")
		return g, nil
	}
	s.store.Update("acme", func(th *Thread) {
		*th = Thread{ID: "acme", Subject: "Acme x SREday", HistoryID: "1", ClaudeHistory: "1", LastAt: now.AddDate(0, 0, -5), LastFrom: "Jane", Company: "Acme", Category: "sponsors", Loose: true, AnalyzedBy: "claude", AnalyzedHistory: "1", Label: "Acme asks who attends",
			People: []Person{{Name: "Jane", Email: "jane@acme.com"}}, Actions: []Action{{Title: "Send Acme the anonymized list", Kind: "export", Event: "SREday London"}}}
	})
	h := s.Handler()
	bearer := "Bearer " + s.token
	writeJSON(s.dir, "qq.json", qqConfig{Token: "sk-ant-oat01-qqqqqqqqqqqqqqqqqqqq"})

	if rec := call(t, h, "POST", "/admin/thread/acme/export", "pw", "a=0&draft=0"); rec.Code >= 400 {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	for i := 0; i < 200 && fired.Load() == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if fired.Load() != 1 {
		t.Fatal("the routine was not started")
	}
	var queue struct {
		Instructions string   `json:"instructions"`
		Questions    []qaItem `json:"questions"`
	}
	json.Unmarshal(call(t, h, "GET", "/api/qa", bearer, "").Body.Bytes(), &queue)
	if len(queue.Questions) != 1 || queue.Questions[0].Mode != "export" || !strings.Contains(queue.Instructions, "TEST RECIPE") {
		t.Fatalf("queue: %+v", queue.Questions)
	}
	ex := queue.Questions[0].Export
	if strings.Join(ex.Titles, "|") != "ae|developer|sr. sre" || strings.Join(ex.Companies, "|") != "bank plc|rival inc|shop ltd|uni" {
		t.Fatalf("asked: %v %v", ex.Titles, ex.Companies)
	}
	body := call(t, h, "GET", "/api/qa", bearer, "").Body.String()
	if strings.Contains(body, "example.com") || strings.Contains(body, "7946") {
		t.Fatal("personal data reached Claude")
	}
	id := queue.Questions[0].ID
	// A batch, then the last one with the marks. An invented key and an address as a value never get in.
	post := func(v string) {
		if rec := call(t, h, "POST", "/api/qa", bearer, v); rec.Code != 200 {
			t.Fatalf("answer: %d %s", rec.Code, rec.Body)
		}
	}
	post(`{"answers":[{"id":"` + id + `","titles":{"sr. sre":"Senior Site Reliability Engineer","developer":"Software Engineer","made up":"Chief Invention Officer"},"companies":{"bank plc":"Bank","uni":""}}]}`)
	if th, _ := s.store.Get("acme"); th.Export.Status != "asking" {
		t.Fatalf("after a batch: %+v", th.Export)
	}
	post(`{"answers":[{"id":"` + id + `","answer":"Done.","titles":{"ae":"Account Executive"},"companies":{"shop ltd":"mail jane@shop.com","rival inc":"Rival"},"good":["Senior Site Reliability Engineer"],"spare":["Account Executive"],"never":["Rival"]}]}`)
	th, _ := s.store.Get("acme")
	if th.Export.Status != "done" {
		t.Fatalf("job: %+v", th.Export)
	}
	l, ok := s.threadExport(th)
	if !ok || len(l.Secret) != secretLen || l.Fit != 60 || strings.Join(l.Titles, "|") != "Senior Site Reliability Engineer|Software Engineer" || strings.Join(l.Companies, "|") != "Bank" {
		t.Fatalf("link: %+v", l)
	}
	if line := s.exportLine(th); !strings.HasPrefix(line, "PAGE for Acme: https://scan.example/snap/"+l.Secret+"\n") {
		t.Fatalf("drafter line: %q", line)
	}
	// The page, without a login; the downloads; the menu.
	page := call(t, h, "GET", "/"+l.Secret, "", "")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "<li>Bank</li>") || !strings.Contains(page.Body.String(), "Who attends SREday London<") || !strings.Contains(page.Body.String(), "List based on") || !strings.Contains(page.Body.String(), "<li>SREday London 2026 Q3</li>") || strings.Contains(page.Body.String(), "Acme") {
		t.Fatalf("page: %d %s", page.Code, page.Body)
	}
	if page.Header().Get("X-Robots-Tag") == "" {
		t.Fatal("the page is not marked private")
	}
	if csv := call(t, h, "GET", "/"+l.Secret+"?dl=titles", "", "").Body.String(); !strings.Contains(csv, "Job title\nSenior Site Reliability Engineer\nSoftware Engineer\n") {
		t.Fatalf("csv: %q", csv)
	}
	if rec := call(t, h, "GET", "/"+l.Secret+"?dl=both", "", ""); rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatal("both: not a zip")
	}
	if rec := call(t, h, "GET", "/abcdefghjk", "", ""); rec.Code != 404 {
		t.Fatalf("a wrong secret: %d", rec.Code)
	}
	if body := call(t, h, "GET", "/?view=sponsors&t=acme", "pw", "").Body.String(); !strings.Contains(body, "List ready for Acme: 2 titles, 1 companies, 60 of 100. Check: 60 is under 70.") || !strings.Contains(body, ">Remove</button>") || !strings.Contains(body, "60% fit</span>") {
		t.Fatalf("the card or the Exports menu doesn't show the list: note=%v kill=%v acme=%v", strings.Contains(body, "List ready"), strings.Contains(body, ">Remove</button>"), strings.Contains(body, "Acme x SREday"))
	}
	// Asked for again from the same conferences: the same page, updated.
	if err := s.finishExport("acme", true); err != nil {
		t.Fatal(err)
	}
	if len(s.exports) != 1 || s.exports[0].Secret != l.Secret || s.exports[0].ID != l.ID || s.exports[0].Updated.IsZero() {
		t.Fatalf("a second list for the same conferences is not an update: %d links", len(s.exports))
	}
	// Killed: the page says so and the lists are gone from disk.
	call(t, h, "POST", "/admin/export/"+l.ID+"/kill", "pw", "")
	if rec := call(t, h, "GET", "/"+l.Secret, "", ""); rec.Code != http.StatusGone || strings.Contains(rec.Body.String(), "Bank") {
		t.Fatalf("killed page: %d", rec.Code)
	}
	if len(s.exports[0].Titles) != 0 {
		t.Fatal("a killed link kept its lists")
	}
}

// The first lists' links had 60 characters and no /snap in front. One that
// Snap still knows is sent on to the page; anything else stays a 404.
func TestExportOldLink(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	old := strings.Repeat("a2b3c4d5e6", 6)
	s.mu.Lock()
	s.exports = append(s.exports,
		ExportLink{ID: "x1", Secret: old, Sponsor: "Acme", Created: now, Expires: now.Add(exportLife), Titles: []string{"SRE"}, Companies: []string{"Example"}},
		ExportLink{ID: "x2", Secret: "abcdefghjk", Sponsor: "Acme", Created: now, Expires: now.Add(exportLife)})
	s.mu.Unlock()
	mux := http.NewServeMux()
	mux.Handle("/snap/", http.StripPrefix("/snap", s.Handler()))
	mux.HandleFunc("GET /{secret}", s.OldLink)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	rec := get("/" + old + "?dl=titles")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/snap/"+old+"?dl=titles" {
		t.Fatalf("old link: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get("/snap/" + old); rec.Code != http.StatusOK {
		t.Fatalf("the page behind the old link: %d", rec.Code)
	}
	for _, p := range []string{"/abcdefghjk", "/" + strings.Repeat("z", 60), "/" + strings.Repeat("a", 59)} {
		if rec := get(p); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, rec.Code)
		}
	}
}

// The list page carries its row count, and /linkhealth says in counts only
// whether every live link would show a list.
func TestExportLinkHealth(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	s.mu.Lock()
	s.exports = append(s.exports,
		ExportLink{ID: "x1", Secret: "abcdefghjk", Sponsor: "Acme", Created: now, Expires: now.Add(exportLife), Titles: []string{"SRE", "CTO"}, Companies: []string{"Example"}},
		ExportLink{ID: "x2", Secret: "bcdefghjkm", Sponsor: "Acme", Created: now.Add(-2 * exportLife), Expires: now.Add(-exportLife)})
	s.mu.Unlock()
	h := s.Handler()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	if page := get("/abcdefghjk"); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-rows="3"`) {
		t.Fatalf("the list page should say how many rows it has: %d", page.Code)
	}
	if rec := get("/linkhealth"); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "1 of 1 live links answer" {
		t.Fatalf("health: %d %q", rec.Code, rec.Body)
	}
	// A live link whose list is gone: the check fails, and names nothing.
	s.mu.Lock()
	s.exports = append(s.exports, ExportLink{ID: "x3", Secret: "cdefghjkmn", Sponsor: "Acme", Created: now, Expires: now.Add(exportLife)})
	s.mu.Unlock()
	rec := get("/linkhealth")
	if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "1 of 2 live links answer" || strings.Contains(rec.Body.String(), "cdefghjkmn") {
		t.Fatalf("health with an empty list: %d %q", rec.Code, rec.Body)
	}
}

func TestExportLabel(t *testing.T) {
	l := "SREday London "
	for want, events := range map[string][]string{
		"Who attends":               nil,
		"Who attends SREday London": {l + "2027 Q1", l + "2026 Q3", l + "2024"},
		"Who attends LLMday Austin": {"LLMday Austin 2026 Q4"},
		"Who attends SREday":        {l + "2027 Q1", "SREday NYC 2026 Q2", "SREday San Francisco 2026 Q4"},
		"Who attends our events":    {"PLATFORMday Austin 2026 Q4", "LLMday Austin 2026 Q4", "LLMday Austin 2026 Q2", "SREday Austin 2026 Q2"},
	} {
		if got := (ExportLink{Events: events}).Label(); got != want {
			t.Errorf("%v: %q, want %q", events, got, want)
		}
	}
	if !sameSeries([]string{l + "2027 Q1", l + "2026 Q3"}, []string{l + "2024", l + "2025 Q1", l + "2026 Q3"}) {
		t.Error("two sets of SREday London editions are the same conferences")
	}
	if sameSeries([]string{"LLMday Austin 2026 Q4"}, []string{"LLMday Austin 2026 Q4", "SREday Austin 2026 Q2"}) || sameSeries(nil, nil) {
		t.Error("another conference in the set makes it another list")
	}
	if !widerSeries([]string{l + "2026 Q3", "PLATFORMday London 2027 Q2"}, []string{l + "2024", "SREday NYC 2026 Q4", "PLATFORMday London 2027 Q2"}) {
		t.Error("a list grown by a city updates the page that went out")
	}
	if widerSeries([]string{l + "2026 Q3", "SREday NYC 2026 Q4"}, []string{l + "2024"}) || widerSeries(nil, []string{l + "2024"}) {
		t.Error("a narrower list is another list")
	}
}
