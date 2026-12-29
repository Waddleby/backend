package chat

import (
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

// The gateway was offline for 40 minutes. Its history covers all of it.
func TestWatchContinuesAcrossRecoveredChanges(t *testing.T) {
	now := time.Date(2027, 3, 3, 12, 0, 0, 0, time.UTC)
	door := "binary_sensor.door"
	at := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	opened := connector.WatchEdge{ID: door, Before: "off", After: "on", At: at(30)}
	for name, tc := range map[string]struct {
		edges   []connector.WatchEdge
		state   string
		covered time.Time
		gap     bool
		want    bool
	}{
		"still open":           {[]connector.WatchEdge{opened}, "on", at(41), false, true},
		"open for a while":     {[]connector.WatchEdge{opened, {ID: door, Before: "on", After: "off", At: at(15)}}, "off", at(41), false, true},
		"closed again quickly": {[]connector.WatchEdge{opened, {ID: door, Before: "on", After: "off", At: at(25)}}, "off", at(41), false, false},
		"never opened":         {nil, "off", at(41), false, false},
		"history starts later": {[]connector.WatchEdge{opened}, "on", at(35), false, false},
		"incomplete history":   {[]connector.WatchEdge{opened}, "on", at(41), true, false},
		"no history at all":    {nil, "on", time.Time{}, false, false},
	} {
		checked := at(40)
		w := watch{Conditions: []string{door + " = on"}, Checked: &checked, Hold: 600}
		if got := w.observe(now, map[string]string{door: tc.state}, tc.edges, tc.gap, tc.covered); got != tc.want {
			t.Error(name, got)
		}
		if w.observe(now.Add(5*time.Second), map[string]string{door: tc.state}, tc.edges, false, tc.covered) {
			t.Error("repeated", name)
		}
	}
}
