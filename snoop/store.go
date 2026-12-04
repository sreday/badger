package snoop

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Call is one trace: a Meet that mark@sreday.com was invited to, joined, or
// owned. The calendar is the master list; ad-hoc Meets (no calendar event)
// come from the Meet API or the extension.
type Call struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	MeetingCode string     `json:"meeting_code"`
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end"`
	EventID     string     `json:"event_id,omitempty"` // calendar event (instance) id; empty for ad-hoc Meets
	Organizer   string     `json:"organizer,omitempty"`
	Owned       bool       `json:"owned"` // Marek organises it, so Snoop can switch on transcripts + notes
	Attendees   []Attendee `json:"attendees,omitempty"`
	// Joined: who was actually in the call, by the name Meet showed, for an
	// ad-hoc Meet (no invite to read the people from). From Meet's own record.
	Joined     []string `json:"joined,omitempty"`
	JoinedDone bool     `json:"joined_done,omitempty"` // asked Meet; nothing more to fetch
	// Lang: the call's language when it's one Meet can't transcribe ("pl");
	// the words then come from the captions the extension reads (lang.go).
	Lang string `json:"lang,omitempty"`
	Declined    bool       `json:"declined,omitempty"` // Marek declined
	// OthersDeclined: every other guest declined, so nobody is left to meet.
	OthersDeclined bool `json:"others_declined,omitempty"`
	Cancelled      bool `json:"cancelled,omitempty"`

	// Booked through Calendly (sales calls): listed first on /admin.
	Calendly      bool   `json:"calendly,omitempty"`
	Series        string `json:"series,omitempty"`         // the calendar's recurring event id
	CalendlyEvent string `json:"calendly_event,omitempty"` // the Calendly event type, e.g. "Sponsor SREday, LLMday, PLATFORMday"
	// The booking form's answers ("your company", "we meet to discuss",
	// "area of interest", ...), keys lower-case: the topic pills read them.
	CalendlyAnswers map[string]string `json:"calendly_answers,omitempty"`

	Armed    bool `json:"armed,omitempty"`     // transcription (+ Gemini notes) switched on via spaces.patch
	NoGemini bool `json:"no_gemini,omitempty"` // Gemini notes not available to the account: notes come from the extension

	GeminiTried time.Time `json:"gemini_tried,omitempty"` // last try at Gemini notes; retried until the call starts
	ArmError    string    `json:"arm_error,omitempty"`    // why arming didn't work (not the owner, no permission)

	// Source A: the Meet API.
	ConferenceID   string `json:"conference_id,omitempty"`
	TranscriptDoc  string `json:"transcript_doc,omitempty"`  // Meet's own transcript Google Doc
	TranscriptDone bool   `json:"transcript_done,omitempty"` // FILE_GENERATED, entries fetched
	NotesDoc       string `json:"notes_doc,omitempty"`       // Gemini "Notes by Gemini" Google Doc
	APILines       []Line `json:"api_lines,omitempty"`
	APINotes       *Notes `json:"api_notes,omitempty"`

	// Source B: the Chrome extension (Meet's live captions).
	ExtLines   []Line    `json:"ext_lines,omitempty"`
	ExtNotes   *Notes    `json:"ext_notes,omitempty"`
	ExtEnded   bool      `json:"ext_ended,omitempty"`
	ExtDevice  string    `json:"ext_device,omitempty"`
	ExtLastAt  time.Time `json:"ext_last_at,omitempty"`
	ExtProblem string    `json:"ext_problem,omitempty"` // e.g. "captions not found"
	// What the extension found on Meet's page when it reported a problem
	// or left the call: counts under fixed names, never text (capture.go).
	ExtDiag    map[string]int `json:"ext_diag,omitempty"`
	ExtVersion string         `json:"ext_version,omitempty"`

	DocID   string `json:"doc_id,omitempty"`   // Snoop's own Drive doc
	DocHash string `json:"doc_hash,omitempty"` // hash of the HTML last written, so unchanged calls aren't rewritten

	// Claude's read of the call (claude.go): wins over Gemini's and the
	// extension's notes. ClaudeRead is the hash of what it read.
	ClaudeNotes  *Notes    `json:"claude_notes,omitempty"`
	ClaudeRead   string    `json:"claude_read,omitempty"`
	ClaudeAt     time.Time `json:"claude_at,omitempty"`
	CompanyFacts string    `json:"company_facts,omitempty"`
	// TLDR: who we met and what they want, written so the page still makes
	// sense months later (Marek 2026-11-16). Fixes: Claude's proofread of the
	// transcript, words speech-to-text got wrong.
	TLDR  string `json:"tldr,omitempty"`
	Links []Link `json:"links,omitempty"` // up to 3 under the TLDR: their LinkedIn, website, event
	// Points: what was actually said that matters, each with its exact
	// conditions.
	Points []string `json:"points,omitempty"`
	// The page shows the brief versions first, with "Read more" for the full
	// ones above: a headline for the TLDR, a few words per point (same order
	// as Points; "" = that point has no shorter form).
	TLDRShort   string   `json:"tldr_short,omitempty"`
	PointsShort []string `json:"points_short,omitempty"`
	// Corrections: what Marek said the notes got wrong. Claude reads the call
	// again with them, and learns from them on every later call.
	Corrections []Correction `json:"corrections,omitempty"`
	Fixes       []Fix        `json:"fixes,omitempty"`
	// Cut: the transcript lines (numbered from 1, as Claude read them) that
	// carry nothing and aren't shown: "gimme a minute", "can you hear me".
	Cut []int `json:"cut,omitempty"`
	// Rewrites: transcript lines (same numbering) Claude reworded to leave
	// out what the house rules exclude while keeping what matters.
	Rewrites map[int]string `json:"rewrites,omitempty"`
	// Claude's 3 options after the call (actions.go) and the last follow-up asked for.
	Actions    []CallAction `json:"actions,omitempty"`
	DraftAsked time.Time    `json:"draft_asked,omitempty"`
	DraftWhat  string       `json:"draft_what,omitempty"`

	Ticked map[int]bool `json:"ticked,omitempty"` // next steps marked done on /admin
	// Important: the steps Marek marked as important on the call page. Only
	// those reach the Needs attention board, so small talk never floods it.
	Important map[int]bool `json:"important,omitempty"`
	// Resolved: a missed sales call (no transcript) followed up on: the
	// apology + sponsorship info went out.
	Resolved bool `json:"resolved,omitempty"`
	// DeadEnd: Marek put the call in the Dead end bin (dead.go): off its tab
	// and the actions board until he brings it back.
	DeadEnd bool `json:"dead_end,omitempty"`
	// ReadAnyway: Marek asked for Claude's read of a call Snoop took for a
	// Meet left open (LeftOpen): Retry, "Read it anyway" or a correction.
	ReadAnyway bool `json:"read_anyway,omitempty"`
	// Snap, through the bridge (bridge.go): the "Resolve in Snap" drafts
	// asked for on this call, and the last email Mark sent its people.
	Snap          []SnapTrace `json:"snap,omitempty"`
	MailedAt      time.Time   `json:"mailed_at,omitempty"`
	MailedSubject string      `json:"mailed_subject,omitempty"`
	MailedURL     string      `json:"mailed_url,omitempty"`
	Error         string      `json:"error,omitempty"` // last sync error for this call

	Updated time.Time `json:"updated"`
}

