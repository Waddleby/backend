package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"slices"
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
	account := connector.Account{ID: "demo", User: "workspace:owner"}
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
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	job, err := s.dispatch(ctx, time.Now(), false)
	if err != nil || job == nil || !job.event {
		t.Fatal("event claim", err, job)
	}
	s.Process(ctx, job, func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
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
	poll := func(a connector.Account) {
		t.Helper()
		if _, err := sidecar.Exchange(ctx, connector.Call{Account: a}); err != nil {
			t.Fatal(err)
		}
	}
	wrong := account
	wrong.User = "workspace:someone-else"
	if _, err := sidecar.Exchange(ctx, connector.Call{Account: wrong, Heartbeat: true}); err == nil {
		t.Fatal("a different user took over the account")
	}
	poll(account)
	if err := s.expireConnectors(ctx); err != nil {
		t.Fatal(err)
	}
	checkBrief(t, f, account)
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	sidecar = connect("connector_homeassistant")
	account = connector.Account{ID: "homeassistant", User: "https://home.example.org / owner"}
	account.Resources = []connector.Resource{{ID: "light.desk", State: "off", Version: "1712345678.1"}}
	poll(account)
	t.Run("independent daily budgets", func(t *testing.T) { checkDailyBudgets(t, workspaceFixture{t, ctx, s, chatID}, client) })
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
	t.Run("a device that is no longer shared", func(t *testing.T) {
		at := time.Now()
		o := connector.Observation{ID: newID(), Resource: "lock.front", Version: "1", At: at, Text: "The front door was unlocked."}
		if _, err := s.Exchange(ctx, connector.Call{Account: account, Event: &connector.Event{ID: o.ID, Text: o.Text, Items: []connector.Observation{o}}}); err != nil {
			t.Fatal(err)
		}
		waits, err := s.Exchange(ctx, connector.Call{Account: account, Resume: true})
		if err != nil || !slices.Contains(waits.Waiting, "lock.front") {
			t.Fatal("does not know what waits", waits, err)
		}
		if _, err := s.Exchange(ctx, connector.Call{Account: account, Captured: at, Withdrawn: []string{"lock.front"}}); err != nil {
			t.Fatal(err)
		}
		// Only what watches need. The inventory has to stay.
		if _, err := s.Exchange(ctx, connector.Call{Account: connector.Account{ID: account.ID, User: account.User}, Partial: true, Captured: at.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
		var body, state string
		var devices int
		if err := s.db.QueryRow(ctx, `SELECT e.body,e.state,jsonb_array_length(a.resources) FROM connector_events e JOIN connector_accounts a ON a.id=e.connector WHERE e.remote_id=$1`, o.ID).Scan(&body, &state, &devices); err != nil || body != "" || state != "silent" || devices != 1 {
			t.Fatal("kept the event or lost the inventory", body, state, devices, err)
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
 WHERE state='active' AND in_workspace AND NOT is_chat ORDER BY id LIMIT 1 RETURNING id::text`, due).Scan(&id)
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
		s.Process(ctx, job, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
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
	var released int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE kind='reminder')
		FROM notice_decisions WHERE outcome='deferred' AND released_at IS NOT NULL AND message_id=$1`, firstBrief).Scan(&released); err != nil || released != 2 {
		t.Fatal("wrong reminders in brief", released, err)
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
	if len(rows[len(rows)-1].ScheduleLinks) != 2 || len(sent) != 2 || sent[1] != "brief" || !strings.Contains(last, "Desk lamp on.") || !strings.Contains(last, "Sensor online.") || strings.Contains(last, "Alarm active.") {
		t.Fatal("morning brief", last, sent)
	}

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

	// Each switch pauses its own work and nothing else.
	s.schedule.scheduledAI = true
	s.schedule.connectorChecks = false
	now := time.Now()
	scheduled := f.run(t, now, true)
	if !scheduled.scheduled {
		t.Fatal("paused connector checks blocked the schedule")
	}
	f.complete(scheduled, "NO_UPDATE")
	s.schedule.scheduledAI = false
	f.run(t, now, false)
	if _, err := s.dispatch(ctx, now, true); err != nil {
		t.Fatal(err)
	}
	if a := activity(); a.ScheduleRuns != before.ScheduleRuns+1 || a.ScheduledAI || a.ConnectorRuns != before.ConnectorRuns || a.ConnectorChecks || a.PendingWakes != 1 {
		t.Fatal("unexpected usage after schedule", a.ScheduleRuns, a.ConnectorRuns, a.PendingWakes)
	}
	// Even with another due schedule, allow just the queued change.
	s.schedule.connectorChecks = true
	event := f.run(t, now, true)
	if !event.event {
		t.Fatal("paused schedules blocked the connector")
	}
	s.Process(ctx, event, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: `{"decision":"silent"}`}, nil
	}, nil)
	f.run(t, now, false)
	a := activity()
	if a.ScheduleRuns != before.ScheduleRuns+1 || a.ConnectorRuns != before.ConnectorRuns+1 || a.PendingWakes != 0 || !a.ConnectorChecks || a.Received == 0 {
		t.Fatal("wrong split or aggregate", a.ScheduleRuns, a.ConnectorRuns, a.PendingWakes)
	}
	// Resuming releases the waiting occurrence without disturbing the
	// connector count or the restart fixture.
	s.schedule.scheduledAI = true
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

func checkDurableEvents(t *testing.T, ctx context.Context, s *Store, worker, sidecar *bus.Bus, a connector.Account) {
	ctx, cancel := context.WithTimeout(ctx, hang)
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
		if len(account.Resources) != 0 {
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
	open := func(id string) Prompt {
		return Prompt{ID: id, Kind: "approval", Topic: chatID, State: "pending", Expires: now.Add(10 * time.Minute)}
	}
	late, settled := open(newID()), open(newID())
	late.Expires, settled.State = now.Add(-time.Second), "declined"
	gate := &approvals{items: map[string]Prompt{first: open(first), second: open(second), late.ID: late, settled.ID: settled}}
	s.Approvals = gate
	seen := map[string]int{}
	pending := approvalDelivery{}
	for range 4 {
		err := pending.sendOne(ctx, s, func(_ context.Context, a push.Alert) push.Outcome {
			if a.ChatID != chatID || a.TopicID != chatID || a.Kind != "tool" {
				t.Fatal("missing approval route")
			}
			seen[a.PromptID]++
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
	for _, id := range []string{first, second} {
		p := gate.items[id]
		p.Group = origin
		gate.items[id] = p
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
	gate.items = nil
	if err := pending.sendOne(ctx, s, nil); err != nil || len(pending) != 0 {
		t.Fatal("did not clear completed review", err)
	}
}

// An alarm skips the wait for similar changes, whatever else arrives with it.
// A watch tells the owner once.
func TestHomeAlarmDatabase(t *testing.T) {
	f := disposable(t)
	ctx, s := f.ctx, f.store
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE chat_automation SET paused=false"); err != nil {
		t.Fatal(err)
	}
	home := connector.Account{ID: "homeassistant", User: "home", Resources: []connector.Resource{{ID: "light.desk", State: "off", Version: "1"}, {ID: "binary_sensor.smoke", State: "on", Version: "1"}}}
	exchange := func(c connector.Call) {
		t.Helper()
		if _, err := s.Exchange(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	exchange(connector.Call{Account: home})
	now := time.Now()
	alarm := connector.Observation{ID: newID(), Resource: "binary_sensor.smoke", Version: "1", At: now, Text: "Smoke", Critical: true}
	exchange(connector.Call{Account: home, Event: &connector.Event{ID: newID(), Text: "two changes", Items: []connector.Observation{
		{ID: newID(), Resource: "sensor.room", Version: "1", At: now, Text: "21 degrees"}, alarm}}})
	j, err := s.NextIncident(ctx)
	if err != nil || j == nil || len(j.events) != 1 || j.events[0].Resource != alarm.Resource {
		t.Fatal("the alarm waits", err)
	}
	s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: `{"decision":"urgent","urgency":"immediate_safety","summary":"Smoke in the kitchen."}`}, nil
	}, nil)
	if rows := f.history(f.chat); len(rows) != 1 || !strings.Contains(rows[0].Body, "Smoke in the kitchen.") {
		t.Fatal("the owner did not hear about it", rows)
	}

	w := f.send("", "Watch the desk light")
	w.proposals = []agenttools.Proposal{{Tool: "create_watch", Title: "Desk light on", Conditions: []string{"light.desk = on"}}}
	f.complete(w, "Watch created.")
	home.Resources = []connector.Resource{{ID: "light.desk", State: "on", Version: "2"}}
	for range 2 {
		exchange(connector.Call{Account: home})
	}
	var fired int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connector_events WHERE watch_id IS NOT NULL").Scan(&fired); err != nil || f.snapshot().Watches[0].Last == nil || fired != 1 {
		t.Fatal("the watch fired", fired, "times", err)
	}
}

// The owner decides from these counts whether screening may drop updates.
// One batch per trial. The web client's fixture is the reply to this example.
func TestDecisionLabDatabase(t *testing.T) {
	f := disposable(t)
	ctx, s := f.ctx, f.store
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO connector_accounts(id,account) VALUES('github','example')`)
	for i, e := range []struct {
		trial                        int
		state, reason, vote, pattern string
		screened, checked, priority  bool
	}{
		{1, "silent", "no_update", "ignore", "", true, true, false},
		{1, "delivered", "timely", "ignore", "", true, true, false},
		{1, "silent", "no_update", "digest", "", true, true, false}, // Marked as missed below.
		{1, "delivered", "timely", "wake", "", false, true, false},
		{2, "silent", "triage_noise", "ignore", "", true, false, false}, // Dropped, so nobody checked it.
		{2, "silent", "no_update", "ignore", "", true, true, false},
		{3, "silent", "familiar", "", "familiar", false, false, false},
		// None of these can be compared.
		{3, "delivered", "timely", "", "", false, true, true},
		{3, "silent", "replaced", "", "", false, false, false},
		{3, "queued", "", "", "", false, false, false},
	} {
		exec(`INSERT INTO connector_events(id,connector,account,remote_id,resource_id,body,trial,state,reason,triage_vote,pattern,shadow_skip,priority,received_at,started_at,finished_at)
 VALUES($1::uuid,'github','example',$1::text,'issue:'||$2::int,'',$3,$4,$5,$6,$7,$8,$9,now()-interval '1 day'+$2::int*interval '1 minute',
 CASE WHEN $10 THEN now()-interval '1 hour' END,CASE WHEN $4<>'queued' THEN now()-interval '1 hour' END)`,
			id(i+1), i+1, id(100+e.trial), e.state, e.reason, e.vote, e.pattern, e.screened, e.priority, e.checked)
	}
	exec(`INSERT INTO missed_updates(event_id,connector,account,subject) VALUES($1,'github','example','issue:3')`, id(3))
	for i, mode := range []string{"shadow", "shadow", "filter"} {
		exec(`INSERT INTO inference_attempts(id,job_id,kind,lease_at,started_at,inputs)
 VALUES($1,$2,'triage',now(),now()-interval '1 day'+$3::int*interval '1 hour',jsonb_build_object('mode',$4::text))`, attemptID(), id(1), i, mode)
	}
	page, err := s.DecisionLab(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	lab := page.Lab
	if lab.Observations != 10 || lab.Replaced != 1 || lab.Flagged != 1 || lab.Compared != 7 || lab.Scored != 6 ||
		lab.Baseline != (Trial{Kept: 7, Groups: 3}) || lab.Adaptive != (Trial{Kept: 6, Groups: 2, Unverified: 1}) ||
		lab.Scorer != (Trial{Kept: 2, Groups: 2, Risks: 2, Unverified: 1}) {
		t.Errorf("wrong counts %+v", lab)
	}
	if len(lab.Misses) != 2 || lab.Misses[0].ID != id(3) || !lab.Misses[0].Marked || lab.Misses[1].ID != id(2) {
		t.Errorf("wrong misses %+v", lab.Misses)
	}
	if len(lab.Modes) != 2 || lab.Modes[0].Mode != "shadow" || lab.Modes[0].Requests != 2 || lab.Modes[1].Mode != "filter" {
		t.Errorf("wrong modes %+v", lab.Modes)
	}
}
