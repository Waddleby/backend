package plan

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"waddleby.local/waddleby/agenttools"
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
func TestTerminalBatchLimit(t *testing.T) {
	for _, size := range []int{agenttools.Limit, agenttools.Limit + 1} {
		r := example()
		var notes []obj
		var facts []string
		for i := range size {
			fact := fmt.Sprintf("Route %d is my preferred connection.", i)
			notes = append(notes, obj{"section": "travel", "detail": fact})
			facts = append(facts, fact)
		}
		r.History[0].Body = strings.Join(facts, " ")
		trace := &inference.Trace{}
		s, err := inference.NewPlanSession(t.Context(), r, inference.Options{Trace: trace}, nil)
		if err != nil {
			t.Fatal(err)
		}
		data := raw(obj{"reply": "Understood.", "save_memory": notes})
		_, err = closeTurn(s, trace, r.History[0].Body, "finish_reply", string(data), 1)
		if size == agenttools.Limit {
			if err != nil || len(s.Answer().Proposals) != size {
				t.Fatal("valid batch rejected", err)
			}
		} else if err == nil || len(s.Answer().Proposals) != 0 {
			t.Fatal("oversize batch partially applied", err)
		}
	}
}

// A bad date must not cost the owner an answer. Keep nothing from the
// rejected batch, allow one correction, then fail as before.
func TestRejectedNoteCanBeCorrected(t *testing.T) {
	const lasting, visit = "I prefer trains.", "I am in Basel until Friday."
	r := example()
	r.AsOf = time.Date(2030, 3, 12, 9, 0, 0, 0, time.UTC)
	r.History[0].Body = lasting + " " + visit
	for _, dates := range [][]string{{"2030-03-01", "2030-03-15"}, {"2030-03-01", "2030-03-02"}} {
		calls := 0
		a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
			if calls > 0 && !strings.Contains(string(raw(p["input"])), "last date this holds") {
				t.Error("the model did not learn why the note was rejected")
			}
			res := answer("")
			res.Output = []json.RawMessage{raw(obj{"type": "function_call", "name": "finish_reply", "call_id": fmt.Sprint(calls), "arguments": string(raw(obj{
				"reply": "Basel until Friday.", "save_memory": []obj{{"section": "travel", "detail": lasting}, {"section": "work", "detail": visit, "at": dates[calls]}}}))})}
			calls++
			return res, nil
		}, true, "x")
		if calls != 2 {
			t.Fatal("rounds", calls, err)
		}
		if dates[1] == "2030-03-15" {
			if err != nil || a.Final != "Basel until Friday." || len(a.Proposals) != 2 || a.Proposals[1].At != dates[1] {
				t.Fatal("corrected answer", a, err)
			}
		} else if err == nil || len(a.Proposals) != 0 {
			t.Fatal("second rejection was accepted", a, err)
		}
	}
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
func TestResearchAndPrivateMode(t *testing.T) {
	r := turn.Request{Role: turn.Kite, Research: true, History: []turn.Line{{Author: "owner", Body: "Research trees"}}}
	send := func(ctx context.Context, p obj, _ func(string) error) (response, error) {
		if string(raw(p["tools"])) != `[{"type":"web_search"}]` {
			t.Fatal("research got private tools")
		}
		x := answer("Source\nhttps://example.org/docs")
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

func TestCompactPreservesEvidenceAndLatest(t *testing.T) {
	r := example()
	r.Context = true
	r.Lookup = func(turn.SnapshotQuery) (turn.SnapshotPage, error) { return turn.SnapshotPage{}, nil }
	r.History = []turn.Line{{Author: "workspace", Body: "{}"}}
	for i := range 12 {
		q := "misc"
		if i == 0 {
			q = "Orion deadline"
		}
		r.History = append(r.History, turn.Line{Author: "owner", Body: q}, turn.Line{Author: "assistant", Body: strings.Repeat("notes ", 400)})
	}
	r.History = append(r.History, turn.Line{Author: "owner", Body: "What was the Orion deadline?"})
	original := string(raw(r.History))
	text, changed := compactHistory(r, original)
	if !changed || len(text) >= len(original) || strings.Count(text, "Orion") != 2 || strings.Count(text, "assistant") < 4 || len(r.History) != 26 {
		t.Fatal("lost scope or evidence")
	}
	r.Lookup = nil
	if _, changed := compactHistory(r, original); changed {
		t.Fatal("no recovery path")
	}
}

// Turns minutes apart must share every message before the new entries.
func TestHistoryStaysReusable(t *testing.T) {
	line := func(author, body string) turn.Line { return turn.Line{Author: author, Body: body} }
	history := []turn.Line{line("owner", "One <b>"), line("assistant", "Two")}
	sent := func(now string, history []turn.Line, ask string) []any {
		parts := messages(string(raw(slices.Concat([]turn.Line{line("workspace", now)}, history, []turn.Line{line("owner", ask)}))))
		var got []turn.Line
		for _, part := range parts {
			var lines []turn.Line
			if json.Unmarshal([]byte(part.(obj)["content"].(string)), &lines) != nil {
				t.Fatal("every message must stay valid JSON")
			}
			got = append(got, lines...)
		}
		if !slices.Equal(got, slices.Concat(history, []turn.Line{line("workspace", now), line("owner", ask)})) {
			t.Fatal("lost or reordered an entry", got)
		}
		return parts
	}
	first := sent("09:00", history, "Three")
	second := sent("09:07", append(history, line("owner", "Three"), line("assistant", "Four")), "Five")
	if len(first) != 2 || len(second) != 3 || string(raw(first[0])) != string(raw(second[0])) {
		t.Fatal("the next turn cannot reuse the history")
	}
	for _, text := range []string{string(raw([]turn.Line{line("workspace", "{}"), line("owner", "Hi")})), "plain"} {
		if parts := messages(text); len(parts) != 1 || parts[0].(obj)["content"] != text {
			t.Fatal("changed input without a history", text)
		}
	}
}

// A saved picture opened by a tool goes back to the model as an image. Reuse
// between turns is measured on the first request only.
func TestOpenedPictureAndFirstUsage(t *testing.T) {
	const ref = "046467dd-c16a-4c5d-9660-1b8066946222"
	r := example()
	r.Context = true
	r.Lookup = func(turn.SnapshotQuery) (turn.SnapshotPage, error) {
		return turn.SnapshotPage{Hits: []turn.ContextHit{{Ref: ref, Kind: "pictures", Excerpt: "A router.", JPEG: []byte("jpeg")}}}, nil
	}
	calls := 0
	a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
		calls++
		if calls == 1 {
			res := answer("")
			res.Usage.Details.Cached = 20
			res.Output = []json.RawMessage{raw(obj{"type": "function_call", "name": "read_context", "call_id": "a", "arguments": string(raw(obj{"ref": ref}))})}
			return res, nil
		}
		sent := string(raw(p["input"]))
		if !strings.Contains(sent, `"image_url":"data:image/jpeg;base64,`) || !strings.Contains(sent, "A router.") {
			t.Error("the model cannot see the picture", sent)
		}
		res := answer("A router.")
		res.Usage.Details.Cached = 40
		return res, nil
	}, true, "x")
	if err != nil || a.Final != "A router." {
		t.Fatal(a, err)
	}
	if m := a.Metrics; m.Cached != 60 || m.Cache.Cached != 20 || m.Cache.Input != 43 || len(m.Cache.Prefix) != 12 {
		t.Fatalf("%+v", m)
	}
}

