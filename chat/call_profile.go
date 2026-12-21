package chat

import "strings"

// Only recognized structured traits cross into the call or voice description.
// Raw USER.md, examples and free-form writing instructions stay out.
type CallProfile struct {
	Name, Personality string
}

func VocalTraits(traits map[string]string) string {
	var parts []string
	if tone := map[string]string{
		"Professional": "Polished, measured and precise.",
		"Friendly":     "Warm and conversational.",
		"Candid":       "Direct and encouraging.",
		"Quirky":       "Playful and imaginative.",
		"Efficient":    "Crisp and straightforward.",
		"Cynical":      "Dry, understated wit.",
	}[traits["tone"]]; tone != "" {
		parts = append(parts, tone)
	}
	for _, pair := range []struct{ key, more, less string }{
		{"warmth", "Sound personable and reassuring.", "Use a neutral, matter-of-fact tone."},
		{"enthusiasm", "Use bright, energetic intonation.", "Keep the delivery even and calm."},
	} {
		switch traits[pair.key] {
		case "More":
			parts = append(parts, pair.more)
		case "Less":
			parts = append(parts, pair.less)
		}
	}
	switch traits["lead"] {
	case "A recommendation":
		parts = append(parts, "Confident and decisive.")
	case "What changed":
		parts = append(parts, "Measured and attentive, emphasizing key changes.")
	case "The trade-offs":
		parts = append(parts, "Thoughtful and balanced, with space between alternatives.")
	case "The answer":
		parts = append(parts, "Straight to the point.")
	}
	if len(parts) == 0 {
		return "Friendly, thoughtful and quietly confident."
	}
	return strings.Join(parts, " ")
}
func (c *CallProfile) applyVoiceOptions(n Note) {
	if n.Origin != "owner" || n.Category != "communication" || n.Disputed || n.Area != "" || n.Expires != nil {
		return
	}
	text, ok := strings.CutPrefix(n.Body, "Written replies\n")
	if !ok {
		return
	}
	keys := map[string]string{"Base style and tone": "tone", "Warmth": "warmth", "Enthusiasm": "enthusiasm", "Start replies with": "lead"}
	traits := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		label, value, ok := strings.Cut(line, ": ")
		if !ok || label == "Reply instructions" {
			break
		}
		if key := keys[label]; key != "" {
			traits[key] = strings.TrimSuffix(value, ".")
		}
	}
	c.Personality = VocalTraits(traits)
}
