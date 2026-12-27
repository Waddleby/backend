package chat

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// Called from the existing disposable PostgreSQL replay, with the normal
// calendar scan, permission revisions and one-shot queue.
func checkMeetEvents(t *testing.T, s *Store, now *time.Time) {
	ctx := t.Context()
	base := now.UTC().Add(10 * time.Minute)
	a := turn.ToolAccount{ID: "google_6767676767676767.calendar", Service: "calendar", Principal: "fixture-meet", Name: "Work", Poll: true, Read: []string{"list_events"}, Revision: "calendar-rev", Notes: "google_2323232323232323.meet", NotesRev: "meet-rev"}
	s.Gateway = textGateway(func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			x, _ := json.Marshal([]turn.ToolAccount{a})
			return string(x), nil
		}
		if q.Action != turn.CalendarPoll {
			return "", ErrWorkInvalid
		}
		var items []map[string]any
		for i, code := range []string{"aaa-bbbb-ccc", "ddd-eeee-fff"} {
			start := base.Add(time.Duration(i) * time.Minute)
			items = append(items, map[string]any{"id": code, "summary": "Design", "start": map[string]time.Time{"dateTime": start}, "end": map[string]time.Time{"dateTime": start.Add(15 * time.Minute)}, "conferenceData": map[string]any{"conferenceId": code, "conferenceSolution": map[string]map[string]string{"key": {"type": "hangoutsMeet"}}}})
		}
		x, _ := json.Marshal(map[string]any{"events": items})
		return string(x), nil
	})
	if err := s.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	codes, err := s.MeetSpaces(ctx, a)
	if err != nil || len(codes) != 2 {
		t.Fatal("missing candidates", codes, err)
	}
	*now = base.Add(17 * time.Minute)
	ready := func(ac turn.ToolAccount, code string, at time.Time) {
		t.Helper()
		if err := s.MeetReady(ctx, ac, code, at, at.Add(15*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(total, immediate int) {
		t.Helper()
		var n, due int
		if err := s.db.QueryRow(ctx, "select count(*),count(*) filter(where due_at<=$2) from chat_schedules where assistant_check->>'calendar'=$1", a.ID, *now).Scan(&n, &due); err != nil || n != total || due != immediate {
			t.Fatal("unexpected reservations", n, due, err)
		}
	}
	stale := a
	stale.Revision = "previous"
	ready(stale, codes[0], base)
	ready(a, codes[0], base.Add(-time.Hour))
	expect(0, 0)
	ready(a, codes[0], base)
	ready(a, codes[0], base)
	expect(1, 1)
	if err := s.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	expect(2, 1)
	ready(a, codes[1], base)
	ready(a, codes[1], base)
	expect(2, 2)
	if _, err := s.db.Exec(ctx, "UPDATE chat_schedules SET due_at=NULL,cancelled=true WHERE assistant_check->>'calendar'=$1", a.ID); err != nil {
		t.Fatal(err)
	}
	ready(a, codes[1], base)
	expect(2, 0)
}
