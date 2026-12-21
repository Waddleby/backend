package chat

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// The integration runs with generated database credentials and no provider.
func TestRecordLifecycle(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := projectFixture(workspaceFixture{t, ctx, &Store{db: db}, main})
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Document trip " + topic[:5]}, nil)
	task := newID()
	f.do(WorkChange{Action: "create_task", Target: topic, CommandID: task, Title: "Book Lake Hotel"}, nil)
	f.do(WorkChange{Action: "save_cost", Target: topic, Rev: 1, Expense: &CostEdit{Cost: &agenttools.Cost{Title: "Lake Hotel", Stage: "selected", Amount: "190", Currency: "CHF", Quantity: 3, Scope: "shared"}}}, nil)
	r := agenttools.Record{Task: task, Title: "Lake Hotel", Kind: "Accommodation", Reference: "LH-4392", State: "confirmed", Start: "2031-04-03", End: "2031-04-07", Currency: "CHF", Total: "640", Paid: "120",
		Quotes: []string{"Lake Hotel LH-4392", "Stay 2031-04-03 to 2031-04-07", "Total CHF 640", "Deposit paid CHF 120"}}
	j := f.recordFile("", "Add this to my trip.", []byte("Lake Hotel LH-4392\nStay 2031-04-03 to 2031-04-07\fTotal CHF 640\nDeposit paid CHF 120\nCopy "+topic))
	j.proposals = []agenttools.Proposal{{Tool: "capture_record", Target: topic, Record: &r}}
	f.complete(j, "I found the reservation.")
	var id, dest string
	var pages []int
	err := db.QueryRow(ctx, "SELECT id::text,topic_id::text,pages FROM project_records WHERE source_id=$1", j.id).Scan(&id, &dest, &pages)
	if err != nil || dest != topic || !slices.Equal(pages, []int{1, 1, 2, 2}) {
		t.Fatal("stored citations", pages, dest, err)
	}

	var state string
	if err := db.QueryRow(ctx, "SELECT state FROM chat_tasks WHERE id=$1", task).Scan(&state); err != nil || state != "done" {
		t.Fatal(err, state)
	}
	budget := f.project(topic).Budget
	if len(budget.Items) != 1 || len(budget.Totals) != 1 || budget.Totals[0].Forecast != "640" || budget.Totals[0].Committed != "520" || budget.Totals[0].Actual != "120" || budget.Items[0].Payment.Record != id {
		t.Fatalf("deposit counted twice: %+v", budget)
	}
	again := f.recordFile(topic, "Same evidence", []byte("Lake Hotel LH-4392\nStay 2031-04-03 to 2031-04-07\fTotal CHF 640\nDeposit paid CHF 120\nCopy "+topic))
	if !again.file.Indexed {
		t.Fatal("repeat file incurred another extraction")
	}
	r.Task = ""
	again.proposals = []agenttools.Proposal{{Tool: "capture_record", Record: &r}}
	f.complete(again, "Already filed")
	if f.project(topic).Budget.Rev != budget.Rev {
		t.Fatal("same file was charged twice")
	}

	p, err := f.store.Records(ctx, RecordQuery{View: "timeline", Topic: topic})
	if err != nil || len(p.Records.Items) != 1 {
		t.Fatal("timeline", err)
	}
	line := p.Records.Items[0]
	if line.File == nil || line.File.ID != j.id || line.Source != j.id || line.Payment.Outstanding != "520" || len(line.Changes) < 2 {
		t.Fatal(line)
	}
	f.checkReconciliation(topic, id, r)
	f.checkRecordDeadlines(topic)
	f.checkRecordActions()
	f.checkRecordRecalculation()
	f.checkRecordWatch()
	hold := f.report(topic, agenttools.Record{Title: "Science Museum", Kind: "Admission pass", Reference: "SM-201", State: "confirmed", Currency: "CHF", Total: "48", Paid: "12", Question: "Is this the pass for your visit?", Quotes: []string{"Science Museum SM-201", "Total CHF 48", "Paid CHF 12"}})
	if hold.Status != "review" {
		t.Fatal("missing review", hold)
	}
	f.do(WorkChange{Action: "archive", Target: topic, Rev: f.project(topic).Rev}, ErrWorkBusy)
	// The two native clients race to resolve the same feedback card.
	question := f.send("", "Ask about the available rooms.")
	question.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Which rooms work?", Choices: []string{"Garden", "Studio", "Loft"}, Multiple: new(true)}}
	f.complete(question, "Which rooms work?")
	// Leave a failed message for the final two-device check. No worker
	// runs in the native phase, so a retry remains observable as queued.
	if err := f.store.finish(ctx, f.send(topic, "What changed in this plan?"), ""); err != nil {
		t.Fatal(err)
	}
}

