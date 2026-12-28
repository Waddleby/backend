package home

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type run struct {
	Run       string `json:"run_id"`
	State     string `json:"state"`
	Execution string `json:"script_execution"`
	Domain    string `json:"domain"`
	Item      string `json:"item_id"`
	Trigger   any    `json:"trigger"`
	LastStep  string `json:"last_step"`
	Error     string `json:"error"`
	Skipped   bool   `json:"not_triggered"`
	Timestamp struct {
		Start  time.Time  `json:"start"`
		Finish *time.Time `json:"finish"`
	} `json:"timestamp"`
}

type runSummary struct {
	Automation string     `json:"automation"`
	Run        string     `json:"run"`
	Start      time.Time  `json:"start"`
	Finish     *time.Time `json:"finish,omitempty"`
	State      string     `json:"state"`
	Result     string     `json:"result,omitempty"`
	Trigger    string     `json:"trigger,omitempty"`
	LastStep   string     `json:"lastStep,omitempty"`
	Error      string     `json:"error,omitempty"`
	// NotTriggered marks a check that decided not to start.
	NotTriggered bool `json:"notTriggered,omitzero"`
}

func (r run) summary(id string, scrub scrubber, zone *time.Location) runSummary {
	out := runSummary{Automation: id, Run: r.Run, Start: r.Timestamp.Start.In(zone), State: r.State, Result: r.Execution, LastStep: r.LastStep, NotTriggered: r.Skipped}
	if text, ok := r.Trigger.(string); ok && text != "" {
		out.Trigger = "another trigger"
		if triggerText.MatchString(text) {
			out.Trigger = scrub.text(text, 200)
		}
	}
	if r.Error != "" {
		out.Error = "The run ended with an error. See the step that has one."
	}
	if r.Timestamp.Finish != nil {
		out.Finish = new(r.Timestamp.Finish.In(zone))
	}
	return out
}

// Some integrations put the name of a device into this text. These do not.
var triggerText = regexp.MustCompile(`^(?:state of |numeric state of |event '|time\b|Home Assistant (?:starting|stopping)$|Tag scanned$)`)

// automations maps the name Home Assistant files a run under to the entity the
// owner can share. Only shared ones are returned.
func (c *Client) automations(entries []registryEntry) map[string]string {
	out := map[string]string{}
	for _, e := range entries {
		if c.visible[e.ID] && (e.Platform == "automation" || e.Platform == "script") && strings.HasPrefix(e.ID, e.Platform+".") {
			out[e.Platform+"."+e.Unique] = e.ID
		}
	}
	return out
}

func (c *Client) listTraces(ctx context.Context, s *session, in arguments, zone *time.Location) (any, error) {
	if !s.admin {
		return nil, ErrAdmin
	}
	only := in["automation"]
	if only != "" && !c.visible[only] {
		return nil, ErrDevice
	}
	scrub, entries, err := c.scrubber(ctx, s)
	if err != nil {
		return nil, err
	}
	shared := c.automations(entries)
	out := struct {
		Runs    []runSummary `json:"runs"`
		Omitted int          `json:"omitted,omitzero"`
		Note    string       `json:"note"`
	}{Runs: []runSummary{}, Note: "Only runs of automations and scripts the owner shares are listed. Home Assistant keeps the last few of each."}
	if len(shared) == 0 {
		out.Note = "The owner shares no automation or script. They can set one to View in Settings → Connectors → Home Assistant."
		return out, nil
	}
	for _, domain := range []string{"automation", "script"} {
		var runs []run
		if err := s.adminCall(ctx, "trace/list", map[string]any{"domain": domain}, &runs); err != nil {
			return nil, err
		}
		for _, r := range runs {
			if id := shared[r.Domain+"."+r.Item]; id != "" && (only == "" || id == only) {
				out.Runs = append(out.Runs, r.summary(id, scrub, zone))
			}
		}
	}
	slices.SortStableFunc(out.Runs, func(a, b runSummary) int { return b.Start.Compare(a.Start) })
	out.Runs, out.Omitted = fit(out.Runs, answerLimit)
	return out, nil
}

