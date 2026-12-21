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
	case "chat.send", "work.change", "memory.change", "file.put", "push.register":
		return true
	}
	return false
}

// The request ID correlates a response on this connection. Only commandId
// identifies a durable send, including retries on another transport.
func (s *Server) respond(parent context.Context, req socketRequest) (_ []byte, responseErr error) {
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
	case "trace.get", "sources.list", "investigation.get", "document.get", "records.list", "decisions.list", "lab.review", "usage.summary", "apps.list", "activity.list", "plan.today", "chat.history", "push.register":
	default:
		op = "socket_invalid"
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
	case "trace.get", "sources.list", "investigation.get":
		var params struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(req.Params, &params, json.RejectUnknownMembers(true)) != nil || !chat.ValidID(params.ID) {
			return fail("invalid_window")
		}
		switch req.Method {
		case "trace.get":
			page, err = s.store.Trace(ctx, params.ID)
		case "investigation.get":
			page, err = s.store.ReviewParts(ctx, params.ID)
		default:
			page, err = s.store.Sources(ctx, params.ID)
		}
	case "document.get":
		var params struct {
			Rev int64  `json:"rev,omitempty"`
			ID  string `json:"id"`
		}
		if json.Unmarshal(req.Params, &params, json.RejectUnknownMembers(true)) != nil || !chat.ValidID(params.ID) {
			return fail("invalid_window")
		}
		page, err = s.store.DocumentAt(ctx, params.ID, params.Rev)
	case "records.list":
		var q chat.RecordQuery
		if json.Unmarshal(req.Params, &q, json.RejectUnknownMembers(true)) != nil {
			return fail("invalid_window")
		}
		page, err = s.store.Records(ctx, q)
	case "decisions.list":
		var params map[string]string
		if json.Unmarshal(req.Params, &params) != nil || params == nil || len(params) > 0 && (len(params) != 1 || !chat.ValidID(params["before"])) {
			return fail("invalid_window")
		}
		page, err = s.store.Decisions(ctx, params["before"])
	case "lab.review":
		var p struct {
			Days   int    `json:"days"`
			Before string `json:"before,omitempty"`
		}
		if json.Unmarshal(req.Params, &p, json.RejectUnknownMembers(true)) != nil {
			return fail("invalid_window")
		}
		page, err = s.store.DecisionLab(ctx, p.Days, p.Before)
	case "usage.summary":
		var params struct {
			Days int `json:"days"`
		}
		if json.Unmarshal(req.Params, &params, json.RejectUnknownMembers(true)) != nil || params.Days != 1 && params.Days != 7 && params.Days != 30 {
			return fail("invalid_window")
		}
		page, err = s.store.Usage(ctx, params.Days)
	case "apps.list", "activity.list", "plan.today":
		var params map[string]jsontext.Value
		if json.Unmarshal(req.Params, &params) != nil || params == nil || len(params) != 0 {
			return fail("invalid_window")
		}
		switch req.Method {
		case "apps.list":
			page, err = s.store.Apps(ctx)
		case "plan.today":
			page, err = s.store.Today(ctx)
		default:
			page, err = s.store.Activity(ctx)
		}
	case "chat.history":
		var params map[string]jsontext.Value
		if json.Unmarshal(req.Params, &params) != nil || params == nil {
			return fail("invalid_window")
		}
		values := make(map[string]int64, len(params))
		var scope string
		for key, raw := range params {
			if key == "scope" {
				if json.Unmarshal(raw, &scope) != nil || !chat.ValidID(scope) {
					return fail("invalid_window")
				}
				continue
			}
			var n int64
			if raw.Kind() != '0' || json.Unmarshal(raw, &n) != nil {
				return fail("invalid_window")
			}
			values[key] = n
		}
		window, ok := validateWindow(values)
		window.Scope = scope
		if !ok || scope != "" && !window.Workspace {
			return fail("invalid_window")
		}
		page, err = s.historyWithApprovals(ctx, window)
	case "push.register":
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
		return fail("unknown_method")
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
