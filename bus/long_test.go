package bus

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// Research has no deadline. It must survive a long silence of the model, and
// neither side may wait for a peer that is gone.
func TestLongRequest(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("run deploy/chat-test.sh")
	}
	every, within := aliveEvery, aliveWithin
	aliveEvery, aliveWithin = 500*time.Millisecond, 4*time.Second
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	limit, _ := ctx.Deadline()
	served := make(chan error, 1)
	defer func() {
		stop()
		if err := <-served; err != nil {
			t.Log("agent ended:", err) // Expected, its connection was cut.
		}
		aliveEvery, aliveWithin = every, within
	}()
	open := func(role string) *Bus {
		pw, err := os.ReadFile("/run/secrets/bus_" + role)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Connect("nats://nats:4222", role, string(pw))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		return b
	}
	agent, worker, lost := open("agent"), open("worker"), open("worker")
	for _, b := range []*Bus{worker, lost} {
		if err := b.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ready := make(chan struct{})
	started, abandoned := make(chan string, 4), make(chan struct{}, 4)
	go func() {
		served <- agent.Serve(ctx, 4, func(run context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error) (turn.Answer, error) {
			// Only the test's own limit may remain.
			if at, ok := run.Deadline(); ok && !at.Equal(limit) {
				t.Error("long request got a time limit")
			}
			name := r.History[0].Body
			started <- name
			if name == "think" {
				select {
				case <-time.After(7 * time.Second):
					return turn.Answer{Final: "Done thinking."}, nil
				case <-run.Done():
					return turn.Answer{}, run.Err()
				}
			}
			<-run.Done()
			abandoned <- struct{}{}
			return turn.Answer{}, run.Err()
		}, func() { close(ready) })
	}()
	<-ready
	ask := func(b *Bus, name string) chan error {
		out := make(chan error, 1)
		go func() {
			a, err := b.Turn(ctx, turn.Request{Long: true, Research: true, Role: turn.Kite, History: []turn.Line{{Author: "owner", Body: name}}}, nil, nil)
			if err == nil && a.Final != "Done thinking." {
				err = errors.New("wrong answer")
			}
			out <- err
		}()
		return out
	}
	thinking := ask(worker, "think")
	<-started
	ask(lost, "worker leaves")
	<-started
	lost.nc.Close() // No stop message, like a killed process.
	select {
	case <-abandoned:
	case <-time.After(12 * time.Second):
		t.Fatal("agent kept working for a worker that is gone")
	}
	if err := <-thinking; err != nil {
		t.Fatal("a silent model was given up", err)
	}
	waiting := ask(worker, "agent leaves")
	<-started
	agent.nc.Close()
	select {
	case err := <-waiting:
		if !errors.Is(err, errLostAgent) {
			t.Fatal("unexpected end", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("worker waited for an agent that is gone")
	}
}
