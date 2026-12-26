package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/turn"
)

func TestBriefLocalTime(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ start, want string }{
		{"2027-03-27T15:00:00+01:00", "2027-04-04T02:30:00+02:00"},
		{"2027-10-30T11:00:00+02:00", "2027-10-31T02:30:00+01:00"},
		{"2027-10-31T02:30:00+01:00", "2027-11-07T02:30:00+01:00"},
	} {
		start, _ := time.Parse(time.RFC3339, tt.start)
		if got := nextBrief(start.In(zone), "02:30", []string{"sun"}).Format(time.RFC3339); got != tt.want {
			t.Errorf("%s -> %s", tt.start, got)
		}
	}
}

func checkBriefPlans(f workspaceFixture) {
	f = projectFixture(f)
	s, t, ctx := f.store, f.t, f.ctx
	now := time.Date(2027, 4, 12, 9, 0, 0, 0, time.UTC)
	s.schedule.clock = func() time.Time { return now }
	topic, task := newID(), newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Lunch project"}, nil)
	f.do(WorkChange{Action: "create_task", CommandID: task, Target: topic, Title: "Approve the menu"}, nil)
	j := f.send(topic, "Every Monday at 12:30 give me a lunch brief with this project’s tasks.")
	s.prepare(ctx, j)
	spec := agenttools.Brief{Action: "create", Title: "Lunch brief", At: "12:30", Days: []string{"mon"}, Sections: []string{"tasks"}, Window: "today"}
	j.proposals = []agenttools.Proposal{{Tool: "manage_brief", Brief: &spec}}
	f.complete(j, "Scheduled.")
	plans := f.snapshot().Briefs
	if len(plans) != 1 || plans[0].Next == nil || !plans[0].Next.Equal(now.Add(210*time.Minute)) {
		t.Fatal("missing Monday schedule", plans)
	}
	plan := plans[0]
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		page, err := findBriefs(ctx, tx, topic, "LUNCH", 0)
		if err != nil || len(page.Hits) != 1 {
			t.Fatal("missing brief from context", err)
		}
		page, err = findBriefs(ctx, tx, f.chat, "", 0)
		if err != nil || len(page.Hits) != 0 {
			t.Fatal("cross-topic read", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now = *plan.Next
	s.schedule.start, s.schedule.end = 720, 780
	if err := s.namedBrief(ctx, now); err != nil || !f.snapshot().Briefs[0].Next.Equal(now) {
		t.Fatal("during quiet hours", err)
	}
	now = now.Add(30 * time.Minute)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- s.namedBrief(ctx, now) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for _, m := range f.history(topic) {
		if m.Brief == nil {
			continue
		}
		count++
		if m.Brief.Title != spec.Title || len(m.Brief.Sections) != 1 || len(m.Brief.Sections[0].Items) != 1 || m.Brief.Sections[0].Items[0].ID != task || len(m.BriefLinks) != 1 || m.BriefLinks[0].ID != task {
			t.Fatal("wrong source", m.Brief)
		}
	}
	if count != 1 {
		t.Fatal("expected one publication", count)
	}
	// Replay a second week, then a restart. No repeat notice or model call.
	now = now.AddDate(0, 0, 7)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	if f.snapshot().Briefs[0].Outcome != "unchanged" {
		t.Fatal("repeated weekly task")
	}
	preview := agenttools.Brief{Action: "create", Title: "Review", Trigger: "change", Window: "today", Sections: []string{"follow_up", "conflicts"}}
	f.do(WorkChange{Action: "preview_brief", Target: f.chat, Brief: &preview}, nil)
	f.do(WorkChange{Action: "preview_brief", Target: topic, Brief: &preview}, ErrWorkInvalid)
	preview.Sections = []string{"tasks"}
	f.do(WorkChange{Action: "save_brief", Target: topic, Brief: &preview}, nil)
	now = now.Add(time.Minute)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "create_task", Target: topic, Title: "Order invitations"}, nil)
	now = now.Add(2 * time.Minute)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	var eventPlan BriefPlan
	for _, p := range f.snapshot().Briefs {
		if p.Title == "Review" {
			eventPlan = p
		}
	}
	if eventPlan.LastDelivery == nil || !eventPlan.LastDelivery.Equal(now) {
		t.Fatal("event was not delivered", eventPlan)
	}
	rows := f.history(topic)
	last := rows[len(rows)-1]
	if last.Brief == nil || len(last.BriefLinks) != 1 || last.BriefLinks[0].ID == task {
		t.Fatal("resent the old task")
	}
	f.do(WorkChange{Action: "brief_status", Target: eventPlan.ID, Rev: eventPlan.Rev, Status: "delete"}, nil)
	// Custom focus uses the private planner and can add a recommendation
	// only while the observed task set is unchanged.
	spec.Action = "update"
	spec.Rev = plan.Rev
	spec.ID = plan.ID
	spec.Focus = "Lead with menu decisions."
	f.do(WorkChange{Action: "save_brief", Target: topic, Brief: &spec}, nil)
	plan = f.snapshot().Briefs[0]
	now = plan.Next.Add(time.Hour)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	worker := investigationFixture{f}
	worker.perform(worker.private("morning"), turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, spec.Focus) {
			t.Fatal("missing focus")
		}
		return turn.Answer{Final: `{"summary":"Decide the menu first.","sources":["S1"]}`}
	})
	now = now.Add(10 * time.Second)
	if err := s.namedBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows = f.history(topic)
	if !strings.Contains(rows[len(rows)-1].Body, "Decide the menu first.") {
		t.Fatal("missing recommendation")
	}
	cmd := WorkChange{Action: "brief_status", Target: plan.ID, Rev: plan.Rev, Status: "pause"}
	f.do(cmd, nil)
	f.do(cmd, ErrWorkChanged)
	if f.snapshot().Briefs[0].Next != nil {
		t.Fatal("still active")
	}
	cmd.Status = "resume"
	cmd.Rev++
	f.do(cmd, nil)
	if !f.snapshot().Briefs[0].Next.After(now) {
		t.Fatal("stale replay")
	}
	cmd.Status = "delete"
	cmd.Rev++
	f.do(cmd, nil)
	if len(f.snapshot().Briefs) != 0 {
		t.Fatal("still scheduled")
	}
}

