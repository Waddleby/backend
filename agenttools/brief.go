package agenttools

import (
	"slices"
	"strings"
	"time"
)

// Brief describes a local, read-only digest in the conversation that requested it.
type Brief struct {
	Area      string   `json:"area,omitempty"`
	Trigger   string   `json:"trigger,omitempty"`
	Condition string   `json:"condition,omitempty"`
	Focus     string   `json:"focus,omitempty"`
	Delivery  string   `json:"delivery,omitempty"`
	Action    string   `json:"action"`
	Title     string   `json:"title,omitempty"`
	At        string   `json:"at,omitempty"`
	Days      []string `json:"days,omitempty"`
	Sections  []string `json:"sections,omitempty"`
	Window    string   `json:"window,omitempty"`
	ID        string   `json:"id,omitempty"`
	Rev       int64    `json:"rev,omitzero"`
}

var briefDays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
var briefSections = []string{"decisions", "tasks", "calendar", "deadlines", "reminders", "completed", "follow_up", "conflicts", "updates", "news"}

func (b Brief) Global() bool {
	return b.Area != "" || slices.Contains(b.Sections, "calendar") || b.Condition == "calendar" || b.Trigger == "meeting" || slices.Contains(b.Sections, "conflicts")
}
func (b Brief) Valid() bool {
	if b.Action == "create" {
		if b.ID != "" || b.Rev != 0 {
			return false
		}
	} else if !uuid.MatchString(b.ID) || b.Rev <= 0 {
		return false
	}
	switch b.Action {
	case "pause", "resume", "delete":
		return b.Area == "" && b.Trigger == "" && b.Condition == "" && b.Focus == "" && b.Delivery == "" && b.Title == "" && b.At == "" && b.Days == nil && b.Sections == nil && b.Window == ""
	case "create", "update":
		if b.Area != "" && !AreaName(b.Area) {
			return false
		}
		if !slices.Contains([]string{"", "decision", "deadline", "task", "calendar"}, b.Condition) {
			return false
		}
		event := b.Trigger == "change" || b.Trigger == "meeting"
		if event && (len(b.Days) > 0 || b.At != "" || b.Delivery == "always" || b.Trigger == "meeting" && (b.Window != "today" || !slices.Contains(b.Sections, "calendar"))) {
			return false
		}
		if !event && b.Trigger != "" && b.Trigger != "schedule" {
			return false
		}
		at, err := time.Parse("15:04", b.At)
		return (b.Focus == "" || Text(b.Focus, 240)) && (b.Delivery == "" || b.Delivery == "changes" || b.Delivery == "always") && (event || err == nil && at.Format("15:04") == b.At && validSubset(b.Days, briefDays)) && Text(b.Title, 80) && strings.TrimSpace(b.Title) == b.Title &&
			(b.Window == "today" || b.Window == "tomorrow") && validSubset(b.Sections, briefSections)
	}
	return false
}

func validSubset(values, choices []string) bool {
	if len(values) == 0 || len(values) > len(choices) {
		return false
	}
	for i, v := range values {
		if !slices.Contains(choices, v) || slices.Contains(values[:i], v) {
			return false
		}
	}
	return true
}

func briefSchema() map[string]any {
	list := func(values []string) any {
		return map[string]any{"type": "array", "minItems": 1, "maxItems": len(values), "uniqueItems": true, "items": map[string]any{"type": "string", "enum": values}}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"action"}, "properties": map[string]any{
		"area":    map[string]any{"type": "string", "maxLength": 48},
		"trigger": map[string]any{"type": "string", "enum": []string{"schedule", "change", "meeting"}}, "condition": map[string]any{"type": "string", "enum": []string{"decision", "deadline", "task", "calendar"}},
		"focus": map[string]any{"type": "string", "maxLength": 240}, "delivery": map[string]any{"type": "string", "enum": []string{"changes", "always"}},
		"action": map[string]any{"type": "string", "enum": []string{"create", "update", "pause", "resume", "delete"}},
		"title":  map[string]any{"type": "string", "maxLength": 80},
		"at":     map[string]any{"type": "string", "pattern": "^([01][0-9]|2[0-3]):[0-5][0-9]$"},
		"days":   list(briefDays), "sections": list(briefSections),
		"window": map[string]any{"type": "string", "enum": []string{"today", "tomorrow"}},
		"id":     map[string]any{"type": "string", "pattern": uuid.String()},
		"rev":    map[string]any{"type": "integer", "minimum": 1},
	}}
}
