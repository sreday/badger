package snap

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sreday/badger/bridge"
)

// What Snap offers Snort for its Speakers tab (bridge.SpeakerMail and
// bridge.LineupSheet): the fast-track and cfp.ninja mails, read with Snap's
// own Google connection, and a talk appended to the event's tab of the WWW
// sheet. Snort decides what to do; Snap only reads and writes what it is
// asked to.

// MailboxHistory returns the mailbox's history id: when it has not moved,
// nothing arrived.
func (s *Server) MailboxHistory() (string, error) {
	var p struct {
		HistoryID string `json:"historyId"`
	}
	if err := s.gmail.get("/profile", nil, &p); err != nil {
		return "", err
	}
	return p.HistoryID, nil
}

// MailReady says why Snort can't read the mail, "" when it can.
func (s *Server) MailReady() string {
	if !s.google.CanConnect() {
		return "Snap's Google connection is not set up."
	}
	if who, _ := s.google.Connected(); who == "" {
		return "Connect Google in Snap first."
	}
	return ""
}

// SheetReady says why Snort can't write to the sheets, "" when it can.
func (s *Server) SheetReady() string {
	if r := s.MailReady(); r != "" {
		return r
	}
	if !s.google.Allowed(scopeSheets) {
		return "Reconnect Google in Snap and allow editing sheets."
	}
	return ""
}

type gAttachPart struct {
	MimeType string    `json:"mimeType"`
	Filename string    `json:"filename"`
	Headers  []gHeader `json:"headers"`
	Body     struct {
		Data         string `json:"data"`
		AttachmentID string `json:"attachmentId"`
		Size         int    `json:"size"`
	} `json:"body"`
	Parts []gAttachPart `json:"parts"`
}

// SpeakerMails lists the messages matching q (newest first), at most max,
// with their text and attachment list.
func (s *Server) SpeakerMails(q string, max int) ([]bridge.SpeakerMessage, error) {
	var list struct {
		Messages []struct {
			ID       string `json:"id"`
			ThreadID string `json:"threadId"`
		} `json:"messages"`
	}
	if err := s.gmail.get("/messages", url.Values{"q": {q}, "maxResults": {strconv.Itoa(max)}}, &list); err != nil {
		return nil, err
	}
	var out []bridge.SpeakerMessage
	for _, m := range list.Messages {
		var full struct {
			ID           string      `json:"id"`
			ThreadID     string      `json:"threadId"`
			LabelIDs     []string    `json:"labelIds"`
			InternalDate string      `json:"internalDate"`
			Payload      gAttachPart `json:"payload"`
		}
		if err := s.gmail.get("/messages/"+url.PathEscape(m.ID), url.Values{"format": {"full"}}, &full); err != nil {
			return out, err
		}
		msg := bridge.SpeakerMessage{ID: full.ID, ThreadID: full.ThreadID}
		for _, l := range full.LabelIDs {
			msg.Unread = msg.Unread || l == "UNREAD"
		}
		if ms, err := strconv.ParseInt(full.InternalDate, 10, 64); err == nil {
			msg.At = time.UnixMilli(ms).UTC()
		}
		for _, h := range full.Payload.Headers {
			switch strings.ToLower(h.Name) {
			case "subject":
				msg.Subject = h.Value
			case "from":
				msg.From = h.Value
			}
		}
		msg.Text = attachText(full.Payload, "text/plain")
		if msg.Text == "" {
			msg.Text = htmlToText(attachText(full.Payload, "text/html"))
		}
		msg.Files = attachFiles(full.Payload, nil)
		out = append(out, msg)
	}
	return out, nil
}

func attachText(p gAttachPart, mime string) string {
	if strings.HasPrefix(p.MimeType, mime) && p.Body.Data != "" && p.Filename == "" {
		b, err := base64.URLEncoding.DecodeString(p.Body.Data)
		if err != nil {
			b, err = base64.RawURLEncoding.DecodeString(p.Body.Data)
		}
		if err == nil {
			return string(b)
		}
	}
	for _, c := range p.Parts {
		if t := attachText(c, mime); t != "" {
			return t
		}
	}
	return ""
}

func attachFiles(p gAttachPart, out []bridge.MailFile) []bridge.MailFile {
	if p.Filename != "" && p.Body.AttachmentID != "" {
		out = append(out, bridge.MailFile{Name: p.Filename, MIME: p.MimeType, ID: p.Body.AttachmentID, Size: p.Body.Size})
	}
	for _, c := range p.Parts {
		out = attachFiles(c, out)
	}
	return out
}

