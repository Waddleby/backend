package inference

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestTodayPaginationStops(t *testing.T) {
	var out bytes.Buffer
	s := session{scope: toolScope{Current: "Main Chat"}, out: &out, contextLookup: func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		page := turn.SnapshotPage{Total: 13}
		if q.Offset == 0 {
			page.Next = 12
		}
		return page, nil
	}}
	for _, format := range []string{"", "structuredContent"} {
		for _, offset := range []int{0, 12} {
			out.Reset()
			args, _ := json.Marshal(object{"offset": offset})
			if err := s.readDay(frame{ID: []byte("1")}, args, format); err != nil {
				t.Fatal(err)
			}
			var response struct {
				Result struct {
					Structured jsontext.Value `json:"structuredContent"`
					Content    []struct {
						Text string `json:"text"`
					} `json:"contentItems"`
				} `json:"result"`
			}
			if err := json.Unmarshal(out.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			r := response.Result
			raw := r.Structured
			if format == "" && len(r.Content) == 1 && raw == nil {
				raw = []byte(r.Content[0].Text)
			} else if format == "" || len(r.Content) != 0 {
				t.Fatal("wrong response format", out.String())
			}
			var page map[string]any
			if err := json.Unmarshal(raw, &page); err != nil {
				t.Fatal(err)
			}
			next, present := page["next"]
			if offset == 0 && next != float64(12) || offset == 12 && present {
				t.Fatal("unexpected cursor", page)
			}
		}
	}
}

func TestTodayReadCanCorrectArguments(t *testing.T) {
	reads := 0
	r := turn.Request{Role: turn.Pip, Tools: true, Interactive: true, Context: true,
		History: []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced"}`}, {Author: "owner", Body: "Read today's plan."}},
		Lookup: func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
			if q.Source != "context/today" || q.Query != "" {
				t.Fatal("unexpected lookup", q)
			}
			reads++
			return turn.SnapshotPage{}, nil
		},
	}
	var trace Trace
	_, err := Replay(t.Context(), r, nil, &trace, []Call{
		{Tool: "read_today", Args: []byte(`{"offset":-1}`)},
		{Tool: "read_today", Args: []byte(`{}`)},
		{Tool: "read_today", Args: []byte(`{"query":""}`)},
	})
	if err != nil || len(trace.Rejected) != 1 || reads != 2 {
		t.Fatal(err, trace.Rejected, reads)
	}
}

func TestFareComparisonAgreement(t *testing.T) {
	const live = `{"currentTopic":"trip","initiative":"Balanced","projectBudget":{"people":3,"items":[{"title":"Flights","amount":"900","currency":"CHF","scope":"person","stage":"estimated","quantity":1}]}}`
	const extras = `{"title":"Room","amount":"210","currency":"CHF","scope":"shared","stage":"estimated","quantity":1},{"title":"Dinner","amount":"30","currency":"CHF","scope":"person","stage":"estimated","quantity":1}`
	const replacement = `{"title":"Flights","amount":"805","currency":"CHF","scope":"person","stage":"estimated","quantity":1},`
	for _, tc := range []struct {
		name, lines, net string
		want             int
	}{
		{"saving only in note", extras, "", 0},
		{"wrong net", extras, `,"netChange":"CHF 15"`, 0},
		{"repriced fare", replacement + extras, `,"netChange":"CHF 15"`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := `{"alternative":{"title":"Earlier","note":"Save CHF 285","costs":[` + tc.lines + `]}` + tc.net + `}`
			r := turn.Request{Role: turn.Robin, Tools: true, Interactive: true, History: []turn.Line{{Author: "workspace", Body: live}, {Author: "owner", Body: "Save the complete comparison."}}}
			a, err := Replay(t.Context(), r, nil, &Trace{}, []Call{{Tool: "compare_plan", Args: []byte(args)}})
			if err != nil || len(a.Proposals) != tc.want {
				t.Fatal("comparison accepted incorrectly or reply aborted", len(a.Proposals), err)
			}
		})
	}
}

