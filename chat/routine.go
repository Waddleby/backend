package chat

import (
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// Durable per-predicate clocks prevent different windows from adding up
// to a single ten-minute hold. Gates never contribute to a hold.
type routineTimers struct {
	Starts     map[string]time.Time `json:"starts,omitempty"`
	Transition *bool                `json:"transition,omitempty"`
}

func predicate(expr string, states map[string]string) (match, known bool) {
	v, ok := states[agenttools.WatchEntity(expr)]
	if !ok || v == "" || v == "State omitted (too long or unsupported)" || v == "unknown" || v == "unavailable" {
		return false, false
	}
	return agenttools.Matches(expr, v), true
}

func (w *watch) advanceRoutine(at time.Time, states map[string]string) bool {
	if w.Checked == nil || at.Sub(*w.Checked) > time.Minute {
		w.Timers = routineTimers{}
		w.Since = nil
		w.current = nil
	}
	w.Checked = &at
	if w.Timers.Starts == nil {
		w.Timers.Starts = make(map[string]time.Time)
	}
	any := w.Routine.Match == "any"
	matches := !any
	clear := any
	w.Since = nil
	for _, expr := range w.Conditions {
		ok, known := predicate(expr, states)
		if !ok {
			delete(w.Timers.Starts, expr)
		} else if _, seen := w.Timers.Starts[expr]; !seen {
			w.Timers.Starts[expr] = at
		}
		if any {
			matches = matches || ok
			clear = clear && known && !ok
		} else {
			matches = matches && ok
			clear = clear || known && !ok
		}
		if start, seen := w.Timers.Starts[expr]; seen && (w.Since == nil || (any && start.Before(*w.Since)) || (!any && start.After(*w.Since))) {
			w.Since = &start
		}
	}
	if !matches {
		w.Since = nil
	}
	eligible := matches && w.Since != nil && at.Sub(*w.Since) >= time.Duration(w.Hold)*time.Second
	for _, expr := range w.Routine.Guards {
		ok, known := predicate(expr, states)
		eligible = eligible && ok
		clear = clear || known && !ok
	}
	for _, expr := range w.Routine.Unless {
		ok, known := predicate(expr, states)
		eligible = eligible && known && !ok
		clear = clear || ok
	}
	zone := w.zone
	if zone == nil {
		zone = time.UTC
	}
	if !w.Routine.During(at.In(zone)) {
		clear = true
		eligible = false
	}
	rising := true
	if w.Routine.Transition != "" {
		ok, known := predicate(w.Routine.Transition, states)
		rising = ok && w.Timers.Transition != nil && !*w.Timers.Transition
		if known {
			w.Timers.Transition = &ok
		} else {
			w.Timers.Transition = nil
		}
		eligible = eligible && ok
		clear = clear || known && !ok
	}
	if clear {
		w.Fired = false
	}
	w.eligible = eligible
	if !eligible {
		w.current = nil
		return false
	}
	if w.Fired || !rising || w.Last != nil && at.Sub(*w.Last) < time.Duration(w.Cooldown)*time.Second {
		return false
	}
	w.Last = &at
	w.Fired = true
	return true
}

func (w watch) matchedText(states map[string]string) string {
	var matched []string
	for _, expr := range w.Conditions {
		if ok, _ := predicate(expr, states); ok {
			if since, known := w.Timers.Starts[expr]; known && w.Checked != nil && w.Checked.Sub(since) < time.Duration(w.Hold)*time.Second {
				continue
			}
			matched = append(matched, expr)
		}
	}
	if len(matched) == 0 {
		return strings.Join(w.Conditions, " · ")
	}
	return strings.Join(matched, " · ")
}
