package chat

import (
	"strings"
	"testing"
)

func TestVoicePresets(t *testing.T) {
	note := Note{Origin: "owner", Category: "communication", Body: "Written replies\nBase style and tone: Professional.\nWarmth: More.\nReply instructions: private data\nEnthusiasm: More."}
	var p CallProfile
	p.applyVoiceOptions(note)
	if !strings.Contains(p.Personality, "precise") || !strings.Contains(p.Personality, "personable") || strings.Contains(p.Personality, "energetic") || strings.Contains(p.Personality, "private") {
		t.Fatal("incorrect personality projection")
	}
	for _, n := range []Note{{Origin: "suggestion", Category: "communication", Body: note.Body}, {Origin: "owner", Category: "communication", Body: note.Body, Disputed: true}, {Origin: "owner", Category: "about", Body: note.Body}, {Origin: "owner", Category: "communication", Body: "Reply instructions: private\n" + note.Body}} {
		var q CallProfile
		q.applyVoiceOptions(n)
		if q != (CallProfile{}) {
			t.Fatal("unexpected voice override")
		}
	}
}
