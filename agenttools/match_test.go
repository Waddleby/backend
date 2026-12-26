package agenttools

import (
	"slices"
	"testing"
)

func TestMatchNotes(t *testing.T) {
	notes := []string{
		"I prefer window seats on trains.",
		"No dairy in anything you suggest for dinner.",
		"I work from the Bern office on Mondays.",
		"Hotels should be quiet and near the station.",
		"Ich esse keine Milchprodukte.",
		"I like meetings before lunch.",
	}
	for query, want := range map[string][]int{
		"train seat preference":            {0},
		"dinner rules":                     {1},
		"which hotel near a train station": {3, 0},
		"offices":                          {2},
		"Milchprodukte beim Essen":         {4},
		"please tell me what I like":       nil,
		"insurance":                        nil,
		"":                                 nil,
	} {
		var got []int
		for _, m := range MatchNotes(query, notes) {
			got = append(got, m.Index)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", query, got, want)
		}
	}
	if !SameNote("Keep hotels quiet and near the station.", notes[3]) || SameNote("Hotels should be cheap and near the beach.", notes[3]) || SameNote("Trains.", notes[0]) {
		t.Error("same note")
	}
	if sameWord("interrupt", "interest") || sameWord("arbeitszeit", "arbeitstag") || !sameWord("vacation", "vacations") {
		t.Error("word forms")
	}
}
