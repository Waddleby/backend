package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// Asking again makes a new request from what is true now. It never revives
// the old approval and never makes two of one.
func TestAskAgain(t *testing.T) {
	f := proposals(t)
	journal := testJournal{}
	restart := func() {
		t.Helper()
		if err := f.RestoreReviews(t.Context(), Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}); err != nil {
			t.Fatal(err)
		}
	}
	restart()
	woken := 0
	f.Resume = func(context.Context, string, string, []integration.ToolApproval) (bool, error) {
		woken++
		return true, nil
	}
	again := func(id string) integration.PromptOutcome {
		t.Helper()
		out, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: id, Action: "again"}})
		if err != nil {
			t.Fatal(err)
		}
		return out[0]
	}
	first := f.ask(t, "respond_to_event", `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`)["reviewId"]
	if _, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: first, Action: "again"}}); err == nil {
		t.Fatal("asked again while it still waits")
	}
	f.reviews[first].Expires = time.Now().Add(-time.Second)
	f.returnReviews(t.Context())
	p, err := f.Prompt(first)
	if err != nil || p.State != "expired" || !p.Again || !strings.Contains(p.Result, "Nothing was sent") || woken != 0 {
		t.Fatal("the owner cannot see that nothing happened", p, err, woken)
	}
	if _, err := verdict(t, f.Service, "approve", first); err == nil {
		t.Fatal("approved an expired request")
	}
	// The worker journals the deadline by itself.
	row := journal[first]
	row.State = "expired"
	journal[first] = row
	f.event = strings.ReplaceAll(f.event, "T10:", "T11:")
	second := again(first).Next
	if p, err := f.Prompt(second); err != nil || p.State != "pending" || p.Group != f.scope.Origin || p.Details.Fields[1].Value != "Wed, 5 Mar 2031 · 17:00 – 17:45 CET" {
		t.Fatal("not made from current data", p, err)
	}
	if out := again(first); out.Next != second || len(f.Prompts()) != 1 || f.answered != 0 {
		t.Fatal("a second tap made another request", out)
	}
	if row := journal[first]; row.State != "replaced" || strings.Contains(string(row.Payload), "review_2031") {
		t.Fatal("kept the arguments of the replaced request", row.State)
	}
	// It moved once more. The same card offers to ask again, also after a restart.
	f.event = strings.ReplaceAll(f.event, "T11:", "T12:")
	if state, err := verdict(t, f.Service, "approve", second); err != nil || state != "changed" {
		t.Fatal(state, err)
	}
	delete(journal, first)
	restart()
	third := again(second).Next
	if state, err := verdict(t, f.Service, "approve", third); err != nil || state != "done" || f.answered != 1 {
		t.Fatal(state, err, f.answered)
	}
	// Only what is allowed now counts.
	fourth := f.ask(t, "respond_to_event", `{"eventId":"other","responseStatus":"declined"}`)["reviewId"]
	f.reviews[fourth].Expires = time.Now().Add(-time.Second)
	if err := settings.Save(f.accountDir("calendar"), "config", settings.File{}); err != nil {
		t.Fatal(err)
	}
	if out := again(fourth); out.Next != "" || !strings.Contains(out.Result, "not allowed") {
		t.Fatal("asked for an account that is gone", out)
	}
}

