package home

import (
	"context"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	redacted = "[redacted]"
	private  = "[device not shared]"
)

const secretWords = `(?:password|passwd|passphrase|passcode|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|encryption[_-]?key|network[_-]?key|local[_-]?key|credential|authorization|signature|authsig|session[_-]?id|cookie|psk|webhook[_-]?id|user[_-]?code)`

var (
	secretKey = regexp.MustCompile(`(?i)` + secretWords + `|^(?:code|pin|key|auth)$|(?:^|[_.-])pass$`)
	dotted    = regexp.MustCompile(`[a-z0-9_]+(?:[.][a-z0-9_]+)+`)
	opaque    = regexp.MustCompile(`[A-Za-z0-9_+-]{24,}={0,2}`)

	// The order matters. A later rule must not cut a secret in half.
	secretText = []struct {
		find *regexp.Regexp
		with string
	}{
		{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]+-----.*?(?:-----END [A-Z ]+-----|$)`), redacted},
		{regexp.MustCompile(`(://)[^/\s@"']+@`), "${1}" + redacted + "@"},
		{regexp.MustCompile(`(?i)\b(bearer|basic|digest)\s+[A-Za-z0-9._~+/=-]{6,}`), "${1} " + redacted},
		{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}[.][A-Za-z0-9_-]+(?:[.][A-Za-z0-9_-]*)?`), redacted},
		{regexp.MustCompile(`(?i)((?:[\w.-]*` + secretWords + `\w*|\b(?:[\w.-]*[_.-])?pass)\\?["']?\s*[:=]\s*)(?:[bru]{0,2}\\?"[^"]*"|[bru]{0,2}\\?'[^']*'|[^\s,;&"'\])}]+)`), "${1}" + redacted},
		{regexp.MustCompile(`(?i)((?:["'](?:code|pin|key|auth)["']|\bpin)\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;&"'\])}]+)`), "${1}" + redacted},
		{regexp.MustCompile(`(?i)([?&][\w-]*(?:key|sig|auth|pass|code|sid)[\w-]*=)[^&\s"']+`), "${1}" + redacted},
		{regexp.MustCompile(`[\w.+-]+@[\w-]+[.][\w.-]+\w`), redacted},
	}
)

// A scrubber prepares text that Home Assistant did not write for others to
// read. It drops likely credentials and the IDs of devices that are not
// shared. It cannot recognize a private detail in free text.
type scrubber struct{ known, visible map[string]bool }

func (c *Client) scrubber(ctx context.Context, s *session) (scrubber, []registryEntry, error) {
	entries, err := s.entries(ctx)
	if err != nil {
		return scrubber{}, nil, err
	}
	var current []struct {
		ID string `json:"entity_id"`
	}
	if err := s.call(ctx, "get_states", nil, &current); err != nil {
		return scrubber{}, nil, err
	}
	known := make(map[string]bool, len(entries)+len(current))
	for _, e := range entries {
		known[e.ID] = true
	}
	for _, e := range current {
		known[e.ID] = true
	}
	return scrubber{known, c.scope().visible}, entries, nil
}

func (r scrubber) text(s string, limit int) string {
	// Cut generously first, so a huge message costs little, and again after.
	s = clip(s, 8*limit)
	for _, rule := range secretText {
		s = rule.find.ReplaceAllString(s, rule.with)
	}
	s = dotted.ReplaceAllStringFunc(s, r.mask)
	s = opaque.ReplaceAllStringFunc(s, func(word string) string {
		if random(word) {
			return redacted
		}
		return word
	})
	return clip(s, limit)
}

// mask replaces the entity in a dotted name. It can stand alone or, in a
// template, inside one such as states.sensor.desk.state.
func (r scrubber) mask(name string) string {
	parts := strings.Split(name, ".")
	for i := 0; i+1 < len(parts); i++ {
		if id := parts[i] + "." + parts[i+1]; r.known[id] && !r.visible[id] {
			parts = slices.Replace(parts, i, i+2, private)
		}
	}
	return strings.Join(parts, ".")
}

// random tells a key or token from a long snake_case name.
func random(word string) bool {
	var upper, lower, digit, other int
	hex := true
	for _, r := range word {
		switch {
		case unicode.IsDigit(r):
			digit++
		case unicode.IsUpper(r):
			upper++
		case unicode.IsLower(r):
			lower++
		default:
			other++
		}
		hex = hex && (r == '-' || strings.ContainsRune("0123456789abcdefABCDEF", r))
	}
	if digit == 0 || upper+lower == 0 {
		return false
	}
	return hex || upper > 1 && lower > 1 && digit > 1 || other == 0 && digit > 3
}

// value scrubs decoded JSON, including the names of its fields.
func (r scrubber) value(v any, limit int) any {
	switch x := v.(type) {
	case string:
		return r.text(x, limit)
	case []any:
		out := make([]any, 0, min(len(x), 20))
		for _, item := range x[:min(len(x), 20)] {
			out = append(out, r.value(item, limit))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, item := range x {
			if secretKey.MatchString(key) && item != nil {
				item = redacted
			} else {
				item = r.value(item, limit)
			}
			out[r.text(key, 100)] = item
		}
		return out
	}
	return v
}

func clip(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}

// answerLimit bounds one tool answer. Whatever does not fit is counted.
const answerLimit = 24 << 10

// fit keeps the first items that stay within the limit.
func fit[T any](items []T, limit int) (kept []T, omitted int) {
	size := 0
	for i, item := range items {
		data, err := json.Marshal(item)
		if size += len(data) + 1; err != nil || size > limit {
			return items[:i], len(items) - i
		}
	}
	return items, 0
}
