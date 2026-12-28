package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

func checkRoles(t *testing.T, ctx context.Context, parent *Store, main string) {
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(parent.db, policy, nil)
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute}); err != nil {
		t.Fatal(err)
	}
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	t.Run("on_demand", func(t *testing.T) { f.t = t; f.checkHandoff() })
	t.Run("question_order", func(t *testing.T) { f.t = t; f.checkQuestionOrder() })
	t.Run("callback_route", func(t *testing.T) { f.t = t; f.checkCallbackRoute() })
	t.Run("review_recovery", func(t *testing.T) { f.t = t; f.checkReviewRecovery() })
	t.Run("private_reply", func(t *testing.T) { f.t = t; f.checkPrivateReply() })
	t.Run("speaker_steer", func(t *testing.T) { f.t = t; f.checkSpeakerSteer() })
	t.Run("section", func(t *testing.T) { f.t = t; f.checkSection() })
	t.Run("worker_failure", func(t *testing.T) { f.t = t; f.checkWorkerFailure() })
	t.Run("private_recovery", func(t *testing.T) { f.t = t; f.checkPrivateRecovery() })
	t.Run("reflection", func(t *testing.T) { f.t = t; f.checkReflection() })
	t.Run("idle", func(t *testing.T) { f.t = t; f.checkIdle() })
	t.Run("scheduled_return", func(t *testing.T) { f.t = t; f.checkScheduledReturn() })
	t.Run("group_handoff", func(t *testing.T) { f.t = t; f.checkReviewGroup() })
	t.Run("event_target", func(t *testing.T) { f.t = t; f.checkWorkerRoute() })
	t.Run("escalation", func(t *testing.T) { f.t = t; f.checkEscalation() })
	t.Run("morning", func(t *testing.T) { f.t = t; f.checkLark() })
	t.Run("calendar", func(t *testing.T) { f.t = t; f.checkMeeting() })
}

func (f investigationFixture) private(kind string) *Job {
	f.t.Helper()
	j, err := f.store.NextPrivate(f.ctx)
	if err != nil || j == nil || j.private == nil {
		f.t.Fatalf("cannot claim %s: %v", kind, err)
	}
	if j.private.kind != kind {
		f.t.Fatalf("claimed %s, want %s", j.private.kind, kind)
	}
	return j
}

func (f investigationFixture) assertJob(id, state string) {
	f.t.Helper()
	var got string
	if err := f.store.db.QueryRow(f.ctx, "SELECT state FROM agent_jobs WHERE id=$1", id).Scan(&got); err != nil || got != state {
		f.t.Fatalf("agent job got %s, want %s: %v", got, state, err)
	}
}

func (f investigationFixture) recall(r turn.Request, q turn.MemoryQuery, status string) []turn.MemoryItem {
	f.t.Helper()
	if r.Recall == nil {
		f.t.Fatalf("role %s missing memory", r.Role)
	}
	page, err := r.Recall(q)
	if err != nil || page.Status != status {
		f.t.Fatalf("%s status %q wanted %s: %v", r.Role, page.Status, status, err)
	}
	return page.Items
}

func (f investigationFixture) remember(topic, text string) *MemorySnapshot {
	f.t.Helper()
	if _, err := f.store.Send(f.ctx, Command{CommandID: newID(), TopicID: topic, Body: text}, ""); err != nil {
		f.t.Fatal(err)
	}
	if topic == "" {
		topic = f.chat
	}
	m, err := readMemory(f.ctx, f.store.db, topic)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f investigationFixture) topic(title string) WorkTopic {
	f.t.Helper()
	j := f.send("", "Start "+title)
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "none", Title: title}}
	f.complete(j, "Opened.")
	for _, p := range f.snapshot().Topics {
		if p.Title == title {
			return p
		}
	}
	f.t.Fatal("new topic unavailable")
	return WorkTopic{}
}

func (f investigationFixture) perform(j *Job, role turn.Role, run func(turn.Request, <-chan turn.Update) turn.Answer) {
	f.t.Helper()
	called := false
	f.store.Process(f.ctx, j, func(_ context.Context, r turn.Request, u <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		called = true
		if r.Role != role {
			f.t.Errorf("got role %s want %s", r.Role, role)
		}
		if j.private != nil && (!r.Private || len(r.History) != 1 || r.Tools || r.Lookup != nil || r.Interactive) {
			f.t.Error("private worker overprivileged")
		}
		return run(r, u), nil
	}, nil)
	if !called {
		f.t.Fatalf("missing %s attempt", role)
	}
}

