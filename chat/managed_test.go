package chat

import (
	"strings"
	"testing"
	"time"
)

func TestManagedDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false, initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", 8, -1)
	cfg.DailyUpdates = 100
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t, ctx, s, main}
	id := newID()
	w := f.do(WorkChange{Action: "create_topic", CommandID: id, Title: "Workshop"}, nil)
	topic := w.topic(id)
	if topic == nil {
		t.Fatal("missing project")
	}
	start := WorkChange{Action: "manage_project", Target: id, Rev: topic.Rev, Status: "start", Title: "Organize a two-day workshop"}
	f.do(start, nil)
	f.do(start, ErrWorkChanged)
	change := func(status, title string, expect error) *Workspace {
		return f.do(WorkChange{Action: "manage_project", Target: id, Rev: f.snapshot().topic(id).Rev, Status: status, Title: title}, expect)
	}
	change("research", "private@example.org", ErrWorkInvalid)
	if w := change("research", "What are the standard room layouts for workshops?", nil); len(w.Schedules) == 0 {
		t.Fatal("no research")
	}
	if w := change("pause", "", nil); !w.topic(id).ManagedPaused || len(w.Schedules) != 0 {
		t.Fatal("did not pause and cancel")
	}
	change("research", "Unapproved research", ErrWorkChanged)
	if w := change("resume", "", nil); w.topic(id).ManagedPaused || w.topic(id).ManagedGoal != start.Title {
		t.Fatal("lost goal")
	}

	now := time.Now()
	const question = "What are the standard room layouts for workshops?"
	change("research", question, nil)
	failed := f.run(t, now.Add(time.Minute), true)
	if !failed.research || len(failed.history) != 1 || !strings.Contains(failed.history[0].Body, question) || strings.Contains(failed.history[0].Body, start.Title) {
		t.Fatal("wrong delegated research scope")
	}
	failed.reason = "timeout"
	f.complete(failed, "")
	activity := f.snapshot().Activity[0]
	if activity.RetryRev < 1 || activity.Failure != "timeout" {
		t.Fatal("missing failed delegated research retry", activity)
	}
	retry := WorkChange{Action: "retry_research", Target: activity.ID, Rev: activity.RetryRev}
	f.do(retry, nil)
	f.do(retry, ErrWorkChanged)
	retried := f.run(t, now.Add(2*time.Minute), true)
	if !retried.research || !strings.Contains(retried.history[0].Body, question) {
		t.Fatal("wrong delegated retry")
	}
	retried.reason = "timeout"
	f.complete(retried, "")
	last := f.snapshot().Activity[0]
	if last.RetryRev < 1 {
		t.Fatal("missing second failure")
	}
	change("stop", "", nil)
	f.do(WorkChange{Action: "retry_research", Target: last.ID, Rev: last.RetryRev}, ErrWorkChanged)
	change("start", start.Title, nil)
	now = now.Add(3 * time.Minute)
	check := func(at time.Time) {
		if err := s.reviewProjects(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	check(now)
	run := f.run(t, now.Add(time.Minute), true)
	if run.reviewID == "" || !strings.Contains(run.history[0].Body, "outline") {
		t.Fatal("missing outline")
	}
	f.complete(run, `{"milestones":[{"title":"Review facilities"},{"title":"Draft an agenda"},{"title":"Send invitations","after":[1,2]}]}`)
	w = f.snapshot()
	if len(w.Tasks) != 3 || !w.topic(id).MilestonesPlanned || w.Tasks[0].Title != "Review facilities" || w.Tasks[1].Title != "Draft an agenda" {
		t.Fatal("missing plan", w.Tasks)
	}
	blocked := w.Tasks[2]
	if blocked.Plan == nil || blocked.Plan.Ready || len(blocked.Plan.Dependencies) != 2 {
		t.Fatal("missing prerequisites", blocked.Plan)
	}
	f.do(WorkChange{Action: "run", Target: blocked.ID, Rev: blocked.Rev}, ErrWorkBusy)
	check(now.Add(2 * time.Minute))
	next := f.run(t, now.Add(3*time.Minute), true)
	if strings.Count(next.history[0].Body, `"kind":"ready"`) != 2 {
		t.Fatal("not preparing next step")
	}
	f.complete(next, `{"prepare":"`+w.Tasks[1].ID+`","draft":"Morning introductions, then a practical exercise."}`)
	w = f.snapshot()
	if w.review(id).PreparedTask != w.Tasks[1].ID || w.review(id).Preparation == "" || w.Tasks[1].State != "open" {
		t.Fatal("draft lost or falsely completed")
	}
	w = f.do(WorkChange{Action: "complete", Target: w.Tasks[1].ID, Rev: w.Tasks[1].Rev}, nil)
	if w.Tasks[2].Plan.Ready || w.Tasks[2].ID != blocked.ID {
		t.Fatal("partial completion unlocked a step or shuffled the outline")
	}
	// The simulated review clock is ahead of Postgres write timestamps.
	now = now.Add(7 * time.Hour)
	check(now.Add(5 * time.Minute))
	next = f.run(t, now.Add(6*time.Minute), true)
	if !strings.Contains(next.history[0].Body, "Review facilities") {
		t.Fatal("did not advance")
	}
	w = f.do(WorkChange{Action: "complete", Target: w.Tasks[0].ID, Rev: w.Tasks[0].Rev}, nil)
	if !w.Tasks[2].Plan.Ready {
		t.Fatal("both prerequisites confirmed, still blocked")
	}
	f.complete(next, `{"prepare":"`+w.Tasks[0].ID+`","draft":"Stale draft"}`)
	if f.snapshot().review(id).Preparation == "Stale draft" {
		t.Fatal("accepted a stale preparation")
	}
	f.do(WorkChange{Action: "manage_project", Target: id, Rev: f.snapshot().topic(id).Rev, Status: "stop"}, nil)
	check(now.Add(8 * time.Minute))
	f.run(t, now.Add(9*time.Minute), false)
	if f.snapshot().topic(id).ManagedGoal != "" {
		t.Fatal("still delegated")
	}
}

func TestManagedRisk(t *testing.T) {
	id := newID()
	facts := []ReviewItem{{Kind: "goal", Text: "Ship kit"}, {Kind: "signal", ID: id, Text: "Supplier delayed"}}
	body := `{"risk":"` + id + `","why":"Deadline at risk","draft":"Can you confirm the new date?"}`
	if v := managedIntervention(body, facts); !strings.Contains(v, "Unsent") || !strings.Contains(v, "Supplier delayed") {
		t.Fatal(v)
	}
	if managedIntervention(body, facts[:1]) != "" || managedIntervention(body, facts[1:]) != "" {
		t.Fatal("ungrounded risk")
	}
}
func TestResearchHeadroom(t *testing.T) {
	parts := []string{"A", "B"}
	if len(budgetResearch(parts, 4, 1, false)) != 2 || len(budgetResearch(parts, 3, 1, false)) != 0 || len(budgetResearch(parts, 10, 0, true)) != 0 {
		t.Fatal("wrong schedule reservation")
	}
}
func TestTableProjection(t *testing.T) {
	body := "Notes\n| Place | Cost |\n|---|---|\n| Bern | 19 |\n| Zurich | 32 |\n\n```\nA|B\n---|---\nx|y\n```"
	got := documentTables(body)
	if len(got) != 1 || got[0].First != 3 || len(got[0].Rows) != 2 || got[0].Rows[1][1] != "32" {
		t.Fatal(got)
	}
	if documentTables("A|B\n---|---\n1|2|3") != nil {
		t.Fatal("ambiguous edit range")
	}
}

func TestMilestoneValidation(t *testing.T) {
	for _, invalid := range []string{
		`{"milestones":[{"title":"First","after":[1]},{"title":"Second"}]}`,
		`{"milestones":[{"title":"First","after":[2]},{"title":"Second"}]}`,
		`{"milestones":[{"title":"First"},{"title":"Second","after":[1,1]}]}`,
		`{"milestones":[{"title":"First"},{"title":"Second","after":[0]}]}`,
		`{"milestones":[{"title":"First"},{"title":"FIRST"}]}`,
		`{"milestones":[{"title":"First"},{"title":"Second","tool":"send"}]}`,
	} {
		if parseMilestones(invalid) != nil {
			t.Error("invalid plan", invalid)
		}
	}
}

func TestEligibleProjectSteps(t *testing.T) {
	for _, topic := range []WorkTopic{{ID: "topic", Goal: "Workshop", Next: "Arrange venue"}, {ID: "topic", ManagedGoal: "Workshop"}} {
		w := Workspace{Initiative: "Balanced", Tasks: []WorkTask{
			{ID: "a", Title: "Choose venue", Topic: "topic", State: "open"},
			{ID: "b", Title: "Review agenda", Topic: "topic", State: "open"},
			{ID: "c", Title: "Send invitations", Topic: "topic", State: "open", Plan: &TaskPlan{Mode: "manual", Status: "blocked"}},
			{ID: "d", Title: "Sibling", Topic: "elsewhere", State: "open"}}}
		_, facts := w.reviewFacts(topic, time.Now())
		var ready string
		for _, item := range facts {
			if item.Kind == "ready" {
				ready += item.ID
			}
			if item.ID == "d" {
				t.Fatal("unrelated task disclosed")
			}
		}
		if ready != "ab" {
			t.Fatal("wrong draft choices", ready)
		}
	}
}

func TestOutlineReviewRequiresValidatedOutput(t *testing.T) {
	facts := []ReviewItem{{Kind: "outline", ID: "goal", Text: "Private plan"}, {Kind: "goal", ID: "goal", Text: "Private plan"}, {Kind: "blocker", ID: "slot", Text: "Venue not confirmed"}}
	for _, body := range []string{"I confirmed everything.", `{"focus":"goal"}`, `{"milestones":[{"title":"Invalid","after":[1]}]}`, `{"focus":"other"}`} {
		if text, selected := reviewSelection(body, facts); text != "NO_UPDATE" || selected != nil {
			t.Fatal("unchecked outline reply", body, text)
		}
	}
	if text, selected := reviewSelection(`{"focus":"slot"}`, facts); text != "Venue not confirmed" || selected == nil {
		t.Fatal("lost grounded selection", text)
	}
	if text, _ := reviewSelection("Unresolved venue conflict", facts[2:]); text != "Unresolved venue conflict" {
		t.Fatal("ordinary review suppressed")
	}
	if text, _ := reviewSelection(`{"focus":"other"}`, facts[2:]); text != "NO_UPDATE" {
		t.Fatal("invalid JSON published as prose")
	}
}

func TestPrivateReviewEvidence(t *testing.T) {
	now := time.Now()
	topic := WorkTopic{ID: newID(), ManagedGoal: "Deliver the workshop", MilestonesPlanned: true}
	signal := KnowledgeEdge{ID: newID(), Topic: topic.ID, Observed: now, Relation: "issue", Proof: "Private supplier notice"}
	w := Workspace{Initiative: "Balanced", Topics: []WorkTopic{topic}, Knowledge: []KnowledgeEdge{signal}}
	all, material := w.reviewFacts(topic, now)
	if len(material) != 2 || material[0].Kind != "signal" || !material[0].needsSelection() {
		t.Fatal("signal-only review must remain eligible", material)
	}
	w.reviews = []reviewState{{Topic: topic.ID, Stamp: reviewHash(all), Assessment: reviewHash(material), Mode: "Balanced", Visible: true, Focus: signal.ID}}
	w.showReviews(now)
	if len(w.Reviews) != 1 || len(w.Reviews[0].Findings) != 0 {
		t.Fatal("raw evidence surfaced", w.Reviews)
	}
	if body, focus := reviewSelection(`{"focus":"`+signal.ID+`"}`, material); body != "NO_UPDATE" || focus != nil {
		t.Fatal("signal became a direct alert", body)
	}
}
