package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func TestGroundedPreparation(t *testing.T) {
	j := Job{private: &privateJob{kind: "morning", inputs: []byte(`[{"id":"S1","kind":"calendar","label":"10:00 Train"},{"id":"S2","kind":"event","label":"New slot offered"}]`)}}
	_, text, err := j.briefResult(`{"summary":"Move the review.","sources":["S1","S2"],"starter":"Could we meet at 11?"}`)
	if err != nil || !strings.Contains(text, "Could we meet") {
		t.Fatal(text, err)
	}
	if _, _, err := j.briefResult(`{"summary":"Move it.","sources":["S3"]}`); err == nil {
		t.Fatal("invented citation")
	}
	c := assistantCheck{Calendar: "cal"}
	c.observe("read_file_content", `{"fileContent":"Mira will confirm the venue."}`)
	work := c.meetingPromises(`{"promises":[{"title":"Venue","who":"other","quote":"Mira will confirm the venue"},{"title":"Contract","who":"owner","quote":"I'll sign the contract"}]}`, time.Now())
	if len(work) != 1 || work[0].Title != "Venue" || !work[0].CheckOnly {
		t.Fatal(work)
	}
}

func TestDayDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", 8, -1)
	cfg.DailyUpdates = 100
	s := NewStore(db, cfg, nil)
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	cmd := Command{CommandID: newID(), Body: "Kai will send the logo.", VoiceRequest: true}
	if _, err := s.Send(ctx, cmd, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, cmd, ""); err != nil {
		t.Fatal(err)
	}
	cmd.VoiceRequest = false
	if _, err := s.Send(ctx, cmd, ""); err != ErrConflict {
		t.Fatal("changed retry", err)
	}
	if job, err := s.NextJob(ctx, true); job != nil || err != nil {
		t.Fatal("consumed interactive slot", err)
	}
	job, err := s.NextJob(ctx, false)
	if err != nil || job == nil || job.Interactive() || job.UseFastModel() {
		t.Fatal("voice not scheduled in background", err)
	}
	s.Process(ctx, job, "auto", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Difficult || !r.Interactive || !r.Tools {
			t.Fatal("lost tool gates or deep profile")
		}
		return turn.Answer{Final: "I’ll check back.", Proposals: []agenttools.Proposal{{Tool: "track_commitment", Title: "Receive logo", Status: "other"}}}, nil
	}, nil)
	c := f.commitment("Receive logo")
	if !c.CheckOnly || c.WaitingOn != "other" {
		t.Fatal(c)
	}
	f.do(WorkChange{Action: "cancel_commitment", Target: c.ID, Rev: c.Rev}, nil)
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET initiative='Proactive'"); err != nil {
		t.Fatal(err)
	}
	deadline := f.send("", "I'll send the proof today.")
	deadline.proposals = []agenttools.Proposal{{Tool: "track_commitment", Title: "Send proof", Status: "owner", At: "4h"}}
	f.complete(deadline, "Tracked.")
	now := time.Now().Add(3 * time.Hour)
	for range 2 {
		if err := s.followCommitments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	early := f.commitment("Send proof")
	if early.State != "waiting" || early.Notice == "" {
		t.Fatal("missing advance warning", early)
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM commitment_notices WHERE commitment_id=$1", early.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicated warning", count, err)
	}
	f.do(WorkChange{Action: "complete_commitment", Target: early.ID, Rev: early.Rev}, nil)
	a := connector.Account{ID: "google", User: "fictional@example.org"}
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	send := func(id, thread, text string, d decision, matched bool) {
		r := connector.Resource{ID: "mail:" + id, Thread: thread, Version: id, State: "mira@example.org · " + text}
		a.Resources = append(a.Resources, r)
		f.publish(a)
		f.ingest(a, r)
		j := f.take(turn.Route)
		if (len(j.events[0].Waiting) > 0) != matched {
			t.Fatal("wrong thread", id)
		}
		s.Process(ctx, j, "auto", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, d), nil
		}, nil)
	}
	send("alpha", "t-one", "I will confirm the venue", decision{Decision: "notify", Summary: "Mira will confirm the venue.", Promise: &promise{Title: "Venue confirmation", Quote: "I will confirm the venue", Who: "other"}}, false)
	venue := f.commitment("Venue confirmation")
	send("beta", "t-two", "Venue is confirmed", decision{Decision: "silent", Fulfilled: venue.ID, Proof: "Venue is confirmed"}, false)
	send("gamma", "t-one", "Still checking", decision{Decision: "silent", Fulfilled: venue.ID, Proof: "Venue is confirmed"}, true)
	if f.commitment(venue.Title).State != "waiting" {
		t.Fatal("weak proof closed work")
	}
	send("delta", "t-one", "Venue is confirmed", decision{Decision: "silent", Fulfilled: venue.ID, Proof: "Venue is confirmed"}, true)
	if f.commitment(venue.Title).State != "done" {
		t.Fatal("missed exact evidence")
	}
	send("request", "t-request", "Can you confirm the venue?", decision{Decision: "notify", Summary: "Mira asks you to confirm the venue.", ReplyQuote: "Can you confirm the venue?"}, false)
	s.schedule.clock = func() time.Time { return time.Now().UTC().Add(3 * time.Hour) }
	page, err := s.Today(ctx)
	if err != nil || len(page.Today.Suggestions) != 1 || page.Today.Suggestions[0].Kind != "reply" {
		t.Fatal("missing reply opportunity", err, page.Today)
	}
	send("resolved", "t-request", "Already arranged", decision{Decision: "notify", Summary: "Mira took care of it."}, false)
	page, err = s.Today(ctx)
	if err != nil || len(page.Today.Suggestions) != 0 {
		t.Fatal("stale reply opportunity", err)
	}
}