// Attendee is one person on the calendar invite.
type Attendee struct {
	Name     string `json:"name,omitempty"`
	Email    string `json:"email"`
	Response string `json:"response,omitempty"` // accepted / declined / tentative / needsAction
}

// Line is one transcript line.
type Line struct {
	At      time.Time `json:"at"`
	Speaker string    `json:"speaker"`
	Text    string    `json:"text"`
}

// Notes are the actionable part: what was said, and what to do next.
type Notes struct {
	Summary   string   `json:"summary"`
	NextSteps []string `json:"next_steps"`
	By        string   `json:"by"` // "Gemini in Meet" or "Chrome on-device AI"
	// Claude sorts the steps by side: the first Ours are Mark's and the
	// team's, the rest the guest's. Sided says the split was made (Gemini's
	// and the browser's notes are split by the owner's name, see sides.go).
	Ours  int  `json:"ours,omitempty"`
	Sided bool `json:"sided,omitempty"`
}

// Lines returns the best transcript: the Meet API one when there is one,
// otherwise the captions the extension read.
func (c *Call) Lines() []Line {
	if c.Lang != "" {
		return c.ExtLines // a language Meet can't transcribe: its transcript is nonsense, the captions are the words (lang.go)
	}
	if len(c.APILines) > 0 {
		return c.APILines
	}
	return c.ExtLines
}