func (f investigationFixture) checkHandoff() {
	t, s, ctx := f.t, f.store, f.ctx
	a := f.topic("Northern route")
	b := f.topic("Different route")
	const personal = "I usually prefer trains between cities."
	const detail = "Stop in Bardolino on this trip."
	g := f.remember("", "/remember "+personal)
	index := slices.IndexFunc(g.Notes, func(n Note) bool { return n.Body == personal })
	if index < 0 {
		t.Fatal("missing owner note")
	}
	hidden := g.Notes[index].Ref
	m := f.remember(a.ID, "/remember "+detail)
	if len(m.Notes) != 1 {
		t.Fatal("wrong topic notes")
	}
	ref := m.Notes[0].Ref
	j := f.send(b.ID, "Look up the other route.")
	f.perform(j, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		f.recall(r, turn.MemoryQuery{Ref: ref}, "unavailable")
		f.recall(r, turn.MemoryQuery{Scope: "topic", Query: "Bardolino"}, "empty")
		return turn.Answer{Final: "No match."}
	})
	j = f.send(a.ID, "/private answer from this message only")
	f.perform(j, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Memory != nil || r.Recall != nil || r.Tools || len(r.History) != 1 || r.Lookup != nil {
			t.Error("private turn received context")
		}
		return turn.Answer{Final: "Only this."}
	})
	j = f.send(a.ID, "Check rail connections tomorrow")
	var expired turn.Recall
	f.perform(j, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		for _, line := range r.History {
			if strings.Contains(line.Body, personal) || strings.Contains(line.Body, detail) || strings.Contains(line.Body, "Only this.") {
				t.Error("unrequested injection")
			}
		}
		expired = r.Recall
		hits := f.recall(r, turn.MemoryQuery{Scope: "topic", Query: "Bardolino"}, "ok")
		if len(hits) != 1 || hits[0].Body != detail || hits[0].Ref != ref {
			t.Fatal("search returned the wrong note")
		}
		// A listing by section shows that a note exists and no text.
		if listed := f.recall(r, turn.MemoryQuery{Scope: "topic", Category: hits[0].Category}, "ok"); len(listed) != 1 || listed[0].Body != "" {
			t.Fatal("listing returned note content")
		}
		hit := f.recall(r, turn.MemoryQuery{Ref: ref}, "ok")
		if len(hit) != 1 || hit[0].Body != detail {
			t.Fatal("read missing")
		}
		return turn.Answer{Steps: []turn.Step{{Kind: "tool", Name: "memory_search", Output: map[string]string{"status": "ok", "match 1": "topic · revision " + strconv.FormatInt(hits[0].Revision, 10) + turn.NoteMark + ref}}, {Kind: "tool", Name: "memory_read", Input: map[string]string{"ref": ref}, Output: map[string]string{"revision": strconv.FormatInt(hit[0].Revision, 10), "status": "ok"}}}, Final: "I’ll check.", Proposals: []agenttools.Proposal{{Tool: "start_worker", Goal: "Rail delays", Title: "tomorrow", Detail: "Compare timetables", Refs: []string{ref}}}}
	})
	traceID := j.id
	assertTraceNote := func(want string) {
		t.Helper()
		p, err := s.Trace(ctx, traceID)
		if err != nil || len(p.Trace.Attempts) != 1 || len(p.Trace.Attempts[0].Steps) != 2 || p.Trace.Attempts[0].Steps[1].Output["note"] != want || !strings.HasSuffix(p.Trace.Attempts[0].Steps[0].Output["match 1"], " · "+want) {
			t.Fatal("incorrect trace note visibility", err)
		}
	}
	assertTraceNote(detail)
	if page, _ := expired(turn.MemoryQuery{Ref: ref}); len(page.Items) > 0 {
		t.Fatal("expired read")
	}
	k := f.private("worker")
	if k.topic != a.ID {
		t.Fatal("wrong parent")
	}
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "tomorrow") || strings.Contains(r.History[0].Body, detail) || strings.Contains(r.History[0].Body, personal) {
			t.Error("bad handoff")
		}
		f.recall(r, turn.MemoryQuery{Scope: "topic", Query: "Stop"}, "unavailable")
		f.recall(r, turn.MemoryQuery{Ref: hidden}, "unavailable")
		f.recall(r, turn.MemoryQuery{Ref: ref}, "ok")
		return turn.Answer{Final: `{"action":"start_worker","detail":"Inspect the transfer","refs":["` + ref + `"]}`}
	})
	f.assertJob(k.id, "waiting")
	sub := f.private("worker")
	if sub.private.parent != k.id {
		t.Error("lost parent")
	}
	f.perform(sub, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if strings.Contains(r.History[0].Body, "tomorrow") {
			t.Error("subworker inherited the full parent")
		}
		return turn.Answer{Final: `{"action":"report_result","detail":"Station change"}`}
	})
	f.assertJob(k.id, "queued")
	k = f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, u <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Station change") {
			t.Fatal("lost silent return")
		}
		err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			return true, signalWorker(ctx, tx, k.id, "parent", "Do not change stations")
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case steered := <-u:
			if !steered.Note || steered.Seq != k.private.revision+1 || !strings.Contains(steered.Body, "Do not change stations") {
				t.Error("incorrect steer")
			}
			return turn.Answer{Final: `{"action":"wake_parent","detail":"Alternative route"}`, Accepted: []int64{steered.Seq}}
		case <-time.After(2 * time.Second):
			t.Fatal("missing worker steer")
			return turn.Answer{}
		}
	})
	f.assertJob(k.id, "done")
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.topic != a.ID || !strings.Contains(j.owner, "Alternative route") {
		t.Fatal("wake routed outside topic", err)
	}
	f.complete(j, "I found an alternative.")
	// A synchronous edit must make the old reference and descendants unusable.
	updated := f.remember(a.ID, "/correct "+detail+" => New stop in Verona")
	if len(updated.Notes) != 1 || updated.Notes[0].Ref == ref || updated.Notes[0].Body != "New stop in Verona" {
		t.Fatal("correction not applied")
	}
	assertTraceNote("This revision is no longer available.")
	f.assertJob(k.id, "cancelled")
	f.assertJob(sub.id, "cancelled")
	j = f.send("", "A fresh question")
	f.perform(j, turn.Pip, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		f.recall(r, turn.MemoryQuery{Scope: "global", Query: "trains between cities"}, "ok")
		f.recall(r, turn.MemoryQuery{Ref: hidden}, "ok")
		f.remember("", "/forget "+personal)
		f.recall(r, turn.MemoryQuery{Ref: hidden}, "stale")
		return turn.Answer{Final: "stale reply"}
	})
	var state string
	if err = s.db.QueryRow(ctx, "SELECT state FROM chat_entries WHERE message_id=$1", j.id).Scan(&state); err != nil || state != "queued" {
		t.Fatal("forgotten memory was accepted", state, err)
	}
	j, err = s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal(err)
	}
	f.complete(j, "Clean reply.")
}

func (f investigationFixture) checkPrivateReply() {
	t, ctx, s := f.t, f.ctx, f.store
	a := f.topic("Notebook")
	b := f.topic("Elsewhere")
	j := f.send(a.ID, "Compare the two options.")
	f.perform(j, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: "I will compare them.", Proposals: []agenttools.Proposal{{Tool: "start_worker", Detail: "Compare the options"}}}
	})
	k := f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"ask_owner","detail":"Window or aisle?"}`}
	})
	f.assertJob(k.id, "waiting")
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.topic != a.ID {
		t.Fatal("missing question", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Window or aisle?"}}
	f.complete(j, "What do you prefer?")
	var card string
	if err := s.db.QueryRow(ctx, `SELECT r.id::text FROM chat_requests r JOIN agent_callbacks c ON c.question_id=r.message_id WHERE c.job_id=$1`, k.id).Scan(&card); err != nil {
		t.Fatal(err)
	}
	// The check and its question are one item, and it is the owner's move.
	open := slices.DeleteFunc(f.snapshot().Work, func(w WorkItem) bool { return w.ID != k.id && w.ID != card })
	if len(open) != 1 || open[0].ID != k.id || open[0].Group != needsOwner || open[0].Prompt != card {
		t.Fatalf("open question listed as %+v", open)
	}
	f.do(WorkChange{Action: "answer", Target: card, Answer: "Window"}, nil)
	f.assertJob(k.id, "queued")
	k = f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Window") || !strings.Contains(r.History[0].Body, `"from":"owner"`) {
			t.Fatal("missing decision")
		}
		return turn.Answer{Final: `{"action":"report_result","detail":"synthetic quiet report"}`}
	})
	f.assertJob(k.id, "done")
	if j, err := s.claim(ctx); j != nil || err != nil {
		t.Fatal("silent report woke a second speaker", err)
	}
	for _, topic := range []string{b.ID, a.ID} {
		j = f.send(topic, "Is there a report?")
		f.perform(j, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			for _, line := range r.History {
				if strings.Contains(line.Body, "synthetic quiet report") {
					t.Error("eager report disclosure")
				}
			}
			if topic == a.ID {
				if !r.Workers || r.Lookup == nil {
					t.Fatal("no report reader")
				}
				got, err := r.Lookup(turn.SnapshotQuery{Source: "worker", Query: k.id})
				if err != nil || len(got.Entities) != 1 || got.Entities[0].State != "synthetic quiet report" {
					t.Fatal("read report", err)
				}
			} else if r.Lookup != nil {
				got, _ := r.Lookup(turn.SnapshotQuery{Source: "worker", Query: k.id})
				if len(got.Entities) > 0 {
					t.Error("worker outside this conversation")
				}
			}
			return turn.Answer{Final: "Checked."}
		})
	}
}

func (f investigationFixture) checkSpeakerSteer() {
	t, s, ctx := f.t, f.store, f.ctx
	topic := f.topic("Speaker steering")
	j := f.send(topic.ID, "Find an alternative")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "Evaluate alternatives"}}
	f.complete(j, "Looking.")
	k := f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"wake_parent","detail":"private transfer note"}`}
	})
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.callback != "wake_parent" {
		t.Fatal("missing callback", err)
	}
	owner := Command{TopicID: topic.ID, CommandID: newID(), Body: "Actually use the morning departure"}
	f.perform(j, turn.Robin, func(r turn.Request, u <-chan turn.Update) turn.Answer {
		if r.Callback != "wake_parent" || r.Interactive || r.Tools {
			t.Fatal("unexpected report permission")
		}
		if _, e := s.Send(ctx, owner, ""); e != nil {
			t.Fatal(e)
		}
		select {
		case update := <-u:
			if update.Note || update.Body != owner.Body {
				t.Fatal("not owner input")
			}
			return turn.Answer{Final: "NO_UPDATE", Accepted: []int64{update.Seq}}
		case <-time.After(2 * time.Second):
			t.Fatal("no steering")
		}
		return turn.Answer{}
	})
	retry, err := s.claim(ctx)
	if err != nil || retry == nil || retry.id != j.id {
		t.Fatal("lost owner's turn", err)
	}
	f.perform(retry, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Callback != "" || !r.Interactive || !r.Tools || r.Owner != owner.Body || !strings.Contains(r.History[len(r.History)-1].Body, "private transfer note") {
			t.Fatal("owner did not take over")
		}
		return turn.Answer{Final: "I’ll use the morning departure."}
	})
	j = f.send(topic.ID, "What next?")
	var input strings.Builder
	for _, l := range withoutWorkspace(j.history) {
		input.WriteString(l.Body)
	}
	if strings.Contains(input.String(), "private transfer note") || strings.Contains(input.String(), "NO_UPDATE") || strings.Count(input.String(), owner.Body) != 1 {
		t.Error("mixed turn history is missing or exposes a private report")
	}
	f.complete(j, "Ready.")
}

