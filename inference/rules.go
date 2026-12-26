package inference

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The prompts whose rules can be tested one at a time. Output formats and the
// safety rules of private jobs stay out.
var tunable = map[string]*string{
	"assistant": &instructions, "chat-base": &chatBase, "context": &historyGuide, "interactive": &toolInstructions,
	"memory": &recallInstructions, "reads": &readGuideInstructions, "roles": &roleSkills, "screen": &screenInstructions,
}

// Rule is one sentence of a prompt.
type Rule struct{ ID, Text string }

// Rules lists the sentences of the tunable prompts in order.
func Rules() []Rule {
	var all []Rule
	for _, name := range slices.Sorted(maps.Keys(tunable)) {
		for i, s := range sentences(*tunable[name]) {
			all = append(all, Rule{fmt.Sprintf("%s:%d", name, i+1), strings.TrimSpace(s)})
		}
	}
	return all
}

// WithoutRules removes sentences for one evaluation process. It is never
// called by a service. Numbers refer to the unchanged prompts.
func WithoutRules(ids []string) error {
	drop := map[string]map[int]bool{}
	for _, id := range ids {
		name, number, _ := strings.Cut(id, ":")
		text, ok := tunable[name]
		var n int
		if _, err := fmt.Sscanf(number, "%d", &n); !ok || err != nil || fmt.Sprint(n) != number || n < 1 || n > len(sentences(*text)) {
			return fmt.Errorf("unknown rule %q, see --rules", id)
		}
		if drop[name] == nil {
			drop[name] = map[int]bool{}
		}
		drop[name][n] = true
	}
	for name, numbers := range drop {
		var kept strings.Builder
		for i, s := range sentences(*tunable[name]) {
			if !numbers[i+1] {
				kept.WriteString(s)
			} else if strings.HasSuffix(s, "\n") {
				kept.WriteString("\n")
			}
		}
		*tunable[name] = kept.String()
	}
	return nil
}

// sentences splits text without losing a byte, so that joining the parts
// gives the original. Headings and list items count as sentences.
func sentences(text string) []string {
	var parts []string
	start := 0
	cut := func(end int) {
		if strings.TrimSpace(text[start:end]) == "" && len(parts) > 0 {
			parts[len(parts)-1] += text[start:end]
		} else if end > start {
			parts = append(parts, text[start:end])
		}
		start = end
	}
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\n':
			cut(i + 1)
		case text[i] == ' ' && i > 1 && strings.ContainsRune(".?!", rune(text[i-1])) && i+1 < len(text) && (text[i+1] >= 'A' && text[i+1] <= 'Z' || text[i+1] == '`'):
			// “e.g. CHF” and initials do not end a sentence.
			word := text[strings.LastIndexAny(text[:i-1], " \n(")+1 : i-1]
			if len(word) > 1 && !strings.Contains(word, ".") {
				cut(i + 1)
			}
		}
	}
	cut(len(text))
	return parts
}
