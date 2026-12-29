package evals

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// The graders outside Go must accept a stored good answer and refuse an empty
// one. A broken grader would throw out every model.
func TestGraders(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	t.Setenv("WADDLEBY_EVALS_ROOT", "..")
	for _, role := range []string{"call", "kite", "owl"} {
		cases, err := load(filepath.Join("models", "sets", role), nil)
		if err != nil {
			t.Fatal(err)
		}
		answers, err := readTrials(filepath.Join("models", "results", "2026-12", "answers", role+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		checked := 0
		for _, r := range answers {
			for _, c := range cases {
				if c.ID != r.Case || !r.Passed || c.Grader == "" || checked == 5 {
					continue
				}
				checked++
				if bad := c.checked(r.Parts[0]); len(bad) > 0 {
					t.Errorf("%s: a good answer fails: %v", c.ID, bad)
				}
				empty := r.Parts[0]
				empty.Reply, empty.Proposals, empty.Actions = "", nil, nil
				if len(c.checked(empty)) == 0 {
					t.Errorf("%s: an empty answer passes", c.ID)
				}
			}
		}
		if checked == 0 {
			t.Errorf("%s has no stored answers to check", role)
		}
	}
}