// Attachment downloads one attachment of a message.
func (s *Server) Attachment(messageID, attachmentID string) ([]byte, error) {
	var a struct {
		Data string `json:"data"`
	}
	if err := s.gmail.get("/messages/"+url.PathEscape(messageID)+"/attachments/"+url.PathEscape(attachmentID), nil, &a); err != nil {
		return nil, err
	}
	b, err := base64.URLEncoding.DecodeString(a.Data)
	if err != nil {
		b, err = base64.RawURLEncoding.DecodeString(a.Data)
	}
	return b, err
}

// MailExists: at least one message matches q.
func (s *Server) MailExists(q string) (bool, error) {
	var list struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := s.gmail.get("/messages", url.Values{"q": {q}, "maxResults": {"1"}}, &list); err != nil {
		return false, err
	}
	return len(list.Messages) > 0, nil
}

// MailIDs: the ids of the messages matching q, newest first, at most max.
func (s *Server) MailIDs(q string, max int) ([]string, error) {
	var list struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := s.gmail.get("/messages", url.Values{"q": {q}, "maxResults": {strconv.Itoa(max)}}, &list); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list.Messages))
	for _, m := range list.Messages {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// WaitingDraft finds the draft whose subject holds subjectHas and whose
// recipients (To, Cc and Bcc together) hold every one of bcc ("" = none).
// The onboarding form leaves such a draft, with the speakers in Bcc, and
// Snort's waitlist email is one with the speaker in To (DraftMail); Snort sends it at the due time (SendDraft) and is the only sender:
// the form's own timer did not run on 2026-12-03 and the mail went out 3.5
// hours late.
func (s *Server) WaitingDraft(subjectHas string, bcc []string) (string, error) {
	if !s.google.Allowed(scopeModify) {
		return "", fmt.Errorf("Reconnect Google in Snap and allow sending mail.")
	}
	drafts, err := s.gmail.Drafts()
	if err != nil {
		return "", err
	}
	for _, d := range drafts {
		subject, to := s.gmail.DraftSubjectBcc(d.ID)
		if strings.Contains(strings.ToLower(subject), strings.ToLower(subjectHas)) && holdsAll(to, bcc) {
			return d.ID, nil
		}
	}
	return "", nil
}

// SendDraft sends one draft as it is and returns the sent message's id.
// The sent thread leaves the inbox read, as the form files it (a mail to
// Mark's own address would sit there as a received copy). sent = false:
// Gmail no longer has the draft (sent by somebody else, or deleted), or the
// outbox kept it a draft. It goes through the one gate for automatic sends
// (outbox.go): the switch, the day's ceiling for waiting drafts, one job
// per draft, and a line in the permanent record.
func (s *Server) SendDraft(draftID string) (string, bool, error) {
	if !s.google.Allowed(scopeModify) {
		return "", false, fmt.Errorf("Reconnect Google in Snap and allow sending mail.")
	}
	var out struct {
		ID       string `json:"id"`
		ThreadID string `json:"threadId"`
	}
	var sendErr error
	gone := false
	rule := s.outboxSend(outJob{Path: pathWaiting, Job: "waiting-" + draftID, Draft: draftID,
		Send: func() error {
			sendErr = s.gmail.post("/drafts/send", map[string]string{"id": draftID}, &out)
			var ge *GmailError
			if errors.As(sendErr, &ge) && ge.Status == http.StatusNotFound {
				gone = true
			}
			return sendErr
		}})
	switch {
	case rule == "failed" && gone:
		return "", false, nil
	case rule == "failed":
		return "", false, sendErr
	case rule != "":
		return "", false, nil // held: it stays a draft, and the next look asks again
	}
	if out.ThreadID != "" {
		if err := s.gmail.post("/threads/"+out.ThreadID+"/modify", map[string][]string{"removeLabelIds": {"INBOX", "UNREAD"}}, nil); err != nil {
			log.Printf("Snap: a waiting draft went out, its thread stayed in the inbox: %v", err)
		}
	}
	return out.ID, true, nil
}

// holdsAll: every one of want is among have (addresses, any case).
func holdsAll(have, want []string) bool {
	if len(want) == 0 {
		return false
	}
	set := map[string]bool{}
	for _, h := range have {
		set[strings.ToLower(strings.TrimSpace(h))] = true
	}
	for _, w := range want {
		if !set[strings.ToLower(strings.TrimSpace(w))] {
			return false
		}
	}
	return true
}

// DraftSubjectBcc: a draft's subject and the addresses it goes to (To, Cc
// and Bcc), lower case.
func (g *Gmail) DraftSubjectBcc(id string) (subject string, bcc []string) {
	var d struct {
		Message gMessage `json:"message"`
	}
	if g.get("/drafts/"+url.PathEscape(id), url.Values{"format": {"metadata"}}, &d) != nil {
		return "", nil
	}
	for _, h := range d.Message.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "subject":
			subject = h.Value
		case "to", "cc", "bcc":
			if as, err := mail.ParseAddressList(h.Value); err == nil {
				for _, a := range as {
					bcc = append(bcc, strings.ToLower(a.Address))
				}
			}
		}
	}
	return subject, bcc
}

