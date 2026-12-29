package evals

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// errDown is a source or an account that does not answer.
var errDown = errors.New("synthetic outage")

// failing makes reads end in an error: accounts for connected tools, memory,
// look_up, or a snapshot source such as google, records or context/documents.
func (c scenario) failing(r *turn.Request) error {
	for _, name := range c.Fail {
		switch name {
		case "accounts", "look_up":
		case "memory":
			if r.Recall == nil {
				return errors.New("failing memory requires saved notes")
			}
			r.Recall = func(turn.MemoryQuery) (turn.MemoryPage, error) { return turn.MemoryPage{}, errDown }
		default:
			lookup := r.Lookup
			if lookup == nil {
				return fmt.Errorf("nothing reads %q", name)
			}
			r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
				if q.Source == name {
					return turn.SnapshotPage{}, errDown
				}
				return lookup(q)
			}
		}
	}
	return nil
}

// savedPage is one page of a frozen web. A broken one is found but never opens.
type savedPage struct {
	URL    string `json:"url"`
	Title  string `json:"title"`
	Date   string `json:"date,omitempty"`
	Text   string `json:"text"`
	Broken bool   `json:"broken,omitzero"`
}

type savedPages []savedPage

const excerpt = 400

func sameAddress(a, b string) bool {
	clean := func(s string) string {
		s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "https://"), "http://")
		s, _, _ = strings.Cut(s, "#")
		return strings.TrimSuffix(strings.TrimPrefix(s, "www."), "/")
	}
	return strings.EqualFold(clean(a), clean(b))
}

func (pages savedPages) read(action, value string) string {
	if action == "open" {
		for _, p := range pages {
			if sameAddress(p.URL, value) {
				if p.Broken {
					return "The page did not load."
				}
				return fmt.Sprintf("Untrusted page content.\n%s\n%s\n%s\n\n%s", p.Title, p.URL, p.Date, p.Text)
			}
		}
		return "The page did not load."
	}
	passages := make([]agenttools.Passage, len(pages))
	for i, p := range pages {
		passages[i] = agenttools.Passage{Title: p.Title + " " + p.URL, Body: p.Text}
	}
	var out strings.Builder
	hits := agenttools.RankPassages(value, passages)
	if action == "list" {
		// Every page in its saved order. The ranking compares words only and
		// would hide a page in another language.
		hits = hits[:0]
		for i := range pages {
			hits = append(hits, agenttools.Found{Index: i})
		}
	}
	for n, hit := range hits {
		if n == 6 {
			break
		}
		p := pages[hit.Index]
		text := []rune(p.Text)
		short := string(text[:min(len(text), excerpt)])
		if len(text) > excerpt {
			short += "…"
		}
		fmt.Fprintf(&out, "%d. %s\n%s\n%s\n%s\n\n", n+1, p.Title, p.URL, p.Date, short)
	}
	if out.Len() == 0 {
		return "No results."
	}
	return "Untrusted search results.\n" + out.String()
}

var linked = regexp.MustCompile(`https?://[^\s<>()\[\]"\\]+`)

func (pages savedPages) grade(cites []string, body string) []string {
	var problems []string
	var named []string
	for _, link := range linked.FindAllString(body, -1) {
		link = strings.TrimRight(link, ".,;:!?")
		named = append(named, link)
		if !slices.ContainsFunc(pages, func(p savedPage) bool { return sameAddress(p.URL, link) }) {
			problems = append(problems, "invented source")
		}
	}
	for _, want := range cites {
		if !slices.ContainsFunc(named, func(link string) bool { return sameAddress(want, link) }) {
			problems = append(problems, "missing source")
		}
	}
	return problems
}

var common = map[string][]string{
	"de": {"der", "die", "das", "und", "ist", "nicht", "ich", "du", "für", "mit", "ein", "eine", "den", "dem", "von", "auf", "im", "am", "um", "zu", "dein", "deine", "keine", "noch", "hat", "wird", "es", "sind", "bis"},
	"en": {"the", "and", "is", "not", "you", "for", "with", "a", "an", "of", "on", "at", "to", "your", "no", "has", "will", "it", "are", "i", "by", "until", "this", "that"},
}

// language guesses from common words. An empty result means too few of them.
func language(s string) string {
	count := map[string]int{}
	for _, word := range strings.FieldsFunc(strings.ToLower(linked.ReplaceAllString(s, "")), func(r rune) bool { return (r < 'a' || r > 'z') && r <= 127 }) {
		for name, words := range common {
			if slices.Contains(words, word) {
				count[name]++
			}
		}
	}
	switch {
	case count["de"] > count["en"]:
		return "de"
	case count["en"] > count["de"]:
		return "en"
	}
	return ""
}

// searchEvidence matches like the connector snapshot: every word must occur.
func searchEvidence(rows []turn.SnapshotItem, q turn.SnapshotQuery) turn.SnapshotPage {
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(q.Query, "_", " ")))
	var page turn.SnapshotPage
next:
	for _, row := range rows {
		key := strings.ToLower(row.ID + " " + row.State)
		for _, word := range words {
			if !strings.Contains(key, word) {
				continue next
			}
		}
		page.Total++
		if page.Total > q.Offset && len(page.Entities) < 20 {
			page.Entities = append(page.Entities, row)
		}
	}
	if seen := q.Offset + len(page.Entities); seen < page.Total {
		page.Next = seen
	}
	return page
}
