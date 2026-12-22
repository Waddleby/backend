package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestRecapBoundary(t *testing.T) {
	j := Job{owner: "Planning", file: &turn.Attachment{Meeting: true, Text: "[00:01] Meeting · Who will set up?\n\n[00:05] Meeting · I'll do it."}}
	good := `{"summary":"Setup discussed.","decisions":[],"commitments":[2],"questions":[],"draft":""}`
	_, doc, e := j.recap(good)
	if e != nil || !strings.Contains(doc.Detail, "L2 · [00:05] Meeting · I'll do it.") || !strings.Contains(j.file.Extract(), "L2 [00:05]") {
		t.Fatal("wrong citation", doc, e)
	}
	for _, bad := range []string{"[0]", "[3]", "[2,2]", `["Ada"]`} {
		if _, _, err := j.recap(strings.Replace(good, "[2]", bad, 1)); err == nil {
			t.Fatal("bad reference accepted", bad)
		}
	}
	j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Injected", Detail: "unauthorized"}}
	if _, _, err := j.recap(good); err == nil {
		t.Fatal("accepted side effects")
	}
	spec := FileSpec{Name: "Meeting.txt", Kind: "meeting", Size: turn.MeetingLimit, Digest: strings.Repeat("a", 64)}
	if !spec.valid() {
		t.Fatal("exact boundary")
	}
	spec.Size++
	if spec.valid() {
		t.Fatal("oversize accepted")
	}
	spec.Size = 32
	spec.Clipped = true
	if spec.valid() {
		t.Fatal("clipped accepted")
	}
}

func TestMeetingRecapDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t, ctx, s, main}
	topic := newID()
	f.do(WorkChange{Action: "create_topic", Target: "", CommandID: topic, Title: "Release"}, nil)
	old := f.send(topic, "Unrelated private history")
	f.complete(old, "Previous discussion.")
	raw := []byte("[00:01] Ada · We agreed to postpone.\n" + strings.Repeat("[01:00] Meeting · Testing the connection.\n", 2400) + "[55:44] Mira · I'll send the plan on Thursday.")
	hash := sha256.Sum256(raw)
	spec := FileSpec{Name: "Meeting transcript.txt", Kind: "meeting", Size: len(raw), Digest: hex.EncodeToString(hash[:])}
	id := newID()
	for off := 0; off < len(raw); off += partSize {
		data, _ := json.Marshal(FilePart{ID: id, ChatID: main, Topic: topic, Part: off / partSize, Data: raw[off:min(off+partSize, len(raw))]})
		if _, err := s.FilePart(ctx, data, true); err != nil {
			t.Fatal(err)
		}
	}
	cmd := Command{CommandID: id, Body: "Meeting notes · Release", TopicID: topic, File: &spec}
	send := func() {
		p, err := s.Send(ctx, cmd, "")
		if err != nil || p.Messages[0].File == nil || p.Messages[0].File.Clipped {
			t.Fatal("upload", err)
		}
	}
	send()
	send()
	j, err := s.claim(ctx)
	if err != nil || j == nil || !j.meeting() {
		t.Fatal("missing meeting", err)
	}
	if _, err := s.Send(ctx, Command{CommandID: newID(), TopicID: topic, Body: "A later chat message"}, ""); err != nil {
		t.Fatal(err)
	}
	s.Process(ctx, j, "auto", func(_ context.Context, r turn.Request, u <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.File == nil || r.File.Text != string(raw) || !r.File.Meeting || len(r.History) != 1 || strings.Contains(r.History[0].Body, "history") || u != nil || r.Memory != nil || r.Invoke != nil || r.Tools || r.MCP || r.Research || !r.Difficult || r.Lookup != nil || r.Role != turn.Robin {
			t.Fatal("meeting input or scope")
		}
		return turn.Answer{Final: `{"summary":"The release was postponed.","decisions":[{"text":"Postpone.","line":1}],"commitments":[2402],"promises":[{"title":"Mira will send the plan","who":"other","quote":"send the plan on Thursday"},{"title":"Invented","who":"owner","quote":"send the plan on Thursday"}],"questions":[],"draft":"Please review the new date."}`}, nil
	}, nil)
	send()
	w := f.snapshot()
	if len(w.Documents) != 1 || w.Documents[0].Topic != topic || w.Documents[0].Following || len(w.Commitments) != 1 || w.Commitments[0].Title != "Mira will send the plan" || len(w.Commitments[0].Trail) != 1 {
		t.Fatal("wrong output", w.Documents)
	}
	var edge KnowledgeEdge
	for _, v := range w.Knowledge {
		if v.Relation == "follow-up" {
			edge = v
		}
	}
	if edge.Topic != topic || edge.Object != "Mira will send the plan" {
		t.Fatal("missing relationship", w.Knowledge)
	}
	correction := WorkChange{Action: "relationship_feedback", Target: edge.ID, Rev: edge.Rev, Status: "correct", Answer: "Mira owns the outline"}
	f.do(correction, nil)
	f.do(correction, ErrWorkChanged)
	correction.Status, correction.Answer, correction.Rev = "undo", "", edge.Rev+1
	f.do(correction, nil)
	d, err := s.DocumentAt(ctx, w.Documents[0].ID, 0)
	if err != nil || !strings.Contains(d.Document.Body, "[55:44] Mira · I'll send the plan on Thursday.") {
		t.Fatal("missing last turn", err)
	}
	next, err := s.claim(ctx)
	if err != nil || next == nil || next.owner != "A later chat message" || next.file != nil {
		t.Fatal("incorrect coalescing", err)
	}
	f.complete(next, "Separate reply.")
	spec.Kind = "text"
	if _, err := s.Send(ctx, cmd, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("replay changed purpose", err)
	}
	checkScheduledRecovery(t, ctx, s)
}

func checkScheduledRecovery(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	s.schedule.scheduledAI = true
	if _, err := s.db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	for _, calendar := range []string{"calendar", ""} {
		now := time.Now().UTC().Truncate(time.Second)
		check := &assistantCheck{Slot: newID(), Calendar: calendar, Routes: map[string]string{"drive": "revision"}}
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return queueCheck(ctx, tx, s.schedule, now, "Review recent activity", check) }); err != nil {
			t.Fatal(err)
		}
		j, err := s.dispatch(ctx, now, false)
		if err != nil || j == nil || j.check == nil {
			t.Fatal("missing scheduled check", err)
		}
		answer := turn.Answer{Final: `{"summary":"We decided on blue."}`}
		run := s.track(j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			j.check.observe("read_file_content", `{"fileContent":"We decided on blue."}`)
			return answer, nil
		})
		if _, err := run(ctx, turn.Request{History: j.history}, nil, nil); err != nil {
			t.Fatal(err)
		}
		recoverTracked(t, ctx, s, j, answer, "discarded")
		var failed bool
		if err := s.db.QueryRow(ctx, `SELECT e.state='failed' AND e.run_info->>'reason'='recovery_evidence'
			AND r.outcome='failed' AND r.message_id IS NULL AND sc.due_at IS NULL
			FROM chat_entries e JOIN chat_schedule_runs r ON r.turn_id=e.message_id
			JOIN chat_schedules sc ON sc.id=r.schedule_id WHERE e.message_id=$1`, j.id).Scan(&failed); err != nil || !failed {
			t.Fatal("unverifiable check was delivered, retried or silently committed", err)
		}
	}
}
