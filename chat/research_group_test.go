package chat

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

func TestParallelResearch(t *testing.T) {
	j := Job{parts: []string{"hotels", "trains"}}
	if j.ReserveSlots(3) != 2 {
		t.Fatal("reservation")
	}
	var count, done atomic.Int32
	both := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	run := func(ctx context.Context, r turn.Request, u <-chan turn.Update, emit func(string)) (turn.Answer, error) {
		if r.Tools || r.Interactive || u != nil || emit != nil || len(r.History) != 1 {
			t.Error("scope")
		}
		if !r.Research {
			return turn.Answer{Final: "Combined\nhttps://invented.test", Metrics: turn.Metrics{Tokens: 2}}, nil
		}
		if strings.Contains(r.History[0].Body, "private") {
			t.Error("context leak")
		}
		if count.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-ctx.Done():
			return turn.Answer{}, ctx.Err()
		}
		return turn.Answer{Queries: []string{"shared query"}, Sites: []string{"visited.test"}, Final: "Facts\nhttps://source.test", Metrics: turn.Metrics{Tokens: 3}}, nil
	}
	a, err := j.researchGroup(ctx, turn.Request{History: []line{{Author: "owner", Body: "private"}}}, run, func(int, string) error { done.Add(1); return nil })
	if err != nil || len(a.Queries) != 1 || len(a.Sites) != 1 || a.Sites[0] != "visited.test" || done.Load() != 2 || a.Metrics.Tokens != 8 || strings.Contains(a.Final, "invented.test") || !strings.Contains(a.Final, "https://source.test") {
		t.Fatal(a, err)
	}
}
func TestGroupPreservesSourceBackedChoices(t *testing.T) {
	j := Job{parts: []string{"stays", "transport"}, parallel: 2, limits: ProjectLimits{Search: true}}
	j.limits.Start, j.limits.End = "2027-04-12", "2027-04-14"
	j.limits.Required = "private note"
	run := func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		prompt := r.History[0].Body
		if strings.Contains(prompt, "private note") || strings.Contains(prompt, "SHORTLIST") {
			t.Error("metadata escaped")
		}
		if !r.Research {
			return turn.Answer{Final: "Combined\nhttps://example.org/harbour"}, nil
		}
		if !strings.Contains(prompt, "2027-04-14") {
			t.Error("shared scope missing")
		}
		if strings.Contains(prompt, "stays") {
			return turn.Answer{Final: comparisonReply(stayList("123"))}, nil
		}
		return turn.Answer{Final: "Train\nhttps://example.org/train"}, nil
	}
	a, err := j.researchGroup(t.Context(), turn.Request{History: []line{{Author: "owner", Body: "Compare"}}}, run, func(int, string) error { return nil })
	if err != nil || len(j.comparisons) != 1 || !strings.HasPrefix(a.Final, "Combined") {
		t.Fatal(err, a.Final)
	}
}

func TestSuggestionThreshold(t *testing.T) {
	d := decision{Suggestion: "Consider a watch"}
	if _, idea := (signals{Occurrences: 2}).explain(d, ""); idea != "" {
		t.Fatal(idea)
	}
	if _, idea := (signals{Occurrences: 3}).explain(d, ""); idea == "" {
		t.Fatal("missing suggestion")
	}
	if _, idea := (signals{Occurrences: 4}).explain(d, "quiet"); idea != "" {
		t.Fatal("owner has a rule")
	}
}