func (f workspaceFixture) recordFile(topic, body string, text []byte) *Job {
	f.t.Helper()
	raw := append([]byte("%PDF-1.7\n"), text...)
	id := newID()
	dst := topic
	if dst == "" {
		dst = f.chat
	}
	for i, bytes := range [][]byte{raw, text} {
		data, _ := json.Marshal(FilePart{ID: id, ChatID: f.chat, Topic: dst, Data: bytes, Preview: i == 1})
		if _, err := f.store.FilePart(f.ctx, data, true); err != nil {
			f.t.Fatal(err)
		}
	}
	spec := &FileSpec{Kind: "pdf", Name: "confirmation.pdf", Size: len(raw), Digest: fmt.Sprintf("%x", sha256.Sum256(raw))}
	if _, err := f.store.Send(f.ctx, Command{CommandID: id, TopicID: topic, Body: body, File: spec}, ""); err != nil {
		f.t.Fatal(err)
	}
	j, err := f.store.claim(f.ctx)
	if err != nil || j == nil || j.id != id || j.file == nil {
		f.t.Fatal("claim upload", err)
	}
	return j
}

func (f workspaceFixture) report(topic string, r agenttools.Record) recordChange {
	f.t.Helper()
	j := f.send(topic, strings.Join(r.Quotes, "\n"))
	j.proposals = []agenttools.Proposal{{Tool: "capture_record", Record: &r}}
	f.complete(j, "I checked the record.")
	var row recordChange
	err := f.store.db.QueryRow(f.ctx, `SELECT id::text,status,rev,coalesce(prior_id::text,''),question,coalesce(resolved,'{}'::jsonb),effects
 FROM project_records WHERE source_id=$1`, j.id).Scan(&row.ID, &row.Status, &row.Rev, &row.Prior, &row.Question, &row.Resolved, &row.Effects)
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func (f workspaceFixture) checkReconciliation(topic, id string, r agenttools.Record) {
	t := f.t
	j := f.send(topic, "What was booked?")
	p, err := j.searchRecords(turn.SnapshotQuery{Query: "LH-4392"})
	if err != nil || p.Total != 1 || p.Entities[0].ID != id || strings.Contains(p.Entities[0].State, "quotes") {
		t.Fatal("scoped record search", p, err)
	}
	f.complete(j, "Lake Hotel")
	j = f.send("", "Is there a booking?")
	if len(j.records) > 0 {
		t.Fatal("Main Chat accessed topic details")
	}
	f.complete(j, "Open the project")
	duplicate := f.report(topic, r)
	if duplicate.Status != "dismissed" || !duplicate.Effects.Duplicate {
		t.Fatal("double booking", duplicate)
	}
	r.Start = "2031-04-04"
	r.Quotes = []string{"Lake Hotel LH-4392", "Stay 2031-04-04 to 2031-04-07", "Total CHF 640", "Deposit paid CHF 120"}
	disputed := f.report(topic, r)
	if disputed.Prior != id || disputed.Status != "review" || !strings.Contains(disputed.Question, "2031-04-03") {
		t.Fatal("silent conflict", disputed)
	}
	r.Correction = true
	fixed := f.report(topic, r)
	if fixed.Status != "current" || fixed.Prior != id || fixed.Resolved.Start != "2031-04-04" {
		t.Fatal("correction", fixed)
	}
	f.do(WorkChange{Action: "confirm_record", Target: disputed.ID, Rev: disputed.Rev}, ErrWorkChanged)
	r = agenttools.Record{Title: "Lake Hotel", Reference: "LH-4392", Kind: "Notice", State: "cancelled", Quotes: []string{"Lake Hotel cancelled reservation LH-4392"}}
	cancellation := f.report(topic, r)
	if cancellation.Status != "current" || cancellation.Resolved.Paid != "120" || len(cancellation.Resolved.Deadlines) != 0 {
		t.Fatal("cancellation lost deposit", cancellation)
	}
	cancelled := f.project(topic).Budget.Totals[0]
	if cancelled.Forecast != "120" || cancelled.Actual != "120" || cancelled.Committed != "0" {
		t.Fatal("incorrect cancelled balance", cancelled)
	}
	r.State = "refunded"
	r.Currency = "CHF"
	r.Refunded = "120"
	r.Quotes = []string{"Lake Hotel LH-4392", "Refund received CHF 120"}
	refund := f.report(topic, r)
	if refund.Resolved.State != "cancelled" || refund.Resolved.Refunded != "120" {
		t.Fatal("refund reactivated booking", refund)
	}
	cleared := f.project(topic).Budget.Totals[0]
	if cleared.Forecast != "0" || cleared.Actual != "0" {
		t.Fatal("refund ignored", cleared)
	}
	r = agenttools.Record{Title: "Museum", Kind: "Permit", Reference: "MU-353", State: "confirmed", Quotes: []string{"Museum MU-353"}}
	inbox := f.report("", r)
	if inbox.Status != "review" || inbox.Question == "" {
		t.Fatal("unclassified evidence", inbox)
	}
	f.do(WorkChange{Action: "file_record", Target: inbox.ID, Status: topic, Rev: inbox.Rev}, nil)
	f.do(WorkChange{Action: "file_record", Target: inbox.ID, Status: topic, Rev: inbox.Rev}, ErrWorkChanged)

}

func TestRecordConflicts(t *testing.T) {
	old := agenttools.Record{State: "confirmed", Title: "East Inn", Reference: "X102", Currency: "CHF", Total: "230", Paid: "30", Start: "2029-05-04", Milestone: "stay"}
	for _, x := range []struct {
		name     string
		change   agenttools.Record
		conflict bool
	}{
		{"increment", agenttools.Record{Title: "East Inn", State: "paid", Paid: "230"}, false},
		{"changed price", agenttools.Record{Title: "East Inn", State: "invoiced", Total: "228"}, true},
		{"payment decreased", agenttools.Record{Title: "East Inn", State: "paid", Paid: "25"}, true},
		{"changed date", agenttools.Record{Title: "East Inn", State: "confirmed", Start: "2029-05-05", Correction: true, Reference: "X102"}, false},
	} {
		next, q := combineRecord(old, x.change)
		if (q != "") != x.conflict || next.Currency != "CHF" {
			t.Error(x.name, next, q)
		}
	}
}

func (f workspaceFixture) checkRecordActions() {
	t, ctx := f.t, f.ctx
	initial := f.report("", agenttools.Record{Title: "Mountain hut", Kind: "Reservation", State: "confirmed", Reference: "H-882", Quotes: []string{"Mountain hut H-882"}})
	firstTopic := newID()
	f.do(WorkChange{Action: "file_record", CommandID: firstTopic, Target: initial.ID, Title: "Hut weekend " + firstTopic[:6], Rev: initial.Rev}, nil)
	edited := f.detail(initial.ID)
	if edited.Topic != firstTopic || edited.Status != "current" || !edited.CanUndo {
		t.Fatal(edited)
	}
	// No strings from a private turn or task may be imported by a model.
	secret := f.send(firstTopic, "/private My other trip was not booked")
	secret.proposals = []agenttools.Proposal{{Tool: "capture_record", Record: &agenttools.Record{Title: "other trip", State: "confirmed", Kind: "pass", Quotes: []string{"My other trip"}}}}
	if err := f.store.finish(ctx, secret, "Recorded."); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("private turn produced a change", err)
	}
	secret.proposals = nil
	f.complete(secret, "Okay.")
	// The last accepted owner message may itself be the evidence.
	j := f.send(firstTopic, "I am looking for a receipt")
	id := newID()
	if _, err := f.store.Send(ctx, Command{CommandID: id, Body: "Hut cafe charged CHF 25", TopicID: firstTopic}, ""); err != nil {
		t.Fatal(err)
	}
	f.store.prepare(ctx, j)
	rec := agenttools.Record{Title: "Hut cafe", Kind: "Receipt", State: "paid", Currency: "CHF", Paid: "25", Quotes: []string{"Hut cafe charged CHF 25"}}
	j.proposals = []agenttools.Proposal{{Tool: "capture_record", Record: &rec}}
	f.complete(j, "Saved.")
	var rid string
	if err := f.store.db.QueryRow(ctx, "SELECT id::text FROM project_records WHERE source_id=$1", id).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	item := f.detail(rid)
	if !item.CanUndo || item.Original != "Hut cafe charged CHF 25" {
		t.Fatal("steered source mismatch", item)
	}
	b := f.project(firstTopic).Budget
	x := b.Items[0]
	x.Amount = "27"
	f.do(WorkChange{Action: "save_cost", Target: firstTopic, Rev: b.Rev, Expense: &CostEdit{ID: x.ID, Cost: &x.Cost}}, nil)
	if f.detail(rid).CanUndo {
		t.Fatal("edit did not block undo")
	}
	f.do(WorkChange{Action: "undo_record", Target: rid, Rev: item.Rev}, ErrWorkChanged)
	if f.project(firstTopic).Budget.Items[0].Amount != "27" {
		t.Fatal("lost an owner edit")
	}

}

