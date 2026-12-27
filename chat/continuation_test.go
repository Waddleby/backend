package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestReturnDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t, ctx, s, main}
	j := f.send("", "Decline these two meetings and check another time.")
	items := []ToolApproval{{ID: newID(), Topic: main, Origin: j.id, Title: "Decline invitation", State: "completed"}, {ID: newID(), Topic: main, Origin: j.id, Title: "Decline invitation", State: "denied"}}
	if done, err := s.ContinueReviews(ctx, main, j.id, items); done || err != nil {
		t.Fatal("raced original", err)
	}
	f.complete(j, "Both requests need approval.")
	for range 2 {
		if done, err := s.ContinueReviews(ctx, main, j.id, items); !done || err != nil {
			t.Fatal("missing continuation", err)
		}
	}
	next, err := s.NextJob(ctx, false)
	if err != nil || next == nil || next.resume != j.id {
		t.Fatal("wrong continuation", err)
	}
	s.Gateway = textGateway(func(context.Context, turn.Scope, turn.ToolQuery) (string, error) { return "", nil })
	called := false
	s.Process(ctx, next, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		called = true
		if !r.Resume || !r.MCP || r.Tools || !strings.Contains(r.History[len(r.History)-1].Body, "denied") {
			t.Fatal("bad resume scope")
		}
		return turn.Answer{Final: "One invitation declined. The other was left unchanged."}, nil
	}, nil)
	if !called {
		t.Fatal("no continuation run")
	}
	// A recovered approval follow-up must leave subsequent input for its own turn.
	origin := f.send("", "Check the outcome.")
	f.complete(origin, "Waiting for review.")
	item := ToolApproval{ID: newID(), Topic: main, Origin: origin.id, Title: "Update meeting", State: "completed"}
	if done, err := s.ContinueReviews(ctx, main, origin.id, []ToolApproval{item}); err != nil || !done {
		t.Fatal("missing follow-up", err)
	}
	resume, err := s.NextJob(ctx, false)
	if err != nil || resume == nil || resume.resume != origin.id {
		t.Fatal("follow-up claim", err)
	}
	later := newID()
	if _, err := s.Send(ctx, Command{CommandID: later, Body: "A separate question"}, ""); err != nil {
		t.Fatal(err)
	}
	recoverFixture(t, ctx, s, resume, turn.Answer{Final: "The meeting was updated."})
	separate, err := s.NextJob(ctx, true)
	if err != nil || separate == nil || separate.id != later {
		t.Fatal("follow-up consumed or blocked later input", err)
	}
	f.complete(separate, "Answered separately.")
	record := ReviewRecord{ID: newID(), State: "pending", Payload: []byte("fixture"), Expires: time.Now().Add(time.Hour)}
	if err := s.RecordReviews(ctx, "", []ReviewRecord{record}); err != nil {
		t.Fatal(err)
	}
	record.State = "running"
	stale := record
	stale.ID = newID()
	if err := s.RecordReviews(ctx, "pending", []ReviewRecord{record, stale}); err != ErrWorkChanged {
		t.Fatal(err)
	}
	if rows, err := s.LoadReviews(ctx); err != nil || len(rows) != 1 || rows[0].State != "pending" {
		t.Fatal("partial reservation", err)
	}
	if err := s.RecordReviews(ctx, "pending", []ReviewRecord{record}); err != nil {
		t.Fatal(err)
	}
	checkAssignments(t, s, f)
	if _, err := db.Exec(ctx, "UPDATE attention_settings SET days=ARRAY['mon','tue','wed','thu','fri','sat','sun'],starts='08:00',ends='17:00'"); err != nil {
		t.Fatal(err)
	}
	s.schedule.clock = func() time.Time { return time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC) }
	f.do(WorkChange{Action: "create_task", CommandID: newID(), Title: "Prepare slides"}, nil)
	page, err := s.Today(ctx)
	if err != nil || page.Today.Focus == nil || page.Today.Focus.Title != "Prepare slides" || page.Today.Focus.Window != "" {
		t.Fatal("expected untimed suggestion", err)
	}
	if cap := page.Today.Capacity; cap == nil || cap.Known || len(cap.Blocks) != 1 || cap.Needed != 30 {
		t.Fatal("stale or missing calendar must not suggest slots", cap)
	}
	block := page.Today.Capacity.Blocks[0]
	change := WorkChange{Action: "task_duration", Target: block.ID, Rev: block.Rev, Status: "estimate", Answer: "60"}
	f.do(change, nil)
	f.do(change, ErrWorkChanged)
	page, err = s.Today(ctx)
	if err != nil || page.Today.Capacity.Needed != 60 {
		t.Fatal("estimate", err)
	}
	change.Status = "finish"
	change.Answer = "45"
	change.Rev++
	f.do(change, nil)
	f.do(change, ErrWorkChanged)
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM messages WHERE reply_to=$1", next.id).Scan(&n); err != nil || n != 1 {
		t.Fatal("expected one result", n, err)
	}
	checkSharedReference(t, f)
	checkWorkflow(t, f)
}
func checkAssignments(t *testing.T, s *Store, f workspaceFixture) {
	ctx := t.Context()
	a := turn.ToolAccount{ID: "google_aaaaaaaaaaaaaaaa.tasks", Service: "tasks", Principal: "fixture", Name: "Office", Revision: "one", Read: []string{"list_tasks"}, Poll: true}
	data := `{"items":[{"id":"a","status":"needsAction","title":"Pay invoice","due":"2027-02-03T00:00:00Z"},{"id":"a","status":"needsAction","title":"Pay invoice","due":"2027-02-03T00:00:00Z"}]}`
	s.Gateway = textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Tool != "list_tasks" || scope.PollRevision != "one" || !scope.Scheduled {
			t.Fatal("poll exceeded grant")
		}
		return data, nil
	})
	now := time.Now().UTC()
	s.schedule.clock = func() time.Time { return now }
	for i := range 2 {
		if err := s.checkRoute(ctx, pollPlan{source: a}); err != nil {
			t.Fatal(err)
		}
		rows := f.snapshot().Assignments
		if len(rows) != 1-i || i == 0 && (rows[0].Due != "2027-02-03" || rows[0].Title != "Pay invoice") {
			t.Fatal("bad snapshot", rows)
		}
		if i == 0 {
			j := f.send("", "Remember my invoices")
			j.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Pay invoice", Status: "owner"}, {Tool: "track_commitment", Title: "Pay invoice tomorrow", Status: "owner"}}
			f.complete(j, "Tracking invoices.")
			c := f.commitment("Pay invoice")
			other := f.commitment("Pay invoice tomorrow")
			if len(c.Trail) < 3 {
				t.Fatal("missing sources", c.Trail)
			}
			change := WorkChange{Action: "connect_commitment", Target: c.ID, Rev: c.Rev, Status: "link", Answer: rows[0].ID}
			if got := f.do(change, nil); len(got.Assignments) != 0 {
				t.Fatal("duplicate assignment")
			}
			f.do(change, ErrWorkChanged)
			change.Rev++
			change.Status = "separate"
			if got := f.do(change, nil); len(got.Assignments) != 1 {
				t.Fatal("unlink failed")
			}
			change.Rev++
			change.Status = "merge"
			change.Answer = other.ID
			change.Restore = other.Rev
			f.do(change, nil)
			if f.commitment(other.Title).State != "cancelled" {
				t.Fatal("duplicate reminder")
			}
			change.Rev++
			change.Status = "split"
			change.Restore++
			f.do(change, nil)
			if f.commitment(other.Title).State != "waiting" {
				t.Fatal("undo failed")
			}
			for _, v := range []Commitment{c, other} {
				f.do(WorkChange{Action: "cancel_commitment", Target: v.ID, Rev: f.commitment(v.Title).Rev}, nil)
			}
		}
		data = "{}"
		now = now.Add(time.Hour)
	}
}
func checkSharedReference(t *testing.T, f workspaceFixture) {
	ctx, s := f.ctx, f.store
	s.schedule.clock = time.Now
	j := f.send("", "Track https://linear.app/studio/issue/WEB-45 until tomorrow")
	j.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Prepare onboarding slides", Status: "owner"}}
	f.complete(j, "I’ll check on that.")
	ticket := turn.ToolAccount{ID: "linear_aaaabbbbccccdddd", Principal: "studio", Name: "Studio", Service: "linear", Poll: true, Revision: "current", Read: []string{"list_issues"}}
	s.Gateway = textGateway(func(context.Context, turn.Scope, turn.ToolQuery) (string, error) {
		return `{"issues":[{"id":"i","identifier":"WEB-45","url":"https://linear.app/studio/issue/WEB-45","title":"Deck"},{"id":"j","identifier":"WEB-45","url":"https://linear.app/another/issue/WEB-45","title":"Other tenant"}]}`, nil
	})
	if err := s.checkRoute(ctx, pollPlan{source: ticket}); err != nil {
		t.Fatal(err)
	}
	w := f.snapshot()
	if len(w.Assignments) != 1 || !strings.Contains(w.Assignments[0].Title, "Other tenant") {
		t.Fatal("incorrect tenant resolution", w.Assignments)
	}
	c := f.commitment("Prepare onboarding slides")
	linked := func(c Commitment) bool {
		for _, v := range c.Trail {
			if v.Kind == "assignment" && strings.Contains(v.Title, "Deck") {
				return true
			}
		}
		return false
	}
	if !linked(c) {
		t.Fatal("shared reference not linked", c.Trail)
	}
	if _, err := s.db.Exec(ctx, "DELETE FROM mcp_polls WHERE route=$1", ticket.ID); err != nil {
		t.Fatal(err)
	}
	if after := f.commitment(c.Title); linked(after) || after.State != "waiting" {
		t.Fatal("withdrawal lost obligation or retained source")
	}
}

