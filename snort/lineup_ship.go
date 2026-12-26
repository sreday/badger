package snort

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sreday/badger/bridge"
)

// Confirm and push: the ticked talks go into tracks and into the event's
// tab of the Conf42 sheet; a separate click puts the lineup and the ticked
// headshots on conf42.com and accepts the talks on cfp.ninja. Both can be
// done again at any time: only what changed is touched, and only talks that
// were never accepted are accepted. Snort does neither by itself.

// header42 is for a series with no earlier lineup.
var header42 = []string{"Featured", "Track", "Name1", "JobTitle1", "Company1", "Name2", "JobTitle2", "Company2", "Title", "Abstract",
	"LinkedIn1", "Twitter1", "LinkedIn2", "Twitter2", "Slides", "Picture", "YouTube", "Keywords", "Duration"}

func (t *lineupTalk) title() string {
	if t.NewTitle != "" {
		return t.NewTitle
	}
	return t.Title
}

var tabYear = regexp.MustCompile(`^([A-Z0-9]+)_(20\d\d)$`)

// seriesHeader: the columns of the newest lineup of the same series.
// Without GitHub's answer there is none: a guess would shift the columns.
func (s *Server) seriesHeader(ev Event) ([]string, error) {
	m := tabYear.FindStringSubmatch(ev.Tab)
	if m == nil {
		return header42, nil
	}
	y, _ := strconv.Atoi(m[2])
	for back := 0; back < 4; back++ {
		cur, err := s.gh.raw(ev.Repo, fmt.Sprintf("_db/%s_%d.csv", m[1], y-back))
		if err != nil && !errors.Is(err, errNotFound) {
			return nil, errors.New("GitHub did not answer, try again in a minute.")
		}
		if err == nil {
			if h, _, err := parseCSV(cur); err == nil && colIndex(h, "Name1") >= 0 && colIndex(h, "Picture") >= 0 {
				return h, nil
			}
		}
	}
	return header42, nil
}

// noContacts takes an address or a phone number out of what a speaker
// wrote: neither may reach the sheet's public columns or the website.
func noContacts(s string) string {
	return strings.TrimSpace(phoneRe.ReplaceAllString(emailRe.ReplaceAllString(s, ""), ""))
}

// shortRole: the first part of a job title or company somebody wrote a
// line about.
func shortRole(s string) string {
	for _, cut := range []string{"|", " - ", " – ", " — ", ";", "\n"} {
		s, _, _ = strings.Cut(s, cut)
	}
	return noContacts(s)
}

func headName(t *lineupTalk, suffix string) string {
	n := t.People[0].Name
	if len(t.People) > 1 {
		n += " & " + t.People[1].Name
	}
	return n + "_" + suffix + ".png"
}

func cells42(t *lineupTalk, suffix string) map[string]string {
	c := map[string]string{"featured": "No", "track": t.Track, "title": noContacts(t.title()), "abstract": noContacts(t.Abstract),
		"keywords": strings.Join(t.Keywords, ","), "picture": headName(t, suffix)}
	if t.Keynote {
		c["featured"], c["track"] = "Yes", ""
	}
	var mails []string
	for i, p := range t.People[:min(2, len(t.People))] {
		k := strconv.Itoa(i + 1)
		c["name"+k], c["jobtitle"+k], c["company"+k], c["linkedin"+k] = p.Name, shortRole(p.JobTitle), shortRole(p.Company), noContacts(p.LinkedIn)
		if p.Email != "" {
			mails = append(mails, p.Email)
		}
	}
	c["email"] = strings.Join(mails, " ; ")
	return c
}

