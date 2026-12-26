package snort

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sreday/badger/bridge"
)

// Invented people and events only.

const ftText = `Fast track - SREday Testville 2027 Q1

Invited by: Someone (not matched)

Name: Ada Example

Email: ada@example.com

Organization: Initech

LinkedIn: https://www.linkedin.com/in/ada-example?utm_source=share

Talk Title: Error budgets that survive a re-org

Talk Abstract: First paragraph.

Second paragraph, with a colon: here.

Bio: Ada builds things.

---------- Co-speaker ----------

Name: Ben Sample

Email: ben@example.com

Organization: Globex

LinkedIn: https://linkedin.com/in/bensample

Bio: Ben fixes things.
`

const cfpText = `Speaker attendance confirmed

Hi Org,

Cy Placeholder has confirmed their attendance for the proposal "Pager duty" at SREday Testville 2027 Q1.

Name: Cy Placeholder
Email: cy@example.com
Organization: Hooli
LinkedIn: https://linkedin.com/in/cy
Talk Title: Pager duty
Talk Abstract: All about pagers.
Bio: Cy carries a pager.

You can view the proposal details on your organiser dashboard:
https://cfp.ninja/dashboard/events/1
`

func TestParseSubmissions(t *testing.T) {
	src, _, ev, ok := parseSubject("Ada Example & Ben Sample - Fast Track - SREday Testville 2027 Q1")
	if !ok || src != "fasttrack" || ev != "SREday Testville 2027 Q1" {
		t.Fatalf("fast track subject: %v %q %q", ok, src, ev)
	}
	src, _, ev, ok = parseSubject("Confirmed - Cy Placeholder - SREday Testville 2027 Q1")
	if !ok || src != "cfpninja" || ev != "SREday Testville 2027 Q1" {
		t.Fatalf("cfp subject: %v %q %q", ok, src, ev)
	}
	if _, _, _, ok := parseSubject("Re: lunch"); ok {
		t.Fatal("any subject matched")
	}

	title, abstract, people := parseBody(ftText)
	if title != "Error budgets that survive a re-org" || abstract != "First paragraph.\n\nSecond paragraph, with a colon: here." {
		t.Fatalf("title %q abstract %q", title, abstract)
	}
	if len(people) != 2 || people[0].Name != "Ada Example" || people[1].Company != "Globex" || people[1].Bio != "Ben fixes things." {
		t.Fatalf("people: %+v", people)
	}
	if cleanLinkedIn(people[0].LinkedIn) != "https://www.linkedin.com/in/ada-example" {
		t.Errorf("linkedin: %q", cleanLinkedIn(people[0].LinkedIn))
	}

	title, _, people = parseBody(cfpText)
	if title != "Pager duty" || len(people) != 1 || people[0].Email != "cy@example.com" || people[0].Bio != "Cy carries a pager." {
		t.Fatalf("cfp: %q %+v", title, people)
	}

	// Photos pair with the speakers by file name.
	matchPhotos(people[:1], []mailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "a1"}})
	if people[0].Photo != "a1" {
		t.Errorf("photo not matched")
	}
	duo := []person{{Name: "Ada Example"}, {Name: "Ben Sample"}}
	matchPhotos(duo, []mailFile{{Name: "Ben Sample.png", MIME: "image/png", ID: "b"}, {Name: "Ada Example.JPG", ID: "a"}})
	if duo[0].Photo != "a" || duo[1].Photo != "b" {
		t.Errorf("duo photos: %+v", duo)
	}
	if eventKey("SREday NYC 2027 Q1") != eventKey("sreday  new york 2027 q1") {
		t.Error("event names should match")
	}
}

func TestTalkCells(t *testing.T) {
	_, _, people := parseBody(ftText)
	tk := &talk{People: people, Title: "T", Abstract: "A"}
	header := []string{"YouTube", "status", "name", "track", "", "day", "organization", "photo", "linkedin", "linkedin2", "twitter", "twitter2", "title", "abstract", "description", "bio"}
	rows := [][]string{{"", "talk"}, {"", "talk"}, {"", "keynote"}}
	c := talkCells(tk, header, rows, 1, 1)
	want := map[string]string{
		"status": "talk", "name": "Ada Example & Ben Sample", "photo": "Ada Example & Ben Sample.png", "organization": "Initech & Globex",
		"linkedin": "https://www.linkedin.com/in/ada-example", "linkedin2": "https://www.linkedin.com/in/bensample", "email": "ada@example.com ; ben@example.com",
		"track": "1", "day": "1", "title": "T", "abstract": "A",
	}
	for k, v := range want {
		if c[k] != v {
			t.Errorf("%s = %q, want %q", k, c[k], v)
		}
	}
	if !strings.HasPrefix(c["bio"], "Ada Example: Ada builds things.") {
		t.Errorf("bio: %q", c["bio"])
	}
}

// --- Fakes of Snap and Snoop -------------------------------------------------------

type fakeMail struct {
	mu    sync.Mutex
	msgs  []bridge.SpeakerMessage
	files map[string][]byte
	sent  bool     // the form's own timer sent the onboarding mail
	draft bool     // the onboarding draft still waits
	sends []string // drafts Snort sent itself: the Bcc addresses
	inbox []string // ids of the onboarding mails in Sent, oldest first
	read  []string
	hist  string

	lastBcc   []string
	sendErr   error  // SendDraft fails (nothing went out)
	afterSend func() // runs when a draft went out, before Snort hears of it
	findErr   error  // WaitingDraft fails (Snap may not send mail)
	byHand    string // an onboarding sent from the site's page before Add (the query without after:)
	byHandQ   string
	made      []bridge.NewMail // drafts Snort asked for (the waitlist email)
	bounces   []string // addresses a mail server refused
	onboarded []string // addresses the onboarding went to by hand, in To
}

