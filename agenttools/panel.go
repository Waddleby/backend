package agenttools

import (
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"waddleby.local/waddleby/widget"
)

// Panel is the simple form in which a model describes a view of its own. The
// worker turns it into a widget. It carries no actions, routes, or permissions.
type Panel struct {
	Kind  string     `json:"kind"`
	Title string     `json:"title"`
	Unit  string     `json:"unit,omitempty"`
	Rows  []PanelRow `json:"rows"`
}

type PanelRow struct {
	Label     string   `json:"label"`
	Detail    string   `json:"detail,omitempty"`
	Value     *float64 `json:"value,omitzero"`
	Latitude  *float64 `json:"latitude,omitzero"`
	Longitude *float64 `json:"longitude,omitzero"`
}

var panelKinds = []string{"comparison", "timeline", "budget", "chart", "map"}

func (p Panel) Valid() bool {
	if !slices.Contains(panelKinds, p.Kind) || !Text(p.Title, 96) || len(p.Rows) < 1 || len(p.Rows) > 12 {
		return false
	}
	numeric := p.Kind == "budget" || p.Kind == "chart"
	if p.Unit != "" && (!numeric || !Text(p.Unit, 12)) || p.Kind == "budget" && !currencyCode.MatchString(p.Unit) {
		return false
	}
	for i, row := range p.Rows {
		if !Text(row.Label, 80) || strings.TrimSpace(row.Label) != row.Label || row.Detail != "" && !Text(row.Detail, 240) {
			return false
		}
		if numeric != (row.Value != nil) || row.Value != nil && (math.IsNaN(*row.Value) || math.Abs(*row.Value) > 1e12) {
			return false
		}
		if p.Kind == "map" {
			if row.Latitude == nil || row.Longitude == nil || !(math.Abs(*row.Latitude) <= 90 && math.Abs(*row.Longitude) <= 180) {
				return false
			}
		} else if row.Latitude != nil || row.Longitude != nil {
			return false
		}
		if !numeric && p.Kind != "map" && row.Detail == "" {
			return false
		}
		if p.Kind != "timeline" && slices.ContainsFunc(p.Rows[:i], func(x PanelRow) bool { return strings.EqualFold(x.Label, row.Label) }) {
			return false
		}
	}
	return true
}

// Widget draws the rows as bars, a list or a map. The sum of a budget is
// calculated here and not by the model.
func (p Panel) Widget() *widget.Widget {
	w := &widget.Widget{Key: "pip/" + p.Kind + ":" + p.Title, Symbol: "chart", Title: p.Title, Summary: p.Title}
	switch p.Kind {
	case "map":
		var places []widget.Place
		for _, r := range p.Rows {
			places = append(places, widget.Place{Point: widget.Point{Name: r.Label, Latitude: *r.Latitude, Longitude: *r.Longitude}, Detail: r.Detail})
		}
		m := widget.ForPlaces(p.Title, places)
		m.Key = w.Key
		return m
	case "chart", "budget":
		chart, sum, digits := &widget.Chart{Style: "bars"}, new(big.Rat), 0
		for _, r := range p.Rows {
			_, decimals, _ := strings.Cut(strconv.FormatFloat(*r.Value, 'f', -1, 64), ".")
			digits = max(digits, min(len(decimals), 6))
		}
		for _, r := range p.Rows {
			bar := widget.Bar{Label: r.Label, Detail: r.Detail, Value: *widget.Number(*r.Value, p.Unit, digits)}
			if p.Kind == "budget" {
				amount := strconv.FormatFloat(*r.Value, 'f', digits, 64)
				bar.Value = *widget.Money(amount, p.Unit)
				if n, ok := new(big.Rat).SetString(amount); ok {
					sum.Add(sum, n)
				}
			}
			chart.Bars = append(chart.Bars, bar)
		}
		if p.Kind == "budget" {
			total := sum.FloatString(digits)
			w.Lead, w.Summary = widget.Money(total, p.Unit), p.Title+", "+p.Unit+" "+total
		}
		w.Blocks = widget.Blocks{chart}
	default:
		w.Symbol = "list"
		list := &widget.List{}
		for _, r := range p.Rows {
			list.Items = append(list.Items, widget.Item{Title: r.Label, Detail: r.Detail})
		}
		w.Blocks = widget.Blocks{list}
	}
	return w
}

func panelSchema() map[string]any {
	text := func(limit int) any { return map[string]any{"type": "string", "minLength": 1, "maxLength": limit} }
	number := map[string]any{"type": "number"}
	row := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"label"}, "properties": map[string]any{"label": text(80), "detail": text(240), "value": number, "latitude": number, "longitude": number}}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"kind", "title", "rows"}, "properties": map[string]any{
		"kind": map[string]any{"type": "string", "enum": panelKinds}, "title": text(96), "unit": text(12),
		"rows": map[string]any{"type": "array", "minItems": 1, "maxItems": 12, "items": row},
	}}
}
