package chat

import (
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func TestReportingGap(t *testing.T) {
	now := time.Date(2030, 5, 6, 9, 0, 0, 0, time.UTC)
	w := watch{Conditions: []string{"sensor.grid stale 20m"}, zone: time.UTC}
	for _, tc := range []struct {
		age  int
		want bool
	}{{0, false}, {19, false}, {20, true}, {21, false}, {0, false}, {20, true}} {
		fired, _ := w.reportGap(now, now.Add(-time.Minute*time.Duration(tc.age)), "sensor.grid")
		if fired != tc.want {
			t.Fatalf("report age %d, fired %v", tc.age, fired)
		}
		now = now.Add(time.Minute)
	}
	w.Fired = false
	if ok, text := w.reportGap(now, time.Time{}, "sensor.grid"); !ok || !strings.Contains(text, "verify") {
		t.Fatal("missing timestamp treated as a measurement")
	}
}

func TestDepartureRoutine(t *testing.T) {
	base := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		other           string
		gap, swap, want bool
	}{
		{"0", false, false, true}, {"1", false, false, false}, {"unknown", false, false, false}, {"0", true, false, false}, {"0", false, true, false},
	} {
		w := watch{Conditions: []string{"binary_sensor.first = on", "binary_sensor.second = on"}, Hold: 600,
			Routine: agenttools.Routine{Match: "any", Transition: "person.owner != home", Guards: []string{"zone.home = 0"}, Unless: []string{"input_boolean.vacation = on"}, Window: "07:00-21:00", Days: "weekdays"}}
		state := map[string]string{"binary_sensor.first": "on", "binary_sensor.second": "off", "person.owner": "home", "zone.home": "1", "input_boolean.vacation": "off"}
		for m := range 13 {
			if tc.swap && m == 6 {
				state["binary_sensor.first"] = "off"
				state["binary_sensor.second"] = "on"
			}
			if m == 11 {
				state["zone.home"] = tc.other
				state["person.owner"] = "not_home"
			}
			if w.observe(base.Add(time.Duration(m)*time.Minute), state, nil, m == 8 && tc.gap, time.Time{}) != (m == 11 && tc.want) {
				t.Fatal("wrong departure alert", tc, m)
			}
		}
	}
	r := agenttools.Routine{Window: "22:00-06:00", Days: "weekdays"}
	friday := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	if !r.During(friday) || !r.During(friday.Add(4*time.Hour)) || r.During(friday.Add(7*time.Hour)) || r.During(friday.Add(24*time.Hour)) {
		t.Fatal("overnight weekdays")
	}
}
func TestRoutineArguments(t *testing.T) {
	raw := `{"title":"A window is open","conditions":["binary_sensor.first = on"],"match":"any","guards":["zone.home = 0"],"unless":["person.sam = home"],"hold":"10m","transition":"person.owner != home","days":"weekdays","window":"06:00-23:00"}`
	if p, err := agenttools.Parse("create_watch", []byte(raw)); err != nil || len(p.Expressions(p.Conditions)) != 4 {
		t.Fatal(p, err)
	}
	for _, bad := range []string{strings.Replace(raw, "zone.home = 0", "bad", 1), strings.Replace(raw, "06:00", "25:00", 1), strings.Replace(raw, "weekdays", "week", 1), strings.Replace(raw, "any", "maybe", 1), strings.Replace(raw, "10m", "-2m", 1)} {
		if _, err := agenttools.Parse("create_watch", []byte(bad)); err == nil {
			t.Fatal("accepted invalid routine", bad)
		}
	}
	if _, err := agenttools.Parse("save_memory", []byte(`{"detail":"one","guards":["zone.home = 0"]}`)); err == nil {
		t.Fatal("accepted hidden fields")
	}
}
