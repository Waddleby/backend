package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func checkWorkspace(t *testing.T, ctx context.Context, s *Store, chat string) {
	f := workspaceFixture{t, ctx, s, chat}
	f.checkTopicsAndTasks(t)
	f.checkArchivedBooking(t)
	trip, now := f.checkSchedules(t)
	now = now.Add(24 * time.Hour)
	f.checkScheduledMemory(t, now)
	f.checkResearch(t, now, trip)
	f.checkForwarding(t, trip)
	f.checkBookings(t, trip)
	if _, err := s.CheckCall(ctx, chat, trip); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckCall(ctx, newID(), trip); !errors.Is(err, ErrChanged) {
		t.Fatal("stale voice pairing accepted")
	}
	job := f.send(trip, "Check this route")
	rows := f.history(trip)
	last := rows[len(rows)-1]
	if last.ID != job.id {
		t.Fatal("wrong reply")
	}
	stop := WorkChange{Action: "stop_reply", CommandID: newID(), Target: job.id, Rev: last.Rev}
	f.do(stop, nil)
	f.do(stop, nil)
	if s.finish(ctx, job, "late result") == nil {
		t.Fatal("cancelled turn committed")
	}
	after := f.history(trip)
	if tail := after[len(after)-1]; tail.ReplyTo == nil || *tail.ReplyTo != job.id {
		t.Fatal("missing cancellation receipt")
	}
}

// These scenarios share one installation, including the schedule budget.
type workspaceFixture struct {
	t     *testing.T
	ctx   context.Context
	store *Store
	chat  string
}

func (f workspaceFixture) do(c WorkChange, want error) *Workspace {
	t := f.t
	t.Helper()
	c.ChatID = f.chat
	c.Mode = ProtocolMode
	if c.CommandID == "" {
		c.CommandID = newID()
	}
	b, _ := json.Marshal(c)
	page, err := f.store.ChangeWork(f.ctx, b)
	if !errors.Is(err, want) {
		t.Fatalf("%s got %v want %v", c.Action, err, want)
	}
	return page.Workspace
}

func (f workspaceFixture) send(topic, text string) *Job {
	t := f.t
	t.Helper()
	if _, err := f.store.Send(f.ctx, Command{CommandID: newID(), TopicID: topic, Body: text}, ""); err != nil {
		t.Fatal(err)
	}
	j, err := f.store.claim(f.ctx)
	if err != nil || j == nil || !j.interactive {
		t.Fatal("expected interactive send", err)
	}
	return j
}

func (f workspaceFixture) snapshot() *Workspace {
	t := f.t
	t.Helper()
	p, err := f.store.History(f.ctx, Window{Forward: true, Limit: 10, Workspace: true})
	if err != nil || p.Workspace == nil {
		t.Fatal(err)
	}
	return p.Workspace
}

func (f workspaceFixture) complete(j *Job, text string) {
	t := f.t
	t.Helper()
	if err := f.store.finish(f.ctx, j, text); err != nil {
		t.Fatal(err)
	}
}