func (f *fakeMail) MailboxHistory() (string, error) { return f.hist, nil }
func (f *fakeMail) SpeakerMails(q string, max int) ([]bridge.SpeakerMessage, error) {
	return f.msgs, nil
}
func (f *fakeMail) Attachment(m, a string) ([]byte, error) { return f.files[a], nil }
func (f *fakeMail) MailExists(q string) (bool, error)      { return f.sent, nil }
func (f *fakeMail) MailIDs(q string, max int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(q, "from:mailer-daemon") {
		for _, e := range f.bounces {
			if strings.Contains(q, `"`+e+`"`) {
				return []string{"bounce"}, nil
			}
		}
		return nil, nil
	}
	if strings.Contains(q, "{to:") { // onboardedAt
		for _, e := range f.onboarded {
			if strings.Contains(q, "{to:"+e+" ") {
				return []string{"by-hand"}, nil
			}
		}
		return nil, nil
	}
	if !strings.Contains(q, "after:") { // earlierOnboarding
		f.byHandQ = q
		if f.byHand == "" {
			return nil, nil
		}
		return []string{f.byHand}, nil
	}
	if f.sent && len(f.inbox) == 0 {
		f.inbox = []string{"sent-by-the-form"}
	}
	var out []string
	for i := len(f.inbox) - 1; i >= 0; i-- { // newest first
		out = append(out, f.inbox[i])
	}
	return out, nil
}
func (f *fakeMail) WaitingDraft(subject string, bcc []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return "", f.findErr
	}
	if !f.draft {
		return "", nil
	}
	f.lastBcc = bcc
	return "draft-1", nil
}
func (f *fakeMail) SendDraft(id string) (string, bool, error) {
	f.mu.Lock()
	if f.sendErr != nil {
		f.mu.Unlock()
		return "", false, f.sendErr
	}
	if !f.draft {
		f.mu.Unlock()
		return "", false, nil
	}
	f.draft = false
	f.sends = append(f.sends, strings.Join(f.lastBcc, ","))
	msg := fmt.Sprintf("sent-%d", len(f.sends))
	f.inbox = append(f.inbox, msg)
	hook := f.afterSend
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return msg, true, nil
}
func (f *fakeMail) DraftMail(m bridge.NewMail) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made = append(f.made, m)
	f.draft = true
	return "draft-w", nil
}
func (f *fakeMail) MarkThreadRead(th string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = append(f.read, th)
	return nil
}
func (f *fakeMail) MailReady() string { return "" }

type fakeSheet struct {
	mu     sync.Mutex
	header []string
	rows   [][]string
	other  map[string][][]string // read-only tabs of other events, by event id
}

