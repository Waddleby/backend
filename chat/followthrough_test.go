package chat

import (
	"context"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// The delivery boundary is simulated. All other state, including wire
// commands, consent, claims, deduplication and verification, is real.
func checkFollowThrough(f workspaceFixture) {
	t, ctx := f.t, f.ctx
	p, _ := NewSchedulePolicy("UTC", "00:00-00:00", 100, -1)
	p.DailyUpdates = 1000
	f.store = NewStore(f.store.db, p, nil)
	s := f.store
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	g := investigationFixture{f}
	a := connector.Account{ID: "google", User: "owner@fixture.example", Operations: []string{"create_email"}}
	g.publish(a)
	exchange := func(receipt *connector.Receipt) *connector.Write {
		t.Helper()
		v, err := s.Exchange(ctx, connector.Call{Account: a, Heartbeat: true, Receipt: receipt})
		if err != nil || !v.OK {
			t.Fatal("approval exchange", err)
		}
		return v.Write
	}
	issue := func(goal, outcome, thread string) string {
		t.Helper()
		j := f.send("", "Ask the venue and check for confirmation.")
		j.proposals = []agenttools.Proposal{{Tool: "connector_write", Integration: "google", Operation: "create_email", Destination: "venue@fixture.example", Title: "Workshop", Detail: "Please confirm the date.", Goal: goal, FollowUp: "Could you confirm our workshop date?"}}
		f.complete(j, "Ready to review.")
		card := f.snapshot().Requests[0]
		if card.Digest == "" || exchange(nil) != nil {
			t.Fatal("not held for review")
		}
		f.do(WorkChange{Action: "confirm_write", Target: card.ID, Digest: card.Digest}, nil)
		g.publish(a)
		w := exchange(nil)
		if w == nil || w.Goal != goal || w.FollowUp == "" {
			t.Fatal("missing approved goal")
		}
		for _, c := range f.snapshot().Commitments {
			if c.WriteID == w.ID {
				t.Fatal("activated before receipt")
			}
		}
		r := &connector.Receipt{ID: w.ID, Outcome: outcome}
		if outcome == "completed" {
			r.Sent = "sent" + thread
			r.Thread = thread
		}
		exchange(r)
		exchange(r)
		return w.ID
	}
	wait := func(id string) Commitment {
		t.Helper()
		var item Commitment
		for _, c := range f.snapshot().Commitments {
			if c.WriteID == id {
				if item.ID != "" {
					t.Fatal("receipt replay created another follow-up")
				}
				item = c
			}
		}
		return item
	}
	if wait(issue("First attempt", "failed", "")).ID != "" {
		t.Fatal("failed delivery started tracking")
	}
	id := issue("Confirm venue date", "completed", "first")
	c := wait(id)
	if c.State != "waiting" || c.FollowUp != nil {
		t.Fatal("missing wait", c.State)
	}
	if err := s.followCommitments(ctx, c.Due.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	c = wait(id)
	if c.State != "due" || c.FollowUp == nil || !c.FollowUp.Reviewable || exchange(nil) != nil {
		t.Fatal("draft was not local", c.State)
	}
	review := WorkChange{Action: "review_followup", Target: c.ID, Rev: c.Rev, Answer: "Do the new dates work?"}
	next := f.do(review, nil).Requests[0]
	if next.ID == id || next.Proposal.Detail != review.Answer || next.State != "pending" || exchange(nil) != nil {
		t.Fatal("no fresh review")
	}
	f.do(review, ErrWorkChanged)
	reply := func(n, thread, body string, complete bool) {
		t.Helper()
		r := connector.Resource{ID: "mail:" + n, Version: "v" + n, Thread: thread, State: "venue@fixture.example · " + body}
		a.Resources = append(a.Resources, r)
		g.publish(a)
		g.ingest(a, r)
		j := g.take(turn.Route)
		if has := len(j.events[0].Waiting) > 0; has != (thread == "first") {
			t.Fatal("thread scope", thread)
		}
		d := decision{Decision: "silent"}
		if complete {
			d.Fulfilled = c.ID
			d.Proof = body
		}
		s.Process(ctx, j, "", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, d), nil
		}, nil)
	}
	reply("one", "other", "Confirmed for Tuesday", false)
	if wait(id).Responded {
		t.Fatal("different thread matched")
	}
	reply("two", "first", "We received your request", false)
	c = wait(id)
	if !c.Responded || c.State != "due" || c.FollowUp != nil {
		t.Fatal("acknowledgement must not close the commitment")
	}
	f.do(WorkChange{Action: "confirm_write", Target: next.ID, Digest: next.Digest}, ErrWorkChanged)
	reply("three", "first", "Workshop confirmed for Tuesday", true)
	if got := wait(id); got.State != "done" || got.Evidence != "Workshop confirmed for Tuesday" {
		t.Fatal("confirmed reply did not close the loop", got.State)
	}
	if exchange(nil) != nil {
		t.Fatal("wrote after resolution")
	}
	if wait(issue("Last attempt", "unknown", "")).ID != "" {
		t.Fatal("uncertain send started tracking")
	}
}

