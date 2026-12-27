package discord

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"
	"waddleby.local/waddleby/connector"
)

func session() *dg.Ready {
	return &dg.Ready{
		User:  &dg.User{ID: "100"},
		Users: []*dg.User{{ID: "200", Username: "sam", GlobalName: "Sam\u202e\nLee"}, {ID: "201", Username: "kim"}},
		Guilds: []*dg.Guild{{ID: "10", Properties: &dg.Guild{Name: "Garden club"}, Channels: []*dg.Channel{
			{ID: "11", Name: "general"}, {ID: "12", Name: "Plants", Type: dg.ChannelTypeGuildCategory},
		}, Threads: []*dg.Channel{{ID: "13", Name: "tulips", ParentID: "11", Type: dg.ChannelTypeGuildPublicThread}}}},
		PrivateChannels: []*dg.Channel{
			{ID: "20", Type: dg.ChannelTypeDM, RecipientIDs: []string{"200"}},
			{ID: "21", Type: dg.ChannelTypeGroupDM, RecipientIDs: []string{"200"}},
		},
	}
}

func TestProposeAnywhere(t *testing.T) {
	owner := func(context.Context, string, string, string, string) bool { return true }
	// Following one channel says nothing about where Pip may propose.
	cfg := Config{UserID: "100", AcknowledgeRisk: true, SendAnywhere: true, LimitMonitoring: true, Channels: []Channel{{ID: "20"}}}
	if _, err := New(cfg, ack, nil); err == nil {
		t.Fatal("writes enabled without approval service")
	}
	c, err := New(cfg, ack, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Destination("20"); ok {
		t.Fatal("destination allowed before the session named it")
	}
	c.places.reset(session())
	c.places.update(&dg.ChannelRecipientAdd{ChannelID: "21", User: &dg.User{ID: "201", Username: "kim"}})
	for id, want := range map[string]string{
		"11": "#general in Garden club", "13": "#tulips in #general in Garden club",
		"20": "Direct message with Sam Lee (@sam)", "21": "Group message with Sam Lee (@sam), @kim",
	} {
		if r, ok := c.Destination(id); !ok || r.Name != want || !r.Writable {
			t.Errorf("%s got %q, want %q", id, r.Name, want)
		}
	}
	for _, id := range []string{"12", "999", "", "discord:11"} {
		if _, ok := c.Destination(id); ok {
			t.Errorf("accepted %q", id)
		}
	}

	s, err := dg.New("synthetic")
	if err != nil {
		t.Fatal(err)
	}
	posts := 0
	s.Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		posts++
		return response(200, `{"id":"345","channel_id":"11","author":{"id":"100"}}`), nil
	})
	c.online(t.Context(), s)
	write, err := Draft(c, `{"channelId":"11","text":"Hello"}`)
	if err != nil {
		t.Fatal(err)
	}
	write.ID = "one"
	write.Deadline = time.Now().Add(time.Minute)
	write.Binding = connector.Binding{Message: "proposal", Revision: 1, Expires: time.Now().Add(5 * time.Minute).Unix()}
	if c.SendApproved(t.Context(), write).Outcome != "failed" || posts != 0 {
		t.Fatal("sent without the approved digest")
	}
	write.Digest = write.Fingerprint(c.account.ID, c.account.User)
	c.places.update(&dg.ChannelDelete{Channel: &dg.Channel{ID: "11"}})
	if c.SendApproved(t.Context(), write).Outcome != "failed" || posts != 0 {
		t.Fatal("sent to a channel that is gone")
	}
	c.places.reset(session())
	if c.SendApproved(t.Context(), write).Outcome != "completed" || posts != 1 {
		t.Fatal("approved message was not sent")
	}
}

func TestFindChannels(t *testing.T) {
	c, err := New(Config{UserID: "100", AcknowledgeRisk: true, SendAnywhere: true}, ack, func(context.Context, string, string, string, string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	r := session()
	r.Guilds = append(r.Guilds, &dg.Guild{ID: "30", Name: "𝐎𝐜𝐞𝐚𝐧 Lab", Channels: []*dg.Channel{
		{ID: "31", Name: "general"}, {ID: "32", Name: "🔒┃administrators"}, {ID: "33", Name: "administrators-archive"},
	}, Threads: []*dg.Channel{{ID: "34", Name: "keys", ParentID: "32", Type: dg.ChannelTypeGuildPublicThread}}})
	c.places.reset(r)
	check := func(query string, want ...string) {
		t.Helper()
		var got []string
		list, _ := c.Find(query)
		for _, m := range list {
			got = append(got, m.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q found %v, want %v", query, got, want)
		}
	}
	check("#administrators Ocean Lab", "32", "33", "34")
	check("GENERAL ocean", "31")
	check("general garden", "11", "13")
	check("@sam", "20", "21")
	check("plants")
	check("administrators garden")
	check("# ")
	// A list narrows the lookup like it narrows proposals.
	c.anywhere = false
	c.channels = map[string]Channel{"31": {ID: "31", GuildID: "30", AllowSend: true}, "11": {ID: "11", GuildID: "10"}}
	check("general", "31")
	c.anywhere = true
	for i := range 12 {
		c.places.update(&dg.ChannelCreate{Channel: &dg.Channel{ID: strconv.Itoa(500 + i), GuildID: "30", Name: "log"}})
	}
	if list, more := c.Find("log"); len(list) != 10 || !more {
		t.Fatal("unbounded lookup", len(list), more)
	}
}
