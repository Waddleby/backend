package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/slack-go/slack"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

// Narrow Web API operations. Names, scope, and the projection returned to
// the model are fixed here. Socket Mode carries events, never tool arguments.
var slackTools = []toolSpec{
	{"slack_list_user_channels", "allow", "List up to 20 joined conversations. Default kind channels. Use dm for one-to-one DMs or group for group DMs. Pass the returned cursor for another page.", "kind cursor"},
	{"slack_read_channel", "allow", "Read the eight most recent messages in a channel or DM. Use a channel_id from the conversation list or an event. For replies read the thread.", "channel_id! cursor"},
	{"slack_read_thread", "allow", "Read a thread page in order. Use the root message_ts, or a reply’s thread_ts as message_ts. Pass the cursor for later replies.", "channel_id! message_ts! cursor"},
	{"slack_read_user_profile", "allow", "Resolve a Slack user ID to a name, title and time zone. Contact details are omitted.", "user_id!"},
	{"slack_get_reactions", "allow", "Check emoji counts and a sample of user IDs for a specific message. Use the exact message_ts, including for a reply.", "channel_id! message_ts!"},
	{"slack_send_message", "ask", "Propose a plain text message to one channel or existing DM. Supply thread_ts to reply to a thread. Requires approval of the destination and exact text before sending.", "channel_id! thread_ts text!"},
}

func slackArgs(tool, raw string) (map[string]string, error) {
	var fields map[string]string
	if json.Unmarshal([]byte(raw), &fields) != nil || fields == nil {
		return nil, errDenied
	}
	for _, spec := range slackTools {
		if spec.name != tool {
			continue
		}
		count := 0
		for field := range strings.FieldsSeq(spec.fields) {
			key := strings.TrimSuffix(field, "!")
			value, ok := fields[key]
			if !ok {
				if key != field {
					return nil, errDenied
				}
				continue
			}
			count++
			if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) {
				return nil, errDenied
			}
			switch key {
			case "channel_id":
				if !slackID.MatchString(value) || !strings.Contains("CDG", value[:1]) {
					return nil, errDenied
				}
			case "user_id":
				if !slackID.MatchString(value) || !strings.Contains("UW", value[:1]) {
					return nil, errDenied
				}
			case "message_ts", "thread_ts":
				if !slackTS.MatchString(value) {
					return nil, errDenied
				}
			case "text":
				if len(value) > 3000 {
					return nil, errDenied
				}
			case "kind":
				if !slices.Contains([]string{"channels", "dm", "group"}, value) {
					return nil, errDenied
				}
			case "cursor":
				if len(value) > 512 || strings.ContainsAny(value, "\r\n") {
					return nil, errDenied
				}
			default:
				return nil, errDenied
			}
		}
		if count == len(fields) {
			return fields, nil
		}
	}
	return nil, errDenied
}

func slackToolError(err error) error {
	if delay, ok := errors.AsType[*slack.RateLimitedError](err); ok {
		return turn.GatewayDelay{Until: time.Now().Add(delay.RetryAfter)}
	}
	switch err.Error() {
	case "account_inactive", "invalid_auth", "token_revoked", "token_expired":
		return mcpclient.ErrSignIn
	case "missing_scope", "not_in_channel", "access_denied":
		return mcpclient.ErrAccessDenied
	}
	return mcpclient.TransportError(err)
}

