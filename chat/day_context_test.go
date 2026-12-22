package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestDayEvidence(t *testing.T) {
	refs := []briefSource{{"S1", "timed", "10:00  Planning"}}
	for _, invalid := range []string{`{"mode":"vacation","source":"S1"}`, `{"mode":"busy","source":"S1"}`, `{"mode":"travel","source":"S2"}`, `{"mode":"off","source":"S1","hours":"09:00"}`} {
		if _, err := dayAnswer(invalid, refs); err == nil {
			t.Error(invalid)
		}
	}
	if mode, err := dayAnswer(`{"mode":"travel","source":"S1"}`, refs); err != nil || mode != "travel" {
		t.Fatal(mode, err)
	}
	if _, err := dayAnswer(`{"mode":"busy","source":"S1"}`, append(refs, briefSource{"S2", "timed", "11:00  Review"}, briefSource{"S3", "timed", "12:00  Handoff"})); err != nil {
		t.Fatal(err)
	}
}

func TestDayContextDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	local := time.Date(2030, 5, 10, 10, 0, 0, 0, time.UTC)
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	cfg.clock = func() time.Time { return local }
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
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	exec(`INSERT INTO connector_accounts(id,account,operations,read_at,resources)
        VALUES('google','fixture','{}',now(),'[{"id":"calendar:away","version":"1","state":"2030-05-10 – 2030-05-11 busy · My annual leave"}]')`)
	mode := func(at time.Time, want string) {
		t.Helper()
		var got string
		if err := db.QueryRow(ctx, "SELECT day_mode($1::text::timestamp)", wall(at)).Scan(&got); err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	mode(local, "ordinary")
	for range 2 {
		if err := s.assessDay(ctx, local); err != nil {
			t.Fatal(err)
		}
	}
	job := f.private("morning")
	f.perform(job, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "My annual leave") || r.Memory != nil {
			t.Fatal("wrong classification scope")
		}
		return turn.Answer{Final: `{"mode":"vacation","source":"S1"}`}
	})
	f.assertJob(job.id, "done")
	mode(local, "vacation")
	mode(local.AddDate(0, 0, 1), "weekend")
	mode(local.AddDate(0, 0, 3), "returning")
	mode(local.AddDate(0, 0, 4), "ordinary")
	exec(`INSERT INTO brief_items(source_id,kind,topic_id,body,area,routine_work,important) SELECT gen_random_uuid(),'event',$1,'Review notes','work',true,flag FROM unnest(ARRAY[true,false]) flag`, main)
	allowed := func(important, want bool) {
		var open bool
		if err := db.QueryRow(ctx, `SELECT brief_allowed(b,$1::text::timestamp) FROM brief_items b WHERE routine_work AND important=$2`, wall(local), important).Scan(&open); err != nil || open != want {
			t.Fatal("work release", open, err)
		}
	}
	allowed(false, false)
	allowed(true, true)
	for _, v := range []struct{ choice, want string }{{"work", "work"}, {"auto", "vacation"}} {
		text := "Set today's context to " + v.choice
		j := f.send("", text)
		j.asOf = local
		s.prepare(ctx, j)
		j.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: text, Attention: &agenttools.AttentionEdit{Mode: "today", Area: v.choice}}}
		f.complete(j, "Updated for today.")
		mode(local, v.want)
		allowed(false, v.choice == "work")
	}
	exec("UPDATE connector_accounts SET seen_at=now()-interval '2 minutes' WHERE id='google'")
	if err := s.assessDay(ctx, local); err != nil {
		t.Fatal(err)
	}
	mode(local, "ordinary")
	mode(local.AddDate(0, 0, 3), "ordinary")
	allowed(false, true)
	exec("UPDATE connector_accounts SET seen_at=now(),read_at=now() WHERE id='google'")
	if err := s.assessDay(ctx, local); err != nil {
		t.Fatal(err)
	}
	mode(local, "vacation")
	allowed(false, false)
	if j, err := s.NextPrivate(ctx); err != nil || j != nil {
		t.Fatal("repeated day classification", err)
	}
	exec("DELETE FROM brief_items WHERE routine_work")
	exec("UPDATE connector_accounts SET resources='[]' WHERE id='google'")
	if err := s.assessDay(ctx, local); err != nil {
		t.Fatal(err)
	}
	mode(local, "ordinary")
	// An empty answer is deliberate silence. Preserve a deadline even if
	// the model preferred to skip the entire digest.
	f.do(WorkChange{Action: "create_task", Title: "Tidy reading list"}, nil)
	for i := range 2 {
		at := local.AddDate(0, 0, i)
		if i == 1 {
			id := newID()
			f.do(WorkChange{Action: "create_task", CommandID: id, Title: "Submit permit"}, nil)
			exec("INSERT INTO task_plans(task_id,mode,deadline) VALUES($1,'manual',$2)", id, at.AddDate(0, 0, 1))
		}
		var plan []briefItem
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			var err error
			plan, err = s.eveningAgenda(ctx, tx, at)
			if err != nil {
				return false, err
			}
			return queueDaily(ctx, tx, "evening", at, plan, nil)
		}); err != nil {
			t.Fatal(err)
		}
		j := f.private("morning")
		f.perform(j, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if !strings.Contains(r.History[0].Body, "Window: evening") {
				t.Fatal("missing evening scope")
			}
			return turn.Answer{Final: `{"summary":"","sources":[]}`}
		})
		f.assertJob(j.id, "ready")
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			got, intro, used, e := s.dailySelection(ctx, tx, "evening", at, plan, nil)
			if e != nil || !used || intro != "" || len(got) != i || i == 1 && got[0].kind != "deadline" {
				t.Fatal(got, intro, used, e)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
