package chat

import (
	"strings"
	"testing"
)

func TestSetupEvidenceBoundary(t *testing.T) {
	e := setupEvidence{
		Priority: setupAnswer{Question: "What should I track?", Answer: "Promises from calls and chats."},
		Guidance: setupAnswer{Question: "When should I interrupt?", Answer: "Only for urgent issues."},
		Style:    setupAnswer{Question: "How should I reply?", Answer: "Your train is delayed. Here are alternatives."},
		Selected: "Written replies\nBase style and tone: Friendly.\nStart replies with: The trade-offs.",
	}
	const valid = `{"memories":[{"source":"priority","quote":"Promises from calls and chats.","category":"conventions","fact":"Track commitments made during calls and chats."}]}`
	notes, err := e.memories(valid)
	if err != nil || len(notes) != 1 {
		t.Fatal("lost a supported preference", err)
	}
	for _, bad := range []string{
		strings.Replace(valid, "Track commitments made during calls and chats.", "promises from calls and chats", 1),
		strings.Replace(valid, "priority", "style", 1),
		strings.Replace(valid, "Promises from calls and chats.", "Your train is delayed.", 1),
		strings.Replace(valid, "conventions", "identity", 1),
		`{"memories":[],"action":"send"}`,
	} {
		if _, err := e.memories(bad); err == nil {
			t.Fatal("unsafe or verbatim memory accepted")
		}
	}
	style, rules, err := e.preferences(`{"moves":["impact","options","brief"],"attention":[]}`)
	if err != nil || len(rules) > 0 || !strings.Contains(style, e.Selected) || !strings.Contains(style, "Level of detail: Brief.") {
		t.Fatal("owner settings did not win", err)
	}
	for _, bad := range []string{
		`{"moves":[],"attention":[{"area":"work","mode":"work","quote":"Only for urgent issues."}]}`,
		`{"moves":["send"],"attention":[]}`,
		`{"moves":[],"attention":[],"permissions":"allow"}`,
	} {
		if _, _, err := e.preferences(bad); err == nil {
			t.Fatal("unsupported setting accepted")
		}
	}
}
