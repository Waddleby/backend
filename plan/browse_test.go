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

// Such a reference looked like a booking number to the owner.
func TestBrowseReferences(t *testing.T) {
	page := "- text: Saved. Your code is e77 [ref=f3e10]\n- button \"Renew\" [ref=e77]"
	request := turn.Request{Browse: true, Long: true, Role: turn.Jay, History: []turn.Line{{Author: "owner", Body: "Task: Renew"}}, Act: func(turn.BrowserAction) (turn.BrowserView, error) {
		return turn.BrowserView{URL: "https://library.example/", Page: page}, nil
	}}
	calls := []response{call("1", "read_page", `{}`), call("2", "report", `{"text":"Renewed (reference: f3e10), code e77."}`), call("3", "report", `{"text":"Renewed, code e77."}`)}
	a, err := browse(t.Context(), request, nil, inference.Options{}, func(context.Context, obj, func(string) error) (response, error) {
		next := calls[0]
		calls = calls[1:]
		return next, nil
	}, false, "key")
	if err != nil || len(calls) != 0 || !strings.Contains(a.Final, "Renewed, code e77.") {
		t.Fatal(a.Final, len(calls), err)
	}
}
