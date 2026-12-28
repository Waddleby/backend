package chat

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

func checkCommitments(f workspaceFixture) {
	t, ctx := f.t, f.ctx
	p, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	f.store = NewStore(f.store.db, p, nil)
	s := f.store
	filterCalled := false
	ignore := func(_ context.Context, b triage.Batch) (triage.Result, error) {
		filterCalled = true
		votes := map[string]triage.Answer{}
		for i := range b.Items {
			votes[triage.Name(i)] = triage.Answer{Choice: "ignore"}
		}
		return triage.Result{Answers: votes}, nil
	}
	if err := s.ConfigureTriage(TriageConfig{Mode: "filter", SelfHosted: true, Decide: ignore, Window: time.Minute, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	g := investigationFixture{f}
	a := connector.Account{ID: "google", User: "commitments@example.org"}
	msg := connector.Resource{ID: "mail:lake-812", State: "Lake Hotel confirmed the reservation", Version: "r2"}
	g.publish(a)
	now := time.Now().UTC().Truncate(time.Second)
	j := f.send("", "Lake Hotel promised a booking confirmation later today.")
	found := false
	for _, acct := range j.connectors {
		found = found || acct.ID == "google" && acct.User == a.User
	}
	if !found {
		t.Fatal("active read-only account unavailable before its first message")
	}
	j.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Confirm room", Reference: "Lake Hotel", Integration: "google", At: now.Add(time.Hour).Format(time.RFC3339), Goal: "A written room confirmation", Status: "other", Blocker: "Awaiting the hotel", Next: "Check the reply"}}
	f.complete(j, "Tracking the confirmation.")
	c := f.commitment("Confirm room")
	if c.State != "waiting" || c.Source != "google" || c.Goal != "A written room confirmation" || c.WaitingOn != "other" {
		t.Fatal(c)
	}
	again := f.send("", "Make sure we track the same promise from Lake Hotel.")
	again.proposals = j.proposals
	f.complete(again, "Already tracking it.")
	if got := f.commitment("Confirm room"); got.ID != c.ID || got.Rev != c.Rev {
		t.Fatal("duplicate changed the original", got)
	}
	const correction = "They need the booking number."
	revise := f.send("", correction)
	revise.proposals = []agenttools.Proposal{{Tool: "revise_commitment", Target: c.ID, Detail: correction, Blocker: "Missing reference", Status: "owner", Next: "Find the number"}}
	f.complete(revise, "Updated.")
	c = f.commitment("Confirm room")
	if c.WaitingOn != "owner" || c.NextStep != "Find the number" || c.Goal == "" || c.Blocker != "Missing reference" {
		t.Fatal("lost outcome on revision", c)
	}
	f.do(WorkChange{Action: "reschedule_commitment", Target: c.ID, Rev: c.Rev, At: now.Add(time.Minute).Format(time.RFC3339)}, nil)
	f.do(WorkChange{Action: "complete_commitment", Target: c.ID, Rev: c.Rev}, ErrWorkChanged)
	a.Resources = []connector.Resource{msg}
	g.publish(a)
	g.ingest(a, msg)
	if filterCalled {
		t.Fatal("a single update went through the scorer")
	}
	job := g.take(turn.Route)
	if len(job.events[0].Waiting) != 1 || job.events[0].Waiting[0].ID != c.ID || job.events[0].Waiting[0].Goal != c.Goal {
		t.Fatal("missing candidate")
	}
	s.Process(ctx, job, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, job.id, decision{Decision: "silent", Fulfilled: c.ID, Proof: "confirmed the reservation"}), nil
	}, nil)
	c = f.commitment("Confirm room")
	if c.State != "done" || c.Evidence == "" {
		t.Fatal("unmatched completion", c)
	}
	if err := s.followCommitments(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	s.Process(ctx, f.send("", "Did the room confirmation arrive?"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		v, err := r.Lookup(turn.SnapshotQuery{Source: "context/outcomes", Query: "Confirm room"})
		if err != nil || len(v.Hits) != 1 || v.Hits[0].Status != "done" || !strings.Contains(v.Hits[0].Excerpt, c.Evidence) || strings.Contains(v.Hits[0].Excerpt, "Missing reference") {
			t.Fatal("missing or stale completion evidence", err, v)
		}
		return turn.Answer{Final: "Confirmed."}, nil
	}, nil)
	if f.commitment("Confirm room").Notice != "" {
		t.Fatal("notified after completion")
	}
	j = f.send("", "I need to submit the form.")
	j.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "File application", At: "25s"}}
	f.complete(j, "Tracking it.")
	for range 2 {
		if err := s.followCommitments(ctx, now.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	c = f.commitment("File application")
	if c.State != "due" || c.Notice == "" || c.Rev != 2 {
		t.Fatal("deadline was not delivered exactly once", c)
	}
	f.do(WorkChange{Action: "reschedule_commitment", Target: c.ID, Rev: c.Rev, At: "1h"}, nil)
	s.schedule.start, s.schedule.end = 0, 420
	morning := now.Add(48 * time.Hour).Truncate(24 * time.Hour)
	if err := s.followCommitments(ctx, morning.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, item := range f.snapshot().Commitments {
		if item.ID == c.ID && (item.Notice != "" || item.State != "due") {
			t.Fatal("quiet hours", item)
		}
	}
	if err := s.morningBrief(ctx, morning.Add(8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, item := range f.snapshot().Commitments {
		if item.ID == c.ID {
			if item.Notice == "" {
				t.Fatal("no brief link")
			}
			f.do(WorkChange{Action: "cancel_commitment", Target: c.ID, Rev: item.Rev}, nil)
		}
	}
}

func (f workspaceFixture) commitment(title string) Commitment {
	t := f.t
	t.Helper()
	var found Commitment
	for _, c := range f.snapshot().Commitments {
		if c.Topic == f.chat && c.Title == title {
			if found.ID != "" {
				t.Fatal("duplicate commitment", title)
			}
			found = c
		}
	}
	if found.ID == "" {
		t.Fatal("missing commitment", title)
	}
	return found
}

func checkSecondWatch(f workspaceFixture) {
	f = projectFixture(f)
	t, ctx, s := f.t, f.ctx, f.store
	s.schedule.connectorChecks = true
	g := investigationFixture{f}
	g.publish(connector.Account{ID: "google", User: "commitments@example.org"})
	// A second, explicitly named service can settle the same promise.
	// A partial reference or another principal must not receive the goal.
	alt := connector.Account{ID: "linear", User: "studio"}
	g.publish(alt)
	watch := f.send("", "Watch Google and Linear for the final North-714 figures.")
	watch.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Receive final figures", At: "1h", Integration: "google", AlsoWatch: "linear", Reference: "North-714", Goal: "Final figures received"}}
	f.complete(watch, "Tracking both.")
	pending := f.commitment("Receive final figures")
	if pending.AlsoWatch != "linear" {
		t.Fatal("missing second watch")
	}
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	for n, entry := range []struct {
		user, text string
		matched    bool
	}{
		{"studio", "North-7140 final figures received", false},
		{"other", "North-714 final figures received", false},
		{"studio", "North-714 final figures received", true},
	} {
		alt.User = entry.user
		r := connector.Resource{ID: "test-issue", State: entry.text, Version: strconv.Itoa(n + 1)}
		alt.Resources = []connector.Resource{r}
		g.publish(alt)
		g.ingest(alt, r)
		next := g.take(turn.Route)
		if len(next.events[0].Waiting) > 1 || (len(next.events[0].Waiting) == 1) != entry.matched {
			t.Fatal("incorrect match", n)
		}
		s.Process(ctx, next, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, next.id, decision{Decision: "silent", Fulfilled: pending.ID, Proof: "final figures received"}), nil
		}, nil)
		if (f.commitment("Receive final figures").State == "done") != entry.matched {
			t.Fatal("incorrect completion", n)
		}
	}
}

func BenchmarkSuggestConnections(b *testing.B) {
	var w Workspace
	for i := range 30 {
		w.Commitments = append(w.Commitments, Commitment{
			ID: strconv.Itoa(i), State: "waiting", Title: "Review issue ENG-" + strconv.Itoa(i+1),
		})
	}
	for i := range 100 {
		title := "Publish report on team " + strconv.Itoa(i)
		if i%4 == 0 {
			title = "Issue ENG-" + strconv.Itoa(i+1)
		}
		w.Assignments = append(w.Assignments, Assignment{ID: strconv.Itoa(i), Title: title})
	}
	for b.Loop() {
		for i := range w.Commitments {
			w.Commitments[i].Trail = nil
		}
		w.suggestConnections()
	}
}

func TestConnectionSuggestions(t *testing.T) {
	w := Workspace{
		Commitments: []Commitment{{ID: "first", State: "waiting", Title: "Review studio budget ENG-12"}},
		Assignments: []Assignment{
			{ID: "same", Title: "Send ENG-12"},
			{ID: "different", Title: "Review studio budget ENG-13"},
			{ID: "overlap", Title: "Budget, STUDIO."},
			{ID: "repetition", Title: "budget budget budget"},
			{ID: "too broad", Title: "studio budget for the coming year"},
		},
	}
	w.suggestConnections()
	trail := w.Commitments[0].Trail
	if len(trail) != 2 || trail[0].ID != "same" || trail[1].ID != "overlap" {
		t.Fatal("incorrect connections", trail)
	}
}
