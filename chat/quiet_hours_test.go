package chat

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func TestQuietHoursDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	cfg, _ := NewSchedulePolicy("Europe/Zurich", "22:00-07:00", true, true)
	// The owner saves in the API process. The worker delivers.
	api, worker := NewStore(db, cfg, nil), NewStore(db, cfg, nil)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	attention := func() Attention {
		t.Helper()
		page, err := api.History(ctx, Window{Workspace: true, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		return page.Workspace.Attention
	}
	at := func(clock string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", "2030-01-10 "+clock, cfg.zone)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	check := func(start, end string, quiet, loud string) {
		t.Helper()
		if a := attention(); a.QuietStart != start || a.QuietEnd != end {
			t.Fatal("shown", a.QuietStart, a.QuietEnd)
		}
		if err := worker.loadQuietHours(ctx); err != nil {
			t.Fatal(err)
		}
		if quiet != "" && !worker.schedule.quiet(at(quiet)) || worker.schedule.quiet(at(loud)) {
			t.Fatal("wrong quiet hours in the worker")
		}
		// A phone abroad follows the same clock in its own zone.
		for clock, want := range map[string]bool{quiet: true, loud: false} {
			if clock == "" {
				continue
			}
			abroad, _ := time.LoadLocation("America/New_York")
			local := at(clock)
			now := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), 0, 0, abroad)
			until, err := worker.schedule.deviceQuiet(now, "America/New_York", true)
			if err != nil || !until.IsZero() != want || want && (!until.After(now) || until.In(abroad).Format("15:04") != end) {
				t.Fatal("device", clock, until, err)
			}
			if until, _ = worker.schedule.deviceQuiet(now, "America/New_York", false); !until.IsZero() {
				t.Fatal("device ignores its own switch")
			}
		}
	}
	save := func(start, end string) {
		t.Helper()
		b, _ := json.Marshal(WorkChange{ChatID: main, CommandID: newID(), Mode: "codex", Action: "set_attention", Rev: attention().Rev,
			Attention: &agenttools.AttentionEdit{Mode: "quiet", Start: start, End: end}})
		if _, err := api.ChangeWork(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	check("22:00", "07:00", "06:30", "08:00")
	save("23:30", "09:00")
	check("23:30", "09:00", "08:00", "22:30")
	save("13:00", "14:00")
	check("13:00", "14:00", "13:30", "23:00")
	save("08:00", "08:00")
	check("08:00", "08:00", "", "03:00")

	// A running process follows a later change by itself.
	follow, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); worker.FollowQuietHours(follow) }()
	save("01:00", "02:00")
	for deadline := time.Now().Add(10 * time.Second); !worker.schedule.quiet(at("01:30")); worker.Invalidate() {
		if time.Now().After(deadline) {
			t.Fatal("change not followed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	<-done
}
