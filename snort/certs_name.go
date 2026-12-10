package snort

// The name on a certificate.
//
// A certificate carries the name the person typed when they registered,
// completed from their email address when the address is built like a name
// and agrees with what they typed (priya.raman@… makes "Priya" or "P" into
// "Priya Raman"). Nothing is looked up anywhere else.
//
// A name that is plainly not one gets no certificate: a single letter or
// only initials, digits or symbols, a thing, an animal, a placeholder
// ("C", "John69", "Doggy", "Test"). A one-letter family name beside a full
// first name is fine ("Priya R"). These are simple rules on purpose: they
// catch the obvious and let a borderline name through as typed. The same
// check runs on certified.fyi when a holder corrects their name
// (pkg/names there); keep the two in step.

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const certNameMaxWords = 6

// things, animals and placeholders people type instead of a name
var certNotNames = certWordSet(`doggy doggo dog puppy cat kitty kitten fox wolf bear lion tiger panda monkey horse cow pig duck bird fish frog bunny rabbit mouse rat snake dragon unicorn
batman superman spiderman ironman hulk thor joker yoda vader pikachu mario luigi shrek santa god jesus satan
test tester testing demo sample example user admin guest anonymous anon unknown nobody noname none null nil na tbd tba name firstname lastname surname fullname
me myself someone somebody person human attendee speaker visitor student developer engineer sre devops
asdf asd qwerty qwe zxcv abc abcd xyz xxx foo bar baz lol lmao haha hello hi hey yo
chair table pizza burger coffee beer banana potato robot bot ai computer laptop`)

var certTitles = certWordSet(`mr mrs ms miss dr prof sir mx`)

// first parts of an address that belong to a team or a role, not a person
var certRoleBoxes = certWordSet(`info contact hello hi team sales support help admin office mail email post accounts billing finance hr jobs careers recruiting talent
marketing press media events event tickets conference community partners sponsor sponsors dev devs developers engineering eng ops sre devops it tech security
noreply no reply donotreply newsletter news notifications service services enquiries inquiries general company group the my our`)

func certWordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// letters that do not come apart into a base letter and an accent
var certSpecial = strings.NewReplacer("ø", "o", "ł", "l", "đ", "d", "ß", "ss", "æ", "ae", "œ", "oe", "ı", "i", "þ", "th", "ð", "d")

// certNameWords returns the words of a name in a form that compares: lower
// case, accents dropped, dots and apostrophes removed, split at spaces and hyphens.
func certNameWords(name string) []string {
	s := certSpecial.Replace(strings.ToLower(name))
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		switch {
		case unicode.Is(unicode.Mn, r), r == '.', r == '\'', r == '’':
		case r == '-' || unicode.IsSpace(r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Fields(b.String())
}

func certLatin(w []rune) bool {
	for _, r := range w {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return len(w) > 0
}

func certInitial(w string) bool {
	r := []rune(w)
	return len(r) == 1 && certLatin(r)
}

func certAllSame(r []rune) bool {
	for _, x := range r {
		if x != r[0] {
			return false
		}
	}
	return len(r) > 1
}

// certOrdinaryWord: a word that can be somebody's name.
func certOrdinaryWord(w string) bool {
	r := []rune(w)
	if certLatin(r) {
		if len(r) < 2 || certNotNames[w] || certTitles[w] || certAllSame(r) {
			return false
		}
		return strings.ContainsAny(w, "aeiouy")
	}
	if len(r) == 1 {
		return unicode.In(r[0], unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana)
	}
	return !certAllSame(r)
}

// certNameUsable reports whether a certificate can carry this name.
func certNameUsable(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsSpace(r) || r == '.' || r == '\'' || r == '’' || r == '-') {
			return false
		}
	}
	ws := certNameWords(name)
	if len(ws) == 0 || len(ws) > certNameMaxWords {
		return false
	}
	for _, w := range ws {
		if certOrdinaryWord(w) {
			return true
		}
	}
	return false
}

// certTidyName cleans what was typed without changing the name: spaces
// collapsed, and proper casing when it came all in lower or all in upper
// case ("priya raman", "PRIYA RAMAN"). Mixed case is left as typed
// ("McDonald", "van der Berg").
func certTidyName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return ""
	}
	if name != strings.ToLower(name) && name != strings.ToUpper(name) {
		return name
	}
	return certTitleCase(strings.ToLower(name))
}

