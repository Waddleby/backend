package agenttools

import (
	"slices"
	"strings"
	"testing"
)

func TestRankPassages(t *testing.T) {
	passages := []Passage{
		{"owner", "The trip needs a new date."},
		{"owner", "We dropped the ferry because the sea is rough in March."},
		{"Ferry", "Timetable for the island."},
		{"owner", "Book the restaurant for the trip."},
		{"assistant", strings.Repeat("Plain filler text about nothing. ", 40) + "The upstairs neighbours complained about noisy speakers."},
		{"owner", "Zürich hotels near the station, option B2."},
	}
	for query, want := range map[string][]int{
		"ferry":                       {2, 1}, // A title first, then the newest.
		"rough sea":                   {1},    // Every word, in any order.
		"why was the ferry cancelled": {1, 2}, // Other words around the same subject.
		"neighbour complaint trip":    {4},    // Two of three words beat one common word.
		"hotel Zürich":                {5},    // Another ending.
		"B2":                          {5},    // Too short for a subject, still literal.
		"what about the":              nil,    // Only filler words.
		"kayak":                       nil,    // A miss stays a miss.
		"trip":                        {0, 3}, // The order given is kept.
		"!!!":                         nil,
	} {
		var got []int
		for _, f := range RankPassages(query, passages) {
			got = append(got, f.Index)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q found %v, want %v", query, got, want)
		}
	}
	hit := RankPassages("complaint neighbours", passages)
	if len(hit) != 1 || !strings.Contains(string([]rune(passages[4].Body)[hit[0].Start-1:]), "upstairs neighbours") || hit[0].Start < 1000 {
		t.Fatal("excerpt misses the match", hit)
	}
	// Whatever ranks must also survive the preselection by stems.
	for _, query := range []string{"why was the ferry cancelled", "hotel Zürich", "B2", "planning"} {
		for _, stem := range SearchStems(query) {
			if stem == "" || !strings.HasPrefix(strings.ToLower(query), stem) && !strings.Contains(strings.ToLower(query), stem) {
				t.Error("unexpected stem", query, stem)
			}
		}
	}
}
