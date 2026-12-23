package inference

import (
	"encoding/json/v2"
	"io"
	"slices"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// A side question keeps the reads of a conversation and none of its actions,
// including one the model calls without being offered it.
func TestSideQuestionOnlyReads(t *testing.T) {
	r := turn.Request{Side: true, Role: turn.Pip, Tools: true, Interactive: true, Context: true, MCP: true,
		Memory: &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"general"}},
		Recall: func(turn.MemoryQuery) (turn.MemoryPage, error) { return turn.MemoryPage{}, nil },
		Invoke: func(turn.ToolQuery) (string, error) { return "[]", nil },
		Lookup: func(turn.SnapshotQuery) (turn.SnapshotPage, error) { return turn.SnapshotPage{}, nil },
		History: []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Proactive"}`},
			{Author: "owner", Body: "Remember that I prefer window seats and remind me tomorrow."}}}
	var trace Trace
	if _, err := Replay(t.Context(), r, nil, &trace, []Call{{Tool: "search_context", Args: []byte(`{"kind":"conversation","query":"seats","offset":0}`)}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"search_context", "memory_search", "list_mcp_tools", "call_mcp_tool"} {
		if !slices.Contains(trace.Offered, name) {
			t.Error("missing read", name)
		}
	}
	if slices.Contains(trace.Offered, "mcp_result") {
		t.Error("offered approval results")
	}
	for _, spec := range agenttools.Specs("Proactive") {
		if slices.Contains(trace.Offered, spec.Name) {
			t.Error("offered action", spec.Name)
		}
	}
	s := newSession(r, Options{Trace: &Trace{}})
	s.out, s.threadID, s.turnID, s.confirmed = io.Discard, "fixture", "turn", true
	data, _ := json.Marshal(object{"threadId": "fixture", "turnId": "turn", "callId": "1", "namespace": "waddleby", "tool": "save_memory",
		"arguments": object{"section": "core", "detail": "I prefer window seats"}})
	if err := s.propose(frame{ID: []byte("1"), Method: "item/tool/call", Params: data}, false); err == nil && len(s.proposals) != 0 {
		t.Error("accepted an action that was not offered")
	}
	r.Private = true
	if _, err := validatedTranscript(r, nil); err == nil {
		t.Error("private work accepted as a side question")
	}
}
