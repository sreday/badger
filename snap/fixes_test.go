package snap

import (
	"encoding/base64"
	"encoding/json"
	"errors"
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

// fakeSite is Snort, as Snap sees it.
type fakeSite struct {
	mu      sync.Mutex
	events  []bridge.LineupEvent
	synced  bool
	syncErr error
	pushes  []string
	asked   []bridge.CoSpeaker // co-speaker cards Snap proposed
	talks   []bridge.TalkChange // talk-change cards Snap proposed
	moves   []bridge.TalkMove   // moves from the waitlist Snap proposed
	moveErr error
	card    string             // where the card stands
}

func (f *fakeSite) ProposeCoSpeaker(c bridge.CoSpeaker) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, c)
	if f.card == "" {
		f.card = "waiting"
	}
	return "amend-1", nil
}
func (f *fakeSite) ProposeMove(c bridge.TalkMove) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, c)
	if f.moveErr != nil {
		return "", f.moveErr
	}
	if f.card == "" {
		f.card = "waiting"
	}
	return "amend-3", nil
}
func (f *fakeSite) ProposeTalk(c bridge.TalkChange) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.talks = append(f.talks, c)
	if f.card == "" {
		f.card = "waiting"
	}
	return "amend-2", nil
}
func (f *fakeSite) ProposalState(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.card
}

func (f *fakeSite) LineupEvents() []bridge.LineupEvent { return f.events }
func (f *fakeSite) LineupSynced(id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.synced, f.syncErr
}
func (f *fakeSite) PushLineup(id string) bridge.LineupPush {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushes = append(f.pushes, id)
	return bridge.LineupPush{Result: "pushed", URL: "https://github.com/x/y/commit/abc"}
}

// fakeSheet is one spreadsheet with tabs, served like the Sheets API.
type fakeSheet struct {
	mu   sync.Mutex
	tabs map[string][][]string
	gids map[int64]string
}

