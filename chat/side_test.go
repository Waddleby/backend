package chat

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Ask beside a busy conversation. The answer changes nothing, and closing the
// panel leaves nothing behind.
func TestSideDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	s := NewStore(db, SchedulePolicy{zone: time.UTC, scheduledAI: true, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var scopes []turn.Scope
	s.Gateway = textGateway(func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		scopes = append(scopes, scope)
		if q.Action == turn.OfferTools {
			// Only the tool that this conversation used comes back.
			if !strings.Contains(q.Arguments, `"used":["tasks.get_task","mcp_0123456789abcdef.search"]`) {
				return "", ErrWorkInvalid
			}
			return `{"recent":[{"tool":"get_task","accounts":[{"id":"google_0123456789abcdef.tasks","name":"Home","principal":"p"}],"about":"Read","arguments":{}}]}`, nil
		}
		return "[]", nil
	})
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	walk := f.send("", "The lantern walk starts at 18:30.")
	f.complete(walk, "Noted.")
	if _, err := db.Exec(ctx, `INSERT INTO inference_attempts(id,job_id,kind,lease_at,inputs,steps) VALUES($1,$2,'chat',now(),'{}',
 '[{"kind":"tool","name":"call_mcp_tool","input":{"account":"google_0123456789abcdef.tasks","tool":"get_task"}},
 {"kind":"tool","name":"call_mcp_tool","input":{"account":"mcp_0123456789abcdef","tool":"search"}}]')`, attemptID(), walk.id); err != nil {
		t.Fatal(err)
	}
	for range 14 {
		f.complete(f.send("", "One more lantern."), "Noted.")
	}
	busy := f.send("", "We meet at the Rosegarten. Compare three venues for dinner.")

	panel := newID()
	ask := func(panel, id, text string, want error) SidePanel {
		t.Helper()
		p, err := s.AskSide(ctx, panel, []byte(`{"id":"`+id+`","body":"`+text+`"}`))
		if !errors.Is(err, want) {
			t.Fatal("ask", err)
		}
		return p
	}
	answer := func(a turn.Answer, inspect func(turn.Request)) {
		t.Helper()
		j, err := s.NextJob(ctx, true)
		if err != nil || j == nil || j.side == "" || !j.Interactive() {
			t.Fatal("side question was not claimed", err)
		}
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if inspect != nil {
				inspect(r)
			}
			// Everything beside a full history comes on top of it.
			if _, err := inference.Replay(ctx, r, inference.Options{Trace: &inference.Trace{}}, nil); err != nil {
				t.Error("the agent refused the history", len(r.History), err)
			}
			return a, nil
		}, nil)
	}
	last := func(panel string) SideQuestion {
		t.Helper()
		p, err := s.SidePanel(ctx, panel)
		if err != nil || len(p.Questions) == 0 {
			t.Fatal("panel", err)
		}
		return p.Questions[len(p.Questions)-1]
	}
	rows := func() (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, "SELECT count(*) FROM messages").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	messages := rows()

	first := newID()
	ask(panel, first, "When does the walk start?", nil)
	if p := ask(panel, first, "When does the walk start?", nil); len(p.Questions) != 1 {
		t.Fatal("a repeated request asked twice")
	}
	answer(turn.Answer{Final: "At 18:30."}, func(r turn.Request) {
		if !r.Side || !r.Tools || !r.Context || !r.MCP || r.Recall == nil || r.PreviewID != "" {
			t.Error("wrong side scope")
		}
		if !slices.ContainsFunc(r.History, func(l turn.Line) bool { return strings.Contains(l.Body, "lantern walk starts") }) {
			t.Error("side question missed the conversation", r.History)
		}
		if r.Offers == nil || len(r.Offers.Recent) != 1 || r.Offers.Recent[0].Accounts[0].Principal != "" {
			t.Error("the turn lost the tools of this conversation", r.Offers)
		}
		if _, err := r.Invoke(turn.ToolQuery{Action: "list_mcp_tools"}); err != nil || len(scopes) == 0 || slices.ContainsFunc(scopes, func(v turn.Scope) bool { return !v.ReadOnly }) {
			t.Error("connected apps were not limited to reads", err, scopes)
		}
	})
	if q := last(panel); q.State != "done" || q.Answer != "At 18:30." {
		t.Fatal("missing answer", q)
	}

	other := newID()
	ask(other, newID(), "What did I just ask?", nil)
	answer(turn.Answer{Final: "I saved it.", Proposals: []agenttools.Proposal{{Tool: "create_task", Title: "Side effect"}}}, nil)
	if q := last(other); q.State != "failed" || q.Answer != "" {
		t.Fatal("accepted an answer with an action", q)
	}
	if rows() != messages || slices.ContainsFunc(f.snapshot().Tasks, func(w WorkTask) bool { return w.Title == "Side effect" }) {
		t.Fatal("a side question changed the workspace")
	}

	f.complete(busy, "The garden fits best.")
	for _, p := range []string{panel, other} {
		if err := s.CloseSide(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	var left int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM side_questions WHERE question<>'' OR answer<>''").Scan(&left); err != nil || left != 0 {
		t.Fatal("questions left behind", left, err)
	}
}
