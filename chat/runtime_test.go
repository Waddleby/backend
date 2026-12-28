package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/turn"
)

func checkBus(t *testing.T, ctx context.Context, s *Store) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	connect := func(role string) *bus.Bus {
		secret, err := os.ReadFile("/run/secrets/bus_" + role)
		if err != nil {
			t.Fatal(err)
		}
		b, err := bus.Connect("nats://nats:4222", role, string(secret))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		return b
	}
	worker, agent, api := connect("worker"), connect("agent"), connect("api")
	if err := worker.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	previews := make(chan string, 4)
	err := api.Attach(func() {}, func(_ string, text string, _ turn.Phase) {
		select {
		case previews <- text:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	interrupted := make(chan struct{})
	agentCtx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	ready := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- agent.Serve(agentCtx, 1, func(ctx context.Context, r turn.Request, updates <-chan turn.Update, preview func(string) error) (turn.Answer, error) {
			fixture := r.History[0].Body
			if fixture == "sites-test" {
				r.Visit("rail.test")
				r.Search([]string{"spring rail fares"})
				return turn.Answer{Final: "Research", Queries: []string{"spring rail fares"}, Sites: []string{"rail.test"}}, nil
			}
			if fixture == "overloaded" {
				return turn.Answer{Metrics: turn.Metrics{StoppedAt: turn.Waiting}}, turn.ErrOverloaded
			}
			if fixture == "refused" {
				return turn.Answer{}, turn.ErrProvider
			}
			if fixture == "disconnected" {
				return turn.Answer{}, errors.New("stream ended before completion")
			}
			if strings.Contains(fmt.Sprint(r.History), "recovery-private-body") {
				return turn.Answer{Metrics: turn.Metrics{Tokens: 12}, Final: "Recovered from broker"}, nil
			}
			if fixture == "memory-test" {
				if r.Recall == nil || r.Role != turn.Kite || !r.Private || r.Tools || r.Lookup != nil {
					return turn.Answer{}, errors.New("unexpected private scope")
				}
				page, err := r.Recall(turn.MemoryQuery{Ref: r.Memory.Refs[0]})
				if err != nil || len(page.Items) != 1 {
					return turn.Answer{}, errors.New("missing scoped result")
				}
				return turn.Answer{Final: page.Items[0].Body}, nil
			}
			if fixture == "investigation-test" {
				if r.Lookup == nil || r.Tools || r.Interactive || !r.Connector || r.Stage != turn.Investigate {
					return turn.Answer{}, errors.New("unexpected evidence scope")
				}
				page, err := r.Lookup(turn.SnapshotQuery{Source: "google", Query: "Studio"})
				if err != nil || len(page.Entities) != 1 {
					return turn.Answer{}, errors.New("no observations")
				}
				return turn.Answer{Final: page.Entities[0].Citation}, nil
			}
			if fixture == "home-test" {
				if r.Lookup == nil {
					return turn.Answer{}, errors.New("missing home lookup")
				}
				page, err := r.Lookup(turn.SnapshotQuery{Query: "kitchen", Offset: 20})
				if err != nil || len(page.Entities) != 1 {
					return turn.Answer{}, errors.New("missing home page")
				}
				return turn.Answer{Final: page.Entities[0].ID}, nil
			}
			if fixture == "shutdown-test" {
				close(interrupted)
				<-ctx.Done()
				return turn.Answer{}, ctx.Err()
			}
			close(started)
			if err := preview("First"); err != nil {
				return turn.Answer{}, err
			}
			select {
			case <-ctx.Done():
				return turn.Answer{}, ctx.Err()
			case u := <-updates:
				return turn.Answer{Steps: []turn.Step{{Kind: "tool", Name: "search_context", Input: map[string]string{"query": "train"}, Output: map[string]string{"results": "2"}, StartMS: 7, DurationMS: 9}, {Kind: "tool", Name: "private payload"}}, Metrics: turn.Metrics{Model: "test-model", Tokens: 42, Input: 32, Cached: 10, Output: 10}, Final: "Got " + u.Body, Accepted: []int64{u.Seq}}, nil
			}
		}, func() { close(ready) })
	}()
	select {
	case err := <-result:
		t.Fatal(err)
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-result; err != nil {
			t.Error(err)
		}
	}()
	var seen, queries []string
	research, e := worker.Turn(ctx, turn.Request{Search: func(q []string) { queries = append(queries, q...) }, Research: true, History: []turn.Line{{Author: "owner", Body: "sites-test"}}, Visit: func(domain string) { seen = append(seen, domain) }}, nil, nil)
	if e != nil || !slices.Equal(queries, []string{"spring rail fares"}) || !slices.Equal(queries, research.Queries) || !slices.Equal(seen, []string{"rail.test"}) || !slices.Equal(seen, research.Sites) {
		t.Fatal("research progress or result missing", seen, e)
	}
	refusal, failure := worker.Turn(ctx, turn.Request{Interactive: true, History: []turn.Line{{Author: "owner", Body: "overloaded"}}}, nil, nil)
	if !errors.Is(failure, turn.ErrOverloaded) || refusal.Metrics.StoppedAt != turn.Waiting {
		t.Fatal("capacity classification lost", refusal, failure)
	}
	// Only the provider's own report may lead to another turn.
	for fixture, reported := range map[string]bool{"refused": true, "disconnected": false} {
		_, failure := worker.Turn(ctx, turn.Request{History: []turn.Line{{Author: "owner", Body: fixture}}}, nil, nil)
		if !errors.Is(failure, turn.ErrFailed) || errors.Is(failure, turn.ErrProvider) != reported {
			t.Fatal("wrong failure for", fixture, failure)
		}
	}
	lookup := func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		if q.Query != "kitchen" || q.Offset != 20 {
			return turn.SnapshotPage{}, errors.New("wrong query")
		}
		return turn.SnapshotPage{Entities: []turn.SnapshotItem{{ID: "light.kitchen"}}}, nil
	}
	res, err := worker.Turn(ctx, turn.Request{Home: true, Tools: true, Interactive: true, Lookup: lookup, History: []turn.Line{{Author: "owner", Body: "home-test"}}}, nil, nil)
	if err != nil || res.Final != "light.kitchen" {
		t.Fatal("home lookup over NATS", res, err)
	}
	res, err = worker.Turn(ctx, turn.Request{Connector: true, Stage: turn.Investigate, History: []turn.Line{{Author: "owner", Body: "investigation-test"}}, Lookup: func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		if q.Source != "google" || q.Query != "Studio" {
			return turn.SnapshotPage{}, errors.New("wrong observation request")
		}
		return turn.SnapshotPage{Entities: []turn.SnapshotItem{{ID: "calendar:t", Citation: "e_known"}}}, nil
	}}, nil, nil)
	if err != nil || res.Final != "e_known" {
		t.Fatal("investigation lookup over NATS", res, err)
	}
	res, err = worker.Turn(ctx, turn.Request{Role: turn.Kite, Private: true, History: []turn.Line{{Author: "owner", Body: "memory-test"}},
		Memory: &turn.MemoryScope{Refs: []string{"test-revision"}}, Recall: func(q turn.MemoryQuery) (turn.MemoryPage, error) {
			if q.Ref != "test-revision" {
				return turn.MemoryPage{}, errors.New("wrong ref")
			}
			return turn.MemoryPage{Items: []turn.MemoryItem{{Body: "granted only"}}}, nil
		}}, nil, nil)
	if err != nil || res.Final != "granted only" {
		t.Fatal("memory read over NATS", res, err)
	}
	send := func(id, text string) {
		if _, err := s.Send(ctx, Command{CommandID: id, Body: text}, ""); err != nil {
			t.Fatal(err)
		}
	}
	const first = "046467dd-c16a-4c5d-9660-1b8066946222"
	const second = "7ebba109-0379-4736-8758-5f4635da2722"
	send(first, "Check the train")
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.id != first {
		t.Fatal("claim", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Process(ctx, j, worker.Turn, worker.Preview) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no inference")
	}
	if _, err := worker.Turn(ctx, turn.Request{History: []turn.Line{{Author: "owner", Body: "extra"}}}, nil, nil); !errors.Is(err, turn.ErrBusy) {
		t.Fatal("full agent did not refuse excess work", err)
	}
	select {
	case m := <-previews:
		if m != "First" {
			t.Fatal("preview", m)
		}
	case <-time.After(time.Second):
		t.Fatal("no preview")
	}
	// While main chat is leased, a different conversation can run in parallel.
	var topic string
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM topics WHERE in_workspace AND state='active' AND NOT is_chat LIMIT 1").Scan(&topic); err != nil {
		t.Fatal(err)
	}
	const third = "84d457b2-45bd-490c-9f9c-444b34884190"
	if _, err := s.Send(ctx, Command{CommandID: third, TopicID: topic, Body: "Which platform?"}, ""); err != nil {
		t.Fatal(err)
	}
	other, err := s.NextJob(ctx, true)
	if err != nil || other == nil || other.id != third || other.topic == j.topic {
		t.Fatal("parallel claim", err)
	}
	if err := s.finish(ctx, other, "Platform 6"); err != nil {
		t.Fatal(err)
	}
	send(second, "at noon")
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("steering timeout")
	}
	var reply string
	err = s.db.QueryRow(ctx, `SELECT m.body FROM messages m JOIN chat_entries e ON e.steered_into=m.reply_to
 WHERE e.message_id=$1 AND e.state='completed'`, second).Scan(&reply)
	if err != nil || !strings.Contains(reply, "at noon") {
		t.Fatal("unmerged reply", err)
	}
	var replyID string
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM messages WHERE reply_to=$1", first).Scan(&replyID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, second, replyID} {
		p, e := s.Trace(ctx, id)
		if e != nil || p.Trace == nil || len(p.Trace.Attempts) != 1 {
			t.Fatal("message trace lookup", e)
		}
		if p.Trace.Input != "Check the train\n\nat noon" || p.Trace.Output != reply {
			t.Fatal("wrong visible trace conversation")
		}
		attempt := p.Trace.Attempts[0]
		if attempt.Metrics.Tokens != 42 || len(attempt.Steps) != 1 || attempt.Steps[0].Name != "search_context" || attempt.Steps[0].DurationMS != 9 {
			t.Fatal("trace attribution or redaction", attempt)
		}
	}
	a, err := s.Activity(ctx)
	if err != nil || a.Activity.Reported != 1 || a.Activity.Tokens != 42 {
		t.Fatal("invalid token totals", a.Activity, err)
	}
	var found int
	for _, event := range a.Activity.Items {
		if event.ID == second {
			t.Fatal("steering input billed as second turn")
		}
		if event.ID == first {
			found++
			info := event.Details
			if event.Duration == nil || info == nil || info.FirstPreviewMS == nil || info.Updates != 1 || !info.Interactive || info.Model != "test-model" || info.Cached != 10 || info.Tokens != 42 {
				t.Fatalf("lost activity metadata %+v", info)
			}
		}
	}
	if found != 1 {
		t.Fatal("expected one activity for steered turn", found)
	}

	checkRecovery(t, ctx, s, worker)
	failed := make(chan error, 1)
	go func() {
		_, err := worker.Turn(ctx, turn.Request{History: []turn.Line{{Author: "owner", Body: "shutdown-test"}}}, nil, nil)
		failed <- err
	}()
	select {
	case <-interrupted:
		stopAgent()
	case <-time.After(3 * time.Second):
		t.Fatal("agent never admitted shutdown test")
	}
	select {
	case err := <-failed:
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected terminal failure", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("agent shutdown left turn pending")
	}
}