func (f workspaceFixture) history(topic string) []Message {
	t := f.t
	t.Helper()
	page, err := f.store.History(f.ctx, Window{Scope: topic, Cursor: 1 << 62, Workspace: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return page.Messages
}

func (f workspaceFixture) checkTopicsAndTasks(t *testing.T) {
	ctx, s, chat := f.ctx, f.store, f.chat

	j := f.send("", "Plan my trip")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "ask", Detail: "What interests you?", Choices: []string{"Gardens", "Temples"}, Multiple: new(true), Title: "Japan", Goal: "Plan a week in Kyoto", Blocker: "What interests you?", Next: "Pick day trips", Status: "Compare routes", Tasks: []string{"Plan a day in Kyoto"}}}
	f.complete(j, "I created a new topic for your Japan trip.")
	w := f.snapshot()
	if len(w.Topics) != 1 || len(w.Tasks) != 1 || len(w.Requests) != 1 || w.Requests[0].Proposal.Tool != "ask_feedback" {
		t.Fatal("internal work required approval", w)
	}
	topic, task := w.Topics[0], w.Tasks[0]
	if topic.Goal != "Plan a week in Kyoto" || topic.Next != "Pick day trips" || topic.Blocker != "What interests you?" {
		t.Fatal("lost topic plan", topic)
	}
	if _, err := s.Send(ctx, Command{CommandID: j.id, TopicID: topic.ID, Body: "Plan my trip"}, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("command reused across topics", err)
	}
	main := f.history(chat)
	question := f.history(topic.ID)
	if len(main[len(main)-1].Requests) != 0 || len(question) != 1 || question[0].Author != "assistant" ||
		len(question[0].Requests) != 1 || question[0].Requests[0].ID != w.Requests[0].ID ||
		!slices.Equal(question[0].Requests[0].Proposal.Choices, []string{"Gardens", "Temples"}) || question[0].Requests[0].Proposal.Multiple == nil ||
		question[0].ID != w.Requests[0].Message || topic.LastReply != question[0].Seq || w.Requests[0].Topic != topic.ID {
		t.Fatal("question must live on a standalone, unread topic card")
	}
	f.do(WorkChange{Action: "decline", Target: w.Requests[0].ID}, nil)
	if claimed, err := s.claim(ctx); err != nil || claimed != nil || len(f.history(topic.ID)) != 1 {
		t.Fatal("standalone decline started a turn")
	}
	f.do(WorkChange{Action: "archive", Target: topic.ID, Rev: topic.Rev}, ErrWorkBusy)
	f.do(WorkChange{Action: "pin", Target: topic.ID, Rev: topic.Rev}, nil)
	f.do(WorkChange{Action: "update_topic", Target: topic.ID, Rev: topic.Rev, Title: "Stale"}, ErrWorkChanged)
	j = f.send("", "Rename the trip")
	j.proposals = []agenttools.Proposal{{Tool: "update_topic", Target: topic.ID, Title: "New name"}}
	// A concurrent change invalidates the whole batch, including prior creations.
	j.proposals = append([]agenttools.Proposal{{Tool: "create_topic", Background: "none", Title: "Should roll back"}}, j.proposals...)
	f.do(WorkChange{Action: "unpin", Target: topic.ID, Rev: j.targets[topic.ID]}, nil)
	if err := s.finish(ctx, j, "Changed"); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("stale edit", err)
	}
	for _, p := range []agenttools.Proposal{{Tool: "link_topic", Target: topic.ID}, {Tool: "schedule_reminder", Target: topic.ID, Detail: "Pack tickets", At: "1h"}} {
		j.proposals = []agenttools.Proposal{p}
		if err := s.finish(ctx, j, "Changed"); !errors.Is(err, ErrWorkChanged) {
			t.Fatal("stale destination", p.Tool, err)
		}
	}
	f.complete(j, "")
	if len(f.snapshot().Topics) != 1 {
		t.Fatal("partial commit")
	}
	j = f.send("", "Where is the trip?")
	j.proposals = []agenttools.Proposal{{Tool: "link_topic", Target: topic.ID}, {Tool: "update_topic", Target: topic.ID, Status: "Kyoto in spring"}}
	f.complete(j, "Here it is.")
	if f.snapshot().Topics[0].Status != "Kyoto in spring" {
		t.Fatal("internal update")
	}
	j = f.send(topic.ID, "Topic only")
	if j.topic != topic.ID || len(j.history) != 4 || j.history[0].Author != "workspace" || !strings.Contains(j.history[1].Body, "declined") {
		t.Fatal("topic isolation", j.history)
	}
	f.complete(j, "Topic answer")
	topicCount := len(f.history(topic.ID))
	j = f.send("", "Work on the Kyoto plan")
	j.proposals = []agenttools.Proposal{{Tool: "run_task", Target: task.ID}}
	f.complete(j, "Started the plan.")
	w = f.snapshot()
	history := f.history(f.chat)
	origin := history[len(history)-1]
	if w.Tasks[0].Origin != origin.ID || !slices.Contains(origin.TopicLinks, topic.ID) {
		t.Fatal("handoff link missing")
	}
	if w.Tasks[0].State != "queued" || w.Tasks[0].Turn == "" || len(f.history(topic.ID)) != topicCount {
		t.Fatal(w)
	}
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.interactive || j.task != task.ID || j.id != w.Tasks[0].Turn || f.snapshot().Tasks[0].State != "running" {
		t.Fatal(err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "What pace?", Choices: []string{"Relaxed", "Busy"}}}
	f.complete(j, "What pace?")
	w = f.snapshot()
	if w.Tasks[0].State != "waiting" {
		t.Fatal(w)
	}
	feedback := WorkChange{CommandID: newID(), Action: "answer", Target: w.Requests[0].ID, Selections: []string{"1"}}
	for _, invalid := range [][]string{{"2", "1"}, {"0"}, {"Relaxed"}, {"1", "1"}} {
		f.do(WorkChange{Action: "answer", Target: feedback.Target, Selections: invalid}, ErrWorkInvalid)
	}
	f.do(WorkChange{Action: "approve", Target: feedback.Target, Selections: []string{"1"}}, ErrWorkInvalid)
	before := f.history(topic.ID)
	f.do(feedback, nil)
	f.do(feedback, nil)
	f.do(WorkChange{Action: "decline", Target: feedback.Target}, ErrWorkChanged)
	after := f.history(topic.ID)
	card := after[len(after)-1]
	if len(before) != len(after) || card.Author != "assistant" || len(card.Requests) != 1 ||
		!slices.Equal(card.Requests[0].Selections, feedback.Selections) || card.Requests[0].Answer != "Relaxed" || card.Requests[0].Proposal.Detail != "What pace?" ||
		card.Requests[0].Continuation != "queued" || card.State != nil {
		t.Fatal("answer didn't update the existing card", card)
	}
	j, err = s.claim(ctx)
	if err != nil || j == nil || !j.interactive || j.id != card.ID || j.task != task.ID || !strings.Contains(j.history[len(j.history)-1].Body, "Relaxed") {
		t.Fatal(err)
	}
	f.complete(j, "Visit the garden")
	w = f.snapshot()
	if w.Tasks[0].State != "done" || w.Tasks[0].Result != "Visit the garden" {
		t.Fatal(w)
	}
	j = f.send("", "Another question")
	for _, l := range j.history {
		if strings.Contains(l.Body, "Relaxed") || strings.Contains(l.Body, "Topic only") {
			t.Fatal("topic messages reached main")
		}
	}
	j.proposals = []agenttools.Proposal{{Tool: "ask_permission", Integration: "Slack", Destination: "#trip", Detail: "May I send this itinerary to the trip channel on Slack?"}}
	f.complete(j, "Review the plan")
	f.do(WorkChange{Action: "decline", Target: f.snapshot().Requests[0].ID}, nil)
	if extra, err := s.claim(ctx); err != nil || extra != nil {
		t.Fatal("decline queued an acknowledgement", err)
	}
	// A new message after a standalone decline must see the decision.
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "Ask in the existing trip topic"}, ""); err != nil {
		t.Fatal(err)
	}
	if cursor, _ := s.prepare(ctx, j); cursor != j.seq {
		t.Error("steered across a standalone decline")
	}
	j, err = s.claim(ctx)
	if err != nil || j == nil || !strings.Contains(fmt.Sprint(j.history), "Decision: declined") {
		t.Fatal("missing decline in next turn", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "link_topic", Target: topic.ID}, {Tool: "ask_feedback", Detail: "Which city?"}}
	f.complete(j, "I asked there.")
	linkedQuestion := f.snapshot().Requests[0]
	if linkedQuestion.Topic != topic.ID {
		t.Fatal("linked question stayed in Main Chat")
	}
	other := newID()
	if _, err = s.Send(ctx, Command{CommandID: other, TopicID: topic.ID, Body: "Before the answer"}, ""); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "answer", Target: linkedQuestion.ID, Answer: "Kyoto"}, nil)
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.id != other {
		t.Fatal("decision overtook another turn", err)
	}
	for _, l := range j.history {
		if strings.Contains(l.Body, "Feedback: Kyoto") {
			t.Fatal("future answer leaked")
		}
	}
	const later = "Then check the last departure."
	if _, err := s.Send(ctx, Command{TopicID: topic.ID, CommandID: newID(), Body: later}, ""); err != nil {
		t.Fatal(err)
	}
	if cursor, _ := s.prepare(ctx, j); cursor != j.seq {
		t.Fatal("steered across a pending answer")
	}
	f.complete(j, "First")
	j, err = s.claim(ctx)
	if err != nil || j == nil || !j.interactive || j.topic != topic.ID || j.id != linkedQuestion.Message || !strings.Contains(j.history[len(j.history)-1].Body, "Kyoto") {
		t.Fatal("missing continuation in topic", err)
	}
	if strings.Contains(fmt.Sprint(j.history), later) {
		t.Fatal("future owner message leaked")
	}
	s.prepare(ctx, j)
	if len(j.accepted) != 1 || j.owner != later {
		t.Fatal("later input did not steer the continuation")
	}
	f.complete(j, "Try the garden in Kyoto.")
	w = f.do(WorkChange{Action: "reopen", Target: task.ID, Rev: w.Tasks[0].Rev}, nil)
	f.do(WorkChange{Action: "run", Target: task.ID, Rev: w.Tasks[0].Rev}, nil)
	j, err = s.claim(ctx)
	if err != nil || j == nil || !j.interactive {
		t.Fatal("manual launch must be interactive", err)
	}
	s.Process(ctx, j, "fixture", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		w = f.do(WorkChange{Action: "cancel", Target: task.ID, Rev: f.snapshot().Tasks[0].Rev}, nil)
		return turn.Answer{}, context.Canceled
	}, nil)
	out := httptest.NewRecorder()
	s.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(out.Body.String(), "waddleby_operations_total{operation=\"settlement\",outcome=\"error\"} 0\n") {
		t.Error("owner cancellation counted as settlement error")
	}
	recoverTracked(t, ctx, s, j, turn.Answer{Final: "late answer"}, "discarded")
	if s.finish(ctx, j, "late answer") == nil || w.Tasks[0].State != "cancelled" {
		t.Fatal("late publication")
	}
	w = f.do(WorkChange{Action: "archive", Target: topic.ID, Rev: w.Topics[0].Rev}, nil)
	if !w.Topics[0].Archived {
		t.Fatal(w)
	}
	if _, err := s.Send(ctx, Command{TopicID: topic.ID, CommandID: newID(), Body: "Blocked"}, ""); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("archived send", err)
	}
	j = f.send("", "Suggest a memory")
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Section: "travel", Detail: "Travel slowly."}}
	f.complete(j, "I saved your preference.")
	mem, err := readMemory(ctx, s.db, chat)
	if err != nil || len(mem.Notes) != 2 || mem.Notes[1].Body != "Travel slowly." || len(f.snapshot().Requests) != 4 {
		t.Fatal("automatic memory", err)
	}
	j = f.send("", "Plan a route")
	if strings.Contains(fmt.Sprint(j.history), "Travel slowly.") {
		t.Fatal("memory leaked into chat")
	}
	addID := mem.Notes[1].ID
	raw, _ := json.Marshal(MemoryChange{ChatID: chat, Action: "forget", ID: addID, Version: mem.Version})
	if _, err := s.ChangeMemory(ctx, raw); err != nil {
		t.Fatal(err)
	}
	// Records predating the mandatory inference path retain their
	// visibility flag. Upgrades must never expose this legacy metadata.
	hidden, hiddenTask := newID(), newID()
	f.do(WorkChange{CommandID: hidden, Action: "create_topic", Title: "Local-only metadata"}, nil)
	f.do(WorkChange{CommandID: hiddenTask, Action: "create_task", Title: "Local-only note"}, nil)
	if _, err := s.db.Exec(ctx, "UPDATE topics SET codex_visible=false WHERE id=$1", hidden); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE chat_tasks SET codex_visible=false WHERE id=$1", hiddenTask); err != nil {
		t.Fatal(err)
	}
	laterID := newID()
	if _, err := s.Send(ctx, Command{CommandID: laterID, Body: "What projects?"}, ""); err != nil {
		t.Fatal(err)
	}
	if cursor, _ := s.prepare(ctx, j); cursor != j.seq {
		t.Fatal("steered into forgotten context")
	}
	f.complete(j, "I will check the route.")
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.id != laterID {
		t.Fatal("expected a fresh context", err)
	}
	for _, l := range j.history {
		if strings.Contains(l.Body, "Local-only") || strings.Contains(l.Body, "Travel slowly.") {
			t.Fatal("private content in inference")
		}
	}
	f.complete(j, "No active projects")
	p, err := s.History(ctx, Window{Forward: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	linked := 0
	for _, m := range p.Messages {
		if len(m.TopicLinks) > 0 {
			if len(m.TopicLinks) != 1 || m.TopicLinks[0] != topic.ID || m.Author != "assistant" {
				t.Fatal("wrong topic link")
			}
			linked++
		}
		if m.Body == "Changed" {
			t.Fatal("published a rolled back message")
		}
		if m.TopicID != "" {
			t.Fatal("legacy client saw a topic")
		}
	}
	if linked != 4 {
		t.Fatal("expected all saved topic links", linked)
	}

}
func (f workspaceFixture) checkSchedules(t *testing.T) (string, time.Time) {
	ctx, s, chat := f.ctx, f.store, f.chat

	s.schedule, _ = NewSchedulePolicy("UTC", "22:00-07:00", true, true)
	j := f.send("", "Schedule a trip check")
	j.proposals = []agenttools.Proposal{
		{Tool: "schedule_followup", At: "5m", Detail: "Suggest a train"},
		{Tool: "create_topic", Background: "none", Title: "Alpine itinerary"},
		{Tool: "schedule_reminder", At: "1m", Detail: "Pack tickets"},
		{Tool: "schedule_recurring_task", At: "10m", Cadence: "daily", Detail: "Check for changes"},
	}
	f.complete(j, "Scheduled")
	w := f.snapshot()
	if len(w.Schedules) != 3 {
		t.Fatal("missing schedules", w.Schedules)
	}
	trip := w.Schedules[0].Topic
	if trip == chat || w.Schedules[1].Topic != trip || w.Schedules[2].Topic != trip {
		t.Fatal("wrong schedule scope", w.Schedules)
	}
	for _, topic := range w.Topics {
		if topic.ID == trip {
			f.do(WorkChange{Action: "archive", Target: trip, Rev: topic.Rev}, ErrWorkBusy)
		}
	}
	rem := w.Schedules[0]

	if links := f.confirmation(t); len(links) != 3 || links[1].ID != rem.ID || links[1].Delivery || links[1].Topic != trip || links[1].Outcome != "scheduled" {
		t.Fatal("missing or misrouted schedule links", links)
	}
	edit := WorkChange{Action: "update_schedule", Target: rem.ID, Rev: rem.Rev, At: "2m", CommandID: newID()}
	f.do(edit, nil)
	f.do(edit, nil)
	edit.CommandID = newID()
	f.do(edit, ErrWorkChanged)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(47 * time.Hour)
	// Simulate a fresh worker after downtime. Race the old one for a single delivery.
	restarted := &Store{db: s.db, schedule: s.schedule}
	result := make(chan error, 2)
	for _, store := range []*Store{s, restarted} {
		go func() { _, err := store.dispatch(ctx, now, true); result <- err }()
	}
	for range 2 {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	if len(f.history(trip)) != 0 || f.snapshot().Activity[0].Outcome != "deferred" {
		t.Fatal("early reminder")
	}
	j = f.run(t, now, true)
	// Simulate quiet hours at the instant the provider finishes, regardless of the test host clock.
	s.schedule = overnightPolicy()
	if err := restarted.morningBrief(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rows := f.history(trip); len(rows) != 0 {
		t.Fatal("early delivery")
	}
	if !j.scheduled || j.interactive || j.topic != trip || !strings.Contains(j.history[len(j.history)-1].Body, "Suggest a train") {
		t.Fatal(j)
	}
	attempts := 0
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, u <-chan turn.Update, preview func(string)) (turn.Answer, error) {
		if r.Tools || r.Interactive || u != nil || preview != nil {
			t.Error("scheduled retry changed scope")
		}
		attempts++
		if attempts == 1 {
			return turn.Answer{}, turn.ErrBusy
		}
		return turn.Answer{Final: "Take the 09:10."}, nil
	}, nil)
	if len(f.history(trip)) != 0 {
		t.Fatal("early follow-up")
	}
	morning := now.Add(9 * time.Hour)
	for range 2 {
		if err := restarted.morningBrief(ctx, morning); err != nil {
			t.Fatal(err)
		}
	}
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	if rows := f.history(trip); len(rows) != 2 || rows[0].Body != "Pack tickets" || len(rows[0].ScheduleLinks) != 1 || !rows[0].ScheduleLinks[0].Delivery || rows[0].ScheduleLinks[0].ID != rem.ID || rows[1].Body != "Take the 09:10." {
		t.Fatal("missing morning updates", rows)
	}
	if attempts != 2 {
		t.Fatal("missed scheduled retry", attempts)
	}
	s.schedule.scheduledAI = false
	f.run(t, now, false) // paused by the operator
	s.schedule.scheduledAI = true
	now = now.Add(24 * time.Hour)
	recoverFixture(t, ctx, s, f.run(t, now, true), turn.Answer{Final: "NO_UPDATE"})
	w = f.snapshot()
	if len(w.Schedules) != 1 || !w.Schedules[0].Due.After(now) || len(w.Activity) != 3 || w.Activity[0].Outcome != "silent" || len(f.history(trip)) != 2 {
		t.Fatal("skip missed runs", w.Schedules, w.Activity)
	}
	checkSilent := func(reason string) {
		t.Helper()
		page, err := s.Activity(ctx)
		if err != nil || len(page.Activity.Items) == 0 {
			t.Fatal("missing schedule activity", err)
		}
		event := page.Activity.Items[0]
		if event.Kind != "recurring" || event.State != "silent" || event.Details == nil || event.Details.Reason != reason {
			t.Fatalf("expected silent %s, got %+v with %+v", reason, event, event.Details)
		}
	}
	checkSilent("no_update")
	// Older workers could leave due_at at an already consumed occurrence
	// across a midnight DST gap. Restart with enough budget to encounter it.
	if _, err := s.db.Exec(ctx, `UPDATE chat_schedules s SET due_at=r.scheduled_for
		FROM chat_schedule_runs r WHERE r.id=$1 AND s.id=r.schedule_id`, w.Activity[0].ID); err != nil {
		t.Fatal(err)
	}
	restarted.schedule.scheduledAI = true
	if job, err := restarted.dispatch(ctx, now, false); err != nil || job != nil {
		t.Fatal("replayed an already reserved occurrence", err)
	}
	if got := f.snapshot(); len(got.Activity) != len(w.Activity) || len(got.Schedules) != 1 || !got.Schedules[0].Due.Equal(*w.Schedules[0].Due) {
		t.Fatal("stale occurrence did not advance", got.Schedules)
	}
	now = now.Add(24 * time.Hour)
	f.complete(f.run(t, now, true), "A change")
	now = now.Add(24 * time.Hour)
	f.complete(f.run(t, now, true), "A change")
	if len(f.history(trip)) != 3 || f.snapshot().Activity[0].Outcome != "silent" {
		t.Fatal("duplicate check")
	}
	checkSilent("duplicate")
	now = now.Add(24 * time.Hour)
	j = f.run(t, now, true)
	rec := f.snapshot().Schedules[0]
	if !rec.Running {
		t.Fatal("missing running schedule")
	}
	f.do(WorkChange{Action: "cancel_schedule", Target: rec.ID, Rev: rec.Rev}, nil)
	if err := s.finish(ctx, j, "late"); err == nil || len(f.snapshot().Schedules) != 0 || f.snapshot().Activity[0].Outcome != "cancelled" {
		t.Fatal("cancellation")
	}

	links := f.confirmation(t)
	if len(links) != 3 || links[0].Outcome != "delivered" || links[1].Outcome != "delivered" || links[2].Outcome != "cancelled" || links[1].When.Equal(*rem.Due) {
		t.Fatal("stale confirmation", links)
	}
	if rows := f.history(trip); len(rows[1].ScheduleLinks) != 1 || !rows[1].ScheduleLinks[0].Delivery || rows[1].ScheduleLinks[0].Kind != "followup" {
		t.Fatal("missing follow-up link")
	}

	return trip, now
}
func (f workspaceFixture) run(t *testing.T, at time.Time, want bool) *Job {
	t.Helper()
	j, err := f.store.dispatch(f.ctx, at, false)
	if err != nil || (j != nil) != want {
		t.Fatal("dispatch", at, j, err)
	}
	return j
}

func (f workspaceFixture) confirmation(t *testing.T) []ScheduleLink {
	t.Helper()
	rows := f.history(f.chat)
	for _, row := range slices.Backward(rows) {
		if !strings.HasPrefix(row.Body, "Morning brief") {
			return row.ScheduleLinks
		}
	}
	t.Fatal("no scheduling confirmation")
	return nil
}

func (f workspaceFixture) checkResearch(t *testing.T, now time.Time, other string) {
	ctx, s := f.ctx, f.store

	s.schedule.scheduledAI = true
	// Research is a durable, topic-only check with no access to chat history.
	j := f.send("", "Private owner context")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "research", Title: "Tokyo hotels", Tasks: []string{"Compare locations"}, Detail: "Tokyo Station hotel shortlist", Parts: []string{"West side options", "East side options"}}, {Tool: "ask_feedback", Detail: "How many nights would feel right?"}}
	f.complete(j, "Started a comparison")
	links := f.confirmation(t)
	if len(links) != 1 || links[0].Topic == f.chat || links[0].Kind != "research" {
		t.Fatal("research routing", links)
	}
	main := f.history(f.chat)
	if row := main[len(main)-1]; !slices.Equal(row.TopicLinks, []string{links[0].Topic}) || len(row.Requests) != 0 {
		t.Fatal("expected a single link to the new research topic", row)
	}
	now = now.Add(24 * time.Hour)
	f.do(WorkChange{Action: "pause"}, nil)
	f.run(t, now, false)
	f.do(WorkChange{Action: "resume"}, nil)
	j = f.run(t, now, true)
	if len(j.parts) != 2 || !j.research || j.interactive || j.topic != links[0].Topic || len(j.history) != 1 || strings.Contains(j.history[0].Body, "Private") || !strings.Contains(j.history[0].Body, "Tokyo Station") {
		t.Fatal("research isolation", j)
	}
	questions := f.history(j.topic)
	if len(questions) != 1 || len(questions[0].Requests) != 1 || questions[0].Requests[0].State != "pending" || strings.Contains(j.history[0].Body, "How many nights") {
		t.Fatal("expected a pending question beside isolated research")
	}
	s.recordResearch(f.ctx, j.id, []string{"rail.test", "invalid/path"}, []string{"Tokyo hotels", "Tokyo hotels", "bad\nvalue"})
	s.recordResearch(f.ctx, j.id, []string{"rail.test", "stay.test"}, []string{"Tokyo hotels", "west side"})
	if live := f.snapshot().Schedules; len(live) == 0 || !slices.Equal(live[0].SearchQueries, []string{"Tokyo hotels", "west side"}) || !slices.Equal(live[0].VisitedSites, []string{"rail.test", "stay.test"}) {
		t.Fatal("missing live sites", live)
	}
	f.complete(j, "Hotel by the station\nhttps://example.org/hotel")
	s.recordResearch(f.ctx, j.id, []string{"late.test"}, []string{"late query"})
	if rows := f.history(j.topic)[1:]; len(rows) != 1 || len(rows[0].ScheduleLinks) != 1 || !slices.Equal(rows[0].ScheduleLinks[0].SearchQueries, []string{"Tokyo hotels", "west side"}) || !slices.Equal(rows[0].ScheduleLinks[0].SourceLinks, []string{"https://example.org/hotel"}) || !slices.Equal(rows[0].ScheduleLinks[0].VisitedSites, []string{"rail.test", "stay.test"}) {
		t.Fatal("lost visited sites", rows)
	}
	if rows := f.history(j.topic)[1:]; len(rows) != 1 || !rows[0].ScheduleLinks[0].Delivery {
		t.Fatal("missing research delivery", rows)
	}
	if rows := f.history(f.chat); len(rows) != len(main) || len(rows[len(rows)-1].Documents) != 0 {
		t.Fatal("research delivered to Main Chat")
	}
	docs := f.snapshot().Documents
	if len(docs) == 0 || docs[0].Topic != j.topic {
		t.Fatal("missing research document", docs)
	}
	page, err := f.store.DocumentAt(f.ctx, docs[0].ID, 0)
	if err != nil || page.Document.Body != "Hotel by the station\nhttps://example.org/hotel" {
		t.Fatal("document content", err)
	}
	id := docs[0].ID
	edit := f.send(j.topic, "Add the hotel address")
	edit.proposals = []agenttools.Proposal{{Tool: "save_document", Target: id, Title: "Tokyo", Detail: "Hotel by the station, Tokyo"}}
	f.complete(edit, "Updated")
	if first, e := s.DocumentAt(ctx, id, 1); e != nil || first.Document.Current != 2 || first.Document.Body != page.Document.Body {
		t.Fatal("missing original version", first.Document, e)
	}
	if docs := f.history(j.topic)[1:]; len(docs[0].Documents) != 1 || docs[0].Documents[0].Rev != 2 {
		t.Fatal("original link lost")
	}
	stale := f.send(j.topic, "Update again")
	stale.proposals = edit.proposals
	restore := WorkChange{Action: "restore_document", Target: id, Rev: 2, Restore: 1}
	f.do(restore, nil)
	f.do(restore, ErrWorkChanged)
	if e := s.finish(ctx, stale, "Oops"); !errors.Is(e, ErrWorkChanged) {
		t.Fatal("stale edit", e)
	}
	stale.proposals = nil
	f.complete(stale, "")
	if restored, e := s.DocumentAt(ctx, id, 0); e != nil || restored.Document.Rev != 3 || restored.Document.Body != page.Document.Body {
		t.Fatal("restore", e)
	}
	// The model linked a second topic after accepting research on the first.
	tokyo := j.topic
	j = f.send("", "Also compare Tokyo transit and link both trips")
	if j.documentRevs[id] > 0 {
		t.Fatal("other topic document visible")
	}
	j.proposals = []agenttools.Proposal{
		{Tool: "link_topic", Target: tokyo},
		{Tool: "research_topic", Target: tokyo, Detail: "Compare Tokyo transit"},
		{Tool: "link_topic", Target: other},
	}
	f.complete(j, "Checking transit")
	if links := f.confirmation(t); len(links) != 1 || links[0].Topic != tokyo || links[0].Kind != "research" {
		t.Fatal("second link displaced research", links)
	}
	s.schedule.scheduledAI = false
	f.run(t, now, false) // paused by the operator
	s.schedule.scheduledAI = true
	now = now.Add(24 * time.Hour)
	j = f.run(t, now, true)
	w := f.do(WorkChange{Action: "initiative", Title: "Quiet"}, nil)
	if w.Initiative != "Quiet" || s.finish(ctx, j, "late") == nil {
		t.Fatal("quiet did not withdraw research")
	}
	f.do(WorkChange{Action: "initiative", Title: "unknown"}, ErrWorkInvalid)
	// A stale worker cannot stage another search after the owner opted out.
	j = f.send(j.topic, "test")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Stale research"}}
	if err := s.finish(ctx, j, "unavailable"); !errors.Is(err, ErrWorkChanged) {
		t.Fatal(err)
	}
	f.complete(j, "")
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	j = f.send("", "Just organize my Vienna notes")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "none", Title: "Vienna", Tasks: []string{"Compare parks"}}}
	f.complete(j, "Organized")
	f.run(t, now, false)
	if len(f.snapshot().Schedules) != 0 {
		t.Fatal("an open task triggered work without a plan")
	}

	j = f.send("", "Review my outline before next week's meeting")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "followup", Title: "Meeting", Detail: "Review the outline", At: "48h"}}
	f.complete(j, "Planned a review")
	links = f.confirmation(t)
	if len(links) != 1 || links[0].Kind != "followup" || links[0].Topic == f.chat {
		t.Fatal("planned review", links)
	}
	check := f.snapshot().Schedules[0]
	f.do(WorkChange{Action: "cancel_schedule", Target: check.ID, Rev: check.Rev}, nil)
	f.run(t, now, false)

	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	j = f.send("", "Organize my outline")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "followup", Title: "Unexpected", Detail: "Check my outline", At: "48h"}}
	if err := s.finish(ctx, j, "unexpected"); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("unsolicited Balanced check", err)
	}
	f.complete(j, "")

	// An existing topic can be named directly, without a link_topic call.
	// Its question follows the research even if the model asked first.
	j = f.send("", "Compare hotel rates and ask me about the room")
	j.proposals = []agenttools.Proposal{
		{Tool: "ask_feedback", Detail: "Which room type?"},
		{Tool: "research_topic", Target: tokyo, Detail: "Compare Tokyo hotel rates"},
	}
	f.complete(j, "I started the comparison in the Tokyo topic.")
	main = f.history(f.chat)
	if row := main[len(main)-1]; !slices.Equal(row.TopicLinks, []string{tokyo}) || len(row.Requests) != 0 {
		t.Fatal("missing topic link or misplaced question", row)
	}
	rows := f.history(tokyo)
	q := rows[len(rows)-1]
	if len(q.Requests) != 1 || q.Requests[0].Topic != tokyo || q.Body != "Which room type?" {
		t.Fatal("research question lost its destination", q)
	}
	f.do(WorkChange{Action: "decline", Target: q.Requests[0].ID}, nil)
	check = f.snapshot().Schedules[0]
	running := f.run(t, now.Add(24*time.Hour), true)
	if running.topic != tokyo || !running.independentResearch {
		t.Fatal("missing independent research lease")
	}
	var reply *Job
	var followUp string
	s.Process(ctx, running, "", func(live context.Context, r turn.Request, updates <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Research || r.Tools || updates != nil || len(r.History) != 1 {
			t.Fatal("invalid research scope")
		}
		reply = f.send(tokyo, "Two to three weeks would be ideal")
		followUp = newID()
		if _, err := s.Send(ctx, Command{CommandID: followUp, TopicID: tokyo, Body: "We have a flexible budget"}, ""); err != nil {
			t.Fatal(err)
		}
		if another, err := s.NextJob(ctx, true); err != nil || another != nil {
			t.Fatal("two simultaneous owner turns", err)
		}
		if live.Err() != nil {
			t.Fatal("ordinary message stopped research")
		}
		return turn.Answer{Final: "A hotel comparison\nhttps://example.org/rooms"}, nil
	}, nil)
	if f.snapshot().Activity[0].Outcome != "delivered" {
		t.Fatal("chat interrupted the public search")
	}
	reply.accepted = nil
	if err := s.finish(ctx, reply, "Out of date"); !errors.Is(err, errNewInput) {
		t.Fatal("chat correction lost", err)
	}
	f.complete(reply, "")
	queued, err := s.NextJob(ctx, true)
	if err != nil || queued == nil || queued.id != followUp {
		t.Fatal("research consumed owner reply", err)
	}
	f.complete(queued, "Understood.")
	policy := s.schedule
	s.schedule = overnightPolicy()
	defer func() { s.schedule = policy }()
	j = f.send(tokyo, "Check weather and rail separately")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Compare weather"}, {Tool: "research_topic", Detail: "Compare rail passes"}}
	f.complete(j, "Checking both.")
	before := len(f.history(tokyo))
	a := f.run(t, now.Add(48*time.Hour), true)
	b := f.run(t, now.Add(48*time.Hour), true)
	if !a.independentResearch || !b.independentResearch || a.id == b.id || a.topic != tokyo || b.topic != tokyo {
		t.Fatal("missing parallel research")
	}
	f.complete(b, "Second report\nhttps://example.org/second")
	f.complete(a, "First report\nhttps://example.org/first")
	w = f.snapshot()
	if len(f.history(tokyo)) != before || len(w.Activity) < 2 || w.Activity[0].Findings == "" || w.Activity[1].Findings == "" || w.Activity[0].Findings == w.Activity[1].Findings {
		t.Fatal("held findings were lost or announced")
	}
	s.schedule = policy
	if err := s.morningBrief(ctx, now.Add(49*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(f.history(tokyo)) != before+2 {
		t.Fatal("missing reports after quiet hours")
	}
	for _, run := range f.snapshot().Activity[:2] {
		if run.DocumentID == "" || run.Findings != "" {
			t.Fatal("missing published research document", run.Outcome)
		}
	}
}
func (f workspaceFixture) checkForwarding(t *testing.T, trip string) {
	ctx, s := f.ctx, f.store

	// Late changes travel as scoped context, without starting a second owner turn.
	target := trip
	const note = "Now travelling on 5 April"
	route := agenttools.Proposal{Tool: "forward_topic", Target: target, Detail: note}
	j := f.send("", "Private lunch plan. My dates are now confirmed.")
	beforeNotes := len(f.history(target))
	j.proposals = []agenttools.Proposal{route, {Tool: "research_topic", Detail: "Compare trains on 5 April"}}
	f.complete(j, "Added the dates and started checking trains.")
	notes := f.history(target)
	last := notes[len(notes)-1]
	if len(notes) != beforeNotes+1 || !last.FromMainChat || last.Body != note || last.Author != "assistant" || last.State != nil || last.ReplyTo != nil {
		t.Fatal("unexpected project note", last)
	}
	main := f.history(f.chat)
	ack := main[len(main)-1]
	if last.ForwardedFrom == nil || last.ForwardedFrom.ID != ack.ID || ack.Destinations[target] != (MessageAnchor{ID: last.ID, Seq: last.Seq}) {
		t.Fatal("forwarded note lost its source or destination")
	}
	links := f.confirmation(t)
	if len(links) != 1 || links[0].Topic != target || links[0].Kind != "research" {
		t.Fatal("research followed wrong project", links)
	}
	check := f.snapshot().Schedules[0]
	j = f.send("", "Correction, our train leaves on the 6th")
	correction := route
	correction.Detail = "Train on 6 April"
	j.proposals = []agenttools.Proposal{correction, {Tool: "update_schedule", Target: check.ID, Detail: "Compare trains on 6 April"}}
	if _, err := s.Send(ctx, Command{CommandID: newID(), TopicID: target, Body: "When?"}, ""); err != nil {
		t.Fatal(err)
	}
	f.complete(j, "Corrected the search.")
	updated := f.snapshot().Schedules
	if len(updated) != 1 || updated[0].ID != check.ID || updated[0].Detail != "Compare trains on 6 April" || !updated[0].Due.Equal(*check.Due) {
		t.Fatal("pending research was not revised in place", updated)
	}
	notes = f.history(target)
	f.do(WorkChange{Action: "cancel_schedule", Target: check.ID, Rev: updated[0].Rev}, nil)
	var err error
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.topic != target {
		t.Fatal("expected topic turn", err)
	}
	if strings.Contains(fmt.Sprint(j.history), correction.Detail) {
		t.Error("forwarded note appeared before its turn")
	}
	s.prepare(ctx, j)
	input := fmt.Sprint(j.history)
	if strings.Count(input, correction.Detail) != 1 {
		t.Error("forwarded note must appear exactly once")
	}
	if !strings.Contains(input, note) || strings.Contains(input, "Private lunch") || !strings.Contains(input, "cancelled") {
		t.Fatal("scoped project context", input)
	}
	j.proposals = []agenttools.Proposal{route}
	if err := s.finish(ctx, j, "Invalid"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("topic initiated another handoff", err)
	}
	j.proposals = nil
	f.complete(j, "6 April")
	j = f.send("", "Those are still our dates")
	j.proposals = []agenttools.Proposal{correction}
	f.complete(j, "Already recorded.")
	if len(f.history(target)) != len(notes)+1 {
		t.Fatal("duplicate note")
	}
	j = f.send("", "The dates moved")
	route.Detail = "Travel on 9 April"
	j.proposals = []agenttools.Proposal{route}
	f.do(WorkChange{Action: "pin", Target: target, Rev: j.targets[target]}, nil)
	if err := s.finish(ctx, j, "Already moved."); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("accepted stale route", err)
	}
	f.complete(j, "")
	if len(f.history(target)) != len(notes)+1 {
		t.Fatal("failed transfer left a note")
	}
}
func (f workspaceFixture) checkBookings(t *testing.T, target string) {
	ctx, s := f.ctx, f.store

	j := f.send("", "My calendar has the studio shoot on Thursday")
	j.proposals = []agenttools.Proposal{{Tool: "record_booking", Title: "Studio shoot", Detail: "Thursday", Source: "calendar"}}
	f.complete(j, "Noted.")
	j = f.send("", "Studio bookings confirmed Wednesday")
	if !strings.Contains(fmt.Sprint(j.history), "Studio shoot") {
		t.Fatal("lost booking context")
	}
	j.proposals = []agenttools.Proposal{{Tool: "record_booking", Title: "Studio shoot", Detail: "Tuesday", Source: "confirmation", Destination: "Studio bookings"}}
	if err := s.finish(ctx, j, "Bad date"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("accepted invented day", err)
	}
	j.proposals[0].Detail = "Wednesday"
	f.complete(j, "The dates disagree.")
	r := f.snapshot().Requests[0]
	if r.Proposal.Tool != "booking_draft" || r.Proposal.Destination != "Studio bookings" || r.Proposal.Calendar != "Thursday" || r.Proposal.Confirmed != "Wednesday" || r.TargetRev != 1 {
		t.Fatal(r)
	}
	f.do(WorkChange{Action: "approve", Target: r.ID}, ErrWorkInvalid)
	edit := WorkChange{Action: "edit_draft", Target: r.ID, Rev: 1, Title: "Date?", Answer: "Please check."}
	edited := f.do(edit, nil).Requests[0]
	if edited.Proposal.Detail != edit.Answer || edited.Proposal.Title != edit.Title || edited.TargetRev != 2 || edited.Proposal.Calendar != "Thursday" {
		t.Fatal(edited)
	}
	f.do(edit, ErrWorkChanged)
	f.do(WorkChange{Action: "dismiss_draft", Target: r.ID, Rev: 2}, nil)
	if next, err := s.claim(ctx); next != nil || err != nil {
		t.Fatal("draft queued a turn", err)
	}

	before := len(f.history(target))
	u := BookingUpdate{Key: "ticket-01", Title: "Rail ticket", Source: "confirmation", Day: "2027-03-03"}
	c := WorkChange{Action: "booking_update", Target: target, Rev: 1, Booking: &u}
	f.do(c, nil)
	u.Source = "calendar"
	f.do(c, nil)
	if len(f.history(target)) != before {
		t.Fatal("equal dates emitted a message")
	}
	c.Rev = 2
	u.Day = "2027-03-04"
	r = f.do(c, nil).Requests[0]
	if r.Topic != target || r.Proposal.Confirmed != "Wednesday, 3 March 2027" || r.Proposal.Calendar != "Thursday, 4 March 2027" {
		t.Fatal(r)
	}
	f.do(c, ErrWorkChanged)
	c.Rev++
	f.do(c, nil)
	msgs := f.history(target)
	if len(msgs) != before+1 || msgs[before].Author != "assistant" || len(msgs[before].Requests) != 1 || msgs[before].Requests[0].ID != r.ID {
		t.Fatal("missing or duplicate notice")
	}
	c.Rev++
	u.Day = "2027-03-03"
	f.do(c, nil)
	if f.history(target)[before].Requests[0].State != "cancelled" {
		t.Fatal("stale draft")
	}
	c.Rev++
	u.Day = "2027-03-05"
	f.do(c, nil)
	c.Rev++
	u.Day, u.Withdraw = "", true
	f.do(c, nil)
	if f.history(target)[before+1].Requests[0].State != "cancelled" {
		t.Fatal("source removed")
	}
	j = f.send("", "My calendar lists the dental visit for March 11, 2027. The clinic confirmed March 12, 2027.")
	j.proposals = []agenttools.Proposal{
		{Tool: "record_booking", Title: "Dentist", Detail: "March 11, 2027", Source: "calendar"},
		{Tool: "record_booking", Title: "Dentist", Detail: "March 12, 2027", Source: "confirmation"},
	}
	f.complete(j, "The dates disagree.")
	j = f.send("", "Remind me later")
	j.proposals = []agenttools.Proposal{{Tool: "schedule_reminder", Detail: "Confirm tickets", At: "24h"}}
	f.complete(j, "Saved a reminder")
}

