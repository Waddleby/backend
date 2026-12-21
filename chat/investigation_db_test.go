package chat

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Use the same worker, clock lock, inventory, lease and result recovery as a
// live connector. Only provider responses and model decisions are scripted.
type investigationFixture struct {
	workspaceFixture
}

func (f investigationFixture) publish(a connector.Account) {
	f.t.Helper()
	result, err := f.store.Exchange(f.ctx, connector.Call{Account: a, Read: &connector.Read{At: time.Now().UTC(), Status: "history"}})
	if err != nil || result.Write != nil {
		f.t.Fatal("publish observation", err, result.Write)
	}
}

func (f investigationFixture) ingest(a connector.Account, r connector.Resource) {
	f.t.Helper()
	now := time.Now().UTC()
	event := connector.Event{ID: newID(), Text: r.State, Items: []connector.Observation{{ID: newID(), Resource: r.ID, Version: r.Version, Text: r.State, At: now}}}
	if err := f.store.Ingest(f.ctx, a, event, now); err != nil {
		f.t.Fatal("intake", err)
	}
	if err := f.store.screen(f.ctx, now.Add(time.Minute)); err != nil {
		f.t.Fatal("screen", err)
	}
}

func (f investigationFixture) take(stage turn.ConnectorStage) *Job {
	f.t.Helper()
	return f.batch(stage, 1)
}
func (f investigationFixture) batch(stage turn.ConnectorStage, count int) *Job {
	f.t.Helper()
	var j *Job
	err := f.store.connectorChange(f.ctx, func(tx pgx.Tx) (bool, error) {
		var err error
		j, err = f.store.claimEvent(f.ctx, tx, f.store.schedule, f.store.schedule.now(), stage == "")
		return j != nil, err
	})
	if err != nil || j == nil || j.stage != stage || len(j.events) != count || j.UseFastModel() != (stage == turn.Route) {
		f.t.Fatal("no matching batch", stage, count, err)
	}
	return j
}

func answerFor(t *testing.T, id string, d decision) turn.Answer {
	t.Helper()
	d.ID = id
	raw, err := json.Marshal(map[string][]decision{"decisions": {d}})
	if err != nil {
		t.Fatal(err)
	}
	return turn.Answer{Final: string(raw), Metrics: turn.Metrics{Tokens: 51}}
}

func (f investigationFixture) route(a connector.Account, r connector.Resource) *Job {
	f.t.Helper()
	f.ingest(a, r)
	j := f.take(turn.Route)
	f.store.Process(f.ctx, j, "fast", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Lookup != nil || r.Tools || !r.Connector || r.Stage != turn.Route || strings.Contains(r.History[len(r.History)-1].Body, `"related"`) {
			f.t.Fatal("not independent routing")
		}
		return answerFor(f.t, j.id, decision{Decision: "investigate"}), nil
	}, nil)
	next := f.take(turn.Investigate)
	if j.id != next.id {
		f.t.Fatal("wrong job escalated")
	}
	return next
}

func (f investigationFixture) compare(j *Job, source, query string, d decision, restart bool) {
	f.t.Helper()
	runner := func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Stage != turn.Investigate || r.Lookup == nil || !r.Connector || r.Tools || r.Interactive || r.Research || r.Difficult {
			f.t.Fatal("wrong investigation scope")
		}
		page, err := r.Lookup(turn.SnapshotQuery{Source: source, Query: query})
		if err != nil || len(page.Entities) != 1 || page.Entities[0].Citation == "" || page.Entities[0].Writable || len(page.Entities[0].Actions) > 0 {
			f.t.Fatal("lookup", source, query, page, err)
		}
		d.Citations = []string{page.Entities[0].Citation}
		if d.Draft != nil && d.Draft.Target == "citation" {
			d.Draft.Target = d.Citations[0]
		}
		return answerFor(f.t, j.id, d), nil
	}
	if restart {
		res, err := f.store.track(j, runner)(f.ctx, turn.Request{Connector: true, Stage: turn.Investigate, History: j.history}, nil, nil)
		if err != nil {
			f.t.Fatal(err)
		}
		recoverTracked(f.t, f.ctx, f.store, j, res, "committed")
	} else {
		f.store.Process(f.ctx, j, "deep", runner, nil)
	}
}

