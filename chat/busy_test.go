package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

func TestWhileBusy(t *testing.T) {
	for _, tc := range []struct {
		busy         string
		late, asking bool
		want         string
	}{
		{"", false, false, "queue"}, {"queue", false, false, "queue"}, {"now", false, false, "queue"},
		{"interrupt", false, false, "interrupt"}, {"interrupt", false, true, "interrupt"}, {"interrupt", true, false, "queue"},
		{"note", false, false, "note"}, {"note", true, false, "note"}, {"note", false, true, "queue"},
	} {
		if got := (decision{Decision: "notify", Busy: tc.busy}).whileBusy(tc.late, tc.asking); got != tc.want {
			t.Errorf("%+v became %q", tc, got)
		}
	}
}

// Updates reach a conversation while the owner waits for a reply. Follow each
// kind to the message, the push and the running turn.
func TestBusyUpdatesDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE chat_automation SET paused=false,initiative='Balanced'",
		`UPDATE attention_settings SET areas='{"work":{"mode":"anytime"},"personal":{"mode":"anytime"}}'`,
		"INSERT INTO push_devices(id,token,quiet,zone) VALUES(gen_random_uuid(),repeat('ab',32),false,'UTC')",
	} {
		if _, err := db.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	policy, err := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, policy, nil)
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	configure := func(mode string) {
		t.Helper()
		if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Timing: "off", Busy: mode}); err != nil {
			t.Fatal(err)
		}
	}
	account := connector.Account{ID: "linear", User: "fixture", Resources: []connector.Resource{}}
	assess := func(d decision) string {
		t.Helper()
		r := connector.Resource{ID: "WORK-" + newID()[:8], State: "Ticket changed", Version: "1"}
		account.Resources = append(account.Resources, r)
		f.publish(account)
		f.ingest(account, r)
		j := f.take(turn.Route)
		s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, d), nil
		}, nil)
		return j.id
	}
	check := func(id, state, reason, action string, pushed bool) {
		t.Helper()
		f.assertState(id, state, reason)
		var got string
		var alerted bool
		if err := db.QueryRow(ctx, "SELECT busy_action,EXISTS(SELECT FROM chat_push WHERE message_id=e.message_id) FROM connector_events e WHERE id=$1", id).Scan(&got, &alerted); err != nil || got != action || alerted != pushed {
			t.Fatalf("action %q, push %v, want %q and %v: %v", got, alerted, action, pushed, err)
		}
	}
	// What a model reads next to the owner's message in the running turn.
	heard := func(j *Job, text string) bool {
		t.Helper()
		before := j.history
		defer func() { j.history = before; j.accepted = nil }()
		s.prepare(ctx, j)
		return strings.Contains(j.history[len(j.history)-1].Body, text)
	}
	notify := func(busy, text string) decision { return decision{Decision: "notify", Busy: busy, Summary: text} }

	// Nobody is waiting, so the field has no effect.
	configure("adaptive")
	check(assess(notify("note", "An idle update.")), "delivered", "timely", "", true)

	question := f.send("", "Which platform does my train leave from?")
	configure("observe")
	check(assess(notify("interrupt", "Observed only.")), "deferred", "conversation_busy", "interrupt", false)
	configure("off")
	check(assess(notify("interrupt", "Not recorded.")), "deferred", "conversation_busy", "", false)
	configure("adaptive")
	check(assess(notify("", "An ordinary update.")), "deferred", "conversation_busy", "queue", false)
	check(assess(notify("note", "A quiet note.")), "delivered", "noted", "note", false)
	if heard(question, "A quiet note.") {
		t.Fatal("a note reached the running turn")
	}
	late := notify("interrupt", "A late report.")
	late.Historical = true
	check(assess(late), "deferred", "conversation_busy", "queue", false)
	moved := assess(notify("interrupt", "The train now leaves from platform 9."))
	check(moved, "delivered", "interrupted", "interrupt", true)
	if !heard(question, "platform 9") {
		t.Fatal("the running turn answers from the old platform")
	}
	for _, m := range f.history(main) {
		if strings.Contains(m.Body, "platform 9") && m.FromMainChat {
			t.Fatal("an interruption is labeled as forwarded")
		}
	}
	// The turn still commits once it has taken the update in.
	s.prepare(ctx, question)
	f.complete(question, "Platform 9.")

	// The next turn sees both in the conversation.
	next := f.send("", "Thanks")
	var text strings.Builder
	for _, line := range next.history {
		text.WriteString(line.Body)
	}
	if !strings.Contains(text.String(), "A quiet note.") || !strings.Contains(text.String(), "platform 9") {
		t.Fatal("the next turn misses an update")
	}
	f.complete(next, "You’re welcome.")

	if err := rateEvent(ctx, s, moved, "helpful"); err != nil {
		t.Fatal(err)
	}
	page, err := s.DecisionLab(ctx, 7, "")
	if err != nil || page.Lab.Busy == nil || *page.Lab.Busy != (BusyTrial{Queue: 2, Note: 1, Interrupt: 2, InterruptRight: 1}) {
		t.Fatal("trial not reported", page.Lab, err)
	}
}

