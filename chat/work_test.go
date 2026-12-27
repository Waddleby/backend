package chat

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
)

// A run that ends must never read as a finished task without a reason.
func TestSettlement(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	goal := taskGoal{title: "Collect the receipts", doneWhen: "Every receipt has a source", notes: "Found 3", left: 2}
	open := taskGoal{title: "Collect the receipts", left: 2}
	spent := goal
	spent.left = 0
	settle := func(state, reference, detail, at string) *agenttools.Proposal {
		return &agenttools.Proposal{Tool: "settle_task", State: state, Status: "11 ready, 1 missing", Reference: reference, Detail: detail, At: at}
	}
	const reply = "All 12 receipts have a source. The list is below."
	for _, tc := range []struct {
		name           string
		goal           taskGoal
		p              *agenttools.Proposal
		state, outcome string
		resume, wakes  bool
	}{
		{"silence with a goal", goal, nil, "done", "unconfirmed", false, false},
		{"silence without a goal", open, nil, "done", "", false, false},
		{"proof is in the reply", goal, settle("done", "All 12 receipts have a source", "", ""), "done", "confirmed", false, false},
		{"proof is made up", goal, settle("done", "The accountant agreed", "", ""), "done", "unconfirmed", false, false},
		{"one word is no proof", goal, settle("done", "receipts", "", ""), "done", "unconfirmed", false, false},
		{"claim without a goal", open, settle("done", "All 12 receipts have a source", "", ""), "done", "", false, false},
		{"wait", goal, settle("wait", "", "Asked twice", "48h"), "waiting", "", false, true},
		{"wait in the past", goal, settle("wait", "", "Asked twice", "2026-12-26T09:00:00Z"), "failed", "blocked", false, false},
		{"wait without turns", spent, settle("wait", "", "Asked twice", "48h"), "failed", "blocked", false, false},
		{"continue", goal, settle("continue", "", "Found 7", ""), "waiting", "", true, false},
		{"continue without progress", goal, settle("continue", "", "Found 3", ""), "failed", "blocked", false, false},
		{"continue without turns", spent, settle("continue", "", "Found 7", ""), "failed", "blocked", false, false},
		{"blocked", goal, settle("blocked", "", "", ""), "failed", "blocked", false, false},
	} {
		got := tc.goal.settle(tc.p, reply, now)
		if got.state != tc.state || got.outcome != tc.outcome || got.resume != tc.resume || (got.wake != nil) != tc.wakes || got.line == "" {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestWorkItems(t *testing.T) {
	due := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	email := agenttools.Proposal{Tool: "connector_write", Integration: "google", Operation: "create_email", Goal: "Get the hotel’s confirmation"}
	w := &Workspace{
		Topics: []WorkTopic{{ID: "old", Archived: true}},
		Tasks: []WorkTask{
			{ID: "todo", Title: "Buy clay", State: "open", Rev: 1}, {ID: "asks", Title: "Compare", State: "waiting", Rev: 4},
			{ID: "waits", Title: "Check the fare", State: "waiting", Status: "No change yet", Rev: 5},
			{ID: "ready", Title: "Receipts", State: "done", Status: "11 ready, 1 missing", Rev: 6}, {ID: "read", Title: "Lease", State: "done", Rev: 7},
			{ID: "stuck", Title: "Visa", State: "failed", Status: "The site needs your passport number", Rev: 8},
			{ID: "crashed", Title: "Route", State: "failed", Status: "Reading maps", Rev: 9}, {ID: "stopped", Title: "Old plan", State: "cancelled", Rev: 10},
			{ID: "hidden", Topic: "old", Title: "Archived", State: "open"},
		},
		Requests: []Request{
			{ID: "q", Task: "asks", State: "pending", Proposal: agenttools.Proposal{Tool: "ask_feedback", Detail: "Which one?"}},
			{ID: "draft", State: "pending", Proposal: email}, {ID: "sent", State: "approved", Delivery: "completed", Proposal: email},
			{ID: "sending", State: "approved", Delivery: "executing", Proposal: email}, {ID: "lost", State: "approved", Delivery: "unknown", Proposal: email},
			{ID: "arrived", State: "approved", Delivery: "completed", Proposal: email}, {ID: "bounced", State: "approved", Delivery: "failed", Proposal: email},
			{ID: "refused", State: "declined", Proposal: email}, {ID: "replied", State: "answered", Proposal: agenttools.Proposal{Tool: "ask_feedback", Detail: "Which day?"}},
			{ID: "agent", State: "pending", Proposal: agenttools.Proposal{Tool: agenttools.CodingRequest, Title: "Speed up search"}, Coding: &codingView{Questions: []agenttools.CodingQuestion{{Prompt: "Which build?"}}}},
			{ID: "permit", State: "pending", Proposal: agenttools.Proposal{Tool: agenttools.CodingRequest, Title: "Upgrade the SDK"}, Coding: &codingView{}},
			{ID: "dismissed", State: "declined", Proposal: agenttools.Proposal{Tool: agenttools.CodingRequest, Title: "Old question"}},
		},
		Commitments: []Commitment{
			{ID: "c", WriteID: "sent", Title: "Get the hotel’s confirmation", State: "waiting", WaitingOn: "other", Due: due, Rev: 2},
			{ID: "mine", Title: "Call Ana", State: "waiting", WaitingOn: "owner", Due: due}, {ID: "late", Title: "Quote", State: "due", WaitingOn: "other", Due: due},
		},
		Schedules: []Schedule{{ID: "weekly", Kind: "recurring", Cadence: "weekly", Detail: "Keep invoices paid", Due: &due, Rev: 3},
			{ID: "once", Kind: "research", Detail: "Hotels", Running: true}, {ID: "own", Kind: "followup", Managed: true}},
	}
	var facts workFacts
	facts.Tasks = map[string]struct {
		Outcome  string     `json:"outcome"`
		Wake     *time.Time `json:"wakeAt"`
		Accepted bool       `json:"accepted"`
	}{"waits": {Wake: &due}, "read": {Accepted: true}, "stuck": {Outcome: "blocked"}}
	facts.Runs = map[string]string{"weekly": "failed"}
	facts.Stopped = []Schedule{{ID: "ended", Kind: "recurring", Cadence: "daily", Detail: "News", Due: &due, Rev: 9}}
	got := map[string]WorkItem{}
	var order []string
	for _, item := range workItems(w, facts) {
		if got[item.ID].ID != "" {
			t.Error("listed twice", item.ID)
		}
		got[item.ID], order = item, append(order, item.ID)
	}
	for _, want := range []struct{ id, group, phase, line, stop, reopen, check string }{
		{"asks", "needs", "decide", "Has a question for you", "cancel", "", ""},
		{"draft", "needs", "decide", "Email ready to review", "", "", ""},
		{"agent", "needs", "decide", "Has a question for you in T3 Code", "", "", ""},
		{"permit", "needs", "decide", "Needs your permission in T3 Code", "", "", ""},
		{"lost", "needs", "failed", "Check if it was sent", "", "", ""},
		{"late", "needs", "decide", "Still no reply", "cancel_commitment", "", "reopen_commitment"},
		{"ready", "needs", "ready", "11 ready, 1 missing", "", "reopen", ""},
		{"stuck", "needs", "failed", "The site needs your passport number", "cancel", "", ""},
		{"crashed", "needs", "failed", "Couldn’t finish", "cancel", "", ""},
		{"sending", "progress", "working", "Sending", "", "", ""},
		{"sent", "progress", "waiting", "No reply yet", "cancel_commitment", "", ""},
		{"waits", "progress", "waiting", "No change yet", "cancel", "", "check_task"},
		{"weekly", "progress", "waiting", "The last check failed", "cancel_schedule", "", ""},
		{"once", "progress", "working", "Searching public sources", "cancel_schedule", "", ""},
		{"todo", "todo", "todo", "", "cancel", "", ""},
		{"mine", "todo", "todo", "", "cancel_commitment", "", ""},
		{"read", "closed", "done", "", "", "reopen", ""},
		{"stopped", "closed", "stopped", "Stopped", "", "reopen", ""},
		{"ended", "closed", "stopped", "Stopped", "", "resume_schedule", ""},
		{"arrived", "closed", "done", "Sent", "", "", ""},
		{"bounced", "closed", "stopped", "It couldn’t be sent", "", "", ""},
		{"refused", "closed", "stopped", "You declined it", "", "", ""},
	} {
		name := func(a *WorkAction) string {
			if a == nil {
				return ""
			}
			return a.Action
		}
		item := got[want.id]
		if item.Group != want.group || item.Phase != want.phase || item.Line != want.line ||
			name(item.Actions.Stop) != want.stop || name(item.Actions.Reopen) != want.reopen || name(item.Actions.Check) != want.check {
			t.Errorf("%s: %+v", want.id, item)
		}
	}
	if len(got) != 22 || got["weekly"].Actions.Final || !got["once"].Actions.Final || got["sent"].Actions.Stop.Target != "c" {
		t.Error("unexpected items or stop", order)
	}
	groups := []string{"needs", "progress", "todo", "closed"}
	if !slices.IsSortedFunc(order, func(a, b string) int {
		return slices.Index(groups, got[a].Group) - slices.Index(groups, got[b].Group)
	}) {
		t.Error("groups out of order", order)
	}
}

// Run a task through waiting, a stop that reopens, an answer and a result.
func TestFollowTaskDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	policy, err := NewSchedulePolicy("UTC", "22:00-07:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db, schedule: policy, Metrics: telemetry.New("worker", io.Discard)}
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_entries SET state='failed' WHERE state IN ('queued','running')"); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, store, main}
	task := newID()
	item := func(w *Workspace) WorkItem {
		t.Helper()
		i := slices.IndexFunc(w.Work, func(v WorkItem) bool { return v.ID == task })
		if i < 0 {
			t.Fatal("task missing from the list")
		}
		return w.Work[i]
	}
	send := func(a *WorkAction, want error) *Workspace {
		t.Helper()
		if a == nil {
			t.Fatal("missing action")
		}
		return f.do(WorkChange{Action: a.Action, Target: a.Target, Rev: a.Rev}, want)
	}
	claim := func() *Job {
		t.Helper()
		j, err := store.claim(ctx)
		if err != nil || j == nil || j.task != task {
			t.Fatal("task turn not claimed", j, err)
		}
		return j
	}
	settle := func(j *Job, body string, p agenttools.Proposal) *Workspace {
		t.Helper()
		p.Tool = "settle_task"
		j.proposals = append(j.proposals, p)
		f.complete(j, body)
		return f.snapshot()
	}
	f.do(WorkChange{CommandID: task, Action: "create_task", Title: "Watch the ferry timetable"}, nil)
	if _, err := db.Exec(ctx, "UPDATE chat_tasks SET done_when='The new timetable is published' WHERE id=$1", task); err != nil {
		t.Fatal(err)
	}
	send(item(f.snapshot()).Actions.Start, nil)
	j := claim()
	if text := j.history[len(j.history)-1].Body; !strings.Contains(text, "Done when: The new timetable is published") {
		t.Fatal("goal missing from the request", text)
	}
	w := settle(j, "Not published yet.", agenttools.Proposal{State: "wait", Status: "Not published yet", Detail: "The operator said this week.", At: "24h"})
	waiting := item(w)
	if waiting.Phase != "waiting" || waiting.Next == nil || waiting.Line != "Not published yet" {
		t.Fatalf("%+v", waiting)
	}
	if err := store.wakeTasks(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if j, err := store.claim(ctx); err != nil || j != nil && j.task == task {
		t.Fatal("woke before the check was due", err)
	}
	// Stop wins over a check that is already due, and Reopen brings it back.
	send(waiting.Actions.Stop, nil)
	if err := store.wakeTasks(ctx, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	stopped := item(f.snapshot())
	if stopped.Phase != "stopped" || stopped.Group != closedWork {
		t.Fatalf("a stopped task woke: %+v", stopped)
	}
	w = send(stopped.Actions.Reopen, nil)
	if again := item(w); again.Phase != "waiting" || again.Next == nil || !again.Next.Equal(*waiting.Next) {
		t.Fatalf("reopen lost the check: %+v", again)
	}
	send(waiting.Actions.Check, ErrWorkChanged)
	if err := store.wakeTasks(ctx, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	j = claim()
	if text := j.history[len(j.history)-1].Body; !strings.Contains(text, "The operator said this week.") || !strings.Contains(text, "check you planned is due") {
		t.Fatal("continuation lost its notes", text)
	}
	// A question keeps the task open even when the run also claims to be done.
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Weekdays or weekends?"}}
	w = settle(j, "Which days matter?", agenttools.Proposal{State: "done", Status: "Done"})
	if asked := item(w); asked.Phase != "decide" || asked.Request == "" {
		t.Fatalf("question did not reach the owner: %+v", asked)
	}
	f.do(WorkChange{Action: "answer", Target: item(w).Request, Answer: "Weekdays"}, nil)
	w = settle(claim(), "The new timetable is published. Weekday ferries leave at 08:10.", agenttools.Proposal{State: "done", Status: "First ferry at 08:10", Reference: "The new timetable is published."})
	ready := item(w)
	page, err := store.WorkDetail(ctx, task)
	if err != nil || ready.Phase != "ready" || page.Work.Unchecked || !strings.Contains(page.Work.Result, "08:10") {
		t.Fatalf("%+v %+v %v", ready, page.Work, err)
	}
	var kinds []string
	for _, l := range page.Work.Log {
		kinds = append(kinds, l.Kind)
	}
	if want := []string{"result", "answered", "asked", "woke", "reopened", "stopped", "waiting", "started"}; !slices.Equal(kinds, want) {
		t.Fatal("history", kinds)
	}
	if closed := item(send(ready.Actions.Done, nil)); closed.Phase != "done" || closed.Group != closedWork {
		t.Fatalf("%+v", closed)
	}
	if closed := item(f.snapshot()); closed.Message != page.Work.Log[6].Message || closed.Message == "" {
		t.Fatal("the card lost its first reply", closed.Message)
	}
	// A routine stops and starts again on its own days.
	routine := newID()
	if _, err := db.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
 VALUES($1,$2,'recurring','Check invoices','weekly','UTC',now()-interval '20 days',now()+interval '1 day')`, routine, main); err != nil {
		t.Fatal(err)
	}
	task = routine
	w = send(item(f.snapshot()).Actions.Stop, nil)
	w = send(item(w).Actions.Reopen, nil)
	if back := item(w); back.Phase != "waiting" || back.Repeat != "weekly" || back.Next == nil || !back.Next.After(time.Now()) {
		t.Fatalf("%+v", back)
	}
	// Every answer the list offers for a promise has to work, also once it is due.
	promise := newID()
	if _, err := db.Exec(ctx, `INSERT INTO chat_commitments(id,topic_id,origin,title,waiting_on,due_at,state)
 SELECT $1,topic_id,id,'Studio Nord sends the plans','other',now()-interval '1 hour','due' FROM messages WHERE topic_id=$2 LIMIT 1`, promise, main); err != nil {
		t.Fatal(err)
	}
	task = promise
	for _, step := range []struct {
		pick        func(WorkActions) *WorkAction
		phase, line string
	}{
		{func(a WorkActions) *WorkAction { return a.Check }, "waiting", "No reply yet"},
		{func(a WorkActions) *WorkAction { return a.Stop }, "stopped", "Stopped"},
		{func(a WorkActions) *WorkAction { return a.Reopen }, "waiting", "No reply yet"},
		{func(a WorkActions) *WorkAction { return a.Done }, "done", ""},
		{func(a WorkActions) *WorkAction { return a.Reopen }, "waiting", "No reply yet"},
	} {
		now := item(send(step.pick(item(f.snapshot()).Actions), nil))
		if now.Phase != step.phase || step.line != "" && now.Line != step.line || now.Phase == "waiting" && !now.Next.After(time.Now()) {
			t.Fatalf("%+v", now)
		}
	}
	reminder := newID()
	if _, err := db.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
 VALUES($1,$2,'reminder','Water the plants','once','UTC',now()+interval '1 day',now()+interval '1 day')`, reminder, main); err != nil {
		t.Fatal(err)
	}
	task = reminder
	w = send(item(f.snapshot()).Actions.Stop, nil)
	if slices.ContainsFunc(w.Work, func(v WorkItem) bool { return v.ID == reminder }) {
		t.Fatal("a stopped reminder stayed listed")
	}
	if _, err := store.WorkDetail(context.WithoutCancel(ctx), newID()); err == nil {
		t.Fatal("unknown item opened")
	}
}
