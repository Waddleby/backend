package agenttools

import (
	"math/big"
	"slices"
	"strings"
)

// Scenario contains only differences from the current plan. Names refer
// to expenses within a single topic, where they are unique.
type QuoteRequest struct {
	Title    string `json:"title"`
	Brief    string `json:"brief"`
	Currency string `json:"currency"`
	Scope    string `json:"scope"`
	Quantity int    `json:"quantity"`
}

func (q QuoteRequest) Cost(amount string) Cost {
	return Cost{Title: q.Title, Amount: amount, Currency: q.Currency, Scope: q.Scope, Quantity: q.Quantity, Stage: "estimated"}
}

type Scenario struct {
	Missing *QuoteRequest `json:"missing,omitempty"`
	Title   string        `json:"title"`
	Note    string        `json:"note,omitempty"`
	Start   string        `json:"start,omitempty"`
	End     string        `json:"end,omitempty"`
	Costs   []Cost        `json:"costs,omitempty"`
	Drops   []string      `json:"drops,omitempty"`
}

func (a Scenario) Valid() bool {
	if !Text(a.Title, 100) || a.Title != strings.TrimSpace(a.Title) || a.Note != "" && !Text(a.Note, 240) {
		return false
	}
	if (a.Start != "" || a.End != "") && (!CleanDate(a.Start) || !CleanDate(a.End) || a.End < a.Start) {
		return false
	}
	if len(a.Drops)+len(a.Costs) > 12 || a.Start == "" && a.Missing == nil && len(a.Drops)+len(a.Costs) == 0 {
		return false
	}
	seen := map[string]bool{}
	if q := a.Missing; q != nil {
		if !q.Cost("0").Valid() || !PublicBrief(q.Brief) || len(a.Drops)+len(a.Costs) >= 12 {
			return false
		}
		seen[strings.ToLower(q.Title)] = true
	}
	for _, v := range a.Costs {
		if !v.Valid() || v.Stage != "estimated" || seen[strings.ToLower(v.Title)] {
			return false
		}
		seen[strings.ToLower(v.Title)] = true
	}
	for _, t := range a.Drops {
		if !Text(t, 100) || strings.TrimSpace(t) != t || seen[strings.ToLower(t)] {
			return false
		}
		seen[strings.ToLower(t)] = true
	}
	return true
}

// NetChange counts only edited lines. Fixed expenses cannot be replaced.
// A note is never part of the arithmetic.
func (a Scenario) NetChange(items []Cost, people int) (string, bool) {
	if a.Missing != nil || len(a.Drops)+len(a.Costs) == 0 {
		return "", true
	}
	totals := map[string]*big.Int{}
	add := func(c Cost, remove bool) bool {
		if c.Stage == "committed" || c.Stage == "actual" || !c.Valid() || people < 1 {
			return false
		}
		n := c.Value(people)
		if remove {
			n.Neg(n)
		}
		if totals[c.Currency] == nil {
			totals[c.Currency] = new(big.Int)
		}
		totals[c.Currency].Add(totals[c.Currency], n)
		return true
	}
	for _, old := range items {
		if slices.ContainsFunc(a.Drops, func(x string) bool { return strings.EqualFold(old.Title, x) }) ||
			slices.ContainsFunc(a.Costs, func(x Cost) bool { return strings.EqualFold(old.Title, x.Title) }) {
			if !add(old, true) {
				return "", false
			}
		}
	}
	for _, drop := range a.Drops {
		if !slices.ContainsFunc(items, func(c Cost) bool { return strings.EqualFold(drop, c.Title) }) {
			return "", false
		}
	}
	for _, c := range a.Costs {
		if !add(c, false) {
			return "", false
		}
	}
	var deltas []string
	for currency, n := range totals {
		if n.Sign() == 0 {
			continue
		}
		value := new(big.Rat).SetFrac(n, big.NewInt(10000)).FloatString(4)
		deltas = append(deltas, currency+" "+strings.TrimRight(strings.TrimRight(value, "0"), "."))
	}
	if len(deltas) == 0 {
		return "0", true
	}
	slices.Sort(deltas)
	return strings.Join(deltas, ", "), true
}

func scenarioSchema() map[string]any {
	cost := costSchema("estimated")
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"title"}, "properties": map[string]any{
		"title": map[string]any{"type": "string", "minLength": 1, "maxLength": 100},
		"missing": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"title", "brief", "currency", "scope", "quantity"}, "properties": map[string]any{
			"title":    map[string]any{"type": "string", "minLength": 1, "maxLength": 100},
			"brief":    map[string]any{"type": "string", "minLength": 1, "maxLength": 240},
			"currency": map[string]any{"type": "string", "pattern": currencyCode.String()},
			"scope":    map[string]any{"type": "string", "enum": []string{"shared", "person"}},
			"quantity": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000},
		}},
		"note":  map[string]any{"type": "string", "maxLength": 240},
		"start": map[string]any{"type": "string", "maxLength": 10},
		"end":   map[string]any{"type": "string", "maxLength": 10},
		"costs": map[string]any{"type": "array", "items": cost, "maxItems": 12},
		"drops": map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": 100}, "maxItems": 12},
	}}
}
