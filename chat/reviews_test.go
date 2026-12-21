package chat

import (
	"context"
	"encoding/json/v2"

	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

func TestProjectReviewFacts(t *testing.T) {
	now := time.Date(2027, 2, 10, 7, 15, 0, 0, time.UTC)
	deadline := now.Add(30 * time.Hour)
	v := WorkTopic{ID: "t", Blocker: "Need dates"}
	w := Workspace{
		Tasks:     []WorkTask{{ID: "train", Topic: "t", Title: "Confirm tickets", State: "open", Plan: &TaskPlan{Deadline: &deadline}}, {ID: "u", Topic: "other", Title: "Secret", State: "failed"}},
		Documents: []Document{{ID: "d", Topic: "t", Following: true, Title: "Outdated plan", Outdated: true}},
		Scenarios: []ProjectScenario{{ID: "cheap", Topic: "t", Plan: earlierPlan(), Impact: Impact{Direction: "less"}}},
	}
	facts := w.findings(v, now)
	if len(facts) != 4 {
		t.Fatal(facts)
	}
	for _, kind := range []string{"blocker", "deadline", "outdated", "alternative"} {
		if !slices.ContainsFunc(facts, func(r ReviewItem) bool { return r.Kind == kind }) {
			t.Fatal(kind)
		}
	}
	for _, item := range assessmentItems(v, append(facts, ReviewItem{ID: "c", Kind: "opportunity", Text: "Cheaper option"})) {
		if item.Kind == "opportunity" {
			t.Fatal("duplicate notice sent for assessment")
		}
	}
}

func checkReviews(f workspaceFixture) {
	f = projectFixture(f)
	t, s, ctx := f.t, f.store, f.ctx
	v := f.travelProject("Review fixture")
	limits := func(n string) {
		t.Helper()
		c := ProjectLimits{Budget: n, Currency: "CHF", Basis: "total", Preferences: "DO_NOT_FORWARD"}
		f.do(WorkChange{Action: "set_constraints", Target: v.ID, Rev: f.project(v.ID).Rev, Limits: &c}, nil)
	}
	one := func(now time.Time) {
		t.Helper()
		err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			w, err := readWorkspace(ctx, tx)
			if err != nil {
				return false, err
			}
			return true, s.reviewOne(ctx, tx, w, v.ID, now, false)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	limits("2000")
	now := time.Now().Add(-time.Second)
	if err := s.reviewProjects(ctx, now); err != nil {
		t.Fatal(err)
	}
	a := f.snapshot().review(v.ID)
	if a.Rev == 0 || a.Schedule != "" || a.Next.Sub(now) < 5*time.Hour {
		t.Fatal("Balanced made an AI job", a)
	}
	find := func() ProjectReview {
		for _, x := range f.snapshot().Reviews {
			if x.Topic == v.ID {
				return x
			}
		}
		return ProjectReview{}
	}
	if len(find().Findings) != 1 || find().Findings[0].Kind != "budget" {
		t.Fatal("overrun missing", find())
	}
	f.do(WorkChange{Action: "dismiss_review", Target: v.ID, Rev: a.Rev}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	one(now)
	if p := f.snapshot().review(v.ID); !p.Dismissed || p.Schedule != "" {
		t.Fatal("dismissal did not persist", p)
	}
	limits("2100")
	one(now)
	before := f.snapshot().review(v.ID)
	if before.Schedule == "" || before.Dismissed {
		t.Fatal("material change should re-arm")
	}
	one(now)
	if p := f.snapshot().review(v.ID); p.Schedule != before.Schedule {
		t.Fatal("duplicate review")
	}
	run := f.run(t, now.Add(time.Minute), true)
	if run.reviewID != before.Schedule || run.topic != v.ID {
		t.Fatal("wrong review job", run.reviewID, run.topic)
	}
	s.Process(ctx, run, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Review || r.Interactive || r.Tools || r.Lookup != nil || r.Recall != nil || r.Research || len(r.History) != 1 || strings.Contains(r.History[0].Body, "DO_NOT_FORWARD") || !strings.Contains(r.History[0].Body, "CHF 270") {
			t.Fatal("wrong scope")
		}
		limits("3000")
		return turn.Answer{Final: "Outdated advice"}, nil
	}, nil)
	if run.reason != "superseded" || len(find().Findings) != 0 {
		t.Fatal("stale review delivered", run.reason, find())
	}
	one(now)
	limits("1850")
	one(now)
	run = f.run(t, now.Add(time.Minute), true)
	hour := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = hour*60, ((hour+1)%24)*60
	f.complete(run, "Review hotel rates before committing.")
	s.schedule.start, s.schedule.end = 0, 0
	limits("3100")
	if err := s.morningBrief(ctx, now.Add(26*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, m := range f.history(v.ID) {
		if m.Body == "Review hotel rates before committing." || m.Body == "Outdated advice" {
			t.Fatal("old advice surfaced")
		}
	}
	f.do(WorkChange{Action: "review_project", Target: v.ID, Rev: f.project(v.ID).Rev}, nil)
	if got := f.snapshot().review(v.ID); got.Schedule != "" {
		t.Fatal("manual check spent a turn")
	}
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	id := newID()
	f.do(WorkChange{Action: "create_task", Target: v.ID, CommandID: id, Title: "Check transfers"}, nil)
	j := f.send(v.ID, "Make a checklist for local transfers.")
	j.proposals = []agenttools.Proposal{{Tool: "update_topic", Target: v.ID, Goal: "Plan my route", Next: "Check transfers"}}
	f.complete(j, "Noted.")
	one(now)
	job := f.run(t, now.Add(time.Minute), true)
	f.complete(job, `{"prepare":"`+id+`","draft":"Compare station arrival and departure times."}`)
	if r := find(); r.Preparation == "" || r.PreparedTask != id {
		t.Fatal("missing private preparation", r)
	}
	one(now.Add(time.Hour))
	if got := f.snapshot().review(v.ID); got.Schedule != job.reviewID {
		t.Fatal("repeated an unchanged preparation")
	}
	f.do(WorkChange{Action: "dismiss_review", Target: v.ID, Rev: find().Rev}, nil)
	one(now.Add(2 * time.Hour))
	if !find().Dismissed || find().Preparation != "" {
		t.Fatal("dismissed checklist reappeared")
	}
	f.do(WorkChange{Action: "complete", Target: id, Rev: 1}, nil)
	one(now.Add(3 * time.Hour))
	if find().Dismissed {
		t.Fatal("old dismissal masked changed work")
	}
	if find().Preparation != "" {
		t.Fatal("obsolete checklist survived completion")
	}
	// A real deadline may justify one more look before it arrives.
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	late := newID()
	f.do(WorkChange{Action: "create_task", CommandID: late, Target: v.ID, Title: "Check final transfer"}, nil)
	f.do(WorkChange{Action: "set_plan", Target: late, Rev: 1, Plan: &PlanEdit{Mode: "manual", Deadline: now.Add(8 * time.Hour).Format(time.RFC3339)}}, nil)
	one(now)
	revisit := func(job *Job, at time.Time) {
		f.complete(job, `{"deadline":"`+late+`","revisitAt":"`+at.Format(time.RFC3339)+`"}`)
	}
	revisit(f.run(t, now.Add(time.Minute), true), now.Add(time.Hour))
	if find().Revisit == nil {
		t.Fatal("no future review")
	}
	revisit(f.run(t, now.Add(2*time.Hour), true), now.Add(3*time.Hour))
	if find().Revisit != nil {
		t.Fatal("unchanged review loop")
	}
	f.do(WorkChange{Action: "complete", Target: late, Rev: 2}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
}

func TestTurnaround(t *testing.T) {
	now := time.Date(2030, 4, 1, 0, 0, 0, 0, time.UTC)
	w := Workspace{Initiative: "Proactive", dates: []projectDate{
		{Topic: "a", ID: "a", Title: "Trip", Start: "2030-04-12", End: "2030-04-18"},
		{Topic: "b", ID: "b", Title: "Installation", Start: "2030-04-20", End: "2030-04-22"},
	}}
	if facts := w.dependencies(WorkTopic{ID: "a"}, now); len(facts) != 1 || !strings.Contains(facts[0].Text, "1 full day") || len(w.dependencies(WorkTopic{ID: "b"}, now)) != 0 {
		t.Fatal(facts)
	}
	w.Initiative = "Balanced"
	if len(w.dependencies(WorkTopic{ID: "a"}, now)) != 0 {
		t.Fatal("busywork in Balanced")
	}
}

func TestNewTravelWindow(t *testing.T) {
	now := time.Date(2030, 4, 1, 0, 0, 0, 0, time.UTC)
	w := Workspace{Initiative: "Balanced", dates: []projectDate{{ID: "studio", Topic: "studio", Title: "Exhibition", Previous: "2030-04-10", PreviousEnd: "2030-04-12", Start: "2030-04-25", End: "2030-04-29"}},
		Scenarios: []ProjectScenario{{ID: "earlier", Topic: "trip", Plan: agenttools.Scenario{Title: "Early train", Start: "2030-04-11", End: "2030-04-18"},
			Impact: Impact{Direction: "less", Currencies: []BalanceChange{{Currency: "CHF", Delta: "-85.25"}}}}}}
	project := WorkTopic{ID: "trip"}
	_, items := w.reviewFacts(project, now)
	if len(items) != 1 || items[0].Related != "studio" || !strings.Contains(items[0].Text, "CHF 85.25") {
		t.Fatal(items)
	}
	w.Commitments = []Commitment{{State: "waiting", Due: now.AddDate(0, 0, 11)}}
	if got := w.dependencies(project, now); len(got) != 0 {
		t.Fatal("open commitment", got)
	}
	w.Commitments = nil
	w.Scenarios[0].Changed = true
	if got := w.dependencies(project, now); len(got) != 0 {
		t.Fatal("stale scenario", got)
	}
}

func TestDependencySelection(t *testing.T) {
	now := time.Date(2030, 4, 1, 0, 0, 0, 0, time.UTC)
	a := projectDate{Topic: "first", Title: "Home", ID: "shipment", Label: "Kit", Start: "2030-04-10", End: "2030-04-10", Was: "2030-04-06"}
	b := projectDate{Topic: "second", Title: "Workshop", ID: "visit", Label: "Installation", Start: "2030-04-08", End: "2030-04-08"}
	w := Workspace{dates: []projectDate{a, b}}
	facts := w.dependencies(WorkTopic{ID: a.Topic}, now)
	if len(facts) != 1 || facts[0].Related != b.Topic || !strings.Contains(facts[0].Text, a.Start) || !strings.Contains(facts[0].Text, b.Start) {
		t.Fatal(facts)
	}
	for _, invalid := range []string{`{"focus":"missing"}`, "They charged CHF 99", `{"focus":"` + facts[0].ID + `","text":"invented"}`, "NO_UPDATE"} {
		if body, _ := reviewSelection(invalid, facts); body != "NO_UPDATE" {
			t.Fatal("unverified dependency")
		}
	}
	w.dates = nil
	w.Shortlists = []Shortlist{
		{Topic: "first", Category: "flight", Options: []Choice{{ID: "flight", Current: true, State: "selected", Report: agenttools.Option{Name: "Zurich to Tokyo", Start: "2030-04-07"}}}},
		{Topic: "first", Category: "stay", Basis: "night", Options: []Choice{{ID: "room", Current: true, State: "selected", Report: agenttools.Option{Name: "Lantern", Start: "2030-04-08", Price: "130", Currency: "CHF"}}}},
	}
	items := w.dependencies(WorkTopic{ID: "first"}, now)
	if len(items) != 1 || !strings.Contains(items[0].Text, "CHF 130 per night") {
		t.Fatal(items)
	}
	w.Shortlists[1].Changed = true
	if len(w.dependencies(WorkTopic{ID: "first"}, now)) != 0 {
		t.Fatal("used a stale quote")
	}
}

func checkDependencyReview(f workspaceFixture) {
	f = projectFixture(f)
	s, t, ctx := f.store, f.t, f.ctx
	a, b := newID(), newID()
	if a > b {
		a, b = b, a
	}
	set := func(id, start, end string) {
		f.do(WorkChange{Action: "set_constraints", Target: id, Rev: f.project(id).Rev, Limits: &ProjectLimits{Start: start, End: end, Preferences: "hidden detail"}}, nil)
	}
	f.do(WorkChange{CommandID: a, Action: "create_topic", Title: "Studio shift"}, nil)
	f.do(WorkChange{CommandID: b, Action: "create_topic", Title: "Travel abroad"}, nil)
	set(a, "2041-09-02", "2041-09-06")
	set(b, "2041-09-05", "2041-09-14")
	now := time.Now().Add(-time.Second)
	one := func() {
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			w, err := readWorkspace(ctx, tx)
			if err != nil {
				return false, err
			}
			return true, s.reviewOne(ctx, tx, w, a, now, false)
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.do(WorkChange{Action: "review_project", Target: a, Rev: f.project(a).Rev}, nil)
	if f.snapshot().review(a).Schedule != "" {
		t.Fatal("manual review spent a scheduled turn")
	}
	one()
	job := f.snapshot().review(a)
	if job.Schedule == "" {
		t.Fatal("no Balanced check")
	}
	one()
	if f.snapshot().review(a).Schedule != job.Schedule {
		t.Fatal("duplicate wake")
	}
	resolve := func(change bool) {
		run := f.run(t, now.Add(time.Minute), true)
		if run.reviewID == "" || run.topic != a {
			t.Fatal("wrong lease", run.topic)
		}
		s.Process(ctx, run, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			var input struct {
				Items []ReviewItem `json:"items"`
			}
			if !r.Review || r.Lookup != nil || r.Tools || strings.Contains(r.History[0].Body, "hidden detail") || json.Unmarshal([]byte(r.History[0].Body), &input) != nil || len(input.Items) != 1 {
				t.Fatal("not a scoped dependency")
			}
			if change {
				set(b, "2041-09-18", "2041-09-24")
			}
			return turn.Answer{Final: `{"focus":"` + input.Items[0].ID + `"}`}, nil
		}, nil)
	}
	resolve(true)
	if len(f.history(a)) != 0 {
		t.Fatal("stale overlap sent")
	}
	one()
	set(b, "2041-09-04", "2041-09-14")
	one()
	resolve(false)
	history := f.history(a)
	if len(history) != 1 || !strings.Contains(history[0].Body, "2041-09-04") || !slices.Contains(history[0].TopicLinks, b) {
		t.Fatal("no verified cross-topic link", history)
	}
	found := false
	for _, r := range f.snapshot().Reviews {
		if r.Topic == a {
			found = len(r.Findings) == 1 && r.Findings[0].Related == b
		}
	}
	if !found {
		t.Fatal("no selected dependency in review")
	}
	set(b, "2041-10-01", "2041-10-02")
	for _, r := range f.snapshot().Reviews {
		if r.Topic == a && (len(r.Findings) > 0 || !r.Stale) {
			t.Fatal("old dependency survived edit")
		}
	}
}
