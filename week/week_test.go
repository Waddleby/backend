package week

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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
	// Clients ship the same trace.
	var got bytes.Buffer
	enc := json.NewEncoder(&got)
	enc.SetIndent("", "  ")
	want, err := os.ReadFile("../contracts/supplier-week.json")
	if err != nil || enc.Encode(rows) != nil || !bytes.Equal(got.Bytes(), want) {
		t.Fatal("contracts/supplier-week.json no longer matches", err)
	}
}
