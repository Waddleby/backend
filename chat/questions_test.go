package chat

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
)

func TestQuestionReply(t *testing.T) {
	p := agenttools.Proposal{Tool: "ask_feedback", Detail: "Which dates?", Choices: []string{"Monday", "Tuesday", "Friday"}, Multiple: new(true)}
	for _, ids := range [][]string{{"2", "1"}, {"2", "2"}, {"01"}, {"4"}} {
		if _, err := feedbackAnswer(p, ids, "note"); err == nil {
			t.Errorf("invalid selection %v", ids)
		}
	}
	if _, err := feedbackAnswer(p, []string{"1"}, strings.Repeat("é", 2047)); err == nil {
		t.Fatal("labels exceeded the answer budget")
	}
	if text, err := feedbackAnswer(p, nil, "Wednesday"); err != nil || text != "Wednesday" {
		t.Fatal(text, err)
	}
	r := Request{Proposal: p, State: "answered", Selections: []string{"1", "3"}}
	answer, err := feedbackAnswer(p, r.Selections, "Afternoons")
	if err != nil || answer != "Monday, Friday\nAfternoons" {
		t.Fatal(answer, err)
	}
	r.Answer = answer
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Presentation presentation        `json:"presentation"`
		Proposal     agenttools.Proposal `json:"proposal"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Presentation.Mode != "multiple" || out.Presentation.Comment != "Afternoons" ||
		len(out.Presentation.Selected) != 2 || out.Presentation.Selected[1] != "3" || out.Proposal.Detail != "Which dates?\n1. Monday\n2. Tuesday\n3. Friday" || out.Proposal.Choices != nil {
		t.Fatal(string(b), err)
	}
}

func checkReplies(f workspaceFixture) {
	f = projectFixture(f)
	t, s, ctx := f.t, f.store, f.ctx
	topic := newID()
	f.do(WorkChange{CommandID: topic, Action: "create_topic", Title: "Reply test"}, nil)
	j := f.send(topic, "Which days?")
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Pick a day", Input: "date"}}
	f.complete(j, "Pick a day")
	r := f.snapshot().Requests[0]
	f.do(WorkChange{Action: "answer", Target: r.ID, Answer: "Monday"}, nil)
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal(err)
	}
	f.complete(j, "Monday noted.")
	c := Command{CommandID: newID(), QuoteID: r.Message, CorrectionFor: r.ID, Body: "Tuesday"}
	if _, err := s.Send(ctx, c, ""); err != ErrWorkChanged {
		t.Fatal("cross-topic quote", err)
	}
	c.TopicID = topic
	for range 2 {
		page, err := s.Send(ctx, c, "")
		if err != nil || page.Messages[0].Quote == nil || page.Messages[0].Quote.CorrectionFor != r.ID {
			t.Fatal("correction lost", err)
		}
	}
	c.CorrectionFor = ""
	if _, err := s.Send(ctx, c, ""); err != ErrConflict {
		t.Fatal("changed correction replay", err)
	}
	j, err = s.claim(ctx)
	if err != nil || j == nil || !strings.Contains(j.history[0].Body, "correctingAnswer") {
		t.Fatal("missing scope", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "present", Panel: &agenttools.Panel{Kind: "chart", Title: "Usage", Rows: []agenttools.PanelRow{{Label: "Tuesday", Value: new(3.5)}}}}}
	f.complete(j, "Tuesday")
	rows := f.history(topic)
	if rows[len(rows)-1].Panel == nil {
		t.Fatal("missing panel")
	}
	// The worker keeps a provider's card. The model can show it, not write it.
	j = f.send(topic, "What is the weather in Lucerne?")
	const forecast = `{"source":"Apple Weather","checked":"","facts":[],"card":{"kind":"weather","title":"Weather in Lucerne","rows":[{"label":"Saturday","detail":"4–12 °C"}],"weather":{"place":"Lucerne","latitude":47.05,"longitude":8.31,"zone":"UTC","provider":"apple"}}}`
	if seen := j.keepCard("mcp_0123456789abcdef", forecast); seen != forecast || j.cards != nil {
		t.Fatal("took a card from another server")
	}
	seen := j.keepCard("weather_0123456789abcdef", forecast)
	if strings.Contains(seen, "Lucerne") || !strings.Contains(seen, `"view":"card-1"`) {
		t.Fatal("the model sees the card", seen)
	}
	j.proposals = []agenttools.Proposal{{Tool: "show_card", Target: "card-1"}}
	f.complete(j, "Take an umbrella.")
	rows = f.history(topic)
	if p := rows[len(rows)-1].Panel; p == nil || p.Weather == nil || p.Weather.Place != "Lucerne" {
		t.Fatal("missing weather card", p)
	}
	j = f.send(topic, "And tomorrow?")
	j.proposals = []agenttools.Proposal{{Tool: "show_card", Target: "card-7"}}
	f.complete(j, "Dry.")
	if rows = f.history(topic); rows[len(rows)-1].Panel != nil {
		t.Fatal("invented card")
	}
	j = f.send(topic, "Ask me about food.")
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "What should we eat?", Input: "checklist", Choices: []string{"Noodles", "Rice"}}}
	f.complete(j, "What should we eat?")
	q := f.snapshot().Requests[0]
	if q.Proposal.Multiple == nil || !*q.Proposal.Multiple {
		t.Fatal("lost checklist mode")
	}
	j = f.send(topic, "A bowl of noodles would be perfect.")
	j.proposals = []agenttools.Proposal{{Tool: "record_answer", Target: q.ID}}
	f.complete(j, "Noodles for lunch.")
	if got := f.snapshot().Requests[0]; got.ID != q.ID || got.Answer != "A bowl of noodles would be perfect." {
		t.Fatal("missing owner text")
	}
	if again, err := s.claim(ctx); err != nil || again != nil {
		t.Fatal("created second continuation", err)
	}
	j = f.send(topic, "Ask before changing it.")
	j.proposals = []agenttools.Proposal{{Tool: "ask_permission", Integration: "Demo", Destination: "Notes", Detail: "Proceed?"}}
	f.complete(j, "Proceed?")
	permission := f.snapshot().Requests[0].ID
	j = f.send(topic, "Yes")
	j.proposals = []agenttools.Proposal{{Tool: "record_answer", Target: permission}}
	if err := s.finish(ctx, j, "Approved."); err != ErrWorkInvalid {
		t.Fatal("invalid approval", err)
	}
	j.proposals = nil
	f.complete(j, "Use the approval card.")
	f.do(WorkChange{Action: "decline", Target: permission}, nil)
}

func TestInertPanels(t *testing.T) {
	for _, raw := range []string{
		`{"panel":{"kind":"map","title":"Home","rows":[{"label":"Invalid","latitude":100,"longitude":1}]}}`,
		`{"panel":{"kind":"budget","title":"Trip","unit":"CHF","rows":[{"label":"Flights","value":400,"action":"approve"}]}}`,
		`{"panel":{"kind":"weather","title":"Bern","rows":[{"label":"Now","detail":"Sunny"}],"weather":{"place":"Bern","provider":"apple"}}}`,
		`{"panel":{"kind":"map","title":"Home","rows":[{"label":"A","latitude":1,"longitude":1}],"route":{"mode":"walking"}}}`,
		`{"panel":{"kind":"chart","title":"Example","rows":[{"label":"Missing"}]}}`,
	} {
		if _, err := agenttools.Parse("present", []byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}
