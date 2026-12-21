package chat

import (
	"context"
	"errors"
	"testing"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/turn"
)

// Lose only the worker's local state. Keep a single fake durable result and
// reconstruct the original inputs from the database twice.
func recoverFixture(t *testing.T, ctx context.Context, s *Store, j *Job, a turn.Answer) {
	t.Helper()
	run := s.track(j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return a, nil
	})
	if _, err := run(ctx, turn.Request{History: j.history, Connector: j.event, Stage: j.stage, Research: j.research, Interactive: j.interactive, Tools: j.setupRole != ""}, nil, nil); err != nil {
		t.Fatal(err)
	}
	recoverTracked(t, ctx, s, j, a, "committed")
}

func recoverTracked(t *testing.T, ctx context.Context, s *Store, j *Job, a turn.Answer, want string) {
	t.Helper()
	var lookups int
	restarted := NewStore(s.db, s.schedule, nil)
	restarted.triage, restarted.bookings = s.triage, s.bookings
	for range 2 {
		recoverResults, err := restarted.Recovery(ctx, func(_ context.Context, id string, tools bool) (turn.Answer, bool, error) {
			if id != j.attempt || tools != (j.setupRole != "" || j.task != "") {
				t.Fatalf("recovery used an unrelated attempt or incorrect tool scope: %s", id)
			}
			lookups++
			return a, true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err = recoverResults(); err != nil {
			t.Fatal(err)
		}
	}
	var disposition string
	if err := s.db.QueryRow(ctx, `SELECT disposition FROM inference_attempts WHERE id=$1`, j.attempt).Scan(&disposition); err != nil || disposition != want || lookups != 1 {
		t.Fatal("recovered", j.id, disposition, lookups, err)
	}
}

func checkRecovery(t *testing.T, ctx context.Context, s *Store, b *bus.Bus) {
	t.Helper()
	send := func(body string) string {
		id := newID()
		if _, err := s.Send(ctx, Command{CommandID: id, Body: body}, ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, late := range []bool{false, true} {
		id := send("recovery-private-body")
		j, err := s.NextJob(ctx, true)
		if err != nil || j == nil || j.id != id {
			t.Fatal("admission", err)
		}
		if !late {
			send("additional input before admission")
		}
		s.prepare(ctx, j)
		run := s.track(j, b.Turn)
		a, err := run(ctx, turn.Request{Model: "recovery-test", History: j.history, Tools: true, Interactive: true}, nil, nil)
		if err != nil || a.Final != "Recovered from broker" {
			t.Fatal("test result", err)
		}
		// Simulate losing the process after broker publication and before
		// either the SQL outcome or the reply was committed.
		if _, err = s.db.Exec(ctx, `UPDATE inference_attempts SET metrics='{}',outcome='pending',finished_at=NULL WHERE id=$1`, j.attempt); err != nil {
			t.Fatal(err)
		}
		if late {
			send("Cancel it")
		}
		fresh := NewStore(s.db, s.schedule, nil)
		for range 2 {
			recoverResults, err := fresh.Recovery(ctx, b.Result)
			if err != nil {
				t.Fatal(err)
			}
			if err = recoverResults(); err != nil {
				t.Fatal(err)
			}
		}
		var disposition, state string
		var replies int
		var safe bool
		if err = s.db.QueryRow(ctx, `SELECT a.disposition,e.state,(SELECT count(*) FROM messages WHERE reply_to=e.message_id),
			a.recovered AND a.inputs::text NOT LIKE '%recovery-private-body%' AND a.metrics->>'tokens'='12'
			FROM inference_attempts a JOIN chat_entries e ON e.message_id=a.job_id WHERE a.id=$1`, j.attempt).Scan(&disposition, &state, &replies, &safe); err != nil || !safe {
			t.Fatal("record", err)
		}
		if late {
			if disposition != "superseded" || state != "queued" || replies != 0 {
				t.Fatal("accepted a stale answer", disposition, state, replies)
			}
			j, err = fresh.NextJob(ctx, true)
			if err != nil || j == nil || j.id != id {
				t.Fatal("lost correction", err)
			}
			fresh.prepare(ctx, j)
			if j.owner != "Cancel it" {
				t.Fatal("missing correction")
			}
			if err = fresh.finish(ctx, j, "Cancelled"); err != nil {
				t.Fatal(err)
			}
		} else if disposition != "committed" || replies != 1 || state != "completed" {
			t.Fatal("not exactly once", disposition, state, replies)
		}
	}
	id := send("failure metrics test")
	j, err := s.NextJob(ctx, true)
	if err != nil || j == nil || j.id != id {
		t.Fatal(err)
	}
	before, err := s.Activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	busy := s.track(j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{}, turn.ErrBusy
	})
	if _, err := busy(ctx, turn.Request{History: j.history}, nil, nil); !errors.Is(err, turn.ErrBusy) {
		t.Fatal(err)
	}
	track := s.track(j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Metrics: turn.Metrics{Tokens: 17}}, turn.ErrFailed
	})
	if _, err = track(ctx, turn.Request{History: j.history}, nil, nil); !errors.Is(err, turn.ErrFailed) {
		t.Fatal(err)
	}
	if err = s.finish(ctx, j, ""); err != nil {
		t.Fatal(err)
	}
	after, err := s.Activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	current, prior := after.Activity.Calls, before.Activity.Calls
	if current.Attempts != prior.Attempts+2 || current.Busy != prior.Busy+1 || current.Failed != prior.Failed+1 || current.Retries != prior.Retries+1 || after.Activity.Tokens != before.Activity.Tokens+17 {
		t.Fatal("missing retry or failed usage", current, prior)
	}
	var n int
	if err = s.db.QueryRow(ctx, "SELECT count(*) FROM inference_attempts WHERE job_id=$1 AND outcome='failed' AND metrics->>'tokens'='17'", id).Scan(&n); err != nil || n != 1 {
		t.Fatal("failed attempt usage missing", n, err)
	}

}

// Simulate losing the worker between a confirmed refusal and the SQL
// transition. A second restart must not reset the retry allowance.
func checkRefusalRecovery(t *testing.T, ctx context.Context, s *Store) {
	for _, voice := range []bool{false, true} {
		checkRecoveredRefusal(t, ctx, s, voice)
	}
}

func checkRecoveredRefusal(t *testing.T, ctx context.Context, s *Store, voice bool) {
	t.Helper()
	id := newID()
	if _, err := s.Send(ctx, Command{CommandID: id, Body: "Check my plans", VoiceRequest: voice}, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"queued", "failed"} {
		j, err := s.claim(ctx)
		if err != nil || j == nil || j.id != id {
			t.Fatal("claim", err)
		}
		run := s.track(j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{}, turn.ErrOverloaded
		})
		if _, err := run(ctx, turn.Request{History: j.history, Interactive: true, Tools: true}, nil, nil); !errors.Is(err, turn.ErrOverloaded) {
			t.Fatal(err)
		}
		restarted := NewStore(s.db, s.schedule, nil)
		recover, err := restarted.Recovery(ctx, func(_ context.Context, attempt string, _ bool) (turn.Answer, bool, error) {
			if attempt != j.attempt {
				t.Fatal("unrelated attempt")
			}
			return turn.Answer{}, true, turn.ErrOverloaded
		})
		if err != nil {
			t.Fatal(err)
		}
		if err = recover(); err != nil {
			t.Fatal(err)
		}
		var state string
		var retried bool
		if err = s.db.QueryRow(ctx, "SELECT state,retried FROM chat_entries WHERE message_id=$1", id).Scan(&state, &retried); err != nil || state != want || !retried {
			t.Fatalf("after refusal got %s, retried=%v, want %s: %v", state, retried, want, err)
		}
	}
}