func (f workspaceFixture) checkScheduledMemory(t *testing.T, now time.Time) {
	ctx, s := f.ctx, f.store
	mem, err := readMemory(ctx, s.db, f.chat)
	if err != nil {
		t.Fatal(err)
	}
	const fact = "Prefer a window seat"
	note := newID()
	change := func(action, body string, version int64) {
		t.Helper()
		data, err := json.Marshal(MemoryChange{ChatID: f.chat, ID: note, Action: action, Body: body, Version: version})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.ChangeMemory(ctx, data); err != nil {
			t.Fatal(err)
		}
	}
	change("add", fact, mem.Version)
	j := f.send("", "Check on my plans")
	j.proposals = []agenttools.Proposal{{Tool: "schedule_followup", At: "5m", Detail: "Review plans"}}
	f.complete(j, "Scheduled")
	j = f.run(t, now, true)
	attempts := 0
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		attempts++
		hasFact := strings.Contains(fmt.Sprint(r.History), fact)
		if hasFact || r.Recall == nil {
			t.Fatal("scheduled memory must be on demand")
		}
		result, e := r.Recall(turn.MemoryQuery{Scope: "global", Query: "window"})
		if e != nil {
			t.Fatal(e)
		}
		if attempts == 1 {
			if len(result.Items) != 1 || result.Items[0].Body != "" {
				t.Fatal("expected metadata only", result)
			}
			open, e := r.Recall(turn.MemoryQuery{Ref: result.Items[0].Ref})
			if e != nil || len(open.Items) != 1 || open.Items[0].Body != fact {
				t.Fatal("missing scheduled memory", open, e)
			}
			change("forget", "", mem.Version+1)
			return turn.Answer{}, turn.ErrBusy
		}
		if len(result.Items) > 0 {
			t.Error("scheduled retry used forgotten memory")
		}
		return turn.Answer{Final: "NO_UPDATE"}, nil
	}, nil)
	if attempts != 2 {
		t.Fatalf("expected one scheduled retry, got %d attempts", attempts)
	}
}

