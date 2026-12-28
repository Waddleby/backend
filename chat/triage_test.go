package chat

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

func checkTriage(t *testing.T, ctx context.Context, s *Store, worker, scorer *bus.Bus, client connector.Client) {
	old, policy := s.triage, s.schedule
	defer func() { s.triage = old; s.schedule = policy }()
	s.schedule = overnightPolicy()
	s.schedule.connectorChecks = true
	cfg := TriageConfig{Mode: "filter", Window: 2 * time.Minute, MonthlyTokens: 500000, Decide: worker.Decide}
	if err := s.ConfigureTriage(cfg); err != nil {
		t.Fatal(err)
	}
	serving, cancel := context.WithCancel(ctx)
	entered := make(chan triage.Batch, 1)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- scorer.ServeTriage(serving, func(c context.Context, b triage.Batch) (triage.Result, error) {
			entered <- b
			select {
			case <-release:
			case <-c.Done():
				return triage.Result{}, c.Err()
			}
			votes := map[string]triage.Answer{}
			for i := range b.Items {
				votes[triage.Name(i)] = triage.Answer{Choice: "ignore", Confidence: new(1.0)}
			}
			return triage.Result{Answers: votes, Tokens: 200, Model: "gpt-6-luna", Cached: 50}, nil
		})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	publish := func(e connector.Event) {
		t.Helper()
		if err := client.Publish(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	// Only a group of ordinary changes reaches the scorer, never a single one.
	routine := func(text string, ids ...string) connector.Event {
		e := connector.Event{ID: newID(), Text: text}
		for _, id := range ids {
			e.Items = append(e.Items, connector.Observation{ID: id, Resource: "room-" + id, Version: "one", At: time.Now(), Text: text})
		}
		return e
	}
	first := routine("routine", newID())
	publish(first)
	second := routine("routine from another connector", newID())
	if _, err := s.Exchange(ctx, connector.Call{Account: connector.Account{ID: "example", User: "owner"}, Event: &second}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.screen(ctx, now); err != nil {
		t.Fatal(err)
	}
	state := func(id, want string) {
		t.Helper()
		var got string
		if err := s.db.QueryRow(ctx, "SELECT state||'/'||triage FROM connector_events WHERE remote_id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	state(first.Items[0].ID, "queued/pending")
	screened := make(chan error, 1)
	go func() { screened <- s.screen(ctx, now.Add(cfg.Window)) }()
	select {
	case b := <-entered:
		if len(b.Items) != 2 || b.Items[0].Source == b.Items[1].Source {
			t.Fatal("routine items not combined")
		}
	case err := <-screened:
		t.Fatal("did not contact triage", err)
	case <-time.After(time.Second * 3):
		t.Fatal("scoring service unavailable")
	}
	// The blocked scorer must not hold the database lock or an inference slot.
	incident := connector.Observation{Critical: true, ID: newID(), Resource: "alarm", Version: "one", At: now, Text: "incident"}
	ordinary := connector.Observation{ID: newID(), Resource: "room", Version: "two", At: now, Text: "routine"}
	event := connector.Event{ID: newID(), Text: "mixed batch", Items: append(routine("routine", newID()).Items, ordinary, incident)}
	publish(event)
	publish(event)
	j, err := s.NextJob(ctx, false)
	if err != nil || j == nil || !j.event || len(j.events) != 1 || j.events[0].Resource != "alarm" {
		t.Fatal("no isolated direct wake", err)
	}
	s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		var evidence struct {
			Critical bool `json:"critical"`
		}
		if !r.Connector || r.Tools || r.Interactive || len(r.History) != 1 || json.Unmarshal([]byte(r.History[0].Body), &evidence) != nil || !evidence.Critical {
			t.Fatal("wrong critical scope")
		}
		return turn.Answer{Final: `{"decision":"notify","summary":"An incident happened.","historical":true}`}, nil
	}, nil)
	state(incident.ID, "deferred/direct")
	state(ordinary.ID, "queued/pending")
	close(release)
	if err := <-screened; err != nil {
		t.Fatal(err)
	}
	var usage string
	if err := s.db.QueryRow(ctx, "SELECT concat_ws('/',metrics->>'model',metrics->>'input',metrics->>'cached') FROM inference_attempts WHERE kind='triage'").Scan(&usage); err != nil || usage != "gpt-6-luna/200/50" {
		t.Fatal("screening can't be priced", usage, err)
	}
	state(first.Items[0].ID, "silent/filter")
	state(second.Items[0].ID, "silent/filter")
	s.triage.Mode = "shadow"
	if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
		t.Fatal(err)
	}
	state(ordinary.ID, "queued/shadow")
	s.triage.MonthlyTokens = 1
	publish(routine("another", "overbudget", "overbudget-2"))
	if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
		t.Fatal(err)
	}
	state("overbudget", "queued/budget")
	s.triage = cfg
	s.triage.Decide = func(context.Context, triage.Batch) (triage.Result, error) {
		return triage.Result{}, context.DeadlineExceeded
	}
	publish(routine("unavailable", "fallback", "fallback-2"))
	if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
		t.Fatal(err)
	}
	state("fallback", "queued/fallback")
	// A provider that reports no usage is charged the estimate.
	s.triage.Decide = func(context.Context, triage.Batch) (triage.Result, error) {
		return triage.Result{Answers: map[string]triage.Answer{"event_0": {Choice: "ignore"}, "event_1": {Choice: "ignore"}}}, nil
	}
	publish(routine("noise", "unreported", "unreported-2"))
	if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
		t.Fatal(err)
	}
	state("unreported", "silent/filter")
	var charged int
	if err := s.db.QueryRow(ctx, "SELECT sum(triage_tokens) FROM connector_events WHERE remote_id LIKE 'unreported%'").Scan(&charged); err != nil || charged <= 0 {
		t.Fatal("free request on a metered provider", charged, err)
	}
	s.triage.Mode = "local"
	publish(connector.Event{ID: "local", Text: "local"})
	if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
		t.Fatal(err)
	}
	state("local", "queued/local")

	// A standalone incident skips screening but still respects an explicit pause.

	direct := connector.Event{ID: "direct", Text: "incident", Critical: true}
	publish(direct)
	s.schedule.connectorChecks = false
	if j, err := s.dispatchDue(ctx, time.Now(), false, true); err != nil || j != nil {
		t.Fatal("bypassed disabled checks", err)
	}
	state(direct.ID, "queued/direct")
	s.schedule.connectorChecks = true
	j, err = s.NextJob(ctx, false)
	if err != nil || j == nil || !j.event || len(j.events) != 1 || j.events[0].Text != "incident" {
		t.Fatal("routine backlog won over incident", err)
	}
	s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: `{"decision":"silent"}`}, nil
	}, nil)
	state(direct.ID, "silent/direct")
	s.triage = cfg
	s.triage.SelfHosted = true
	s.triage.MonthlyTokens = 0
	s.triage.Decide = func(_ context.Context, b triage.Batch) (triage.Result, error) {
		out := triage.Result{Answers: map[string]triage.Answer{}}
		for i, item := range b.Items {
			out.Answers[triage.Name(i)] = triage.Answer{Choice: item.Text}
		}
		return out, nil
	}
	changes := connector.Event{ID: newID(), Text: "model"}
	for _, vote := range []string{"remember", "digest", "urgent", "wake"} {
		changes.Items = append(changes.Items, connector.Observation{ID: newID(), Resource: vote, Version: "v1", Text: vote, At: now})
	}
	publish(changes)
	labeled := routine("digest", newID())
	if _, err := s.Exchange(ctx, connector.Call{Account: connector.Account{ID: "slack_0123456789abcdef", User: "owner", Label: "Office"}, Event: &labeled}); err != nil {
		t.Fatal(err)
	}
	if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
		t.Fatal(err)
	}
	state(changes.Items[0].ID, "silent/filter")
	state(changes.Items[1].ID, "deferred/filter")
	state(changes.Items[2].ID, "queued/filter")
	state(changes.Items[3].ID, "queued/filter")
	var present bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM brief_items b JOIN connector_events e ON b.source_id=e.id WHERE e.remote_id=$1 AND b.kind='event' AND release_at>now())", changes.Items[1].ID).Scan(&present); err != nil || !present {
		t.Fatal("missing digest", err)
	}
	// The owner reads this text. An account route must not leak into it.
	for id, want := range map[string]string{labeled.Items[0].ID: "Office · digest", changes.Items[1].ID: "Fixture · digest"} {
		var body string
		if err := s.db.QueryRow(ctx, "SELECT b.body FROM brief_items b JOIN connector_events e ON b.source_id=e.id WHERE e.remote_id=$1", id).Scan(&body); err != nil || body != want {
			t.Fatalf("digest text %q, want %q: %v", body, want, err)
		}
	}
	// A conversation between others never reaches a model or the brief. An
	// explicit preference for the channel brings it back.
	for i, want := range []string{"silent/local", "queued/local"} {
		a := connector.Account{ID: "slack_0123456789abcdef", User: "mcp:owner", Label: "Office"}
		remote := newID()
		if i == 1 {
			if _, err := s.db.Exec(ctx, "INSERT INTO notification_preferences(event_id,connector,account,subject,choice) SELECT id,connector,account,resource_id,'helpful' FROM connector_events WHERE connector=$1 AND account=$2 AND resource_id='slack:C7' LIMIT 1", a.ID, a.User); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Webhook(ctx, a, remote, "reply to 1234567800.000001 from U7 at 1234567890.123456 · Mia: did you book it?", "C7", connector.Origin{Audience: connector.AudienceOthers}, now); err != nil {
			t.Fatal(err)
		}
		s.triage.Mode = "local"
		if err := s.screen(ctx, time.Now().Add(cfg.Window)); err != nil {
			t.Fatal(err)
		}
		state(pollHash(a.User+"|"+remote), want)
	}
	if _, err := s.db.Exec(ctx, "UPDATE connector_events SET state='silent' WHERE connector='slack_0123456789abcdef' AND state='queued'"); err != nil {
		t.Fatal(err)
	}
	s.triage.Mode = "filter"
	// A labeled account counts as a live connection in later scenarios.
	if _, err := s.db.Exec(ctx, "UPDATE connector_accounts SET display_label='' WHERE id='slack_0123456789abcdef'"); err != nil {
		t.Fatal(err)
	}
	// A failed, tool-free assessment retries without repeating its peers.
	retry := connector.Event{ID: newID(), Critical: true, Text: "incident"}
	publish(retry)
	j, err = s.NextIncident(ctx)
	if err != nil || j == nil || !j.Incident() {
		t.Fatal("no incident", err)
	}
	// Refusals release the incident lane and leave the assessment budget intact.
	for _, delay := range []int{2, 4, 8, 16, 30, 30} {
		s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{}, turn.ErrBusy
		}, nil)
		var valid bool
		if err := s.db.QueryRow(ctx, "SELECT retry_at>now() AND busy_delay=$2 AND failures=0 AND started_at IS NULL FROM connector_events WHERE id=$1", j.id, delay).Scan(&valid); err != nil || !valid {
			t.Fatal("incident backoff", delay, err)
		}
		if early, err := s.NextIncident(ctx); err != nil || early != nil {
			t.Fatal("early incident", err)
		}
		if _, err := s.db.Exec(ctx, "UPDATE connector_events SET retry_at=now() WHERE id=$1", j.id); err != nil {
			t.Fatal(err)
		}
		if j, err = s.NextIncident(ctx); err != nil || j == nil {
			t.Fatal("lost refused incident", err)
		}
	}
	previous := s.Metrics
	s.Metrics = telemetry.New("worker", io.Discard)
	defer func() { s.Metrics = previous }()
	s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{}, context.DeadlineExceeded
	}, nil)
	state(retry.ID, "queued/direct")
	if j, err = s.NextIncident(ctx); err != nil || j != nil {
		t.Fatal("retry ignored backoff", err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE connector_events SET retry_at=now() WHERE remote_id=$1", retry.ID); err != nil {
		t.Fatal(err)
	}
	if j, err = s.NextIncident(ctx); err != nil || j == nil {
		t.Fatal("lost retry", err)
	}
	s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: `{"decision":"silent"}`}, nil
	}, nil)
	state(retry.ID, "silent/direct")
	out := httptest.NewRecorder()
	s.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	for _, result := range []string{"retry", "ok"} {
		if !strings.Contains(out.Body.String(), "waddleby_operations_total{operation=\"event\",outcome=\""+result+"\"} 1\n") {
			t.Errorf("expected one %s incident assessment", result)
		}
	}
}
