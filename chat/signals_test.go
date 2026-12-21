package chat

import (
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

func (f workspaceFixture) plannedTask(title string) WorkTask {
	f.t.Helper()
	for _, task := range f.snapshot().Tasks {
		if task.Title == title && task.Plan != nil {
			return task
		}
	}
	f.t.Fatal("missing plan", title)
	return WorkTask{}
}

func checkSignals(f workspaceFixture) {
	f = projectFixture(f)
	ctx, s, t := f.ctx, f.store, f.t
	const hotels = "Compare stays after a good fare"
	j := f.send("", "When a Zurich Tokyo flight drops below CHF 900, compare Tokyo hotels for April 12.")
	j.proposals = []agenttools.Proposal{
		{Tool: "create_topic", Title: "Signal test", Background: "none", Tasks: []string{hotels}},
		{Tool: "monitor_topic", Title: "Airfare", Compare: "below", Threshold: "900", Unit: "CHF", Frequency: "once", Detail: "Direct flight from Zurich to Tokyo for one adult April 12 2027 including taxes in CHF"},
		{Tool: "plan_task", Title: hotels, Step: "research", Detail: "Compare Tokyo hotels for April 12 2027", Integration: "monitor", Destination: "Airfare"},
	}
	f.complete(j, "I’ll watch the fare.")
	task := f.plannedTask(hotels)
	if task.Plan.Ready || task.Plan.Signal == nil || task.Plan.Signal.Title != "Airfare" {
		t.Fatal("did not arm", task.Plan)
	}
	topic := task.Topic
	now := time.Now()
	advance := func() {
		t.Helper()
		if err := s.advancePlans(ctx, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	advance()
	var found bool
	for _, m := range f.snapshot().Monitors {
		if m.ID != task.Plan.Signal.ID {
			continue
		}
		found = true
		now = m.Due.Add(time.Second)
		run := f.run(t, now, true)
		if run.monitor == nil || run.monitor.ID != m.ID {
			t.Fatal("premature task")
		}
		f.complete(run, fare("857", "CHF"))
	}
	if !found || !f.plannedTask(hotels).Plan.Ready {
		t.Fatal("no verified matching observation")
	}
	advance()
	id := f.plannedTask(hotels).Plan.Schedule
	advance()
	if id == "" || f.plannedTask(hotels).Plan.Schedule != id {
		t.Fatal("must launch once")
	}
	work := f.run(t, now, true)
	if !work.research || work.topic != topic || len(work.history) != 1 || strings.Contains(work.history[0].Body, "900") {
		t.Fatal("scope")
	}
	f.complete(work, "Stay near Tokyo Station.\nhttps://example.org/hotel")
	if f.plannedTask(hotels).State != "done" {
		t.Fatal("missing plan result")
	}

	// A live condition can withdraw while the read-only task runs.
	a := connector.Account{ID: "homeassistant", User: "signal-home", Resources: []connector.Resource{{ID: "binary_sensor.window", State: "off", Version: "1"}, {ID: "zone.home", State: "0", Version: "1"}}}
	report := func() {
		t.Helper()
		if r, err := s.Exchange(ctx, connector.Call{Account: a}); err != nil || r.Write != nil {
			t.Fatal("unexpected device action", err)
		}
	}
	report()
	const routine = "Prepare checklist on departure"
	j = f.send(topic, "If the window is open while nobody is home, prepare a checklist.")
	j.proposals = []agenttools.Proposal{
		{Tool: "create_task", Title: routine},
		{Tool: "create_watch", Title: "Empty home", Conditions: []string{"binary_sensor.window = on"}, Guards: []string{"zone.home = 0"}},
		{Tool: "plan_task", Title: routine, Step: "prepare", Detail: "Prepare a private checklist", Integration: "homeassistant", Destination: "Empty home"},
	}
	f.complete(j, "Ready.")
	report()
	if f.plannedTask(routine).Plan.Ready {
		t.Fatal("watch fired while closed")
	}
	a.Resources[0].State = "on"
	report()
	advance()
	if !f.plannedTask(routine).Plan.Ready {
		t.Fatal("missing watch transition")
	}
	work = f.run(t, now, true)
	a.Resources[1].State = "1"
	report()
	if f.plannedTask(routine).Plan.Ready {
		t.Fatal("guard withdrawal missed")
	}
	f.complete(work, "Obsolete")
	if got := f.plannedTask(routine); work.reason != "superseded" || got.State != "open" || got.Result != "" {
		t.Fatal("stale task delivered", work.reason, got)
	}
	advance()

	// A versioned provider event must both postdate the plan and still
	// correspond to the observed resource. A replay/other account can't match.
	a = connector.Account{ID: "github", User: "dev", Resources: []connector.Resource{{ID: "repo/hidden#9", State: "open", Version: "1"}}}
	report()
	const code = "Check public release docs"
	j = f.send(topic, "When repo/hidden#9 changes, check the public release docs.")
	j.proposals = []agenttools.Proposal{{Tool: "create_task", Title: code},
		{Tool: "plan_task", Step: "research", Detail: "Compare Linux release notes", Title: code, Integration: "github", Destination: a.Resources[0].ID}}
	f.complete(j, "Waiting on that issue.")
	item := connector.Observation{ID: newID(), Resource: a.Resources[0].ID, Version: "2", Text: "Private issue body", At: time.Now().Add(-time.Hour)}
	a.Resources[0].Version = item.Version
	report()
	event := func() {
		t.Helper()
		if err := s.Ingest(ctx, a, connector.Event{ID: item.ID, Text: item.Text, Items: []connector.Observation{item}}, time.Now()); err != nil {
			t.Fatal("provider", err)
		}
	}
	event()
	if f.plannedTask(code).Plan.Ready {
		t.Fatal("replayed old observation")
	}
	item.Version = "3"
	a.Resources[0].Version = item.Version
	report()
	item.At = time.Now()
	item.ID = newID()
	event()
	event()
	advance()
	work = f.run(t, now, true)
	if !work.research || len(work.history) != 1 || strings.Contains(work.history[0].Body, "hidden") || strings.Contains(work.history[0].Body, "Private") {
		t.Fatal("connector leaked")
	}
	a.User = "new-dev"
	report()
	if f.plannedTask(code).Plan.Ready {
		t.Fatal("cross-account match")
	}
	f.complete(work, "No longer valid")
	if got := f.plannedTask(code); work.reason != "superseded" || got.State != "open" || got.Result != "" {
		t.Fatal("obsolete account", work.reason, got)
	}
	advance()

}