func TestCoalescing(t *testing.T) {
	j := Job{owner: "Hello", history: []line{
		{Author: "workspace", Body: "{}"},
		{Author: "owner", Body: strings.Repeat("x", 31<<10)},
		{Author: "assistant", Body: strings.Repeat("x", 32<<10)},
		{Author: "owner", Body: "Hello"},
	}}
	if !j.coalesce(turn.Update{Seq: 3, Body: strings.Repeat("x", 2048)}) || len(j.history) != 2 || j.history[0].Author != "workspace" {
		t.Fatal("history budget")
	}
	if !j.coalesce(turn.Update{Seq: 10, Body: "Wednesday", Note: true}) || j.owner == "Wednesday" || !strings.Contains(j.history[1].Body, "Forwarded topic data") {
		t.Fatal("forwarded data used as owner input")
	}
	if !j.coalesce(turn.Update{Seq: 21, Body: "Thursday"}) || j.owner != "Thursday" {
		t.Fatal("stale evidence")
	}
	if j.coalesce(turn.Update{Seq: 25, Body: strings.Repeat("x", 16<<10)}) || !slices.Equal(j.accepted, []int64{3, 10, 21}) {
		t.Fatal("accepted oversized correction")
	}
}

func checkReconciliation(t *testing.T, ctx context.Context, s *Store) {
	send := func(text string) int64 {
		t.Helper()
		page, err := s.Send(ctx, Command{CommandID: newID(), Body: text}, "")
		if err != nil {
			t.Fatal(err)
		}
		return page.Messages[0].Seq
	}
	send("Check a booking")
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal("claim", err)
	}
	a, b := send("Wednesday"), send("Thursday")
	for _, seqs := range [][]int64{{b}, {a}, {a, a, b}, {b, a}, {a, b + 1}} {
		j.accepted = seqs
		if err := s.finish(ctx, j, "obsolete"); !errors.Is(err, errNewInput) {
			t.Fatalf("invalid acknowledgement %v returned %v", seqs, err)
		}
	}
	// Roll back the bounded batch so the same fixture also tests a full merge.
	limited := *j
	limited.accepted = nil
	limited.history = []line{{Author: "owner", Body: strings.Repeat("x", (16<<10)-len("Wednesday")-1)}}
	if cursor, overflow := s.prepare(ctx, &limited); !overflow || cursor != a || limited.overflowAt != b {
		t.Fatal("unexpected batch boundary", cursor, overflow)
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollback(ctx, tx)
	if err := lockClock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	// Simulate a memory edit between the two corrections, then roll it back.
	if _, err := tx.Exec(ctx, "UPDATE chat_entries SET steer_until=$2 WHERE message_id=$1", j.id, a); err != nil {
		t.Fatal(err)
	}
	stale := *j
	stale.accepted = nil
	if err := stale.completeInputs(ctx, tx); !errors.Is(err, errNewInput) {
		t.Error("memory change hid an earlier correction", err)
	}
	if _, err := tx.Exec(ctx, "UPDATE chat_entries SET steer_until=NULL WHERE message_id=$1", j.id); err != nil {
		t.Fatal(err)
	}
	if err := limited.completeInputs(ctx, tx); err != nil {
		t.Fatal("bounded batch", err)
	}
	var state string
	if err := tx.QueryRow(ctx, "SELECT state FROM chat_entries WHERE seq=$1", b).Scan(&state); err != nil || state != "queued" {
		t.Fatal("lost oversized input", state, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	j.accepted = []int64{a, b}
	if err := s.finish(ctx, j, "Confirmed"); err != nil || j.owner != "Thursday" {
		t.Fatal("reconcile", err)
	}
	var count int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM chat_entries WHERE steered_into=$1 AND state='completed'", j.id).Scan(&count); err != nil || count != 2 {
		t.Fatal("partial completion", count, err)
	}
}

func checkRetryPolicy(t *testing.T, ctx context.Context, s *Store) {
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "Please help"}, ""); err != nil {
		t.Fatal(err)
	}
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal("claim", err)
	}
	for _, tc := range []struct {
		result error
		want   string
		delay  int
	}{
		{turn.ErrBusy, "queued", 1}, {turn.ErrBusy, "queued", 2},
		{turn.ErrBusy, "queued", 4}, {turn.ErrBusy, "queued", 8},
		{turn.ErrBusy, "queued", 16}, {turn.ErrBusy, "queued", 30},
		{turn.ErrBusy, "queued", 30},
		{turn.ErrOverloaded, "queued", 0}, {turn.ErrOverloaded, "failed", 0},
	} {
		s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{}, tc.result
		}, nil)
		var state string
		if err := s.db.QueryRow(ctx, "SELECT state FROM chat_entries WHERE message_id=$1", j.id).Scan(&state); err != nil || state != tc.want {
			t.Fatal(tc.result, state, err)
		}
		if tc.delay > 0 {
			var delay int
			var scheduled bool
			if err := s.db.QueryRow(ctx, "SELECT busy_delay,admit_after IS NOT NULL FROM chat_entries WHERE message_id=$1", j.id).Scan(&delay, &scheduled); err != nil || !scheduled || delay != tc.delay {
				t.Fatal("missing admission backoff", delay, err)
			}
			if tc.delay == 1 {
				// A pre-upgrade worker cleared run_started on every refusal.
				if _, err := s.db.Exec(ctx, "UPDATE chat_entries SET run_started=NULL WHERE message_id=$1", j.id); err != nil {
					t.Fatal(err)
				}
			}
			// Pin the deadline in the future, then advance past it without sleeping.
			if _, err := s.db.Exec(ctx, "UPDATE chat_entries SET admit_after=now()+interval '1 hour' WHERE message_id=$1", j.id); err != nil {
				t.Fatal(err)
			}
			if early, err := s.NextJob(ctx, true); err != nil || early != nil {
				t.Fatal("reclaimed during backoff", err)
			}
			if _, err := s.db.Exec(ctx, "UPDATE chat_entries SET admit_after=now()-interval '1 second' WHERE message_id=$1", j.id); err != nil {
				t.Fatal(err)
			}
		}
		if state == "queued" {
			next, err := s.claim(ctx)
			if err != nil || next == nil || next.id != j.id {
				t.Fatal("reclaim", err)
			}
			j = next
		}
	}

	retry := func(message Message, command string) error {
		data, err := json.Marshal(WorkChange{ChatID: j.topic, Mode: ProtocolMode, CommandID: command, Action: "retry_reply", Target: message.ID, Rev: message.Rev})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ChangeWork(ctx, data)
		return err
	}
	current := func() Message {
		m, err := scanMessage(s.db.QueryRow(ctx, messageBase+" AND m.id=$1", j.id))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	original := current()
	id := newID()
	if !original.CanRetry || retry(original, id) != nil || retry(original, id) != nil ||
		!errors.Is(retry(original, newID()), ErrWorkChanged) {
		t.Fatal("retry must be replayable exactly once")
	}
	// A device that already has the failed row can learn about a retry
	// without loading the original message or replaying unrelated topics.
	page, err := s.History(ctx, Window{Limit: 50, Forward: true, Cursor: original.Seq})
	if err != nil || len(page.Messages) != 0 || len(page.ReplyChanges) != 1 || page.ReplyChanges[0].ID != original.ID ||
		page.ReplyChanges[0].Rev <= original.Rev || page.ReplyChanges[0].State != "queued" {
		t.Fatal("lost retry state across devices", err, page.ReplyChanges)
	}
	next, err := s.claim(ctx)
	if err != nil || next == nil || next.id != original.ID || next.retried {
		t.Fatal("retry lost original message", err)
	}
	s.Process(ctx, next, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Metrics: turn.Metrics{StoppedAt: turn.Waiting}}, context.DeadlineExceeded
	}, nil)
	failed := current()
	if !failed.CanRetry || *failed.State != "failed" || failed.Rev <= original.Rev || failed.Seq != original.Seq || !errors.Is(retry(original, newID()), ErrWorkChanged) {
		t.Fatal("uncertain result or stale retry")
	}
	if err := retry(failed, newID()); err != nil {
		t.Fatal(err)
	}
	next, err = s.claim(ctx)
	if err != nil || next == nil || next.id != original.ID {
		t.Fatal(err)
	}
	if err = s.finish(ctx, next, "One reply"); err != nil {
		t.Fatal(err)
	}
	if current().CanRetry || !errors.Is(retry(failed, newID()), ErrWorkChanged) {
		t.Fatal("completed reply ran twice")
	}
	page, err = s.History(ctx, Window{Limit: 50, Forward: true, Cursor: page.Workspace.Version})
	if err != nil || len(page.Messages) != 1 || len(page.ReplyChanges) != 1 || page.ReplyChanges[0].State != "completed" ||
		page.ReplyChanges[0].CanRetry || page.ReplyChanges[0].Rev != current().Rev {
		t.Fatal("missed final state after disconnect", err)
	}
	// Model prolonged unavailability by moving the start of a refused
	// turn back. A new message must be able to run after the final refusal.
	id = newID()
	if _, err := s.Send(ctx, Command{CommandID: id, Body: "Waiting for capacity"}, ""); err != nil {
		t.Fatal(err)
	}
	refuse := func() {
		t.Helper()
		job, err := s.claim(ctx)
		if err != nil || job == nil || job.id != id {
			t.Fatal("capacity claim", err)
		}
		s.Process(ctx, job, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{}, turn.ErrBusy
		}, nil)
	}
	refuse()
	feed, err := s.Activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(feed.Activity.Items, func(a ActivityItem) bool { return a.ID == id })
	if idx < 0 || feed.Activity.Items[idx].State != "queued" {
		t.Fatal("missing waiting activity")
	}
	if details := feed.Activity.Items[idx].Details; details == nil || details.Reason != "busy" || details.RetryAt == nil {
		t.Fatal("missing capacity retry", details)
	}
	if _, err := s.db.Exec(ctx, "UPDATE chat_entries SET run_started=now()-interval '16 minutes',admit_after=now() WHERE message_id=$1", id); err != nil {
		t.Fatal(err)
	}
	refuse()
	var reason string
	if err := s.db.QueryRow(ctx, "SELECT run_info->>'reason' FROM chat_entries WHERE message_id=$1 AND state='failed' AND admit_after IS NULL", id).Scan(&reason); err != nil || reason != "busy" {
		t.Fatal("indefinite retry", reason, err)
	}
	follow := newID()
	if _, err := s.Send(ctx, Command{CommandID: follow, Body: "Next turn"}, ""); err != nil {
		t.Fatal(err)
	}
	if next, err := s.claim(ctx); err != nil || next == nil || next.id != follow {
		t.Fatal("blocked conversation", err)
	} else if err := s.finish(ctx, next, "Ready."); err != nil {
		t.Fatal(err)
	}
}

