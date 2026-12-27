package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func checkHistoryTools(f workspaceFixture) {
	f = projectFixture(f)
	s, t, ctx := f.store, f.t, f.ctx
	trip, other := newID(), newID()
	f.do(WorkChange{CommandID: trip, Action: "create_topic", Title: "Lantern festival"}, nil)
	f.do(WorkChange{CommandID: other, Action: "create_topic", Title: "Other project"}, nil)
	f.complete(f.send(other, "Lantern sibling secret"), "Another secret")
	f.complete(f.send(trip, "/private Lantern private secret"), "Lantern private response")
	save := f.send(trip, "Lantern group prefers trains because the ferry was rough.")
	save.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Journey", Detail: "Kobe ferry first edition"}}
	f.complete(save, "Saved")
	rows := f.history(trip)
	doc := rows[len(rows)-1].Documents[0]
	edit := f.send(trip, "Replace the ferry")
	// Reproduce a long feed independently of another test's heartbeat.
	func() {
		tx, err := s.db.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer rollback(ctx, tx)
		if _, err = tx.Exec(ctx, `INSERT INTO connector_accounts(id,account,operations,resources)
            SELECT 'feed-test','fixture','{}',jsonb_agg(jsonb_build_object('id',n::text,'state',repeat('x',160)))
            FROM generate_series(1,320) n`); err != nil {
			t.Fatal(err)
		}
		probe := Job{id: edit.id, topic: trip, owner: edit.owner, zone: edit.zone, seq: edit.seq, interactive: true}
		view, err := probe.context(ctx, tx)
		if err != nil || probe.documentRevs[doc.ID] == 0 || len(view) > 32<<10 {
			t.Fatalf("connector overflow lost the working edition (bytes %d, documents %d): %v", len(view), len(probe.documentRevs), err)
		}
	}()
	edit.proposals = []agenttools.Proposal{{Tool: "save_document", Target: doc.ID, Title: "Journey", Detail: strings.Repeat("東海道 line. ", 250) + "Kobe train confirmed"}}
	f.complete(edit, "Changed")
	// A mentioned title can route a question without exporting the document.
	for _, prompt := range []string{"Continue journey.", "Continue journeys."} {
		j := f.send("", prompt)
		found := false
		for _, h := range j.history {
			if h.Author == "workspace" {
				found = strings.Contains(h.Body, `"referenceMatches":["Journey"]`)
				if strings.Contains(h.Body, "Kobe train") {
					t.Fatal("document content left its topic")
				}
			}
		}
		if found != (prompt == "Continue journey.") {
			t.Fatal("wrong project hint", prompt)
		}
		f.complete(j, "Checked.")
	}
	// The evidence must still be available after leaving the recent chat window.
	for range 16 {
		f.complete(f.send(trip, "next task"), "Done")
	}
	var ref string
	ask := func(topic string, fn func(turn.Request)) {
		j := f.send(topic, "Why did we change?")
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Context || r.Lookup == nil {
				t.Fatal("owner did not receive scoped search")
			}
			fn(r)
			return turn.Answer{Final: "Answer"}, nil
		}, nil)
	}
	search := func(r turn.Request, kind, term string) []turn.ContextHit {
		t.Helper()
		page, err := r.Lookup(turn.SnapshotQuery{Source: "context/" + kind, Query: term})
		if err != nil {
			t.Fatal(kind, err)
		}
		return page.Hits
	}
	// A preference may guide either reply, but is never a citation.
	v := investigationFixture{f}
	const preference = "Keep replies concise and warm."
	v.remember(trip, "/remember "+preference)
	readPreference := func(r turn.Request) {
		hits := v.recall(r, turn.MemoryQuery{Scope: "topic", Query: "concise"}, "ok")
		if len(hits) != 1 || v.recall(r, turn.MemoryQuery{Ref: hits[0].Ref}, "ok")[0].Body != preference {
			t.Fatal("reply did not use the saved preference")
		}
	}
	ask(trip, readPreference)
	rows = f.history(trip)
	personalized := rows[len(rows)-1]
	silent, err := s.Sources(ctx, personalized.ID)
	if err != nil || personalized.Sources || len(silent.Evidence.Items) != 0 || silent.Evidence.Unavailable != 0 {
		t.Fatal("memory alone created a visible source", err)
	}
	ask(trip, func(r turn.Request) {
		readPreference(r)
		for _, line := range withoutWorkspace(r.History) {
			if strings.Contains(line.Body, "rough") {
				t.Fatal("expected on-demand evidence")
			}
		}
		trail := search(r, "timeline", "ferry")
		if len(trail) != 3 || trail[0].Excerpt != "Replace the ferry" || trail[1].Status != "superseded" || !strings.Contains(trail[2].Excerpt, "rough") {
			t.Fatal("expected the earlier edition and the owner's reason", trail)
		}
		if got := search(r, "timeline", "secret"); len(got) != 0 {
			t.Fatal("private or sibling context exposed")
		}
		matches := search(r, "conversation", "Lantern")
		if len(matches) != 1 || !strings.Contains(matches[0].Excerpt, "rough") {
			t.Fatal("missing owner fact or crossed private boundary", matches)
		}
		// A question in other words finds the same message. Nothing about the
		// subject is still a miss.
		if other := search(r, "conversation", "why was that ferry crossing cancelled"); !slices.ContainsFunc(other, func(h turn.ContextHit) bool { return strings.Contains(h.Excerpt, "rough") }) {
			t.Fatal("paraphrased question found nothing", other)
		}
		if other := search(r, "conversation", "kayak rental"); len(other) != 0 {
			t.Fatal("unrelated search returned a match", other)
		}
		ref = matches[0].Ref
		if read := search(r, "open", ref); len(read) != 1 || read[0].Excerpt != matches[0].Excerpt {
			t.Fatal("read by local reference")
		}
		docs := search(r, "documents", "Kobe")
		if len(docs) != 2 || docs[0].Status != "current" || docs[1].Status != "superseded" {
			t.Fatal("edition status", docs)
		}
		if read := search(r, "open", docs[0].Ref); len(read) != 1 || !strings.Contains(read[0].Excerpt, "Kobe train confirmed") {
			t.Fatal("opening a long document lost the match")
		}
		future, err := r.Lookup(turn.SnapshotQuery{Source: "context/changes", Since: "2099-01-01T00:00:00Z"})
		if err != nil || len(future.Hits) != 0 {
			t.Fatal("history date cutoff", err)
		}
		if _, err := r.Lookup(turn.SnapshotQuery{Source: "context/topics"}); !errors.Is(err, ErrWorkInvalid) {
			t.Fatal("project opened directory")
		}
	})
	rows = f.history(trip)
	answer := rows[len(rows)-1]
	receipt, err := s.Sources(ctx, answer.ID)
	if err != nil || !answer.Sources || receipt.Evidence.Topic != trip || len(receipt.Evidence.Items) != 4 || receipt.Evidence.Unavailable != 0 {
		t.Fatal("receipt missing committed evidence", err)
	}
	for _, source := range receipt.Evidence.Items {
		if source.Kind == "documents" && source.Status == "current" && !strings.Contains(source.Excerpt, "Kobe train confirmed") {
			t.Fatal("source list lost the match")
		}
	}
	ask("", func(r turn.Request) {
		if len(search(r, "topics", "Lantern")) != 1 || len(search(r, "conversation", "rough")) != 0 {
			t.Fatal("main chat scope")
		}
		if _, err := r.Lookup(turn.SnapshotQuery{Source: "context/open", Query: ref}); !errors.Is(err, ErrWorkChanged) {
			t.Fatal("reference crossed attempts", err)
		}
	})
	s.Process(ctx, f.send("", "What changed for Lantern festival?"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		hits := search(r, "project/history", "Lantern festival")
		if len(hits) != 1 || !strings.Contains(hits[0].Excerpt, "Journey (current)") || strings.Contains(hits[0].Excerpt, "Kobe") {
			t.Fatal("expected edition labels only", hits)
		}
		return turn.Answer{Final: "Check Journey"}, nil
	}, nil)
	// Withdrawing context between retrieval and commit must invalidate the reply.
	ask(trip, func(r turn.Request) {
		if len(search(r, "conversation", "rough")) != 1 {
			t.Fatal("missing evidence before cutoff")
		}
		if _, err := s.db.Exec(ctx, "UPDATE chat_memory SET context_floor=(SELECT head FROM sync_clock) WHERE chat_id=$1", trip); err != nil {
			t.Fatal(err)
		}
	})
	fresh, err := s.claim(ctx)
	if err != nil || fresh == nil || fresh.topic != trip {
		t.Fatal("stale answer was allowed", err)
	}
	f.complete(fresh, "The earlier context was withdrawn.")
	receipt, err = s.Sources(ctx, answer.ID)
	if err != nil || len(receipt.Evidence.Items) != 0 || receipt.Evidence.Unavailable != 4 {
		t.Fatal("withdrawn evidence remains on receipt", err)
	}
	ask(trip, func(r turn.Request) {
		if len(search(r, "conversation", "rough")) != 0 || len(search(r, "documents", "Kobe")) != 0 {
			t.Fatal("withdrawn context exposed")
		}
	})
	s.Process(ctx, f.send(trip, "/private What did I say?"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Context || r.Lookup != nil || r.Tools {
			t.Error("private request received tools")
		}
		return turn.Answer{Final: "No prior information"}, nil
	}, nil)
}

