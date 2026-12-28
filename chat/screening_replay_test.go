package chat

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// Waiting events of one area share a check. Another area, and every follow-up
// that can read an account, stays separate.
func checkMixedSources(t *testing.T, ctx context.Context, parent *Store) {
	now := time.Now().UTC().Truncate(time.Minute)
	policy, err := NewSchedulePolicy("UTC", "00:00-00:00", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parent.db.Exec(ctx, `UPDATE connector_events SET state='silent',body='',finished_at=now(),reason='test_reset' WHERE state='queued'`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(parent.db, policy, nil)
	if err = s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, area string
		events   int
	}{{"mixa", "work", 1}, {"mixb", "work", 2}, {"mixc", "personal", 1}} {
		a := connector.Account{ID: tc.id, User: "owner", Context: connector.AccountContext{Area: tc.area}}
		e := connector.Event{ID: tc.id, Text: "sample"}
		for n := range tc.events {
			resource := "r" + strconv.Itoa(n)
			a.Resources = append(a.Resources, connector.Resource{ID: resource, State: "on", Version: "1"})
			e.Items = append(e.Items, connector.Observation{ID: tc.id + resource, Resource: resource, Version: "1", At: now, Text: "changed"})
		}
		if _, err = s.Exchange(ctx, connector.Call{Account: a}); err != nil {
			t.Fatal(err)
		}
		if err = s.Ingest(ctx, a, e, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Millisecond)
	}
	if err = s.screen(ctx, now.Add(time.Minute+time.Second)); err != nil {
		t.Fatal(err)
	}
	answer := func(verdict string) []string {
		t.Helper()
		var job *Job
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			var err error
			job, err = s.claimEvent(ctx, tx, policy, now, false)
			return job != nil, err
		}); err != nil || job == nil {
			t.Fatal("no check", err)
		}
		var seen []string
		s.Process(ctx, job, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			var input struct {
				Source string `json:"source"`
				Items  []struct {
					ID     string `json:"id"`
					Source string `json:"source"`
					Area   string `json:"accountArea"`
				} `json:"items"`
			}
			if err := json.Unmarshal([]byte(r.History[0].Body), &input); err != nil {
				t.Fatal(err)
			}
			var decisions []decision
			for _, item := range input.Items {
				seen = append(seen, input.Source+item.Source+"/"+item.Area)
				decisions = append(decisions, decision{ID: item.ID, Decision: verdict})
			}
			data, err := json.Marshal(map[string][]decision{"decisions": decisions})
			return turn.Answer{Final: string(data), Metrics: turn.Metrics{Tokens: 300, Input: 290, Output: 10}}, err
		}, nil)
		return seen
	}
	if got := answer("investigate"); !slices.Equal(got, []string{"mixa/work", "mixb/work", "mixb/work"}) {
		t.Fatal("one check for one area", got)
	}
	// Follow-ups come first and never mix accounts.
	for _, want := range [][]string{{"mixa/work"}, {"mixb/work", "mixb/work"}, {"mixc/personal"}} {
		if got := answer("silent"); !slices.Equal(got, want) {
			t.Fatal("mixed a follow-up or an area", got, want)
		}
	}
	page, err := s.Usage(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]int64{}
	for _, v := range page.Usage.Sources {
		tokens[v.Name] = v.Tokens
	}
	// Of the first 300 tokens one event of three belongs to mixa.
	if tokens["mixa"] != 400 || tokens["mixb"] != 500 || tokens["mixc"] != 300 {
		t.Fatal("usage charged to the wrong source", tokens)
	}
}
