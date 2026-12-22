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

func TestReferenceBoundary(t *testing.T) {
	p := agenttools.Proposal{Tool: "link_context", Reference: "ABC-123", Title: "Ann", Relation: "person"}
	if p.LinkEvidence("Joanne · ABC-123") || p.LinkEvidence("Ann · ABC-1230") || !p.LinkEvidence("Ann · ABC-123.") {
		t.Fatal("partial name or reference")
	}
	l := Link{Source: "google", Reference: "ABC-123"}
	if !l.matches("calendar:1", "Confirmation ABC-123.") || l.matches("mail:2", "ABC-1230") {
		t.Fatal("partial reference")
	}
	l.Reference = "studio@example.com"
	if !l.matches("mail:3", "google · mail:3 · studio@example.com · Calendar") || l.matches("mail:4", "new@example.com · studio@example.com") {
		t.Fatal("forged sender match")
	}
}

func checkLinks(f workspaceFixture) {
	ctx, t := f.ctx, f.t
	p, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(f.store.db, p, nil)
	f.store = s
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second}); err != nil {
		t.Fatal(err)
	}
	a := connector.Account{ID: "homeassistant", User: "test-study", Resources: []connector.Resource{{ID: "sensor.desk", Version: "v1", State: "20 °C"}, {ID: "light.shelf", Version: "v1", State: "off"}}}
	if _, err := s.Exchange(ctx, connector.Call{Account: a, Captured: time.Now()}); err != nil {
		t.Fatal(err)
	}
	j := f.send("", "The desk sensor and shelf light are in my Study")
	for _, r := range a.Resources {
		j.proposals = append(j.proposals, agenttools.Proposal{Tool: "link_context", Relation: "place", Title: "Study", Integration: a.ID, Reference: r.ID})
	}
	f.complete(j, "Linked both.")
	w := f.snapshot()
	if len(w.Links) != 2 {
		t.Fatal("missing room", w.Links)
	}
	j = f.send("", "How is my Study?")
	result, err := j.searchAccount(a, turn.SnapshotQuery{Query: "study"})
	if err != nil || result.Total != 2 || result.Entities[0].Writable || !strings.Contains(j.history[0].Body, "Study") {
		t.Fatal("relationship lookup", result, err)
	}
	f.complete(j, "The desk is at 20 °C.")
	v := investigationFixture{f}
	v.ingest(a, a.Resources[0])
	check := v.take(turn.Route)
	if len(check.events[0].Links) != 1 || check.events[0].Links[0].Title != "Study" {
		t.Fatal("missing event relationship")
	}
	s.Process(ctx, check, "fixture", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return answerFor(t, check.id, decision{Decision: "silent"}), nil
	}, nil)
	one := w.Links[0]
	edit := WorkChange{Action: "save_link", Link: &LinkEdit{Kind: "place", Topic: one.Topic, Title: "Office", Reference: one.Reference, Source: one.Source}, Target: one.ID, Rev: one.Rev}
	j = f.send("", "Check the Study.")
	w = f.do(edit, nil)
	f.do(edit, ErrWorkChanged)
	if err := s.finish(ctx, j, "Stale"); !errors.Is(err, errNewInput) {
		t.Fatal("stale link", err)
	}
	f.complete(j, "")
	for _, l := range w.Links {
		f.do(WorkChange{Action: "forget_link", Target: l.ID, Rev: l.Rev}, nil)
	}
	if len(f.snapshot().Links) != 0 {
		t.Fatal("relationship not removed")
	}
	j = f.send("", "No invented labels")
	j.proposals = []agenttools.Proposal{{Tool: "link_context", Relation: "person", Title: "New Person", Reference: "secret"}}
	if err := s.finish(ctx, j, "Added"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("unsupported relationship", err)
	}
	j.proposals = nil
	f.complete(j, "")
}
