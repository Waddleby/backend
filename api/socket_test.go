package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/chat"
)

func TestInvalidSocketRequests(t *testing.T) {
	server := httptest.NewServer(New(&chat.Store{}).Handler(strings.Repeat("a", 64)))
	defer server.Close()
	conn := openFeed(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, test := range []struct{ method, params, reason string }{
		{"chat.history", `{"before":3,"after":0}`, "invalid_window"},
		{"chat.history", `{"before":null}`, "invalid_window"},
		{"chat.history", `{"limit":101}`, "invalid_window"},
		{"chat.history", `{"after":-1}`, "invalid_window"},
		{"chat.history", `{"workspaceTag":""}`, "invalid_window"},
		{"chat.history", `{"workspaceTag":7}`, "invalid_window"},
		{"document.get", `{"id":"` + commandID + `","rev":0}`, "invalid_window"},
		{"document.get", `{"id":"` + commandID + `","rev":null}`, "invalid_window"},
		{"document.get", `{"id":"` + commandID + `","rev":"1"}`, "invalid_window"},
		{"trace.get", `{"id":"` + commandID + `","extra":1}`, "invalid_window"},
		{"prompt.get", `{"id":"invalid"}`, "invalid_window"},
		{"prompt.decide", `{"commandId":"` + commandID + `","decisions":[{"id":"` + commandID + `","action":"approve"}]}`, "unknown_method"},
		{"chat.send", `{"commandId":"` + commandID + `","body":" "}`, "invalid_message"},
		{"chat.send", `{"commandId":"` + commandID + `","body":"hi","audio":true}`, "invalid_message"},
		{"chat.send", `{"commandId":"` + commandID + `","body":"hi"}`, "chat_precondition_required"},
		{"memory.change", `{}`, "invalid_memory"},
		{"memory.change", `{"chatId":"` + commandID + `","id":"` + commandID + `","action":"forget","version":1,"body":"ignored"}`, "invalid_memory"},
		{"push.register", `{}`, "invalid_work"},
		{"other", `{}`, "unknown_method"},
	} {
		req := `{"id":"` + commandID + `","method":"` + test.method + `","params":` + test.params + `}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(req)); err != nil {
			t.Fatal(err)
		}
		expectEvent(t, conn, `{"id":"`+commandID+`","error":"`+test.reason+`"}`)
	}
}