func (f investigationFixture) assertState(id, want, why string) {
	f.t.Helper()
	var state, reason string
	err := f.store.db.QueryRow(f.ctx, "SELECT state,coalesce(reason,'') FROM connector_events WHERE id=$1", id).Scan(&state, &reason)
	if err != nil || state != want || why != "" && reason != why {
		f.t.Fatalf("event = %s %s, want %s %s (%v)", state, reason, want, why, err)
	}
}

func checkInvestigations(t *testing.T, ctx context.Context, parent *Store, main string) {
	policy, err := NewSchedulePolicy("UTC", "00:00-00:00", 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	policy.DailyUpdates = 1000
	s := NewStore(parent.db, policy, nil)
	if err = s.ConfigureBookings("shadow"); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE connector_events SET state='silent',body='',finished_at=now(),reason='test_reset' WHERE state='queued'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"calendar triggered", "thread changed", "morning review", "quiet cancellation"} {
		t.Run(tc, func(t *testing.T) {
			f := investigationFixture{workspaceFixture{t, ctx, s, main}}
			quiet := strings.HasPrefix(tc, "morning") || strings.HasPrefix(tc, "quiet")
			if quiet {
				defer func() { s.schedule = policy }()
				if tc == "quiet cancellation" {
					now := time.Now().UTC()
					minute := now.Hour()*60 + now.Minute()
					s.schedule.start, s.schedule.end = (minute+1430)%1440, (minute+10)%1440
				} else {
					s.schedule.DailyUpdates = 0
				}
			}
			a := connector.Account{ID: "google", User: strings.ReplaceAll(tc, " ", "-") + "@example.org", Operations: []string{"create_email"}}
			mail := connector.Resource{ID: "mail:m", State: "hall@example.org · Reservation for studio on 3 March", Version: "abc", Thread: "thread1"}
			cal := connector.Resource{ID: "calendar:c", State: "Photography studio • 4 March", Version: "def"}
			cancel := connector.Resource{ID: "mail:c", State: "hall@example.org · Cancelled", Version: "rev2", Thread: "thread1"}
			ref := tc == "calendar triggered"
			if ref {
				mail.Booking = &connector.BookingFact{Reference: "ABC-123", Day: "2027-03-03", Sender: "hall@example.org"}
				cal.Booking = &connector.BookingFact{Reference: "ABC-123", Day: "2027-03-04"}
				cancel.Booking = &connector.BookingFact{Reference: "ABC-123", Withdrawn: true}
				cancel.Thread = "anotherThread"
			}
			a.Resources = []connector.Resource{mail, cal}
			f.publish(a)
			origin, other, target := mail, cal, "origin"
			if ref {
				origin, other, target = cal, mail, "citation"
			}
			j := f.route(a, origin)
			d := decision{Decision: "notify", Summary: "Studio date differs, 3 or 4 March?", Finding: "conflict", Draft: &suggestedDraft{Kind: "reply", Target: target, Subject: "Our studio date", Body: "Could we confirm the fourth?"}}
			f.compare(j, "google", other.ID, d, ref)
			if quiet {
				want := "update_limit"
				if tc == "quiet cancellation" {
					want = "quiet_hours"
				}
				f.assertState(j.id, "deferred", want)
				var pending bool
				if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM connector_writes WHERE binding->>'investigation'=$1)`, j.id).Scan(&pending); err != nil || pending {
					t.Fatal("premature review", err)
				}
				if tc == "quiet cancellation" {
					a.Resources = append(a.Resources, cancel)
					f.publish(a)
				}
				if err := s.morningBrief(ctx, time.Now().Add(25*time.Hour)); err != nil {
					t.Fatal(err)
				}
				if tc == "quiet cancellation" {
					f.assertState(j.id, "silent", "superseded")
					return
				}
			}
			f.assertState(j.id, "delivered", "")
			var id, digest, account, destination string
			var count int
			err := s.db.QueryRow(ctx, `SELECT w.request_id::text,w.digest,w.account,r.proposal->>'destination',jsonb_array_length(w.binding->'evidence') FROM connector_writes w JOIN chat_requests r ON r.id=w.request_id WHERE w.state='pending' AND w.binding->>'investigation'=$1`, j.id).Scan(&id, &digest, &account, &destination, &count)
			if err != nil || count != 2 || account != a.User || destination != "hall@example.org" || len(digest) != 64 {
				t.Fatal("missing bound draft", err, count, account, destination)
			}
			if ref {
				f.checkProjection(id, j.id)
				duplicate := f.route(a, other)
				f.compare(duplicate, "google", origin.ID, decision{Decision: "notify", Summary: "Same difference", Finding: "conflict"}, false)
				f.assertState(duplicate.id, "silent", "duplicate_finding")
			}
			poll := func() connector.Result {
				r, err := s.Exchange(ctx, connector.Call{Account: a, Heartbeat: true})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			if poll().Write != nil {
				t.Fatal("executed without confirmation")
			}
			f.do(WorkChange{Action: "confirm_write", Target: id, Digest: digest}, nil)
			if p := poll(); p.Write != nil || !p.Refresh {
				t.Fatal("no refresh")
			}
			if tc == "morning review" {
				f.publish(a)
				p := poll()
				if p.Write == nil || !p.Write.Authorized(a.ID, a.User, time.Now()) || p.Write.Binding.Investigation != j.id || p.Write.Binding.Thread != mail.Thread || poll().Write != nil {
					t.Fatal("draft was not single-use")
				}
				return
			}
			a.Resources = append(a.Resources, cancel)
			f.publish(a)
			var status string
			if err := s.db.QueryRow(ctx, "SELECT state FROM connector_writes WHERE request_id=$1", id).Scan(&status); err != nil || status != "expired" || poll().Write != nil {
				t.Fatal("new cancellation left approval valid", status, err)
			}
		})
	}
	t.Run("forward and retain", func(t *testing.T) { investigationFixture{workspaceFixture{t, ctx, s, main}}.checkRoute() })
	t.Run("history permissions", func(t *testing.T) { investigationFixture{workspaceFixture{t, ctx, s, main}}.checkHistory() })
	t.Run("mute during investigation", func(t *testing.T) { investigationFixture{workspaceFixture{t, ctx, s, main}}.checkMutedEvidence() })
	t.Run("mixed batch", func(t *testing.T) { investigationFixture{workspaceFixture{t, ctx, s, main}}.checkMixedBatch() })
	t.Run("expired batch", func(t *testing.T) {
		f := investigationFixture{workspaceFixture{t, ctx, s, main}}
		a := connector.Account{ID: "notion", User: "expired-release", Resources: []connector.Resource{
			{ID: "milestone", State: "Launch delayed", Version: "v1"},
			{ID: "overview", State: "Schedule updated", Version: "v1"},
		}}
		f.publish(a)
		for _, r := range a.Resources {
			f.ingest(a, r)
		}
		j := f.batch(turn.Route, 2)
		if _, err := s.db.Exec(ctx, "UPDATE connector_events SET started_at=now()-interval '4 minutes' WHERE batch_id=$1", j.id); err != nil {
			t.Fatal(err)
		}
		worker := NewStore(s.db, policy, nil)
		worker.Metrics = telemetry.New("worker", io.Discard)
		for range 2 {
			if err := worker.expireConnectors(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for _, item := range j.events {
			f.assertState(item.ID, "failed", "lease_expired")
		}
		out := httptest.NewRecorder()
		worker.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
		if !strings.Contains(out.Body.String(), `waddleby_operations_total{operation="event",outcome="failed"} 1`+"\n") {
			t.Error("expected one failure for both rows")
		}
	})
	t.Run("stale lookup after restart", func(t *testing.T) { investigationFixture{workspaceFixture{t, ctx, s, main}}.checkStaleRead() })
	t.Run("changes during a read", func(t *testing.T) { investigationFixture{workspaceFixture{t, ctx, s, main}}.checkCancellation() })
	t.Run("work dependency", func(t *testing.T) {
		f := investigationFixture{workspaceFixture{t, ctx, s, main}}
		issue := connector.Resource{ID: "OPS-403", Version: "A", State: "Upgrade catalog is open", Writable: true}
		pr := connector.Resource{ID: "acme/catalog#8", Version: "B", State: "pull request merged · New catalog"}
		linear := connector.Account{ID: "linear", User: "team", Operations: []string{"create_comment"}, Resources: []connector.Resource{issue}}
		github := connector.Account{ID: "github", User: "user", Resources: []connector.Resource{pr}}
		f.publish(linear)
		f.publish(github)
		j := f.route(github, pr)
		f.compare(j, "linear", "catalog", decision{Decision: "notify", Summary: "Related fix merged, issue open", Finding: "opportunity", Draft: &suggestedDraft{Target: "citation", Kind: "comment", Body: "Does the catalog change cover this?"}}, false)
		f.assertState(j.id, "delivered", "timely")
		var status string
		const query = `SELECT w.state FROM connector_writes w JOIN chat_requests r ON r.id=w.request_id WHERE w.binding->>'investigation'=$1 AND r.proposal->>'destination'='OPS-403'`
		if err := s.db.QueryRow(ctx, query, j.id).Scan(&status); err != nil || status != "pending" {
			t.Fatal("missing issue review", status, err)
		}
		github.Resources[0].Version = "updated"
		f.publish(github)
		if err := s.db.QueryRow(ctx, query, j.id).Scan(&status); err != nil || status != "expired" {
			t.Fatal("changed evidence still valid", status, err)
		}
	})
}

func (f investigationFixture) checkProjection(id, event string) {
	t := f.t
	t.Helper()
	var found bool
	for _, r := range f.snapshot().Requests {
		if r.ID == id {
			found = strings.Contains(r.Evidence, "Gmail · hall@") && strings.Contains(r.Evidence, "Calendar · Photography")
		}
	}
	if !found {
		t.Fatal("missing evidence on approval")
	}
	p, err := f.store.Activity(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Activity
	if a.Investigations.Attempts < 1 || a.Investigations.Tokens < 51 || a.Routing.Attempts < 1 || a.Findings < 1 || a.Comparison == nil || a.Comparison.Both != 1 {
		t.Fatal("missing run stats", a.Investigations, a.Comparison)
	}
	raw, _ := json.Marshal(a)
	if strings.Contains(string(raw), "hall@") || strings.Contains(string(raw), "thread1") || strings.Contains(string(raw), "ABC-123") || strings.Contains(string(raw), "Studio date differs") {
		t.Fatal("private context in Activity")
	}
	for _, v := range a.Items {
		if v.ID != event {
			continue
		}
		d := v.Details
		if d == nil || d.Finding != "conflict" || d.Stage != turn.Investigate || d.EvidenceCount != 2 || d.Revision != 1 || strings.Join(d.EvidenceSources, ",") != "google" {
			t.Fatal("finding details", d)
		}
		return
	}
	t.Fatal("event absent")
}

func (f investigationFixture) checkRoute() {
	t, s, ctx := f.t, f.store, f.ctx
	topic := newID()
	f.do(WorkChange{CommandID: topic, Action: "create_topic", Title: "Catalog monitoring"}, nil)
	original := f.send(topic, "Check my catalog")
	r := connector.Resource{ID: "T-439", State: "New catalog available", Version: "v1"}
	a := connector.Account{ID: "linear", User: "team-separate", Resources: []connector.Resource{r}}
	f.publish(a)
	f.ingest(a, r)
	j := f.take(turn.Route)
	s.Process(ctx, j, "route", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, j.id, decision{Decision: "remember"}), nil
	}, nil)
	f.assertState(j.id, "silent", "triage_context")
	a.Resources[0].Version = "v2"
	a.Resources[0].State = "New catalog updated"
	f.publish(a)
	f.ingest(a, a.Resources[0])
	j = f.take(turn.Route)
	if j.events[0].Previous != "New catalog available" || j.targets[topic] == 0 {
		t.Fatal("missing scoped context or destination", j.events[0].Previous, j.targets[topic])
	}
	s.Process(ctx, j, "route", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, j.id, decision{Decision: "forward", Topic: topic, Summary: "Catalog details changed"}), nil
	}, nil)
	f.assertState(j.id, "delivered", "forwarded")
	var notice bool
	if err := s.db.QueryRow(ctx, `SELECT notice_at IS NOT NULL OR EXISTS(SELECT FROM chat_push WHERE message_id=e.message_id) FROM connector_events e WHERE id=$1`, j.id).Scan(&notice); err != nil || notice {
		t.Fatal("forward created notice", err)
	}
	s.prepare(ctx, original)
	text := original.history[len(original.history)-1].Body
	if !strings.Contains(text, "Forwarded topic data") || !strings.Contains(text, "Catalog details changed") {
		t.Fatal("forward didn't steer running topic")
	}
	f.complete(original, "Updated")
}

func (f investigationFixture) checkHistory() {
	t, s, ctx := f.t, f.store, f.ctx
	const marker = "Verde-concert-hall"
	f.complete(f.send("", marker+" on the fifth"), "OK")
	h := connector.Resource{ID: "event", State: "Venue opening", Version: "v1"}
	a := connector.Account{ID: "notion", User: "photographer", Resources: []connector.Resource{h}}
	f.publish(a)
	q := turn.SnapshotQuery{Source: "history", Query: marker}
	j := f.route(a, h)
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if _, err := r.Lookup(q); err == nil {
			t.Fatal("history offered by default")
		}
		return answerFor(t, j.id, decision{Decision: "silent"}), nil
	}, nil)
	s.triage.Investigations = "history"
	defer func() { s.triage.Investigations = "sources" }()
	note := newID()
	change := func(action, body string) {
		m, err := readMemory(ctx, s.db, f.chat)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(MemoryChange{Action: action, ID: note, Body: body, ChatID: f.chat, Version: m.Version})
		if _, err = s.ChangeMemory(ctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	change("add", "My personal test note")
	a.Resources[0].Version = "v2"
	f.publish(a)
	j = f.route(a, a.Resources[0])
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		p, err := r.Lookup(q)
		if err != nil || len(p.Entities) != 1 || p.Entities[0].ID != "earlier owner message" {
			t.Fatal("history lookup", p, err)
		}
		change("forget", "")
		if _, err = r.Lookup(q); err == nil {
			t.Fatal("read after forget")
		}
		return answerFor(t, j.id, decision{Decision: "notify", Summary: "Superseded", Finding: "opportunity", Citations: []string{p.Entities[0].Citation}}), nil
	}, nil)
	f.assertState(j.id, "queued", "")
	j = f.take(turn.Investigate)
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if p, _ := r.Lookup(q); len(p.Entities) > 0 {
			t.Fatal("forgotten conversation returned")
		}
		return answerFor(t, j.id, decision{Decision: "silent"}), nil
	}, nil)
	f.assertState(j.id, "silent", "no_update")
}

func (f investigationFixture) checkMutedEvidence() {
	t, s, ctx := f.t, f.store, f.ctx
	issue := connector.Resource{ID: "REL-108", Version: "v1", State: "Release schedule", Writable: true}
	a := connector.Account{ID: "linear", User: "releases", Operations: []string{"create_comment"}, Resources: []connector.Resource{
		issue, {ID: "REL-109", Version: "v1", State: "Release private", Excluded: true},
	}}
	b := connector.Account{ID: "notion", User: "publishing", Resources: []connector.Resource{
		{ID: "plan", Version: "v1", State: "Release postponed"},
		{ID: "blog", Version: "v1", State: "Release post revised"},
		{ID: "copy", Version: "v1", State: "Release announcement"},
	}}
	f.publish(a)
	f.publish(b)
	f.ingest(a, issue)
	initial := f.take(turn.Route)
	s.Process(ctx, initial, "fast", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, initial.id, decision{Decision: "silent"}), nil
	}, nil)
	f.assertState(initial.id, "silent", "no_update")
	first := f.route(b, b.Resources[0])
	f.compare(first, "linear", "Release", decision{Decision: "notify", Summary: "Check release plan", Finding: "update", Draft: &suggestedDraft{Target: "citation", Kind: "comment", Body: "Is our schedule still accurate?"}}, false)
	f.assertState(first.id, "delivered", "timely")
	check := func(want string) {
		t.Helper()
		var status string
		err := s.db.QueryRow(ctx, `SELECT state FROM connector_writes WHERE binding->>'investigation'=$1`, first.id).Scan(&status)
		if err != nil || status != want {
			t.Fatalf("earlier review = %q, want %q (%v)", status, want, err)
		}
	}
	check("pending")
	afterHours := f.route(b, b.Resources[2])
	f.compare(afterHours, "linear", "Release", decision{Decision: "background", Summary: "The announcement may be out of date", Finding: "conflict"}, false)
	f.assertState(afterHours.id, "deferred", "background")
	j := f.route(b, b.Resources[1])
	s.Process(ctx, j, "deep", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		q := turn.SnapshotQuery{Source: "linear", Query: "Release"}
		page, err := r.Lookup(q)
		if err != nil || len(page.Entities) != 1 || page.Entities[0].ID != issue.ID {
			t.Fatal("excluded or missing evidence", err)
		}
		f.do(WorkChange{Action: "notification_feedback", Target: initial.id, Status: "mute"}, nil)
		if page, err := r.Lookup(q); err == nil || len(page.Entities) != 0 {
			t.Fatal("stale read after mute")
		}
		return answerFor(t, j.id, decision{Decision: "notify", Summary: "Release changed", Finding: "update", Citations: []string{page.Entities[0].Citation}}), nil
	}, nil)
	f.assertState(j.id, "silent", "superseded")
	check("expired")
	f.do(WorkChange{Action: "notification_feedback", Target: initial.id, Status: "reset"}, nil)
	check("expired")
	f.assertState(afterHours.id, "silent", "muted")
	var withdrawn bool
	if err := s.db.QueryRow(ctx, `SELECT outcome='withdrawn' AND NOT EXISTS(SELECT FROM brief_items WHERE source_id=$1)
	  FROM notice_decisions WHERE source_id=$1`, afterHours.id).Scan(&withdrawn); err != nil || !withdrawn {
		t.Fatal("muted item not withdrawn from brief", err)
	}
}

func (f investigationFixture) checkMixedBatch() {
	t, s, ctx := f.t, f.store, f.ctx
	a := connector.Account{ID: "notion", User: "release-plans", Resources: []connector.Resource{
		{ID: "milestone", State: "Launch moved up", Version: "v1"},
		{ID: "overview", State: "Logo updated", Version: "v1"},
	}}
	f.publish(a)
	for _, r := range a.Resources {
		f.ingest(a, r)
	}
	j := f.batch(turn.Route, 2)
	first, second := j.events[0], j.events[1]
	if first.Resource != "milestone" {
		first, second = second, first
	}
	s.Process(ctx, j, "fast", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		body, err := json.Marshal(map[string][]decision{"decisions": {
			{ID: first.ID, Decision: "investigate"},
			{ID: second.ID, Decision: "silent"},
		}})
		return turn.Answer{Final: string(body)}, err
	}, nil)
	f.assertState(first.ID, "queued", "investigate")
	f.assertState(second.ID, "silent", "no_update")
	next := f.take(turn.Investigate)
	if next.id != first.ID || strings.Contains(next.history[len(next.history)-1].Body, "Logo updated") {
		t.Fatal("wrong records in investigation")
	}
	s.Process(ctx, next, "deep", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, next.id, decision{Decision: "silent"}), nil
	}, nil)
	f.assertState(first.ID, "silent", "no_update")
}

func (f investigationFixture) checkStaleRead() {
	t, s, ctx := f.t, f.store, f.ctx
	page := connector.Resource{ID: "travel", State: "Trip changed", Version: "v1"}
	a := connector.Account{ID: "notion", User: "trip-owner", Resources: []connector.Resource{page}}
	issue := connector.Account{ID: "linear", User: "office", Resources: []connector.Resource{{ID: "TRA-12", State: "Travel request", Version: "v1"}}}
	f.publish(a)
	f.publish(issue)
	j := f.route(a, page)
	run := s.track(j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		p, err := r.Lookup(turn.SnapshotQuery{Source: "linear", Query: "Travel"})
		if err != nil || len(p.Entities) != 1 {
			t.Fatal("travel read", err)
		}
		return answerFor(t, j.id, decision{Decision: "notify", Summary: "Potential travel issue", Finding: "conflict", Citations: []string{p.Entities[0].Citation}}), nil
	})
	result, err := run(ctx, turn.Request{Connector: true, Stage: turn.Investigate, History: j.history}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	issue.Resources[0].Version = "v2"
	f.publish(issue)
	// Two workers snapshot the pending attempt. Only the first may settle it.
	restarted := NewStore(s.db, s.schedule, nil)
	restarted.triage, restarted.bookings = s.triage, s.bookings
	restarted.Metrics = telemetry.New("worker", io.Discard)
	lookup := func(_ context.Context, id string, tools bool) (turn.Answer, bool, error) {
		if id != j.attempt || tools {
			t.Fatal("unexpected recovery lookup")
		}
		return result, true, nil
	}
	first, err := restarted.Recovery(ctx, lookup)
	if err != nil {
		t.Fatal(err)
	}
	second, err := restarted.Recovery(ctx, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if err = first(); err != nil {
		t.Fatal(err)
	}
	if err = second(); err != nil {
		t.Fatal(err)
	}
	// The original worker can return after the restart has settled its batch.
	restarted.processEvent(ctx, j, "fixture", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return result, nil
	})
	f.assertState(j.id, "failed", "recovery_stale")
	var disposition string
	if err = s.db.QueryRow(ctx, "SELECT disposition FROM inference_attempts WHERE id=$1", j.attempt).Scan(&disposition); err != nil || disposition != "discarded" {
		t.Fatal(disposition, err)
	}
	out := httptest.NewRecorder()
	restarted.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	if strings.Contains(out.Body.String(), "operation=\"event\",outcome=\"superseded\"} 1\n") {
		t.Error("late worker counted an already recovered batch")
	}
	for _, want := range []string{"operation=\"event\",outcome=\"failed\"", "operation=\"recovery\",outcome=\"recovered\""} {
		if !strings.Contains(out.Body.String(), "waddleby_operations_total{"+want+"} 1\n") {
			t.Errorf("expected exactly one %s", want)
		}
	}
}

func (f investigationFixture) checkCancellation() {
	t, s, ctx := f.t, f.store, f.ctx
	mail := connector.Resource{ID: "mail:m", State: "hall@example.org · 3 March", Version: "v1", Booking: &connector.BookingFact{Reference: "LOFT456", Day: "2027-03-03", Sender: "hall@example.org"}}
	cal := connector.Resource{ID: "calendar:c", State: "Studio session on 4 March", Version: "v1", Booking: &connector.BookingFact{Reference: "LOFT456", Day: "2027-03-04"}}
	a := connector.Account{ID: "google", User: "artist@example.org", Resources: []connector.Resource{mail, cal}}
	f.publish(a)
	j := f.route(a, mail)
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		p, err := r.Lookup(turn.SnapshotQuery{Source: "google", Query: "studio"})
		if err != nil || len(p.Entities) != 1 {
			t.Fatal("missing calendar", err)
		}
		a.Resources = append(a.Resources, connector.Resource{ID: "mail:later", Version: "v2", State: "Booking withdrawn", Booking: &connector.BookingFact{Reference: "LOFT456", Withdrawn: true}})
		f.publish(a)
		return answerFor(t, j.id, decision{Decision: "notify", Summary: "Stale", Finding: "conflict", Citations: []string{p.Entities[0].Citation}}), nil
	}, nil)
	f.assertState(j.id, "silent", "superseded")
}