func TestMorningCalendarDelta(t *testing.T) {
	now := time.Date(2030, 5, 8, 8, 0, 0, 0, time.UTC)
	agenda := func() *MessageBrief {
		b := newBrief("Start my day", now)
		b.Morning = true
		b.add("Next up", briefItem{id: "same", kind: "task", body: "Return library books"})
		b.add("On your calendar", briefItem{kind: "calendar", calendar: calendarFacts{allDay: true}, body: "All day  Time off"})
		return b
	}
	previous := agenda()
	previous.Sections = previous.Sections[:1]
	seen, _ := previous.delta(nil, false)
	for _, full := range []bool{false, true} {
		b := agenda()
		marks, refs := b.delta(seen, full)
		if len(marks) != 2 || full != (len(refs) > 0) || full != (len(b.Sections) > 0) {
			t.Fatalf("full=%t, got %d marks, %d sources, %d sections", full, len(marks), len(refs), len(b.Sections))
		}
	}
}

// Exercise the two automatic windows against the same calendar snapshot.
// The next day has a train and a real invitation during the same absence.
func TestDailyBriefDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	morning := time.Date(2030, 5, 8, 8, 0, 0, 0, time.UTC)
	cfg, err := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	cfg.clock = func() time.Time { return morning }
	store := NewStore(db, cfg, nil)
	if _, err = db.Exec(ctx, `UPDATE chat_automation SET paused=false,initiative='Balanced'`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `INSERT INTO connector_accounts(id,account,operations,read_at,resources)
	VALUES('google','fixture','{}',now(),'[
	{"id":"calendar:away","version":"1","state":"2030-05-08 – 2030-05-15 busy · Vacation"},
	{"id":"calendar:trip","version":"1","state":"2030-05-09T09:00:00Z – 2030-05-09T10:30:00Z busy · Train"},
	{"id":"calendar:invite","version":"1","state":"2030-05-09T10:00:00Z – 2030-05-09T11:00:00Z busy · Family call","meeting":{"guests":1}}
	]')`); err != nil {
		t.Fatal(err)
	}
	page, err := store.Today(ctx)
	if err != nil || page.Today == nil || len(page.Today.Items) != 1 || !strings.Contains(page.Today.Items[0].Title, "Vacation") {
		t.Fatal("lost all-day context", err)
	}
	if err = store.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return prepareMorning(ctx, tx, morning) }); err != nil {
		t.Fatal(err)
	}
	for day := range 2 {
		date := morning.AddDate(0, 0, day)
		for range 2 {
			if err = store.eveningBrief(ctx, date.Add(-14*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err = store.morningBrief(ctx, date); err != nil {
				t.Fatal(err)
			}
		}
		var count, jobs int
		if err = db.QueryRow(ctx, `SELECT (SELECT count(*) FROM chat_briefs),(SELECT count(*) FROM agent_jobs WHERE kind='morning')`).Scan(&count, &jobs); err != nil || count != day*2 || jobs != 0 {
			t.Fatalf("day %d: got %d briefs and %d planning jobs: %v", day, count, jobs, err)
		}
	}
	var b MessageBrief
	if err = db.QueryRow(ctx, `SELECT content FROM chat_briefs WHERE period='morning'`).Scan(&b); err != nil {
		t.Fatal(err)
	}
	if len(b.Sections) != 1 || len(b.Sections[0].Items) != 3 {
		t.Fatal(b.text())
	}
	rows := b.Sections[0].Items
	if rows[0].Action != "" || rows[1].Action != "" || rows[2].Action != "prepare_meeting" || !strings.Contains(rows[2].Text, "Family call") || !strings.Contains(rows[2].Text, "Overlap") {
		t.Fatal(rows)
	}

	// A check-back alone can justify a push. Resolving it before delivery
	// must still suppress the alert.
	if _, err := db.Exec(ctx, "INSERT INTO push_devices(id,token,quiet,zone) VALUES($1,$2,false,'UTC')", newID(), strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	for _, resolved := range []bool{false, true} {
		morning = morning.AddDate(0, 0, 14)
		id := newID()
		if _, err := db.Exec(ctx, `INSERT INTO chat_commitments(id,topic_id,origin,title,waiting_on,due_at)
 SELECT $1,m.topic_id,b.message_id,$2,'other',$3 FROM chat_briefs b JOIN messages m ON m.id=b.message_id LIMIT 1`, id, "Check reply "+id, morning.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := store.morningBrief(ctx, morning); err != nil {
			t.Fatal(err)
		}
		var notice string
		if err := db.QueryRow(ctx, `SELECT p.message_id::text FROM chat_push p JOIN brief_sources b USING(message_id)
 WHERE b.source_id=$1 AND b.kind='obligation'`, id).Scan(&notice); err != nil {
			t.Fatal("missing check-back", err)
		}
		if resolved {
			if _, err := db.Exec(ctx, "UPDATE chat_commitments SET state='done' WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		}
		var delivered string
		if err := store.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome { delivered = a.MessageID; return push.Sent }); err != nil {
			t.Fatal(err)
		}
		if !resolved && delivered != notice || resolved && delivered != "" {
			t.Fatal("incorrect check-back delivery", resolved, delivered)
		}
	}

	// An unread calendar must not look like a free day. It never sends a
	// brief by itself, and a fresh one needs no notice.
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const notice = "I couldn’t read your Home calendar, so events may be missing here."
	exec("UPDATE connector_accounts SET display_label='Home' WHERE id='google'")
	for _, tc := range []struct{ stale, due, brief, notice bool }{{true, false, false, false}, {true, true, true, true}, {false, true, true, false}} {
		morning = morning.AddDate(0, 0, 14)
		exec("UPDATE connector_accounts SET seen_at=now(),read_at=CASE WHEN $1 THEN now()-interval '1 hour' ELSE now() END WHERE id='google'", tc.stale)
		if tc.due {
			exec(`INSERT INTO chat_commitments(id,topic_id,origin,title,waiting_on,due_at)
 SELECT $1,m.topic_id,b.message_id,$3,'other',$2 FROM chat_briefs b JOIN messages m ON m.id=b.message_id LIMIT 1`, newID(), morning.Add(time.Hour), "Check the lease "+morning.Format(time.DateOnly))
		}
		if err := store.morningBrief(ctx, morning); err != nil {
			t.Fatal(err)
		}
		var text string
		if err := db.QueryRow(ctx, "SELECT coalesce(max(m.body),'') FROM chat_briefs b JOIN messages m ON m.id=b.message_id WHERE b.content->>'day'=$1", morning.Format(time.DateOnly)).Scan(&text); err != nil {
			t.Fatal(err)
		}
		if (text != "") != tc.brief || strings.Contains(text, notice) != tc.notice {
			t.Fatalf("%+v: %q", tc, text)
		}
	}
	exec("UPDATE connector_accounts SET seen_at=now(),read_at=now()-interval '1 hour' WHERE id='google'")
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		plan := BriefPlan{Sections: []string{"calendar", "deadlines"}, Window: "tomorrow"}
		b := newBrief("Tomorrow", morning)
		b.note("Tomorrow", "Pack for the trip")
		if err := plan.noteGap(ctx, tx, b, true, morning); err != nil {
			return err
		}
		if !strings.Contains(b.text(), "Tomorrow’s calendar\n• "+notice) {
			t.Error("custom brief hides the gap", b.text())
		}
		b = newBrief("Deadlines", morning)
		b.note("Today", "Send the form")
		plan.Sections = []string{"deadlines"}
		if err := plan.noteGap(ctx, tx, b, true, morning); err != nil || strings.Contains(b.text(), notice) {
			t.Error("notice in a brief without a calendar", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBriefReservesTimedSlots(t *testing.T) {
	now := time.Date(2030, 5, 8, 10, 0, 0, 0, time.UTC)
	events := make([]appointment, 5)
	for i := range events {
		events[i] = appointment{title: "All-day block", start: now.Add(-10 * time.Hour), end: nextDayStart(now), busy: true, allDay: true}
	}
	events = append(events,
		appointment{title: "Already started", start: now.Add(-time.Minute), end: now.Add(time.Hour), busy: true, invited: true},
		appointment{title: "Meeting notes", start: now.Add(time.Hour), end: now.Add(2 * time.Hour), busy: true},
		appointment{title: "Video call", start: now.Add(2 * time.Hour), end: now.Add(3 * time.Hour), busy: true, invited: true},
	)
	b := newBrief("Morning brief", now)
	b.agenda(calendarItems(events, now), []string{"calendar"}, false)
	b.morningActions()
	rows := b.Sections[0].Items
	if len(rows) != 5 || !strings.Contains(rows[2].Text, "Video call") {
		t.Fatal(rows)
	}
	for i, row := range rows {
		if (row.Action == "prepare_meeting") != (i == 2) {
			t.Fatal(rows)
		}
	}
}

func TestBriefWithdrawalDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	now := time.Date(2030, 5, 10, 7, 50, 0, 0, time.UTC)
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	cfg.clock = func() time.Time { return now }
	s := NewStore(db, cfg, nil)
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"queued", "claimed", "unchanged"} {
		day := now.Format(time.DateOnly)
		if _, err := db.Exec(ctx, `INSERT INTO connector_accounts(id,account,operations,read_at,resources)
 VALUES('google','fixture','{}',now(),jsonb_build_array(jsonb_build_object('id','calendar:review','version','1','state',$1::text)))
 ON CONFLICT(id) DO UPDATE SET resources=excluded.resources, read_at=now(), seen_at=now()`, day+"T11:00:00Z – "+day+"T12:00:00Z busy · Private calendar item"); err != nil {
			t.Fatal(err)
		}
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return prepareMorning(ctx, tx, now.Add(10*time.Minute)) }); err != nil {
			t.Fatal(err)
		}
		withdraw := func() {
			if _, err := db.Exec(ctx, "UPDATE connector_accounts SET resources='[]' WHERE id='google'"); err != nil {
				t.Fatal(err)
			}
		}
		if stage == "queued" {
			withdraw()
		}
		j, err := s.NextPrivate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if (j == nil) != (stage == "queued") {
			t.Fatalf("%s: unexpected claim", stage)
		}
		if stage == "claimed" {
			withdraw()
		}
		called := false
		if j != nil {
			s.Process(ctx, j, "fake", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
				called = true
				if !strings.Contains(r.History[0].Body, "Private calendar item") {
					t.Fatal("fresh input missing")
				}
				return turn.Answer{Final: `{"summary":"","sources":[]}`}, nil
			}, nil)
		}
		if called != (stage == "unchanged") {
			t.Fatalf("%s: called=%v", stage, called)
		}
		now = now.AddDate(0, 0, 1)
	}
}

// The planner sees every waiting update and can drop chatter. A result the
// owner marked important arrives even if the planner skips it.
func TestBriefSelectionDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	now := time.Date(2030, 6, 12, 7, 50, 0, 0, time.UTC)
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	cfg.clock = func() time.Time { return now }
	s := NewStore(db, cfg, nil)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	exec("INSERT INTO connector_accounts(id,account,operations,display_label,address) VALUES('google_0123456789abcdef','mcp:mail','{}','Home','mia@example.org'),('slack_0123456789abcdef','mcp:work','{}','Office','')")
	const slack = "https://studio.slack.com/archives/C7/p1234567890123456"
	ids := map[string]string{}
	for i, v := range []struct {
		text, source, account, resource, link string
		important                             bool
	}{
		{"Office · Mia asks you to confirm the room by noon", "slack_0123456789abcdef", "mcp:work", "slack:C7", slack, false},
		{"Office · Jonas and Lea compare two caterers", "slack_0123456789abcdef", "mcp:work", "slack:C8", slack, false},
		{"Home · Your passport is ready for pickup", "google_0123456789abcdef", "mcp:mail", "mail:18c2f0a9b7d3e415", "", false},
		{"Home · The water is off from 14:00", "google_0123456789abcdef", "mcp:mail", "mail:18c2f0a9b7d3e416", "", true},
	} {
		id := newID()
		ids[v.text] = id
		exec(`INSERT INTO connector_events(id,connector,account,remote_id,body,batch_id,resource_id,resource_version,observed_at,state,reason,link,historical)
 VALUES($1::text::uuid,$2,$3,$1::text,'',$1::text::uuid,$4,'1',now(),'deferred','background',$5,true)`, id, v.source, v.account, v.resource, v.link)
		exec(`INSERT INTO brief_items(source_id,kind,topic_id,body,important,saved_at) SELECT $1,'event',id,$2,$3,now()+$4*interval '1 second' FROM topics WHERE is_chat`, id, v.text, v.important, i)
		exec("INSERT INTO notice_decisions(source_id,kind,outcome,reason) VALUES($1,'event','deferred','background')", id)
	}
	due := now.Add(10 * time.Minute)
	if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return prepareMorning(ctx, tx, due) }); err != nil {
		t.Fatal(err)
	}
	j, err := s.NextPrivate(ctx)
	if err != nil || j == nil {
		t.Fatal("no planner", err)
	}
	s.Process(ctx, j, "fake", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		var in struct {
			Evidence []briefSource `json:"evidence"`
		}
		if json.Unmarshal([]byte(r.History[0].Body), &in) != nil || strings.Contains(r.History[0].Body, "://") {
			t.Error("planner input", r.History[0].Body)
		}
		cite := ""
		for _, v := range in.Evidence {
			if strings.Contains(v.Label, "confirm the room") || strings.Contains(v.Label, "passport") {
				cite += `,"` + v.ID + `"`
			}
		}
		return turn.Answer{Final: `{"summary":"Confirm the room by noon.","sources":[` + strings.TrimPrefix(cite, ",") + `]}`}, nil
	}, nil)
	now = due
	if err := s.morningBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	var b MessageBrief
	if err := db.QueryRow(ctx, "SELECT b.content FROM chat_briefs b JOIN notice_decisions n ON n.message_id=b.message_id WHERE n.source_id=$1", ids["Office · Mia asks you to confirm the room by noon"]).Scan(&b); err != nil {
		t.Fatal(err)
	}
	text := b.text()
	for _, want := range []string{
		"• Office · Mia asks you to confirm the room by noon [Open in Slack](" + slack + ")",
		"• Home · Your passport is ready for pickup [Open in Gmail](https://mail.google.com/mail/?authuser=mia%40example.org#all/18c2f0a9b7d3e415)",
		"The water is off from 14:00",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	var state, reason string
	var waiting int
	if err := db.QueryRow(ctx, "SELECT state,reason,(SELECT count(*) FROM brief_items) FROM connector_events WHERE id=$1", ids["Office · Jonas and Lea compare two caterers"]).Scan(&state, &reason, &waiting); err != nil || state != "silent" || reason != "triage_noise" || waiting != 0 || strings.Contains(text, "caterers") {
		t.Errorf("kept chatter: %s %s %d %v\n%s", state, reason, waiting, err, text)
	}

	// A question holds a routine update for a while, not until it is answered.
	held := newID()
	exec(`INSERT INTO connector_events(id,connector,account,remote_id,body,batch_id,resource_id,resource_version,observed_at,state,reason,historical)
 VALUES($1::text::uuid,'slack_0123456789abcdef','mcp:work',$1::text,'',$1::text::uuid,'slack:C9','1',now(),'deferred','conversation_busy',true)`, held)
	exec("INSERT INTO brief_items(source_id,kind,topic_id,body) SELECT $1,'event',id,'Office · The projector is back' FROM topics WHERE is_chat", held)
	exec("INSERT INTO notice_decisions(source_id,kind,outcome,reason) VALUES($1,'event','deferred','conversation_busy')", held)
	question := newID()
	exec("INSERT INTO chat_requests(id,topic_id,message_id,proposal,target_rev) SELECT $1,topic_id,id,'{\"tool\":\"ask_feedback\",\"detail\":\"Which room?\"}',0 FROM messages WHERE author='assistant' LIMIT 1", question)
	for _, want := range []string{"deferred", "delivered"} {
		if want == "delivered" {
			exec("UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE id=$1", question)
			exec("INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev,created_at) SELECT topic_id,message_id,proposal,0,now()-interval '61 minutes' FROM chat_requests WHERE id=$1", question)
		}
		if err := s.morningBrief(ctx, now); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, "SELECT state FROM connector_events WHERE id=$1", held).Scan(&state); err != nil || state != want {
			t.Fatalf("held update is %s, want %s: %v", state, want, err)
		}
		now = now.Add(6 * time.Minute)
	}
}
