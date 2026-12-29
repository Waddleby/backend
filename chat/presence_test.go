package chat

import (
	"context"
	"strings"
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
	// Whoever was seen before this question was not there when they asked.
	forget := func() { exec("UPDATE owner_seen SET until='-infinity'") }
	exec(`INSERT INTO push_devices(id,token,quiet,zone) VALUES('5d5b1f0e-3c57-4c0e-9d7c-0f6d1c1b7a10',repeat('ab',32),false,'UTC')`)
	f := workspaceFixture{t, ctx, s, ""}
	seen := func(string) {
		t.Helper()
		if err := s.Seen(ctx); err != nil {
			t.Fatal(err)
		}
	}
	nothing := func(string) {}
	for _, tc := range []struct {
		name          string
		before, after func(turn string)
		answer, want  string
	}{
		{"an app that never says where it is", nothing, nothing, "Nothing.", ""},
		{"left, or lost without a word", seen, nothing, "Nothing.", "reply"},
		{"still there, or back", seen, seen, "Nothing.", ""},
		{"asked for an approval", seen, func(turn string) {
			exec("INSERT INTO push_attempts(notice_id,outcome) VALUES($1,'accepted')", turn)
		}, "Nothing.", ""},
		{"failed", seen, nothing, "", "unanswered"},
		{"failed, and back", seen, seen, "", ""},
	} {
		forget()
		j := f.send("", "What is new?")
		tc.before(j.id)
		if err := s.finish(ctx, j, tc.answer); err != nil {
			t.Fatal(tc.name, err)
		}
		tc.after(j.id)
		exec("UPDATE chat_push SET due_at=now()")
		var sent []string
		if err := s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome {
			sent = append(sent, a.Kind)
			return push.Sent
		}); err != nil || strings.Join(sent, " ") != tc.want {
			t.Fatal(tc.name, sent, err)
		}
	}
}
