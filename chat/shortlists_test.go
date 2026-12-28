package chat

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func stayList(amount string) agenttools.Comparison {
	return agenttools.Comparison{Title: "Tokyo stays", Basis: "night", Category: "stay", Options: []agenttools.Option{
		{Name: "Harbour", Tradeoff: "Near the station", Availability: "available", Price: "145", Currency: "CHF", Quote: "CHF 145", Source: "https://example.org/harbour", Start: "2027-04-12", End: "2027-04-14"},
		{Name: "Orchard", Tradeoff: "Longer walk", Availability: "available", Price: amount, Currency: "CHF", Quote: "CHF " + amount, Source: "https://example.org/orchard", Start: "2027-04-12", End: "2027-04-14"},
	}}
}

func comparisonReply(c agenttools.Comparison) string {
	b, _ := json.Marshal(c)
	return "Compare these hotels.\nhttps://example.org/harbour\nhttps://example.org/orchard\nSHORTLIST " + string(b)
}

func TestComparisonEvidence(t *testing.T) {
	response := comparisonReply(stayList("110"))
	cases := []struct {
		input string
		valid bool
	}{
		{response, true}, {strings.Replace(response, "CHF 110", "CHF 101", 1), false},
		{strings.Replace(response, "CHF 110", "USD 110", 1), false},
		{strings.Replace(response, "example.org/orchard", "other.example.org/", 1), false},
		{strings.Replace(response, "Orchard", "harbour", 1), false},
		{strings.Replace(response, "2027-04-12", "2027-02-30", 1), false},
		{response + "\n{}", false},
	}
	for _, tc := range cases {
		body, c := splitComparison(tc.input)
		if (c != nil) != tc.valid || strings.Contains(body, "SHORTLIST") || !strings.HasPrefix(body, "Compare") {
			t.Error(tc.input)
		}
	}
}

func (f workspaceFixture) compareHotels(topic, task, amount string, at time.Time) {
	f.t.Helper()
	j := f.send(topic, "Compare prices for Tokyo hotels again")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", TaskID: task, Detail: "Compare Tokyo stays for April 12 to 14 in CHF per night"}}
	f.complete(j, "I’ll check.")
	run := f.run(f.t, at, true)
	if !run.research || run.topic != topic {
		f.t.Fatal("incorrect comparison topic")
	}
	c := stayList(amount)
	if amount == "110" {
		c.Title = "Another title for the same hotels"
	}
	f.complete(run, comparisonReply(c))
}

func (f workspaceFixture) board(topic string) Shortlist {
	f.t.Helper()
	for _, b := range f.snapshot().Shortlists {
		if b.Topic == topic {
			return b
		}
	}
	f.t.Fatal("no shortlist")
	return Shortlist{}
}
