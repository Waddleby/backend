package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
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

func TestOccupancyAfterDeparture(t *testing.T) {
	start := time.Date(2026, time.December, 14, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		count        string
		closed, want bool
	}{
		{"0", false, true}, {"1", false, false}, {"unknown", false, false}, {"0", true, false},
	} {
		w := watch{Conditions: []string{"binary_sensor.window = on"}, Hold: 600, Cooldown: 3600,
			Routine: agenttools.Routine{Transition: "person.me != home", Guards: []string{"zone.home = 0"}}}
		states := map[string]string{"binary_sensor.window": "on", "person.me": "home", "zone.home": "1"}
		for m := range 11 {
			w.observe(start.Add(time.Duration(m)*time.Minute), states, nil, false, time.Time{})
		}
		at := start.Add(10*time.Minute + time.Second)
		states["person.me"] = "not_home"
		states["zone.home"] = tc.count
		edges := []connector.WatchEdge{{ID: "person.me", Before: "home", After: "not_home", At: at}, {ID: "zone.home", Before: "1", After: tc.count, At: at.Add(time.Second)}}
		if tc.closed {
			states["binary_sensor.window"] = "off"
			edges = append(edges, connector.WatchEdge{ID: "binary_sensor.window", Before: "on", After: "off", At: at.Add(2 * time.Second)})
		}
		if fired := w.observe(at.Add(3*time.Second), states, edges, false, time.Time{}); fired != tc.want || (w.Last != nil) != tc.want {
			t.Fatal("wrong combined departure decision", tc)
		}
		if w.observe(at.Add(4*time.Second), states, nil, false, time.Time{}) {
			t.Fatal("duplicated a departure")
		}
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

func checkReportWatch(f workspaceFixture) {
	f = projectFixture(f)
	s, t := f.store, f.t
	s.schedule.connectorChecks = true
	a := connector.Account{ID: "homeassistant", User: "fresh-meter", Resources: []connector.Resource{{ID: "sensor.power", Version: "v1", State: "40 W"}}}
	at := time.Now().UTC()
	send := func(reported time.Time) connector.Result {
		at = at.Add(time.Second)
		result, err := s.Exchange(f.ctx, connector.Call{Account: a, Captured: at, Reports: map[string]time.Time{"sensor.power": reported}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	send(at)
	topic := newID()
	f.do(WorkChange{Action: "create_topic", Title: "Report freshness", CommandID: topic}, nil)
	job := f.send(topic, "Warn me when sensor.power stops reporting for 20 minutes.")
	const expr = "sensor.power stale 20m"
	job.proposals = []agenttools.Proposal{{Tool: "create_watch", Title: "Power readings", Conditions: []string{expr}, Cooldown: "0s"}}
	f.complete(job, "Monitoring.")
	if got := send(at).Watched["sensor.power"]; len(got) != 1 || got[0] != expr {
		t.Fatal("probe not requested", got)
	}
	before := len(f.history(topic))
	send(at.Add(-time.Hour))
	send(at.Add(-time.Hour))
	send(at)
	send(at.Add(-time.Hour))
	rows := f.history(topic)
	if len(rows) != before+2 || !strings.Contains(rows[len(rows)-1].Body, "last reported") {
		t.Fatal("reporting notice not rearmed", len(rows)-before)
	}
}

func checkRoutines(f workspaceFixture) {
	t, ctx := f.t, f.ctx
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(f.store.db, policy, nil)
	f.store = s
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second}); err != nil {
		t.Fatal(err)
	}
	a := connector.Account{ID: "homeassistant", User: "routine-home", Resources: []connector.Resource{{ID: "binary_sensor.window", Version: "v1", State: "on"}, {ID: "zone.home", Version: "v1", State: "1"}}}
	at := time.Now().UTC()
	snapshot := func(people string) connector.Result {
		a.Resources[1].State = people
		a.Resources[1].Version = newID()
		at = at.Add(time.Second)
		result, err := s.Exchange(ctx, connector.Call{Account: a, Captured: at})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	snapshot("1")
	j := f.send("", "Notify me only if the open window matters when everyone is out.")
	p := agenttools.Proposal{Tool: "create_watch", Title: "Window open", Conditions: []string{"binary_sensor.window = on"}, Cooldown: "0s",
		Guards: []string{"zone.home = 0"}, Assess: "Would an alert help?"}
	j.proposals = []agenttools.Proposal{p}
	f.complete(j, "Monitoring")
	w := f.snapshot().Watches[0]
	if w.Routine.Assess == "" {
		t.Fatal("lost relevance question")
	}
	if result := snapshot("1"); len(result.Watched) != 2 {
		t.Fatal("missing gates")
	}
	snapshot("0")
	run := investigationFixture{f}.take(turn.Route)
	if !run.events[0].Routine || len(run.events) != 1 {
		t.Fatal("routine not isolated")
	}
	snapshot("1")
	before := len(f.history(f.chat))
	s.Process(ctx, run, "fixture", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Tools || r.Interactive || !r.Connector {
			t.Fatal("routine action tools")
		}
		return answerFor(t, run.id, decision{Decision: "notify", Summary: "Old window"}), nil
	}, nil)
	var state string
	if err := s.db.QueryRow(ctx, "SELECT state||'/'||reason FROM connector_events WHERE id=$1", run.id).Scan(&state); err != nil || state != "silent/superseded" || len(f.history(f.chat)) != before {
		t.Fatal("stale alert", state, err)
	}
	f.do(WorkChange{Action: "edit_watch", Target: w.ID, Rev: w.Rev, Title: "Check window", Answer: p.Conditions[0], Routine: &agenttools.Routine{Guards: p.Guards}}, nil)
	snapshot("0")
	snapshot("0")
	rows := f.history(f.chat)
	var count int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connector_events WHERE watch_id=$1 AND state='delivered'", w.ID).Scan(&count); err != nil || count != 1 || !strings.Contains(rows[len(rows)-1].Body, "Check window") {
		t.Fatal("local match count", count, err)
	}
	f.do(WorkChange{Action: "delete_watch", Target: w.ID, Rev: w.Rev + 1}, nil)
}