// TranscriptSource names where Lines comes from.
func (c *Call) TranscriptSource() string {
	switch {
	case c.Lang != "" && len(c.ExtLines) > 0:
		return "Meet captions in " + c.LangName() + " (Snoop extension)"
	case c.Lang != "":
		return ""
	case len(c.APILines) > 0:
		return "Meet transcript"
	case len(c.ExtLines) > 0:
		return "Meet captions (Snoop extension)"
	}
	return ""
}

// Notes returns Claude's notes when Claude has read the call, then
// Gemini's, then the extension's.
func (c *Call) Notes() *Notes {
	if c.ClaudeNotes != nil && (c.ClaudeNotes.Summary != "" || len(c.ClaudeNotes.NextSteps) > 0) {
		return c.ClaudeNotes
	}
	if c.Lang == "" && c.APINotes != nil && (c.APINotes.Summary != "" || len(c.APINotes.NextSteps) > 0) {
		return c.APINotes
	}
	if c.ExtNotes != nil && (c.ExtNotes.Summary != "" || len(c.ExtNotes.NextSteps) > 0) {
		return c.ExtNotes
	}
	return nil
}

// Call statuses shown on /admin.
const (
	StatusUpcoming     = "upcoming"
	StatusLive         = "live"
	StatusWaiting      = "waiting"
	StatusDone         = "done"
	StatusTranscript   = "transcript only"
	StatusNoTranscript = "no transcript"
	StatusDeclined     = "declined"
	StatusCancelled    = "cancelled"
)

const (
	transcriptWait = 2 * time.Hour    // Meet's transcript normally lands within minutes; give up after this
	notesWait      = 90 * time.Minute // write the doc without notes after this
	extQuiet       = 15 * time.Minute // extension silent this long after the end = it's not coming back
)

// Status says where the call is, and why when there's nothing to show.
func (c *Call) Status(now time.Time) (status, reason string) {
	switch {
	case c.Cancelled:
		return StatusCancelled, ""
	case c.Declined && len(c.Lines()) == 0:
		return StatusDeclined, ""
	case c.OthersDeclined && len(c.Lines()) == 0:
		return StatusDeclined, "everyone else declined"
	case now.Before(c.Start):
		switch {
		case c.Armed && c.NoGemini:
			return StatusUpcoming, "transcript switched on (no Gemini notes on this account: the Snoop extension writes the notes)"
		case c.Armed:
			return StatusUpcoming, "transcript + Gemini notes switched on"
		case c.Owned && c.ArmError != "":
			return StatusUpcoming, "couldn't switch on transcripts: " + c.ArmError
		case !c.Owned:
			return StatusUpcoming, "hosted by " + c.Organizer + ": captions via the Snoop extension"
		}
		return StatusUpcoming, ""
	case now.Before(c.End):
		return StatusLive, ""
	}
	lines := len(c.Lines()) > 0
	switch {
	case lines && c.Notes() != nil:
		return StatusDone, ""
	case lines && c.waitingForNotes(now):
		return StatusWaiting, "transcript in, waiting for notes"
	case lines:
		return StatusTranscript, "no notes came"
	case c.waitingForTranscript(now):
		return StatusWaiting, "waiting for the transcript"
	}
	return StatusNoTranscript, c.noTranscriptReason()
}

func (c *Call) waitingForTranscript(now time.Time) bool {
	if c.Owned && now.Before(c.End.Add(transcriptWait)) {
		return true
	}
	// The extension is still sending this call's captions. A call it sat in
	// without finding any is not waiting for anything.
	return len(c.ExtLines) > 0 && !c.ExtEnded && now.Before(c.ExtLastAt.Add(extQuiet))
}

