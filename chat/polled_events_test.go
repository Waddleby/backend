package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

// Gateway accounts are read on a schedule and never send a heartbeat. Follow
// real polled observations through screening, routing, evidence and delivery.
func TestPolledEventsDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	now := time.Now().UTC().Truncate(time.Second)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, DailyUpdates: 8, connectorLimit: 8}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: 2 * time.Minute, Decide: func(context.Context, triage.Batch) (triage.Result, error) {
		return triage.Result{}, ErrWorkInvalid
	}}); err != nil {
		t.Fatal(err)
	}

	const google, rail = "google_0123456789abcdef", "sbb_0123456789abcdef"
	mail := turn.ToolAccount{ID: google + ".gmail", Principal: "owner", Revision: "r1", Name: "Personal", Service: "gmail", Read: []string{"search_threads"}, Poll: true}
	calendar := turn.ToolAccount{ID: google + ".calendar", Principal: "owner", Revision: "r1", Name: "Personal", Service: "calendar", Read: []string{"list_events"}, Poll: true}
	train := turn.ToolAccount{ID: rail, Principal: "rail", Revision: "r1", Name: "SBB", Service: "sbb", Read: []string{turn.PollTool("sbb")}, Poll: true}
	sources := []turn.ToolAccount{mail, calendar, train}
	start := now.Add(20 * time.Hour).Truncate(time.Hour)
	messages, history := `[]`, 100
	s.Gateway = func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		switch {
		case q.Action == "list_mcp_tools":
			raw, err := json.Marshal(sources)
			return string(raw), err
		case q.Account == mail.ID:
			return fmt.Sprintf(`{"cursor":{"historyId":"%d"},"messages":%s}`, history, messages), nil
		case q.Account == calendar.ID:
			return fmt.Sprintf(`{"events":[{"id":"review","summary":"Zurich design review","start":{"dateTime":%q},"end":{"dateTime":%q}}]}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)), nil
		case q.Account == rail:
			return `{"source":"fixture","facts":[{"key":"journey:one","text":"IC 1 Bern → Zurich HB · platform 7 · arrives 10:28","signal":"normal"}]}`, nil
		}
		return "", ErrWorkInvalid
	}
	poll := func() {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Reach the end of the batching window. The inventory keeps the age that
	// it would have in a running installation.
	wait := func(d time.Duration) {
		t.Helper()
		seconds := d.Seconds()
		exec("UPDATE connector_accounts SET seen_at=seen_at-make_interval(secs=>$1),read_at=read_at-make_interval(secs=>$1)", seconds)
		exec("UPDATE connector_events SET received_at=received_at-make_interval(secs=>$1) WHERE state='queued'", seconds)
		exec("UPDATE mcp_polls SET next_check=next_check-make_interval(secs=>$1),last_success=last_success-make_interval(secs=>$1)", seconds)
		if err := s.screen(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	take := func(stage turn.ConnectorStage) *Job {
		t.Helper()
		var j *Job
		err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			var err error
			j, err = s.claimEvent(ctx, tx, s.schedule, now, false)
			return j != nil, err
		})
		if err != nil || j == nil || j.stage != stage || len(j.events) != 1 {
			t.Fatal("no matching batch", stage, j, err)
		}
		return j
	}
	decide := func(j *Job, d decision) {
		t.Helper()
		s.Process(ctx, j, "", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, d), nil
		}, nil)
	}
	expect := func(id, state, reason string) {
		t.Helper()
		var got, why string
		if err := db.QueryRow(ctx, "SELECT state,coalesce(reason,'') FROM connector_events WHERE id=$1", id).Scan(&got, &why); err != nil || got != state || why != reason {
			t.Fatalf("event is %s/%s, want %s/%s (%v)", got, why, state, reason, err)
		}
	}
	current := func(id string) string {
		t.Helper()
		var reason string
		if err := db.QueryRow(ctx, "SELECT reason FROM wake_status WHERE id=$1", id).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		return reason
	}
	poll()

	t.Run("useful mail survives batching", func(t *testing.T) {
		now = now.Add(6 * time.Minute)
		history++
		messages = `[{"id":"offer","thread":"t1","from":"jo@example.org","subject":"Contract expires tomorrow"}]`
		poll()
		wait(124 * time.Second)
		j := take(turn.Route)
		decide(j, decision{Decision: "notify", Summary: "The contract expires tomorrow."})
		expect(j.id, "delivered", "timely")
		// Mail is immutable. A later inbox check must not retract the notice.
		now = now.Add(6 * time.Minute)
		history++
		messages = `[]`
		poll()
		if why := current(j.id); why != "" {
			t.Fatal("delivered mail became", why)
		}
	})

	t.Run("a moved meeting is compared with the watched train", func(t *testing.T) {
		now = now.Add(20 * time.Minute)
		start = start.Add(-2 * time.Hour)
		poll()
		wait(124 * time.Second)
		j := take(turn.Route)
		if previous := j.events[0].Previous; !strings.Contains(previous, start.Add(2*time.Hour).Format(time.RFC3339)) {
			t.Fatal("router cannot see the earlier time", previous)
		}
		if body := j.history[len(j.history)-1].Body; !strings.Contains(body, `"sources":["`+google+`","`+rail+`"]`) {
			t.Fatal("router cannot see what an investigation could check", body)
		}
		decide(j, decision{Decision: "investigate"})
		j = take(turn.Investigate)
		if body := j.history[len(j.history)-1].Body; !strings.Contains(body, rail) || !strings.Contains(body, google) {
			t.Fatal("connected sources are not offered", body)
		}
		s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Lookup(turn.SnapshotQuery{Source: rail, Query: "Zurich"})
			if err != nil || len(page.Entities) != 1 || page.Entities[0].Citation == "" {
				t.Fatal("journey lookup", page, err)
			}
			if page, err = r.Lookup(turn.SnapshotQuery{Source: google, Query: "contract"}); err != nil || len(page.Entities) != 1 {
				t.Fatal("recent mail is not searchable after an empty check", page, err)
			}
			if page, err = r.Lookup(turn.SnapshotQuery{Source: rail, Query: "Zurich"}); err != nil {
				t.Fatal(err)
			}
			return answerFor(t, j.id, decision{Decision: "notify", Summary: "Your train arrives after the review starts.", Finding: "conflict", Citations: []string{page.Entities[0].Citation}}), nil
		}, nil)
		expect(j.id, "delivered", "timely")
		var retained string
		if err := db.QueryRow(ctx, "SELECT prior_state FROM connector_events WHERE id=$1", j.id).Scan(&retained); err != nil || retained != "" {
			t.Fatal("assessed event keeps its earlier state", retained, err)
		}
	})

	t.Run("a revision, an outage and withdrawn access still count", func(t *testing.T) {
		now = now.Add(20 * time.Minute)
		start = start.Add(-time.Hour)
		poll()
		wait(124 * time.Second)
		j := take(turn.Route)
		if why := current(j.id); why != "" {
			t.Fatal("fresh change is", why)
		}
		exec("UPDATE mcp_polls SET failures=3 WHERE route=$1", calendar.ID)
		if why := current(j.id); why != "unverified" {
			t.Fatal("failing source is", why)
		}
		exec("UPDATE mcp_polls SET failures=0,next_check=now()-interval '3 minutes' WHERE route=$1", calendar.ID)
		if why := current(j.id); why != "unverified" {
			t.Fatal("overdue source is", why)
		}
		exec("UPDATE mcp_polls SET next_check=now()+interval '3 minutes' WHERE route=$1", calendar.ID)
		start = start.Add(-time.Hour)
		now = now.Add(20 * time.Minute)
		poll()
		if why := current(j.id); why != "superseded" {
			t.Fatal("moved again but event is", why)
		}
		sources = []turn.ToolAccount{mail, train}
		poll()
		if why := current(j.id); why != "unverified" {
			t.Fatal("disabled calendar is", why)
		}
		decide(j, decision{Decision: "notify", Summary: "The review moved."})
		expect(j.id, "silent", "unverified")
	})
}
