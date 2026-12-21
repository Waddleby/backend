package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/turn"
)

func TestPhaseOnlyAndMidTurnReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := New(&chat.Store{})
	server := httptest.NewServer(srv.Handler(strings.Repeat("a", 64)))
	defer server.Close()
	connect := func() *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.Dial(ctx, server.URL+"/v1/chat/socket", &websocket.DialOptions{
			HTTPHeader: http.Header{"X-Waddleby-Contract": {"v1"}, "Authorization": {"Bearer " + strings.Repeat("a", 64)}, "X-Waddleby-Stream": {"1"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		expectEvent(t, conn, "ready")
		return conn
	}
	check := func(conn *websocket.Conn, want string) {
		t.Helper()
		_, raw, err := conn.Read(ctx)
		var event map[string]string
		if err != nil || json.Unmarshal(raw, &event) != nil || event["text"] != "" || event["phase"] != want || event["replyTo"] != commandID || event["event"] != "chat.preview" {
			t.Fatalf("preview got %s, %v", raw, err)
		}
	}

	withoutPreview := openFeed(t, server)
	first := connect()
	srv.Preview(commandID, "", turn.Reading)
	_, raw, err := first.Read(ctx)
	var update map[string]string
	if err != nil || json.Unmarshal(raw, &update) != nil || update["event"] != "chat.preview" || update["phase"] != "reading" || update["text"] != "" {
		t.Fatalf("progress %s: %v", raw, err)
	}
	srv.preview.update(commandID, "Hi", "")
	srv.Preview(commandID, "", turn.Writing)
	check(first, "writing")
	_ = first.CloseNow()
	second := connect()
	check(second, "writing")
	srv.preview.update(commandID, "Hi 👋", "")
	srv.Preview(commandID, "", turn.Finishing)
	check(second, "finishing")
	srv.preview.update("", "", "")
	expectEvent(t, second, `{"event":"chat.preview.clear"}`)
	srv.store.Invalidate()
	expectEvent(t, withoutPreview, "changed")
}

func TestInvalidPreviewDropped(t *testing.T) {
	var p preview
	p.update("id", "private partial text", "")
	if frames, _ := p.snapshot(map[string]string{}); len(frames) > 0 {
		t.Fatal("invalid preview published")
	}
}
