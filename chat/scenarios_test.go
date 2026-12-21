package chat

import (
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
)

func earlierPlan() agenttools.Scenario {
	fares := travelCosts().Costs[:2]
	fares[0].Amount = "820"
	fares[0].Stage = "estimated"
	fares[1].Quantity++
	return agenttools.Scenario{Title: "A day earlier", Start: "2027-04-11", End: "2027-04-15", Costs: fares, Note: "Same hotel, one more night"}
}

func TestCompareWholeTrip(t *testing.T) {
	b := Budget{People: 2}
	for _, c := range travelCosts().Costs {
		if err := b.put("", c, false); err != nil {
			t.Fatal(err)
		}
	}
	a := earlierPlan()
	x := scenarioImpact(b, a, &ProjectLimits{Start: "2027-04-12", End: "2027-04-15", Budget: "1190", Basis: "person", Currency: "CHF"})
	if x.Direction != "more" || len(x.Currencies) != 2 || x.Currencies[0].Delta != "30" || x.Currencies[0].Remaining != "-20" || x.Currencies[1].Delta != "0" || x.StartDays != -1 || len(x.Warnings) != 2 {
		t.Fatal(x)
	}
	if b.Items[0].Amount != "900" || b.Items[1].Quantity != 3 {
		t.Fatal("scenario modified baseline")
	}
	a.Drops = []string{"Tickets"}
	if _, ok := a.NetChange(travelCosts().Costs, b.People); ok || !scenarioImpact(b, a, nil).Blocked {
		t.Fatal("dropped paid expense")
	}
	a.Drops = nil
	a.Costs[0].Currency = "EUR"
	if net, ok := a.NetChange(travelCosts().Costs, b.People); !ok || net != "CHF -1610, EUR 1640" || scenarioImpact(b, a, nil).Direction != "mixed" {
		t.Fatal("expected separate group totals for the old fare, extra night and replacement fare", net)
	}
}

func (f workspaceFixture) travelProject(title string) WorkTopic {
	f.t.Helper()
	id := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: id, Title: title}, nil)
	j := f.send(id, "For two people, set the flight to CHF 900 each, the room to CHF 190 for three nights. JPY 1,200 tickets paid.")
	costs := travelCosts()
	j.proposals = []agenttools.Proposal{{Tool: "record_costs", Detail: "For two people", Budget: &costs}}
	f.complete(j, "Recorded")
	return f.project(id)
}

func (f workspaceFixture) scenario(id string) ProjectScenario {
	f.t.Helper()
	for _, plan := range f.snapshot().Scenarios {
		if plan.ID == id {
			return plan
		}
	}
	f.t.Fatal("scenario missing")
	return ProjectScenario{}
}

func checkMainComparison(f workspaceFixture) {
	f = projectFixture(f)
	j := f.send("", "Compare a day earlier on our trip for two. Flight CHF 900 each. The hotel is CHF 190 a night and tickets JPY 1,200.")
	a := earlierPlan()
	u := travelCosts()
	j.proposals = []agenttools.Proposal{
		{Tool: "create_topic", Title: "Routed trip", Background: "none"},
		{Tool: "record_costs", Detail: "Flight CHF 900 each", Budget: &u},
		{Tool: "compare_plan", NetChange: "CHF 30", Alternative: &a},
	}
	f.complete(j, "I’ve put the comparison in the trip.")
	w := f.snapshot()
	for _, v := range w.Topics {
		if v.Title != "Routed trip" {
			continue
		}
		for _, plan := range w.Scenarios {
			if plan.Topic != v.ID {
				continue
			}
			if plan.Message != "" || plan.Impact.Currencies[0].Delta != "30" || len(plan.Impact.Lines) != 2 {
				f.t.Fatal("comparison scope", plan)
			}

			return
		}
	}
	f.t.Fatal("missing linked scenario")
}

func checkScenarios(f workspaceFixture) {
	f = projectFixture(f)
	v := f.travelProject("Scenario test")
	draft := earlierPlan()
	draft.Title = "Mountain route"
	j := f.send(v.ID, "Would a fare of CHF 820 per person save money with an extra night?")
	j.proposals = []agenttools.Proposal{{Tool: "compare_plan", NetChange: "CHF -160", Alternative: &draft}}
	if err := f.store.finish(f.ctx, j, "Cheaper."); err != ErrWorkChanged {
		f.t.Fatal("missing extra night should prevent commit", err)
	}
	j.proposals[0].NetChange = "CHF 30"
	f.complete(j, "Compared the alternatives.")
	var saved ProjectScenario
	for _, s := range f.snapshot().Scenarios {
		if s.Topic == v.ID {
			saved = s
		}
	}
	if saved.Rev != 1 || saved.Message == "" || saved.Changed || saved.Impact.Currencies[0].Delta != "30" {
		f.t.Fatal(saved)
	}
	for _, prompt := range []string{"Compare the mountain route.", "Compare the mountain routes."} {
		question := f.send("", prompt)
		var matched bool
		for _, entry := range question.history {
			if entry.Author == "workspace" {
				matched = strings.Contains(entry.Body, `"scenarioMatches":["Mountain route"]`)
				if strings.Contains(entry.Body, draft.Note) {
					f.t.Fatal("private scenario details in Main Chat")
				}
			}
		}
		if matched != (prompt == "Compare the mountain route.") {
			f.t.Fatal("wrong scenario match", prompt)
		}
		f.complete(question, "Checked.")
	}
	f.do(WorkChange{Action: "set_people", Target: v.ID, Rev: v.Budget.Rev, Expense: &CostEdit{People: 3}}, nil)
	s := f.scenario(saved.ID)
	if !s.Changed || s.Impact.Currencies[0].Delta != "-50" {
		f.t.Fatal(s)
	}
	x := WorkChange{Action: "save_scenario", Target: v.ID, Rev: v.Budget.Rev, Scenario: &ScenarioEdit{ID: s.ID, Rev: s.Rev, Plan: draft}}
	f.do(x, ErrWorkChanged)
	x.Rev++
	f.do(x, nil)
	f.do(x, ErrWorkChanged)
	f.do(WorkChange{Action: "delete_scenario", Target: s.ID, Rev: s.Rev}, ErrWorkChanged)
	if got := f.scenario(saved.ID); got.Rev != 2 || got.Changed {
		f.t.Fatal(got)
	}

}