func checkConsultation(f workspaceFixture) {
	f = projectFixture(f)
	t, s, ctx := f.t, f.store, f.ctx
	trip, second := newID(), newID()
	f.do(WorkChange{CommandID: trip, Action: "create_topic", Title: "Japan trip"}, nil)
	f.do(WorkChange{CommandID: second, Action: "create_topic", Title: "Japan expo"}, nil)
	f.do(WorkChange{Action: "set_constraints", Target: trip, Rev: f.project(trip).Rev, Limits: &ProjectLimits{Budget: "5000", Currency: "CHF", Basis: "person", Start: "2031-04-03", End: "2031-04-17", Required: "secret instructions"}}, nil)
	f.do(WorkChange{Action: "set_people", Target: trip, Rev: 1, Expense: &CostEdit{People: 2}}, nil)
	f.do(WorkChange{Action: "save_cost", Target: trip, Rev: 2, Expense: &CostEdit{Cost: &agenttools.Cost{Title: "Private hotel", Amount: "4680", Stage: "estimated", Quantity: 1, Currency: "CHF", Scope: "person"}}}, nil)
	ask := func(stale bool) {
		j := f.send("", "How much for Japan trip? The expo is separate.")
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			search := func(name string) (turn.SnapshotPage, error) {
				return r.Lookup(turn.SnapshotQuery{Source: "context/project/budget", Query: name})
			}
			for _, v := range []string{"Japan", "hotel", trip} {
				if page, err := search(v); err != nil || len(page.Hits) != 0 {
					t.Fatal("mismatched/ambiguous project", err)
				}
			}
			p, err := search("JAPAN trip")
			if err != nil || len(p.Hits) != 1 {
				t.Fatal("missing budget", err)
			}
			text := p.Hits[0].Excerpt
			if !strings.Contains(text, "CHF 5000 (person)") || !strings.Contains(text, "remaining 640 total") || strings.Contains(text, "secret") || strings.Contains(text, "Private") {
				t.Fatal("wrong aggregate or leaked detail", text)
			}
			if _, err := search("expo"); !errors.Is(err, ErrWorkChanged) {
				t.Fatal("allowed project switch", err)
			}
			if stale {
				f.do(WorkChange{Action: "set_people", Target: trip, Rev: 3, Expense: &CostEdit{People: 3}}, nil)
			}
			return turn.Answer{Final: "CHF 5000 per person."}, nil
		}, nil)
	}
	ask(false)
	rows := f.history("")
	answer := rows[len(rows)-1]
	if !answer.Sources || len(answer.TopicLinks) != 1 || answer.TopicLinks[0] != trip {
		t.Fatal("project link or evidence missing")
	}
	p, err := s.Sources(ctx, answer.ID)
	if err != nil || len(p.Evidence.Items) != 1 || p.Evidence.Items[0].Title != "Japan trip" {
		t.Fatal("missing receipt", err)
	}
	ask(true)
	p, err = s.Sources(ctx, answer.ID)
	if err != nil || p.Evidence.Unavailable != 1 || len(p.Evidence.Items) != 0 {
		t.Fatal("old totals still visible", err)
	}
	retry, err := s.claim(ctx)
	if err != nil || retry == nil || !retry.main {
		t.Fatal("committed a stale answer", err)
	}
	f.complete(retry, "The party changed.")
	third := newID()
	f.do(WorkChange{CommandID: third, Action: "create_topic", Title: "Studio install"}, nil)
	f.do(WorkChange{Action: "set_constraints", Target: third, Rev: f.project(third).Rev, Limits: &ProjectLimits{Start: "2031-05-04", End: "2031-05-05"}}, nil)
	s.Process(ctx, f.send("", "Compare dates for Japan trip, Japan expo and Studio install"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		page, e := r.Lookup(turn.SnapshotQuery{Source: "context/project/dates", Query: "Japan trip", CompareWith: "Japan expo"})
		if e != nil || len(page.Hits) != 2 || page.Hits[1].Title != "Japan expo" {
			t.Fatal("comparison", page, e)
		}
		if _, err := r.Lookup(turn.SnapshotQuery{Source: "context/project/dates", Query: "Studio"}); !errors.Is(err, ErrWorkChanged) {
			t.Fatal("opened additional project by partial title", err)
		}
		more, err := r.Lookup(turn.SnapshotQuery{Source: "context/project/dates", Query: "Studio install"})
		if err != nil || len(more.Hits) != 1 || !strings.Contains(more.Hits[0].Excerpt, "2031-05-04") {
			t.Fatal("missing third date", more, err)
		}
		return turn.Answer{Final: "The expo has no confirmed dates."}, nil
	}, nil)
	compared := f.history("")
	last := compared[len(compared)-1]
	sources, e := s.Sources(ctx, last.ID)
	if e != nil || len(last.TopicLinks) != 3 || len(sources.Evidence.Items) != 3 {
		t.Fatal("comparison receipts", e)
	}
	s.Process(ctx, f.send("", "Extend Japan trip by 19 days? Don't change it."), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		page, err := r.Lookup(turn.SnapshotQuery{Source: "context/project/impact", Query: "Japan trip", ShiftEndDays: 19})
		if err != nil || len(page.Hits) != 1 || !strings.Contains(page.Hits[0].Excerpt, "16 full days between → overlap 2031-05-04 – 2031-05-05") || strings.Contains(page.Hits[0].Excerpt, "secret") {
			t.Fatal("missing simulated overlap", page, err)
		}
		return turn.Answer{Final: "That would overlap with installation."}, nil
	}, nil)
	if f.project(trip).Limits.End != "2031-04-17" {
		t.Fatal("simulation changed dates")
	}
	sim := f.history("")
	f.do(WorkChange{Action: "set_constraints", Target: third, Rev: f.project(third).Rev, Limits: &ProjectLimits{Start: "2031-05-12", End: "2031-05-13"}}, nil)
	if evidence, err := s.Sources(ctx, sim[len(sim)-1].ID); err != nil || evidence.Evidence.Unavailable != 1 {
		t.Fatal("stale simulation was still current", err)
	}
	s.Process(ctx, f.send(second, "Check Japan trip"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		_, err := r.Lookup(turn.SnapshotQuery{Source: "context/project/dates", Query: "Japan trip"})
		if !errors.Is(err, ErrWorkInvalid) {
			t.Error("sibling topic access", err)
		}
		return turn.Answer{Final: "Ask in Main Chat."}, nil
	}, nil)
}

