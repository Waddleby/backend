package gateway

import (
	"strings"
	"testing"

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
