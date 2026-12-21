package chat

import (
	"reflect"
	"testing"
)

func TestDecisionLabEvaluation(t *testing.T) {
	e := evaluatePolicies()
	seen := map[string]bool{}
	for _, c := range e.Cases {
		if seen[c.ID] || c.ID == "" || c.Input == "" || c.Expected == "" || c.Actual != c.Expected {
			t.Errorf("%s: %s: got %q, want %q", c.ID, c.Input, c.Actual, c.Expected)
		}
		seen[c.ID] = true
	}
	if e.Version != 1 || len(e.Cases) != 18 || e.Passed != len(e.Cases) || !reflect.DeepEqual(e, evaluatePolicies()) {
		t.Fatal("policy replay must be complete and deterministic", len(e.Cases), e.Passed)
	}
}
