package discord

import (
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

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
	if e := c.observations(&dg.Event{Struct: &dg.MessageCreate{Message: message}}, time.Now()); e[0].Items[0].Later {
		t.Fatal("a direct message waits with the news")
	}
	message.ChannelID = "21"
	if got() != 0 {
		t.Fatal("filter ignored")
	}
	message.ChannelID = "20"
	c.disabled = true
	if got() != 0 {
		t.Fatal("disabled monitoring still published")
	}
}
