package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

func checkCoverage(t *testing.T, ctx context.Context, s *Store) {
	now := time.Now().UTC()
	a := connector.Account{ID: "coverage", User: "one", Resources: []connector.Resource{
		{ID: "mail:1", State: "first", Version: "first"}, {ID: "mail:2", State: "second", Version: "second"}}}
	page := &connector.Read{At: now, Status: "history", Next: "checkpoint-2", Expected: []connector.Change{
		{ID: "a", Resource: "mail:1", Version: "first", At: now}, {ID: "b", Resource: "mail:2", Version: "second", At: now, Priority: true}}}
	if _, err := s.Exchange(ctx, connector.Call{Account: a, Read: page}); err != nil {
		t.Fatal(err)
	}
	items, err := connector.Changes(a, page.Expected)
	if err != nil {
		t.Fatal(err)
	}
	ingest := func(n int) {
		t.Helper()
		if err := s.Ingest(ctx, a, connector.Event{ID: items[n].ID, Text: "observation", Items: items[n : n+1]}, now); err != nil {
			t.Fatal(err)
		}
	}
	ingest(1)
	ingest(1)
	restarted := NewStore(s.db, s.schedule, nil)
	p, err := restarted.Exchange(ctx, connector.Call{Account: a, Resume: true})
	if err != nil || p.Checkpoint.Cursor != "" || len(p.Checkpoint.Expected) != 2 {
		t.Fatal("cursor advanced over missing routine event", err)
	}
	if _, err = restarted.Exchange(ctx, connector.Call{Account: a, Read: page}); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("overwrote outstanding page", err)
	}
	ingest(0)
	p, err = restarted.Exchange(ctx, connector.Call{Account: a, Resume: true})
	if err != nil || p.Checkpoint.Cursor != page.Next || len(p.Checkpoint.Expected) != 0 {
		t.Fatal("incomplete cursor", err)
	}
	if _, err = restarted.Exchange(ctx, connector.Call{Account: a, Read: page}); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("stale page overwrote cursor", err)
	}
	// Two truncated listings must leave the last complete search window
	// available even after a restart. A complete poll can move it forward.
	for _, gap := range []string{"truncated", "truncated", ""} {
		start := time.Now().UTC().Truncate(time.Microsecond)
		next := &connector.Read{At: start, From: p.Checkpoint.At, Status: "sample", Previous: page.Next, Next: page.Next}
		if _, err = restarted.Exchange(ctx, connector.Call{Account: a, Read: next, Gap: gap}); err != nil {
			t.Fatal(err)
		}
		p, err = restarted.Exchange(ctx, connector.Call{Account: a, Resume: true})
		want := now.Truncate(time.Microsecond)
		if gap == "" {
			want = start
		}
		if err != nil || !p.Checkpoint.At.Equal(want) {
			t.Fatal("wrong listing window after partial read", gap, p, err)
		}
	}
	other := connector.Account{ID: a.ID, User: "two"}
	if _, err = restarted.Exchange(ctx, connector.Call{Account: other, Read: &connector.Read{Status: "baseline", At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err = s.Ingest(ctx, a, connector.Event{ID: "old", Text: "retired"}, now); !errors.Is(err, connector.ErrRetired) {
		t.Fatal("retired identity", err)
	}
}
