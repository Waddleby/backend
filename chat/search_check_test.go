package chat

import (
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// A held search starts only with the owner's answer and only with the brief
// they saw.
func TestSearchCheckDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, SchedulePolicy{zone: time.UTC, scheduledAI: true}, nil)
	f := workspaceFixture{t, ctx, s, main}
	searches := func() (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, "SELECT count(*) FROM chat_schedules WHERE kind='research'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	question := func(topic string) (string, string) {
		t.Helper()
		var id, body string
		if err := db.QueryRow(ctx, `SELECT r.id::text,m.body FROM chat_requests r JOIN messages m ON m.id=r.message_id WHERE r.topic_id=$1 AND r.state='pending' AND r.proposal->>'source'='search_check'`, topic).Scan(&id, &body); err != nil {
			t.Fatal("want one open question", err)
		}
		return id, body
	}
	before := searches()
	j := f.send("", "Help me with the flat")
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "research", Title: "Flat search", Tasks: []string{"Check the rent"}, Detail: "Rent near Lindenweg 14", Confirm: true}}
	f.complete(j, "I need your OK for the search.")
	var topic string
	for _, p := range f.snapshot().Topics {
		if p.Title == "Flat search" {
			topic = p.ID
		}
	}
	id, body := question(topic)
	if searches() != before || !strings.Contains(body, "> Rent near Lindenweg 14") {
		t.Fatal("search started before the answer, or the brief is hidden", body)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := conversationBusy(ctx, tx, topic); err != nil || busy {
		t.Fatal("the question holds back other updates", err)
	}
	rollback(ctx, tx)
	if next := f.send(topic, "What is open?"); strings.Contains(next.history[0].Body, "May I search") {
		t.Fatal("text from an app reached the prompt as a question")
	} else {
		f.complete(next, "One question.")
	}
	f.do(WorkChange{Action: "answer", Target: id, Selections: []string{"2"}}, nil)
	if j, err := s.NextJob(ctx, false); err != nil || j != nil || searches() != before {
		t.Fatal("a refused search ran", err)
	}

	parts := []string{"Rent per square metre there", "Rent changes since 2028"}
	j = f.send(topic, "Try again")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Rent near Lindenweg 14", Parts: parts, Confirm: true}}
	f.complete(j, "Waiting for your OK.")
	id, body = question(topic)
	if !strings.Contains(body, "> - "+parts[1]) {
		t.Fatal("a part of the brief is hidden", body)
	}
	f.do(WorkChange{Action: "answer", Target: id, Selections: []string{"1"}}, nil)
	if searches() != before+1 {
		t.Fatal("approved search missing")
	}
	job := f.run(t, time.Now().Add(20*time.Second), true)
	if job == nil || job.topic != topic || !job.independentResearch || !slices.Equal(job.parts, parts) || !strings.Contains(job.history[0].Body, "Rent near Lindenweg 14") {
		t.Fatal("a different search started", job)
	}
	f.complete(job, "CHF 32 per square metre.\nhttps://example.org/rent")

	// The model cannot attach the flag to anything else.
	for _, p := range []agenttools.Proposal{{Tool: "schedule_reminder", Detail: "x", At: "2h", Confirm: true}, {Tool: "create_topic", Title: "x", Background: "none", Confirm: true}} {
		if p.Valid() {
			t.Error("accepted", p.Tool)
		}
	}
}
