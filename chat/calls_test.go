package chat

import (
	"context"
	"encoding/json/v2"
	"io"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Losing a promise or its time means that the owner misses it. The app saves
// this call hours after it crossed midnight.
func TestCallPromiseDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	s := NewStore(db, overnightPolicy(), nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var main string
	if err := db.QueryRow(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced' RETURNING (SELECT id::text FROM topics WHERE is_chat)").Scan(&main); err != nil {
		t.Fatal(err)
	}
	y, m, d := time.Now().In(s.schedule.zone).AddDate(0, 0, -1).Date()
	started := time.Date(y, m, d, 0, 0, 0, 0, s.schedule.zone).Add(-10 * time.Minute)
	ended := started.Add(20 * time.Minute)
	id := newID()
	if err := s.OpenCall(ctx, LiveCall{ID: id, Session: "live_1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE live_calls SET started_at=$2 WHERE id=$1", id, started); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseCall(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCall(ctx, CallRecord{ID: id, ChatID: main, Seconds: 1200, Turns: []CallTurn{
		{Owner: true, Start: 1000, Text: "Tomorrow, at six o’clock, I will bring back the ladder."},
		{Owner: true, Start: 900000, Text: "I will call Omar at noon. And I will fix the gate for Ines."},
	}}); err != nil {
		t.Fatal(err)
	}
	j, err := s.NextPrivate(ctx)
	if err != nil || j == nil {
		t.Fatal("not claimed", err)
	}
	var in struct {
		Local    time.Time `json:"localTime"`
		Evidence string    `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(j.history[0].Body), &in); err != nil || !in.Local.Equal(ended) ||
		!strings.HasPrefix(in.Evidence, started.Format("[Monday 2006-01-02]\n")) || !strings.Contains(in.Evidence, ended.Format("\n[Monday 2006-01-02]\n")) {
		t.Fatalf("evidence %+v, ended %v, %v", in, ended, err)
	}
	bring := ended.Add(18 * time.Hour).Truncate(time.Hour)
	final, err := json.Marshal(map[string]any{"summary": "Recap.", "promises": []promise{
		{Title: "Bring back the ladder", Who: "owner", Quote: "I will bring back the ladder", When: "tomorrow at six o'clock", At: bring.Format(time.RFC3339)},
		{Title: "Call Omar", Who: "owner", Quote: "I will call Omar at noon", When: "at noon", At: started.Add(-time.Hour).Format(time.RFC3339)},
		{Title: "Fix the gate", Who: "owner", Quote: "I will fix the gate for Ines", At: bring.Format(time.RFC3339)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.processPrivate(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: string(final)}, nil
	})
	// A past or invented time leaves a check after two days.
	for title, want := range map[string]time.Time{"Bring back the ladder": bring, "Call Omar": ended.AddDate(0, 0, 2), "Fix the gate": ended.AddDate(0, 0, 2)} {
		var due time.Time
		var check bool
		if err := db.QueryRow(ctx, "SELECT due_at,check_only FROM chat_commitments WHERE title=$1", title).Scan(&due, &check); err != nil || !due.Equal(want) || check != (title != "Bring back the ladder") {
			t.Errorf("%s: due %v, want %v, check %v, %v", title, due, want, check, err)
		}
	}
}