func (f *fakeSheet) TalkRows(id string) ([]string, [][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.other[id]; ok {
		return f.header, append([][]string(nil), r...), nil
	}
	return f.header, append([][]string(nil), f.rows...), nil
}
func (f *fakeSheet) AppendTalk(id string, cells map[string]string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := make([]string, len(f.header))
	for i, h := range f.header {
		k := strings.ToLower(h)
		if k == "" {
			k = "email"
		}
		row[i] = cells[k]
	}
	f.rows = append(f.rows, row)
	return len(f.rows), nil
}
func (f *fakeSheet) FixTalkCell(id, name, column, before, after string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	nc, c := colIndex(f.header, "name"), colIndex(f.header, column)
	if column == "email" {
		c = emailCol(f.header)
	}
	for i, r := range f.rows {
		if r[nc] == name && r[c] == before {
			f.rows[i] = append([]string(nil), r...)
			f.rows[i][c] = after
			return nil
		}
	}
	return fmt.Errorf("no such row")
}
func (f *fakeSheet) SheetReady() string { return "" }

type fakeRaw struct {
	mu     sync.Mutex
	saved  map[string][]byte
	onFind func() // runs in the middle of a headshot step
}

func (f *fakeRaw) SaveRaw(brand, name string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved[name] = data
	return nil
}
func (f *fakeRaw) FindRaw(name string) ([]byte, bool, error) {
	if f.onFind != nil {
		f.onFind()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.saved[name]
	return d, ok, nil
}
func (f *fakeRaw) RawReady() string { return "" }
func (f *fakeRaw) AddRaw(_, file string, data []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := strings.TrimSuffix(file, ".png")
	if f.saved[name] != nil {
		return false, nil
	}
	f.saved[name] = data
	return true, nil
}
func (f *fakeRaw) DropRaw(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.saved, name)
	return nil
}
func (f *fakeRaw) RawRoom() (int64, error) { return -1, nil }

func pngBytes(t *testing.T, f *fimg) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, f.toNRGBA()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// speakerWorld: one upcoming SREday event with a lineup, the four sites'
// circles, an onboarding form, and the fakes wired in.
func speakerWorld(t *testing.T) (*Server, *fakeGH, *fakeMail, *fakeSheet, *fakeRaw, *int) {
	gh := newFakeGH()
	for b, col := range map[string][3]uint8{"sreday": {140, 47, 69}, "llmday": {212, 220, 176}, "platformday": {232, 144, 47}, "pec": {66, 144, 216}} {
		c := testCircle(colorOf(col))
		gh.put(headshotRepos[b], "home/assets/images/headshot-circle.png", pngBytes(t, c.img))
	}
	header := sheetHeader()
	gh.put("sreday/sreday", "2027-testville-q1/_db/talks.csv", writeCSV(siteHeader, [][]string{sheetRow("Old Speaker", "Old", "old")}))
	s := testServer(t, gh)
	s.cfg.Tokens = "sreday=t1"
	s.gh = &github{tokens: parseTokens("sreday=t1")}

	onb := 0
	form := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/talks.csv") { // the live site's lineup
			gh.mu.Lock()
			gh.serveLineup(w, r, "sreday/sreday", "2027-testville-q1")
			gh.mu.Unlock()
			return
		}
		if r.Method == "GET" {
			fmt.Fprintf(w, "<script>\nvar OB_URL   = \"http://%s/exec\";\nvar OB_EVENT = {\"brand\": \"sreday\", \"event_name\": \"SREday Testville 2027 Q1\"};\nvar OB_KEY = 1;\n</script>", r.Host)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["pass"] != "pw1" || body["action"] != "schedule" {
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		onb++
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	t.Cleanup(form.Close)
	t.Setenv("SNORT_ONBOARDING", "sreday=pw1")

	ev := Event{ID: "sreday/2027-testville-q1", Brand: "sreday", Name: "SREday Testville 2027 Q1", Day: "2027-02-10", URL: form.URL + "/2027-testville-q1/",
		Repo: "sreday/sreday", File: "2027-testville-q1/_db/talks.csv", City: "Testville", Year: 2027, Quarter: 1}
	s.events["sreday"] = []Event{ev}
	sheet := &fakeSheet{header: header, rows: [][]string{sheetRow("Old Speaker", "Old", "old")}}
	s.feed = func(ev Event) ([]string, [][]string, error) { h, r, _ := sheet.TalkRows(ev.ID); return h, r, nil }
	mail := &fakeMail{files: map[string][]byte{}, hist: "1"}
	raw := &fakeRaw{saved: map[string][]byte{}}
	s.SetSpeakerTools(mail, sheet, raw)
	return s, gh, mail, sheet, raw, &onb
}

func colorOf(c [3]uint8) color.NRGBA { return color.NRGBA{c[0], c[1], c[2], 255} }

// A speaker whose headshot is already on one site: no edit, the other
// sites get it recoloured, the row, the push, onboarding, mark read.
func TestSpeakerEndToEndWithHeadshotOnFile(t *testing.T) {
	s, gh, mail, sheet, _, onb := speakerWorld(t)
	sre, _ := s.circleOf("sreday")
	existing, _ := composeHeadshot(sre, []*fimg{testPerson(800, 1000)})
	var b bytes.Buffer
	png.Encode(&b, existing)
	gh.put("sreday/sreday", "speakers/Cy Placeholder.png", b.Bytes())

	mail.msgs = []bridge.SpeakerMessage{{ID: "m1", ThreadID: "th1", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now()}}
	s.intake(true)
	v := s.speakersData()
	if len(v.Waiting) != 1 || len(v.Waiting[0].Cards) != 1 || v.Waiting[0].Cards[0].State != tWaiting {
		t.Fatalf("intake: %+v", v.Waiting)
	}
	if n := s.addTalks([]string{"m1"}); n != 1 {
		t.Fatalf("added %d", n)
	}
	s.runSteps()
	s.sp.mu.Lock()
	tk := *s.talkByID("m1")
	s.sp.mu.Unlock()
	if tk.Step != "sent" || tk.State != tWorking {
		t.Fatalf("after the steps: state %s step %s note %q", tk.State, tk.Step, tk.Note)
	}
	// The other sites got it on their own circle; PEC has no key here.
	for repo, brand := range map[string]string{"sreday/llmday": "llmday", "sreday/platformday": "platformday"} {
		img, err := png.Decode(bytes.NewReader(gh.files[repo]["speakers/Cy Placeholder.png"]))
		if err != nil || circleBrand(img) != brand {
			t.Errorf("%s: headshot missing or on the wrong circle", repo)
		}
	}
	if gh.files[headshotRepos["pec"]]["speakers/Cy Placeholder.png"] != nil {
		t.Error("PEC has no key in this test")
	}
	if len(sheet.rows) != 2 || sheet.rows[1][2] != "Cy Placeholder" {
		t.Fatalf("sheet: %v", sheet.rows)
	}
	if !bytes.Contains(gh.files["sreday/sreday"]["2027-testville-q1/_db/talks.csv"], []byte("Cy Placeholder")) {
		t.Fatal("the lineup was not pushed")
	}
	if *onb != 1 {
		t.Fatalf("onboarding scheduled %d times", *onb)
	}
	if len(mail.read) != 0 {
		t.Fatal("marked read before the onboarding went out")
	}
	// An hour later the onboarding went out: the mail is marked read.
	// The form's timer never ran and the draft still waits: Snort sends it
	// itself, once.
	later := s.now().Add(2 * time.Hour)
	s.now = func() time.Time { return later }
	mail.draft = true
	s.runSteps()
	s.runSteps()
	if len(mail.sends) != 1 || !strings.Contains(mail.sends[0], "@") {
		t.Fatalf("Snort sent the waiting draft %d times: %v", len(mail.sends), mail.sends)
	}
	if len(mail.read) != 1 || mail.read[0] != "th1" {
		t.Fatalf("read: %v", mail.read)
	}
	s.sp.mu.Lock()
	if st := s.talkByID("m1").State; st != tDone {
		t.Errorf("state %s", st)
	}
	s.sp.mu.Unlock()
}

// A new speaker: the routine edits, Snort composes, Claude picks; the raw
// cut-out goes to Drive, the headshot to the sites.
func TestSpeakerRoutineFlow(t *testing.T) {
	s, gh, mail, _, raw, _ := speakerWorld(t)
	s.gh = &github{tokens: parseTokens("sreday=t1")}
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m2", ThreadID: "th2", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}}
	s.intake(true)
	s.addTalks([]string{"m2"})
	s.runSteps()

	tok := s.routineToken()
	call := func(method, path string, body any) map[string]any {
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		return out
	}
	// No token, no queue.
	if rec := do(t, s.Handler(), "GET", "/api/shots/queue", nil, "", false); rec.Code != 401 {
		t.Fatalf("queue without the token: %d", rec.Code)
	}
	q := call("GET", "/api/shots/queue", nil)
	jobs, _ := q["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["kind"] != "edit" || !strings.Contains(q["instructions"].(string), "verdict") {
		t.Fatalf("queue: %v", q)
	}
	job := jobs[0].(map[string]any)["job"].(string)

	// The creations, as ElevenLabs would serve them (two cut-outs).
	cut := pngBytes(t, testPerson(900, 1100))
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(cut) }))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()
	call("POST", "/api/shots/"+job+"/edit", map[string]any{"urls": []string{files.URL + "/1.png", files.URL + "/2.png"}})

	q = call("GET", "/api/shots/queue", nil)
	jobs, _ = q["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["kind"] != "check" || len(jobs[0].(map[string]any)["composites"].([]any)) != 2 {
		t.Fatalf("check job: %v", q)
	}
	call("POST", "/api/shots/"+job+"/verdict", map[string]any{"pick": 1, "reasons": "sharper"})
	if raw.saved["Cy Placeholder"] == nil || raw.saved["Cy Placeholder (alt)"] == nil {
		t.Fatalf("raw store: %d files", len(raw.saved))
	}
	s.runSteps()
	got := gh.files["sreday/sreday"]["speakers/Cy Placeholder.png"]
	if got == nil {
		t.Fatal("no headshot on SREday")
	}
	img, err := png.Decode(bytes.NewReader(got))
	if err != nil || circleBrand(img) != "sreday" || !seeThroughCorners(img) {
		t.Fatalf("headshot: brand %q", circleBrand(img))
	}
}