func (c *Call) waitingForNotes(now time.Time) bool {
	if c.Owned && !c.NoGemini && c.APINotes == nil && now.Before(c.End.Add(notesWait)) {
		return true
	}
	// The extension writes its notes once the call ends.
	return len(c.ExtLines) > 0 && c.ExtNotes == nil && !c.ExtEnded && now.Before(c.ExtLastAt.Add(extQuiet))
}

func (c *Call) noTranscriptReason() string {
	switch {
	case c.ExtProblem != "":
		return extNoCaptions
	case c.Lang != "":
		return "a call in " + c.LangName() + ": Meet can't transcribe it, and no captions came from the Snoop extension (it needs Chrome on a laptop, with Meet's captions set to " + c.LangName() + ")"
	case c.Owned && c.ConferenceID == "":
		return "nobody joined, or joined from a phone with transcription off"
	case c.Owned:
		return "Meet made no transcript"
	}
	return "not Marek's Meet, and no captions from the Snoop extension (joined from a phone, or not joined)"
}

// Store keeps one JSON file per call in DataDir/snoop/calls.
type Store struct {
	dir   string
	mu    sync.Mutex
	calls map[string]*Call

	devices map[string]Device // sha256(token) -> device
}

// Device is one Chrome running the Snoop extension.
type Device struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	Seen    time.Time `json:"seen,omitempty"`
}

// OpenStore loads every call from disk.
func OpenStore(dataDir string) (*Store, error) {
	dir := filepath.Join(dataDir, "snoop")
	if err := os.MkdirAll(filepath.Join(dir, "calls"), 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, calls: make(map[string]*Call), devices: make(map[string]Device)}
	files, err := filepath.Glob(filepath.Join(dir, "calls", "*.json"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var c Call
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		s.calls[c.ID] = &c
	}
	if data, err := os.ReadFile(filepath.Join(dir, "devices.json")); err == nil {
		if err := json.Unmarshal(data, &s.devices); err != nil {
			return nil, fmt.Errorf("devices.json: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

var unsafeID = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// CallID turns a calendar event id, or a meeting code + date for ad-hoc
// Meets, into a file-safe id.
func CallID(s string) string {
	return unsafeID.ReplaceAllString(s, "_")
}

// Get returns a copy of the call.
func (s *Store) Get(id string) (Call, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.calls[id]
	if !ok {
		return Call{}, false
	}
	return *c, true
}

// Update runs fn on the call (creating it when missing) and saves it.
func (s *Store) Update(id string, fn func(c *Call)) (Call, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.calls[id]
	if !ok {
		c = &Call{ID: id}
	}
	before, _ := json.Marshal(c)
	fn(c)
	after, _ := json.Marshal(c)
	if ok && string(before) == string(after) {
		return *c, nil
	}
	c.Updated = time.Now().UTC()
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return *c, err
	}
	path := filepath.Join(s.dir, "calls", id+".json")
	if err := writeFileAtomic(path, data); err != nil {
		return *c, err
	}
	s.calls[id] = c
	return *c, nil
}

// All returns every call, newest first.
func (s *Store) All() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Call, 0, len(s.calls))
	for _, c := range s.calls {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	return out
}

// FindByCode returns the call with this meeting code closest to t, within
// the window a call can plausibly run over its calendar slot.
func (s *Store) FindByCode(code string, t time.Time) (Call, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *Call
	var bestGap time.Duration
	for _, c := range s.calls {
		if c.MeetingCode != code || c.Cancelled {
			continue
		}
		if t.Before(c.Start.Add(-45*time.Minute)) || t.After(c.End.Add(3*time.Hour)) {
			continue
		}
		gap := t.Sub(c.Start)
		if gap < 0 {
			gap = -gap
		}
		if best == nil || gap < bestGap {
			best, bestGap = c, gap
		}
	}
	if best == nil {
		return Call{}, false
	}
	return *best, true
}

// Search returns the calls whose title, people, notes or transcript contain
// every word of q (case-insensitive).
func Search(calls []Call, q string) []Call {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 {
		return calls
	}
	var out []Call
	for _, c := range calls {
		hay := strings.ToLower(searchText(&c))
		match := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				match = false
				break
			}
		}
		if match {
			out = append(out, c)
		}
	}
	return out
}

func searchText(c *Call) string {
	var b strings.Builder
	b.WriteString(c.Title + "\n" + c.Organizer + "\n")
	for _, a := range c.Attendees {
		b.WriteString(a.Name + " " + a.Email + "\n")
	}
	b.WriteString(strings.Join(c.Joined, "\n") + "\n")
	if n := c.Notes(); n != nil {
		b.WriteString(n.Summary + "\n" + strings.Join(n.NextSteps, "\n") + "\n")
	}
	b.WriteString(c.TLDR + "\n" + strings.Join(c.Points, "\n") + "\n")
	for _, l := range c.ProofLines() { // the transcript as Snoop shows it, never the raw one
		b.WriteString(l.Speaker + ": " + l.Text + "\n")
	}
	return b.String()
}

// --- Devices (Snoop extension tokens) --------------------------------------

// NewDevice issues a token for one Chrome. Only its hash is kept.
func (s *Store) NewDevice(name string) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := "snp_" + hex.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[tokenHash(token)] = Device{Name: name, Created: time.Now().UTC()}
	return token, s.saveDevicesLocked()
}