// plainMail is a new plain-text mail, ready for Gmail.
func plainMail(from string, m bridge.NewMail) ([]byte, error) {
	var to []string
	for _, a := range m.To {
		p, err := mail.ParseAddress(strings.TrimSpace(a))
		if err != nil || p.Address != strings.TrimSpace(a) {
			return nil, fmt.Errorf("%q is not an email address.", a)
		}
		to = append(to, (&mail.Address{Address: p.Address}).String())
	}
	subject := strings.Join(strings.Fields(m.Subject), " ")
	if len(to) == 0 || subject == "" || strings.TrimSpace(m.Text) == "" {
		return nil, fmt.Errorf("The mail has no recipient, no subject or no text.")
	}
	var b bytes.Buffer
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + strings.Join(to, ", ") + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	w := quotedprintable.NewWriter(&b)
	w.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\n", "\r\n")))
	w.Close()
	return b.Bytes(), nil
}

// DraftMail leaves a new mail in Drafts (bridge.SpeakerMail): Snort's
// waitlist email, in words Marek set (snort/waitlist.go). Nothing is sent
// here. It waits in Drafts, where it can be read, changed or deleted, until
// Snort sends it through SendDraft and the outbox's gate.
func (s *Server) DraftMail(m bridge.NewMail) (string, error) {
	if !s.google.Allowed(scopeModify) {
		return "", fmt.Errorf("Reconnect Google in Snap and allow sending mail.")
	}
	raw, err := plainMail(s.cfg.Account, m)
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	in := map[string]any{"message": map[string]string{"raw": base64.URLEncoding.EncodeToString(raw)}}
	if err := s.gmail.post("/drafts", in, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", fmt.Errorf("Gmail made no draft.")
	}
	log.Printf("Snap: a mail for a speaker waits in Drafts (asked by Snort)")
	return out.ID, nil
}

// MarkThreadRead takes the unread mark off a thread (never archives).
func (s *Server) MarkThreadRead(threadID string) error {
	if !s.google.Allowed(scopeModify) {
		return fmt.Errorf("Reconnect Google in Snap and allow labelling mail.")
	}
	return s.gmail.MarkRead(threadID)
}

// lineupEvent finds Snort's event by id.
func (s *Server) lineupEvent(id string) (bridge.LineupEvent, error) {
	if s.site == nil {
		return bridge.LineupEvent{}, fmt.Errorf("Snort is not connected.")
	}
	for _, ev := range s.site.LineupEvents() {
		if ev.ID == id {
			return ev, nil
		}
	}
	return bridge.LineupEvent{}, fmt.Errorf("Snort does not list this event.")
}

func (s *Server) eventTab(eventID string) (sheetID string, tab SheetTab, err error) {
	ev, err := s.lineupEvent(eventID)
	if err != nil {
		return "", tab, err
	}
	sheetID = sheetIDs(s.dir)[ev.Brand]
	if sheetID == "" {
		return "", tab, fmt.Errorf("Snap does not know this brand's sheet yet.")
	}
	tabs, err := s.sheets.Tabs(sheetID)
	if err != nil {
		return "", tab, err
	}
	tab, err = findTab(tabs, ev)
	return sheetID, tab, err
}

// TalkRows reads the event's tab as shown.
func (s *Server) TalkRows(eventID string) ([]string, [][]string, error) {
	id, tab, err := s.eventTab(eventID)
	if err != nil {
		return nil, nil, err
	}
	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return nil, nil, err
	}
	if len(vals) == 0 {
		return nil, nil, fmt.Errorf("The event's tab in the sheet is empty.")
	}
	return vals[0], vals[1:], nil
}

