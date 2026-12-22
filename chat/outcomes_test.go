package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/turn"
)

func TestOutcomeReviewDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if e := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); e != nil {
		t.Fatal(e)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("UPDATE attention_settings SET learn=true;UPDATE chat_automation SET paused=false,initiative='Balanced'")
	a := newID()
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,created_at) VALUES($1,$2,'owner','Summarize open permit questions every week.',now()-interval '7 days')`, a, main); err != nil {
			return err
		}
		seq, err := publish(ctx, tx, a, nil)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO chat_entries(message_id,seq,state) VALUES($1,$2,'completed')", a, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b := f.send("", "Make the permit checklist for this week.")
	f.complete(b, "Reviewed.")
	// Previous cycle already reviewed both requests and proposed a routine.
	prior := newID()
	exec("INSERT INTO agent_jobs(id,job_key,topic_id,kind,version,state) VALUES($1,'prior',$2,'reflection','dreamer','done')", prior, main)
	exec("INSERT INTO dream_sources(job_id,topic_id,source) VALUES($1,$2,$3),($1,$2,$4)", prior, main, a, b.id)
	exec("UPDATE chat_memory SET dreamed_at=now()-interval '3 days' WHERE chat_id=$1", main)
	idea := newID()
	exec("INSERT INTO routine_ideas(id,topic_id,detail,cadence,sources) VALUES($1,$2,'Weekly permit questions','weekly',$3)", idea, main, []string{a, b.id})
	f.do(WorkChange{Action: "routine_idea", Target: idea, Rev: 1, Status: "dismiss"}, nil)
	queue := func() {
		t.Helper()
		if e := s.queueMemoryReviews(ctx, time.Now().Add(time.Hour)); e != nil {
			t.Fatal(e)
		}
	}
	queue()
	j := f.private("reflection")
	f.perform(j, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		text := r.History[0].Body
		if !strings.Contains(text, "feedbackWeeks") || !strings.Contains(text, "Routines dismissed") || !strings.Contains(text, a) || !strings.Contains(text, b.id) {
			t.Fatal("feedback-only review lost examples")
		}
		return turn.Answer{Final: `{"candidates":[{"kind":"opportunity","category":"routines","cadence":"weekly","fact":"Check permit questions every Monday.","sources":["` + a + `","` + b.id + `"]}]}`}
	})
	f.assertJob(j.id, "done")
	if len(f.snapshot().Ideas) != 0 {
		t.Fatal("reworded dismissal offered again")
	}
	queue()
	if job, e := s.NextPrivate(ctx); e != nil || job != nil {
		t.Fatal("repeated review without new feedback", e)
	}
	topic := newID()
	f.do(WorkChange{Action: "create_topic", Title: "Festival", CommandID: topic}, nil)
	msg := f.send(topic, "Finalize the checklist.")
	f.complete(msg, "Ready")
	flow := newID()
	exec("INSERT INTO workflows(id,topic,steps,state) VALUES($1,$2,'[{},{}]','completed')", flow, topic)
	exec("INSERT INTO workflow_turns(origin,workflow,step,outcome,reviewed_at) VALUES($1,$2,0,'completed',now())", msg.id, flow)
	f.do(WorkChange{Action: "archive", Target: topic, Rev: f.snapshot().topic(topic).Rev}, nil)
	closed := f.private("reflection")
	f.perform(closed, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		text := r.History[0].Body
		if !strings.Contains(text, "Workflow steps confirmed") || strings.Contains(text, "Routines dismissed") {
			t.Fatal("archive feedback not scoped")
		}
		return turn.Answer{Final: `{"candidates":[]}`}
	})
	page, e := s.DecisionLab(ctx, 7, "")
	if e != nil {
		t.Fatal(e)
	}
	for _, trend := range page.Lab.Feedback.Trends {
		if trend.Kind == "Workflow steps confirmed" {
			t.Fatal("archived activity in global lab")
		}
	}
}
