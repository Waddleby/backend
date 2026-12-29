package bus

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// fill gives every field a value, so a field that gets lost shows.
func fill(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		for _, field := range v.Fields() {
			fill(t, field)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0))
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Uint8:
		v.SetUint(7)
	default:
		t.Fatal("fill in a value for", v.Type())
	}
}

// The agent runs in another process than the worker. What one of them writes
// into an action or a page has to reach the other.
func TestBrowserRequest(t *testing.T) {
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
	var action, got turn.BrowserAction
	var view, back turn.BrowserView
	fill(t, reflect.ValueOf(&action).Elem())
	fill(t, reflect.ValueOf(&view).Elem())
	ready := make(chan struct{})
	go func() {
		_ = agent.Serve(ctx, 1, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error) (turn.Answer, error) {
			var err error
			back, err = r.Act(action)
			return turn.Answer{Final: "Done."}, err
		}, func() { close(ready) })
	}()
	<-ready
	_, err := worker.Turn(ctx, turn.Request{Browse: true, Long: true, Role: turn.Jay, History: []turn.Line{{Author: "owner", Body: "Task: Look"}}, Act: func(a turn.BrowserAction) (turn.BrowserView, error) {
		got = a
		return view, nil
	}}, nil, nil)
	if err != nil || !reflect.DeepEqual(got, action) || !reflect.DeepEqual(back, view) {
		t.Fatalf("%v\nsent %+v\ngot  %+v\nsent %+v\ngot  %+v", err, action, got, view, back)
	}
}
