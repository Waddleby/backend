package discord

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"waddleby.local/waddleby/connector"
)

// Convert on the receiving side so the queue never stores a full Discord
// envelope, an attachment URL, a quoted message or an unselected conversation.
func (c *Client) observations(e *discordgo.Event, now time.Time) []connector.Event {
	if c.disabled {
		return nil
	}
	var events []connector.Event
	emit := func(channel, guild, id, kind, revision, text string, at time.Time, priority bool) {
		ch, ok := c.channels[channel]
		if c.limit && (!ok || ch.GuildID != guild) {
			return
		}
		if c.follow {
			if c.notifications == nil || !ValidSnowflake(channel) || !c.notifications.matched[id] {
				return
			}
		} else if !ok || ch.GuildID != guild {
			return
		}
		if !ValidSnowflake(id) {
			return
		}
		key := digest(c.user, channel, id, kind, revision)
		item := connector.Observation{
			ID: key, Resource: "discord:" + channel, Version: key, At: at, Priority: priority,
			// Neither a direct message nor a mention or reply.
			Later: guild != "" && !priority,
			Text:  fmt.Sprintf("Discord %s · message %s%s", kind, id, text),
		}
		event := connector.Event{ID: key, Text: "Discord update", Items: []connector.Observation{item}}
		if event.Valid() {
			events = append(events, event)
		}
	}
	message := func(m *discordgo.Message, edit bool) {
		if m == nil || m.Author == nil || !ValidSnowflake(m.Author.ID) || m.Author.ID == c.user || !c.follow && (m.Author.Bot || m.WebhookID != "") {
			return
		}
		kind, at := "message", m.Timestamp
		if edit {
			// Discord also sends partial updates when embeds finish loading.
			if m.EditedTimestamp == nil {
				return
			}
			kind, at = "edit", *m.EditedTimestamp
		}
		if at.IsZero() {
			return
		}
		if c.follow {
			if c.limit {
				ch, ok := c.channels[m.ChannelID]
				if !ok || ch.GuildID != m.GuildID {
					return
				}
			}
			n := c.notifications
			if n == nil || !n.matches(m, now) || (edit && !n.matched[m.ID]) {
				return
			}
			if !edit && ValidSnowflake(m.ID) {
				n.remember(m.ID)
			}
		}
		body := clip(m.Content)
		if len(m.Attachments) > 0 {
			body += " [attachment]"
		}
		if strings.TrimSpace(body) == "" {
			return
		}
		mentioned := slices.ContainsFunc(m.Mentions, func(u *discordgo.User) bool { return u != nil && u.ID == c.user })
		reply := m.ReferencedMessage != nil && m.ReferencedMessage.Author != nil && m.ReferencedMessage.Author.ID == c.user
		emit(m.ChannelID, m.GuildID, m.ID, kind, at.UTC().Format(time.RFC3339Nano), " · from "+m.Author.ID+"\n"+body, at, mentioned || reply)
	}
	reaction := func(r *discordgo.MessageReaction, kind string) {
		if r == nil || !ValidSnowflake(r.UserID) || r.UserID == c.user {
			return
		}
		rev := fmt.Sprintf("%d/%s/%s/%s", e.Sequence, r.UserID, r.Emoji.ID, r.Emoji.Name)
		emit(r.ChannelID, r.GuildID, r.MessageID, kind, rev, " · from "+r.UserID+" · "+clip(r.Emoji.Name), now, false)
	}
	switch v := e.Struct.(type) {
	case *discordgo.MessageCreate:
		message(v.Message, false)
	case *discordgo.MessageUpdate:
		message(v.Message, true)
	case *discordgo.MessageDelete:
		if v.Message != nil {
			emit(v.ChannelID, v.GuildID, v.ID, "deletion", "", "", now, false)
		}
	case *discordgo.MessageDeleteBulk:
		for _, id := range v.Messages {
			emit(v.ChannelID, v.GuildID, id, "deletion", "", "", now, false)
		}
	case *discordgo.MessageReactionAdd:
		reaction(v.MessageReaction, "reaction added")
	case *discordgo.MessageReactionRemove:
		reaction(v.MessageReaction, "reaction removed")
	}
	return events
}

// Bound even worst-case JSON escaping and keep valid UTF-8.
func clip(text string) string {
	if len(text) > 1600 {
		text = strings.ToValidUTF8(text[:1600], "") + "…"
	}
	return strings.ReplaceAll(text, "\x00", "")
}
