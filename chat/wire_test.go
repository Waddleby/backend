package chat

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const commandID = "977cb32f-27fb-46e4-be3a-8f54d028ed92"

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

// The second subscriber proves the transaction committed. Drop the sending
// connection without reading its acknowledgement, then replay via HTTP.
func retryAcrossTransports(t *testing.T, ctx context.Context, server *httptest.Server, peer *websocket.Conn, page Page) {
	t.Helper()
	conn := openFeed(t, server)
	command := Command{CommandID: commandID, Body: "One"}
	request := `{"id":"c93c9cdb-6b94-456b-a988-46619a101928","method":"chat.send","params":{"commandId":"` + commandID + `","body":"One","chatId":"` + page.ChatID + `","mode":"codex"}}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(request)); err != nil {
		t.Fatal(err)
	}
	expectEvent(t, peer, "changed")
	_ = conn.CloseNow()
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/chat", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Waddleby-Contract", "v1")
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 64))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", page.Tag())
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	var retry Page
	if err != nil || res.StatusCode != 200 || json.Unmarshal(data, &retry) != nil || len(retry.Messages) != 1 || retry.Messages[0].ID != commandID {
		t.Fatal("retry did not return the committed message")
	}
}

func checkActivity(t *testing.T, ctx context.Context, server *httptest.Server, state string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/v1/chat/activity", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Waddleby-Contract", "v1")
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 64))
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	var p Page
	if err != nil || res.StatusCode != 200 || json.Unmarshal(raw, &p) != nil || p.Activity == nil || len(p.Activity.Items) != 1 ||
		p.Activity.Items[0].State != state || p.Activity.Items[0].ID != commandID || p.Activity.BackgroundRuns != 0 ||
		bytes.Contains(raw, []byte("One")) || bytes.Contains(raw, []byte("First reply")) {
		t.Fatalf("activity %s: %s %v", state, raw, err)
	}
	conn := openFeed(t, server)
	defer func() { _ = conn.CloseNow() }()
	requestID := newID()
	if err = conn.Write(ctx, websocket.MessageText, []byte(`{"id":"`+requestID+`","method":"activity.list","params":{}}`)); err != nil {
		t.Fatal(err)
	}
	kind, data, err := conn.Read(ctx)
	var envelope struct {
		ID     string         `json:"id"`
		Result jsontext.Value `json:"result"`
	}
	if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &envelope) != nil || envelope.ID != requestID || !bytes.Equal(raw, envelope.Result) {
		t.Fatalf("activity mismatch %s %s %v", raw, data, err)
	}
}
