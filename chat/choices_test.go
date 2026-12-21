package chat

import (
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func TestFareAndExtraNight(t *testing.T) {
	b := Budget{Rev: 1, People: 2, Start: "2027-04-12", End: "2027-04-15", Items: []Expense{
		{ID: "flight", Cost: travelCosts().Costs[0], Board: "fares", Option: "a"},
		{ID: "room", Cost: travelCosts().Costs[1], Board: "hotels", Option: "c"},
	}}
	list := Shortlist{ID: "fares", Topic: "t", Title: "Flight", Category: "flight", Basis: "person"}
	v := agenttools.Option{Name: "South", Start: "2027-04-11", End: b.End, Price: "820", Currency: "CHF", Source: "https://example.org/flight", Availability: "available"}
	alt := Choice{ID: "b", State: "open", Current: true, Report: v}
	v.Price = "900"
	v.Start = b.Start
	v.Name = "North"
	list.Options = []Choice{{ID: "a", State: "selected", Current: true, Report: v}, alt}
	hotel := Shortlist{ID: "hotels", Topic: "t", Category: "stay", Basis: "night", Options: []Choice{{ID: "c", State: "selected", Current: true, Report: agenttools.Option{Start: b.Start, End: b.End}}}}
	w := Workspace{Topics: []WorkTopic{{ID: "t", Budget: &b}}, Shortlists: []Shortlist{list, hotel}}
	w.optionImpacts()
	diff := w.Shortlists[0].Options[1].Impact
	if diff.Direction != "more" || diff.Currencies[0].Delta != "30" || len(diff.Warnings) == 0 {
		t.Fatal(diff)
	}
	if _, ok := savings(w.Shortlists[0], ProjectLimits{}); ok {
		t.Fatal("misleading savings on a more expensive trip")
	}
	w.recommendations(map[string]string{list.ID: ""})
	if len(w.Opportunities) != 1 || !strings.Contains(w.Opportunities[0].Detail, "CHF 160") || !strings.Contains(w.Opportunities[0].Detail, "CHF 190") || !strings.Contains(w.Opportunities[0].Title, "CHF 30") {
		t.Fatal("missing project-level advice", w.Opportunities)
	}
	if b.Items[1].Quantity != 3 {
		t.Fatal("preview changed budget")
	}
	b.Items[1].Stage = "actual"
	next, _ := optionBudget(b, list, &alt, w.Shortlists)
	if next.Items[1].Quantity != 3 {
		t.Fatal("paid expense modified")
	}

}

func (f workspaceFixture) latestChoice(topic string) ProjectChoice {
	f.t.Helper()
	for _, p := range f.snapshot().Choices {
		if p.Topic == topic {
			return p
		}
	}
	f.t.Fatal("decision missing")
	return ProjectChoice{}
}

func checkPropagation(f workspaceFixture) {
	f = projectFixture(f)
	t, s, ctx := f.t, f.store, f.ctx
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Decision fixture"}, nil)
	task, book := newID(), newID()
	f.do(WorkChange{Action: "create_task", Target: topic, CommandID: task, Title: "Unterkunft auswählen"}, nil)
	f.do(WorkChange{Action: "create_task", Target: topic, CommandID: book, Title: "Book the hotel"}, nil)
	f.compareHotels(topic, task, "120", time.Now().Add(time.Minute))
	j := f.send(topic, "Keep the itinerary up to date and watch price changes.")
	j.proposals = []agenttools.Proposal{
		{Tool: "save_document", Title: "Itinerary", Detail: "Visit Tokyo"},
		{Tool: "save_document", Title: "Fixed document", Detail: "No edits"},
		{Tool: "monitor_topic", Title: "Tokyo stays", Detail: "Tokyo Station rates in CHF", Unit: "CHF", Compare: "below", Threshold: "110", Frequency: "once"}}
	f.complete(j, "Done")
	var doc, frozen string
	for _, d := range f.snapshot().Documents {
		if d.Topic != topic {
			continue
		}
		if d.Title == "Itinerary" {
			doc = d.ID
		}
		if d.Title == "Fixed document" {
			frozen = d.ID
			f.do(WorkChange{Action: "freeze_document", Target: frozen, Rev: d.Rev}, nil)
		}
	}
	b := f.board(topic)
	option := b.Options[1]
	pick := WorkChange{CommandID: newID(), Action: "select_option", Target: option.ID, Rev: b.Rev}
	before := len(f.history(topic))
	f.do(pick, nil)
	f.do(pick, nil)
	if len(f.history(topic)) != before {
		t.Fatal("new chat message")
	}
	p := f.latestChoice(topic)
	if p.Documents != 1 || p.Tasks != 1 || p.Monitors != 1 || !p.CanUndo {
		t.Fatal("incomplete propagation", p)
	}
	states := map[string]string{}
	for _, v := range f.snapshot().Tasks {
		states[v.ID] = v.State
	}
	if states[task] != "done" || states[book] != "open" || f.project(topic).Budget.Totals[0].Forecast != "240" {
		t.Fatal("wrong decision task or price", states[task], states[book])
	}
	read := func(id string, rev int64) string {
		t.Helper()
		page, err := s.DocumentAt(ctx, id, rev)
		if err != nil {
			t.Fatal(err)
		}
		return page.Document.Body
	}
	if !strings.Contains(read(doc, 0), "Orchard") || read(frozen, 0) != "No edits" || read(doc, 1) != "Visit Tokyo" {
		t.Fatal("document history")
	}
	undo := WorkChange{Action: "undo_choice", Target: p.ID, Rev: p.Revision}
	f.do(undo, nil)
	if v := f.project(topic); v.CompletedCount != 0 || len(v.Budget.Items) != 0 || read(doc, 0) != "Visit Tokyo" {
		t.Fatal("incomplete undo")
	}
	if !strings.Contains(read(doc, 2), "Orchard") {
		t.Fatal("missing historic decision note")
	}
	var monitor WebMonitor
	for _, m := range f.snapshot().Monitors {
		if m.Topic == topic {
			monitor = m
		}
	}
	if monitor.Status != "active" || monitor.Due == nil {
		t.Fatal("monitor not restored")
	}
	pick.CommandID = newID()
	pick.Rev = f.board(topic).Rev
	f.do(pick, nil)
	p = f.latestChoice(topic)
	f.do(WorkChange{Action: "freeze_document", Target: doc, Rev: 4}, nil)
	if f.latestChoice(topic).CanUndo {
		t.Fatal("unsafe undo visible")
	}
	f.do(WorkChange{Action: "undo_choice", Target: p.ID, Rev: p.Revision}, ErrWorkChanged)
	if f.project(topic).CompletedCount != 1 || f.board(topic).Options[0].State != "selected" {
		t.Fatal("partial rollback")
	}

	// An owner can change a decision into an execution task while research runs.
	j = f.send("", "Start a venue comparison and let me choose.")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Title: "New venue", Tasks: []string{"Wähle einen Ort"}, Background: "research", Detail: "Compare places to stay in Tokyo", TaskID: "Wähle einen Ort"}}
	f.complete(j, "Looking.")
	run := f.run(t, time.Now().Add(time.Minute), true)
	var venue WorkTask
	for _, v := range f.snapshot().Tasks {
		if v.Topic == run.topic && v.Title == "Wähle einen Ort" {
			venue = v
		}
	}
	if venue.ID == "" {
		t.Fatal("missing starter task")
	}
	f.do(WorkChange{Action: "update_task", Target: venue.ID, Rev: venue.Rev, Title: "Sign the contract"}, nil)
	f.complete(run, comparisonReply(stayList("140")))
	result := f.board(run.topic)
	f.do(WorkChange{Action: "select_option", Target: result.Options[0].ID, Rev: result.Rev}, nil)
	if f.project(run.topic).CompletedCount != 0 {
		t.Fatal("research completed a renamed task")
	}

	v := f.travelProject("Adopt fixture")
	id := newID()
	f.do(WorkChange{CommandID: id, Action: "save_scenario", Target: v.ID, Rev: v.Budget.Rev, Scenario: &ScenarioEdit{Plan: earlierPlan()}}, nil)
	f.do(WorkChange{Action: "use_scenario", Target: id, Rev: 1}, nil)
	p = f.latestChoice(v.ID)
	if b := f.project(v.ID).Budget; b.Totals[0].Forecast != "2400" || b.Start != "2027-04-11" {
		t.Fatal("scenario not adopted", b)
	}
	f.do(WorkChange{Action: "undo_choice", Target: p.ID, Rev: p.Revision}, nil)
	if b := f.project(v.ID).Budget; b.Totals[0].Forecast != "2370" || b.Start != "" {
		t.Fatal("scenario not restored")
	}

}
