package chat

import (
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
