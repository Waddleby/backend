package chat

import (
	"context"
	"errors"
	"slices"
	"strings"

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
	f.complete(f.send(trip, "Use only this message: Lantern private secret"), "Lantern private response")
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
		if _, err = tx.Exec(ctx, `INSERT INTO connector_accounts(id,account,resources)
            SELECT 'feed-test','fixture',jsonb_agg(jsonb_build_object('id',n::text,'state',repeat('x',160)))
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
	v.remember(trip, "Remember that "+preference)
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
	s.Process(ctx, f.send(trip, "From only this message, what did I say?"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if r.Context || r.Lookup != nil || r.Tools {
			t.Error("private request received tools")
		}
		return turn.Answer{Final: "No prior information"}, nil
	}, nil)
}
func projectFixture(f workspaceFixture) workspaceFixture {
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, false)
	f.store = NewStore(f.store.db, policy, nil)
	f.do(WorkChange{Action: "resume"}, nil)
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	return f
}
