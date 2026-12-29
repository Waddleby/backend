package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// besideRun is a long reply that the test holds open.
type besideRun struct {
	job     *Job
	moved   chan struct{}
	updates <-chan turn.Update
	finish  chan turn.Answer
	done    chan struct{}
	stopped chan struct{}
}

// A long reply leaves its conversation. No message is lost or answered twice,
// a correction reaches only the right one, and a stopped one saves nothing.
func TestReplyBesideDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	moveAfter = 0
	t.Cleanup(func() { moveAfter = turn.MoveAfter })
	s := NewStore(db, SchedulePolicy{zone: time.UTC}, nil)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	start := func(text string) *besideRun {
		t.Helper()
		r := &besideRun{job: f.send("", text), moved: make(chan struct{}), finish: make(chan turn.Answer), done: make(chan struct{}), stopped: make(chan struct{})}
		r.job.Release(func() { close(r.moved) })
		started := make(chan struct{})
		go func() {
			defer close(r.done)
			s.Process(ctx, r.job, func(run context.Context, q turn.Request, updates <-chan turn.Update, _ func(string)) (turn.Answer, error) {
				if !q.Patient() {
					t.Error("a reply kept its time limit")
				}
				r.updates = updates
				close(started)
				select {
				case a := <-r.finish:
					return a, nil
				case <-run.Done():
					close(r.stopped)
					return turn.Answer{}, run.Err()
				}
			}, nil)
		}()
		<-started
		return r
	}
	wait := func(what string, c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-ctx.Done():
			t.Fatal("still waiting: " + what)
		}
	}
	state := func(id string) (state, reply string, here bool) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT e.state,coalesce((SELECT string_agg(a.body,'|') FROM messages a WHERE a.reply_to=m.id),''),e.conversation=m.topic_id
 FROM chat_entries e JOIN messages m ON m.id=e.message_id WHERE m.id=$1`, id).Scan(&state, &reply, &here); err != nil {
			t.Fatal(err)
		}
		return state, reply, here
	}

	hotels := start("Compare hotels in Lucerne")
	wait("the first move", hotels.moved)
	trains := start("Compare trains to Lucerne")
	wait("the second move", trains.moved)

	// The conversation is free. The next turn knows both and passes a correction on.
	next := f.send("", "Only hotels with a lake view")
	if text := next.history[0].Body; !strings.Contains(text, hotels.job.id) || !strings.Contains(text, "Compare trains to Lucerne") {
		t.Fatal("the next turn does not know what runs", text)
	}
	next.proposals = []agenttools.Proposal{{Tool: "pass_on", Target: hotels.job.id}}
	if err := s.finish(ctx, next, "Passed on."); err != nil {
		t.Fatal(err)
	}
	var correction turn.Update
	select {
	case correction = <-hotels.updates:
	case <-ctx.Done():
		t.Fatal("the correction never arrived")
	}
	if correction.Body != "Only hotels with a lake view" || correction.Note || len(trains.updates) != 0 {
		t.Fatal("wrong correction", correction, len(trains.updates))
	}
	hotels.finish <- turn.Answer{Final: "The Seeburg.", Accepted: []int64{correction.Seq}}
	wait("the first answer", hotels.done)
	if state, reply, here := state(hotels.job.id); state != "completed" || reply != "The Seeburg." || !here {
		t.Fatal(state, reply, here)
	}

	// A picture or document cannot join that work. Its turn knows what runs, so
	// that Pip can say so. The recap of a meeting is not a conversation.
	for _, kind := range []string{"text", "meeting"} {
		raw, id := []byte("Oak 890, stone 1450"), newID()
		part, err := json.Marshal(FilePart{ID: id, ChatID: main, Topic: main, Data: raw})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FilePart(ctx, part, true); err != nil {
			t.Fatal(err)
		}
		file := &FileSpec{Name: "Prices.txt", Kind: kind, Size: len(raw), Digest: fmt.Sprintf("%x", sha256.Sum256(raw))}
		if _, err := s.Send(ctx, Command{CommandID: id, Body: "Use this for the comparison too", File: file}, ""); err != nil {
			t.Fatal(kind, err)
		}
		j, err := s.claim(ctx)
		if err != nil || j == nil || j.file == nil || j.meeting() != (kind == "meeting") {
			t.Fatal("expected a turn with a file", kind, j, err)
		}
		if text := j.history[0].Body; strings.Contains(text, trains.job.id) != (kind == "text") {
			t.Fatal("wrong running work beside a file", kind, text)
		}
		answer := "Read."
		if j.meeting() {
			answer = `{"summary":"Prices.","decisions":[],"commitments":[],"questions":[],"draft":""}`
		}
		if err := s.finish(ctx, j, answer); err != nil {
			t.Fatal(kind, err)
		}
	}

	// An answer that has not seen a correction is not sent. The work starts
	// again in the conversation, with everything.
	next = f.send("", "And only direct trains")
	next.proposals = []agenttools.Proposal{{Tool: "pass_on", Target: trains.job.id}}
	if err := s.finish(ctx, next, "Passed on."); err != nil {
		t.Fatal(err)
	}
	trains.finish <- turn.Answer{Final: "With a change in Olten."}
	wait("the second run", trains.done)
	if state, reply, here := state(trains.job.id); state != "queued" || reply != "" || !here {
		t.Fatal("an answer ignored the correction", state, reply, here)
	}
	again, err := s.claim(ctx)
	if err != nil || again == nil || again.id != trains.job.id {
		t.Fatal(again, err)
	}
	s.prepare(ctx, again)
	if last := again.history[len(again.history)-1].Body; !strings.Contains(last, "only direct trains") {
		t.Fatal("the correction was lost", last)
	}
	if err := s.finish(ctx, again, "Direct at 10:04."); err != nil {
		t.Fatal(err)
	}

	// At most three move. The fourth keeps its conversation and takes messages itself.
	var runs []*besideRun
	for _, text := range []string{"One", "Two", "Three"} {
		r := start(text)
		wait(text, r.moved)
		runs = append(runs, r)
	}
	fourth := start("Four")
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "Four, again"}, ""); err != nil {
		t.Fatal(err)
	}
	joined := <-fourth.updates
	fourth.finish <- turn.Answer{Final: "Four.", Accepted: []int64{joined.Seq}}
	wait("the fourth answer", fourth.done)
	select {
	case <-fourth.moved:
		t.Fatal("a fourth reply moved")
	default:
	}

	// An answer with changes waits until the owner's newer message is answered.
	runs[2].finish <- turn.Answer{Final: "Three.", Proposals: []agenttools.Proposal{{Tool: "create_topic", Title: "Three", Background: "none"}}}
	wait("the changes", runs[2].done)
	if state, reply, _ := state(runs[2].job.id); state != "completed" || reply != "Three." {
		t.Fatal(state, reply)
	}
	objection := f.send("", "No, save nothing")
	held := Job{id: runs[1].job.id, topic: main, seq: runs[1].job.seq, beside: true, proposals: next.proposals}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return held.checkOwner(ctx, tx) }); !errors.Is(err, errOwnerWriting) {
		t.Fatal("changes were saved over the owner's head", err)
	}
	if err := s.finish(ctx, objection, "Nothing saved."); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return held.checkOwner(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
	if err := s.finish(ctx, f.send("", "Really, save nothing"), ""); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return held.checkOwner(ctx, tx) }); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("changes were saved although nobody read the objection", err)
	}
	// Another one that takes long itself counts the same.
	if _, err := db.Exec(ctx, "UPDATE chat_entries SET state='completed' WHERE state='failed'"); err != nil {
		t.Fatal(err)
	}
	held.id, held.seq = runs[0].job.id, runs[0].job.seq
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return held.checkOwner(ctx, tx) }); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("changes were saved over a newer long question", err)
	}

	// The answer names what it goes without, so a yes has exact words to go by.
	held.proposals = []agenttools.Proposal{
		{Tool: "schedule_reminder", Detail: "Call the hotel", At: "2031-05-09T09:00:00Z"},
		{Tool: "update_topic", Target: main, Status: "Hotel chosen"}, {Tool: "show_card", Target: "card-1"},
	}
	var name string
	if err := db.QueryRow(ctx, "SELECT name FROM topics WHERE id=$1", main).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if got := s.unsaved(ctx, &held); !strings.Contains(got, "\n- Reminder: Call the hotel · Friday, 9 May 2031, 09:00\n- Change to a topic: "+name+" · Hotel chosen\n\n") || strings.Contains(got, "card-1") {
		t.Fatal(got)
	}

	// Stop ends the run and saves nothing.
	var rev int64
	if err := db.QueryRow(ctx, "SELECT rev FROM messages WHERE id=$1", runs[0].job.id).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "stop_reply", Target: runs[0].job.id, Rev: rev}, nil)
	wait("the stop", runs[0].stopped)
	wait("the stopped run", runs[0].done)
	if state, reply, here := state(runs[0].job.id); state != "completed" || reply != "Stopped this reply." || !here {
		t.Fatal(state, reply, here)
	}

	// A crash fails the run, returns its lane and offers another try, although
	// the owner has written since.
	if _, err := db.Exec(ctx, "UPDATE chat_entries SET renewed_at=now()-interval '4 minutes',claimed_at=now()-interval '9 minutes' WHERE message_id=$1", runs[1].job.id); err != nil {
		t.Fatal(err)
	}
	if j, err := s.claim(ctx); err != nil || j != nil {
		t.Fatal(j, err)
	}
	wait("the crashed run", runs[1].done)
	m, err := scanMessage(db.QueryRow(ctx, messageBase+" AND m.id=$1", runs[1].job.id))
	if err != nil || *m.State != "failed" || !m.CanRetry || m.MovedAt == nil {
		t.Fatal(*m.State, m.CanRetry, m.MovedAt, err)
	}
}

// Every kind of change says what it is about, also one that is added later.
func TestUnsavedLines(t *testing.T) {
	policy := SchedulePolicy{zone: time.UTC}
	var fill func(schema map[string]any, name string) any
	fill = func(schema map[string]any, name string) any {
		if list, ok := schema["enum"].([]any); ok {
			return list[0]
		}
		switch schema["type"] {
		case "object":
			out, properties := map[string]any{}, schema["properties"].(map[string]any)
			required, _ := schema["required"].([]any)
			for _, field := range required {
				out[field.(string)] = fill(properties[field.(string)].(map[string]any), field.(string))
			}
			return out
		case "array":
			return []any{fill(schema["items"].(map[string]any), name)}
		case "integer", "number":
			return 7
		case "boolean":
			return true
		}
		return "the " + name
	}
	hotels := agenttools.Proposal{Tool: "save_shortlist", List: &agenttools.Comparison{Title: "Hotels", Options: []agenttools.Option{{Name: "Seeburg", Price: "120"}, {Name: "Montana", Price: "120"}}}}
	if line := policy.unsavedLine(hotels, ""); strings.Count(line, "price 120") != 2 {
		t.Fatal("two hotels with the same price", line)
	}
	seen := 0
	for _, spec := range agenttools.Specs("Proactive") {
		raw, err := json.Marshal(spec)
		var definition struct {
			InputSchema map[string]any `json:"inputSchema"`
		}
		if err != nil || json.Unmarshal(raw, &definition) != nil || definition.InputSchema == nil {
			t.Fatal(spec.Name, string(raw), err)
		}
		if slices.Contains(unsavedQuiet, spec.Name) {
			continue
		}
		seen++
		args, _ := json.Marshal(fill(definition.InputSchema, ""))
		p := agenttools.Proposal{Tool: spec.Name}
		if err := json.Unmarshal(args, &p); err != nil {
			t.Fatal(spec.Name, string(args), err)
		}
		if spec.Name == "propose_workflow" {
			p.Detail = `[{"account":"mail_0123456789abcdef","tool":"send","detail":"Write the hotel"},{"account":"mail_0123456789abcdef","tool":"send","detail":"Write Lena"}]`
		}
		target := ""
		if p.Target != "" {
			target = "the target"
		}
		name, words, _ := strings.Cut(policy.unsavedLine(p, target), ": ")
		if t.Log(name + ": " + words); name == "" || len(strings.TrimSpace(words)) < 5 || strings.Contains(words, "0123456789abcdef") {
			t.Errorf("%s does not say what was not saved: %q", spec.Name, words)
		}
	}
	if seen < 40 {
		t.Fatal("only a few kinds were checked", seen)
	}
}
