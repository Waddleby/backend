package agenttools

import (
	"regexp"
	"strings"
	"time"
)

// NoteCategories lists every section a notebook can hold.
var NoteCategories = []string{"general", "travel", "lodging", "home", "work", "agenda", "delivery", "project", "decisions", "identity", "communication", "routines", "avoidance", "research", "example_prefer", "example_avoid", "about", "core", "conventions"}

// NoteExpiry turns the last local day a fact holds into the moment it ends.
func NoteExpiry(day string, now time.Time) (time.Time, bool) {
	last, err := time.ParseInLocation(time.DateOnly, day, now.Location())
	end := last.AddDate(0, 0, 1)
	return end, err == nil && end.After(now) && end.Before(now.AddDate(1, 0, 2))
}

// Words that point at the moment of writing, in the languages Pip is used in.
var momentary = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:` +
	`today(?:'s|’s)?|tonight|yesterday|tomorrow|recent|the (?:latest|last|current) (?:one|ones|update|updates|message|messages|brief)|(?:this|next|last) (?:week|weekend|month|time)|right now|for now|at the moment|` +
	`heute|gestern|morgen (?:früh|abend)|kürzlich\pL*|neulich|letzten? (?:nachrichten?|updates?|meldung\pL*)|(?:diese|nächste|letzte) woche|im moment|gerade (?:eben|jetzt)|vorerst|` +
	`aujourd['’]hui|hier soir|demain|récent\pL*|cette semaine|la semaine (?:prochaine|dernière)|en ce moment|pour l['’]instant|` +
	`oggi|ieri|domani|recent[ei]|questa settimana|per ora|al momento|` +
	`hoy|ayer|reciente\pL*|esta semana|por ahora|de momento` +
	`)(?:[^\pL]|$)`)

// A habit can name such a moment, as in "every morning, what is on today".
var habitual = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:every|each|whenever|when|always|jede[mnrs]?|immer|wenn|sobald|chaque|toujours|quand|lorsque|ogni|sempre|quando|cada|siempre|cuando)(?:[^\pL]|$)`)

// Momentary reports whether a sentence in a note may only make sense today. A
// lasting rule can use the same words, so treat this as a question and never
// as a verdict.
func Momentary(note string) bool {
	for sentence := range strings.FieldsFuncSeq(note, func(r rune) bool { return strings.ContainsRune(".!?;\n", r) }) {
		if momentary.MatchString(sentence) && !habitual.MatchString(sentence) {
			return true
		}
	}
	return false
}
