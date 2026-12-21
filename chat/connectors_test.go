package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/turn"
)

func checkConnectors(t *testing.T, ctx context.Context, s *Store, chatID string) {
	f := workspaceFixture{t, ctx, s, chatID}
	connect := func(role string) *bus.Bus {
		secret, err := os.ReadFile("/run/secrets/bus_" + role)
		if err != nil {
			t.Fatal(err)
		}
		b, err := bus.Connect("nats://nats:4222", role, string(secret))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		return b
	}
	worker, sidecar := connect("worker"), connect("connector_demo")
	serving, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		defer close(done)
		done <- worker.ServeConnectors(serving, s.Exchange, func() { close(ready) })
	}()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	account := connector.Account{ID: "demo", User: "workspace:owner", Operations: []string{"create_message", "update_message", "delete_message"}}
	client := connector.Client{Account: account, Exchange: sidecar.Exchange}
	e := connector.Event{ID: "event1", Text: "Booking confirmed"}
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("worker stopped before subscription: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for range 2 {
		if err := client.Publish(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if f.snapshot().Paused {
		f.do(WorkChange{Action: "resume"}, nil)
	}
	var count int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connector_events").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	usage, err := s.Usage(ctx, 7)
	if err != nil || len(usage.Usage.Sources) != 1 || usage.Usage.Sources[0].Name != account.ID || usage.Usage.Sources[0].Received != 1 {
		t.Fatal("usage should count a retried connector event once", err)
	}
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", 100, 100)
	s.schedule.DailyUpdates = 100 // Earlier scenarios already spent part of this installation's notice allowance.
	job, err := s.dispatch(ctx, time.Now(), false)
	if err != nil || job == nil || !job.event {
		t.Fatal("event claim", err, job)
	}
	s.Process(ctx, job, "demo", func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
		if !r.Connector || r.Tools || r.Interactive || r.Research || len(r.History) < 1 || !strings.Contains(r.History[len(r.History)-1].Body, e.Text) {
			t.Fatal("event scope")
		}
		return turn.Answer{Final: `{"decision":"notify","topicId":"","summary":"Booking confirmed."}`}, nil
	}, nil)
	var state string
	if err := s.db.QueryRow(ctx, "SELECT state FROM connector_events WHERE id=$1 AND body=''", job.id).Scan(&state); err != nil || state != "delivered" {
		t.Fatal("delivery", state, err)
	}

	s.EnablePush()
	registration, _ := json.Marshal(map[string]any{"chatId": chatID, "deviceId": newID(), "token": strings.Repeat("ab", 32), "zone": "UTC"})
	if _, err := s.RegisterPush(ctx, registration); err != nil {
		t.Fatal(err)
	}
	checkToolPush(t, ctx, s, chatID)
	poll := func(a connector.Account) *connector.Write {
		r, err := sidecar.Exchange(ctx, connector.Call{Account: a})
		if err != nil {
			t.Fatal(err)
		}
		return r.Write
	}
	for index, op := range append(account.Operations, "create_message") {
		j := f.send("", "Please prepare a change")
		p := agenttools.Proposal{Tool: "connector_write", Operation: op, Integration: "demo", Destination: "room:42", Detail: "Line one\nLine two"}
		j.proposals = []agenttools.Proposal{p}
		if err := s.finish(ctx, j, "Review the proposed change."); err != nil {
			t.Fatalf("stage %d %s: %v", index, op, err)
		}
		card := f.snapshot().Requests[0]
		if card.Account != account.User || card.Delivery != "pending" || card.Proposal.Detail != p.Detail || poll(account) != nil {
			t.Fatal("unsafe proposal", card)
		}
		if index == 0 {
			until := time.Now().Add(time.Hour)
			f.do(WorkChange{Action: "snooze", Status: "decision", Target: card.ID, Rev: f.snapshot().Version, At: until.Format(time.RFC3339)}, nil)
			if err = s.deliverOne(ctx, func(context.Context, push.Alert) push.Outcome {
				t.Fatal("delivered a snoozed approval")
				return push.Sent
			}); err != nil || poll(account) != nil {
				t.Fatal("snooze affected write authorization", err)
			}
			if err = s.resumeSnoozes(ctx, until.Add(time.Second)); err != nil || poll(account) != nil {
				t.Fatal("resuming must not approve", err)
			}
		}
		sent := false
		err = s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome {
			sent = a.RequestID == card.ID && a.ChatID == chatID
			return push.Sent
		})
		if err != nil || !sent {
			t.Fatal("push", err)
		}
		if index == 0 {
			if err = s.resumeSnoozes(ctx, time.Now().Add(2*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err = s.deliverOne(ctx, func(context.Context, push.Alert) push.Outcome {
				t.Fatal("duplicate resumed approval")
				return push.Sent
			}); err != nil {
				t.Fatal(err)
			}
		}
		f.do(WorkChange{Action: "approve", Target: card.ID}, ErrWorkInvalid)
		f.do(WorkChange{Action: "confirm_write", Target: card.ID, Title: "replacement"}, ErrWorkInvalid)
		if index == len(account.Operations) {
			f.do(WorkChange{Action: "decline", Target: card.ID}, nil)

			if poll(account) != nil {
				t.Fatal("decline executed")
			}
			continue
		}
		f.do(WorkChange{Action: "confirm_write", Target: card.ID}, ErrWorkChanged)
		f.do(WorkChange{Action: "confirm_write", Target: card.ID, Digest: strings.Repeat("0", 64)}, ErrWorkChanged)
		if poll(account) != nil {
			t.Fatal("unconfirmed delivery")
		}
		confirm := WorkChange{Action: "confirm_write", Target: card.ID, CommandID: newID(), Digest: card.Digest}
		f.do(confirm, nil)
		f.do(confirm, nil)
		wrong := account
		wrong.User = "workspace:someone-else"
		if _, err := sidecar.Exchange(ctx, connector.Call{Account: wrong, Heartbeat: true}); err == nil {
			t.Fatal("different user could claim")
		}
		w := poll(account)
		if w == nil || w.Operation != op || w.Body != p.Detail || w.Destination != p.Destination || w.ID != card.ID || poll(account) != nil {
			t.Fatal("write claim", w)
		}
		if op == "delete_message" {
			// No second delivery to this destination during an uncertain operation.
			checkBlocked := func() {
				t.Helper()
				tx, err := s.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer rollback(ctx, tx)
				if err = requestWrite(ctx, tx, j.topic, card.Message, p, account.User, "", false); !errors.Is(err, ErrWorkChanged) {
					t.Fatal("duplicate action while waiting for receipt", err)
				}
			}
			checkBlocked()
			if _, err := s.db.Exec(ctx, "UPDATE connector_writes SET changed_at=now()-interval '2 minutes' WHERE request_id=$1", card.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.expireConnectors(ctx); err != nil {
				t.Fatal(err)
			}
			if f.snapshot().Requests[0].Delivery != "unknown" || poll(account) != nil {
				t.Fatal("lost receipt re-executed")
			}
			checkBlocked()
			continue
		}
		for range 2 {
			if _, err := sidecar.Exchange(ctx, connector.Call{Account: account, Receipt: &connector.Receipt{ID: w.ID, Outcome: "completed"}}); err != nil {
				t.Fatal(err)
			}
		}
		if f.snapshot().Requests[0].Delivery != "completed" || poll(account) != nil {
			t.Fatal("receipt not final")
		}
	}
	if err := s.expireConnectors(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.snapshot().Requests {
		if r.Delivery == "unknown" {
			w := f.do(WorkChange{Action: "checked_write", Target: r.ID}, nil)
			for _, v := range w.Requests {
				if v.ID == r.ID && (!v.Checked || v.Delivery != "unknown") {
					t.Fatal("receipt rewritten")
				}
			}
			if poll(account) != nil {
				t.Fatal("review replayed the write")
			}
		}
	}
	checkBrief(t, f, account)
	checkWakeBatch(t, f, client)
	checkAutonomous(t, f)
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", 100, 100)
	s.schedule.DailyUpdates = 100 // Earlier scenarios already spent part of this installation's notice allowance.
	// Bind the exact observed version to an approved external change.
	sidecar = connect("connector_homeassistant")
	account = connector.Account{ID: "homeassistant", User: "https://home.example.org / owner"}
	account.Resources = []connector.Resource{{ID: "light.desk", State: "off", Version: "1712345678.1", Writable: true}}
	account.Operations = []string{"update_light"}
	// Cross the NATS default single-message size and the workspace prompt budget.
	for i := range 8000 {
		account.Resources = append(account.Resources, connector.Resource{ID: "sensor.room_" + strconv.Itoa(i), State: strings.Repeat("a", 96), Version: "100"})
	}
	if poll(account) != nil {
		t.Fatal("unexpected action during discovery")
	}
	discovered := f.send("", "Which sensor comes last?")
	page, err := discovered.connectors[0].Search(turn.SnapshotQuery{Query: "room 7999"})
	if err != nil || page.Total != 1 || page.Entities[0].ID != "sensor.room_7999" {
		t.Fatal("large home snapshot", err)
	}
	for _, line := range discovered.history {
		if strings.Contains(line.Body, "sensor.room_7999") {
			t.Fatal("device inventory leaked into prompt")
		}
	}
	f.complete(discovered, "The last sensor is room 7999.")
	account.Resources = account.Resources[:1]
	if poll(account) != nil {
		t.Fatal("unexpected resource write")
	}
	watchJob := f.send("", "Watch the desk light")
	watchJob.proposals = []agenttools.Proposal{{Tool: "create_watch", Title: "Desk light on", Conditions: []string{"light.desk = on"}}}
	f.complete(watchJob, "Watch created.")
	w := f.snapshot().Watches[0]
	account.Resources[0].State = "on"
	poll(account)
	poll(account)
	if f.snapshot().Watches[0].Last == nil {
		t.Fatal("no match")
	}
	rules := f.snapshot().Notifications
	if len(rules) == 0 {
		t.Fatal("missing watch feedback")
	}
	f.do(WorkChange{Action: "notification_feedback", Target: rules[0].ID, Status: "quiet"}, nil)
	if pref := f.snapshot().Notifications[0]; pref.Choice != "quiet" || !pref.Preference {
		t.Fatal("missing preference")
	}
	f.do(WorkChange{Action: "edit_watch", Target: w.ID, Rev: w.Rev, Title: "Desk light", Answer: "light.desk = off", Status: "10s"}, nil)
	f.do(WorkChange{Action: "delete_watch", Target: w.ID, Rev: w.Rev + 1}, nil)
	account.Resources[0].State = "off"
	poll(account)
	j := f.send("", "Set the desk light to half brightness")
	if len(j.connectors) != 2 || j.connectors[0].ID != "homeassistant" || len(j.connectors[0].Resources) != 1 || j.connectors[0].Resources[0].Version != "1712345678.1" {
		t.Fatal("missing observed resource", j.connectors)
	}
	j.proposals = []agenttools.Proposal{{Tool: "connector_write", Integration: "homeassistant", Operation: "update_light", Destination: "light.desk", Detail: "50%"}}
	f.complete(j, "Review the light change.")
	card := f.snapshot().Requests[0]
	if poll(account) != nil {
		t.Fatal("premature write")
	}
	f.do(WorkChange{Action: "confirm_write", Target: card.ID, Digest: card.Digest}, nil)
	account.Resources[0].Version = "1712345680.2"
	if w := poll(account); w != nil || f.snapshot().Requests[0].Delivery != "expired" {
		t.Fatal("approved version changed", w)
	}
	if card.Before != "off" {
		t.Fatal("missing before state")
	}
	if _, err := sidecar.Exchange(ctx, connector.Call{Account: account, Receipt: &connector.Receipt{ID: card.ID, Outcome: "failed", Reason: "changed"}}); err != nil {
		t.Fatal(err)
	}
	retry := f.do(WorkChange{Action: "retry_home", Target: card.ID}, nil).Requests[0]
	f.do(WorkChange{Action: "retry_home", Target: card.ID}, ErrWorkChanged)
	if retry.ID == card.ID || retry.Delivery != "pending" || poll(account) != nil {
		t.Fatal("retry bypassed approval")
	}
	f.do(WorkChange{Action: "confirm_write", Target: retry.ID, Digest: retry.Digest}, nil)
	if w := poll(account); w == nil || w.Version != "1712345680.2" {
		t.Fatal("stale retry")
	}
	if _, err := sidecar.Exchange(ctx, connector.Call{Account: account, Receipt: &connector.Receipt{ID: retry.ID, Outcome: "completed", Reason: "verified", Observed: "on (50%)"}}); err != nil {
		t.Fatal(err)
	}
	if f.snapshot().Requests[0].Observed != "on (50%)" {
		t.Fatal("missing state confirmation")
	}
	account.Resources = []connector.Resource{{ID: "climate.office", State: "heat", Version: "12", Writable: true, Actions: []string{"set_temperature"}}}
	account.Operations = []string{"update_entity"}
	if poll(account) != nil {
		t.Fatal("unexpected control")
	}
	j = f.send("", "Set the office to 21")
	j.proposals = []agenttools.Proposal{{Tool: "connector_write", Integration: "homeassistant", Operation: "update_entity", Destination: "climate.office", Title: "set_temperature", Detail: `{"temperature":21}`}}
	f.complete(j, "Review the temperature.")
	card = f.snapshot().Requests[0]
	if poll(account) != nil {
		t.Fatal("unapproved control")
	}
	f.do(WorkChange{Action: "confirm_write", Target: card.ID, Digest: card.Digest}, nil)
	if w := poll(account); w == nil || w.Version != "12" || w.Title != "set_temperature" || w.Body != `{"temperature":21}` {
		t.Fatal("control mismatch", w)
	}
	if _, err := s.Activity(ctx); err != nil {
		t.Fatal(err)
	}
	t.Run("independent daily budgets", func(t *testing.T) { checkDailyBudgets(t, workspaceFixture{t, ctx, s, chatID}, client) })
	t.Run("smart updates", func(t *testing.T) { checkSmartUpdates(t, workspaceFixture{t, ctx, s, chatID}) })
	t.Run("triage", func(t *testing.T) { checkTriage(t, ctx, s, worker, connect("triage"), client) })
	t.Run("durable", func(t *testing.T) { checkDurableEvents(t, ctx, s, worker, sidecar, account) })
	t.Run("large checkpoint", func(t *testing.T) {
		reader := connect("connector_demo")
		a := connector.Account{ID: "demo", User: "large-reader"}
		for i := range 5000 {
			a.Resources = append(a.Resources, connector.Resource{ID: "item:" + strconv.Itoa(i), State: strings.Repeat("x", 160), Version: strings.Repeat("1", 64)})
		}
		_, err := reader.Exchange(ctx, connector.Call{Account: a, Read: &connector.Read{Status: "baseline", At: time.Now(), Next: "initial"}})
		if err != nil {
			t.Fatal(err)
		}
		a.Resources = nil
		r, err := reader.Exchange(ctx, connector.Call{Account: a, Resume: true})
		if err != nil || r.Checkpoint == nil || len(r.Checkpoint.Resources) != 5000 || r.Checkpoint.Resources[4999].ID != "item:4999" {
			t.Fatal("incomplete account checkpoint", err)
		}
	})
}

// Place a topic search beside a real reminder. Only the reminder belongs
// on the Main Chat agenda, even when both are due at the same time.
func seedBriefResearch(t *testing.T, f workspaceFixture, due time.Time) string {
	t.Helper()
	var id string
	err := f.store.db.QueryRow(f.ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
 SELECT gen_random_uuid(),id,'research','Compare station hotels','once','UTC',$1,$1 FROM topics
 WHERE state='active' AND in_workspace AND codex_visible AND NOT is_chat ORDER BY id LIMIT 1 RETURNING id::text`, due).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func checkBrief(t *testing.T, f workspaceFixture, account connector.Account) {
	ctx, s := f.ctx, f.store
	s.schedule = overnightPolicy()
	j := f.send("", "Save a notification preference")
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Section: "delivery", Detail: "Leave light changes for the morning."}}
	f.complete(j, "Saved.")
	var sent []string
	drain := func() {
		for range 3 {
			if err := s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome { sent = append(sent, a.Kind); return push.Sent }); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := range 2 {
		j = f.send("", "Prepare a change for review")
		j.proposals = []agenttools.Proposal{{Tool: "connector_write", Operation: "create_message", Integration: "demo", Destination: "room:42", Detail: "Draft"}}
		f.complete(j, "Review in chat.")
		if i == 0 {
			f.do(WorkChange{Action: "decline", Target: f.snapshot().Requests[0].ID}, nil)
		}
	}
	// Two reminders share a single brief and keep their original links.
	j = f.send("", "Remind me")
	j.proposals = []agenttools.Proposal{{Tool: "schedule_reminder", At: "1m", Detail: "First reminder"}, {Tool: "schedule_reminder", At: "2m", Detail: "Second reminder"}}
	f.complete(j, "Reminders set")
	for range 2 {
		if _, err := s.dispatch(ctx, time.Now().Add(4*time.Minute), true); err != nil {
			t.Fatal(err)
		}
	}
	run := func(response, want string) {
		t.Helper()
		if _, err := s.Exchange(ctx, connector.Call{Account: account, Event: &connector.Event{ID: newID(), Text: "Night event"}}); err != nil {
			t.Fatal(err)
		}
		job := f.run(t, time.Now(), true)
		s.Process(ctx, job, "demo", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Connector || r.Tools || len(r.History) != 1 || r.Recall == nil || strings.Contains(r.History[0].Body, "Leave light changes") || !strings.Contains(r.History[0].Body, `"quietHours":true`) || !strings.Contains(r.History[0].Body, `"initiative":`) {
				t.Fatal("wrong decision context")
			}
			return turn.Answer{Final: response}, nil
		}, nil)
		var state string
		if err := s.db.QueryRow(ctx, "SELECT state FROM connector_events WHERE id=$1", job.id).Scan(&state); err != nil || state != want {
			t.Fatal("wake outcome", state, err)
		}
	}
	run(`{"decision":"silent","summary":""}`, "silent")
	run(`{"decision":"notify","summary":"Desk lamp on."}`, "deferred")
	run(`{"decision":"background","summary":"Sensor online."}`, "deferred")
	run(`{"decision":"urgent","urgency":"claimed","summary":"Delivery arrived."}`, "deferred")
	if err := s.morningBrief(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	drain()
	if len(sent) != 0 {
		t.Fatal("quiet alerts", sent)
	}
	run(`{"decision":"urgent","urgency":"immediate_safety","summary":"Alarm active."}`, "delivered")
	drain()
	if len(sent) != 1 || sent[0] != "urgent" {
		t.Fatal("urgent alert", sent)
	}
	taskID := newID()
	f.do(WorkChange{Action: "create_task", Title: "Follow up at noon", CommandID: taskID}, nil)
	// The scheduling scenarios share this database and advance the worker clock.
	// Exercise a new local day after the latest committed planning section.
	var morning time.Time
	if err := s.db.QueryRow(ctx, "SELECT greatest(current_date,last_brief)+1 FROM chat_automation").Scan(&morning); err != nil {
		t.Fatal(err)
	}
	morning = time.Date(morning.Year(), morning.Month(), morning.Day(), 8, 1, 0, 0, time.UTC)
	j = f.send("", "Remind me about check-in")
	j.proposals = []agenttools.Proposal{{Tool: "schedule_reminder", Detail: "Hotel check-in", At: "2m"}}
	f.complete(j, "Scheduled")
	var upcoming string
	if err := s.db.QueryRow(ctx, "UPDATE chat_schedules SET due_at=$1 WHERE detail='Hotel check-in' RETURNING id::text", morning.Add(2*time.Hour)).Scan(&upcoming); err != nil {
		t.Fatal(err)
	}
	search := seedBriefResearch(t, f, morning.Add(2*time.Hour))
	day := NewStore(s.db, SchedulePolicy{zone: time.UTC}, nil)
	var firstBrief string
	for range 2 {
		if err := day.morningBrief(ctx, morning); err != nil {
			t.Fatal(err)
		}
		rows := f.history(f.chat)
		id := rows[len(rows)-1].ID
		if firstBrief != "" && id != firstBrief {
			t.Fatal("duplicate brief")
		}
		firstBrief = id
		day = NewStore(s.db, SchedulePolicy{zone: time.UTC}, nil)
	}
	var released, approvals int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE kind='reminder'),count(*) FILTER(WHERE kind='approval')
		FROM notice_decisions WHERE outcome='deferred' AND released_at IS NOT NULL AND message_id=$1`, firstBrief).Scan(&released, &approvals); err != nil || released != 2 || approvals != 1 {
		t.Fatal("wrong reminders or approvals in brief", released, approvals, err)
	}
	if err := day.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome { sent = append(sent, a.Kind); return push.Sent }); err != nil {
		t.Fatal(err)
	}
	rows := f.history(f.chat)
	last := rows[len(rows)-1].Body
	links := rows[len(rows)-1].BriefLinks
	var upcomingLinked bool
	found := false
	for _, link := range links {
		if link.ID == search {
			t.Fatal("topic research card in morning brief")
		}
		if link.ID == upcoming && link.Kind == "upcoming" {
			upcomingLinked = true
		}
		if link.ID == taskID && link.Kind == "task" {
			found = true
		}
	}
	if !upcomingLinked || !strings.Contains(last, "Hotel check-in") || !strings.Contains(last, "10:01") || !strings.Contains(last, "Follow up at noon") || strings.Contains(last, "Compare station hotels") {
		t.Fatal("missing agenda", last, links)
	}
	f.do(WorkChange{Action: "cancel_schedule", Target: search, Rev: 1}, nil)
	if _, err := s.db.Exec(ctx, "UPDATE chat_schedules SET cancelled=true,due_at=NULL WHERE id=$1", upcoming); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("missing planning link", links)
	}
	if !strings.Contains(last, "One action needs") || len(rows[len(rows)-1].ScheduleLinks) != 2 || len(sent) != 2 || sent[1] != "brief" || !strings.Contains(last, "Desk lamp on.") || !strings.Contains(last, "Sensor online.") || strings.Contains(last, "Alarm active.") {
		t.Fatal("morning brief", last, sent)
	}

	f.do(WorkChange{Action: "decline", Target: f.snapshot().Requests[0].ID}, nil)
	doc := f.send("", "Please make a packing list")
	doc.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Packing list", Detail: "# Essentials\n\n- Passport"}}
	f.complete(doc, "Saved.")
	rows = f.history(f.chat)
	if docs := rows[len(rows)-1].Documents; len(docs) != 1 || docs[0].Title != "Packing list" || docs[0].Body != "" {
		t.Fatal("document metadata", docs)
	}
	memory, err := readMemory(ctx, s.db, f.chat)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(MemoryChange{ChatID: f.chat, Version: memory.Version, Action: "forget", ID: memory.Notes[len(memory.Notes)-1].ID})
	if _, err = s.ChangeMemory(ctx, raw); err != nil {
		t.Fatal(err)
	}
}

func checkDailyBudgets(t *testing.T, f workspaceFixture, client connector.Client) {
	s, ctx := f.store, f.ctx
	activity := func() *Activity {
		t.Helper()
		p, err := s.Activity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return p.Activity
	}
	before := activity()
	j := f.send("", "Schedule two budget checks")
	j.proposals = []agenttools.Proposal{
		{Tool: "schedule_followup", Detail: "First budget check", At: "1m"},
		{Tool: "schedule_followup", Detail: "Second budget check", At: "2m"},
		{Tool: "schedule_reminder", Detail: "Budget reminder", At: "1m"},
	}
	f.complete(j, "Scheduled")
	if _, err := s.db.Exec(ctx, "UPDATE chat_schedules SET due_at=now() WHERE detail IN ('First budget check','Second budget check','Budget reminder')"); err != nil {
		t.Fatal(err)
	}
	if err := client.Publish(ctx, connector.Event{ID: newID(), Text: "New connector change"}); err != nil {
		t.Fatal(err)
	}

	// Leave exactly one scheduled check and no connector checks.
	s.schedule.scheduleLimit = before.ScheduleRuns + 1
	s.schedule.connectorLimit = 0
	now := time.Now()
	scheduled := f.run(t, now, true)
	if !scheduled.scheduled {
		t.Fatal("connector cap blocked the schedule")
	}
	f.complete(scheduled, "NO_UPDATE")
	f.run(t, now, false)
	if _, err := s.dispatch(ctx, now, true); err != nil {
		t.Fatal(err)
	}
	if a := activity(); a.ScheduleRuns != a.ScheduleLimit || a.ConnectorRuns != before.ConnectorRuns || a.ConnectorLimit != 0 || a.PendingWakes != 1 {
		t.Fatal("unexpected usage after schedule", a.ScheduleRuns, a.ConnectorRuns, a.PendingWakes)
	}
	// Even with another due schedule, allow just the queued change.
	s.schedule.connectorLimit = -1
	event := f.run(t, now, true)
	if !event.event {
		t.Fatal("schedule cap blocked the connector")
	}
	s.Process(ctx, event, "demo", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: `{"decision":"silent"}`}, nil
	}, nil)
	f.run(t, now, false)
	a := activity()
	if a.ScheduleRuns != before.ScheduleRuns+1 || a.ConnectorRuns != before.ConnectorRuns+1 || a.PendingWakes != 0 || a.ConnectorLimit != -1 || a.Received == 0 {
		t.Fatal("wrong split or aggregate", a.ScheduleRuns, a.ConnectorRuns, a.PendingWakes)
	}
	// Raising only the scheduled limit releases the waiting occurrence
	// without disturbing the connector count or the restart fixture.
	s.schedule.scheduleLimit++
	remaining := f.run(t, now, true)
	if !remaining.scheduled {
		t.Fatal("missing deferred scheduled check")
	}
	f.complete(remaining, "NO_UPDATE")
	f.run(t, now, false)
	var reminders int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM chat_schedule_runs r JOIN notice_decisions n ON n.source_id=r.id 
	WHERE detail='Budget reminder' AND turn_id IS NULL AND n.kind='reminder'`).Scan(&reminders); err != nil || reminders != 1 {
		t.Fatal("free reminder", reminders, err)
	}
}

func checkSmartUpdates(t *testing.T, f workspaceFixture) {
	s, ctx := f.store, f.ctx
	original := s.schedule
	defer func() { s.schedule = original }()
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", 1000, 1000)
	s.schedule.DailyUpdates = 100
	exchange := func(a connector.Account, e *connector.Event) {
		t.Helper()
		result, err := s.Exchange(ctx, connector.Call{Account: a, Event: e})
		if err != nil || result.Write != nil {
			t.Fatal("unexpected exchange", result, err)
		}
	}
	publish := func(a connector.Account, at time.Time, priority bool) {
		r := a.Resources[0]
		exchange(a, &connector.Event{ID: newID(), Text: "change", Items: []connector.Observation{{ID: newID(), Text: r.State, At: at, Version: r.Version, Resource: r.ID, Priority: priority}}})
	}
	classify := func(j *Job) {
		s.Process(ctx, j, "fixture", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{Final: `{"decision":"notify","summary":"Update to review."}`}, nil
		}, nil)
	}
	ha := connector.Account{ID: "homeassistant", User: "flat", Resources: []connector.Resource{{ID: "sensor.desk", Version: "1", State: "up"}}}
	exchange(ha, nil)
	j := f.send("", "Save routine updates for my Sunday brief")
	j.proposals = []agenttools.Proposal{{Tool: "set_delivery", Integration: ha.ID, Destination: "all", Status: "sunday"}}
	f.complete(j, "Saved.")
	rules := f.snapshot().Rules
	if len(rules) != 1 || rules[0].Delivery != "sunday" {
		t.Fatal(rules)
	}
	now := time.Now()
	publish(ha, now.Add(-time.Minute), false)
	ha.Resources[0].Version = "2"
	ha.Resources[0].State = "down"
	publish(ha, now, false)
	j = f.run(t, now, true)
	if len(j.events) != 1 || j.events[0].Rule != "sunday" || j.events[0].Text != "down" {
		t.Fatal(j.events)
	}
	classify(j)
	a, err := s.Activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range a.Activity.Items {
		if item.ID == j.id && item.Details != nil && item.Details.GroupSize == 1 && item.Details.Reason == "sunday" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing activity classification details")
	}
	var release time.Time
	if err := s.db.QueryRow(ctx, "SELECT release_at FROM brief_items WHERE source_id=$1", j.id).Scan(&release); err != nil || release.UTC().Weekday() != time.Sunday {
		t.Fatal("Sunday release", err, release)
	}
	f.do(WorkChange{Action: "dismiss_update", Target: j.id}, nil)
	f.do(WorkChange{Action: "edit_delivery", Target: rules[0].ID, Rev: rules[0].Rev, Status: "important_sunday"}, nil)
	ha.Resources[0].Version = "3"
	publish(ha, now.Add(time.Second), true)
	// Leave one check after exhausting the routine allowance.
	s.schedule.connectorLimit = -1
	j = f.run(t, now, true)
	if j.events[0].Rule != "important_sunday" {
		t.Fatal("mixed rule missing")
	}
	classify(j)
	var delivered bool
	if err := s.db.QueryRow(ctx, "SELECT state='delivered' AND priority FROM connector_events WHERE id=$1", j.id).Scan(&delivered); err != nil || !delivered {
		t.Fatal("priority delivery", err)
	}
	s.schedule.connectorLimit = -1
	f.do(WorkChange{Action: "edit_delivery", Target: rules[0].ID, Rev: rules[0].Rev, Status: "default"}, ErrWorkChanged)
	f.do(WorkChange{Action: "edit_delivery", Target: rules[0].ID, Rev: rules[0].Rev + 1, Status: "default"}, nil)
	ha.Resources[0].ID = "sensor.feedback"
	for i := range 5 {
		ha.Resources[0].Version = "feedback" + strconv.Itoa(i)
		publish(ha, now.Add(time.Duration(i+2)*time.Second), i == 3)
		j = f.run(t, now, true)
		classify(j)
		var reason string
		if err := s.db.QueryRow(ctx, "SELECT reason FROM connector_events WHERE id=$1", j.id).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			visible := false
			for _, r := range f.snapshot().Notifications {
				if r.Label == "sensor.feedback" && r.Preference && r.Learned {
					visible = true
				}
			}
			if !visible {
				t.Fatal("missing learned preference")
			}
		}
		if i == 2 && reason != "learned_brief" || i != 2 && reason != "timely" {
			t.Fatal("adaptive delivery", i, reason)
		}
		if i < 2 {
			f.do(WorkChange{Action: "dismiss_update", Target: j.id}, nil)
		}
		if i == 3 {
			f.do(WorkChange{Action: "notification_feedback", Target: j.id, Status: "helpful"}, nil)
		}
	}
	deliveredID := j.id
	less := f.do(WorkChange{Action: "notification_feedback", Target: j.id, Status: "less"}, nil)
	for _, notice := range less.Notifications {
		if notice.ID != j.id {
			continue
		}
		change := WorkChange{Action: "rate_update", Target: j.id, Status: "helpful", Rev: notice.RatingRev}
		updated := f.do(change, nil)
		f.do(change, ErrWorkChanged)
		for _, n := range updated.Notifications {
			if n.ID == notice.ID && (n.Choice != "less" || n.Rating != "helpful" || n.RatingRev <= notice.RatingRev) {
				t.Fatal("rating changed a delivery rule", n.Choice)
			}
		}
	}
	var revision int64
	for _, r := range less.Notifications {
		if r.ID == j.id && r.Preference && r.Choice == "less" {
			revision = r.Revision
		}
	}
	if revision == 0 {
		t.Fatal("missing explicit revision")
	}
	ha.Resources[0].Version = "slower"
	publish(ha, now.Add(10*time.Second), false)
	j = f.run(t, now, true)
	classify(j)
	var slow bool
	if err := s.db.QueryRow(ctx, "SELECT state='deferred' AND reason='frequency' FROM connector_events WHERE id=$1", j.id).Scan(&slow); err != nil || !slow {
		t.Fatal("frequency limit", err)
	}
	f.do(WorkChange{Action: "notification_feedback", Target: j.id, Rev: revision + 1, Status: "reset"}, ErrWorkChanged)
	f.do(WorkChange{Action: "notification_feedback", Target: j.id, Rev: revision, Status: "reset"}, nil)
	// A new preference or reset must not rewrite a past delivery decision.
	var preserved bool
	if err := s.db.QueryRow(ctx, `SELECT policy->>'classification'='notify' AND policy->>'preference'='helpful'
        AND policy->>'quiet'='false' FROM notice_decisions WHERE source_id=$1`, deliveredID).Scan(&preserved); err != nil || !preserved {
		t.Fatal("delivery explanation lost its original policy", err)
	}
	ha.Resources[0].Version = "reset-frequency"
	publish(ha, now.Add(11*time.Second), false)
	j = f.run(t, now, true)
	if j.events[0].Signals.Dismissed != 0 || j.events[0].Preference != "" {
		t.Fatal("failed to reset learned history")
	}
	classify(j)
	linear := connector.Account{ID: "linear", User: "me", Operations: []string{"create_comment"}, Resources: []connector.Resource{{ID: "APP-5", State: "started In progress · Rename", Version: "issue1", Writable: true}}}
	exchange(linear, nil)
	github := connector.Account{ID: "github", User: "me/repo", Resources: []connector.Resource{{ID: "me/repo#7", State: "pull request merged · APP-5 Rename", Version: "pr1"}}}
	publish(github, now, false)
	j = f.run(t, now, true)
	if len(j.events) != 1 || !strings.Contains(j.events[0].Related, "APP-5") {
		t.Fatal("missing link", j.events)
	}
	classify(j)
	var offer bool
	for _, n := range f.snapshot().Notifications {
		if n.ID == j.id && n.CanDraft && n.Related == "APP-5" && strings.Contains(n.Evidence, "Rename") {
			offer = true
		}
	}
	if !offer {
		t.Fatal("missing comment offer")
	}
	action := WorkChange{Action: "draft_comment", Target: j.id}
	linear.Resources[0].Version = "issue2"
	exchange(linear, nil)
	f.do(action, ErrWorkChanged)
	linear.Resources[0].Version = "issue1"
	exchange(linear, nil)
	w := f.do(action, nil)
	f.do(action, ErrWorkChanged)
	exchange(linear, nil)
	if len(w.Requests) == 0 || !strings.Contains(w.Requests[0].Proposal.Detail, "was merged") || w.Requests[0].Proposal.Destination != "APP-5" || w.Requests[0].State != "pending" {
		t.Fatal("missing review")
	}
	f.do(WorkChange{Action: "decline", Target: w.Requests[0].ID}, nil)
	exchange(linear, nil)
	google := connector.Account{ID: "google", User: "me@example.org", Operations: []string{"create_email"}, Resources: []connector.Resource{
		{ID: "mail:one", Version: "v1", State: "studio@example.org · Confirmed for Wednesday"}, {ID: "calendar:one", Version: "v2", State: "Studio Thursday"},
	}}
	publish(google, now, false)
	j = f.run(t, now, true)
	if len(j.events) != 1 || !strings.Contains(j.events[0].Related, "Studio Thursday") {
		t.Fatal("missing calendar evidence", j.events)
	}
	s.Process(ctx, j, "fixture", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: `{"decision":"notify","summary":"The dates disagree.","why":"The studio confirmed Wednesday, your calendar says Thursday.","reply":"Is Thursday available?"}`}, nil
	}, nil)
	exchange(google, nil) // cannot claim pending email
	w = f.snapshot()
	if len(w.Requests) == 0 || w.Requests[0].Proposal.Destination != "studio@example.org" || w.Requests[0].Proposal.Detail != "Is Thursday available?" || w.Requests[0].Delivery != "pending" {
		t.Fatal("missing pending email", w.Requests)
	}
	google.Resources[1].Version = "changed"
	exchange(google, nil)
	f.do(WorkChange{Action: "confirm_write", Target: w.Requests[0].ID, Digest: w.Requests[0].Digest}, ErrWorkChanged)
	f.do(WorkChange{Action: "decline", Target: w.Requests[0].ID}, ErrWorkChanged)
	exchange(google, nil)
	f.do(WorkChange{Action: "notification_feedback", Target: j.id, Status: "helpful"}, nil)
	google.Resources[0].ID = "mail:two"
	publish(google, now.Add(time.Second), false)
	j = f.run(t, now, true)
	if len(j.events) != 1 || j.events[0].Preference != "helpful" || j.events[0].Signals.Declined != 0 || j.events[0].Signals.Occurrences != 2 {
		t.Fatal("sender feedback", j.events)
	}
	classify(j)
	query := f.send("", "Look for a meeting")
	s.Process(ctx, query, "fixture", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Google || r.Lookup == nil {
			t.Fatal("Google search unavailable")
		}
		page, err := r.Lookup(turn.SnapshotQuery{Source: "google", Query: "calendar"})
		if err != nil || page.Total != 1 || page.Entities[0].ID != "calendar:one" {
			t.Fatal("calendar search", page, err)
		}
		return turn.Answer{Final: "Thursday."}, nil
	}, nil)

	ha.Resources = append(ha.Resources, connector.Resource{ID: "zone.home", State: "0", Version: "away"})
	exchange(ha, nil)
	google.Resources[0] = connector.Resource{ID: "mail:parcel", Version: "box", State: "parcel@example.org · Your package was delivered"}
	publish(google, now, false)
	j = f.run(t, now, true)
	if len(j.events) != 1 || !strings.Contains(j.events[0].Related, "zone.home") || strings.Contains(j.events[0].Related, "Calendar") {
		t.Fatal("occupancy evidence", j.events)
	}
	ha.Resources[1].Version = "returned"
	ha.Resources[1].State = "1"
	exchange(ha, nil)
	classify(j)
	var stale bool
	if err := s.db.QueryRow(ctx, "SELECT state='silent' AND reason='superseded' FROM connector_events WHERE id=$1", j.id).Scan(&stale); err != nil || !stale {
		t.Fatal("outdated occupancy", err)
	}

	reminder := f.send("", "Remind me tomorrow")
	reminder.proposals = []agenttools.Proposal{{Tool: "schedule_reminder", Detail: "Studio check-in", At: "24h"}}
	f.complete(reminder, "I’ll remind you tomorrow.")
	today := time.Now().UTC()
	evening := time.Date(today.Year(), today.Month(), today.Day(), 18, 0, 0, 0, time.UTC)
	tomorrow := evening.AddDate(0, 0, 1).Format(time.DateOnly)
	search := seedBriefResearch(t, f, evening.AddDate(0, 0, 1))
	google.Resources[1].State = tomorrow + "T13:00:00Z – " + tomorrow + "T14:00:00Z busy · Studio visit"
	google.Resources[1].Version = "today"
	exchange(google, nil)
	for i := range 2 {
		if err := s.eveningBrief(ctx, evening.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	work := f.snapshot()
	for _, schedule := range work.Schedules {
		if schedule.Detail == "Studio check-in" || schedule.ID == search {
			f.do(WorkChange{Action: "cancel_schedule", Target: schedule.ID, Rev: schedule.Rev}, nil)
		}
	}
	for _, h := range work.Highlights {
		if h.Kind == "evening" && strings.Contains(h.Body, "Compare station hotels") {
			t.Fatal("topic research in evening brief")
		}
		if h.Kind == "evening" && strings.Contains(h.Body, "Studio check-in") && strings.Contains(h.Body, "13:00  Studio visit") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one evening digest with tomorrow's reminder, got %d", count)
	}
}

func TestReferencedIssue(t *testing.T) {
	for title, want := range map[string]string{"[ENG-42] fix ENG-42": "ENG-42", "APP-1 and APP-2": "", "no key": "", "APP-42x": ""} {
		if got := referencedIssue(title); got != want {
			t.Errorf("%s got %q", title, got)
		}
	}
}

func checkDurableEvents(t *testing.T, ctx context.Context, s *Store, worker, sidecar *bus.Bus, a connector.Account) {
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	a.User = "durable-owner"
	a.Resources = []connector.Resource{{ID: "r", Version: "v1", State: "working"}}
	if _, err := s.Exchange(ctx, connector.Call{Account: a}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	start := func(ingest bus.Ingest) context.CancelFunc {
		live, stop := context.WithCancel(ctx)
		go func() { done <- worker.ServeEvents(live, ingest) }()
		return stop
	}
	wait := func(test func() bool) {
		t.Helper()
		for !test() {
			select {
			case err := <-done:
				t.Fatal("ingest exited", err)
			case <-ctx.Done():
				t.Fatal("ingestion timed out")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	stop := start(s.Ingest)
	c := connector.Client{Account: a, Exchange: sidecar.Deliver}
	first := connector.Event{ID: newID(), Text: "initial"}
	wait(func() bool { return c.Publish(ctx, first) == nil })
	count := func() int {
		var n int
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connector_events WHERE connector=$1 AND account=$2", a.ID, a.User).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	wait(func() bool { return count() == 1 })
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Only NATS is listening. Accept all three paths while ingest is offline.
	o := connector.Event{ID: newID(), Text: "group"}
	for i := range 3 {
		o.Items = append(o.Items, connector.Observation{ID: newID(), Resource: "r", Version: strconv.Itoa(i), At: time.Now(), Text: "observation", Priority: i == 1, Critical: i == 2})
	}
	for range 2 {
		if err := c.Publish(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if count() != 1 {
		t.Fatal("bypassed durable ingest")
	}
	retry := make(chan struct{}, 2)
	stop = start(func(ctx context.Context, account connector.Account, e connector.Event, at time.Time) error {
		if len(account.Resources) != 0 || len(account.Operations) != 0 {
			return ErrWorkInvalid
		}
		if err := s.Ingest(ctx, account, e, at); err != nil {
			return err
		}
		if e.ID == o.Items[0].ID {
			retry <- struct{}{}
			if len(retry) == 1 {
				return context.DeadlineExceeded
			}
		}
		return nil
	})
	wait(func() bool { return count() == 4 && len(retry) == 2 })
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := s.db.QueryRow(ctx, `SELECT count(*)=4 AND count(*) FILTER (WHERE critical)=1 AND count(*) FILTER (WHERE priority)=2 AND
 (SELECT resources->0->>'version'='v1' FROM connector_accounts WHERE id=$1) FROM connector_events WHERE connector=$1 AND account=$2`, a.ID, a.User).Scan(&ok); err != nil || !ok {
		t.Fatal("bad replay", err)
	}

	// A turn in an ingestion handler can have more events already fetched
	// from JetStream behind it. Never strand those until the 30s AckWait.
	firstInHandler := make(chan struct{})
	stop = start(func(call context.Context, _ connector.Account, _ connector.Event, _ time.Time) error {
		close(firstInHandler)
		<-call.Done()
		return call.Err()
	})
	const burst = 8
	for i := range burst {
		if err := c.Publish(ctx, connector.Event{ID: newID(), Text: "during restart"}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			select {
			case <-firstInHandler:
			case <-ctx.Done():
				t.Fatal("no delivery before shutdown")
			}
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	stop = start(s.Ingest)
	wait(func() bool { return count() == 4+burst })
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func checkToolPush(t *testing.T, ctx context.Context, s *Store, chatID string) {
	prev := s.Approvals
	defer func() { s.Approvals = prev }()
	now := s.schedule.now()
	first, second := NewApprovalID(), NewApprovalID()
	items := []ToolApproval{
		{ID: first, Topic: chatID, State: "pending", Expires: now.Add(10 * time.Minute)},
		{ID: second, Topic: chatID, State: "pending", Expires: now.Add(10 * time.Minute)},
		{ID: newID(), Topic: chatID, State: "pending", Expires: now.Add(-time.Second)},
		{ID: newID(), Topic: chatID, State: "denied", Expires: now.Add(time.Minute)},
	}
	s.Approvals = func(context.Context) []ToolApproval { return items }
	seen := map[string]int{}
	pending := approvalDelivery{}
	for range 4 {
		err := pending.sendOne(ctx, s, func(_ context.Context, a push.Alert) push.Outcome {
			if a.ChatID != chatID || a.TopicID != chatID || a.Kind != "tool" {
				t.Fatal("missing approval route")
			}
			seen[a.ReviewID]++
			return push.Sent
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || seen[first] != 1 || seen[second] != 1 {
		t.Fatal("wrong per-action alert count", seen)
	}
	// One completed conversational turn produces one push, even after restart.
	var origin string
	if err := s.db.QueryRow(ctx, `SELECT message_id::text FROM chat_entries WHERE state='completed' LIMIT 1`).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		items[i].Origin = origin
	}
	sent := 0
	for range 2 {
		fresh := approvalDelivery{}
		if err := fresh.sendOne(ctx, s, func(context.Context, push.Alert) push.Outcome { sent++; return push.Sent }); err != nil {
			t.Fatal(err)
		}
	}
	if sent != 1 {
		t.Fatal("group alerts", sent)
	}
	items = nil
	if err := pending.sendOne(ctx, s, nil); err != nil || len(pending) != 0 {
		t.Fatal("did not clear completed review", err)
	}
}
