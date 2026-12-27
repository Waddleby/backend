package chat

import (
	"testing"

	"waddleby.local/waddleby/connector"
)

func TestEventSource(t *testing.T) {
	const slack = "https://studio.slack.com/archives/C7/p1234567890123456"
	for _, tc := range []struct{ source, resource, address, stored, want string }{
		{"google_0123456789abcdef", "mail:18c2f0a9b7d3e415", "mia+work@example.org", "", "[Open in Gmail](https://mail.google.com/mail/?authuser=mia%2Bwork%40example.org#all/18c2f0a9b7d3e415)"},
		{"google_0123456789abcdef", "mail:18c2f0a9b7d3e415", "", "", "[Open in Gmail](https://mail.google.com/mail/#all/18c2f0a9b7d3e415)"},
		{"google_0123456789abcdef", "calendar:18c2f0a9b7d3e415", "", "", ""},
		{"google_0123456789abcdef", "mail:a) [x](https://bad.example", "", "", ""},
		{"slack_0123456789abcdef", "slack:C7", "", slack, "[Open in Slack](" + slack + ")"},
	} {
		if got := eventLink(tc.source, tc.resource, tc.address, tc.stored); got != tc.want {
			t.Errorf("%s: %q", tc.resource, got)
		}
	}
	for link, keep := range map[string]bool{slack: true, slack + "?thread_ts=1234567800.000001&cid=C7": true, "http://studio.slack.com/archives/C7/p1": false, "https://slack.com.bad.example/archives/C7/p1": false, slack + ")[x](https://bad.example": false} {
		if got := (connector.Origin{Link: link}).Clean().Link; (got != "") != keep {
			t.Errorf("%s: %q", link, got)
		}
	}
	for raw, want := range map[string]string{
		"Slack C7 · mention from U7 at 1234567890.123456 · Mia Keller in #venue: @you can you confirm?":    "Mia Keller in #venue: you can you confirm?",
		"Slack C7 · mention from B7 at 1234567890.123456 · @you the booking page is down":                  "you the booking page is down",
		"Slack C7 · reaction_added by U7 :eyes: on message 1234567890.123456 by U1 · Mia Keller in #venue": "Reaction :eyes: added · Mia Keller in #venue",
		"events@example.org · Final quote": "events@example.org · Final quote",
	} {
		if got := readableEvent(raw); got != want {
			t.Errorf("got %q", got)
		}
	}
}
