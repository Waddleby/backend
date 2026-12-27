package gateway

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/connector"
)

// Messages before an event, besides the start of its thread.
const slackEarlier = 4

// earlier reads what came right before a message to the owner, oldest first.
// “Can you take a look?” means little without it. A slow or refused read
// leaves the context out and never delays the event.
func (c *Service) earlier(ctx context.Context, r slackRoute, m slackEvent) []slackMessage {
	at, ok := slackTime(m.TS)
	if !ok || m.Type != "message" {
		return nil
	}
	read := func(method string, since time.Duration, limit int, args url.Values) ([]slackMessage, bool) {
		var page struct {
			OK       bool           `json:"ok"`
			More     bool           `json:"has_more"`
			Messages []slackMessage `json:"messages"`
		}
		args.Set("channel", m.Channel)
		args.Set("latest", m.TS)
		args.Set("limit", strconv.Itoa(limit))
		if since > 0 {
			args.Set("oldest", fmt.Sprintf("%d.000000", at.Add(-since).Unix()))
		}
		if !c.slackRead(ctx, r, method, args, &page) || !page.OK {
			return nil, false
		}
		return page.Messages, !page.More
	}
	if m.Thread == "" || m.Thread == m.TS {
		// A channel lists its newest messages first.
		found, _ := read("conversations.history", 24*time.Hour, slackEarlier, url.Values{})
		slices.Reverse(found)
		return found
	}
	if !r.threads {
		return nil
	}
	// A thread lists its oldest messages first, so a full page would miss the
	// latest ones. Look at a shorter time in a busy thread.
	var found []slackMessage
	for _, since := range []time.Duration{24 * time.Hour, time.Hour} {
		if page, all := read("conversations.replies", since, 100, url.Values{"ts": {m.Thread}}); all {
			found = page
			break
		}
	}
	found = slices.DeleteFunc(found, func(s slackMessage) bool { return s.TS != m.Thread && s.Thread != m.Thread })
	if len(found) == 0 || found[0].TS != m.Thread {
		if root, _ := read("conversations.replies", 0, 1, url.Values{"ts": {m.Thread}}); len(root) > 0 && root[0].TS == m.Thread {
			found = append(root[:1:1], found...)
		}
	}
	if len(found) > slackEarlier+1 {
		found = append(found[:1:1], found[len(found)-slackEarlier:]...)
	}
	return found
}

// said makes earlier messages readable. They stay apart from the event, so
// nobody takes an old question or promise for a new one.
func (d slackDetail) said(messages []slackMessage, m slackEvent, owner string) []connector.Said {
	at, _ := slackTime(m.TS)
	var out []connector.Said
	for _, s := range messages {
		switch s.Subtype {
		case "", "file_share", "thread_broadcast", "me_message", "bot_message":
		default:
			continue
		}
		text := d.readable(s.said(), owner)
		sent, ok := slackTime(s.TS)
		if !ok || text == "" || s.TS == m.TS {
			continue
		}
		from := "you"
		if s.User != owner {
			from = cmp.Or(d.names[s.User], slackName(s.Username), "someone")
		}
		limit := 400
		if s.TS == m.Thread {
			limit = 600
		}
		out = append(out, connector.Said{From: from, Ago: ago(at.Sub(sent)), Text: clip(strings.Join(strings.Fields(text), " "), limit)})
	}
	return out
}

func ago(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}
