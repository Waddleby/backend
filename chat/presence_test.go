package chat

import (
	"context"
	"testing"
	"time"

	"waddleby.local/waddleby/push"
)

// The phone rings for an answer only after the owner left the app, and never
// when they are back or the same turn already asked for an approval.
func TestAnswerAlertDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	s := NewStore(db, SchedulePolicy{zone: time.UTC}, nil)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO push_devices(id,token,quiet,zone) VALUES('5d5b1f0e-3c57-4c0e-9d7c-0f6d1c1b7a10',repeat('ab',32),false,'UTC')`)
	f := workspaceFixture{t, ctx, s, ""}
	front := func(on bool) {
		t.Helper()
		if err := s.Seen(ctx, on); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name          string
		before, after func(turn string)
		want          int
	}{
		{"an app that never says where it is", func(string) {}, func(string) {}, 0},
		{"still in front", func(string) { front(true) }, func(string) {}, 0},
		{"left", func(string) { front(false) }, func(string) {}, 1},
		{"back before the alert", func(string) { front(false) }, func(string) { front(true) }, 0},
		{"asked for an approval", func(string) { front(false) }, func(turn string) {
			exec("INSERT INTO push_attempts(notice_id,outcome) VALUES($1,'accepted')", turn)
		}, 0},
	} {
		j := f.send("", "What is new?")
		tc.before(j.id)
		if err := s.finish(ctx, j, "Nothing."); err != nil {
			t.Fatal(tc.name, err)
		}
		tc.after(j.id)
		exec("UPDATE chat_push SET due_at=now()")
		var sent []string
		if err := s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome {
			sent = append(sent, a.Kind)
			return push.Sent
		}); err != nil || len(sent) != tc.want || tc.want == 1 && sent[0] != "reply" {
			t.Fatal(tc.name, sent, err)
		}
	}
}
