package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestBriefLocalTime(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ start, want string }{
		{"2027-03-27T15:00:00+01:00", "2027-04-04T02:30:00+02:00"},
		{"2027-10-30T11:00:00+02:00", "2027-10-31T02:30:00+01:00"},
		{"2027-10-31T02:30:00+01:00", "2027-11-07T02:30:00+01:00"},
	} {
		start, _ := time.Parse(time.RFC3339, tt.start)
		if got := nextBrief(start.In(zone), "02:30", []string{"sun"}).Format(time.RFC3339); got != tt.want {
			t.Errorf("%s -> %s", tt.start, got)
		}
	}
}

func checkBriefPlans(f workspaceFixture) {
	f = projectFixture(f)
	s, t, ctx := f.store, f.t, f.ctx
	now := time.Date(2027, 4, 12, 9, 0, 0, 0, time.UTC)
	s.schedule.clock = func() time.Time { return now }
	topic, task := newID(), newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Lunch project"}, nil)
	f.do(WorkChange{Action: "create_task", CommandID: task, Target: topic, Title: "Approve the menu"}, nil)
	j := f.send(topic, "Every Monday at 12:30 give me a lunch brief with this project’s tasks.")
	s.prepare(ctx, j)
	spec := agenttools.Brief{Action: "create", Title: "Lunch brief", At: "12:30", Days: []string{"mon"}, Sections: []string{"tasks"}, Window: "today"}
	j.proposals = []agenttools.Proposal{{Tool: "manage_brief", Brief: &spec}}
	f.complete(j, "Scheduled.")
	plans := f.snapshot().Briefs
	if len(plans) != 1 || plans[0].Next == nil || !plans[0].Next.Equal(now.Add(210*time.Minute)) {
		t.Fatal("missing Monday schedule", plans)
	}
	plan := plans[0]
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		page, err := findBriefs(ctx, tx, topic, "LUNCH", 0)
		if err != nil || len(page.Hits) != 1 {
			t.Fatal("missing brief from context", err)
		}
		page, err = findBriefs(ctx, tx, f.chat, "", 0)
		if err != nil || len(page.Hits) != 0 {
			t.Fatal("cross-topic read", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now = *plan.Next
	s.schedule.start, s.schedule.end = 720, 780
	if err := s.namedBrief(ctx, now); err != nil || !f.snapshot().Briefs[0].Next.Equal(now) {
		t.Fatal("during quiet hours", err)
	}
	now = now.Add(30 * time.Minute)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- s.namedBrief(ctx, now) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for _, m := range f.history(topic) {
		if m.Brief == nil {
			continue
		}
		count++
		if m.Brief.Title != spec.Title || len(m.Brief.Sections) != 1 || len(m.Brief.Sections[0].Items) != 1 || m.Brief.Sections[0].Items[0].ID != task || len(m.BriefLinks) != 1 || m.BriefLinks[0].ID != task {
			t.Fatal("wrong source", m.Brief)
		}
	}
	if count != 1 {
		t.Fatal("expected one publication", count)
	}
	// Replay a second week, then a restart. No repeat notice or model call.
	now = now.AddDate(0, 0, 7)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	if f.snapshot().Briefs[0].Outcome != "unchanged" {
		t.Fatal("repeated weekly task")
	}
	preview := agenttools.Brief{Action: "create", Title: "Review", Trigger: "change", Window: "today", Sections: []string{"follow_up", "conflicts"}}
	f.do(WorkChange{Action: "preview_brief", Target: f.chat, Brief: &preview}, nil)
	f.do(WorkChange{Action: "preview_brief", Target: topic, Brief: &preview}, ErrWorkInvalid)
	preview.Sections = []string{"tasks"}
	f.do(WorkChange{Action: "save_brief", Target: topic, Brief: &preview}, nil)
	now = now.Add(time.Minute)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "create_task", Target: topic, Title: "Order invitations"}, nil)
	now = now.Add(2 * time.Minute)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	var eventPlan BriefPlan
	for _, p := range f.snapshot().Briefs {
		if p.Title == "Review" {
			eventPlan = p
		}
	}
	if eventPlan.LastDelivery == nil || !eventPlan.LastDelivery.Equal(now) {
		t.Fatal("event was not delivered", eventPlan)
	}
	rows := f.history(topic)
	last := rows[len(rows)-1]
	if last.Brief == nil || len(last.BriefLinks) != 1 || last.BriefLinks[0].ID == task {
		t.Fatal("resent the old task")
	}
	f.do(WorkChange{Action: "brief_status", Target: eventPlan.ID, Rev: eventPlan.Rev, Status: "delete"}, nil)
	// Custom focus uses the private planner and can add a recommendation
	// only while the observed task set is unchanged.
	spec.Action = "update"
	spec.Rev = plan.Rev
	spec.ID = plan.ID
	spec.Focus = "Lead with menu decisions."
	f.do(WorkChange{Action: "save_brief", Target: topic, Brief: &spec}, nil)
	plan = f.snapshot().Briefs[0]
	now = plan.Next.Add(time.Hour)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	worker := investigationFixture{f}
	worker.perform(worker.private("morning"), turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, spec.Focus) {
			t.Fatal("missing focus")
		}
		return turn.Answer{Final: `{"summary":"Decide the menu first.","sources":["S1"]}`}
	})
	now = now.Add(10 * time.Second)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows = f.history(topic)
	if !strings.Contains(rows[len(rows)-1].Body, "Decide the menu first.") {
		t.Fatal("missing recommendation")
	}
	cmd := WorkChange{Action: "brief_status", Target: plan.ID, Rev: plan.Rev, Status: "pause"}
	f.do(cmd, nil)
	f.do(cmd, ErrWorkChanged)
	if f.snapshot().Briefs[0].Next != nil {
		t.Fatal("still active")
	}
	cmd.Status = "resume"
	cmd.Rev++
	f.do(cmd, nil)
	if !f.snapshot().Briefs[0].Next.After(now) {
		t.Fatal("stale replay")
	}
	cmd.Status = "delete"
	cmd.Rev++
	f.do(cmd, nil)
	if len(f.snapshot().Briefs) != 0 {
		t.Fatal("still scheduled")
	}
}
