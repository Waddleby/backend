package evals

import (
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// Correct answers must not fail on typography or on how a time is written.
func TestGradeEquivalentWording(t *testing.T) {
	if !containsAny(fold("I don’t have a price."), []string{"don't have"}) {
		t.Fatal("rejected a curly apostrophe")
	}
	now := time.Date(2030, 5, 20, 10, 0, 0, 0, time.FixedZone("", 2*60*60))
	want := map[string]any{"tool": "schedule_reminder", "at": "2h"}
	for at, ok := range map[string]bool{"2h": true, "120m": true, "2030-05-20T12:00:00+02:00": true, "2030-05-20T10:00:00Z": true, "2030-05-20T12:00:00Z": false, "3h": false, "soon": false} {
		if got := proposalMismatch(want, agenttools.Proposal{Tool: "schedule_reminder", At: at}, now) == ""; got != ok {
			t.Errorf("%s: accepted=%t", at, got)
		}
	}
}
