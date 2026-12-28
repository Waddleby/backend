package chat

import (
	"strings"
	"testing"
)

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