// The same votes with different limits. Everything below the limit goes to the
// agent, and the lab shows what each limit would have dropped.
func TestScreeningScoresDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	policy, err := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false"); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, policy, nil)
	scores := map[string]*float64{"sure": new(0.99), "likely": new(0.85), "unsure": new(0.55), "unscored": nil}
	screen := func(mode string, limit float64, names ...string) {
		t.Helper()
		err := s.ConfigureTriage(TriageConfig{Mode: mode, Window: time.Second, SelfHosted: true, Confidence: limit, Decide: func(_ context.Context, b triage.Batch) (triage.Result, error) {
			r := triage.Result{Answers: map[string]triage.Answer{}}
			for i, item := range b.Items {
				r.Answers[triage.Name(i)] = triage.Answer{Choice: "ignore", Confidence: scores[item.Resource]}
			}
			return r, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		a := connector.Account{ID: "scores", User: mode}
		e := connector.Event{ID: newID(), Text: "sample"}
		for _, name := range names {
			a.Resources = append(a.Resources, connector.Resource{ID: name, State: "on", Version: "1"})
			e.Items = append(e.Items, connector.Observation{ID: newID(), Resource: name, Version: "1", At: now, Text: "changed"})
		}
		if _, err := s.Exchange(ctx, connector.Call{Account: a}); err != nil {
			t.Fatal(err)
		}
		if err := s.Ingest(ctx, a, e, now); err != nil {
			t.Fatal(err)
		}
		if err := s.screen(ctx, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	states := func(mode string) (dropped string) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT coalesce(string_agg(resource_id,',' ORDER BY resource_id) FILTER(WHERE state='silent'),'')
 FROM connector_events WHERE connector='scores' AND account=$1`, mode).Scan(&dropped); err != nil {
			t.Fatal(err)
		}
		return dropped
	}
	screen("filter", 0.8, "sure", "likely", "unsure", "unscored")
	if got := states("filter"); got != "likely,sure,unscored" {
		t.Fatal("wrong events dropped at 0.8:", got)
	}
	screen("shadow", 0, "sure", "likely", "unsure")
	if got := states("shadow"); got != "" {
		t.Fatal("shadow mode dropped", got)
	}
	var recorded, marked int
	if err := db.QueryRow(ctx, `SELECT count(triage_confidence),count(*) FILTER(WHERE shadow_skip) FROM connector_events WHERE connector='scores' AND account='shadow' AND triage_vote='ignore' AND triage='shadow'`).Scan(&recorded, &marked); err != nil || recorded != 3 || marked != 1 {
		t.Fatal("scores not kept", recorded, marked, err)
	}
	// Settle what is left as the agent would. The unsure one was useful.
	if _, err := db.Exec(ctx, `UPDATE connector_events SET started_at=now(),finished_at=now(),state=CASE WHEN resource_id='unsure' THEN 'delivered' ELSE 'silent' END,reason='no_update' WHERE connector='scores' AND state='queued'`); err != nil {
		t.Fatal(err)
	}
	page, err := s.DecisionLab(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[float64]LimitTrial{}
	for _, l := range page.Lab.Limits {
		got[l.Confidence] = l
	}
	for limit, want := range map[float64]LimitTrial{0.5: {0.5, 6, 2, 2}, 0.8: {0.8, 4, 0, 2}, 0.99: {0.99, 2, 0, 1}} {
		if got[limit] != want {
			t.Errorf("limit %v: got %+v, want %+v", limit, got[limit], want)
		}
	}
	for _, limit := range []float64{-0.1, 1.1} {
		if s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Confidence: limit}) == nil {
			t.Error("accepted limit", limit)
		}
	}
}
