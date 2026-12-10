package snort

import (
	"path"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Speakers arrive by mail in two forms, both written in Mark's name to
// Mark's own inbox:
//
//   - the sites' fast-track form: subject "Ada Example & Ben Sample - Fast
//     Track - SREday London 2027 Q1", photos attached as "<Name>.<ext>";
//   - cfp.ninja's confirmation: subject "Confirmed - Ada Example & Ben
//     Sample - SREday London 2027 Q1", photos attached as "<Name>.jpg"
//     (proposals from 2026-11-30 on; older ones have none).
//
// Both bodies are "Label: value" lines, a value running until the next
// known label, and a co-speaker block after a "Co-speaker" line.

var (
	fastSubject = regexp.MustCompile(`(?i)^\s*(?:(?:re|fwd?):\s*)*(.{2,200}?)\s+-\s+fast track\s+-\s+(.+?)\s*$`)
	cfpSubject  = regexp.MustCompile(`(?i)^\s*(?:(?:re|fwd?):\s*)*confirmed\s+-\s+(.{2,200}?)\s+-\s+(.+?)\s*$`)
	labelLine   = regexp.MustCompile(`^(Invited by|Name|Email|Organization|LinkedIn|Talk Title|Talk Abstract|Bio|Job Title|Twitter):\s?(.*)$`)
	coLine      = regexp.MustCompile(`^(?:-{2,}\s*)?Co-speaker(?:\s*-{2,})?\s*$`)
	// The mails' own closing lines: a value never runs past them.
	endLine = regexp.MustCompile(`^(You can view the proposal|Best regards,?$|CFP\.ninja$)`)
)

// person is one speaker of a talk.
type person struct {
	Name     string `json:"name"`
	Email    string `json:"email,omitempty"`
	Company  string `json:"company,omitempty"`
	LinkedIn string `json:"linkedin,omitempty"`
	Twitter  string `json:"twitter,omitempty"`
	Bio      string `json:"bio,omitempty"`
	Photo    string `json:"photo,omitempty"` // the attachment's id in the mail ("" = none)
	PhotoExt string `json:"photo_ext,omitempty"`
}

// submission is what a mail says.
type submission struct {
	Source    string // fasttrack, cfpninja
	EventName string // as the subject has it
	Names     []string
	Title     string
	Abstract  string
	People    []person
}

// parseSubject tells the form and the event from a subject.
func parseSubject(subject string) (source, names, event string, ok bool) {
	if m := fastSubject.FindStringSubmatch(subject); m != nil {
		return "fasttrack", m[1], m[2], true
	}
	if m := cfpSubject.FindStringSubmatch(subject); m != nil {
		return "cfpninja", m[1], m[2], true
	}
	return "", "", "", false
}

// parseBody reads the labelled fields; values may span several lines (an
// abstract keeps its paragraphs).
func parseBody(text string) (title, abstract string, people []person) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	cur := &person{}
	people = []person{}
	var field *string
	flush := func() {
		if field != nil {
			*field = strings.TrimSpace(*field)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if coLine.MatchString(trimmed) {
			flush()
			field = nil
			people = append(people, *cur)
			cur = &person{}
			continue
		}
		if endLine.MatchString(trimmed) {
			flush()
			field = nil
			continue
		}
		if m := labelLine.FindStringSubmatch(trimmed); m != nil {
			flush()
			switch m[1] {
			case "Name":
				field = &cur.Name
			case "Email":
				field = &cur.Email
			case "Organization":
				field = &cur.Company
			case "LinkedIn":
				field = &cur.LinkedIn
			case "Twitter":
				field = &cur.Twitter
			case "Bio":
				field = &cur.Bio
			case "Talk Title":
				field = &title
			case "Talk Abstract":
				field = &abstract
			default:
				field = nil // Invited by, Job Title: not on the sheet
				continue
			}
			*field = m[2]
			continue
		}
		if field != nil {
			*field += "\n" + line
		}
	}
	flush()
	people = append(people, *cur)
	var out []person
	for _, p := range people {
		p.Name = plainName(p.Name)
		p.Email = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(p.Email, "mailto:")))
		if p.Name != "" {
			out = append(out, p)
		}
	}
	return strings.TrimSpace(title), strings.TrimSpace(abstract), out
}

// matchPhotos pairs the attachments with the speakers: "<Name>.<ext>".
// A single speaker with a single picture gets it whatever its name.
func matchPhotos(people []person, files []mailFile) {
	var pics []mailFile
	for _, f := range files {
		if strings.HasPrefix(strings.ToLower(f.MIME), "image/") || isImageName(f.Name) {
			pics = append(pics, f)
		}
	}
	used := map[int]bool{}
	for i := range people {
		for j, f := range pics {
			if used[j] {
				continue
			}
			base := strings.TrimSuffix(f.Name, path.Ext(f.Name))
			if sameName(base, people[i].Name) {
				people[i].Photo, people[i].PhotoExt = f.ID, strings.ToLower(path.Ext(f.Name))
				used[j] = true
				break
			}
		}
	}
	if len(people) == 1 && people[0].Photo == "" && len(pics) == 1 {
		people[0].Photo, people[0].PhotoExt = pics[0].ID, strings.ToLower(path.Ext(pics[0].Name))
	}
}

type mailFile struct{ Name, MIME, ID string }

func isImageName(n string) bool {
	switch strings.ToLower(path.Ext(n)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".heic", ".gif":
		return true
	}
	return false
}

// normName folds a name for matching: lower case, no accents, letters and
// spaces only.
func normName(s string) string {
	s = norm.NFD.String(strings.ToLower(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Mn, r):
		case r == 'ł':
			b.WriteRune('l')
		case unicode.IsLetter(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// plainName writes a name in simple letters, as it goes on the card, the
// sheet and the headshot's file name: accents come off and letters with no
// plain twin get the closest one (a Polish l with a stroke is "l"). Other
// scripts stay as they are.
func plainName(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if to, ok := plainLetters[r]; ok {
			b.WriteString(to)
			continue
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

var plainLetters = map[rune]string{
	'\u0142': "l", '\u0141': "L", '\u00f8': "o", '\u00d8': "O", '\u0111': "d", '\u0110': "D", '\u00f0': "d", '\u00d0': "D",
	'\u00df': "ss", '\u1e9e': "SS", '\u00e6': "ae", '\u00c6': "AE", '\u0153': "oe", '\u0152': "OE", '\u00fe': "th", '\u00de': "Th",
	'\u0131': "i", '\u0127': "h", '\u0126': "H", '\u0167': "t", '\u0166': "T", '\u0138': "k",
	'\u2018': "'", '\u2019': "'", '\u02bc': "'", '\u201c': "\"", '\u201d': "\"", '\u2010': "-", '\u2011': "-", '\u2013': "-", '\u2014': "-", '\u00a0': " ",
}

func sameName(a, b string) bool {
	a, b = normName(a), normName(b)
	return a != "" && a == b
}

// eventKey folds an event name for matching: "SREday London 2027 Q1" and
// "sreday london 2027 q1" are the same; NYC = New York, SF = San Francisco.
func eventKey(s string) string {
	k := " " + strings.ToLower(strings.Join(strings.Fields(s), " ")) + " "
	for from, to := range map[string]string{" nyc ": " new york ", " ny ": " new york ", " sf ": " san francisco "} {
		k = strings.ReplaceAll(k, from, to)
	}
	return strings.Join(strings.Fields(k), " ")
}