// ticked: the ticked talks in the order of the programme: keynotes, then
// the tracks, the one with the best talk first.
func (l *lineup) ticked() []listed {
	list, _ := l.clean()
	var out []listed
	best := map[string]int{}
	for _, t := range list {
		if t.Picked {
			out = append(out, t)
			best[t.Track] = max(best[t.Track], t.Score)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Keynote != b.Keynote {
			return a.Keynote
		}
		if a.Track != b.Track && !a.Keynote {
			if best[a.Track] != best[b.Track] {
				return best[a.Track] > best[b.Track]
			}
			return a.Track < b.Track
		}
		return a.Score > b.Score
	})
	return out
}

// giveTracks: the first time every ticked talk is sorted into tracks; later
// only the talks without one, into the tracks there are.
func (l *lineup) giveTracks() {
	var need, all []*lineupTalk
	size, byHand := map[string]int{}, false
	for _, t := range l.ticked() {
		if t.Keynote {
			t.Track = ""
			continue
		}
		all = append(all, t.lineupTalk)
		if t.Track == "" {
			need = append(need, t.lineupTalk)
		} else {
			size[t.Track]++
			byHand = byHand || t.TrackSet
		}
	}
	room := 0
	for _, n := range size {
		room += max(0, trackMax-n)
	}
	// A few confirmed as a trial, many ticked after it: sorted anew, as long
	// as nothing went out and nobody set a track.
	if len(size) == 0 || len(need) > room && l.Pushed.IsZero() && !byHand {
		for i, name := range proposeTracks(all) {
			all[i].Track = name
		}
		return
	}
	if over := len(need) - room; over >= trackMin { // the tracks there are stay; the rest gets tracks of its own
		rest := need[len(need)-over:]
		need = need[:len(need)-over]
		for i, name := range proposeTracks(rest) {
			for size[name] > 0 {
				name += "2"
			}
			rest[i].Track = name
		}
	}
	for _, t := range need {
		fit, to, top := fits(t), "", -1.0
		var names []string
		for name := range size {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			f := 0.0
			for i, th := range themes {
				if th.name == name {
					f = fit[i]
				}
			}
			if size[name] >= trackMax {
				f -= 100 // only when every track is full
			}
			f -= float64(size[name]) / 100
			if to == "" || f > top {
				to, top = name, f
			}
		}
		t.Track = to
		size[to]++
	}
}

// changes: what the sheet does not have yet.
func (l *lineup) changes(suffix string) (rows []bridge.TalkRow, want map[string]map[string]string) {
	want = map[string]map[string]string{}
	for _, t := range l.ticked() {
		c := cells42(t.lineupTalk, suffix)
		want[t.Key] = c
		had := l.Written[t.Key]
		if had == nil {
			rows = append(rows, bridge.TalkRow{Cells: c})
			continue
		}
		r := bridge.TalkRow{Name: had["name1"], Title: had["title"], Cells: c, Was: had}
		for k, v := range c {
			if had[k] != v {
				r.Changed = append(r.Changed, k)
			}
		}
		sort.Strings(r.Changed)
		if len(r.Changed) > 0 {
			rows = append(rows, r)
		}
	}
	var gone []string
	names := map[string]bool{}
	for _, c := range want {
		names[c["name1"]] = true
	}
	for k := range l.Written {
		if want[k] == nil {
			gone = append(gone, k)
		}
	}
	sort.Strings(gone)
	// The rows that go come first: a talk sent in twice, the tick moved from
	// one to the other, has the same name and title in both.
	var first []bridge.TalkRow
	for _, k := range gone {
		n := l.Written[k]["name1"]
		first = append(first, bridge.TalkRow{Name: n, Title: l.Written[k]["title"], Gone: true, Alone: !names[n]})
	}
	return append(first, rows...), want
}

// busyLineup lets one confirm or push of an event run at a time.
func (s *Server) busyLineup(id string) bool {
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	if s.lu.busy[id] || s.lu.m[id] == nil {
		return false
	}
	if s.lu.busy == nil {
		s.lu.busy = map[string]bool{}
	}
	s.lu.busy[id] = true
	return true
}

