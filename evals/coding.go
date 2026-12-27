package evals

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

const codingRoute = "t3code_0123456789abcdef"

// Fictional coding threads behind the real tool descriptions, as the worker
// passes them on after it kept the cards.
type fictionalCoding map[string]jsontext.Value

func (f fictionalCoding) invoke(q turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	if q.Action == "list_mcp_tools" {
		a := turn.ToolAccount{ID: codingRoute, Name: "Studio Mac", Service: "t3code"}
		for _, tool := range agenttools.CodingTools {
			a.Read = append(a.Read, tool.Name)
		}
		return encode([]turn.ToolAccount{a})
	}
	i := slices.IndexFunc(agenttools.CodingTools, func(t agenttools.ReadTool) bool { return t.Name == q.Tool })
	if q.Account != codingRoute || i < 0 {
		return "", turn.GatewayFailure("policy")
	}
	if q.Action == "inspect_mcp_tool" {
		tool := agenttools.CodingTools[i]
		return encode(describe(agenttools.HomeTool{Name: tool.Name, Help: tool.Description, Read: true, Fields: tool.Fields}))
	}
	var args map[string]string
	if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &args) != nil || len(f[q.Tool]) == 0 {
		return "", turn.GatewayFailure("arguments")
	}
	return string(f[q.Tool]), nil
}