type element struct {
	Path      string         `json:"path"`
	Timestamp time.Time      `json:"timestamp"`
	Error     string         `json:"error"`
	Result    map[string]any `json:"result"`
	Templates any            `json:"template_errors"`
	Child     *struct {
		Domain string `json:"domain"`
		Item   string `json:"item_id"`
		Run    string `json:"run_id"`
	} `json:"child_id"`
	Variables struct {
		Trigger struct {
			Entity string `json:"entity_id"`
			From   *struct {
				State string `json:"state"`
			} `json:"from_state"`
			To *struct {
				State string `json:"state"`
			} `json:"to_state"`
		} `json:"trigger"`
	} `json:"changed_variables"`
}

type step struct {
	Path   string    `json:"path"`
	At     time.Time `json:"at"`
	Config any       `json:"config,omitempty"`
	Result string    `json:"result,omitempty"`
	Change string    `json:"change,omitempty"`
	Error  string    `json:"error,omitempty"`
	Child  any       `json:"startedRun,omitempty"`
}

const (
	traceSteps = 80
	traceNote  = "Results show decisions, delays and fixed settings. A state, an expected state or an error message appears only if its step names nothing but shared devices. Values from templates and variables are left out. Whether a step passed, and names or texts the owner wrote into the automation, can still hint at the state of other devices."
)

func (c *Client) readTrace(ctx context.Context, s *session, in arguments, zone *time.Location) (any, error) {
	if !s.admin {
		return nil, ErrAdmin
	}
	if !c.visible[in["automation"]] {
		return nil, ErrDevice
	}
	scrub, entries, err := c.scrubber(ctx, s)
	if err != nil {
		return nil, err
	}
	shared := c.automations(entries)
	item := ""
	for key, id := range shared {
		if id == in["automation"] {
			item = key
		}
	}
	domain, item, ok := strings.Cut(item, ".")
	if !ok {
		return nil, ErrDevice
	}
	var trace struct {
		run
		Trace  map[string][]element `json:"trace"`
		Config any                  `json:"config"`
	}
	switch err := s.adminCall(ctx, "trace/get", map[string]any{"domain": domain, "item_id": item, "run_id": in["run"]}, &trace); {
	case err == ErrRejected:
		return nil, ErrRequest // Home Assistant only keeps the last few runs
	case err != nil:
		return nil, err
	}
	var elements []element
	for _, list := range trace.Trace {
		elements = append(elements, list...)
	}
	slices.SortStableFunc(elements, func(a, b element) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), strings.Compare(a.Path, b.Path))
	})
	out := struct {
		runSummary
		Steps   []step `json:"steps"`
		Omitted int    `json:"omitted,omitzero"`
		Note    string `json:"note"`
	}{runSummary: trace.summary(in["automation"], scrub, zone), Steps: []step{}, Note: traceNote}
	for _, e := range elements[:min(len(elements), traceSteps)] {
		v := step{Path: e.Path, At: e.Timestamp.In(zone)}
		settings := settingsAt(trace.Config, e.Path)
		open := scrub.concernsShared(settings)
		if result := scrub.allowed(e, settings, open); len(result) > 0 {
			v.Result = compact(scrub.value(result, 300), 800)
		}
		switch {
		case e.Error != "" && open:
			v.Error = scrub.text(e.Error, 600)
		case e.Error != "":
			v.Error = "This step failed. The message can describe devices that are not shared. The owner can read it in Home Assistant."
		case e.Templates != nil:
			v.Error = "A template in this step failed."
		}
		if config := scrub.describe(settings, open); config != nil {
			v.Config = scrub.value(config, 200)
		}
		if t := e.Variables.Trigger; c.visible[t.Entity] && t.To != nil {
			before := "nothing"
			if t.From != nil {
				before = t.From.State
			}
			v.Change = t.Entity + " from " + scrub.text(before, 100) + " to " + scrub.text(t.To.State, 100)
		}
		if e.Child != nil {
			if id := shared[e.Child.Domain+"."+e.Child.Item]; id != "" {
				v.Child = map[string]string{"automation": id, "run": e.Child.Run}
			}
		}
		out.Steps = append(out.Steps, v)
	}
	out.Omitted = len(elements) - len(out.Steps)
	kept, omitted := fit(out.Steps, answerLimit)
	out.Steps, out.Omitted = kept, out.Omitted+omitted
	return out, nil
}

func compact(v any, limit int) string {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return ""
	}
	return clip(string(data), limit)
}