func (s *Server) freeLineup(id string) {
	s.lu.mu.Lock()
	delete(s.lu.busy, id)
	s.lu.mu.Unlock()
}

var errBusy = errors.New("Snort is still working on the last click, or the event is gone. Load the page again in a minute.")

// confirmLineup sorts the ticked talks into tracks and brings the sheet in
// line. It answers how many talks the lineup has.
func (s *Server) confirmLineup(id string) (int, error) {
	ev, ok := s.event(id)
	if !ok || !s.busyLineup(id) {
		return 0, errBusy
	}
	defer s.freeLineup(id)
	tab, ok := s.sp.sheet.(bridge.LineupTab)
	if !ok {
		return 0, errors.New("Snort can't write to the sheets right now.")
	}
	if ev.Suffix == "" {
		return 0, errors.New("This event has no headshot name ending yet, ask Claude.")
	}
	header, err := s.seriesHeader(ev)
	if err != nil {
		return 0, err
	}
	n := colIndex(header, "Name1")
	withMail := append(append(append([]string(nil), header[:n+1]...), ""), header[n+1:]...)

	s.lu.mu.Lock()
	l := s.lu.m[id]
	picked := l.ticked()
	for _, t := range picked {
		if t.Score == 0 || len(t.Keywords) == 0 {
			t.Keywords = firstWords(t.title(), t.Keywords)
		}
	}
	if len(picked) == 0 && len(l.Written) == 0 {
		s.lu.mu.Unlock()
		return 0, errors.New("Nothing is ticked yet.")
	}
	l.giveTracks()
	rows, want := l.changes(ev.Suffix)
	mine := len(l.Written) > 0
	s.saveLineupsLocked()
	s.lu.mu.Unlock()

	if len(rows) > 0 {
		if err := tab.SyncTalks(id, withMail, rows, mine); err != nil {
			return 0, err
		}
	}
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	l.Written, l.Confirmed = want, s.now()
	s.saveLineupsLocked()
	log.Printf("snort: lineups: %s confirmed: %d talks, %d rows touched", id, len(want), len(rows))
	return len(want), nil
}

