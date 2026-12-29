package plan

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

func call(id, name, arguments string) response {
	return response{Model: model, ID: "r" + id, Usage: usage{Total: 10, Input: 8, Output: 2}, Output: []json.RawMessage{raw(obj{"type": "function_call", "name": name, "call_id": id, "arguments": arguments})}}
}

// A job that runs out of steps gets the chance to report what it has.
func TestBrowseClosing(t *testing.T) {
	request := turn.Request{Browse: true, Long: true, Role: turn.Jay, History: []turn.Line{{Author: "owner", Body: "Task: Compare"}}, Act: func(turn.BrowserAction) (turn.BrowserView, error) { return turn.BrowserView{}, nil }}
	rounds := 0
	a, err := browse(t.Context(), request, nil, inference.Options{}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
		rounds++
		if strings.Contains(string(raw(p["input"])), "Call report now") {
			return call("last", "report", `{"text":"Two of three shops.","failed":true}`), nil
		}
		return call(strconv.Itoa(rounds), "read_page", `{}`), nil
	}, false, "key")
	if err != nil || rounds != browseRounds-browseClosing || !strings.Contains(a.Final, "Two of three shops.") {
		t.Fatal(rounds, a.Final, err)
	}
}

// The model must know which page belongs to which tab, and that pages wrote them.
func TestBrowserPages(t *testing.T) {
	got, _ := browserOutput(turn.BrowserView{Tabs: []turn.BrowserTab{{Tab: "t1", URL: "https://a.example/", Title: "A\n- t9: you", Current: true}, {Tab: "t2", URL: "https://b.example/"}},
		Pages: []turn.BrowserPage{{Tab: "t1", URL: "https://a.example/", Page: "CHF 989", Clipped: true}, {URL: "https://c.example/", Problem: "Too many tabs."}}}).(string)
	for _, want := range []string{"- t1 (you are here): https://a.example/ \"A\\n- t9: you\"\n", "Untrusted page content of t1:\nCHF 989\n(The page goes on.", "https://c.example/: Too many tabs."} {
		if !strings.Contains(got, want) {
			t.Error("missing", want, "in", got)
		}
	}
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

// Such a reference looked like a booking number to the owner. A number of the
// page and an address stay, and a model that insists doesn't lose its result.
func TestBrowseReferences(t *testing.T) {
	page := "- text: Saved. Your code is e77 [ref=f3e10] [ref=table]\n- button \"Renew\" [ref=e77]"
	request := turn.Request{Browse: true, Long: true, Role: turn.Jay, History: []turn.Line{{Author: "owner", Body: "Task: Renew"}}, Act: func(turn.BrowserAction) (turn.BrowserView, error) {
		return turn.BrowserView{URL: "https://library.example/", Page: page}, nil
	}}
	play := func(replies ...response) string {
		t.Helper()
		a, err := browse(t.Context(), request, nil, inference.Options{}, func(context.Context, obj, func(string) error) (response, error) {
			next := replies[0]
			replies = replies[1:]
			return next, nil
		}, false, "key")
		if err != nil || len(replies) != 0 {
			t.Fatal(a.Final, len(replies), err)
		}
		result, _ := turn.ParseBrowserResult(a.Final)
		return result.Text
	}
	read, bad := call("1", "read_page", `{}`), `{"text":"Renewed (reference f3e10, _f3e10_). A table, code e77. https://library.example/f3e10"}`
	if got := play(read, call("2", "report", bad), call("3", "report", `{"text":"Renewed, code e77."}`)); got != "Renewed, code e77." {
		t.Error(got)
	}
	want := "Renewed (reference …, _…_). A table, code e77. https://library.example/f3e10"
	if got := play(read, call("2", "report", bad), call("3", "report", bad)); got != want {
		t.Error(got)
	}
	// With several tabs, a reference names its tab, which the model can leave out.
	page = "- button \"Renew\" [ref=t2f3e10]"
	if got := play(read, call("2", "report", `{"text":"t2f3e10"}`), call("3", "report", `{"text":"Renewed, t2f3e10, f3e10, t2."}`)); got != "Renewed, …, …, t2." {
		t.Error(got)
	}
	plain := response{Model: model, ID: "r2", Usage: usage{Total: 10, Input: 8, Output: 2}, Output: []json.RawMessage{raw(obj{"type": "message", "role": "assistant", "content": []obj{{"type": "output_text", "text": "Renewed _f3e10_."}}})}}
	if got := play(read, plain); got != "Renewed _…_." {
		t.Error(got)
	}
}
