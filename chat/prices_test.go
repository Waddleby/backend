package chat

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func gapPlan() agenttools.Scenario {
	a := earlierPlan()
	a.Costs = a.Costs[:1]
	a.Missing = &agenttools.QuoteRequest{Title: "Arrival night", Currency: "CHF", Scope: "shared", Quantity: 1, Brief: "One room at the Station Inn Tokyo on 11 April 2027 including taxes in CHF"}
	return a
}

func checkPriceQuestions(f workspaceFixture) {
	f = projectFixture(f)
	t, ctx, s := f.t, f.ctx, f.store
	v := f.travelProject("Missing-price fixture")
	a := gapPlan()
	j := f.send(v.ID, "Look at the earlier flight and find the missing price. PRIVATE_MEMO")
	j.proposals = []agenttools.Proposal{{Tool: "compare_plan", Alternative: &a}}
	f.complete(j, "I’ll check the room.")
	var id string
	for _, item := range f.snapshot().Scenarios {
		if item.Topic == v.ID {
			id = item.ID
		}
	}
	if x := f.scenario(id).Impact; x.Direction != "unknown" || x.BreakEven != "160" || !x.WorthChecking {
		t.Fatal(x)
	}
	now := time.Now()
	advance := func() {
		t.Helper()
		if err := s.advancePriceChecks(ctx, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	f.do(WorkChange{Action: "initiative", Title: "Quiet"}, nil)
	advance()
	if f.scenario(id).Quote != nil {
		t.Fatal("ignored Quiet")
	}
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	advance()
	q := f.scenario(id).Quote
	if q == nil || q.Status != "scheduled" {
		t.Fatal("not scheduled", q)
	}
	advance()
	if f.scenario(id).Quote.Schedule != q.Schedule {
		t.Fatal("duplicate")
	}
	run := f.run(t, now, true)
	if run.priceCheck == nil || !run.research {
		t.Fatal("not targeted")
	}
	s.Process(ctx, run, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Monitor || !r.Research || r.Tools || r.Interactive || len(r.History) != 1 {
			t.Fatal("read-only price scope")
		}
		prompt := r.History[0].Body
		for _, private := range []string{"PRIVATE_MEMO", "160", "900", "820", "A day earlier", "projectBudget", "Arrival night"} {
			if strings.Contains(prompt, private) {
				t.Fatal("leak", private)
			}
		}
		return turn.Answer{Final: fare("190", "CHF")}, nil
	}, nil)
	a1 := f.scenario(id)
	if a1.Quote.Status != "verified" || a1.Quote.Rate != "190" || a1.Impact.Direction != "more" || a1.Impact.Currencies[0].Delta != "30" {
		t.Fatal("quote missing", a1.Quote, a1.Impact)
	}
	if v2 := f.project(v.ID); v2.Budget.Rev != v.Budget.Rev {
		t.Fatal("lookup changed real costs")
	}
	a.Costs[0].Amount = "1000"
	change := WorkChange{Action: "save_scenario", Target: v.ID, Rev: v.Budget.Rev, Scenario: &ScenarioEdit{ID: id, Rev: a1.Rev, Plan: a}}
	f.do(change, nil)
	advance()
	if f.scenario(id).Quote != nil {
		t.Fatal("spent a check despite no possible savings")
	}
	f.do(WorkChange{Action: "check_price", Target: id, Rev: a1.Rev + 1}, nil)
	run = f.run(t, now, true)
	f.complete(run, fare("80", "USD"))
	a1 = f.scenario(id)
	if a1.Quote.Status != "unverified" || a1.Impact.Direction != "unknown" {
		t.Fatal("accepted wrong currency", a1.Quote)
	}
	a = gapPlan()
	change.Scenario.Plan = a
	change.Scenario.Rev = a1.Rev
	f.do(change, nil)
	advance()
	run = f.run(t, now, true)
	hour := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = hour*60, ((hour+1)%24)*60
	f.complete(run, fare("140", "CHF"))
	s.schedule.start, s.schedule.end = 0, 0
	held := f.scenario(id)
	if held.Quote.Status != "deferred" || held.Quote.Rate != "" {
		t.Fatal("held price leaked", held)
	}
	f.do(WorkChange{Action: "set_people", Target: v.ID, Rev: v.Budget.Rev, Expense: &CostEdit{People: 1}}, nil)
	if err := s.morningBrief(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	a1 = f.scenario(id)
	if !a1.Changed || a1.Quote.Rate != "" || a1.Quote.Status != "cancelled" {
		t.Fatal("stale released", a1.Quote)
	}

	// The higher fare may be worthwhile for a non-price goal. A reviewer
	// can select the existing public question, never supply a new one.
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	owner := f.send(v.ID, "Prioritize more recovery time.")
	owner.proposals = []agenttools.Proposal{{Tool: "update_topic", Target: v.ID, Goal: "Allow a recovery day"}}
	f.complete(owner, "Noted.")
	a.Costs[0].Amount = "1020"
	a.Title = "Extra recovery time"
	id = newID()
	change.CommandID = id
	change.Scenario = &ScenarioEdit{Plan: a}
	change.Rev = f.project(v.ID).Budget.Rev
	f.do(change, nil)
	if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		w, e := readWorkspace(ctx, tx)
		if e != nil {
			return false, e
		}
		return true, s.reviewOne(ctx, tx, w, v.ID, now, false)
	}); err != nil {
		t.Fatal(err)
	}
	job := f.run(t, now.Add(time.Minute), true)
	if job.reviewID == "" || !strings.Contains(job.history[len(job.history)-1].Body, "investigate") {
		t.Fatal("missing review opportunity")
	}
	f.complete(job, `{"investigate":"`+id+`"}`)
	next := f.run(t, now.Add(2*time.Minute), true)
	if next.priceCheck == nil || next.priceCheck.Brief != a.Missing.Brief {
		t.Fatal("unexpected research scope")
	}
	f.complete(next, fare("120", "CHF"))
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)

}