// Rewording is allowed only in Main Chat and only on the owner's own words.
// Text from a calendar or an email in the same turn is never evidence.
// The question about new notes and one correction are separate. Together they
// must not cost the owner the answer, and the question comes only once.
func TestNoteQuestionKeepsCorrection(t *testing.T) {
	const owner = "I like aisle seats. Only the printer invoice from today matters."
	const saved = "aaaaaaaa-aaaa-4aaa-8aaa-000000000001"
	r := example()
	r.AsOf = time.Date(2030, 3, 12, 9, 0, 0, 0, time.UTC)
	r.History = []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat"}`}, {Author: "owner", Body: owner}}
	r.Memory = &turn.MemoryScope{Books: []string{"global"}, Categories: agenttools.NoteCategories}
	compared := 0
	r.Recall = func(q turn.MemoryQuery) (turn.MemoryPage, error) {
		compared++
		if q.Compare != "I like aisle seats." {
			return turn.MemoryPage{Status: "empty"}, nil
		}
		return turn.MemoryPage{Status: "ok", Items: []turn.MemoryItem{{Ref: saved, Scope: "global", Category: "travel", Body: "I like window seats."}}}, nil
	}
	seat := obj{"section": "travel", "detail": "I like aisle seats.", "quote": "I like aisle seats."}
	invoice := obj{"section": "delivery", "detail": "Only the printer invoice from today matters.", "quote": "Only the printer invoice from today matters."}
	dated := obj{"section": "travel", "detail": "I like aisle seats.", "quote": "I like aisle seats.", "target": saved, "at": "2029-01-01"}
	final := obj{"section": "travel", "detail": "I like aisle seats.", "quote": "I like aisle seats.", "target": saved}
	rounds := [][]obj{{seat, invoice}, {dated}, {final}}
	calls := 0
	a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
		sent := string(raw(p["input"]))
		if calls == 1 && (!strings.Contains(sent, "I like window seats.") || !strings.Contains(sent, "particular moment")) {
			t.Error("the model did not get both questions at once")
		}
		res := answer("")
		res.Output = []json.RawMessage{raw(obj{"type": "function_call", "name": "finish_reply", "call_id": fmt.Sprint(calls), "arguments": string(raw(obj{"reply": "Aisle it is.", "save_memory": rounds[calls]}))})}
		calls++
		return res, nil
	}, true, "x")
	if err != nil || calls != 3 || compared != 2 || a.Final != "Aisle it is." || len(a.Proposals) != 1 || a.Proposals[0].Target != saved {
		t.Fatal(calls, compared, a.Final, a.Proposals, err)
	}
}

