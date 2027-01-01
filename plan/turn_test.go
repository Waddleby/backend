package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

func example() turn.Request {
	return turn.Request{Role: turn.Pip, Interactive: true, Tools: true, History: []turn.Line{{Author: "owner", Body: "Hello"}}}
}
func answer(text string) response {
	return response{Model: model, ID: "example", Usage: usage{Total: 50, Input: 43, Output: 7}, Output: []json.RawMessage{raw(obj{"type": "message", "content": []obj{{"type": "output_text", "text": text}}})}}
}
func TestSteerBeforeAction(t *testing.T) {
	updates := make(chan turn.Update, 1)
	calls := 0
	var shown string
	trace := &inference.Trace{}
	send := func(ctx context.Context, p obj, emit func(string) error) (response, error) {
		calls++
		if calls == 1 {
			updates <- turn.Update{Seq: 4, Body: "Please stop."}
			if e := emit("Stale"); e != nil {
				t.Fatal(e)
			}
			r := answer("stale")
			r.Output = []json.RawMessage{raw(obj{"type": "function_call", "name": "create_topic", "call_id": "a", "arguments": "{}"})}
			return r, nil
		}
		seen := make(map[string]bool)
		for _, name := range trace.Offered {
			if seen[name] {
				t.Fatalf("duplicate tool after steering: %s", name)
			}
			seen[name] = true
		}
		if !seen["create_topic"] {
			t.Fatal("steering lost the current tool catalog")
		}
		if !strings.Contains(string(raw(p["input"])), "Please stop.") || p["previous_response_id"] != nil {
			t.Fatal("stale context")
		}
		return answer("Stopped"), emit("Stopped")
	}
	a, e := run(t.Context(), example(), updates, func(d string) error { shown += d; return nil }, inference.Options{Trace: trace}, send, true, "scope")
	for _, step := range a.Steps {
		if !step.Valid() {
			t.Fatal("invalid debug step", step)
		}
	}
	if e != nil || calls != 2 || len(a.Accepted) != 1 || a.Accepted[0] != 4 || a.Final != "Stopped" || shown != "Stopped" || len(a.Proposals) != 0 || a.Metrics.Tokens != 100 {
		t.Fatal(a, e)
	}
}