// talkRowFor: where a new talk of a day and track goes (0-based row of the
// tab, the header is row 0): under the last row of that day and track; with
// none yet, under the last row of that day; with none, under the last row
// that has anything in it. between: rows follow, so a row must be opened
// there first. A blank day or track cell counts as the first.
func talkRowFor(vals [][]string, day, track string) (at int, between bool) {
	if len(vals) == 0 {
		return 1, false
	}
	dc, tc := colOf(vals[0], "day"), colOf(vals[0], "track")
	is := func(r []string, c int, want string) bool {
		v := strings.TrimSpace(cell(r, c))
		if v == "" {
			v = "1"
		}
		return c >= 0 && v == want
	}
	last, ofDay, ofSlot := 0, 0, 0
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(strings.Join(vals[i], "")) == "" {
			continue
		}
		last = i
		if day != "" && is(vals[i], dc, day) {
			ofDay = i
			if track != "" && is(vals[i], tc, track) {
				ofSlot = i
			}
		}
	}
	under := last
	if ofSlot > 0 {
		under = ofSlot
	} else if ofDay > 0 {
		under = ofDay
	}
	return under + 1, under < last
}

// trackTwo is the fill of a second track's cell when the tab has no row of
// that track to copy it from (the light blue of the sheets' second tracks).
var trackTwo = map[string]any{"red": 0.7882353, "green": 0.85490197, "blue": 0.972549}

// talkRowCells types a new talk's row for the sheet and says how its track
// cell gets its colour: copied from another row of the same track, or the
// usual light blue for a first row of track 2. vals is the tab before the
// write (header first), at the row being written, between: a row was opened
// there, so the rows from at on moved down by one.
func talkRowCells(vals [][]string, row []string, at int, between bool, gid int64) ([]SheetCell, []any) {
	header := vals[0]
	nc, tc := colOf(header, "name"), colOf(header, "track")
	out := make([]SheetCell, len(row))
	for i, v := range row {
		key := strings.ToLower(strings.TrimSpace(cell(header, i)))
		out[i] = SheetCell{Text: v}
		switch {
		case key == "track" || key == "day":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				f := float64(n)
				out[i] = SheetCell{Number: &f}
			}
		case key == "photo" && nc >= 0 && v != "" && v == cell(row, nc)+".png":
			out[i] = SheetCell{Formula: fmt.Sprintf(`=CONCATENATE(%s%d,".png")`, colName(nc), at+1)}
		}
	}
	if tc < 0 || tc >= len(row) || row[tc] == "" {
		return out, nil
	}
	spot := func(r int) map[string]any {
		return map[string]any{"sheetId": gid, "startRowIndex": r, "endRowIndex": r + 1, "startColumnIndex": tc, "endColumnIndex": tc + 1}
	}
	src := 0
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(cell(vals[i], tc)) == row[tc] && strings.TrimSpace(strings.Join(vals[i], "")) != "" {
			src = i
		}
	}
	switch {
	case src > 0:
		if between && src >= at {
			src++
		}
		return out, []any{map[string]any{"copyPaste": map[string]any{"source": spot(src), "destination": spot(at), "pasteType": "PASTE_FORMAT"}}}
	case row[tc] == "2":
		return out, []any{map[string]any{"repeatCell": map[string]any{"range": spot(at),
			"cell":   map[string]any{"userEnteredFormat": map[string]any{"backgroundColorStyle": map[string]any{"rgbColor": trackTwo}}},
			"fields": "userEnteredFormat.backgroundColorStyle"}}}
	}
	return out, nil
}

