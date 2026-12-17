package snort

import (
	"net/mail"
	"regexp"
	"strings"
	"unicode"
)

// Obvious slips in what speakers type (Marek 2026-12-15: "fix obvious
// problems like these"). tidy puts them right when the mail lands, before
// the headshot and the sheet row are made from them, and says on the card
// what it changed. It only touches what is certain:
//
//   - the surname typed under Company: the email address, the LinkedIn
//     profile or the full name says it is the surname. The company then
//     comes from a work address ("ada@initech.com"), written as the bio has it;
//   - a note to us typed under Company ("please do not publish it yet"): the
//     field is left blank, the name with it, so neither reaches the website;
//   - "Title:", "Abstract:" or "Bio:" typed into its own field;
//   - an email address with two letters of the speaker's name swapped, or a
//     misspelt mail provider.
//
// What is only likely stays as it is: a wrong address that slips through
// bounces, and bounce.go sees that. rowcheck.go looks at the sheets' own
// rows with the same rules.

var (
	titleLabel    = regexp.MustCompile(`(?i)^\s*(?:talk\s+)?title\s*:\s*`)
	abstractLabel = regexp.MustCompile(`(?i)^\s*(?:talk\s+)?abstract\s*:\s*`)
	bioLabel      = regexp.MustCompile(`(?i)^\s*(?:short\s+)?bio\s*:\s*`)
)

// companyNote: a request typed into the Company field, not a company.
var companyNote = regexp.MustCompile(`(?i)\b(?:do not|don['’]?t|not to|never|can(?:no|['’]?)t|please)\b[^.]{0,60}\b(?:write|publish|mention|share|show|list|name|display|use|print|disclose|put|post|add|include)\b|\bapproval from\b|\b(?:compliance|employer|company|legal) approval\b|\bconfidential\b`)

// freeMail: providers whose domain says nothing about a company.
var freeMail = map[string]bool{"gmail": true, "googlemail": true, "outlook": true, "hotmail": true, "live": true, "msn": true, "yahoo": true, "ymail": true,
	"icloud": true, "me": true, "mac": true, "proton": true, "protonmail": true, "pm": true, "gmx": true, "web": true, "aol": true, "mail": true, "email": true,
	"hey": true, "fastmail": true, "zoho": true, "yandex": true, "tutanota": true, "tuta": true, "duck": true, "qq": true, "163": true,
	"wp": true, "o2": true, "onet": true, "interia": true, "op": true, "t-online": true, "orange": true, "free": true, "laposte": true, "seznam": true}

// misspelt providers, as people type them.
var mailSlips = map[string]string{"gmial.com": "gmail.com", "gmai.com": "gmail.com", "gmal.com": "gmail.com", "gmil.com": "gmail.com", "gnail.com": "gmail.com",
	"gamil.com": "gmail.com", "gmaill.com": "gmail.com", "gmail.co": "gmail.com", "gmail.cm": "gmail.com", "gmail.con": "gmail.com", "gmail.om": "gmail.com",
	"hotmial.com": "hotmail.com", "hotmai.com": "hotmail.com", "hotmal.com": "hotmail.com", "hotmail.con": "hotmail.com",
	"outlok.com": "outlook.com", "outloook.com": "outlook.com", "outlook.con": "outlook.com", "yaho.com": "yahoo.com", "yahooo.com": "yahoo.com", "yahoo.con": "yahoo.com",
	"iclod.com": "icloud.com", "icloud.con": "icloud.com"}

// tidy puts the obvious slips of a talk right and returns what it did, in
// plain words for the card.
func tidy(t *talk) []string {
	var did []string
	people := append([]person(nil), t.People...) // a step may hold the old slice
	for i := range people {
		p := &people[i]
		p.Bio = bioLabel.ReplaceAllString(p.Bio, "")
		if companyNote.MatchString(p.Company) {
			p.Company = ""
			did = append(did, "the form had a note to you under Company (see the mail). Company left blank, nothing of it is published.")
		}
		if name, ok := surnameInCompany(*p); ok {
			p.Name, p.Company = name, companyOf(*p, t.Abstract)
			line := "the form had the surname under Company. Now " + p.Name
			if p.Company != "" {
				line += " at " + p.Company + " (from the email address)"
			} else {
				line += ", company left blank"
			}
			did = append(did, line+".")
		}
		if e := mendEmail(*p); e != p.Email {
			did = append(did, "email "+p.Email+" is now "+e+".")
			p.Email = e
		}
	}
	t.People = people
	if s := titleLabel.ReplaceAllString(t.Title, ""); s != t.Title && s != "" {
		t.Title = s
		did = append(did, `"Title:" taken off the title.`)
	}
	if s := abstractLabel.ReplaceAllString(t.Abstract, ""); s != t.Abstract && s != "" {
		t.Abstract = s
		did = append(did, `"Abstract:" taken off the abstract.`)
	}
	return did
}

