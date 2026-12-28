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
