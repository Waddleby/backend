package week

import (
	"context"
	"errors"
	"testing"
)

func TestReplay(t *testing.T) {
	calls := 0
	rows, err := Replay(t.Context(), func(_ context.Context, s string) (Assessment, error) { calls++; return Assessment{s, true}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 14 || calls != 3 {
		t.Fatalf("%d decisions, %d assessments", len(rows), calls)
	}
	for i, d := range rows {
		if i%2 == 0 && d.Outcome != "brief" {
			t.Errorf("missing brief %d", i)
		}
		if i%2 == 1 && i != 5 && (d.Outcome != "silent" || d.Assessed) {
			t.Errorf("noisy check %d", i)
		}
		if i > 0 && rows[i-1].NextCheck != d.At {
			t.Errorf("missed wake %d", i)
		}
	}
	if rows[4].Coverage != "partial" || rows[5].Reason != "coverage_restored" || rows[5].Outcome != "record" || rows[13].NextCheck != "" {
		t.Fatal("invalid recovery or end state")
	}
}
func TestUncertainAssessment(t *testing.T) {
	rows, err := Replay(t.Context(), func(context.Context, string) (Assessment, error) { return Assessment{"all clear", false}, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rows {
		if d.Assessed && (d.Coverage != "partial" || *d.Summary == "all clear") {
			t.Fatal(d)
		}
	}
}
func TestAbort(t *testing.T) {
	failure := errors.New("failed")
	rows, err := Replay(t.Context(), func(context.Context, string) (Assessment, error) { return Assessment{}, failure })
	if rows != nil || !errors.Is(err, failure) {
		t.Fatal("partial replay returned")
	}
}
