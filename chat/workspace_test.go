package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func checkWorkspace(t *testing.T, ctx context.Context, s *Store, chat string) {
	f := workspaceFixture{t, ctx, s, chat}
	f.checkTopicsAndTasks(t)
	trip, now := f.checkSchedules(t)
	f.checkResearch(t, now.Add(24*time.Hour))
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
	switch c.Action {
	case "answer", "approve", "decline", "dismiss":
		f.decide(c, want)
		return f.snapshot()
	}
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

// decide settles a question the way a client does.
func (f workspaceFixture) decide(c WorkChange, want error) {
	f.t.Helper()
	d := PromptDecision{ID: c.Target, Action: c.Action, Selections: c.Selections}
	if c.Answer != "" {
		d.Text = &c.Answer
	}
	data, _ := json.Marshal(promptCommand{cmp.Or(c.CommandID, newID()), []PromptDecision{d}})
	if _, err := f.store.DecidePrompts(f.ctx, data); !errors.Is(err, want) {
		f.t.Fatalf("%s got %v want %v", c.Action, err, want)
	}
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
	p, err := f.store.History(f.ctx, Window{Forward: true, Limit: 10})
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

// restarts checks that a reply from before something was forgotten is refused,
// and ends the turn.
func (f workspaceFixture) restarts(j *Job, text string) {
	f.t.Helper()
	if err := f.store.finish(f.ctx, j, text); !errors.Is(err, errNewInput) {
		f.t.Fatal("a reply in progress carried forgotten content over", err)
	}
	f.complete(j, "")
}

func (f workspaceFixture) history(topic string) []Message {
	t := f.t
	t.Helper()
	page, err := f.store.History(f.ctx, Window{Scope: topic, Cursor: 1 << 62, Limit: 100})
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
	if len(main[len(main)-1].Prompts) != 0 || len(question) != 1 || question[0].Author != "assistant" ||
		len(question[0].Prompts) != 1 || question[0].Prompts[0].ID != w.Requests[0].ID ||
		question[0].Prompts[0].Question.Mode != "multiple" || question[0].Prompts[0].Question.Options[1].Label != "Temples" ||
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
	// From here on the assistant has a name and a reworded note applies. Tasks
	// and the follow-ups of checkSchedules must still finish in one run.
	f.do(WorkChange{Action: "set_identity", Title: "Pip", Status: "plan"}, nil)
	f.rewrite("", "Train", "edit", "Night train")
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
		f.do(WorkChange{Action: "answer", Target: feedback.Target, Selections: invalid}, ErrPromptInvalid)
	}
	f.do(WorkChange{Action: "approve", Target: feedback.Target, Selections: []string{"1"}}, ErrPromptInvalid)
	before := f.history(topic.ID)
	f.do(feedback, nil)
	f.do(feedback, nil)
	f.do(WorkChange{Action: "decline", Target: feedback.Target}, ErrPromptChanged)
	after := f.history(topic.ID)
	card := after[len(after)-1]
	if len(before) != len(after) || card.Author != "assistant" || len(card.Prompts) != 1 ||
		!slices.Equal(card.Prompts[0].Question.Selected, feedback.Selections) || card.Prompts[0].Result != "Relaxed" || card.Prompts[0].Title != "What pace?" ||
		card.Prompts[0].Continuation != "queued" || card.State != nil {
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
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Does this itinerary look right?"}}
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
	s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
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
	if err != nil || len(mem.Notes) != 3 || mem.Notes[2].Body != "Travel slowly." || len(f.snapshot().Requests) != 4 {
		t.Fatal("automatic memory", err)
	}
	j = f.send("", "Plan a route")
	if strings.Contains(fmt.Sprint(j.history), "Travel slowly.") {
		t.Fatal("memory leaked into chat")
	}
	addID := mem.Notes[2].ID
	raw, _ := json.Marshal(MemoryChange{ChatID: chat, Action: "forget", ID: addID, Version: mem.Version})
	if _, err := s.ChangeMemory(ctx, raw); err != nil {
		t.Fatal(err)
	}
	laterID := newID()
	if _, err := s.Send(ctx, Command{CommandID: laterID, Body: "What projects?"}, ""); err != nil {
		t.Fatal(err)
	}
	if cursor, _ := s.prepare(ctx, j); cursor != j.seq {
		t.Fatal("steered into forgotten context")
	}
	f.restarts(j, "I will check the route.")
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.id != laterID {
		t.Fatal("expected a fresh context", err)
	}
	for _, l := range j.history {
		if strings.Contains(l.Body, "Travel slowly.") {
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
		if m.TopicID != "" {
			continue
		}
		if len(m.TopicLinks) > 0 {
			if len(m.TopicLinks) != 1 || m.TopicLinks[0] != topic.ID || m.Author != "assistant" {
				t.Fatal("wrong topic link")
			}
			linked++
		}
		if m.Body == "Changed" {
			t.Fatal("published a rolled back message")
		}
	}
	if linked != 4 {
		t.Fatal("expected all saved topic links", linked)
	}

}

// wish saves how the owner wants messages to read.
func (f workspaceFixture) wish(t *testing.T, text string) {
	t.Helper()
	if err := f.store.connectorChange(f.ctx, func(tx pgx.Tx) (bool, error) {
		m, err := readMemory(f.ctx, tx, f.chat)
		if err != nil {
			return false, err
		}
		return true, m.apply(f.ctx, tx, MemoryChange{Action: "add", ID: newID(), ChatID: f.chat, Version: m.Version, Category: "communication", Body: text})
	}); err != nil {
		t.Fatal(err)
	}
}

// rewrite edits or forgets a note the way the Memory screen does.
func (f workspaceFixture) rewrite(topic, old, action, body string) *MemorySnapshot {
	f.t.Helper()
	book := topic
	if book == "" {
		book = f.chat
	}
	m, err := readMemory(f.ctx, f.store.db, book)
	if err != nil {
		f.t.Fatal(err)
	}
	i := slices.IndexFunc(m.Notes, func(n Note) bool { return n.Body == old })
	if i < 0 {
		f.t.Fatal("no such note", old)
	}
	data, _ := json.Marshal(MemoryChange{ChatID: f.chat, TopicID: topic, ID: m.Notes[i].ID, Version: m.Version, Action: action, Body: body})
	if _, err := f.store.ChangeMemory(f.ctx, data); err != nil {
		f.t.Fatal(err)
	}
	if m, err = readMemory(f.ctx, f.store.db, book); err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f workspaceFixture) checkSchedules(t *testing.T) (string, time.Time) {
	f.wish(t, "Keep follow-ups short.")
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
	if !j.scheduled || j.interactive || j.topic != trip || !strings.Contains(j.history[len(j.history)-1].Body, "Suggest a train") || !strings.Contains(j.history[0].Body, "Keep follow-ups short.") {
		t.Fatal(j)
	}
	attempts := 0
	s.Process(ctx, j, func(_ context.Context, r turn.Request, u <-chan turn.Update, preview func(string)) (turn.Answer, error) {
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

	f.checkInterruptedFollowup(t, now)
	return trip, now
}

// The owner writes or forgets a wish while a one-time follow-up runs. It must
// arrive once, after the answer to the owner.
func (f workspaceFixture) checkInterruptedFollowup(t *testing.T, now time.Time) {
	const wish, message = "Keep follow-ups short.", "Is the stove packed?"
	for _, during := range [][]string{{wish}, {message}, {message, wish}} {
		if len(during) > 1 {
			f.wish(t, wish)
		}
		j := f.send("", "Ask me about the tent later")
		j.proposals = []agenttools.Proposal{{Tool: "schedule_followup", At: "5m", Detail: "Ask about the tent"}}
		f.complete(j, "Planned.")
		before := len(f.history(""))
		run := func(send []string, answer string) {
			t.Helper()
			now = now.Add(time.Minute)
			j := f.run(t, now, true)
			f.store.Process(f.ctx, j, func(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
				if send == nil && slices.Contains(during, wish) && strings.Contains(r.History[0].Body, wish) {
					t.Error("forgotten wish in the prompt")
				}
				for _, text := range send {
					if text == wish {
						f.rewrite("", wish, "forget", "")
						continue
					}
					if _, err := f.store.Send(f.ctx, Command{CommandID: newID(), Body: text}, ""); err != nil {
						t.Error(err)
					}
				}
				if len(send) == 1 && send[0] == message {
					<-ctx.Done() // Stopped while it works. Otherwise the answer is ready.
					return turn.Answer{}, ctx.Err()
				}
				return turn.Answer{Final: answer}, nil
			}, nil)
		}
		run(during, "Too early.")
		if a := f.snapshot().Activity[0]; a.Outcome != "silent" {
			t.Fatal("interrupted follow-up", during, a.Outcome)
		}
		want := []string{"Did you order the tent?"}
		if during[0] == message {
			f.run(t, now, false)
			owner, err := f.store.claim(f.ctx)
			if err != nil || owner == nil {
				t.Fatal("owner waits", err)
			}
			f.complete(owner, "Yes, it is.")
			want = append([]string{"Yes, it is."}, want...)
		}
		run(nil, "Did you order the tent?")
		f.run(t, now, false)
		var got []string
		for _, m := range f.history("")[before:] {
			if m.Author == "assistant" && !strings.HasPrefix(m.Body, "Forgot the note") {
				got = append(got, m.Body)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("after %q got %q, want %q", during, got, want)
		}
	}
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

func (f workspaceFixture) checkResearch(t *testing.T, now time.Time) {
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
	if row := main[len(main)-1]; !slices.Equal(row.TopicLinks, []string{links[0].Topic}) || len(row.Prompts) != 0 {
		t.Fatal("expected a single link to the new research topic", row)
	}
	now = now.Add(24 * time.Hour)
	f.do(WorkChange{Action: "pause"}, nil)
	f.run(t, now, false)
	f.do(WorkChange{Action: "resume"}, nil)
	// An earlier choice of a single researcher is ignored, stored or sent.
	if _, err := s.db.Exec(ctx, "UPDATE attention_settings SET research_team=false"); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "research_team", Rev: 1, Status: "off"}, nil)
	j = f.run(t, now, true)
	if !j.team || len(j.parts) != 2 || !j.research || j.interactive || j.topic != links[0].Topic || len(j.history) != 1 || strings.Contains(j.history[0].Body, "Private") || !strings.Contains(j.history[0].Body, "Tokyo Station") {
		t.Fatal("research isolation", j)
	}
	questions := f.history(j.topic)
	if len(questions) != 1 || len(questions[0].Prompts) != 1 || questions[0].Prompts[0].State != "pending" || strings.Contains(j.history[0].Body, "How many nights") {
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
	tokyo := j.topic
	j = f.send(tokyo, "Also compare transit")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Compare Tokyo transit"}}
	f.complete(j, "Checking transit")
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
	j = f.send(tokyo, "Compare hotel rates")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Compare Tokyo hotel rates"}}
	f.complete(j, "I started the comparison.")
	// The owner writes in the same topic while the search runs.
	running := f.run(t, now.Add(24*time.Hour), true)
	if running.topic != tokyo || !running.independentResearch {
		t.Fatal("missing independent research lease")
	}
	var reply *Job
	var followUp string
	s.Process(ctx, running, func(live context.Context, r turn.Request, updates <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Team == turn.Lead {
			return turn.Answer{}, turn.ErrFailed // One search takes the whole brief.
		}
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
}

func overnightPolicy() SchedulePolicy {
	now := time.Now().UTC()
	// Leave a ten-minute daytime window after the test.
	return SchedulePolicy{zone: time.UTC, start: (now.Hour()*60 + now.Minute() + 30) % 1440, end: (now.Hour()*60 + now.Minute() + 20) % 1440, scheduledAI: true, connectorChecks: true}
}
