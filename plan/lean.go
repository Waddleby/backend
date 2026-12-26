package plan

import (
	"encoding/json"
	"slices"

	"waddleby.local/waddleby/agenttools"
)

// Keep common definitions at the front. Varying permissions and per-topic
// lookup catalogs should not invalidate unrelated schemas. Never advertise
// extra tools to increase the shared prefix.
func leanTools(groups []obj, allowed map[string]bool) {
	if len(groups) != 1 {
		return
	}
	specs := groups[0]["tools"].([]obj)
	var guides []string
	for _, s := range specs {
		if s["name"] != "read_skill" {
			continue
		}
		var schema struct {
			Properties struct{ Name struct{ Enum []string } }
		}
		data, err := json.Marshal(s["parameters"])
		if err == nil && json.Unmarshal(data, &schema) == nil {
			guides = schema.Properties.Name.Enum
		}
	}
	// Only defer a function when its bundled guide is in this turn's catalog.
	// Ordinary guide handling appends the original schema on a successful read.
	deferred := map[string]string{
		"schedule_reminder": "calendar-management", "record_booking": "calendar-management",
		"save_shortlist": "project-management", "set_constraints": "financial-tracking",
	}
	var common, variable []obj
	for _, s := range specs {
		name := s["name"].(string)
		if g, ok := deferred[name]; ok && slices.Contains(guides, g) {
			delete(allowed, name)
			continue
		}
		switch name {
		case "read_skill", "create_topic", "search_context", "route_topic", "connector_write":
			variable = append(variable, s)
		default:
			common = append(common, s)
		}
	}
	groups[0]["tools"] = append(common, variable...)
}

const guideHint = `
For reminders and bookings load calendar-management first, for shortlists project-management, for limits financial-tracking. Use only available functions. A skill never grants permission.`

// Only these local proposals can finish a turn with their draft. Never
// accept a tool name from the argument payload or wrap an external write.
func localLimit(name string) int {
	switch name {
	case "record_booking":
		// At most one calendar record and one confirmation for the same booking.
		return min(2, agenttools.Limit)
	case "schedule_reminder", "save_shortlist", "set_constraints":
		return 1
	}
	return 0
}
func finishSchema(spec obj) obj {
	name := spec["name"].(string)
	n := localLimit(name)
	if n == 0 {
		return spec
	}
	return obj{"name": "finish_" + name, "type": "function", "strict": false,
		"description": spec["description"].(string) + " Include the proposed records in order and the final owner-facing reply. If the message asks for anything else, make those calls in the same step. Describe intent, never claim completion or permission.",
		"parameters": obj{"type": "object", "properties": obj{
			"proposals": obj{"type": "array", "minItems": 1, "maxItems": n, "items": spec["parameters"]},
			"reply":     obj{"type": "string", "minLength": 1, "maxLength": 2048}},
			"required": []string{"proposals", "reply"}, "additionalProperties": false}}
}
