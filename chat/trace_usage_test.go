package chat

import (
	"testing"
	"time"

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
	var now time.Time
	if roundEstimate("unknown", "default", now, 1, 0, 1) != "Unavailable" || roundEstimate("gpt-6.3-astra", "default", now, 300000, 0, 1) != "≈ US$4.800060" {
		t.Fatal("rate guard")
	}
	if roundEstimate("gpt-6.3-astra", "mixed", now, 1000, 500, 100) != "Unavailable" {
		t.Fatal("priced a mixed tier")
	}
	// Lookups have their own price and leave that of the turn alone.
	trace = MessageTrace{Attempts: []TraceAttempt{{Metrics: turn.Metrics{Model: "gpt-6.3-astra", LookUp: turn.Share{Model: "gpt-6.1-terra", Tokens: 1100, Input: 1000, Cached: 500, Output: 100}}, Steps: []turn.Step{m(), {Kind: "tool", Name: "look_up"}, m()}}}}
	trace.describeSteps()
	s = trace.Attempts[0].Steps
	if s[0].Output["estimated API cost"] != "≈ US$0.008200" || s[1].Output["estimated API cost"] != "≈ US$0.001025" {
		t.Fatal(s)
	}
}