// Not a person: the routine says so, the card asks Marek.
func TestSpeakerNotAPerson(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.files["att1"] = []byte("a logo")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m3", ThreadID: "th3", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.png", MIME: "image/png", ID: "att1"}}}}
	s.intake(true)
	s.addTalks([]string{"m3"})
	s.runSteps()
	s.sp.mu.Lock()
	s.talkByID("m3").Shots[0].State = jobChecking
	s.talkByID("m3").Shots[0].Creations = 2
	s.sp.mu.Unlock()
	body, _ := json.Marshal(map[string]any{"not_a_person": true, "reasons": "a company logo"})
	req := httptest.NewRequest("POST", "/api/shots/m3~0/verdict", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.routineToken())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	s.runSteps()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	tk := s.talkByID("m3")
	if tk.State != tNeeds || !strings.Contains(tk.Shots[0].Reasons, "real photo") {
		t.Fatalf("state %s, reasons %q", tk.State, tk.Shots[0].Reasons)
	}
}

// Invented people only. A mail often carries a shortened name; the lineup
// the full one.
func TestSamePersonOnLineup(t *testing.T) {
	lineup := []lineupEntry{
		{name: "Ottilie Brandvold", linkedin: "https://www.linkedin.com/in/ottilie-brandvold/"},
		{name: "Quentavius Moralez", linkedin: "https://linkedin.com/in/qmoralez?utm_source=share"},
		{name: "Ysolde Farquhar-Nwosu", email: "ysolde@example.com"},
		{name: "Bartholomew Penhaligon"},
	}
	cases := []struct {
		p    person
		want bool
	}{
		{person{Name: "Ottilie B"}, true},                                             // initial
		{person{Name: "Ottilie"}, true},                                               // first name only
		{person{Name: "OTTILIE BRANDVOLD"}, true},                                     // case
		{person{Name: "Q M", LinkedIn: "https://www.linkedin.com/in/qmoralez"}, true}, // profile, tracking stripped
		{person{Name: "Y F", Email: "Ysolde@Example.com"}, true},                      // email
		{person{Name: "Bartholomew P"}, true},
		{person{Name: "Ottilie Krantz"}, false},                                              // another surname
		{person{Name: "Ottilie B", LinkedIn: "https://linkedin.com/in/someone-else"}, false}, // another profile
		{person{Name: "Bart Penhaligon"}, false},                                             // first names differ
		{person{Name: "Zebulon Quarry"}, false},
	}
	for _, c := range cases {
		if got := allOnLineup(lineup, []person{c.p}); got != c.want {
			t.Errorf("%+v: got %v, want %v", c.p, got, c.want)
		}
	}
	if allOnLineup(lineup, []person{{Name: "Ottilie B"}, {Name: "Zebulon Quarry"}}) {
		t.Error("a duo is on the lineup only when both are")
	}
}

