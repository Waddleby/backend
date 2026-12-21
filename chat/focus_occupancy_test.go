package chat

import (
	"testing"
	"time"
)

func checkCalendarOccupancy(t *testing.T, f workspaceFixture, route string) {
	ctx, s := f.ctx, f.store
	now := time.Date(2031, 5, 7, 9, 0, 0, 0, time.UTC)
	old := s.schedule.clock
	s.schedule.clock = func() time.Time { return now }
	defer func() { s.schedule.clock = old }()
	for _, source := range []string{"google", route} {
		t.Run("occupancy_"+source, func(t *testing.T) {
			tx, e := s.db.Begin(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer rollback(ctx, tx)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, e := tx.Exec(ctx, query, args...); e != nil {
					t.Fatal(e)
				}
			}
			exec("UPDATE attention_settings SET starts='09:00',ends='11:00'")
			if source == "google" {
				exec("DELETE FROM mcp_polls")
				exec("INSERT INTO connector_accounts(id,account,operations,read_at) VALUES('google','test','{}',now())")
			}
			set := func(busy string) {
				exec(`UPDATE connector_accounts SET resources=jsonb_build_array(jsonb_build_object('id','calendar:masked','version','v1','state','2031-05-07T09:00:00Z – 2031-05-07T09:30:00Z '||$2::text||' · Medical appointment')) WHERE id=$1`, source, busy)
			}
			set("busy")
			exec(`WITH added AS (INSERT INTO connector_events(connector,account,remote_id,body) SELECT id,account,'example','event' FROM connector_accounts WHERE id=$1 RETURNING id,connector,account)
 INSERT INTO notification_preferences(connector,account,subject,event_id,choice) SELECT connector,account,'calendar:masked',id,'mute' FROM added`, source)
			agenda, e := calendarAgenda(ctx, tx, now, now.Add(2*time.Hour))
			if e != nil || len(agenda) != 0 {
				t.Fatal("muted event surfaced", e)
			}
			cap, focus, e := s.focusPlan(ctx, tx, now, nil)
			if e != nil || cap == nil || !cap.Known || cap.Free != 80 || focus == nil || focus.Window != "09:40–10:10 · 30 min" || focus.TaskID != cap.Blocks[0].ID {
				t.Fatal("muted meeting did not protect time", cap, focus, e)
			}
			if v, e := s.focusUntil(ctx, tx, now, now.Add(30*time.Minute)); e != nil || v != nil {
				t.Fatal("offered occupied gap", e)
			}
			set("free")
			cap, focus, e = s.focusPlan(ctx, tx, now, nil)
			if e != nil || cap == nil || cap.Free != 120 || focus == nil || focus.Window != "09:00–09:30 · 30 min" {
				t.Fatal("declined meeting blocked time", cap, focus, e)
			}
			exec(`WITH added AS (INSERT INTO messages(id,topic_id,author,body) VALUES(gen_random_uuid(),$1,'owner','I owe the permit.') RETURNING id,topic_id)
 INSERT INTO chat_commitments(topic_id,origin,title,waiting_on,due_at) SELECT topic_id,id,'Submit permit','owner',$2 FROM added`, f.chat, now.Add(time.Hour))
			cap, focus, e = s.focusPlan(ctx, tx, now, nil)
			if e != nil || focus == nil || focus.Title != "Submit permit" || focus.TaskID != "" || cap == nil || cap.Free != 90 || cap.Blocks[0].Start == nil || !cap.Blocks[0].Start.Equal(now.Add(30*time.Minute)) {
				t.Fatal("commitment and task share a slot", cap, focus, e)
			}
			if source == "google" {
				exec("UPDATE connector_accounts SET read_at=now()-interval '10 minutes' WHERE id='google'")
			} else {
				exec("UPDATE mcp_polls SET principal='mcp:other'")
			}
			cap, focus, e = s.focusPlan(ctx, tx, now, nil)
			if e != nil || cap == nil || cap.Known || focus != nil && focus.Window != "" {
				t.Fatal("unavailable calendar gave a window", cap, focus, e)
			}
		})
	}
}
