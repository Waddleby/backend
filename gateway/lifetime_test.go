package gateway

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// What the gateway cannot check again must not wait for a day.
func TestLifetime(t *testing.T) {
	for _, tc := range []struct {
		service, tool string
		workflow      bool
		seen          *sighting
		want          time.Duration
	}{
		{home.ID, agenttools.HomeControl, false, &sighting{}, aMoment},
		{"gmail", "send_message", false, &sighting{}, aDay},
		{"gmail", "send_message", true, &sighting{}, aMoment},
		{"gmail", "reply", false, nil, aMoment},
		{"gmail", "reply", false, &sighting{}, aMoment},
		{"gmail", "reply", false, &sighting{read: true}, aDay},
		{"gmail", "create_filter", false, nil, anHour},
		{"calendar", "delete_event", false, &sighting{}, anHour},
		{"drive", "share_file", false, &sighting{}, anHour},
		{"drive", "trash_file", false, nil, aMoment},
		{home.ID, agenttools.HomeInstallUpdate, false, &sighting{}, aChat},
		{"gmail", "trash_thread", false, nil, aMoment},
		{"calendar", "respond_to_event", false, nil, aMoment},
		{"slack", "slack_send_message", false, nil, aMoment},
		{"slack", "slack_send_message", false, &sighting{}, aChat},
		{"slack", "slack_send_message", false, &sighting{read: true}, aDay},
		{"discord", "send_message", false, &sighting{}, aChat},
		{"docs", "replace_document_text", false, nil, aRevision},
		{"github", "add_issue_comment", false, nil, aChat},
		{"github", "create_pull_request", false, nil, aChat},
		{"linear", "CreateIssue", false, nil, aDay},
		{"github", "merge_pull_request", false, nil, aMoment},
		{"mcp", "create_anything", false, nil, aMoment},
	} {
		if got := lifetime(target{Service: tc.service}, rule{Name: tc.tool}, tc.workflow, tc.seen); got != tc.want {
			t.Error(tc.service, tc.tool, got)
		}
	}
}

// The address of the sender is not the conversation. If Pip may not search the
// mailbox, nobody would notice a newer mail.
func TestUnreadConversation(t *testing.T) {
	f := proposals(t)
	f.thread = mailThread
	const account = "google_2222222222222222.gmail"
	target, p, err := f.lookup(account)
	if err != nil {
		t.Fatal(err)
	}
	p.Rev, p.Binding = "no search", target.binding()
	for i := range p.Tools {
		if p.Tools[i].Name == "search_threads" {
			p.Tools[i].Mode = "blocked"
		}
	}
	if err := settings.Save(f.policyDir(), "permissions-"+account, p); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: "reply", Arguments: `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"Sounds good."}`}); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(onlyReview(t, f.Service).Expires); left > aMoment {
		t.Fatal("waits although nobody can notice a newer mail", left)
	}
}

func TestEndsWithTheMeeting(t *testing.T) {
	f := proposals(t)
	start := time.Now().Add(35 * time.Minute).UTC().Truncate(time.Second)
	f.event = strings.NewReplacer("2031-03-05T10:00:00-05:00", start.Format(time.RFC3339), "2031-03-05T10:45:00-05:00", start.Add(time.Hour).Format(time.RFC3339)).Replace(movedReview)
	f.ask(t, "respond_to_event", `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`)
	if v := onlyReview(t, f.Service); !v.Expires.Equal(start) {
		t.Fatal("an answer can wait past the start", v.Expires, start)
	}
}

