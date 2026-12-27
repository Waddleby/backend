package chat

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

func TestSuggestionsDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Proactive'; UPDATE attention_settings SET days=ARRAY['mon','tue','wed','thu','fri','sat','sun'], starts='00:00',ends='23:59'"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	now := time.Now().UTC().Truncate(time.Second)
	// Keep the synthetic time inside the same workday, without changing the DB clock.
	if now.Hour() > 20 {
		now = nextDayStart(now).Add(9 * time.Hour)
	}
	cfg.clock = func() time.Time { return now }
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t, ctx, s, main}
	f.do(WorkChange{Action: "create_task", Title: "Draft release checklist"}, nil)
	route := turn.ToolAccount{ID: "google_1234567890abcdef.calendar", Revision: "one", Service: "calendar", Principal: "studio", Read: []string{"list_events"}, Name: "Studio", Poll: true}
	// Keep this opening clear of the protected lunch interval.
	opening := now.Add(time.Hour)
	if opening.Hour() == 11 || opening.Hour() == 12 {
		opening = opening.Add(2 * time.Hour)
	}
	event := `{"events":[{"id":"review","summary":"Planning","attendees":[{}],"start":{"dateTime":"` + opening.Format(time.RFC3339) + `"},"end":{"dateTime":"` + opening.Add(time.Hour).Format(time.RFC3339) + `"}}]}`
	raw := event
	s.Gateway = textGateway(func(context.Context, turn.Scope, turn.ToolQuery) (string, error) { return raw, nil })
	poll := func() {
		if _, err := db.Exec(ctx, "UPDATE mcp_polls SET webhook_due=true,last_success=last_success-interval '1 minute'"); err != nil {
			t.Fatal(err)
		}
		if err := s.checkRoute(ctx, pollPlan{source: route}); err != nil {
			t.Fatal(err)
		}
	}
	find := func(kind string, want bool) Opportunity {
		p, err := s.Today(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range p.Today.Suggestions {
			if v.Kind == kind {
				if !want {
					t.Fatal("unexpected suggestion", v)
				}
				return v
			}
		}
		if want {
			t.Fatal("missing suggestion", kind, p.Today.Suggestions)
		}
		return Opportunity{}
	}
	poll()
	checkCalendarOccupancy(t, f, strings.TrimSuffix(route.ID, ".calendar"))
	find("opening", false)
	raw = `{"events":[]}`
	poll()
	find("opening", true)
	block := f.snapshot().Tasks[0]
	f.do(WorkChange{Action: "task_duration", Target: block.ID, Rev: block.Rev, Status: "estimate", Answer: "90"}, nil)
	find("opening", false)
	f.do(WorkChange{Action: "task_duration", Target: block.ID, Rev: block.Rev + 1, Status: "estimate", Answer: "30"}, nil)
	v := find("opening", true)
	if !strings.Contains(v.Detail, "release checklist") {
		t.Fatal("lost task")
	}
	hide := WorkChange{Action: "suggestion_feedback", Target: v.ID, Rev: v.Rev, Status: "dismiss"}
	f.do(hide, nil)
	checkDismissals := func(n int) {
		t.Helper()
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rollback(ctx, tx)
		trends, err := outcomes(ctx, tx, main, now.Add(time.Minute), 7)
		if err != nil || len(trends) != n || n > 0 && (trends[0].Kind != "Suggestions dismissed" || trends[0].Current != 1) {
			t.Fatal("dismissal not reversible", trends, err)
		}
	}
	checkDismissals(1)
	find("opening", false)
	f.do(hide, ErrWorkChanged)
	hide.Status = "undo"
	f.do(hide, nil)
	checkDismissals(0)
	find("opening", true)
	s.schedule.start, s.schedule.end = 0, 1439
	find("opening", false)
	s.schedule.start, s.schedule.end = 0, 0
	raw = event
	poll()
	find("opening", false)
	j := f.send("", "I need to send the release checklist in two hours.")
	j.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Send checklist", Status: "owner", At: "2h"}}
	f.complete(j, "Tracking that.")
	v = find("followup", true)
	if err := s.queuePriorities(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE agent_jobs SET state='cancelled',created_at=now()-interval '11 minutes' WHERE job_key LIKE 'priorities:%'`); err != nil {
		t.Fatal(err)
	}
	if err := s.queuePriorities(ctx, now); err != nil {
		t.Fatal(err)
	}
	worker := investigationFixture{f}
	rank := worker.private("morning")
	if !strings.HasSuffix(rank.private.key, ":repair") || !rank.private.ranking() || rank.private.scope() != nil {
		t.Fatal("expected isolated ranking")
	}
	var sources []briefSource
	if e := json.Unmarshal(rank.private.inputs, &sources); e != nil {
		t.Fatal(e)
	}
	winner := ""
	for _, src := range sources {
		if src.Kind == "followup" {
			winner = src.ID
		}
	}
	if winner == "" {
		t.Fatal("missing followup context")
	}
	worker.perform(rank, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"choices":[{"source":"` + winner + `","priority":5,"suggestion":"Check delivery first."}]}`}
	})
	if got := find("followup", true); !strings.Contains(got.Detail, "Check delivery first.") {
		t.Fatal("no ranked result", got)
	}
	c := f.commitment("Send checklist")
	f.do(WorkChange{Action: "complete_commitment", Target: c.ID, Rev: c.Rev}, nil)
	find("followup", false)
	f.do(WorkChange{Action: "suggestion_feedback", Target: v.ID, Rev: v.Rev, Status: "dismiss"}, ErrWorkChanged)
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Lantern workshop"}, nil)
	j = f.send(topic, "Save the instructions")
	j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Instructions", Detail: "Deliver the kits to the library."}}
	f.complete(j, "Saved.")
	doc := f.snapshot().Documents[0]
	if _, err := db.Exec(ctx, "UPDATE chat_documents SET outdated=true,following=true WHERE id=$1", doc.ID); err != nil {
		t.Fatal(err)
	}
	j = f.send(topic, "Change the destination to the museum")
	f.complete(j, "Noted.")
	if _, err := db.Exec(ctx, "INSERT INTO project_changes(topic_id,message_id,label,detail,affected) VALUES($1,$2,'Address','Deliver to the museum.','{}')", topic, j.id); err != nil {
		t.Fatal(err)
	}
	// An unreadable content directory in this disposable volume must not
	// prevent a new suggestion. Create a regular file where the scanner
	// expects a directory, without replacing any existing content.
	blocked := filepath.Join(content.Directory, string(content.Preview))
	marker, err := os.OpenFile(blocked, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(blocked) }()
	// Exercise the real 15-second scheduler window even when it starts at :10.
	if err := s.prepareBriefs(ctx, now.Truncate(time.Minute).Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.collectContent(ctx); err == nil {
		t.Fatal("expected the scan to fail")
	}
	var key string
	if err := db.QueryRow(ctx, "SELECT job_key FROM agent_jobs WHERE job_key LIKE 'conflict:%'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	find("conflict", false)
	if _, err := db.Exec(ctx, "UPDATE agent_jobs SET state='ready',result='Check the destination.' WHERE job_key=$1", key); err != nil {
		t.Fatal(err)
	}
	find("conflict", true)
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=true"); err != nil {
		t.Fatal(err)
	}
	find("conflict", false)
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false; UPDATE chat_documents SET outdated=false"); err != nil {
		t.Fatal(err)
	}
	find("conflict", false)
}
func TestConflictRequiresBothCitations(t *testing.T) {
	j := Job{private: &privateJob{kind: "morning", key: "conflict:fixture", inputs: []byte(`[{"id":"S1","kind":"document","label":"Document"},{"id":"S2","kind":"decision","label":"Decision"}]`)}}
	if _, _, err := j.briefResult(`{"summary":"Maybe","sources":["S1"]}`); err == nil {
		t.Fatal("single citation accepted")
	}
	if _, _, err := j.briefResult(`{"summary":"Different venues","sources":["S1","S2"]}`); err != nil {
		t.Fatal(err)
	}
}
