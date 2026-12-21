package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	"waddleby.local/waddleby/chat"
)

type socketRequest struct {
	ID     string         `json:"id"`
	Method string         `json:"method"`
	Params jsontext.Value `json:"params"`
}

type socketResponse struct {
	ID     string     `json:"id"`
	Result *chat.Page `json:"result,omitempty"`
	Error  string     `json:"error,omitempty"`
}

func decodeSocketRequest(data []byte) (socketRequest, bool) {
	var req socketRequest
	err := json.Unmarshal(data, &req, json.RejectUnknownMembers(true))
	return req, err == nil && chat.ValidID(req.ID)
}

// Match HTTP POST activity. Passive synchronization never extends a browser session.
func (r socketRequest) mutation() bool {
	switch r.Method {
	case "chat.send", "work.change", "memory.change", "file.put":
		return true
	}
	return false
}

// The request ID correlates a response on this connection. Only commandId
// identifies a durable send, including retries on another transport.
func (s *Server) respond(parent context.Context, req socketRequest, browser bool) (_ []byte, responseErr error) {
	op := "socket_read"
	switch req.Method {
	case "chat.send":
		op = "socket_send"
	case "memory.change":
		op = "socket_memory"
	case "work.change":
		op = "socket_work"
	case "file.put", "file.get":
		op = "socket_file"
	case "push.register":
	default:
		if _, ok := readRoutes[req.Method]; !ok {
			op = "socket_invalid"
		}
	}
	span := s.Metrics.Begin(op)
	outcome := "ok"
	defer func() {
		if responseErr != nil {
			outcome = "error"
		}
		span.End(outcome)
	}()
	fail := func(reason string) ([]byte, error) {
		if outcome == "ok" {
			outcome = "invalid"
		}
		return json.Marshal(socketResponse{ID: req.ID, Error: reason})
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	var page chat.Page
	var err error
	switch req.Method {
	case "file.put", "file.get":
		page, err = s.store.FilePart(ctx, req.Params, req.Method == "file.put")
	case "push.register":
		// Match the HTTP device-only route. A browser may manage chat,
		// but its short-lived session cannot change native push delivery.
		if browser {
			outcome = "denied"
			return fail("unauthorized")
		}
		page, err = s.store.RegisterPush(ctx, req.Params)
	case "work.change":
		page, err = s.store.ChangeWork(ctx, req.Params)
	case "memory.change":
		page, err = s.store.ChangeMemory(ctx, req.Params)
	case "chat.send":
		var params struct {
			chat.Command
			ChatID string `json:"chatId"`
			Mode   string `json:"mode"`
		}
		if json.Unmarshal(req.Params, &params, json.RejectUnknownMembers(true)) != nil {
			return fail("invalid_message")
		}
		command, ok := validateCommand(params.Command)
		if !ok {
			return fail("invalid_message")
		}
		if !chat.ValidID(params.ChatID) || params.Mode != chat.ProtocolMode {
			return fail("chat_precondition_required")
		}
		expected := chat.Page{ChatID: params.ChatID, Mode: params.Mode}
		page, err = s.store.Send(ctx, command, expected.Tag())
	default:
		if _, ok := readRoutes[req.Method]; !ok {
			return fail("unknown_method")
		}
		q, e := socketQuery(req)
		if e != nil {
			return fail("invalid_window")
		}
		page, err = s.readPage(ctx, req.Method, q)
	}
	if err != nil {
		code, reason := statusFor(err)
		if code >= 500 {
			outcome = "error"
		}
		return fail(reason)
	}
	return json.Marshal(socketResponse{ID: req.ID, Result: &page})
}
