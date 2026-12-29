package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/integration"
)

// approvals stands in for the gateway. It counts what really ran.
type approvals struct {
	items map[string]Prompt
	ran   []string
	// lose drops the reply of the next decision, after it ran or before.
	lose, away bool
	arrived    bool
	// busy holds the next decision after the gateway took it.
	busy, release chan struct{}
	// next is the new request after asking again.
	next string
}

func (a *approvals) Prompts(context.Context) ([]Prompt, error) {
	if a.away {
		return nil, errors.New("gateway is away")
	}
	return slices.Collect(maps.Values(a.items)), nil
}
func (a *approvals) Prompt(_ context.Context, id string) (Prompt, error) {
	if p, ok := a.items[id]; ok {
		return p, nil
	}
	return Prompt{}, ErrPromptGone
}
func (a *approvals) Decide(_ context.Context, all []PromptDecision) ([]PromptOutcome, error) {
	lost := a.lose
	a.lose = false
	if lost && !a.arrived {
		return nil, errors.New("connection lost")
	}
	var out []PromptOutcome
	if all[0].Action == "dismiss" {
		if _, ok := a.items[all[0].ID]; !ok {
			return nil, ErrPromptChanged
		}
		delete(a.items, all[0].ID)
		if lost {
			return nil, errors.New("connection lost")
		}
		return []PromptOutcome{{ID: all[0].ID, State: "expired"}}, nil
	}
	if all[0].Action == "again" {
		if lost {
			return nil, errors.New("connection lost")
		}
		return []PromptOutcome{{ID: all[0].ID, State: "expired", Next: a.next}}, nil
	}
	for _, d := range all {
		if a.items[d.ID].State != "pending" {
			return nil, ErrPromptChanged
		}
	}
	if a.busy != nil {
		for _, d := range all {
			p := a.items[d.ID]
			p.State = "running"
			a.items[d.ID] = p
		}
		busy := a.busy
		a.busy = nil
		close(busy)
		<-a.release
	}
	for _, d := range all {
		p := a.items[d.ID]
		p.State = "declined"
		if d.Action == "approve" {
			p.State = "done"
			a.ran = append(a.ran, d.ID)
		}
		a.items[d.ID] = p
		out = append(out, PromptOutcome{ID: d.ID, State: p.State})
	}
	if lost {
		return nil, errors.New("connection lost")
	}
	return out, nil
}

