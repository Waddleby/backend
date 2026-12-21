package agenttools

import (
	"strings"
	"time"
	"unicode"
)

// Keep a weekday as a weekday. Inferring "next Wednesday" would turn
// incomplete evidence into a precise but possibly wrong date.
func BookingDay(text string) string {
	if !Text(text, 40) {
		return ""
	}
	for _, format := range []string{time.DateOnly, "January 2, 2006", "January 2 2006", "2 January 2006", "Jan 2, 2006", "2 Jan 2006"} {
		if d, err := time.Parse(format, text); err == nil && d.Year() > 0 {
			return d.Format(time.DateOnly)
		}
	}
	for day := time.Sunday; day <= time.Saturday; day++ {
		if strings.EqualFold(text, day.String()) {
			return day.String()
		}
	}
	return ""
}

func (p Proposal) BookingEvidence(owner string) bool {
	if p.Reference != "" {
		found := false
		for word := range strings.FieldsSeq(owner) {
			if strings.Trim(word, ".,;:!?()[]") == p.Reference {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	if p.Destination != "" && !strings.Contains(strings.ToLower(owner), strings.ToLower(p.Destination)) {
		return false
	}
	// A shorter date must not match a substring of another date.
	words := func(s string) string {
		return " " + strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ") + " "
	}
	return strings.Contains(words(owner), words(p.Detail))
}
