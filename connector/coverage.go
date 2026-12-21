package connector

import (
	"errors"
	"strings"
	"time"
)

// A change can be rebuilt from a pinned resource after a sidecar crash.
// No message text, provider tokens or credentials belong in the manifest.
type Change struct {
	ID       string    `json:"id"`
	Resource string    `json:"resource"`
	Version  string    `json:"version"`
	At       time.Time `json:"at"`
	Priority bool      `json:"priority,omitempty"`
}

type Read struct {
	At       time.Time `json:"at"`
	From     time.Time `json:"from,omitzero"`
	Status   string    `json:"status"`
	Previous string    `json:"previous"`
	Next     string    `json:"next"`
	Expected []Change  `json:"expected"`
	Filtered int       `json:"filtered"`
}

type Checkpoint struct {
	Cursor    string     `json:"cursor"`
	At        time.Time  `json:"at,omitzero"`
	Resources []Resource `json:"resources,omitempty"`
	Expected  []Change   `json:"expected,omitempty"`
}

func (r Read) Valid(a Account) bool {
	if r.At.IsZero() || r.At.After(time.Now().Add(time.Minute)) || r.From.After(r.At) ||
		r.Filtered < 0 || r.Filtered > 1000000 || len(r.Next) > 8192 || len(r.Previous) > 8192 ||
		strings.ContainsRune(r.Next+r.Previous, 0) || len(r.Expected) > len(a.Resources) {
		return false
	}
	switch r.Status {
	case "baseline", "sample", "history", "reset":
	default:
		return false
	}
	_, err := Changes(a, r.Expected)
	return err == nil
}

func Changes(a Account, expected []Change) ([]Observation, error) {
	resources := make(map[string]Resource, len(a.Resources))
	for _, r := range a.Resources {
		resources[r.ID] = r
	}
	seen := map[string]bool{}
	events := make([]Observation, 0, len(expected))
	for _, c := range expected {
		r, ok := resources[c.Resource]
		if !ok || r.Version != c.Version || !label(c.ID) || seen[c.ID] || c.At.IsZero() {
			return nil, errors.New("invalid observation manifest")
		}
		seen[c.ID] = true
		delete(resources, c.Resource)
		text := a.ID + " · " + r.ID + " · " + r.State
		if r.Meeting != nil && r.Meeting.UnlistedReference {
			text += " An RSVP note mentions an address outside the current guest list. The owner organizes this event. The note and addresses are private. The intent is unverified."
		}
		events = append(events, Observation{ID: c.ID, Resource: c.Resource, Version: c.Version, At: c.At, Priority: c.Priority, Text: text})
	}
	return events, nil
}