// A text that Pip reads could ask for a hundred requests. The owner would stop
// reading them.
func TestFlood(t *testing.T) {
	f := proposals(t)
	decline := func(event int) map[string]string {
		return f.ask(t, "respond_to_event", `{"eventId":"e`+strconv.Itoa(event)+`","responseStatus":"declined"}`)
	}
	for i := range maxGroup {
		if out := decline(i); out["state"] != "pending" {
			t.Fatal(i, out)
		}
	}
	if out := decline(maxGroup); out["state"] != "refused" || len(f.Prompts()) != maxGroup {
		t.Fatal("no limit for one message", out)
	}
	if out := decline(0); out["state"] != "pending" {
		t.Fatal("forgot what already waits", out)
	}
	// A follow-up belongs to the same message of the owner.
	follow := f.scope
	follow.Resume, follow.Origin, follow.Depth = f.scope.Origin, integration.NewID(), 1
	done := &review{ID: integration.NewID(), State: "completed", topic: follow.Topic, origin: follow.Resume, Expires: time.Now().Add(time.Minute), Query: turn.ToolQuery{Account: "google_1111111111111111.calendar", Tool: "list_events"}}
	if _, p, err := f.lookup(done.Query.Account); err != nil {
		t.Fatal(err)
	} else {
		done.rev = p.Rev
	}
	f.reviews[done.ID] = done
	first := f.scope
	f.scope = follow
	if out := f.ask(t, "update_event", `{"eventId":"other","summary":"New"}`); out["state"] != "refused" {
		t.Fatal("a follow-up gets around the limit", out)
	}
	f.scope = first
	delete(f.reviews, done.ID)
	for i := range maxOpen {
		f.scope.Origin = integration.NewID()
		decline(100 + i)
	}
	if n := len(f.Prompts()); n != maxOpen {
		t.Fatal("no limit for everything", n)
	}
}

// A restart loses everything in memory. The request, its deadline and what it
// has to be compared with must come back.
func TestApprovalSurvivesRestart(t *testing.T) {
	f := proposals(t)
	f.thread = mailThread
	journal := testJournal{}
	restart := func() {
		t.Helper()
		f.eventPreviews, f.addresses = nil, nil
		if err := f.RestoreReviews(t.Context(), Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}); err != nil {
			t.Fatal(err)
		}
	}
	restart()
	reply := turn.ToolQuery{Action: "call_mcp_tool", Account: "google_2222222222222222.gmail", Tool: "reply", Arguments: `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"Sounds good."}`}
	if _, err := f.Invoke(t.Context(), f.scope, reply); err != nil {
		t.Fatal(err)
	}
	sending := onlyReview(t, f.Service)
	decline := f.ask(t, "respond_to_event", `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`)["reviewId"]
	if left := time.Until(sending.Expires); left < 23*time.Hour || left > 24*time.Hour {
		t.Fatal("a reply does not wait for a day", left)
	}
	restart()
	if v := f.reviews[sending.ID]; v == nil || !v.Expires.Equal(sending.Expires) {
		t.Fatal("lost the deadline")
	}
	f.event = strings.ReplaceAll(f.event, "T10:", "T11:")
	if state, err := verdict(t, f.Service, "approve", decline); err != nil || state != "changed" || f.answered != 0 {
		t.Fatal("answered a meeting that moved", state, err)
	}
	if state, err := verdict(t, f.Service, "approve", sending.ID); err != nil || state != "done" || len(f.sent) != 1 {
		t.Fatal(state, err)
	}
	restart()
	if _, err := verdict(t, f.Service, "approve", sending.ID); err == nil || len(f.sent) != 1 {
		t.Fatal("sent again after a restart")
	}
}

// With a day to wait, a withdrawn permission must end the request at once.
func TestRevokedPermissionEndsRequest(t *testing.T) {
	f := proposals(t)
	journal := testJournal{}
	if err := f.RestoreReviews(t.Context(), Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}); err != nil {
		t.Fatal(err)
	}
	var told []integration.ToolApproval
	f.Resume = func(_ context.Context, _, _ string, items []integration.ToolApproval) (bool, error) {
		told = append(told, items...)
		return true, nil
	}
	id := f.ask(t, "respond_to_event", `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`)["reviewId"]
	f.returnReviews(t.Context())
	if len(told) != 0 || journal[id].State != "pending" {
		t.Fatal("ended without a reason")
	}
	if err := settings.Save(f.accountDir("calendar"), "config", settings.File{}); err != nil {
		t.Fatal(err)
	}
	f.returnReviews(t.Context())
	p, err := f.Prompt(id)
	if err != nil || p.State != "expired" || !strings.Contains(p.Result, "Nothing was sent") {
		t.Fatal("still waits for an account that is gone", p, err)
	}
	if row := journal[id]; row.State != "expired" || strings.Contains(string(row.Payload), "review_2031") {
		t.Fatal("kept private arguments", row.State)
	}
}
