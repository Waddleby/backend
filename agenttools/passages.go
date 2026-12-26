package agenttools

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Passage is one stored item that a search can return.
type Passage struct{ Title, Body string }

// Found points at a passage and at the text worth showing from it. Start is a
// one-based rune position in the body.
type Found struct{ Index, Start int }

const (
	excerptRunes = 320
	excerptLead  = 80
)

func terms(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// SearchStems returns the beginnings of words that could match the query. A
// store can use them to preselect passages for RankPassages.
func SearchStems(query string) []string {
	words := subjectWords(query)
	if len(words) == 0 {
		words = terms(query)
	}
	var stems []string
	for _, w := range words {
		if stem := stemOf(w); !slices.Contains(stems, stem) {
			stems = append(stems, stem)
		}
	}
	return stems
}

// stemOf is the shortest beginning that sameWord accepts.
func stemOf(word string) string {
	r := []rune(word)
	return string(r[:min(len(r), max(4, len(r)-4))])
}

// RankPassages finds passages about the query. Those with the literal text or
// every word come first, in the order given. Without any, it returns the ones
// that share the most telling words, so a question in other words still finds
// its subject.
func RankPassages(query string, passages []Passage) []Found {
	literal := strings.ToLower(strings.TrimSpace(query))
	all := terms(query)
	if len(all) == 0 {
		return nil
	}
	wanted := subjectWords(query)
	stems := make([]string, len(wanted))
	for i, w := range wanted {
		stems[i] = stemOf(w)
	}
	type candidate struct {
		Found
		hits  []bool
		class int
		score float64
		words int
	}
	seen := make([]int, len(wanted))
	var found []candidate
	best, full := 0, false
	for i, p := range passages {
		c := candidate{Index: i, Start: 1, hits: make([]bool, len(wanted)), class: 3}
		title, body := strings.ToLower(p.Title), strings.ToLower(p.Body)
		missing := make(map[string]bool, len(all))
		for _, t := range all {
			missing[t] = true
		}
		var places []place
		visit := func(text string, inBody bool) {
			eachWord(text, func(word string, at int) {
				delete(missing, word)
				for j, w := range wanted {
					if word == w || strings.HasPrefix(word, stems[j]) && sameWord(w, word) {
						c.hits[j] = true
						if inBody {
							places = append(places, place{at, j})
						}
					}
				}
			})
		}
		visit(title, false)
		visit(body, true)
		for j, hit := range c.hits {
			if hit {
				seen[j]++
				c.words++
			}
		}
		before, _, inBody := strings.Cut(body, literal)
		switch {
		case strings.Contains(title, literal):
			c.class = 0
		case inBody:
			c.class = 1
		case len(missing) == 0 || len(wanted) > 0 && c.words == len(wanted):
			c.class = 2
		case c.words == 0:
			continue
		}
		first := densest(places, len(wanted))
		if inBody {
			first = utf8.RuneCountInString(before)
		}
		c.Start = max(1, first+1-excerptLead)
		best = max(best, c.words)
		full = full || c.class < 3
		found = append(found, c)
	}
	found = slices.DeleteFunc(found, func(c candidate) bool {
		return full && c.class == 3 || !full && c.words*2 <= best
	})
	if !full {
		for i := range found {
			for j, hit := range found[i].hits {
				if hit {
					found[i].score += math.Log(1 + float64(len(passages))/float64(seen[j]))
				}
			}
		}
	}
	slices.SortStableFunc(found, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.class, b.class), cmp.Compare(b.score, a.score))
	})
	result := make([]Found, len(found))
	for i, c := range found {
		result[i] = c.Found
	}
	return result
}

type place struct{ at, word int }

// densest is where the excerpt with the most different words begins.
func densest(places []place, words int) int {
	if len(places) == 0 {
		return 0
	}
	count := make([]int, words)
	best, distinct, first, end := 0, 0, places[0].at, 0
	for _, p := range places {
		for ; end < len(places) && places[end].at < p.at+excerptRunes-excerptLead; end++ {
			if count[places[end].word]++; count[places[end].word] == 1 {
				distinct++
			}
		}
		if distinct > best {
			best, first = distinct, p.at
		}
		if count[p.word]--; count[p.word] == 0 {
			distinct--
		}
	}
	return first
}

// eachWord reports every word with the rune position where it begins.
func eachWord(text string, visit func(word string, at int)) {
	begin, start, pos := -1, 0, 0
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			if begin < 0 {
				begin, start = i, pos
			}
		} else if begin >= 0 {
			visit(text[begin:i], start)
			begin = -1
		}
		pos++
	}
	if begin >= 0 {
		visit(text[begin:], start)
	}
}