func (f investigationFixture) checkSection() {
	t := f.t
	a := f.topic("Summer trip")
	// Explicit subjects pin a section even if both notes mention hotels.
	save := func(section, detail string) *MemorySnapshot {
		j := f.send(a.ID, detail)
		j.proposals = []agenttools.Proposal{{Tool: "save_memory", Section: section, Detail: detail}}
		f.complete(j, "Saved.")
		m, err := readMemory(f.ctx, f.store.db, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := save("lodging", "A hotel near a station")
	save("travel", "Train from Paris to the hotel")
	j := f.send(a.ID, "Look into rooms.")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "Locate the lodging constraints", Section: "topic:lodging"}}
	f.complete(j, "I’ll check.")
	save("lodging", "A hotel by a lake")
	k := f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Memory == nil || len(r.Memory.Refs) > 0 || strings.Contains(r.History[0].Body, "near a station") {
			t.Fatal("worker received data in advance")
		}
		f.recall(r, turn.MemoryQuery{Scope: "global", Category: "lodging"}, "unavailable")
		f.recall(r, turn.MemoryQuery{Scope: "topic", Category: "travel"}, "unavailable")
		refs := f.recall(r, turn.MemoryQuery{Scope: "topic", Category: "lodging"}, "ok")
		if len(refs) != 1 || refs[0].Ref != m.Notes[0].Ref || refs[0].Body != "" {
			t.Fatal("section should be pinned, metadata only")
		}
		f.recall(r, turn.MemoryQuery{Ref: refs[0].Ref}, "ok")
		return turn.Answer{Final: `{"action":"report_result","detail":"One location requirement"}`}
	})
	f.assertJob(k.id, "done")
	f.remember(a.ID, "/forget A hotel near a station")
	f.assertJob(k.id, "cancelled")
	// An expiry while the worker is offline is enforced on the first
	// lookup and the sweep then redacts text, propagating the change.
	current, err := readMemory(f.ctx, f.store.db, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.db.Exec(f.ctx, "UPDATE memory_records SET expires_at=now()-interval '1 day' WHERE book=$1", a.ID); err != nil {
		t.Fatal(err)
	}
	if err = f.store.expireMemory(f.ctx); err != nil {
		t.Fatal(err)
	}
	after, err := readMemory(f.ctx, f.store.db, a.ID)
	if err != nil || len(after.Notes) != 0 || after.Version != current.Version+1 {
		t.Fatal("expiry not synchronized", err)
	}
}

func (f investigationFixture) checkPrivateRecovery() {
	t, ctx, s := f.t, f.ctx, f.store
	j := f.send("", "Check the alternatives privately.")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "Evaluate a route"}}
	f.complete(j, "Checking.")
	k := f.private("worker")
	recoverFixture(t, ctx, s, k, turn.Answer{Final: `{"action":"ask_owner","detail":"Do you need a lift?"}`})
	late := NewStore(s.db, s.schedule, nil)
	late.Metrics = telemetry.New("worker", io.Discard)
	late.processPrivate(ctx, k, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{}, context.Canceled
	})
	out := httptest.NewRecorder()
	late.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	if strings.Contains(out.Body.String(), `operation="settlement",outcome="superseded"`) {
		t.Fatal("late worker counted an already recovered private job")
	}
	f.assertJob(k.id, "waiting")
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.callback != "ask_owner" || j.interactive {
		t.Fatal("missing single callback", err)
	}
	f.perform(j, turn.Pip, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Memory != nil || r.Callback != "ask_owner" || r.Lookup != nil {
			t.Fatal("private report gained access to owner's context")
		}
		return turn.Answer{Final: "Please let me know.", Proposals: []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Do you need a lift?"}}}
	})
	if _, err = s.db.Exec(ctx, "UPDATE agent_jobs SET expires_at=now()-interval '1 second' WHERE id=$1", k.id); err != nil {
		t.Fatal(err)
	}
	if next, err := s.NextPrivate(ctx); err != nil || next != nil {
		t.Fatal("expired job ran again", err)
	}
	f.assertJob(k.id, "cancelled")
	var purged bool
	if err = s.db.QueryRow(ctx, `SELECT c.body='' AND r.state='cancelled' FROM agent_callbacks c JOIN chat_requests r ON r.message_id=c.question_id WHERE c.job_id=$1`, k.id).Scan(&purged); err != nil || !purged {
		t.Fatal("worker expired without retiring pending question", err)
	}
}

