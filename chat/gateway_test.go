package chat

import (
	"context"
	"encoding/json/v2"
	"io"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/turn"
)

func TestLocalDataDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	now := time.Now().UTC().Truncate(time.Second)
	if _, e := db.Exec(ctx, "UPDATE chat_automation SET paused=false"); e != nil {
		t.Fatal(e)
	}
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var accounts []turn.ToolAccount
	for _, id := range []string{"weather", "maps", "sbb", "holidays"} {
		accounts = append(accounts, turn.ToolAccount{Service: id, ID: id + "_0123456789abcdef", Name: "Station", Principal: "sample", Revision: "r1", Read: []string{turn.PollTool(id)}, Poll: true})
	}
	signal := "initial"
	origin := now
	s.Gateway = textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			raw, _ := json.Marshal(accounts)
			return string(raw), nil
		}
		if !scope.Scheduled || scope.PollRevision != "r1" || q.Arguments != "{}" {
			return "", ErrWorkInvalid
		}
		return `{"source":"fixture","facts":[{"key":"dayoff:` + origin.Format(time.DateOnly) + `:holiday","text":"Updated local data","signal":"` + signal + `"}]}`, nil
	})
	poll := func(count int) {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM connector_events").Scan(&n); err != nil || n != count {
			t.Fatal(n, count, err)
		}
	}
	poll(0)
	var mode string
	if err := db.QueryRow(ctx, "SELECT day_mode($1::text::timestamp)", wall(origin)).Scan(&mode); err != nil || mode != "off" {
		t.Fatal(mode, err)
	}
	now = now.Add(7 * time.Hour)
	signal = "changed"
	poll(4)
	now = now.Add(7 * time.Hour)
	poll(4)
	for _, a := range accounts {
		if err := s.WithdrawReports(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM mcp_polls").Scan(&n); err != nil || n != 0 {
		t.Fatal("revoked polling", n, err)
	}
}
