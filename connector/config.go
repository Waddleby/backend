package connector

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"
)

// Form is a v1 data contract, never executable markup. An adapter publishes
// it with its readiness signal. Ordering follows Fields, including on mobile.
type Form struct {
	Icon    string `json:"icon,omitempty"`
	Symbol  string `json:"symbol,omitempty"`
	Warning string `json:"warning,omitempty"`

	Version       int     `json:"version"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Kind          string  `json:"kind"`
	Authorization string  `json:"authorization"`
	Fields        []Field `json:"fields"`
}
type Field struct {
	DefaultOn   bool     `json:"defaultOn,omitzero"`
	Key         string   `json:"key"`
	Type        string   `json:"type"`
	Label       string   `json:"label"`
	Hint        string   `json:"hint,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Advanced    bool     `json:"advanced,omitzero"`
	Required    bool     `json:"required,omitzero"`
	Options     []Option `json:"options,omitempty"`
	// Only shows the field while another one has a certain value.
	Only *Only `json:"only,omitempty"`
}

type Only struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func AccountLabel() Field {
	return Field{Key: "name", Type: "text", Label: "Account label", Placeholder: "Work or personal", Required: true}
}

var configKey = regexp.MustCompile(`^[a-z][a-zA-Z0-9_]{0,47}$`)

func (f Form) Valid() bool {
	if f.Icon != "" && !ValidName(f.Icon) || len(f.Symbol) > 64 || len(f.Warning) > 512 || f.Version != 1 || !slices.Contains([]string{"connector", "mcp", "key"}, f.Kind) || !slices.Contains([]string{"direct", "oauth", "login", "pending"}, f.Authorization) || strings.TrimSpace(f.Name) == "" || len(f.Name) > 80 || len(f.Description) > 512 || len(f.Fields) < 1 || len(f.Fields) > 40 {
		return false
	}
	seen := map[string]bool{"id": true, "constructor": true, "prototype": true}
	for _, field := range f.Fields {
		if field.DefaultOn && field.Type != "toggle" || !configKey.MatchString(field.Key) || seen[field.Key] || field.Label == "" || len(field.Label) > 128 || len(field.Hint) > 512 || len(field.Placeholder) > 256 ||
			!slices.Contains([]string{"text", "secret", "url", "toggle", "select", "list", "number", "multiline", "file"}, field.Type) ||
			(field.Key == "token" && field.Type != "secret") || (field.Key == "name" && (field.Type != "text" || !field.Required)) ||
			(field.Type == "select") != (len(field.Options) > 0) || len(field.Options) > 64 {
			return false
		}
		seen[field.Key] = true
		choices := map[string]bool{}
		for _, o := range field.Options {
			if choices[o.Value] || o.Value == "" || o.Label == "" || len(o.Value) > 128 || len(o.Label) > 128 {
				return false
			}
			choices[o.Value] = true
		}
	}
	return f.Kind == "key" || seen["name"]
}
func (f Form) Revision() string {
	raw, _ := json.Marshal(f, json.Deterministic(true))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}
