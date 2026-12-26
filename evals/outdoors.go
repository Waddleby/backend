package evals

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/turn"
)

// Fictional weather and maps behind the real tool descriptions. Each tool has
// one recorded answer, as the worker passes it on after it kept the card.
type fictionalOutdoors map[string]jsontext.Value

func (f fictionalOutdoors) invoke(q turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	routes := map[string]string{"weather_0123456789abcdef": "weather", "maps_0123456789abcdef": "maps"}
	if q.Action == "list_mcp_tools" {
		var accounts []turn.ToolAccount
		for _, id := range []string{"weather_0123456789abcdef", "maps_0123456789abcdef"} {
			a := turn.ToolAccount{ID: id, Name: "Home", Service: routes[id]}
			for _, tool := range daily.Adapters[a.Service].Tools {
				a.Read = append(a.Read, tool.Name)
			}
			accounts = append(accounts, a)
		}
		return encode(accounts)
	}
	tools := daily.Adapters[routes[q.Account]].Tools
	i := slices.IndexFunc(tools, func(t daily.Tool) bool { return t.Name == q.Tool })
	if i < 0 {
		return "", turn.GatewayFailure("policy")
	}
	if q.Action == "inspect_mcp_tool" {
		return encode(describe(agenttools.HomeTool{Name: q.Tool, Help: tools[i].Description, Read: true, Fields: tools[i].Fields}))
	}
	var args map[string]string
	if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &args) != nil || len(f[q.Tool]) == 0 {
		return "", turn.GatewayFailure("arguments")
	}
	return string(f[q.Tool]), nil
}