// A message that arrives while the turn works joins it: nothing is read twice,
// and nothing that was decided without the message is done.
func TestSteerWhileWorking(t *testing.T) {
	call := func(id, name string, args obj) json.RawMessage {
		return raw(obj{"type": "function_call", "name": name, "call_id": id, "arguments": string(raw(args))})
	}
	mail := func(id, tool string) json.RawMessage {
		return call(id, "call_mcp_tool", obj{"account": "mail", "tool": tool, "arguments": "{}"})
	}
	topic := call("topic", "create_topic", obj{"title": "Move", "background": "none"})
	update := turn.Update{Seq: 4, Body: "The second one, please."}
	for _, tc := range []struct {
		name     string
		during   int // the step being written when the message arrives, 0 for the first read
		call     bool
		steps    [][]json.RawMessage
		reads    []string
		final    string
		requests int
		seenBy   int // the request that holds the message
		contains string
		note     bool
	}{
		{name: "while reading", steps: [][]json.RawMessage{{mail("a", "read")}}, reads: []string{"read"}, final: "Reply 2", requests: 2, seenBy: 2},
		{name: "while reading before a change", steps: [][]json.RawMessage{{mail("a", "read"), mail("b", "send")}}, reads: []string{"read"}, final: "Reply 2", requests: 2, seenBy: 2},
		{name: "a report", note: true, steps: [][]json.RawMessage{{mail("a", "read")}}, reads: []string{"read"}, final: "Reply 2", requests: 2, seenBy: 2, contains: "The owner did not write it"},
		{name: "while writing the reply", during: 2, steps: [][]json.RawMessage{{mail("a", "read")}}, reads: []string{"read"}, final: "Reply 3", requests: 3, seenBy: 3},
		{name: "while deciding on a change", during: 2, steps: [][]json.RawMessage{{mail("a", "read")}, {topic, mail("b", "send"), mail("c", "other")}}, reads: []string{"read", "other"}, final: "Reply 3", requests: 3, seenBy: 3, contains: "create_topic"},
		{name: "after an earlier change", during: 2, steps: [][]json.RawMessage{{topic}}, final: "Reply 3", requests: 3, seenBy: 3, contains: "create_topic"},
		{name: "in a call", during: 2, call: true, steps: [][]json.RawMessage{{mail("a", "read")}}, reads: []string{"read"}, final: "Reply 2", requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := update
			update.Note = tc.note
			updates := make(chan turn.Update, 1)
			var state sync.Mutex
			var reads []string
			r := example()
			r.MCP, r.Context, r.Call = true, true, tc.call
			r.Lookup = func(turn.SnapshotQuery) (turn.SnapshotPage, error) { return turn.SnapshotPage{}, nil }
			r.Invoke = func(q turn.ToolQuery) (string, error) {
				state.Lock()
				defer state.Unlock()
				if q.Tool == "send" && q.Ahead {
					return "", turn.OutOfTurn
				}
				reads = append(reads, q.Tool)
				if tc.during == 0 {
					updates <- update
				}
				return "Two letters.", nil
			}
			round := 0
			a, err := run(t.Context(), r, updates, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
				round++
				input := string(raw(p["input"]))
				if got := strings.Contains(input, update.Body); got != (round == tc.seenBy) {
					t.Errorf("request %d holds the message: %v", round, got)
				}
				if round == tc.seenBy && !strings.Contains(input, tc.contains) {
					t.Errorf("request %d does not name the dropped change", round)
				}
				if round == tc.during {
					updates <- update
				}
				res := answer(fmt.Sprintf("Reply %d", round))
				if round <= len(tc.steps) {
					res.Output = tc.steps[round-1]
				}
				return res, nil
			}, true, "x")
			slices.Sort(reads)
			slices.Sort(tc.reads)
			if err != nil || a.Final != tc.final || round != tc.requests || !slices.Equal(reads, tc.reads) || len(a.Proposals) != 0 || (len(a.Accepted) == 1) != (tc.seenBy > 0) {
				t.Fatal(a.Final, round, reads, len(a.Proposals), a.Accepted, err)
			}
		})
	}
}

// Reads of one step run together. A change waits for its turn in the order.
func TestReadsTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var state sync.Mutex
		var done []string
		running, most := 0, 0
		r := example()
		r.MCP, r.Context = true, true
		r.Lookup = func(turn.SnapshotQuery) (turn.SnapshotPage, error) { return turn.SnapshotPage{}, nil }
		r.Invoke = func(q turn.ToolQuery) (string, error) {
			if q.Tool == "send" && q.Ahead {
				return "", turn.OutOfTurn
			}
			state.Lock()
			running++
			most = max(most, running)
			state.Unlock()
			time.Sleep(time.Second)
			state.Lock()
			defer state.Unlock()
			running--
			done = append(done, q.Tool)
			return "Result of " + q.Tool, nil
		}
		var step []json.RawMessage
		for _, c := range [][2]string{{"a", "one"}, {"a", "send"}, {"a", "two"}, {"a", "three"}, {"a", "four"}, {"b", "five"}} {
			step = append(step, raw(obj{"type": "function_call", "name": "call_mcp_tool", "call_id": c[1], "arguments": string(raw(obj{"account": c[0], "tool": c[1], "arguments": "{}"}))}))
		}
		round, started := 0, time.Now()
		a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
			round++
			res := answer("Done")
			if round == 1 {
				res.Output = step
				return res, nil
			}
			for i, it := range p["input"].([]any) {
				if o := it.(obj); !strings.Contains(string(raw(o["output"])), "Result of "+o["call_id"].(string)) {
					t.Errorf("result %d belongs to another call: %v", i, o)
				}
			}
			return res, nil
		}, true, "x")
		// Three of account a and one of b, then the fourth of a. The change
		// may start once the reads before it are done.
		if err != nil || a.Final != "Done" || len(done) != 6 || most > turn.ReadsAhead+1 || time.Since(started) > 2*time.Second {
			t.Fatal(a.Final, done, most, time.Since(started), err)
		}
	})
}

