package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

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
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Timing: "off"}); err != nil {
		t.Fatal(err)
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
	check(assess(notify("note", "An idle update.")), "delivered", "timely", "", true)

	question := f.send("", "Which platform does my train leave from?")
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
	if err != nil || page.Lab.Busy == nil || *page.Lab.Busy != (BusyTrial{Queue: 2, Note: 1, Interrupt: 1, InterruptRight: 1}) {
		t.Fatal("trial not reported", page.Lab, err)
	}
}
