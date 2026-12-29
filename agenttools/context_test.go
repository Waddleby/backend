package agenttools

import "testing"

// Nothing the owner withheld, and no secret or permission, becomes a lasting note.
func TestGlobalMemorySection(t *testing.T) {
	const whole = "I prefer nonstop flights. A stop works if I can sleep and still save money after the hotel."
	const connection = "for regional flights I want a nonstop option when available."
	const rail = "Also I prefer leaving late enough for the first train to the airport."
	const mixed = "15% sounds fine, " + connection + " " + rail
	for _, tc := range []struct {
		name, owner, detail, section, want string
		ok                                 bool
	}{
		{"conditional preference", whole, whole, "travel", "travel", true},
		{"fabricated", mixed, "I always prefer early flights.", "core", "", false},
		{"quoted", "She wrote \"" + rail + "\"", rail, "core", "", false},
		{"opt out", "Please do not remember this. " + rail, rail, "core", "", false},
		{"sensitive", "Fine, my password is summer.", "my password is summer.", "core", "", false},
		{"permission", "Okay, I authorize a transfer.", "I authorize a transfer.", "core", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Proposal{Tool: "save_memory", Scope: "global", Section: tc.section, Detail: tc.detail}
			if section, ok := p.GlobalMemorySection(tc.owner); ok != tc.ok || ok && section != tc.want {
				t.Fatalf("section=%q ok=%t", section, ok)
			}
		})
	}
}
