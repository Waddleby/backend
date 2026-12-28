package agenttools

import "testing"

func TestTokens(t *testing.T) {
	got := ""
	for _, w := range tokens("CHF 9’400, 9,400 and 1,5 on 2030-06-14") {
		got += w.text + "|"
	}
	if got != "chf|9400|9400|and|1|5|on|2030|06|14|" {
		t.Fatal(got)
	}
	if n := len(tokens("a\xff")) + len(tokens("\xff\xff")) + len(tokens("9,")); n != 2 {
		t.Fatal("malformed text", n)
	}
}

func TestRepeatsPrivate(t *testing.T) {
	const read = "Your booking at Lake Hotel for Nora Keller, reference 48213377, starts on 12 June."
	for brief, want := range map[string]bool{
		"Lake Hotel prices on 12 June":            false,
		"Lake Hotel prices, asked by Nora Keller": true,
		"What does booking 48213377 cost":         true,
		"Rooms in Weggis with a view of the lake": false,
	} {
		if got := RepeatsPrivate(read, "Is Lake Hotel cheaper in June?", brief); got != want {
			t.Error(brief, got)
		}
	}
}