// A promised check that ends without a result is reported once, and only a
// failure the provider confirmed gives a callback a second turn.
func (f investigationFixture) checkWorkerFailure() {
	t, s, ctx := f.t, f.store, f.ctx
	refused := errors.Join(turn.ErrFailed, turn.ErrProvider)
	run := func(j *Job, final string, failure error) {
		s.Process(ctx, j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{Final: final}, failure
		}, nil)
	}
	exec := func(query, id string) {
		t.Helper()
		if _, err := s.db.Exec(ctx, query, id); err != nil {
			t.Fatal(err)
		}
	}
	start := func(topic WorkTopic, goal string) *Job {
		t.Helper()
		j := f.send(topic.ID, "Check "+goal)
		j.proposals = []agenttools.Proposal{{Tool: "start_worker", Goal: goal, Detail: "Compare " + goal}}
		f.complete(j, "I’ll check.")
		return f.private("worker")
	}
	idle := func() {
		t.Helper()
		if j, err := s.claim(ctx); err != nil || j != nil {
			t.Fatal("unexpected turn", err)
		}
	}
	// next claims the one callback that waits, past its short pause.
	next := func(topic WorkTopic, action string) *Job {
		t.Helper()
		exec("UPDATE chat_entries SET admit_after=now() WHERE conversation=$1 AND admit_after IS NOT NULL", topic.ID)
		j, err := s.claim(ctx)
		if err != nil || j == nil || j.topic != topic.ID || j.callback != action {
			t.Fatalf("missing %s callback: %v", action, err)
		}
		return j
	}
	listed := func(id string) *WorkItem {
		for _, w := range f.snapshot().Work {
			if w.ID == id {
				return &w
			}
		}
		return nil
	}
	failed := func(k *Job) *WorkItem {
		t.Helper()
		f.assertJob(k.id, "failed")
		w := listed(k.id)
		if w == nil || w.Group != needsOwner || w.Phase != "failed" || w.Actions.Done == nil {
			t.Fatalf("failed check missing from the owner's list: %+v", w)
		}
		return w
	}

	// An outage ends several checks. One turn covers them, and one retry.
	a := f.topic("Outage")
	fares, rooms, trains := start(a, "fares"), start(a, "rooms"), start(a, "trains")
	dropped := start(a, "ferries")
	f.do(WorkChange{Action: "stop_worker", Target: dropped.id, Rev: dropped.private.revision}, nil)
	run(dropped, "", refused)
	run(fares, "", refused)
	run(rooms, "not a report", nil)
	exec("UPDATE agent_jobs SET claimed_at=now()-interval '4 minutes' WHERE id=$1", trains.id)
	if j, err := s.NextPrivate(ctx); err != nil || j != nil {
		t.Fatal("expired check ran again", err)
	}
	for range 2 {
		run(next(a, "wake_parent"), "", refused)
	}
	idle()
	for _, k := range []*Job{fares, rooms, trains} {
		failed(k)
	}
	if listed(dropped.id) != nil {
		t.Fatal("reported a cancelled check")
	}
	// The next failure still gets its own turn, and an owner can close it.
	buses := start(a, "buses")
	run(buses, "", context.DeadlineExceeded)
	f.perform(next(a, "wake_parent"), turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		body := r.History[len(r.History)-1].Body
		if !strings.Contains(body, "could not be completed") || !strings.Contains(body, "buses") || strings.Contains(body, "ferries") {
			t.Error("wrong failure notice", body)
		}
		return turn.Answer{Final: "I couldn’t check the buses."}
	})
	idle()
	w := failed(buses)
	f.do(WorkChange{Action: w.Actions.Done.Action, Target: w.Actions.Done.Target, Rev: w.Actions.Done.Rev}, nil)
	if listed(buses.id) != nil {
		t.Fatal("closed check is still listed")
	}

	// A child answers to its parent alone.
	b := f.topic("Findings")
	parent := start(b, "museums")
	run(parent, `{"action":"start_worker","detail":"Read the opening hours"}`, nil)
	run(f.private("worker"), "", refused)
	idle()
	f.assertJob(parent.id, "queued")
	// The worker stops between a confirmed failure and its retry.
	run(f.private("worker"), `{"action":"wake_parent","detail":"Closed on Monday"}`, nil)
	j := next(b, "wake_parent")
	if _, err := s.track(j, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{}, refused
	})(ctx, turn.Request{History: j.history}, nil, nil); err == nil {
		t.Fatal("lost failure")
	}
	recover, err := NewStore(s.db, s.schedule, nil).Recovery(ctx, func(context.Context, string, bool) (turn.Answer, bool, error) {
		return turn.Answer{}, true, refused
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := recover(); err != nil {
		t.Fatal(err)
	}
	// The owner writes before the retry. Their message is never replayed for it.
	if _, err := s.Send(ctx, Command{TopicID: b.ID, CommandID: newID(), Body: "And on Sunday?"}, ""); err != nil {
		t.Fatal(err)
	}
	run(next(b, "wake_parent"), "", refused)
	if j, err = s.claim(ctx); err != nil || j == nil || j.owner != "And on Sunday?" || j.callback != "" {
		t.Fatal("lost the owner's message", err)
	}
	f.complete(j, "Open.")
	idle()

	// A question that never reached the owner cannot wait for an answer.
	c := f.topic("Questions")
	for _, end := range []string{"refused", "timeout", "expired"} {
		k := start(c, "seats")
		run(k, `{"action":"ask_owner","detail":"Window or aisle?"}`, nil)
		j := next(c, "ask_owner")
		switch end {
		case "refused":
			run(j, "", refused)
			f.assertJob(k.id, "waiting")
			run(next(c, "ask_owner"), "", refused)
		case "timeout":
			run(j, "", errors.Join(turn.ErrFailed, context.DeadlineExceeded))
		case "expired":
			exec("UPDATE chat_entries SET claimed_at=now()-interval '4 minutes' WHERE message_id=$1", j.id)
			idle()
		}
		failed(k)
		run(next(c, "wake_parent"), "I couldn’t check the seats.", nil)
		idle()
	}
}

func (f investigationFixture) checkReflection() {
	topic := f.topic("A finished trip")
	const fact = "I prefer quiet hotels."
	m := f.remember(topic.ID, "/remember "+fact)
	f.do(WorkChange{Action: "archive", Target: topic.ID, Rev: topic.Rev}, nil)
	owl := f.private("reflection")
	f.perform(owl, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if strings.Contains(r.History[0].Body, fact) {
			f.t.Fatal("unrequested topic note")
		}
		ref := m.Notes[0].Ref
		f.recall(r, turn.MemoryQuery{Ref: ref}, "ok")
		return turn.Answer{Final: `{"candidates":[{"fact":"` + fact + `","category":"lodging","sources":["` + ref + `"]},{"fact":"I prefer trains.","category":"travel","sources":["` + ref + `"]}]}`}
	})
	f.assertJob(owl.id, "done")
	global, err := readMemory(f.ctx, f.store.db, f.chat)
	if err != nil {
		f.t.Fatal(err)
	}
	i := slices.IndexFunc(global.Notes, func(n Note) bool { return n.SourceTopic == topic.ID })
	if i < 0 || global.Notes[i].Body != fact || global.Notes[i].Origin == "owner" {
		f.t.Fatal("lost evidence or invented source")
	}
	if err = f.store.connectorChange(f.ctx, func(tx pgx.Tx) (bool, error) { return suspendMatches(f.ctx, tx, topic.ID, "hotels") }); err != nil {
		f.t.Fatal(err)
	}
	global, err = readMemory(f.ctx, f.store.db, f.chat)
	if err != nil || !global.Notes[i].Disputed {
		f.t.Fatal("ambiguous edit left a promoted preference active", err)
	}
	m, err = readMemory(f.ctx, f.store.db, topic.ID)
	if err != nil || !m.Notes[0].Disputed {
		f.t.Fatal("source not held", err)
	}
	raw, _ := json.Marshal(MemoryChange{ChatID: f.chat, TopicID: topic.ID, Action: "forget", ID: m.Notes[0].ID, Version: m.Version})
	if _, err = f.store.ChangeMemory(f.ctx, raw); err != nil {
		f.t.Fatal(err)
	}
	global, err = readMemory(f.ctx, f.store.db, f.chat)
	if err != nil || slices.ContainsFunc(global.Notes, func(n Note) bool { return n.SourceTopic == topic.ID }) {
		f.t.Fatal("derived fact survived erasure", err)
	}
}