func TestTurnCapabilities(t *testing.T) {
	owner := turnCapabilities{tools: true, snapshots: true, context: true, gateway: true, preview: true}
	local := turnCapabilities{tools: true, preview: true}
	for _, tc := range []struct {
		name  string
		job   Job
		want  turnCapabilities
		steer bool
	}{
		{"owner", Job{interactive: true}, owner, true},
		{"voice", Job{interactive: true, voiceRequest: true}, owner, true},
		{"private input", Job{interactive: true, owner: "/private just this"}, turnCapabilities{preview: true}, true},
		{"attachment", Job{interactive: true, file: &turn.Attachment{}}, turnCapabilities{tools: true, snapshots: true, preview: true}, true},
		{"meeting", Job{interactive: true, file: &turn.Attachment{Meeting: true}}, turnCapabilities{}, false},
		{"task", Job{interactive: true, task: "task"}, local, true},
		{"setup", Job{interactive: true, setupRole: "profile"}, turnCapabilities{preview: true}, true},
		{"callback", Job{callback: "ask_owner"}, local, true},
		{"wake parent", Job{callback: "wake_parent"}, turnCapabilities{preview: true}, true},
		{"review return", Job{resume: "origin"}, turnCapabilities{gateway: true, preview: true}, false},
		{"scheduled", Job{scheduled: true}, turnCapabilities{gateway: true}, false},
		{"welcome", Job{scheduled: true, check: &assistantCheck{Slot: "welcome"}}, turnCapabilities{gateway: true, preview: true}, false},
		{"public research", Job{scheduled: true, research: true}, turnCapabilities{}, false},
		{"document update", Job{scheduled: true, editingDocuments: true}, turnCapabilities{}, false},
		{"project review", Job{scheduled: true, reviewID: "id"}, turnCapabilities{}, false},
		{"connector", Job{event: true}, turnCapabilities{}, false},
		{"private job", Job{private: &privateJob{}}, turnCapabilities{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.job.capabilities(); got != tc.want || tc.job.steerable() != tc.steer {
				t.Fatalf("got %+v, steerable %v", got, tc.job.steerable())
			}
		})
	}
}
