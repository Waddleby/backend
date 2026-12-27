package gateway

import (
	"strings"
	"testing"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// Only a connector in this code can supply a card, and only to a chat.
func TestShow(t *testing.T) {
	const card = `{"source":"Apple Maps","checked":"","facts":[],"card":{"key":"k","symbol":"map","title":"Bern","summary":"Bern","blocks":[{"type":"text","text":"Here"}],"links":[{"kind":"web","label":"Open","url":"https://github.com/x","own":true}],"source":{"name":"Your bank"}}}`
	const threads = `{"threads":[{"account":"t3code_0123456789abcdef","environment":"studio","id":"mcp:1","title":"Speed up search","project":"north-app","state":"question","pullRequest":{"number":2,"url":"https://github.com/a/2"}}]}`
	c := &Service{}
	chat := turn.Scope{Topic: "topic"}
	for _, e := range []struct {
		name, service, text string
		scope               turn.Scope
		views               int
		hidden              string
	}{
		{"maps", "maps", card, chat, 1, "Here"},
		{"maps in the background", "maps", card, turn.Scope{Topic: "topic", Scheduled: true}, 0, "Here"},
		{"maps in a side question", "maps", card, turn.Scope{Topic: "topic", ReadOnly: true}, 0, "Here"},
		{"another server", "mcp", card, chat, 0, ""},
		{"threads", "t3code", threads, chat, 1, "studio"},
	} {
		id := e.service + "_0123456789abcdef"
		out := c.views(target{ID: id, Service: e.service, Name: "Mine"}, e.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: "x"}, e.text)
		if len(out.Views) != e.views || e.hidden != "" && strings.Contains(out.Text, e.hidden) || e.hidden == "" && out.Text != e.text {
			t.Errorf("%s: %d views, %s", e.name, len(out.Views), out.Text)
		}
		for _, v := range out.Views {
			if !strings.HasPrefix(v.Widget.Key, id+"/") || e.service == "maps" && (v.Widget.Links[0].Own || v.Widget.Source.Name != "Apple Maps") || e.service == "t3code" && (v.Ref != "mcp:1" || !v.Widget.Links[1].Own) {
				t.Errorf("%s: %+v", e.name, v.Widget)
			}
		}
	}
}

// A read that needed approval shows its card once the result arrives, and only
// in the chat that asked for it.
func TestShowReviewed(t *testing.T) {
	c, mux := testServer(t)
	const event = `{"id":"9","summary":"Dentist","start":{"dateTime":"2031-05-05T16:00:00+02:00"},"end":{"dateTime":"2031-05-05T16:30:00+02:00"}}`
	const route = `{"source":"Apple Maps","checked":"","facts":[],"card":{"key":"k","symbol":"map","title":"Bern","summary":"Bern","blocks":[{"type":"text","text":"Here"}]}}`
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	entry := settings.Entry{ID: "google_0123456789abcdef", Name: "Work", GrantID: "work", Token: `{"client_id":"client","refresh_token":"fixture","scopes":["https://www.googleapis.com/auth/calendar.events.readonly"]}`}
	if err := settings.Save(c.accountDir("calendar"), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
		t.Fatal(err)
	}
	send(t, mux, "fixture-session", &change{Service: "maps", Entry: settings.Values{"name": "Station", "point": "46.95,7.44", "mode": "Walking"}}, 204)
	file, err := settings.Read[settings.File](c.accountDir("maps"), "config")
	if err != nil {
		t.Fatal(err)
	}
	c.reviews = map[string]*review{}
	for service, e := range map[string]struct{ id, tool, result string }{"calendar": {entry.ID + ".calendar", "get_event", event}, "maps": {file.Entries[0].ID, "calculate_route", route}} {
		id := e.id
		v := &review{ID: service, State: "completed", topic: "topic", result: e.result, Query: turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: e.tool}}
		c.reviews[service] = v
		q := turn.ToolQuery{Action: "mcp_result", Tool: service}
		text, err := encode(map[string]string{"state": v.State, "result": v.result})
		if err != nil {
			t.Fatal(err)
		}
		out := c.show(t.Context(), turn.Scope{Topic: "topic"}, q, text)
		if len(out.Views) != 1 || !strings.HasPrefix(out.Views[0].Widget.Key, id+"/") || !strings.Contains(out.Text, `"completed"`) || service == "calendar" && out.Text != text || service == "maps" && strings.Contains(out.Text, "Here") {
			t.Errorf("%s: %+v", service, out)
		}
		for _, scope := range []turn.Scope{{Topic: "other"}, {Topic: "topic", Scheduled: true}} {
			if out := c.show(t.Context(), scope, q, text); len(out.Views) != 0 {
				t.Errorf("%s: card for %+v", service, scope)
			}
		}
		v.State = "pending"
		if out := c.show(t.Context(), turn.Scope{Topic: "topic"}, q, text); len(out.Views) != 0 {
			t.Errorf("%s: card before approval", service)
		}
	}
}
