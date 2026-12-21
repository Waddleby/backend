package chat

import (
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

func checkConnectionStatus(t *testing.T, f workspaceFixture) {
	p, _ := NewSchedulePolicy("UTC", "00:00-00:00", 8, -1)
	p.DailyUpdates = 1000
	s := NewStore(f.store.db, p, nil)
	f.store = s
	ctx := f.ctx
	enabled := map[string]bool{"google": true, "github": true, "linear": false}
	if err := s.ConfigureConnections(ctx, enabled); err != nil {
		t.Fatal(err)
	}
	if len(f.snapshot().Connections) != 2 {
		t.Fatal("missing enabled connectors")
	}
	a := connector.Account{ID: "github", User: "guest"}
	g := investigationFixture{f}
	g.publish(a)
	now := time.Now()
	check := func(at time.Time, expected string) {
		t.Helper()
		if err := s.checkConnections(ctx, at); err != nil {
			t.Fatal(err)
		}
		conns := f.snapshot().Connections
		if len(conns) != 2 || conns[0].ID != "github" || conns[0].Status != expected {
			t.Fatalf("want %s, got %+v", expected, conns)
		}
	}
	check(now, "online")
	if _, err := s.Exchange(ctx, connector.Call{Account: a, Heartbeat: true, Gap: "read_failed"}); err != nil {
		t.Fatal(err)
	}
	check(now, "read_failed")
	g.publish(a)
	check(now, "online")
	check(now.Add(2*time.Minute), "offline")
	check(now.Add(7*time.Minute), "offline")
	if err := s.ConfigureConnections(ctx, enabled); err != nil {
		t.Fatal(err)
	}
	check(now.Add(15*time.Minute), "offline")
	var n int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connection_notices WHERE source='github'").Scan(&n); err != nil || n != 1 {
		t.Fatal("over-notification", n, err)
	}
	g.publish(a)
	check(time.Now(), "online")
	s.schedule.DailyUpdates = 0
	check(now.Add(20*time.Minute), "offline")
	check(now.Add(25*time.Minute), "offline")
	hasBrief := func(want bool) {
		t.Helper()
		var held bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM brief_items b JOIN connection_health h ON h.incident=b.source_id WHERE b.kind='connection' AND h.source='github')").Scan(&held); err != nil || held != want {
			t.Fatal("unexpected briefing", held, err)
		}
	}
	hasBrief(true)
	g.publish(a)
	check(time.Now(), "online")
	hasBrief(false)
	if err := s.ConfigureConnections(ctx, nil); err != nil || len(f.snapshot().Connections) != 0 {
		t.Fatal("stale connector", err)
	}
}