func (f investigationFixture) checkIdle() {
	t, s, ctx := f.t, f.store, f.ctx
	a := f.topic("Rail weekend")
	first := f.send(a.ID, "I prefer flexible tickets.")
	f.complete(first, "Thanks.")
	second := f.send(a.ID, "I choose refundable fares.")
	f.complete(second, "Noted.")
	j := f.send(a.ID, "Après 16h je me concentre mal.")
	f.complete(j, "Thanks.")
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "UPDATE attention_settings SET learn=true"); e != nil {
			return e
		}
		_, e := queueDream(ctx, tx, a.ID, time.Now().Add(49*time.Hour), topicReview)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	k := f.private("reflection")
	if k.topic != a.ID {
		t.Fatal("idle reflection chose a different conversation")
	}
	f.perform(k, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Après 16h") || r.Memory != nil || r.MCP {
			t.Fatal("topic review source or tool scope")
		}
		return turn.Answer{Final: `{"candidates":[{"sources":["` + j.id + `"],"category":"work","fact":"Prefer focus work before 16:00.","quote":"Après 16h je me concentre mal."},{"sources":["` + j.id + `"],"category":"work","fact":"Invented preference","quote":"Always work evenings."},{"sources":["` + first.id + `","` + second.id + `"],"category":"decisions","fact":"I prefer flexibility over prepaid tickets."}]}`}
	})
	m, err := readMemory(ctx, s.db, a.ID)
	if err != nil || len(m.Notes) != 2 || !slices.ContainsFunc(m.Notes, func(n Note) bool {
		return n.Origin == "suggestion" && n.Disputed && n.Body == "Prefer focus work before 16:00."
	}) ||
		!slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Category == "decisions" && n.Disputed && len(n.Examples) == 2 }) {
		t.Fatal("missing tentative topic evidence", err)
	}
	global, err := readMemory(ctx, s.db, f.chat)
	if err != nil || slices.ContainsFunc(global.Notes, func(n Note) bool { return n.SourceTopic == a.ID }) {
		t.Fatal("promoted before completion", err)
	}
	f.do(WorkChange{Action: "archive", Target: a.ID, Rev: a.Rev}, nil)
	k = f.private("reflection")
	f.perform(k, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer { return turn.Answer{Final: `{"candidates":[]}`} })
	f.assertJob(k.id, "done")
	if _, e := s.db.Exec(ctx, "UPDATE attention_settings SET learn=false"); e != nil {
		t.Fatal(e)
	}
}