func (f workspaceFixture) checkArchivedBooking(t *testing.T) {
	closed := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: closed, Title: "Appointment"}, nil)
	j := f.send(closed, "Dentist confirmed for March 12, 2027. Archive this topic.")
	j.proposals = []agenttools.Proposal{
		{Tool: "record_booking", Title: "Dentist", Detail: "March 12, 2027", Source: "confirmation"},
		{Tool: "update_topic", Target: closed, State: "archived"},
	}
	f.complete(j, "Saved and archived")
	var archived bool
	if err := f.store.db.QueryRow(f.ctx, `SELECT EXISTS (SELECT FROM topics t JOIN chat_booking_dates b ON t.id=b.topic_id
		WHERE t.id=$1 AND t.state='archived' AND b.confirmed='2027-03-12' AND b.draft_id IS NULL)`, closed).Scan(&archived); err != nil || !archived {
		t.Fatal("missing archived booking", err)
	}

	// A correction can retire the only pending draft in the archive turn.
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Studio"}, nil)
	j = f.send(topic, "Calendar says March 11, 2027. Studio confirmed March 12, 2027.")
	j.proposals = []agenttools.Proposal{
		{Tool: "record_booking", Title: "Studio", Detail: "March 11, 2027", Source: "calendar"},
		{Tool: "record_booking", Title: "Studio", Detail: "March 12, 2027", Source: "confirmation"},
	}
	f.complete(j, "The dates differ.")
	rows := f.history(topic)
	if len(rows) != 2 || len(rows[1].Requests) != 1 || rows[1].Requests[0].State != "pending" {
		t.Fatal("expected a pending studio draft")
	}
	j = f.send(topic, "The studio corrected its confirmation to March 11, 2027. Archive this topic.")
	j.proposals = []agenttools.Proposal{
		{Tool: "record_booking", Title: "Studio", Detail: "March 11, 2027", Source: "confirmation"},
		{Tool: "update_topic", Target: topic, State: "archived"},
	}
	task := newID()
	f.do(WorkChange{Action: "create_task", Target: topic, CommandID: task, Title: "Return keys"}, nil)
	if err := f.store.finish(f.ctx, j, "Corrected and archived"); !errors.Is(err, ErrWorkBusy) {
		t.Fatalf("archive with unrelated unfinished work: %v", err)
	}
	if got := f.history(topic); len(got) != 3 || len(got[1].Requests) != 1 || got[1].Requests[0].State != "pending" {
		t.Fatal("blocked archive did not roll back the correction")
	}
	f.do(WorkChange{Action: "complete", Target: task, Rev: 1}, nil)
	f.complete(j, "Corrected and archived")
	rows = f.history(topic)
	if len(rows) != 4 || len(rows[1].Requests) != 1 || rows[1].Requests[0].State != "cancelled" || rows[3].Body != "Corrected and archived" {
		t.Fatal("expected the stale draft to be cancelled and the reply preserved")
	}
	if err := f.store.db.QueryRow(f.ctx, `SELECT EXISTS (SELECT FROM topics t JOIN chat_booking_dates b ON t.id=b.topic_id
		WHERE t.id=$1 AND t.state='archived' AND b.confirmed=b.calendar AND b.draft_id IS NULL)`, topic).Scan(&archived); err != nil || !archived {
		t.Fatal("missing corrected booking in archive", err)
	}
}

