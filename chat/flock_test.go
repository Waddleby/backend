package chat

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Use the same worker, clock lock, inventory, lease and result recovery as a
// live connector. Only provider responses and model decisions are scripted.
type investigationFixture struct {
	workspaceFixture
}

func checkRoles(t *testing.T, ctx context.Context, parent *Store, main string) {
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(parent.db, policy, nil)
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute}); err != nil {
		t.Fatal(err)
	}
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	t.Run("on_demand", func(t *testing.T) { f.t = t; f.checkRecall() })
	t.Run("private_recovery", func(t *testing.T) { f.t = t; f.checkPrivateRecovery() })
	t.Run("brief_wishes", func(t *testing.T) { f.t = t; f.checkBriefWishes() })
	t.Run("reflection", func(t *testing.T) { f.t = t; f.checkReflection() })
}

// A brief follows the owner's wishes for language and length. It never sees
// notes of a topic or a guess, and a forgotten wish withdraws the brief.
func (f investigationFixture) checkBriefWishes() {
	topic := f.topic("Allotment").ID
	due := time.Now().UTC().Add(time.Hour)
	forget := ""
	err := f.store.connectorChange(f.ctx, func(tx pgx.Tx) (bool, error) {
		for _, n := range []struct{ book, category, origin, body string }{
			{f.chat, "communication", "owner", "Write my briefs in German."},
			{f.chat, "delivery", "assistant", "Keep the morning brief to one sentence."},
			{f.chat, "communication", "inferred", "Prefers long explanations."},
			{f.chat, "travel", "owner", "I prefer window seats."},
			{topic, "communication", "owner", "Write to the allotment club in English."},
		} {
			m, err := readMemory(f.ctx, tx, n.book)
			if err != nil {
				return false, err
			}
			c := MemoryChange{Action: "add", ID: newID(), ChatID: n.book, Version: m.Version, Category: n.category, Body: n.body, origin: n.origin}
			if err := m.apply(f.ctx, tx, c); err != nil {
				return false, err
			}
			if n.category == "delivery" {
				forget = n.body
			}
		}
		if err := holdForBrief(f.ctx, tx, newID(), "event", f.chat, "The plumber comes at 08:15.", nil); err != nil {
			return false, err
		}
		plan, items, err := morningInputs(f.ctx, tx, due)
		if err != nil {
			return false, err
		}
		return queueDaily(f.ctx, tx, "morning", due, plan, items)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	j := f.private("morning")
	f.perform(j, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		var in struct {
			Wishes []string `json:"wishes"`
		}
		if err := json.Unmarshal([]byte(r.History[0].Body), &in); err != nil {
			f.t.Fatal(err)
		}
		if want := []string{"Write my briefs in German.", forget}; !slices.Equal(in.Wishes, want) {
			f.t.Errorf("wishes %q, want %q", in.Wishes, want)
		}
		f.remember("", "/forget "+forget)
		return turn.Answer{Final: `{"summary":"","sources":[]}`}
	})
	f.assertJob(j.id, "cancelled")
}

func (f investigationFixture) private(kind string) *Job {
	f.t.Helper()
	j, err := f.store.NextPrivate(f.ctx)
	if err != nil || j == nil || j.private == nil {
		f.t.Fatal("cannot claim", kind, err)
	}
	if j.private.kind != kind {
		f.t.Fatal("claimed", j.private.kind, "want", kind)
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
			f.t.Error("private job overprivileged")
		}
		return run(r, u), nil
	}, nil)
	if !called {
		f.t.Fatalf("missing %s attempt", role)
	}
}

func (f investigationFixture) checkRecall() {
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
	j = f.send(a.ID, "Answer from this message only")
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
		return turn.Answer{Steps: []turn.Step{{Kind: "tool", Name: "memory_search", Output: map[string]string{"status": "ok", "match 1": "topic · revision " + strconv.FormatInt(hits[0].Revision, 10) + turn.NoteMark + ref}}, {Kind: "tool", Name: "memory_read", Input: map[string]string{"ref": ref}, Output: map[string]string{"revision": strconv.FormatInt(hit[0].Revision, 10), "status": "ok"}}}, Final: "I’ll check."}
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
	// A synchronous edit must make the old reference unusable.
	updated := f.remember(a.ID, "/correct "+detail+" => New stop in Verona")
	if len(updated.Notes) != 1 || updated.Notes[0].Ref == ref || updated.Notes[0].Body != "New stop in Verona" {
		t.Fatal("correction not applied")
	}
	assertTraceNote("This revision is no longer available.")
	j = f.send("", "A fresh question")
	f.perform(j, turn.Pip, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		f.recall(r, turn.MemoryQuery{Scope: "global", Query: "trains between cities"}, "ok")
		f.recall(r, turn.MemoryQuery{Ref: hidden}, "ok")
		f.remember("", "/forget "+personal)
		f.recall(r, turn.MemoryQuery{Ref: hidden}, "stale")
		return turn.Answer{Final: "stale reply"}
	})
	var state string
	if err := s.db.QueryRow(ctx, "SELECT state FROM chat_entries WHERE message_id=$1", j.id).Scan(&state); err != nil || state != "queued" {
		t.Fatal("forgotten memory was accepted", state, err)
	}
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal(err)
	}
	f.complete(j, "Clean reply.")
}

// An answer that arrived while the worker was down settles its job once. A job
// that expired never runs again.
func (f investigationFixture) checkPrivateRecovery() {
	t, ctx, s := f.t, f.ctx, f.store
	queue := func(title string) *Job {
		topic := f.topic(title)
		f.remember(topic.ID, "/remember I prefer early trains.")
		f.do(WorkChange{Action: "archive", Target: topic.ID, Rev: topic.Rev}, nil)
		return f.private("reflection")
	}
	k := queue("Recovered trip")
	recoverFixture(t, ctx, s, k, turn.Answer{Final: `{"candidates":[]}`})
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
	f.assertJob(k.id, "done")
	k = queue("Expired trip")
	if _, err := s.db.Exec(ctx, "UPDATE agent_jobs SET state='queued',claimed_at=NULL,expires_at=now()-interval '1 second' WHERE id=$1", k.id); err != nil {
		t.Fatal(err)
	}
	if next, err := s.NextPrivate(ctx); err != nil || next != nil {
		t.Fatal("expired job ran again", err)
	}
	f.assertJob(k.id, "cancelled")
}

// Forgetting a note also removes what was derived from it elsewhere.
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
	raw, _ := json.Marshal(MemoryChange{ChatID: f.chat, TopicID: topic.ID, Action: "forget", ID: m.Notes[0].ID, Version: m.Version})
	if _, err = f.store.ChangeMemory(f.ctx, raw); err != nil {
		f.t.Fatal(err)
	}
	global, err = readMemory(f.ctx, f.store.db, f.chat)
	if err != nil || slices.ContainsFunc(global.Notes, func(n Note) bool { return n.SourceTopic == topic.ID }) {
		f.t.Fatal("derived fact survived erasure", err)
	}
}