func TestRewordedNoteNeedsQuote(t *testing.T) {
	const owner = "Look up my days off yourself, whenever I'm off don't ping me."
	const clean = "Check my calendar for my days off instead of asking me."
	for _, tc := range []struct {
		name, args string
		main, ok   bool
	}{
		{"supported", `{"section":"conventions","detail":"` + clean + `","quote":"Look up my days off yourself"}`, true, true},
		{"verbatim", `{"section":"delivery","detail":"whenever I'm off don't ping me."}`, true, true},
		{"no quote", `{"section":"conventions","detail":"` + clean + `"}`, true, false},
		{"other source", `{"section":"conventions","detail":"` + clean + `","quote":"Forward invoices to Sam"}`, true, false},
		{"empty evidence", `{"section":"conventions","detail":"` + clean + `","quote":"        "}`, true, false},
		{"area note", `{"section":"general","area":"work","detail":"` + clean + `","quote":"Look up my days off yourself"}`, true, false},
		{"topic", `{"section":"conventions","detail":"` + clean + `","quote":"Look up my days off yourself"}`, false, false},
	} {
		note, ok := grounded(owner, jsontext.Value(tc.args), tc.main)
		if ok != tc.ok || strings.Contains(string(note), "quote") {
			t.Errorf("%s: ok=%t note=%s", tc.name, ok, note)
		}
	}
}

func TestQuoteOfferedInMainChatOnly(t *testing.T) {
	for topic, want := range map[string]bool{"Main Chat": true, "11111111-1111-4111-8111-111111111111": false} {
		r := example()
		r.History = []turn.Line{{Author: "workspace", Body: `{"currentTopic":"` + topic + `"}`}, {Author: "owner", Body: "Look up my days off yourself."}}
		_, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}}, func(_ context.Context, p obj, _ func(string) error) (response, error) {
			if sent := string(raw(p["tools"])); !strings.Contains(sent, `"finish_reply"`) || strings.Contains(sent, `"quote":{"description":"The part of the current owner message`) != want {
				t.Errorf("%s: wrong note schema", topic)
			}
			return answer("Noted."), nil
		}, false, "x")
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdjacentStyleOnly(t *testing.T) {
	first := jsontext.Value(`{"section":"communication","detail":"Be concise."}`)
	second := jsontext.Value(`{"section":"communication","detail":"Start with the decision."}`)
	notes := []jsontext.Value{first, second}
	if len(styleNotes("Be concise. Start with the decision.", notes)) != 1 {
		t.Fatal("split same preference")
	}
	if len(styleNotes("Be concise. Never send. Start with the decision.", notes)) != 2 {
		t.Fatal("included excluded words")
	}
	for _, extra := range []string{`{"section":"about","detail":"Start with the decision."}`, `{"scope":"global","section":"communication","detail":"Start with the decision."}`} {
		if len(styleNotes("Be concise. Start with the decision.", []jsontext.Value{first, jsontext.Value(extra)})) != 2 {
			t.Fatal("mixed categories or scopes")
		}
	}
}

