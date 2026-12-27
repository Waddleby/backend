package chat

import (
	"net/url"
	"regexp"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// sourceName is what the owner calls an account. The ID is an internal route
// and never belongs in text they read.
func sourceName(source, label string) string {
	if label != "" {
		return label
	}
	return connector.Capability(source).Name
}

func fromSource(source, label, text string) string {
	if name := sourceName(source, label); name != "" {
		return name + " · " + text
	}
	return text
}

var gmailResource = regexp.MustCompile(`^mail:([0-9a-f]{8,32})$`)

// eventLink opens the exact message. Clients already render Markdown links in
// briefs and messages. An event without an address stays plain text.
func eventLink(source, resource, address, stored string) string {
	if stored != "" {
		if strings.HasPrefix(stored, "https://app.t3.codes/") {
			return "[Open in T3 Code](" + stored + ")"
		}
		return "[Open in Slack](" + stored + ")"
	}
	if m := gmailResource.FindStringSubmatch(resource); m != nil && agenttools.Provider(source) == "google" {
		link := "https://mail.google.com/mail/"
		if address != "" {
			// Pick the right inbox when several accounts are signed in.
			link += "?authuser=" + url.QueryEscape(address)
		}
		return "[Open in Gmail](" + link + "#all/" + m[1] + ")"
	}
	return ""
}

func withLink(text, link string) string {
	if link == "" {
		return text
	}
	return text + " " + link
}

// withoutLink is what planners and repeat checks compare. An address is for the
// owner to open, never evidence.
func withoutLink(text string) string {
	text, _, _ = strings.Cut(text, " [Open in ")
	return text
}

// eventAddress is the SQL side of eventLink, for an event e.
const eventAddress = `e.connector,e.resource_id,coalesce((SELECT address FROM connector_accounts x WHERE x.id=e.connector AND x.account=e.account),''),e.link`

var slackReaction = regexp.MustCompile(`^Slack [A-Z0-9]+ · reaction_(added|removed) by [UW][A-Z0-9]+ :([^:]+): on message [0-9.]+(?: by [UW][A-Z0-9]+)?(?: · )?`)

// readableEvent drops the IDs that the header of a Slack observation keeps for
// later reads. The sender's name follows the header.
func readableEvent(text string) string {
	if slackAuthor.MatchString(text) {
		return strings.ReplaceAll(slackAuthor.ReplaceAllString(text, ""), "@", "")
	}
	return strings.TrimSuffix(slackReaction.ReplaceAllString(text, "Reaction :$2: $1 · "), " · ")
}