func (f investigationFixture) checkWorkerRoute() {
	t, ctx, s := f.t, f.ctx, f.store
	topic := f.topic("Zürich release")
	j := f.send(topic.ID, "Check the release before my lunch.")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "private dependency check", Goal: "Release schedule"}}
	f.complete(j, "I’ll check.")
	k := f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"sleep_until","at":"` + time.Now().UTC().Add(time.Hour).Format(time.RFC3339) + `","detail":"Await launch date"}`}
	})
	a := connector.Account{ID: "notion", User: "private-release", Resources: []connector.Resource{{ID: "milestone", State: "The Zurich release moved to Monday", Version: "m1"}}}
	f.publish(a)
	f.ingest(a, a.Resources[0])
	evt := f.take(turn.Route)
	f.perform(evt, turn.Wren, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		input := r.History[0].Body
		if !strings.Contains(input, k.id) || !strings.Contains(input, "Release schedule") || strings.Contains(input, "private dependency") {
			t.Fatal("incorrect worker exposure")
		}
		if r.Tools || r.Lookup != nil || !slices.Equal(r.Memory.Categories, []string{"delivery"}) {
			t.Fatal("Wren tool scope")
		}
		return answerFor(t, evt.id, decision{Decision: "forward", Summary: "Moved to Monday", Topic: topic.ID, Worker: k.id})
	})
	f.assertState(evt.id, "silent", "worker_updated")
	if j, err := s.claim(ctx); err != nil || j != nil {
		t.Fatal("Wren woke conversation", err)
	}
	k = f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Moved to Monday") {
			t.Fatal("missing event signal")
		}
		return turn.Answer{Final: `{"action":"wait_for_change","detail":"Revised to Monday","missing":"Release time","resumeOn":"Time confirmed"}`}
	})
	f.assertJob(k.id, "waiting")
	if next, err := s.NextPrivate(ctx); err != nil || next != nil {
		t.Fatal("parked job polled", err)
	}
	j = f.send(topic.ID, "Confirmed for 10am.")
	j.proposals = []agenttools.Proposal{{Tool: "message_worker", Target: k.id, Detail: "Confirmed for 10am."}}
	f.complete(j, "Noted.")
	k = f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		for _, want := range []string{"Time confirmed", "Release time", "Revised to Monday", "Confirmed for 10am."} {
			if !strings.Contains(r.History[0].Body, want) {
				t.Fatal("missing checkpoint", want)
			}
		}
		return turn.Answer{Final: `{"action":"report_result","detail":"Monday at 10am"}`}
	})
	f.assertJob(k.id, "done")
}

func (f investigationFixture) checkEscalation() {
	t := f.t
	a := connector.Account{ID: "notion", User: "private-release", Resources: []connector.Resource{
		{ID: "shipment", State: "Check the latest dispatch", Version: "v2"},
		{ID: "milestone", State: "Two contradictory release dates after a third revision", Version: "v2"},
		{ID: "calendar", State: "Revised dates are pending", Version: "v2"},
	}}
	f.publish(a)
	f.ingest(a, a.Resources[0])
	f.ingest(a, a.Resources[1])
	batch := f.batch(turn.Route, 2)
	f.perform(batch, turn.Wren, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Difficult {
			t.Fatal("Wren escalated its own work")
		}
		f.recall(r, turn.MemoryQuery{Scope: "global", Category: "travel"}, "unavailable")
		var out []decision
		for _, item := range batch.events {
			d := decision{ID: item.ID, Decision: "investigate"}
			if item.Resource == "milestone" {
				d.Challenge = "conflicting_records"
			}
			out = append(out, d)
		}
		data, _ := json.Marshal(map[string][]decision{"decisions": out})
		return turn.Answer{Final: string(data)}
	})
	for range 2 {
		j := f.take(turn.Investigate)
		f.perform(j, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if r.Difficult != (j.events[0].Resource == "milestone") {
				t.Fatal("cross-batch escalation")
			}
			return answerFor(t, j.id, decision{Decision: "silent"})
		})
		f.assertState(j.id, "silent", "no_update")
	}
}

func (f investigationFixture) checkLark() {
	t, s, ctx := f.t, f.store, f.ctx
	now := time.Now().UTC()
	due := s.schedule.nextMorning(now.AddDate(0, 0, 6))
	// No wall-clock fixture leak from other morning checks.
	if _, err := s.db.Exec(ctx, "UPDATE chat_automation SET last_brief=NULL"); err != nil {
		t.Fatal(err)
	}
	topic := f.topic("Brief topic")
	f.do(WorkChange{Action: "create_task", Target: topic.ID, Title: "Review the timetable"}, nil)
	prepare := func(due time.Time) {
		t.Helper()
		for range 2 {
			if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return prepareMorning(ctx, tx, due) }); err != nil {
				t.Fatal(err)
			}
		}
		j := f.private("morning")
		f.perform(j, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if !strings.Contains(r.History[0].Body, `"id":"S1"`) || !slices.Equal(r.Memory.Categories, []string{"agenda", "delivery"}) {
				t.Error("brief sources or memory scope")
			}
			var sources []briefSource
			if err := json.Unmarshal(j.private.inputs, &sources); err != nil {
				t.Fatal(err)
			}
			for _, v := range sources {
				if v.Kind == "ready_task" && strings.Contains(v.Label, "Review the timetable") {
					return turn.Answer{Final: `{"summary":"Read the timetable first.","starter":"Compare the arrival and departure times before choosing a route.","sources":["` + v.ID + `"]}`}
				}
			}
			t.Fatal("missing ready task in morning inputs")
			return turn.Answer{}
		})
		f.assertJob(j.id, "ready")
	}
	for pass := range 2 {
		before := f.history(f.chat)
		prepare(due)
		if after := f.history(f.chat); after[len(after)-1].ID != before[len(before)-1].ID {
			t.Fatal("early morning publication")
		}
		if pass == 1 {
			f.do(WorkChange{Action: "create_task", Target: topic.ID, Title: "Resolve a new priority"}, nil)
		}
		for range 2 {
			if err := s.morningBrief(ctx, due); err != nil {
				t.Fatal(err)
			}
		}
		rows := f.history(f.chat)
		if rows[len(rows)-2].ID != before[len(before)-1].ID || strings.Contains(rows[len(rows)-1].Body, "Compare the arrival") != (pass == 0) {
			t.Fatalf("brief %d lost, stale or repeated, last=%s", pass, rows[len(rows)-1].ID)
		}
		due = due.AddDate(0, 0, 1)
	}
}

func TestMeetingIdentity(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	m := connector.Meeting{Guests: 2, Event: fingerprint("invite"), Audience: fingerprint("group")}
	slot := func(id string, at time.Time) meetingPlan {
		meta := m
		plans := meetings("account", []connector.Resource{{ID: "calendar:" + id, Meeting: &meta, Version: "A", State: at.Format(time.RFC3339) + " – " + at.Add(time.Hour).Format(time.RFC3339) + " busy · Weekly operations"}}, now)
		if len(plans) != 1 {
			t.Fatal("missing meeting")
		}
		return plans[0]
	}
	when := now.Add(time.Hour)
	first, rekey, next := slot("original", when), slot("new-id", when), slot("next", when.AddDate(0, 0, 7))
	if first.slot != rekey.slot || first.slot == next.slot {
		t.Fatal("bad occurrence identity")
	}
	_, key := first.research()
	if _, again := next.research(); key != again {
		t.Fatal("unnecessary new work for same participants and evidence")
	}
	m.Audience = fingerprint("same size different group")
	if _, again := slot("next", when.AddDate(0, 0, 7)).research(); key == again {
		t.Fatal("reused private preparation after participant change")
	}
}

func (f investigationFixture) checkMeeting() {
	t, s, ctx := f.t, f.store, f.ctx
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(59 * time.Minute)
	cal := func(at time.Time, ver string) connector.Resource {
		return connector.Resource{ID: "calendar:rail", State: at.Format(time.RFC3339) + " – " + at.Add(time.Hour).Format(time.RFC3339) + " busy · Railway timetable", Version: ver, Meeting: &connector.Meeting{Guests: 2, Join: "https://meet.google.com/abc-defg-hij"}}
	}
	a := connector.Account{ID: "google", User: "planner@example.org", Resources: []connector.Resource{cal(start, "v1"), {ID: "mail:rail", State: "station@example.org · Railway timetable changes", Version: "v1"}}}
	f.publish(a)
	plan := func(at time.Time) {
		t.Helper()
		if err := s.planMeetings(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	plan(now)
	plan(now)
	kite := f.private("preparation")
	f.perform(kite, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if strings.Contains(r.History[0].Body, "@") || strings.Contains(r.History[0].Body, "meet.google") || !r.Preparation {
			t.Error("unnecessary meeting data")
		}
		return turn.Answer{Final: `{"summary":"Check rail changes.","sources":["event"]}`}
	})
	f.assertJob(kite.id, "ready")
	plan(start.Add(-25 * time.Minute))
	lark := f.private("meeting")
	f.perform(lark, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Check rail changes") {
			t.Error("missed preparation")
		}
		return turn.Answer{Final: `{"summary":"Stale brief","sources":["event"]}`}
	})
	f.assertJob(lark.id, "ready")
	start = start.Add(10 * time.Minute)
	a.Resources[0] = cal(start, "v2")
	f.publish(a)
	plan(start.Add(-19 * time.Minute))
	f.assertJob(lark.id, "cancelled")
	lark = f.private("meeting")
	f.perform(lark, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"summary":"Take your notes.","sources":["event"]}`}
	})
	at := start.Add(-10 * time.Minute).In(s.schedule.zone)
	window := at.Hour()*60 + at.Minute()
	policy := s.schedule
	s.schedule.start, s.schedule.end = window, (window+5)%1440
	plan(at)
	s.schedule = policy
	var early bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM meeting_notices WHERE resource='calendar:rail')`).Scan(&early); err != nil || early {
		t.Fatal("meeting notified during quiet hours", err)
	}
	plan(start.Add(-9 * time.Minute))
	plan(start.Add(-8 * time.Minute))
	var messages []string
	if err := s.db.QueryRow(ctx, "SELECT array_agg(m.body) FROM messages m JOIN meeting_notices n ON n.message_id=m.id WHERE resource='calendar:rail'").Scan(&messages); err != nil || len(messages) != 1 || !strings.Contains(messages[0], "Take your notes.") || !strings.Contains(messages[0], "https://meet.google.com") {
		t.Fatal("meeting brief", len(messages), err)
	}
	hasJoin := func() bool {
		return slices.ContainsFunc(f.snapshot().Highlights, func(h Highlight) bool { return h.Kind == "meeting" && h.Join == "https://meet.google.com/abc-defg-hij" })
	}
	if !hasJoin() {
		t.Fatal("current meeting lost join action")
	}
	a.Resources = nil
	f.publish(a)
	plan(now)
	if hasJoin() {
		t.Fatal("cancelled meeting still offers join action")
	}
	if j, err := s.NextPrivate(ctx); j != nil || err != nil {
		t.Fatal("repeated meeting job", err)
	}
	// Disabling investigations must not use even a previously eligible
	// mailbox snippet. A cancellation between ticks must stop admission.
	a.Resources = []connector.Resource{cal(now.Add(25*time.Minute), "v3"), {ID: "mail:new", State: "Railway timetable changes", Version: "v2"}}
	f.publish(a)
	s.triage.Investigations = "off"
	plan(now)
	if j, err := s.NextPrivate(ctx); err != nil || j != nil {
		t.Fatal("off started meeting research", err)
	}
	s.triage.Investigations = "sources"
	plan(now)
	a.Resources = nil
	f.publish(a)
	for range 2 {
		if j, err := s.NextPrivate(ctx); err != nil || j != nil {
			t.Fatal("cancelled invitation sent to inference", err)
		}
	}
}

func (f investigationFixture) checkScheduledReturn() {
	t, s, ctx := f.t, f.store, f.ctx
	j := f.send("", "Check tomorrow's transfer and let me know before lunch.")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "Check transfer", At: "1h"}}
	f.complete(j, "Scheduled.")
	idle := func() {
		t.Helper()
		if j, err := s.NextPrivate(ctx); err != nil || j != nil {
			t.Fatal("unexpected worker", err)
		}
	}
	idle()
	due := func(state string) {
		t.Helper()
		tag, err := s.db.Exec(ctx, "UPDATE agent_jobs SET ready_at=now() WHERE origin_id IN(SELECT id FROM messages WHERE reply_to=$1) AND state=$2", j.id, state)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal("schedule", err)
		}
	}
	due("queued")
	k := f.private("worker")
	f.perform(k, turn.Kite, func(turn.Request, <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"wake_parent","detail":"Transfer needs review","at":"1h"}`}
	})
	f.assertJob(k.id, "ready")
	idle()
	if cb, e := s.claim(ctx); e != nil || cb != nil {
		t.Fatal("early callback", e)
	}
	due("ready")
	idle()
	idle()
	cb, e := s.claim(ctx)
	if e != nil || cb == nil || cb.callback != "wake_parent" || cb.topic != j.topic {
		t.Fatal("missing parent", e)
	}
	f.complete(cb, "NO_UPDATE")
	if again, e := s.claim(ctx); e != nil || again != nil {
		t.Fatal("duplicate callback", e)
	}
	recheck := f.send("", "Check back in an hour.")
	recheck.proposals = []agenttools.Proposal{{Tool: "message_worker", Target: k.id, Detail: "Recheck the transfer", At: "1h"}}
	f.complete(recheck, "Scheduled.")
	idle()
	early := f.send("", "The transfer was confirmed early.")
	early.proposals = []agenttools.Proposal{{Tool: "message_worker", Target: k.id, Detail: "Confirmed early"}}
	f.complete(early, "Updated.")
	k = f.private("worker")
	f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Confirmed early") {
			t.Fatal("lost early evidence")
		}
		return turn.Answer{Final: `{"action":"wake_parent","detail":"No further transfer check","at":"1h"}`}
	})
	cancel := f.send("", "Cancel the check.")
	cancel.proposals = []agenttools.Proposal{{Tool: "cancel_worker", Target: k.id}}
	f.complete(cancel, "Stopped.")
	f.assertJob(k.id, "cancelled")
	idle()
}

