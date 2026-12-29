package chat

import (
	"context"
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
}
