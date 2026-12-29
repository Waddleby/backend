package inference

import (
	"io"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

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
			a, err := Replay(t.Context(), r, Options{Trace: &Trace{}}, []Call{{Tool: "compare_plan", Args: []byte(args)}})
			if err != nil || len(a.Proposals) != tc.want {
				t.Fatal("comparison accepted incorrectly or reply aborted", len(a.Proposals), err)
			}
		})
	}
}

func TestBudgetToolSequence(t *testing.T) {
	const text = "Create a project for two people. Flights CHF 900 each. Could an earlier flight be cheaper?"
	call := func(id, name, args string) string {
		return `{"id":"` + id + `","params":{"callId":"` + id + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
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
			data := test.calls
			s := session{scope: toolScope{Current: "Main Chat", Initiative: "Balanced", owner: text}, tools: true, out: io.Discard}
			if err := s.play(text, data); (err != nil) != test.rejected || len(s.proposals) != test.count {
				t.Fatal(err, len(s.proposals))
			}
		})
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
	if err != nil || !strings.Contains(string(session.Tools), "mcp_result") || strings.Contains(string(session.Tools), "connector_write") || strings.Contains(string(session.Tools)+session.Instruction, turn.Withdraw) {
		t.Fatal("wrong receipt capabilities", err)
	}
	if _, err = session.Call(Call{Tool: "mcp_result", Args: []byte(`{"tool":"receipt"}`)}, 1); err != nil || !called {
		t.Fatal("receipt unavailable", err)
	}
}