// firstWords fills up the keywords from the title's longer words.
func firstWords(title string, have []string) []string {
	out := append([]string(nil), have...)
	words := wordRe.FindAllString(strings.ToLower(title), -1)
	sort.SliceStable(words, func(i, j int) bool { return len(words[i]) > len(words[j]) })
	for _, w := range words {
		if len(out) < 3 && len(w) > 3 && !contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// --- Push ----------------------------------------------------------------------

type shipAnswer struct {
	Note     string `json:"note"`
	Accepted int    `json:"accepted"`
	URL      string `json:"url,omitempty"`
	Changes  int    `json:"changes"` // what was ticked or changed while it ran
	Emails   int    `json:"emails"`
}

// siteTalk is a talk as the sheet has it now.
type siteTalk struct{ name, title, picture string }

func siteTalks(file []byte) []siteTalk {
	h, rows, err := parseCSV(file)
	if err != nil {
		return nil
	}
	get := func(r []string, c string) string {
		if i := colIndex(h, c); i >= 0 && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}
	var out []siteTalk
	for _, r := range rows {
		out = append(out, siteTalk{get(r, "Name1"), get(r, "Title"), get(r, "Picture")})
	}
	return out
}

// inSheet finds a ticked talk among the sheet's: by speaker and title, or by
// one of them when the other was corrected there. nil: somebody took it out.
func inSheet(in []siteTalk, all []listed, t *lineupTalk) *siteTalk {
	title, name := noContacts(t.title()), nameKey(t.People[0].Name)
	mine := 0
	for _, x := range all {
		if nameKey(x.People[0].Name) == name {
			mine++
		}
	}
	var by *siteTalk
	for i := range in {
		sameN, sameT := nameKey(in[i].name) == name, in[i].title == title
		if sameN && sameT {
			return &in[i]
		}
		if sameT || sameN && mine == 1 {
			by = &in[i]
		}
	}
	return by
}

// pushLineup: headshots, lineup, then the acceptances, in that order, so
// nobody is told before the website has them.
func (s *Server) pushLineup(id string) (a shipAnswer, err error) {
	ev, ok := s.event(id)
	if !ok || !s.busyLineup(id) {
		return shipAnswer{}, errBusy
	}
	defer s.freeLineup(id)
	type head struct {
		key, name, hash string
		people          []string
		data            []byte
	}
	s.lu.mu.Lock()
	l := s.lu.m[id]
	rows, _ := l.changes(ev.Suffix)
	picked := l.ticked()
	if l.Confirmed.IsZero() || len(rows) > 0 || len(picked) == 0 {
		s.lu.mu.Unlock()
		return shipAnswer{}, errors.New("Confirm the lineup first: the sheet does not have all of it yet.")
	}
	var heads []head
	accept := map[uint]*lineupTalk{}
	for _, t := range picked {
		if t.Accepted.IsZero() {
			accept[t.ID] = t.lineupTalk
		}
	}
	s.lu.mu.Unlock()
	if len(accept) > 0 && acceptKey() == "" {
		return shipAnswer{}, errors.New("Snort can't accept talks on cfp.ninja yet (no key), so nothing went out.")
	}
	// The sheet as it is now decides: a row somebody took out by hand is not
	// published, and its speaker is not told yes.
	now, err := s.lineupFor(s.located(ev))
	if err != nil {
		return shipAnswer{}, errors.New("The lineup did not go out: " + err.Error() + ". Nobody was emailed.")
	}
	sheet := siteTalks(now)
	cards := s.poolNames()
	bare := 0
	s.lu.mu.Lock()
	for _, t := range picked {
		row := inSheet(sheet, picked, t.lineupTalk)
		if row == nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.talkDir(poolID(t.Key)), head42File))
		if err != nil || cards[t.Key] != peopleKey(t.People) { // made for other speakers: a new one is on its way
			bare++
			continue
		}
		sum := sha256.Sum256(data)
		h := head{key: t.Key, name: headName(t.lineupTalk, ev.Suffix), hash: hex.EncodeToString(sum[:8]), data: data}
		if strings.HasSuffix(row.picture, "_"+ev.Suffix+".png") && !strings.ContainsAny(row.picture, `/\`) {
			h.name = row.picture // the name as the sheet spells it
		}
		for _, p := range t.People {
			h.people = append(h.people, p.Name)
		}
		if t.HeadSent != h.hash+h.name {
			heads = append(heads, h)
		}
	}
	s.lu.mu.Unlock()

	if len(heads) > 0 {
		files := map[string][]byte{}
		for _, h := range heads {
			files["headshots/"+h.name] = h.data
		}
		if _, err := s.gh.commit(conf42Static, fmt.Sprintf("Snort: %d headshots for %s", len(files), ev.Name), files); err != nil {
			log.Printf("snort: lineups: headshots not pushed")
			return shipAnswer{}, errors.New("GitHub did not take the headshots. Nothing went out, try again in a minute.")
		}
		s.lu.mu.Lock()
		for _, h := range heads {
			if t := l.Talks[h.key]; t != nil {
				t.HeadSent = h.hash + h.name
			}
		}
		s.saveLineupsLocked()
		s.lu.mu.Unlock()
	}
	var shipped []string
	s.lu.mu.Lock()
	for _, t := range picked {
		if t.HeadSent != "" {
			for _, p := range t.People {
				shipped = append(shipped, p.Name)
			}
		}
	}
	s.lu.mu.Unlock()
	s.keepRaws(shipped)
	p := s.push(ev)
	if p.Result == "refused" {
		return shipAnswer{}, errors.New("The lineup did not go out: " + p.Note + ". Nobody was emailed.")
	}
	a = shipAnswer{Note: "On its way to the website.", URL: p.URL}
	if p.Result == "same" {
		a.Note = "The website already had this lineup."
	}
	if bare > 0 {
		a.Note += fmt.Sprintf(" %d without a headshot.", bare)
	}
	s.lu.mu.Lock()
	l.Pushed = s.now()
	sheet = siteTalks(p.file)
	out := 0
	for _, t := range picked {
		if inSheet(sheet, picked, t.lineupTalk) == nil {
			delete(accept, t.ID)
			out++
		}
	}
	for k, t := range accept {
		if !t.Picked { // unticked while the push ran
			delete(accept, k)
		}
	}
	s.saveLineupsLocked()
	s.lu.mu.Unlock()
	if out > 0 {
		a.Note += fmt.Sprintf(" %d ticked talk(s) are not in the sheet any more: not published, not emailed.", out)
	}
	defer func() {
		s.lu.mu.Lock()
		a.Changes, a.Emails = s.shipCounts(l)
		s.lu.mu.Unlock()
	}()
	if len(accept) == 0 {
		return a, nil
	}
	var ids []uint
	for k := range accept {
		ids = append(ids, k)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	done, err := acceptTalks(strings.TrimPrefix(ev.ID, "conf42/"), ids)
	s.lu.mu.Lock()
	for _, k := range done {
		if t := accept[k]; t != nil {
			t.Accepted = s.now()
			a.Accepted++
		}
	}
	s.saveLineupsLocked()
	s.lu.mu.Unlock()
	log.Printf("snort: lineups: %s pushed, %d of %d talks accepted", id, a.Accepted, len(ids))
	if err != nil {
		a.Note += " cfp.ninja did not take every acceptance: push again to try the rest."
	} else if a.Accepted < len(ids) {
		a.Note += fmt.Sprintf(" cfp.ninja refused %d acceptance(s): look at them there.", len(ids)-a.Accepted)
	}
	return a, nil
}

// keepRaws: the cut-outs of the people in the lineup stay in the store, the
// purge leaves them.
func (s *Server) keepRaws(people []string) {
	s.sp.mu.Lock()
	defer s.sp.mu.Unlock()
	for _, o := range s.sp.st.Pool {
		for k := range o.Shots {
			for _, n := range people {
				if k < len(o.People) && sameName(o.People[k].Name, n) {
					o.Shots[k].Stored, o.Shots[k].Shipped = false, true
				}
			}
		}
	}
	s.saveSpeakersLocked()
}

var acceptURL = "https://cfp.ninja/api/v0/lineup/accept"

func acceptKey() string { return strings.TrimSpace(os.Getenv("SNORT_ACCEPT_KEY")) }

// acceptTalks accepts proposals on cfp.ninja, which emails their speakers.
// It answers those that are accepted now (or were before).
var acceptTalks = func(event string, ids []uint) (done []uint, err error) {
	key := acceptKey()
	if key == "" {
		return nil, errors.New("no key")
	}
	failed := 0
	for len(ids) > 0 {
		part := ids[:min(10, len(ids))] // cfp.ninja sends the emails before it answers, within 30 s
		ids = ids[len(part):]
		body, _ := json.Marshal(map[string]any{"event": event, "ids": part})
		req, _ := http.NewRequest(http.MethodPost, acceptURL, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
		if err != nil {
			return done, errors.New("cfp.ninja did not answer")
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var a struct {
			Accepted []uint `json:"accepted"`
			Already  []uint `json:"already"`
			Failed   []uint `json:"failed"` // email not sent, proposal left as it was
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal(data, &a) != nil {
			return done, fmt.Errorf("cfp.ninja answered %d", resp.StatusCode)
		}
		done = append(append(done, a.Accepted...), a.Already...)
		failed += len(a.Failed)
	}
	if failed > 0 {
		return done, fmt.Errorf("%d not sent", failed)
	}
	return done, nil
}

// --- The page's side -------------------------------------------------------------

func (s *Server) handleLineupConfirm(w http.ResponseWriter, r *http.Request) {
	n, err := s.confirmLineup(r.FormValue("event"))
	if err != nil {
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]any{"count": n})
}

func (s *Server) handleLineupPush(w http.ResponseWriter, r *http.Request) {
	a, err := s.pushLineup(r.FormValue("event"))
	if err != nil {
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSONResp(w, http.StatusOK, a)
}

var trackRe = regexp.MustCompile(`^[a-z0-9]{2,24}$`)

// handleLineupEdit changes a ticked talk's track or title. The sheet and
// the website follow with the next Confirm and Push.
func (s *Server) handleLineupEdit(w http.ResponseWriter, r *http.Request) {
	s.lu.mu.Lock()
	defer s.lu.mu.Unlock()
	var t *lineupTalk
	l := s.lu.m[r.FormValue("event")]
	if l != nil {
		t = l.Talks[r.FormValue("key")]
	}
	if t == nil {
		writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "This talk is not on the list any more. Load the page again."})
		return
	}
	was := *t
	v := strings.TrimSpace(r.FormValue("value"))
	switch r.FormValue("what") {
	case "track":
		if v = strings.ToLower(v); !trackRe.MatchString(v) {
			writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "A track is one word, small letters."})
			return
		}
		t.Track, t.TrackSet = v, true
	case "title":
		if v == "" || len(v) > 300 {
			writeJSONResp(w, http.StatusUnprocessableEntity, map[string]string{"error": "A title needs 1 to 300 characters."})
			return
		}
		t.NewTitle = v
		if v == t.Title {
			t.NewTitle = ""
		}
		if l.Pushed.IsZero() || l.Written[r.FormValue("key")] == nil { // once out, the talk's address stays
			t.Keywords = firstWords(v, titleWords(v, t.Keywords))
		}
	default:
		writeJSONResp(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if !s.saveLineupsLocked() {
		*t = was
		writeJSONResp(w, http.StatusInternalServerError, map[string]string{"error": "Not saved, try again."})
		return
	}
	a := map[string]any{"ok": "saved"}
	s.shipState(l, a)
	writeJSONResp(w, http.StatusOK, a)
}

// shipState tells the page which of the two buttons to show after a change.
func (s *Server) shipState(l *lineup, a map[string]any) {
	a["changes"], a["emails"] = s.shipCounts(l)
}

func (s *Server) shipCounts(l *lineup) (changes, emails int) {
	ev, _ := s.event(l.EventID)
	rows, _ := l.changes(ev.Suffix)
	for _, t := range l.ticked() {
		if t.Accepted.IsZero() {
			emails += len(t.People)
		}
	}
	return len(rows), emails
}

type trackView struct {
	Name  string
	N     int
	Short bool // under 3 or over 6
}

// shipView is the state of confirm and push, for the page.
func (l *lineup) shipView(ev Event, data map[string]any) {
	rows, _ := l.changes(ev.Suffix)
	var tracks []trackView
	emails, keynotes := 0, 0
	for _, t := range l.ticked() {
		if t.Accepted.IsZero() {
			emails += len(t.People)
		}
		if t.Keynote {
			keynotes++
			continue
		}
		if n := len(tracks); n > 0 && tracks[n-1].Name == t.Track {
			tracks[n-1].N++
		} else if t.Track != "" {
			tracks = append(tracks, trackView{Name: t.Track, N: 1})
		}
	}
	for i := range tracks {
		tracks[i].Short = tracks[i].N < trackMin || tracks[i].N > trackMax
	}
	data["Confirmed"], data["Changes"], data["Emails"], data["Tracks"], data["Keynotes"] = !l.Confirmed.IsZero(), len(rows), emails, tracks, keynotes
	data["Pushed"], data["CanAccept"] = !l.Pushed.IsZero(), acceptKey() != ""
}
