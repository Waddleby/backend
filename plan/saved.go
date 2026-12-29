package plan

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// observed reports every request of an evaluation, including failed ones.
func observed(send transport, socket bool, report func(inference.Exchange)) transport {
	return func(ctx context.Context, p obj, emit func(string) error) (response, error) {
		started := time.Now()
		res, err := send(ctx, p, emit)
		x := inference.Exchange{Started: started, Socket: socket, Model: res.Model, Tier: res.Tier, MS: time.Since(started).Milliseconds(),
			Input: res.Usage.Input, Cached: res.Usage.Details.Cached, Output: res.Usage.Output, Reasoning: res.Usage.Spent.Reasoning}
		if !res.firstOutput.IsZero() {
			x.FirstMS = max(1, res.firstOutput.Sub(started).Milliseconds())
		}
		for _, raw := range res.Output {
			var it item
			if json.Unmarshal(raw, &it) == nil && it.Type == "function_call" {
				args := jsontext.Value(it.Arguments)
				if !args.IsValid() {
					args, _ = json.Marshal(it.Arguments)
				}
				x.Calls = append(x.Calls, inference.Call{Tool: it.Name, Args: args})
			}
		}
		if err != nil {
			x.Error = researchFailure(err)
			if ctx.Err() != nil {
				x.Error = researchFailure(ctx.Err())
			}
			if failure, ok := errors.AsType[*providerFailure](err); ok {
				x.Status, x.Error = failure.status, failure.code
			}
		}
		report(x)
		return res, err
	}
}

// Refused returns the provider's own reason, if it gave one.
func Refused(err error) (status int, code string, ok bool) {
	if failure, found := errors.AsType[*providerFailure](err); found {
		return failure.status, failure.code, true
	}
	return 0, "", false
}

// Disconnected tells a broken connection apart from an answer that a turn rejects.
func Disconnected(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, turn.ErrLost) {
		return true
	}
	switch err.Error() {
	case "WS send failed", "WS disconnected", "WS connection failed", "connection to Responses failed", "stream ended before completion",
		"missing completion or usage", "token exchange connection failed", "another sign-in operation is in progress":
		return true
	}
	return false
}

const savedRounds = 16

func savedTools() []obj {
	return []obj{
		browserTool("search_web", "Search the live web. Returns titles, addresses and excerpts.", []string{"query"}, obj{"query": text("Search words", 240)}),
		browserTool("open_page", "Open one address from the search results and read the page.", []string{"url"}, obj{"url": text("Complete address", 2048)}),
	}
}

// savedWeb replaces hosted web search with two functions over saved pages. The
// turn sees the same completed searches and page visits as with the live web,
// within one response.
func savedWeb(send transport, web inference.SavedWeb, socket bool) transport {
	return func(ctx context.Context, p obj, emit func(string) error) (response, error) {
		p = maps.Clone(p)
		delete(p, "include")
		tools, _ := p["tools"].([]obj)
		if len(tools) != 1 || tools[0]["type"] != "web_search" {
			return response{}, errors.New("saved pages need plain web research")
		}
		p["tools"] = savedTools()
		input := p["input"].([]any)
		var visits []json.RawMessage
		var used usage
		var first time.Time
		for range savedRounds {
			p["input"] = input
			res, err := send(ctx, p, emit)
			used.Input += res.Usage.Input
			used.Output += res.Usage.Output
			used.Total += res.Usage.Total
			used.Details.Cached += res.Usage.Details.Cached
			used.Spent.Reasoning += res.Usage.Spent.Reasoning
			res.Usage = used
			if first.IsZero() {
				first = res.firstOutput
			}
			res.firstOutput = first
			if err != nil {
				return res, err
			}
			if socket {
				p["previous_response_id"] = res.ID
				input = nil
			}
			done := true
			for _, raw := range res.Output {
				var it item
				if json.Unmarshal(raw, &it) != nil {
					return res, errors.New("invalid model output")
				}
				if !socket {
					input = append(input, raw)
				}
				if it.Type != "function_call" {
					continue
				}
				done = false
				var arg struct{ Query, URL string }
				_ = json.Unmarshal([]byte(it.Arguments), &arg)
				action, value := obj{"type": "search", "query": arg.Query, "queries": []string{arg.Query}}, arg.Query
				kind := "search"
				switch it.Name {
				case "search_web":
				case "open_page":
					kind, value = "open", arg.URL
					action = obj{"type": "open_page", "url": arg.URL}
				default:
					return res, errors.New("unavailable or repeated call")
				}
				out := "Check the arguments."
				if value != "" {
					out = web(kind, value)
					data, _ := json.Marshal(obj{"type": "web_search_call", "id": fmt.Sprintf("saved_%d", len(visits)+1), "status": "completed", "action": action})
					visits = append(visits, data)
				}
				input = append(input, obj{"type": "function_call_output", "call_id": it.CallID, "output": out})
			}
			if done {
				res.Output = append(visits, res.Output...)
				return res, nil
			}
		}
		return response{Model: "", Usage: used, firstOutput: first}, errors.New("model round limit reached")
	}
}