// Both accounts have the same operation and resource. Only the account
// named in the approved draft may receive it, once, after a fresh read.
func checkLinkedAccounts(f workspaceFixture) {
	g := investigationFixture{f}
	accounts := []connector.Account{
		{ID: "google_aaaaaaaaaaaaaaaa", Label: "Studio", User: "work@example.org", Operations: []string{"create_email"}},
		{ID: "google_bbbbbbbbbbbbbbbb", Label: "Personal", User: "personal@example.org", Operations: []string{"create_email"}},
	}
	poll := func(a connector.Account) *connector.Write {
		r, err := f.store.Exchange(f.ctx, connector.Call{Account: a, Heartbeat: true})
		if err != nil || !r.OK {
			f.t.Fatal("poll", err)
		}
		return r.Write
	}
	accounts[0].Context = connector.AccountContext{Area: "work", People: []string{"Jo Lee"}, Projects: []string{"Exhibit"}}
	accounts[1].Context = connector.AccountContext{Area: "personal"}
	for i := range accounts {
		accounts[i].Resources = []connector.Resource{{ID: "mail:same", State: "commonterm", Version: "one"}, {ID: "calendar:same", Version: "two", State: "2030-05-06T19:00:00Z – 2030-05-06T20:00:00Z busy · " + []string{"Studio review", "Private lunch"}[i]}}
		g.publish(accounts[i])
	}
	checkScopedAgenda(f, accounts)
	var connected int
	for _, c := range f.snapshot().Connections {
		if (c.ID == accounts[0].ID || c.ID == accounts[1].ID) && c.Status == "online" {
			connected++
		}
	}
	if connected != 2 {
		f.t.Fatal("missing linked accounts in the client")
	}
	for i, a := range accounts {
		j := f.send("", "Prepare a message to the venue.")
		results, err := j.searchAccounts(turn.SnapshotQuery{Source: "google", Query: "commonterm"})
		if err != nil || len(results.Entities) != 2 || results.Entities[0].Integration == results.Entities[1].Integration {
			f.t.Fatal("missing or ambiguous search result", err)
		}
		named, err := j.searchAccounts(turn.SnapshotQuery{Source: "google", Query: "Studio commonterm"})
		if err != nil || len(named.Entities) != 1 || named.Entities[0].Integration != accounts[0].ID {
			f.t.Fatal("account label lost", err)
		}
		j.proposals = []agenttools.Proposal{{Tool: "connector_write", Integration: a.ID, Operation: "create_email", Destination: "venue@example.org", Title: "Meeting", Detail: "Please confirm."}}
		f.complete(j, "Ready for review.")
		card := f.snapshot().Requests[0]
		if card.Account != a.User || card.Digest == "" || poll(a) != nil {
			f.t.Fatal("wrong account or missing approval")
		}
		f.do(WorkChange{Action: "confirm_write", Target: card.ID, Digest: card.Digest}, nil)
		other := accounts[1-i]
		g.publish(other)
		if poll(other) != nil || poll(a) != nil {
			f.t.Fatal("sibling consumed or refreshed approval")
		}
		g.publish(a)
		w := poll(a)
		if w == nil || w.ID != card.ID || poll(a) != nil || w.Authorized(other.ID, a.User, time.Now()) {
			f.t.Fatal("consent lost, replayed or transferable")
		}
		if _, err := f.store.Exchange(f.ctx, connector.Call{Account: a, Heartbeat: true, Receipt: &connector.Receipt{ID: w.ID, Outcome: "failed"}}); err != nil {
			f.t.Fatal(err)
		}
	}
}