// Device returns the device a token belongs to, and marks it seen.
func (s *Store) Device(token string) (Device, bool) {
	if token == "" {
		return Device{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := tokenHash(token)
	d, ok := s.devices[h]
	if !ok {
		return Device{}, false
	}
	if time.Since(d.Seen) > 10*time.Minute { // "last seen" on the devices page: no need to rewrite the file every minute
		d.Seen = time.Now().UTC()
		s.devices[h] = d
		_ = s.saveDevicesLocked()
	}
	return d, true
}

// Devices lists the devices by hash, for /admin.
func (s *Store) Devices() map[string]Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Device, len(s.devices))
	for k, v := range s.devices {
		out[k] = v
	}
	return out
}

// RemoveDevice revokes a device's token.
func (s *Store) RemoveDevice(hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.devices, hash)
	return s.saveDevicesLocked()
}

func (s *Store) saveDevicesLocked() error {
	data, err := json.MarshalIndent(s.devices, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir, "devices.json"), data)
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// minSubstance is how many real words (greetings and small talk left out)
// a call needs before it counts as having happened.
const minSubstance = 20

// filler is small talk that doesn't make a call worth reading:
// "hey, sorry, I gotta jump, bye".
var filler = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`hi hello hey heya hiya bye goodbye cheers ciao thanks thank you ok okay yeah yep yes no nope
		sorry gotta got have to need jump run go going leave i i'm im me my you you're your we we're us can could hear see
		um uh uhm hmm mm oh ah so well alright right sure just a an the and or but is it it's this that for of on in at
		be will talk later soon sec second minute moment one call meeting join joined back again now there here
		good great nice cool fine bit hold wait muted mute unmute screen share sharing audio video camera mic`) {
		filler[w] = true
	}
}

// Empty is a call that's over and had nothing in it: an ad-hoc Meet with no
// transcript, or a transcript that is only greetings ("hey, sorry, I gotta
// jump, bye"). Gemini notes with a summary always count as substance.
// A Meet left open (LeftOpen) is empty too, notes or not.
// Empty calls are hidden on /admin with the declined and cancelled ones.
func (c *Call) Empty(now time.Time) bool {
	st, _ := c.Status(now)
	switch st {
	case StatusUpcoming, StatusLive, StatusWaiting, StatusCancelled, StatusDeclined:
		return false
	}
	if c.LeftOpen() {
		return true // hours of one voice: whatever notes a machine made of it
	}
	if n := c.Notes(); n != nil && strings.TrimSpace(n.Summary) != "" {
		return false
	}
	lines := c.Lines()
	if len(lines) == 0 {
		return c.EventID == "" // calendar calls with no transcript stay visible: capture failed
	}
	words := 0
	for _, l := range lines {
		for _, w := range strings.FieldsFunc(strings.ToLower(l.Text), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
		}) {
			if !filler[strings.Trim(w, "'")] {
				words++
			}
		}
	}
	return words < minSubstance
}

