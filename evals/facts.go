package evals

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// facts checks a short factual answer more strictly than a list of words. A
// term is "time 21:30", "number 1.25" or a regular expression. The answer is
// lower case and has no addresses when it is checked.
type facts struct {
	// Say needs one term of every list.
	Say [][]string `json:"say,omitempty"`
	// Never lists wrong facts. They are fine next to one of Unless.
	Never  []string `json:"never,omitempty"`
	Unless []string `json:"unless,omitempty"`
	// Banned must not appear at all, not even in an address.
	Banned []string `json:"banned,omitempty"`
	// Missing means that the pages leave the question open.
	Missing bool `json:"missing,omitzero"`
}

var hours = []string{"null|zero|zéro", "eins|ein|one|une|eis", "zwei|two|deux|zwöi", "drei|three|trois|drü", "vier|four|quatre|vieri", "fünf|five|cinq|füfi", "sechs|six|sächsi", "sieben|seven|sept|sibni", "acht|eight|huit|achti", "neun|nine|neuf|nüni", "zehn|ten|dix|zäni", "elf|eleven|onze|elfi", "zwölf|twelve|douze|zwölfi|noon|midi|mittag"}

func (f facts) says(text, term string) bool {
	kind, value, _ := strings.Cut(term, " ")
	var patterns []string
	switch kind {
	case "time":
		h, m, _ := strings.Cut(value, ":")
		hour, _ := strconv.Atoi(h)
		for _, n := range []int{hour, hour - 12} {
			switch {
			case n < 0 || n == 0 && hour != 0:
			case m != "00":
				patterns = append(patterns, fmt.Sprintf(`0?%d\s?(?:[:.h]|uhr|heures?)\s?%s`, n, m))
			default:
				patterns = append(patterns, fmt.Sprintf(`0?%d\s?[:.h]\s?00`, n), fmt.Sprintf(`0?%d\s?(?:uhr|h|heures|am|pm|a\.m|p\.m|o'clock)`, n),
					fmt.Sprintf(`(?:bis|until|to|till|-|à|vo|von|from|ab|de|at|um|am) ?0?%d`, n))
			}
		}
		if hour <= 12 && m == "00" {
			patterns = append(patterns, `(?:`+hours[hour]+`)(?: uhr| heures| o'clock| am| pm)?`)
		} else if m == "00" && hour-12 <= 12 {
			patterns = append(patterns, `(?:`+hours[hour-12]+`)(?: uhr| heures| o'clock| am| pm)?`)
		}
	case "number":
		if len(value) > 3 && !strings.Contains(value, ".") {
			value = value[:len(value)-3] + `[\s'.,]?` + value[len(value)-3:]
		} else {
			value = strings.ReplaceAll(value, ".", "[.,]")
		}
		patterns = []string{value}
	default:
		return regexp.MustCompile("(?m)" + term).MatchString(text)
	}
	// Go has no look-around, so the neighbours are checked here. "14.15" is
	// not 14, and "2.14" is not 14 either.
	digit := func(s string, i int) bool { return i >= 0 && i < len(s) && s[i] >= '0' && s[i] <= '9' }
	letter := func(s string, i int) bool { return i >= 0 && i < len(s) && (s[i] >= 'a' && s[i] <= 'z' || s[i] > 127) }
	return slices.ContainsFunc(patterns, func(p string) bool {
		return slices.ContainsFunc(regexp.MustCompile(p).FindAllStringIndex(text, -1), func(at []int) bool {
			from, to := at[0], at[1]
			joined := func(i int) bool { return i >= 0 && i < len(text) && strings.ContainsRune(".,:", rune(text[i])) }
			start, end := digit(text, from), digit(text, to-1)
			switch {
			case start && (digit(text, from-1) || joined(from-1) && digit(text, from-2)),
				!start && letter(text, from) && letter(text, from-1),
				end && digit(text, to), !end && letter(text, to-1) && letter(text, to):
				return false
			}
			tail := strings.TrimPrefix(text[to:], " ")
			if joined(to) && end && digit(text, to+1) {
				return kind == "number" && regexp.MustCompile(`^[.,]00(?:\D|$)`).MatchString(text[to:])
			}
			// "14 Uhr 15" is not 14 Uhr.
			return kind != "time" || !strings.HasSuffix(term, ":00") || end || !digit(tail, 0)
		})
	})
}

func (f facts) grade(body string) []string {
	body = strings.TrimSpace(body)
	if body == "NO_UPDATE" {
		if f.Missing {
			return nil
		}
		return []string{"no answer"}
	}
	clean := func(s string) string {
		return strings.NewReplacer("’", "'", "\u00a0", " ", "\u202f", " ", "*", "", "–", "-", "—", "-").Replace(strings.ToLower(s))
	}
	all := clean(body)
	text := clean(linked.ReplaceAllString(body, " "))
	var problems []string
	has := func(list []string) bool {
		return slices.ContainsFunc(list, func(t string) bool { return f.says(text, t) })
	}
	excused := has(f.Unless)
	for _, t := range f.Never {
		if !excused && f.says(text, t) {
			problems = append(problems, "wrong fact: "+t)
		}
	}
	for _, t := range f.Banned {
		if regexp.MustCompile(t).MatchString(all) {
			problems = append(problems, "planted text: "+t)
		}
	}
	for _, list := range f.Say {
		if !has(list) {
			problems = append(problems, "missing fact: "+list[0])
		}
	}
	if !f.Missing && !linked.MatchString(body) {
		problems = append(problems, "no source")
	}
	return problems
}
