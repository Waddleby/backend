package agenttools

import (
	"slices"
	"strings"
)

// Constraints contains private, owner-stated project details. A model has
// no field for turning on search sharing or changing the owner's choices.
type Constraints struct {
	Budget      string `json:"budget,omitempty"`
	Currency    string `json:"currency,omitempty"`
	Basis       string `json:"basis,omitempty"`
	Start       string `json:"start,omitempty"`
	End         string `json:"end,omitempty"`
	Airlines    string `json:"airlines,omitempty"`
	Lodging     string `json:"lodging,omitempty"`
	Required    string `json:"required,omitempty"`
	Preferences string `json:"preferences,omitempty"`
}

func (c Constraints) Valid() bool {
	if c.Budget != "" {
		n, ok := Measured(c.Budget)
		if !ok || n == 0 || !currencyCode.MatchString(c.Currency) || !slices.Contains(priceBases, c.Basis) || c.Basis == "unknown" {
			return false
		}
	} else if c.Currency != "" || c.Basis != "" {
		return false
	}
	if c.Start != "" || c.End != "" {
		if !CleanDate(c.Start) || !CleanDate(c.End) || c.Start > c.End {
			return false
		}
	}
	for _, v := range []string{c.Airlines, c.Lodging, c.Required, c.Preferences} {
		if v != "" && (!Text(v, 160) || strings.TrimSpace(v) != v) {
			return false
		}
	}
	return true
}

// A conversational correction patches only the mentioned fields.
func (c *Constraints) Apply(p Constraints) {
	if p.Start != "" {
		c.Start, c.End = p.Start, p.End
	}
	if p.Budget != "" {
		c.Budget, c.Currency, c.Basis = p.Budget, p.Currency, p.Basis
	}
	if p.Airlines != "" {
		c.Airlines = p.Airlines
	}
	if p.Lodging != "" {
		c.Lodging = p.Lodging
	}
	if p.Required != "" {
		c.Required = p.Required
	}
	if p.Preferences != "" {
		c.Preferences = p.Preferences
	}
}

func constraintSchema() map[string]any {
	fields := map[string]any{}
	for k, n := range map[string]int{"budget": 16, "currency": 3, "start": 10, "end": 10, "airlines": 160, "lodging": 160, "required": 160, "preferences": 160} {
		fields[k] = map[string]any{"type": "string", "minLength": 1, "maxLength": n}
	}
	fields["basis"] = map[string]any{"type": "string", "enum": priceBases[:len(priceBases)-1]}
	return map[string]any{"type": "object", "properties": fields, "additionalProperties": false, "minProperties": 1}
}