func checkWorkflow(t *testing.T, f workspaceFixture) {
	ctx, s := f.ctx, f.store
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Lantern workshop"}, nil)
	s.LinkedApps = func(context.Context) (*AppCatalog, error) {
		return &AppCatalog{Items: []LinkedApp{
			{ID: "docs", Title: "Docs", Label: "Office", Revision: "first", Actions: []string{"create_document", "read_document"}, Writes: []string{"create_document"}},
			{ID: "calendar", Title: "Calendar", Label: "Office", Revision: "second", Actions: []string{"create_event"}, Writes: []string{"create_event"}},
		}}, nil
	}
	start := WorkChange{Action: "workflow", Target: topic, Status: "start", Rev: f.snapshot().topic(topic).Rev, Answer: `[{"account":"docs","revision":"first","tool":"create_document","detail":"Write an agenda"},{"account":"calendar","revision":"second","tool":"create_event","detail":"Include the agenda link"}]`}
	bad := start
	bad.Answer = strings.Replace(start.Answer, "second", "expired", 1)
	f.do(bad, ErrWorkChanged)
	claim := func() *Job {
		j, e := s.claim(ctx)
		if e != nil || j == nil || j.workflow == nil || j.topic != topic {
			t.Fatal("missing workflow turn", e)
		}
		return j
	}
	stage := func(j *Job) ReviewRecord {
		rec := ReviewRecord{ID: newID(), Origin: j.id, State: "pending", Expires: time.Now().Add(time.Hour), Payload: []byte("fixture")}
		called := false
		s.Gateway = textGateway(func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
			if scope.Origin != j.id || scope.StepRevision != j.workflow.Step.Revision || scope.Resume != "" {
				t.Fatal("wrong pin", scope)
			}
			called = true
			return "pending", s.RecordReviews(ctx, "", []ReviewRecord{rec})
		})
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Resume || !r.MCP || r.Tools || len(r.History) != 1 {
				t.Fatal("workflow model scope")
			}
			step := j.workflow.Step
			if _, e := r.Invoke(turn.ToolQuery{Action: "call_mcp_tool", Account: step.Account, Tool: step.Tool, Arguments: "{}"}); e != nil {
				t.Fatal(e)
			}
			return turn.Answer{Final: "Waiting for review."}, nil
		}, nil)
		if !called {
			t.Fatal("worker skipped gateway")
		}
		return rec
	}
	advance := func(rec ReviewRecord, outcome string) {
		for range 2 {
			done, e := s.ContinueReviews(ctx, topic, rec.Origin, []ToolApproval{{Origin: rec.Origin, ID: rec.ID, Topic: topic, State: outcome}})
			if e != nil || !done {
				t.Fatal("workflow receipt", e)
			}
		}
	}
	j := f.send(topic, "Organize the workshop")
	j.accounts = map[string]turn.ToolAccount{"docs": {ID: "docs", Name: "Studio", Revision: "first", Review: []string{"create_document"}}, "calendar": {ID: "calendar", Name: "Studio", Revision: "second", Review: []string{"create_event"}}}
	j.proposals = []agenttools.Proposal{{Tool: "propose_workflow", Detail: `[{"account":"docs","tool":"create_document","detail":"Write an agenda"},{"account":"calendar","tool":"create_event","detail":"Include the agenda link"}]`}}
	f.complete(j, "Review the plan.")
	draft := f.snapshot().Workflows[0]
	if draft.State != "draft" || len(draft.Steps) != 2 {
		t.Fatal("draft missing")
	}
	if job, e := s.claim(ctx); e != nil || job != nil {
		t.Fatal("ran draft", e)
	}
	accept := WorkChange{Action: "workflow", Status: "accept", Target: draft.ID, Rev: draft.Rev, Answer: start.Answer}
	f.do(accept, nil)
	f.do(accept, ErrWorkChanged)
	first := claim()
	if _, e := first.workflow.invoke(ctx, nil, turn.Scope{}, turn.ToolQuery{Action: "call_mcp_tool", Account: "calendar", Tool: "create_event"}); e == nil {
		t.Fatal("premature action")
	}
	r := stage(first)
	current := f.snapshot().Workflows[0]
	paused := f.do(WorkChange{Action: "workflow", Status: "pause", Target: current.ID, Rev: current.Rev}, nil).Workflows[0]
	locked := r
	locked.State = "running"
	if paused.State != "paused" || s.RecordReviews(ctx, "pending", []ReviewRecord{locked}) != ErrWorkChanged {
		t.Fatal("pause not enforced")
	}
	f.do(WorkChange{Action: "workflow", Status: "resume", Target: paused.ID, Rev: paused.Rev}, nil)
	fresh := claim()
	if fresh.id == first.id {
		t.Fatal("reused paused approval")
	}
	first = fresh
	r = stage(first)
	f.do(WorkChange{Action: "archive", Target: topic, Rev: f.snapshot().topic(topic).Rev}, ErrWorkBusy)
	advance(r, "completed")
	next := claim()
	if next.workflow.Step.Account != "calendar" || next.workflow.Previous[r.ID] != first.id {
		t.Fatal("step lost prerequisite")
	}
	if _, err := next.workflow.invoke(ctx, nil, turn.Scope{}, turn.ToolQuery{Action: "mcp_result", Tool: newID()}); err == nil {
		t.Fatal("unrelated receipt")
	}
	advance(stage(next), "denied")
	checked, err := s.DecisionLab(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	var confirmed, declined int
	for _, item := range checked.Lab.Feedback.Trends {
		switch item.Kind {
		case "Workflow steps confirmed":
			confirmed = item.Current
		case "Workflow steps declined":
			declined = item.Current
		}
	}
	if confirmed != 1 || declined != 1 {
		t.Fatal("duplicate or missing scoped outcomes", confirmed, declined)
	}
	if f.snapshot().Workflows[0].State != "denied" {
		t.Fatal("not stopped")
	}
	row := f.do(start, nil).Workflows[0]
	pending := stage(claim())
	f.do(WorkChange{Action: "workflow", Status: "stop", Target: row.ID, Rev: row.Rev}, nil)
	pending.State = "running"
	if e := s.RecordReviews(ctx, "pending", []ReviewRecord{pending}); e != ErrWorkChanged {
		t.Fatal("approval after stop", e)
	}
	advance(pending, "completed")
	if f.snapshot().Workflows[0].State != "stopped" {
		t.Fatal("late callback revived plan")
	}
	broken := f.do(start, nil).Workflows[0]
	interrupted := claim()
	rec := ReviewRecord{ID: newID(), Origin: interrupted.id, State: "pending", Expires: time.Now().Add(time.Hour), Payload: []byte("fixture")}
	if err := s.RecordReviews(ctx, "", []ReviewRecord{rec}); err != nil {
		t.Fatal(err)
	}
	f.complete(interrupted, "")
	if f.snapshot().Workflows[0].State != "review" {
		t.Fatal("staged review must not allow a replacement")
	}
	advance(rec, "denied")
	if f.snapshot().Workflows[0].State != "failed" {
		t.Fatal("terminal workflow still appears active")
	}
	if _, err := s.db.Exec(ctx, "UPDATE workflows SET state='interrupted' WHERE id=$1", broken.ID); err != nil {
		t.Fatal(err)
	}
	if f.snapshot().Workflows[0].State != "failed" {
		t.Fatal("old terminal workflow still appears active")
	}
	repair := f.do(start, nil).Workflows[0]
	missing := claim()
	f.complete(missing, "Which date?")
	f.do(WorkChange{Action: "workflow", Target: repair.ID, Rev: repair.Rev, Status: "revise", Answer: "Write the agenda for July 2"}, nil)
	again := claim()
	if !strings.Contains(again.workflow.Step.Detail, "July 2") {
		t.Fatal("missing clarification")
	}
	receipt := ReviewRecord{ID: newID(), Origin: again.id, State: "pending", Expires: time.Now().Add(time.Hour), Payload: []byte("fixture")}
	if e := s.RecordReviews(ctx, "", []ReviewRecord{receipt}); e != nil {
		t.Fatal(e)
	}
	f.complete(again, "")
	advance(receipt, "completed")
	confirmedNext := claim()
	if confirmedNext.workflow.Step.Tool != "create_event" {
		t.Fatal("confirmed step replayed")
	}
	advance(stage(confirmedNext), "completed")
	firstTask, lastTask := newID(), newID()
	f.do(WorkChange{CommandID: firstTask, Action: "create_task", Target: topic, Title: "Draft workshop agenda"}, nil)
	f.do(WorkChange{CommandID: lastTask, Action: "create_task", Target: topic, Title: "Share agenda"}, nil)
	f.do(WorkChange{Action: "set_plan", Target: lastTask, Rev: 1, Plan: &PlanEdit{Mode: "manual", After: []Prerequisite{{ID: firstTask, Rev: 1}}}}, nil)
	bind := func(one, two WorkflowStep) WorkChange {
		b, e := json.Marshal([]WorkflowStep{one, two})
		if e != nil {
			t.Fatal(e)
		}
		return WorkChange{Action: "workflow", Status: "start", Target: topic, Rev: f.snapshot().topic(topic).Rev, Answer: string(b)}
	}
	docs := WorkflowStep{TaskID: firstTask, TaskRev: 1, Tool: "create_document", Account: "docs", Revision: "first", Detail: "Draft workshop agenda"}
	invite := WorkflowStep{TaskID: lastTask, TaskRev: 2, Tool: "create_event", Account: "calendar", Revision: "second", Detail: "Use the agenda link"}
	f.do(bind(invite, docs), ErrWorkChanged)
	read := docs
	read.Tool = "read_document"
	f.do(bind(read, invite), ErrWorkInvalid)
	f.do(bind(docs, invite), nil)
	advance(stage(claim()), "completed")
	secondTask := claim()
	if !secondTask.workflow.Active || secondTask.workflow.Step.TaskID != lastTask {
		t.Fatal("did not unlock task")
	}
	advance(stage(secondTask), "unconfirmed")
	state := func(task string) string {
		for _, k := range f.snapshot().Tasks {
			if k.ID == task {
				return k.State
			}
		}
		t.Fatal("task missing")
		return ""
	}
	if state(firstTask) != "done" || state(lastTask) != "open" {
		t.Fatal("incorrect partial task completion")
	}
	docs.TaskID = ""
	docs.TaskRev = 0
	f.do(bind(invite, docs), nil)
	stale := stage(claim())
	f.do(WorkChange{Action: "update_task", Target: lastTask, Rev: 2, Title: "New assignment"}, nil)
	stale.State = "running"
	if e := s.RecordReviews(ctx, "pending", []ReviewRecord{stale}); e != ErrWorkChanged {
		t.Fatal("stale binding reached dispatch", e)
	}
	advance(stale, "completed")
	if state(lastTask) != "open" || f.snapshot().Workflows[0].State != "changed" {
		t.Fatal("accepted a stale result")
	}

}
