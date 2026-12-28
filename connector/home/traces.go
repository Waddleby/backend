package home

import (
	"cmp"
	"context"
	"encoding/json/v2"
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
	out := runSummary{Automation: id, Run: r.Run, Start: r.Timestamp.Start.In(zone), State: r.State, Result: r.Execution, LastStep: r.LastStep, Error: scrub.text(r.Error, 600), NotTriggered: r.Skipped}
	if text, ok := r.Trigger.(string); ok {
		out.Trigger = scrub.text(text, 200)
	}
	if r.Timestamp.Finish != nil {
		out.Finish = new(r.Timestamp.Finish.In(zone))
	}
	return out
}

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
	Path      string    `json:"path"`
	Timestamp time.Time `json:"timestamp"`
	Error     string    `json:"error"`
	Result    any       `json:"result"`
	Templates any       `json:"template_errors"`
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

const traceSteps = 80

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
	}{runSummary: trace.summary(in["automation"], scrub, zone), Steps: []step{}, Note: "Variables, other devices and likely secrets are left out."}
	for _, e := range elements[:min(len(elements), traceSteps)] {
		v := step{Path: e.Path, At: e.Timestamp.In(zone), Error: scrub.text(e.Error, 600)}
		if e.Templates != nil {
			v.Error = strings.TrimSpace(v.Error + " " + compact(scrub.value(e.Templates, 300), 600))
		}
		if e.Result != nil {
			v.Result = compact(scrub.value(e.Result, 300), 800)
		}
		if config := configured(trace.Config, e.Path); config != nil {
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

// configured finds the setting behind a path such as action/0/choose/1. It
// returns the few fields that say what the step does.
func configured(node any, path string) map[string]any {
	parts := strings.Split(path, "/")
	plural := map[string]string{"trigger": "triggers", "condition": "conditions", "action": "actions", "sequence": "sequence"}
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
			return nil
		}
		// A single step does not need a list around it.
		if one, ok := node.(map[string]any); ok && i+1 < len(parts) && parts[i+1] == "0" {
			if _, listed := one["0"]; !listed {
				node = []any{one}
			}
		}
	}
	settings, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]any{}
	for _, key := range []string{"alias", "enabled", "trigger", "platform", "condition", "action", "service", "entity_id", "target", "from", "to", "for", "state", "above", "below", "at", "after", "before", "event_type", "value_template", "wait_template", "delay", "stop"} {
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
	return out
}
