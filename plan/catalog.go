package plan

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// The API has no deferred tool loader here. Send the standard eager
// set plus scoped search and read. Never advertise an unavailable operation.
func catalog(data []byte, namesToLoad []string) ([]obj, map[string]bool, error) {
	var groups []struct {
		Name  string
		Tools []struct {
			Name, Description string
			InputSchema       json.RawMessage
			DeferLoading      bool
		}
	}
	if len(data) == 0 {
		return nil, map[string]bool{}, nil
	}
	if json.Unmarshal(data, &groups) != nil {
		return nil, nil, errors.New("invalid tool definitions")
	}
	names := map[string]bool{}
	var specs []obj
	for _, group := range groups {
		if group.Name != "waddleby" {
			return nil, nil, errors.New("unknown namespace")
		}
		for _, t := range group.Tools {
			if t.DeferLoading && t.Name != "search_context" && t.Name != "read_context" && !slices.Contains(namesToLoad, t.Name) {
				continue
			}
			if t.Name == "" || len(t.InputSchema) == 0 || names[t.Name] {
				return nil, nil, errors.New("invalid definition")
			}
			names[t.Name] = true
			specs = append(specs, obj{"type": "function", "name": t.Name, "description": t.Description, "parameters": t.InputSchema, "strict": false})
		}
	}
	if len(specs) == 0 {
		return nil, names, nil
	}
	return []obj{{"type": "namespace", "name": "waddleby", "description": "Work in Waddleby using only the functions listed here.", "tools": specs}}, names, nil
}

// summaries says what each function is for that load_tools can add. Without it
// the model has only a name to choose by. The first sentence of a description
// therefore states the purpose.
func summaries(data []byte, names []string) string {
	var groups []struct {
		Tools []struct{ Name, Description string }
	}
	if json.Unmarshal(data, &groups) != nil {
		return ""
	}
	var b strings.Builder
	for _, g := range groups {
		for _, t := range g.Tools {
			if slices.Contains(names, t.Name) {
				purpose, _, _ := strings.Cut(t.Description, ". ")
				if short := []rune(purpose); len(short) > 120 {
					purpose = strings.TrimSpace(string(short[:119])) + "…"
				}
				b.WriteString("\n" + t.Name + ": " + strings.TrimSuffix(purpose, "."))
			}
		}
	}
	return b.String()
}
