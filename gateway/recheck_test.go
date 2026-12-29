package gateway

import (
	"context"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

const mailThread = `{"messages":[{"id":"a1","labelIds":["INBOX"],"internalDate":"1790000000000","payload":{"headers":[{"name":"From","value":"Ada Bell <ada@example.org>"}]}}]}`

var longTitle = strings.Repeat("Glacier ", 30)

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
		{"guests answered before an edit", "update_event", "done", "Done", func(_ *testing.T, f *fakeGoogle) {
			f.event = strings.Replace(f.event, `{"email":"tom@example.org"}`, `{"email":"tom@example.org","responseStatus":"declined"}`, 1)
		}},
		{"more guests before an edit", "update_event", "changed", "Guests: 2 → 3\nThe guest list changed.", func(_ *testing.T, f *fakeGoogle) {
			f.event = strings.Replace(f.event, `{"email":"tom@example.org"}`, `{"email":"tom@example.org"},{"email":"all@other.example"}`, 1)
		}},
		{"another guest before an edit", "update_event", "changed", "The guest list changed.", func(_ *testing.T, f *fakeGoogle) { f.event = strings.Replace(f.event, "tom@", "tim@", 1) }},
		{"end of a long title", "update_event", "changed", "Meeting: the end of it changed", func(_ *testing.T, f *fakeGoogle) {
			f.event = strings.Replace(f.event, longTitle, longTitle+" cancelled", 1)
		}},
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
			if tc.tool == "update_event" {
				f.event = strings.Replace(f.event, "Glacier review", longTitle, 1)
				args = `{"eventId":"review_20310304T150000Z","location":"Hut"}`
			}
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
			if i := slices.IndexFunc(f.Prompts(), func(p integration.Prompt) bool { return p.ID == id }); tc.says != "" && (i < 0 || !strings.Contains(f.Prompts()[i].Result, tc.says) || tc.state == "changed" && !strings.HasPrefix(f.Prompts()[i].Result, "Nothing was ")) {
				t.Fatal("the owner cannot see why", f.Prompts())
			}
		})
	}
}

// Two approvals of one decision can depend on each other. They run in the
// order in which Pip asked, whatever order the client sends.
func TestDependentActions(t *testing.T) {
	const move = `{"eventId":"review_20310304T150000Z","startTime":"2031-03-05T18:00:00+01:00","endTime":"2031-03-05T18:45:00+01:00"}`
	reply := func(body string) string {
		return `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"` + body + `"}`
	}
	for _, tc := range []struct {
		name          string
		first, second [2]string
		change        func(*fakeGoogle)
		states        [2]string
		ran           int
	}{
		{"moved and said so", [2]string{"update_event", move}, [2]string{"reply", reply("I moved it to 18:00.")}, func(*fakeGoogle) {}, [2]string{"done", "done"}, 2},
		{"not moved, so not said", [2]string{"update_event", move}, [2]string{"reply", reply("I moved it to 18:00.")}, func(f *fakeGoogle) { f.event = strings.ReplaceAll(f.event, "T10:", "T11:") }, [2]string{"changed", "changed"}, 0},
		{"two replies in one conversation", [2]string{"reply", reply("Yes.")}, [2]string{"reply", reply("And bring a rope.")}, func(f *fakeGoogle) {
			f.hook = func(path string) bool {
				if strings.HasPrefix(path, "POST ") {
					f.thread = strings.Replace(f.thread, `"messages":[`, `"messages":[{"id":"own","labelIds":["SENT"]},`, 1)
					f.thread = strings.Replace(f.thread, `{"id":"a1"`, `{"id":"b`+strings.Repeat("1", len(f.sent)+1)+`"`, 1)
				}
				return true
			}
		}, [2]string{"done", "done"}, 2},
		{"someone else wrote before", [2]string{"reply", reply("Yes.")}, [2]string{"reply", reply("And bring a rope.")}, func(f *fakeGoogle) { f.thread = strings.Replace(f.thread, `{"id":"a1"`, `{"id":"a2"`, 1) }, [2]string{"changed", "changed"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := proposals(t)
			f.thread = mailThread
			ask := func(action [2]string) string {
				before := f.Prompts()
				account := "google_1111111111111111.calendar"
				if action[0] == "reply" {
					account = "google_2222222222222222.gmail"
				}
				if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: action[0], Arguments: action[1]}); err != nil {
					t.Fatal(err)
				}
				for _, p := range f.Prompts() {
					if !slices.ContainsFunc(before, func(old integration.Prompt) bool { return old.ID == p.ID }) {
						return p.ID
					}
				}
				t.Fatal("no request")
				return ""
			}
			first, second := ask(tc.first), ask(tc.second)
			tc.change(f)
			out, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: second, Action: "approve"}, {ID: first, Action: "approve"}})
			if err != nil || out[1].State != tc.states[0] || out[0].State != tc.states[1] || len(f.sent)+f.answered != tc.ran {
				t.Fatal(out, err, "ran", len(f.sent)+f.answered)
			}
			if tc.ran == 0 && !strings.Contains(out[0].Result, "An action before it was not done") {
				t.Fatal("the owner cannot see why the second one stopped", out[0].Result)
			}
		})
	}
	// The connection ends before anything starts. That is not about permissions.
	f := proposals(t)
	id := f.ask(t, "respond_to_event", `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`)["reviewId"]
	ctx, cancel := context.WithCancel(t.Context())
	batch, err := f.reserve(ctx, []integration.PromptDecision{{ID: id, Action: "approve"}})
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	f.run(ctx, batch)
	if p, err := f.Prompt(id); err != nil || p.State != "changed" || !strings.Contains(p.Result, "connection ended") || f.answered != 0 {
		t.Fatal(p, err)
	}
}
