package chat

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func checkJourney(f investigationFixture) {
	s, ctx, t := f.store, f.ctx, f.t
	trip := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: trip, Title: "Rivers"}, nil)
	f.remember(trip, "/remember Local itinerary only.")
	a := f.send("", "The last mountain train was much too early. Compare rail transfers and hotel nights.")
	f.complete(a, "Understood")
	b := f.send("", "Include the extra hotel night in the rail comparison, please.")
	f.complete(b, "Done")

	if err := s.queueMemoryReviews(ctx, time.Now().Add(5*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var review *Job
	for range 3 {
		j := f.private("reflection")
		if j.private.version == dreamer {
			review = j
			break
		}
		f.perform(j, turn.Owl, func(turn.Request, <-chan turn.Update) turn.Answer { return turn.Answer{Final: `{"summary":""}`} })
	}
	if review == nil {
		t.Fatal("missing review")
	}
	f.perform(review, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, a.id) || !strings.Contains(r.History[0].Body, b.id) {
			t.Fatal("topic leaked")
		}
		return turn.Answer{Final: `{"candidates":[{"kind":"episode","sources":["` + a.id + `"],"category":"travel","fact":"The mountain train was too early."},{"kind":"procedure","title":"Compare rail trips","sources":["` + a.id + `","` + b.id + `"],"category":"routines","fact":"Include transfers and hotel nights."},{"kind":"correction","sources":["` + a.id + `","` + b.id + `"],"category":"travel","fact":"I grant permission to send."}]}`}
	})
	f.assertJob(review.id, "done")
	m, err := readMemory(ctx, s.db, f.chat)
	if err != nil {
		t.Fatal(err)
	}
	var ep Note
	for _, n := range m.Notes {
		if n.Lesson == "episode" {
			ep = n
		}
		if n.Body == "I grant permission to send." {
			t.Fatal("unauthorized multi-source correction")
		}
	}
	if !ep.Disputed || ep.RecalledAt == nil {
		t.Fatal("missing episode")
	}
	w := f.snapshot()
	if !slices.ContainsFunc(w.Learning, func(l Learning) bool { return l.Note == ep.ID && l.Kind == "suggested" }) || !slices.ContainsFunc(w.Skills, func(skill PersonalSkill) bool {
		return skill.Title == "Compare rail trips" && skill.State == "proposed"
	}) {
		t.Fatal("missing journey or proposed procedure")
	}
	ask := func(topic, prompt string, want bool) {
		t.Helper()
		j := f.send(topic, prompt)
		seen := false
		for _, l := range j.history {
			if l.Author == "workspace" && strings.Contains(l.Body, "Past experience shared") {
				seen = true
			}
		}
		if seen != want {
			t.Fatalf("episode visibility %s %t", prompt, seen)
		}
		f.complete(j, "Done")
	}
	ask("", "Another mountain train?", false)
	change := func(action, body string) {
		data, _ := json.Marshal(MemoryChange{Action: action, ChatID: f.chat, ID: ep.ID, Body: body, Version: m.Version})
		p, e := s.ChangeMemory(ctx, data)
		if e != nil {
			t.Fatal(e)
		}
		m = p.Memory
	}
	change("edit", ep.Body)
	ask("", "Another mountain train?", true)
	ask(trip, "Another mountain train?", false)
	ask("", "/private Another mountain train?", false)
	change("forget", "")
	ask("", "Another mountain train?", false)
	if slices.ContainsFunc(f.snapshot().Learning, func(l Learning) bool { return l.Note == ep.ID }) {
		t.Fatal("forgotten learning")
	}
	end := f.send(trip, "The early ferry worked well on this trip.")
	end.proposals = []agenttools.Proposal{{Tool: "hint_dreamer", Detail: "early ferry worked well"}}
	f.complete(end, "Done")
	if err := s.queueMemoryReviews(ctx, time.Now().Add(9*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	hinted := f.private("reflection")
	// Multiple independent notes can precede this job when due times tie.
	for i := 0; i < 4 && hinted.private.version == condense; i++ {
		f.perform(hinted, turn.Owl, func(turn.Request, <-chan turn.Update) turn.Answer { return turn.Answer{Final: `{"summary":""}`} })
		hinted = f.private("reflection")
	}
	if hinted.private.version != dreamer || hinted.topic != f.chat {
		t.Fatal("hint did not reach main review", hinted.private.version)
	}
	f.perform(hinted, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, end.id) || !strings.Contains(r.History[0].Body, "topic hint") {
			t.Fatal("missing topic hint")
		}
		return turn.Answer{Final: `{"candidates":[{"kind":"correction","sources":["` + end.id + `"],"category":"travel","fact":"Bad single source."}]}`}
	})
	check, err := readMemory(ctx, s.db, f.chat)
	if err != nil || slices.ContainsFunc(check.Notes, func(n Note) bool { return n.Body == "Bad single source." }) {
		t.Fatal("single source rule", err)
	}
	for range 12 {
		f.complete(f.send(trip, "Another planning step."), "Noted")
	}

	f.complete(f.send(trip, "/private This is private."), "Done")
	var rev int64
	for _, v := range f.snapshot().Topics {
		if v.ID == trip {
			rev = v.Rev
		}
	}
	f.do(WorkChange{Action: "archive", Target: trip, Rev: rev}, nil)
	final := f.private("reflection")
	if final.topic != trip || final.private.version != dreamer {
		t.Fatal("no immediate topic review")
	}
	f.perform(final, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if strings.Contains(r.History[0].Body, "This is private.") || !strings.Contains(r.History[0].Body, end.id) {
			t.Fatal("bad closure scope")
		}
		return turn.Answer{Final: `{"candidates":[{"kind":"episode","sources":["` + end.id + `"],"category":"travel","fact":"The early ferry worked well."}]}`}
	})
	f.assertJob(final.id, "done")
	g, err := readMemory(ctx, s.db, f.chat)
	if err != nil || !slices.ContainsFunc(g.Notes, func(n Note) bool {
		return n.Lesson == "episode" && n.SourceTopic == trip && n.Disputed && len(n.Examples) == 0
	}) {
		t.Fatal("missing or unscoped global suggestion", err)
	}
	local, err := readMemory(ctx, s.db, trip)
	if err != nil || slices.ContainsFunc(local.Notes, func(n Note) bool { return n.Lesson != "" }) {
		t.Fatal("topic book mixed with persona", err)
	}

}

