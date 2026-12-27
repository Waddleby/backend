package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func TestContextMatches(t *testing.T) {
	repo := Link{Source: "github", Reference: "north/atlas"}
	if !repo.matches("north/atlas#7", "") || repo.matches("lake/atlas#7", "See north/atlas") || repo.matches("north/atlas-docs#7", "") {
		t.Fatal("repository identity lost")
	}
	// A connected account has its own ID and names the repository in the text.
	repo.Source = "github_0123456789abcdef"
	for text, want := range map[string]bool{
		"north/atlas#7 · Fix login": true, "North/Atlas · v2.0": true, "north/atlas-docs#7 · Fix login": false,
		"lake/atlas#7 · See north/atlas": false, "Compare north/atlas · today": false,
	} {
		if repo.matches("notification:7", text) != want {
			t.Fatal("repository match", text)
		}
	}
	links := []calendarLink{{Reference: "Atlas Guild", Source: "google", Area: "work"}}
	if !calendarMatches(links, "work", "calendar:x", "Atlas Guild planning") || calendarMatches(links, "personal", "calendar:x", "Atlas Guild") || calendarMatches(links, "work", "calendar:x", "Atlas Guildhall") {
		t.Fatal("incorrect calendar scope")
	}
	links = append(links, calendarLink{Reference: "Atlas Guild", Source: "google", Area: "personal"})
	if calendarMatches(links, "work", "calendar:x", "Atlas Guild") {
		t.Fatal("ambiguous calendar match")
	}
}

func checkPersonalContext(f workspaceFixture) {
	f = projectFixture(f)
	t, ctx, s := f.t, f.ctx, f.store
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	s.schedule.connectorChecks = true
	s.schedule.clock = func() time.Time { return time.Date(2030, 5, 6, 10, 0, 0, 0, time.UTC) }
	if _, preset := f.snapshot().Attention.Areas["open_source"]; preset {
		t.Fatal("a new installation starts with an open source area")
	}
	work, personal := newID(), newID()
	f.do(WorkChange{Action: "create_topic", Title: "North Atlas", CommandID: work}, nil)
	f.do(WorkChange{Action: "create_topic", Title: "Lake Atlas", CommandID: personal}, nil)
	f.do(WorkChange{Action: "create_task", Target: work, Title: "Pick the beta build"}, nil)
	for _, name := range []string{"Choose a kayak", "Book the cabin", "Pack a vest", "Collect paddles"} {
		f.do(WorkChange{Action: "create_task", Target: personal, Title: name}, nil)
	}
	const claim = "I coordinate the North release for my employer."
	f.complete(f.send(work, claim), "Understood.")
	j := f.send(work, "What do you know about this project?")
	p := agenttools.Proposal{Tool: "set_topic_context", Target: work, State: "suggest", Area: "work", Responsibility: "lead", Detail: claim}
	j.proposals = []agenttools.Proposal{p}
	f.complete(j, "Review my suggestion.")
	suggestion := f.snapshot().topic(work)
	if suggestion.Context == nil || suggestion.Context.State != "suggested" {
		t.Fatal("missing suggestion")
	}
	preview := func() string {
		spec := agenttools.Brief{Action: "create", Title: "Start", Area: "work", At: "08:30", Days: []string{"mon"}, Window: "today", Sections: []string{"tasks", "decisions", "calendar", "conflicts", "follow_up", "updates"}}
		f.do(WorkChange{Action: "preview_brief", Target: f.chat, Brief: &spec}, nil)
		rows := f.history("")
		return rows[len(rows)-1].Body
	}
	if strings.Contains(preview(), "North Atlas") {
		t.Fatal("unconfirmed context used")
	}
	cmd := WorkChange{Action: "topic_context", Status: "save", Area: "work", Responsibility: "lead", Target: work, Rev: suggestion.Rev, CommandID: newID()}
	f.do(cmd, nil)
	f.do(cmd, nil)
	cmd.CommandID = newID()
	f.do(cmd, ErrWorkChanged)
	if text := preview(); !strings.Contains(text, "Pick the beta build") || strings.Contains(text, "Lake Atlas") {
		t.Fatal("wrong context in work preview", text)
	}
	s.Process(ctx, f.send("", "What needs me at work today?"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		for _, area := range []string{"work", "personal"} {
			result, err := r.Lookup(turn.SnapshotQuery{Source: "context/today", Area: area})
			if err != nil || area == "work" && (len(result.Entities) != 1 || !strings.Contains(result.Entities[0].State, "Pick the beta build")) || area == "personal" && len(result.Entities) != 0 {
				t.Fatal("incorrect scoped day", area, result, err)
			}
		}
		return turn.Answer{Final: "Pick the beta build."}, nil
	}, nil)
	j = f.send(work, "Use only this message. What do you know?")
	if strings.Contains(j.history[0].Body, "responsibility") {
		t.Fatal("one-off received context")
	}
	f.complete(j, "No additional context.")
	v := investigationFixture{f}
	pr := connector.Resource{ID: "north/atlas#41", Version: "v1", State: "Build needs a decision"}
	account := connector.Account{ID: "github", User: "test-context", Resources: []connector.Resource{pr}}
	v.publish(account)
	f.do(WorkChange{Action: "save_link", Link: &LinkEdit{Topic: work, Kind: "project", Source: "github", Title: "North", Reference: "north/atlas"}}, nil)
	v.ingest(account, pr)
	event := v.take(turn.Route)
	if len(event.events[0].Links) != 1 || event.events[0].Links[0].Responsibility != "lead" || event.events[0].Links[0].Area != "work" || strings.Contains(event.history[0].Body, claim) {
		t.Fatal("expected compact work hint")
	}
	correction := "Actually this is open source. I only follow it."
	j = f.send(work, correction)
	p.State, p.Area, p.Responsibility, p.Detail = "save", "open_source", "follow", correction
	j.proposals = []agenttools.Proposal{p}
	f.complete(j, "Changed.")
	run := func(j *Job) {
		s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, decision{Decision: "silent"}), nil
		}, nil)
	}
	run(event)
	retried := v.take(turn.Route)
	if retried.id != event.id || len(retried.events[0].Links) != 1 || retried.events[0].Links[0].Area != "open_source" || retried.events[0].Links[0].Responsibility != "follow" {
		t.Fatal("stale event decision after correction")
	}
	run(retried)
	if strings.Contains(preview(), "North Atlas") {
		t.Fatal("removed project still visible")
	}
	topic := f.snapshot().topic(work)
	f.do(WorkChange{Action: "topic_context", Target: work, Rev: topic.Rev, Status: "clear"}, nil)
	j = f.send(work, "What is next?")
	p.State, p.Detail = "suggest", claim
	j.proposals = []agenttools.Proposal{p}
	if err := s.finish(ctx, j, "Resuggested"); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("cleared context came back", err)
	}
	j.proposals = nil
	f.complete(j, "No change.")
}