func TestNoReplayAfterUncertainFailure(t *testing.T) {
	count := 0
	_, err := run(t.Context(), example(), nil, nil, inference.Options{}, func(context.Context, obj, func(string) error) (response, error) {
		count++
		return response{}, errors.New("lost socket")
	}, true, "x")
	if count != 1 || err == nil {
		t.Fatal(count, err)
	}
}

// Someone waits on the phone, so a refusal that came before any work goes back
// to the worker, which asks once more. Everything else stays as it ended.
func TestRefusedCall(t *testing.T) {
	call := example()
	call.Call, call.Difficult = true, true
	fail := func(status int, code string, header ...string) func() error {
		h := http.Header{}
		for i := 0; i < len(header); i += 2 {
			h.Set(header[i], header[i+1])
		}
		return func() error { return problem{Code: code}.fail(status, h) }
	}
	refused := fail(200, "server_is_overloaded")
	read := response{Model: "gpt-6.2-sol", ID: "first", Usage: usage{Total: 9, Input: 8, Output: 1}, Output: []json.RawMessage{
		raw(obj{"type": "function_call", "name": "load_tools", "call_id": "a", "arguments": `{"names":["create_topic"]}`})}}
	for name, tc := range map[string]struct {
		request turn.Request
		first   []response
		last    response
		err     func() error
		after   time.Duration
		again   turn.Problem
	}{
		"refused":           {request: call, err: refused, again: turn.Outage},
		"short wait":        {request: call, err: fail(429, "rate_limit_exceeded", "Retry-After", "1"), again: turn.RateLimit},
		"long wait":         {request: call, err: fail(429, "rate_limit_exceeded", "Retry-After", "20")},
		"long wait in ms":   {request: call, err: fail(429, "slow_down", "Retry-After-Ms", "20000")},
		"asked not to":      {request: call, err: fail(503, "server_is_overloaded", "X-Should-Retry", "false")},
		"slow":              {request: call, err: refused, after: 11 * time.Second},
		"old connection":    {request: call, err: fail(200, "websocket_connection_limit_reached"), again: turn.Outage},
		"lost":              {request: call, err: func() error { return lost("WS disconnected") }},
		"plan limit":        {request: call, err: fail(429, "subscription_sharing_usage_limit_exceeded")},
		"had begun":         {request: call, last: response{firstOutput: time.Now()}, err: refused},
		"had used the plan": {request: call, last: response{Usage: usage{Total: 9, Input: 9}}, err: refused},
		"after a tool":      {request: call, first: []response{read}, err: refused},
		"typed":             {request: example(), err: refused},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sent := 0
				_, err := run(t.Context(), tc.request, nil, nil, inference.Options{}, func(context.Context, obj, func(string) error) (response, error) {
					if sent++; sent <= len(tc.first) {
						return tc.first[sent-1], nil
					}
					time.Sleep(tc.after)
					return tc.last, tc.err()
				}, true, "x")
				if errors.Is(err, turn.ErrOverloaded) != (tc.again != "") || err == nil || sent != len(tc.first)+1 {
					t.Fatal(sent, err)
				}
				// The owner's notice names the real problem.
				if p, _ := turn.Trouble(err); tc.again != "" && p.Problem != tc.again {
					t.Fatal(p.Problem)
				}
			})
		})
	}
}

