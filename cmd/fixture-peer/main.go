// Command fixture-peer simulates one Codex app-server turn over stdio.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"waddleby.local/waddleby/contracts"
)

type object = map[string]any

const thread = "018f21ba-55fe-7000-8000-000000000001"
const turn = "018f21ba-55fe-7000-8000-000000000002"

var in = json.NewDecoder(os.Stdin)
var out = json.NewEncoder(os.Stdout)

func require(ok bool) {
	if !ok {
		os.Exit(2)
	}
}
func read(method string) object {
	var msg object
	require(in.Decode(&msg) == nil)
	if method != "" {
		require(msg["method"] == method)
	}
	return msg
}
func write(o object)                  { require(out.Encode(o) == nil) }
func reply(msg object, result object) { write(object{"id": msg["id"], "result": result}) }
func main() {
	scenario := "normal"
	if len(os.Args) > 1 {
		scenario = os.Args[1]
	}
	init := read("initialize")
	observe := init["params"].(object)["capabilities"].(object)["experimentalApi"] == true
	reply(init, object{"userAgent": "codex/" + contracts.CodexVersion()})
	read("initialized")
	used := 20
	if scenario == "overQuota" {
		used = 95
	}
	reply(read("account/rateLimits/read"), object{"rateLimits": object{"primary": object{"usedPercent": used}}})
	start := read("thread/start")
	params := start["params"].(object)
	require(params["ephemeral"] == true && params["sandbox"] == "read-only" && params["developerInstructions"] != "")
	if observe {
		tools := params["dynamicTools"].([]any)
		require(len(tools) == 1 && tools[0].(object)["name"] == "suggest_wake")
	} else {
		require(params["dynamicTools"] == nil)
	}
	reply(start, object{"thread": object{"id": thread}, "cwd": params["cwd"], "sandbox": object{"type": "readOnly", "networkAccess": false}, "approvalPolicy": params["approvalPolicy"]})
	req := read("turn/start")
	p := req["params"].(object)
	policy := p["sandboxPolicy"].(object)
	require(p["threadId"] == thread && policy["type"] == "readOnly" && policy["networkAccess"] == false && p["outputSchema"].(object)["additionalProperties"] == false)
	reply(req, object{"turn": object{"id": turn, "status": "inProgress"}})
	status := "completed"
	switch scenario {
	case "stall":
		fmt.Fprintln(os.Stderr, "ready")
		read("turn/interrupt") // wait for cancellation
		return
	case "interrupt":
		stop := read("turn/interrupt")
		require(stop["params"].(object)["threadId"] == thread && stop["params"].(object)["turnId"] == turn)
		reply(stop, object{})
		status = "interrupted"
	}
	if observe {
		for _, rpc := range []string{"srv-1", "srv-2"} {
			write(object{"id": rpc, "method": "item/tool/call", "params": object{"threadId": thread, "turnId": turn, "callId": "call-1", "tool": "suggest_wake", "arguments": object{"at": "2026-12-14T08:00:00Z", "reason": "Check supplier response"}}})
			res := read("")
			require(res["id"] == rpc && res["result"].(object)["success"] == true)
		}
	}
	notify := func(method string, params object) {
		params["threadId"] = thread
		params["turnId"] = turn
		write(object{"method": method, "params": params})
	}
	notify("item/agentMessage/delta", object{"itemId": "summary", "delta": "partial"})
	summary := p["input"].([]any)[0].(object)["text"]
	data, err := json.Marshal(object{"change": "material", "summary": summary, "why": "The supplied fixture changed.", "aware": "unknown", "resolved": "unknown", "needsDecision": false, "ifWait": "", "deadline": nil, "latestUsefulAt": nil, "deadlineBasis": "unknown", "evidence": []object{{"id": "fixture", "rev": "1", "field": "summary"}}, "coverage": "complete", "suggestedWake": nil, "wakeReason": nil})
	require(err == nil)
	item := object{"item": object{"type": "agentMessage", "phase": "final_answer", "id": "summary", "text": string(data)}}
	notify("item/completed", item)
	notify("thread/tokenUsage/updated", object{"tokenUsage": object{"total": object{"totalTokens": 128}}})
	write(object{"method": "turn/completed", "params": object{"threadId": thread, "turn": object{"id": turn, "status": status, "error": nil}}})
}
