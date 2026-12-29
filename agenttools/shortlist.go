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
		if !o.confirmed() {
			return false
		}
	}
	return true
}

// confirmed is also true without any price.
func (o Option) confirmed() bool {
	if o.Price == "" {
		return o.Currency == "" && o.Quote == ""
	}
	amount, ok := Measured(o.Price)
	return ok && currencyCode.MatchString(o.Currency) && Text(o.Quote, 80) && PriceEvidence(o.Quote, o.Currency, o.Source, amount, 0)
}

// MarkPrices keeps an option whose price fails the check. The amount leaves
// every comparison, and the owner reads that it was not confirmed.
func (c *Comparison) MarkPrices() {
	for i := range c.Options {
		o := &c.Options[i]
		if o.confirmed() {
			continue
		}
		note := "Price not confirmed. "
		if Text(o.Quote, 40) && !strings.Contains(o.Quote, "://") {
			note = "Price not confirmed: " + strings.TrimSpace(o.Quote) + ". "
		}
		if text := []rune(note + o.Tradeoff); len(text) > 220 && Text(o.Tradeoff, 220) {
			o.Tradeoff = string(text[:219]) + "…"
		} else {
			o.Tradeoff = string(text)
		}
		o.Price, o.Currency, o.Quote = "", "", ""
	}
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
		// The quote can be a part of a longer amount.
		if amount, ok := Measured(o.Price); ok && !slices.ContainsFunc(pricesIn(owner, o.Currency, o.Source), func(p statedPrice) bool { return p.amount == amount }) {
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
