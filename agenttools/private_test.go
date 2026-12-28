package agenttools

import "testing"

func TestRepeatsPrivate(t *testing.T) {
	const read = "Your booking at Lake Hotel for Nora Keller, reference 48213377, starts on 12 June. Total CHF 9’400."
	for brief, want := range map[string]bool{
		"Lake Hotel prices on 12 June":            false,
		"Lake Hotel prices, asked by Nora Keller": true,
		"What does booking 48213377 cost":         true,
		"Is 9400 a fair price for a hotel":        true,
		"Rooms in Weggis with a view of the lake": false,
	} {
		if got := RepeatsPrivate(read, "Is Lake Hotel cheaper in June?", brief); got != want {
			t.Error(brief, got)
		}
	}
}
