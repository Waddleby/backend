package agenttools

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// The part of JSON Schema that the tool definitions use.
type fieldSchema struct {
	Type       string                  `json:"type"`
	Enum       []any                   `json:"enum"`
	Pattern    string                  `json:"pattern"`
	MinLength  int                     `json:"minLength"`
	MaxLength  int                     `json:"maxLength"`
	MinItems   int                     `json:"minItems"`
	MaxItems   int                     `json:"maxItems"`
	Minimum    *float64                `json:"minimum"`
	Maximum    *float64                `json:"maximum"`
	Unique     bool                    `json:"uniqueItems"`
	Items      *fieldSchema            `json:"items"`
	Properties map[string]*fieldSchema `json:"properties"`
	Required   []string                `json:"required"`
	Closed     *bool                   `json:"additionalProperties"`
}

var argumentSchemas = sync.OnceValue(func() map[string]*fieldSchema {
	all := map[string]*fieldSchema{}
	for _, spec := range catalog["Proactive"] {
		var wire struct {
			Input *fieldSchema `json:"inputSchema"`
		}
		if json.Unmarshal(spec.wire, &wire) == nil {
			all[spec.Name] = wire.Input
		}
	}
	return all
})

// Explain names the first thing that is wrong with a tool call, so the model
// can correct that and nothing else. It repeats field names and limits and
// never a value, since a value can hold private text. It returns an empty
// string if the arguments follow the schema and the rules known here.
func Explain(name string, raw []byte) string {
	schema := argumentSchemas()[name]
	if schema == nil {
		return ""
	}
	if problem := schema.problem("", raw); problem != "" {
		return problem
	}
	var p Proposal
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	p.Tool = name
	switch {
	case p.Attention != nil:
		return p.Attention.Problem()
	case p.Record != nil:
		return p.Record.Problem()
	case name == "create_topic" && p.topicProblem() != "":
		return p.topicProblem()
	case (name == "create_topic" && p.Background == "research" || name == "research_topic") && (!PublicBrief(p.Detail) || slices.ContainsFunc(p.Parts, func(part string) bool { return !PublicBrief(part) })):
		return "A public brief takes no address, link, phone or account number, and none of @ { }. Leave them out."
	case p.Target != "" && !uuid.MatchString(p.Target) && !p.Valid():
		return "target must be an ID exactly as listed, not a title. Omit it if there is none."
	}
	return ""
}

func (p Proposal) topicProblem() string {
	switch {
	case p.Background == "none" && p.Detail != "":
		return "background none takes no detail. Remove detail, or choose the background that needs it."
	case p.Background != "none" && p.Detail == "":
		return "background " + p.Background + " needs detail."
	case p.Background == "followup" && p.At == "":
		return "background followup needs at."
	case p.Background != "followup" && p.At != "":
		return "at belongs only to background followup. Remove it."
	case p.Background != "ask" && (p.Choices != nil || p.Multiple != nil):
		return "choices and multiple belong only to background ask. Remove them."
	case p.Background != "research" && p.Parts != nil:
		return "parts belong only to background research. Remove them."
	}
	return ""
}

