package inference

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

// Emit both calls into the same generated-schema contract suite as Chat.
func checkInvestigationWire(t *testing.T) {
	const read = `{"id":"read","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"read","tool":"search_evidence","arguments":{"source":"google","query":"Studio","offset":0}}}` + "\n"
	const write = `{"id":"write","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"write","tool":"connector_write","arguments":{"integration":"google","operation":"create_email","destination":"x@example.org","title":"Changed","detail":"Do it"}}}` + "\n"
	for _, stage := range []turn.ConnectorStage{turn.Route, turn.Investigate} {
		var trace bytes.Buffer
		s := session{stage: stage, connector: true, out: &trace}
		prefix, calls := prelude, ""
		if stage == turn.Investigate {
			prefix = strings.Replace(prefix, `"code_mode_host":false`, `"code_mode_host":true`, 1)
			calls = toolLifecycle("read", read) + toolLifecycle("write", write)
			s.evidence = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
				if q.Source != "google" || q.Query != "Studio" || q.Offset != 0 {
					t.Fatal(q)
				}
				return turn.SnapshotPage{Entities: []turn.SnapshotItem{{Citation: "e_34", State: "Studio on Wednesday"}}}, nil
			}
		}
		s.in = io.NopCloser(strings.NewReader(prefix + start + calls + answer + end))
		if _, err := s.play("Compare studio dates"); err != nil {
			t.Fatal(stage, err)
		}
		out := trace.String()
		if len(s.proposals) > 0 || strings.Contains(out, `"name":"connector_write"`) || !strings.Contains(out, `"serviceTierForTurn":"default"`) ||
			strings.Contains(out, `"effort":"low"`) != (stage == turn.Route) ||
			strings.Contains(out, `"dynamicTools"`) != (stage == turn.Investigate) ||
			stage == turn.Investigate && (s.metrics.Reads != 1 || !strings.Contains(out, "e_34") || !strings.Contains(out, `"success":false`)) {
			t.Fatal("invalid background scope", stage)
		}
		if dir := os.Getenv("WADDLEBY_CONTRACT_OUTPUT"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, string(stage)+".jsonl"), trace.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestInvestigationScope(t *testing.T) {
	lookup := func(turn.SnapshotQuery) (turn.SnapshotPage, error) {
		t.Fatal("read from invalid scope")
		return turn.SnapshotPage{}, nil
	}
	for _, r := range []turn.Request{
		{Stage: turn.Investigate, Lookup: lookup},
		{Stage: turn.Investigate, Connector: true},
		{Stage: turn.Investigate, Connector: true, Lookup: lookup, Tools: true},
		{Stage: turn.Investigate, Connector: true, Lookup: lookup, Interactive: true},
		{Stage: turn.Investigate, Connector: true, Lookup: lookup, Research: true},
		{Stage: turn.Route, Connector: true, Tools: true},
		{Stage: "other", Connector: true},
	} {
		r.History = []turn.Line{{Author: "owner", Body: "fixture"}}
		if _, err := Run(t.Context(), r, nil, nil, Options{}); err == nil || !strings.Contains(err.Error(), "scope") {
			t.Fatal(r.Stage, err)
		}
	}
}