// An empty queue is an empty list, never null: the routine reads "jobs" as a list.
func TestShotQueueEmptyIsList(t *testing.T) {
	s := testServer(t, newFakeGH())
	req := httptest.NewRequest("GET", "/api/shots/queue", nil)
	req.Header.Set("Authorization", "Bearer "+s.routineToken())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"jobs":[]`) {
		t.Fatalf("code %d, body %.200s", rec.Code, rec.Body.String())
	}
}

// The headshot is made as soon as the mail lands (Marek 2026-12-01): edited,
// checked and on the sites while the card still waits; Add then starts at the
// sheet row.
func TestHeadshotBeforeAdd(t *testing.T) {
	s, gh, mail, sheet, _, _ := speakerWorld(t)
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m5", ThreadID: "th5", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}}
	s.intake(true)
	s.runSteps() // nobody clicked Add

	tok := s.routineToken()
	call := func(method, path string, body any) map[string]any {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	jobs, _ := call("GET", "/api/shots/queue", nil)["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("no edit job before Add: %v", jobs)
	}
	job := jobs[0].(map[string]any)["job"].(string)
	cut := pngBytes(t, testPerson(900, 1100))
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(cut) }))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()
	call("POST", "/api/shots/"+job+"/edit", map[string]any{"urls": []string{files.URL + "/1.png", files.URL + "/2.png"}})
	call("POST", "/api/shots/"+job+"/verdict", map[string]any{"pick": 0, "reasons": "fine"})
	s.runSteps()

	if gh.files["sreday/sreday"]["speakers/Cy Placeholder.png"] == nil {
		t.Fatal("the headshot is not on the site before Add")
	}
	s.sp.mu.Lock()
	tk := *s.talkByID("m5")
	s.sp.mu.Unlock()
	if tk.State != tWaiting || !tk.HeadReady {
		t.Fatalf("before Add: state %s ready %v note %q", tk.State, tk.HeadReady, tk.Note)
	}
	if len(sheet.rows) != 1 {
		t.Fatal("the sheet changed before Add")
	}
	s.addTalks([]string{"m5"})
	s.sp.mu.Lock()
	if st := s.talkByID("m5").Step; st != "sheet" {
		t.Errorf("Add started at %q, want sheet", st)
	}
	s.sp.mu.Unlock()
	s.runSteps()
	if len(sheet.rows) != 2 {
		t.Fatalf("no sheet row after Add: %v", sheet.rows)
	}
}

// Redo: pick an existing headshot, upload a new photo; the routine makes it
// again and it replaces the file on the sites; nothing goes to the sheet.
func TestHeadshotRedo(t *testing.T) {
	s, gh, _, sheet, _, _ := speakerWorld(t)
	sre, _ := s.circleOf("sreday")
	old, _ := composeHeadshot(sre, []*fimg{testPerson(700, 1000)})
	var b bytes.Buffer
	png.Encode(&b, old)
	gh.put("sreday/sreday", "speakers/Cy Placeholder.png", b.Bytes())
	before := append([]byte(nil), b.Bytes()...)

	// The list has the name.
	rec := do(t, s.Handler(), "GET", "/api/speakers/headshots", nil, "", true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Cy Placeholder"`) {
		t.Fatalf("names: %d %s", rec.Code, rec.Body.String())
	}
	post := func(name string, photo []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		mw.WriteField("name", name)
		if photo != nil {
			fw, _ := mw.CreateFormFile("photo0", "new.jpg")
			fw.Write(photo)
		}
		mw.Close()
		return do(t, s.Handler(), "POST", "/admin/speakers/redo", &body, mw.FormDataContentType(), true)
	}
	if rec := post("Nobody Here", []byte("x")); rec.Code != 400 {
		t.Fatalf("an unknown name was taken: %d", rec.Code)
	}
	if rec := post("Cy Placeholder", []byte("new photo bytes")); rec.Code != 200 {
		t.Fatalf("redo: %d %s", rec.Code, rec.Body.String())
	}
	s.runSteps()

	tok := s.routineToken()
	call := func(method, path string, body any) map[string]any {
		bb, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(bb))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	jobs, _ := call("GET", "/api/shots/queue", nil)["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("no edit job for the redo: %v", jobs)
	}
	job := jobs[0].(map[string]any)["job"].(string)
	cut := pngBytes(t, testPerson(900, 1100))
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(cut) }))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()
	call("POST", "/api/shots/"+job+"/edit", map[string]any{"urls": []string{files.URL + "/1.png", files.URL + "/2.png"}})
	call("POST", "/api/shots/"+job+"/verdict", map[string]any{"pick": 0, "reasons": "fine"})
	s.runSteps()

	after := gh.files["sreday/sreday"]["speakers/Cy Placeholder.png"]
	if after == nil || bytes.Equal(after, before) {
		t.Fatal("the headshot on SREday was not replaced")
	}
	if len(sheet.rows) != 1 {
		t.Fatal("a redo wrote to the sheet")
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for _, tk := range s.sp.st.Talks {
		if tk.Redo && tk.State != tDone {
			t.Errorf("redo card: state %s note %q", tk.State, tk.Note)
		}
	}
}

