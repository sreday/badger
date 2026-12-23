package bridge

import "time"

// What Snort needs from the other tools for its Speakers tab (Marek
// 2026-11-30: speakers from fast-track forms and cfp.ninja confirmations
// land in Snort, and one click puts them on the website). Snap owns the
// Google connection to Mark's mail and the lineup sheets; Snoop owns the
// Drive one. Snort gets small views of them, handed over by Snout.

// SpeakerMail is Snap's view of Mark's mailbox, for speaker submissions.
// Snort only reads, until the very end: MarkRead once the speaker is on the
// website and the onboarding email went out.
type SpeakerMail interface {
	// MailChanged: the mailbox's history id, cheap to ask every minute.
	MailboxHistory() (string, error)
	// SpeakerMails lists the messages matching a Gmail query (newest first),
	// with their plain text and attachments (names and ids, not bytes).
	SpeakerMails(query string, max int) ([]SpeakerMessage, error)
	// Attachment downloads one attachment.
	Attachment(messageID, attachmentID string) ([]byte, error)
	// MailExists: at least one message matches the query (e.g. the sent
	// onboarding email).
	MailExists(query string) (bool, error)
	// MailIDs: the ids of the messages matching the query, newest first, at
	// most max.
	MailIDs(query string, max int) ([]string, error)
	// WaitingDraft finds the draft whose subject holds subjectHas and whose
	// recipients (To, Cc, Bcc) hold every one of bcc. "" = there is none (sent already, or
	// deleted = cancelled).
	WaitingDraft(subjectHas string, bcc []string) (draftID string, err error)
	// SendDraft sends that draft as it is, files its thread out of the
	// inbox and returns the sent message's id. sent = false: the draft is
	// gone (somebody else sent it, or it was deleted). A draft goes out
	// once: sending it again finds it gone.
	SendDraft(draftID string) (messageID string, sent bool, err error)
	// DraftMail leaves a new plain-text mail in Mark's name in Drafts, to the
	// people it names. Nothing is sent: SendDraft does that, later.
	DraftMail(m NewMail) (draftID string, err error)
	// MarkThreadRead takes the unread mark off a thread. Never archives.
	MarkThreadRead(threadID string) error
	// MailReady says why the mail can't be read ("" = it can).
	MailReady() string
}

// NewMail is a mail to write: plain text, no attachments.
type NewMail struct {
	To      []string
	Subject string
	Text    string
}

// SpeakerMessage is one message, as Snort reads it.
type SpeakerMessage struct {
	ID       string
	ThreadID string
	Subject  string
	From     string
	At       time.Time
	Text     string // plain text body
	Unread   bool
	Files    []MailFile
}

// MailFile is one attachment of a message.
type MailFile struct {
	Name, MIME, ID string
	Size           int
}

// LineupSheet is Snap's view of the WWW sheets, for adding a talk.
type LineupSheet interface {
	// TalkRows reads the event's tab: its header and rows, as shown. Only
	// Snort's server sees them; no page shows a sheet's content.
	TalkRows(eventID string) (header []string, rows [][]string, err error)
	// AppendTalk writes one row under the last row of its track in the event's
	// tab, as plain text (never a formula), and reads it back. cells are
	// keyed by the tab's header names; the email column's header is blank,
	// so its key is "email".
	AppendTalk(eventID string, cells map[string]string) (row int, err error)
	// FixTalkCell changes one cell of the row of the speaker (or speakers)
	// with that name, as plain text, and only while the cell still holds
	// before. column is a header name, "email" for the blank-headed one.
	FixTalkCell(eventID, name, column, before, after string) error
	// SheetReady says why the sheets can't be written ("" = they can).
	SheetReady() string
}

// RawStore is Snoop's view of Drive, for the raw cut-outs of speakers
// (after the AI edit, before the circle). Private: nothing is shared.
type RawStore interface {
	SaveRaw(brand, name string, png []byte) error
	FindRaw(name string) (data []byte, found bool, err error)
	RawReady() string
}