func (f investigationFixture) checkReviewGroup() {
	t, s, ctx := f.t, f.store, f.ctx
	trip := f.topic("Japan test project")
	route := func(request string) *Job {
		t.Helper()
		j := f.send("", "Unrelated aside. "+request)
		j.proposals = []agenttools.Proposal{{Tool: "route_topic", Target: trip.ID, Detail: request}}
		f.complete(j, "Continuing in the topic.")
		if err := s.finish(ctx, j, "Replay"); err == nil {
			t.Fatal("duplicate handoff")
		}
		child, err := s.claim(ctx)
		if err != nil || child == nil || child.topic != trip.ID || child.owner != request || !child.interactive {
			t.Fatal("wrong handoff", err)
		}
		main, topic := f.history(f.chat), f.history(trip.ID)
		source, dest := main[len(main)-1], topic[len(topic)-1]
		if dest.ID != child.id || source.Destinations[trip.ID] != (MessageAnchor{ID: dest.ID, Seq: dest.Seq, Request: true}) ||
			dest.ForwardedFrom == nil || *dest.ForwardedFrom != (MessageAnchor{ID: source.ID, Seq: source.Seq}) {
			t.Fatal("handoff lost its exact message pair")
		}
		for _, line := range child.history {
			if strings.Contains(line.Body, "Unrelated aside") {
				t.Fatal("copied unrelated text")
			}
		}
		return child
	}
	q := f.send("", "Prepare a packing list for the trip.")
	q.proposals = []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Which trip?"}}
	f.complete(q, "Which trip?")
	var card string
	if err := s.db.QueryRow(ctx, "SELECT r.id::text FROM chat_requests r JOIN messages m ON m.id=r.message_id WHERE m.reply_to=$1", q.id).Scan(&card); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "answer", Target: card, Answer: "The Japan one"}, nil)
	choice, err := s.claim(ctx)
	if err != nil || choice == nil {
		t.Fatal(err)
	}
	choice.proposals = []agenttools.Proposal{{Tool: "route_topic", Target: trip.ID}}
	f.complete(choice, "Continuing there.")
	chosen, err := s.claim(ctx)
	if err != nil || chosen == nil || chosen.topic != trip.ID || chosen.owner != q.owner {
		t.Fatal("routed the answer instead of the request", err)
	}
	f.complete(chosen, "Packing list.")
	j := route("Create a living travel plan.")
	j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Japan plan", Detail: "Kyoto, then Tokyo."}}
	f.complete(j, "Saved.")
	var doc Document
	for _, d := range f.snapshot().Documents {
		if d.Topic == trip.ID && d.Title == "Japan plan" {
			doc = d
		}
	}
	if doc.ID == "" || !doc.Following {
		t.Fatal("document not in project")
	}
	j = route("Actually replace Tokyo with Osaka.")
	j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: doc.Title, Target: doc.ID, Detail: "Kyoto, then Osaka."}}
	f.complete(j, "Updated.")
	page, err := s.DocumentAt(ctx, doc.ID, 0)
	if err != nil || page.Document.Rev != 2 || page.Document.Topic != trip.ID {
		t.Fatal("lost revision", err)
	}
	j = route("Three independent reviews. Report together in five minutes.")
	j.proposals = []agenttools.Proposal{{Tool: "review_together", Detail: "Kyoto and Osaka. Only report a meaningful decision.", Parts: []string{"Route", "Budget", "Risks"}, At: "5m"}}
	f.complete(j, "Reviewing.")
	messages := f.history(trip.ID)
	origin := messages[len(messages)-1].ID
	checkProgress := func(finished int, state string) {
		t.Helper()
		for _, group := range f.snapshot().Investigations {
			if group.Message != origin {
				continue
			}
			if group.Topic != trip.ID || state == "" || group.Total != 3 || group.Finished != finished || group.Missing != 0 || group.State != state || group.ReturnAt.IsZero() {
				t.Fatal("wrong group progress", group)
			}
			return
		}
		if state != "" {
			t.Fatal("missing group progress", state)
		}
	}
	checkProgress(0, "collecting")
	partsPage, e := s.ReviewParts(ctx, origin)
	if e != nil || len(partsPage.ReviewParts) != 3 || partsPage.ReviewParts[0].Name != "Route" {
		t.Fatal("review details", e)
	}
	one := partsPage.ReviewParts[0]
	f.do(WorkChange{Action: "steer_review_part", Target: one.ID, Rev: one.Rev, Answer: "Check station transfers"}, nil)
	f.do(WorkChange{Action: "cancel_review_part", Target: one.ID, Rev: one.Rev}, ErrWorkChanged)
	last := partsPage.ReviewParts[2]
	f.do(WorkChange{Action: "prioritize_review_part", Target: last.ID, Rev: last.Rev}, nil)
	parts := []*Job{f.private("worker"), f.private("worker"), f.private("worker")}
	if parts[0].id != last.ID {
		t.Fatal("priority lost at claim")
	}
	f.do(WorkChange{Action: "reset_review_priority", Target: last.ID, Rev: last.Rev + 1}, ErrWorkChanged)
	parent := parts[0].private.parent
	if parent == "" {
		t.Fatal("no shared parent")
	}
	idle := func() {
		t.Helper()
		if x, e := s.NextPrivate(ctx); x != nil || e != nil {
			t.Fatal("unexpected extra worker", e)
		}
		if x, e := s.claim(ctx); x != nil || e != nil {
			t.Fatal("early or duplicate reply", e)
		}
	}
	for i, k := range parts {
		if k.private.parent != parent {
			t.Fatal("different parent")
		}
		f.perform(k, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if !strings.Contains(r.History[0].Body, "Kyoto and Osaka") {
				t.Fatal("missing shared facts")
			}
			return turn.Answer{Final: `{"action":"report_result","detail":"finding ` + string(rune('A'+i)) + `"}`}
		})
		idle()
		checkProgress(i+1, "collecting")
	}
	if _, err := s.db.Exec(ctx, "UPDATE agent_jobs SET ready_at=now() WHERE id=$1", parent); err != nil {
		t.Fatal(err)
	}
	if x, e := s.NextPrivate(ctx); x != nil || e != nil {
		t.Fatal(e)
	}
	cb, err := s.claim(ctx)
	if err != nil || cb == nil || cb.callback != "wake_parent" || cb.topic != trip.ID {
		t.Fatal("missing return", err)
	}
	checkProgress(3, "running")
	for _, want := range []string{"finding A", "finding B", "finding C"} {
		if !strings.Contains(cb.owner, want) {
			t.Fatal("missing review", want)
		}
	}
	f.complete(cb, "NO_UPDATE")
	idle()
	checkProgress(3, "completed")
	details, err := s.ReviewParts(ctx, origin)
	if err != nil || len(details.ReviewParts) != 3 || details.ReviewParts[0].Editable || details.ReviewParts[0].Finding == "" {
		t.Fatal("completed review", err)
	}
	j = route("Double-check duration and cost")
	j.proposals = []agenttools.Proposal{{Tool: "review_together", Detail: "Check two alternatives for Kyoto", Parts: []string{"Time", "Cost"}}}
	f.complete(j, "Checking now")
	msgs := f.history(trip.ID)
	page2, e := s.ReviewParts(ctx, msgs[len(msgs)-1].ID)
	if e != nil || len(page2.ReviewParts) != 2 {
		t.Fatal("second group", e)
	}
	stop := page2.ReviewParts[1]
	f.do(WorkChange{Action: "cancel_review_part", Target: stop.ID, Rev: stop.Rev}, nil)
	first := f.private("worker")
	f.perform(first, turn.Kite, func(turn.Request, <-chan turn.Update) turn.Answer { return turn.Answer{Final: "malformed"} })
	retry := f.private("worker")
	if retry.id != first.id {
		t.Fatal("wrong repair")
	}
	f.perform(retry, turn.Kite, func(turn.Request, <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"report_result","detail":"Five nights"}`}
	})
	if x, e := s.NextPrivate(ctx); x != nil || e != nil {
		t.Fatal("unexpected review", e)
	}
	next, e := s.claim(ctx)
	if e != nil || next == nil || !strings.Contains(next.owner, "Five nights") || !strings.Contains(next.owner, "No verified result") {
		t.Fatal("immediate partial return", e)
	}
	f.complete(next, "Five nights, cost unverified.")
	j = f.send(trip.ID, "Try another pair")
	j.proposals = []agenttools.Proposal{{Tool: "review_together", Detail: "Compare two routes", Parts: []string{"Rail", "Air"}, At: "5m"}}
	f.complete(j, "Comparing.")
	rows := f.history(trip.ID)
	group := rows[len(rows)-1].ID
	details2, err := s.ReviewParts(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "steer_reviews", Target: group, Rev: 1, Answer: "Include baggage."}, nil)
	f.do(WorkChange{Action: "cancel_reviews", Target: group, Rev: 1}, ErrWorkChanged)
	part := details2.ReviewParts[0]
	if _, err := s.db.Exec(ctx, "UPDATE agent_jobs SET state='failed' WHERE id=$1", part.ID); err != nil {
		t.Fatal(err)
	}
	retryPart := WorkChange{CommandID: newID(), Action: "retry_review_part", Target: part.ID, Rev: part.Rev + 1}
	f.do(retryPart, nil)
	f.do(retryPart, nil)
	retryPart.CommandID = newID()
	f.do(retryPart, ErrWorkChanged)
	f.do(WorkChange{Action: "cancel_reviews", Target: group, Rev: 3}, nil)
}

func (f investigationFixture) checkQuestionOrder() {
	t, s, ctx := f.t, f.store, f.ctx
	topic := f.topic("Transfer question")
	j := f.send(topic.ID, "Review the tickets")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "Check seats"}}
	f.complete(j, "Checking.")
	k := f.private("worker")
	other := f.send(topic.ID, "What time is check in?")
	f.perform(k, turn.Kite, func(turn.Request, <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"ask_owner","detail":"Window or aisle?"}`}
	})
	f.perform(other, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: "Check in at noon."}
	})
	q, err := s.claim(ctx)
	if err != nil || q == nil || q.callback != "ask_owner" {
		t.Fatal("an unrelated reply consumed the worker's question", err)
	}
	if _, err := s.Send(ctx, Command{TopicID: topic.ID, CommandID: newID(), Body: "Check the hotel too"}, ""); err != nil {
		t.Fatal(err)
	}
	f.perform(q, turn.Robin, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Callback != "ask_owner" {
			t.Error("owner follow-up took over the worker question")
		}
		return turn.Answer{Final: "Which seat?", Proposals: []agenttools.Proposal{{Tool: "ask_feedback", Detail: "Window or aisle?"}}}
	})
	var card string
	if err := s.db.QueryRow(ctx, "SELECT r.id::text FROM chat_requests r JOIN agent_callbacks c ON c.question_id=r.message_id WHERE c.job_id=$1", k.id).Scan(&card); err != nil {
		t.Fatal(err)
	}
	next, err := s.claim(ctx)
	if err != nil || next == nil || next.owner != "Check the hotel too" {
		t.Fatal("lost later owner input", err)
	}
	f.complete(next, "On it.")
	f.do(WorkChange{Action: "answer", Target: card, Answer: "Window"}, nil)
	f.assertJob(k.id, "queued")
	resumed := f.private("worker")
	if resumed.id != k.id {
		t.Fatal("wrong continuation")
	}
	f.perform(resumed, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Window") {
			t.Fatal("missing owner decision")
		}
		return turn.Answer{Final: `{"action":"report_result","detail":"Finished"}`}
	})
}

