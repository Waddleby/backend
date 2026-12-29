package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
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
