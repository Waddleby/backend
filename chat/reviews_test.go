package chat

import (
	"context"

	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

func checkReviews(f workspaceFixture) {
	f = projectFixture(f)
	t, s, ctx := f.t, f.store, f.ctx
	v := f.travelProject("Review fixture")
	limits := func(n string) {
		t.Helper()
		c := ProjectLimits{Budget: n, Currency: "CHF", Basis: "total", Preferences: "DO_NOT_FORWARD"}
		f.do(WorkChange{Action: "set_constraints", Target: v.ID, Rev: f.project(v.ID).Rev, Limits: &c}, nil)
	}
	one := func(now time.Time) {
		t.Helper()
		err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			w, err := readWorkspace(ctx, tx)
			if err != nil {
				return false, err
			}
			return true, s.reviewOne(ctx, tx, w, v.ID, now, false)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	limits("2000")
	now := time.Now().Add(-time.Second)
	if err := s.reviewProjects(ctx, now); err != nil {
		t.Fatal(err)
	}
	a := f.snapshot().review(v.ID)
	if a.Rev == 0 || a.Schedule != "" || a.Next.Sub(now) < 5*time.Hour {
		t.Fatal("Balanced made an AI job", a)
	}
	find := func() ProjectReview {
		for _, x := range f.snapshot().Reviews {
			if x.Topic == v.ID {
				return x
			}
		}
		return ProjectReview{}
	}
	if len(find().Findings) != 1 || find().Findings[0].Kind != "budget" {
		t.Fatal("overrun missing", find())
	}
	f.do(WorkChange{Action: "dismiss_review", Target: v.ID, Rev: a.Rev}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	one(now)
	if p := f.snapshot().review(v.ID); !p.Dismissed || p.Schedule != "" {
		t.Fatal("dismissal did not persist", p)
	}
	limits("2100")
	one(now)
	before := f.snapshot().review(v.ID)
	if before.Schedule == "" || before.Dismissed {
		t.Fatal("material change should re-arm")
	}
	one(now)
	if p := f.snapshot().review(v.ID); p.Schedule != before.Schedule {
		t.Fatal("duplicate review")
	}
	run := f.run(t, now.Add(time.Minute), true)
	if run.reviewID != before.Schedule || run.topic != v.ID {
		t.Fatal("wrong review job", run.reviewID, run.topic)
	}
	s.Process(ctx, run, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Review || r.Interactive || r.Tools || r.Lookup != nil || r.Recall != nil || r.Research || len(r.History) != 1 || strings.Contains(r.History[0].Body, "DO_NOT_FORWARD") || !strings.Contains(r.History[0].Body, "CHF 270") {
			t.Fatal("wrong scope")
		}
		limits("3000")
		return turn.Answer{Final: "Outdated advice"}, nil
	}, nil)
	if run.reason != "superseded" || len(find().Findings) != 0 {
		t.Fatal("stale review delivered", run.reason, find())
	}
	one(now)
	limits("1850")
	one(now)
	run = f.run(t, now.Add(time.Minute), true)
	hour := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = hour*60, ((hour+1)%24)*60
	f.complete(run, "Review hotel rates before committing.")
	s.schedule.start, s.schedule.end = 0, 0
	limits("3100")
	if err := s.morningBrief(ctx, now.Add(26*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, m := range f.history(v.ID) {
		if m.Body == "Review hotel rates before committing." || m.Body == "Outdated advice" {
			t.Fatal("old advice surfaced")
		}
	}
	f.do(WorkChange{Action: "review_project", Target: v.ID, Rev: f.project(v.ID).Rev}, nil)
	if got := f.snapshot().review(v.ID); got.Schedule != "" {
		t.Fatal("manual check spent a turn")
	}
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	id := newID()
	f.do(WorkChange{Action: "create_task", Target: v.ID, CommandID: id, Title: "Check transfers"}, nil)
	j := f.send(v.ID, "Make a checklist for local transfers.")
	j.proposals = []agenttools.Proposal{{Tool: "update_topic", Target: v.ID, Goal: "Plan my route", Next: "Check transfers"}}
	f.complete(j, "Noted.")
	one(now)
	job := f.run(t, now.Add(time.Minute), true)
	f.complete(job, `{"prepare":"`+id+`","draft":"Compare station arrival and departure times."}`)
	if r := find(); r.Preparation == "" || r.PreparedTask != id {
		t.Fatal("missing private preparation", r)
	}
	one(now.Add(time.Hour))
	if got := f.snapshot().review(v.ID); got.Schedule != job.reviewID {
		t.Fatal("repeated an unchanged preparation")
	}
	f.do(WorkChange{Action: "dismiss_review", Target: v.ID, Rev: find().Rev}, nil)
	one(now.Add(2 * time.Hour))
	if !find().Dismissed || find().Preparation != "" {
		t.Fatal("dismissed checklist reappeared")
	}
	f.do(WorkChange{Action: "complete", Target: id, Rev: 1}, nil)
	one(now.Add(3 * time.Hour))
	if find().Dismissed {
		t.Fatal("old dismissal masked changed work")
	}
	if find().Preparation != "" {
		t.Fatal("obsolete checklist survived completion")
	}
	// A real deadline may justify one more look before it arrives.
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	late := newID()
	f.do(WorkChange{Action: "create_task", CommandID: late, Target: v.ID, Title: "Check final transfer"}, nil)
	f.do(WorkChange{Action: "set_plan", Target: late, Rev: 1, Plan: &PlanEdit{Mode: "manual", Deadline: now.Add(8 * time.Hour).Format(time.RFC3339)}}, nil)
	one(now)
	revisit := func(job *Job, at time.Time) {
		f.complete(job, `{"deadline":"`+late+`","revisitAt":"`+at.Format(time.RFC3339)+`"}`)
	}
	revisit(f.run(t, now.Add(time.Minute), true), now.Add(time.Hour))
	if find().Revisit == nil {
		t.Fatal("no future review")
	}
	revisit(f.run(t, now.Add(2*time.Hour), true), now.Add(3*time.Hour))
	if find().Revisit != nil {
		t.Fatal("unchanged review loop")
	}
	f.do(WorkChange{Action: "complete", Target: late, Rev: 2}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
}
