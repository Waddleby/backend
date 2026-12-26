package chat

import (
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// A calendar marked as work is quiet outside work hours. That rule must not
// hide a vacation from the day check, or the first working day after a weekend
// looks like a return.
func TestWorkVacationDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	friday := time.Date(2030, 5, 10, 7, 0, 0, 0, time.UTC)
	monday := friday.AddDate(0, 0, 3)
	at := friday
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	cfg.clock = func() time.Time { return at }
	s := NewStore(db, cfg, nil)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const away = `[{"id":"calendar:away","version":"1","state":"2030-05-09 – 2030-05-18 busy · My annual leave"}]`
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	exec("UPDATE attention_settings SET hours_set=true")
	exec(`INSERT INTO connector_accounts(id,account,operations,read_at,seen_at,owner_context,display_label,resources)
        VALUES('google_0123456789abcdef','fixture','{}',now(),now(),'{"area":"work"}','Work',$1::text::jsonb)`, away)
	exec(`INSERT INTO brief_items(source_id,kind,topic_id,body,area,routine_work) VALUES(gen_random_uuid(),'event',$1,'Review notes','work',true)`, main)
	assess := func() {
		t.Helper()
		if err := s.assessDay(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	// check also covers the held work update, which a return would release.
	check := func(when time.Time, want string, release bool) {
		t.Helper()
		var mode string
		var open bool
		if err := db.QueryRow(ctx, `SELECT day_mode($1::text::timestamp),brief_allowed(b,$1::text::timestamp) FROM brief_items b WHERE routine_work`, wall(when)).Scan(&mode, &open); err != nil || mode != want || open != release {
			t.Fatal(when, "got", mode, open, "want", want, release, err)
		}
	}
	classify := func(answer string) {
		t.Helper()
		job := f.private("morning")
		f.perform(job, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if !strings.Contains(r.History[0].Body, "My annual leave") {
				t.Fatal("the vacation is missing from the day check")
			}
			return turn.Answer{Final: answer}
		})
		f.assertJob(job.id, "done")
	}
	hour := func(day time.Time, h, m int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.UTC)
	}

	// Two hours before work starts.
	assess()
	classify(`{"mode":"vacation","source":"S1"}`)
	check(friday, "vacation", false)
	// Work hours end. The entry is still there.
	at = hour(friday, 20, 0)
	assess()
	check(at, "vacation", false)
	// Its events keep their timing rule everywhere else.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events, err := areaAppointments(ctx, tx, hour(friday, 0, 0), hour(friday, 23, 0), at, "")
	_ = tx.Rollback(ctx)
	if err != nil || len(events) != 0 {
		t.Fatal("a work entry shows outside work hours", events, err)
	}

	// Monday before the first check: keep the vacation, but not forever.
	at = hour(monday, 0, 1)
	check(at, "vacation", false)
	check(hour(monday, 9, 0), "vacation", false)
	check(hour(monday, 9, 59), "vacation", false)
	check(hour(monday, 10, 0), "returning", true)
	// An unread calendar settles nothing.
	exec("UPDATE connector_accounts SET seen_at=now()-interval '1 hour'")
	assess()
	check(hour(monday, 9, 0), "vacation", false)
	exec("UPDATE connector_accounts SET seen_at=now(),read_at=now()")
	assess()
	check(hour(monday, 9, 0), "vacation", false)
	classify(`{"mode":"vacation","source":"S1"}`)
	assess()
	check(hour(monday, 9, 0), "vacation", false)
	check(hour(monday, 14, 0), "vacation", false)

	// Really back: the calendar is read and has no vacation left.
	exec("DELETE FROM day_context WHERE day=$1::text::date", monday.Format(time.DateOnly))
	exec("UPDATE connector_accounts SET resources='[]',seen_at=now(),read_at=now()")
	assess()
	check(hour(monday, 9, 0), "returning", true)
}
