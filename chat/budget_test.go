package chat

import (
	"math/big"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
)

func travelCosts() agenttools.CostUpdate {
	return agenttools.CostUpdate{People: 2, Costs: []agenttools.Cost{
		{Title: "Flight", Amount: "900", Currency: "CHF", Quantity: 1, Scope: "person", Stage: "selected"},
		{Title: "Room", Amount: "190", Currency: "CHF", Quantity: 3, Scope: "shared", Stage: "estimated"},
		{Title: "Tickets", Amount: "1200", Currency: "JPY", Quantity: 2, Scope: "shared", Stage: "actual"},
	}}
}

func TestProjectBudget(t *testing.T) {
	u := travelCosts()
	if !u.StatedIn("Flight CHF 900, room CHF 190, tickets JPY 1,200") || u.StatedIn("Flight CHF 900, room CHF 190, tickets USD 1200") {
		t.Fatal("amount grounding")
	}
	b := Budget{People: u.People}
	for _, c := range u.Costs {
		if err := b.put("", c, false); err != nil {
			t.Fatal(err)
		}
	}
	b.summarize(&ProjectLimits{Budget: "1200", Currency: "CHF", Basis: "person"})
	if len(b.Totals) != 2 || b.Totals[0].Forecast != "2370" || b.Totals[0].Remaining != "30" || b.Totals[0].PerPerson != "1185" || b.Totals[1].Actual != "2400" || b.Totals[1].Remaining != "" {
		t.Fatal(b.Totals)
	}
	b.Items[0].Stage = "committed"
	b.summarize(nil)
	if b.Totals[0].Committed != "1800" || b.Totals[0].Forecast != "2370" || b.Totals[0].Selected != "0" {
		t.Fatal("stage counted twice")
	}
	b.People = 3
	b.Items[1].Amount = "0.0001"
	b.Items[1].Quantity = 1
	b.summarize(nil)
	if b.Totals[0].Forecast != "2700.0001" || b.Items[1].Total != "0.0001" {
		t.Fatal("lost precision")
	}
	b.People = 10000
	b.Items[0].Amount = "99999999999.9999"
	b.Items[0].Quantity = 10000
	b.summarize(nil)
	if b.Totals[0].Forecast != "9999999999999990000.0001" {
		t.Fatal("overflow", b.Totals[0])
	}
}

func (f workspaceFixture) project(id string) WorkTopic {
	f.t.Helper()
	for _, w := range f.snapshot().Topics {
		if w.ID == id {
			return w
		}
	}
	f.t.Fatal("unknown project", id)
	return WorkTopic{}
}

func TestPartyChangePreservesBills(t *testing.T) {
	b := Budget{People: 2}
	c := travelCosts().Costs[0]
	c.Stage = "committed"
	if err := b.put("", c, false); err != nil {
		t.Fatal(err)
	}
	b.People = 3
	c.Stage = "actual"
	if err := b.put(b.Items[0].ID, c, false); err != nil {
		t.Fatal(err)
	}
	b.summarize(nil)
	if b.Totals[0].Actual != "1800" || b.Totals[0].PerPerson != "600" {
		t.Fatalf("changed recorded spend: %+v", b.Totals)
	}
}

func checkProjectBudget(f workspaceFixture) {
	f = projectFixture(f)
	j := f.send("", "Plan a trip for two. Flight CHF 900 each, room CHF 190 for three nights, tickets JPY 1,200.")
	u := travelCosts()
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Title: "Expenses test", Background: "none"}, {Tool: "record_costs", Budget: &u, Detail: "Flight CHF 900 each"}}
	f.complete(j, "Costs saved.")
	var topic string
	for _, v := range f.snapshot().Topics {
		if v.Title == "Expenses test" {
			topic = v.ID
		}
	}
	b := f.project(topic).Budget
	if b == nil || b.People != 2 || len(b.Items) != 3 || b.Totals[0].Forecast != "2370" {
		f.t.Fatal(b)
	}
	x := u.Costs[1]
	x.Stage = "actual"
	update := WorkChange{Action: "save_cost", Target: topic, Rev: b.Rev, CommandID: newID(), Expense: &CostEdit{Cost: &x, ID: b.Items[1].ID}}
	f.do(update, nil)
	f.do(update, nil)
	update.CommandID = newID()
	f.do(update, ErrWorkChanged)
	b = f.project(topic).Budget
	if b.Totals[0].Actual != "570" || b.Totals[0].Forecast != "2370" {
		f.t.Fatal("duplicate charge")
	}
	f.do(WorkChange{Action: "set_people", Target: topic, Rev: b.Rev, Expense: &CostEdit{People: 3}}, nil)
	b = f.project(topic).Budget
	if b.Totals[0].Forecast != "3270" {
		f.t.Fatal(b.Totals)
	}
	f.do(WorkChange{Action: "remove_cost", Target: topic, Rev: b.Rev, Expense: &CostEdit{ID: b.Items[0].ID}}, nil)
	j = f.send(topic, "How are my expenses?")
	hasBudget := func(l line) bool { return l.Author == "workspace" && strings.Contains(l.Body, "projectBudget") }
	if !slices.ContainsFunc(j.history, hasBudget) {
		f.t.Fatal("missing private context")
	}
	f.complete(j, "Updated.")
	j = f.send("", "Other plans")
	if slices.ContainsFunc(j.history, hasBudget) {
		f.t.Fatal("budget crossed topic")
	}

	f.complete(j, "No change")

}

func TestMoneyScale(t *testing.T) {
	for raw, want := range map[string]string{
		"0": "0", "1": "0.0001", "-500": "-0.05", "120000": "12", "-10000": "-1",
		"-9223372036854775808": "-922337203685477.5808", "100000000000000000001": "10000000000000000.0001",
	} {
		n, ok := new(big.Int).SetString(raw, 10)
		if !ok || money(n) != want {
			t.Errorf("money(%s) = %q, want %q", raw, money(n), want)
		}
	}
}
