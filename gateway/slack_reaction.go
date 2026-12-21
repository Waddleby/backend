package gateway

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"waddleby.local/waddleby/mcpclient"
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
}

func (m slackMessage) excerpt(limit int) string {
	if m.Subtype == "message_deleted" || m.Subtype == "tombstone" || !slackTS.MatchString(m.TS) {
		return ""
	}
	text := slackExcerpt(m.Text)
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
		if !route.threads || ctx.Err() != nil || time.Now().UnixMilli() < c.slack.retryAt.Load() || !c.current(route.target, route.rev) {
			return false
		}
		args.Set("channel", m.Item.Channel)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://slack.com/api/"+method+"?"+args.Encode(), nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+route.Token)
		response, err := noRedirect.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = response.Body.Close() }()
		if delay, ok := mcpclient.RetryAfter(response, time.Now()); ok {
			c.slack.retryAt.Store(delay.Until.UnixMilli())
		}
		return response.StatusCode == http.StatusOK && json.UnmarshalRead(io.LimitReader(response.Body, 512<<10), dst) == nil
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
