package plan

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

func call(id, name, arguments string) response {
	return response{Model: model, ID: "r" + id, Usage: usage{Total: 10, Input: 8, Output: 2}, Output: []json.RawMessage{raw(obj{"type": "function_call", "name": name, "call_id": id, "arguments": arguments})}}
}

func TestBrowseAlone(t *testing.T) {
	request := turn.Request{Browse: true, Long: true, Alone: true, Role: turn.Jay, History: []turn.Line{{Author: "owner", Body: "Task: Price in June"}}, Act: func(turn.BrowserAction) (turn.BrowserView, error) { return turn.BrowserView{}, nil }}
	for name, arguments := range map[string]string{"request_form": `{"button":"e4","text":"Book"}`, "ask_owner": `{"question":"Which?"}`, "hand_over": `{"reason":"Pay","text":"x"}`, "ask_fact": `{"question":"How many?"}`} {
		_, err := browse(t.Context(), request, nil, inference.Options{}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
			if tools := string(raw(p["tools"])); strings.Contains(tools, name) || !strings.Contains(tools, "navigate") {
				t.Error("tools", tools)
			}
			return call("1", name, arguments), nil
		}, false, "key")
		if err == nil {
			t.Error("research could use", name)
		}
	}
	if !strings.Contains(string(raw(browserTools)), "request_form") {
		t.Error("the owner's own jobs lost their tools")
	}
}