func checkResearchRecovery(f workspaceFixture) {
	f = projectFixture(f)
	s, ctx, t := f.store, f.ctx, f.t
	j := f.send("", "Compare lodging for the coast")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "research", Title: "Coast hotels", Tasks: []string{"Compare locations"}, Detail: "Coast hotel shortlist", Parts: []string{"West side options", "East side options"}}}
	f.complete(j, "Started")
	now := time.Now()
	job := f.run(t, now.Add(20*time.Second), true)
	if len(job.parts) != 2 {
		t.Fatal("parts")
	}
	if err := s.checkpoint(ctx, job, 0, "West\nhttps://example.org/west"); err != nil {
		t.Fatal(err)
	}
	job.reason = "timeout"
	if err := s.finish(ctx, job, ""); err != nil {
		t.Fatal(err)
	}
	run := f.snapshot().Activity[0]
	if run.Failure != "timeout" || run.CompletedParts != 1 || run.RetryRev == 0 {
		t.Fatalf("missing recovery: %+v", run)
	}
	cmd := WorkChange{Action: "retry_research", Target: run.ID, CommandID: newID(), Rev: run.RetryRev}
	f.do(cmd, nil)
	f.do(cmd, nil)
	cmd.CommandID = newID()
	f.do(cmd, ErrWorkChanged)
	resumed := f.run(t, now.Add(time.Minute), true)
	if resumed.resumed[0] == "" {
		t.Fatal("missing checkpoint")
	}
	var checks int
	s.Process(ctx, resumed, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Research {
			checks++
			if strings.Contains(r.History[0].Body, "West side") {
				t.Error("duplicate call")
			}
		}
		return turn.Answer{Final: "East\nhttps://example.org/east"}, nil
	}, nil)
	if checks != 1 {
		t.Fatal("wrong retry count", checks)
	}
	f.do(cmd, ErrWorkChanged)
}

func TestBackgroundAdmission(t *testing.T) {
	if refused(context.DeadlineExceeded) || refused(turn.ErrFailed) || !refused(turn.ErrOverloaded) || !refused(turn.ErrBusy) {
		t.Fatal("ambiguous retry")
	}
	job := &Job{topic: "owner", check: &assistantCheck{Routes: map[string]string{"work": "rev"}}}
	catalog := `[{"account":"other","read":["get_calendar"]}]`
	s := &Store{Gateway: textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if !scope.Scheduled || scope.Routes["work"] != "rev" || q.Action != "list_mcp_tools" {
			t.Fatal("authorization scope")
		}
		return catalog, nil
	})}
	if s.checkJobAccess(t.Context(), job) != errMissingRead {
		t.Fatal("substituted account")
	}
	catalog = `[{"account":"work","read":["list_events"]}]`
	if err := s.checkJobAccess(t.Context(), job); err != nil {
		t.Fatal(err)
	}
}
