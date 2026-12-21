package chat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func checkDayPlan(f workspaceFixture) {
	f = projectFixture(f)
	s, ctx, t := f.store, f.ctx, f.t
	task, topic := newID(), newID()
	f.do(WorkChange{CommandID: topic, Action: "create_topic", Title: "Library move"}, nil)
	f.do(WorkChange{CommandID: task, Action: "create_task", Title: "Sort library cards", Target: topic}, nil)
	plan := func() DayPlan {
		p, err := s.Today(ctx)
		if err != nil || p.Today == nil || p.ChatID != f.chat {
			t.Fatal(err)
		}
		return *p.Today
	}
	find := func(d DayPlan) DayItem {
		for _, v := range d.Items {
			if v.ID == task {
				return v
			}
		}
		t.Fatal("missing priority")
		return DayItem{}
	}
	until := time.Now().Add(time.Hour)
	snooze := WorkChange{Action: "snooze", Status: "task", Target: task, Rev: f.snapshot().Version, At: until.Format(time.RFC3339), CommandID: newID()}
	f.do(snooze, nil)
	f.do(snooze, nil)
	isHidden := func() bool {
		return !slices.ContainsFunc(plan().Items, func(item DayItem) bool { return item.ID == task })
	}
	if !isHidden() {
		t.Fatal("snoozed task still in day plan")
	}
	f.do(WorkChange{Action: "unsnooze", Status: "task", Target: task, Rev: snooze.Rev}, ErrWorkChanged)
	f.do(WorkChange{Action: "unsnooze", Status: "task", Target: task, Rev: f.snapshot().Version}, nil)
	if isHidden() {
		t.Fatal("restored task missing")
	}
	snooze.CommandID = newID()
	snooze.Rev = f.snapshot().Version
	f.do(snooze, nil)
	if err := s.resumeSnoozes(ctx, until.Add(time.Minute)); err != nil || isHidden() {
		t.Fatal("snooze did not expire", err)
	}
	d := plan()
	a := find(d)
	if a.Group != "first" || !slices.Contains(a.Moves, "later") {
		t.Fatal(a)
	}
	move := WorkChange{Action: "prioritize_today", CommandID: newID(), Target: task, At: d.Day, Rev: a.Rev, Status: "later"}
	f.do(move, nil)
	f.do(move, nil)
	move.CommandID = newID()
	f.do(move, ErrWorkChanged)
	b := find(plan())
	if b.Group != "later" || !slices.Contains(b.Moves, "undo") {
		t.Fatal("lost move")
	}
	move.CommandID, move.Status, move.Rev = newID(), "undo", b.Rev
	f.do(move, nil)
	if find(plan()).Group != "first" {
		t.Fatal("didn't restore default order")
	}
	adjust := func(race bool) {
		const words = "Put the library cards first today."
		s.Process(ctx, f.send("", words), "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			v, err := r.Lookup(turn.SnapshotQuery{Source: "context/today", Query: "library cards"})
			if err != nil || len(v.Entities) != 1 || v.Entities[0].ID != task {
				t.Fatal("today lookup", err, v)
			}
			if race {
				f.do(WorkChange{Action: "prioritize_today", Target: task, At: d.Day, Rev: find(plan()).Rev, Status: "later"}, nil)
			}
			return turn.Answer{Final: "Priority set.", Proposals: []agenttools.Proposal{{Tool: "prioritize_today", Detail: words, Target: task, Status: "first"}}}, nil
		}, nil)
	}
	adjust(true)
	if find(plan()).Group != "later" {
		t.Fatal("owner move overwritten by stale answer")
	}
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal("stale response committed", err)
	}
	f.complete(j, "Your change is newer.")
	adjust(false)
	if find(plan()).Group != "first" {
		t.Fatal("agent plan edit lost")
	}
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rollback(ctx, tx)
	agenda, err := agendaAt(ctx, tx, time.Now().In(s.schedule.zone))
	if err != nil || !slices.ContainsFunc(agenda, func(v briefItem) bool { return v.id == task && strings.Contains(v.body, "Sort library cards") }) {
		t.Fatal("priority missing in morning brief", err)
	}
	tomorrow, err := planAt(ctx, tx, d.Ends.In(s.schedule.zone))
	if err != nil || tomorrow.Day == d.Day || slices.Contains(find(*tomorrow).Moves, "undo") {
		t.Fatal("carried day change across midnight", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	move.CommandID, move.At, move.Rev = newID(), tomorrow.Day, find(plan()).Rev
	f.do(move, ErrWorkChanged)
	question := f.send(topic, "Ask me which boxes.")
	question.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Use the blue boxes?"}}
	f.complete(question, "Waiting.")
	w := f.snapshot()
	q := w.Requests[0].ID
	snooze = WorkChange{Action: "snooze", Status: "decision", Target: q, Rev: w.Version, At: until.Format(time.RFC3339)}
	w = f.do(snooze, nil)
	if !slices.ContainsFunc(w.Snoozes, func(s Snooze) bool { return s.Target == q }) || slices.ContainsFunc(plan().Items, func(v DayItem) bool { return v.ID == q }) {
		t.Fatal("question still visible")
	}
	f.do(WorkChange{Action: "decline", Target: q}, nil)
	if err := s.resumeSnoozes(ctx, until.Add(time.Minute)); err != nil || slices.ContainsFunc(plan().Items, func(item DayItem) bool { return item.ID == q }) {
		t.Fatal("resolved question returned", err)
	}
	finished := newID()
	f.do(WorkChange{Action: "create_task", CommandID: finished, Target: topic, Title: "Count shelves"}, nil)
	f.do(WorkChange{Action: "complete", Target: finished, Rev: 1}, nil)
	summary := plan().Brief
	if summary == nil || !slices.Contains(summary.Finished, "Library move · Count shelves") {
		t.Fatal("completed work missing", summary)
	}
}