func checkPrompts(f workspaceFixture) {
	t, ctx, s := f.t, f.ctx, f.store
	prev := s.Approvals
	defer func() { s.Approvals = prev }()
	decide := func(command string, want error, all ...PromptDecision) []PromptOutcome {
		t.Helper()
		data, err := json.Marshal(promptCommand{command, all})
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.DecidePrompts(ctx, data)
		if !errors.Is(err, want) || want == nil && len(out) != len(all) {
			t.Fatalf("got %+v %v, want %v", out, err, want)
		}
		return out
	}
	ask := func(p agenttools.Proposal) Prompt {
		t.Helper()
		j := f.send("", "Plan the workshop")
		p.Tool = "ask_feedback"
		j.proposals = []agenttools.Proposal{p}
		f.complete(j, "One question.")
		return s.ListPrompts(ctx, f.snapshot()).Items[0]
	}
	s.Approvals = nil
	many := true
	q := ask(agenttools.Proposal{Detail: "Which rooms work?", Choices: []string{"Garden", "Studio", "Loft"}, Multiple: &many})
	if q.Kind != integration.PromptQuestion || q.State != "pending" || q.Title != "Which rooms work?" || q.Question.Mode != "multiple" || len(q.Question.Options) != 3 || q.Message == "" {
		t.Fatalf("%+v", q)
	}
	note := "If available"
	answer := PromptDecision{ID: q.ID, Action: "answer", Selections: []string{"1", "3"}, Text: &note}
	for _, bad := range []PromptDecision{{ID: q.ID, Action: "approve"}, {ID: q.ID, Action: "dismiss"}, {ID: q.ID, Action: "answer"}, {ID: q.ID, Action: "answer", Selections: []string{"9"}}, {ID: q.ID, Action: "decline", Text: &note}, {ID: "x", Action: "decline"}} {
		decide(newID(), ErrPromptInvalid, bad)
	}
	decide(newID(), ErrPromptInvalid, answer, PromptDecision{ID: newID(), Action: "approve"})
	command := newID()
	first := decide(command, nil, answer)
	if first[0].State != "done" || first[0].Result != "Garden, Loft\nIf available" {
		t.Fatal(first)
	}
	// The reply may be lost. The same command tells what happened, once.
	if again := decide(command, nil, answer); !slices.Equal(again, first) {
		t.Fatal(again)
	}
	decide(command, ErrConflict, PromptDecision{ID: q.ID, Action: "decline"})
	var receipt string
	if err := s.db.QueryRow(ctx, "SELECT outcomes::text FROM prompt_receipts WHERE id=$1", command).Scan(&receipt); err != nil || !strings.Contains(receipt, "done") || strings.Contains(receipt, "Garden") || strings.Contains(receipt, "available") {
		t.Fatal("a receipt keeps the owner's words", receipt, err)
	}
	decide(newID(), ErrPromptChanged, answer)
	// The answer continues the conversation, exactly once.
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal("the answer did not continue", err)
	}
	f.complete(j, "Noted.")
	if j, err = s.claim(ctx); err != nil || j != nil {
		t.Fatal("continued twice", err)
	}
	page, err := s.Prompt(ctx, q.ID)
	if err != nil || page.Prompt.State != "done" || !slices.Equal(page.Prompt.Question.Selected, []string{"1", "3"}) || page.Prompt.Question.Note != note {
		t.Fatal(page.Prompt, err)
	}
	rows := f.history(f.chat)
	if !slices.ContainsFunc(rows, func(m Message) bool { return len(m.Prompts) == 1 && m.Prompts[0].ID == q.ID && m.ID == q.Message }) {
		t.Fatal("an older message lost its question")
	}
	raw, err := json.Marshal(page.Prompt)
	if err != nil || strings.Contains(string(raw), "ask_feedback") || strings.Contains(string(raw), "proposal") {
		t.Fatal("internal names on the wire", string(raw))
	}

	group, now := newID(), time.Now()
	approval := func() Prompt {
		return Prompt{ID: newID(), Version: 1, Kind: integration.PromptApproval, State: "pending", Topic: f.chat, Group: group, Title: "Send email", Account: "Gmail · Studio", Expires: now.Add(time.Minute)}
	}
	a, b, c := approval(), approval(), approval()
	gate := &approvals{items: map[string]Prompt{a.ID: a, b.ID: b, c.ID: c}}
	s.Approvals = gate
	state := func(id string) string {
		for _, p := range s.ListPrompts(ctx, f.snapshot()).Items {
			if p.ID == id {
				return p.State
			}
		}
		return ""
	}
	if state(a.ID) != "pending" || state(q.ID) != "done" {
		t.Fatal("one list for both engines")
	}
	gate.away = true
	if list := s.ListPrompts(ctx, f.snapshot()); !list.Partial || len(list.Items) == 0 {
		t.Fatal("a missing gateway must not look like settled approvals", list)
	}
	gate.away = false
	decide(newID(), ErrPromptInvalid, PromptDecision{ID: a.ID, Action: "answer", Text: &note})
	decide(newID(), ErrPromptInvalid, PromptDecision{ID: a.ID, Action: "approve"}, PromptDecision{ID: a.ID, Action: "decline"})
	// Words of the owner in the chat never approve.
	if _, err := s.ChangeWork(ctx, []byte(`{"chatId":"`+f.chat+`","mode":"`+ProtocolMode+`","commandId":"`+newID()+`","action":"approve","target":"`+a.ID+`"}`)); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("approved through a work command", err)
	}
	command = newID()
	both := []PromptDecision{{ID: a.ID, Action: "approve"}, {ID: b.ID, Action: "decline"}}
	first = decide(command, nil, both...)
	if first[0].State != "done" || first[1].State != "declined" || state(c.ID) != "pending" {
		t.Fatal(first)
	}
	decide(command, nil, both...)
	// The gateway forgets a settled approval. The receipt still knows.
	delete(gate.items, a.ID)
	if again := decide(command, nil, both...); again[0].State != "done" || len(gate.ran) != 1 {
		t.Fatal("ran again", again, gate.ran)
	}
	decide(command, ErrConflict, both[0])
	decide(newID(), ErrPromptChanged, both[1])

	// The reply got lost after it ran.
	gate.lose, gate.arrived = true, true
	command = newID()
	only := PromptDecision{ID: c.ID, Action: "approve"}
	data, _ := json.Marshal(promptCommand{command, []PromptDecision{only}})
	if _, err := s.DecidePrompts(ctx, data); err == nil {
		t.Fatal("a lost reply must not look like an answer")
	}
	if got := decide(command, nil, only); got[0].State != "done" || len(gate.ran) != 2 {
		t.Fatal(got, gate.ran)
	}
	// Once it is known it stays known, even after the gateway forgets.
	delete(gate.items, c.ID)
	if got := decide(command, nil, only); got[0].State != "done" || len(gate.ran) != 2 {
		t.Fatal("forgot a recovered outcome", got)
	}
	// The gateway forgot before anyone asked again.
	e := approval()
	gate.items[e.ID], gate.lose, gate.arrived = e, true, true
	command, only = newID(), PromptDecision{ID: e.ID, Action: "decline"}
	data, _ = json.Marshal(promptCommand{command, []PromptDecision{only}})
	if _, err := s.DecidePrompts(ctx, data); err == nil {
		t.Fatal("expected a lost reply")
	}
	delete(gate.items, e.ID)
	if got := decide(command, nil, only); got[0].State != "unknown" || len(gate.ran) != 2 {
		t.Fatal("must admit that nobody knows", got)
	}
	// A refused command stays bound to its content.
	command = newID()
	decide(command, ErrPromptChanged, only)
	decide(command, ErrConflict, PromptDecision{ID: e.ID, Action: "approve"})
	// It got lost on the way there, so the repeated command runs it once.
	d := approval()
	gate.items[d.ID], gate.lose, gate.arrived = d, true, false
	command, only = newID(), PromptDecision{ID: d.ID, Action: "approve"}
	data, _ = json.Marshal(promptCommand{command, []PromptDecision{only}})
	if _, err := s.DecidePrompts(ctx, data); err == nil {
		t.Fatal("expected a lost request")
	}
	decide(command, nil, only)
	decide(command, nil, only)
	if len(gate.ran) != 3 {
		t.Fatal(gate.ran)
	}
	// Asking again approves nothing, so a lost reply is simply asked for again.
	gate.lose, gate.arrived, gate.next = true, true, newID()
	command, only = newID(), PromptDecision{ID: newID(), Action: "again"}
	data, _ = json.Marshal(promptCommand{command, []PromptDecision{only}})
	if _, err := s.DecidePrompts(ctx, data); err == nil {
		t.Fatal("expected a lost reply")
	}
	if got := decide(command, nil, only); got[0].Next != gate.next || len(gate.ran) != 3 {
		t.Fatal("lost the new request", got)
	}
	decide(newID(), ErrPromptInvalid, only, PromptDecision{ID: newID(), Action: "approve"})
	// The same holds for removing an expired one.
	over := approval()
	over.State, over.Again = "expired", true
	gate.items[over.ID], gate.lose = over, true
	command, only = newID(), PromptDecision{ID: over.ID, Action: "dismiss"}
	data, _ = json.Marshal(promptCommand{command, []PromptDecision{only}})
	if _, err := s.DecidePrompts(ctx, data); err == nil {
		t.Fatal("expected a lost reply")
	}
	if got := decide(command, nil, only); got[0].State != "expired" || state(over.ID) != "" {
		t.Fatal("not removed", got)
	}
	// The same command arrives again while the first one is still running.
	g := approval()
	busy := make(chan struct{})
	gate.items[g.ID], gate.busy, gate.release = g, busy, make(chan struct{})
	command, only = newID(), PromptDecision{ID: g.ID, Action: "approve"}
	data, _ = json.Marshal(promptCommand{command, []PromptDecision{only}})
	finished := make(chan error, 1)
	go func() { _, err := s.DecidePrompts(ctx, data); finished <- err }()
	<-busy
	if got := decide(command, nil, only); got[0].State != "running" {
		t.Fatal("a running decision looks settled", got)
	}
	close(gate.release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	delete(gate.items, g.ID)
	if got := decide(command, nil, only); got[0].State != "done" || len(gate.ran) != 4 {
		t.Fatal("a retry took the receipt of the first attempt", got, gate.ran)
	}
	decide(command, ErrConflict, PromptDecision{ID: g.ID, Action: "decline"})
	if _, err := s.Prompt(ctx, newID()); !errors.Is(err, ErrPromptGone) {
		t.Fatal(err)
	}
	// What the old queue left behind says what happened and offers nothing.
	var old string
	if err := s.db.QueryRow(ctx, `INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev,state,resolved_at)
 SELECT topic_id,message_id,'{"tool":"earlier_approval","title":"Send email","detail":"To a@example.org","destination":"Google · me","status":"unknown","goal":"The app didn’t say if it was done","earlier":{"detail":"private words"}}',0,'approved',now() FROM chat_requests WHERE id=$1 RETURNING id::text`, q.ID).Scan(&old); err != nil {
		t.Fatal(err)
	}
	page, err = s.Prompt(ctx, old)
	raw, _ = json.Marshal(page.Prompt)
	if err != nil || page.Prompt.Kind != integration.PromptApproval || page.Prompt.State != "unknown" || page.Prompt.Line != "To a@example.org" || strings.Contains(string(raw), "private words") {
		t.Fatal(string(raw), err)
	}
	decide(newID(), ErrPromptInvalid, PromptDecision{ID: old, Action: "approve"})
}

func TestPromptCommand(t *testing.T) {
	text := "x"
	id, other := newID(), newID()
	for name, c := range map[string]promptCommand{
		"no command":        {"", []PromptDecision{{ID: id, Action: "approve"}}},
		"no decision":       {id, nil},
		"twice":             {id, []PromptDecision{{ID: id, Action: "approve"}, {ID: id, Action: "decline"}}},
		"unknown action":    {id, []PromptDecision{{ID: id, Action: "send"}}},
		"two answers":       {id, []PromptDecision{{ID: id, Action: "answer", Text: &text}, {ID: other, Action: "answer", Text: &text}}},
		"choice to approve": {id, []PromptDecision{{ID: id, Action: "approve", Selections: []string{"1"}}}},
		"blank text":        {id, []PromptDecision{{ID: id, Action: "approve", Text: new(" ")}}},
	} {
		if c.valid() {
			t.Error("accepted", name)
		}
	}
	if !(promptCommand{id, []PromptDecision{{ID: id, Action: "approve", Text: &text}, {ID: other, Action: "decline"}}}).valid() {
		t.Error("refused a group")
	}
}
