package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// Follow a decision out of the recent exchanges, into the summary, through an
// update of it, and out again when the owner forgets.
func TestEarlierDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false; UPDATE attention_settings SET learn=true"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	topic := f.topic("Sardinia").ID
	later := time.Now().Add(time.Hour)
	queue := func() {
		t.Helper()
		if err := s.queueSummaries(ctx, later); err != nil {
			t.Fatal(err)
		}
	}
	talk := func(n int, label string) {
		for i := range n {
			f.complete(f.send(topic, fmt.Sprintf("%s question %d", label, i)), fmt.Sprintf("%s answer %d", label, i))
		}
	}
	prompt := func(text string) string {
		t.Helper()
		j := f.send(topic, text)
		body := ""
		for _, line := range j.history {
			if line.Author == "workspace" {
				body = line.Body
			}
		}
		f.complete(j, "Fine.")
		return body
	}
	const decision = "We cancelled the ferry because Lena gets seasick."
	first := f.send(topic, decision)
	f.complete(first, "Noted.")
	secret := f.send(topic, "/private The surprise party is on Friday.")
	f.complete(secret, "OK.")
	talk(4, "early")
	queue()
	if j, err := s.NextPrivate(ctx); err != nil || j != nil {
		t.Fatal("summarized a short conversation", err)
	}
	talk(12, "recent")
	// A conversation that is still going on is left alone.
	if err := s.queueSummaries(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if j, err := s.NextPrivate(ctx); err != nil || j != nil {
		t.Fatal("summarized an active conversation", err)
	}
	queue()
	queue()
	job := f.private("reflection")
	f.perform(job, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		body := r.History[0].Body
		if job.private.version != threadSummary || r.Memory != nil || r.Tools || !strings.Contains(body, decision) || !strings.Contains(body, first.id) {
			t.Fatal("wrong evidence", body)
		}
		if strings.Contains(body, "surprise party") || strings.Contains(body, "recent question 11") {
			t.Fatal("private or recent exchange in the summary")
		}
		return turn.Answer{Final: `{"points":[{"text":"The ferry is cancelled because Lena gets seasick.","sources":["` + first.id + `"]}]}`}
	})
	f.assertJob(job.id, "done")
	const point = "The ferry is cancelled because Lena gets seasick."
	if body := prompt("What about the crossing?"); !strings.Contains(body, `"earlier":[{`) || !strings.Contains(body, point) || strings.Contains(body, first.id) {
		t.Fatal("summary missing from the prompt", body)
	}
	if strings.Contains(prompt("/private What about the crossing?"), point) {
		t.Fatal("a private question received the summary")
	}
	if j := f.send("", "What did we cancel?"); strings.Contains(fmt.Sprint(j.history), point) {
		t.Fatal("summary left its conversation")
	} else {
		f.complete(j, "Ask in the topic.")
	}

	// The next pass sees its earlier points and only newer messages. An
	// invented source is refused and the previous summary stays.
	talk(8, "next")
	queue()
	job = f.private("reflection")
	f.perform(job, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if body := r.History[0].Body; !strings.Contains(body, `"id":"pa"`) || strings.Contains(body, first.id) {
			t.Fatal("wrong continuation", body)
		}
		return turn.Answer{Final: `{"points":[{"text":"Invented.","sources":["` + secret.id + `"]}]}`}
	})
	f.assertJob(job.id, "failed")
	if !strings.Contains(prompt("Still cancelled?"), point) {
		t.Fatal("a failed update dropped the summary")
	}
	queue()
	job = f.private("reflection")
	f.perform(job, turn.Owl, func(turn.Request, <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"points":[{"text":"No ferry. The train is the plan.","sources":["pa"]}]}`}
	})
	f.assertJob(job.id, "done")
	var kept bool
	if err := db.QueryRow(ctx, `SELECT points#>>'{0,sources,0}'=$2 AND jsonb_array_length(points)=1 FROM conversation_summaries WHERE topic_id=$1`, topic, first.id).Scan(&kept); err != nil || !kept {
		t.Fatal("a kept point lost its source", err)
	}

	// Withdrawn evidence silences the summary even before it is rebuilt.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO memory_withdrawn(source) VALUES($1)", first.id); err != nil {
		t.Fatal(err)
	}
	if points, err := earlier(ctx, tx, topic, 1<<62); err != nil || len(points) != 0 {
		t.Fatal("summary of a withdrawn message", points, err)
	}
	rollback(ctx, tx)
	// Forgetting a note seals the conversation and removes the derived text.
	f.remember(topic, "/remember I prefer window seats.")
	f.remember(topic, "/forget I prefer window seats.")
	var left int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM conversation_summaries WHERE topic_id=$1", topic).Scan(&left); err != nil || left != 0 {
		t.Fatal("summary survived a forgotten note", left, err)
	}
	s.Process(ctx, f.send(topic, "And now?"), "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if strings.Contains(fmt.Sprint(r.History), "The train is the plan") {
			t.Error("forgotten summary in a prompt")
		}
		return turn.Answer{Final: "Nothing yet."}, nil
	}, nil)
}