// settingsAt finds the settings of the step behind a path such as
// action/0/choose/1. A path can go on inside a step, as in
// condition/0/entity_id/0, which still belongs to condition/0.
func settingsAt(node any, path string) (step map[string]any) {
	parts := strings.Split(path, "/")
	plural := map[string]string{"trigger": "triggers", "condition": "conditions", "action": "actions"}
	for i, part := range parts {
		switch x := node.(type) {
		case map[string]any:
			next, ok := x[part]
			if !ok && i == 0 {
				next, ok = x[plural[part]]
			}
			if !ok {
				return nil
			}
			node = next
		case []any:
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || n >= len(x) {
				return nil
			}
			node = x[n]
		default:
			return step
		}
		// A single step does not need a list around it.
		if one, ok := node.(map[string]any); ok && i+1 < len(parts) && parts[i+1] == "0" {
			if _, listed := one["0"]; !listed {
				node = []any{one}
			}
		}
		if found, ok := node.(map[string]any); ok {
			step = found
		}
	}
	return step
}

// describe picks the few settings that say what a step does. Together with the
// result of a check, what it expected would tell the state of a device. Names
// such as lock.is_unlocked say that too, so both need an open step.
func (r scrubber) describe(settings map[string]any, open bool) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"alias", "enabled", "trigger", "platform", "condition", "action", "service", "entity_id", "target", "from", "to", "for", "state", "above", "below", "at", "after", "before", "event_type", "value_template", "wait_template", "delay", "stop"} {
		if !open {
			switch key {
			case "from", "to", "state", "above", "below", "value_template", "wait_template":
				continue
			case "trigger", "platform", "condition":
				if name, ok := settings[key].(string); ok && strings.Contains(name, ".") {
					out[key] = "[not shown]"
					continue
				}
			}
		}
		// A step can hold other steps under a key that also names its kind.
		switch v := settings[key].(type) {
		case nil:
		case []any:
			if len(v) == 0 {
				continue
			}
			if _, nested := v[0].(map[string]any); !nested {
				out[key] = v
			}
		default:
			out[key] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return r.targets(out).(map[string]any)
}

// isShared reports whether an entity_id names one shared entity. A registry ID
// or a name from before a renaming does not say which one it means.
func (r scrubber) isShared(id string) bool { return r.known[id] && r.visible[id] }

// targets keeps the shared entities of a step and hides whatever else it is
// aimed at, along with the text of templates.
func (r scrubber) targets(v any) any {
	switch x := v.(type) {
	case string:
		if templated(x) {
			return fromTemplate
		}
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = r.targets(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, item := range x {
			switch key {
			case "area_id", "floor_id", "label_id", "device_id", "zone":
				out[key] = "[not shown]"
			case "entity_id":
				ids := entityIDs(item)
				for i, id := range ids {
					if templated(id) || id == fromTemplate {
						ids[i] = fromTemplate
					} else if !r.isShared(id) {
						ids[i] = private
					}
				}
				out[key] = ids
			default:
				out[key] = r.targets(item)
			}
		}
		return out
	}
	return v
}

// entityIDs reads one ID, a list, or IDs separated by commas.
func entityIDs(v any) (ids []string) {
	switch x := v.(type) {
	case string:
		if templated(x) {
			return []string{x}
		}
		for id := range strings.SplitSeq(x, ",") {
			ids = append(ids, strings.TrimSpace(id))
		}
	case []any:
		for _, item := range x {
			ids = append(ids, entityIDs(item)...)
		}
	default:
		ids = append(ids, "")
	}
	return ids
}

// concernsShared reports whether a step is aimed at explicit entities and all of
// them are shared. A template, an area, a floor, a label, a device ID or
// another script can reach any other.
func (r scrubber) concernsShared(settings map[string]any) bool {
	aimed := false
	var only func(v any) bool
	only = func(v any) bool {
		switch x := v.(type) {
		case string:
			if templated(x) {
				return false
			}
			for _, name := range dotted.FindAllString(x, -1) {
				switch domain, _, _ := strings.Cut(name, "."); domain {
				case "script", "automation", "scene":
					return false // it reports errors about whatever it uses itself
				}
				if r.mask(name) != name {
					return false
				}
			}
		case []any:
			return !slices.ContainsFunc(x, func(item any) bool { return !only(item) })
		case map[string]any:
			for key, item := range x {
				switch key {
				case "device_id", "area_id", "floor_id", "label_id", "zone":
					return false
				case "entity_id":
					ids := entityIDs(item)
					if len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return !r.isShared(id) }) {
						return false
					}
					aimed = true
				case "state":
					// Home Assistant compares with the state of a helper named here
					// and records it. After a renaming nobody knows whose it was.
					if slices.ContainsFunc(entityIDs(item), func(id string) bool { return entityID.MatchString(id) && !r.isShared(id) }) {
						return false
					}
				case "above", "below":
					// Either a number or another entity to compare with.
					if text, ok := item.(string); ok {
						if _, err := strconv.ParseFloat(text, 64); err != nil && !r.isShared(text) {
							return false
						}
					}
				}
				if templated(key) || !only(item) {
					return false
				}
			}
		}
		return true
	}
	return only(settings) && aimed
}

