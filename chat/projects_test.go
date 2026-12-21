package chat

import (
	"errors"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func projectFixture(f workspaceFixture) workspaceFixture {
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", 1000, 0)
	policy.DailyUpdates = 1000
	f.store = NewStore(f.store.db, policy, nil)
	f.do(WorkChange{Action: "resume"}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	return f
}

func checkReplanning(f workspaceFixture) {
	f = projectFixture(f)
	s, ctx, t := f.store, f.ctx, f.t
	const flight, hotel = "Direct flights", "Station stay"
	topic, other := newID(), newID()
	f.do(WorkChange{Action: "create_topic", Title: "Cherry blossom project", CommandID: topic}, nil)
	f.do(WorkChange{Action: "create_topic", Title: "Unrelated family planning", CommandID: other}, nil)
	step := func(parent *WorkTask, name, project string) WorkTask {
		t.Helper()
		create := WorkChange{Action: "create_task", CommandID: newID(), Title: name, Target: project}
		work := f.do(create, nil)
		if parent != nil {
			work = f.do(WorkChange{Action: "set_plan", Target: create.CommandID, Rev: 1, Plan: &PlanEdit{Mode: "research", Detail: name + " April 4", After: []Prerequisite{{ID: parent.ID, Rev: parent.Rev}}}}, nil)
		}
		for _, w := range work.Tasks {
			if w.ID == create.CommandID {
				return w
			}
		}
		t.Fatal("missing new task")
		return WorkTask{}
	}
	get := func(id string) WorkTask {
		for _, x := range f.snapshot().Tasks {
			if x.ID == id {
				return x
			}
		}
		t.Fatal("missing project task")
		return WorkTask{}
	}
	leave := step(nil, "Confirm leave", other)
	a := step(&leave, flight, topic)
	b := step(&a, hotel, topic)
	c := step(&b, "Organize pickup", other)
	independent := step(nil, "Order stationery", topic)
	f.do(WorkChange{Action: "complete", Target: leave.ID, Rev: leave.Rev}, nil)
	now := time.Now().UTC()
	run := func() *Job {
		t.Helper()
		if err := s.advancePlans(ctx, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		return f.run(t, now, true)
	}
	initial := run()
	f.complete(initial, "Old flights\nhttps://example.org/flight")
	stale := run()
	change := agenttools.Proposal{Tool: "replan_topic", Target: topic, Title: "Departure", Detail: "Departure on 12 April", Next: "Recheck the itinerary",
		Adjustments: []agenttools.Adjustment{{ID: a.ID, Brief: "Direct flights April 12"}, {ID: b.ID, Brief: "Hotels April 12"}}}
	correct := f.send("", "Private reason omitted. I can now leave on 12 April.")
	correct.proposals = []agenttools.Proposal{change}
	f.complete(correct, "I updated the trip.")
	if err := s.finish(ctx, stale, "Superseded fare"); err == nil {
		t.Fatal("late work delivered")
	}
	if p := get(c.ID).Plan; p.Status != "review" || strings.Contains(p.Detail, "12 April") {
		t.Fatal("cross-topic impact", p)
	}
	if p := get(b.ID).Plan; p.Ready || p.Schedule != "" {
		t.Fatal("downstream ran before flights", p)
	}
	if get(independent.ID).Rev != independent.Rev || get(a.ID).State != "open" {
		t.Fatal("wrong work invalidated")
	}
	w := f.snapshot()
	if len(w.Decisions) == 0 || w.Decisions[0].Topic != topic || w.Decisions[0].Affected != 2 {
		t.Fatal("missing change", w.Decisions)
	}
	var found bool
	for _, doc := range w.Documents {
		if doc.Topic == topic && doc.Outdated {
			found = true
		}
	}
	if !found {
		t.Fatal("stale result still looks current")
	}
	corrected := run()
	if len(corrected.history) != 1 || strings.Contains(corrected.history[0].Body, "Private") || !strings.Contains(corrected.history[0].Body, "April 12") {
		t.Fatal("wrong public brief")
	}
	f.complete(corrected, "New flights\nhttps://example.org/flight")
	before := len(f.history(topic))
	repeat := f.send("", "My dates are still April 12. Also remind me to pack.")
	repeat.proposals = []agenttools.Proposal{change, {Tool: "schedule_reminder", Target: topic, Detail: "Pack for Tokyo", At: "48h"}}
	f.complete(repeat, "I kept your dates and set the reminder.")
	if links := f.confirmation(t); len(links) != 1 || links[0].Topic != topic || links[0].Kind != "reminder" {
		t.Fatal("duplicate decision suppressed a separate reminder", links)
	}
	if len(f.history(topic)) != before || get(a.ID).State != "done" {
		t.Fatal("duplicate decision reset work")
	}
	f.complete(run(), "New hotels\nhttps://example.org/hotel")
	if err := s.advancePlans(ctx, now); err != nil {
		t.Fatal(err)
	}
	if get(c.ID).Plan.Schedule != "" {
		t.Fatal("unreviewed cross-topic plan ran")
	}
	j := f.send(other, "Adjust this other topic")
	j.proposals = []agenttools.Proposal{change}
	if err := s.finish(ctx, j, "Wrong"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("out-of-scope", err)
	}
	j.proposals = nil
	f.complete(j, "No change")
	for _, m := range f.history(topic) {
		if strings.Contains(m.Body, "Private") || strings.Contains(m.Body, "Superseded fare") {
			t.Fatal("stale or cross-topic text")
		}
	}
	// A replacement of a standalone search belongs to the original topic.
	j = f.send(topic, "Check festival dates")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Festival in Tokyo for April"}}
	f.complete(j, "Checking")
	var old string
	for _, x := range f.snapshot().Schedules {
		if x.Topic == topic && x.Kind == "research" {
			old = x.ID
		}
	}
	j = f.send("", "We are going on 17 April instead")
	change.Detail = "Departure on 17 April"
	change.Adjustments = []agenttools.Adjustment{{ID: old, Brief: "Tokyo festival dates from April 17"}}
	j.proposals = []agenttools.Proposal{change}
	f.complete(j, "Revised.")
	now = now.Add(time.Hour)
	search := f.run(t, now, true)
	if search.topic != topic || !search.research || !strings.Contains(search.history[0].Body, "April 17") {
		t.Fatal("wrong search replacement")
	}
	f.complete(search, "NO_UPDATE")
	j = f.send(topic, "We now leave on April 21.")
	change.Detail = "Departure on April 21"
	change.Adjustments = []agenttools.Adjustment{{ID: b.ID, Brief: "Tokyo hotels April 21"}}
	j.proposals = []agenttools.Proposal{change}
	cur := get(b.ID)
	f.do(WorkChange{Action: "reopen", Target: cur.ID, Rev: cur.Rev}, nil)
	if err := s.finish(ctx, j, "Invalid stale project"); !errors.Is(err, errNewInput) {
		t.Fatal("accepted stale adjustment", err)
	}
	j.proposals = nil
	f.complete(j, "No updates")
	if len(f.snapshot().Decisions[0].Earlier) == 0 {
		t.Fatal("lost previous decision versions")
	}
	if f.snapshot().Decisions[0].Detail != "Departure on 17 April" {
		t.Fatal("stale adjustment changed the decision")
	}

}