func checkTopicTurns(t *testing.T, ctx context.Context, s *Store, chat string) {
	f := workspaceFixture{t, ctx, s, chat}
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Itinerary"}, nil)
	j := f.send(topic, "My calendar lists the dental visit for March 11, 2027. The clinic confirmed March 12, 2027.")
	j.proposals = []agenttools.Proposal{
		{Tool: "update_topic", Target: topic, State: "archived"},
		{Tool: "ask_feedback", Detail: "Still travelling?"},
	}
	if err := s.finish(ctx, j, "All done"); !errors.Is(err, ErrWorkChanged) {
		t.Fatalf("archive with an unanswerable question: %v", err)
	}
	j.proposals = []agenttools.Proposal{
		{Tool: "record_booking", Title: "Dentist", Detail: "March 11, 2027", Source: "calendar"},
		{Tool: "update_topic", Target: topic, State: "archived"},
		{Tool: "record_booking", Title: "Dentist", Detail: "March 12, 2027", Source: "confirmation"},
	}
	if err := s.finish(ctx, j, "Draft prepared"); !errors.Is(err, ErrWorkBusy) {
		t.Fatalf("archive with a pending booking draft: %v", err)
	}
	j.proposals = nil
	f.complete(j, "Kept open")

	other := topic
	topic, task := newID(), newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Ticket options"}, nil)
	f.do(WorkChange{Action: "create_task", CommandID: task, Title: "Check departures", Target: topic}, nil)
	j = f.send(topic, "Start checking")
	j.proposals = []agenttools.Proposal{{Tool: "run_task", Target: task}}
	f.complete(j, "Checking")
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.task != task || j.interactive {
		t.Fatal("expected delegated task", err)
	}
	const correction = "Only after 10 am"
	s.Process(ctx, j, "", func(ctx context.Context, _ turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		_, err := s.Send(ctx, Command{CommandID: newID(), TopicID: topic, Body: correction}, "")
		return turn.Answer{Final: "09:00"}, err
	}, nil)
	// An unrelated interactive message can still use a reserved slot.
	if _, err := s.Send(ctx, Command{CommandID: newID(), TopicID: other, Body: "Any news?"}, ""); err != nil {
		t.Fatal(err)
	}
	interactive, err := s.NextJob(ctx, true)
	if err != nil || interactive == nil || interactive.topic != other {
		t.Fatal("reserved slot should serve the other conversation", err)
	}
	f.complete(interactive, "No changes")
	if got, err := s.NextJob(ctx, true); err != nil || got != nil {
		t.Fatal("correction overtook task in reserved slot", err)
	}
	retry, err := s.claim(ctx)
	if err != nil || retry == nil || retry.id != j.id {
		t.Fatal("expected task retry", err)
	}
	s.prepare(ctx, retry)
	if retry.owner != correction {
		t.Error("retry lost the correction")
	}
	retry.proposals = []agenttools.Proposal{{Tool: "create_topic", Title: "Hotel", Background: "ask", Detail: "Which room?"}}
	f.complete(retry, "Which room?")
	rows := f.history(topic)
	if len(rows) != 4 || len(rows[3].Requests) != 1 || rows[3].Requests[0].Task != task {
		t.Fatal("expected one combined task reply", rows)
	}
	f.do(WorkChange{Action: "answer", Target: rows[3].Requests[0].ID, Answer: "Double"}, nil)
	resumed, err := s.claim(ctx)
	if err != nil || resumed == nil || resumed.task != task || resumed.topic != topic {
		t.Fatal("task resumed in a different conversation", err)
	}
	f.complete(resumed, "10:30")
}

