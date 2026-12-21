package agenttools

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// A comparison is one snapshot. Selection, identity and timestamps are
// assigned by Waddleby and deliberately absent from the model's input type.
type Comparison struct {
	Title    string   `json:"title"`
	Category string   `json:"category"`
	Basis    string   `json:"basis"`
	Options  []Option `json:"options"`
}

type Option struct {
	Name         string `json:"name"`
	Availability string `json:"availability"`
	Tradeoff     string `json:"tradeoff"`
	Price        string `json:"price,omitempty"`
	Currency     string `json:"currency,omitempty"`
	Quote        string `json:"quote,omitempty"`
	Source       string `json:"source,omitempty"`
	Start        string `json:"start,omitempty"`
	End          string `json:"end,omitempty"`
}

var currencyCode = regexp.MustCompile("^[A-Z]{3}$")
var comparisonKinds = []string{"flight", "stay", "product", "job", "other"}
var priceBases = []string{"person", "night", "total", "item", "month", "year", "unknown"}

func CleanDate(d string) bool {
	_, err := time.Parse(time.DateOnly, d)
	return err == nil && !strings.HasPrefix(d, "0000")
}

func (c Comparison) Valid() bool {
	if !Text(c.Title, 80) || strings.TrimSpace(c.Title) != c.Title || !slices.Contains(comparisonKinds, c.Category) || !slices.Contains(priceBases, c.Basis) || len(c.Options) < 2 || len(c.Options) > 6 {
		return false
	}
	for i, o := range c.Options {
		if !Text(o.Name, 100) || strings.TrimSpace(o.Name) != o.Name || !Text(o.Tradeoff, 220) || strings.Contains(o.Name+o.Tradeoff, "://") || !slices.Contains([]string{"available", "unavailable", "unknown"}, o.Availability) || slices.ContainsFunc(c.Options[:i], func(v Option) bool { return strings.EqualFold(v.Name, o.Name) }) {
			return false
		}
		if o.Start != "" && !CleanDate(o.Start) || o.End != "" && (o.Start == "" || !CleanDate(o.End) || o.End < o.Start) {
			return false
		}
		if o.Source != "" {
			u, err := url.Parse(o.Source)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(o.Source) > 1200 || strings.ContainsAny(o.Source, " \t\r\n") {
				return false
			}
		}
		if o.Price != "" {
			if amount, ok := Measured(o.Price); !ok || !PriceEvidence(o.Quote, o.Currency, amount) || !currencyCode.MatchString(o.Currency) || !Text(o.Quote, 80) {
				return false
			}
		} else if o.Currency != "" || o.Quote != "" {
			return false
		}
	}
	return true
}

// In a direct conversation only organize choices the owner supplied.
// A live public search has its own source checks. No inferred prices.
func (c Comparison) StatedIn(owner string) bool {
	if !c.Valid() {
		return false
	}
	for _, o := range c.Options {
		if !ContainsReference(owner, o.Name) || o.Availability != "unknown" || o.Quote != "" && !ContainsReference(owner, o.Quote) || !strings.Contains(owner, o.Source) || !strings.Contains(owner, o.Start) || !strings.Contains(owner, o.End) {
			return false
		}
	}
	return true
}

func comparisonSchema() map[string]any {
	text := func(n int) map[string]any { return map[string]any{"type": "string", "minLength": 1, "maxLength": n} }
	enum := func(a []string) map[string]any { return map[string]any{"type": "string", "enum": a} }
	object := func(fields map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
	}
	opt := object(map[string]any{"name": text(100), "tradeoff": text(220), "availability": enum([]string{"unknown"}), "price": text(16), "currency": text(3), "quote": text(80), "source": text(1200), "start": text(10), "end": text(10)}, "name", "tradeoff", "availability")
	return object(map[string]any{"title": text(80), "category": enum(comparisonKinds), "basis": enum(priceBases), "options": map[string]any{"type": "array", "minItems": 2, "maxItems": 6, "items": opt}}, "title", "category", "basis", "options")
}

var quotedAmount = regexp.MustCompile(`^(?:[0-9]+|[0-9]{1,3}(?:['’][0-9]{3})+)(?:\.[0-9]+)?$`)

// Require a single paired amount and unit. The normalized unit in the
// observation must separately agree with the owner's rule. Never convert.
func PriceEvidence(evidence, unit string, amount int64) bool {
	text := strings.ToUpper(strings.TrimSpace(evidence))
	code := strings.ToUpper(unit)
	names := []string{code}
	switch code {
	case "USD":
		names = append(names, "US$", "$")
	case "EUR":
		names = append(names, "€")
	case "GBP":
		names = append(names, "£")
	case "JPY":
		names = append(names, "¥", "円")
	case "CAD":
		names = append(names, "CA$", "C$")
	case "AUD":
		names = append(names, "A$")
	case "CHF":
		names = append(names, "FR.", "SFR.")
	}
	for _, name := range names {
		raw, ok := strings.CutPrefix(text, name)
		if !ok {
			raw, ok = strings.CutSuffix(text, name)
		}
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if code == "CHF" {
			raw = strings.TrimSuffix(raw, ".–")
		}
		if !quotedAmount.MatchString(raw) {
			continue
		}
		raw = strings.ReplaceAll(strings.ReplaceAll(raw, "'", ""), "’", "")
		v, ok := Measured(raw)
		if ok && v == amount {
			return true
		}
	}
	return false
}
