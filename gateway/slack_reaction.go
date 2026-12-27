package gateway

import (
	"cmp"
	"context"
	"net/url"
	"strings"
)

// Slack reaction envelopes identify a message, including a reply, by its
// exact timestamp. Never infer a thread from nearby channel traffic.
type slackMessage struct {
	TS      string `json:"ts"`
	Thread  string `json:"thread_ts"`
	Replies int    `json:"reply_count"`
	User    string `json:"user"`
	Text    string `json:"text"`
	Subtype string `json:"subtype"`
	// Older integrations have a name instead of a user.
	Username    string     `json:"username"`
	Attachments slackCards `json:"attachments"`
}

// said is the text with everything passed on. The card of an app only counts
// if the message has no words of its own.
func (m slackMessage) said() string {
	text := strings.TrimSpace(m.Text + " " + m.Attachments.forwarded())
	if text == "" && len(m.Attachments) > 0 {
		text = cmp.Or(m.Attachments[0].Fallback, m.Attachments[0].Text)
	}
	return slackExcerpt(text)
}

func (m slackMessage) excerpt(limit int) string {
	if m.Subtype == "message_deleted" || m.Subtype == "tombstone" || !slackTS.MatchString(m.TS) {
		return ""
	}
	text := m.said()
	if text == "" {
		return ""
	}
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit-3], "") + "…"
	}
	if slackID.MatchString(m.User) {
		return m.User + " · " + text
	}
	return text
}

// These two fixed lookups are available only to a matched Socket Mode
// delivery. No model-supplied URL, method, channel or query is accepted.
func (c *Service) reactionContext(ctx context.Context, route slackRoute, m slackEvent) string {
	read := func(method string, args url.Values, dst any) bool {
		args.Set("channel", m.Item.Channel)
		return route.threads && c.slackRead(ctx, route, method, args, dst)
	}
	var target struct {
		OK      bool         `json:"ok"`
		Channel string       `json:"channel"`
		Message slackMessage `json:"message"`
	}
	if !read("reactions.get", url.Values{"timestamp": {m.Item.TS}}, &target) || !target.OK || target.Channel != m.Item.Channel || target.Message.TS != m.Item.TS {
		return ""
	}
	msg := target.Message
	if m.ItemUser != "" && msg.User != "" && msg.User != m.ItemUser {
		return ""
	}
	parent := msg.Thread
	if parent == "" || parent == msg.TS {
		if msg.Replies == 0 {
			return ""
		}
		parent = msg.TS
	}
	if !slackTS.MatchString(parent) {
		return ""
	}
	parts := []string{"Thread " + parent}
	if text := msg.excerpt(830); text != "" {
		parts = append(parts, "Reacted to · "+text)
	}
	var page struct {
		OK       bool           `json:"ok"`
		Messages []slackMessage `json:"messages"`
	}
	if read("conversations.replies", url.Values{"ts": {parent}, "limit": {"4"}}, &page) && page.OK && len(page.Messages) > 0 && page.Messages[0].TS == parent {
		for i, item := range page.Messages {
			if i >= 4 || item.TS == msg.TS || i > 0 && item.Thread != parent {
				continue
			}
			label, limit := "Reply", 260
			if i == 0 {
				label, limit = "Parent", 690
			}
			if text := item.excerpt(limit); text != "" {
				parts = append(parts, label+" · "+text)
			}
		}
	}
	return slackExcerpt(strings.Join(parts, " | "))
}
