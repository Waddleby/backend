package chat

import (
	"strings"
	"testing"
	"time"
)

func TestAvailabilityTransition(t *testing.T) {
	q := stayList("120").Options[0]
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	old := PricePoint{Start: q.Start, End: q.End, Source: q.Source, Availability: "unavailable", Observed: now.Add(-time.Hour)}
	b := Shortlist{Category: "stay", Basis: "night", Options: []Choice{{ID: "inn", State: "open", Current: true, Report: q, Observed: now, History: []PricePoint{old}}}}
	if _, ok := availableAgain(b, ProjectLimits{}); !ok {
		t.Fatal("missed reopening")
	}
	for _, change := range []func(*PricePoint){func(p *PricePoint) { p.Availability = "unknown" }, func(p *PricePoint) { p.Source += "other" }, func(p *PricePoint) { p.End = "" }, func(p *PricePoint) { p.Observed = now }} {
		p := old
		change(&p)
		b.Options[0].History[0] = p
		if _, ok := availableAgain(b, ProjectLimits{}); ok {
			t.Fatal("incomparable change", p)
		}
	}
}

func TestOpportunityMath(t *testing.T) {
	c := stayList("124.75")
	b := Shortlist{ID: "list", Category: c.Category, Basis: c.Basis, Topic: "a", Options: []Choice{
		{ID: "o1", State: "selected", Current: true, Report: c.Options[0]},
		{ID: "o2", State: "open", Current: true, Report: c.Options[1]}}}
	o, ok := savings(b, ProjectLimits{})
	if !ok || !strings.Contains(o.Title, "CHF 20.25 per night") || !strings.Contains(o.Detail, "CHF 40.5 over 2 nights") {
		t.Fatal(o)
	}
	b.Options[1].Report.Currency = "JPY"
	if _, found := savings(b, ProjectLimits{}); found {
		t.Fatal("mixed currency")
	}
	b.Options[1].Report.Currency = "CHF"
	b.Category, b.Basis = "flight", "person"
	b.Options[1].Report.Start = "2027-04-11"
	extra := b.Options[1]
	extra.ID, extra.Report.Name, extra.Report.Price, extra.Report.Quote = "o3", "Aspen Air", "139", "CHF 139"
	withPreference := b
	withPreference.Options = append(withPreference.Options, extra)
	limits := ProjectLimits{Airlines: "Aspen Air"}
	drops := priceDrops(withPreference, limits)
	if len(drops) != 2 || drops[0].option == "o3" {
		t.Fatal("soft preference overrode arithmetic", drops)
	}
	g := tradeoffGroup(drops, limits)
	pick := g.selectRows(`{"choices":[{"source":"S2","priority":3,"suggestion":"Consider the shorter connection."}]}`)
	if len(pick) != 1 || pick[0].option != "o3" || pick[0].Title != drops[1].Title {
		t.Fatal("failed to select verified offer", pick)
	}
	w := Workspace{Topics: []WorkTopic{{ID: "a"}, {ID: "b", Title: "City stay", Limits: &ProjectLimits{Start: "2027-04-12", End: "2027-04-14"}}}, Shortlists: []Shortlist{b}}
	w.recommendations(map[string]string{"list": ""})
	if len(w.Opportunities) != 1 || !strings.Contains(w.Opportunities[0].Detail, "1 day earlier") || w.Opportunities[0].Related != "" {
		t.Fatal("shift", w.Opportunities)
	}
	w.Opportunities = nil
	w.Links = []Link{{Kind: "project", Topic: "a", Reference: "trip:2027"}, {Kind: "project", Topic: "b", Reference: "trip:2027"}}
	w.recommendations(map[string]string{"list": ""})
	if len(w.Opportunities) != 1 || w.Opportunities[0].Related != "b" {
		t.Fatal("cross-project dates", w.Opportunities)
	}
	w.Opportunities = nil
	w.Shortlists[0].Options[1].Report.Availability = "unknown"
	w.recommendations(map[string]string{"list": ""})
	if len(w.Opportunities) != 0 {
		t.Fatal("unverified inventory")
	}
}

func checkOpportunities(f workspaceFixture) {
	f = projectFixture(f)
	t := f.t
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Opportunity fixture"}, nil)
	now := time.Now().Add(time.Minute)
	compare := func(amount string) { now = now.Add(time.Minute); f.compareHotels(topic, "", amount, now) }
	one := func(want bool) Opportunity {
		t.Helper()
		for _, o := range f.snapshot().Opportunities {
			if o.Topic == topic {
				if !want {
					t.Fatal("stale opportunity", o)
				}
				return o
			}
		}
		if want {
			t.Fatal("no verified saving")
		}
		return Opportunity{}
	}
	compare("150")
	one(false)
	b := f.board(topic)
	f.do(WorkChange{Action: "select_option", Target: b.Options[0].ID, Rev: b.Rev}, nil)
	compare("120")
	o := one(true)
	if o.ID != b.ID || !strings.Contains(o.Title, "CHF 25") {
		t.Fatal(o)
	}
	f.do(WorkChange{Action: "dismiss_opportunity", Target: o.ID, Rev: o.Rev - 1}, ErrWorkChanged)
	f.do(WorkChange{Action: "dismiss_opportunity", Target: o.ID, Rev: o.Rev}, nil)
	one(false)
	compare("120.00")
	one(false)
	compare("109")
	one(true)
	f.do(WorkChange{Action: "initiative", Title: "Quiet"}, nil)
	one(false)
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	b = f.board(topic)
	f.do(WorkChange{Action: "dismiss_option", Target: b.Options[1].ID, Rev: b.Rev}, nil)
	one(false)
	f.do(WorkChange{Action: "restore_option", Target: b.Options[1].ID, Rev: b.Rev + 1}, nil)
	one(true)
	compare("151")
	one(false)
	compare("101")
	one(true)

}

func TestOpportunityAfterMissingCost(t *testing.T) {
	now := time.Now()
	p := ProjectScenario{Plan: gapPlan(), Quote: &PriceQuote{Status: "verified", Source: "https://hotel.test", Checked: &now}, Impact: Impact{Direction: "less", Currencies: []BalanceChange{{Currency: "CHF", Before: "1200", After: "1100", Delta: "-100"}}}}
	if o, ok := scenarioOpportunity(p); !ok || o.Impact == nil || !strings.Contains(o.Title, "CHF 100") {
		t.Fatal(o)
	}
	p.Quote.Status = "deferred"
	if _, ok := scenarioOpportunity(p); ok {
		t.Fatal("unpublished quote")
	}
	p.Quote.Status = "verified"
	p.Changed = true
	if _, ok := scenarioOpportunity(p); ok {
		t.Fatal("stale plan")
	}
}
