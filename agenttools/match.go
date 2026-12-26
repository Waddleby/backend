package agenttools

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Words that say nothing about a note's subject, in the languages Pip is used in.
var fillers = func() map[string]bool {
	set := map[string]bool{}
	for w := range strings.FieldsSeq(`about after all also always and any are ask been before being but can could does don during each else every for from get give
 going good had has have her him his how into its just keep know let like make may more most much must myself need never not note now off one only other our out
 over please prefer put really remember say see send she should show some something such tell than that the their them then there these they thing things this those
 time too try use used using usually very want was way were what when where whether which while who why will with without would you your yourself
 aber alle allem allen alles als also auch auf aus bei bin bis bitte das dass dein deine dem den denn der des dich die dies diese dieser dir doch dort durch ein eine
 einem einen einer eines etwas für ganz haben hat hatte ich ihm ihn ihr immer ist jede jeder jedes jetzt kann kein keine können machen man mehr mein meine meinem
 meinen meiner mich mir mit möchte muss nach nicht nie noch nur oder ohne schon sehr sein seine sich sie sind soll sollen sondern über und uns unter vom von vor wann
 war warum was weil wenn wer werden wie will wir wird wo zum zur
 alors aussi avec avoir ces cette chaque comme dans depuis des dois donc elle est être fait faire ils jamais les leur lui mais mes moi mon même nous où par pas peut plus
 pour quand que quel quelle qui sans ses son sont sur toujours tous tout toute très une vous veux
 anche che chi come con cosa così dal dalla dei del della delle dove essere fare gli hai ho il mai mia mio molto nel nella non ogni per perché però più poi quale quando
 quello questa questo sempre sono sua suo sulla tutti tutto una uno voglio
 algo como con cual cuando del desde donde ella ellos entre era esa ese eso esta este esto está hacer hasta las los más mis muy nada nos nunca para pero por porque que
 quiero ser siempre sin sobre soy sus también todo todos una uno unos`) {
		set[w] = true
	}
	return set
}()

func subjectWords(text string) []string {
	var words []string
	for w := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) >= 3 && !fillers[w] && !slices.Contains(words, w) {
			words = append(words, w)
		}
	}
	return words
}

// sameWord accepts another ending, such as hotel and hotels.
func sameWord(a, b string) bool {
	if a == b {
		return true
	}
	x, y := []rune(a), []rune(b)
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n >= 4 && n >= min(len(x), len(y))-2 && n >= max(len(x), len(y))-4
}

// SameNote reports whether nearly every subject word of a new note is already
// in a saved one.
func SameNote(note, saved string) bool {
	words, have := subjectWords(note), subjectWords(saved)
	known := 0
	for _, w := range words {
		if slices.ContainsFunc(have, func(h string) bool { return sameWord(w, h) }) {
			known++
		}
	}
	return known >= 2 && known*5 >= len(words)*4
}

// SharesWord reports whether two short texts have a subject word in common.
func SharesWord(a, b string) bool {
	have := subjectWords(b)
	return slices.ContainsFunc(subjectWords(a), func(w string) bool {
		return slices.ContainsFunc(have, func(h string) bool { return sameWord(w, h) })
	})
}

// Match is a note that shares its subject with a query.
type Match struct{ Index, Words int }

// MatchNotes ranks notes that share a word with the query, rare words first.
// A query of filler words only falls back to its literal text.
func MatchNotes(query string, notes []string) []Match {
	type scored struct {
		Match
		score float64
	}
	wanted := subjectWords(query)
	hits := make([][]bool, len(notes))
	seen := make([]int, len(wanted))
	for i, note := range notes {
		hits[i] = make([]bool, len(wanted))
		have := subjectWords(note)
		for j, w := range wanted {
			if slices.ContainsFunc(have, func(h string) bool { return sameWord(w, h) }) {
				hits[i][j] = true
				seen[j]++
			}
		}
	}
	literal := strings.ToLower(strings.TrimSpace(query))
	var found []scored
	for i, note := range notes {
		v := scored{Index: i}
		for j, hit := range hits[i] {
			if hit {
				v.Words++
				v.score += math.Log(1 + float64(len(notes))/float64(seen[j]))
			}
		}
		if literal != "" && strings.Contains(strings.ToLower(note), literal) {
			v.score += 100
		}
		if v.score > 0 {
			found = append(found, v)
		}
	}
	slices.SortStableFunc(found, func(a, b scored) int { return cmp.Compare(b.score, a.score) })
	matches := make([]Match, len(found))
	for i, v := range found {
		matches[i] = v.Match
	}
	return matches
}