func (f workspaceFixture) checkRecordRecalculation() {
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Event " + topic[:6]}, nil)
	charge := agenttools.Cost{Title: "Studio", Amount: "420", Currency: "CHF", Scope: "shared", Quantity: 1, Stage: "estimated"}
	f.do(WorkChange{Action: "save_cost", Target: topic, Rev: 1, Expense: &CostEdit{Cost: &charge}}, nil)
	bill := f.report(topic, agenttools.Record{Kind: "Invoice", Title: "Studio", State: "invoiced", Currency: "CHF", Total: "520",
		Quotes: []string{"Studio CHF 520"}, Question: "Should I use the revised amount?"})
	original := f.project(topic).Budget
	charge.Amount = "470"
	f.do(WorkChange{Action: "save_cost", Target: topic, Rev: original.Rev, Expense: &CostEdit{ID: original.Items[0].ID, Cost: &charge}}, nil)
	if !f.detail(bill.ID).Stale {
		f.t.Fatal("outdated review still offered")
	}
	f.do(WorkChange{Action: "confirm_record", Target: bill.ID, Rev: bill.Rev}, ErrWorkChanged)
	f.do(WorkChange{Action: "refresh_record", Target: bill.ID, Rev: bill.Rev}, nil)
	revised := f.detail(bill.ID)
	if revised.Stale || revised.Status != "review" || !strings.Contains(strings.Join(revised.Changes, " "), "470") {
		f.t.Fatal("missing recalculation", revised)
	}
	f.do(WorkChange{Action: "confirm_record", Target: bill.ID, Rev: revised.Rev}, nil)
	current := f.detail(bill.ID)
	if !current.CanUndo || f.project(topic).Budget.Totals[0].Committed != "520" {
		f.t.Fatal("wrong amount", current)
	}
	f.do(WorkChange{Action: "undo_record", Target: current.ID, Rev: current.Rev}, nil)
	if f.project(topic).Budget.Totals[0].Estimated != "470" {
		f.t.Fatal("lost manual edit")
	}

}