func templated(s string) bool {
	return strings.Contains(s, "{{") || strings.Contains(s, "{%") || strings.Contains(s, "{#")
}

// hasTemplate looks at every nested value and key.
func hasTemplate(v any) bool {
	switch x := v.(type) {
	case string:
		return templated(x)
	case []any:
		return slices.ContainsFunc(x, hasTemplate)
	case map[string]any:
		for key, item := range x {
			if templated(key) || hasTemplate(item) {
				return true
			}
		}
	}
	return false
}

const fromTemplate = "[from a template]"

// fixed keeps the parts of a value that its setting already says. Anything a
// template could have filled in can hold the state of any device.
func fixed(setting, value any) any {
	switch x := setting.(type) {
	case string:
		if templated(x) {
			return fromTemplate
		}
		// Home Assistant turns a single target into a list.
		if list, ok := value.([]any); ok && len(list) == 1 {
			value = list[0]
		}
	case map[string]any:
		values, ok := value.(map[string]any)
		if !ok {
			return fromTemplate
		}
		out := make(map[string]any, len(values))
		for key, item := range values {
			if _, written := x[key]; !written {
				key = fromTemplate // a template can fill in the name as well
			}
			out[key] = fixed(x[key], item)
		}
		return out
	case []any:
		values, ok := value.([]any)
		if !ok || len(values) != len(x) {
			return fromTemplate
		}
		out := make([]any, len(values))
		for i, item := range values {
			out[i] = fixed(x[i], item)
		}
		return out
	}
	if setting == nil || compact(setting, 1000) != compact(value, 1000) {
		return fromTemplate
	}
	return value
}

// allowed copies only fields that cannot describe a private device. Home
// Assistant adds whole states, attributes and rendered templates to the rest.
func (r scrubber) allowed(e element, settings map[string]any, open bool) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"result", "enabled", "error"} {
		if v, ok := e.Result[key].(bool); ok {
			out[key] = v
		}
	}
	switch v := e.Result["choice"].(type) {
	case float64:
		out["choice"] = v
	case string:
		if v == "then" || v == "else" || v == "default" {
			out["choice"] = v
		}
	}
	if v, ok := e.Result["delay"].(float64); ok {
		out["delay"] = v
		if settings["delay"] == nil || hasTemplate(settings["delay"]) {
			out["delay"] = fromTemplate
		}
	}
	if v, ok := e.Result["stop"]; ok {
		out["stop"] = fixed(settings["stop"], v)
	}
	if params, ok := e.Result["params"].(map[string]any); ok {
		out["params"] = r.targets(parameters(settings, params))
	}
	if open {
		for _, key := range []string{"state", "wanted_state", "wanted_state_above", "wanted_state_below", "message"} {
			if v, ok := e.Result[key]; ok {
				out[key] = v
			}
		}
	}
	return out
}

func parameters(settings, params map[string]any) map[string]any {
	first := func(keys ...string) any {
		for _, key := range keys {
			if settings[key] != nil {
				return settings[key]
			}
		}
		return nil
	}
	out := map[string]any{}
	domain, _ := params["domain"].(string)
	service, _ := params["service"].(string)
	out["action"] = fixed(first("action", "service"), domain+"."+service)
	if data, ok := params["service_data"].(map[string]any); ok && len(data) > 0 {
		out["data"] = fixed(first("data", "service_data", "data_template"), data)
	}
	if target, ok := params["target"].(map[string]any); ok && len(target) > 0 {
		out["target"] = fixed(first("target"), target)
	}
	return out
}
