package home

import (
	"slices"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// Edges keep a short change between two snapshots, such as a door that opened
// and closed, for the devices the owner asked Pip to watch.
type watchBuffer struct {
	predicates map[string][]string
	edges      []connector.WatchEdge
}

// Add keeps an edge for a watched device. Until the worker has named the
// watched devices it keeps every edge.
func (w *watchBuffer) add(o observation) (overflow bool) {
	if _, ok := w.predicates[o.entity]; !ok && w.predicates != nil {
		return false
	}
	// Home Assistant's clock can run ahead of ours.
	at := o.at
	if now := time.Now().UTC(); at.After(now) {
		at = now
	}
	e := connector.WatchEdge{ID: o.entity, Before: o.before, After: o.after, At: at}
	if len(w.edges) == connector.EdgeLimit || !e.Valid(time.Now()) {
		return true
	}
	w.edges = append(w.edges, e)
	return false
}

// Covers reports whether a watch already reacts to this change, so it needs
// no separate check. It never drops a spike or an incident.
func (w *watchBuffer) covers(o observation) bool {
	exprs, ok := w.predicates[o.entity]
	if !ok || o.important || o.urgent || o.telemetry {
		return false
	}
	switch o.after {
	case "on", "off", "open", "closed":
		return slices.ContainsFunc(exprs, func(expr string) bool { return agenttools.Matches(expr, o.after) })
	}
	return false
}

func (w *watchBuffer) take() []connector.WatchEdge {
	out := w.edges
	w.edges = nil
	slices.SortStableFunc(out, func(a, b connector.WatchEdge) int { return a.At.Compare(b.At) })
	return out
}
