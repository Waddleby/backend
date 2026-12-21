package agenttools

import (
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"
)

var entityName = regexp.MustCompile("^[a-z][a-z0-9_]*[.][a-z0-9_]+$")
var actionName = regexp.MustCompile("^[a-z][a-z0-9_]{0,63}$")

func (p Proposal) AllowedAction(actions []string) bool {
	if Provider(p.Integration) != "homeassistant" {
		return true
	}
	if p.Operation == "update_entity" {
		return slices.Contains(actions, p.Title)
	}
	return p.Operation == "update_light" && len(actions) == 0
}

// EntityData contains only parameters. Routing is derived exclusively from
// the approved entity and a service advertised by its own domain.
func (p Proposal) EntityData() (map[string]any, bool) {
	if !entityName.MatchString(p.Destination) || !actionName.MatchString(p.Title) {
		return nil, false
	}
	var fields map[string]any
	if json.Unmarshal([]byte(p.Detail), &fields) != nil || fields == nil {
		return nil, false
	}
	for k, v := range fields {
		if !actionName.MatchString(k) || strings.HasSuffix(k, "_id") || strings.HasSuffix(k, "_ids") {
			return nil, false
		}
		switch k {
		case "target", "entity", "entities", "domain", "service", "service_data", "data", "action", "sequence", "code", "variables":
			return nil, false
		}
		switch x := v.(type) {
		case string:
			if !Text(x, 256) {
				return nil, false
			}
		case float64, bool:
		case []any:
			if len(x) > 16 {
				return nil, false
			}
			for _, item := range x {
				if _, ok := item.(float64); !ok {
					return nil, false
				}
			}
		default:
			return nil, false
		}
	}
	return fields, true
}
