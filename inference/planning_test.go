package inference

import (
	"encoding/json/v2"
	"slices"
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

func toolNames(t *testing.T, s *PlanSession) []string {
	t.Helper()
	var groups []struct {
		Tools []struct {
			Name         string
			DeferLoading bool
		}
	}
	if err := json.Unmarshal(s.Tools, &groups, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range groups {
		for _, tool := range g.Tools {
			if tool.DeferLoading {
				tool.Name += " later"
			}
			names = append(names, tool.Name)
		}
	}
	slices.Sort(names)
	return names
}

// A website can word the question of a fact reader, so the reader has only the
// conversation and the owner's notes.
func TestFactReaderScope(t *testing.T) {
	reached := false
	lookup := func(turn.SnapshotQuery) (turn.SnapshotPage, error) { reached = true; return turn.SnapshotPage{}, nil }
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, Context: true, Side: true, Fact: true, Lookup: lookup,
		Memory: &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"travel"}},
		Recall: func(turn.MemoryQuery) (turn.MemoryPage, error) { return turn.MemoryPage{Status: "empty"}, nil },
		History: []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","personalSkills":[{"id":"11111111-1111-4111-8111-111111111111"}]}`},
			{Author: "owner", Body: `{"question":"How many people?"}`}}}
	s, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(t, s); !slices.Equal(got, []string{"memory_read", "memory_search", "search_context"}) {
		t.Fatal("fact reader tools", got)
	}
	for tool, args := range map[string]string{
		"read_today": `{}`, "consult_topic": `{"name":"Trip","section":"overview"}`, "read_context": `{"ref":"11111111-1111-4111-8111-111111111111"}`,
		"search_home": `{"query":"","offset":0}`, "search_context": `{"kind":"documents","query":"people"}`,
	} {
		if _, _ = s.Call(Call{Tool: tool, Args: []byte(args)}, 1); reached {
			t.Error("fact reader used", tool)
		}
	}
}

// The instructions of a task name the browser exactly when it is there. What
// belongs to the owner's conversation is not offered up front.
func TestTaskScope(t *testing.T) {
	for _, browser := range []bool{true, false} {
		workspace := `{"currentTopic":"Main Chat","executingTask":"11111111-1111-4111-8111-111111111111","initiative":"Balanced"}`
		if browser {
			workspace = strings.Replace(workspace, "{", `{"browser":{"available":true},`, 1)
		}
		r := turn.Request{Role: turn.Kite, Interactive: true, Tools: true, History: []turn.Line{{Author: "workspace", Body: workspace}, {Author: "owner", Body: "Check the ferry times"}}}
		s, err := NewPlanSession(t.Context(), r, Options{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := toolNames(t, s)
		if slices.Contains(tools, "use_browser") != browser || strings.Contains(s.Instruction, "use_browser") != browser {
			t.Error("browser", browser, tools)
		}
		if !slices.Contains(tools, "create_task later") || !slices.Contains(tools, "create_topic later") || !slices.Contains(tools, "settle_task") {
			t.Error("task tools", tools)
		}
	}
}
