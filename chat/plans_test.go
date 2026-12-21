package chat

import (
	"errors"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func checkPlans(f workspaceFixture) {
	t, ctx := f.t, f.ctx
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", 1000, 0)
	policy.DailyUpdates = 1000
	s := NewStore(f.store.db, policy, nil)
	f.store = s
	f.do(WorkChange{Action: "resume"}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	now := time.Now().UTC().Truncate(time.Second)
	step := func() {
		t.Helper()
		if err := s.advancePlans(ctx, now); err != nil {
			t.Fatal("advance", err)
		}
		now = now.Add(16 * time.Second)
	}
	task := func(name string) WorkTask {
		t.Helper()
		for _, item := range f.snapshot().Tasks {
			if item.Title == name {
				return item
			}
		}
		t.Fatal("missing task", name)
		return WorkTask{}
	}
	next := func(topic string) *Job {
		t.Helper()
		run, err := s.dispatch(ctx, now, false)
		if err != nil || run == nil || run.topic != topic || !run.scheduled {
			t.Fatal("wrong occurrence", err, topic, run != nil)
		}
		return run
	}
	const (
		dates   = "Confirm exact dates"
		flights = "Compare spring airfares"
		hotels  = "Compare stays near Tokyo Station"
	)
	j := f.send("", "Plan my spring Japan holiday. Once I know the dates, compare fares and then hotels.")
	j.proposals = []agenttools.Proposal{
		{Tool: "create_topic", Title: "Planning test", Background: "none", Tasks: []string{dates, flights, hotels}},
		{Tool: "plan_task", Title: flights, Step: "research", After: []string{dates}, Detail: "Compare Zurich to Tokyo flights for April 2027"},
		{Tool: "plan_task", Title: hotels, Step: "research", After: []string{flights}, Detail: "Compare Tokyo Station hotels for April 2027", At: "72h"},
	}
	f.complete(j, "Planned.")
	d, a, b := task(dates), task(flights), task(hotels)
	if a.Plan == nil || b.Plan == nil || a.Plan.Ready || len(a.Plan.Dependencies) != 1 || a.Plan.Dependencies[0].ID != d.ID || b.Plan.Deadline == nil {
		t.Fatal("missing dependencies", a.Plan, b.Plan)
	}
	f.do(WorkChange{Action: "run", Target: a.ID, Rev: a.Rev}, ErrWorkBusy)
	f.do(WorkChange{Action: "set_plan", Target: d.ID, Rev: d.Rev, Plan: &PlanEdit{Mode: "manual", After: []Prerequisite{{b.ID, b.Rev}}}}, ErrWorkInvalid)
	step()
	if task(flights).Plan.Schedule != "" {
		t.Fatal("blocked step ran")
	}
	f.do(WorkChange{Action: "initiative", Title: "Quiet"}, nil)
	f.do(WorkChange{Action: "complete", Target: d.ID, Rev: d.Rev}, nil)
	step()
	if p := task(flights).Plan; !p.Ready || p.Schedule != "" {
		t.Fatal("quiet initiative", p)
	}
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	step()
	id := task(flights).Plan.Schedule
	step()
	if id == "" || task(flights).Plan.Schedule != id || task(hotels).Plan.Schedule != "" {
		t.Fatal("activation was not idempotent")
	}
	f.do(WorkChange{Action: "update_schedule", Target: id, Rev: 1, Title: "replace plan"}, ErrWorkBusy)
	run := next(a.Topic)
	if !run.research || len(run.history) != 1 || strings.Contains(run.history[0].Body, "holiday") || !strings.Contains(run.history[0].Body, "Zurich") {
		t.Fatal("research prompt")
	}
	f.complete(run, "Transfer at Narita")
	if a = task(flights); a.State != "done" || a.Result != "Transfer at Narita" || !task(hotels).Plan.Ready {
		t.Fatal("no handoff", a.State)
	}
	step()
	run = next(a.Topic)
	f.do(WorkChange{Action: "reopen", Target: a.ID, Rev: a.Rev}, nil)
	if err := s.finish(ctx, run, "out of date result"); err == nil {
		t.Fatal("accepted obsolete research")
	}
	if task(hotels).Plan.Status != "stopped" {
		t.Fatal("lost stopped state", task(hotels).Plan)
	}

	// A task and a commitment in another conversation release only a status
	// signal. No cross-topic result or subject text enters the new turn.
	other := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: other, Title: "Arrival preparation"}, nil)
	const prep = "Prepare arrival notes"
	f.do(WorkChange{Action: "create_task", Target: other, Title: prep}, nil)
	j = f.send("", "Wait for an answer before preparing arrival notes.")
	j.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Private reply about entry", At: "5h"},
		{Tool: "plan_task", Target: task(prep).ID, Step: "manual", After: []string{"Private reply about entry"}}}
	f.complete(j, "Waiting.")
	var c Commitment
	for _, item := range f.snapshot().Commitments {
		if item.Title == "Private reply about entry" {
			c = item
		}
	}
	if c.ID == "" {
		t.Fatal("commitment missing")
	}
	if p := task(prep).Plan; p == nil || p.Ready || len(p.Dependencies) != 1 || p.Dependencies[0].ID != c.ID {
		t.Fatal("missing same-turn prerequisite", p)
	}
	a = task(flights)
	obj := task(prep)
	plan := WorkChange{Action: "set_plan", Target: obj.ID, Rev: obj.Rev, CommandID: newID(), Plan: &PlanEdit{Mode: "prepare", Detail: "Prepare the arrival checklist", After: []Prerequisite{{c.ID, c.Rev}, {a.ID, a.Rev}}}}
	f.do(plan, nil)
	f.do(plan, nil)
	f.do(WorkChange{Action: "complete_commitment", Target: c.ID, Rev: c.Rev}, nil)
	step()
	if task(prep).Plan.Ready {
		t.Fatal("partial dependency bypass")
	}
	f.do(WorkChange{Action: "complete", Target: a.ID, Rev: a.Rev}, nil)
	step()
	run = next(other)
	if run.research {
		t.Fatal("preparation went online")
	}
	for _, l := range run.history {
		if strings.Contains(l.Body, "Private reply") || strings.Contains(l.Body, "Transfer at Narita") {
			t.Fatal("cross-topic data")
		}
	}
	h := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = h*60, (h+1)%24*60
	f.complete(run, "Arrive before noon")
	if task(prep).Plan.Status != "deferred" || task(prep).State != "open" {
		t.Fatal("completion while deferred", task(prep).Plan)
	}
	a = task(flights)
	f.do(WorkChange{Action: "reopen", Target: a.ID, Rev: a.Rev}, nil)
	s.schedule.start, s.schedule.end = 0, 0
	if err := s.morningBrief(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if task(prep).State != "open" || task(prep).Result != "" {
		t.Fatal("leaked deferred result")
	}
	obj = task(prep)
	plan.CommandID = newID()
	plan.Rev = obj.Rev
	f.do(plan, ErrWorkChanged)
	f.do(WorkChange{Action: "remove_plan", Target: obj.ID, Rev: obj.Rev}, nil)
	if task(prep).Plan != nil {
		t.Fatal("remove plan")
	}

	j = f.send(other, "Plan a private follow-up")
	j.proposals = []agenttools.Proposal{{Tool: "plan_task", Step: "manual", Target: obj.ID, After: []string{a.ID}}}
	if err := s.finish(ctx, j, "Wrong topic"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("out-of-scope prerequisite", err)
	}
	j.proposals = nil
	f.complete(j, "No changes")
	// A due task can also be the top next step. The evening and morning
	// briefs should each render and link it exactly once.
	var day time.Time
	if err := s.db.QueryRow(ctx, "SELECT greatest(current_date,last_brief,last_evening)+2 FROM chat_automation").Scan(&day); err != nil {
		t.Fatal(err)
	}
	morning := time.Date(day.Year(), day.Month(), day.Day(), 8, 1, 0, 0, time.UTC)
	promise := f.send("", "I need to confirm my baggage allowance by the morning.")
	promise.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Confirm baggage", At: morning.Add(time.Hour).Format(time.RFC3339), Status: "owner", Next: "Check the airline policy"}}
	f.complete(promise, "Tracked.")
	obj = task(prep)
	f.do(WorkChange{Action: "set_plan", Target: obj.ID, Rev: obj.Rev, Plan: &PlanEdit{Mode: "manual", Deadline: morning.Add(2 * time.Hour).Format(time.RFC3339)}}, nil)
	for range 2 {
		if err := s.eveningBrief(ctx, morning.Add(-14*time.Hour)); err != nil {
			t.Fatal("evening deadline", err)
		}
		if err := s.morningBrief(ctx, morning); err != nil {
			t.Fatal("morning deadline", err)
		}
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM brief_sources b JOIN messages m ON m.id=b.message_id
  WHERE b.source_id=$1 AND b.kind='task' AND m.body LIKE '%Deadline · Prepare arrival notes%'`, obj.ID).Scan(&total); err != nil || total != 2 {
		t.Fatal("missing or repeated task deadline", total, err)
	}
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM brief_sources b JOIN messages m ON m.id=b.message_id JOIN chat_commitments c ON c.id=b.source_id WHERE b.kind='obligation' AND c.title='Confirm baggage' AND m.body LIKE '%Check the airline policy%'`).Scan(&total); err != nil || total != 2 {
		t.Fatal("morning and evening obligation", total, err)
	}

}
