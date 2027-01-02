package bus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

// Keep the WebSocket open while its API loses and restores the NATS link.
func TestReconnectWithOpenSocket(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("run deploy/chat-test.sh")
	}
	password, err := os.ReadFile("/run/secrets/bus_api")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Connect("nats://nats:4222", "api", string(password))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	store := &chat.Store{}
	srv := api.New(store)
	if err := b.Attach(store.Invalidate, srv.Preview); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 64)
	server := httptest.NewServer(srv.Handler(token))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL+"/v1/chat/socket", &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Waddleby-Contract": {"v1"}, "Authorization": {"Bearer " + token}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	read := func() string {
		t.Helper()
		_, frame, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(frame)
	}
	if read() != "ready" {
		t.Fatal("socket not ready")
	}
	srv.Preview("pending", "", turn.Progress{Phase: turn.Reading, Activity: turn.ReadsMail})
	if !strings.Contains(read(), `"phase":"reading","activity":"mail"`) {
		t.Fatal("missing initial preview")
	}
	if err := b.nc.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	events := map[string]bool{read(): true, read(): true}
	if !events["changed"] || !events[`{"event":"chat.preview.clear"}`] {
		t.Fatal("missed catch-up after reconnect", events)
	}

	// The API can stay connected while a worker misses its SQL commit hint.
	password, err = os.ReadFile("/run/secrets/bus_worker")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := Connect("nats://nats:4222", "worker", string(password))
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if err := worker.Attach(func() {}, nil); err != nil {
		t.Fatal(err)
	}
	worker.progress(Preview+"ending", turn.Progress{Phase: turn.Writing, Activity: turn.ReadsCalendar})
	if !strings.Contains(read(), `"phase":"writing","activity":"calendar"`) {
		t.Fatal("missing worker preview")
	}
	if err := worker.nc.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	events = map[string]bool{read(): true, read(): true}
	if !events["changed"] || !events[`{"event":"chat.preview.clear"}`] {
		t.Fatal("missed catch-up after worker reconnect", events)
	}
}

func TestGatewayBus(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("run deploy/chat-test.sh")
	}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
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
	gateway := open("gateway")
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- gateway.ServeGateway(ctx, func(_ context.Context, scope turn.Scope, query turn.ToolQuery) (turn.ToolResult, error) {
			if !scope.Scheduled || query.Action != "list_mcp_tools" {
				return turn.ToolResult{}, turn.GatewayFailure("denied")
			}
			return turn.ToolResult{Text: "[]"}, nil
		}, func() { close(ready) })
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-done:
		t.Fatal(err)
	}
	worker := open("worker")
	out, err := worker.Gateway(ctx, turn.Scope{Scheduled: true}, turn.ToolQuery{Action: "list_mcp_tools"})
	if err != nil || out.Text != "[]" {
		t.Fatal("scoped gateway failed", err)
	}
	// The quick check runs next to it, with replies that only the worker reads.
	go func() {
		_ = gateway.ServeTriage(ctx, func(_ context.Context, b triage.Batch) (triage.Result, error) {
			return triage.Result{Answers: map[string]triage.Answer{triage.Name(0): {Choice: "wake"}}, Tokens: len(b.Items)}, nil
		})
	}()
	var votes triage.Result
	for ctx.Err() == nil && votes.Tokens == 0 {
		try, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		votes, err = worker.Decide(try, triage.Batch{Items: []triage.Item{{Text: "fixture"}}})
		cancel()
	}
	if votes.Tokens != 1 || votes.Answers[triage.Name(0)].Choice != "wake" {
		t.Fatal("the quick check has no answer", err)
	}
	// Losing a client mid-request must cancel the corresponding handler.
	api := open("api")
	started, canceled := make(chan struct{}), make(chan struct{})
	controlReady, controlDone := make(chan struct{}), make(chan error, 1)
	go func() {
		controlDone <- gateway.ServeLane(ctx, Control, func(call context.Context, op string, _ []byte) ([]byte, error) {
			switch op {
			case "stale":
				return nil, chat.ErrWorkChanged
			case "failure":
				return nil, errors.New("internal diagnostic")
			}
			close(started)
			<-call.Done()
			close(canceled)
			return nil, call.Err()
		}, func() { close(controlReady) })
	}()
	select {
	case <-controlReady:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-controlDone:
		t.Fatal(err)
	}
	for op, want := range map[string]error{"stale": chat.ErrWorkChanged, "failure": ErrUnavailable} {
		if _, err := api.Call(ctx, Control, op, nil); !errors.Is(err, want) {
			t.Fatalf("%s returned %v", op, err)
		}
	}
	client, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := api.Call(client, Control, "groups", nil)
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	if err := <-result; err != context.Canceled {
		t.Fatal("unexpected cancellation result", err)
	}
	select {
	case <-canceled:
		if ctx.Err() != nil {
			t.Fatal("cancellation only arrived at the deadline")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stop()
	if err := <-controlDone; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