// AppendTalk writes one talk under the last row of its track in the event's tab
// and reads it back. Returns the row (0 = the header). The talk always gets
// a fresh row, opened and filled in one request, under the spreadsheet's
// lock: it never writes over a row that is already there.
func (s *Server) AppendTalk(eventID string, cells map[string]string) (int, error) {
	if r := s.SheetReady(); r != "" {
		return 0, fmt.Errorf("%s", r)
	}
	ev, err := s.lineupEvent(eventID)
	if err != nil {
		return 0, err
	}
	if sheet := sheetIDs(s.dir)[ev.Brand]; sheet != "" {
		mu := sheetLock(sheet)
		mu.Lock()
		defer mu.Unlock()
	}
	id, tab, err := s.eventTab(eventID)
	if err != nil {
		return 0, err
	}
	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return 0, err
	}
	if len(vals) == 0 {
		return 0, fmt.Errorf("The event's tab in the sheet is empty.")
	}
	header := vals[0]
	row := make([]string, len(header))
	used := map[string]bool{}
	for i, h := range header {
		key := strings.ToLower(strings.TrimSpace(h))
		if key == "" {
			key = "email" // the blank-headed column holds the emails
		}
		if v, ok := cells[key]; ok && !used[key] {
			row[i] = v
			used[key] = true
		}
	}
	for k := range cells {
		if !used[k] && cells[k] != "" {
			return 0, fmt.Errorf("The event's tab has no %q column.", k)
		}
	}
	at, _ := talkRowFor(vals, cells["day"], cells["track"])
	// The row is written the way a person fills the tab (2026-12-03): day
	// and track as numbers, the photo as the tab's own formula on the name,
	// and the track cell in its track's colour. A new row opens at `at`, so
	// the rows from there on move down by one.
	typed, look := talkRowCells(vals, row, at, true, tab.GID)
	if err := s.sheets.InsertTalkRow(id, tab.GID, at, typed, look...); err != nil {
		return 0, err
	}
	back, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return at, err
	}
	nc, name := colOf(header, "name"), strings.TrimSpace(cells["name"])
	if at >= len(back) || cell(back[at], nc) != name {
		// Someone moved rows while Snap wrote: the talk is where its name is.
		at = -1
		for i := 1; i < len(back) && name != ""; i++ {
			if cell(back[i], nc) == name {
				at = i
			}
		}
		if at < 0 {
			return 0, fmt.Errorf("The row did not read back as written.")
		}
	}
	for i, want := range row {
		if !sameShown(want, cell(back[at], i)) {
			log.Printf("Snap: a new talk's row read back differently in column %d", i+1)
			return at, fmt.Errorf("The row did not read back as written: check it in the sheet.")
		}
	}
	return at, nil
}

// FixTalkCell changes one cell of a talk's row. The tab is read right before
// the write: the row is found by its name, and a cell that no longer holds
// what Snort saw is left alone.
func (s *Server) FixTalkCell(eventID, name, column, before, after string) error {
	if r := s.SheetReady(); r != "" {
		return fmt.Errorf("%s", r)
	}
	ev, err := s.lineupEvent(eventID)
	if err != nil {
		return err
	}
	if sheet := sheetIDs(s.dir)[ev.Brand]; sheet != "" {
		mu := sheetLock(sheet)
		mu.Lock()
		defer mu.Unlock()
	}
	id, tab, err := s.eventTab(eventID)
	if err != nil {
		return err
	}
	vals, err := s.sheets.Values(id, tab.Title)
	if err != nil {
		return err
	}
	if len(vals) == 0 {
		return fmt.Errorf("The event's tab in the sheet is empty.")
	}
	nc, col := colOf(vals[0], "name"), -1
	for i, h := range vals[0] {
		h = strings.ToLower(strings.TrimSpace(h))
		if col < 0 && (h == column || h == "" && column == "email") {
			col = i
		}
	}
	if nc < 0 || col < 0 {
		return fmt.Errorf("The event's tab has no %q column.", column)
	}
	row := 0
	for i := 1; i < len(vals); i++ {
		if strings.TrimSpace(cell(vals[i], nc)) == name && strings.TrimSpace(cell(vals[i], col)) == before {
			if row > 0 {
				return fmt.Errorf("Two rows carry this name: this one is for you.")
			}
			row = i
		}
	}
	if row == 0 {
		return fmt.Errorf("The row changed in the sheet meanwhile: nothing was written.")
	}
	if err := s.sheets.SetCell(id, tab.Title, row, col, after); err != nil {
		return err
	}
	back, err := s.sheets.Values(id, tab.Title)
	if err != nil || row >= len(back) || cell(back[row], col) != after {
		return fmt.Errorf("The cell did not read back as written: check it in the sheet.")
	}
	return nil
}

// sameShown: a cell shows what was written (spaces aside; a number may be
// shown in the tab's own format).
func sameShown(want, got string) bool {
	w, g := strings.Join(strings.Fields(want), " "), strings.Join(strings.Fields(got), " ")
	if w == g {
		return true
	}
	a, err1 := strconv.ParseFloat(w, 64)
	b, err2 := strconv.ParseFloat(g, 64)
	return err1 == nil && err2 == nil && a == b
}