// A redo takes the speaker's photo from the mail when there is one; an
// upload is needed only when nothing is found.
func TestHeadshotRedoFindsThePhoto(t *testing.T) {
	s, gh, mail, _, _, _ := speakerWorld(t)
	gh.put("sreday/sreday", "speakers/Cy Placeholder.png", []byte("old"))
	gh.put("sreday/sreday", "speakers/Di Nophoto.png", []byte("old"))
	post := func(name string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		mw.WriteField("name", name)
		mw.Close()
		return do(t, s.Handler(), "POST", "/admin/speakers/redo", &body, mw.FormDataContentType(), true)
	}
	// Nothing anywhere yet: ask for an upload.
	if rec := post("Di Nophoto"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "upload one") {
		t.Fatalf("no photo anywhere: %d %s", rec.Code, rec.Body.String())
	}
	// The speaker's cfp.ninja confirmation with the photo is in the mail.
	mail.files["att9"] = []byte("photo from the mail")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m9", ThreadID: "th9", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att9"}}}}
	rec := do(t, s.Handler(), "GET", "/api/speakers/redo-photos?name="+url.QueryEscape("Cy Placeholder"), nil, "", true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"found":true`) || !strings.Contains(rec.Body.String(), "cfp.ninja confirmation") {
		t.Fatalf("lookup: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post("Cy Placeholder"); rec.Code != 200 {
		t.Fatalf("redo without an upload: %d %s", rec.Code, rec.Body.String())
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for _, tk := range s.sp.st.Talks {
		if tk.Redo {
			if data, _ := os.ReadFile(filepath.Join(s.talkDir(tk.ID), "original-0")); string(data) != "photo from the mail" {
				t.Errorf("the redo did not use the mail's photo: %q", data)
			}
			return
		}
	}
	t.Error("no redo card")
}

// Try again on a card stuck before Add makes the headshot again and
// nothing else: no sheet row until Add.
func TestRetryBeforeAddStaysWaiting(t *testing.T) {
	s, _, _, sheet, _, _ := speakerWorld(t)
	tk := &talk{ID: "m7", EventID: "sreday/2027-testville-q1", EventName: "SREday Testville 2027 Q1", Brand: "sreday",
		People: []person{{Name: "Cy Placeholder"}}, State: tNeeds, Step: "headshot", Auto: true, Note: "refused", At: s.now()}
	s.sp.mu.Lock()
	s.sp.st.Talks = append(s.sp.st.Talks, tk)
	s.sp.mu.Unlock()
	form := strings.NewReader("id=m7")
	if rec := do(t, s.Handler(), "POST", "/admin/speakers/retry", form, "application/x-www-form-urlencoded", true); rec.Code != 200 {
		t.Fatalf("retry: %d", rec.Code)
	}
	s.runSteps()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if st := s.talkByID("m7").State; st == tWorking || st == tDone {
		t.Fatalf("state after Try again: %s (Add was never clicked)", st)
	}
	if len(sheet.rows) != 1 {
		t.Fatal("a sheet row was written without Add")
	}
}

// A returning speaker who leaves out a middle name: the site's headshot is
// found and reused under the site's name; no new edit, no second file.
func TestSiteNameWithMiddleName(t *testing.T) {
	s, gh, _, _, _, _ := speakerWorld(t)
	sre, _ := s.circleOf("sreday")
	old, _ := composeHeadshot(sre, []*fimg{testPerson(700, 1000)})
	var b bytes.Buffer
	png.Encode(&b, old)
	gh.put("sreday/sreday", "speakers/Ottilie Maria Brandvold.png", b.Bytes())
	add := func(id, name string) *talk {
		tk := &talk{ID: id, EventID: "sreday/2027-testville-q1", EventName: "SREday Testville 2027 Q1", Brand: "sreday",
			People: []person{{Name: name, Photo: "x"}}, State: tWaiting, Auto: true, At: s.now()}
		os.MkdirAll(s.talkDir(id), 0o700)
		os.WriteFile(filepath.Join(s.talkDir(id), "original-0"), []byte("photo"), 0o600)
		s.sp.mu.Lock()
		s.sp.st.Talks = append(s.sp.st.Talks, tk)
		s.sp.mu.Unlock()
		return tk
	}
	add("m8", "Ottilie Brandvold")
	s.runSteps()
	s.sp.mu.Lock()
	tk := *s.talkByID("m8")
	s.sp.mu.Unlock()
	if !tk.HeadReady || tk.People[0].Name != "Ottilie Maria Brandvold" {
		t.Fatalf("not matched: ready %v name %q note %q shots %v", tk.HeadReady, tk.People[0].Name, tk.Note, tk.Shots)
	}
	if gh.files["sreday/sreday"]["speakers/Ottilie Brandvold.png"] != nil || gh.files["sreday/llmday"]["speakers/Ottilie Brandvold.png"] != nil {
		t.Fatal("a second file was made under the short name")
	}
	if gh.files["sreday/llmday"]["speakers/Ottilie Maria Brandvold.png"] == nil {
		t.Fatal("the other sites did not get the existing headshot")
	}

	// Two possible matches with the same surname: no guess.
	gh.put("sreday/sreday", "speakers/Quentin Alder Pike.png", b.Bytes())
	gh.put("sreday/sreday", "speakers/Quentin Bram Pike.png", b.Bytes())
	s.redoMu.Lock()
	s.redoIdx = headshotIndex{} // read the list again
	s.redoMu.Unlock()
	add("m9", "Quentin Pike")
	s.runSteps()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if n := s.talkByID("m9").People[0].Name; n != "Quentin Pike" {
		t.Fatalf("guessed %q among two candidates", n)
	}
}

// The page's Add button posts a multipart form, as the browser's FormData
// does: the card must start, not stay waiting behind an "ok".
func TestAddButtonPostsMultipart(t *testing.T) {
	s, _, mail, _, _, _ := speakerWorld(t)
	mail.files["att1"] = []byte("original photo bytes")
	mail.msgs = []bridge.SpeakerMessage{{ID: "m7", ThreadID: "th7", Subject: "Confirmed - Cy Placeholder - SREday Testville 2027 Q1", Text: cfpText, At: s.now(),
		Files: []bridge.MailFile{{Name: "Cy Placeholder.jpg", MIME: "image/jpeg", ID: "att1"}}}}
	s.intake(true)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("id", "m7")
	mw.Close()
	rec := do(t, s.Handler(), "POST", "/admin/speakers/add", &body, mw.FormDataContentType(), true)
	var got map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["added"] != 1 {
		t.Fatalf("add answered %d %s, want added 1", rec.Code, rec.Body.String())
	}
}

// One track: the first. More tracks: the one with the fewest named rows,
// the lower number on a tie; a row without a name is nobody's talk. Several
// days: the quietest day first, then its quietest track. Always a talk.
func TestQuietSlot(t *testing.T) {
	header := []string{"YouTube", "status", "name", "track", "", "day"}
	rows := [][]string{{"", "keynote", "", "1", "", "1"}, {"", "talk", "Ada Example", "1", "", "1"}, {"", "talk", "Ben Sample", "1", "", "1"}, {"", "talk", "Cy Placeholder", "2", "", "1"}}
	for tracks, want := range map[int]string{0: "1", 1: "1", 2: "2", 3: "3"} {
		if d, got := quietSlot(header, rows, 1, tracks); got != want || d != "1" {
			t.Errorf("%d tracks: day %s track %s, want 1 %s", tracks, d, got, want)
		}
	}
	if _, got := quietSlot(header, rows[:2], 1, 2); got != "2" {
		t.Errorf("empty second track: %s", got)
	}
	if d, got := quietSlot(header, nil, 2, 2); d != "1" || got != "1" {
		t.Errorf("tie: %s %s", d, got)
	}
	// two days: day 2 is empty, so it takes the speaker, first track
	if d, got := quietSlot(header, rows, 2, 2); d != "2" || got != "1" {
		t.Errorf("two days: %s %s", d, got)
	}
	// day 2 busier than day 1: back to day 1, its quieter track
	more := append(append([][]string{}, rows...), []string{"", "talk", "Di", "1", "", "2"}, []string{"", "talk", "Ed", "1", "", "2"}, []string{"", "talk", "Fay", "2", "", "2"}, []string{"", "talk", "Gus", "2", "", "2"})
	if d, got := quietSlot(header, more, 2, 2); d != "1" || got != "2" {
		t.Errorf("busy day 2: %s %s", d, got)
	}
	if c := talkCells(&talk{People: []person{{Name: "Di Sample"}}}, header, [][]string{{"", "keynote", "X", "1", "", "1"}, {"", "keynote", "Y", "1", "", "1"}}, 1, 1); c["status"] != "talk" {
		t.Errorf("status %q", c["status"])
	}
}

// A waiting card whose headshot is on the sites shows it next to Add: the
// card names the picture, and the page serves the one on the event's own
// site (kept on ship, or read once from GitHub for older cards).
func TestWaitingCardShowsTheReadyHeadshot(t *testing.T) {
	s, gh, _, _, _, _ := speakerWorld(t)
	sre, _ := s.circleOf("sreday")
	old, _ := composeHeadshot(sre, []*fimg{testPerson(700, 1000)})
	var b bytes.Buffer
	png.Encode(&b, old)
	gh.put("sreday/sreday", "speakers/Rosalind Okafor.png", b.Bytes())
	tk := &talk{ID: "r1", EventID: "sreday/2027-testville-q1", EventName: "SREday Testville 2027 Q1", Brand: "sreday",
		People: []person{{Name: "Rosalind Okafor", Photo: "x"}}, State: tWaiting, Auto: true, At: s.now()}
	os.MkdirAll(s.talkDir("r1"), 0o700)
	os.WriteFile(filepath.Join(s.talkDir("r1"), "original-0"), []byte("photo"), 0o600)
	s.sp.mu.Lock()
	s.sp.st.Talks = append(s.sp.st.Talks, tk)
	s.sp.mu.Unlock()
	s.runSteps()

	s.sp.mu.Lock()
	c := s.cardOf(s.talkByID("r1"))
	s.sp.mu.Unlock()
	if c.State != tWaiting || c.Ready != "speakers/pic/r1/ready.png" {
		t.Fatalf("card: state %q ready %q note %q", c.State, c.Ready, c.Note)
	}
	get := func() *httptest.ResponseRecorder {
		return do(t, s.Handler(), "GET", "/speakers/pic/r1/ready.png", nil, "", true)
	}
	if rec := get(); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), b.Bytes()) {
		t.Fatalf("kept headshot: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	// an older card with nothing kept: read once from the site
	os.Remove(filepath.Join(s.talkDir("r1"), readyFile))
	if rec := get(); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), b.Bytes()) {
		t.Fatalf("headshot from GitHub: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	if rec := do(t, s.Handler(), "GET", "/speakers/pic/r1/ready.png", nil, "", false); rec.Code == 200 {
		t.Fatal("served without the admin login")
	}
	// once added, the card no longer offers it
	s.sp.mu.Lock()
	s.talkByID("r1").State = tDone
	c = s.cardOf(s.talkByID("r1"))
	s.sp.mu.Unlock()
	if c.Ready != "" {
		t.Fatal("a done card still shows the ready headshot")
	}
}

// The same person on five cards at once (a second fast track, an agent
// sending five): one headshot job, and every card gets its cut-out.
func TestSamePersonOnManyCardsIsOneHeadshotJob(t *testing.T) {
	s, gh, _, _, _, _ := speakerWorld(t)
	s.sp.mu.Lock()
	for k := 0; k < 5; k++ {
		id := fmt.Sprintf("dup%d", k)
		os.MkdirAll(s.talkDir(id), 0o700)
		os.WriteFile(filepath.Join(s.talkDir(id), "original-0"), []byte("original photo bytes"), 0o600)
		s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: id, Source: "fasttrack", EventID: "sreday/2027-testville-q1", Brand: "sreday",
			Title: fmt.Sprintf("Talk %d", k), People: []person{{Name: "Cy Placeholder"}}, State: tWaiting, NamesDone: true, At: s.now()})
	}
	s.sp.mu.Unlock()
	s.runSteps()
	s.runSteps()

	tok := s.routineToken()
	call := func(method, path string, body any) map[string]any {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	jobs, _ := call("GET", "/api/shots/queue", nil)["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("five cards of one person made %d headshot jobs, want 1", len(jobs))
	}
	s.runSteps() // the others still wait while the one is edited
	if more, _ := call("GET", "/api/shots/queue", nil)["jobs"].([]any); len(more) != 0 {
		t.Fatalf("%d more job(s) handed out while the first is edited", len(more))
	}
	job := jobs[0].(map[string]any)["job"].(string)
	cut := pngBytes(t, testPerson(900, 1100))
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(cut) }))
	defer files.Close()
	picClient = files.Client()
	defer func() { picClient = &http.Client{Timeout: 90 * time.Second} }()
	call("POST", "/api/shots/"+job+"/edit", map[string]any{"urls": []string{files.URL + "/1.png", files.URL + "/2.png"}})
	call("POST", "/api/shots/"+job+"/verdict", map[string]any{"pick": 0, "reasons": "fine"})
	s.runSteps()
	s.runSteps()

	if gh.files["sreday/sreday"]["speakers/Cy Placeholder.png"] == nil {
		t.Fatal("the headshot is not on the site")
	}
	if more, _ := call("GET", "/api/shots/queue", nil)["jobs"].([]any); len(more) != 0 {
		t.Fatalf("%d job(s) after the headshot was made", len(more))
	}
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for k := 0; k < 5; k++ {
		if tk := s.talkByID(fmt.Sprintf("dup%d", k)); tk.State != tWaiting || !tk.HeadReady {
			t.Errorf("card %d: state %s ready %v note %q", k, tk.State, tk.HeadReady, tk.Note)
		}
	}
}

// Two cards of one person that were both queued before this rule: the
// lower one steps back.
func TestTwoQueuedJobsOfOnePersonBecomeOne(t *testing.T) {
	s, _, _, _, _, _ := speakerWorld(t)
	s.sp.mu.Lock()
	for k := 0; k < 2; k++ {
		id := fmt.Sprintf("old%d", k)
		os.MkdirAll(s.talkDir(id), 0o700)
		os.WriteFile(filepath.Join(s.talkDir(id), "original-0"), []byte("original photo bytes"), 0o600)
		s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: id, Source: "fasttrack", EventID: "sreday/2027-testville-q1", Brand: "sreday",
			Title: "Talk", People: []person{{Name: "Cy Placeholder"}}, State: tWaiting, Auto: true, NamesDone: true, At: s.now(),
			Shots: []shotJob{{State: jobQueued, Pick: -1}}})
	}
	s.sp.mu.Unlock()
	s.runSteps()
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if a, b := s.talkByID("old0").Shots[0].State, s.talkByID("old1").Shots[0].State; a != jobQueued || b != "" {
		t.Fatalf("jobs are %q and %q, want one queued and one waiting for it", a, b)
	}
}

// Names go on the card, the sheet and the file name in simple letters.
func TestNamesAreWrittenInSimpleLetters(t *testing.T) {
	for in, want := range map[string]string{
		"Zoë  Łącka-Święch": "Zoe Lacka-Swiech",
		"Jørgen Straße":     "Jorgen Strasse",
		"Åsa O’Neil":        "Asa O'Neil",
		"Imeń Nazwiński":    "Imen Nazwinski",
		"Plain Name":        "Plain Name",
	} {
		if got := plainName(in); got != want {
			t.Errorf("plainName(%q) = %q, want %q", in, got, want)
		}
	}
	_, _, people := parseBody("Name: Zoë Łącka\nEmail: z@example.com\nTalk Title: A talk\n")
	if len(people) != 1 || people[0].Name != "Zoe Lacka" {
		t.Errorf("the fast-track form kept the accents: %+v", people)
	}
}

// A job already handed to the routine steps over to another card's finished
// cut-out of the same person, and a late answer of the routine changes nothing.
func TestJobInTheEditTakesTheOtherCardsCutout(t *testing.T) {
	s, gh, _, _, _, _ := speakerWorld(t)
	cut := pngBytes(t, testPerson(900, 1100))
	s.sp.mu.Lock()
	for k, st := range []string{"picked", jobEditing} {
		id := fmt.Sprintf("two%d", k)
		os.MkdirAll(s.talkDir(id), 0o700)
		os.WriteFile(filepath.Join(s.talkDir(id), "original-0"), []byte("original photo bytes"), 0o600)
		if st == "picked" {
			os.WriteFile(filepath.Join(s.talkDir(id), "raw-0.png"), cut, 0o600)
		}
		s.sp.st.Talks = append(s.sp.st.Talks, &talk{ID: id, Source: "fasttrack", EventID: "sreday/2027-testville-q1", Brand: "sreday",
			Title: "Talk", People: []person{{Name: "Cy Placeholder"}}, State: tWaiting, Auto: true, NamesDone: true, At: s.now(), Updated: s.now(),
			Shots: []shotJob{{State: st, Pick: -1, Fired: s.now()}}})
	}
	s.sp.mu.Unlock()
	s.runSteps()
	s.shotFailed("two1", 0, "late answer")
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	if tk := s.talkByID("two1"); tk.Shots[0].State != "raw" || !tk.HeadReady {
		t.Fatalf("the second card: job %q ready %v note %q", tk.Shots[0].State, tk.HeadReady, tk.Note)
	}
	if gh.files["sreday/sreday"]["speakers/Cy Placeholder.png"] == nil {
		t.Fatal("the headshot is not on the site")
	}
}