// squash: letters only, folded.
func squash(s string) string { return strings.ReplaceAll(normName(s), " ", "") }

// surnameInCompany: the company is the speaker's own surname. Returns the
// full name. A founder's company named after them keeps its name: their
// address is at that company.
func surnameInCompany(p person) (string, bool) {
	c := normName(p.Company)
	name := strings.Fields(normName(p.Name))
	if len(c) < 2 || strings.Contains(c, " ") || len(name) == 0 || !lettersOnly(p.Company) {
		return "", false
	}
	local, domain, _ := strings.Cut(strings.ToLower(p.Email), "@")
	if strings.Contains(squash(domain), c) {
		return "", false
	}
	if len(name) > 1 {
		// The full name is there, and its surname is the company too. Only a
		// work address elsewhere settles it ("Jan Dell" may work at Dell).
		return p.Name, name[len(name)-1] == c && mailCompany(p.Email) != ""
	}
	first := name[0]
	if first == c {
		return "", false
	}
	handle := squash(linkedinHandle(p.LinkedIn))
	for _, have := range []string{squash(local), handle} {
		if have == first+c || have == c+first || have == first[:1]+c {
			return plainName(p.Name + " " + p.Company), true
		}
	}
	return "", false
}

func lettersOnly(s string) bool {
	for _, r := range strings.TrimSpace(s) {
		if !unicode.IsLetter(r) && !unicode.Is(unicode.Mn, r) && r != '-' && r != '\'' {
			return false
		}
	}
	return true
}

// mailCompany is the company part of a work address: "ada@eu.initech.co.uk"
// is "initech". "" for a mail provider or no address.
func mailCompany(email string) string {
	_, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	parts := strings.Split(domain, ".")
	if !ok || len(parts) < 2 {
		return ""
	}
	k := len(parts) - 2
	if k > 0 && len(parts[k+1]) == 2 {
		switch parts[k] {
		case "co", "com", "org", "net", "ac", "edu", "gov":
			k--
		}
	}
	if freeMail[parts[k]] {
		return ""
	}
	return parts[k]
}

// companyOf names the company of a work address, spelt the way the bio or
// the abstract spells it when they mention it.
func companyOf(p person, abstract string) string {
	label := mailCompany(p.Email)
	if label == "" {
		return ""
	}
	re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(label) + `\b`)
	for _, m := range re.FindAllString(p.Bio+"\n"+abstract, -1) {
		if m != strings.ToLower(m) {
			return m
		}
	}
	return strings.ToUpper(label[:1]) + label[1:]
}

// mendEmail puts an obviously mistyped address right, or returns it as it is.
func mendEmail(p person) string {
	local, domain, ok := strings.Cut(p.Email, "@")
	if !ok || !validEmail(p.Email) {
		return p.Email
	}
	if d := mailSlips[domain]; d != "" {
		domain = d
	}
	return swapBack(local, p) + "@" + domain
}

// swapBack: "aad.example" of Ada Example is "ada.example". One part of the
// address must be a part of the name as it stands, the other the rest with
// two neighbouring letters swapped. An address spelt like the LinkedIn
// profile is how the speaker spells it.
func swapBack(local string, p person) string {
	parts := strings.FieldsFunc(local, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
	names := strings.Fields(normName(p.Name))
	if len(parts) != 2 || len(names) < 2 {
		return local
	}
	handle := squash(linkedinHandle(p.LinkedIn))
	for k := range parts {
		typed, other := parts[k], parts[1-k]
		if !contains(names, other) || contains(names, typed) || handle != "" && strings.Contains(handle, typed) {
			continue
		}
		for _, n := range names {
			if n != other && swapped(typed, n) {
				return strings.Replace(local, typed, n, 1)
			}
		}
	}
	return local
}

// mendBounced is for an address a mail server refused, so it is wrong for
// sure: besides mendEmail's slips, the whole part before the @ may be the
// speaker's name with two neighbouring letters swapped ("aad@" of Ada).
// "" when there is nothing obvious.
func mendBounced(p person) string {
	if e := mendEmail(p); e != p.Email {
		return e
	}
	local, domain, ok := strings.Cut(p.Email, "@")
	names := strings.Fields(normName(p.Name))
	if !ok || len(names) == 0 {
		return ""
	}
	first, last := names[0], names[len(names)-1]
	for _, n := range append(names, first+last, last+first, first[:1]+last) {
		if swapped(local, n) {
			return n + "@" + domain
		}
	}
	return ""
}

// swapped: a is b with two neighbouring letters the other way round.
func swapped(a, b string) bool {
	if len(a) != len(b) || a == b {
		return false
	}
	i := 0
	for a[i] == b[i] {
		i++
	}
	return i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
}

// validEmail: a plain address and nothing else.
func validEmail(e string) bool {
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e || a.Name != "" {
		return false
	}
	_, domain, _ := strings.Cut(e, "@")
	return strings.Contains(strings.Trim(domain, "."), ".")
}
