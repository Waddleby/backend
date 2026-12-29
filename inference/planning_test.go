package inference

import (
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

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