func (f *fakeSheet) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p, _ := url.PathUnescape(r.URL.EscapedPath())
		switch {
		case r.Method == http.MethodGet && p == "/sheet1":
			type props struct {
				SheetID int64  `json:"sheetId"`
				Title   string `json:"title"`
			}
			var out struct {
				Sheets []struct {
					Properties props `json:"properties"`
				} `json:"sheets"`
			}
			for gid, title := range f.gids {
				out.Sheets = append(out.Sheets, struct {
					Properties props `json:"properties"`
				}{props{gid, title}})
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/sheet1/values/"):
			tab := strings.Trim(strings.TrimPrefix(p, "/sheet1/values/"), "'")
			json.NewEncoder(w).Encode(map[string]any{"values": f.tabs[tab]})
		case r.Method == http.MethodPut && strings.HasPrefix(p, "/sheet1/values/"):
			rng := strings.TrimPrefix(p, "/sheet1/values/")
			tab, a1, _ := strings.Cut(rng, "!")
			tab = strings.Trim(tab, "'")
			var in struct {
				Values [][]string `json:"values"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			col := int(a1[0] - 'A')
			row := 0
			for _, c := range a1[1:] {
				row = row*10 + int(c-'0')
			}
			if r.URL.Query().Get("valueInputOption") != "RAW" {
				t.Errorf("a cell must be written RAW")
			}
			for len(f.tabs[tab][row-1]) <= col {
				f.tabs[tab][row-1] = append(f.tabs[tab][row-1], "")
			}
			f.tabs[tab][row-1][col] = in.Values[0][0]
			w.Write([]byte("{}"))
		case r.Method == http.MethodPost && p == "/sheet1:batchUpdate":
			var in struct {
				Requests []struct {
					DeleteDimension struct {
						Range struct {
							SheetID    int64 `json:"sheetId"`
							StartIndex int   `json:"startIndex"`
						} `json:"range"`
					} `json:"deleteDimension"`
				} `json:"requests"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			rg := in.Requests[0].DeleteDimension.Range
			tab := f.gids[rg.SheetID]
			f.tabs[tab] = append(f.tabs[tab][:rg.StartIndex], f.tabs[tab][rg.StartIndex+1:]...)
			w.Write([]byte("{}"))
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
}

// fakeMail is Gmail for one thread: its headers, and what Snap wrote.
type fakeMail struct {
	mu    sync.Mutex
	from  string
	sent  []string // decoded mails
	read   []string
	unread []string // messages put back to unread
	seen   bool     // the asker's mail was read by someone
	extra  bool     // someone wrote again
}

func (f *fakeMail) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/threads/"):
			msg := func(id, from, mid string, labels ...string) map[string]any {
				return map[string]any{"id": id, "labelIds": labels, "payload": map[string]any{"headers": []map[string]string{
					{"name": "From", "value": from}, {"name": "Subject", "value": "My talk"}, {"name": "Message-ID", "value": mid}}}}
			}
			first := []string{"INBOX", "UNREAD"}
			if f.seen {
				first = first[:1]
			}
			msgs := []map[string]any{msg("m1", f.from, "<ask1@mail>", first...), msg("m2", "mark@sreday.com", "<own@mail>", "SENT")}
			if f.extra {
				msgs = append(msgs, msg("m3", f.from, "<ask2@mail>", "INBOX"))
			}
			json.NewEncoder(w).Encode(map[string]any{"id": "th1", "historyId": "5", "messages": msgs})
		case r.Method == http.MethodPost && r.URL.Path == "/messages/send":
			var in struct {
				Raw      string `json:"raw"`
				ThreadID string `json:"threadId"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			raw, _ := base64.URLEncoding.DecodeString(in.Raw)
			f.sent = append(f.sent, in.ThreadID+"\n"+string(raw))
			w.Write([]byte("{}"))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/messages/") && strings.HasSuffix(r.URL.Path, "/modify"):
			f.unread = append(f.unread, r.URL.Path)
			f.seen = false
			w.Write([]byte("{}"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/modify"):
			f.read = append(f.read, r.URL.Path)
			w.Write([]byte("{}"))
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
}

type fixRig struct {
	s     *Server
	site  *fakeSite
	sheet *fakeSheet
	mail  *fakeMail
}

func newFixRig(t *testing.T, from string) *fixRig {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	s := newTestServer(t, now)
	r := &fixRig{s: s, site: &fakeSite{synced: true, events: []bridge.LineupEvent{
		{ID: "conf42/topic2026", Brand: "conf42", Name: "Conf42 Topic 2026", Day: "2026-12-03", Tab: "TOPIC_2026", Upcoming: true},
		{ID: "sreday/2026-london-q4", Brand: "sreday", Name: "SREday London 2026 Q4", Day: "2026-12-10", City: "London", Year: 2026, Quarter: 4, Upcoming: true},
		{ID: "conf42/old2026", Brand: "conf42", Name: "Conf42 Old 2026", Day: "2026-10-01", Tab: "OLD_2026"},
	}}, mail: &fakeMail{from: from}}
	r.sheet = &fakeSheet{gids: map[int64]string{11: "TOPIC_2026", 12: "London 2026 Q4", 13: "OLD_2026"}, tabs: map[string][][]string{
		"TOPIC_2026": {
			{"Featured", "Track", "Name1", "JobTitle1", "Company1", "Name2", "JobTitle2", "Company2", "Title", "Abstract", "Email"},
			{"", "ops", "Ann Lee", "Engineer", "Oldco", "", "", "", "Pagers", "About pagers", "ann.private@mail.test"},
			{"", "ops", "Bo Rivers", "CTO", "Duo", "Cy Stone", "Dev", "Duo", "Pairs", "About pairs", ""},
		},
		"London 2026 Q4": {
			{"YouTube", "status", "name", "track", "email", "day", "organization", "title", "abstract", "bio"},
			{"", "talk", "Dee Marsh", "", "", "1", "Smallco", "Queues", "About queues", "Old bio"},
		},
		"OLD_2026": {{"Name1", "Name2", "Title"}, {"Ann Lee", "", "Old talk"}},
	}}
	sh, gm := r.sheet.server(t), r.mail.server()
	t.Cleanup(sh.Close)
	t.Cleanup(gm.Close)
	tok := func() (string, error) { return "tok", nil }
	s.sheets = NewSheets(tok)
	s.sheets.API = sh.URL
	s.gmail = NewGmail(tok)
	s.gmail.API, s.gmail.Gap = gm.URL, 0
	s.google.tok = googleToken{RefreshToken: "r", Email: "mark@sreday.com", Scope: "openid " + scopeModify + " " + scopeSheets}
	os.WriteFile(filepath.Join(s.dir, "sheets.json"), []byte(`{"conf42":"sheet1","sreday":"sheet1"}`), 0o600)
	s.SetLineups(r.site)
	s.store.Update("th1", func(x *Thread) { *x = flagged("th1", "speakers", "medium", now) })
	return r
}

func (r *fixRig) log() []FixEntry {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return append([]FixEntry(nil), r.s.fixes.Log...)
}

func TestFixEditPushesReactsAndCloses(t *testing.T) {
	r := newFixRig(t, "Ann Lee <other@mail.test>")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{
		{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "job_title", Value: "Director"},
		{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"},
	}})
	row := r.sheet.tabs["TOPIC_2026"][1]
	if row[3] != "Director" || row[4] != "Newco" {
		t.Fatalf("the sheet row is %v", row)
	}
	if len(r.site.pushes) != 1 || r.site.pushes[0] != "conf42/topic2026" {
		t.Fatalf("pushes: %v", r.site.pushes)
	}
	l := r.log()
	if len(l) != 2 || l[0].Before != "Engineer" || l[1].Before != "Oldco" || !l[0].complete() || !l[1].Reacted || !l[1].Read {
		t.Fatalf("log: %+v", l)
	}
	if len(r.mail.sent) != 1 || len(r.mail.read) != 1 {
		t.Fatalf("sent %d, read %d", len(r.mail.sent), len(r.mail.read))
	}
	m := r.mail.sent[0]
	for _, want := range []string{"th1\n", "In-Reply-To: <ask1@mail>", "text/vnd.google.email-reaction+json", `"emoji":"=F0=9F=92=99"`, "To: <other@mail.test>"} {
		if !strings.Contains(m, want) {
			t.Errorf("the reaction mail lacks %q:\n%s", want, m)
		}
	}
	if th, _ := r.s.store.Get("th1"); !th.Done {
		t.Error("the card should be closed")
	}
	// Claude reads the thread again (the heart moved it): nothing is redone.
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"}}})
	if len(r.log()) != 2 || len(r.mail.sent) != 1 || len(r.site.pushes) != 1 {
		t.Fatalf("a second read redid something: %d lines, %d mails, %d pushes", len(r.log()), len(r.mail.sent), len(r.site.pushes))
	}
	page := call(t, r.s.Handler(), "GET", "/", "pw", "").Body.String()
	for _, want := range []string{"Fixed by Snap", "Conf42 Topic 2026: Ann Lee, company", "<s>Oldco</s> &rarr; Newco", "website updated"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	rows := r.s.fixRows()
	if len(rows) != 2 || rows[0].State != "done" || !strings.Contains(rows[0].Steps, "website updated") {
		t.Fatalf("menu rows: %+v", rows)
	}
}

// A speaker asks to bring a colleague: Snap changes nothing itself. A card
// waits in Snort; the heart goes out once that card is done.
func TestCoSpeakerIsProposedInSnortThenAnswered(t *testing.T) {
	r := newFixRig(t, "Dee Marsh <dee@mail.test>")
	ask := FixAsk{Kind: "cospeaker", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Name: "Eli  Novak",
		LinkedIn: "https://www.linkedin.com/in/eli-novak-1", Email: "eli@mail.test", Company: "Smallco"}
	before := strings.Join(r.sheet.tabs["London 2026 Q4"][1], "|")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if got := strings.Join(r.sheet.tabs["London 2026 Q4"][1], "|"); got != before {
		t.Fatalf("Snap must not touch the row: %s", got)
	}
	if len(r.site.asked) != 1 || r.site.asked[0].Name != "Eli Novak" || r.site.asked[0].Speaker != "Dee Marsh" || r.site.asked[0].Thread != "th1" {
		t.Fatalf("handed to Snort: %+v", r.site.asked)
	}
	l := r.log()
	if len(l) != 1 || l[0].Sheet != "proposed" || l[0].Ref != "amend-1" || len(r.site.pushes) != 0 || len(r.mail.sent) != 0 {
		t.Fatalf("log %+v, pushes %v, sent %d", l, r.site.pushes, len(r.mail.sent))
	}
	if data, _ := json.Marshal(l); strings.Contains(string(data), "eli@mail.test") {
		t.Error("the new speaker's address must not be kept in Snap's log")
	}
	if rows := r.s.fixRows(); len(rows) != 1 || rows[0].State != "waiting" || !strings.Contains(rows[0].Steps, "waiting for your click") {
		t.Fatalf("menu rows: %+v", rows)
	}
	// Claude reads the thread again: still one line, one card.
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if len(r.log()) != 1 || len(r.site.asked) != 1 {
		t.Fatalf("a second read proposed again: %d lines, %d cards", len(r.log()), len(r.site.asked))
	}
	// Still waiting: nothing is sent.
	r.s.retryFixes()
	if len(r.mail.sent) != 0 {
		t.Fatal("no heart while the card waits")
	}
	// The card was clicked and ran through in Snort.
	r.site.mu.Lock()
	r.site.card = "done"
	r.site.mu.Unlock()
	r.s.retryFixes()
	l = r.log()
	if !l[0].complete() || !l[0].Reacted || len(r.mail.sent) != 1 || len(r.mail.read) != 1 {
		t.Fatalf("after the click: log %+v, sent %d, read %d", l, len(r.mail.sent), len(r.mail.read))
	}
	if th, _ := r.s.store.Get("th1"); !th.Done {
		t.Error("the card should be closed")
	}
}

// A speaker asks to present another talk: Snap changes nothing itself. A
// card waits in Snort; the heart goes out once that card is done.
func TestNewTalkIsProposedInSnortThenAnswered(t *testing.T) {
	r := newFixRig(t, "Dee Marsh <dee@mail.test>")
	ask := FixAsk{Kind: "talk", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Title: "A  Whole New Talk",
		Abstract: "What we learned.\nAnd what we would do again."}
	before := strings.Join(r.sheet.tabs["London 2026 Q4"][1], "|")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if got := strings.Join(r.sheet.tabs["London 2026 Q4"][1], "|"); got != before {
		t.Fatalf("Snap must not touch the row: %s", got)
	}
	if len(r.site.talks) != 1 || r.site.talks[0].Title != "A Whole New Talk" || r.site.talks[0].Speaker != "Dee Marsh" ||
		r.site.talks[0].Thread != "th1" || !strings.Contains(r.site.talks[0].Abstract, "would do again") {
		t.Fatalf("handed to Snort: %+v", r.site.talks)
	}
	l := r.log()
	if len(l) != 1 || l[0].Sheet != "proposed" || l[0].Ref != "amend-2" || l[0].Before == "" || len(r.site.pushes) != 0 || len(r.mail.sent) != 0 {
		t.Fatalf("log %+v, pushes %v, sent %d", l, r.site.pushes, len(r.mail.sent))
	}
	if rows := r.s.fixRows(); len(rows) != 1 || rows[0].State != "waiting" || !strings.Contains(rows[0].Title, "new talk") || !strings.Contains(rows[0].Steps, "waiting for your click") {
		t.Fatalf("menu rows: %+v", rows)
	}
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if len(r.log()) != 1 || len(r.site.talks) != 1 {
		t.Fatalf("a second read proposed again: %d lines, %d cards", len(r.log()), len(r.site.talks))
	}
	r.s.retryFixes()
	if len(r.mail.sent) != 0 {
		t.Fatal("no heart while the card waits")
	}
	r.site.mu.Lock()
	r.site.card = "done"
	r.site.mu.Unlock()
	r.s.retryFixes()
	l = r.log()
	if !l[0].complete() || !l[0].Reacted || len(r.mail.sent) != 1 || len(r.mail.read) != 1 {
		t.Fatalf("after the click: log %+v, sent %d, read %d", l, len(r.mail.sent), len(r.mail.read))
	}
	if rows := r.s.fixRows(); !strings.Contains(rows[0].Steps, "changed in Snort") {
		t.Fatalf("menu rows: %+v", rows)
	}
}

func TestNewTalkRefused(t *testing.T) {
	for name, a := range map[string]FixAsk{
		"no title":    {Kind: "talk", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Abstract: "Only an abstract."},
		"online":      {Kind: "talk", Event: "conf42/topic2026", Speaker: "Ann Lee", Title: "Another Talk"},
		"an address":  {Kind: "talk", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Title: "Another Talk", Abstract: "Write to dee@mail.test for the slides."},
		"not on file": {Kind: "talk", Event: "sreday/2026-london-q4", Speaker: "Nobody Here", Title: "Another Talk"},
	} {
		r := newFixRig(t, "Dee Marsh <dee@mail.test>")
		r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{a}})
		if l := r.log(); len(l) != 1 || l[0].Sheet != "failed" || len(r.site.talks) != 0 {
			t.Errorf("%s: log %+v, cards %d", name, l, len(r.site.talks))
		}
	}
	// Somebody else asks for the speaker's talk to change: not Snap's to prepare.
	r := newFixRig(t, "Someone Else <else@other.test>")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "talk", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Title: "Another Talk"}}})
	if l := r.log(); len(l) != 1 || l[0].Sheet != "failed" || len(r.site.talks) != 0 {
		t.Errorf("a stranger's ask: log %+v, cards %d", l, len(r.site.talks))
	}
}

func TestCoSpeakerSetAsideOrRefused(t *testing.T) {
	r := newFixRig(t, "Dee Marsh <dee@mail.test>")
	ask := FixAsk{Kind: "cospeaker", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Name: "Eli Novak"}
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	r.site.mu.Lock()
	r.site.card = "skipped"
	r.site.mu.Unlock()
	r.s.retryFixes()
	if l := r.log(); l[0].Sheet != "failed" || !strings.Contains(l[0].Note, "Set aside") || len(r.mail.sent) != 0 {
		t.Fatalf("set aside: %+v, sent %d", l, len(r.mail.sent))
	}
	for name, a := range map[string]FixAsk{
		"one word":    {Kind: "cospeaker", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Name: "Eli"},
		"online":      {Kind: "cospeaker", Event: "conf42/topic2026", Speaker: "Ann Lee", Name: "Eli Novak"},
		"not a link":  {Kind: "cospeaker", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Name: "Eli Novak", LinkedIn: "eli on linkedin"},
		"not on file": {Kind: "cospeaker", Event: "sreday/2026-london-q4", Speaker: "Nobody Here", Name: "Eli Novak"},
	} {
		r := newFixRig(t, "Dee Marsh <dee@mail.test>")
		r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{a}})
		if l := r.log(); len(l) != 1 || l[0].Sheet != "failed" || len(r.site.asked) != 0 {
			t.Errorf("%s: log %+v, cards %d", name, l, len(r.site.asked))
		}
	}
	// Somebody else asks to join a speaker's talk: not for Snap.
	r = newFixRig(t, "Stranger <x@other.test>")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{ask}})
	if l := r.log(); l[0].Sheet != "failed" || len(r.site.asked) != 0 {
		t.Fatalf("a stranger's ask: %+v", l)
	}
}

func TestFixWaitsWhenTheSheetHasOtherChanges(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	r.site.synced = false
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "title", Value: "Better pagers"}}})
	if r.sheet.tabs["TOPIC_2026"][1][8] != "Better pagers" {
		t.Fatal("the sheet should be fixed")
	}
	l := r.log()
	if len(r.site.pushes) != 0 || len(r.mail.sent) != 0 || l[0].Site != "waiting" || !strings.Contains(l[0].Note, "Snort") {
		t.Fatalf("it must wait: pushes %v, sent %d, log %+v", r.site.pushes, len(r.mail.sent), l)
	}
	if th, _ := r.s.store.Get("th1"); th.Done {
		t.Error("the card must stay while the website waits")
	}
	// Someone pushes the tab in Snort; the next sync finishes the job.
	r.site.mu.Lock()
	r.site.synced = true
	r.site.mu.Unlock()
	r.s.retryFixes()
	l = r.log()
	if len(r.mail.sent) != 1 || !l[0].Reacted || l[0].Site != "same" {
		t.Fatalf("after the push: sent %d, log %+v", len(r.mail.sent), l)
	}
}

func TestFixNoThumbsUpWhenTheMailAsksForMore(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	r.s.runFixes(fixJob{thread: "th1", all: false, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"}}})
	if l := r.log(); !l[0].complete() || l[0].Reacted || len(r.mail.sent) != 0 || len(r.mail.read) != 0 {
		t.Fatalf("log %+v, sent %d", l, len(r.mail.sent))
	}
	if th, _ := r.s.store.Get("th1"); th.Done {
		t.Error("the card is still Mark's")
	}
}

func TestFixRefusals(t *testing.T) {
	cases := []struct {
		name, from string
		ask        FixAsk
		want       string
	}{
		{"a stranger", "Someone Else <x@other.test>", FixAsk{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Evil"}, "could not tell"},
		{"an email as value", "Ann Lee <ann@mail.test>", FixAsk{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "write to me@x.test"}, "email address"},
		{"a field Snap leaves alone", "Ann Lee <ann@mail.test>", FixAsk{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "name", Value: "Anne Lee"}, "does not change this field"},
		{"no bio on Conf42", "Ann Lee <ann@mail.test>", FixAsk{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "bio", Value: "A bio"}, "no such field"},
		{"an unknown speaker", "Zed Nobody <zed@mail.test>", FixAsk{Kind: "edit", Event: "conf42/topic2026", Speaker: "Zed Nobody", Field: "company", Value: "X"}, "not on the event's tab"},
		{"an unknown event", "Ann Lee <ann@mail.test>", FixAsk{Kind: "edit", Event: "conf42/nope", Speaker: "Ann Lee", Field: "company", Value: "X"}, "does not know this event"},
		{"a duo removal", "Bo Rivers <bo@mail.test>", FixAsk{Kind: "remove", Event: "conf42/topic2026", Speaker: "Bo Rivers"}, "two speakers"},
		{"a past event removal", "Ann Lee <ann@mail.test>", FixAsk{Kind: "remove", Event: "conf42/old2026", Speaker: "Ann Lee"}, "is over"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newFixRig(t, c.from)
			before, _ := json.Marshal(r.sheet.tabs)
			r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{c.ask}})
			after, _ := json.Marshal(r.sheet.tabs)
			l := r.log()
			if string(before) != string(after) || len(l) != 1 || l[0].Sheet != "failed" || !strings.Contains(l[0].Note, c.want) {
				t.Fatalf("log %+v, sheet changed: %v", l, string(before) != string(after))
			}
			if len(r.mail.sent) != 0 || len(r.site.pushes) != 0 {
				t.Fatal("nothing may go out")
			}
			if rows := r.s.fixRows(); rows[0].State != "failed" {
				t.Fatalf("menu: %+v", rows)
			}
		})
	}
}

func TestFixRemoveAndInPersonEdit(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann.private@mail.test>") // the address on her row
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "remove", Event: "conf42/topic2026", Speaker: "Ann Lee"}}})
	if tab := r.sheet.tabs["TOPIC_2026"]; len(tab) != 2 || tab[1][2] != "Bo Rivers" {
		t.Fatalf("the row should be gone: %v", tab)
	}
	if l := r.log(); l[0].Before != "Pagers" || !l[0].Reacted {
		t.Fatalf("log %+v", l)
	}

	r = newFixRig(t, "Team <someone@sreday.com>")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{
		{Kind: "edit", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Field: "company", Value: "Bigco"},
		{Kind: "edit", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Field: "bio", Value: "New bio\nin two lines"},
		{Kind: "edit", Event: "sreday/2026-london-q4", Speaker: "Dee Marsh", Field: "job_title", Value: "Boss"},
	}})
	row := r.sheet.tabs["London 2026 Q4"][1]
	if row[6] != "Bigco" || row[9] != "New bio\nin two lines" {
		t.Fatalf("row %v", row)
	}
	l := r.log()
	if len(l) != 3 || l[2].Sheet != "failed" || len(r.mail.sent) != 0 {
		t.Fatalf("one of three can't be done, so no heart: %+v", l)
	}
}

func TestFixNothingWhenTheyWroteAgain(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	r.site.syncErr = errors.New("GitHub is down")
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"}}})
	r.site.mu.Lock()
	r.site.syncErr = nil
	r.site.mu.Unlock()
	r.mail.mu.Lock()
	r.mail.extra = true
	r.mail.mu.Unlock()
	r.s.retryFixes()
	if len(r.mail.sent) != 0 {
		t.Fatal("a heart on a message Claude has not read")
	}
}

func TestFixOffAndPrompt(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	b := r.s.fixBlock()
	if !strings.Contains(b, "conf42/topic2026 = Conf42 Topic 2026") || !strings.Contains(b, "fixes_cover_all") {
		t.Fatalf("instructions: %s", b)
	}
	call(t, r.s.Handler(), "POST", "/admin/fixes", "pw", "on=0")
	if r.s.CanFix() || r.s.fixBlock() != "" {
		t.Fatal("paused: no fixes, and Claude is not asked for any")
	}
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"}}})
	if len(r.log()) != 0 {
		t.Fatal("paused means nothing happens")
	}
	call(t, r.s.Handler(), "POST", "/admin/fixes", "pw", "on=1")
	r.s.google.tok.Scope = "openid"
	if r.s.CanFix() || !strings.Contains(r.s.fixNeed(), "Reconnect Google") {
		t.Fatal("without the new permissions Snap asks for a reconnect")
	}
}

func TestFindTab(t *testing.T) {
	tabs := []SheetTab{{Title: "London 2026 Q4", GID: 1}, {Title: "London 2026 Q2", GID: 2}, {Title: "SF 2026 Q4", GID: 3}, {Title: "Copy of NYC 2026 Q4", GID: 4}, {Title: "NYC 2026 Q4", GID: 5}}
	ev := bridge.LineupEvent{Brand: "sreday", City: "London", Year: 2026, Quarter: 4}
	if tab, err := findTab(tabs, ev); err != nil || tab.GID != 1 {
		t.Fatalf("London: %v %v", tab, err)
	}
	ev.City = "San Francisco"
	if tab, err := findTab(tabs, ev); err != nil || tab.GID != 3 {
		t.Fatalf("SF: %v %v", tab, err)
	}
	ev.City = "New York"
	if _, err := findTab(tabs, ev); err == nil {
		t.Fatal("two tabs fit: refuse")
	}
	ev.City = "Paris"
	if _, err := findTab(tabs, ev); err == nil {
		t.Fatal("no tab: refuse")
	}
}

func TestGmailPillGlowsWhenAReconnectIsNeeded(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	r.s.google.ClientID, r.s.google.ClientSecret = "id", "secret"
	page := func() string { return call(t, r.s.Handler(), "GET", "/", "pw", "").Body.String() }
	if strings.Contains(page(), `class="pillbtn needs"`) {
		t.Fatal("all is allowed: no glow")
	}
	r.s.google.tok.Scope = "openid"
	if p := page(); !strings.Contains(p, `class="pillbtn needs"`) || !strings.Contains(p, "tick every box") {
		t.Fatal("permissions are missing: the Gmail pill glows and says what to do")
	}
	r.s.google.tok = googleToken{}
	if !strings.Contains(page(), `class="pillbtn needs"`) {
		t.Fatal("not connected: the Gmail pill glows")
	}
}

func TestBrandHeart(t *testing.T) {
	for id, want := range map[string]string{"sreday/2026-london-q4": "\U0001F49C", "llmday/2026-hamburg-q4": "\U0001F49A", "platformday/2026-sf-q4": "\U0001F9E1", "conf42/topic2026": "\U0001F499"} {
		if got := brandHeart(id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

// A mail Snap could not settle goes back to unread if it was read meanwhile;
// one it did settle is left read.
func TestFixUnsettledMailStaysUnread(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	r.site.synced = false
	r.mail.seen = true // Mark opened it before Snap got to it
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"}}})
	if len(r.mail.unread) != 1 || r.mail.unread[0] != "/messages/m1/modify" {
		t.Fatalf("the website waits: back to unread, got %v", r.mail.unread)
	}
	r.s.retryFixes() // still waiting, still unread: nothing to do
	if len(r.mail.unread) != 1 {
		t.Fatalf("an unread mail is left alone: %v", r.mail.unread)
	}
	r.mail.mu.Lock()
	r.mail.seen = true // read again while it waits
	r.mail.mu.Unlock()
	r.s.retryFixes()
	if len(r.mail.unread) != 2 {
		t.Fatalf("read while waiting: unread again, got %v", r.mail.unread)
	}
	r.site.mu.Lock()
	r.site.synced = true
	r.site.mu.Unlock()
	r.mail.mu.Lock()
	r.mail.seen = true
	r.mail.mu.Unlock()
	r.s.retryFixes()
	if len(r.mail.sent) != 1 || len(r.mail.read) != 1 || len(r.mail.unread) != 2 {
		t.Fatalf("settled: heart, read, and no more unread: sent %d read %d unread %d", len(r.mail.sent), len(r.mail.read), len(r.mail.unread))
	}

	// A fix that failed, or a mail that asks for more: the same.
	r = newFixRig(t, "Someone Else <x@other.test>")
	r.mail.seen = true
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Evil"}}})
	if len(r.mail.unread) != 1 {
		t.Fatalf("a failed fix: back to unread, got %v", r.mail.unread)
	}
}

// Sponsors are Mark's: nothing happens by itself in a sponsor thread.
func TestFixNothingInASponsorThread(t *testing.T) {
	r := newFixRig(t, "Ann Lee <ann@mail.test>")
	r.s.store.Update("th1", func(x *Thread) { x.Category = "sponsors" })
	before, _ := json.Marshal(r.sheet.tabs)
	r.s.runFixes(fixJob{thread: "th1", all: true, asks: []FixAsk{{Kind: "edit", Event: "conf42/topic2026", Speaker: "Ann Lee", Field: "company", Value: "Newco"}}})
	after, _ := json.Marshal(r.sheet.tabs)
	l := r.log()
	if string(before) != string(after) || len(l) != 1 || l[0].Sheet != "failed" || !strings.Contains(l[0].Note, "sponsor thread") {
		t.Fatalf("log %+v", l)
	}
	if len(r.mail.sent) != 0 || len(r.site.pushes) != 0 {
		t.Fatal("nothing may go out")
	}
	if !strings.Contains(r.s.fixBlock(), "Speakers only") {
		t.Fatal("the instructions must say speakers only")
	}
}
