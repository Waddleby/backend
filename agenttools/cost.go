package agenttools

import (
	"math/big"
	"regexp"
	"slices"
	"strings"
)

// Cost is a single unit rate. A shared item is bought once for the group,
// while a person item is bought once per member for each unit.
type Cost struct {
	Title    string `json:"title"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	Quantity int    `json:"quantity"`
	Scope    string `json:"scope"`
	Stage    string `json:"stage"`
}

type CostUpdate struct {
	People int    `json:"people,omitzero"`
	Costs  []Cost `json:"costs,omitempty"`
}

// Value uses four decimal places. A group total can exceed int64.
func (c Cost) Value(people int) *big.Int {
	rate, _ := Measured(c.Amount)
	q := int64(c.Quantity)
	if c.Scope == "person" {
		q *= int64(people)
	}
	return new(big.Int).Mul(big.NewInt(rate), big.NewInt(q))
}

func (c Cost) Valid() bool {
	_, ok := Measured(c.Amount)
	return ok && currencyCode.MatchString(c.Currency) && Text(c.Title, 100) && strings.TrimSpace(c.Title) == c.Title &&
		c.Quantity > 0 && c.Quantity <= 10000 && (c.Scope == "person" || c.Scope == "shared") &&
		slices.Contains([]string{"estimated", "selected", "committed", "actual"}, c.Stage)
}

func (u CostUpdate) Valid() bool {
	if u.People < 0 || u.People > 10000 || u.People == 0 && len(u.Costs) == 0 || len(u.Costs) > 12 {
		return false
	}
	for i, c := range u.Costs {
		if !c.Valid() || slices.ContainsFunc(u.Costs[:i], func(other Cost) bool { return strings.EqualFold(c.Title, other.Title) }) {
			return false
		}
	}
	return true
}

var rateInText = regexp.MustCompile(`(?i)(?:[a-z]{3}|[€$£¥])\s*[0-9]+(?:[’',][0-9]{3})*(?:\.[0-9]+)?|[0-9]+(?:[’',][0-9]{3})*(?:\.[0-9]+)?\s*(?:[a-z]{3}|[€$£¥])`)

// The model may label a stated expense. It cannot turn a web quote,
// a prior message or its own estimate into owner-reported spending.
func (u CostUpdate) StatedIn(owner string) bool {
	if !u.Valid() {
		return false
	}
	quotes := rateInText.FindAllString(owner, -1)
	for _, c := range u.Costs {
		n, _ := Measured(c.Amount)
		if !slices.ContainsFunc(quotes, func(q string) bool { return PriceEvidence(strings.ReplaceAll(q, ",", ""), c.Currency, n) }) {
			return false
		}
	}
	return true
}

func costSchema(stages ...string) map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"title", "amount", "currency", "quantity", "scope", "stage"}, "properties": map[string]any{
		"title":    map[string]any{"type": "string", "minLength": 1, "maxLength": 100},
		"amount":   map[string]any{"type": "string", "pattern": decimalValue.String()},
		"currency": map[string]any{"type": "string", "pattern": currencyCode.String()},
		"quantity": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000},
		"scope":    map[string]any{"type": "string", "enum": []string{"shared", "person"}},
		"stage":    map[string]any{"type": "string", "enum": stages},
	}}
}

func costUpdateSchema() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "properties": map[string]any{
		"people": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000},
		"costs":  map[string]any{"type": "array", "minItems": 1, "maxItems": 12, "items": costSchema("estimated", "selected", "committed", "actual")},
	}}
}
