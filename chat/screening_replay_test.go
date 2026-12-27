package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

// Replay the same two sets through intake, scoring, packing and accounting
// in the disposable database. Only the first set contains a useful finding.
// A perfect vote here is an upper bound, not a measurement of model quality.
func checkScreeningReplay(t *testing.T, ctx context.Context, parent *Store) {
	now := time.Now().UTC().Truncate(time.Minute)
	policy, err := NewSchedulePolicy("UTC", "00:00-00:00", false, true)
	if err != nil {
		t.Fatal(err)
	}
	// The other regression scenarios deliberately leave a backlog.
	if _, err = parent.db.Exec(ctx, `UPDATE connector_events SET state='silent',body='',finished_at=now(),reason='test_reset' WHERE state='queued'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode                                      string
		sources, checks, scorers, kept, useful, missing int
	}{
		{"single", "filter", 1, 1, 1, 1, 1, 0},
		{"control", "local", 2, 1, 0, 24, 1, 0},
		{"observe", "shadow", 2, 1, 1, 24, 1, 0},
		{"ideal", "filter", 2, 1, 1, 1, 1, 0},
		{"timeout", "filter", 2, 1, 1, 24, 1, 1},
		{"miss", "filter", 2, 0, 1, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStore(parent.db, policy, nil)
			err := s.ConfigureTriage(TriageConfig{Mode: tc.mode, Window: time.Minute, SelfHosted: true, Decide: func(_ context.Context, b triage.Batch) (triage.Result, error) {
				if tc.name == "timeout" {
					return triage.Result{}, context.DeadlineExceeded
				}
				r := triage.Result{Answers: make(map[string]triage.Answer)}
				for i, item := range b.Items {
					vote := "ignore"
					if item.Resource == "contact.front" && tc.name != "miss" {
						vote = "wake"
					}
					r.Answers[triage.Name(i)] = triage.Answer{Choice: vote}
				}
				return r, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			for source := range tc.sources {
				a := connector.Account{ID: "replay" + strconv.Itoa(source), User: tc.name}
				e := connector.Event{ID: tc.name, Text: "sample"}
				for n := range connector.BatchLimit {
					id := fmt.Sprintf("lamp.%d", n)
					if source == 0 && n == 0 {
						id = "contact.front"
					}
					a.Resources = append(a.Resources, connector.Resource{ID: id, State: "on", Version: "1"})
					e.Items = append(e.Items, connector.Observation{ID: tc.name + id, Resource: id, Version: "1", At: now, Text: "state changed"})
				}
				if _, err = s.Exchange(ctx, connector.Call{Account: a}); err != nil {
					t.Fatal(err)
				}
				if err = s.Ingest(ctx, a, e, now); err != nil {
					t.Fatal(err)
				}
			}
			if err = s.screen(ctx, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			var kept, useful int
			for n := 0; ; n++ {
				var job *Job
				err = s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
					var err error
					job, err = s.claimEvent(ctx, tx, policy, now, false)
					return job != nil, err
				})
				if err != nil {
					t.Fatal(err)
				}
				if job == nil {
					break
				}
				if n >= tc.sources {
					t.Fatal("extra assessment")
				}
				runner := func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
					if !r.Connector || r.Tools || job.stage != turn.Route || r.Lookup != nil {
						t.Fatal("screening escaped assessment scope")
					}
					var decisions []decision
					for _, item := range job.events {
						kept++
						if item.Resource == "contact.front" {
							useful++
						}
						decisions = append(decisions, decision{ID: item.ID, Decision: "silent"})
					}
					data, err := json.Marshal(map[string][]decision{"decisions": decisions})
					return turn.Answer{Final: string(data)}, err
				}
				if tc.name == "control" && n == 0 {
					a, err := runner(ctx, turn.Request{Connector: true}, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					recoverFixture(t, ctx, s, job, a)
				} else {
					s.Process(ctx, job, runner, nil)
				}
			}
			var checks, scores, uncertain int
			err = s.db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind='route'),count(*) FILTER (WHERE kind='triage'),
			count(*) FILTER (WHERE disposition='uncertain') FROM inference_attempts i JOIN connector_events e ON e.id=i.job_id
			WHERE e.connector IN ('replay0','replay1') AND e.account=$1`, tc.name).Scan(&checks, &scores, &uncertain)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("inputs=%d assessed=%d full=%d scoring=%d uncertain=%d useful=%d/1", tc.sources*connector.BatchLimit, kept, checks, scores, uncertain, useful)
			if checks != tc.checks || scores != tc.scorers || kept != tc.kept || useful != tc.useful || uncertain != tc.missing {
				t.Fail()
			}
		})
	}
}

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
	if err = s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute, Investigations: "sources"}); err != nil {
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
