package discord

import (
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

func TestDiscordPreferences(t *testing.T) {
	p, channels, err := PreferencesFor(map[string]any{"acknowledge": true})
	if err != nil || !p.Events || len(channels) != 0 || !p.Anywhere() || len(p.Tools()) != 2 || !p.Tools()[0].Read || p.Tools()[1].Read {
		t.Fatal("when omitted, filters must follow Discord and allow proposals only")
	}
	p, channels, err = PreferencesFor(map[string]any{"acknowledge": true, "events": false, "sendTo": []string{"25/77"}})
	if err != nil || p.Events || len(channels) != 1 || !channels[0].AllowSend || len(p.Channels) != 0 {
		t.Fatal("send list changed monitoring")
	}
	if p.Anywhere() {
		t.Fatal("a send list must narrow proposals")
	}
	p, channels, err = PreferencesFor(map[string]any{"acknowledge": true, "propose": false, "channels": []string{"25/77"}, "sendTo": []string{"25/77"}})
	if err != nil || p.Anywhere() || len(p.Tools()) != 0 || len(channels) != 1 || channels[0].AllowSend {
		t.Fatal("proposals were not turned off")
	}
	if _, _, err := PreferencesFor(map[string]any{"acknowledge": true, "channels": []string{"25/77"}, "sendTo": []string{"20/77"}}); err == nil {
		t.Fatal("wrong server accepted")
	}
}

func TestFollowNotifications(t *testing.T) {
	now := time.Now()
	c, err := New(Config{UserID: "100", AcknowledgeRisk: true}, ack, nil)
	if err != nil {
		t.Fatal(err)
	}
	guild := &dg.Guild{ID: "10", DefaultMessageNotifications: dg.MessageNotificationsOnlyMentions, Channels: []*dg.Channel{{ID: "11", ParentID: "12"}}}
	ready := &dg.Ready{Guilds: []*dg.Guild{guild}, MergedMembers: [][]*dg.Member{{{UserID: "100", Roles: []string{"30"}}}}}
	n := preferences("100", ready)
	c.notifications = n
	m := &dg.Message{ID: "900", ChannelID: "20", Timestamp: now, Content: "A message", Author: &dg.User{ID: "200"}}
	check := func(reason string, want bool) {
		t.Helper()
		list := c.observations(&dg.Event{Struct: &dg.MessageCreate{Message: m}}, now)
		if (len(list) == 1) != want {
			t.Fatalf("%s got %d, want match %v", reason, len(list), want)
		}
	}
	check("direct message", true)
	n.update(&dg.RelationshipAdd{Relationship: &dg.Relationship{ID: "200", Type: dg.RelationshipBlocked}})
	check("blocked", false)
	n.update(&dg.RelationshipRemove{Relationship: &dg.Relationship{ID: "200"}})
	n.settings(&dg.UserGuildSettings{ChannelOverrides: []*dg.UserGuildSettingsChannelOverride{{ChannelID: "20", Muted: true}}})
	check("muted DM", false)
	m.ChannelID = "21"
	check("other DM", true)
	m.ChannelID = "11"
	m.GuildID = "10"
	check("mentions only", false)
	m.Mentions = []*dg.User{{ID: "100"}}
	check("direct mention", true)
	m.Mentions = nil
	m.MentionRoles = []string{"30"}
	check("owner role", true)
	n.update(&dg.UserGuildSettingsUpdate{UserGuildSettings: &dg.UserGuildSettings{GuildID: "10", Version: 2, MessageNotifications: dg.NotificationLevelInherit, SuppressRoles: true, SuppressEveryone: true}})
	check("role suppression", false)
	m.MentionRoles = nil
	m.MentionEveryone = true
	check("everyone suppression", false)
	m.MentionEveryone = false
	n.settings(&dg.UserGuildSettings{GuildID: "10", Version: 1})
	check("ignore stale settings", false)
	until := now.Add(time.Minute)
	n.settings(&dg.UserGuildSettings{GuildID: "10", Version: 3, MessageNotifications: dg.NotificationLevelNoMessages, ChannelOverrides: []*dg.UserGuildSettingsChannelOverride{
		{ChannelID: "12", MessageNotifications: dg.NotificationLevelInherit, Muted: true, MuteConfig: &dg.MuteConfig{EndTime: &until}},
		{ChannelID: "11", MessageNotifications: dg.NotificationLevelAllMessages},
	}})
	check("muted category", false)
	now = until.Add(time.Second)
	check("expired mute and channel override", true)
	m.Flags = dg.MessageFlagsSuppressNotifications
	check("silent message", false)
	m.Flags = 0
	n.settings(&dg.UserGuildSettings{GuildID: "10", Muted: true})
	check("muted server", false)
	m.ID = "990"
	m.GuildID = "333"
	check("unknown server", false)
	if len(c.observations(&dg.Event{Struct: &dg.MessageDelete{Message: m}}, now)) != 0 {
		t.Fatal("deletion disclosed an unmatched message")
	}
}

func TestOptionalChannelFilterOnlyNarrowsAccess(t *testing.T) {
	c, err := New(Config{UserID: "100", AcknowledgeRisk: true, FollowNotifications: true, LimitMonitoring: true, Channels: []Channel{{ID: "20"}}}, ack, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.notifications = preferences(c.user, &dg.Ready{})
	message := &dg.Message{ID: "951", ChannelID: "20", Timestamp: time.Now(), Content: "Example", Author: &dg.User{ID: "123"}}
	got := func() int {
		return len(c.observations(&dg.Event{Struct: &dg.MessageCreate{Message: message}}, time.Now()))
	}
	if got() != 1 {
		t.Fatal("allowed DM missing")
	}
	message.ChannelID = "21"
	if got() != 0 {
		t.Fatal("filter ignored")
	}
	message.ChannelID = "20"
	c.notifications.settings(&dg.UserGuildSettings{Muted: true})
	if got() != 0 {
		t.Fatal("filter overrode Discord mute")
	}
	c.notifications.settings(&dg.UserGuildSettings{})
	c.disabled = true
	if got() != 0 {
		t.Fatal("disabled monitoring still published")
	}
}