func checkCallHistory(f workspaceFixture) {
	s, t, ctx := f.store, f.t, f.ctx
	topic := newID()
	f.do(WorkChange{CommandID: topic, Action: "create_topic", Title: "Call notes"}, nil)
	c := CallRecord{ID: newID(), ChatID: f.chat, TopicID: topic, Seconds: 32, Turns: []CallTurn{{false, 0, "Hi."}, {true, 1500, "Please check the blue folder for the Kestrel budget."}}}
	for range 2 {
		if err := s.SaveCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	c.Seconds++
	if !errors.Is(s.SaveCall(ctx, c), ErrConflict) {
		t.Fatal("overwrote call")
	}
	full, err := s.Call(ctx, c.ID)
	if err != nil || len(full.Turns) != 2 || full.Seconds != 32 {
		t.Fatal("lost transcript", err)
	}
	rows := f.history(topic)
	if len(rows) != 1 || rows[0].Call == nil || rows[0].Author != "owner" {
		t.Fatal("wrong call timeline", len(rows))
	}
	fixture := investigationFixture{f}
	job := fixture.private("reflection")
	fixture.perform(job, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.Memory != nil || !strings.Contains(r.History[0].Body, "blue folder") {
			t.Fatal("wrong call evidence")
		}
		return turn.Answer{Final: `{"summary":"Discussed Kestrel finances."}`}
	})
	fixture.assertJob(job.id, "done")
	page, err := s.History(ctx, Window{Cursor: rows[0].Seq, Limit: 20, Forward: true})
	if err != nil || len(page.ReplyChanges) != 1 || page.ReplyChanges[0].Call == nil || !page.ReplyChanges[0].Call.Summarized {
		t.Fatal("missing recap delta", err)
	}
	for _, tc := range []struct {
		topic, prompt string
		visible       bool
	}{{"", "What did we discuss?", false}, {topic, "/private What did we discuss?", false}, {topic, "What did we discuss?", true}} {
		j := f.send(tc.topic, tc.prompt)
		has := false
		for _, line := range j.history {
			if strings.Contains(line.Body, "Kestrel finances") {
				has = true
			}
			if strings.Contains(line.Body, "blue folder") {
				t.Fatal("full text in context")
			}
		}
		if has != tc.visible {
			t.Fatal("wrong recap scope", tc.prompt)
		}
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if r.Context {
				page, err := r.Lookup(turn.SnapshotQuery{Source: "context/calls", Query: "folder"})
				if err != nil || (len(page.Hits) == 1) != tc.visible {
					t.Fatal("incorrect search scope", err)
				}
				if tc.visible {
					opened, err := r.Lookup(turn.SnapshotQuery{Source: "context/open", Query: page.Hits[0].Ref})
					if err != nil || len(opened.Hits) != 1 || !strings.Contains(opened.Hits[0].Excerpt, "blue folder") {
						t.Fatal("missing detail", err)
					}
				}
			} else if tc.visible {
				t.Fatal("missing search")
			}
			return turn.Answer{Final: "Checked"}, nil
		}, nil)
	}
	checkBeforeCall(f, topic)
}