// Pip asked again by itself, and that request ran. The old card must not lead
// to a second mail, and the owner can clear it.
func TestAskAgainAfterTheSame(t *testing.T) {
	const account, args = "google_2222222222222222.gmail", `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"Sounds good."}`
	const reordered = `{"body":" Sounds good.","subject":"Re: Hut","to":"ada@example.org","messageId":"a1","threadId":"t1"}`
	for _, tc := range []struct {
		name, edit, second, says string
		status                   int
	}{
		{"sent", "", args, "it was done", 200}, {"sent with other words", "Sounds great.", args, "it was done", 200},
		{"sent with the fields in another order", "", reordered, "it was done", 200}, {"nobody knows", "", args, "may have been done", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := proposals(t)
			f.thread, f.status = mailThread, tc.status
			journal := testJournal{}
			worker := Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}
			if err := f.RestoreReviews(t.Context(), worker); err != nil {
				t.Fatal(err)
			}
			ask := func(args string) string {
				if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: account, Tool: "reply", Arguments: args}); err != nil {
					t.Fatal(err)
				}
				return onlyReview(t, f.Service).ID
			}
			old := ask(args)
			f.reviews[old].Expires = time.Now().Add(-time.Second)
			if p, err := f.Prompt(old); err != nil || !p.Again {
				t.Fatal("cannot ask again", p, err)
			}
			row := journal[old]
			row.State = "expired"
			journal[old] = row
			decision := integration.PromptDecision{ID: ask(tc.second), Action: "approve"}
			if tc.edit != "" {
				decision.Text = &tc.edit
			}
			if _, err := f.Decide(t.Context(), []integration.PromptDecision{decision}); err != nil || len(f.sent) != 1 {
				t.Fatal(err, len(f.sent))
			}
			// The mark outlives the request that ran, also after a restart.
			delete(journal, decision.ID)
			if err := f.RestoreReviews(t.Context(), worker); err != nil {
				t.Fatal(err)
			}
			if p, err := f.Prompt(old); err != nil || p.Again || !strings.Contains(p.Result, tc.says) || strings.Contains(string(journal[old].Payload), "ada@example.org\\") {
				t.Fatal("offers to send it twice", p, err)
			}
			if out, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: old, Action: "again"}}); err == nil {
				t.Fatal("asked again for what was sent", out)
			}
			// A removal that did not reach the database is no removal.
			f.journal = brokenJournal{testJournal: journal}
			if out, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: old, Action: "dismiss"}}); err == nil || len(f.Prompts()) != 1 {
				t.Fatal("says it is gone while the text is still there", out)
			}
			f.journal = worker
			if tc.edit != "" {
				// This time it arrived, and only the reply was lost.
				f.journal = brokenJournal{testJournal: journal, arrives: true}
				if _, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: old, Action: "dismiss"}}); err == nil {
					t.Fatal("a lost reply looks like an answer")
				}
				f.journal = worker
			}
			if _, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: old, Action: "dismiss"}}); err != nil || len(f.Prompts()) != 0 || journal[old].State != "replaced" {
				t.Fatal("cannot be removed", err)
			}
		})
	}
	f := proposals(t)
	open := f.ask(t, "respond_to_event", `{"eventId":"review_20310304T150000Z","responseStatus":"declined"}`)["reviewId"]
	if _, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: open, Action: "dismiss"}}); err == nil {
		t.Fatal("removed a request that still waits")
	}
}

type brokenJournal struct {
	testJournal
	arrives bool
}

func (j brokenJournal) RecordReviews(ctx context.Context, from string, rows []integration.ReviewRecord) error {
	if j.arrives {
		if err := j.testJournal.RecordReviews(ctx, from, rows); err != nil {
			return err
		}
	}
	return errors.New("worker is away")
}

// "I moved our meeting" depends on the move, also after the owner asked for the
// move again.
func TestAskAgainKeepsOrder(t *testing.T) {
	for name, stale := range map[string]bool{"moved": false, "someone else moved it": true} {
		t.Run(name, func(t *testing.T) {
			f := proposals(t)
			f.thread = mailThread
			move := f.ask(t, "update_event", `{"eventId":"review_20310304T150000Z","startTime":"2031-03-05T18:00:00+01:00","endTime":"2031-03-05T18:45:00+01:00"}`)["reviewId"]
			if _, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: "google_2222222222222222.gmail", Tool: "reply", Arguments: `{"threadId":"t1","messageId":"a1","to":"ada@example.org","subject":"Re: Hut","body":"I moved our meeting."}`}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				f.reviews[move].Expires = time.Now().Add(-time.Second)
				out, err := f.Decide(t.Context(), []integration.PromptDecision{{ID: move, Action: "again"}})
				if err != nil || out[0].Next == "" {
					t.Fatal(out, err)
				}
				move = out[0].Next
			}
			if stale {
				f.event = strings.ReplaceAll(f.event, "T10:", "T11:")
			}
			var first string
			f.hook = func(path string) bool {
				if !strings.HasPrefix(path, "GET ") && first == "" {
					first = path
				}
				return true
			}
			var all []integration.PromptDecision
			for _, p := range f.Prompts() {
				all = append(all, integration.PromptDecision{ID: p.ID, Action: "approve"})
			}
			out, err := f.Decide(t.Context(), all)
			if err != nil || len(all) != 2 {
				t.Fatal(out, err)
			}
			if stale && (len(f.sent) != 0 || f.answered != 0) || !stale && (len(f.sent) != 1 || !strings.HasPrefix(first, "PATCH ")) {
				t.Fatal("the mail did not wait for the move", out, first)
			}
		})
	}
}
