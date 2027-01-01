package home

import (
	"testing"
	"time"
)

// Most lamps report their brightness. They still count as plain lamps, and
// anything that is not on or off does not.
func TestDimmableLampIsPlain(t *testing.T) {
	now := time.Date(2030, 5, 2, 9, 0, 0, 0, time.UTC)
	off, half, full, gone := state{value: "off", version: "1900000000"}, state{value: "on", brightness: 50, version: "1900000010"}, state{value: "on", brightness: 100, version: "1900000020"}, state{value: "unavailable", version: "1900000030"}
	for name, tc := range map[string]struct {
		steps []state
		want  string
	}{
		"on":            {[]state{off, half}, "light-on"},
		"on and dimmed": {[]state{off, half, full}, "light-on"},
		"unavailable":   {[]state{off, gone}, ""},
	} {
		var b batch
		for i := range tc.steps[1:] {
			o, ok := transition("light.desk", tc.steps[i], tc.steps[i+1])
			if !ok {
				t.Fatal(name, "no transition")
			}
			o.item.At = o.at
			b.add(o, now)
		}
		got := ""
		if s := b.pending["light.desk"].item.Sample; s != nil {
			got = s.Kind
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
