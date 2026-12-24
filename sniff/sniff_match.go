package sniff

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// foldName lowercases, strips accents (José -> jose, Łukasz -> lukasz) and
// turns anything that isn't a letter or digit into single spaces.
func foldName(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		out = s
	}
	out = strings.NewReplacer("ł", "l", "Ł", "l", "ø", "o", "Ø", "o", "ß", "ss", "đ", "d", "Đ", "d", "æ", "ae", "Æ", "ae", "ı", "i").Replace(out)
	return normName(out)
}

var nonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// normName lowercases and turns anything that isn't a letter or digit into
// single spaces (Snout's own rule for names, attendance.go).
func normName(s string) string {
	return strings.Join(strings.Fields(nonWord.ReplaceAllString(strings.ToLower(s), " ")), " ")
}
