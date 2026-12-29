package chat

import (
	"strings"
	"testing"
)

// One price that fails the check must not cost the owner the whole list, and
// the wrong amount must not reach it.
func TestShortlistKeepsUnconfirmedPrice(t *testing.T) {
	const page = "https://shop.test/a"
	_, c := splitComparison("Two offers.\n" + page + "\n" + `SHORTLIST {"title":"Headphones","category":"product","basis":"item","options":[` +
		`{"name":"North","availability":"available","tradeoff":"Lighter","price":"169.00","currency":"EUR","quote":"169,00 €","source":"` + page + `"},` +
		`{"name":"South","availability":"available","tradeoff":"Louder","price":"149.00","currency":"EUR","quote":"194,24 €","source":"` + page + `"}]}`)
	if c == nil {
		t.Fatal("lost the list")
	}
	north, south := c.Options[0], c.Options[1]
	if north.Price != "169.00" || south.Price != "" || south.Currency != "" || !strings.HasPrefix(south.Tradeoff, "Price not confirmed: 194,24 €.") {
		t.Fatalf("%+v", c.Options)
	}
}
