package snap

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
)

// The only things Snap ever changes in Gmail, all around a fix it made
// itself (fixes.go): a heart on the asker's message and the thread marked
// read when the fix is done, and the asker's message put back to unread
// while it is not. Snap writes no words in Mark's name, with two exceptions:
// a draft Snoop asked to go out by itself, untouched (autosend.go), and the
// waitlist email Snort asks for, in words Marek set, which waits in Drafts
// for an hour first (speakers.go, DraftMail).

// post is get for a write.
func (g *Gmail) post(path string, in, out any) error {
	tok, err := g.Token()
	if err != nil {
		return err
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	g.pace()
	req, err := http.NewRequest(http.MethodPost, g.API+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &GmailError{resp.StatusCode, string(body)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

// Asker is the last message someone else wrote in a thread: who gets the
// heart, and on which message.
type Asker struct {
	Thread     string
	ID         string // the message's Gmail id
	Unread     bool   // it still wears the unread mark
	From       mail.Address
	MessageID  string // the Message-ID header, with its angle brackets
	References string
	Subject    string
}

var errNoAsker = errors.New("nobody but Mark wrote in this thread")

// Asker reads the thread's headers and finds the last message from someone
// else.
func (g *Gmail) Asker(thread string) (Asker, error) {
	var t gThread
	q := url.Values{"format": {"metadata"}, "metadataHeaders": {"From", "Subject", "Message-ID", "References"}}
	if err := g.get("/threads/"+thread, q, &t); err != nil {
		return Asker{}, err
	}
	for i := len(t.Messages) - 1; i >= 0; i-- {
		m := t.Messages[i]
		skip, unread := false, false
		for _, l := range m.LabelIDs {
			skip = skip || l == "DRAFT" || l == "SENT"
			unread = unread || l == "UNREAD"
		}
		h := map[string]string{}
		for _, x := range m.Payload.Headers {
			h[strings.ToLower(x.Name)] = strings.TrimSpace(x.Value)
		}
		from, err := mail.ParseAddress(h["from"])
		if skip || err != nil || isMine(from.Address) || h["message-id"] == "" {
			continue
		}
		return Asker{Thread: thread, ID: m.ID, Unread: unread, From: *from, MessageID: h["message-id"], References: h["references"], Subject: h["subject"]}, nil
	}
	return Asker{}, errNoAsker
}

// reactionMail is a Gmail emoji reaction: an ordinary mail with one extra
// part that Gmail shows as a reaction under the message it answers
// (developers.google.com/gmail/reactions/format). Other mail programs show
// the emoji as a one-line reply.
func reactionMail(from string, to Asker, emoji string) []byte {
	var b bytes.Buffer
	subject := to.Subject
	if !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	refs := strings.TrimSpace(to.References + " " + to.MessageID)
	const bound = "snap-reaction-7f3a91c2"
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + (&mail.Address{Address: to.From.Address}).String() + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n")
	b.WriteString("In-Reply-To: " + to.MessageID + "\r\n")
	b.WriteString("References: " + refs + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + bound + "\"\r\n\r\n")
	part := func(ctype, body string) {
		b.WriteString("--" + bound + "\r\n")
		b.WriteString("Content-Type: " + ctype + "; charset=\"UTF-8\"\r\n")
		b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		w := quotedprintable.NewWriter(&b)
		w.Write([]byte(body))
		w.Close()
		b.WriteString("\r\n")
	}
	js, _ := json.Marshal(map[string]any{"emoji": emoji, "version": 1})
	part("text/plain", emoji)
	part("text/vnd.google.email-reaction+json", string(js))
	part("text/html", "<p>"+emoji+"</p>")
	b.WriteString("--" + bound + "--\r\n")
	return b.Bytes()
}

// React sends the emoji as a reaction to the asker's message.
func (g *Gmail) React(from string, to Asker, emoji string) error {
	raw := base64.URLEncoding.EncodeToString(reactionMail(from, to, emoji))
	return g.post("/messages/send", map[string]string{"raw": raw, "threadId": to.Thread}, nil)
}

// MarkUnread puts the unread mark back on one message.
func (g *Gmail) MarkUnread(message string) error {
	return g.post("/messages/"+message+"/modify", map[string][]string{"addLabelIds": {"UNREAD"}}, nil)
}

// MarkRead takes the thread's unread mark away.
func (g *Gmail) MarkRead(thread string) error {
	return g.post("/threads/"+thread+"/modify", map[string][]string{"removeLabelIds": {"UNREAD"}}, nil)
}