func TestBudgetToolSequence(t *testing.T) {
	const text = "Create a project for two people. Flights CHF 900 each. Could an earlier flight be cheaper?"
	call := func(id, name, args string) string {
		return `{"id":"` + id + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + id + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	costs := call("expense", "record_costs", `{"budget":{"people":2,"costs":[{"title":"Flights","amount":"900","quantity":1,"scope":"person","currency":"CHF","stage":"estimated"}]},"detail":"Flights CHF 900 each"}`)
	alt := call("comparison", "compare_plan", `{"alternative":{"title":"Earlier trip","missing":{"title":"Flights","scope":"person","currency":"CHF","quantity":1,"brief":"Direct Zurich to Tokyo on 12 April in CHF"}}}`)
	link := call("new", "create_topic", `{"title":"Tokyo","background":"none"}`)
	for _, test := range []struct {
		name, calls string
		count       int
		rejected    bool
	}{
		{"unlinked", costs + alt, 0, false}, {"scoped", link + costs + alt, 3, false},
		{"invented", link + strings.Replace(costs, `"900"`, `"901"`, 1), 1, false},
		{"tool cannot commit", link + call("adopt", "use_scenario", `{}`), 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + test.calls + answer + end
			s := session{scope: toolScope{Current: "Main Chat", Initiative: "Balanced", owner: text}, tools: true, in: io.NopCloser(strings.NewReader(data)), out: io.Discard}
			if _, err := s.play(text); (err != nil) != test.rejected || len(s.proposals) != test.count {
				t.Fatal(err, len(s.proposals))
			}
		})
	}
}

func TestPlanSignal(t *testing.T) {
	const id = "9275e56b-ff14-42c3-a0a8-08eda14e022f"
	scope := scopeFor([]turn.Line{{Author: "workspace", Body: `{"initiative":"Balanced","currentTopic":"Main Chat","tasks":[{"id":"` + id + `","topicId":"a"}],"monitors":[{"id":"fare","topicId":"a","status":"active"},{"id":"other","topicId":"b","status":"active"}],"connectors":[{"id":"github","resources":[{"id":"fix"}]}]}`}})
	s := session{scope: scope}
	for _, tc := range []struct {
		kind, destination string
		valid             bool
	}{
		{"", "", false}, {"homeassistant", "", false}, {"", "fare", false}, {"monitor", "fare", true}, {"monitor", "other", false},
		{"homeassistant", "fare", false}, {"github", "fix", true}, {"github", "absent", false}, {"linear", "fix", false}, {"demo", "fix", false}} {
		p := agenttools.Proposal{Tool: "plan_task", Step: "research", Target: id, Integration: tc.kind, Destination: tc.destination, Detail: "Compare hotels"}
		if (p.Valid() && s.canPlan(p)) != tc.valid {
			t.Error(tc)
		}
	}
	s.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "none", Tasks: []string{"Stay"}}, {Tool: "monitor_topic", Title: "Fare"}}
	if !s.canPlan(agenttools.Proposal{Tool: "plan_task", Title: "Stay", Integration: "monitor", Destination: "Fare", Step: "research"}) {
		t.Fatal("missing new monitor")
	}
}

func TestScopedMCP(t *testing.T) {
	for _, scheduled := range []bool{true, false} {
		called := false
		r := turn.Request{Role: turn.Robin, Interactive: !scheduled, Tools: !scheduled, Context: !scheduled, MCP: true, History: []turn.Line{{Author: "owner", Body: "Check my account"}}, Lookup: func(turn.SnapshotQuery) (turn.SnapshotPage, error) { return turn.SnapshotPage{}, nil }, Invoke: func(q turn.ToolQuery) (string, error) { called = q.Action == "list_mcp_tools"; return "[]", nil }}
		session, err := NewPlanSession(t.Context(), r, Options{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := session.Call(Call{Tool: "list_mcp_tools", Args: []byte("{}")}, 1); err != nil || !called {
			t.Fatal("gateway hidden", err)
		}
		if scheduled && strings.Contains(string(session.Tools), "connector_write") {
			t.Fatal("automation gained proposal tools")
		}
		r.MCP = false
		no, err := NewPlanSession(t.Context(), r, Options{}, nil)
		if err != nil || strings.Contains(string(no.Tools), "call_mcp_tool") {
			t.Fatal("missing worker scope did not deny access")
		}
	}
}
func TestReceiptSession(t *testing.T) {
	called := false
	r := turn.Request{Role: turn.Robin, Resume: true, MCP: true, History: []turn.Line{{Author: "owner", Body: "Report the review outcome."}}, Invoke: func(q turn.ToolQuery) (string, error) {
		called = q.Action == "mcp_result" && q.Tool == "receipt"
		return `{"state":"completed"}`, nil
	}}
	session, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil || !strings.Contains(string(session.Tools), "mcp_result") || strings.Contains(string(session.Tools), "connector_write") {
		t.Fatal("wrong receipt capabilities", err)
	}
	if _, err = session.Call(Call{Tool: "mcp_result", Args: []byte(`{"tool":"receipt"}`)}, 1); err != nil || !called {
		t.Fatal("receipt unavailable", err)
	}
}