func (f workspaceFixture) checkRecordWatch() {
	ctx, s, t := f.ctx, f.store, f.t
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Watch test " + topic[:6]}, nil)
	const brief = "Compare the total price for one four-night stay in Bern this spring, CHF, free cancellation."
	j := f.send(topic, "Find a better four-night stay in Bern")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: brief}}
	f.complete(j, "I started the comparison.")
	var sid string
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM chat_schedules WHERE topic_id=$1 AND kind='research'", topic).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE chat_schedules SET due_at=now()-interval '50 years' WHERE id=$1", sid); err != nil {
		t.Fatal(err)
	}
	check := f.run(t, time.Now().UTC().Add(time.Minute), true)
	f.complete(check, "Bern stay comparison\nhttps://example.org/stay")
	date := time.Now().UTC().AddDate(0, 2, 0).Format(time.DateOnly)
	r := agenttools.Record{Title: "Alpine Stay", Kind: "Lodging", State: "confirmed", Reference: "UNSHARED-99", Total: "617", Currency: "CHF",
		PriceSource: sid, Deadlines: []agenttools.Deadline{{Kind: "cancellation", When: date}},
		Quotes: []string{"Alpine Stay UNSHARED-99", "CHF 617", "Free cancellation until " + date}}
	flight := f.report(topic, r)
	audited := f.detail(flight.ID)
	if len(audited.Alerts) != 2 || audited.Alerts[0].Kind != "alternative" {
		t.Fatal("no automatic comparison", audited)
	}
	id := audited.Alerts[0].ID
	if _, err := s.db.Exec(ctx, "UPDATE chat_schedules SET due_at=now()-interval '50 years' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	m := f.run(t, time.Now().UTC().Add(time.Minute), true)
	if m.monitor == nil || m.monitor.ID != id || len(m.history) != 1 || strings.Contains(m.history[0].Body, "617") || strings.Contains(m.history[0].Body, "UNSHARED") || !strings.Contains(m.history[0].Body, brief) {
		t.Fatal("wrong monitor request")
	}
	f.complete(m, fare("570", "CHF"))
	var matched bool
	if err := s.db.QueryRow(ctx, "SELECT matched FROM topic_monitors WHERE schedule_id=$1", id).Scan(&matched); err != nil || !matched {
		t.Fatal("lower total missed", err)
	}
	f.do(WorkChange{Action: "undo_record", Target: flight.ID, Rev: flight.Rev}, nil)

}