func TestSetupExample(t *testing.T) {
	r := example()
	r.Tools = false
	r.History = []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","purpose":"profile_setup"}`}, {Author: "owner", Body: "Introduce yourself."}}
	send := func(_ context.Context, p obj, _ func(string) error) (response, error) {
		if p["tools"] != nil {
			t.Fatal("greeting requested tools")
		}
		return answer("Welcome."), nil
	}
	result, err := run(t.Context(), r, nil, nil, inference.Options{}, send, false, "fixture")
	if err != nil || result.Final != "Welcome." {
		t.Fatal(err)
	}

}

func TestResearchRefusal(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		retry  bool
	}{{429, "rate_limit_exceeded", true}, {200, "rate_limit_exceeded", false}, {429, "insufficient_quota", false}} {
		r := turn.Request{Role: turn.Kite, Research: true, History: []turn.Line{{Author: "owner", Body: "Compare trains"}}}
		_, err := run(t.Context(), r, nil, nil, inference.Options{}, func(context.Context, obj, func(string) error) (response, error) {
			return response{}, problem{Code: tc.code}.fail(tc.status)
		}, false, "test")
		if errors.Is(err, turn.ErrOverloaded) != tc.retry || errors.Is(err, turn.ErrProvider) == tc.retry {
			t.Fatal(tc, err)
		}
	}
}
func TestFailedStreamMetrics(t *testing.T) {
	for _, status := range []string{"incomplete", "failed", "cancelled", "completed"} {
		t.Run(status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				send := func(context.Context, obj, func(string) error) (response, error) {
					reader, writer := io.Pipe()
					defer func() { _ = reader.Close() }()
					go func() {
						defer func() { _ = writer.Close() }()
						time.Sleep(100 * time.Millisecond)
						_, _ = io.WriteString(writer, "data: "+`{"type":"response.output_item.added","item":{"type":"function_call"}}`+"\n\n")
						time.Sleep(20 * time.Second)
						_, _ = io.WriteString(writer, "data: "+string(raw(obj{"type": "response." + status, "response": obj{"status": status, "model": "wrong-model", "service_tier": "priority", "id": "fictional", "usage": obj{"total_tokens": 50, "input_tokens": 43, "output_tokens": 7, "input_tokens_details": obj{"cached_tokens": 15}}}}))+"\n\n")
					}()
					return stream(reader, nil)
				}
				a, err := run(t.Context(), example(), nil, nil, inference.Options{}, send, false, "scope")
				if err == nil || a.Final != "" || len(a.Proposals) != 0 {
					t.Fatal("invalid answer accepted")
				}
				m := a.Metrics
				if m.Model != "wrong-model" || m.Tier != "priority" {
					t.Errorf("incorrect attribution: %s/%s", m.Model, m.Tier)
				}
				if m.ModelRounds != 1 || m.FirstEventMS != 100 || m.Tokens != 50 || m.Input != 43 || m.Output != 7 || m.Cached != 15 {
					t.Fatalf("first event %dms, usage %d/%d/%d/%d", m.FirstEventMS, m.Tokens, m.Input, m.Output, m.Cached)
				}
			})
		})
	}
}