func overnightPolicy() SchedulePolicy {
	now := time.Now().UTC()
	// Leave a ten-minute daytime window after the test.
	return SchedulePolicy{zone: time.UTC, start: (now.Hour()*60 + now.Minute() + 30) % 1440, end: (now.Hour()*60 + now.Minute() + 20) % 1440, scheduledAI: true, connectorChecks: true}
}

func checkIdentity(f workspaceFixture) {
	f = projectFixture(f)
	stage := func(want string) {
		f.t.Helper()
		hatched, err := f.store.Hatched(f.ctx)
		if err != nil || hatched != (want != "unconfigured" && want != "preparing") {
			f.t.Fatal("wrong login artwork at", want, err)
		}
		got, err := f.store.SetupStage(f.ctx)
		if err != nil || got != want {
			f.t.Fatalf("setup stage %q, want %q: %v", got, want, err)
		}
	}
	stage("unconfigured")
	before := f.snapshot()
	plan := &SetupPlan{ReplyExample: "The train arrives too late. Here are other routes.", OwnerName: "Sam", FirstDay: map[string]string{"work.gmail": "v1"}, Priority: "Anything I promised in a message or a meeting.", AttentionRev: before.Attention.Rev, Days: []string{"mon", "wed"}, Start: "08:15", End: "17:45", WorkOnly: true, HoldPersonal: true, Workflows: []string{"morning", "bad"}}
	c := WorkChange{Action: "set_identity", CommandID: newID(), Title: "River", Status: "custom", Avatar: "#79ABce", Setup: plan}
	f.do(c, ErrWorkInvalid)
	if after := f.snapshot(); after.Identity.Rev != 0 || after.Attention.Rev != before.Attention.Rev || len(before.Briefs) != len(after.Briefs) {
		f.t.Fatal("partial setup persisted")
	}
	plan.Workflows = []string{"morning", "meeting", "followup"}
	c.CommandID = newID()
	f.do(c, nil)
	w := f.do(c, nil)
	if w.Identity != (Identity{Name: "River", Color: "#79ABce", Rev: 1}) || w.Initiative != before.Initiative || w.Paused != before.Paused {
		f.t.Fatal("identity or background permissions changed on replay")
	}
	if !w.Attention.HoursSet || w.Attention.Start != "08:15" || w.Attention.End != "17:45" || !slices.Equal(w.Attention.Days, plan.Days) || w.Attention.Areas["work"].Mode != "work" || w.Attention.Areas["personal"].Digest != "After work" || len(w.Briefs) != len(before.Briefs)+4 {
		f.t.Fatal("missing or repeated setup actions")
	}
	stage("preparing")
	if job, err := f.store.NextJob(f.ctx, true); job != nil || err != nil || f.snapshot().SetupTurn != "" {
		f.t.Fatal("greeting started before preparation", err)
	}
	prep := investigationFixture{f}
	const promise = "Track commitments I make in conversations and meetings."
	for range 2 {
		worker := prep.private("reflection")
		prep.perform(worker, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if r.Memory != nil || r.MCP || !strings.Contains(r.History[0].Body, "slip through the cracks") {
				f.t.Fatal("private setup scope")
			}
			if worker.private.version == setupMemory {
				if strings.Contains(r.History[0].Body, plan.ReplyExample) {
					f.t.Fatal("example leaked into memory")
				}
				return turn.Answer{Final: `{"memories":[{"source":"priority","quote":"Anything I promised in a message or a meeting.","category":"conventions","fact":"` + promise + `"}]}`}
			}
			return turn.Answer{Final: `{"moves":["impact","options"],"attention":[]}`}
		})
		prep.assertJob(worker.id, "done")
	}
	stage("introduction")
	setup, err := f.store.claim(f.ctx)
	if err != nil || setup == nil || f.snapshot().SetupTurn != setup.id || setup.memoryScope() != nil || len(setup.history) != 2 {
		f.t.Fatal("missing introduction", err)
	}
	body := setup.history[0].Body
	if !strings.Contains(body, "Call me Sam.") || !strings.Contains(body, promise) || !strings.Contains(body, "Offer practical alternatives.") || !strings.Contains(body, "prepare for meetings") || strings.Contains(body, plan.Priority) || strings.Contains(body, plan.ReplyExample) {
		f.t.Fatal("wrong introduction context")
	}
	setup.proposals = []agenttools.Proposal{{Tool: "schedule_reminder", Detail: "Unexpected", At: "1h"}}
	if err = f.store.finish(f.ctx, setup, "Denied"); !errors.Is(err, ErrWorkInvalid) {
		f.t.Fatal("accepted unrelated setup action", err)
	}
	setup.proposals = nil
	recoverFixture(f.t, f.ctx, f.store, setup, turn.Answer{Final: "Hi, I’m River. I’ll help you focus."})
	stage("apps")
	var privateBody string
	if err := f.store.db.QueryRow(f.ctx, "SELECT body FROM messages m JOIN chat_entries e ON e.message_id=m.id WHERE m.id=$1 AND e.setup_example IS NULL", setup.id).Scan(&privateBody); err != nil || privateBody == plan.Priority || privateBody == plan.ReplyExample {
		f.t.Fatal("example retained after setup", err)
	}
	n := 0
	var greeting string
	for _, m := range f.history(f.chat) {
		if m.Body == plan.Priority || m.ID == setup.id {
			f.t.Fatal("private setup leaked to chat")
		}
		if strings.HasPrefix(m.Body, "Hi, I’m River.") {
			greeting = m.ID
			if m.MemoriesSaved != 4 || m.MemoriesSuggested != 0 {
				f.t.Fatal("setup receipt", m.MemoriesSaved, m.MemoriesSuggested)
			}
			n++
		}
	}
	memory, err := readMemory(f.ctx, f.store.db, f.chat)
	if err != nil || n != 1 || !slices.ContainsFunc(memory.Notes, func(note Note) bool {
		return note.SavedBy == greeting && note.ProfilePage == "assistant" && strings.Contains(note.Body, "Explain the impact. Offer practical alternatives.")
	}) || !slices.ContainsFunc(memory.Notes, func(note Note) bool {
		return note.SavedBy == greeting && note.Category == "identity" && strings.Contains(note.Body, "prepare for meetings")
	}) || !slices.ContainsFunc(memory.Notes, func(note Note) bool {
		return note.SavedBy == greeting && note.Body == promise && note.Category == "conventions" && note.Origin == "owner"
	}) {
		f.t.Fatal("missing introduction or saved preference", err)
	}
	check, err := f.store.dispatch(f.ctx, time.Now().Add(time.Second), false)
	if err != nil || check == nil || check.check == nil || check.check.Routes["work.gmail"] != "v1" {
		f.t.Fatal("missing first review", err)
	}
	stage("apps")
	if f.snapshot().SetupTurn != check.id {
		f.t.Fatal("missing app review activity")
	}
	check.check.observe("list_events", `{"events":[{"summary":"Design review"}]}`)
	f.complete(check, `{"summary":"Design review tomorrow.","suggestions":["Prepare an agenda","Draft a follow-up"]}`)
	stage("ready")
	if f.snapshot().SetupTurn != "" {
		f.t.Fatal("stale setup activity")
	}
	requests := f.snapshot().Requests
	var found bool
	for _, req := range requests {
		if req.Proposal.Detail == "What would you like help with?" {
			found = true
			f.do(WorkChange{Action: "decline", Target: req.ID}, nil)
		}
	}
	if !found {
		f.t.Fatal("review did not offer a choice")
	}
	var count int
	if err := f.store.db.QueryRow(f.ctx, "SELECT count(*) FROM chat_schedules WHERE assistant_check IS NOT NULL").Scan(&count); err != nil || count != 1 {
		f.t.Fatal("duplicate setup review", err)
	}
	c.CommandID = newID()
	f.do(c, ErrWorkChanged)
	preview := WorkChange{CommandID: newID(), Action: "preview_morning"}
	f.do(preview, nil)
	f.do(preview, nil)
	var previews int
	for _, msg := range f.history(f.chat) {
		if msg.Brief != nil && msg.Brief.Title == "Preview · Start my day" {
			previews++
		}
	}
	if previews != 1 {
		f.t.Fatal("missing or duplicate morning preview", previews)
	}
	edit := WorkChange{Action: "set_identity", Rev: 1, Title: "Fin", Status: "#12zzZZ"}
	f.do(edit, ErrWorkInvalid)
	edit.Status = "#123456"
	if f.do(edit, nil).Identity.Name != "Fin" {
		f.t.Fatal("rename failed")
	}
	f.do(edit, ErrWorkChanged)
	j := f.send("", "What should I call you?")
	if !strings.Contains(j.history[0].Body, `"assistantName":"Fin"`) {
		f.t.Fatal("missing current assistant name in conversation")
	}
	if !strings.Contains(j.history[0].Body, "IDENTITY.md") || !strings.Contains(j.history[0].Body, promise) || !strings.Contains(j.history[0].Body, "SOUL.md") || !strings.Contains(j.history[0].Body, "Call me Sam.") {
		f.t.Fatal("missing onboarding profile")
	}
	if name, err := f.store.CheckCall(f.ctx, f.chat, ""); err != nil || name.Name != "Fin" {
		f.t.Fatal("voice identity", err)
	}
	f.complete(j, "Fin")
	private := f.send("", "/private repeat only this sentence")
	if len(private.history) != 1 || len(private.profileRefs) > 0 || len(private.profileVersions) > 0 {
		f.t.Fatal("private turn contained profile data")
	}
	f.complete(private, "Okay.")
	topic := investigationFixture{f}.topic("Profile isolation")
	note := MemoryChange{ChatID: f.chat, TopicID: topic.ID, Version: topic.MemoryVersion, Action: "add", ID: newID(), Body: "Give the route first.", Category: "core"}
	data, _ := json.Marshal(note)
	page, err := f.store.ChangeMemory(f.ctx, data)
	if err != nil {
		f.t.Fatal(err)
	}
	j = f.send(topic.ID, "Explain this plan.")
	if !strings.Contains(j.history[0].Body, note.Body) || !strings.Contains(j.history[0].Body, promise) {
		f.t.Fatal("missing current topic or global style")
	}
	note.Action, note.Version, note.Body = "edit", page.TopicMemory.Version, "Lead with one decision."
	data, _ = json.Marshal(note)
	if _, err = f.store.ChangeMemory(f.ctx, data); err != nil {
		f.t.Fatal(err)
	}
	if err = f.store.finish(f.ctx, j, "Stale"); !errors.Is(err, ErrWorkChanged) {
		f.t.Fatal("stale profile accepted", err)
	}
	f.complete(j, "")
	j = f.send(topic.ID, "Try again.")
	if strings.Contains(j.history[0].Body, "Give the route first.") || !strings.Contains(j.history[0].Body, "Lead with one decision.") {
		f.t.Fatal("profile edit not applied")
	}
	f.complete(j, "Done")
	j = f.send("", "Compare the other projects.")
	if strings.Contains(j.history[0].Body, note.Body) {
		f.t.Fatal("topic profile escaped")
	}
	f.complete(j, "Done")
	// A single normal chat message can propose all five sections. Nothing
	// becomes an active profile or silently renames the assistant.
	sections := []string{"identity", "communication", "about", "core", "conventions"}
	parts := []string{"Be my planning partner.", "Keep your replies warm.", "I live in Bristol.", "Our agreed base is Bath.", "Compare two sources before recommending a route."}
	j = f.send("", strings.Join(parts, " "))
	for i, part := range parts {
		j.proposals = append(j.proposals, agenttools.Proposal{Tool: "save_memory", Section: sections[i], Detail: part})
	}
	f.complete(j, "Please review these preferences.")
	rows := f.history(f.chat)
	reply := rows[len(rows)-1]
	if reply.MemoriesSuggested != len(parts) || reply.MemoriesSaved != 0 {
		f.t.Fatal("incorrect review counts")
	}
	book, err := readMemory(f.ctx, f.store.db, f.chat)
	if err != nil {
		f.t.Fatal(err)
	}
	for i, part := range parts {
		if !slices.ContainsFunc(book.Notes, func(n Note) bool {
			return n.SavedBy == reply.ID && n.Category == sections[i] && n.Body == part && n.Disputed
		}) {
			f.t.Fatal("missing", sections[i])
		}
	}
	if f.snapshot().Identity.Name != "Fin" {
		f.t.Fatal("changed name")
	}
}

