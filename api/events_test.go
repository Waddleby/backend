package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/chat"
)

func openFeed(t *testing.T, server *httptest.Server) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	options := &websocket.DialOptions{HTTPHeader: http.Header{"X-Waddleby-Contract": {"v1"}, "Authorization": {"Bearer " + strings.Repeat("a", 64)}}}
	conn, _, err := websocket.Dial(ctx, server.URL+"/v1/chat/socket", options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	expectEvent(t, conn, "ready")
	return conn
}

func expectEvent(t *testing.T, conn *websocket.Conn, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	kind, data, err := conn.Read(ctx)
	if err != nil || kind != websocket.MessageText || string(data) != want {
		t.Fatalf("expected %s, got %q, error %v", want, data, err)
	}
}

func TestChatEvents(t *testing.T) {
	srv := New(&chat.Store{})
	server := httptest.NewServer(srv.Handler(strings.Repeat("a", 64)))
	defer server.Close()
	a, b := openFeed(t, server), openFeed(t, server)
	srv.store.Invalidate()
	expectEvent(t, a, "changed")
	expectEvent(t, b, "changed")
	_ = a.CloseNow()
	srv.store.Invalidate()
	expectEvent(t, b, "changed")
	c := openFeed(t, server)
	srv.store.Invalidate()
	expectEvent(t, c, "changed")
	expectEvent(t, b, "changed")
}

func TestShutdownClosesWebSocket(t *testing.T) {
	s := New(&chat.Store{})
	server := httptest.NewServer(s.Handler(strings.Repeat("a", 64)))
	defer server.Close()
	conn := openFeed(t, server)
	done := make(chan struct{})
	go func() { s.Shutdown(); close(done) }()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("shutdown: %v", err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("socket did not exit")
	}
}

func TestWebSessionSocket(t *testing.T) {
	s := New(&chat.Store{})
	s.Metrics = telemetry.New("api", io.Discard)
	var locked atomic.Bool
	var touches atomic.Int32
	s.WebSession = func(key string, touch bool) bool {
		if locked.Load() || key != "test-session" {
			return false
		}
		if touch {
			touches.Add(1)
		}
		return true
	}
	server := httptest.NewServer(s.Handler(strings.Repeat("a", 64)))
	defer server.Close()
	connect := func(session string) *websocket.Conn {
		ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
		defer stop()
		conn, _, err := websocket.Dial(ctx, server.URL+"/v1/chat/socket", &websocket.DialOptions{Subprotocols: []string{browserProtocol}, HTTPHeader: http.Header{"Origin": {server.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		if err = conn.Write(ctx, websocket.MessageText, []byte(session)); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	rejected := func(conn *websocket.Conn) {
		ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
		defer stop()
		_, _, err := conn.Read(ctx)
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("expected session rejection: %v", err)
		}
	}
	rejected(connect("incorrect"))
	conn := connect("test-session")
	expectEvent(t, conn, "ready")
	// Use invalid parameters to exercise the authenticated transport without a database.
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	request := func(method string) string {
		t.Helper()
		raw := `{"id":"581d61d3-a22b-47e4-9b27-d76e2475ba46","method":"` + method + `","params":{"unknown":true}}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		_, reply, err := conn.Read(ctx)
		if err != nil || !strings.Contains(string(reply), `"error"`) {
			t.Fatalf("unexpected %s response: %s %v", method, reply, err)
		}
		return string(reply)
	}
	if got := request("push.register"); !strings.Contains(got, `"error":"unauthorized"`) {
		t.Fatal("browser push request reached validation", got)
	}
	req := httptest.NewRequest("POST", "/v1/chat/push", nil)
	req.Header.Set("Authorization", "Bearer test-session")
	req.Header.Set("X-Waddleby-Contract", "v1")
	rec := httptest.NewRecorder()
	s.Handler(strings.Repeat("a", 64)).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || touches.Load() != 0 {
		t.Fatal("browser push changed session state", rec.Code, touches.Load())
	}
	request("chat.history")
	if touches.Load() != 0 {
		t.Fatal("passive synchronization extended the session")
	}
	request("chat.send")
	if touches.Load() != 1 {
		t.Fatal("owner activity did not refresh the session")
	}
	locked.Store(true)
	s.store.Invalidate()
	rejected(conn)
	s.Shutdown()
	out := httptest.NewRecorder()
	s.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	data := out.Body.String()
	if !strings.Contains(data, "waddleby_operations_total{operation=\"socket\",outcome=\"denied\"} 2\n") || strings.Contains(data, "waddleby_operations_total{operation=\"socket\",outcome=\"closed\"}") {
		t.Fatal("expected one denial for each rejected session")
	}
}
