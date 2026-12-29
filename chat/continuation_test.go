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

// Several approved steps. Nothing runs before, beside or after its own approval.
func TestWorkflowDatabase(t *testing.T) {
	f := disposable(t)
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
	// An approval ends when the task behind its step changes.
	task := newID()
	f.do(WorkChange{CommandID: task, Action: "create_task", Target: topic, Title: "Draft workshop agenda"}, nil)
	steps, err := json.Marshal([]WorkflowStep{{TaskID: task, TaskRev: 1, Tool: "create_document", Account: "docs", Revision: "first", Detail: "Draft workshop agenda"},
		{Tool: "create_event", Account: "calendar", Revision: "second", Detail: "Use the agenda link"}})
	if err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "workflow", Status: "start", Target: topic, Rev: f.snapshot().topic(topic).Rev, Answer: string(steps)}, nil)
	stale := stage(claim())
	f.do(WorkChange{Action: "update_task", Target: task, Rev: 1, Title: "New assignment"}, nil)
	stale.State = "running"
	if e := s.RecordReviews(ctx, "pending", []ReviewRecord{stale}); e != ErrWorkChanged {
		t.Fatal("stale binding reached dispatch", e)
	}
}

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
	// Each decision comes back once, also while a sibling waits for hours.
	split := f.send("", "Write to the hut and move the dinner.")
	f.complete(split, "Both requests need approval.")
	first, second := ToolApproval{ID: newID(), Topic: main, Origin: split.id, Title: "Send email", State: "completed"}, ToolApproval{ID: newID(), Topic: main, Origin: split.id, Title: "Update event", State: "pending"}
	report := func(want string, items ...ToolApproval) {
		t.Helper()
		for range 2 {
			if done, err := s.ContinueReviews(ctx, main, split.id, items); err != nil || !done {
				t.Fatal("not reported", done, err)
			}
		}
		next, err := s.NextJob(ctx, false)
		if err != nil || want == "" && next != nil || want != "" && (next == nil || next.resume != split.id || !strings.Contains(next.history[len(next.history)-1].Body, want)) {
			t.Fatal("wrong follow-up", want, err)
		}
		if next != nil {
			f.complete(next, "Noted.")
		}
	}
	report("pending", first, second)
	report("", first, second)
	second.State = "denied"
	report("denied", first, second)
	report("", first, second)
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
	// Only one of two gateways may run it.
	if err := s.RecordReviews(ctx, "pending", []ReviewRecord{record}); err != ErrWorkChanged {
		t.Fatal("ran an approval twice", err)
	}
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM messages WHERE reply_to=$1", next.id).Scan(&n); err != nil || n != 1 {
		t.Fatal("expected one result", n, err)
	}
}
