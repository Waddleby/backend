package agenttools

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	webAddress = regexp.MustCompile(`https?://[^\s<>"\x60\[\]]+`)
	tracking   = regexp.MustCompile(`([?&])utm_source=openai(&|#|[).,;:!?'*(]*$)`)
)

// Untracked removes the parameter that the provider adds to the addresses it
// cites. An address that would then lead to another host stays as it is.
func Untracked(text string) string {
	return webAddress.ReplaceAllStringFunc(text, func(raw string) string {
		clean := tracking.ReplaceAllStringFunc(raw, func(found string) string {
			if strings.HasSuffix(found, "&") {
				return found[:1]
			}
			return found[len("?utm_source=openai"):]
		})
		before, err := url.Parse(raw)
		after, failed := url.Parse(clean)
		if err != nil || failed != nil || before.Host != after.Host || before.User.String() != after.User.String() {
			return raw
		}
		return clean
	})
}

// Address cuts what a sentence or a Markdown link puts after an address.
// A bracket that the address opened itself belongs to it.
func Address(value string) string {
	value = strings.TrimRight(value, ",.;!?")
	for strings.HasSuffix(value, ")") && strings.Count(value, ")") > strings.Count(value, "(") {
		value = strings.TrimRight(strings.TrimSuffix(value, ")"), ",.;!?")
	}
	return value
}
