package evals

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Fictional weather and maps behind the real tool descriptions. Each tool has
// one recorded answer, as the worker passes it on after it kept the card.
type fictionalOutdoors map[string]jsontext.Value

func (f fictionalOutdoors) invoke(q turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	services := map[string][]agenttools.ReadTool{"weather": agenttools.WeatherTools, "maps": agenttools.MapTools}
	if q.Action == "list_mcp_tools" {
		var accounts []turn.ToolAccount
		for _, service := range []string{"weather", "maps"} {
			a := turn.ToolAccount{ID: service + "_0123456789abcdef", Name: "Home", Service: service}
			for _, tool := range services[service] {
				a.Read = append(a.Read, tool.Name)
			}
			accounts = append(accounts, a)
		}
		return encode(accounts)
	}
	service, _ := strings.CutSuffix(q.Account, "_0123456789abcdef")
	tools := services[service]
	i := slices.IndexFunc(tools, func(t agenttools.ReadTool) bool { return t.Name == q.Tool })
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
	return named(f[q.Tool])
}

// named moves the names of the cards to the last line, where the worker writes them.
func named(raw jsontext.Value) (string, error) {
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	var names []string
	take := func(m map[string]any, suffix string) {
		if name, ok := m["view"].(string); ok {
			names = append(names, name+suffix)
			delete(m, "view")
		}
	}
	take(result, "")
	threads, _ := result["threads"].([]any)
	for _, v := range threads {
		if t, ok := v.(map[string]any); ok {
			id, _ := t["id"].(string)
			take(t, " for "+id)
		}
	}
	data, err := json.Marshal(result, json.Deterministic(true))
	if err != nil || len(names) == 0 {
		return string(data), err
	}
	return string(data) + "\nView: " + strings.Join(names, ", "), nil
}