func (f *fieldSchema) problem(path string, raw jsontext.Value) string {
	name := path
	if name == "" {
		name = "The arguments"
	}
	inside := func(key string) string {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	switch f.Type {
	case "object":
		var fields map[string]jsontext.Value
		if raw.Kind() != '{' || json.Unmarshal(raw, &fields) != nil {
			return name + " must be a JSON object."
		}
		known := slices.Sorted(maps.Keys(f.Properties))
		if f.Closed != nil && !*f.Closed {
			for _, key := range slices.Sorted(maps.Keys(fields)) {
				if f.Properties[key] == nil {
					if len(key) > 40 || strings.IndexFunc(key, func(r rune) bool { return !unicode.IsLetter(r) && r != '_' }) >= 0 {
						key = "one field"
					}
					return inside(key) + " does not exist here. Available are " + strings.Join(known, ", ") + "."
				}
			}
		}
		for _, key := range f.Required {
			if fields[key] == nil {
				return inside(key) + " is missing."
			}
		}
		for _, key := range known {
			if v := fields[key]; v != nil {
				if problem := f.Properties[key].problem(inside(key), v); problem != "" {
					return problem
				}
			}
		}
	case "array":
		var items []jsontext.Value
		if raw.Kind() != '[' || json.Unmarshal(raw, &items) != nil {
			return name + " must be a list."
		}
		if len(items) < f.MinItems || f.MaxItems > 0 && len(items) > f.MaxItems {
			if len(items) == 0 {
				return name + " is empty. Fill it or omit it."
			}
			return fmt.Sprintf("%s has %d entries. Allowed are %d to %d.", name, len(items), f.MinItems, f.MaxItems)
		}
		seen := map[string]bool{}
		for i, v := range items {
			at := fmt.Sprintf("%s[%d]", name, i)
			if f.Unique && seen[string(v)] {
				return at + " repeats an earlier entry."
			}
			seen[string(v)] = true
			if f.Items != nil {
				if problem := f.Items.problem(at, v); problem != "" {
					return problem
				}
			}
		}
	case "string":
		var s string
		if raw.Kind() != '"' || json.Unmarshal(raw, &s) != nil {
			return name + " must be a string."
		}
		if strings.TrimSpace(s) == "" {
			return name + " is empty. Fill it or omit it."
		}
		if !Lines(s, utf8.RuneCountInString(s)) {
			return name + " contains a control character. Use plain text."
		}
		if n := utf8.RuneCountInString(s); f.MaxLength > 0 && n > f.MaxLength {
			return fmt.Sprintf("%s has %d characters. At most %d are allowed.", name, n, f.MaxLength)
		}
		if len(f.Enum) > 0 && !slices.Contains(f.Enum, any(s)) {
			return name + " must be one of " + f.choices() + "."
		}
		if f.Pattern != "" {
			if re, err := regexp.Compile(f.Pattern); err == nil && !re.MatchString(s) {
				if f.Pattern == uuid.String() {
					return name + " must be an ID exactly as listed, or omit it."
				}
				return name + " has the wrong format. It must match " + f.Pattern
			}
		}
	case "integer", "number":
		var n float64
		if raw.Kind() != '0' || json.Unmarshal(raw, &n) != nil {
			return name + " must be a number."
		}
		if f.Minimum != nil && n < *f.Minimum || f.Maximum != nil && n > *f.Maximum {
			return name + " is outside the allowed range."
		}
	case "boolean":
		if k := raw.Kind(); k != 't' && k != 'f' {
			return name + " must be true or false."
		}
	}
	return ""
}

func (f *fieldSchema) choices() string {
	var all []string
	for _, v := range f.Enum {
		all = append(all, fmt.Sprint(v))
	}
	return strings.Join(all, ", ")
}

// PublicText returns every brief of a proposal that reaches a web search, and
// whether the owner can be asked about it before it does.
func (p Proposal) PublicText() (briefs []string, askable bool) {
	switch p.Tool {
	case "research_topic":
		return append([]string{p.Detail}, p.Parts...), true
	case "create_topic":
		if p.Background == "research" {
			return append([]string{p.Detail}, p.Parts...), true
		}
	case "monitor_topic":
		return []string{p.Detail}, false
	case "plan_task":
		if p.Step == "research" {
			return []string{p.Detail}, false
		}
	case "replan_topic":
		for _, a := range p.Adjustments {
			if a.Brief != "" {
				briefs = append(briefs, a.Brief)
			}
		}
	case "compare_plan":
		if p.Alternative != nil && p.Alternative.Missing != nil {
			briefs = append(briefs, p.Alternative.Missing.Brief)
		}
	}
	return briefs, false
}
