package chat_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/worker"
)

func TestDatabase(t *testing.T) {
	chat.CheckDatabase(t, handler)
}

func TestUsageDatabase(t *testing.T)  { chat.CheckUsage(t, handler) }
func TestWorkerDatabase(t *testing.T) { chat.CheckWorker(t, checkWorker) }

func handler(s *chat.Store, token string) http.Handler { return api.New(s).Handler(token) }

func checkWorker(t *testing.T, s, writer *chat.Store) {
	// Separate instances with no NATS link exercise the recovery clock.
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	started := make(chan turn.Request, 1)
	stopped := make(chan struct{})
	run := func(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		defer close(stopped)
		started <- r
		<-ctx.Done()
		return turn.Answer{}, ctx.Err()
	}
	const id = "581d61d3-a22b-47ac-81d8-fe6097b36d70"
	if _, err := writer.Send(ctx, chat.Command{CommandID: id, Body: "A short question"}, ""); err != nil {
		t.Fatal(err)
	}
	checks := 0
	done := make(chan error, 1)
	go func() {
		// Skip admission on startup. No sync hint is sent to the worker.
		done <- worker.Run(ctx, s, worker.Capacity{Total: 1}, run, nil, func() bool { checks++; return checks > 1 })
	}()
	select {
	case r := <-started:
		if !r.Interactive || r.History[len(r.History)-1].Body != "A short question" {
			t.Error("incorrect interactive routing")
		}
	case <-ctx.Done():
		t.Error("missed wake never recovered")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("worker returned before the turn stopped")
	}
	page, err := writer.History(t.Context(), chat.Window{Cursor: 1 << 62, Limit: 1})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != id || page.Messages[0].State == nil || *page.Messages[0].State != "failed" {
		t.Fatal("cancelled work still leased", err)
	}
}

func TestAgentWeek(t *testing.T) {
	chat.CheckAgentWeek(t, handler)
}