func TestResearchAndPrivateMode(t *testing.T) {
	r := turn.Request{Role: turn.Kite, Research: true, History: []turn.Line{{Author: "owner", Body: "Research trees"}}}
	send := func(ctx context.Context, p obj, _ func(string) error) (response, error) {
		if string(raw(p["tools"])) != `[{"type":"web_search"}]` {
			t.Fatal("research got private tools")
		}
		x := answer("Source\nhttps://example.org/docs")
		x.Model = p["model"].(string)
		x.Output = append(x.Output, raw(obj{"type": "web_search_call", "id": "s", "status": "completed", "action": obj{"type": "search", "query": "tree biology"}}))
		return x, nil
	}
	a, e := run(t.Context(), r, nil, nil, inference.Options{}, send, true, "x")
	if e != nil || len(a.Queries) != 1 || len(a.Sites) != 0 {
		t.Fatal(a, e)
	}
	r.Research = false
	r.Private = true
	_, e = run(t.Context(), r, nil, nil, inference.Options{}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
		if p["tools"] != nil {
			t.Fatal("private tools leaked")
		}
		return answer("done"), nil
	}, true, "x")
	if e != nil {
		t.Fatal(e)
	}
}

// Several requests in one message must all survive, whatever mix of final and
// ordinary calls the model picks.
func TestSeveralRequestsInOneStep(t *testing.T) {
	const owner = "Remind me in 2 hours: Call the plumber. Remember that I prefer morning appointments. Open a topic for the move."
	call := func(id, name string, args obj) json.RawMessage {
		return raw(obj{"type": "function_call", "name": name, "call_id": id, "arguments": string(raw(args))})
	}
	reminder := obj{"detail": "Call the plumber.", "at": "2h"}
	load := call("load", "load_tools", obj{"names": []string{"schedule_reminder"}})
	remind := call("remind", "finish_schedule_reminder", obj{"proposals": []obj{reminder}, "reply": "Reminder only."})
	twice := call("twice", "finish_schedule_reminder", obj{"proposals": []obj{reminder, reminder}, "reply": "Reminder only."})
	late := call("late", "finish_schedule_reminder", obj{"proposals": []obj{{"detail": "Call the plumber.", "at": "soon"}}, "reply": "Reminder only."})
	note := call("note", "finish_reply", obj{"save_memory": []obj{{"section": "agenda", "detail": "Remember that I prefer morning appointments."}}, "reply": "Note only."})
	topic := call("topic", "create_topic", obj{"title": "Move", "background": "none"})
	badTopic := call("bad", "create_topic", obj{})
	ask := call("ask", "finish_question", obj{"reply": "Which plumber?", "ask_feedback": obj{"title": "Which plumber?"}})
	for _, tc := range []struct {
		name  string
		steps [][]json.RawMessage
		final string
		tools []string
	}{
		{"two final calls", [][]json.RawMessage{{remind, note}}, "All done.", []string{"schedule_reminder", "save_memory"}},
		{"accepted call and one final call", [][]json.RawMessage{{remind, topic}}, "Reminder only.", []string{"create_topic", "schedule_reminder"}},
		{"rejected call holds the final one back", [][]json.RawMessage{{remind, badTopic}, {call("again", "finish_schedule_reminder", obj{"proposals": []obj{reminder}, "reply": "Reminder, no topic."})}}, "Reminder, no topic.", []string{"schedule_reminder"}},
		{"too many entries can be corrected", [][]json.RawMessage{{twice}, {remind}}, "Reminder only.", []string{"schedule_reminder"}},
		{"bad time can be corrected", [][]json.RawMessage{{late}, {remind}}, "Reminder only.", []string{"schedule_reminder"}},
		{"question goes alone", [][]json.RawMessage{{ask, remind}}, "All done.", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := example()
			r.AsOf = time.Date(2030, 5, 20, 8, 0, 0, 0, time.UTC)
			r.History[0].Body = owner
			steps := append([][]json.RawMessage{{load}}, tc.steps...)
			round := 0
			a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
				if round > 1 {
					// Every call of the previous step needs a result.
					if got := len(p["input"].([]any)); got != len(steps[round-1]) {
						t.Errorf("step %d returned %d results", round, got)
					}
				}
				res := answer("All done.")
				if round < len(steps) {
					res.Output = steps[round]
				}
				round++
				return res, nil
			}, true, "x")
			var tools []string
			for _, p := range a.Proposals {
				tools = append(tools, p.Tool)
			}
			if err != nil || a.Final != tc.final || !slices.Equal(tools, tc.tools) {
				t.Fatal(a.Final, tools, err)
			}
		})
	}
}

