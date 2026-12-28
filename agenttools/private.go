package agenttools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// RepeatsPrivate reports whether a text for the web repeats something that was
// read and that the owner did not say themselves.
func RepeatsPrivate(read, owner string, briefs ...string) bool {
	seen, said := tokens(read), tokens(owner)
	for _, brief := range briefs {
		words := tokens(brief)
		for i, w := range words {
			// An amount or number of some length identifies something.
			if w.number() && contains(seen, words[i:i+1]) && !contains(said, words[i:i+1]) {
				return true
			}
			// Two capitalized words in a row are often a name.
			if i+2 <= len(words) && w.capital && words[i+1].capital && containsName(seen, words[i:i+2]) && !contains(said, words[i:i+2]) {
				return true
			}
			// Four words in a row are a quotation.
			if i+4 <= len(words) && contains(seen, words[i:i+4]) && !contains(said, words[i:i+4]) {
				return true
			}
		}
	}
	return false
}

type token struct {
	text    string
	capital bool
}

// number skips years and small counts, which appear everywhere.
func (t token) number() bool {
	digits := strings.TrimLeft(t.text, "0")
	if len(digits) < 3 || strings.Trim(digits, "0123456789") != "" {
		return false
	}
	return len(digits) != 4 || digits < "1900" || digits > "2100"
}

// tokens splits text into words. Separators inside a number are dropped, so
// 9,400 and 9’400 are the same.
func tokens(text string) []token {
	var out []token
	var word strings.Builder
	capital := false
	flush := func() {
		if word.Len() > 0 {
			out = append(out, token{strings.ToLower(word.String()), capital})
			word.Reset()
		}
	}
	var last rune
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if word.Len() == 0 {
				capital = unicode.IsUpper(r)
			}
			word.WriteRune(r)
		} else {
			// Invalid text is one byte wide, whatever the rune says.
			_, width := utf8.DecodeRuneInString(text[i:])
			grouped := strings.ContainsRune(",'’\u00a0\u202f", r) && unicode.IsDigit(last) && threeDigits(text[i+width:])
			if !grouped {
				flush()
			}
		}
		last = r
	}
	flush()
	return out
}

func threeDigits(s string) bool {
	n := 0
	for _, r := range s {
		if !unicode.IsDigit(r) {
			break
		}
		n++
	}
	return n == 3
}

func contains(all, run []token) bool { return find(all, run, false) }

func containsName(all, run []token) bool { return find(all, run, true) }

func find(all, run []token, name bool) bool {
	for i := 0; i+len(run) <= len(all); i++ {
		match := true
		for k, w := range run {
			if all[i+k].text != w.text || name && !all[i+k].capital {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
