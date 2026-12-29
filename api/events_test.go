package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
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

func expectEvent(t *testing.T, conn *websocket.Conn, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	kind, data, err := conn.Read(ctx)
	if err != nil || kind != websocket.MessageText || string(data) != want {
		t.Fatalf("expected %s, got %q, error %v", want, data, err)
	}
}

// fakeSessions knows one browser session.
type fakeSessions struct {
	key            string
	locked         atomic.Bool
	touches, heard atomic.Int32
	call           atomic.Value // Set while only this call keeps the session open.
	ended          chan struct{}
	withdrawn      chan struct{}
}

func (f *fakeSessions) WebSession(key string, touch bool) (bool, chat.CallRef) {
	if f.locked.Load() || key != f.key {
		return false, chat.CallRef{}
	}
	if touch {
		f.touches.Add(1)
	}
	call, _ := f.call.Load().(chat.CallRef)
	return true, call
}
func (f *fakeSessions) Heard(string, chat.CallRef)   { f.heard.Add(1) }
func (f *fakeSessions) Ended(string) <-chan struct{} { return f.ended }
func (f *fakeSessions) Withdrawn() <-chan struct{}   { return f.withdrawn }

func TestWebSessionSocket(t *testing.T) {
	s := New(&chat.Store{})
	s.Metrics = telemetry.New("api", io.Discard)
	web := &fakeSessions{key: "test-session"}
	s.Web = web
	touches, locked := &web.touches, &web.locked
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
	// Only a call keeps the session open now. The store is empty, so whatever
	// gets past the check fails differently.
	const inCall = "581d61d3-a22b-47e4-9b27-d76e2475ba46"
	running := chat.CallRef{ID: "0b1c5c0e-6f0d-4c35-9d5b-1f2f6c1c8a10", Chat: inCall}
	web.call.Store(running)
	for _, method := range []string{"chat.send", "work.change", "memory.change", "file.get", "prompt.get", "records.list", "chat.history"} {
		if got := request(method); !strings.Contains(got, `"sign_in_again"`) {
			t.Fatal("an unattended page reached", method, got)
		}
	}
	for path, allowed := range map[string]bool{
		"POST /v1/chat/calls": true, "GET /v1/chat?scope=" + inCall + "&limit=0": true,
		"GET /v1/chat?scope=" + inCall + "&before=9": false, "GET /v1/chat?limit=60": false, "GET /v1/chat/today": false,
		"POST /v1/chat/prompts": false, "POST /v1/chat": false, "POST /v1/chat/voice": false, "POST /v1/chat/voice/settings": false,
	} {
		verb, target, _ := strings.Cut(path, " ")
		req := httptest.NewRequest(verb, target, strings.NewReader("no JSON"))
		req.Header.Set("Authorization", "Bearer test-session")
		req.Header.Set("X-Waddleby-Contract", "v1")
		rec := httptest.NewRecorder()
		s.Handler(strings.Repeat("a", 64)).ServeHTTP(rec, req)
		if refused := rec.Code == 401 && strings.Contains(rec.Header().Get("WWW-Authenticate"), "insufficient_user_authentication"); refused == allowed || !allowed && !refused {
			t.Fatal("unattended page", path, rec.Code, rec.Body)
		}
	}
	// No other call and no other chat takes a transcript.
	for _, r := range []chat.CallRecord{
		{ID: inCall, ChatID: inCall}, {ID: running.ID, ChatID: running.ID}, {ID: running.ID, ChatID: inCall, TopicID: running.ID},
	} {
		r.Turns = []chat.CallTurn{}
		body, _ := json.Marshal(r)
		req := httptest.NewRequest("POST", "/v1/chat/calls", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-session")
		req.Header.Set("X-Waddleby-Contract", "v1")
		rec := httptest.NewRecorder()
		s.Handler(strings.Repeat("a", 64)).ServeHTTP(rec, req)
		if rec.Code != 401 || !strings.Contains(rec.Body.String(), "sign_in_again") {
			t.Fatal("an unattended page wrote another transcript", rec.Code, r)
		}
	}
	if !running.Owns(chat.CallRecord{ID: running.ID, ChatID: inCall}) {
		t.Fatal("the transcript of the call itself is refused")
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