// certTitleCase gives each word, and each part of a hyphenated or
// apostrophed word, a capital first letter.
func certTitleCase(s string) string {
	out := []rune(s)
	up := true
	for i, r := range out {
		if up && unicode.IsLetter(r) {
			out[i] = unicode.ToUpper(r)
		}
		up = r == ' ' || r == '-' || r == '\'' || r == '’' || r == '.'
	}
	return string(out)
}

// certEmailParts returns the name parts an address is built from
// (priya.raman@… → priya, raman), or nil when it is not built like a name:
// one word, digits, or a team's or a role's mailbox.
func certEmailParts(email string) []string {
	local, _, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if !ok {
		return nil
	}
	local, _, _ = strings.Cut(local, "+")
	parts := strings.FieldsFunc(local, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
	if len(parts) < 2 || len(parts) > 3 {
		return nil
	}
	for i, p := range parts {
		if !certLatin([]rune(p)) || certNotNames[p] || certRoleBoxes[p] {
			return nil
		}
		if len(p) < 2 && i == len(parts)-1 { // the family name has to be written out
			return nil
		}
	}
	if !certOrdinaryWord(parts[len(parts)-1]) {
		return nil
	}
	return parts
}

// certNameFromEmail completes a typed name from the email address, when
// the address is built like a name and agrees with what was typed. It
// returns the name to use and whether the address added to it.
//
// What counts as agreeing: the typed name is only the first name of the
// address ("Priya"), only its family name ("Raman"), only initials ("P",
// "P R"), or a first name with an initial either way round ("Priya R",
// "P Raman"). A typed name with two or more full words is left alone, and so
// is one that the address does not agree with.
func certNameFromEmail(typed, email string) (string, bool) {
	typed = certTidyName(typed)
	parts := certEmailParts(email)
	if parts == nil {
		return typed, false
	}
	ws := certNameWords(typed)
	if len(ws) == 0 || len(ws) > len(parts) {
		return typed, false
	}
	full := 0
	for _, w := range ws {
		if !certInitial(w) {
			full++
		}
	}
	if full >= 2 {
		return typed, false
	}
	first, last := parts[0], parts[len(parts)-1]
	agrees := func(w, p string) bool {
		if certInitial(w) {
			return strings.HasPrefix(p, w)
		}
		if len(p) == 1 { // the address holds only an initial (j.okafor@…)
			return strings.HasPrefix(w, p)
		}
		return w == p
	}
	typedWords := strings.Fields(typed)
	switch {
	case len(ws) == 1 && agrees(ws[0], first):
		// "Priya" or "P": keep a typed first name as typed, take the rest from the address
		if certInitial(ws[0]) && len(first) > 1 {
			return certTitleCase(strings.Join(parts, " ")), true
		}
		return typedWords[0] + " " + certTitleCase(strings.Join(parts[1:], " ")), true
	case len(ws) == 1 && !certInitial(ws[0]) && ws[0] == last && len(first) > 1:
		// only the family name was typed
		return certTitleCase(strings.Join(parts[:len(parts)-1], " ")) + " " + typedWords[0], true
	case len(ws) == 2 && agrees(ws[0], first) && agrees(ws[1], last):
		// "Priya R", "P Raman", "P R": each typed word kept when it is written out
		a, b := typedWords[0], typedWords[len(typedWords)-1]
		if certInitial(ws[0]) && len(first) > 1 {
			a = certTitleCase(first)
		}
		if certInitial(ws[1]) {
			b = certTitleCase(last)
		}
		name := a + " " + b
		return name, name != typed
	}
	return typed, false
}

// certName decides the name for one person: the name to put on the
// certificate, whether the email address completed it, and whether it is
// usable at all (false: no certificate).
func certName(typed, email string) (name string, completed, usable bool) {
	name, completed = certNameFromEmail(typed, email)
	return name, completed, certNameUsable(name)
}
