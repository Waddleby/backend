package agenttools

import "testing"

// A wrong reading fires a price watch or books a wrong cost.
func TestPriceEvidence(t *testing.T) {
	const de, ch, us, com = "https://shop.de/a", "https://shop.ch/a", "https://shop.us/a", "https://shop.com/a"
	for _, c := range []struct {
		quote, unit, source, amount string
		want                        bool
	}{
		{"169.00 €", "EUR", com, "169", true},
		{"169,00 €", "EUR", com, "169", true},
		{"EUR 194,24", "EUR", com, "194.24", true},
		{"1.299,00 €", "EUR", com, "1299", true},
		{"1 299,00 €", "EUR", com, "1299", true},
		{"1\u202f299,00 €", "EUR", com, "1299", true},
		{"1\u00a0299 €", "EUR", com, "1299", true},
		{"$1,299.00", "USD", com, "1299", true},
		{"1.299.000 €", "EUR", com, "1299000", true},
		{"CHF 1'299.–", "CHF", com, "1299", true},
		{"CHF 1’299.00", "CHF", com, "1299", true},
		{"1491.- CHF", "CHF", com, "1491", true},
		{"169,- €", "EUR", com, "169", true},
		{"1.299,– €", "EUR", com, "1299", true},
		{"1491 CHF", "CHF", com, "1491", true},
		{"0,275 €", "EUR", com, "0.275", true},
		{"6.125%", "%", com, "6.125", true},
		// Swiss shops leave the currency out. Elsewhere it could be any.
		{"1491.–", "CHF", ch, "1491", true},
		{"1491.–", "CHF", de, "1491", false},
		{"1491", "CHF", ch, "1491", false},
		// Only the currency or the country of the page settles three digits.
		{"1.299 €", "EUR", de, "1299", true},
		{"$1,299", "USD", com, "1299", true},
		{"¥1,299", "JPY", com, "1299", true},
		{"1.299 €", "EUR", de, "1.299", false},
		{"1.299 €", "EUR", com, "1299", false},
		{"1.299 €", "EUR", com, "1.299", false},
		{"CHF 1.299", "CHF", ch, "1299", false},
		{"CHF 1.299", "CHF", ch, "1.299", false},
		{"$1,299", "USD", de, "1299", false},
		{"$1.299", "USD", us, "1299", false},
		{"1,299,00 €", "EUR", com, "1299", false},
		{"1'29.00 CHF", "CHF", com, "129", false},
		// A changed price, another currency or something that is no price.
		{"169,00 €", "EUR", com, "149", false},
		{"194,24 €", "EUR", com, "194", false},
		{"1 299,00 €", "EUR", com, "299", false},
		{"169,00 €", "CHF", com, "169", false},
		{"2 x 169,00 €", "EUR", com, "169", false},
		{"49,90 €/Monat", "EUR", com, "49.90", false},
		{"RTX 4090 €", "EUR", com, "4090", false},
		{"EUR 20%", "EUR", com, "20", false},
	} {
		n, ok := Measured(c.amount)
		if !ok || PriceEvidence(c.quote, c.unit, c.source, n) != c.want {
			t.Errorf("%s as %s %s on %s: want %v", c.quote, c.unit, c.amount, c.source, c.want)
		}
	}
}

// The owner's costs accept what the message says. A document also needs an
// amount that cannot be two numbers or a rate, or the owner reviews it.
func TestPricesInText(t *testing.T) {
	for _, c := range []struct {
		text, currency, amount string
		cost, document         bool
	}{
		{"Hotel EUR 194,24 and JPY 1,200", "EUR", "194.24", true, true},
		{"Hotel EUR 194,24", "EUR", "194", false, false},
		{"Total 1.299,00 €", "EUR", "1299", true, true},
		{"Total 1 299,00 €", "EUR", "1299", true, false},
		{"Total 1 299,00 €", "EUR", "299", false, false},
		{"2027-04-12 300.00 CHF", "CHF", "300", true, true},
		{"Total CHF 1.299", "CHF", "1.299", false, false},
		{"CHF 100-200", "CHF", "100", false, false},
		{"Abo CHF 49.90/Monat", "CHF", "49.90", true, false},
		{"Sony XM5 EUR 299", "EUR", "5", false, false},
		{"Rabatt in CHF 20 %", "CHF", "20", false, false},
	} {
		cost := CostUpdate{Costs: []Cost{{Title: "Trip", Amount: c.amount, Currency: c.currency, Quantity: 1, Scope: "shared", Stage: "estimated"}}}
		if got := cost.StatedIn(c.text); got != c.cost {
			t.Errorf("cost %s in %q: %v", c.amount, c.text, got)
		}
		r := Record{Title: "Trip", Kind: "invoice", State: "noted", Currency: c.currency, Total: c.amount, Quotes: []string{c.text}}
		if got := r.Supported(); got != c.document {
			t.Errorf("document %s in %q: %v", c.amount, c.text, got)
		}
	}
	r := Record{Title: "Total", Kind: "invoice", State: "noted", Currency: "EUR", Total: "299", Quotes: []string{"Total", "299,00 EUR"}}
	if _, ok := r.Cite("Total 1 299,00 EUR"); ok {
		t.Error("cited the end of a longer price")
	}
	if _, ok := r.Cite("Total 299,00 EUR"); !ok {
		t.Error("refused a whole price")
	}
}
