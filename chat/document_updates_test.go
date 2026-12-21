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

func TestPreciseEdition(t *testing.T) {
	original := "April 4\nOwner note: tea\nApril 4"
	edited, err := patchEdition(original, []replacement{{"April 4\n", "April 22\n"}})
	if err != nil || edited != "April 22\nOwner note: tea\nApril 4" {
		t.Fatal(edited, err)
	}
	for _, bad := range [][]replacement{{{"April 4", "May"}}, {{"April 4\n", "May\n"}, {"May", "June"}}, {{"absent", "new"}}} {
		if _, err := patchEdition(original, bad); err == nil {
			t.Fatal("ambiguous edit accepted")
		}
	}
}

func TestDocumentLinks(t *testing.T) {
	links := documentLinks("([Source](https://example.org/a))\nhttps://example.org/a\nhttps://guest@example.org/path\nhttps://example.org/a_(b).")
	if !slices.Equal(links, []string{"https://example.org/a", "https://example.org/a_(b)"}) {
		t.Fatal(links)
	}
	if validEdition("No evidence https://example.org/missing", `{"recentResearch":["https://example.org/missing-extra"]}`) || validEdition("\x00", "test") {
		t.Fatal("accepted an ungrounded revision")
	}
}

func checkEditions(f workspaceFixture) {
	f = projectFixture(f)
	s, t, ctx := f.store, f.t, f.ctx
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Maintained Itinerary"}, nil)
	write := f.send(topic, "Keep our itinerary and budget up to date.")
	write.proposals = []agenttools.Proposal{
		{Tool: "save_document", Title: "Itinerary", Detail: "# Departure\nApril 4\nhttps://example.org/routes"},
		{Tool: "save_document", Title: "Budget", Detail: "CHF 3000"},
	}
	f.complete(write, "Saved.")
	var trip, budget string
	for _, doc := range f.snapshot().Documents {
		if doc.Topic == topic {
			if !doc.Following {
				t.Fatal("new topic document not following")
			}
			if doc.Title == "Budget" {
				budget = doc.ID
			} else {
				trip = doc.ID
			}
		}
	}
	get := func(id string, rev int64) Document {
		t.Helper()
		p, err := s.DocumentAt(ctx, id, rev)
		if err != nil {
			t.Fatal(err)
		}
		return *p.Document
	}
	if trip == "" || budget == "" {
		t.Fatal("missing documents")
	}
	decide := func(fact string) {
		j := f.send("", "Do not expose the private reason for the departure change.")
		j.proposals = []agenttools.Proposal{{Tool: "replan_topic", Target: topic, Title: "Departure", Detail: fact}}
		f.complete(j, "Updated the dates.")
	}
	now := time.Now().UTC()
	edit := func() *Job {
		t.Helper()
		now = now.Add(2 * time.Minute)
		if err := s.advanceDocuments(ctx, now); err != nil {
			t.Fatal(err)
		}
		if err := s.advanceDocuments(ctx, now); err != nil {
			t.Fatal(err)
		}
		j := f.run(t, now.Add(time.Second), true)
		if !j.editingDocuments || j.topic != topic || j.memoryScope() != nil || j.research || len(j.history) != 2 || strings.Contains(j.history[0].Body, "private reason") {
			t.Fatal("document prompt escaped scope")
		}
		return j
	}
	dates := func(day string) {
		f.do(WorkChange{Action: "set_constraints", Target: topic, Rev: f.project(topic).Rev, Limits: &ProjectLimits{Start: day, End: "2031-04-21"}}, nil)
	}
	dates("2031-04-10")
	if !get(trip, 0).Outdated {
		t.Fatal("date edit left a current itinerary")
	}
	decide("Depart April 10")
	decide("Depart April 12")
	dates("2031-04-12")
	if !get(trip, 0).Outdated {
		t.Fatal("missing freshness flag")
	}
	rows := len(f.history(topic))
	j := edit()
	result := func(b string) string {
		r, _ := json.Marshal(map[string]any{"edits": []map[string]any{{"id": trip, "body": b}, {"id": budget, "unchanged": true}}})
		return string(r)
	}
	const text = "# Departure\nApril 12\nhttps://example.org/routes"
	s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Tools || r.Interactive || r.Research || r.Recall != nil || r.Home || r.Google {
			t.Fatal("editor has tools")
		}
		if !strings.Contains(r.History[0].Body, "April 12") || !strings.Contains(r.History[0].Body, "2031-04-12") {
			t.Fatal("omitted change")
		}
		return turn.Answer{Final: result(text)}, nil
	}, nil)
	d := get(trip, 0)
	if d.Rev != 2 || d.Body != text || d.Outdated || d.Source != "decision" || len(d.Links) != 1 || d.Checked == nil || get(budget, 0).Rev != 1 || get(budget, 0).Outdated {
		t.Fatal("invalid edition", d, j.reason)
	}
	if !strings.Contains(get(trip, 1).Body, "April 4") || len(f.history(topic)) != rows {
		t.Fatal("lost history or published JSON")
	}
	decide("Depart April 13")
	j = edit()
	f.do(WorkChange{Action: "restore_document", Target: trip, Rev: d.Rev, Restore: 1}, nil)
	f.complete(j, result("stale update"))
	if doc := get(trip, 0); doc.Rev != 3 || doc.Source != "restore" || strings.Contains(doc.Body, "stale") {
		t.Fatal("restored copy overwritten", doc)
	}
	decide("Depart April 14")
	j = edit()
	f.do(WorkChange{Action: "freeze_document", Target: trip, Rev: 3}, nil)
	f.complete(j, result("changed after freeze"))
	if doc := get(trip, 0); doc.Rev != 3 || doc.Following {
		t.Fatal("frozen copy overwritten")
	}
	f.do(WorkChange{Action: "follow_document", Target: trip, Rev: 3}, nil)
	f.do(WorkChange{Action: "refresh_document", Target: trip, Rev: 3}, nil)
	j = edit()
	if err := s.finish(ctx, j, `{"edits":[{"id":"`+trip+`","body":"https://invalid.example/madeup"}]}`); err == nil {
		t.Fatal("invented source")
	}
	f.complete(j, "")
	f.do(WorkChange{Action: "freeze_document", Target: trip, Rev: 3}, nil)
	f.do(WorkChange{Action: "freeze_document", Target: budget, Rev: 1}, nil)

	j = f.send(topic, "Compare flight options")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Tokyo 4 April flights"}}
	f.complete(j, "Checking flights")
	first := f.run(t, now.Add(time.Minute), true)
	f.complete(first, "April 4 options\nhttps://example.org/a")
	var schedule, id string
	for _, doc := range f.snapshot().Documents {
		if doc.Topic == topic && doc.Source == "research" {
			id = doc.ID
		}
	}
	j = f.send(topic, "New departure is April 22, please update the search.")
	for _, item := range j.projectWork {
		if item.Topic == topic && item.Kind == "research" {
			schedule = item.ID
		}
	}
	j.proposals = []agenttools.Proposal{{Tool: "replan_topic", Target: topic, Title: "Departure", Detail: "Depart April 22", Adjustments: []agenttools.Adjustment{{ID: schedule, Brief: "Compare direct Tokyo flights April 22"}}}}
	f.complete(j, "Updating.")
	rerun := f.run(t, now.Add(2*time.Minute), true)
	f.complete(rerun, "April 22 options\nhttps://example.org/b")
	current := get(id, 0)
	if current.Rev != 2 || current.Outdated || len(current.Added) != 1 || len(current.Removed) != 1 || current.Removed[0] != "https://example.org/a" || current.Links[0] != "https://example.org/b" || !get(id, 1).Outdated {
		t.Fatal("research identity lost", current)
	}

	editByOwner := WorkChange{Action: "edit_document", Target: budget, Rev: 1, Title: "Edited budget", Answer: "Budget CHF 3100"}
	f.do(editByOwner, nil)
	f.do(editByOwner, ErrWorkChanged)
	if latest := get(budget, 0); latest.Rev != 2 || latest.Source != "owner" || !strings.Contains(latest.Body, "3100") || !strings.Contains(get(budget, 1).Body, "3000") {
		t.Fatal("owner edition conflict or history loss")
	}
	f.do(WorkChange{Action: "restore_document", Target: budget, Rev: 2, Restore: 1}, nil)
	if get(budget, 0).Rev != 3 || get(budget, 0).Body != get(budget, 1).Body {
		t.Fatal("owner edit undo")
	}
}
