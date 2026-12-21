package connector

import (
	"regexp"
	"strings"
	"time"
)

// BookingFact is deliberately narrow. A subject or venue name alone never
// identifies an occurrence. Unresolved dates remain empty.
type BookingFact struct {
	Received  int64  `json:"received,omitempty"`
	Reference string `json:"reference"`
	Day       string `json:"day,omitempty"`
	Sender    string `json:"sender,omitempty"`
	Withdrawn bool   `json:"withdrawn,omitempty"`
	Excluded  bool   `json:"excluded,omitempty"`
}

var reference = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{3,47}$`)

func (b BookingFact) Valid(id string) bool {
	if !reference.MatchString(b.Reference) || !strings.ContainsAny(b.Reference, "0123456789") {
		return false
	}
	if b.Day != "" {
		if _, err := time.Parse(time.DateOnly, b.Day); err != nil {
			return false
		}
	}
	return strings.HasPrefix(id, "calendar:") && b.Sender == "" || strings.HasPrefix(id, "mail:") && (b.Sender == "" || label(b.Sender))
}
