package inference

import (
	"strings"
	"testing"
)

func TestRules(t *testing.T) {
	for name, text := range tunable {
		if strings.Join(sentences(*text), "") != *text {
			t.Error("lost text of", name)
		}
	}
	got := sentences("One rule. Use e.g. CHF here. Ask why?\n\n# title\nLast.")
	if len(got) != 5 || got[1] != "Use e.g. CHF here. " || got[3] != "# title\n" {
		t.Fatalf("%q", got)
	}
	original := historyGuide
	defer func() { historyGuide = original }()
	var id, text string
	for _, r := range Rules() {
		if strings.HasPrefix(r.ID, "context:") && strings.HasPrefix(r.Text, "Reuse results.") {
			id, text = r.ID, r.Text
		}
	}
	if err := WithoutRules([]string{id}); err != nil || id == "" || strings.Contains(historyGuide, text) || len(original)-len(historyGuide) > len(text)+1 {
		t.Fatal(id, err)
	}
	for _, bad := range []string{"context", "context:0", "context:999", "research:1", "context:1x"} {
		if WithoutRules([]string{bad}) == nil {
			t.Error("accepted", bad)
		}
	}
}