func (f investigationFixture) checkCallbackRoute() {
	t, s, ctx := f.t, f.store, f.ctx
	trip := f.topic("Mountain trip")
	j := f.send("", "Check a separate matter")
	j.proposals = []agenttools.Proposal{{Tool: "start_worker", Detail: "Compare options"}}
	f.complete(j, "Checking.")
	f.perform(f.private("worker"), turn.Kite, func(turn.Request, <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"action":"wake_parent","detail":"Private report stays in Main Chat"}`}
	})
	const request = "Update our mountain trip itinerary"
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: request}, ""); err != nil {
		t.Fatal(err)
	}
	cb, err := s.claim(ctx)
	if err != nil || cb == nil || cb.callback != "wake_parent" {
		t.Fatal("missing callback", err)
	}
	f.perform(cb, turn.Pip, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Owner != request || !r.Interactive || !r.Tools {
			t.Fatal("owner did not take over")
		}
		return turn.Answer{Final: "Continuing there.", Proposals: []agenttools.Proposal{{Tool: "route_topic", Target: trip.ID}}}
	})
	child, err := s.claim(ctx)
	if err != nil || child == nil || child.topic != trip.ID || child.owner != request {
		t.Fatal("failed to route just the owner input", err)
	}
	f.complete(child, "Updated.")
}

func (f investigationFixture) checkReviewRecovery() {
	t, s, ctx := f.t, f.store, f.ctx
	topic := f.topic("Review recovery")
	j := f.send(topic.ID, "Compare two options")
	j.proposals = []agenttools.Proposal{{Tool: "review_together", Detail: "Compare trains", Parts: []string{"Cost", "Time"}, At: "5m"}}
	f.complete(j, "Reviewing.")
	k := f.private("worker")
	a := turn.Answer{Final: `{"action":"report_result","detail":"Obsolete"}`}
	run := s.track(k, func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return a, nil
	})
	if _, err := run(ctx, turn.Request{History: k.history}, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "steer_review_part", Target: k.id, Rev: k.private.revision, Answer: "Use Friday"}, nil)
	recoverTracked(t, ctx, s, k, a, "superseded")
	f.assertJob(k.id, "queued")
	if _, err := s.db.Exec(ctx, "UPDATE agent_jobs SET ready_at=now() WHERE id=$1", k.id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		part := f.private("worker")
		f.perform(part, turn.Kite, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if part.id == k.id && !strings.Contains(r.History[0].Body, "Use Friday") {
				t.Fatal("lost correction")
			}
			return turn.Answer{Final: `{"action":"report_result","detail":"Friday checked"}`}
		})
	}
	f.assertJob(k.id, "done")
}