// leftOpenAfter: no call runs this long with a single voice in it. (A call
// found by its meeting code may run 3 hours over its slot, see FindByCode.)
const leftOpenAfter = 3 * time.Hour

// LeftOpen is a Meet nobody held: no calendar event, open for hours, and one
// speaker label on every line of its transcript (seen 2026-11-16: a Meet
// left open in a meeting room for ten hours, all of it under the room
// device's name). It counts as empty and Claude doesn't read it, until Marek
// asks for the read (ReadAnyway). A long call with a second voice, and any
// call from the calendar, is read as before.
func (c *Call) LeftOpen() bool {
	if c.EventID != "" || c.ReadAnyway || c.End.Sub(c.Start) < leftOpenAfter {
		return false
	}
	lines := c.Lines()
	if len(lines) == 0 {
		return false // nothing came at all: Empty says so already
	}
	voice := strings.TrimSpace(lines[0].Speaker)
	for _, l := range lines[1:] {
		if !strings.EqualFold(strings.TrimSpace(l.Speaker), voice) {
			return false
		}
	}
	return true
}

// leftOpenReason says it in plain words on the call's page and row.
func (c *Call) leftOpenReason() string {
	hours := int(c.End.Sub(c.Start).Round(time.Hour) / time.Hour)
	if c.ClaudeRead != "" {
		return fmt.Sprintf("left open for %d hours with one voice", hours)
	}
	return fmt.Sprintf("left open for %d hours with one voice: not read", hours)
}

// Recurring returns the ids of calls that happen more than once: occurrences
// of a repeating calendar event, and calendar calls that are exact copies
// (same title, same people) on different dates.
func Recurring(calls []Call) map[string]bool {
	byKey := make(map[string][]Call)
	for _, c := range calls {
		if c.EventID == "" {
			continue // an ad-hoc Meet: no invite to compare
		}
		emails := make([]string, 0, len(c.Attendees))
		for _, a := range c.Attendees {
			emails = append(emails, strings.ToLower(a.Email))
		}
		sort.Strings(emails)
		key := strings.ToLower(strings.Join(strings.Fields(c.Title), " ")) + "|" + strings.Join(emails, ",")
		byKey[key] = append(byKey[key], c)
	}
	out := make(map[string]bool)
	for _, c := range calls {
		if c.Series != "" {
			out[c.ID] = true
		}
	}
	for _, group := range byKey {
		days := make(map[string]bool)
		for _, c := range group {
			days[c.Start.UTC().Format("2006-01-02")] = true
		}
		if len(days) < 2 {
			continue
		}
		for _, c := range group {
			out[c.ID] = true
		}
	}
	return out
}

// Missed is a Calendly (sales) call that's over with no transcript: we
// weren't there, so it needs an apology and the sponsorship info.
func (c *Call) Missed(now time.Time) bool {
	st, _ := c.Status(now)
	return c.Calendly && st == StatusNoTranscript
}

// WalkingAway is a Calendly (sales) call every other guest declined, with
// nothing booked with any of them since: they're about to walk away.
func (c *Call) WalkingAway(all []Call) bool {
	if !c.Calendly || !c.OthersDeclined || c.Cancelled || len(c.Lines()) > 0 {
		return false
	}
	guests := map[string]bool{}
	for _, a := range c.Attendees {
		if e := strings.ToLower(a.Email); e != "" && !strings.HasSuffix(e, "@sreday.com") && !strings.HasSuffix(e, "@conf42.com") {
			guests[e] = true
		}
	}
	for _, o := range all {
		if o.ID == c.ID || o.Cancelled || o.OthersDeclined || o.Declined || !o.Start.After(c.Start) {
			continue
		}
		for _, a := range o.Attendees {
			if guests[strings.ToLower(a.Email)] {
				return false // rebooked
			}
		}
	}
	return true
}
