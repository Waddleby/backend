package agenttools

import (
	"slices"
	"strings"
	"testing"
)

func TestRecordCitations(t *testing.T) {
	r := Record{Kind: "Studio permit", Title: "Lake Studio", State: "confirmed", Reference: "LS-902", Start: "2031-05-30", Currency: "CHF", Total: "190", Quotes: []string{"Lake Studio LS-902", "May 30, 2031", "Total CHF 190.00"}, Facts: []RecordFact{{"Room", "Lake Studio"}}}
	text := "Lake\n Studio LS-902\fBooked May 30, 2031\fTotal CHF 190.00"
	pages, ok := r.Cite(text)
	if !ok || !slices.Equal(pages, []int{1, 2, 3}) || !r.Supported() {
		t.Fatal(pages, ok, r.Supported())
	}
	if _, ok := r.Cite(strings.Replace(text, "LS-902", "LS-802", 1)); ok {
		t.Fatal("invented ref")
	}
	r.Reference = "LS-90"
	if _, ok := r.Cite(text); ok {
		t.Fatal("partial ref")
	}
	r.Reference = "LS-902"
	r.Total = "19"
	if r.Supported() {
		t.Fatal("partial amount")
	}
	r.Total = "190"
	r.Start = "2031-05-31"
	if r.Supported() {
		t.Fatal("invented date")
	}
	r.Start = "2031-02-29"
	if r.Valid() {
		t.Fatal("false leap day")
	}
	r.Start = "2031-05-30"
	r.Facts[0].Value = "imaginary"
	if _, ok := r.Cite(text); ok {
		t.Fatal("invented field")
	}
}

func TestWholePassage(t *testing.T) {
	for _, tt := range []struct {
		source, quote string
		ok            bool
	}{
		{"CHF 640.90", "CHF 640", false}, {"CHF 640.90", "90", false}, {"CHF 640.90", "CHF 640.90", true},
		{"AB244", "AB24", false}, {"USD 900,000", "USD 900", false}, {"USD 900, confirmed.", "USD 900", true},
		{"CHF 640,00", "CHF 640", false}, {"CHF 100.20 and CHF 100", "CHF 100", true},
	} {
		if exactPassage(tt.source, tt.quote) != tt.ok {
			t.Error(tt)
		}
	}
}

func TestDeadlineScope(t *testing.T) {
	r := Record{Kind: "Permit", Title: "Market", State: "confirmed", Quotes: []string{"Market permit due 2030-07-12"}}
	for _, d := range []Deadline{{Kind: "Alternative"}, {Kind: "filing", Lead: "0s"}, {Kind: "filing", Lead: "-1h"}, {Kind: "filing", Lead: "8785h"}} {
		d.When = "2030-07-12"
		r.Deadlines = []Deadline{d}
		if r.Valid() {
			t.Errorf("accepted invalid follow-up %+v", d)
		}
	}
}

func TestRecordMessages(t *testing.T) {
	for _, example := range []struct {
		text, amount string
		ok           bool
	}{
		{"CHF 640", "640", true}, {"Paid 640 CHF", "640", true}, {"Total 640.50 CHF", "640.5", true}, {"CHF 640.50", "640", false}, {"CHF 640.00", "640", true}, {"CHF 1'640.10", "1640.1", true}, {"CHF 2,500.01", "2500.01", true}, {"CHF 3,14", "314", false}, {"CHF 640.01", "640", false}, {"GBP 640", "640", false},
	} {
		r := Record{State: "paid", Title: "Ticket", Kind: "Pass", Currency: "CHF", Paid: example.amount, Quotes: []string{"Ticket", example.text}}
		if !r.Valid() || r.Supported() != example.ok {
			t.Error(example)
		}
	}
}