func (c *Service) executeSlack(ctx context.Context, t target, p policy, q turn.ToolQuery) (string, error) {
	a, err := slackArgs(q.Tool, q.Arguments)
	if err != nil || ctx.Err() != nil || !c.current(t, p.Rev) {
		return "", errDenied
	}
	client := slack.New(t.Token, slack.OptionHTTPClient(noRedirect))
	channel, ts := a["channel_id"], a["message_ts"]
	switch q.Tool {
	case "slack_list_user_channels":
		types := []string{"public_channel", "private_channel"}
		switch a["kind"] {
		case "dm":
			types = []string{"im"}
		case "group":
			types = []string{"mpim"}
		}
		channels, next, err := client.GetConversationsForUserContext(ctx, &slack.GetConversationsForUserParameters{Types: types, Limit: 20, ExcludeArchived: true, Cursor: a["cursor"]})
		if err != nil {
			return "", slackToolError(err)
		}
		var items []map[string]any
		for _, x := range channels[:min(20, len(channels))] {
			items = append(items, map[string]any{"channel_id": x.ID, "name": x.Name, "user_id": x.User, "external": x.IsExtShared, "private": x.IsPrivate})
		}
		return encode(map[string]any{"channels": items, "cursor": next})
	case "slack_read_channel", "slack_read_thread":
		params := slack.GetConversationHistoryParameters{ChannelID: channel, Cursor: a["cursor"], Limit: 8}
		var page *slack.GetConversationHistoryResponse
		if q.Tool == "slack_read_channel" {
			page, err = client.GetConversationHistoryContext(ctx, &params)
		} else {
			page, err = client.GetConversationRepliesContext(ctx, &slack.GetConversationRepliesParameters{GetConversationHistoryParameters: params, Timestamp: ts})
		}
		if err != nil {
			return "", slackToolError(err)
		}
		var rows []map[string]any
		for _, m := range page.Messages[:min(len(page.Messages), 8)] {
			if m.SubType == "message_deleted" || m.SubType == "tombstone" {
				continue
			}
			if ts != "" && m.Timestamp != ts && m.ThreadTimestamp != ts {
				continue
			}
			text := m.Text
			if len(text) > 640 {
				text = strings.ToValidUTF8(text[:637], "") + "…"
			}
			row := map[string]any{"message_ts": m.Timestamp, "user_id": m.User, "text": text}
			var quoted []string
			for _, a := range m.Attachments {
				if a.IsMsgUnfurl && a.Text != "" {
					quoted = append(quoted, a.AuthorName+": "+a.Text)
				}
			}
			if len(quoted) > 0 {
				row["quoted"] = clip(strings.Join(quoted, " | "), 640)
			}
			if m.ThreadTimestamp != "" {
				row["thread_ts"] = m.ThreadTimestamp
			}
			if m.ReplyCount > 0 {
				row["replies"] = m.ReplyCount
			}
			rows = append(rows, row)
		}
		return encode(map[string]any{"channel_id": channel, "messages": rows, "cursor": page.ResponseMetaData.NextCursor})
	case "slack_get_reactions":
		item, err := client.GetReactionsContext(ctx, slack.NewRefToMessage(channel, ts), slack.GetReactionsParameters{})
		if err != nil {
			return "", slackToolError(err)
		}
		rows := item.Reactions[:min(20, len(item.Reactions))]
		for i, r := range rows {
			rows[i].Users = r.Users[:min(5, len(r.Users))]
		}
		return encode(map[string]any{"reactions": rows, "total": len(item.Reactions)})
	case "slack_read_user_profile":
		user, err := client.GetUserInfoContext(ctx, a["user_id"])
		if err != nil {
			return "", slackToolError(err)
		}
		if user.ID != a["user_id"] {
			return "", errDenied
		}
		return encode(map[string]string{"user_id": user.ID, "name": user.RealName, "display_name": user.Profile.DisplayName, "time_zone": user.TZ, "title": user.Profile.Title})
	case "slack_send_message":
		opts := []slack.MsgOption{slack.MsgOptionText(a["text"], true), slack.MsgOptionDisableLinkUnfurl(), slack.MsgOptionDisableMediaUnfurl(), slack.MsgOptionDisableMarkdown()}
		if thread := a["thread_ts"]; thread != "" {
			opts = append(opts, slack.MsgOptionTS(thread))
		}
		dest, sent, err := client.PostMessageContext(ctx, channel, opts...)
		if err != nil {
			return "", slackToolError(err)
		}
		if dest != channel || !slackTS.MatchString(sent) {
			return "", mcpclient.ErrUnavailable
		}
		return encode(map[string]string{"channel_id": dest, "message_ts": sent})
	}
	return "", errDenied
}

func slackApproval(tool string, read bool, card *connector.ApprovalCard, values connector.ApprovalFields) {
	if tool == "slack_send_message" {
		card.Title = "Send message"
		card.Confirm = card.Title
		card.Reject = "Don’t send"
		card.Effect = "This message will be sent from your account."
		values.Show(card, "Channel", "channel_id")

		values.Show(card, "Thread", "thread_ts")
		values.Show(card, "Message", "text")
	}
}
