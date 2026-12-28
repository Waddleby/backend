package chat

import (
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestRoundTrace(t *testing.T) {
	m := func() turn.Step {
		return turn.Step{Kind: "model", Input: map[string]string{"input tokens": "1000", "cached tokens": "500"}, Output: map[string]string{"output tokens": "100"}}
	}
	trace := MessageTrace{Input: "hello", Output: "world", Attempts: []TraceAttempt{{Kind: "chat", Disposition: "committed", Metrics: turn.Metrics{Model: "gpt-6.3-astra", Tier: "priority"}, Steps: []turn.Step{m(), {Kind: "tool", Name: "inspect_mcp_tool", Input: map[string]string{"tool": "list_events"}}, m()}}}}
	trace.describeSteps()
	s := trace.Attempts[0].Steps
	if s[0].Input["message"] != "hello" || s[0].Output["requested tools"] != "list_events" || s[0].Output["round tokens"] != "1100" || s[0].Output["estimated API cost"] != "≈ US$0.016400" || s[1].Output["usage"] == "" || s[2].Output["reply"] != "world" {
		t.Fatal(s)
	}
	if roundEstimate("unknown", "default", 1, 0, 1) != "Unavailable" || roundEstimate("gpt-6.3-astra", "default", 300000, 0, 1) != "≈ US$4.800060" {
		t.Fatal("rate guard")
	}
	if roundEstimate("gpt-6.3-astra", "mixed", 1000, 500, 100) != "Unavailable" {
		t.Fatal("priced a mixed tier")
	}
}
