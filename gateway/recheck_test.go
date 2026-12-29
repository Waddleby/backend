package gateway

import (
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

const mailThread = `{"messages":[{"id":"a1","labelIds":["INBOX"],"internalDate":"1790000000000","payload":{"headers":[{"name":"From","value":"Ada Bell <ada@example.org>"}]}}]}`

// What the owner approved must still be true when it runs.
func TestChangedSubject(t *testing.T) {
	const decline = `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`
	const reply = `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"Sounds good."}`
	revoke := func(t *testing.T, f *fakeGoogle, account string) {
		target, p, err := f.lookup(account)
		if err != nil {
			t.Fatal(err)
		}
		p.Rev, p.Binding = "revoked", target.binding()
		for i := range p.Tools {
			if !p.Tools[i].Read {
				p.Tools[i].Mode = "blocked"
			}
		}
		if err := settings.Save(f.policyDir(), "permissions-"+account, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, tool, state, says string
		change                  func(*testing.T, *fakeGoogle)
	}{
		{"nothing changed", "respond_to_event", "done", "Sent", func(*testing.T, *fakeGoogle) {}},
		{"another guest answered", "respond_to_event", "done", "Sent", func(_ *testing.T, f *fakeGoogle) {
			f.event = strings.Replace(f.event, `{"email":"tom@example.org"}`, `{"email":"tom@example.org","responseStatus":"accepted"}`, 1)
		}},
		{"meeting moved", "respond_to_event", "changed", "When: Wed, 5 Mar 2031 · 16:00 – 16:45 CET → Wed, 5 Mar 2031 · 17:00 – 17:45 CET", func(_ *testing.T, f *fakeGoogle) { f.event = strings.ReplaceAll(f.event, "T10:", "T11:") }},
		{"answered elsewhere", "respond_to_event", "changed", "Your reply: Accepted → Declined", func(_ *testing.T, f *fakeGoogle) {
			f.event = strings.Replace(f.event, `"self":true,"responseStatus":"accepted"`, `"self":true,"responseStatus":"declined"`, 1)
		}},
		{"meeting cancelled", "respond_to_event", "changed", "cancelled", func(_ *testing.T, f *fakeGoogle) { f.event = strings.Replace(f.event, "confirmed", "cancelled", 1) }},
		{"same thread", "reply", "done", "Sent", func(*testing.T, *fakeGoogle) {}},
		{"newer mail in the thread", "reply", "changed", "Ada Bell wrote in this conversation", func(_ *testing.T, f *fakeGoogle) {
			f.thread = strings.Replace(mailThread, `]}}]}`, `]}},{"id":"a2","internalDate":"1790000900000","payload":{"headers":[{"name":"From","value":"Ada Bell <ada@example.org>"}]}}]}`, 1)
		}},
		{"nobody can look", "reply", "changed", "Couldn’t check", func(_ *testing.T, f *fakeGoogle) { f.hook = func(string) bool { return false } }},
		{"revoked before", "reply", "expired", "", func(t *testing.T, f *fakeGoogle) { revoke(t, f, "google_2222222222222222.gmail") }},
		{"revoked during the look", "reply", "expired", "", func(t *testing.T, f *fakeGoogle) {
			f.hook = func(path string) bool {
				if strings.Contains(path, "/threads/") {
					revoke(t, f, "google_2222222222222222.gmail")
				}
				return true
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := proposals(t)
			f.thread = mailThread
			account, args := "google_1111111111111111.calendar", decline
			if tc.tool == "reply" {
				account, args = "google_2222222222222222.gmail", reply
			}
			if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: tc.tool, Arguments: args}); err != nil {
				t.Fatal(err)
			}
			id := onlyReview(t, f.Service).ID
			tc.change(t, f)
			state, _ := verdict(t, f.Service, "approve", id)
			ran := len(f.sent) + f.answered
			if want := map[bool]int{true: 1}[tc.state == "done"]; state != tc.state && (tc.state != "expired" || state != "") || ran != want {
				t.Fatal(state, "ran", ran)
			}
			if again, err := verdict(t, f.Service, "approve", id); err == nil || len(f.sent)+f.answered != ran {
				t.Fatal("approved twice", again)
			}
			if i := slices.IndexFunc(f.Prompts(), func(p integration.Prompt) bool { return p.ID == id }); tc.says != "" && (i < 0 || !strings.Contains(f.Prompts()[i].Result, tc.says) || tc.state == "changed" && !strings.HasPrefix(f.Prompts()[i].Result, "Nothing was sent.")) {
				t.Fatal("the owner cannot see why", f.Prompts())
			}
		})
	}
}
