package bus

import (
	"context"
	"errors"
	"os"
	"strings"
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

// Browser actions of a run travel back to the worker that started it.
func TestBrowserBus(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("run deploy/chat-test.sh")
	}
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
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
	agent, worker := open("agent"), open("worker")
	if err := worker.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	go func() {
		_ = agent.Serve(ctx, 2, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error) (turn.Answer, error) {
			if r.Research {
				if r.Ask == nil {
					return turn.Answer{Final: "no browser"}, nil
				}
				out, err := r.Ask(turn.BrowserTask{Title: "Prices", Goal: "Prices in June"})
				return turn.Answer{Final: out}, err
			}
			v, err := r.Act(turn.BrowserAction{Action: "look", URL: "https://lago.example/"})
			if err != nil || len(v.JPEG) != 384<<10 || len(v.Page) != 40_000 {
				return turn.Answer{}, errors.New("lost the picture")
			}
			if v, err = r.Act(turn.BrowserAction{Action: "read"}); err != nil || !v.Stop {
				return turn.Answer{}, errors.New("did not stop")
			}
			return turn.Answer{Final: turn.BrowserResult{Outcome: "done", Text: "Seen."}.Encode()}, nil
		}, func() { close(ready) })
	}()
	<-ready
	request := turn.Request{Browse: true, Long: true, Role: turn.Jay, History: []turn.Line{{Author: "owner", Body: "Task"}},
		Act: func(a turn.BrowserAction) (turn.BrowserView, error) {
			if a.Action == "look" {
				return turn.BrowserView{JPEG: make([]byte, 384<<10), Page: strings.Repeat("x", 40_000)}, nil
			}
			return turn.BrowserView{}, errors.New("the run is over")
		}}
	a, err := worker.Turn(ctx, request, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := turn.ParseBrowserResult(a.Final); !ok || r.Text != "Seen." {
		t.Fatal(a.Final)
	}
	// Research waits for a page while both sides see that the other is there.
	research := turn.Request{Research: true, Long: true, Browser: true, Role: turn.Kite, History: []turn.Line{{Author: "owner", Body: "Public research brief: June"}},
		Ask: func(q turn.BrowserTask) (string, error) {
			time.Sleep(3 * time.Second)
			return "CHF 240 for " + q.Goal, nil
		}}
	if a, err = worker.Turn(ctx, research, nil, nil); err != nil || a.Final != "CHF 240 for Prices in June" {
		t.Fatal("research", a.Final, err)
	}
	research.Browser = false
	if a, err = worker.Turn(ctx, research, nil, nil); err != nil || a.Final != "no browser" {
		t.Fatal("research got a browser", a.Final, err)
	}
	// A browser job never carries the rights of a conversation.
	request.Tools = true
	if _, err = worker.Turn(ctx, request, nil, nil); err == nil {
		t.Fatal("accepted a browser job with tools")
	}
}