// The request for a lookup holds the question and nothing of the conversation.
func TestLookUpRequestIsIsolated(t *testing.T) {
	r := example()
	r.Waited = true
	r.Memory = &turn.MemoryScope{Books: []string{"global"}}
	r.History = []turn.Line{{Author: "workspace", Body: `{"profile":"Private note"}`}, {Author: "owner", Body: "Private question"}}
	send := func(_ context.Context, p obj, _ func(string) error) (response, error) {
		wire := string(raw(p))
		if strings.Contains(wire, "Private") || string(raw(p["tools"])) != `[{"type":"web_search"}]` || p["service_tier"] != "priority" || string(raw(p["reasoning"])) != `{"effort":"low"}` {
			t.Error("unexpected request", wire)
		}
		res := answer("At five.\nhttps://zoo.test/hours")
		res.Model = "gpt-6.1-terra"
		res.Output = append(res.Output, raw(obj{"type": "web_search_call", "id": "s", "status": "completed", "action": obj{"type": "search", "query": "zoo hours"}}))
		return res, nil
	}
	a, err := run(t.Context(), inference.LookUpRequest(r, "When does the zoo close?"), nil, nil, inference.Options{}, send, true, "x")
	if err != nil || a.Final == "" || a.Metrics.Searches != 1 {
		t.Fatal(a, err)
	}
}

func TestImageBoundary(t *testing.T) {
	r := example()
	r.File = &turn.Attachment{Name: "sample.jpg", JPEG: []byte("image"), More: []turn.Attachment{{Name: "second.jpg", JPEG: []byte("other")}}}
	_, err := run(t.Context(), r, nil, nil, inference.Options{}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
		input := string(raw(p["input"]))
		first, second := strings.Index(input, `\"marker\":\"[Image 1]\"`), strings.Index(input, `\"marker\":\"[Image 2]\"`)
		if first < strings.Index(input, "sample.jpg") || second < strings.Index(input, "second.jpg") || first > second {
			t.Fatal("image without its marker")
		}
		if strings.Count(input, "data:image/jpeg;base64,") != 2 || strings.Contains(string(raw(p["tools"])), "call_mcp_tool") {
			t.Fatal("bad file boundary")
		}
		return answer("image received"), nil
	}, true, "x")
	if err != nil {
		t.Fatal(err)
	}
}

// Every message of the conversation reaches the model, in order.
func TestHistoryIsComplete(t *testing.T) {
	want := []turn.Line{{Author: "owner", Body: "One <b>"}, {Author: "assistant", Body: "Two"}, {Author: "owner", Body: "Three"}, {Author: "assistant", Body: "Four"}}
	now, ask := turn.Line{Author: "workspace", Body: "09:07"}, turn.Line{Author: "owner", Body: "Five"}
	var got []turn.Line
	for _, part := range messages(string(raw(slices.Concat([]turn.Line{now}, want, []turn.Line{ask})))) {
		var lines []turn.Line
		if err := json.Unmarshal([]byte(part.(obj)["content"].(string)), &lines); err != nil {
			t.Fatal(err)
		}
		got = append(got, lines...)
	}
	if !slices.Equal(got, append(want, now, ask)) {
		t.Fatal(got)
	}
}