// The next call knows what was just discussed, in its own conversation only.
func checkBeforeCall(f workspaceFixture, topic string) {
	s, t, ctx := f.store, f.t, f.ctx
	spoken := Command{CommandID: newID(), TopicID: topic, Body: "Find the Kestrel invoice", VoiceRequest: true, CallID: newID()}
	for range 2 {
		page, err := s.Send(ctx, spoken, "")
		if err != nil || len(page.Messages) != 1 || page.Messages[0].CallID != spoken.CallID {
			t.Fatal("lost the call of a spoken request", err)
		}
	}
	moved := spoken
	moved.CallID = newID()
	if _, err := s.Send(ctx, moved, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("moved a request to another call", err)
	}
	typed := Command{CommandID: newID(), TopicID: topic, Body: "Typed", CallID: newID()}
	if _, err := s.Send(ctx, typed, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("typed message joined a call", err)
	}
	profile, err := s.CheckCall(ctx, f.chat, topic)
	if err != nil {
		t.Fatal(err)
	}
	// The private question and its answer stay out. One "Checked" is from the ordinary question.
	if strings.Contains(profile.Recent, "/private") || strings.Count(profile.Recent, "Checked") != 1 ||
		!strings.Contains(profile.Recent, `"from":"earlier call"`) || !strings.Contains(profile.Recent, "Kestrel finances") ||
		!strings.Contains(profile.Recent, `"text":"Find the Kestrel invoice","stillWorking":true`) {
		t.Fatal("wrong context for the call", profile.Recent)
	}
	if other, err := s.CheckCall(ctx, f.chat, ""); err != nil || strings.Contains(other.Recent, "Kestrel") {
		t.Fatal("context crossed conversations", err, other.Recent)
	}
	clock := s.schedule.clock
	s.schedule.clock = func() time.Time { return time.Now().Add(recentBeforeCall + time.Minute) }
	if profile, err = s.CheckCall(ctx, f.chat, topic); err != nil || profile.Recent != "" {
		t.Fatal("opened with an old subject", err, profile.Recent)
	}
	s.schedule.clock = clock
	job, err := s.NextJob(ctx, false)
	if err != nil || job == nil || job.id != spoken.CommandID {
		t.Fatal("spoken request did not run", err)
	}
	f.complete(job, "Found it.")
}

func TestHistoryTextBoundaries(t *testing.T) {
	const body = "🎈 hello, zürich! café"
	if prefixQuery("Why were the Zürich hotels noisy?") != "'züri':* | 'hote':* | 'nois':*" || prefixQuery("'; !!!") != "" {
		t.Fatal("unexpected word query", prefixQuery("Why were the Zürich hotels noisy?"))
	}
	if excerptAt(body, 3, 5) != "hello" || excerptAt(body, 1, 1) != "🎈" || excerptAt(body, 99, 2) != "" {
		t.Fatal("excerpt offsets must count runes starting at one")
	}
}
