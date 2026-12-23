package chat

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Ask beside a conversation while it is busy, follow up, and check what each
// ending leaves behind: nothing after closing, one exchange after keeping it.
func TestSideDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	s := NewStore(db, SchedulePolicy{zone: time.UTC, scheduledAI: true, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var scopes []turn.Scope
	s.Gateway = func(_ context.Context, scope turn.Scope, _ turn.ToolQuery) (string, error) {
		scopes = append(scopes, scope)
		return "[]", nil
	}
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	f.complete(f.send("", "The lantern walk starts at 18:30."), "Noted.")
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
		s.Process(ctx, j, "fixture", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if inspect != nil {
				inspect(r)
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
	ask(panel, first, "Something else", ErrConflict)
	ask(panel, newID(), "And where?", ErrWorkBusy)
	answer(turn.Answer{Final: "At 18:30."}, func(r turn.Request) {
		if !r.Side || !r.Tools || !r.Context || !r.MCP || r.Recall == nil || r.PreviewID != "" {
			t.Error("wrong side scope")
		}
		if !slices.ContainsFunc(r.History, func(l turn.Line) bool { return strings.Contains(l.Body, "lantern walk starts") }) {
			t.Error("side question missed the conversation", r.History)
		}
		// It knows the message in progress, marked so it is not answered twice.
		if n := len(r.History); n < 3 || !strings.Contains(r.History[n-3].Body, "Rosegarten") || r.History[n-2].Body != sideUnanswered {
			t.Error("side question missed the message in progress", r.History)
		}
		hits, err := r.Lookup(turn.SnapshotQuery{Source: "context/conversation", Query: "lantern"})
		if err != nil || len(hits.Hits) == 0 {
			t.Error("could not search the conversation", err)
		}
		if _, err := r.Recall(turn.MemoryQuery{Scope: "global", Category: "general"}); err != nil {
			t.Error("could not read memory", err)
		}
		if _, err := r.Invoke(turn.ToolQuery{Action: "list_mcp_tools"}); err != nil || len(scopes) != 1 || !scopes[0].ReadOnly {
			t.Error("connected apps were not limited to reads", err, scopes)
		}
	})
	if q := last(panel); q.State != "done" || q.Answer != "At 18:30." {
		t.Fatal("missing answer", q)
	}

	// A follow-up knows its own panel. Another panel does not.
	second, other := newID(), newID()
	ask(panel, second, "In the morning?", nil)
	answer(turn.Answer{Final: "No, in the evening."}, func(r turn.Request) {
		n := len(r.History)
		if n < 3 || r.History[n-3].Body != "When does the walk start?" || r.History[n-2].Body != "At 18:30." || r.History[n-1].Body != "In the morning?" {
			t.Error("lost the earlier exchange", r.History)
		}
	})
	ask(other, newID(), "What did I just ask?", nil)
	answer(turn.Answer{Final: "I saved it.", Proposals: []agenttools.Proposal{{Tool: "create_task", Title: "Side effect"}}}, func(r turn.Request) {
		if slices.ContainsFunc(r.History, func(l turn.Line) bool { return strings.Contains(l.Body, "In the morning?") }) {
			t.Error("panels share questions")
		}
	})
	if q := last(other); q.State != "failed" || q.Answer != "" {
		t.Fatal("accepted an answer with an action", q)
	}
	if rows() != messages || slices.ContainsFunc(f.snapshot().Tasks, func(w WorkTask) bool { return w.Title == "Side effect" }) {
		t.Fatal("a side question changed the workspace")
	}

	// Closing the panel stops its answer.
	ask(other, newID(), "Take your time.", nil)
	j, err := s.NextJob(ctx, true)
	if err != nil || j == nil {
		t.Fatal("claim", err)
	}
	s.Process(ctx, j, "fixture", func(live context.Context, _ turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if err := s.CloseSide(ctx, other); err != nil {
			t.Error(err)
		}
		select {
		case <-live.Done():
		case <-time.After(5 * time.Second):
			t.Error("closing did not stop the answer")
		}
		return turn.Answer{Final: "Too late."}, nil
	}, nil)
	// A question that was still on its way must not reopen the panel.
	ask(other, newID(), "Overtaken", ErrWorkChanged)
	if p, err := s.SidePanel(ctx, other); err != nil || len(p.Questions) != 0 {
		t.Fatal("closed panel came back", err, p)
	}

	// Keep one exchange. The next turn can use it, the rest is gone.
	f.complete(busy, "The garden fits best.")
	keep := []byte(`{"id":"` + second + `"}`)
	for range 2 {
		if p, err := s.KeepSide(ctx, panel, keep); err != nil || !p.Questions[1].Kept || p.Questions[0].Kept {
			t.Fatal("keep", err)
		}
	}
	if rows() != messages+3 {
		t.Fatal("kept more than one exchange", rows()-messages)
	}
	if err := s.CloseSide(ctx, panel); err != nil {
		t.Fatal(err)
	}
	next := f.send("", "Thanks.")
	if !slices.ContainsFunc(next.history, func(l turn.Line) bool { return l.Body == "No, in the evening." }) ||
		slices.ContainsFunc(next.history, func(l turn.Line) bool { return l.Body == "At 18:30." }) {
		t.Fatal("wrong exchange in later history", next.history)
	}
	f.complete(next, "You're welcome.")

	// An abandoned panel expires. A client without the panel cannot store one.
	ask(newID(), newID(), "Anyone there?", nil)
	if _, err := db.Exec(ctx, "UPDATE side_questions SET expires_at=now()"); err != nil {
		t.Fatal(err)
	}
	if err := s.expireSide(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM side_questions").Scan(&left); err != nil || left != 0 {
		t.Fatal("expired questions left behind", left, err)
	}
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "/btw what time is it?"}, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("stored a side question as a message", err)
	}
}
