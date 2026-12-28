package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

func TestPatternSlots(t *testing.T) {
	at := time.Now()
	if patternSlot(at, time.UTC, "light-on") == patternSlot(at, time.UTC, "light-off") {
		t.Fatal("opposite transitions share a baseline")
	}
}

func TestPattern(t *testing.T) {
	base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	v := connector.Sample{Kind: "celsius", Low: 20, High: 20.1, Changes: 1}
	var p pattern
	for i := range 5 {
		p = p.observe(v, base.AddDate(0, 0, i), 0)
	}
	at := base.AddDate(0, 0, 4).Add(time.Hour)
	for _, tc := range []struct {
		v      connector.Sample
		at     time.Time
		memory int64
		want   string
	}{
		{v, at, 0, "familiar"}, {v, at, 1, "learning"}, {v, at.Add(24 * time.Hour), 0, "recheck"}, {v, base, 0, "out_of_order"},
		{connector.Sample{Kind: "celsius", Low: 20, High: 32, Changes: 3}, at, 0, "unusual"},
		{connector.Sample{Kind: "celsius", Low: 20, High: 20.1, Changes: 9}, at, 0, "unusual"},
		{connector.Sample{Kind: "fahrenheit", Low: 70, High: 71, Changes: 1}, at, 0, "learning"},
	} {
		if got := p.predict(tc.v, tc.at, tc.memory); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}
func checkPatterns(f workspaceFixture) {
	t, ctx := f.t, f.ctx
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(f.store.db, policy, nil)
	f.store = s
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second}); err != nil {
		t.Fatal(err)
	}
	a := connector.Account{ID: "homeassistant", User: "pattern-home"}
	const entity = "sensor.test_temperature"
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-5*24*time.Hour + 12*time.Hour)
	push := func(at time.Time, high float64, priority bool, expected string) string {
		t.Helper()
		id := newID()
		a.Resources = []connector.Resource{{ID: entity, State: "20.1 °C", Version: id}}
		if _, err := s.Exchange(ctx, connector.Call{Account: a, Captured: time.Now()}); err != nil {
			t.Fatal(err)
		}
		item := connector.Observation{ID: id, Resource: entity, Version: id, At: at, Text: "Test temperature 20.1 °C", Priority: priority, Sample: &connector.Sample{Kind: "celsius", Low: 20, High: high, Changes: 1}}
		ev := connector.Event{ID: id, Text: item.Text, Items: []connector.Observation{item}}
		for range 2 {
			if err := s.Ingest(ctx, a, ev, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.screen(ctx, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		var key, state, hint string
		if err := s.db.QueryRow(ctx, "SELECT id::text,state,pattern FROM connector_events WHERE remote_id=$1", id).Scan(&key, &state, &hint); err != nil || hint != expected {
			t.Fatalf("hint %q expected %q: %v", hint, expected, err)
		}
		if expected == "familiar" && s.triage.Patterns == "adaptive" {
			if state != "silent" {
				t.Fatal("expected local admission decision", state)
			}
			return key
		}
		j := investigationFixture{f}.take(turn.Route)
		if (expected == "unusual" && s.triage.Patterns == "adaptive") != (j.events[0].Pattern == "unusual") || s.triage.Patterns == "observe" && j.events[0].Pattern != "" {
			t.Fatal("prediction leaked into the wrong prompt")
		}
		if j.id != key {
			t.Fatal("wrong item")
		}
		s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, key, decision{Decision: "silent"}), nil
		}, nil)
		return key
	}
	for i := range 5 {
		push(base.AddDate(0, 0, i), 20.1, false, "learning")
	}
	at := base.AddDate(0, 0, 4).Add(time.Hour)
	missed := push(at, 20.1, false, "familiar")
	called := 0
	s.triage.Patterns = "observe"
	s.triage.Mode = "shadow"
	s.triage.SelfHosted = true
	s.triage.Decide = func(_ context.Context, b triage.Batch) (triage.Result, error) {
		called++
		return triage.Result{Answers: map[string]triage.Answer{triage.Name(0): {Choice: "ignore"}}}, nil
	}
	push(at.Add(time.Minute), 20.1, false, "familiar")
	if called != 0 {
		t.Fatal("a single reading went through the scorer")
	}
	s.triage.Mode = "local"
	s.triage.Patterns = "adaptive"
	push(at.Add(2*time.Minute), 30, false, "unusual")
	push(at.Add(3*time.Minute), 20.1, true, "")
	before := f.snapshot().Version
	report, err := s.DecisionLab(ctx, 7, "")
	if err != nil || report.Lab.Compared < 7 || report.Lab.Adaptive.Kept >= report.Lab.Baseline.Kept || len(report.Lab.Recent) == 0 {
		t.Fatal("trial groups", err, report.Lab)
	}
	if before != f.snapshot().Version {
		t.Fatal("read-only replay changed live state")
	}
	f.do(WorkChange{Action: "mark_missed", Target: missed}, nil)
	report, err = s.DecisionLab(ctx, 7, "")
	if err != nil || report.Lab.Adaptive.Risks < 1 || report.Lab.Flagged < 1 {
		t.Fatal("missing feedback", err)
	}
	push(at.Add(4*time.Minute), 20.1, false, "protected")
	f.do(WorkChange{Action: "clear_missed", Target: missed}, nil)
	if _, err = s.DecisionLab(ctx, 9, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("invalid timeframe")
	}
	var n int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connector_events WHERE account=$1 AND sample IS NOT NULL", a.User).Scan(&n); err != nil || n != 0 {
		t.Fatal("raw readings retained", err, n)
	}
}
