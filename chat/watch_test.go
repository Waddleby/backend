package chat

import (
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

func TestWatchEdgeWithinSnapshot(t *testing.T) {
	now := time.Date(2027, 3, 3, 0, 0, 0, 0, time.UTC)
	start := now.Add(-10 * time.Minute)
	prev := now.Add(-2 * time.Second)
	door := "binary_sensor.door"
	states := map[string]string{door: "on"}
	w := watch{Conditions: []string{door + " = on"}, Since: &start, Checked: &prev, Hold: 600}
	edges := []connector.WatchEdge{
		{ID: door, Before: "on", After: "off", At: now.Add(-time.Second)},
		{ID: door, Before: "off", After: "on", At: now.Add(-time.Millisecond)},
	}
	if w.observe(now, states, edges, false, time.Time{}) || !w.Since.Equal(edges[1].At) {
		t.Fatal("missed closure")
	}
	for i := 1; i <= 10; i++ {
		if w.observe(now.Add(time.Duration(i)*time.Minute), states, nil, false, time.Time{}) != (i == 10) {
			t.Fatal("wrong hold", i)
		}
	}
	if w.observe(now.Add(10*time.Minute+time.Second), states, edges, false, time.Time{}) {
		t.Fatal("old edges replayed")
	}
}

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

func TestWatchLatch(t *testing.T) {
	now := time.Now()
	w := watch{Conditions: []string{"sensor.office > 22", "binary_sensor.window = on"}, Hold: 20, Cooldown: 60}
	states := map[string]string{"sensor.office": "23 °C", "binary_sensor.window": "on"}
	for _, step := range []struct {
		sec   int
		state string
		want  bool
	}{{0, "on", false}, {19, "on", false}, {20, "on", true}, {29, "on", false}, {30, "off", false}, {31, "on", false}, {52, "on", false}, {80, "on", true}, {81, "off", false}, {82, "on", false}, {150, "on", false}, {171, "on", true}} {
		states["binary_sensor.window"] = step.state
		if w.advance(now.Add(time.Duration(step.sec)*time.Second), states) != step.want {
			t.Fatal(step)
		}
	}
}

func TestFeedback(t *testing.T) {
	for _, test := range []struct {
		choice, action string
		repeated       bool
		want           string
	}{
		{"less", "notify", true, "background"}, {"less", "notify", false, "notify"}, {"less", "urgent", true, "urgent"}, {"mute", "urgent", true, "silent"}, {"quiet", "notify", true, "background"}, {"quiet", "urgent", true, "urgent"}, {"repeat", "notify", true, "notify"}, {"helpful", "silent", true, "silent"},
	} {
		got, _ := applyPreference(test.choice, test.repeated, decision{Decision: test.action})
		if got.Decision != test.want {
			t.Fatal(test)
		}
	}
}
func TestBriefWindow(t *testing.T) {
	p, _ := NewSchedulePolicy("UTC", "22:00-07:30", true, true)
	for _, v := range []struct {
		minute int
		due    bool
	}{{449, false}, {450, true}, {629, true}, {630, false}} {
		now := time.Date(2026, 12, 1, 0, v.minute, 0, 0, time.UTC)
		if (p.briefDay(now) != "") != v.due {
			t.Fatal(v)
		}
	}
}

func TestBriefWithoutQuietHours(t *testing.T) {
	p, err := NewSchedulePolicy("Europe/Zurich", "00:00-00:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 23, 0, 0, 0, p.zone)
	want := time.Date(2026, 12, 13, 8, 0, 0, 0, p.zone)
	if got := p.nextMorning(now); !got.Equal(want) || p.briefDay(got) != "2026-12-13" {
		t.Fatal(got)
	}
}
