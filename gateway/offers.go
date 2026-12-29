package gateway

import (
	"encoding/json/v2"
	"slices"
	"strings"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

// deploy/agents.md has the measurements behind the number of tools. The sizes
// are in bytes. Linear and Notion define tools of up to 17 KB.
const (
	coreTools    = 25
	recentTools  = 6
	coreSize     = 18 << 10
	recentSize   = 8 << 10
	longestOffer = 2560
	// Longer definitions lose text first, and then all explanations.
	longText = 1200
	longBare = 2000
)

// offers describes the wanted tools that this scope may use. A tool that does
// not fit takes no place. The caller holds the lock.
func (c *Service) offers(scope turn.Scope, q turn.ToolQuery) (string, error) {
	var wanted turn.OfferQuery
	if scope.Scheduled || scope.Topic == "" || scope.Resume != "" || len(q.Arguments) > 8192 ||
		json.Unmarshal([]byte(q.Arguments), &wanted) != nil {
		return "", errDenied
	}
	targets, err := c.targets()
	if err != nil {
		return "", err
	}
	var out turn.Offers
	found := map[string][]turn.Offer{}
	for _, t := range targets {
		p, err := c.policy(t)
		if err != nil {
			continue
		}
		usable := false
		for _, tool := range p.Tools {
			r, ok := permitted(t, p, turn.ToolQuery{Tool: tool.Name}, false)
			if !ok || scope.ReadOnly && r.Mode != "allow" {
				continue
			}
			usable = true
			key := turn.ToolKey(t.ID, r.Name)
			if !slices.Contains(wanted.Likely, key) && !slices.Contains(wanted.Used, key) {
				continue
			}
			o := describe(r.Tool)
			o.Asks = r.Mode == "ask"
			// Several accounts share one description.
			i := slices.IndexFunc(found[key], func(v turn.Offer) bool {
				return v.Asks == o.Asks && v.About == o.About && string(v.Arguments) == string(o.Arguments)
			})
			if i < 0 {
				i = len(found[key])
				found[key] = append(found[key], o)
			}
			found[key][i].Accounts = append(found[key][i].Accounts, turn.OfferAccount{ID: t.ID, Name: t.Name, Principal: t.Entry.GrantID})
		}
		if usable && !slices.Contains(out.Services, t.Service) {
			out.Services = append(out.Services, t.Service)
		}
	}
	out.Core = pick(found, wanted.Likely, coreTools, coreSize)
	out.Recent = pick(found, wanted.Used, recentTools, recentSize)
	// The newest use decides what stays. Its position must not change the prompt.
	slices.SortStableFunc(out.Recent, func(a, b turn.Offer) int { return strings.Compare(a.Key(), b.Key()) })
	slices.SortFunc(out.Services, strings.Compare)
	return encode(out)
}

// pick takes tools in the wanted order while there is room.
func pick(found map[string][]turn.Offer, wanted []string, most, room int) (list []turn.Offer) {
	for _, key := range wanted {
		for _, o := range found[key] {
			data, err := json.Marshal(o)
			if err != nil || len(list) == most || len(data) > min(longestOffer, room) {
				continue
			}
			room -= len(data)
			list = append(list, o)
			delete(found, key)
		}
	}
	return list
}

// describe shortens a long definition until it fits: first to one sentence
// for each argument, then to the names, types and choices.
func describe(tool mcpclient.Tool) turn.Offer {
	o := turn.Offer{Tool: tool.Name, About: tool.Description, Arguments: tool.Schema}
	var schema map[string]any
	if json.Unmarshal(tool.Schema, &schema) != nil {
		return o
	}
	for _, key := range []string{"type", "$schema", "additionalProperties"} {
		delete(schema, key)
	}
	set := func(v any) int {
		if data, err := json.Marshal(v, json.Deterministic(true)); err == nil {
			o.Arguments = data
		}
		return len(o.About) + len(o.Arguments)
	}
	if set(schema) <= longText {
		return o
	}
	o.Shortened = true
	o.About = sentence(o.About, 300)
	if set(shorten(schema, 100)) > longBare {
		set(shorten(schema, 0))
	}
	return o
}

// shorten keeps what a call needs. Text is the length of each explanation.
func shorten(v any, text int) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = shorten(v[i], text)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for key, value := range v {
			switch key {
			case "$schema", "$defs", "definitions", "$ref", "additionalProperties", "propertyNames", "pattern", "title", "examples":
			case "description":
				if s, ok := value.(string); ok && text > 0 {
					out[key] = sentence(s, text)
				}
			case "properties":
				named, ok := value.(map[string]any)
				if !ok {
					continue
				}
				fields := map[string]any{}
				for name, field := range named {
					fields[name] = shorten(field, text)
				}
				out[key] = fields
			case "enum", "const", "default", "required":
				out[key] = value
			default:
				out[key] = shorten(value, text)
			}
		}
		return out
	}
	return v
}

// sentence cuts text after its last full sentence that fits.
func sentence(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= most {
		return s
	}
	s = strings.ToValidUTF8(s[:most], "")
	if i := strings.LastIndex(s, ". "); i > most/3 {
		return s[:i+1]
	}
	return s + "…"
}