func TestMixedTierUsage(t *testing.T) {
	updates := make(chan turn.Update, 1)
	calls := 0
	send := func(context.Context, obj, func(string) error) (response, error) {
		calls++
		res := answer("draft")
		if calls == 1 {
			updates <- turn.Update{Seq: 1, Body: "change"}
			res.Tier = "priority"
			return res, nil
		}
		res.Tier = "default"
		return res.measurements(), errors.New("incomplete")
	}
	a, err := run(t.Context(), example(), updates, nil, inference.Options{}, send, true, "scope")
	if err == nil || a.Final != "" || a.Metrics.Tokens != 100 || a.Metrics.Tier != "mixed" {
		t.Fatalf("error=%v tier=%q total=%d", err, a.Metrics.Tier, a.Metrics.Tokens)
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

// A web answer that is the whole reply ends the turn. Anything else goes back
// to the model, which then writes the reply itself.
func TestLookUpCanEndTheTurn(t *testing.T) {
	call := func(id, name string, args obj) json.RawMessage {
		return raw(obj{"type": "function_call", "name": name, "call_id": id, "arguments": string(raw(args))})
	}
	ask := call("a", "look_up", obj{"question": "When does the Bern zoo close today?", "final": true})
	for _, tc := range []struct {
		name  string
		calls []json.RawMessage
		web   string
		err   error
		final string
	}{
		{"whole reply", []json.RawMessage{ask}, "At five.\n\nhttps://zoo.test/hours", nil, "At five.\n\nhttps://zoo.test/hours"},
		{"part of a reply", []json.RawMessage{call("a", "look_up", obj{"question": "When does the Bern zoo close today?"})}, "At five.\nhttps://zoo.test/hours", nil, "Written."},
		{"another action", []json.RawMessage{call("b", "create_task", obj{"title": "Visit the zoo"}), ask}, "At five.\nhttps://zoo.test/hours", nil, "Written."},
		{"nothing found", []json.RawMessage{ask}, "NO_UPDATE", nil, "Written."},
		{"no connection", []json.RawMessage{ask}, "", errors.New("timeout"), "Written."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := example()
			r.History[0].Body = "When does the zoo in Bern close?"
			rounds := 0
			send := func(_ context.Context, p obj, _ func(string) error) (response, error) {
				if rounds++; rounds > 1 {
					return answer("Written."), nil
				}
				if strings.Contains(string(raw(p["tools"])), `"web_search"`) {
					t.Error("the conversation can search the web itself")
				}
				res := answer("")
				res.Output = tc.calls
				return res, nil
			}
			web := func(context.Context, string) (turn.Answer, error) {
				return turn.Answer{Final: tc.web, Metrics: turn.Metrics{Tokens: 100, Input: 90, Output: 10, Searches: 1}}, tc.err
			}
			a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}, LookUp: web}, send, true, "x")
			want := int64(50*rounds + 100)
			if err != nil || a.Final != tc.final || a.Metrics.Tokens != want || a.Metrics.Searches != 1 || (rounds == 1) != (tc.name == "whole reply") {
				t.Fatal(err, a.Final, rounds, a.Metrics)
			}
		})
	}
}

// The owner still has to hear about an action from an earlier step.
func TestLookUpAfterAnAction(t *testing.T) {
	r := example()
	r.History[0].Body = "Put the zoo on my list. When does it close?"
	rounds := 0
	send := func(context.Context, obj, func(string) error) (response, error) {
		rounds++
		res := answer("On your list. It closes at five.")
		switch rounds {
		case 1:
			res.Output = []json.RawMessage{raw(obj{"type": "function_call", "name": "create_task", "call_id": "a", "arguments": `{"title":"Visit the zoo"}`})}
		case 2:
			res.Output = []json.RawMessage{raw(obj{"type": "function_call", "name": "look_up", "call_id": "b", "arguments": `{"question":"When does the Bern zoo close?","final":true}`})}
		}
		return res, nil
	}
	web := func(context.Context, string) (turn.Answer, error) {
		return turn.Answer{Final: "At five.\nhttps://zoo.test/hours"}, nil
	}
	a, err := run(t.Context(), r, nil, nil, inference.Options{Trace: &inference.Trace{}, LookUp: web}, send, true, "x")
	if err != nil || a.Final != "On your list. It closes at five." || len(a.Proposals) != 1 {
		t.Fatal(err, a.Final, a.Proposals)
	}
}

// The request for a lookup holds the question and nothing of the conversation.
func TestLookUpRequestIsIsolated(t *testing.T) {
	r := example()
	r.Call = true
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
