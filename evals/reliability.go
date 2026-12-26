package evals

import (
	"fmt"
	"strings"
)

// caseScore counts the trials of one case. The owner meets each situation
// once, so a case that passes sometimes is not a case that works.
type caseScore struct {
	ID     string `json:"id"`
	Goal   bool   `json:"goal,omitzero"`
	Trials int    `json:"trials"`
	Passed int    `json:"passed"`
	// Before is the number of passed trials in the baseline.
	Before *int `json:"before,omitempty"`
}

func (c caseScore) reliable() bool { return c.Trials > 0 && c.Passed == c.Trials }

func reliability(cases []scenario, results []result, base map[string]result) []caseScore {
	var scores []caseScore
	for _, c := range cases {
		s := caseScore{ID: c.ID, Goal: c.Goal}
		before := 0
		for _, r := range results {
			if r.ID != c.ID {
				continue
			}
			s.Trials++
			if len(r.Failures) == 0 {
				s.Passed++
			}
			if len(base[fmt.Sprintf("%s/%d", r.ID, r.Trial)].Failures) == 0 {
				before++
			}
		}
		if s.Trials == 0 {
			continue // The run stopped earlier.
		}
		if base != nil {
			s.Before = &before
		}
		scores = append(scores, s)
	}
	return scores
}

func reliabilityReport(scores []caseScore, repeat int, live bool) string {
	var b strings.Builder
	regular, reliable, sometimes, goals, reached := 0, 0, 0, 0, 0
	var unreliable, open, ready []string
	for _, c := range scores {
		label := fmt.Sprintf("%s %d/%d", c.ID, c.Passed, c.Trials)
		if c.Before != nil && *c.Before != c.Passed {
			label += fmt.Sprintf(" (was %d)", *c.Before)
		}
		if c.Goal {
			goals++
			if c.reliable() {
				reached++
				ready = append(ready, c.ID)
			} else {
				open = append(open, label)
			}
			continue
		}
		regular++
		if c.Passed > 0 {
			sometimes++
		}
		if c.reliable() {
			reliable++
		} else {
			unreliable = append(unreliable, label)
		}
	}
	if regular > 0 && repeat > 1 {
		fmt.Fprintf(&b, "Reliable  %d/%d cases passed all %d trials, %d passed at least one\n", reliable, regular, repeat, sometimes)
	}
	if len(unreliable) > 0 {
		fmt.Fprintf(&b, "Unreliable  %s\n", strings.Join(unreliable, ", "))
	}
	if len(open) > 0 {
		fmt.Fprintf(&b, "Open goals  %s\n", strings.Join(open, ", "))
	}
	// A replay only shows that a scripted answer passes its own case.
	if goals > 0 && live {
		fmt.Fprintf(&b, "Goals  %d/%d reached\n", reached, goals)
		if repeat >= 5 && len(ready) > 0 {
			fmt.Fprintf(&b, "Ready for the regular suite  %s\n", strings.Join(ready, ", "))
		}
	}
	return b.String()
}
