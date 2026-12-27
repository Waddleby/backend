package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func checkAttention(f workspaceFixture) {
	f = projectFixture(f)
	t, s, ctx := f.t, f.store, f.ctx
	v := investigationFixture{f}
	zone, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2030, 5, 6, 16, 59, 0, 0, zone)
	s.schedule.zone = zone
	s.schedule.clock = func() time.Time { return now }
	s.schedule.connectorChecks = true
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	if f.snapshot().Attention.HoursSet {
		t.Fatal("default hours are unconfirmed")
	}
	const schedule = "My work hours are weekdays from 09:00 to 17:00."
	setup := f.send("", schedule)
	if strings.Contains(setup.history[0].Body, `"start":"09:00"`) {
		t.Fatal("defaults presented as owner evidence")
	}
	setup.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: schedule, Attention: &agenttools.AttentionEdit{Mode: "hours", Days: []string{"mon", "tue", "wed", "thu", "fri"}, Start: "09:00", End: "17:00"}}}
	f.complete(setup, "Saved.")
	if !f.snapshot().Attention.HoursSet {
		t.Fatal("confirmation at default times was lost")
	}
	const words = "Collect my personal updates in a Homecoming brief after work."
	j := f.send("", words)
	j.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: words, Attention: &agenttools.AttentionEdit{Mode: "personal", Area: "personal", Digest: "Homecoming"}}}
	f.complete(j, "Saved.")
	w := f.snapshot()
	if w.Attention.Areas["personal"].Digest != "Homecoming" {
		t.Fatal("missing rule")
	}
	cmd := WorkChange{Action: "set_attention", Rev: w.Attention.Rev, Attention: &agenttools.AttentionEdit{Mode: "personal", Area: "garden club", Digest: "Club news"}}
	f.do(cmd, nil)
	f.do(cmd, ErrWorkChanged)
	seq := 0
	emit := func(d decision) string {
		t.Helper()
		seq++
		r := connector.Resource{ID: fmt.Sprintf("test/build#%d", seq), Version: "v1", State: d.Summary}
		account := connector.Account{ID: "github", User: "test-attention", Resources: []connector.Resource{r}}
		v.publish(account)
		v.ingest(account, r)
		job := v.take(turn.Route)
		if now.Weekday() == time.Monday {
			var input struct {
				WorkEnds string `json:"workEnds"`
			}
			if err := json.Unmarshal([]byte(job.history[0].Body), &input); err != nil || (input.WorkEnds == "17:00") != (now.Hour() < 17) {
				t.Fatal("incorrect work window", err, input.WorkEnds)
			}
		}
		s.Process(ctx, job, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, job.id, d), nil
		}, nil)
		return job.id
	}
	// Use distinct, retained resources so a later update cannot invalidate a pending one.
	normal := emit(decision{Area: "personal", Decision: "notify", Summary: "New club agenda"})
	v.assertState(normal, "deferred", "area_hours")
	if err := s.morningBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	v.assertState(normal, "deferred", "area_hours")
	now = now.Add(time.Minute)
	for range 2 {
		if err := s.morningBrief(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	v.assertState(normal, "delivered", "")
	count := 0
	for _, row := range f.history("") {
		if row.Brief != nil && row.Brief.Title == "Homecoming" && strings.Contains(row.Body, "New club agenda") {
			count++
		}
	}
	if count != 1 {
		t.Fatal("after work brief count", count)
	}
	late := emit(decision{Area: "work", Decision: "notify", Summary: "Review a proposal"})
	v.assertState(late, "deferred", "area_hours")
	now = now.AddDate(0, 0, 1)
	now = time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, zone)
	if err := s.morningBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	v.assertState(late, "delivered", "")
	important := emit(decision{Area: "personal", Important: true, Decision: "notify", Summary: "Your train leaves early"})
	v.assertState(important, "delivered", "timely")
	// Correct a real delivered notification, then challenge the classification
	// on the next observation of the same item and a different one.
	alertID := ""
	if err := s.db.QueryRow(ctx, "SELECT message_id::text FROM connector_events WHERE id=$1", important).Scan(&alertID); err != nil {
		t.Fatal(err)
	}
	const feedback = "This is work related. Keep it for working hours."
	if _, err := s.Send(ctx, Command{CommandID: newID(), QuoteID: alertID, Body: feedback}, ""); err != nil {
		t.Fatal(err)
	}
	correction, err := s.claim(ctx)
	if err != nil || correction == nil || !strings.Contains(correction.history[0].Body, `"alert":"reply"`) {
		t.Fatal("missing quoted alert", err)
	}
	correction.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: feedback, Attention: &agenttools.AttentionEdit{Mode: "classify", Alert: "reply", Area: "work"}}}
	f.complete(correction, "Updated.")
	saved := f.snapshot()
	if len(saved.NotificationAreas) != 1 || saved.NotificationAreas[0].Area != "work" {
		t.Fatal("correction was not saved")
	}
	now = now.AddDate(0, 0, 4)
	again := func(ver string) string {
		r := connector.Resource{ID: "test/build#3", Version: ver, State: "Travel update"}
		a := connector.Account{ID: "github", User: "test-attention", Resources: []connector.Resource{r}}
		v.publish(a)
		v.ingest(a, r)
		job := v.take(turn.Route)
		s.Process(ctx, job, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, job.id, decision{Area: "personal", Decision: "notify", Summary: "Travel update"}), nil
		}, nil)
		return job.id
	}
	v.assertState(again("v2"), "deferred", "area_hours")
	v.assertState(emit(decision{Area: "personal", Important: true, Decision: "notify", Summary: "Different item"}), "delivered", "timely")
	clear := WorkChange{Action: "clear_notification_area", Target: saved.NotificationAreas[0].ID, Rev: saved.Attention.Rev - 1}
	f.do(clear, ErrWorkChanged)
	clear.Rev++
	f.do(clear, nil)
	v.assertState(again("v3"), "delivered", "timely")
	// A named correction can use the receipt read in this turn, even
	// without a quoted message. A receipt cannot authorize a later turn.
	const label = "Treat the Different item alert as work."
	var ref string
	s.Process(ctx, f.send("", label), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		hits, err := r.Lookup(turn.SnapshotQuery{Source: "context/alerts", Query: "Different item"})
		if err != nil || len(hits.Hits) != 1 {
			t.Fatal("missing alert evidence", err)
		}
		ref = hits.Hits[0].Ref
		return turn.Answer{Final: "Updated.", Proposals: []agenttools.Proposal{{Tool: "set_attention", Detail: label, Attention: &agenttools.AttentionEdit{Mode: "classify", Area: "work", Alert: ref}}}}, nil
	}, nil)
	if matches := f.snapshot().NotificationAreas; len(matches) != 1 || matches[0].Label != "test/build#4" || matches[0].Area != "work" {
		t.Fatal("wrong alert corrected")
	}
	stale := f.send("", label)
	stale.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: label, Attention: &agenttools.AttentionEdit{Mode: "classify", Area: "personal", Alert: ref}}}
	if err := s.finish(ctx, stale, "Updated."); err == nil {
		t.Fatal("other turn reused receipt")
	}
	stale.proposals = nil
	f.complete(stale, "Please reply to the update.")
	// The owner can rate an update that arrived in a brief. The receipt works
	// in this turn only, and a stale one costs the rating, never the answer.
	rating := func() (got string) {
		t.Helper()
		if err := s.db.QueryRow(ctx, "SELECT coalesce((SELECT rating FROM delivery_feedback WHERE event_id=$1),'')", late).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	const verdict = "That one was useful."
	ref = ""
	s.Process(ctx, f.send("", verdict), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		hits, err := r.Lookup(turn.SnapshotQuery{Source: "context/alerts", Query: "included in a brief"})
		if err != nil || len(hits.Hits) == 0 {
			t.Fatal("missing brief evidence", err)
		}
		var proposals []agenttools.Proposal
		for _, hit := range hits.Hits {
			ref = hit.Ref
			proposals = append(proposals, agenttools.Proposal{Tool: "rate_update", Target: hit.Ref, State: "helpful", Detail: verdict})
		}
		return turn.Answer{Final: "Good to know.", Proposals: proposals}, nil
	}, nil)
	if rating() != "helpful" {
		t.Fatal("rating was not saved", rating())
	}
	s.Process(ctx, f.send("", verdict), func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: "Noted without it.", Proposals: []agenttools.Proposal{{Tool: "rate_update", Target: ref, State: "dismissed", Detail: verdict}}}, nil
	}, nil)
	var answered bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM messages WHERE body='Noted without it.')").Scan(&answered); err != nil || !answered || rating() != "helpful" {
		t.Fatal("a stale rating was applied or cost the answer", answered, rating(), err)
	}
	changeDay := func(mode string) {
		text := "Treat today as " + mode
		j := f.send("", text)
		s.prepare(ctx, j)
		j.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: text, Attention: &agenttools.AttentionEdit{Mode: "today", Area: mode}}}
		f.complete(j, "Done for today.")
	}
	beforeDay := now
	now = time.Date(2030, 5, 8, 10, 0, 0, 0, zone)
	changeDay("vacation")
	routine := emit(decision{Area: "work", Decision: "notify", Summary: "Reading list was updated"})
	if err := s.morningBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	v.assertState(routine, "deferred", "area_hours")
	changeDay("work")
	if err := s.morningBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	v.assertState(routine, "delivered", "")
	changeDay("vacation")
	outage := emit(decision{Area: "work", Important: true, Decision: "notify", Summary: "The booking page needs your rollback"})
	v.assertState(outage, "delivered", "timely")
	urgent := emit(decision{Area: "work", Decision: "urgent", Urgency: "irreversible_loss", Summary: "Last copy will be deleted"})
	v.assertState(urgent, "delivered", "irreversible_loss")
	// The assistant sees what was said before a message. It is gone afterwards.
	office := connector.Account{ID: "slack_0123456789abcdef", User: "mcp:attention"}
	if err := s.Webhook(ctx, office, newID(), "mention from U7 at 1234567890.123456 · Mia: @you can you help?", "C8", connector.Origin{Audience: connector.AudienceDirect, Earlier: []connector.Said{{From: "Status bot", Ago: "1 h", Text: "All payments fail"}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.screen(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	asked := v.take(turn.Route)
	if !strings.Contains(asked.history[0].Body, `"earlier":[{"from":"Status bot","ago":"1 h","text":"All payments fail"}]`) {
		t.Fatal("the assistant did not see the conversation", asked.history[0].Body)
	}
	s.Process(ctx, asked, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, asked.id, decision{Decision: "silent"}), nil
	}, nil)
	var kept bool
	if err := s.db.QueryRow(ctx, "SELECT earlier IS NOT NULL FROM connector_events WHERE id=$1", asked.id).Scan(&kept); err != nil || kept {
		t.Fatal("kept the conversation after the decision", err)
	}
	changeDay("auto")
	now = time.Date(2030, 5, 11, 10, 0, 0, 0, zone)
	saturday := emit(decision{Area: "work", Important: true, Decision: "notify", Summary: "The booking page needs your rollback"})
	v.assertState(saturday, "delivered", "timely")
	now = beforeDay
	work, club := newID(), newID()
	for _, v := range []struct{ id, name, area string }{{work, "Client release", "work"}, {club, "Club notes", "garden club"}} {
		f.do(WorkChange{Action: "create_topic", CommandID: v.id, Title: v.name}, nil)
		f.do(WorkChange{Action: "topic_context", Target: v.id, Rev: 1, Status: "save", Area: v.area}, nil)
	}
	// A failed hold must leave the commitment waiting and surface the original error.
	promise := f.send(work, "Remind me to send the release notes in one minute.")
	promise.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Send release notes", At: "1m"}}
	f.complete(promise, "Tracking it.")
	workView := f
	workView.chat = work
	c := workView.commitment("Send release notes")
	// Use a Saturday before the other fixtures so this reminder is first in the queue.
	weekend := time.Date(2000, 1, 1, 12, 0, 0, 0, zone)
	if _, err := s.db.Exec(ctx, "UPDATE chat_commitments SET due_at=$2 WHERE id=$1", c.ID, weekend); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "INSERT INTO brief_items(source_id,kind,topic_id,body) VALUES($1,'commitment',$2,'existing')", c.ID, work); err != nil {
		t.Fatal(err)
	}
	holdErr := s.followCommitments(ctx, weekend)
	if pg, ok := errors.AsType[*pgconn.PgError](holdErr); !ok || pg.Code != "23505" {
		t.Fatal("expected original brief conflict", holdErr)
	}
	if workView.commitment(c.Title).State != "waiting" {
		t.Fatal("failed hold advanced the commitment")
	}
	if _, err := s.db.Exec(ctx, "DELETE FROM brief_items WHERE source_id=$1", c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.followCommitments(ctx, weekend); err != nil {
		t.Fatal(err)
	}
	if held := workView.commitment(c.Title); held.State != "due" || held.Notice != "" {
		t.Fatal("retry should hold the work reminder for a brief")
	}

	// Background work can finish outside the work window. Its question
	// appears only once the owner is available, even across a reconnect.
	task := newID()
	f.do(WorkChange{Action: "create_task", Target: work, CommandID: task, Title: "Prepare release notes"}, nil)
	f.do(WorkChange{Action: "run", Target: task, Rev: 1}, nil)
	background, err := s.claim(ctx)
	if err != nil || background == nil || background.task != task {
		t.Fatal("work stopped", err)
	}
	background.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Which release?"}}
	f.complete(background, "Which release?")
	cursor := f.snapshot().Version
	for _, r := range f.snapshot().Requests {
		if r.Topic == work {
			t.Fatal("question interrupted weekend")
		}
	}
	now = now.AddDate(0, 0, 2)
	for range 2 {
		if err := s.releaseQuestions(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.History(ctx, Window{Forward: true, Cursor: cursor, Limit: 50})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Body != "Which release?" || len(page.Messages[0].Requests) != 1 {
		t.Fatal("question missed or repeated", err, len(page.Messages))
	}
	f.do(WorkChange{Action: "decline", Target: page.Messages[0].Requests[0].ID}, nil)
	continuation, err := s.claim(ctx)
	if err != nil || continuation == nil || continuation.task != task {
		t.Fatal("missing task continuation", err)
	}
	f.complete(continuation, "Stopped.")
	mem, err := readMemory(ctx, s.db, f.chat)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(MemoryChange{Action: "add", ChatID: f.chat, ID: newID(), Version: mem.Version, Area: new("garden club"), Body: "Meet at Rosecourt."})
	if _, err = s.ChangeMemory(ctx, data); err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{club, work} {
		s.Process(ctx, f.send(topic, "Where do we meet?"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			want := "empty"
			if topic == club {
				want = "ok"
			}
			hits := v.recall(r, turn.MemoryQuery{Scope: "global", Query: "Rosecourt"}, want)
			if topic == club && (len(hits) != 1 || v.recall(r, turn.MemoryQuery{Ref: hits[0].Ref}, "ok")[0].Body != "Meet at Rosecourt.") {
				t.Fatal("area recall")
			}
			return turn.Answer{Final: "Checked."}, nil
		}, nil)
	}
	// Removing a rule forgets an unused area. One that still labels a project
	// or note keeps its name, and work stays available for corrections.
	timing := func(area, mode string) map[string]AreaRule {
		f.do(WorkChange{Action: "set_attention", Rev: f.snapshot().Attention.Rev, Attention: &agenttools.AttentionEdit{Mode: mode, Area: area}}, nil)
		return f.snapshot().Attention.Areas
	}
	if timing("book club", "personal")["book club"].Mode != "personal" {
		t.Fatal("custom rule was not added")
	}
	if _, kept := timing("book club", "anytime")["book club"]; kept {
		t.Fatal("removed rule left an unused area behind")
	}
	for _, area := range []string{"garden club", "work"} {
		if timing(area, "anytime")[area].Mode != "anytime" {
			t.Fatal("removing a rule dropped an area in use", area)
		}
	}
}