// A standing preference applies across projects. A home city needs review
// and itinerary-specific alternatives stay in the originating topic.
func checkCrossTopicMemory(f workspaceFixture) {
	t, ctx, s := f.t, f.ctx, f.store
	topic := investigationFixture{f}.topic("Travel preference scope")
	receipt := func(saved, suggested int) {
		t.Helper()
		rows := f.history(topic.ID)
		last := rows[len(rows)-1]
		if last.Author != "assistant" || last.MemoriesSaved != saved || last.MemoriesSuggested != suggested {
			t.Fatalf("got %d saves and %d suggestions, want %d and %d", last.MemoriesSaved, last.MemoriesSuggested, saved, suggested)
		}
	}
	const city = "I live in Bath, England"
	const flights = "I prefer nonstop flights. A stop works if I can sleep and still save after paying for a hotel."
	assertGlobal := func(text string, review bool) {
		t.Helper()
		rows := f.history(topic.ID)
		m, err := readMemory(ctx, s.db, f.chat)
		if err != nil || !slices.ContainsFunc(m.Notes, func(n Note) bool {
			return n.SavedBy == rows[len(rows)-1].ID && n.Body == text && n.SourceTopic == topic.ID && n.Disputed == review && (review || n.Category == "travel")
		}) {
			t.Fatal("wrong global memory or review state", err)
		}
	}
	j := f.send(topic.ID, "Yes "+city+" so we could leave from Bristol.")
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Scope: "global", Section: "about", Detail: city}}
	f.complete(j, "Check the city in Global.")
	assertGlobal(city, true)
	receipt(0, 1)
	j = f.send(topic.ID, flights)
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Scope: "global", Section: "travel", Detail: flights}}
	f.complete(j, "Saved your usual flight preferences.")
	assertGlobal(flights, false)
	receipt(1, 0)
	j = f.send(topic.ID, "Help me choose trains")
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "What is your usual seat preference?"}}
	f.complete(j, "What is your usual seat preference?")
	rows := f.history(topic.ID)
	card := rows[len(rows)-1].Requests[0]
	const seat = "I prefer a window seat on trains."
	f.do(WorkChange{Action: "answer", Target: card.ID, Answer: seat}, nil)
	j, err := s.NextJob(ctx, true)
	if err != nil || j == nil || j.id != card.Message {
		t.Fatal("missing pending answer", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Scope: "global", Section: "travel", Detail: seat}}
	f.complete(j, "Saved.")
	assertGlobal(seat, false)
	receipt(1, 0)
	rows = f.history(topic.ID)
	prior := rows[len(rows)-2]
	if prior.ID != card.Message || len(prior.Requests) != 1 || prior.Requests[0].Answer != seat || prior.MemoriesSaved != 0 {
		t.Fatal("answer or original question lost after follow-up")
	}
	local, err := readMemory(ctx, s.db, topic.ID)
	if err != nil || len(local.Notes) != 0 {
		t.Fatal("unexpected duplicate in topic", err)
	}
	j = f.send(topic.ID, "I prefer direct flights for this trip.")
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Scope: "global", Section: "travel", Detail: "I prefer direct flights"}}
	if err := s.finish(ctx, j, "Global"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("stripped qualifier accepted", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Section: "project", Detail: j.owner}}
	f.complete(j, "Kept that here.")
	receipt(1, 0)
	j = f.send(topic.ID, "Save the train and hotel choices for this trip.")
	j.proposals = []agenttools.Proposal{{Tool: "save_memory", Section: "travel", Detail: "Use regional trains."}, {Tool: "save_memory", Section: "lodging", Detail: "Choose a small inn."}, {Tool: "save_memory", Section: "core", Detail: "Try the scenic route."}}
	f.complete(j, "Saved the choices and suggested a note.")
	receipt(2, 1)
	rows = f.history(topic.ID)
	reply := rows[len(rows)-1].ID
	// Use the same scoped, message-free read as the receipt sheet.
	linked := func(want int) *MemorySnapshot {
		t.Helper()
		p, err := s.History(ctx, Window{Workspace: true, Scope: topic.ID, Cursor: 1, Limit: 50})
		if err != nil || len(p.Messages) != 0 || p.TopicMemory == nil {
			t.Fatal("could not load receipt", err)
		}
		count := 0
		for _, n := range p.TopicMemory.Notes {
			if n.SavedBy == reply {
				count++
			}
		}
		if count != want || slices.ContainsFunc(p.Memory.Notes, func(n Note) bool { return n.SavedBy == reply }) {
			t.Fatalf("wrong receipt scope or count: %d, expected %d", count, want)
		}
		return p.TopicMemory
	}
	book := linked(3)
	proposed := book.Notes[len(book.Notes)-1]
	for _, step := range []struct {
		action, body, id string
		remaining        int
	}{
		{"edit", proposed.Body, proposed.ID, 3},
		{"edit", "Use the scenic ferry.", proposed.ID, 2},
		{"forget", "", book.Notes[1].ID, 1},
	} {
		data, err := json.Marshal(MemoryChange{ChatID: f.chat, TopicID: topic.ID, Version: book.Version, Action: step.action, Body: step.body, ID: step.id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.ChangeMemory(ctx, data); err != nil {
			t.Fatal(err)
		}
		book = linked(step.remaining)
		receipt(2, 1)
	}
	j = f.send(topic.ID, "Check the itinerary.")
	f.complete(j, "No changes.")
	receipt(0, 0)
	const short = "for short journeys I want direct trains whenever available."
	const transit = "Also I prefer leaving late enough for the first bus."
	j = f.send(topic.ID, "15% is fine, "+short+" "+transit)
	j.proposals = []agenttools.Proposal{
		{Tool: "save_memory", Section: "project", Detail: "15% is fine"},
		{Tool: "save_memory", Scope: "global", Section: "core", Detail: short},
		{Tool: "save_memory", Scope: "global", Section: "travel", Detail: transit},
	}
	f.complete(j, "Two preferences are ready to review.")
	receipt(1, 2)
	local, err = readMemory(ctx, s.db, topic.ID)
	if err != nil || !slices.ContainsFunc(local.Notes, func(n Note) bool { return n.Category == "project" && n.Body == "15% is fine" && !n.Disputed }) {
		t.Fatal("lost local decision", err)
	}
	assertGlobal(short, true)
	assertGlobal(transit, true)
	topic = *f.snapshot().topic(topic.ID)
	w := f.do(WorkChange{Action: "topic_context", Target: topic.ID, Rev: topic.Rev, Area: "family travel", Status: "save"}, nil)
	if w.topic(topic.ID).Context.Area != "family travel" || w.Attention.Areas["family travel"].Mode != "anytime" {
		t.Fatal("custom area missing or unexpected notification rule")
	}
}
